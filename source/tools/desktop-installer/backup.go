package main

// Head-unit backups on the computer, and rollback to one of them.
//
// A backup is a folder on the computer (backupRoot) with manifest.json and files/<head-unit path>.
// It covers what this installer and the apps write on the HMI node: every folder under
// root/Plugins and the app data files beside it in root (gateway-ip.txt, *.prefs, *.signals,
// LaunchDeck records ...). Other files in root belong to the BMW HMI and are never read or written.
//
// Restoring puts root/Plugins and those data files back exactly as they were in the backup. It
// runs as one locked transaction with the same install lock, file-operations helper and rollback
// as an installation: the current folders and files are moved into the transaction folder on the
// head unit (old-*), the staged backup copies are moved in, and any failure moves everything back.
// A new computer backup of the current state is taken first, so a restore can itself be undone.

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	backupFormat      = 1
	backupMaxFile     = 64 << 20  // largest single file read from the head unit
	backupMaxTotal    = 512 << 20 // largest backup
	backupManifest    = "manifest.json"
	backupFilesFolder = "files"
)

// App data files the apps keep directly in root. Anything else in root is not ours.
var appDataFile = regexp.MustCompile(`^(gateway-ip\.txt|(BoostDeck|ShiftDeck|WarmDeck|LaunchDeck|HybridDeck|MhdMaps|EngineCodes|MgFlasher|Bootmod3Suite|XDriveControl|RoadJet|BEAMer|ID6LibraryLab|ID6DctTemperature)\.[A-Za-z0-9._-]+)$`)

// Names inside Plugins. Restricting them keeps every path safe to use unquoted in QNX sh.
var safeName = regexp.MustCompile(`^[A-Za-z0-9_+-][A-Za-z0-9_.+-]*$`)

var backupID = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[A-Za-z0-9_.-]{1,48}$`)

type backupEntry struct {
	Path       string `json:"path"` // absolute head-unit path
	Type       string `json:"type"` // "dir" or "file"
	Size       int64  `json:"size,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
	Executable bool   `json:"executable,omitempty"`
}

type backupManifestData struct {
	Format        int           `json:"format"`
	Created       string        `json:"created"`
	Reason        string        `json:"reason"`
	Firmware      string        `json:"firmware"`
	Display       string        `json:"display,omitempty"`
	AppFramework  string        `json:"appFramework"`
	CoreFramework string        `json:"coreFramework"`
	Entries       []backupEntry `json:"entries"`
	Symlinks      []string      `json:"symlinks,omitempty"` // recorded, not restored
}

// BackupSummary is what the installer page lists.
type BackupSummary struct {
	ID, Created, Reason, Firmware string
	Apps                          []string
	Files                         int
	Bytes                         int64
}

type headIdentity struct {
	firmware, display string
	pair              frameworkPair
}

