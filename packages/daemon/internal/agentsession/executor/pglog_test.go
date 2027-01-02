//go:build linux

package executor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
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

type pgLog struct {
	*sessionlog.PG
	mu      sync.Mutex
	epochs  map[uuid.UUID]int64
	appends map[uuid.UUID][][]event.Kind
	// beforeStarted, when set, runs before a tool_started reaches the log, with the context of
	// that write, so a test can move the lease, or close the executor, between a call's admission
	// and its fenced start.
	beforeStarted func(ctx context.Context, sid uuid.UUID)
	// failClose, when set, is asked before a launch right is handed off or aborted, and a
	// non-nil answer is returned in place of the close, so a test can hold a right open.
	failClose func(reason, detail string) error
	// afterConsume, when set, runs after the log granted a consume, so a test can close the
	// executor while a consumed attempt is about to be answered.
	afterConsume func(sid uuid.UUID)
	// afterGrant, when set, runs after the log granted a launch right and before the consume
	// returns, with the granted attempt, so a test can hold a consumer paused past its consume
	// and before its fork.
	afterGrant func(attempt uuid.UUID)
	// beforeResult, when set, runs before any tool_result reaches the log, through either result
	// door, so a test can read the call's launch right as it stood when its result was sent.
	beforeResult func(sid uuid.UUID, call string)
	// adopted is every adoption close the log took, by attempt, with its reason.
	adopted map[uuid.UUID]string
	// dsn is the database the log was opened on, for a test that logs in under another role.
	dsn string
}

// setAfterGrant sets or clears the afterGrant hook.
func (p *pgLog) setAfterGrant(hook func(attempt uuid.UUID)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.afterGrant = hook
}

// adoptedAs is the reason of the adoption close the log took for an attempt, or "" when it took
// none. It tells an adoption's close apart from a later discharge of the same right.
func (p *pgLog) adoptedAs(attempt uuid.UUID) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.adopted[attempt]
}

func (p *pgLog) recordAdoption(attempt uuid.UUID, reason string, err error) error {
	if err == nil {
		p.mu.Lock()
		if p.adopted == nil {
			p.adopted = map[uuid.UUID]string{}
		}
		p.adopted[attempt] = reason
		p.mu.Unlock()
	}
	return err
}

func (p *pgLog) AdoptLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, original, attemptID, launcherID uuid.UUID, detail string, reaper, child sessionlog.Forker) error {
	return p.recordAdoption(attemptID, "handoff",
		p.PG.AdoptLaunchTicket(ctx, sid, reporter, original, attemptID, launcherID, detail, reaper, child))
}

func (p *pgLog) AdoptAbortLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, original, attemptID, launcherID uuid.UUID, proof string, reaper sessionlog.Forker) error {
	return p.recordAdoption(attemptID, "abort",
		p.PG.AdoptAbortLaunchTicket(ctx, sid, reporter, original, attemptID, launcherID, proof, reaper))
}

func (p *pgLog) AdoptExecFailedLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, original, attemptID, launcherID uuid.UUID, detail string, reaper sessionlog.Forker, leaf uint64) error {
	return p.recordAdoption(attemptID, "exec_failed",
		p.PG.AdoptExecFailedLaunchTicket(ctx, sid, reporter, original, attemptID, launcherID, detail, reaper, leaf))
}

// closeRefused answers the failClose hook for one close.
func (p *pgLog) closeRefused(reason, detail string) error {
	p.mu.Lock()
	hook := p.failClose
	p.mu.Unlock()
	if hook == nil {
		return nil
	}
	return hook(reason, detail)
}

// setFailClose sets or clears the failClose hook.
func (p *pgLog) setFailClose(hook func(reason, detail string) error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failClose = hook
}

// errLostAfterCommit, answered by the failClose hook, makes the close commit in the log and then
// lose its answer: the call waits out its context, closeTimeout in tryClose, and answers that
// context's error. It is a handoff slower than closeTimeout whose commit the caller never hears of.
var errLostAfterCommit = errors.New("test: commit the close, then lose its answer past its deadline")

