package executor

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// testLog is the log a test's executor writes to, with the driver's part a test plays: a lease
// whose epoch it moves, planned calls, and reads of what the executor wrote.
type testLog interface {
	Log
	// session creates a session of the test's own, with its lease at epoch 1.
	session(t *testing.T) uuid.UUID
	// lease makes epoch the session's live lease.
	lease(t *testing.T, sid uuid.UUID, epoch int64)
	plan(t *testing.T, sid uuid.UUID, call string)
	started(t *testing.T, sid uuid.UUID, call string) (event.ToolStarted, bool)
	result(t *testing.T, sid uuid.UUID, call string) (event.ToolResult, int, bool)
	chunks(t *testing.T, sid uuid.UUID, call string) []chunk
}

// chunk is one output chunk as the log holds it: its size and hash, and its bytes when small.
type chunk struct {
	n     int
	size  int
	sum   [32]byte
	bytes []byte
}

// keepBelow is the size under which a test log keeps a chunk's bytes as well as its hash.
const keepBelow = 4 << 10

type callKey struct {
	sid  uuid.UUID
	call string
}

// fakeLog is a testLog in memory, with the fenced write's rule (the epoch must be the live
// lease's) and the executor's rules of A3's log: tool_started only for a planned call and once,
// a chunk and a result kept once each.
type fakeLog struct {
	mu      sync.Mutex
	epochs  map[uuid.UUID]int64
	planned map[callKey]bool
	start   map[callKey]event.ToolStarted
	results map[callKey][]event.ToolResult
	chunk   map[callKey]map[int]chunk
}

func newFakeLog() *fakeLog {
	return &fakeLog{
		epochs: map[uuid.UUID]int64{}, planned: map[callKey]bool{}, start: map[callKey]event.ToolStarted{},
		results: map[callKey][]event.ToolResult{}, chunk: map[callKey]map[int]chunk{},
	}
}

// newTestLog is the log a rig's executor writes to.
func newTestLog(*testing.T) testLog { return newFakeLog() }

func (f *fakeLog) Write(_ context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if live, ok := f.epochs[sid]; !ok || live != epoch {
		return nil, sessionlog.ErrFenced
	}
	for _, ev := range evs {
		if ev.Kind != event.KindToolStarted {
			return nil, fmt.Errorf("%w: %s", sessionlog.ErrWriter, ev.Kind)
		}
		body, err := event.Decode[event.ToolStarted](ev.Body)
		if err != nil {
			return nil, err
		}
		key := callKey{sid, body.CallID}
		if !f.planned[key] {
			return nil, sessionlog.ErrNotPlanned
		}
		if _, ok := f.start[key]; ok {
			return nil, sessionlog.ErrStarted
		}
		f.start[key] = body
	}
	return make([]int64, len(evs)), nil
}

func (f *fakeLog) AppendResult(_ context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ev := range evs {
		switch ev.Kind {
		case event.KindOutputChunk:
			body, err := event.Decode[event.OutputChunk](ev.Body)
			if err != nil {
				return nil, err
			}
			key := callKey{sid, body.CallID}
			if f.chunk[key] == nil {
				f.chunk[key] = map[int]chunk{}
			}
			if _, ok := f.chunk[key][body.N]; ok {
				continue
			}
			c := chunk{n: body.N, size: len(ev.Raw), sum: sha256.Sum256(ev.Raw)}
			if len(ev.Raw) < keepBelow {
				c.bytes = append([]byte(nil), ev.Raw...)
			}
			f.chunk[key][body.N] = c
		case event.KindToolResult:
			body, err := event.Decode[event.ToolResult](ev.Body)
			if err != nil {
				return nil, err
			}
			key := callKey{sid, body.CallID}
			f.results[key] = append(f.results[key], body)
		default:
			return nil, fmt.Errorf("%w: %s", sessionlog.ErrWriter, ev.Kind)
		}
	}
	return make([]int64, len(evs)), nil
}

func (f *fakeLog) session(t *testing.T) uuid.UUID {
	sid := uuid.New()
	f.lease(t, sid, 1)
	return sid
}

func (f *fakeLog) lease(_ *testing.T, sid uuid.UUID, epoch int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.epochs[sid] = epoch
}

func (f *fakeLog) plan(_ *testing.T, sid uuid.UUID, call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.planned[callKey{sid, call}] = true
}

func (f *fakeLog) started(_ *testing.T, sid uuid.UUID, call string) (event.ToolStarted, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.start[callKey{sid, call}]
	return s, ok
}

// result is the call's first result and how many results the executor appended for it.
func (f *fakeLog) result(_ *testing.T, sid uuid.UUID, call string) (event.ToolResult, int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rs := f.results[callKey{sid, call}]
	if len(rs) == 0 {
		return event.ToolResult{}, 0, false
	}
	return rs[0], len(rs), true
}

func (f *fakeLog) chunks(_ *testing.T, sid uuid.UUID, call string) []chunk {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := f.chunk[callKey{sid, call}]
	out := make([]chunk, 0, len(held))
	for n := range len(held) {
		c, ok := held[n]
		if !ok {
			break
		}
		out = append(out, c)
	}
	return out
}