// backupRoot is the folder on the computer that holds the backups.
func backupRoot() (string, error) {
	if dir := os.Getenv("IDRIVEDECK_BACKUP_DIR"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Documents", "iDriveDeck Backups"), nil
}

// identifyHead reads what a backup must match before it may be restored.
func identifyHead(r remoteRunner, split bool) (headIdentity, error) {
	var id headIdentity
	sources := []string{"cat /opt/sys/etc/nbt_version.txt"}
	if split {
		sources = append([]string{"cat /etc/nbt_version.txt"}, sources...)
	}
	for _, source := range sources {
		if raw, err := r.run(source, nil, 1024); err == nil {
			if id.firmware = firmwareName(string(raw)); id.firmware != "" {
				break
			}
		}
	}
	if id.firmware == "" {
		id.firmware = "unknown"
	}
	for _, framework := range []struct {
		name string
		hash *string
	}{{appFramework, &id.pair.app}, {coreFramework, &id.pair.core}} {
		raw, err := r.run("cat /opt/hmi/ID5/lib/"+framework.name, nil, 4<<20)
		if err != nil {
			return id, fmt.Errorf("could not read %s over SSH: %w", framework.name, err)
		}
		*framework.hash = digest(raw)
	}
	if display, err := r.run("LD_LIBRARY_PATH=/opt/sys/lib:/lib:/usr/lib /opt/sys/bin/LayerManagerControl get screen 0", nil, 8192); err == nil {
		id.display = readPanel(display).String()
	}
	return id, nil
}

type remoteState struct {
	dirs, files, executables, symlinks []string // absolute paths
}

// listHeadUnit lists Plugins (recursively) and root's top-level files. One shell group, so the
// whole listing is one bounded SSH command and uses only find, sh and test.
func listHeadUnit(r remoteRunner) (remoteState, error) {
	cmd := "{ test ! -L " + root + "/Plugins || exit 3\n" +
		"if test -d " + root + "/Plugins; then\n" +
		"find " + root + "/Plugins -type d | while read p; do echo \"d $p\"; done\n" +
		"find " + root + "/Plugins -type l | while read p; do echo \"l $p\"; done\n" +
		"find " + root + "/Plugins -type f | while read p; do if test -x \"$p\"; then echo \"x $p\"; else echo \"f $p\"; fi; done\n" +
		"fi\n" +
		"for p in " + root + "/*; do if test -f \"$p\" && test ! -L \"$p\"; then echo \"t $p\"; fi; done; }"
	out, err := r.run(cmd, nil, 1<<20)
	if err != nil {
		return remoteState{}, fmt.Errorf("could not list the head-unit plugin folder: %w", err)
	}
	var state remoteState
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		kind, p, ok := strings.Cut(line, " ")
		if !ok {
			return remoteState{}, fmt.Errorf("unexpected listing line %q", line)
		}
		switch kind {
		case "t":
			if parent, name := path.Split(p); strings.TrimSuffix(parent, "/") == root && appDataFile.MatchString(name) {
				state.files = append(state.files, p)
			}
			continue
		case "l":
			state.symlinks = append(state.symlinks, p)
			continue
		}
		if p == root+"/Plugins" && kind == "d" {
			continue
		}
		if err := checkPluginPath(p); err != nil {
			return remoteState{}, err
		}
		switch kind {
		case "d":
			state.dirs = append(state.dirs, p)
		case "x":
			state.executables = append(state.executables, p)
			state.files = append(state.files, p)
		case "f":
			state.files = append(state.files, p)
		default:
			return remoteState{}, fmt.Errorf("unexpected listing line %q", line)
		}
	}
	return state, nil
}

func checkPluginPath(p string) error {
	rel, ok := strings.CutPrefix(p, root+"/Plugins/")
	if !ok {
		return fmt.Errorf("unexpected path outside Plugins: %s", p)
	}
	for _, part := range strings.Split(rel, "/") {
		if !safeName.MatchString(part) || part == "." || part == ".." {
			return fmt.Errorf("the head unit has a plugin path this backup cannot handle safely: %s", p)
		}
	}
	return nil
}

// topLevel returns the item a path belongs to: "p:<plugin folder>" or "f:<data file>".
func topLevel(p string) string {
	if rel, ok := strings.CutPrefix(p, root+"/Plugins/"); ok {
		name, _, _ := strings.Cut(rel, "/")
		return "p:" + name
	}
	return "f:" + path.Base(p)
}