// errBlockUntilDone, answered by the failClose hook, makes a handoff commit nothing and wait for
// its context: a log that does not answer until the caller gives up.
var errBlockUntilDone = errors.New("test: answer nothing until the close's context ends")

type lostAfterCommitUntil struct{ answer <-chan struct{} }

func (lostAfterCommitUntil) Error() string { return "test: commit the close, then hold its answer" }

func (p *pgLog) HandoffLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, detail string, child sessionlog.Forker) error {
	err := p.closeRefused("handoff", detail)
	var held lostAfterCommitUntil
	if errors.As(err, &held) {
		if err := p.PG.HandoffLaunchTicket(ctx, sid, reporter, attemptID, launcherID, detail, child); err != nil {
			return err
		}
		select {
		case <-held.answer:
		case <-ctx.Done():
		}
		return errLostAfterCommit
	}
	if errors.Is(err, errLostAfterCommit) {
		if err := p.PG.HandoffLaunchTicket(ctx, sid, reporter, attemptID, launcherID, detail, child); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	if errors.Is(err, errBlockUntilDone) {
		<-ctx.Done()
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	return p.PG.HandoffLaunchTicket(ctx, sid, reporter, attemptID, launcherID, detail, child)
}

// resultSent runs the beforeResult hook for each tool_result among evs.
func (p *pgLog) resultSent(sid uuid.UUID, evs []event.Event) {
	p.mu.Lock()
	hook := p.beforeResult
	p.mu.Unlock()
	if hook == nil {
		return
	}
	for _, ev := range evs {
		if ev.Kind != event.KindToolResult {
			continue
		}
		var res event.ToolResult
		if err := json.Unmarshal(ev.Body, &res); err == nil {
			hook(sid, res.CallID)
		}
	}
}

// setBeforeResult sets or clears the beforeResult hook.
func (p *pgLog) setBeforeResult(hook func(sid uuid.UUID, call string)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.beforeResult = hook
}

func (p *pgLog) AppendFileResult(ctx context.Context, sid uuid.UUID, ev event.Event) (int64, error) {
	p.resultSent(sid, []event.Event{ev})
	return p.PG.AppendFileResult(ctx, sid, ev)
}

func (p *pgLog) AbortLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, proof string) error {
	if err := p.closeRefused("abort", proof); err != nil {
		return err
	}
	return p.PG.AbortLaunchTicket(ctx, sid, reporter, attemptID, launcherID, proof)
}

func newTestLog(t *testing.T) *pgLog {
	t.Helper()
	// Under Bazel the target supplies a server (services = ["postgres"]), so a missing DSN means
	// the target has lost it. Skipping there would report every case of this package as passing
	// with nothing run, which reads identically to a green suite.
	testdb.RequireUnderBazel(t)
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_executor")
	l, err := sessionlog.Open(ctx, dsn, sessionlog.Config{Lease: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return &pgLog{PG: l, dsn: dsn, epochs: map[uuid.UUID]int64{}, appends: map[uuid.UUID][][]event.Kind{}}
}

func (p *pgLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	p.mu.Lock()
	hook := p.beforeStarted
	p.mu.Unlock()
	if hook != nil && slices.ContainsFunc(evs, func(ev event.Event) bool { return ev.Kind == event.KindToolStarted }) {
		hook(ctx, sid)
	}
	return p.PG.Write(ctx, sid, epoch, evs...)
}

func (p *pgLog) ConsumeLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, f sessionlog.Forker) (bool, error) {
	granted, err := p.PG.ConsumeLaunchTicket(ctx, sid, reporter, attemptID, launcherID, f)
	p.mu.Lock()
	hook, grant := p.afterConsume, p.afterGrant
	p.mu.Unlock()
	if err != nil || !granted {
		return granted, err
	}
	if hook != nil {
		hook(sid)
	}
	if grant != nil {
		grant(attemptID)
	}
	return granted, err
}

func (p *pgLog) AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error) {
	p.resultSent(sid, evs)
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

func (p *pgLog) appendsOf(sid uuid.UUID) [][]event.Kind {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.appends[sid])
}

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

type chunk struct {
	size  int
	sum   [32]byte
	bytes []byte
}

const keepBelow = 4 << 10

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
