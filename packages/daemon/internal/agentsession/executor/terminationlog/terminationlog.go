// Package terminationlog writes an executor's incarnations into its container's termination
// message. The kubelet copies that file into the pod's status when the container ends, and keeps
// it in the pod's final object. A fencer that finds a deleted pod's terminated container naming
// an incarnation on a line of its own may fence that incarnation as pod_deleted, because no
// process of it can still run. An incarnation with no such line cannot be fenced that way.
//
// The executor's pod mode will call Append before each registration. Until then, only the
// command `legion-harness executor write-termination-evidence` calls it.
package terminationlog

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/google/uuid"
)

// Path is where the kubelet mounts a container's termination message unless its pod names
// another path.
const Path = "/dev/termination-log"

// Limit bounds the whole file. When the runtime gives a message for the container, the kubelet
// reports that message, then ": ", then the file. It keeps only the first 12 KiB divided by the
// number of the pod's containers, init and ephemeral containers included. So the file is kept
// whole only while that share holds Limit bytes and any runtime message with its ": ": in a pod of
// 10 containers of all kinds, for example, 202 bytes remain for the runtime's message. Where the
// share is smaller, the kubelet cuts the end of the file. A cut never leaves part of an
// incarnation that reads as a whole one, so it can lose the proof of an incarnation but never
// forge one.
const Limit = 1024

// ErrFull means one more line would pass Limit. The executor must not register the incarnation:
// part of the file could then be missing from the pod's status, and with it the proof that an
// incarnation of this container start has ended. The next container start gets a new, empty file.
var ErrFull = errors.New("terminationlog: the termination message has no room for another incarnation")

// Append writes the incarnation, in its canonical form, as a line of its own at the end of the
// termination message at path, and syncs the file. It returns nil only when the write, the sync
// and the close all succeed. The executor's pod mode will call it before each registration and
// will not register when it fails, so that every registered incarnation has the line that a
// fencer looks for.
//
// It writes a newline before the incarnation as well as after it, so the line stands alone
// whatever the file ends with, and the runtime's message that the kubelet puts before the file
// never joins it. Each incarnation therefore takes 38 bytes, and 26 fit in Limit.
//
// It holds an exclusive flock(2) on the file from the size check to the end of the write and the
// sync, and waits while another writer holds it, so two writers that both use Append cannot both
// take the last room. The lock is advisory: it does not stop a writer that takes none.
//
// It never creates the file: the kubelet makes it before the container starts, so a missing file
// is a missing mount, and a line written anywhere else proves nothing. It refuses a file that is
// not a regular file for the same reason. It never truncates the file, because the lines of
// earlier incarnations of the same container start must stay.
func Append(path string, incarnation uuid.UUID) error {
	return onDisk.append(path, incarnation)
}

type steps struct {
	flock func(fd, how int) error
	write func(*os.File, string) (int, error)
	sync  func(*os.File) error
	close func(*os.File) error
}

var onDisk = steps{flock: syscall.Flock, write: (*os.File).WriteString, sync: (*os.File).Sync, close: (*os.File).Close}

func (s steps) append(path string, incarnation uuid.UUID) (err error) {
	if incarnation == uuid.Nil {
		return errors.New("terminationlog: no incarnation to write")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return fmt.Errorf("terminationlog: open the termination message: %w", err)
	}
	defer func() {
		if cerr := s.close(f); err == nil && cerr != nil {
			err = fmt.Errorf("terminationlog: close the termination message: %w", cerr)
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("terminationlog: stat the termination message: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("terminationlog: the termination message %s is not a regular file", path)
	}
	for {
		err = s.flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("terminationlog: lock the termination message: %w", err)
	}
	if info, err = f.Stat(); err != nil {
		return fmt.Errorf("terminationlog: stat the locked termination message: %w", err)
	}
	line := "\n" + incarnation.String() + "\n"
	if size := info.Size(); size+int64(len(line)) > Limit {
		return fmt.Errorf("%w: %d of %d bytes used", ErrFull, size, Limit)
	}
	if _, err := s.write(f, line); err != nil {
		return fmt.Errorf("terminationlog: write the termination message: %w", err)
	}
	if err := s.sync(f); err != nil {
		return fmt.Errorf("terminationlog: sync the termination message: %w", err)
	}
	return nil
}
