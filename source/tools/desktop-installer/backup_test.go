package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

var testIdentity = headIdentity{firmware: "NBTevo_Y23236I", display: "1440 × 540", pair: frameworkPair{"app-hash", "core-hash"}}

// headUnit writes files (relative to root) into a fake head unit; a value starting with "#!" is executable.
func headUnit(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if strings.HasPrefix(content, "#!") {
			mode = 0o755
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
}

// snapshot returns every regular file under Plugins plus root's top-level files, relative to dir.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if info.IsDir() {
			if rel != "." && rel != "Plugins" && !strings.HasPrefix(rel, "Plugins/") {
				return filepath.SkipDir // transaction folders and the like
			}
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		got[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func useBackupDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("IDRIVEDECK_BACKUP_DIR", dir)
	return dir
}

var stateA = map[string]string{
	"Plugins/BoostDeck/BoostDeck.manifest":      "<plugin><name>BoostDeck</name></plugin>",
	"Plugins/BoostDeck/boostdeck-collector-qnx": "#!worker v1",
	"Plugins/BoostDeck/gateway-ip.txt":          "169.254.21.3\n",
	"Plugins/BoostDeck/images/a.png":            "png-a",
	"Plugins/OtherVendor/OtherVendor.manifest":  "<plugin><name>OtherVendor</name></plugin>",
	"BoostDeck.prefs":                           "prefs-a",
	"gateway-ip.txt":                            "169.254.21.3\n",
	"BmwPersistence.dat":                        "bmw-owned", // not ours: never backed up or touched
}

func TestBackupCapturesPluginsAndAppDataOnly(t *testing.T) {
	head := t.TempDir()
	headUnit(t, head, stateA)
	useBackupDir(t)
	dir, err := createBackup(shellFixture{dir: head}, testIdentity, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(filepath.Base(dir), "Y23236I") {
		t.Fatalf("backup folder %s is not labelled with the firmware", dir)
	}
	m, files, err := loadBackup(filepath.Base(dir))
	if err != nil {
		t.Fatal(err)
	}
	if m.Firmware != "NBTevo_Y23236I" || m.AppFramework != "app-hash" || m.Reason != "manual" {
		t.Fatalf("manifest identity: %+v", m)
	}
	var paths []string
	for p := range files {
		paths = append(paths, strings.TrimPrefix(p, root+"/"))
	}
	sort.Strings(paths)
	want := []string{"BoostDeck.prefs", "Plugins/BoostDeck/BoostDeck.manifest", "Plugins/BoostDeck/boostdeck-collector-qnx",
		"Plugins/BoostDeck/gateway-ip.txt", "Plugins/BoostDeck/images/a.png", "Plugins/OtherVendor/OtherVendor.manifest", "gateway-ip.txt"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("backed-up files:\n got %v\nwant %v", paths, want)
	}
	for _, e := range m.Entries {
		if strings.HasSuffix(e.Path, "boostdeck-collector-qnx") != e.Executable && e.Type == "file" {
			t.Fatalf("executable flag wrong for %s", e.Path)
		}
	}
	list, err := listBackups()
	if err != nil || len(list) != 1 || list[0].Files != 7 || strings.Join(list[0].Apps, ",") != "BoostDeck,OtherVendor" {
		t.Fatalf("listBackups: %+v, %v", list, err)
	}
}

func TestRestoreReturnsHeadUnitToBackup(t *testing.T) {
	head := t.TempDir()
	headUnit(t, head, stateA)
	useBackupDir(t)
	dir, err := createBackup(shellFixture{dir: head}, testIdentity, "before install")
	if err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, head)

	// A later install: BoostDeck updated, ShiftDeck and a new data file added, prefs deleted.
	headUnit(t, head, map[string]string{
		"Plugins/BoostDeck/boostdeck-collector-qnx": "#!worker v2",
		"Plugins/BoostDeck/images/b.png":            "png-b",
		"Plugins/ShiftDeck/ShiftDeck.manifest":      "<plugin><name>ShiftDeck</name></plugin>",
		"ShiftDeck.prefs":                           "shift",
	})
	if err := os.Remove(filepath.Join(head, "BoostDeck.prefs")); err != nil {
		t.Fatal(err)
	}
	after := snapshot(t, head)

	tx, err := restoreBackup(shellFixture{dir: head}, filepath.Base(dir), testIdentity)
	if err != nil {
		t.Fatal(err)
	}
	got := snapshot(t, head)
	if len(got) != len(before) {
		t.Fatalf("restored state differs:\n got %v\nwant %v", got, before)
	}
	for k, v := range before {
		if got[k] != v {
			t.Fatalf("%s: got %q want %q", k, got[k], v)
		}
	}
	if info, err := os.Stat(filepath.Join(head, "Plugins/BoostDeck/boostdeck-collector-qnx")); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("worker lost its execute permission: %v", err)
	}
	// The replaced state is kept on the head unit for undo.
	txDir := filepath.Join(head, filepath.Base(tx))
	for rel, want := range map[string]string{
		"old-ShiftDeck/ShiftDeck.manifest":      after["Plugins/ShiftDeck/ShiftDeck.manifest"],
		"old-BoostDeck/boostdeck-collector-qnx": "#!worker v2",
		"old-file-ShiftDeck.prefs":              "shift",
	} {
		if data, err := os.ReadFile(filepath.Join(txDir, filepath.FromSlash(rel))); err != nil || string(data) != want {
			t.Fatalf("transaction folder lacks %s: %q %v", rel, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(head, filepath.Base(installLock))); !os.IsNotExist(err) {
		t.Fatalf("restore left the install lock: %v", err)
	}
}

func TestFailedRestoreLeavesCurrentStateInPlace(t *testing.T) {
	head := t.TempDir()
	headUnit(t, head, stateA)
	useBackupDir(t)
	dir, err := createBackup(shellFixture{dir: head}, testIdentity, "manual")
	if err != nil {
		t.Fatal(err)
	}
	headUnit(t, head, map[string]string{
		"Plugins/BoostDeck/boostdeck-collector-qnx": "#!worker v2",
		"Plugins/ShiftDeck/ShiftDeck.manifest":      "shift manifest",
	})
	current := snapshot(t, head)
	// Publishing OtherVendor (sorted after BoostDeck, before ShiftDeck) fails mid-transaction.
	guard := `case "$1:$2:$3" in move:*/new-OtherVendor:*/Plugins/OtherVendor) return 1;; esac; `
	if _, err := restoreBackup(shellFixture{dir: head, moveGuard: guard}, filepath.Base(dir), testIdentity); err == nil ||
		!strings.Contains(err.Error(), "Could not restore OtherVendor") {
		t.Fatalf("expected an interrupted restore, got %v", err)
	}
	got := snapshot(t, head)
	if len(got) != len(current) {
		t.Fatalf("rollback changed the head unit:\n got %v\nwant %v", got, current)
	}
	for k, v := range current {
		if got[k] != v {
			t.Fatalf("rollback changed %s: got %q want %q", k, got[k], v)
		}
	}
	if _, err := os.Stat(filepath.Join(head, filepath.Base(installLock))); !os.IsNotExist(err) {
		t.Fatalf("rollback left the install lock: %v", err)
	}
}

func TestRestoreRefusesOtherSoftwareAndDamagedBackups(t *testing.T) {
	head := t.TempDir()
	headUnit(t, head, stateA)
	base := useBackupDir(t)
	dir, err := createBackup(shellFixture{dir: head}, testIdentity, "manual")
	if err != nil {
		t.Fatal(err)
	}
	id := filepath.Base(dir)
	other := testIdentity
	other.pair.core = "different"
	if _, err := restoreBackup(shellFixture{dir: head}, id, other); err == nil || !strings.Contains(err.Error(), "different head-unit software") {
		t.Fatalf("restore on other software: %v", err)
	}
	if err := os.WriteFile(localPath(filepath.Join(base, id), root+"/BoostDeck.prefs"), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := restoreBackup(shellFixture{dir: head}, id, testIdentity); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatalf("restore of a changed backup: %v", err)
	}
	for _, bad := range []string{"../etc", "20261130-120000-../../x", "x"} {
		if _, _, err := loadBackup(bad); err == nil {
			t.Fatalf("loadBackup accepted %q", bad)
		}
	}
	if entries, _ := os.ReadDir(head); len(entries) != len(stateDirsAndFiles(stateA)) {
		t.Fatalf("a refused restore changed the head unit: %v", entries)
	}
}

// stateDirsAndFiles counts the top-level entries a fake head unit has for a state map.
func stateDirsAndFiles(state map[string]string) map[string]bool {
	top := map[string]bool{}
	for rel := range state {
		name, _, _ := strings.Cut(rel, "/")
		top[name] = true
	}
	return top
}

func TestBackupRefusesUnsafePluginNames(t *testing.T) {
	head := t.TempDir()
	headUnit(t, head, map[string]string{"Plugins/Bad Name/x.manifest": "x"})
	useBackupDir(t)
	if _, err := createBackup(shellFixture{dir: head}, testIdentity, "manual"); err == nil || !strings.Contains(err.Error(), "cannot handle safely") {
		t.Fatalf("backup with an unsafe name: %v", err)
	}
	if list, _ := listBackups(); len(list) != 0 {
		t.Fatalf("an incomplete backup was listed: %+v", list)
	}
}
