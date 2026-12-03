# How to Install Raspberry Pi OS for Roadie

Step 1 of 2 for a new Roadie. Step 2 is
[Configure Raspberry Pi OS for Roadie](configure-os.md), which runs one
script that does the rest.

## What you need

- Raspberry Pi 4 (2 GB is enough; 4 GB if you'll use its desktop)
- MicroSD card, 32 GB or more. A high-endurance card for a Pi that runs
  around the clock.
- MicroSD card reader
- Official Raspberry Pi USB-C power supply (5.1 V, 3 A)
- Ethernet cable. A phone host shares this connection with the phone, so use
  wired, not Wi-Fi.

## 1. Get Raspberry Pi Imager

Download and install [Raspberry Pi Imager](https://www.raspberrypi.com/software/)
for your computer. These steps are for Imager 2.0 or later, which walks
through **Device**, **OS**, **Storage**, **Customisation** and **Writing**
in order.

## 2. Device

Choose **Raspberry Pi 4**.

## 3. OS

| Pick | When |
|---|---|
| **Raspberry Pi OS Lite (64-bit)**, under *Raspberry Pi OS (other)* | A Pi that hosts a phone, headless. Smaller, less running. |
| **Raspberry Pi OS (64-bit)** | You want a desktop on the Pi, or will run the browser tests (`make test-e2e-pi`) |

Roadie needs the 64-bit OS.

## 4. Storage

Choose the microSD card. Leave **Exclude system drives** on, so your
computer's own disk can't be picked by mistake.

## 5. Customisation

Click **NEXT** after each screen.

- **Hostname**: `roadie`, or numbered when you'll have several:
  `roadie-01`, `roadie-02`… Each Roadie on a network needs its own. It also
  becomes Roadie's name: `http://roadie-01.local:8080`.
- **Localisation**: your time zone and keyboard (optional).
- **User**: any username and a strong password; keep it in a password
  manager. This is the account you log in with and run the set-up script
  as. Roadie itself runs as its own `roadie` account, which the script
  creates.
- **Wi-Fi**: leave blank and use Ethernet, especially on a phone host.
  Fill it in only for a bench Pi with no cable.
- **Remote access**: turn on **SSH**. For more than one Pi, choose
  **public-key authentication** and paste your public key
  ([Make a key for your Roadies](#make-a-key-for-your-roadies));
  password authentication is fine for one.
- **Raspberry Pi Connect**: leave off.

### Make a key for your Roadies

A key used only for your Roadies, made on the computer you log in from.
Give it a passphrase when asked; the comment after `-C` is a label that
ends up on every Pi, so it names the key and its owner rather than an email
address:

```bash
ssh-keygen -t ed25519 -f ~/.ssh/roadie_admin -C "roadie-admin@alex"
```

On a Mac, keep the passphrase in the keychain so you type it once:

```bash
ssh-add --apple-use-keychain ~/.ssh/roadie_admin
```

(On Linux, `ssh-add ~/.ssh/roadie_admin` keeps it for the session.) Tell
SSH to use the key for your Roadies by adding this to `~/.ssh/config`,
with your hostnames' pattern:

```
Host roadie-*.local
    IdentityFile ~/.ssh/roadie_admin
    IdentitiesOnly yes
    AddKeysToAgent yes
    UseKeychain yes
```

(`UseKeychain` is macOS only; leave it out on Linux.) Then copy the public
key, `~/.ssh/roadie_admin.pub`, into Imager; on a Mac,
`pbcopy < ~/.ssh/roadie_admin.pub` puts it on the clipboard. The private
key, `~/.ssh/roadie_admin`, never leaves your computer.

When several people look after the Pis, each makes their own key and
sends you its public half. Imager takes one key; add the others to the Pi's
`~/.ssh/authorized_keys`, one per line, from a computer that can already
log in:

```bash
ssh <username>@roadie-01.local 'cat >> ~/.ssh/authorized_keys' < their_key.pub
```

Removing one person's line then shuts out only them. Turning password logins off on a
running Pi is in [Harden the Pi](harden-the-pi.md#ssh-with-keys-only).

## 6. Write

Check the summary and click **WRITE**, then **I UNDERSTAND, ERASE AND WRITE**.
Allow the admin prompt if one appears. Writing and verifying takes a few
minutes; Imager ejects the card when it's done.

## 7. Boot

Put the card in the Pi, plug in Ethernet, then power it from its own
supply.

Don't connect a phone yet. With the linux-gadget backend, the Pi's USB-C
port (its power input) also becomes the phone's connection, and wiring that
safely comes after set-up:
[Wiring and power](linux-gadget.md#wiring-and-power).

Next: [Configure Raspberry Pi OS for Roadie](configure-os.md).
