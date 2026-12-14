package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldEvents holds the daemon's reads of one root's Dispatch event log: a proxy in front of the
// fake board that forwards every other request unchanged, and holds a read of
// GET /api/v1/issues/<key>/events until the test releases it or the daemon's own request ends. It
// counts the reads it took, held ones included, as the board counts the requests that reach it.
type heldEvents struct {
	proxy   *httptest.Server
	key     string
	mu      sync.Mutex
	reads   int
	arrived chan struct{}
	hold    chan struct{}
	once    sync.Once
}

// holdEvents puts a proxy in front of the board and points the daemon's configuration at it,
// holding every read of key's event log until the returned release runs, which the test's end
// runs too. It must be called before the boot.
func (r *busRig) holdEvents(key string) *heldEvents {
	r.t.Helper()
	board, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		r.t.Fatalf("parse the board's URL %q: %v", r.cfg.DispatchURL, err)
	}
	held := &heldEvents{key: key, arrived: make(chan struct{}), hold: make(chan struct{})}
	forward := httputil.NewSingleHostReverseProxy(board)
	held.proxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+key+"/events" {
			held.mu.Lock()
			held.reads++
			held.mu.Unlock()
			select {
			case <-held.arrived:
			default:
				close(held.arrived)
			}
			select {
			case <-held.hold:
			case <-req.Context().Done():
				return
			}
		}
		forward.ServeHTTP(w, req)
	}))
	r.t.Cleanup(held.proxy.Close)
	r.t.Cleanup(held.release)
	r.cfg.DispatchURL = held.proxy.URL
	return held
}

// release lets every held read of the key's event log through, and the reads after them.
func (h *heldEvents) release() { h.once.Do(func() { close(h.hold) }) }

// count is how many reads of the key's event log the proxy took, held ones included.
func (h *heldEvents) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads
}

// boundCatchUpRoots seeds two roots in the order record.Issues reads them (by key): A's question
// has a person's answer, and B has an answer too, behind a held read of its event log, which the
// catch-up cannot finish until the test releases it.
func (r *busRig) boundCatchUpRoots() (a, b string, held *heldEvents) {
	r.t.Helper()
	r.cfg.AdmissionCap = 16
	r.board.startCountingReads()
	a, b = r.key(1), r.key(2)
	for _, key := range []string{a, b} {
		r.caughtUpRoot(key, phase.AwaitingPerson, 1,
			&record.Awaiting{Ask: "ask-" + key, Since: record.EventMark{Seq: 6}}, 9)
		r.openQuestion(key, "ask-"+key, 6)
		r.store(r.askAnswered(key, "ask-"+key, 9, busPerson))
	}
	return a, b, r.holdEvents(b)
}

