# Troubleshooting

The `curl` commands here send Roadie's token, which the service on a Pi
asks for (`--auth token`). Set it once in your shell:

```bash
AUTH="Authorization: Bearer $(sudo -u roadie roadie token)"
```

A Roadie started by hand without `--auth` asks for no token. There, leave
`-H "$AUTH"` out.

## Board Flashing

**"CIRCUITPY not mounted"**
Make sure you're using a USB data cable, not a charge-only cable. On Linux, ensure the volume auto-mounts (install `udisks2` if needed).

**"No serial port found"**
The board may not have CircuitPython installed yet. The script will fall back to manual bootloader entry. On Linux, make sure your user is in the `dialout` group:
```bash
sudo usermod -a -G dialout $USER
# Log out and back in
```

**"Buffer incorrect size"**
Unplug and re-plug after flashing. The board needs a full USB re-enumeration for the custom HID descriptor in `boot.py` to take effect.

**NeoPixel doesn't glow after flashing**
Connect to the serial REPL to check for errors. Press `Ctrl-C` to interrupt, then `Ctrl-D` to soft-reboot.

**Read-only filesystem errors during flash**
The board's FAT filesystem went read-only (usually from a crash). Unmount, unplug, re-plug, and retry.

## Serial Connection

**"Permission denied" on /dev/ttyACM***
```bash
sudo usermod -a -G dialout $USER
# Log out and back in
```

**screen says "[screen is terminating]" immediately**
The device might be in use by another process (like the roadie server):
```bash
fuser /dev/ttyACM0
```

**REPL shows garbled text**
Make sure you're connecting at 115200 baud (the CircuitPython console default), not the UART baud rate (921600).

## UART Communication

**HID board printing "unknown cmd: 0x.." repeatedly**
The UART RX pin is reading noise. Most common causes:
- GND wire not connected between the boards
- Boards powered from different USB hosts without common ground (e.g., relay on Pi, HID on Mac)
- Jumper wires disconnected or loose

Fix: ensure TX, RX, **and GND** wires are connected. When boards are on different hosts, the GND wire is essential.

Note that an all-zero byte no longer shows up this way: `0x00` is NOOP, which the HID board accepts and ignores, precisely because an undriven line delivers those continuously. So a missing GND can also be *silent* — the symptom is then input that never arrives rather than a noisy console. `make test-hid` is the quicker check either way.

**HID board LED blinks but commands don't work on target**
- Check the serial console for error messages
- Verify the HID board is plugged into the target (not the host)
- Try a REPL test: interrupt `code.py` with Ctrl-C, then manually run `mouse.move(16383, 16383)` to confirm HID works

## Relay Detection

**"HID relay not found: no relay data port found"**
The Go server can't find the relay board's serial port.

On Linux:
```bash
ls /dev/serial/by-id/ | grep Roadie
```

On macOS:
```bash
ioreg -n Roadie-Relay -r -l | grep IOCalloutDevice
```

If no results, the relay board isn't plugged in or isn't running CircuitPython with the correct `boot.py`.

**"N relay boards connected, use --relay to pick one"**
More than one relay board is plugged in. Roadie won't guess, because two instances
sharing one board would interleave their input. List the boards and pin each
instance to one:
```bash
./roadie --list-devices
./roadie --relay A1B2C3D4E5F60001 ...
```

**"relay selector ... is ambiguous"**
The `--relay` substring matches more than one board. Serials from the same batch
share a long prefix — use more characters, or a distinctive suffix such as
`--relay 0002`.

**"no relay board matching ..."**
The `--relay` substring matches nothing. The error lists the connected boards; check
for a typo. Video capture keeps running meanwhile — only HID is unavailable.

## Grid Page

**Typing does nothing on `/grid`**
Keyboard input reaches the panel that holds focus, and the outlined panel shows
which one that is. Move the pointer over a panel to give it focus, then type.
If no panel is outlined, the browser window itself may not be focused — click
the page once.