// createBackup copies the head unit's plugin folders and app data files to a new folder on the
// computer. It only reads from the head unit.
func createBackup(r remoteRunner, id headIdentity, reason string) (string, error) {
	state, err := listHeadUnit(r)
	if err != nil {
		return "", err
	}
	base, err := backupRoot()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	now := time.Now()
	name := now.Format("20060102-150405") + "-" + sanitizeLabel(id.firmware)
	dir := filepath.Join(base, name)
	for i := 2; ; i++ {
		if err := os.Mkdir(dir, 0o700); err == nil {
			break
		} else if !errors.Is(err, os.ErrExist) || i > 99 {
			return "", err
		}
		dir = filepath.Join(base, fmt.Sprintf("%s-%d", name, i))
	}
	complete := false
	defer func() {
		if !complete {
			os.RemoveAll(dir)
		}
	}()
	manifest := backupManifestData{Format: backupFormat, Created: now.UTC().Format(time.RFC3339), Reason: reason,
		Firmware: id.firmware, Display: id.display, AppFramework: id.pair.app, CoreFramework: id.pair.core,
		Symlinks: state.symlinks}
	for _, d := range state.dirs {
		manifest.Entries = append(manifest.Entries, backupEntry{Path: d, Type: "dir"})
		if err := os.MkdirAll(localPath(dir, d), 0o700); err != nil {
			return "", err
		}
	}
	var total int64
	for _, f := range state.files {
		data, err := r.run("cat "+f, nil, backupMaxFile)
		if err != nil {
			return "", fmt.Errorf("could not read %s: %w", f, err)
		}
		if total += int64(len(data)); total > backupMaxTotal {
			return "", errors.New("the plugin folder is larger than this backup supports")
		}
		target := localPath(dir, f)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(target, data, 0o600); err != nil {
			return "", err
		}
		manifest.Entries = append(manifest.Entries, backupEntry{Path: f, Type: "file", Size: int64(len(data)),
			SHA256: digest(data), Executable: slices.Contains(state.executables, f)})
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", err
	}
	// The manifest is written last: a folder without one is an incomplete backup and is ignored.
	tmp := filepath.Join(dir, backupManifest+".tmp")
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, filepath.Join(dir, backupManifest)); err != nil {
		return "", err
	}
	complete = true
	return dir, nil
}

func sanitizeLabel(s string) string {
	s = strings.TrimPrefix(s, "NBTevo_")
	var b strings.Builder
	for _, c := range s {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			b.WriteRune(c)
		}
	}
	if b.Len() == 0 || b.Len() > 40 {
		return "headunit"
	}
	return b.String()
}

func localPath(dir, headPath string) string {
	return filepath.Join(dir, backupFilesFolder, filepath.FromSlash(strings.TrimPrefix(headPath, "/")))
}

// listBackups returns the complete backups on this computer, newest first.
func listBackups() ([]BackupSummary, error) {
	base, err := backupRoot()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var list []BackupSummary
	for _, entry := range entries {
		if !entry.IsDir() || !backupID.MatchString(entry.Name()) {
			continue
		}
		m, err := readManifest(filepath.Join(base, entry.Name()))
		if err != nil {
			continue
		}
		s := BackupSummary{ID: entry.Name(), Created: m.Created, Reason: m.Reason, Firmware: m.Firmware}
		for _, e := range m.Entries {
			if e.Type == "file" {
				s.Files++
				s.Bytes += e.Size
			}
			if e.Type == "dir" {
				if rel := strings.TrimPrefix(e.Path, root+"/Plugins/"); !strings.Contains(rel, "/") {
					s.Apps = append(s.Apps, rel)
				}
			}
		}
		sort.Strings(s.Apps)
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID > list[j].ID })
	return list, nil
}

func readManifest(dir string) (backupManifestData, error) {
	var m backupManifestData
	raw, err := os.ReadFile(filepath.Join(dir, backupManifest))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	if m.Format != backupFormat {
		return m, fmt.Errorf("backup format %d is not supported", m.Format)
	}
	return m, nil
}

