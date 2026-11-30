#!/usr/bin/env python3
"""Collect local compatibility evidence from an authorized BMW NBT Evo over SSH."""

import argparse
import hashlib
from ipaddress import IPv4Address
import json
from pathlib import Path
import re
import struct
import subprocess

FIRMWARE = re.compile(r"\bNBTevo_([A-Z][0-9]{5}[A-Z])\b", re.I)
DISPLAY = re.compile(rb"resolution:\s*x\s*=\s*([0-9]{2,4}),\s*y\s*=\s*([0-9]{2,4})\b", re.I)
FRAMEWORKS = ("libAppFramework.A.so", "libCoreFramework.A.so")
FRAMEWORK_DIR = "/opt/hmi/ID5/lib"
FIRMWARE_FILE = "/opt/sys/etc/nbt_version.txt"
SCREEN = "/opt/sys/bin/LayerManagerControl get screen 0"
# Split-node units (NBT Evo) answer SSH on the Jacinto, not the HMI OMAP. The OMAP
# files are then only reachable over Qnet, and its mount point differs across units.
JACINTO_FIRMWARE_FILE = "/etc/nbt_version.txt"
JACINTO_FRAMEWORK_DIRS = (
    "/net/hu-omap/fs/sda0/repository/istep/opt/hmi/ID5/lib",
    "/net/hu-omap/fs/sda0/opt/hmi/ID5/lib",
)
JACINTO_IFCONFIG = "on -f hu-omap /sbin/ifconfig"
HMI_IP = re.compile(rb"\binet (169\.254\.\d{1,3}\.\d{1,3})\b")
JACINTO_SCREEN = ('on -f hu-omap sh -c "export LD_LIBRARY_PATH=/opt/sys/lib:/usr/lib:/lib; '
                  + SCREEN + '"')
STORAGE_PATH = "/var/opt/hmi/data/ID5"
STORAGE = "LC_ALL=C df -kP " + STORAGE_PATH
JACINTO_STORAGE = 'on -f hu-omap sh -c "' + STORAGE + '"'
MAX_STORAGE_OUTPUT = 4096
MAX_STORAGE_KIB = 2**53 - 1  # exact JSON integer interchange, not a QNX capacity limit
LEGACY = (
    "HostKeyAlgorithms=+ssh-rsa",
    "KexAlgorithms=+diffie-hellman-group14-sha1,diffie-hellman-group1-sha1",
    "Ciphers=+aes128-cbc,aes256-cbc,3des-cbc",
    "MACs=+hmac-sha1,hmac-sha1-96",
)


def enet_ip(value):
    try:
        address = IPv4Address(value)
    except ValueError as error:
        raise argparse.ArgumentTypeError(str(error)) from None
    if not address.is_link_local or address.packed[2] in (0, 255):
        raise argparse.ArgumentTypeError("use the head unit's wired 169.254.x.x ENET IP")
    return str(address)


def firmware_name(text):
    match = FIRMWARE.search(text)
    return "NBTevo_" + match.group(1).upper() if match else ""


def ssh_read(head, legacy, command, optional=False):
    args = ["ssh", "-T", "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=5"]
    if legacy:
        for option in LEGACY:
            args.extend(("-o", option))
    result = subprocess.run([*args, "root@" + head, command], capture_output=True, timeout=60)
    if result.returncode:
        if optional:
            return b""
        detail = result.stderr.decode(errors="replace").strip()
        raise ValueError(f"{command} failed over SSH: {detail or result.returncode}")
    if len(result.stdout) > 4 << 20:
        raise ValueError(f"{command} returned more data than expected")
    return result.stdout


def is_arm_elf(data):
    return len(data) >= 20 and data[:6] == b"\x7fELF\x01\x01" and struct.unpack_from("<HH", data, 16) == (3, 40)


