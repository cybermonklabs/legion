package acphub

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/legionacp"
)

const (
	head = `{"jsonrpc":"2.0","method":"session/update","params":`
	tail = "}\n"
)

type lines struct {
	file *os.File
	ends []int64
}

func openLines(dir string) (*lines, error) {
	file, err := os.CreateTemp(dir, "lines-")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(file.Name()); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return &lines{file: file}, nil
}

func (l *lines) last() int64 { return int64(len(l.ends)) }

func (l *lines) begin(line int64) int64 {
	if line == 1 {
		return 0
	}
	return l.ends[line-2]
}

func (l *lines) end(line int64) int64 { return l.ends[line-1] }

func (l *lines) add(params []byte) error {
	begin := l.begin(l.last() + 1)
	line := make([]byte, 0, len(head)+len(params)+len(tail))
	line = append(append(append(line, head...), params...), tail...)
	if _, err := l.file.WriteAt(line, begin); err != nil {
		return err
	}
	l.ends = append(l.ends, begin+int64(len(line)))
	return nil
}

type span struct{ begin, end int64 }

func (l *lines) read(part span) ([]byte, error) {
	data := make([]byte, part.end-part.begin)
	if _, err := l.file.ReadAt(data, part.begin); err != nil {
		return nil, fmt.Errorf("read the lines again: %w", err)
	}
	return data, nil
}

func (l *lines) oldest(from, to, limit int64) (last int64, part span) {
	part = span{l.begin(from), l.end(from)}
	for last = from; last < to && l.end(last+1)-part.begin <= limit; last++ {
		part.end = l.end(last + 1)
	}
	return last, part
}

func (l *lines) newest(from, to, limit int64) (first int64, part span) {
	part = span{l.begin(to), l.end(to)}
	for first = to; first > from && part.end-l.begin(first-1) <= limit; first-- {
		part.begin = l.begin(first - 1)
	}
	return first, part
}

type fields = map[string]json.RawMessage

func number(params json.RawMessage, line int64, at time.Time) ([]byte, error) {
	var update fields
	if err := json.Unmarshal(params, &update); err != nil {
		return nil, fmt.Errorf("read an update: %w", err)
	}
	if update == nil {
		return nil, errors.New("an update has no fields")
	}
	meta := make(fields, 2)
	if held, found := update["_meta"]; found {
		if err := json.Unmarshal(held, &meta); err != nil {
			return nil, fmt.Errorf("read the _meta of an update: %w", err)
		}
	}
	numbered := metaOf(legionacp.KeyLine, line)
	if !at.IsZero() {
		numbered = metaOf(legionacp.KeyLine, line, legionacp.KeyAt, at.UnixMilli())
	}
	for key, value := range meta {
		if _, ours := numbered[key]; !ours {
			numbered[key] = value
		}
	}
	held, err := encode(numbered)
	if err != nil {
		return nil, err
	}
	update["_meta"] = held
	return encode(update)
}

func encode(value any) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}
