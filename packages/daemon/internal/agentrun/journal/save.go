package journal

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const (
	version         = 1
	fileName        = "state.json"
	temporarySuffix = ".new"
	lockName        = "lock"
	messageLife     = 7 * 24 * time.Hour
	confirmedEnds   = 1000
)

type state struct {
	V            int               `json:"v"`
	Run          string            `json:"run,omitempty"`
	Conversation Conversation      `json:"conversation,omitzero"`
	Open         *Turn             `json:"open,omitempty"`
	Ended        map[string]uint64 `json:"ended,omitempty"`
	Ends         []End             `json:"ends,omitempty"`
	Given        []string          `json:"given,omitempty"`
	Retry        Retry             `json:"retry,omitzero"`
	Tried        string            `json:"tried,omitempty"`
	Owed         *Debt             `json:"owed,omitempty"`
	Messages     map[string]entry  `json:"messages,omitempty"`
	Held         []Held            `json:"held,omitempty"`
	Told         []Told            `json:"told,omitempty"`
	Taking       []string          `json:"taking,omitempty"`
	Choices      []Choice          `json:"choices,omitempty"`
	Halted       bool              `json:"halted,omitempty"`
}

type entry struct {
	Turn         string             `json:"turn,omitempty"`
	Sent         []string           `json:"sent,omitempty"`
	Conversation string             `json:"conversation,omitempty"`
	Actor        string             `json:"actor,omitempty"`
	Blocks       int                `json:"blocks,omitempty"`
	Client       bool               `json:"client,omitempty"`
	Proof        launcherwire.Proof `json:"proof,omitempty"`
	ProofTurn    string             `json:"proof_turn,omitempty"`
	Deferred     bool               `json:"deferred,omitempty"`
	Stopped      bool               `json:"stopped,omitempty"`
	Dropped      bool               `json:"dropped,omitempty"`
	Own          bool               `json:"own,omitempty"`
	Inside       bool               `json:"inside,omitempty"`
	Kept         bool               `json:"kept,omitempty"`
	Words        json.RawMessage    `json:"words,omitempty"`
	Pointed      string             `json:"pointed,omitempty"`
	Alone        bool               `json:"alone,omitempty"`
	Lost         int                `json:"lost,omitempty"`
	Since        time.Time          `json:"since,omitzero"`
	Went         time.Time          `json:"went,omitzero"`
	TakenBack    bool               `json:"taken_back,omitempty"`
	At           time.Time          `json:"at"`
	Cancelled    *Cancelled         `json:"cancelled,omitempty"`
}

func (m entry) went(now time.Time) time.Time {
	if m.Dropped {
		return now
	}
	return cmp.Or(m.Went, now)
}

func (m entry) into() bool { return m.Inside && m.Proof == "" && !m.Client }

func (m entry) unread() bool { return m.Inside && (m.Kept || m.Proof != "") }

func (s *state) unread(m entry) bool { return m.unread() && m.Conversation == s.Conversation.ID }

func (m entry) old(now time.Time) bool {
	return now.Sub(m.At) > messageLife && !m.unread() && m.Words == nil
}

func (s *state) prove(message string, proof launcherwire.Proof, turn string, now time.Time) {
	if m := s.Messages[message]; m.Proof == "" {
		s.Messages[message] = entry{Turn: m.Turn, Sent: m.Sent, Conversation: m.Conversation, Blocks: m.Blocks, Client: m.Client, Proof: proof, ProofTurn: turn, Inside: m.Inside || m.Cancelled != nil, Pointed: m.Pointed, At: now, Cancelled: m.Cancelled}
	}
}

func (s *state) ended(open Turn, reason launcherwire.EndReason, now time.Time) {
	well, died := reason == launcherwire.EndReasonCompleted, reason == launcherwire.EndReasonInterrupted
	for id, m := range s.Messages {
		if m.Cancelled != nil {
			s.endedCancelled(id, open, well, now)
			continue
		}
		if died && m.Pointed == open.ID {
			m.Pointed = ""
			s.Messages[id] = m
		}
		if m.Turn != open.ID || m.Proof != "" || !m.Client {
			continue
		}
		switch own := id == open.Message; {
		case own && well:
			m.Proof, m.ProofTurn, m.At, m.Words = launcherwire.ProofTurn, open.ID, now, nil
		case own && died:
			m.Lost++
		case well || died:
			m.Alone = true
		}
		s.Messages[id] = m
	}
}

func (s *state) tell(conversation string, cancelled Cancelled, now time.Time) {
	s.Messages[cancelled.Message] = entry{Conversation: conversation, Own: true, Since: now, At: now, Cancelled: &cancelled}
}

func (s *state) endedCancelled(id string, open Turn, well bool, now time.Time) {
	m := s.Messages[id]
	switch {
	case well && id == open.Message:
		m.Proof, m.ProofTurn = cmp.Or(m.Proof, launcherwire.ProofTurn), cmp.Or(m.ProofTurn, open.ID)
	case well && open.Kind == KindCompact && s.unread(m):
		again := *m.Cancelled
		again.Message += "/" + open.ID
		s.tell(m.Conversation, again, now)
	default:
		return
	}
	m.Inside, m.Cancelled, m.At = false, nil, now
	s.Messages[id] = m
}

