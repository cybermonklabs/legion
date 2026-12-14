package claudebridge

import (
	"bytes"
	"errors"
	"io"
	"os"
	"sync"
)

const nativeReadBuffer = 64 << 10

// nativeLines bounds unconfirmed stdout bytes, including partial lines and read-ahead. The
// fixed read buffer is reserved separately. Spooling preserves whole lines but releases no
// budget: only a durable journal append or normal handling can do that.
type nativeLines struct {
	mu            sync.Mutex
	pending, peak int
	changed       chan struct{}
	dir           string
	files         map[*nativeLine]struct{}
	closed        bool
	onHold        func()
}

type nativeLine struct {
	owner        *nativeLines
	data         []byte
	file         *os.File
	size, offset int64
	partial      bool
	charged      int
}

func (s *nativeLines) memory() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending + nativeReadBuffer, s.peak + nativeReadBuffer
}

func (s *nativeLines) reserve(n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.closed && s.pending+n+nativeReadBuffer > recordingBacklogLimit {
		if s.changed == nil {
			s.changed = make(chan struct{})
		}
		changed := s.changed
		if s.onHold != nil {
			s.onHold()
		}
		s.mu.Unlock()
		<-changed
		s.mu.Lock()
	}
	if s.closed {
		return errors.New("native output storage is closed")
	}
	s.pending += n
	s.peak = max(s.peak, s.pending)
	return nil
}

func (s *nativeLines) confirm(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending -= n
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

func (s *nativeLines) keep(raw []byte, charged int) *nativeLine {
	return &nativeLine{owner: s, data: bytes.Clone(raw), size: int64(len(raw)), charged: charged}
}

func (s *nativeLines) spool() (*nativeLine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("native output storage is closed")
	}
	if s.dir == "" {
		dir, err := os.MkdirTemp("", "legion-claude-output-")
		if err != nil {
			return nil, err
		}
		s.dir = dir
		s.files = make(map[*nativeLine]struct{})
	}
	file, err := os.CreateTemp(s.dir, "line-")
	if err != nil {
		return nil, err
	}
	l := &nativeLine{owner: s, file: file}
	s.files[l] = struct{}{}
	return l, nil
}

func (l *nativeLine) reader() io.Reader {
	if l.file != nil {
		return io.NewSectionReader(l.file, l.offset, l.size)
	}
	return bytes.NewReader(l.data)
}

func (l *nativeLine) confirm() {
	if l.owner != nil && l.charged != 0 {
		l.owner.confirm(l.charged)
		l.charged = 0
	}
}

func (l *nativeLine) close() {
	if l.owner == nil {
		return
	}
	s := l.owner
	l.confirm()
	if l.partial {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close()
		_ = os.Remove(l.file.Name())
		delete(s.files, l)
		l.file = nil
	}
	l.data = nil
}

func (s *nativeLines) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
	for l := range s.files {
		_ = l.file.Close()
		_ = os.Remove(l.file.Name())
		delete(s.files, l)
	}
	if s.dir != "" {
		_ = os.Remove(s.dir)
	}
}
