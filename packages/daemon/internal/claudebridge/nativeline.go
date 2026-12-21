package claudebridge

import (
	"bytes"
	"errors"
	"io"
	"os"
	"sync"
)

const nativeReadBuffer = 64 << 10

// stopSpoolLimit is how far past recordingBacklogLimit the reader reads Claude Code's stdout while
// a stop waits for its answer. Claude Code writes its answer to the interrupt, and the result that
// ends the turn, behind the output a full pipe holds back, so the stop sees neither until that
// output is read.
const stopSpoolLimit = recordingBacklogLimit

// nativeLines bounds unconfirmed stdout bytes, including partial lines and read-ahead. The
// fixed read buffer is reserved separately. Spooling preserves whole lines but releases no
// budget: only a durable journal append or normal handling can do that.
//
// While a stop waits for its answer (readPastCap), the bound grows by stopSpoolLimit, and each
// line read past recordingBacklogLimit is spooled (keep), so memory holds no more of Claude Code's
// output than it does without the stop, but for one line at a time: a stop's held read reads a
// spooled line whole, before it is durable, where its type is one the step rules read (readHead),
// a transient allocation of at most the bound, 16 MiB. A part's record reads the part from the
// spool only as the record is appended (load), so a record waiting for a journal that cannot
// record holds none of its bytes; the spool file stays open for it until it is durable (retain),
// even once its line is closed.
type nativeLines struct {
	mu            sync.Mutex
	pending, peak int
	changed       chan struct{}
	dir           string
	files         map[*nativeLine]struct{}
	closed        bool
	onHold        func()
	// pastCap is a stop waiting for its answer. spilled is whether a read went past
	// recordingBacklogLimit since it began, and full whether one waited at stopSpoolLimit past it;
	// onPastCap is told of each once.
	pastCap, spilled, full bool
	onPastCap              func(full bool)
	// readers counts the retained parts of each spool file, and unlinked holds the files of closed
	// lines that stay open for them.
	readers  map[*os.File]int
	unlinked map[*os.File]struct{}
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

// readPastCap begins or ends a stop's wait for its answer, and answers, as it ends, how many
// unconfirmed bytes past recordingBacklogLimit were read.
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

// keep holds raw, a whole line the reader read, in memory, or in the spool where the read that
// brought it went past recordingBacklogLimit: the reader then writes it into the spool as it does
// a line longer than its buffer, and that part carries its charge. Where no spool file can be
// made, the line is kept in memory, within the grown bound.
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

// retain keeps the spool file of l, a part, open until l is closed, for l's record to read it
// then (load).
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

// load reads l, a part, from the spool.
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
