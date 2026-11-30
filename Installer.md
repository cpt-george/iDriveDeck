# iDriveDeck Desktop Installer v0.7.19

[Download the installer](https://github.com/inotbarnacle/iDriveDeck/releases/tag/installer-v0.7.19). The macOS app supports Apple silicon and Intel Macs. On Windows, open the x64 folder for Intel or AMD PCs, or the ARM64 folder for Windows on ARM.

## Enable temporary SSH on NBT Evo

1. Park the car, wake iDrive, and connect the computer to the car with a wired ENET adapter.
2. Download the [Bavarian SSH Client](https://ssh.bavarian-aa.uk/) for your computer. Open it and choose **Enable SSH**. Leave the SSH IP field blank for automatic discovery unless you already know the head unit address.
3. Wait for the client to report that SSH is enabled. Keep iDrive awake and the network connected. Temporary SSH ends when the head unit reboots.

## Check compatibility and install

1. Unzip the download and open **ID6Apps Installer**. It opens a page in your browser on the local computer.
2. For NBT Evo, choose the adapter. Leave the head unit IP blank for automatic discovery. Enter the IP in **Connection settings** if you know it or discovery fails. The installer uses the default SSH password.
3. Select the menus you want. Choose MHD+ Suite, Bootmod3 Suite, MG Flasher, or no tuning suite. WarmDeck shows engine oil, coolant, and transmission warm-up progress. xDrive Control is experimental and depends on the DSC controller.
4. Choose **Check compatibility**. Verify the SSH fingerprint for your head unit when prompted. For NBT Evo, the check reports the firmware profile status, display size, and diagnostic gateway. See the [compatibility matrix](https://github.com/inotbarnacle/iDriveDeck/blob/main/source/docs/COMPATIBILITY.md) for the evidence behind each profile.
5. Choose **Install selected menus**. Wait for verification and record the backup path. Restart iDrive while parked, then open the menus under **My Vehicle**.

Display layouts follow Andreas Boehm’s measured RHMI coordinate rules.

## Uninstall

1. Before removing an app, set the vehicle controls to the state you want to keep. Re-enable temporary SSH if iDrive has since rebooted.
2. Open the installer, change **Operation** to **Uninstall**, and select only the menus you want to remove. Choose **Uninstall selected menus**.
3. Record the backup path shown by the installer. Restart iDrive while parked and check **My Vehicle**. Follow the [restore directions](https://github.com/inotbarnacle/iDriveDeck/blob/main/AgentReadMe.md#uninstall) to move the original folder back if needed.

## Head unit choices

Select **NBT Evo** for the standard menus or choose **Install full-screen
apps** to install the independent dashboards together. The full-screen
installer supports 800 × 480, 960 × 480, 1280 × 480, 1440 × 540 and
1920 × 720. It detects the panel and installs the matching layout.
Unverified NBT Evo firmware is available as early beta. Installing backs up
the previous ID6Apps menu set and retires managed menus outside the new
selection. HUD Gauges is retired and excluded. The full-screen installer can
also install full-screen Bootmod3 Suite or MG Flasher instead of MHD+ Suite,
and can add full-screen xDrive Control or HybridDeck.
Full-screen ShiftDeck has a 6,000–8,000 RPM
target picker and a **Speed units** toggle under OPTIONS. The RPM number
updates in 10 RPM steps. Standalone NBT Evo
ShiftDeck has the same RPM range under OPTIONS. Turn the iDrive knob to move
the full-screen highlight and press it to activate the selected control.

On NBT Evo, the optional **DCT temperature** setting is in BoostDeck Settings
and in WarmDeck under OPTIONS. It switches the transmission-temperature source
for both apps and is off by default. The DCT source includes the GS7D36SG
status block recorded on an F82 M4.
If the transmission does not return a usable value, the temperature stays blank.
Use **OPTIONS → Temperature units** in WarmDeck to switch between Celsius and Fahrenheit.

Select **EntryNav2 (early beta)** for native menus and choose 1280 × 480
or the 6.5-inch 800 × 480 layout. Connect over wired ENET and supply the
head unit IP and existing SSH password. The
installer prefers an exact framework match and offers the reference beta
builds for other firmware. Each archive still checks platform, storage,
connector conflicts, and loader dependencies before installing. Previous
managed menus are backed up before replacement.

The W2408C1R, Q2051B1R and C1643D1R test builds passed ARM QEMU plugin-loader
checks. Confirm menu loading and vehicle functions while parked.

## Recovery and updates

If a reset leaves empty iDriveDeck folders, rerun the current installer. It backs up empty managed folders as part of the same transaction. A nonempty folder without a valid manifest needs inspection.

## Back up and roll back (NBT Evo)

The installer copies the head unit's My Vehicle app folders and app settings to your computer before every install and uninstall. Choose **Operation → Back up head unit** to make one at any time; nothing on the head unit changes.

- Backups are saved in `Documents/iDriveDeck Backups/<date>-<time>-<firmware>/` on your computer: `manifest.json` (firmware, framework hashes, display, SHA-256 of every file) and `files/`.
- They cover every folder under `/var/opt/hmi/data/ID5/Plugins`, including other vendors' plug-ins, and the app settings beside it: `gateway-ip.txt`, BoostDeck/ShiftDeck/WarmDeck/LaunchDeck preferences and records, and ID6 Library settings. BMW software, other HMI files and the head unit's coding are not included; roll those back with E-Sys/ISTA and an NCD coding backup.

To roll back, choose **Operation → Restore a backup**, select a backup and confirm. The installer:

1. Checks every file in the backup against its manifest and refuses a backup made on different head-unit software (other framework hashes).
2. Backs up the current state to your computer first, so the restore can be undone with another restore.
3. Stages the backup on the head unit and verifies each upload.
4. Under the install lock, moves the current app folders and settings into the head-unit transaction folder and moves the backup in. Apps installed after the backup are removed this way (kept in that folder). Any failure moves everything back.

Restart iDrive while parked after a restore.

Older installer versions only kept head-unit transaction folders. To use one of those, move its intact original folders back as described in the [restore directions](AgentReadMe.md#uninstall).

Use **My Vehicle → ID6 App Updates** on full-screen ID6 for future signed USB packages. The desktop installer installs v0.7.19.
