//go:build !linux

package volumestat

import (
	"fmt"
	"runtime"
)

// The trimmer must not read an unsupported platform as an empty volume.
func Read(path string) (Reading, error) {
	return Reading{}, fmt.Errorf("reading the volume at %s needs Linux, and this binary is built for %s", path, runtime.GOOS)
}
