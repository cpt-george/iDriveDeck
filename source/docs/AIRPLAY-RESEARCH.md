# AirPlay receiver on NBT Evo ID6: research and design

Goal: an iPhone mirrors its screen to the car's NBT Evo head unit over AirPlay, with no dongle.
The receiver runs **on the head unit**. Status: research only, nothing is built yet.

Evidence comes from the HU 007.051.002 (NBTevo_Y24073J) software in PSdZData 4.62.32, extracted with
bimmulator's `tools/extract-psdz-swfl.py`, and from the source of
[NBT-AAD](https://github.com/Sq00ky/Supra-iDrive6-Android-Auto) (native wireless Android Auto on the same
head unit) and [UxPlay](https://github.com/FDH2/UxPlay) (open-source AirPlay mirroring receiver).

## Summary

AirPlay mirroring is H.264 video plus AAC-ELD audio over an encrypted, paired session. The head unit
already has everything except the AirPlay protocol itself:

| Need | On the head unit | Evidence |
| --- | --- | --- |
| Hardware H.264 decode into a window | `mm-renderer` with the `mdevpush` input and the TI IVA-HD decoder | `/opt/conn/bin/carplay/mm-renderer`, `/opt/conn/lib/carplay/mm/mdev_streamer.so`, `ivahd_video_decoder-omap5430-dce3.so`; factory CarPlay feeds its video the same way (`libconn_carplay_video_mmr.so`: `mdevpush:/dev/name/local/mdev?fourcc=AVC1&…`). NBT-AAD drives this path in cars (`video_manager.cpp`). |
| Window above the iDrive HMI | QNX Screen window or window group | `/lib/libscreen.so.1`; NBT-AAD uses z-order 2000 over HmiMain3D (999); iDriveDeck's full-screen renderer uses LayerManager surface 1290. |
| Network the phone can join | CarPlay hotspot (`uap0`) or Miracast Wi-Fi Direct group (`wfd0`) | `/opt/conn/data/hostapd.conf`, `wpa_supplicant`; NBT-AAD `alt_wifi.hpp`: `DIRECT-03-<VIN>`, 172.16.222.1, passphrase in `/var/opt/conn/WFDPass.conf`. |
| Audio output | `io-audio` / `libasound.so.2`, or CarPlay's audio interface (a2i) | NBT-AAD `src/audio/a2i_*` plays Android Auto audio through the car's channels. |
| Bonjour (phone finds the car) | CarPlay's `mdnsd`; UxPlay also has its own responder | `/opt/conn/bin/carplay/mdnsd`; UxPlay `lib/mdnsd` (LGPL-2.1). |
| AirPlay pairing crypto | **Missing**: car has OpenSSL 1.0.1l, AirPlay needs Ed25519/X25519 | `/lib/libcrypto.so.2` = OpenSSL 1.0.1l. UxPlay `crypto.c` uses `EVP_PKEY_ED25519`, `X25519`, AES-CTR/GCM. Bundle OpenSSL 3.x (NBT-AAD also bundles its own `libssl`/`libcrypto`). |
| AirPlay protocol | **Missing** | Port UxPlay's `lib/` (RAOP/RTSP, pairing, FairPlay `playfair`, mirroring stream, NTP). |

Feasible: the hard parts (decode, display, network, audio) are proven on this head unit by factory
CarPlay and by NBT-AAD. The work is porting an AirPlay receiver to QNX 6.5 and writing the glue.

## Video path: mm-renderer and mdev

Factory CarPlay and NBT-AAD use the same sequence (NBT-AAD `video_manager.cpp`, car-verified):

1. `dlopen("/opt/conn/lib/carplay/libmmrndclient.so.1")`, `mmr_connect(NULL)`. mm-renderer is started by the
   HMI only when CarPlay is coded; NBT-AAD starts it itself otherwise.
2. `mmr_context_create(cnx, "<name>", 0, 0x1ff)`; context parameters `prefetch_mode=-1`,
   `VideoDecoderLowLatencyMode=1`, `ColorSpaceMode=1`.
3. Output: `mmr_output_attach(ctx, "screen:/any?winid=<id>&nodstviewport=0&dstx=0&dsty=0&dstw=<w>&dsth=<h>&wingrp=<group>", "video")`
   with `mmf.SCREEN_WRITER_DISABLE_CADENCE=1`, `…_DISABLE_MEDIACLOCK=1`, `…_POST_BUFFER_NOSYNC=1`.
4. `mmr_context_speed_set(ctx, 1000)` before the input attach.
5. Input: `mmr_input_attach(ctx, "mdevpush:/dev/name/local/mdev?fourcc=H264&queue_capacity=60&video.frame_rate=<fps>&video.depth=16&video.width=<w>&video.height=<h>", "track")`, then `mmr_play`.
6. `name_open("/dev/name/local/mdev", 0)` and `MsgSendvs` messages with a 24-byte header
   (`4 × reserved, msg_code, payload_len`):
   - 5 sync (payload `1`), then 2 format (`2, 'H264', width, height, 16, fps, 0, 0`),
   - 4 codec config (SPS/PPS, Annex-B),
   - 3 frame: 8-byte microsecond PTS from `CLOCK_MONOTONIC`, then one Annex-B access unit.

AirPlay mirroring delivers H.264 as AVCC (length-prefixed NAL units) with an `avcC` codec-config packet;
UxPlay already converts both to Annex-B (`raop_rtp_mirror.c`), which is what mdev takes.

Only one context can own `/dev/name/local/mdev`: AirPlay and CarPlay cannot show video at the same time.
NBT-AAD hands it back to CarPlay on exit (`reattachFactoryContext`); the AirPlay sink must do the same.

## Network: how the phone reaches the head unit

AirPlay needs the iPhone and receiver on one IP network with multicast DNS. Options, per car:

1. **CarPlay hotspot (`uap0`)**: present when CarPlay is licensed (`/var/opt/conn/carplay/iap2.cfg`). Factory
   CarPlay hands its credentials to the phone over Bluetooth/iAP2; for AirPlay the user joins it once in iOS
   Settings with the SSID and passphrase from `iap2_Wifi.cfg`, shown by the iDrive app.
2. **Miracast Wi-Fi Direct group (`wfd0`)**: started at boot when Miracast is coded
   (`ENT_MIRACAST`, `WLAN_WIFI_DIRECT`, `WLAN_AP`, see NBT-AAD `coding-requirements.md`). SSID
   `DIRECT-03-<VIN>`, head unit 172.16.222.1, DHCP .100–.110. Passphrase: `/var/opt/conn/WFDPass.conf`,
   XOR-obfuscated (decoder in NBT-AAD `alt_wifi.hpp`). iPhones join it like a normal WPA2 network.
3. **Head unit as a client of the iPhone's Personal Hotspot** (`wpa_supplicant` is present). Unverified:
   needs the Wi-Fi chip in station mode, and iOS must allow AirPlay to a device on its own hotspot.

The joined phone has no internet through the car (unless the car has its own uplink); iOS keeps mobile
data for internet and AirPlay works over the local Wi-Fi.

## AirPlay receiver: port UxPlay's library

UxPlay `lib/` is portable C: RTSP/HTTP server (`raop.c`, `httpd.c`, llhttp), pairing (`pairing.c`, `srp.c`),
FairPlay (`playfair/`, `fairplay_v2/`), mirroring stream (`raop_rtp_mirror.c`, TCP 7100, AES-CTR),
audio (`raop_rtp.c`, AES-CBC, AAC-ELD/ALAC), timing (`raop_ntp.c`), Bonjour (`dnssd.c` with either the
system `dns_sd` API or the built-in `lib/mdnsd`). Dependencies: OpenSSL ≥ 1.1.1 and libplist ≥ 2.0. The
GStreamer renderers in `renderers/` are replaced by a small writer that passes Annex-B frames to the sink.

Porting work for QNX 6.5 / ARMv7: build OpenSSL 3.x and libplist statically; replace `getifaddrs`-style
helpers if missing; check `pthread`, `poll`, `clock_gettime`; bind Bonjour and listeners to `uap0`/`wfd0`
only; use UxPlay's legacy fixed ports so a firewall (if any) can name them.

Audio (phase 4): AAC-ELD needs a software decoder (fdk-aac) or the car's OpenMAX AAC codec
(`libconn_carplay_audiocodec_openmax.so`, untested for ELD); output through `libasound` or the a2i interface
that NBT-AAD uses so the car switches source and volume correctly. Phase 1 is video only; sound can stay on
the phone or Bluetooth.

## Licences

- UxPlay is **GPL-3.0** (its `lib/mdnsd` is LGPL-2.1, llhttp MIT, playfair has its own licence).
- iDriveDeck additions and NBT-AAD are **PolyForm Noncommercial 1.0.0**. GPL code cannot be linked into a
  PolyForm binary, and PolyForm code cannot be linked into a GPL binary.

So the design uses **separate processes**: a GPL-3.0 receiver (`nbt-airplayd`, its own repository with
source) and a PolyForm video/audio sink plus iDrive app in iDriveDeck, talking over a local socket. NBT-AAD's
mm-renderer/mdev code may be adapted in the sink with its required notice; it must not go into the GPL
receiver.

## Architecture

```
iPhone ──Wi-Fi (uap0/wfd0)──▶ nbt-airplayd (GPL-3.0, UxPlay lib, bundled OpenSSL/libplist)
                               │  Bonjour _airplay._tcp / _raop._tcp, pairing, FairPlay,
                               │  decrypts the mirroring stream, AVCC → Annex-B
                               ▼  local socket: config + frames (+ PCM later)
                             nbt-airplay-sink (PolyForm, iDriveDeck)
                               │  mm-renderer context, mdevpush, Screen window (show/hide, z-order)
                               ▼
                             IVA-HD decoder ──▶ CID
iDrive app "AirPlay" (RHMI plugin under My Vehicle, PolyForm)
     start/stop both daemons, show Wi-Fi name/passphrase and status, speed lock
```

## Toolchain

Native code needs the QNX SDP 6.5 toolchain (ARM GCC 4.4.2 or 4.8.2), as iDriveDeck's `BUILD.md` and NBT-AAD's
`qnx-armv7le.toolchain.cmake` already require. bimmulator builds small programs with plain clang and stub
libraries, but without QNX headers and libc++ that does not scale to OpenSSL, libplist and a C++ plug-in.

## Phase 0: probe the car (read-only)

`tools/capture_headunit.py --airplay` checks one car without changing anything. Park, wake iDrive, enable
temporary SSH, connect wired ENET, then from `source/` (works in Windows PowerShell, macOS and Linux):

```sh
python3 tools/capture_headunit.py --head HEAD_IP --airplay --out PRIVATE_NEW_DIR
```

Add `--legacy` if the head unit's old SSH server needs legacy algorithms. The tool prints a summary and writes
`compatibility.json` with an `airplay` section:

- per node (`ssh_node`, plus `hu-omap` on split-node units): which of the decoder, Screen, audio, Wi-Fi,
  CarPlay-licence and Wi-Fi Direct files exist, which processes run (`mm-renderer`, `mdnsd`, `hostapd`,
  `wpa_supplicant`, `io-audio`, `HmiMain3D`, `iAP2ProtocolMgmt`, `Connectivity`, `nbt-aad`), and the state of
  `uap0`/`wfd0`/`wlan0`/`mlan0` (up, running, private IPv4 address);
- `assessment`: hardware decoder, screen, audio, whether the CarPlay hotspot or Wi-Fi Direct network is usable,
  `ready_for_video_sink`, `ready_for_receiver`, and notes on what is missing.

On the head unit it only runs `test -e`, reads `/proc/<pid>/exefile` and runs `ifconfig`. It never reads the
Wi-Fi configuration files or passphrases, and it drops SSIDs (the Wi-Fi Direct name contains the VIN) and MAC
addresses before saving. Review the JSON before sharing it.

## Plan

0. **Probe the car (read-only).** `capture_headunit.py --airplay` (above). Decides which network a given car can
   offer and whether the decoder path is available.
1. **Video sink.** `nbt-airplay-sink` drives mm-renderer/mdev and a Screen window. Test on the car by sending a
   recorded H.264 stream from the computer over ENET (no AirPlay yet). Proves decode, window and hand-back to CarPlay.
2. **Receiver.** Build OpenSSL 3.x + libplist for QNX; port UxPlay `lib/` as `nbt-airplayd`; output to the sink.
   First test: iPhone joins `wfd0`/`uap0` by hand and mirrors.
3. **iDrive app.** "AirPlay" entry under My Vehicle: start/stop, network name and passphrase, status, pause above
   8 km/h like Road Jet and BEAMer, hide when the reverse camera or a phone call takes the screen.
4. **Audio.** AAC-ELD decode and car audio routing.
5. **Installer.** Add the bundle to the desktop installer (with the new backup/restore) after car validation.

The emulator (bimmulator) cannot test phases 1–4: it emulates no IVA-HD decoder, Wi-Fi or CarPlay services.
It can still help with the iDrive app's menus (phase 3).

## Risks and open questions

- Which networks exist depends on coding and options (CarPlay licence, Miracast, WLAN module). Phase 0 answers it.
- mdev is single-owner: AirPlay must not start while CarPlay video runs, and must hand mdev back.
- iOS changes to AirPlay (FairPlay v2, pairing) may need UxPlay updates; keep the port close to upstream.
- Portrait iPhone mirroring is pillarboxed on 1280 × 480 / 1440 × 540 panels; landscape apps fill more.
- Driver distraction: video must stop while driving (speed lock) and yield to reverse camera and calls.
- AirPlay video casting (YouTube "AirPlay" with an HLS URL, UxPlay `airplay_video.c`) is a different mode that
  needs HLS playback on the head unit; out of scope for the first version.