func (s *state) drop(dropped bool) {
	for id, m := range s.Messages {
		m.Dropped = dropped
		s.Messages[id] = m
	}
}

func (s *state) lastEnd() (End, bool) {
	for _, end := range slices.Backward(s.Ends) {
		if end.Conversation == s.Conversation.ID && end.Number == s.Ended[end.Conversation] {
			return end, true
		}
	}
	return End{}, false
}

func (s *state) lastWork() (End, bool) {
	for _, end := range slices.Backward(s.Ends) {
		if end.Conversation == s.Conversation.ID && end.Work() {
			return end, true
		}
	}
	return End{}, false
}

// lastTry passes over a failed command or compaction: owe raises no count for it.
func (s *state) lastTry() (End, bool) {
	for _, end := range slices.Backward(s.Ends) {
		failed := end.Reason == launcherwire.EndReasonFailed
		if end.Conversation == s.Conversation.ID && (end.Work() || failed) && !(failed && (end.Command || end.Compaction)) {
			return end, true
		}
	}
	return End{}, false
}

func (s *state) newest() []string {
	last, _ := s.lastEnd()
	work, _ := s.lastWork()
	tried, _ := s.lastTry()
	return []string{last.Turn, work.Turn, tried.Turn}
}

func (s *state) works(kind Kind) {
	for id, m := range s.Messages {
		m.Stopped = m.Stopped && kind == KindProgram
		s.Messages[id] = m
	}
}

func (s *state) goesInto(conversation Conversation) {
	if conversation.ID != s.Conversation.ID {
		s.Held, s.Told, s.Choices, s.Halted = nil, nil, nil, false
		for id, m := range s.Messages {
			m.Inside, m.Words = m.Inside && m.Cancelled != nil, nil
			s.Messages[id] = m
		}
	}
	s.Conversation = conversation
}

// triesOf gives Retry when it counts the failed turns of that conversation. A journal of an earlier release does not say
// whose they are.
func (s *state) triesOf(conversation string) Retry {
	if s.Tried != "" && s.Tried != conversation {
		return Retry{}
	}
	return s.Retry
}

func (s *state) rests(kind Kind) bool { return kind == KindProgram && s.Halted }

func (s *state) owe(kind Kind, end End, calls []Call) {
	if end.Command && end.Reason == launcherwire.EndReasonFailed {
		kind = KindCompact
	}
	if s.Owed != nil && (kind == KindWork || kind == KindProgram && end.Reason == launcherwire.EndReasonStopped ||
		len(end.Saved) > 0 || end.Conversation != s.Owed.End.Conversation) {
		s.Owed = nil
	}
	if kind == KindCompact && end.Reason != launcherwire.EndReasonCompleted {
		return
	}
	first := s.Owed == nil
	switch end.Reason {
	case launcherwire.EndReasonCompleted, launcherwire.EndReasonStopped:
		if first {
			s.Retry = Retry{}
		}
	case launcherwire.EndReasonInterrupted:
		if len(end.Saved) == 0 && !s.rests(kind) && end.Overdue == nil {
			s.Owed = &Debt{End: end, Calls: cut(calls)}
		}
	case launcherwire.EndReasonFailed:
		if s.rests(kind) {
			return
		}
		s.Retry = s.triesOf(end.Conversation)
		s.Retry.Failures++
		s.Tried = end.Conversation
		if first || !end.NextTry.IsZero() {
			s.Retry.Due = end.NextTry
		}
		if first && !end.NextTry.IsZero() {
			s.Owed = &Debt{End: end}
		}
	}
}

var errOtherVersion = errors.New("another release wrote it")

func decode(data []byte) (state, error) {
	var s state
	if err := json.Unmarshal(data, &s); err != nil {
		return state{}, err
	}
	if s.V != version {
		err := fmt.Errorf("its version is %d, and this build reads version %d", s.V, version)
		if s.V != 0 {
			err = fmt.Errorf("%w, so %w", err, errOtherVersion)
		}
		return state{}, err
	}
	if s.Ended == nil {
		s.Ended = map[string]uint64{}
	}
	if s.Messages == nil {
		s.Messages = map[string]entry{}
	}
	return s, nil
}

type disk struct {
	create func(dir *os.File) (*os.File, error)
	sync   func(*os.File) error
	rename func(dir *os.File, from, to string) error
}

func createPrivate(dir *os.File) (*os.File, error) {
	return rolefile.CreateTemp(int(dir.Fd()), dir.Name(), fileName+temporarySuffix+".")
}

func renameIn(dir *os.File, from, to string) error {
	if err := unix.Renameat(int(dir.Fd()), from, int(dir.Fd()), to); err != nil {
		return &os.LinkError{Op: "rename", Old: filepath.Join(dir.Name(), from), New: filepath.Join(dir.Name(), to), Err: err}
	}
	return nil
}