## Stuck Keys

**Everything types as the wrong character (`1234` comes out as `¡™£¢`)**
A modifier key is held down on the target. Those characters are Option+1234, so
something is holding Option; Shift stuck instead would give `!@#$`.

The viewer releases held keys when it loses focus, so this should not accumulate,
but a target can also latch a modifier on its own side. To clear it, tap that
modifier once on your keyboard with the viewer focused — a press *and* release,
which a bare release cannot substitute for, since a release that does not change
the report is dropped before it reaches the target.

Resetting the HID board also clears it, by re-enumerating the keyboard:
```bash
curl -X POST -H "$AUTH" http://localhost:8080/api/usb/reset
```
That is the heavier option; the modifier tap is instant and does not interrupt
the session.

**iPhone: moving the pointer drags, as if a finger were still down**
iOS has lost the end of a touch (seen after a right-click, and once with no
known cause). Releasing the buttons or clicking again doesn't end it;
re-enumerating the mouse does. Hold **Reset** next to **USB** (or, with the
boards, **HID**) in the viewer's settings panel, or:
```bash
curl -X POST -H "$AUTH" http://localhost:8080/api/usb/reset
```
The phone sees Roadie's devices unplugged and plugged back in (with the Pi as
its USB devices, its audio and network too), and the half-done swipe
finishes. Turning AssistiveTouch off and on, on the phone, also works.

