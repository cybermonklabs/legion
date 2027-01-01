package daemon

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The tester's checks of INFRA-8609, the lost answer (#21511): an architect hears once that its wait on a person ended,
// also when the issue's next generation starts, or the issue leaves the workflow and comes back, before the daemon could
// tell it. They run on the rig of the ended-wait tests (ewjRig) and add these events: the issue's next generation starts
// ("gen"), the issue leaves the workflow ("leave") and comes back with ("back") or without ("back-same") a new generation,
// the wait is replaced by a new declaration ("replace"), the agent works a turn of its own ("own-turn", "turn-end"), a
// launched session says that it is ready ("ready"), and the rows of starts or of messages run alone ("rows", "msgs").
//
// A word is named by its declaration (latKey), so a wait that is declared again is a new word. After an acknowledgement
// or a replacement, nothing more of the old word may be said: the architect may take at most what it was told by then.

// latBoard is the board of the ended-wait tests, and shows the status that the issue left the workflow for.
type latBoard struct {
	*ewjBoard
	mu     sync.Mutex
	status string
}

func (b *latBoard) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.ewjBoard.WorkflowSnapshot(ctx, issue)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err == nil && b.status != "" {
		snapshot.Status = b.status
	}
	return snapshot, err
}

type latReads struct {
	dispatch.TaskIssueClient
	board *latBoard
}

func (c latReads) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return c.board.WorkflowSnapshot(ctx, issue)
}

// latClosed is a word whose wait was acknowledged or replaced, and what the architect was told of it by then.
type latClosed struct {
	key, how string
	said     int
	reported bool
}

type latRig struct {
	*ewjRig
	lb       *latBoard
	status   string // the issue's status in the workflow
	left     bool
	turn     bool
	moved    bool // a generation rose, or the issue left the workflow
	newer    bool
	closed   []*latClosed
	reported map[string]bool
}

func newLATRig(t *testing.T, byCommand bool, waits ...ewjWait) *latRig {
	t.Helper()
	e := newEWJRig(t, byCommand, waits...)
	r := &latRig{ewjRig: e, lb: &latBoard{ewjBoard: e.board}, reported: map[string]bool{}}
	e.runner.dispatch = r.lb
	e.w.dispatch = r.lb
	e.w.taskIssues.client = latReads{board: r.lb}
	if err := e.pool.QueryRow(e.ctx, `select status from issues where key = $1`, pathRoot).Scan(&r.status); err != nil {
		t.Fatalf("UNKNOWN: read the status of %s: %v", pathRoot, err)
	}
	return r
}

// latKey names the word of a wait's end by its declaration, as the word itself does.
func latKey(w ewjWait) string {
	if w.byDeadline {
		return fmt.Sprintf("wait_id=%s and deadline_event_id=%d", w.id, w.declared)
	}
	return fmt.Sprintf("wait_id=%s and answer_event_id=%d", w.id, w.declared+4)
}

// heardOf counts the tasks that the agent took and the messages sent to it that hold the word.
func (r *latRig) heardOf(key string) int {
	n := 0
	for _, task := range r.takes {
		n += strings.Count(task, key)
	}
	for _, sent := range r.sent {
		n += strings.Count(sent.Text, key)
	}
	return n
}

// said is what the architect was told of the word: what it heard, and a task typed to it that it has not taken.
func (r *latRig) said(key string) int {
	n := r.heardOf(key)
	if p := r.machine.Claim().Pending; p != nil && !p.DeliveredAt.IsZero() && p.ConfirmedAt.IsZero() && strings.Contains(p.Task, key) {
		n++
	}
	return n
}

func (r *latRig) generation() (int64, int64) {
	var generation, tree int64
	if err := r.pool.QueryRow(r.ctx, `select generation, tree_generation from issues where key = $1`, pathRoot).Scan(&generation, &tree); err != nil {
		r.t.Fatalf("UNKNOWN: read the generation of %s: %v", pathRoot, err)
	}
	return generation, tree
}