// catchUpCompletions reads the daemon-source completion ids committed for key.
func (r *busRig) catchUpCompletions(key string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(testwait.Context(r.t),
		"select event_id from processed_events where source = $1 and starts_with(event_id, $2) order by event_id",
		catchUpSource, catchUpEventID("caught-up:"+key+":"))
	if err != nil {
		r.t.Fatalf("read %s's catch-up completions: %v", key, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read %s's catch-up completion ids: %v", key, err)
	}
	return ids
}

func TestBootRetriesTheCatchUpAttemptsOwnBoundWithoutRepeatingFinishedRoots(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	a, _, held := r.boundCatchUpRoots()
	arrived := held.arrived
	applies := &catchUpApplies{all: true}
	// The existing per-root test allows 3 s for a root under suite load. Six seconds leaves
	// that room for A and for observing B, yet is clearly below Dispatch's own 10 s request
	// timeout: that client's TransientError must not be what makes this test retry.
	const attemptBound = 6 * time.Second
	const probe = "catch up the roots that run or wait on a person"
	const transientLine = "boot probe failed transiently; waiting to run it again"
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	remaining := testwait.Remaining(t)
	type observation struct {
		err        error
		at         time.Time
		completion string
		applies    []string
		line       map[string]any
	}
	observed := make(chan observation, 1)
	observerDone := make(chan struct{})
	go func() {
		defer close(observerDone)
		defer held.release()
		var saw observation
		select {
		case <-arrived:
		case <-ctx.Done():
			observed <- observation{err: ctx.Err()}
			return
		}
		// B's arrival is after A's finishCatchUp committed. Read A's event and completion
		// before the transient line, not merely after boot has eventually served.
		var marked bool
		saw.err = r.st.Pool().QueryRow(ctx, `select
			exists(select 1 from processed_events where source = $1 and event_id = $2),
			coalesce((select event_id from processed_events where source = $1 and starts_with(event_id, $3) limit 1), '')`,
			catchUpSource, catchUpMark(a, 1, 9), catchUpEventID("caught-up:"+a+":")).Scan(&marked, &saw.completion)
		saw.at = time.Now()
		saw.applies = applies.appliedIDs()
		if saw.err == nil && (!marked || saw.completion == "") {
			saw.err = fmt.Errorf("A's answer marked = %t, completion = %q before B's held read", marked, saw.completion)
		}
		found := testwait.Holds(remaining, testwait.Poll, func() bool {
			lines := r.lines(transientLine, map[string]any{"probe": probe})
			if len(lines) > 0 {
				saw.line = lines[0]
				return true
			}
			return ctx.Err() != nil
		})
		if saw.err == nil && (!found || saw.line == nil) {
			saw.err = fmt.Errorf("no transient catch-up line before the observation ended: %v", ctx.Err())
		}
		observed <- saw
	}()
	t.Cleanup(func() {
		cancel()
		<-observerDone
	})
	var probeReads map[string]int
	r.boot(func(o *overrides) {
		o.catchUpAttemptBound = attemptBound
		o.storeTracer = applies
		// Freeze the entire dependency-probe phase after every catch-up retry. The separate
		// post-serving boot fact reads each root's links again (runBooted/readLinksAtBoot);
		// those independent reads are not repeated catch-up work.
		o.supervising = func(_ *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			probeReads = r.board.stopCountingReads()
		}
	})
	saw := testwait.Receive(t, "the catch-up's transient-line observation", observed)
	if saw.err != nil {
		t.Fatal(saw.err)
	}
	if detail := fmt.Sprint(saw.line["detail"]); !strings.Contains(detail, "the catch-up attempt reached its own bound while the daemon runs") {
		t.Fatalf("transient detail = %q, want the catch-up attempt's own bound, not the client's timeout", detail)
	}
	loggedAt, err := time.Parse(time.RFC3339Nano, fmt.Sprint(saw.line["time"]))
	if err != nil || !saw.at.Before(loggedAt) {
		t.Fatalf("A's committed rows observed at %s, transient logged at %v (%v), want the committed rows observed first", saw.at, saw.line["time"], err)
	}
	select {
	case err := <-r.d.done:
		r.d.stopped.Store(true)
		t.Fatalf("run returned after its boot retry: %v", err)
	default:
	}
	count, _, err := r.st.Boots(ctx, r.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	var bootID int64
	if err := r.st.Pool().QueryRow(ctx, "select id from daemon_boot where project = $1 order by id desc limit 1", r.cfg.Project).Scan(&bootID); err != nil {
		t.Fatal(err)
	}
	t.Logf("same process pid=%d, boot id=%d, boot records=%d", os.Getpid(), bootID, count)
	if count != 1 {
		t.Fatalf("boot records = %d, want one boot in this process", count)
	}
	stages := map[string]int{}
	for _, line := range r.lines("legion workflow boot stage", nil) {
		stages[fmt.Sprint(line["stage"])]++
	}
	for stage, occurrences := range stages {
		if occurrences != 1 {
			t.Errorf("boot stage %s ran %d times, want once", stage, occurrences)
		}
	}
	for _, path := range []string{"/api/v2/issues/" + a, "/api/v1/issues/" + a + "/events"} {
		reads := probeReads[path]
		t.Logf("dependency-probe-phase Dispatch reads of %s = %d (snapshot at overrides.supervising, before runBooted/readLinksAtBoot)", path, reads)
		if reads != 1 {
			t.Errorf("Dispatch reads of %s = %d, want one across the entire dependency-probe phase", path, reads)
		}
	}
	completions := r.catchUpCompletions(a)
	if !slices.Equal(completions, []string{saw.completion}) {
		t.Fatalf("A's completions = %v, want its original completion %s", completions, saw.completion)
	}
	after := applies.appliedIDs()
	for _, id := range []string{catchUpMark(a, 1, 9), saw.completion} {
		beforeCount, afterCount := 0, 0
		for _, applied := range saw.applies {
			if applied == id {
				beforeCount++
			}
		}
		for _, applied := range after {
			if applied == id {
				afterCount++
			}
		}
		if beforeCount != 1 || afterCount != 1 {
			t.Errorf("apply transactions for %s: before transient %d, after boot %d, want one and one", id, beforeCount, afterCount)
		}
	}
	if reads := held.count(); reads != 2 {
		t.Fatalf("B's event-log reads = %d, want the held attempt and a new read after release", reads)
	}
	for _, key := range []string{a, held.key} {
		mark := catchUpMark(key, 1, 9)
		if !r.processedAs(catchUpSource, mark) {
			t.Fatalf("%s has no catch-up event mark %s", key, mark)
		}
		completions := r.catchUpCompletions(key)
		t.Logf("processed_events source=%s: event=%s completions=%v", catchUpSource, mark, completions)
		if len(completions) != 1 {
			t.Fatalf("%s's completions = %v, want one", key, completions)
		}
		testwait.Until(t, key+" to resume after its catch-up answer", func() (record.Issue, bool) {
			root := r.recorded(key)
			return root, root.Phase == phase.Admitted && root.Awaiting == nil
		})
	}
	if status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, false); status != http.StatusOK {
		t.Fatalf("GET /legion/v1/state after the retry = %d: %s", status, body)
	}
}

func TestAStopEndsBootWhileTheCatchUpEventReadIsHeld(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	_, b, held := r.boundCatchUpRoots()
	arrived := held.arrived
	o := r.bootOverrides() // No attempt-bound override: this row uses the production hour.
	_, cancel, done := runTo(t, r.cfg, o, r.logs)
	returned := false
	t.Cleanup(func() {
		if !returned {
			stopRun(t, cancel, done, r.logs, stopHangGuard(stopBudget))
		}
	})
	wait := testwait.Context(t)
	select {
	case <-arrived:
	case err := <-done:
		returned = true
		t.Fatalf("run returned before B's event-log read reached its hold: %v\n%s", err, r.logs.String())
	case <-wait.Done():
		t.Fatalf("no held event-log read before the test context ended: %v", wait.Err())
	}
	returned = true
	stopRun(t, cancel, done, r.logs, stopHangGuard(stopBudget))
	if lines := r.lines("legion daemon stopped before its workflow dependencies were reachable", nil); len(lines) != 1 {
		t.Fatalf("stop lines = %v, want the boot's clean stop line\n%s", lines, r.logs.String())
	}
	if lines := r.lines("boot probe failed transiently; waiting to run it again",
		map[string]any{"probe": "catch up the roots that run or wait on a person"}); len(lines) != 0 {
		t.Fatalf("catch-up retried after the stop: %v", lines)
	}
	if reads := held.count(); reads != 1 {
		t.Fatalf("B's event-log reads = %d, want one held read", reads)
	}
	if completions := r.catchUpCompletions(b); len(completions) != 0 {
		t.Fatalf("B's catch-up completed after the stop: %v", completions)
	}
	if r.processedAs(catchUpSource, catchUpMark(b, 1, 9)) {
		t.Fatal("B's event was applied after the daemon stopped at its held event-log read")
	}
}

// processedAs says whether processed_events holds id under source.
func (r *busRig) processedAs(source, id string) bool {
	r.t.Helper()
	var taken bool
	if err := r.st.Pool().QueryRow(context.Background(), "select exists(select 1 from processed_events where source = $1 and event_id = $2)",
		source, id).Scan(&taken); err != nil {
		r.t.Fatalf("read the processed event %s %s: %v", source, id, err)
	}
	return taken
}

// mark writes id under source to processed_events, as an earlier delivery or catch-up left it.
func (r *busRig) mark(source, id string) {
	r.t.Helper()
	r.seed("the mark "+source+" "+id, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.MarkProcessed(ctx, tx, source, id)
		return err
	})
}