def storage_snapshot(data):
    """Read only documented POSIX df -kP counts; discard device/mount names."""
    unavailable = {"path": STORAGE_PATH, "status": "unavailable", "reason": "unrecognized_output"}
    if data == b"":
        return {**unavailable, "reason": "command_unavailable"}
    if not isinstance(data, bytes) or len(data) > MAX_STORAGE_OUTPUT:
        return unavailable
    if any(c not in (9, 10, 13) and not 32 <= c < 127 for c in data):
        return unavailable
    lines = [line.split() for line in data.splitlines() if line.strip()]
    if len(lines) != 2 or lines[0] != [b"Filesystem", b"1024-blocks", b"Used", b"Available",
                                     b"Capacity", b"Mounted", b"on"]:
        return unavailable
    row = lines[1]
    if len(row) != 6 or not row[5].startswith(b"/"):
        return unavailable
    if any(not re.fullmatch(rb"[0-9]{1,16}", value) for value in row[1:4]):
        return unavailable
    total, used, available = (int(value) for value in row[1:4])
    if not 0 < total <= MAX_STORAGE_KIB or used > total or available > total or used + available > total:
        return unavailable
    if not re.fullmatch(rb"[0-9]{1,3}%", row[4]) or int(row[4][:-1]) > 100:
        return unavailable
    return {"path": STORAGE_PATH, "status": "reported", "total_kib": total,
            "used_kib": used, "available_kib": available}


# ---------------------------------------------------------------- AirPlay readiness (--airplay)
# What an on-head-unit AirPlay receiver needs (docs/AIRPLAY-RESEARCH.md): the mm-renderer/mdev
# hardware H.264 path, a Screen window, audio, and a Wi-Fi network a phone can join. Read-only:
# the probe runs `test -e`, reads /proc/<pid>/exefile and runs ifconfig. It records presence and
# state only: no SSIDs (the Wi-Fi Direct name contains the VIN), passphrases or MAC addresses.
AIRPLAY_FILES = {
    "mm_renderer": "/opt/conn/bin/carplay/mm-renderer",
    "mmr_client": "/opt/conn/lib/carplay/libmmrndclient.so.1",
    "mdev_streamer": "/opt/conn/lib/carplay/mm/mdev_streamer.so",
    "ivahd_decoder": "/opt/conn/lib/carplay/mm/ivahd_video_decoder-omap5430-dce3.so",
    "mdev_node": "/dev/name/local/mdev",  # exists while a decoder context owns mdev (CarPlay or NBT-AAD)
    "libscreen": "/lib/libscreen.so.1",
    "libasound": "/lib/libasound.so.2",
    "carplay_mdnsd": "/opt/conn/bin/carplay/mdnsd",
    "hostapd_conf": "/opt/conn/data/hostapd.conf",
    "wpa_supplicant": "/opt/conn/bin/wpa_supplicant",
    "carplay_licence": "/var/opt/conn/carplay/iap2.cfg",
    "carplay_licence_persistent": "/fs/sda1/opt/conn/carplay/iap2.cfg",
    "carplay_wifi_cfg": "/var/opt/conn/carplay/iap2_Wifi.cfg",
    "carplay_wifi_cfg_persistent": "/fs/sda1/opt/conn/carplay/iap2_Wifi.cfg",
    "carplay_ini": "/var/opt/conn/carplay/carplay.ini",
    "wfd_passphrase": "/var/opt/conn/WFDPass.conf",
    "wfd_passphrase_persistent": "/fs/sda1/opt/conn/WFDPass.conf",
    "nbt_aad": "/opt/aa/nbt-aad",
}
AIRPLAY_PROCESSES = {
    "mm_renderer": "mm-renderer", "mdnsd": "mdnsd", "hostapd": "hostapd",
    "wpa_supplicant": "wpa_supplicant", "io_audio": "io-audio", "hmi": "HmiMain3D",
    "iap2": "iAP2ProtocolMgmt", "nbt_aad": "nbt-aad", "connectivity": "Connectivity",
}
AIRPLAY_INTERFACES = ("uap0", "wfd0", "wlan0", "mlan0")
AIRPLAY_MAX_OUTPUT = 256 << 10
IFCONFIG_HEAD = re.compile(rb"^([A-Za-z][A-Za-z0-9]{0,15}): flags=[0-9a-fA-F]+<([^>]*)>")
IFCONFIG_INET = re.compile(rb"^\s+inet (\d{1,3}(?:\.\d{1,3}){3})\b")