// move writes the issue's row as a change of its status does; a raise starts the issue's next generation.
func (r *latRig) move(status string, raise int) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `update issues set status = $2, generation = generation + $3, tree_generation = tree_generation + $3
		where key = $1`, pathRoot, status, raise); err != nil {
		r.t.Fatalf("move %s to %s: %v", pathRoot, status, err)
	}
	r.lb.mu.Lock()
	r.lb.status = ""
	if status != r.status {
		r.lb.status = status
	}
	r.lb.mu.Unlock()
	r.board.mu.Lock()
	r.board.version++
	r.board.mu.Unlock()
	generation, tree := r.generation()
	r.note("the issue is %s at generation %d, tree generation %d", status, generation, tree)
}

func (r *latRig) apply(ev string) string {
	r.t.Helper()
	switch ev {
	case "gen":
		r.move(r.currentStatus(), 1)
		r.moved = true
		return ev
	case "leave":
		if r.left {
			return ev + " (none: out already)"
		}
		r.move("backlog", 0)
		r.left, r.moved = true, true
		return ev
	case "back", "back-same":
		if !r.left {
			return ev + " (none: in the workflow)"
		}
		raise := 1
		if ev == "back-same" {
			raise = 0
		}
		r.move(r.status, raise)
		r.left = false
		r.read()
		return ev
	case "replace":
		return r.replace()
	case "ack":
		var keys []string
		for _, w := range r.waits() {
			if w.ended && !w.acked {
				keys = append(keys, latKey(w))
			}
		}
		said := map[string]int{}
		for _, key := range keys {
			said[key] = r.said(key)
		}
		name := r.ewjRig.apply(ev)
		if name == ev {
			for _, key := range keys {
				r.closed = append(r.closed, &latClosed{key: key, how: "acknowledged", said: said[key]})
			}
		}
		return name
	case "own-turn":
		r.settle()
		held := r.machine.Claim()
		if r.turn || (held.State != supervise.StateReady && held.State != supervise.StateIdle) {
			return fmt.Sprintf("%s (none: the agent is %s)", ev, held.State)
		}
		if err := r.machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: r.token}); err != nil {
			return fmt.Sprintf("%s (refused: %v)", ev, err)
		}
		r.settle()
		r.turn = true
		return fmt.Sprintf("%s (the agent is %s)", ev, r.machine.Claim().State)
	case "turn-end":
		if !r.turn {
			return ev + " (none: no turn)"
		}
		endTurn(r.ctx, r.t, r.machine, r.token)
		r.turn = false
		return ev
	case "ready":
		r.settle()
		if held := r.machine.Claim(); held.State != supervise.StateLaunching {
			return fmt.Sprintf("%s (none: the agent is %s)", ev, held.State)
		}
		r.connect(pathRoot, claim.RoleArchitect)
		launch := r.machine.Claim().Generation
		applyFact(r.t, r.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", r.token, launch),
			intake.ClaimReady{Issue: pathRoot, Role: claim.RoleArchitect, Launch: launch}, r.engine, r.admission)
		return ev
	case "rows":
		r.runs(record.OutboxKindSupervise)
		return ev
	case "msgs":
		r.runs(record.OutboxKindAgentMessage)
		return ev
	case "newer":
		r.newer = true
	}
	return r.ewjRig.apply(ev)
}

func (r *latRig) currentStatus() string {
	if r.left {
		return "backlog"
	}
	return r.status
}

// replace declares again each wait that ended and is not acknowledged: the board shows a new declaration that has not
// ended, and the word of the old one may be said no more.
func (r *latRig) replace() string {
	var keys []string
	for _, w := range r.waits() {
		if w.ended && !w.acked {
			keys = append(keys, latKey(w))
		}
	}
	if len(keys) == 0 {
		return "replace (none: no wait ended)"
	}
	said := map[string]int{}
	for _, key := range keys {
		said[key] = r.said(key)
	}
	r.board.mu.Lock()
	for _, w := range r.board.waits {
		if w.ended && !w.acked {
			w.declared += 100
			w.ended, w.endedAt = false, 0
		}
	}
	r.board.version++
	r.board.mu.Unlock()
	for _, key := range keys {
		r.closed = append(r.closed, &latClosed{key: key, how: "replaced", said: said[key]})
	}
	return "replace"
}

