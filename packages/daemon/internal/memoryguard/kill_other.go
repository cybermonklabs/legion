//go:build !linux

package memoryguard

func defaultSignal() Signaler { return nil }
