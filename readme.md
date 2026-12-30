<img alt="" src="docs/icon/icon.svg" width="96">

# MeshCentral Client

A native desktop app and command-line tool for [MeshCentral](https://github.com/MeshCentral-org/MeshCentral). Open shells, files, remote desktops and port forwards on the devices of a MeshCentral server, from Linux, Windows or macOS.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark.png">
  <img alt="MeshCentral Client showing grouped devices and SSH, RDP, and HTTPS routes" src="docs/screenshots/light.png" width="1200">
</picture>

MeshCentral's web UI works well for one device at a time. This client is for work that needs more: several devices open side by side, a real terminal, a device's web interface or SSH port on your own machine, and file transfers in scripts. It grew out of maintaining Linux edge devices in the field.

## Features

The app and the CLI do the same things, except where noted, and share profiles and credentials.

- **Devices:** search online and offline devices, see who else has a session open, and read hardware, network and security details. The app also edits device and group notes.
- **Shell:** bash, cmd or PowerShell.
- **Remote desktop** (app only): keyboard, mouse, clipboard sync, display selection and fullscreen.
- **Files:** browse, upload, download, move, copy and delete. The app also edits text files in place.
- **Port forwarding:** TCP and UDP, to the device or any host it can reach. The app opens the matching browser, SSH, RDP or other client for you.
- **SSH:** with your own OpenSSH client, including as a `ProxyCommand` for VS Code Remote-SSH. Also reaches devices without an agent, through the server.
- **Management:** wake, sleep, restart or power off, run a command as root/SYSTEM or as the logged-in user, and add new devices.
- **User consent:** ask the device's user before connecting. For remote desktop, also show a privacy bar and lock the screen afterwards.
- **Sign-in:** several servers, two-factor authentication and single sign-on, with secrets in the OS keyring and an optional app password.

<table>
<tr>
<td width="50%"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark-shell.png"><img alt="Shell tab with a sample Linux session" src="docs/screenshots/light-shell.png" width="100%"></picture></td>
<td width="50%"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark-files.png"><img alt="Files tab listing folders and files with sizes and dates" src="docs/screenshots/light-files.png" width="100%"></picture></td>
</tr>
<tr>
<td width="50%"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark-desktop.png"><img alt="Desktop tab showing a remote screen with its toolbar" src="docs/screenshots/light-desktop.png" width="100%"></picture></td>
<td width="50%"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark-details.png"><img alt="Details tab with a device's general, security, system and agent sections" src="docs/screenshots/light-details.png" width="100%"></picture></td>
</tr>
</table>

## Install

Download the package for your system from [Releases](https://github.com/smartekIT/mesh-central-client-go/releases). Each one includes the app and the `mcc` CLI, which is also available on its own.

- **Linux:** `.AppImage` for amd64 and arm64, needs glibc 2.39+ (Ubuntu 24.04, Debian 13 or newer). `chmod +x` and run. Updates through Gear Lever or AppImageUpdate.
- **Windows:** `.msi` for amd64 and arm64, no admin rights needed. A portable `.zip` is also available.
- **macOS 15+:** `.dmg` for Apple silicon and Intel. The app is not notarized; on first launch, allow it under **System Settings**, **Privacy & Security**, **Open Anyway**.

The Windows installer puts `mcc` in `PATH`. Elsewhere, use **Settings**, **System integration**, **Install mcc in PATH**.

## Get started

On first start, both the app and `mcc` ask for your server's address and login. If you sign in through OIDC, SAML, Azure, Google or similar, choose single sign-on; see [Single sign-on](docs/guide.md#single-sign-on).

In the app, double-click a device for a shell, right-click it for more actions, or press Ctrl+K (Cmd+K on macOS) to search devices and actions.

In a terminal:

```bash
mcc ls                                      # List online devices
mcc search                                  # Find a device and print its node ID
mcc shell -i <nodeid>
mcc ssh -i <nodeid>
mcc route -L 8080:127.0.0.1:80 -i <nodeid>  # Local port 8080 to port 80 on the device
mcc files get -i <nodeid> /etc/hosts .
```

Leave out `-i` to pick the device from a list.

The [guide](docs/guide.md) covers the rest: every app feature and CLI command, UDP routes, SSH config, links from the web UI, and sign-in.

## Build

```bash
make build        # mcc, pure Go
make gui          # mcc-gui, needs Qt 6 (qt6-qtbase-devel / qt6-base-dev) and a C++ compiler
make gui-test     # GUI tests on Qt's offscreen platform
make release      # CLI binaries and Linux, Windows, macOS packages, built in Podman
```

`make gui-linux`, `gui-windows` and `gui-macos` build one platform. `make gui-readme-shots` regenerates the screenshots, from a dummy server with fictional devices. `make gui-bench` and `make gui-soak` measure CPU and memory on Linux.

## License

Apache License 2.0; see [LICENSE](LICENSE). Started as a fork of [SoarinFerret/mcc](https://github.com/SoarinFerret/mcc). The project was under the MIT license up to v1.16.0, and the parts written by others until then stay under it; see [LICENSE-MIT](LICENSE-MIT).

Icons from [Font Awesome Free](https://fontawesome.com) by Fonticons, Inc., licensed under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/). The [app icon](docs/icon) is a redrawing of MeshCentral's own, two servers with a globe on a cloud. Its servers and globe are Font Awesome's too, combined and recolored; the name in its logo is set in [Montserrat](https://github.com/JulietaUla/Montserrat) (OFL 1.1).
