// Package rows reads the files in which agent programs keep their conversations: one JSON value on each
// line, and each new one at the end.
package rows

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"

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
	reader := bufio.NewReaderSize(file, 1<<16)
	for {
		line, err := reader.ReadBytes('\n')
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
