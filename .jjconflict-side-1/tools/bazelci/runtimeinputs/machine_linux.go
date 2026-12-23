//go:build linux

package runtimeinputs

import "syscall"

func machine() (string, error) {
	var name syscall.Utsname
	if err := syscall.Uname(&name); err != nil {
		return "", err
	}
	value := make([]byte, 0, len(name.Machine))
	for _, c := range name.Machine {
		if c == 0 {
			break
		}
		value = append(value, byte(c))
	}
	return string(value), nil
}
