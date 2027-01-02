// Package rows reads the files in which agent programs keep their conversations: one JSON value on each
// line, and each new one at the end.
package rows

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"slices"
	"sync"

	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

// Read gives visit each line of the file from the byte from on, until visit returns false, and returns
// the byte after the last line that it read. It leaves out a line that has none of marks, and one that
// is no JSON of this kind. A line without its end is for the next call.
func Read[Row any](path string, from int64, marks []string, visit func(Row) bool) (int64, error) {
	file, err := rolefile.OpenFile(path, unix.O_RDONLY, 0)
	if err != nil {
		return from, err
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Seek(from, io.SeekStart); err != nil {
		return from, err
	}
	return Scan(file, from, marks, visit)
}

// Scan is Read of the lines that reader gives, which begin at the byte from of the conversation.
func Scan[Row any](reader io.Reader, from int64, marks []string, visit func(Row) bool) (int64, error) {
	lines := bufio.NewReaderSize(reader, 1<<16)
	for {
		line, err := lines.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return from, nil
		}
		if err != nil {
			return from, err
		}
		from += int64(len(line))
		if !slices.ContainsFunc(marks, func(mark string) bool { return bytes.Contains(line, []byte(mark)) }) {
			continue
		}
		var row Row
		if json.Unmarshal(line, &row) == nil && !visit(row) {
			return from, nil
		}
	}
}

// Disk puts the messages of a conversation onto the disk, so that a hard end of the machine takes none of which the
// launcher said that it is saved. Sync is the function Sync, except in a test.
type Disk struct {
	Sync func(path string) error

	mu   sync.Mutex
	kept map[string]bool
}

// Keep syncs the file in which a reader found this message, once for all messages that were in it then.
func (d *Disk) Keep(path, message string, there iter.Seq[string]) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.kept[message] {
		return nil
	}
	if err := d.Sync(path); err != nil {
		return err
	}
	if d.kept == nil {
		d.kept = make(map[string]bool)
	}
	for each := range there {
		d.kept[each] = true
	}
	return nil
}

func Sync(path string) error {
	file, err := rolefile.OpenFile(path, unix.O_RDONLY, 0)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}
