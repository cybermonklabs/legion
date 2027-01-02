//go:build !linux && !darwin

package stream

import (
	"fmt"
	"runtime"
)

func socketPeerPID(int) (int, error) {
	return 0, fmt.Errorf("%s cannot verify Unix socket peer process IDs", runtime.GOOS)
}
