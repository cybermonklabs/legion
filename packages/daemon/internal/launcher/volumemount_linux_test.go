package launcher

import (
	"path/filepath"
	"strings"
	"testing"
)

// mountPointIn is true only for a mount point that is the directory itself: a mount beneath it, a
// mount of a name that only begins the same, and the parent's mount are not its mount. An escaped
// point (a space as \040) is read as the kernel wrote it.
func TestAMountPointIsTheDirectoryItself(t *testing.T) {
	t.Parallel()
	table := strings.Join([]string{
		`22 1 0:21 / / rw,relatime - overlay overlay rw`,
		`31 22 259:1 / /legion rw,relatime - ext4 /dev/vdb rw`,
		`32 31 0:40 / /legion/scratch/tmp rw - tmpfs tmpfs rw`,
		`33 22 0:41 / /issue\040volume rw - tmpfs tmpfs rw`,
	}, "\n") + "\n"
	for dir, want := range map[string]bool{
		"/legion": true, "/legion/scratch": false, "/leg": false, "/legion2": false,
		"/issue volume": true, "/": true, "/work": false,
	} {
		got, err := mountPointIn(strings.NewReader(table), dir)
		if err != nil || got != want {
			t.Errorf("mountPointIn(%s) = %t, %v; want %t", dir, got, err, want)
		}
	}
}

// volumeMountedAt reads this namespace's mounts: the root is a mount point, and a directory made
// under the test's temporary directory is not.
func TestVolumeMountedAtReadsThisNamespacesMounts(t *testing.T) {
	t.Parallel()
	if mounted, err := volumeMountedAt("/"); err != nil || !mounted {
		t.Fatalf("volumeMountedAt(/) = %t, %v; want the root mounted", mounted, err)
	}
	dir := filepath.Join(t.TempDir(), "legion")
	if mounted, err := volumeMountedAt(dir); err != nil || mounted {
		t.Fatalf("volumeMountedAt(%s) = %t, %v; want a plain directory not mounted", dir, mounted, err)
	}
}
