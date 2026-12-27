package filetool

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

type fileChange struct {
	target
	before fileState
	mode   fileState
	text   string
	remove bool
	temp   string
	whole  bool
	marker string
}

func (c *fileChange) stage(root *os.Root) error {
	if c.remove {
		return nil
	}
	if c.before.info != nil {
		f, state, err := openRegular(c.target, os.O_WRONLY, true)
		if err != nil {
			return err
		}
		_ = f.Close()
		if !os.SameFile(c.before.info, state.info) {
			return fmt.Errorf("%q changed while preparing the write; read it again", c.name)
		}
	}
	mode := os.FileMode(0o644)
	if c.mode.info != nil {
		mode = 0o600
	}
	c.temp = filepath.Join(c.dir.ref, ".legion-file-"+stageToken())
	f, err := os.OpenFile(c.temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		c.temp = ""
		return fmt.Errorf("cannot create a file in %q (%v); safely replacing %q needs a staging file there", filepath.Dir(c.name), pathCause(err), c.name)
	}
	defer f.Close()
	if c.marker, err = trackStage(root, c.dir, c.temp, f); err != nil {
		return err
	}
	if _, err := f.WriteString(c.text); err != nil {
		return err
	}
	if c.mode.info != nil {
		var st unix.Stat_t
		if err := unix.Fstat(int(f.Fd()), &st); err != nil {
			return err
		}
		if st.Uid != c.mode.stat.Uid || st.Gid != c.mode.stat.Gid {
			if err := f.Chown(int(c.mode.stat.Uid), int(c.mode.stat.Gid)); err != nil {
				return fmt.Errorf("%q is owned by uid %d gid %d; the tool user cannot give a new file that owner (%v)", c.name, c.mode.stat.Uid, c.mode.stat.Gid, pathCause(err))
			}
		}
		if err := f.Chmod(c.mode.info.Mode()); err != nil {
			return fmt.Errorf("preserve mode: %w", err)
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

func (c *fileChange) cleanup(root *os.Root) {
	if c.temp != "" {
		_ = os.Remove(c.temp)
	}
	if c.marker != "" {
		_ = root.Remove(c.marker)
	}
}

func (c *fileChange) publish() (bool, error) {
	now, _, err := snapshot(c.target, false)
	if err != nil {
		return false, err
	}
	if !c.before.matches(now) {
		return false, fmt.Errorf("%q changed while preparing the write; read it again", c.name)
	}
	var dir unix.Stat_t
	err = unix.Stat(filepath.Dir(c.name), &dir)
	if err != nil || c.dir.id != (inode{uint64(dir.Dev), uint64(dir.Ino)}) {
		return false, fmt.Errorf("the directory of %q changed while preparing the write; read the file again", c.name)
	}
	if c.linked {
		if resolved, err := filepath.EvalSymlinks(c.authored); err != nil || resolved != c.name {
			return false, fmt.Errorf("symbolic link %q changed while preparing the write; read it again", c.authored)
		}
	}
	switch {
	case c.remove:
		err = os.Remove(c.path())
	case c.before.info == nil:
		var linked bool
		linked, err = createNew(c.temp, int(c.dir.f.Fd()), c.base)
		if linked && unix.Unlink(c.temp) != nil {
			c.marker = ""
		}
	default:
		err = os.Rename(c.temp, c.path())
	}
	if err != nil {
		return false, err
	}
	c.temp = ""
	return true, c.dir.f.Sync()
}

func createNew(temp string, dir int, base string) (linked bool, err error) {
	err = unix.Renameat2(unix.AT_FDCWD, temp, dir, base, unix.RENAME_NOREPLACE)
	if !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.EOPNOTSUPP) {
		return false, err
	}
	if linkErr := unix.Linkat(unix.AT_FDCWD, temp, dir, base, 0); linkErr != nil {
		if errors.Is(linkErr, unix.EEXIST) {
			return false, linkErr
		}
		return false, fmt.Errorf("cannot create it without the risk of replacing another file: neither renameat2(RENAME_NOREPLACE) (%v) nor link (%v) works here; create the file with a shell command instead", err, linkErr)
	}
	return true, nil
}

func (rev revisions) publishChanges(changes []fileChange) error {
	root := rev.stages
	defer func() {
		for i := range changes {
			changes[i].cleanup(root)
		}
		for _, c := range changes {
			_ = root.Remove(stageDirectory(c.dir))
		}
	}()
	for i := range changes {
		c := &changes[i]
		if err := c.stage(root); err != nil {
			return fmt.Errorf("%q: %w (no files changed)", c.name, err)
		}
	}
	var changed []string
	for i := range changes {
		c := &changes[i]
		done, err := c.publish()
		if done {
			changed = append(changed, fmt.Sprintf("%q", c.name))
		}
		if err != nil {
			if len(changed) == 0 {
				return fmt.Errorf("%q: %w (no files changed)", c.name, err)
			}
			return fmt.Errorf("%q: %w (files already changed: %s)", c.name, err, strings.Join(changed, ", "))
		}
	}
	for _, c := range changes {
		kind := changedDelta
		var sum [sha256.Size]byte
		if c.remove {
			kind = changedDeleted
		} else {
			if c.whole {
				kind = changedWhole
			}
			h := sha256.New()
			_, _ = io.WriteString(h, c.text)
			h.Sum(sum[:0])
		}
		if err := rev.save(c.name, sum, kind); err != nil {
			return fmt.Errorf("cannot record what changed; read again before editing (files already changed: %s): %w", strings.Join(changed, ", "), err)
		}
	}
	return nil
}
