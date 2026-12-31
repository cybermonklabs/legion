package journal

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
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
	Launch       Launch            `json:"launch,omitzero"`
	WantsTask    bool              `json:"wants_task,omitempty"`
	Open         *Turn             `json:"open,omitempty"`
	Ended        map[string]uint64 `json:"ended,omitempty"`
	Ends         []End             `json:"ends,omitempty"`
	Given        []string          `json:"given,omitempty"`
	Retry        Retry             `json:"retry,omitzero"`
	Owed         *Debt             `json:"owed,omitempty"`
	Messages     map[string]entry  `json:"messages,omitempty"`
	Held         []Held            `json:"held,omitempty"`
}

type entry struct {
	Turn      string             `json:"turn,omitempty"`
	Actor     string             `json:"actor,omitempty"`
	Words     string             `json:"words,omitempty"`
	Unsure    bool               `json:"unsure,omitempty"`
	Proof     launcherwire.Proof `json:"proof,omitempty"`
	ProofTurn string             `json:"proof_turn,omitempty"`
	Deferred  bool               `json:"deferred,omitempty"`
	Stopped   bool               `json:"stopped,omitempty"`
	Dropped   bool               `json:"dropped,omitempty"`
	Own       bool               `json:"own,omitempty"`
	Inside    bool               `json:"inside,omitempty"`
	Alone     bool               `json:"alone,omitempty"`
	Lost      int                `json:"lost,omitempty"`
	Since     time.Time          `json:"since,omitzero"`
	Went      time.Time          `json:"went,omitzero"`
	Window    Window             `json:"window,omitzero"`
	At        time.Time          `json:"at"`
}

func (m entry) went(now time.Time) time.Time {
	if m.Dropped {
		return now
	}
	return cmp.Or(m.Went, now)
}

func (m entry) old(now time.Time) bool { return now.Sub(m.At) > messageLife }

func (s *state) prove(message string, proof launcherwire.Proof, turn string, now time.Time) {
	if m := s.Messages[message]; m.Proof == "" {
		s.Messages[message] = entry{Turn: m.Turn, Proof: proof, ProofTurn: turn, Inside: m.Inside, At: now}
	}
}

func (s *state) ended(open Turn, reason launcherwire.EndReason, now time.Time) {
	well, died := reason == launcherwire.EndReasonCompleted, reason == launcherwire.EndReasonInterrupted
	for id, m := range s.Messages {
		if m.Turn != open.ID || m.Proof != "" || m.Words == "" {
			continue
		}
		switch own := id == open.Message; {
		case own && well:
			m.Proof, m.ProofTurn, m.At = launcherwire.ProofTurn, open.ID, now
		case own && died:
			m.Lost++
		case well || died:
			m.Alone = true
		}
		s.Messages[id] = m
	}
}

func (s *state) doubt() {
	same := map[string]int{}
	for _, m := range s.Messages {
		if m.Proof == "" && m.Words != "" {
			same[m.Words]++
		}
	}
	for id, m := range s.Messages {
		if m.Proof == "" && same[m.Words] > 1 {
			m.Unsure = true
			s.Messages[id] = m
		}
	}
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

func (s *state) window(start time.Time) Window {
	window := Window{Conversation: s.Conversation.ID, Since: start.Add(-time.Millisecond)}
	if before, known := s.lastEnd(); known {
		window.Since = before.At
	}
	return window
}

func (s *state) owe(kind Kind, end End, calls []Call) {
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
		if len(end.Saved) == 0 {
			s.Owed = &Debt{End: end, Calls: cut(calls)}
		}
	case launcherwire.EndReasonFailed:
		s.Retry.Failures++
		if first || !end.NextTry.IsZero() {
			s.Retry.Due = end.NextTry
		}
		if first && !end.NextTry.IsZero() {
			s.Owed = &Debt{End: end}
		}
	}
}

func decode(data []byte) (state, error) {
	var s state
	if err := json.Unmarshal(data, &s); err != nil {
		return state{}, err
	}
	if s.V != version {
		return state{}, fmt.Errorf("its version is %d, and this build reads version %d", s.V, version)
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
	create func(path string) (*os.File, error)
	sync   func(*os.File) error
	rename func(from, to string) error
}

func createPrivate(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
}

func lock(path string, flock func(fd, how int) error) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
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

func (j *Journal) load(dir string, flock func(fd, how int) error) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	if err := j.syncDirectory(filepath.Dir(dir)); err != nil {
		return err
	}
	var err error
	if j.lock, err = lock(filepath.Join(dir, lockName), flock); err != nil {
		return err
	}
	if err := os.Remove(j.path + temporarySuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	data, err := os.ReadFile(j.path)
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
	next.WantsTask = next.WantsTask || j.asked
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
		j.state, j.data, j.asked = written, data, false
	}
	j.saved = err == nil
	if err != nil {
		return fmt.Errorf("save the journal %s: %w", j.path, err)
	}
	return nil
}

func onDisk(err error) bool { return err == nil || errors.Is(err, ErrNotSynced) }

func (j *Journal) save(data []byte) error {
	temporary := j.path + temporarySuffix
	file, err := j.disk.create(temporary)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = j.disk.sync(file)
	}
	err = errors.Join(err, file.Close())
	if err == nil {
		err = j.disk.rename(temporary, j.path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(temporary))
	}
	if err := j.syncDirectory(filepath.Dir(j.path)); err != nil {
		return fmt.Errorf("%w: %w", ErrNotSynced, err)
	}
	return nil
}

func (j *Journal) syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(j.disk.sync(directory), directory.Close())
}
