package claudebridge

import (
	"bytes"
	"errors"
	"io"
	"os"
	"sync"
)

const nativeReadBuffer = 64 << 10

const stopSpoolLimit = recordingBacklogLimit

type nativeLines struct {
	mu                     sync.Mutex
	pending, peak          int
	changed                chan struct{}
	dir                    string
	files                  map[*nativeLine]struct{}
	closed                 bool
	onHold                 func()
	pastCap, spilled, full bool
	onPastCap              func(full bool)
	readers                map[*os.File]int
	unlinked               map[*os.File]struct{}
}

type nativeLine struct {
	owner        *nativeLines
	data         []byte
	file         *os.File
	size, offset int64
	partial      bool
	charged      int
	retained     bool
}

func (s *nativeLines) memory() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending + nativeReadBuffer, s.peak + nativeReadBuffer
}

func (s *nativeLines) limit() int {
	if s.pastCap {
		return recordingBacklogLimit + stopSpoolLimit
	}
	return recordingBacklogLimit
}

func (s *nativeLines) reserve(n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.closed && s.pending+n+nativeReadBuffer > s.limit() {
		if s.changed == nil {
			s.changed = make(chan struct{})
		}
		changed := s.changed
		switch {
		case !s.pastCap:
			if s.onHold != nil {
				s.onHold()
			}
		case !s.full:
			s.full = true
			if s.onPastCap != nil {
				s.onPastCap(true)
			}
		}
		s.mu.Unlock()
		<-changed
		s.mu.Lock()
	}
	if s.closed {
		return errors.New("native output storage is closed")
	}
	if !s.spilled && s.pending+n+nativeReadBuffer > recordingBacklogLimit {
		s.spilled = true
		if s.onPastCap != nil {
			s.onPastCap(false)
		}
	}
	s.pending += n
	s.peak = max(s.peak, s.pending)
	return nil
}

func (s *nativeLines) readPastCap(on bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pastCap, s.spilled, s.full = on, false, false
	if on && s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
	return max(0, s.pending+nativeReadBuffer-recordingBacklogLimit)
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
	s.mu.Lock()
	over := s.pending+nativeReadBuffer > recordingBacklogLimit
	s.mu.Unlock()
	if over {
		if l, err := s.spool(); err == nil {
			return l
		}
	}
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

func (l *nativeLine) retain() {
	s := l.owner
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readers == nil {
		s.readers = make(map[*os.File]int)
	}
	s.readers[l.file]++
	l.retained = true
}

func (l *nativeLine) load() ([]byte, error) {
	data := make([]byte, l.size)
	n, err := l.file.ReadAt(data, l.offset)
	if n == len(data) {
		return data, nil
	}
	if err == nil {
		err = io.ErrUnexpectedEOF
	}
	return nil, err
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.partial {
		if l.retained {
			l.retained = false
			if s.readers[l.file]--; s.readers[l.file] == 0 {
				delete(s.readers, l.file)
				if _, closed := s.unlinked[l.file]; closed {
					delete(s.unlinked, l.file)
					_ = l.file.Close()
				}
			}
		}
		return
	}
	if l.file != nil {
		_ = os.Remove(l.file.Name())
		if s.readers[l.file] > 0 {
			if s.unlinked == nil {
				s.unlinked = make(map[*os.File]struct{})
			}
			s.unlinked[l.file] = struct{}{}
		} else {
			_ = l.file.Close()
		}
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
	for f := range s.unlinked {
		_ = f.Close()
		delete(s.unlinked, f)
	}
	if s.dir != "" {
		_ = os.Remove(s.dir)
	}
}
