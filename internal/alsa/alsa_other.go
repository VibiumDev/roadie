//go:build !linux

package alsa

import (
	"context"
	"errors"
)

func OpenPCM(card int, playback bool, want PCMParams) (PCMStream, error) {
	return nil, errors.New("USB gadget audio needs Linux")
}

// WatchControls needs Linux's ALSA control interface.
func WatchControls(ctx context.Context, card int, changed func(name string)) error {
	return errors.New("ALSA control events need Linux")
}
