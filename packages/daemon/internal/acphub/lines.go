package acphub

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/sjawhar/envoy/legionacp"
)

const (
	head = `{"jsonrpc":"2.0","method":"session/update","params":`
	tail = "}\n"

	keptParts = 4
	keptBytes = 128 << 20
)

type lines struct {
	dir   string
	most  int64
	parts []*part
}

type part struct {
	file   *os.File
	before int64
	ends   []int64
}

type span struct {
	file       *os.File
	begin, end int64
}

func openLines(dir string) (*lines, error) {
	l := &lines{dir: dir, most: keptBytes / keptParts}
	return l, l.open(0)
}

func (l *lines) open(before int64) error {
	file, err := os.CreateTemp(l.dir, "lines-")
	if err != nil {
		return err
	}
	if err := os.Remove(file.Name()); err != nil {
		return errors.Join(err, file.Close())
	}
	l.parts = append(l.parts, &part{file: file, before: before})
	if len(l.parts) > keptParts {
		err = l.parts[0].file.Close()
		l.parts = slices.Delete(l.parts, 0, 1)
	}
	return err
}

func (l *lines) close() error {
	var failed error
	for _, p := range l.parts {
		failed = errors.Join(failed, p.file.Close())
	}
	return failed
}

func (l *lines) first() int64 { return l.parts[0].before + 1 }

func (l *lines) last() int64 { return l.parts[len(l.parts)-1].last() }

func (l *lines) holds(line int64) *part {
	i := len(l.parts) - 1
	for l.parts[i].before >= line {
		i--
	}
	return l.parts[i]
}

func (p *part) last() int64 { return p.before + int64(len(p.ends)) }

func (p *part) begin(line int64) int64 {
	if line == p.before+1 {
		return 0
	}
	return p.end(line - 1)
}

func (p *part) end(line int64) int64 { return p.ends[line-p.before-1] }

func (l *lines) add(params []byte) error {
	line := make([]byte, 0, len(head)+len(params)+len(tail))
	line = append(append(append(line, head...), params...), tail...)
	next := l.last() + 1
	p := l.parts[len(l.parts)-1]
	if begin := p.begin(next); begin > 0 && begin+int64(len(line)) > l.most {
		if err := l.open(p.last()); err != nil {
			return err
		}
		p = l.parts[len(l.parts)-1]
	}
	begin := p.begin(next)
	if _, err := p.file.WriteAt(line, begin); err != nil {
		return err
	}
	p.ends = append(p.ends, begin+int64(len(line)))
	return nil
}

func (s span) read() ([]byte, error) {
	data := make([]byte, s.end-s.begin)
	if _, err := s.file.ReadAt(data, s.begin); err != nil {
		return nil, fmt.Errorf("read the lines again: %w", err)
	}
	return data, nil
}

func (l *lines) oldest(from, to, limit int64) (last int64, found span) {
	p := l.holds(from)
	found = span{p.file, p.begin(from), p.end(from)}
	for last = from; last < min(to, p.last()) && p.end(last+1)-found.begin <= limit; last++ {
		found.end = p.end(last + 1)
	}
	return last, found
}

func (l *lines) newest(from, to, limit int64) (first int64, found span) {
	p := l.holds(to)
	found = span{p.file, p.begin(to), p.end(to)}
	for first = to; first > max(from, p.before+1) && found.end-p.begin(first-1) <= limit; first-- {
		found.begin = p.begin(first - 1)
	}
	return first, found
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
