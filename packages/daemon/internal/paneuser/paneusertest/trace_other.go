//go:build !linux

package paneusertest

import "errors"

func processStart() (int64, error) {
	return 0, errors.New("a process's start is read from /proc, which only Linux has")
}