// loadBackup reads a backup and verifies every file against its manifest.
func loadBackup(id string) (backupManifestData, map[string][]byte, error) {
	if !backupID.MatchString(id) {
		return backupManifestData{}, nil, errors.New("choose a backup from the list")
	}
	base, err := backupRoot()
	if err != nil {
		return backupManifestData{}, nil, err
	}
	dir := filepath.Join(base, id)
	m, err := readManifest(dir)
	if err != nil {
		return m, nil, fmt.Errorf("backup %s cannot be read: %w", id, err)
	}
	files := make(map[string][]byte)
	for _, e := range m.Entries {
		switch e.Type {
		case "dir":
			if err := checkPluginPath(e.Path); err != nil {
				return m, nil, err
			}
		case "file":
			if parent, name := path.Split(e.Path); strings.TrimSuffix(parent, "/") == root {
				if !appDataFile.MatchString(name) {
					return m, nil, fmt.Errorf("backup %s lists a file it may not restore: %s", id, e.Path)
				}
			} else if err := checkPluginPath(e.Path); err != nil {
				return m, nil, err
			}
			data, err := os.ReadFile(localPath(dir, e.Path))
			if err != nil || int64(len(data)) != e.Size || digest(data) != e.SHA256 {
				return m, nil, fmt.Errorf("backup %s is damaged or was changed: %s", id, e.Path)
			}
			files[e.Path] = data
		default:
			return m, nil, fmt.Errorf("backup %s has an unknown entry type %q", id, e.Type)
		}
	}
	return m, files, nil
}

