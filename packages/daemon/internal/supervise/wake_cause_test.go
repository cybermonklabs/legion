package supervise

// R2 of dispatch://INFRA-8048: the daemon logs each cause of a gap between the due time a paced
// launch was given and the moment it ran. The test reads the lines by the fields they carry, never
// by their words: the words are for a person and may change, and the fields are what the
// requirement asks of each line.

import (
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// joinFields are the fields that tell the line a launch writes as it begins to wait in the pacing
// (wakeQueued), and dropFields those that tell the line of a waiting launch dropped instead of run
// (wakeDropped).
var (
	joinFields = []string{"queue", "turnsAhead", "due", "passes", "messageQueue", "otherQueue"}
	dropFields = []string{"due", "waited", "cause"}
)

// linesOf is every record the harness's machines wrote for token that carries each of fields, in
// the order they were written.
func (h *harness) linesOf(token claim.Token, fields ...string) []loggedRecord {
	h.records.mu.Lock()
	defer h.records.mu.Unlock()
	var matched []loggedRecord
	for _, r := range h.records.kept {
		if c, ok := r.attr("claim"); !ok || c.String() != string(token) {
			continue
		}
		carries := true
		for _, field := range fields {
			if _, ok := r.attr(field); !ok {
				carries = false
				break
			}
		}
		if carries {
			matched = append(matched, r)
		}
	}
	return matched
}

// oneLineOf is the one record of token that carries each of fields, which the test names what.
func (h *harness) oneLineOf(token claim.Token, what string, fields ...string) loggedRecord {
	h.t.Helper()
	lines := h.linesOf(token, fields...)
	if len(lines) != 1 {
		h.t.Fatalf("%s of %s: %d lines carry %v (%+v), want 1", what, token, len(lines), fields, lines)
	}
	return lines[0]
}

// ranLineOf is the one wake ran line of token (WakeRanMessage).
func (h *harness) ranLineOf(token claim.Token) loggedRecord {
	h.t.Helper()
	var lines []loggedRecord
	for _, r := range h.records.of(WakeRanMessage) {
		if c, ok := r.attr("claim"); ok && c.String() == string(token) {
			lines = append(lines, r)
		}
	}
	if len(lines) != 1 {
		h.t.Fatalf("the wake ran lines of %s are %+v, want 1", token, lines)
	}
	return lines[0]
}

// field is the value r carries under key, failing the test where r carries none.
func field(t *testing.T, r loggedRecord, key string) slog.Value {
	t.Helper()
	v, ok := r.attr(key)
	if !ok {
		t.Fatalf("the line %q carries no %s: %+v", r.message, key, r.attrs)
	}
	return v
}

func wantInt(t *testing.T, r loggedRecord, key string, want int64) {
	t.Helper()
	if got := field(t, r, key).Int64(); got != want {
		t.Fatalf("the line %q names %s=%d, want %d: %+v", r.message, key, got, want, r.attrs)
	}
}

func wantTime(t *testing.T, r loggedRecord, key string, want time.Time) {
	t.Helper()
	if got := field(t, r, key).Time(); !got.Equal(want) {
		t.Fatalf("the line %q names %s=%s, want %s: %+v", r.message, key, got, want, r.attrs)
	}
}

// waitingAt is the due time m's view names for the wake m holds (WakeWaiting), the estimate an
// operator reads.
func waitingAt(t *testing.T, m *Machine) time.Time {
	t.Helper()
	held := m.View().WakeWaiting
	if held == nil {
		t.Fatalf("%s names no waiting wake, want one", m.View().Claim.Token)
	}
	return held.At
}

// wantJoinLine is the one line m's launch wrote as it began to wait: the claim (the machine's
// logger carries it), its queue, the turns ahead of it, the due time its claim's view names right
// after the join, how many waiting wakes it went ahead of, and both queues' lengths. It answers the
// line.
func (h *harness) wantJoinLine(m *Machine, queue string, turnsAhead, passes, messageQueue, otherQueue int64) loggedRecord {
	h.t.Helper()
	token := m.View().Claim.Token
	join := h.oneLineOf(token, "the join line", joinFields...)
	if got := field(h.t, join, "queue").String(); got != queue {
		h.t.Fatalf("the join line of %s names queue %s, want %s: %+v", token, got, queue, join.attrs)
	}
	wantInt(h.t, join, "turnsAhead", turnsAhead)
	wantTime(h.t, join, "due", waitingAt(h.t, m))
	wantInt(h.t, join, "passes", passes)
	wantInt(h.t, join, "messageQueue", messageQueue)
	wantInt(h.t, join, "otherQueue", otherQueue)
	return join
}

// Check c-logged of dispatch://INFRA-8048's verification, with a captured logger and the harness's
// fake clock over one pacer at a burst of 1 and a fixed jitter of half an interval:
//
//   - A launch of the other queue joins behind the first claim's, which took the burst's one turn
//     at once: its join line names the claim, the queue, the turns ahead of it, its due time and
//     both queues' lengths.
//   - Two launches of the message queue join after it, and each join line names that it passes one
//     waiting wake.
//   - The first of them, ahead of it under the share rule, leaves.
//   - It runs, and its wake ran line names the due time read at its join, 2 passes and 1 leave,
//     which together make the one turn later than that due time it ran.
//   - The turn of the launch behind it is held back two intervals past the moment the limiter
//     reserved, and that launch's wake ran line names the delay; the turn of the first came on
//     time and names none.
//   - A waiting launch dropped by the project pause's stop, and one dropped by the lifecycle
//     recheck its turn met, each write one line naming the due time they were given and the
//     cause: the pause's stop by its event, and the recheck by the refusal it met.
//
// The negative control is the join line removed (wakeQueued), or the pass or leave count dropped
// from the wake ran line (WakeRanFields): the test fails on the missing line or field.
func TestAPacedWakeLogsEachCauseOfItsWait(t *testing.T) {
	const (
		pausedToken  claim.Token = "legion-LEGION-209-paused"
		refusedToken claim.Token = "legion-LEGION-209-refused"
		otherToken   claim.Token = "legion-LEGION-209-other"
		firstMessage claim.Token = "legion-LEGION-209-first-message"
		nextMessage  claim.Token = "legion-LEGION-209-next-message"
		behindToken  claim.Token = "legion-LEGION-209-behind"
		pause                    = 7
		turnHeld                 = 2 * wakeInterval
	)
	// hold is how long the pacer's timer holds back the turn it arms next past the moment the
	// limiter reserved for it: a timer that fires late, as a busy daemon's can.
	var hold atomic.Int64
	flag := &pauseFlag{}
	h := pacedHarness(t, wakeRate, func(d *Deps) {
		limiter, clock := wakepace.New(wakeRate, 1, func(time.Duration) time.Duration { return wakePart }), d.Clock
		d.WakePace.Pacer = wakepace.NewPacer(limiter, clock.Now, func(at time.Time, f func()) {
			clock.At(at.Add(time.Duration(hold.Load())), f)
		})
		d.Paused = flag.Paused
	})
	// The first claim's launch takes the burst's one turn at once, so every launch after it waits.
	h.must(RequestSpawn{Claim: h.token})
	h.wantStarts(h.token, 1)

	// A waiting launch the project pause's stop drops.
	paused := h.machineFor(wakeClaim(pausedToken, StateQueued))
	h.mustPostTo(paused, RequestSpawn{Claim: pausedToken})
	pausedJoin := h.wantJoinLine(paused, "other", 0, 0, 0, 1)
	flag.set(pause)
	h.mustPostTo(paused, pauseStop(pausedToken, pause))
	flag.set(0)
	dropped := h.oneLineOf(pausedToken, "the drop line of the pause's stop", dropFields...)
	wantTime(t, dropped, "due", field(t, pausedJoin, "due").Time())
	if got, want := field(t, dropped, "cause").String(), fmt.Sprintf("%T", RequestSuspend{}); got != want {
		t.Fatalf("the drop line of the pause's stop names cause %s, want %s: %+v", got, want, dropped.attrs)
	}

	// A waiting launch whose turn meets a refusal of the tree's lifecycle.
	refused := h.machineFor(wakeClaim(refusedToken, StateQueued))
	h.mustPostTo(refused, RequestSpawn{Claim: refusedToken})
	refusedJoin := h.wantJoinLine(refused, "other", 0, 0, 0, 1)
	refused.deps.Store = &refusableCheckLaunchStore{memStore: h.store, refuse: true}
	h.clock.Advance(waitingAt(t, refused).Sub(h.clock.Now()))
	refused.Wait()
	h.wantStarts(refusedToken, 0)
	dropped = h.oneLineOf(refusedToken, "the drop line of the lifecycle refusal", dropFields...)
	wantTime(t, dropped, "due", field(t, refusedJoin, "due").Time())
	if cause, _ := field(t, dropped, "cause").Any().(error); !errors.Is(cause, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("the drop line of the lifecycle refusal names cause %v, want the refusal %v: %+v",
			field(t, dropped, "cause"), treelifecycle.ErrCleanupReserved, dropped.attrs)
	}

	// The other queue's launch joins; two of the message queue join after it, each passing it.
	other := h.machineFor(wakeClaim(otherToken, StateQueued))
	h.mustPostTo(other, RequestSpawn{Claim: otherToken})
	otherJoin := h.wantJoinLine(other, "other", 0, 0, 0, 1)
	messageWake := func(token claim.Token) *Machine {
		m := h.machineFor(wakeClaim(token, StateSuspended))
		h.mustPostTo(m, MessageMarked{Claim: token, At: h.clock.Now()})
		h.mustPostTo(m, RequestRuleResume{Claim: token, Reason: "an Envoy message waits for its role"})
		return m
	}
	first := messageWake(firstMessage)
	h.wantJoinLine(first, "message", 0, 1, 1, 1)
	second := messageWake(nextMessage)
	h.wantJoinLine(second, "message", 1, 1, 2, 1)
	behind := h.machineFor(wakeClaim(behindToken, StateQueued))
	h.mustPostTo(behind, RequestSpawn{Claim: behindToken})
	h.wantJoinLine(behind, "other", 3, 0, 2, 2)

	// The first message wake, ahead of the other queue's under the share rule, leaves.
	h.mustPostTo(first, RequestSuspend{Claim: firstMessage, Reason: "the operator drains it", By: SuspendedByOperator})

	// The next turn is the second message wake's, and the one after it the other queue's, whose
	// timer arms the turn behind it held back.
	h.clock.Advance(waitingAt(t, second).Sub(h.clock.Now()))
	second.Wait()
	h.wantStarts(nextMessage, 1)
	h.wantStarts(otherToken, 0)
	hold.Store(int64(turnHeld))
	h.clock.Advance(waitingAt(t, other).Sub(h.clock.Now()))
	other.Wait()
	hold.Store(0)
	h.wantStarts(otherToken, 1)

	ran := h.ranLineOf(otherToken)
	wantTime(t, ran, "dueAtJoin", field(t, otherJoin, "due").Time())
	wantInt(t, ran, "passedBy", 2)
	wantInt(t, ran, "leftAhead", 1)
	if got, want := field(t, ran, "laterThanDue").Duration(), wakeInterval+wakePart; got != want {
		t.Fatalf("the wake ran line names laterThanDue=%s, want %s: two passes less one leave is one turn later", got, want)
	}
	if late, held := ran.attr("turnLate"); held {
		t.Fatalf("the wake ran line of a turn that came on time names turnLate=%s", late)
	}
	if lines := h.linesOf(otherToken, dropFields...); len(lines) != 0 {
		t.Fatalf("the launch that ran wrote drop lines %+v, want none", lines)
	}

	// The turn behind it comes two intervals after the moment the limiter reserved for it.
	reserved := waitingAt(t, behind)
	h.clock.Advance(reserved.Sub(h.clock.Now()))
	behind.Wait()
	h.wantStarts(behindToken, 0)
	h.clock.Advance(turnHeld)
	behind.Wait()
	h.wantStarts(behindToken, 1)
	ran = h.ranLineOf(behindToken)
	if got := field(t, ran, "turnLate").Duration(); got != turnHeld {
		t.Fatalf("the wake ran line of a turn held back %s names turnLate=%s", turnHeld, got)
	}
	wantInt(t, ran, "passedBy", 0)
	wantInt(t, ran, "leftAhead", 1)
}
