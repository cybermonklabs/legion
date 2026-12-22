package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// boundCatchUpRoots seeds two roots in the order record.Issues reads them (by key): A's
// question has a person's answer, and B has an answer too, behind an unmirrored gate document.
// The document read is bindGateRequest's, before B's event window can finish.
func (r *busRig) boundCatchUpRoots() (a, b, document string, release func()) {
	r.t.Helper()
	r.cfg.AdmissionCap = 16
	r.board.startCountingReads()
	a, b = r.key(1), r.key(2)
	document = "spec-" + b
	for _, key := range []string{a, b} {
		var gates []record.DesignGate
		if key == b {
			r.showDraft(document, 1)
			gates = []record.DesignGate{{Step: record.DesignStepSpec, ArtifactID: document, LatestVersion: 1}}
		}
		r.caughtUpRoot(key, phase.AwaitingPerson, 1,
			&record.Awaiting{Ask: "ask-" + key, Since: record.EventMark{Seq: 6}}, 9, gates...)
		r.openQuestion(key, "ask-"+key, 6)
		r.store(r.askAnswered(key, "ask-"+key, 9, busPerson))
	}
	return a, b, document, r.board.holdDocument(document)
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
	a, b, document, release := r.boundCatchUpRoots()
	arrived := r.board.documentHeld(document)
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
		defer release()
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
	// The roots' catch-up reads A's issue and A's log once, and its retry reads neither again: a
	// retry that repeated A would make each count one higher. The catch-up of check states, a boot
	// probe of its own after the roots' one (catchUpCheckStates), reads A's log once more and not
	// its issue: the board serves the log A is fed (logAfter) as one page holding A's one stored
	// event, short of a full page, so that catch-up reads no second page.
	for _, read := range []struct {
		path string
		want int
		why  string
	}{
		{"/api/v2/issues/" + a, 1, "one, the roots' catch-up's"},
		{"/api/v1/issues/" + a + "/events", 2, "two, the roots' catch-up's and the catch-up of check states'"},
	} {
		reads := probeReads[read.path]
		t.Logf("dependency-probe-phase Dispatch reads of %s = %d (snapshot at overrides.supervising, before runBooted/readLinksAtBoot)", read.path, reads)
		if reads != read.want {
			t.Errorf("Dispatch reads of %s = %d, want %s across the entire dependency-probe phase", read.path, reads, read.why)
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
	if reads := probeReads["/api/v1/artifacts/"+document]; reads != 2 {
		t.Fatalf("B's document reads = %d, want the held attempt and a new read after release", reads)
	}
	for _, key := range []string{a, b} {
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
	if status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true); status != http.StatusOK {
		t.Fatalf("GET /legion/v1/state after the retry = %d: %s", status, body)
	}
}

func TestAStopEndsBootWhileTheCatchUpDocumentReadIsHeld(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	_, b, document, _ := r.boundCatchUpRoots()
	arrived := r.board.documentHeld(document)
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
		t.Fatalf("run returned before B's document read reached its hold: %v\n%s", err, r.logs.String())
	case <-wait.Done():
		t.Fatalf("no held document read before the test context ended: %v", wait.Err())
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
	if reads := r.board.pathReads("/api/v1/artifacts/" + document); reads != 1 {
		t.Fatalf("B's document reads = %d, want one held read", reads)
	}
	if completions := r.catchUpCompletions(b); len(completions) != 0 {
		t.Fatalf("B's catch-up completed after the stop: %v", completions)
	}
	if r.processedAs(catchUpSource, catchUpMark(b, 1, 9)) {
		t.Fatal("B's event was applied after the daemon stopped at its held document read")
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

func TestTheFirstBootAfterTheIntakeEpochMigrationKeepsASurvivingDurable(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	r.boot()
	consumer := "legion-go-" + r.cfg.Project + "-dispatch"
	r.restart(func() {
		r.seed("the migrated Dispatch position", func(ctx context.Context, tx pgx.Tx) error {
			var seq int64
			if err := tx.QueryRow(ctx, `delete from intake_epochs where consumer = $1 and epoch = 1 returning checkpoint_seq`, consumer).Scan(&seq); err != nil {
				return err
			}
			// Keep the live durable, but replace its row with the columns copied by the migration.
			_, err := tx.Exec(ctx, `insert into intake_epochs (consumer, epoch, start_seq, checkpoint_seq, checkpoint_time, opened_at)
				values ($1, 1, 0, $2, now(), now())`, consumer, seq)
			return err
		})
	})
}

// position is the Dispatch consumer's latest completed-prefix checkpoint, 0 for none.
func (r *busRig) position() uint64 {
	r.t.Helper()
	var seq int64
	if err := r.st.Pool().QueryRow(context.Background(), "select coalesce((select checkpoint_seq from intake_epochs where consumer = $1 order by epoch desc limit 1), 0)",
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
// phase at with waiting, gated where gate is given, and has the fake serve its event log at
// lastSeq.
func (r *busRig) caughtUpRoot(key string, at phase.Phase, generation uint64, waiting *record.Awaiting, lastSeq int64, gates ...record.DesignGate) {
	r.t.Helper()
	root := r.rootAt(key, at)
	root.Generation, root.Awaiting, root.LastDispatchSeq = generation, waiting, 6
	r.seedRoot(root, gates...)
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
// The second generation takes the session's reply only once its promotion has handed it its tree
// (record.Store.StartHandout, in the transaction that writes the root in_progress): a reply the
// record holds before that handout is taken in by it, and the next boot's catch-up, which reads
// from the handout, has nothing of that generation to apply. The second generation's architect
// asks its question while the daemon is down between the two boots, which the store records as
// the workflow would.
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
	// Its record holds no merge, and a person confirmed that its work never merged (D17), which
	// is what lets the todo that sets it back take today's re-admission.
	lingers := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	finished := r.rootAt(later, phase.Done)
	finished.Status, finished.DispatchStatus, finished.LingerUntil, finished.LastDispatchSeq = "done", "done", &lingers, 6
	r.seedRoot(finished)
	r.board.feed(later, 6)
	confirmOutboxNeverMerged(t, r.st.Pool(), later)
	readmitted := r.issueUpdated(later, "todo", 10)
	// The second generation's reply is numbered when it is stored, after the daemon's own write of
	// the promotion where that came first (busRig.storeNext), as Dispatch numbers every event.
	var laterReply busEvent

	// 4. The old release's mark alone, and the root's cursor past it.
	r.caughtUpRoot(deployed, phase.Admitted, 1, nil, 9)
	deployedAnswer := r.askAnswered(deployed, "ask-"+deployed, 9, busPerson)
	r.store(deployedAnswer)
	r.mark("daemon", catchUpMark(deployed, 1, 9))
	r.seed("the cursor of "+deployed, func(ctx context.Context, tx pgx.Tx) error { return r.records.SetCaughtUp(ctx, tx, deployed, 9) })

	// 5. A labelled root waiting on its gate, which Dispatch shows the person parked at 9 and then
	// approved at 10.
	r.showDraft("spec-"+raced, 1)
	r.caughtUpRoot(raced, phase.AwaitingPerson, 1, &record.Awaiting{GateVersion: 1, Artifact: "spec-" + raced, Since: record.EventMark{Seq: 6}}, 10,
		record.DesignGate{Step: record.DesignStepSpec, ArtifactID: "spec-" + raced, LatestVersion: 1})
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
		testwait.Eventually(t, "the duplicate's stream sequence was checkpointed", func() bool { return r.position() >= seq })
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
		handed := testwait.Until(t, "the promotion of "+later+"'s second generation", func() (record.Issue, bool) {
			root := r.recorded(later)
			return root, root.Status == "in_progress"
		})
		laterReply = r.storeNext(later, func(seq int64) busEvent { return r.sessionReply(later, "ask-"+later, seq) })
		if handed.HandoutSeq >= laterReply.Seq {
			t.Fatalf("%s's second generation was handed its tree at %d, want below the reply's %d: the next boot's catch-up reads from the handout",
				later, handed.HandoutSeq, laterReply.Seq)
		}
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
		testwait.Eventually(t, "the event's stream sequence was checkpointed", func() bool { return r.position() >= seq })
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
	// re-admission: the record says the architect was handed nothing past it (handout_seq 10). A
	// first boot that runs ten seconds longer before the restart has already recorded a handout of
	// 11, and a catch-up from 11 reads nothing (catchUpFrom), so without this the test would hold
	// only for a restart that came soon enough. PutIssue keeps the stored handout, so it is set
	// on its own.
	r.restart(func() {
		root := r.recorded(later)
		root.Phase, root.Awaiting = phase.AwaitingPerson, &record.Awaiting{Ask: "ask-" + later, Since: record.EventMark{Seq: 10}}
		r.seed("the second generation's wait of "+later, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := seedIssueAt(ctx, tx, r.records, root, phase.AwaitingPerson); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "update issues set handout_seq = 10 where key = $1", later)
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
		if mark := catchUpMark(later, 2, laterReply.Seq); !r.processedAs("daemon", mark) {
			t.Fatalf("processed_events holds no (daemon, %s) after the second boot, want the second generation's catch-up row of the event", mark)
		}
	})
}