func (r *latRig) fault(line string) {
	if !r.reported[line] {
		r.reported[line] = true
		r.faults = append(r.faults, line)
	}
}

// saidTwiceOrLate is what is wrong with the words at this moment: a word heard twice, or said after its wait was
// acknowledged or replaced.
func (r *latRig) saidTwiceOrLate() []string {
	var bad []string
	for _, w := range r.waits() {
		if n := r.heardOf(latKey(w)); n > 1 {
			bad = append(bad, fmt.Sprintf("the architect heard %d times that %s ended (%s)", n, w.id, latKey(w)))
		}
	}
	for _, c := range r.closed {
		n := r.heardOf(c.key)
		if n > 1 {
			bad = append(bad, fmt.Sprintf("the architect heard %d times the word %s", n, c.key))
		}
		if n > c.said {
			bad = append(bad, fmt.Sprintf("the word %s was said after its wait was %s: heard %d times, told %d times before", c.key, c.how, n, c.said))
		}
	}
	return bad
}

func (r *latRig) play(events []string) {
	r.t.Helper()
	for _, ev := range events {
		before, took, wasLeft := r.machine.Claim(), len(r.takes), r.left
		_, wordsBefore := r.starts()
		name := r.apply(ev)
		r.drain()
		r.settle()
		after := r.machine.Claim()
		_, wordsAfter := r.starts()
		r.events = append(r.events, name)
		if before.StopHolds() && !after.StopHolds() && !ewjLifts[ev] {
			r.fault(fmt.Sprintf("%s lifted a person's stop", name))
		}
		if after.StopHolds() && after.State != supervise.StateQueued && !supervise.IsGone(after.State) {
			r.fault(fmt.Sprintf("after %s a person's stop holds and the architect is %s", name, after.State))
		}
		if before.StopHolds() && after.StopHolds() && len(r.takes) > took {
			r.fault(fmt.Sprintf("while a person's stop held, %s let the agent take %.120q", name, r.takes[len(r.takes)-1]))
		}
		if before.StopHolds() && after.StopHolds() && wordsAfter > wordsBefore {
			r.fault(fmt.Sprintf("CLAIM: while a person's stop held, %s queued %d words of an ended wait", name, wordsAfter-wordsBefore))
		}
		if name == "gen" && wordsBefore > 0 {
			r.reached["a raise with a word queued"] = true
		}
		if wasLeft && r.left && wordsAfter < wordsBefore {
			r.reached["a word's start ended while the issue was out"] = true
		}
		if strings.HasPrefix(name, "back") && wordsAfter > wordsBefore {
			r.reached["the return queued a word"] = true
		}
		for _, line := range r.saidTwiceOrLate() {
			r.fault("after " + name + ": " + line)
		}
	}
}

// rest ends a turn that is open and brings the issue back to the workflow, then rests as the ended-wait tests do.
func (r *latRig) rest() {
	r.t.Helper()
	if r.turn {
		endTurn(r.ctx, r.t, r.machine, r.token)
		r.turn = false
		r.events = append(r.events, "(rest: turn-end)")
	}
	if r.left {
		r.events = append(r.events, "(rest: "+r.apply("back")+")")
	}
	r.ewjRig.rest()
}

