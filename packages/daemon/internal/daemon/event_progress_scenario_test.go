package daemon

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestDispatchProgressAcrossAHeldModelTotalsReadAndRestart(t *testing.T) {
	t.Parallel()
	var missingEvidence atomic.Pointer[string]
	evidenceRequested := make(chan struct{}, 1)
	evidenceReply := make(chan struct{})
	releaseEvidence := sync.OnceFunc(func() { close(evidenceReply) })
	board, proxyURL := deliveredRecoveryBoard(t, func(w http.ResponseWriter, req *http.Request) bool {
		issue := missingEvidence.Load()
		if issue == nil || req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues/"+*issue+"/runs" {
			return false
		}
		select {
		case evidenceRequested <- struct{}{}:
		default:
		}
		select {
		case <-req.Context().Done():
			return true
		case <-evidenceReply:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"issue":%q,"tasks":[],"runs":[]}`, *issue)
		return true
	})
	var watch atomic.Pointer[eventProgressRequest]
	recoveryBarrier := &eventProgressRecoveryRead{}
	r := newEventProgressRigOn(t, board, proxyURL, &watch, func(o *overrides) {
		o.beforeTaskSnapshot = recoveryBarrier.beforeSnapshot
		o.outboxSweep = 20 * time.Millisecond
	})
	defer releaseEvidence()
	issue, otherIssue := r.key, r.issues[1].key
	worker := r.worker(claim.RoleArchitect)
	otherWorker := r.workerOf(otherIssue, claim.RoleArchitect)
	originalClaim := r.d.claim(worker.token)
	original, session := originalClaim.Generation, originalClaim.Session
	if originalClaim.Locator == nil || session == "" || !r.built.connected(worker.token) {
		t.Fatalf("the original statistics request needs an active launch: %+v", originalClaim)
	}
	clock := holdReadClock(r.stepRecordsRig)
	defer func() {
		watch.Store(nil)
		clock.fire(streamDrainBound)
	}()
	worker.count("fixture", "original")
	worker.count("fixture", "original")
	worker.holdReads.Store(true)
	originalHold := watchEventProgress(&watch, worker)
	deliverOriginal := sync.OnceFunc(func() { close(originalHold.release) })
	defer deliverOriginal()
	_, earlierBounds := clock.armed(streamDrainBound)
	eventProgressTitle(r, issue, "Request model totals from the active issue")
	originalRead, originalFrame := recordEventProgressRead(t, clock, originalHold, original, earlierBounds)
	commitEventProgressTitles(r, originalHold, originalRead, "the original request")

	_, earlierBounds = clock.armed(streamDrainBound)
	otherHold := watchEventProgress(&watch, otherWorker)
	close(otherHold.release)
	otherGeneration := r.d.claim(otherWorker.token).Generation
	otherRead, otherFrame := requestEventProgressRead(r, clock, otherHold, otherIssue, otherGeneration, earlierBounds)
	commitEventProgressTitles(r, otherHold, otherRead, "the other issue's request")
	otherWorker.send(otherFrame)
	requireEventProgressResponse(t, otherHold, otherGeneration, false)
	if err := originalHold.pending(originalRead.ctx); err != nil {
		t.Fatalf("the original read ended while the other issue's two events committed: %v", err)
	}

	worker.send(originalFrame)
	requireEventProgressResponse(t, originalHold, original, false)
	worker.exit(false)
	_, earlierBounds = clock.armed(streamDrainBound)
	refusedHold := watchEventProgress(&watch, worker)
	close(refusedHold.release)
	worker.relaunched()
	replacement := r.d.claim(worker.token)
	if replacement.Generation <= original || replacement.Session != session || replacement.Locator == nil || !r.built.connected(worker.token) {
		t.Fatalf("replacement launch %+v did not resume session %s after generation %d", replacement, session, original)
	}
	select {
	case <-originalHold.finished:
		t.Fatal("the original response reached the collector before the replacement became active")
	default:
	}
	deliverOriginal()
	testwait.ReceiveWithin(t, 5*time.Second, "the original response to reach the collector", "the replacement is already active", originalHold.finished)
	if active := r.d.claim(worker.token); active.Generation != replacement.Generation || active.Session != session ||
		active.Locator == nil || active.Locator.Incarnation != replacement.Locator.Incarnation || !r.built.connected(worker.token) {
		t.Fatalf("the original response reached the collector with launch %+v active, want %+v", active, replacement)
	}
	requireEventProgressOriginalCount(r, worker, original, replacement.Generation, originalFrame)

	refusedRead, refusedFrame := requestEventProgressRead(r, clock, refusedHold, issue, replacement.Generation, earlierBounds)
	first := relayEventProgressChange(r, otherIssue, "Park in icebox before the refusal", "icebox")
	waitEventProgress(r, refusedHold, refusedRead.ctx, first)
	second := relayEventProgressChange(r, otherIssue, "Move to backlog before the refusal", "backlog")
	waitEventProgress(r, refusedHold, refusedRead.ctx, second)
	worker.send(shimwire.ModelTotalsResult{ID: refusedFrame.ID, Error: "fixture declined to count"})
	requireEventProgressResponse(t, refusedHold, replacement.Generation, true)
	testwait.ReceiveWithin(t, 5*time.Second, "the collection to finish", "the worker returned a refusal", refusedRead.collection.Done())
	if cause := context.Cause(refusedRead.collection); cause != context.Canceled {
		t.Fatalf("the refused request's collection ended with %v before readback", cause)
	}
	r.waitEmptyRead(worker.token, "refused: fixture declined to count")
	if launch := eventProgressLaunches(r, worker.token, replacement.Generation).At(replacement.Generation); launch == nil || launch.Newest != nil {
		t.Fatalf("generation %d after the refusal = %+v, want its launch with an unknown count", replacement.Generation, launch)
	}

	var issueGeneration uint64
	if err := r.st.Pool().QueryRow(t.Context(), `select generation from issues where key = $1`, issue).Scan(&issueGeneration); err != nil {
		t.Fatal(err)
	}
	count := seedDeliveredRecoveryStep(t, r, issue, record.StepRecord{
		ID: "ad952c0f-6fff-56ce-8ebe-670f736189da", Task: "default", Step: 1, Kind: "step", Role: "architect",
		Type: "implementation", Agent: string(worker.token), Generation: issueGeneration, Session: &session,
	}, replacement.Generation, "fixture/expired")
	r.heldOutbox.hold(issue, record.OutboxKindStepRecord)
	watch.Store(nil)
	clock.fire(streamDrainBound)
	r.d.stop()
	missed := recordEventProgressChange(r, issue, "Stop recorded while the daemon was down", "backlog")
	missingEvidence.Store(&issue)
	if tag, err := r.st.Pool().Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1)
		where project = $2 and issue = $3 and id = $4 and agent = $5`, record.LateCountKept.Seconds()+1,
		count.Project, count.Issue, count.Record.ID, count.Record.Agent); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the original step's exact pending count: %s, error %v", tag, err)
	}

	for _, kind := range []record.OutboxKind{record.OutboxKindClaimRelease, record.OutboxKindSupervise, record.OutboxKindIssueSuspend} {
		r.heldOutbox.hold(issue, kind)
	}
	defer r.heldOutbox.release(issue)
	allowSnapshot := recoveryBarrier.hold(issue)
	defer allowSnapshot()
	r.reboot()
	recovered := r.d.claim(worker.token)
	if recovered.Locator == nil || recovered.Generation != replacement.Generation || recovered.Session != session ||
		recovered.Locator.Incarnation != replacement.Locator.Incarnation || !r.built.connected(worker.token) {
		t.Fatalf("reboot recovered %+v, want replacement launch %+v", recovered, replacement)
	}
	testwait.ReceiveWithin(t, 5*time.Second, "the recovery read of the original step end", "the expired count is present at boot", evidenceRequested)
	if pending, amendments := count.pending(t, r), count.amendments(t, r); pending != 1 || len(amendments) != 0 {
		t.Fatalf("recovery changed the original count before Dispatch answered: step %s, pending %d, amendments %+v", count.Record.ID, pending, amendments)
	}
	lock, err := r.st.Pool().BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	var priorRevision, beforeStop int64
	if err := lock.QueryRow(t.Context(), `select last_dispatch_seq from issues where key = $1 for update`, issue).Scan(&priorRevision); err != nil || priorRevision >= missed.LastSeq {
		t.Fatalf("hold recovery's issue write %s: committed revision %d, want below %d, error %v", issue, priorRevision, missed.LastSeq, err)
	}
	if err := lock.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox where issue = $1`, issue).Scan(&beforeStop); err != nil {
		t.Fatal(err)
	}
	recoveryHold := watchEventProgress(&watch, worker)
	close(recoveryHold.release)
	_, earlierBounds = clock.armed(streamDrainBound)
	allowSnapshot()
	recoveryRead, recoveryFrame := recordEventProgressRead(t, clock, recoveryHold, recovered.Generation, earlierBounds)
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitEventProgress(r, recoveryHold, recoveryRead.ctx, missed)
	shutdown, request := eventProgressShutdown(r, beforeStop, worker.token)
	if err := recoveryHold.pending(recoveryRead.ctx); err != nil {
		t.Fatalf("before observing shutdown row %d for %s: %v", shutdown, worker.token, err)
	}
	t.Logf("recovery committed shutdown row %d for %s at issue generation %d while request %s was pending", shutdown, worker.token, request.Generation, recoveryFrame.ID)
	following := relayEventProgressChange(r, otherIssue, "Move the other issue to icebox during recovery", "icebox")
	waitEventProgress(r, recoveryHold, recoveryRead.ctx, following)
	worker.send(shimwire.ModelTotalsResult{ID: recoveryFrame.ID, Error: "fixture has no covering recovery totals"})
	requireEventProgressResponse(t, recoveryHold, recovered.Generation, true)
	releaseEvidence()
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return count.pending(t, r) == 0 }) {
		t.Fatalf("the expired recovery count for step %s and launch %d is still pending", count.Record.ID, recovered.Generation)
	}
	r.restart()
	if pending, amendments := count.pending(t, r), count.amendments(t, r); pending != 0 || len(amendments) != 0 {
		t.Fatalf("a second quiet startup restored the discarded row or wrote an amendment for %s: pending %d, amendments %+v", count.Record.ID, pending, amendments)
	}
	if step := count.step(t, r); step.Agent != count.Record.Agent || step.Session != session ||
		step.Generation != issueGeneration || step.Task != count.Record.Task || step.Answers != nil ||
		step.EndedAt == nil || !step.EndedAt.Equal(count.endedAt) {
		t.Fatalf("original Dispatch step after recovery = %+v, want the same task, session, agent, generation and end with unknown calls", step)
	}
}

func requestEventProgressRead(r *ownerStepsRig, clock *heldClock, held *eventProgressRequest, issue string, generation uint64, earlierBounds int) (eventProgressRead, shimwire.ModelTotalsResult) {
	r.t.Helper()
	setup, applied := eventProgressTitle(r, issue, "Request model totals for "+issue)
	read, frame := recordEventProgressRead(r.t, clock, held, generation, earlierBounds)
	waitEventProgress(r, held, read.ctx, setup)
	requireEventProgressApply(r.t, applied)
	return read, frame
}

func recordEventProgressRead(t *testing.T, clock *heldClock, held *eventProgressRequest, generation uint64, earlierBounds int) (eventProgressRead, shimwire.ModelTotalsResult) {
	t.Helper()
	read := testwait.ReceiveWithin(t, 5*time.Second, "the daemon to start the model totals read", "the statistics request was triggered", held.started)
	frame := testwait.ReceiveWithin(t, 5*time.Second, "the worker to hold the reply", "the daemon started the read", held.frames)
	_, scheduled := clock.armed(streamDrainBound)
	if read.started.IsZero() || read.generation != generation || frame.ID == "" || scheduled <= earlierBounds {
		t.Fatalf("read started at %s for %s/%d with request %q and %d new deadlines, want generation %d and an identified bounded request",
			read.started, held.token, read.generation, frame.ID, scheduled-earlierBounds, generation)
	}
	t.Logf("read %s for %s/%d began at %s; its deadline on the controlled clock is %s",
		frame.ID, held.token, read.generation, read.started.UTC(), clock.Now().Add(streamDrainBound).UTC())
	return read, frame
}

func commitEventProgressTitles(r *ownerStepsRig, held *eventProgressRequest, read eventProgressRead, during string) {
	r.t.Helper()
	for _, ordinal := range []string{"First", "Second"} {
		change, applied := eventProgressTitle(r, r.key, ordinal+" edit during "+during)
		waitEventProgress(r, held, read.ctx, change)
		requireEventProgressApply(r.t, applied)
	}
}

func relayEventProgressChange(r *ownerStepsRig, issue, title, status string) eventProgressChange {
	r.t.Helper()
	change := recordEventProgressChange(r, issue, title, status)
	r.relayIssueEvent(issue, status, "issue.updated", change.createdIssue)
	change.source, change.id = "dispatch", "dispatch-"+change.id
	return change
}

func requireEventProgressResponse(t *testing.T, held *eventProgressRequest, generation uint64, refused bool) {
	t.Helper()
	got := testwait.ReceiveWithin(t, 5*time.Second, "the response to reach the daemon transport", "the worker sent its reply", held.responded)
	if got.totals.Generation != generation || (got.err != nil) != refused {
		t.Fatalf("request after the effects returned %+v, want generation %d with refusal %t", got, generation, refused)
	}
}
