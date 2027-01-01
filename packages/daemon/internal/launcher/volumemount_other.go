//go:build !linux

package launcher

import (
	"fmt"
	"runtime"
)

// volumeMountedAt cannot read the mounts off Linux: it answers an error, so the actor link answers
// no saved list there.
func volumeMountedAt(dir string) (bool, error) {
	return false, fmt.Errorf("the mounts of %s are read only on Linux, not on %s", dir, runtime.GOOS)
}