// position is the stream sequence the daemon's Dispatch consumer has recorded as applied
// (consumer_positions), 0 for none.
func (r *busRig) position() uint64 {
	r.t.Helper()
	var seq int64
	if err := r.st.Pool().QueryRow(context.Background(), "select coalesce(max(stream_seq), 0) from consumer_positions where consumer = $1",
		"legion-go-"+r.cfg.Project+"-dispatch").Scan(&seq); err != nil {
		r.t.Fatalf("read the Dispatch consumer's position: %v", err)
	}
	return uint64(seq)
}

// catchUpMark is the catch-up's own mark of the event at seq of key's generation.
func catchUpMark(key string, generation uint64, seq int64) string {
	return fmt.Sprintf("awaiting-catch-up:event:%s:%d:%d", key, generation, seq)
}

// showApproved shows artifact approved by the person at version, its latest.
func (r *busRig) showApproved(artifact string, version int) {
	r.board.approvals.showBody(artifact, artifactShown("", reviewShown("approved", version, version, busPerson, "person", nil, 5, time.Now().UTC())))
}

// caughtUpRoot records key handed its work at Dispatch's sequence 6 (its catch-up cursor), in
// phase at with waiting, its design documents cached as approvals says, and has the fake serve its
// event log at lastSeq.
func (r *busRig) caughtUpRoot(key string, at phase.Phase, generation uint64, waiting *record.Awaiting, lastSeq int64, approvals ...record.DesignApproval) {
	r.t.Helper()
	root := r.rootAt(key, at)
	root.Generation, root.Awaiting, root.LastDispatchSeq = generation, waiting, 6
	r.seedRoot(root, approvals...)
	r.seed("the handout of "+key, func(ctx context.Context, tx pgx.Tx) error { return r.records.StartHandout(ctx, tx, key) })
	r.board.feed(key, lastSeq)
}

