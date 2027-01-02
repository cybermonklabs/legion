package acphub

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

const (
	head = `{"jsonrpc":"2.0","method":"session/update","params":`
	tail = "}\n"

	keptParts = 4
	keptBytes = 128 << 20
)

type file interface {
	io.ReaderAt
	io.WriterAt
	io.Closer
}

type lines struct {
	create func() (file, error)
	most   int64
	parts  []*part
}

type part struct {
	file   file
	before int64
	lost   int64
	ends   []int64
}

type span struct {
	file       file
	begin, end int64
}

func newLines(dir string) *lines {
	return &lines{create: func() (file, error) { return newFile(dir) }, most: keptBytes / keptParts, parts: []*part{{}}}
}

func newFile(dir string) (file, error) {
	held, err := rolefile.OpenDir(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = held.Close() }()
	made, err := rolefile.CreateTemp(int(held.Fd()), dir, "lines-")
	if err != nil {
		return nil, err
	}
	if err := rolefile.Unlinkat(int(held.Fd()), filepath.Base(made.Name()), 0); err != nil {
		return nil, errors.Join(err, made.Close())
	}
	return made, nil
}

func (l *lines) keep(newest int) {
	old := max(len(l.parts)-newest, 0)
	for _, p := range l.parts[:old] {
		p.close()
	}
	l.parts = slices.Delete(l.parts, 0, old)
}

func (l *lines) first() int64 { return l.parts[0].before + 1 }

func (l *lines) last() int64 { return l.newestPart().last() }

func (l *lines) newestPart() *part { return l.parts[len(l.parts)-1] }

func (l *lines) holds(line int64) *part {
	i := len(l.parts) - 1
	for l.parts[i].before >= line {
		i--
	}
	return l.parts[i]
}

func (p *part) close() {
	if p.file != nil {
		_ = p.file.Close()
	}
}

func (p *part) first() int64 { return p.before + p.lost + 1 }

func (p *part) last() int64 { return p.before + p.lost + int64(len(p.ends)) }

func (p *part) begin(line int64) int64 {
	if line == p.first() {
		return 0
	}
	return p.end(line - 1)
}

func (p *part) end(line int64) int64 { return p.ends[line-p.first()] }

func (l *lines) add(params []byte) error {
	line := make([]byte, 0, len(head)+len(params)+len(tail))
	line = append(append(append(line, head...), params...), tail...)
	err := l.write(line)
	if err != nil {
		l.makeRoom()
		err = l.write(line)
	}
	if err != nil {
		l.lose()
	}
	return err
}

func (l *lines) makeRoom() {
	if len(l.newestPart().ends) == 0 {
		l.keep(2)
		return
	}
	l.keep(1)
}

func (l *lines) lose() {
	p := l.newestPart()
	if len(p.ends) > 0 {
		p = &part{before: p.last()}
		l.parts = append(l.parts, p)
	}
	p.lost++
}

func (l *lines) write(line []byte) error {
	p := l.newestPart()
	begin := p.begin(p.last() + 1)
	if p.file == nil || begin > 0 && begin+int64(len(line)) > l.most {
		made, err := l.create()
		if err != nil {
			return err
		}
		if p.file == nil {
			p.file = made
		} else {
			p, begin = &part{file: made, before: p.last()}, 0
			l.parts = append(l.parts, p)
			l.keep(keptParts)
		}
	}
	if _, err := p.file.WriteAt(line, begin); err != nil {
		return err
	}
	p.ends = append(p.ends, begin+int64(len(line)))
	return nil
}

func (s span) read() ([]byte, error) {
	data := make([]byte, s.end-s.begin)
	if len(data) == 0 {
		return data, nil
	}
	if _, err := s.file.ReadAt(data, s.begin); err != nil {
		return nil, fmt.Errorf("read the lines again: %w", err)
	}
	return data, nil
}

func (l *lines) oldest(from, to, limit int64) (last int64, found span) {
	p := l.holds(from)
	if from < p.first() {
		return min(to, p.first()-1), span{}
	}
	found = span{p.file, p.begin(from), p.end(from)}
	for last = from; last < min(to, p.last()) && p.end(last+1)-found.begin <= limit; last++ {
		found.end = p.end(last + 1)
	}
	return last, found
}

func (l *lines) newest(from, to, limit int64) (first int64, found span) {
	p := l.holds(to)
	if to < p.first() {
		return max(from, p.before+1), span{}
	}
	found = span{p.file, p.begin(to), p.end(to)}
	for first = to; first > max(from, p.first()) && found.end-p.begin(first-1) <= limit; first-- {
		found.begin = p.begin(first - 1)
	}
	return first, found
}

type fields = map[string]json.RawMessage

func number(params json.RawMessage, line int64, at time.Time) ([]byte, error) {
	numbered := metaOf(legionacp.KeyLine, line)
	if !at.IsZero() {
		numbered = metaOf(legionacp.KeyLine, line, legionacp.KeyAt, at.UnixMilli())
	}
	return withMeta(params, numbered)
}

// Saved gives the params of a session/update the time at which the program saved what they say (legionacp.KeyAt).
func Saved(params json.RawMessage, at time.Time) (json.RawMessage, error) {
	return withMeta(params, metaOf(legionacp.KeyAt, at.UnixMilli()))
}

func withMeta(object json.RawMessage, ours acp.Meta) ([]byte, error) {
	var held fields
	if err := json.Unmarshal(object, &held); err != nil {
		return nil, fmt.Errorf("read an update: %w", err)
	}
	if held == nil {
		return nil, errors.New("an update has no fields")
	}
	meta := make(fields, len(ours))
	if theirs, found := held["_meta"]; found {
		if err := json.Unmarshal(theirs, &meta); err != nil {
			return nil, fmt.Errorf("read the _meta of an update: %w", err)
		}
	}
	if meta == nil {
		meta = make(fields, len(ours))
	}
	maps.Copy(meta, ours)
	encoded, err := encode(meta)
	if err != nil {
		return nil, err
	}
	held["_meta"] = encoded
	return encode(held)
}

func inUpdate(params json.RawMessage, ours acp.Meta) ([]byte, error) {
	var held fields
	if err := json.Unmarshal(params, &held); err != nil {
		return nil, fmt.Errorf("read an update: %w", err)
	}
	update, err := withMeta(held["update"], ours)
	if err != nil {
		return nil, err
	}
	held["update"] = update
	return encode(held)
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