func lock(dir *os.File, flock func(fd, how int) error) (*os.File, error) {
	path := filepath.Join(dir.Name(), lockName)
	file, err := rolefile.OpenRegular(int(dir.Fd()), lockName, path, unix.O_RDWR|unix.O_CREAT, 0o600)
	if err != nil {
		return nil, err
	}
	err = flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	switch {
	case err == nil:
		return file, nil
	case errors.Is(err, syscall.EWOULDBLOCK):
		err = ErrInUse
	case errors.Is(err, errors.ErrUnsupported), errors.Is(err, syscall.ENOLCK):
		err = nil
	default:
		err = fmt.Errorf("lock %s: %w", path, err)
	}
	return nil, errors.Join(err, file.Close())
}

// Look gives what the journal in dir held at its last save, also while another one has it open: it takes no lock and
// changes nothing on the disk. It refuses each change, as a closed journal does.
func Look(dir string) (*Journal, error) {
	dir = filepath.Clean(dir)
	j := &Journal{path: filepath.Join(dir, fileName), now: time.Now, closed: true}
	parent, err := rolefile.OpenDir(dir)
	if err == nil {
		j.dir = parent
		j.data, err = j.read()
		err = errors.Join(err, parent.Close())
		j.dir = nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return j, nil
	}
	if err == nil {
		j.state, err = decode(j.data)
	}
	if err != nil {
		return nil, fmt.Errorf("look at the journal %s: %w", j.path, err)
	}
	return j, nil
}

func (j *Journal) load(dir string, flock func(fd, how int) error) error {
	if dir == "" {
		return &fs.PathError{Op: "open", Path: dir, Err: fs.ErrNotExist}
	}
	parent, err := rolefile.OpenDir(filepath.Dir(dir))
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := rolefile.Mkdirat(int(parent.Fd()), filepath.Base(dir), 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return &fs.PathError{Op: "mkdir", Path: dir, Err: err}
	}
	fd, err := rolefile.OpenDirectory(int(parent.Fd()), filepath.Base(dir), dir)
	if err != nil {
		return err
	}
	j.dir = os.NewFile(uintptr(fd), dir)
	if err := j.dir.Chmod(0o700); err != nil {
		return err
	}
	if err := j.disk.sync(parent); err != nil {
		return err
	}
	if j.lock, err = lock(j.dir, flock); err != nil {
		return err
	}
	names, err := rolefile.ReadNamesAt(int(j.dir.Fd()), ".", dir)
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == fileName+temporarySuffix || strings.HasPrefix(name, fileName+temporarySuffix+".") {
			if err := rolefile.Unlinkat(int(j.dir.Fd()), name, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return &fs.PathError{Op: "remove", Path: filepath.Join(dir, name), Err: err}
			}
		}
	}
	data, err := j.read()
	if errors.Is(err, fs.ErrNotExist) {
		data, err = json.Marshal(state{V: version})
	}
	if err != nil {
		return err
	}
	j.data = data
	j.state, err = decode(data)
	return err
}

func (j *Journal) change(apply func(s *state, now time.Time) error) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return fmt.Errorf("change the journal %s: %w", j.path, os.ErrClosed)
	}
	next, err := decode(j.data)
	if err != nil {
		return err
	}
	now := j.now().UTC()
	if err := apply(&next, now); err != nil {
		return err
	}
	maps.DeleteFunc(next.Messages, func(_ string, m entry) bool { return m.Proof != "" && m.old(now) })
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if j.saved && bytes.Equal(data, j.data) {
		return nil
	}
	written, err := decode(data)
	if err != nil {
		return err
	}
	err = j.save(data)
	if onDisk(err) {
		j.state, j.data = written, data
	}
	j.saved = err == nil
	if err != nil {
		return fmt.Errorf("save the journal %s: %w", j.path, err)
	}
	return nil
}

func onDisk(err error) bool { return err == nil || errors.Is(err, ErrNotSynced) }

func (j *Journal) read() ([]byte, error) {
	file, err := rolefile.OpenRegular(int(j.dir.Fd()), fileName, j.path, unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}

func (j *Journal) save(data []byte) error {
	file, err := j.disk.create(j.dir)
	if err != nil {
		return err
	}
	temporary := filepath.Base(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = j.disk.sync(file)
	}
	err = errors.Join(err, file.Close())
	if err == nil {
		err = j.disk.rename(j.dir, temporary, fileName)
	}
	if err != nil {
		return errors.Join(err, rolefile.Unlinkat(int(j.dir.Fd()), temporary, 0))
	}
	if err := j.syncDirectory(); err != nil {
		return fmt.Errorf("%w: %w", ErrNotSynced, err)
	}
	return nil
}

func (j *Journal) syncDirectory() error {
	fd, err := rolefile.OpenDirectory(int(j.dir.Fd()), ".", j.dir.Name())
	if err != nil {
		return err
	}
	directory := os.NewFile(uintptr(fd), j.dir.Name())
	return errors.Join(j.disk.sync(directory), directory.Close())
}