// verdict is what is wrong at rest, as in the ended-wait tests, with each word named by its declaration. The steps are
// judged only in orders in which no generation rose, the issue did not leave, and no newer start ran.
func (r *latRig) verdict(final bool) []string {
	r.t.Helper()
	bad := r.saidTwiceOrLate()
	seen := r.readAt.Load()
	for _, w := range r.waits() {
		n := r.heardOf(latKey(w))
		switch {
		case !w.ended && n > 0:
			bad = append(bad, fmt.Sprintf("%s did not end, and the architect heard %d times that it ended", latKey(w), n))
		case w.ended && !w.acked && n == 0 && (final || seen >= w.endedAt):
			bad = append(bad, fmt.Sprintf("%s ended at version %d of the board, the daemon's reads applied version %d, and the architect never heard that it ended",
				latKey(w), w.endedAt, seen))
		}
	}
	if steps, words := r.starts(); steps+words != 0 {
		bad = append(bad, fmt.Sprintf("%d starts of steps and %d starts of words still wait at rest", steps, words))
	}
	if r.machine.Claim().StopHolds() {
		bad = append(bad, "a person's stop still holds at rest, after a retry")
	}
	if !r.byCommand && !r.moved && !r.newer {
		for _, ask := range r.raised {
			if n := r.timesTaken(ask); n > 1 {
				bad = append(bad, fmt.Sprintf("STEP: the agent took the step of %s %d times", ask, n))
			}
		}
		if now := r.raised[len(r.raised)-1]; r.timesTaken(now) != 1 {
			bad = append(bad, fmt.Sprintf("STEP: the agent took the step of now, %s, %d times", now, r.timesTaken(now)))
		}
	}
	return bad
}

func (r *latRig) judge(what string) {
	r.t.Helper()
	r.rest()
	before := r.verdict(false)
	r.read()
	r.work()
	after := r.verdict(true)
	held := r.machine.Claim()
	generation, tree := r.generation()
	r.note("at rest the architect is %s, holds %+v, the stop holds: %t; it took %d tasks, was sent %d messages; waits %+v; reads applied version %d; generation %d, tree generation %d; events %s",
		held.State, held.Pending, held.StopHolds(), len(r.takes), len(r.sent), r.waits(), r.readAt.Load(), generation, tree, strings.Join(r.events, ", "))
	var bad []string
	bad = append(bad, r.faults...)
	for _, b := range before {
		bad = append(bad, "before the last read: "+b)
	}
	for _, b := range after {
		bad = append(bad, "after the last read: "+b)
	}
	if len(bad) > 0 {
		r.t.Errorf("after %s:\n  %s", what, strings.Join(bad, "\n  "))
	}
}

var latWeights = func() []struct {
	ev     string
	weight int
} {
	weights := append([]struct {
		ev     string
		weight int
	}{}, ewjWeights...)
	return append(weights, struct {
		ev     string
		weight int
	}{"gen", 3}, struct {
		ev     string
		weight int
	}{"leave", 2})
}()

// latSequence draws n events. A leave brings a return with the next generation one to four events later.
func latSequence(rng *rand.Rand, n int) []string {
	total := 0
	for _, w := range latWeights {
		total += w.weight
	}
	var events []string
	backIn := -1
	for len(events) < n {
		if backIn == 0 {
			events = append(events, "back")
			backIn = -1
			continue
		}
		pick := rng.IntN(total)
		for _, w := range latWeights {
			if pick >= w.weight {
				pick -= w.weight
				continue
			}
			if w.ev == "leave" && backIn > 0 {
				break
			}
			if backIn > 0 {
				backIn--
			}
			events = append(events, w.ev)
			if w.ev == "leave" {
				backIn = 1 + rng.IntN(4)
			}
			break
		}
	}
	return events
}

const latSeeds = 120

