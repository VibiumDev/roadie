# How to Configure Raspberry Pi OS for Roadie

Step 2 of 2, after [Install Raspberry Pi OS for Roadie](install-os.md). One
script asks what you are setting up, installs what Roadie needs, builds it,
and sets the Pi up for your hardware.

## 1. Connect

With the username and hostname you gave Imager:

```bash
ssh <username>@roadie-01.local
```

## 2. Get the set-up script

```bash
curl -fsSL https://raw.githubusercontent.com/VibiumDev/roadie/main/setup/machine-setup -o machine-setup
```

## 3. Run it

```bash
bash machine-setup
```

It asks a few questions, shows the plan, and installs when you answer
**Start?**. Nothing changes before that, and Ctrl-C stops it.

```
◆  What will this Roadie drive?
│  ● An Android phone
│  ○ An iPhone
│  ○ A computer  Mac, Windows or Linux
└  ↑/↓ or 1-3, then Enter
```

The arrow keys or a digit move, and Enter takes the highlighted answer.

| Question | What it sets |
|---|---|
| What will this Roadie drive? | `--platform` |
| How does it connect to the phone? | **The Pi's USB-C port** is `--gadget`: the port is the phone's keyboard, mouse, touch, mic, speaker and Ethernet, with no boards. **Two QT Py boards** is `--boards`: the RP2040 relay and HID boards. |
| Name this phone | `--label`, such as "Galaxy S21 #3". The model (`--model`, "Galaxy S21") and short name (`--device-name`, `galaxy_s21_3`) are worked out from it; **Change them** edits both and asks for the OS version. Enter with nothing typed leaves the phone unnamed. |
| Share the Pi's internet with the phone? | No is `--no-network`. Asked for the Pi's USB-C port only. |
| Join a Vibium Station? | Yes asks for the station's address, and whether to record its sessions and accept its admin grants. The enrollment code is asked for when the install is done, since a code lasts 15 minutes; Enter there skips it. See [Join a station](run-roadie.md#join-a-station). |

The plan ends with the same run as one command, for the next Pi or a
script. To try the questions without installing anything, add `--dry-run`.
On a Pi that is already set up, it asks less: the hardware, whether to
rename the phone, the internet sharing and the station.

### Without the questions

Give `--gadget` or `--boards` and nothing is asked:

```bash
bash machine-setup --gadget    # this Pi's USB-C port is the phone's keyboard, mouse,
                               # touch, mic, speaker and Ethernet (no boards)
bash machine-setup --boards    # the RP2040 relay and HID boards
```

The script sets Roadie up for an Android phone. For an iPhone, add
`--platform ios`:

```bash
bash machine-setup --gadget --platform ios
```

To name the phone on a station at the same time, add `--label`, `--model`
and `--device-name`:

```bash
bash machine-setup --gadget --label "Galaxy S21 #3" --model "Galaxy S21" --device-name galaxy_s21_3
```

A station shows these as **Galaxy S21 #3**, then *phone · Android ·
galaxy_s21_3*. The device name is the phone's station address,
`rig/galaxy_s21_3`, so give each phone its own.

Run it as your normal user, not with `sudo`; the script uses `sudo` where
it needs to, and the service it installs runs as its own `roadie` account. A first run takes around
ten minutes, most of it upgrading packages and fetching Go. It reboots at
the end; add `--noreboot` to read the output first.

| Option | Default | |
|---|---|---|
| `--platform OS` | `android` | Target OS: `android`, `ios`, `mac`, `windows`, `linux` |
| `--name NAME` | hostname | Roadie's name on the network and in the browser tab |
| `--port N` | `8080` | HTTP port |
| `--label TEXT` | `phone` | The phone's name for people on a station |
| `--model TEXT` | | The phone's model, shown on a station and told to agents |
| `--device-name NAME` | `phone` | The phone's station address, `rig/NAME`: lowercase letters, digits, `_` or `-`, starting with a letter |
| `--os-version V` | | The version the phone runs, shown on a station and told to agents |
| `--no-network` | | `--gadget`: don't share this Pi's Ethernet with the phone |
| `--dev` | | Also install the test tooling (`make setup`: browser, X server, VNC) |
| `--dir PATH` | `~/Projects/roadie` | Where the checkout lives |
| `--branch NAME` | `main` | Branch to check out |
| `--no-upgrade` | | Skip `apt-get upgrade` |
| `--noreboot` | | Never reboot |
| `--dry-run` | | Print what it would do; change nothing |