def airplay_script():
    """One bounded, read-only probe for one node. Uses only sh, test, cat, ifconfig and no
    single quotes, so it can be wrapped in on -f hu-omap sh -c '...'."""
    lines = [f'if test -e {path}; then echo "file {key} yes"; else echo "file {key} no"; fi'
             for key, path in AIRPLAY_FILES.items()]
    lines.append('for p in /proc/[0-9]*; do e=$(cat $p/exefile 2>/dev/null) && echo "proc ${e##*/}"; done')
    lines.append("ifconfig 2>/dev/null | while read -r l; do echo \"if $l\"; done")
    return "\n".join(lines)


def airplay_node(raw):
    """Parse one node's probe output into presence/state facts (no names, keys or addresses
    except private IPv4 addresses of the Wi-Fi interfaces)."""
    if not isinstance(raw, bytes) or len(raw) > AIRPLAY_MAX_OUTPUT:
        return {"status": "unavailable"}
    files, procs, interfaces, current = {}, set(), {}, None
    for line in raw.splitlines():
        kind, _, rest = line.partition(b" ")
        if kind == b"file":
            key, _, value = rest.decode(errors="replace").partition(" ")
            if key in AIRPLAY_FILES:
                files[key] = value.strip() == "yes"
        elif kind == b"proc":
            procs.add(rest.strip().decode(errors="replace"))
        elif kind == b"if":
            head = IFCONFIG_HEAD.match(rest)
            if head:
                name = head.group(1).decode()
                current = name if name in AIRPLAY_INTERFACES else None
                if current:
                    flags = head.group(2).decode().split(",")
                    interfaces[current] = {"up": "UP" in flags, "running": "RUNNING" in flags, "ipv4": None}
                continue
            inet = IFCONFIG_INET.match(b" " + rest) if current else None
            if inet and interfaces[current]["ipv4"] is None:
                address = IPv4Address(inet.group(1).decode())
                interfaces[current]["ipv4"] = str(address) if address.is_private else "public"
    if not files and not procs:
        return {"status": "unavailable"}
    return {"status": "reported", "files": files,
            "processes": {key: name in procs for key, name in AIRPLAY_PROCESSES.items()},
            "interfaces": interfaces}


def airplay_assessment(nodes):
    """Combine the nodes into the questions the AirPlay plan needs answered."""
    def any_file(key):
        return any(n.get("files", {}).get(key) for n in nodes.values())

    def any_proc(key):
        return any(n.get("processes", {}).get(key) for n in nodes.values())

    def interface(name):
        for n in nodes.values():
            if name in n.get("interfaces", {}):
                return n["interfaces"][name]
        return None

    decoder = all(any_file(k) for k in ("mm_renderer", "mmr_client", "mdev_streamer", "ivahd_decoder"))
    uap, wfd = interface("uap0"), interface("wfd0")
    licence = any_file("carplay_licence") or any_file("carplay_licence_persistent")
    wfd_pass = any_file("wfd_passphrase") or any_file("wfd_passphrase_persistent")
    networks = {
        "carplay_hotspot": {"interface_up": bool(uap and uap["up"]), "carplay_licence": licence,
                            "usable": bool(uap and uap["up"] and licence)},
        "wifi_direct": {"interface_up": bool(wfd and wfd["up"]), "passphrase_file": wfd_pass,
                        "usable": bool(wfd and wfd["up"] and wfd_pass)},
    }
    notes = []
    if not decoder:
        notes.append("hardware decoder files missing: the mm-renderer/mdev video path is unavailable")
    if not any_proc("mm_renderer"):
        notes.append("mm-renderer is not running (started with CarPlay coding); the receiver would start it")
    if any_file("mdev_node"):
        notes.append("mdev is currently owned by a decoder context (CarPlay or another app)")
    if any_file("nbt_aad") or any_proc("nbt_aad"):
        notes.append("NBT-AAD is installed: it also uses mdev, so only one of them can show video at a time")
    if not (networks["carplay_hotspot"]["usable"] or networks["wifi_direct"]["usable"]):
        notes.append("no joinable Wi-Fi found: check CarPlay activation or Miracast/WLAN coding (ENT_MIRACAST, WLAN_WIFI_DIRECT, WLAN_AP)")
    return {"hardware_decoder": decoder,
            "screen": any_file("libscreen"),
            "audio": any_file("libasound") and any_proc("io_audio"),
            "networks": networks,
            "ready_for_video_sink": decoder and any_file("libscreen"),
            "ready_for_receiver": decoder and any(net["usable"] for net in networks.values()),
            "notes": notes}