// TestLATRandomOrders plays random orders of the ended-wait tests' events and of the new ones around two waits of a
// typed architect, then lets everything rest. At rest each ended wait that still stands was heard exactly once; while
// a person's stop held, nothing launched the architect and nothing but a retry, a fresh session or a newer start lifted it.
func TestLATRandomOrders(t *testing.T) {
	t.Parallel()
	var raised, endedOut, returned atomic.Int64
	t.Cleanup(func() {
		t.Logf("OBSERVED: of %d orders, %d had a raise with a word queued, %d had a word's start end while the issue was out, %d had a return that queued a word",
			latSeeds, raised.Load(), endedOut.Load(), returned.Load())
		if raised.Load() == 0 || endedOut.Load() == 0 || returned.Load() == 0 {
			t.Error("UNKNOWN: the orders did not reach each new case, so they show nothing of it")
		}
	})
	for seed := range latSeeds {
		t.Run(fmt.Sprintf("seed %03d", seed), func(t *testing.T) {
			t.Parallel()
			r := newLATRig(t, false, ewjAnswerWait(), ewjDeadlineWait())
			r.play(latSequence(rand.New(rand.NewPCG(uint64(seed), 21511)), 16))
			if r.reached["a raise with a word queued"] {
				raised.Add(1)
			}
			if r.reached["a word's start ended while the issue was out"] {
				endedOut.Add(1)
			}
			if r.reached["the return queued a word"] {
				returned.Add(1)
			}
			r.judge(strings.Join(r.events, ", "))
		})
	}
}

// TestLATNamedOrders plays the orders that the assignment names, for a typed architect.
func TestLATNamedOrders(t *testing.T) {
	t.Parallel()
	given := []string{"takes", "outbox", "takes", "outbox"}
	with := func(head []string, tail ...string) []string { return append(append([]string{}, head...), tail...) }
	for name, events := range map[string][]string{
		"the generation rises before the read":                                 {"answer", "gen", "read", "outbox"},
		"the generation rises between the read and the row":                    {"answer", "read", "gen", "outbox"},
		"the generation rises between the read and the row, the task taken":    with(given, "answer", "read", "gen", "outbox"),
		"the deadline, a raise between the read and the row":                   {"read", "deadline", "outbox", "read", "gen", "outbox", "outbox"},
		"the word is given, its end not stored, a raise, the row again":        with(given, "answer", "read", "unstored", "gen", "outbox", "read"),
		"the word is given and taken, its end not stored, a raise, the row":    with(given, "answer", "read", "unstored", "takes", "gen", "outbox", "read"),
		"the word is given, its end not stored, a raise, a read, then the row": with(given, "answer", "read", "unstored", "gen", "read", "outbox", "read"),
		"two raises between the read and the row":                              {"answer", "read", "gen", "gen", "outbox"},
		"a raise, the row, another raise":                                      {"answer", "read", "gen", "outbox", "gen", "outbox", "read"},
		"a raise while the word waits behind a task, then the task is taken":   {"answer", "read", "outbox", "gen", "takes", "outbox"},
		"a raise under a stop after the word's row ended, then a retry":        {"answer", "read", "outbox", "stop", "outbox", "gen", "retry"},
		"a raise under a stop before the word's row ran, then a retry":         {"answer", "read", "outbox", "stop", "gen", "outbox", "retry"},
		"a raise under a stop, a retry before the word's row":                  {"answer", "read", "stop", "gen", "retry", "outbox"},
		"the wait ends under the stop, a raise, a retry":                       {"stop", "answer", "read", "outbox", "gen", "retry"},
		"the issue leaves while the word waits behind a task, back with a new generation": {"answer", "read", "outbox", "leave", "outbox",
			"back", "outbox"},
		"the issue leaves while the word waits behind a task, back in the same generation": {"answer", "read", "outbox", "leave", "outbox",
			"back-same", "outbox"},
		"the issue leaves before the word's row ran, back":                           {"answer", "read", "leave", "back", "outbox"},
		"the issue leaves before the word's row ran, back in the same generation":    {"answer", "read", "leave", "back-same", "outbox"},
		"the wait ends while the issue is out":                                       {"leave", "answer", "read", "outbox", "back", "outbox"},
		"the issue leaves, the word ends there, acknowledged while out":              {"answer", "read", "outbox", "leave", "outbox", "ack", "back", "outbox"},
		"the issue leaves, the word ends there, replaced while out":                  {"answer", "read", "outbox", "leave", "outbox", "replace", "back", "outbox"},
		"acknowledged between the read and the row, after a raise":                   {"answer", "read", "gen", "ack", "outbox"},
		"replaced between the read and the row, after a raise":                       {"answer", "read", "gen", "replace", "outbox"},
		"replaced between the read and the row, the replacement ends":                {"answer", "read", "gen", "replace", "outbox", "answer", "read", "outbox"},
		"the issue leaves under a stop after the word's row ended, back, a retry":    {"answer", "read", "outbox", "stop", "outbox", "leave", "back", "retry"},
		"the issue leaves under a stop before the word's row ran, back, a retry":     {"answer", "read", "outbox", "stop", "leave", "outbox", "back", "retry"},
		"the wait ends under a stop, the issue leaves and comes back, a retry":       {"stop", "answer", "read", "leave", "back", "retry"},
		"the word is given, its end not stored, the issue leaves, the row, back":     with(given, "answer", "read", "unstored", "leave", "outbox", "back", "read"),
		"the word is typed and not taken, the issue leaves, back":                    with(given, "answer", "read", "outbox", "leave", "back", "outbox"),
		"the word waits in the machine during a turn, the turn ends":                 with(given, "own-turn", "answer", "read", "outbox", "turn-end", "outbox"),
		"the word waits in the machine during a turn, the issue leaves, back":        with(given, "own-turn", "answer", "read", "outbox", "leave", "turn-end", "back", "outbox"),
		"the word waits in the machine during a turn, a raise":                       with(given, "own-turn", "answer", "read", "outbox", "gen", "turn-end", "outbox"),
		"the word waits in the machine during a turn, acknowledged":                  with(given, "own-turn", "answer", "read", "outbox", "ack", "turn-end", "outbox"),
		"the word waits in the machine during a turn, replaced":                      with(given, "own-turn", "answer", "read", "outbox", "replace", "turn-end", "outbox"),
		"the word waits in the machine after a death, the issue leaves, ready, back": {"death", "answer", "read", "outbox", "leave", "ready", "back", "outbox"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newLATRig(t, false, ewjAnswerWait(), ewjDeadlineWait())
			r.play(events)
			r.judge(strings.Join(r.events, ", "))
		})
	}
}

