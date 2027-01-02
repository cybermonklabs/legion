// Package terminationlog writes an executor's incarnations into its container's termination
// message. The kubelet copies that file into the pod's status when the container ends, and keeps
// it in the pod's final object. A fencer that finds a deleted pod's terminated container naming
// an incarnation on a line of its own may fence that incarnation as pod_deleted, because no
// process of it can still run. An incarnation with no such line cannot be fenced that way.
package terminationlog

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/google/uuid"
)

// Path is where the kubelet mounts a container's termination message unless its pod names
// another path.
const Path = "/dev/termination-log"

// Limit bounds the whole file. The kubelet divides a pod's 12 KiB of termination messages equally
// among all of the pod's containers, init containers included, so in a pod of at most 12
// containers it keeps every byte of a file this size. Which end of a longer file it would keep
// then does not matter.
const Limit = 1024

// ErrFull means one more line would pass Limit. The executor must not register the incarnation:
// part of the file could then be missing from the pod's status, and with it the proof that an
// incarnation of this container start has ended. The next container start gets a new, empty file.
var ErrFull = errors.New("terminationlog: the termination message has no room for another incarnation")

// Append writes the incarnation, in its canonical form, as a line of its own at the end of the
// termination message at path, and syncs the file. An executor in a pod calls it before each
// registration and does not register when it fails, so every registered incarnation has the line
// that a fencer looks for.
//
// It never creates the file: the kubelet makes it before the container starts, so a missing file
// is a missing mount, and a line written anywhere else proves nothing. It refuses a file that is
// not a regular file for the same reason. It never truncates the file, because the lines of
// earlier incarnations of the same container start must stay. If another writer left a last line
// without its newline, Append ends that line first, so its own line still stands alone.
func Append(path string, incarnation uuid.UUID) (err error) {
	if incarnation == uuid.Nil {
		return errors.New("terminationlog: no incarnation to write")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return fmt.Errorf("terminationlog: open the termination message: %w", err)
	}
	defer func() {
		if cerr := f.Close(); err == nil && cerr != nil {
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
	line := incarnation.String() + "\n"
	size := info.Size()
	if size > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, size-1); err != nil {
			return fmt.Errorf("terminationlog: read the termination message's last byte: %w", err)
		}
		if last[0] != '\n' {
			line = "\n" + line
		}
	}
	if size+int64(len(line)) > Limit {
		return fmt.Errorf("%w: %d of %d bytes used", ErrFull, size, Limit)
	}
	if _, err := io.WriteString(f, line); err != nil {
		return fmt.Errorf("terminationlog: write the termination message: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("terminationlog: sync the termination message: %w", err)
	}
	return nil
}