def airplay_snapshot(read, split):
    nodes = {}
    targets = [("ssh_node", airplay_script())]
    if split:
        targets.append(("hu-omap", "on -f hu-omap sh -c '" + airplay_script() + "'"))
    for name, command in targets:
        try:
            nodes[name] = airplay_node(read(command, optional=True))
        except (OSError, ValueError, subprocess.TimeoutExpired):
            nodes[name] = {"status": "unavailable"}
    return {"nodes": nodes, "assessment": airplay_assessment(nodes)}


def airplay_summary(a):
    yes = lambda value: "yes" if value else "no"
    hotspot, direct = a["networks"]["carplay_hotspot"], a["networks"]["wifi_direct"]
    lines = ["AirPlay readiness:",
             f"  Hardware H.264 decoder (mm-renderer/mdev): {yes(a['hardware_decoder'])}",
             f"  Screen window library: {yes(a['screen'])}   Audio (io-audio): {yes(a['audio'])}",
             f"  CarPlay hotspot uap0: up {yes(hotspot['interface_up'])}, CarPlay licence {yes(hotspot['carplay_licence'])}"
             f" -> usable {yes(hotspot['usable'])}",
             f"  Wi-Fi Direct wfd0: up {yes(direct['interface_up'])}, passphrase file {yes(direct['passphrase_file'])}"
             f" -> usable {yes(direct['usable'])}",
             f"  Ready for the video sink: {yes(a['ready_for_video_sink'])}   Ready for the receiver: {yes(a['ready_for_receiver'])}"]
    lines += ["  Note: " + note for note in a["notes"]]
    return "\n".join(lines)