// restoreBackup makes the head unit's plugin folders and app data files match a backup. It
// returns the head-unit transaction folder, which keeps the replaced state.
func restoreBackup(r remoteRunner, id string, current headIdentity) (string, error) {
	m, files, err := loadBackup(id)
	if err != nil {
		return "", err
	}
	if m.AppFramework != current.pair.app || m.CoreFramework != current.pair.core {
		return "", fmt.Errorf("backup %s was made on different head-unit software (%s). Restore it only on the software it came from", id, m.Firmware)
	}
	lock, err := r.run("if test -e "+installLock+" || test -L "+installLock+"; then echo locked; fi", nil, 512)
	if err != nil {
		return "", fmt.Errorf("install lock check failed: %w", err)
	}
	if strings.TrimSpace(string(lock)) == "locked" {
		_, report, _ := inspectInstallLock(r, "")
		return "", &blockedInstall{report: report}
	}
	live, err := listHeadUnit(r)
	if err != nil {
		return "", err
	}
	if len(live.symlinks) != 0 {
		return "", fmt.Errorf("the plugin folder contains a symbolic link (%s); restore needs a manual check", live.symlinks[0])
	}
	// Every top-level item that exists now or in the backup takes part in the transaction.
	inBackup := map[string]bool{}
	for _, e := range m.Entries {
		inBackup[topLevel(e.Path)] = true
	}
	items := map[string]bool{}
	for item := range inBackup {
		items[item] = true
	}
	for _, p := range append(append([]string{}, live.dirs...), live.files...) {
		items[topLevel(p)] = true
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	tx := root + "/GaugeDeck-" + hex.EncodeToString(nonce[:])
	if _, err := r.run("umask 077; mkdir "+tx+" && chmod 755 "+tx, nil, 512); err != nil {
		return "", err
	}
	if err := stageFileOps(r, tx); err != nil {
		return tx, err
	}
	// Stage the backup next to the live tree: plugin folders as new-<name>, data files as
	// new-file-<name>, so the publish step is only renames.
	staged := func(p string) string {
		item := topLevel(p)
		if strings.HasPrefix(item, "f:") {
			return tx + "/new-file-" + item[2:]
		}
		return tx + "/new-" + strings.TrimPrefix(p, root+"/Plugins/")
	}
	dirs := []string{}
	for _, e := range m.Entries {
		if e.Type == "dir" {
			dirs = append(dirs, e.Path)
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.Count(dirs[i], "/") < strings.Count(dirs[j], "/") })
	for _, d := range dirs {
		if _, err := r.run("umask 022; mkdir "+staged(d), nil, 512); err != nil {
			return tx, fmt.Errorf("could not prepare %s: %w", d, err)
		}
	}
	for _, e := range m.Entries {
		if e.Type != "file" {
			continue
		}
		target, data := staged(e.Path), files[e.Path]
		if _, err := r.run("umask 022; set -C; cat > "+target, data, 512); err != nil {
			return tx, fmt.Errorf("could not upload %s: %w", e.Path, err)
		}
		read, err := r.run("cat "+target, nil, len(data)+1)
		if err != nil || !bytes.Equal(read, data) {
			return tx, fmt.Errorf("upload verification failed for %s", e.Path)
		}
		if e.Executable {
			if _, err := r.run("chmod 755 "+target, nil, 512); err != nil {
				return tx, fmt.Errorf("could not set execute permission on %s: %w", e.Path, err)
			}
		}
	}
	names := make([]string, 0, len(items))
	for item := range items {
		has := "0"
		if inBackup[item] {
			has = "1"
		}
		names = append(names, item+":"+has)
	}
	sort.Strings(names)
	if _, err := r.run("/bin/sh -s", restoreTransactionScript(tx, names), 1024); err != nil {
		return tx, fmt.Errorf("restore was interrupted: %w", err)
	}
	for p, data := range files {
		read, err := r.run("cat "+p, nil, len(data)+1)
		if err != nil || !bytes.Equal(read, data) {
			return tx, fmt.Errorf("restored file differs from the backup: %s", p)
		}
	}
	return tx, nil
}

// restoreTransactionScript publishes a staged backup under the install lock. Items are
// "p:<plugin folder>:<0|1>" or "f:<data file>:<0|1>"; 1 means the backup has the item.
// Plugin folders use the installer's old-/new-/fresh-<name> names so inspectInstallLock can
// report an interrupted restore like an interrupted install.
func restoreTransactionScript(tx string, items []string) []byte {
	var script bytes.Buffer
	fmt.Fprintf(&script, "root=%s\ntx=%s\nops=\"$tx/%s\"\nitems='%s'\n", root, tx, fileOpsName, strings.Join(items, " "))
	script.WriteString(`lock="$root/GaugeDeck-install-lock"
fail() { echo "$1" >&2; exit 1; }
paths() {
    kind=${entry%%:*}
    rest=${entry#*:}
    name=${rest%:*}
    has=${rest##*:}
    if test "$kind" = p; then
        live="$root/Plugins/$name"; old="$tx/old-$name"; stage="$tx/new-$name"; fresh="$tx/fresh-$name"
    else
        live="$root/$name"; old="$tx/old-file-$name"; stage="$tx/new-file-$name"; fresh="$tx/fresh-file-$name"
    fi
}
exists() { test -e "$1" || test -L "$1"; }
cleanup() {
    if test "$locked" = 0; then return; fi
    rollback_failed=0
    if test "$done_ok" = 0; then
        for entry in $items; do
            paths
            if exists "$old" || test -f "$fresh"; then
                if test "$has" = 1 && ! exists "$stage" && exists "$live"; then
                    "$ops" move "$live" "$stage" || rollback_failed=1
                fi
                if exists "$old"; then
                    if exists "$live"; then
                        rollback_failed=1
                    else
                        "$ops" move "$old" "$live" || rollback_failed=1
                    fi
                fi
            fi
        done
    fi
    if test "$rollback_failed" = 1; then
        echo 'Rollback needs inspection. The install lock and backups were kept.' >&2
    else
        if ! "$ops" unlock "$lock"; then
            trap - 0
            fail 'Could not release the install lock.'
        fi
    fi
}
locked=0
done_ok=0
trap cleanup 0
trap 'fail "Restore received a stop signal."' HUP INT TERM
if ! mkdir "$lock"; then
    if exists "$lock"; then
        fail 'The install lock already exists. Check for an active or interrupted install before retrying.'
    fi
    fail 'Could not create the install lock.'
fi
locked=1
test ! -L "$root/Plugins" || fail 'The Plugins folder is a symbolic link.'
mkdir -p "$root/Plugins" || fail 'Could not create the Plugins folder.'
for entry in $items; do
    paths
    test ! -L "$live" || fail "$name is a symbolic link."
    if exists "$live"; then
        "$ops" move "$live" "$old" || fail "Could not set aside $name."
    else
        : > "$fresh" || fail "Could not record $name."
    fi
    if test "$has" = 1; then
        "$ops" move "$stage" "$live" || fail "Could not restore $name."
    fi
done
done_ok=1
`)
	return script.Bytes()
}