// TestLATByCommand plays the orders for an architect that takes its tasks by command: it hears of the end of a wait in
// a message, which the start of the word queues.
func TestLATByCommand(t *testing.T) {
	t.Parallel()
	for name, events := range map[string][]string{
		"a raise between the read and the row":                             {"answer", "read", "gen", "outbox"},
		"a raise between the word's row and its message":                   {"answer", "read", "rows", "gen", "msgs", "outbox"},
		"two raises between the read and the row":                          {"answer", "read", "gen", "gen", "outbox"},
		"a raise under a stop, a retry":                                    {"answer", "read", "stop", "gen", "outbox", "retry"},
		"the issue leaves between the read and the row, back":              {"answer", "read", "leave", "rows", "back", "outbox"},
		"the issue leaves between the read and the row, back, same":        {"answer", "read", "leave", "rows", "back-same", "outbox"},
		"the issue leaves between the word's row and its message, back":    {"answer", "read", "rows", "leave", "msgs", "back", "outbox"},
		"acknowledged between the word's row and its message":              {"answer", "read", "rows", "ack", "msgs", "outbox"},
		"replaced between the read and the row, after a raise":             {"answer", "read", "gen", "replace", "outbox"},
		"the wait ends while the issue is out":                             {"leave", "answer", "read", "outbox", "back", "outbox"},
		"the word's end is not stored, a raise, the row again":             {"answer", "read", "unstored", "gen", "outbox", "read"},
		"the word's end is not stored, the issue leaves, the row, back":    {"answer", "read", "unstored", "leave", "outbox", "back", "read"},
		"the issue leaves under a stop before the word's row, back, retry": {"answer", "read", "stop", "leave", "outbox", "back", "retry"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newLATRig(t, true, ewjAnswerWait(), ewjDeadlineWait())
			r.play(events)
			r.judge(strings.Join(r.events, ", "))
		})
	}
}