def capture(read, entered, *, include_storage=False, include_airplay=False):
    platform = read("uname -a").decode(errors="replace").split()
    if len(platform) < 4 or platform[0] != "QNX" or platform[-1] != "armle":
        raise ValueError("expected an ARM QNX head unit")
    # Which processor did SSH land on? On split-node units it is the Jacinto, and the
    # HMI files live on the OMAP, reachable only over Qnet (/net/hu-omap/...).
    node = platform[1]
    if "jacinto" in node:
        ssh_node, split = "hu-jacinto", True
    elif "omap" in node:
        ssh_node, split = "hu-omap", False
    else:
        ssh_node, split = "unknown", False  # unknown layout: assume the direct HMI paths

    firmware_file = JACINTO_FIRMWARE_FILE if split else FIRMWARE_FILE
    detected = firmware_name(read("cat " + firmware_file, optional=True).decode(errors="replace"))
    if entered and not FIRMWARE.fullmatch(entered):
        raise ValueError("enter the exact NBTevo firmware code shown on iDrive")
    entered = firmware_name(entered or "")
    if detected and entered and detected != entered:
        raise ValueError("the iDrive firmware code differs from the one reported over SSH")
    if not (detected or entered):
        raise ValueError("firmware code unavailable over SSH. Rerun with --firmware and the exact iDrive code")

    display = DISPLAY.search(read(JACINTO_SCREEN if split else SCREEN, optional=True))
    width, height = (int(value) for value in display.groups()) if display else (0, 0)

    if split:
        framework_dir = next((d for d in JACINTO_FRAMEWORK_DIRS
                              if is_arm_elf(read("cat " + d + "/" + FRAMEWORKS[0], optional=True))), None)
        if framework_dir is None:
            raise ValueError("framework libraries not found over Qnet. Check the hu-omap path on this split-node unit")
    else:
        framework_dir = FRAMEWORK_DIR

    # The plugin directory lives on the OMAP. On a split-node unit, installing needs the
    # OMAP's own ENET address (or the Qnet write path); on a direct unit it is the SSH IP.
    hmi_node_ip = None
    if split:
        match = HMI_IP.search(read(JACINTO_IFCONFIG, optional=True))
        hmi_node_ip = match.group(1).decode() if match else None

    frameworks = {}
    for name in FRAMEWORKS:
        data = read("cat " + framework_dir + "/" + name)
        if not is_arm_elf(data):
            raise ValueError(f"{name} is not a little-endian ARM ELF32 shared object")
        frameworks[name] = data
    report = {
        "firmware": detected or entered,
        "firmware_source": "ssh" if detected else "manual",
        "os": "QNX",
        "os_release": platform[2],
        "architecture": "armle",
        "ssh_node": ssh_node,
        "hmi_node_ip": hmi_node_ip,
        "framework_dir": framework_dir,
        "display": {"width": width, "height": height} if width and height else None,
        "frameworks": {name: {"sha256": hashlib.sha256(data).hexdigest(), "size_bytes": len(data)}
                       for name, data in frameworks.items()},
    }
    if include_storage:
        if ssh_node == "unknown":
            report["storage"] = {"path": STORAGE_PATH, "status": "unavailable",
                                 "reason": "hmi_node_unconfirmed"}
        else:
            # Run df on the HMI node itself. A Jacinto/Qnet filesystem view
            # must not be substituted for the OMAP data filesystem.
            try:
                raw = read(JACINTO_STORAGE if split else STORAGE, optional=True)
            except (OSError, ValueError, subprocess.TimeoutExpired):
                raw = b""
            report["storage"] = storage_snapshot(raw)
    if include_airplay:
        report["airplay"] = airplay_snapshot(read, split)
    return report, frameworks


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--head", required=True, type=enet_ip, help="head unit SSH IP")
    parser.add_argument("--firmware", help="exact NBTevo code shown in iDrive if needed")
    parser.add_argument("--out", required=True, type=Path, help="new private output directory")
    parser.add_argument("--include-frameworks", action="store_true", help="also save both framework binaries for private ABI comparison")
    parser.add_argument("--legacy", action="store_true", help="allow legacy SSH algorithms for this ENET connection only")
    parser.add_argument("--storage", action="store_true", help="also read HMI data free-space evidence")
    parser.add_argument("--airplay", action="store_true",
                        help="also check what an on-head-unit AirPlay receiver needs (read-only)")
    args = parser.parse_args()
    try:
        if args.out.exists():
            raise ValueError("output directory already exists")
        def read(command, optional=False):
            return ssh_read(args.head, args.legacy, command, optional)
        report, frameworks = capture(read, args.firmware, include_storage=args.storage,
                                     include_airplay=args.airplay)
        args.out.mkdir(mode=0o700)
        (args.out / "compatibility.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
        if args.include_frameworks:
            for name, data in frameworks.items():
                (args.out / name).write_bytes(data)
        print(f"Saved local compatibility evidence to {args.out}")
        if args.airplay:
            print(airplay_summary(report["airplay"]["assessment"]))
    except (OSError, ValueError, subprocess.TimeoutExpired) as error:
        raise SystemExit(str(error)) from None


if __name__ == "__main__":
    main()
