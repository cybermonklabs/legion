//go:build !linux && testhooks

package xidwindowtest

func readXidSoftirqs() xidSoftirqReading { return xidSoftirqReading{} }

func xidReadInterruptTimeCharged() bool { return false }
