package executor

import (
	"context"
	"crypto/sha256"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// pgLog is the log a rig's executor writes to: the harness log itself, on a database of the
// test's own, where the test plays the driver (a lease whose epoch it moves, planned calls) and
// reads back what Postgres holds. appends are the kinds each of the executor's AppendResult calls
// carried, by session.
type pgLog struct {
	*sessionlog.PG
	mu      sync.Mutex
	epochs  map[uuid.UUID]int64
	appends map[uuid.UUID][][]event.Kind
}

func newTestLog(t *testing.T) *pgLog {
	t.Helper()
	ctx := testwait.Context(t)
	l, err := sessionlog.Open(ctx, testdb.Database(t, "legion_executor"), sessionlog.Config{Lease: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return &pgLog{PG: l, epochs: map[uuid.UUID]int64{}, appends: map[uuid.UUID][][]event.Kind{}}
}

func (p *pgLog) AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error) {
	seqs, err := p.PG.AppendResult(ctx, sid, evs...)
	if err == nil {
		kinds := make([]event.Kind, len(evs))
		for i, ev := range evs {
			kinds[i] = ev.Kind
		}
		p.mu.Lock()
		p.appends[sid] = append(p.appends[sid], kinds)
		p.mu.Unlock()
	}
	return seqs, err
}

// appendsOf is the kinds of each AppendResult the log took for session sid, in order.
func (p *pgLog) appendsOf(sid uuid.UUID) [][]event.Kind {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.appends[sid])
}

// session creates a session of the test's own, with its lease at epoch 1.
func (p *pgLog) session(t *testing.T, work string) uuid.UUID {
	t.Helper()
	ctx := testwait.Context(t)
	sid, err := p.Create(ctx, event.Person("test-owner@example.com"), sessionlog.SessionSpec{
		Agent: "executor-test", Workspace: &event.WorkspaceRef{ExecutorID: "executor-test", Dir: work},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.lease(t, sid, 1)
	return sid
}

// lease releases and takes the session's lease until its epoch is epoch.
func (p *pgLog) lease(t *testing.T, sid uuid.UUID, epoch int64) {
	t.Helper()
	ctx := testwait.Context(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.epochs[sid] < epoch {
		if live := p.epochs[sid]; live > 0 {
			if err := p.Release(ctx, sid, live); err != nil {
				t.Fatal(err)
			}
		}
		next, err := p.Acquire(ctx, sid, "executor-test-driver")
		if err != nil {
			t.Fatal(err)
		}
		p.epochs[sid] = next
	}
	if p.epochs[sid] != epoch {
		t.Fatalf("the session's lease is at epoch %d, want %d", p.epochs[sid], epoch)
	}
}

func (p *pgLog) plan(t *testing.T, sid uuid.UUID, call string) {
	t.Helper()
	ev, err := event.New(event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: call, Name: "sh", Placement: event.PlacementExecutor})
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	epoch := p.epochs[sid]
	p.mu.Unlock()
	if _, err := p.Write(testwait.Context(t), sid, epoch, ev); err != nil {
		t.Fatal(err)
	}
}

// cancel writes the driver's cancel_applied for turn, after which the log refuses a tool_started of
// the turn's calls.
func (p *pgLog) cancel(t *testing.T, sid uuid.UUID, turn int) {
	t.Helper()
	ev, err := event.New(event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: turn, Killed: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	epoch := p.epochs[sid]
	p.mu.Unlock()
	if _, err := p.Write(testwait.Context(t), sid, epoch, ev); err != nil {
		t.Fatal(err)
	}
}

// events is every event of the session's log of kind for call, in order.
func events[T any](t *testing.T, p *pgLog, sid uuid.UUID, kind event.Kind, call func(T) string, want string) []T {
	t.Helper()
	evs, err := p.Range(testwait.Context(t), sid, 1, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	var out []T
	for _, ev := range evs {
		if ev.Kind != kind {
			continue
		}
		body, err := event.Decode[T](ev.Body)
		if err != nil {
			t.Fatal(err)
		}
		if call(body) == want {
			out = append(out, body)
		}
	}
	return out
}

func (p *pgLog) started(t *testing.T, sid uuid.UUID, call string) (event.ToolStarted, bool) {
	t.Helper()
	got := events(t, p, sid, event.KindToolStarted, func(b event.ToolStarted) string { return b.CallID }, call)
	if len(got) == 0 {
		return event.ToolStarted{}, false
	}
	return got[0], true
}

func (p *pgLog) result(t *testing.T, sid uuid.UUID, call string) (event.ToolResult, int, bool) {
	t.Helper()
	got := events(t, p, sid, event.KindToolResult, func(b event.ToolResult) string { return b.CallID }, call)
	if len(got) == 0 {
		return event.ToolResult{}, 0, false
	}
	return got[0], len(got), true
}

// chunk is one output chunk as the log holds it: its size and hash, and its bytes when small.
type chunk struct {
	size  int
	sum   [32]byte
	bytes []byte
}

// keepBelow is the size under which a chunk's bytes are kept beside its hash.
const keepBelow = 4 << 10

// chunks reads the call's chunks one at a time, as a reader of a range does.
func (p *pgLog) chunks(t *testing.T, sid uuid.UUID, call string) []chunk {
	t.Helper()
	ctx := testwait.Context(t)
	var out []chunk
	for n := 0; ; n++ {
		data, err := p.Chunks(ctx, sid, call, n, n+1)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) == 0 {
			return out
		}
		c := chunk{size: len(data), sum: sha256.Sum256(data)}
		if len(data) < keepBelow {
			c.bytes = data
		}
		out = append(out, c)
	}
}