To try a branch, put its name in the URL instead of `main` and pass
`--branch` with the same name.

## What the script does

Every run, both kinds:

- Upgrades installed packages (skip with `--no-upgrade`).
- Installs packages: `git`, `make`, `build-essential`, `golang-go`,
  `ca-certificates`, `curl`, `python3`, `python3-venv`, `v4l-utils`,
  `alsa-utils`. Go fetches the exact toolchain
  `go.mod` names (checksum-verified) on the first build.
- Clones Roadie into `~/Projects/roadie`, or fast-forwards it to the latest
  `main`; a checkout with local changes is left alone. Builds it.
- Creates the `roadie` group and the `roadie` account the service runs as
  (home `/var/lib/roadie`, no login). If you have a `~/.config/roadie`
  from running Roadie as yourself, its files are copied there once, so an
  enrolled rig stays enrolled. Adds you to `roadie`, `audio`, `video`,
  `dialout` and `plugdev`.
- Installs the capture dongle's udev rule (for `POST /api/capture/reset`).
- Writes `/etc/default/roadie` with your options, the first time only:
  ```bash
  ROADIE_ARGS="--hid-backend linux-gadget --platform android --name roadie-01 --port 8080 --auth token"
  ```
  After that it keeps the file, apart from `--hid-backend`, which follows
  `--gadget` or `--boards`, and `--label`, `--model`, `--device-name` and
  `--os-version` when you give them, which replace their earlier values.
  So when a Pi moves to another phone, run the script again with the new
  phone's names, or use `sudo roadie device`
  ([The device's details](run-roadie.md#the-devices-details)).
- Restarts Roadie if it was running.

`--gadget` also:

- Installs `dnsmasq-base` and `nftables`.
- Runs `gadget/install`, which puts the USB-C port in peripheral mode, brings
  up the composite USB gadget at boot, provides DHCP/DNS/NAT for the phone,
  and installs `roadie.service`. Details:
  [Drive a Phone from a Raspberry Pi 4](linux-gadget.md#install).

`--boards` also:

- Installs the HID board's udev rule and the board tooling (`.venv` with
  `circup`) used to flash the boards.
- Installs `roadie` into `/usr/local/bin` and enables `roadie.service`.

Nothing else is touched: not NetworkManager, eth0, Wi-Fi or SSH.

## 4. Check it

After the reboot, SSH back in:

```bash
systemctl status roadie        # active (running)
roadie-gadget check            # --gadget: everything green
sudo -u roadie roadie token    # the token /login asks for
```

Then open `http://roadie-01.local:8080/drive`. To start, stop or restart
Roadie, read its log, or change its flags, see
[How to Run Roadie](run-roadie.md).

## 5. Next

- `--gadget`: run `sudo poweroff` and unplug the Pi. Then power it through a
  USB-C splitter and wire the phone —
  [Wiring and power](linux-gadget.md#wiring-and-power) — then work through
  the [hardware checklist](linux-gadget.md#hardware-validation-checklist).
  An iPhone also needs AssistiveTouch on:
  [Connect a Phone](connect-a-phone.md#iphone).
- `--boards`: [flash the boards](flash-boards.md) and
  [connect the phone](connect-a-phone.md).
- Either way: [Harden the Pi](harden-the-pi.md) closes what the script
  leaves open on purpose, SSH passwords first.

## Switching between boards and gadget

A Pi set up either way can switch, once the gadget is installed
(`--gadget`, or `sudo ~/Projects/roadie/gadget/install` later):

```bash
roadie-mode                  # current mode
sudo roadie-mode boards      # or: sudo roadie-mode gadget
```

Recable the phone's hub to match; see
[Switching backends](linux-gadget.md#switching-backends).

## Updating

Pull, then run the script again, with the same options, or with none to be
asked:

```bash
git -C ~/Projects/roadie pull --ff-only
bash ~/Projects/roadie/setup/machine-setup --gadget
```

Run from the checkout, the script builds what is checked out and does not
pull. It rebuilds and restarts Roadie without rebooting (unless the system
asks for a reboot), and keeps your settings in `/etc/default/roadie` and
`/etc/roadie`.

## Undoing it

`--gadget`: `sudo ~/Projects/roadie/gadget/uninstall` (see
[Uninstall and rollback](linux-gadget.md#uninstall-and-rollback)).
`--boards`: `sudo systemctl disable --now roadie` and
`sudo rm /etc/systemd/system/roadie.service`.
