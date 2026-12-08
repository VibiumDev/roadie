//go:build linux

package alsa

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The control interface's event stream (include/uapi/sound/asound.h): after
// SUBSCRIBE_EVENTS, each read returns struct snd_ctl_event records, one per
// control that changed.
const (
	ctlIoctlSubscribeEvents = 0xC0045516 // _IOWR('U', 0x16, int)
	ctlEventElem            = 0          // SNDRV_CTL_EVENT_ELEM
	ctlEventMaskValue       = 1 << 0     // SNDRV_CTL_EVENT_MASK_VALUE
	ctlEventMaskRemove      = ^uint32(0) // SNDRV_CTL_EVENT_MASK_REMOVE
	ctlElemNameLen          = 44
	// type, then the elem union: mask, then snd_ctl_elem_id (numid, iface,
	// device, subdevice, name[44], index).
	ctlEventSize   = 4 + 4 + 4*4 + ctlElemNameLen + 4
	ctlEventNameAt = 4 + 4 + 4*4
)

// WatchControls calls changed with a control's name each time the card's
// control changes value, until ctx ends or the card goes away. The USB gadget
// audio card's "Playback Rate" and "Capture Rate" change when the phone opens
// or closes a stream, even for the brief check Android makes when it sets up
// a USB audio device, so this sees what polling would miss.
func WatchControls(ctx context.Context, card int, changed func(name string)) error {
	fd, err := unix.Open(fmt.Sprintf("/dev/snd/controlC%d", card), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	on := int32(1)
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), ctlIoctlSubscribeEvents, uintptr(unsafe.Pointer(&on))); e != 0 {
		return fmt.Errorf("subscribe to control events: %w", e)
	}
	buf := make([]byte, ctlEventSize*16)
	for ctx.Err() == nil {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, 500); err != nil && err != unix.EINTR {
			return err
		}
		if fds[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return fmt.Errorf("control device closed")
		}
		if fds[0].Revents&unix.POLLIN == 0 {
			continue
		}
		n, err := unix.Read(fd, buf)
		if err == unix.EAGAIN || err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		for _, name := range ctlEventNames(buf[:n]) {
			changed(name)
		}
	}
	return nil
}

// ctlEventNames returns the names of the controls whose value changed in a
// buffer of snd_ctl_event records.
func ctlEventNames(b []byte) []string {
	var names []string
	for ; len(b) >= ctlEventSize; b = b[ctlEventSize:] {
		if binary.LittleEndian.Uint32(b) != ctlEventElem {
			continue
		}
		mask := binary.LittleEndian.Uint32(b[4:])
		if mask == ctlEventMaskRemove || mask&ctlEventMaskValue == 0 {
			continue
		}
		name := b[ctlEventNameAt : ctlEventNameAt+ctlElemNameLen]
		if i := bytes.IndexByte(name, 0); i >= 0 {
			name = name[:i]
		}
		names = append(names, string(name))
	}
	return names
}
