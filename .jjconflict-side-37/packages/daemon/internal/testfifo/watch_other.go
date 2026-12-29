//go:build !linux

package testfifo

func (w *Watch) Opened() (bool, error) { return false, ErrUnsupported }

func supported() error { return ErrUnsupported }
