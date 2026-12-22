//go:build linux || darwin

package rolefile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Where the system refuses the flag that keeps a rename off a taken name, as gVisor's gofer answers
// EINVAL, the rename still takes only a free name. The last row is a refusal Go reads as
// errors.ErrUnsupported and that is none of Linux's numbers, as darwin's EOPNOTSUPP is none.
func TestARenameWhoseFlagIsRefusedTakesOnlyAFreeName(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		name string
		err  error
	}{
		{"EINVAL", unix.EINVAL},
		{"ENOSYS", unix.ENOSYS},
		{"ENOTSUP", unix.ENOTSUP},
		{"EOPNOTSUPP", unix.EOPNOTSUPP},
		{"unsupported", fmt.Errorf("the flag: %w", errors.ErrUnsupported)},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			requireTakesOnlyAFreeName(t, func(dirfd int, from, to string) error {
				return renameNoReplace(dirfd, from, to, func(int, string, string) error { return refusal.err })
			})
		})
	}
}

// Any other error of the first attempt is answered as it is, and the rename is not tried again.
func TestARenameWhoseFirstAttemptFailsOtherwiseIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	from := write(t, filepath.Join(dir, "from"), []byte("moved\n"))
	to := filepath.Join(dir, "to")
	err := renameNoReplace(unix.AT_FDCWD, from, to, func(int, string, string) error { return unix.EACCES })
	if !errors.Is(err, unix.EACCES) {
		t.Errorf("the rename answered %v, want the first attempt's EACCES", err)
	}
	if _, err := os.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the rename was tried again and made %s: %v", to, err)
	}
}
