package fromfile

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

// conversationsDir holds one file for each conversation, in the state directory of the role. Its name is Legion's ID of
// the conversation, and it holds the program's own ID.
const conversationsDir = "legion-conversations"

// maxLine bounds one line of the program, as acpclient does.
const maxLine = 10 << 20

// ids are the two IDs of each conversation. Legion, Envoy and Dispatch know a conversation by a UUID of Legion's own,
// because Dispatch takes no other and two pods can run programs that give the same ID. The program knows it by the ID
// that it gave.
type ids struct {
	directory string
	mu        sync.Mutex
	theirs    map[string]string
	ours      map[string]string
}

func readIDs(directory string) (*ids, error) {
	read := &ids{directory: directory, theirs: map[string]string{}, ours: map[string]string{}}
	entries, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read the conversations of the role: %w", err)
	}
	for _, entry := range entries {
		ours := entry.Name()
		if uuid.Validate(ours) != nil {
			continue
		}
		content, err := os.ReadFile(filepath.Join(directory, ours))
		if err != nil {
			return nil, fmt.Errorf("read the conversation %s of the role: %w", ours, err)
		}
		if theirs := strings.TrimSpace(string(content)); theirs != "" {
			read.theirs[ours], read.ours[theirs] = theirs, ours
		}
	}
	return read, nil
}

func (i *ids) program(ours string) (string, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	theirs, known := i.theirs[ours]
	return theirs, known
}

// legion gives Legion's ID of the program's conversation, and saves a new one before anybody hears of it.
func (i *ids) legion(theirs string) (string, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if ours, known := i.ours[theirs]; known {
		return ours, nil
	}
	ours := uuid.NewString()
	if err := save(i.directory, ours, theirs); err != nil {
		return "", fmt.Errorf("save the ID of the conversation %s: %w", theirs, err)
	}
	i.theirs[ours], i.ours[theirs] = theirs, ours
	return ours, nil
}

func save(directory, name, content string) error {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	written := filepath.Join(directory, name+".new")
	file, err := os.OpenFile(written, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(content)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(written, filepath.Join(directory, name))
}

type translated struct {
	agentrun.Process
	ids     *ids
	lines   *bufio.Scanner
	read    []byte
	writing sync.Mutex
	written []byte
}

// Translate puts Legion's ID of a conversation where the program writes its own, and the program's where Legion writes
// one.
func (p *Program) Translate(process agentrun.Process) agentrun.Process {
	lines := bufio.NewScanner(process)
	lines.Buffer(make([]byte, 0, 64<<10), maxLine)
	return &translated{Process: process, ids: p.ids, lines: lines}
}

func (t *translated) Read(into []byte) (int, error) {
	for len(t.read) == 0 {
		if !t.lines.Scan() {
			if err := t.lines.Err(); err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		line, err := renamed(t.lines.Bytes(), t.ids.legion)
		if err != nil {
			return 0, err
		}
		t.read = append(slices.Clone(line), '\n')
	}
	n := copy(into, t.read)
	t.read = t.read[n:]
	return n, nil
}

func (t *translated) Write(from []byte) (int, error) {
	t.writing.Lock()
	defer t.writing.Unlock()
	t.written = append(t.written, from...)
	for {
		end := bytes.IndexByte(t.written, '\n')
		if end < 0 {
			return len(from), nil
		}
		line, err := renamed(t.written[:end], func(ours string) (string, error) {
			if theirs, known := t.ids.program(ours); known {
				return theirs, nil
			}
			return ours, nil
		})
		if err != nil {
			return 0, err
		}
		_, err = t.Process.Write(append(slices.Clone(line), '\n'))
		t.written = t.written[end+1:]
		if err != nil {
			return 0, err
		}
	}
}

// renamed gives the line of ACP with the ID of its conversation replaced by what to gives. A line that names no
// conversation stays as it is.
func renamed(line []byte, to func(string) (string, error)) ([]byte, error) {
	var message map[string]json.RawMessage
	if json.Unmarshal(line, &message) != nil {
		return line, nil
	}
	changed := false
	for _, key := range []string{"params", "result"} {
		var body map[string]json.RawMessage
		var id string
		if json.Unmarshal(message[key], &body) != nil || json.Unmarshal(body["sessionId"], &id) != nil || id == "" {
			continue
		}
		other, err := to(id)
		if err != nil {
			return nil, err
		}
		if body["sessionId"], err = json.Marshal(other); err != nil {
			return nil, err
		}
		if message[key], err = json.Marshal(body); err != nil {
			return nil, err
		}
		changed = true
	}
	if !changed {
		return line, nil
	}
	return json.Marshal(message)
}
