package paneuser

import (
	"crypto/rand"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

type Modes struct {
	group    int
	paneUser bool
}

func ModesFor(account Account) Modes {
	if account == (Account{}) {
		return Modes{}
	}
	return Modes{group: account.GID, paneUser: true}
}

func (m Modes) Group() int {
	if !m.paneUser {
		return -1
	}
	return m.group
}

func (m Modes) File() fs.FileMode {
	if !m.paneUser {
		return 0o600
	}
	return 0o640
}

const DirMode = 0o750 | fs.ModeSetgid

func (m Modes) Dir() fs.FileMode {
	if !m.paneUser {
		return 0o700
	}
	return DirMode
}

func (m Modes) SharedDir() fs.FileMode {
	if !m.paneUser {
		return 0o700
	}
	return 0o770 | fs.ModeSetgid
}

func (m Modes) SharedFile() fs.FileMode {
	if !m.paneUser {
		return 0o600
	}
	return 0o660
}

func (m Modes) Root() fs.FileMode {
	if !m.paneUser {
		return 0o700
	}
	return 0o710
}

func (m Modes) Program() fs.FileMode {
	if !m.paneUser {
		return 0o700
	}
	return 0o750
}

func (m Modes) Socket() fs.FileMode {
	if !m.paneUser {
		return 0o600
	}
	return 0o660
}

func (m Modes) Apply(path string, mode fs.FileMode) error {
	if !m.paneUser {
		return nil
	}
	return applyNoFollow(path, m.group, mode)
}

func (m Modes) MakeDir(path string, mode fs.FileMode) error {
	if m.paneUser {
		return makeAndApplyDirNoFollow(path, m.group, mode)
	}
	if err := os.MkdirAll(path, mode); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func (m Modes) MakeDirForPaneUser(path string, mode fs.FileMode) error {
	if m.paneUser {
		return m.MakeDir(path, mode)
	}
	return m.MakeDirIfMissing(path, mode)
}

func (m Modes) MakeDirIfMissing(path string, mode fs.FileMode) error {
	if m.paneUser {
		return makeDirIfMissingNoFollow(path, m.group, mode)
	}
	return os.MkdirAll(path, mode)
}

func (m Modes) WriteFile(path string, mode fs.FileMode, content string) error {
	return m.replaceFile(path, heldWhileOpen(mode), func(file *os.File) error {
		if _, err := file.WriteString(content); err != nil {
			return err
		}
		if atSync != nil {
			atSync(path)
		}
		if err := file.Sync(); err != nil {
			return err
		}
		if m.paneUser {
			if err := file.Chown(-1, m.group); err != nil {
				return fmt.Errorf("give %s to group %d: %w", path, m.group, err)
			}
		}
		if err := file.Chmod(mode); err != nil {
			return fmt.Errorf("set the mode of %s to %04o: %w", path, mode, err)
		}
		return nil
	})
}

var atSync func(path string)

func heldWhileOpen(mode fs.FileMode) sync.Locker {
	if mode&0o111 != 0 {
		return syscall.ForkLock.RLocker()
	}
	return holdsNothing{}
}

type holdsNothing struct{}

func (holdsNothing) Lock()   {}
func (holdsNothing) Unlock() {}

func (m Modes) replaceFile(path string, held sync.Locker, write func(*os.File) error) error {
	if m.paneUser {
		return replaceNoFollow(path, held, write)
	}
	temporary := filepath.Join(filepath.Dir(path), temporaryName(filepath.Base(path)))
	made, err := fill(held, func() (*os.File, error) {
		return os.OpenFile(temporary, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	}, write)
	if !made {
		return err
	}
	if err == nil {
		err = os.Rename(temporary, path)
	}
	if err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

func fill(held sync.Locker, open func() (*os.File, error), write func(*os.File) error) (bool, error) {
	held.Lock()
	defer held.Unlock()
	file, err := open()
	if err != nil {
		return false, err
	}
	err = write(file)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return true, err
}

func temporaryName(name string) string { return "." + name + "." + rand.Text() }