**iPhone: taps land a quarter or half turn away from where they're aimed**
The phone takes itself to be held another way than its screen faces, and
reads the pointer that way. That happens when it is turned without Roadie
(Rotate Screen chosen by hand from AssistiveTouch's menu, or Full Keyboard
Access's Rotate Device, Tab R), or Roadie restarts, while a screen that can't
turn, such as the home screen, is up. Turn it upright with Rotate:
```bash
curl -X POST -H "$AUTH" http://localhost:8080/api/rotate -d '{"to": "portrait"}'
```
Its first click into the menu misses too; Roadie sees that and tries the
other way. If the phone was turned Right or upside down, that doesn't help:
open an app that turns, such as Calculator (⌘Space, type Calculator, Return),
where the screen faces the way the phone thinks it's held and taps line up,
and Rotate there.
See [Turning the screen](connect-a-phone.md#turning-the-screen).

**iPhone: the scroll wheel does nothing**
A turn or two of the wheel doesn't scroll an iPhone: it scrolls only for a
run of notches no more than about 100 ms apart, three or more (see
[`/api/hid/mouse/scroll`](../../API.md#post-apihidmousescroll)). If a longer
run doesn't scroll either, reset Roadie's USB:
```bash
curl -X POST -H "$AUTH" http://localhost:8080/api/usb/reset
```

## Device Reset

**Glitchy HDMI signal (wrong colors, static on first connection)**
Use the Video Reset button in the settings panel, or:
```bash
curl -X POST -H "$AUTH" http://localhost:8080/api/capture/reset
```
This performs a USB unbind/rebind on the capture dongle, forcing HDMI re-negotiation. Requires the capture dongle's udev rule, which `machine-setup` and `make setup` both install.

**No video, and the log repeats "3 consecutive read errors"**
The dongle is stuck: every capture fails as soon as it starts, and the
kernel log (`journalctl -k`) shows `uvcvideo … Non-zero status (-71)`.
Roadie resets the dongle's USB by itself after three such failures in a
row, and logs `resetting its USB device`. If it stays stuck, Roadie tries
again after a minute, then less and less often. The reset above does the
same thing at once.

Each of those log lines ends with the Pi's temperature, CPU clock and load,
and Roadie logs the same reading every 10 minutes (`host: SoC 64.3 °C, CPU
1800 of 1800 MHz, load 0.80`). A clock below its ceiling means the Pi is
throttling. Comparing the two shows whether the failures follow heat.

**HID or relay board unresponsive**
Reset the boards from the settings panel (hold **Reset** next to **HID** or
**Relay**), or:
```bash
curl -X POST -H "$AUTH" http://localhost:8080/api/usb/reset    # reboot the HID board
curl -X POST -H "$AUTH" http://localhost:8080/api/relay/reset   # reset relay board
```

With the Pi as the phone's USB devices there are no boards: the panel shows
one **USB** reset instead, which unplugs and replugs Roadie's keyboard, mouse,
touch, audio and network on the phone together.

**Touch and keyboard stop on their own (Pi as the USB devices)**
A phone that drops USB, for example while installing an eSIM or rebooting,
sometimes tries to reconnect for a few seconds and then gives up, while the
video carries on. Roadie notices when the phone has been off USB for 3
seconds and does the same unplug and replug as the **USB** reset. If the
phone still isn't back it tries again after 30 seconds, a minute, then every
five minutes (logged hourly). A phone that is only asleep is left alone.

```
USB gadget: phone no longer attached (state: not attached)
USB gadget: re-enumerating on fe980000.usb (phone off USB for 3s, state "not attached"; automatic try 1)
USB gadget: phone attached (enumerated)
USB gadget: phone back after 1 automatic re-enumeration(s), 5s off USB
```

**What happened while nobody was looking: the event history**
Roadie keeps a history of what happened to the phone, its video and its
holds in `~/.local/state/roadie/events.jsonl` (the `roadie` user's home on a
Pi), one JSON object a line, kept across restarts and reboots: `usb_drop`
(the phone left USB or reset it on its own), `usb_reconnect_auto`,
`usb_audio_replug`, `usb_reset_manual`, `video_drop` (the capture dongle
stopped giving frames and was reopened, a blackout of a couple of seconds),
`video_reset_auto` (Roadie reset the dongle's USB device itself),
`video_lost` (video gone for over 10 seconds), `video_back`, `hold_start`,
`hold_end` and `roadie_start`. It rotates at 5 MB into `events.jsonl.1`.
For example, today's drops:

```bash
sudo -u roadie jq -r 'select(.kind=="usb_drop") | .t' ~roadie/.local/state/roadie/events.jsonl
```

A Roadie enrolled with a station also reports the phone's state and today's
counts to it every few seconds, for the station's **On air** page. Video
drops are also counted over the last hour and charted there; three or more
in an hour mark the phone as a warning. A good dongle goes days without one,
so frequent drops usually mean a faulty dongle, USB port or cable: swap the
dongle with one from a quiet rig to see whether the drops follow it.

The same report carries the host's own numbers, read every 5 seconds, for
the station to chart: `Memory` (MB in use, total less available), `Swap`
(MB in use, when the host has swap), `Roadie memory` (MB the `roadie`
process holds), `Storage` (GB used on `/`), `Disk writes` (KB/s to every
real disk, for SD card wear) and `Uplink in` and `Uplink out` (KB/s on the
interface of the default route; on a Pi that shares its network with the
phone, that includes the phone's traffic).
They come from `/proc`, `/sys` and `statfs`, so they need no extra
privileges; a host that can't give one, such as a Mac, leaves it out.

**The phone stops using Roadie's microphone and speaker after a drop (Android)**
A phone that resets its USB link on its own sometimes comes back with only
touch, keyboard and mouse, and keeps its own microphone and speaker until a
real unplug. After every reconnect an Android phone normally checks Roadie's
audio within about 3 seconds. Roadie watches for that check, and if it
doesn't come within 10 seconds it unplugs and replugs once, the same as the
**USB** reset. It does that at most once every two minutes.

```
USB gadget: phone attached (enumerated)
USB gadget: re-enumerating on fe980000.usb (phone set up input but not audio within 10s)
USB gadget: phone attached (enumerated)
USB gadget: phone set up audio after the replug
```

**The relay stops responding on its own**
Roadie notices and fixes this without being asked. It pings the relay every
five seconds and waits for the answer, because a board that has stopped
running its loop still accepts everything written to it. After three
unanswered pings it restarts the board's program over its REPL, which takes
about five seconds:

```
HID relay did not answer (3/3): no answer within 2s
HID relay is not answering; restarting its program
HID relay connected: /dev/serial/by-id/usb-Adafruit_Roadie-Relay_...-if02
HID relay is answering again
```

If that fails it re-enumerates the board over USB, and if that fails too it
says so once a minute:

```
HID relay is still not answering after a restart and a USB reset — unplug and replug it
```

That last message means it needs hands. Nothing else does.

**"permission denied" on capture reset**
The udev rule that grants access to USB unbind/rebind is missing. `machine-setup` installs it, and so does `make setup`. You may need to unplug/replug the capture dongle once after installing the rule.

## Reaching the Viewer

**"This site can't be reached" / `ERR_ADDRESS_UNREACHABLE` in one browser,
while another browser and `ping` work**

macOS 15 and later require an app to be granted local network access, and a
browser without it cannot reach anything on the LAN. Nothing arrives at the
server at all, so roadie's logs stay empty and it looks like a network fault.

```
System Settings → Privacy & Security → Local Network → enable the browser
```

If it's already on, turn it off and on again: after a browser update the
setting can look on without working. Then quit the browser fully (`Cmd+Q`,
not just the window) and reopen it.

What distinguishes this from an actual network problem: `route get <pi-ip>`
succeeds and names an interface, `ping` works, and another browser loads the
page — but the server never sees a connection.

## Voice Input

**The microphone button is greyed out**
`getUserMedia` needs a secure context, which plain HTTP over the network is
not. Reaching the viewer at `http://localhost:8080/drive` works; reaching it at
`http://<pi>:8080/drive` does not.

To use it over the network anyway, tell the browser to trust that origin. In
Chrome, go to `chrome://flags` and search for **Insecure origins treated as
secure**. It takes a comma-separated list, and each origin needs its scheme
and port:

```
http://roadie.local:8080,http://10.1.10.105:8080
```

Relaunch when Chrome asks. It then shows an "unsupported command-line flag"
banner on every start, which is expected for this flag and not a fault.

List every address you actually use: the exemption is per-origin, so the
hostname and the IP count as two. A malformed entry, such as a missing `p` in
`http`, is silently useless.

Safari and iOS have no equivalent, so voice input there needs `localhost` or
real HTTPS.

## Video Capture

**"No capture device found"**
Plug in an HDMI-to-USB capture dongle. Roadie will detect it automatically in the background.

**Stream shows black screen**
The target device may not be outputting video: its screen is off or locked, it is powered off, or the HDMI cable is out. The `/health` endpoint shows `"status": "no_signal"` then, and `/drive` says so over the picture. A capture dongle with nothing on its input sends a screen of its own (the UGREEN 15389's says "无信号 No Signal"); Roadie sends a dark frame in its place, in the saved crop's outline, and keeps the crop and the way the target is turned as they were.

**Stream shows wrong resolution or stretched image**
Adjust the capture resolution via the settings panel in `/drive`, or use CLI flags:
```bash
./roadie --width 1280 --height 720
```

**The picture shrinks, or taps land a little off, in a dark app**
Auto-crop trims whatever is black at the frame's edges, so a dark app (or a
restart while one is open) makes the picture look smaller than the screen.
Show something bright to the screen's edges, such as
`https://soundcheck.vibium.dev/white` or a light wallpaper, then press **Save**
under **Crop** in `/drive`'s settings panel (or **Save current crop** on
`/settings`). That chooses **Saved**, and the crop is used from then on,
across restarts; turn the device sideways and save again for landscape.
**Auto** and **Off** keep the saved crops without using them; **Clear**
deletes them. See [`/api/crop`](../../API.md#get-put-post-delete-apicrop).
