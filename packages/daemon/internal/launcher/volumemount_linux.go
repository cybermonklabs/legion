package launcher

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// volumeMountedAt answers whether a mount point of this namespace is dir, read from
// /proc/self/mountinfo: an actor's issue volume is mounted at VolumeRoot, and until it is, dir is
// only a directory of the image.
func volumeMountedAt(dir string) (bool, error) {
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return false, fmt.Errorf("read this namespace's mounts: %w", err)
	}
	defer file.Close()
	return mountPointIn(file, filepath.Clean(dir))
}

// mountPointIn answers whether dir is a mount point of the mountinfo table.
func mountPointIn(mountinfo io.Reader, dir string) (bool, error) {
	lines := bufio.NewScanner(mountinfo)
	lines.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) >= 5 && unescapeMount(fields[4]) == dir {
			return true, nil
		}
	}
	if err := lines.Err(); err != nil {
		return false, fmt.Errorf("read this namespace's mounts: %w", err)
	}
	return false, nil
}
