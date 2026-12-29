//go:build !linux

package memoryguard

import (
	"fmt"
	"runtime"
)

func watchModified(string) (*fileWatch, error) {
	return nil, fmt.Errorf("no file-modified event is read on %s", runtime.GOOS)
}
