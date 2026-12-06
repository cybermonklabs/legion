package daemon

// The before-merge booted proof of the two priority classes. The two upgrade cases boot separate
// daemons: a new zero-turn release whose metadata is deliberately damaged, and a genuine old
// released row. No production pacer or machine is built separately from run.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABootedDaemonServesP0WakesThreeTurnsInFourAndStillLetsOutWakesBelowP0(t *testing.T) {
	t.Parallel()
	t.Run("classes-queues-priority-observations-and-bounds", pacingClassProof)
	t.Run("one-old-held-row-released-at-once-then-damaged", pacingDamagedReleaseProof)
	t.Run("previous-release-raw-due-row", pacingLegacyReleaseProof)
}

// publishPriority publishes the same issue.updated shape as p0StartLive.handOver, but keeps the
// already-running issue's status and changes only its priority observation. liveDispatch's reads
// deliberately stay at last_seq=1; the explicit event has an increasing sequence of its own.
func (r *pacingLive) publishPriority(issue string, priority liveDispatchPriority, seq int64) uint64 {
	r.t.Helper()
	r.board.prioritize(issue, priority)
	r.board.mu.Lock()
	body := r.board.issueBody(issue)
	r.board.mu.Unlock()
	at := time.Now().UTC().Format(time.RFC3339Nano)
	body["last_seq"], body["changed"] = seq, []string{"priority", "resolved_priority", "priority_from"}
	body["claim"], body["blocked_by"], body["ancestors"] = nil, []string{}, []string{}
	body["created_at"], body["updated_at"], body["closed_at"] = at, at, nil
	payload, err := json.Marshal(map[string]any{
		"id": seq, "issue_key": issue, "artifact_id": nil, "project": r.cfg.Project, "seq": seq,
		"type": "issue.updated", "actor": map[string]string{"kind": "user", "id": "operator"},
		"notify": false, "created_at": at, "payload": body,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := "notifications.dispatch.issue." + issue + ".issue.updated"
	r.publish(subject, "dispatch", fmt.Sprintf("%s-priority-%d", issue, seq), string(payload))
	stream, err := r.js.Stream(context.Background(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatal(err)
	}
	message, err := stream.GetLastMsgForSubject(context.Background(), subject)
	if err != nil {
		r.t.Fatal(err)
	}
	return message.Sequence
}

// priorityApplied waits for the durable consumer's acknowledgement, not processed_events (the
// latter uses Dispatch's own identity, unlike liveProof.waitProcessed's GitHub envelope identity).
// ApplyFact runs commit hooks before returning; only then does intake acknowledge the message.
func (r *pacingLive) priorityApplied(issue string, priority liveDispatchPriority, seq int64, streamSeq uint64) {
	r.t.Helper()
	stream, err := r.js.Stream(context.Background(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatal(err)
	}
	consumer, err := stream.Consumer(context.Background(), "legion-go-"+r.cfg.Project+"-dispatch")
	if err != nil {
		r.t.Fatal(err)
	}
	testwait.Eventually(r.t, fmt.Sprintf("Dispatch's durable acknowledgement of %s's priority sequence %d", issue, seq), func() bool {
		info, err := consumer.Info(context.Background())
		return err == nil && info.AckFloor.Stream >= streamSeq
	})
	resolved, _ := record.DispatchPriority(priority.resolved)
	r.issues[issue] = pacingObservation{resolved: resolved.String(), seq: seq}
	class := pacingClassOf(priority)
	for _, w := range r.wakes {
		if w.waiting && w.issue == issue {
			w.class = class
		}
	}
	state := r.d.state()
	if got := priorityText(state.Issues[issue].ResolvedPriority); got != resolved.String() {
		r.t.Fatalf("the state resolves %s to %s after the acknowledged observation, want %s", issue, got, resolved.String())
	}
}

func (r *pacingLive) changePriority(issue string, priority liveDispatchPriority, seq int64) {
	r.t.Helper()
	streamSeq := r.publishPriority(issue, priority, seq)
	r.priorityApplied(issue, priority, seq, streamSeq)
	r.checkpoint(fmt.Sprintf("after %s's committed priority sequence %d", issue, seq))
}

// message marks a waiting launch through the real daemon's workflow handlers, using the listener
// report fact the consumer decodes. The commit posts MessageMarked asynchronously. A later inbox
// fence waits for that notification even when a mutant ignores the mark itself.
func (r *pacingLive) message(w *pacingWake) {
	r.t.Helper()
	r.mu.Lock()
	apply := r.apply
	r.mu.Unlock()
	_, err := apply(context.Background(), "listener", "paced-message-"+string(w.key.claim), intake.ListenerWake{
		Kind: intake.ListenerWakeRole, Role: string(w.key.claim), At: r.clock.Now(), Report: "paced-message-" + string(w.key.claim),
	})
	if err != nil {
		r.t.Fatalf("apply the listener's message report for %s: %v", w.name, err)
	}
	fence := make(chan struct{})
	r.supervisor().drained(w.key.claim, fence)
	testwait.Receive(r.t, "the message mark's machine inbox fence", fence)
	w.queue, w.entry = pacingFirst, r.turn
	r.checkpoint("after the committed listener mark of " + w.name)
}

func pacingClassProof(t *testing.T) {
	r := newPacingLive(t, time.Now())
	own := liveDispatchPriority{own: new(0), resolved: new(0)}
	below := liveDispatchPriority{own: new(2), resolved: new(2)}
	inherited := liveDispatchPriority{resolved: new(0), from: "LEGION-900"}
	r.board.place("LEGION-900", "in_progress", "", false)
	r.board.prioritize("LEGION-900", own)

	launch := func(n int, name string, priority liveDispatchPriority, first bool) *pacingWake {
		return r.pacedWake(n, name, priority, first, supervise.WakeLaunch, r.unfinished)
	}
	refresh := func(n int, name string, priority liveDispatchPriority, first bool) *pacingWake {
		return r.pacedWake(n, name, priority, first, supervise.WakePluginRefresh, r.stale)
	}

	// W cannot pass the other launch L in First: their boot order is their token order. W is
	// released while Dispatch's lowering of its issue is not yet delivered; L moves below only
	// after W is out.
	w := launch(101, "pre-apply observation launch", own, true)
	for i := 102; i <= 105; i++ {
		priority := own
		if i%2 == 0 {
			priority = inherited
		}
		launch(i, fmt.Sprintf("P0 First launch %d", i), priority, true)
	}
	lowered := launch(106, "P0 First launch lowered later", own, true)
	var backlog []*pacingWake
	for i := 111; i <= 136; i++ {
		priority := own
		if i%2 == 0 {
			priority = inherited
		}
		backlog = append(backlog, launch(i, fmt.Sprintf("P0 Second launch %d", i), priority, false))
	}
	refill := launch(199, "below class refill", own, false)
	direct := launch(201, "direct Below First message launch", below, true)
	y := launch(202, "priority round-trip machine launch", below, false)
	marked := launch(203, "Below Second launch marked later", below, false)
	later := launch(204, "later Below Second launch", below, false)
	refresh(301, "own P0 Second refresh", own, false)
	refresh(302, "inherited P0 Second refresh", inherited, false)
	refresh(303, "own P0 First refresh", own, true)
	refresh(304, "Below Second refresh", below, false)
	refresh(305, "Below First refresh", below, true)
	var loneBelow []supervise.Claim
	for _, n := range []int{401, 402} {
		issue := r.key(n)
		c := r.owing(n, r.idle(n, issue, api.DaemonAPIVersion()))
		r.root(n, below, c)
		loneBelow = append(loneBelow, c)
	}

	// Restore order is row-id order. Only the first row takes the initial burst; every other
	// restored catch-up and every machine-held place joins behind a pending turn.
	addCatch := func(name, issue, class string, inherited bool) *pacingWake {
		row := r.catchUp(issue)
		return r.expect(name, r.architectKey(issue), issue, class, pacingSecond, inherited, row)
	}
	burst := addCatch("own P0 burst catch-up", backlog[0].issue, pacingP0, false)
	addCatch("inherited P0 catch-up", backlog[1].issue, pacingP0, true)
	delayed := addCatch("delayed-publication catch-up", w.issue, pacingP0, false)
	cy := addCatch("priority round-trip independent catch-up", y.issue, pacingBelow, false)
	r.holdRow(delayed.row)
	r.boot()
	r.judge(r.burstOut(burst))
	r.checkpoint("the full boot line, both classes and both queues")
	state := r.d.state()
	if priorityText(state.Issues[backlog[1].issue].Priority) != "none" ||
		priorityText(state.Issues[backlog[1].issue].ResolvedPriority) != "P0" || state.Issues[backlog[1].issue].PriorityFrom != inherited.from {
		t.Fatalf("the inherited issue is not served as Dispatch's inherited P0: %+v", state.Issues[backlog[1].issue])
	}

	// Dispatch lowers W's issue now: its stand-in serves P2 from here on, but the event carrying
	// the change is not delivered until W is out, so the scheduler has not applied it, and no
	// transaction or issue lock is held meanwhile. Nothing else writes a recorded issue's priority
	// in that window: only Dispatch's events and the boot's listing do. The controller tick's
	// reads carry no priority (intake.IssueStatus), the repository follow writes only the
	// repository (followListing, ApplyRepositoryChange), and a recovery takes no recorded issue
	// (recoverRepositories). So W must leave under the observation in force, P0 at sequence 1,
	// which judge holds its line's class, resolvedPriority and prioritySeq to.
	r.board.prioritize(w.issue, below)
	for w.waiting {
		r.judge(r.turnOut())
	}
	if got := priorityText(r.d.state().Issues[w.issue].ResolvedPriority); got != "P0" {
		t.Fatalf("the state resolves %s to %s before Dispatch's lowering was delivered, want the applied P0", w.issue, got)
	}
	sequence := r.publishPriority(w.issue, below, 10)
	r.priorityApplied(w.issue, below, 10, sequence)
	r.checkpoint("after the delayed lowering applies to the still-waiting independent catch-up")

	if !lowered.waiting || r.turn < 1 || !r.clock.Now().After(r.origin) {
		t.Fatal("the lowered launch must still wait after at least one turn and a clock move")
	}
	r.changePriority(lowered.issue, below, 10)
	lowered.entry = r.turn
	r.judge(r.turnOut())
	if !marked.waiting || r.turn < 1 || !r.clock.Now().After(r.origin) {
		t.Fatal("the marked launch must still wait after at least one turn and a clock move")
	}
	r.message(marked)

	// Both the machine-held place and the independent outbox place make this round trip while
	// still waiting. D joined after each at boot; the return appends both behind D in Below/Second.
	r.changePriority(y.issue, own, 10)
	for range 2 {
		r.judge(r.turnOut())
	}
	if !y.waiting || !cy.waiting {
		t.Fatal("both places must remain waiting through the priority raise and lower")
	}
	r.changePriority(y.issue, below, 11)

	publishedDelayed := false
	for {
		first, second := r.queued()
		if first[pacingBelow]+second[pacingBelow] == 0 {
			break
		}
		if first[pacingP0]+second[pacingP0] == 0 {
			t.Fatal("P0 backlog emptied while a Below wake still waited")
		}
		turn := r.turnOut()
		if turn.wake == delayed {
			// Its release is now irrevocably Below/P2/10, although publication is still held.
			// Raising the issue after release must not rewrite any field of that turn.
			r.changePriority(w.issue, own, 11)
			r.releaseRow(delayed.row)
			r.makeDue(delayed.row)
			publishedDelayed = true
		}
		r.judge(turn)
	}
	if !publishedDelayed {
		t.Fatal("the delayed catch-up was never let out and published")
	}
	r.before(later, y, cy)

	// A lone P0 class takes every turn, even beyond three in a row. Lowering Q then refills the
	// empty Below class during that P0 run: Q takes the very next turn, while P0 still waits.
	for r.p0Run < 5 {
		r.judge(r.turnOut())
	}
	if !refill.waiting {
		t.Fatal("the refill launch was released before the lone-class exercise ended")
	}
	r.changePriority(refill.issue, below, 10)
	turn := r.turnOut()
	if turn.wake != refill || turn.p0Waiting == 0 {
		t.Fatalf("a class refilled during a P0 run did not take the next turn: %+v", turn)
	}
	r.judge(turn)
	// Drain the remaining P0 places, then refill an idle pacing line with only Below work.
	// Both classes, not just P0, must be work-conserving when the other class is empty.
	for len(r.waitingKeys()) > 0 {
		r.judge(r.turnOut())
	}
	// Every wake of the mixed line has left now, the P0 Second refreshes among the last. The P0
	// drain let out P0 places alone, so the refill's turn is still the last Below/Second exit, and
	// P0 places waited at it.
	pacingRequireCoverage(t, r)
	for i, c := range loneBelow {
		r.deathWake(fmt.Sprintf("lone Below wake %d", i+1), c, true)
	}
	r.checkpoint("only the Below class waits after the P0 class emptied")
	for len(r.waitingKeys()) > 0 {
		r.judge(r.turnOut())
	}

	for _, message := range []*pacingWake{direct, marked, lowered} {
		r.pacingBound(message)
	}
	for _, diagnostic := range []*pacingWake{marked, lowered} {
		if diagnostic.out.index <= diagnostic.entry || diagnostic.entry < 1 || diagnostic.out.line["turnsWaited"] != float64(diagnostic.out.index) ||
			!pacingTime(t, diagnostic.name, diagnostic.out.line, "joinedAt").Equal(r.origin) {
			t.Fatalf("the later transition reset the original join diagnostic for %s: %v", diagnostic.name, diagnostic.out.line)
		}
	}
}

// Check that the property checks actually encountered every required kind and both queue-share
// decisions, rather than passing a conditional assertion with an empty antecedent.
func pacingRequireCoverage(t *testing.T, r *pacingLive) {
	t.Helper()
	kinds := map[string]bool{}
	queues := map[string]int{}
	mixed := 0
	lastBelowSecond := (*pacingTurn)(nil)
	for _, turn := range r.turns {
		kinds[turn.class+"/"+string(turn.wake.key.kind)] = true
		if turn.first > 0 && turn.second > 0 {
			queues[turn.class+"/"+turn.queue]++
		}
		if turn.p0Waiting > 0 && turn.belowWaiting > 0 {
			mixed++
		}
		if turn.class == pacingBelow && turn.queue == pacingSecond {
			lastBelowSecond = turn
		}
	}
	for _, class := range []string{pacingP0, pacingBelow} {
		for _, kind := range []string{"launch", "plugin-refresh", "catch-up"} {
			if !kinds[class+"/"+kind] {
				t.Fatalf("no %s %s was observed", class, kind)
			}
		}
		for _, queue := range []string{pacingFirst, pacingSecond} {
			if queues[class+"/"+queue] == 0 {
				t.Fatalf("no %s/%s turn was observed while both queues held a wake", class, queue)
			}
		}
	}
	if mixed < 16 || lastBelowSecond == nil || lastBelowSecond.p0Waiting == 0 {
		t.Fatalf("need repeated mixed-class cycles and a final Below/Second exit before P0 empties: mixed=%d last=%+v", mixed, lastBelowSecond)
	}
	for _, kind := range []supervise.WakeKind{supervise.WakeLaunch, supervise.WakePluginRefresh, supervise.WakeCatchUp} {
		own, inherited := false, false
		for _, turn := range r.turns {
			if turn.class == pacingP0 && turn.wake.key.kind == kind {
				if turn.wake.inherited {
					inherited = true
				} else {
					own = true
				}
			}
		}
		if !own || !inherited {
			t.Fatalf("%s must exercise own and inherited P0: own=%t inherited=%t", kind, own, inherited)
		}
	}
}

func pacingDamagedReleaseProof(t *testing.T) {
	r := newPacingLive(t, time.Now())
	// The supervising seam runs after the durable daemon start, before claims or catch-up
	// places are restored. Align the fixture clock there, so no assumed wall-clock boot bound
	// decides whether the actual release is after startup. No turn has been consumed yet.
	supervising := r.o.supervising
	r.o.supervising = func(sup *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.clock.advanceTo(time.Now().UTC().Truncate(time.Millisecond).Add(time.Millisecond))
		r.origin = r.clock.Now()
		supervising(sup, apply)
	}
	issue := r.key(1)
	c := r.idle(1, issue, api.DaemonAPIVersion())
	r.root(1, liveDispatchPriority{own: new(0), resolved: new(0)}, c)
	old := r.origin.Add(-10 * time.Minute)
	row := pacedCatchUp(t, r.st.Pool(), r.records, issue, 1, old, record.CatchUpHeldAt)
	r.holdRow(row)
	r.boot()
	payload, next := r.pacedJSON(row)
	if payload["paced_turns"] != float64(0) || next.Equal(record.CatchUpHeldAt) {
		t.Fatalf("the sole old-held row did not take the idle burst's immediate release: %v, next_at=%s", payload, next)
	}
	actual := pacingTime(t, "the sole released row", payload, "paced_at")
	started := r.d.state().Daemon.StartedAt
	if !actual.Equal(r.origin) || actual.Before(started) || !old.Before(started) {
		t.Fatalf("release=%s, daemon start=%s, old hold=%s; need actual post-start release, not the old hold", actual, started, old)
	}
	if len(r.d.state().WakesWaiting) != 0 || len(r.rt.launches()) != 0 {
		t.Fatal("another paced wake consumed the isolated fixture's initial turn")
	}
	if _, err := r.st.Pool().Exec(context.Background(), `update outbox set payload = payload - 'paced_let' where id = $1`, row); err != nil {
		t.Fatal(err)
	}
	r.releaseRow(row)
	r.makeDue(row)
	line := testwait.Until(t, "the same damaged zero-turn row's catch-up line", func() (map[string]any, bool) {
		lines := r.linesOf(r.architectKey(issue), true)
		if len(lines) == 0 {
			return nil, false
		}
		return lines[0], true
	})
	if line["legacyPacing"] != true || line["turnsWaited"] != float64(0) || line["waited"] != false {
		t.Fatalf("damaged zero-turn release lost zero turns/wait or its legacy marker: %v", line)
	}
	// The release came after the daemon's start (checked above), so the production cutoff, which
	// exempts only a legacy-marked let-out before the first start, rejects this line.
	if !pacingTime(t, "damaged new row", line, "letOutAt").Equal(actual) {
		t.Fatalf("metadata loss replaced the actual release with paced_from: %v", line)
	}
	if _, named := line["joinedAt"]; named {
		t.Fatalf("metadata loss invented joinedAt: %v", line)
	}
	pacingOneDelivery(t, r, issue, row)
}

func pacingLegacyReleaseProof(t *testing.T) {
	r := newPacingLive(t, time.Now())
	issue := r.key(1)
	c := r.idle(1, issue, api.DaemonAPIVersion())
	r.root(1, liveDispatchPriority{own: new(0), resolved: new(0)}, c)
	storedAt, storedFrom := r.origin.Add(-20*time.Minute), r.origin.Add(-21*time.Minute)
	row := pacedCatchUp(t, r.st.Pool(), r.records, issue, 1, storedFrom, storedAt)
	// Seed exactly the old wire shape. Do not construct the new PacedTurns pointer or a Let:
	// the same source must compile and decode on frozen main.
	if _, err := r.st.Pool().Exec(context.Background(), `update outbox set payload = (payload - 'paced_let') ||
		jsonb_build_object('paced_at', $2::text, 'paced_from', $3::text, 'paced_turns', 7) where id = $1`,
		row, storedAt.Format(time.RFC3339Nano), storedFrom.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	r.boot()
	line := testwait.Until(t, "the previous release's raw due catch-up to deliver and log", func() (map[string]any, bool) {
		lines := r.linesOf(r.architectKey(issue), true)
		if len(lines) == 0 {
			return nil, false
		}
		return lines[0], true
	})
	if line["legacyPacing"] != true || line["turnsWaited"] != float64(7) || line["waitedFor"] != float64(time.Minute) ||
		!pacingTime(t, "true legacy row", line, "letOutAt").Equal(storedAt) {
		t.Fatalf("the true legacy line lost its stored time, turns, wait or marker: %v", line)
	}
	for _, field := range []string{"class", "queue", "p0Waiting", "belowWaiting", "p0Run", "resolvedPriority", "prioritySeq", "joinedAt"} {
		if _, invented := line[field]; invented {
			t.Fatalf("the true legacy row invented unavailable %s from the current P0 issue: %v", field, line)
		}
	}
	pacingOneDelivery(t, r, issue, row)
}

func pacingOneDelivery(t *testing.T, r *pacingLive, issue string, row int64) {
	t.Helper()
	testwait.Eventually(t, "the delivered catch-up row to finish durably", func() bool {
		var exists bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from outbox where id = $1)`, row).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		return !exists
	})
	if notices := r.architectNotices(issue, "catch-up"); len(notices) != 1 {
		t.Fatalf("the seeded catch-up delivered %d times, want exactly once: %+v", len(notices), notices)
	}
	if lines := r.linesOf(r.architectKey(issue), true); len(lines) != 1 {
		t.Fatalf("the seeded catch-up wrote %d wake lines, want exactly once", len(lines))
	}
}
