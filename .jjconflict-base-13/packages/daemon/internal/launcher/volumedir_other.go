//go:build !linux

package launcher

import (
	"fmt"
	"os"
	"runtime"
)

func openVolumeDir(path string) (*dirHandle, error) {
	return nil, volumeOpensNeedLinux(path)
}

func (d *dirHandle) open(name string) (*dirHandle, error) {
	return nil, volumeOpensNeedLinux(name)
}

func rootOverDescriptor(*os.File) (*os.Root, error) {
	return nil, volumeOpensNeedLinux("a descriptor")
}

func removeEntryAt(*os.File, string, []byte) error {
	return volumeOpensNeedLinux("a removal through a descriptor")
}

func volumeOpensNeedLinux(what string) error {
	return fmt.Errorf("launcher: opening %s as the cache trimmer does needs Linux, and this binary is built for %s", what, runtime.GOOS)
}