// sessionReply is a new comment.created of a session at seq in the thread of key's ask, leaving
// the ask with the person: an act the catch-up applies and that answers no wait.
func (r *busRig) sessionReply(key, ask string, seq int64) busEvent {
	return r.event(key, "comment.created", seq, busSession, map[string]any{"id": fmt.Sprintf("comment-%s-%d", key, seq), "issue_key": key,
		"ask_id": ask, "ask_waiting_on": "human", "body": "Still reading the thread."})
}

// A live delivery of an event that the boot's catch-up already applied is a duplicate, with no
// read of Dispatch: the catch-up marks the event's Dispatch id beside
// its own mark, for a fact the live path applies with no preparation. On the test bus, against the
// fake Dispatch's event log: the catch-up applies a person's answer of the ask a root waits on and
// marks both `awaiting-catch-up:event:<key>:<generation>:<seq>` and `dispatch-<id>`; the answer's
// envelope then makes no read, writes the duplicate line, records the stream position, and leaves
// the root as the catch-up and admission left it. A catch-up that meets `dispatch-<id>` marked already applies
// the event under its own row and commits: a root waiting on its question takes a session's reply
// in the question's thread live, with its one read, and the next boot's catch-up applies the same
// event; and a root of a finished run, set back to todo on the bus and admitted again in a second
// generation, takes a session's reply live in that generation, and the next boot's catch-up of
// the second generation applies it under that generation's row. The deploy edge: a store holding
// the old release's mark alone, the root's cursor past it, reads the envelope back once, changes
// nothing and records the position. And the race of a person's handover: a labelled root waits at
// boot while Dispatch shows a person parked it and then approved its spec; the catch-up applies
// the approval with no `dispatch-<id>` mark, since the live path prepares an approval; the park's
// envelope and then the approval's come on the bus while the fake holds every status write, the
// approval takes one read, and once the writes are released one `todo` write for the root reaches
// the fake.
//
// The second generation's architect asks its question while the daemon is down between the two
// boots, which the store records as the workflow would.
func TestALiveEventTheCatchUpAppliedIsADuplicateWithNoRead(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	caught, live, later, deployed, raced := r.key(1), r.key(2), r.key(3), r.key(4), r.key(5)
	// The second generation of a root set back to todo takes an admission slot.
	r.cfg.AdmissionCap = 16

	// 1. A root waiting on its question, whose person's answer at 9 the catch-up applies.
	r.caughtUpRoot(caught, phase.AwaitingPerson, 1, &record.Awaiting{Ask: "ask-" + caught, Since: record.EventMark{Seq: 6}}, 9)
	r.openQuestion(caught, "ask-"+caught, 6)
	answer := r.askAnswered(caught, "ask-"+caught, 9, busPerson)
	r.store(answer)

	// 2. A root waiting on its question, whose thread a session's reply joins at 9 once the daemon
	// runs, which answers no wait.
	r.caughtUpRoot(live, phase.AwaitingPerson, 1, &record.Awaiting{Ask: "ask-" + live, Since: record.EventMark{Seq: 6}}, 6)
	r.openQuestion(live, "ask-"+live, 6)
	liveReply := r.sessionReply(live, "ask-"+live, 9)

	// 3. A root whose run finished: done in Dispatch, its record lingering, and its log served.
	lingers := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	finished := r.rootAt(later, phase.Done)
	finished.Status, finished.DispatchStatus, finished.LingerUntil, finished.LastDispatchSeq = "done", "done", &lingers, 6
	r.seedRoot(finished)
	r.board.feed(later, 6)
	readmitted := r.issueUpdated(later, "todo", 10)
	laterReply := r.sessionReply(later, "ask-"+later, 11)

	// 4. The old release's mark alone, and the root's cursor past it.
	r.caughtUpRoot(deployed, phase.Admitted, 1, nil, 9)
	deployedAnswer := r.askAnswered(deployed, "ask-"+deployed, 9, busPerson)
	r.store(deployedAnswer)
	r.mark("daemon", catchUpMark(deployed, 1, 9))
	r.seed("the cursor of "+deployed, func(ctx context.Context, tx pgx.Tx) error { return r.records.SetCaughtUp(ctx, tx, deployed, 9) })

	// 5. A labelled root waiting on a person, which Dispatch shows the person parked at 9 and then
	// approved at 10.
	r.showDraft("spec-"+raced, 1)
	r.caughtUpRoot(raced, phase.AwaitingPerson, 1, &record.Awaiting{Ask: "ask-" + raced, Since: record.EventMark{Seq: 6}}, 10,
		record.DesignApproval{Step: record.DesignStepSpec, ArtifactID: "spec-" + raced})
	r.board.placeParked(raced, "backlog", "spec-"+raced)
	park := r.issueUpdated(raced, "backlog", 9)
	approval := r.approval(raced, "spec-"+raced, 1, 10, busPerson)
	r.store(park)
	r.store(approval)

	r.boot()

	t.Run("the catch-up's answer, delivered live, is a duplicate with no read", func(t *testing.T) {
		testwait.Eventually(t, "the catch-up's mark of "+caught+"'s answer", func() bool { return r.processedAs("daemon", catchUpMark(caught, 1, 9)) })
		if id := fmt.Sprintf("dispatch-%d", answer.ID); !r.processedAs("dispatch", id) {
			t.Fatalf("processed_events holds no (dispatch, %s) beside the catch-up's own mark, want both: the live path applies the answer with no preparation", id)
		}
		// The catch-up marks the answer before admission resumes the root and clears its wait.
		before := testwait.Until(t, caught+" to resume after its catch-up answer", func() (record.Issue, bool) {
			root := r.recorded(caught)
			return root, root.Phase == phase.Admitted && root.Awaiting == nil
		})
		seq := r.publish(answer)
		r.handled(seq)
		if reads := r.board.idReadsOf(answer.ID); len(reads) != 0 {
			t.Fatalf("the fake's reads of event %d = %v, want none for a duplicate", answer.ID, reads)
		}
		if lines := r.lines("an intake fact was delivered again and dropped as already applied", map[string]any{"event_id": fmt.Sprintf("dispatch-%d", answer.ID)}); len(lines) != 1 {
			t.Fatalf("duplicate lines of dispatch-%d = %v, want one", answer.ID, lines)
		}
		if position := r.position(); position < seq {
			t.Fatalf("the Dispatch consumer's position = %d, want it at the duplicate's stream message %d or past it", position, seq)
		}
		if after := r.recorded(caught); after.Phase != before.Phase || after.LastDispatchSeq != before.LastDispatchSeq || waitShown(after) != waitShown(before) {
			t.Fatalf("%s after the duplicate = %s at %d, want it as the catch-up and admission left it, %s at %d", caught, waitShown(after), after.LastDispatchSeq,
				waitShown(before), before.LastDispatchSeq)
		}
	})

	t.Run("the live delivery, first, takes its one read", func(t *testing.T) {
		r.store(liveReply)
		r.board.feed(live, 9)
		r.applied(liveReply)
		if reads := r.board.idReadsOf(liveReply.ID); len(reads) != 1 {
			t.Fatalf("the fake's reads of event %d = %v, want one: the live delivery comes before any catch-up of it", liveReply.ID, reads)
		}
	})

	t.Run("a later generation's live delivery takes its one read", func(t *testing.T) {
		r.store(readmitted)
		r.board.feed(later, 10)
		r.board.place(later, "todo", "", true)
		r.applied(readmitted)
		if root := r.recorded(later); root.Generation != 2 || root.Phase != phase.Admitted {
			t.Fatalf("%s after it was set back to todo = generation %d in %s, want generation 2 admitted", later, root.Generation, root.Phase)
		}
		r.store(laterReply)
		r.board.feed(later, 11)
		r.applied(laterReply)
		if reads := r.board.idReadsOf(laterReply.ID); len(reads) != 1 {
			t.Fatalf("the fake's reads of event %d = %v, want one", laterReply.ID, reads)
		}
	})

	t.Run("the deploy edge: the old release's mark alone", func(t *testing.T) {
		before := r.recorded(deployed)
		seq := r.publish(deployedAnswer)
		r.handled(seq)
		if reads := r.board.idReadsOf(deployedAnswer.ID); len(reads) != 1 {
			t.Fatalf("the fake's reads of event %d = %v, want one: the old release's mark names no Dispatch id", deployedAnswer.ID, reads)
		}
		if after := r.recorded(deployed); after.Phase != before.Phase || after.LastDispatchSeq != before.LastDispatchSeq || waitShown(after) != waitShown(before) {
			t.Fatalf("%s after the envelope = %s at %d, want it unchanged, %s at %d", deployed, waitShown(after), after.LastDispatchSeq, waitShown(before),
				before.LastDispatchSeq)
		}
		if position := r.position(); position < seq {
			t.Fatalf("the Dispatch consumer's position = %d, want it at stream message %d or past it", position, seq)
		}
	})

	t.Run("the race of a person's handover", func(t *testing.T) {
		testwait.Eventually(t, "the catch-up's mark of "+raced+"'s approval", func() bool { return r.processedAs("daemon", catchUpMark(raced, 1, 10)) })
		if id := fmt.Sprintf("dispatch-%d", approval.ID); r.processedAs("dispatch", id) {
			t.Fatalf("processed_events holds (dispatch, %s), want none: the live path prepares a person's approval, so the catch-up leaves it unmarked", id)
		}
		release := r.board.holdWrites()
		r.applied(park)
		r.handled(r.publish(approval))
		if reads := r.board.idReadsOf(approval.ID); len(reads) != 1 {
			t.Fatalf("the fake's reads of event %d = %v, want one: the approval's live delivery takes its read", approval.ID, reads)
		}
		release()
		r.waitDelivered(raced)
		if got := r.todoWrites(raced); got != 1 {
			t.Fatalf("todo writes of %s = %d, want one: the person's handover", raced, got)
		}
	})

	// The second boot. The second generation's architect asked its question while the daemon was
	// down, so its root waits on it, and the boot's catch-up reads that generation from its
	// re-admission.
	r.restart(func() {
		root := r.recorded(later)
		root.Phase, root.Awaiting = phase.AwaitingPerson, &record.Awaiting{Ask: "ask-" + later, Since: record.EventMark{Seq: 10}}
		r.seed("the second generation's wait of "+later, func(ctx context.Context, tx pgx.Tx) error {
			_, err := seedIssueAt(ctx, tx, r.records, root, phase.AwaitingPerson)
			return err
		})
		r.openQuestion(later, "ask-"+later, 10)
	})

	t.Run("a catch-up after the live delivery applies under its own row", func(t *testing.T) {
		if !r.processedAs("dispatch", fmt.Sprintf("dispatch-%d", liveReply.ID)) {
			t.Fatalf("processed_events holds no (dispatch, dispatch-%d), want the live delivery's mark", liveReply.ID)
		}
		if mark := catchUpMark(live, 1, 9); !r.processedAs("daemon", mark) {
			t.Fatalf("processed_events holds no (daemon, %s) after the second boot, want the catch-up's own row of the event the live delivery applied", mark)
		}
	})

	t.Run("a later generation's catch-up applies under its own row", func(t *testing.T) {
		if !r.processedAs("dispatch", fmt.Sprintf("dispatch-%d", laterReply.ID)) {
			t.Fatalf("processed_events holds no (dispatch, dispatch-%d), want the live delivery's mark", laterReply.ID)
		}
		if mark := catchUpMark(later, 2, 11); !r.processedAs("daemon", mark) {
			t.Fatalf("processed_events holds no (daemon, %s) after the second boot, want the second generation's catch-up row of the event", mark)
		}
	})
}
