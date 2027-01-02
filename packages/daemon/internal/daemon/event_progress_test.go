package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestDispatchEventsCommitWhileModelTotalsArePending(t *testing.T) {
	t.Parallel()
	var watch atomic.Pointer[eventProgressRequest]
	var traceJoins atomic.Bool
	joined := make(chan struct{}, 8)
	recoveryRead := &eventProgressRecoveryRead{}
	r := newEventProgressRig(t, &watch, func(o *overrides) {
		o.beforeTaskSnapshot = recoveryRead.beforeSnapshot
		o.modelTotalsJoined = func(token claim.Token) {
			if held := watch.Load(); traceJoins.Load() && held != nil && held.token == token {
				select {
				case joined <- struct{}{}:
				default:
				}
			}
		}
	})
	worker := r.worker(claim.RoleArchitect)
	original := r.d.claim(worker.token).Generation
	const model = "fixture/original"
	worker.count("fixture", "original")
	worker.count("fixture", "original")
	worker.holdReads.Store(true)

	clock := holdReadClock(r.stepRecordsRig)
	held := watchEventProgress(&watch, worker)
	releaseResult := sync.OnceFunc(func() { close(held.release) })
	defer releaseResult()
	defer func() {
		watch.Store(nil)
		clock.fire(streamDrainBound)
	}()

	setup, setupApplied := eventProgressTitle(r, r.key, "Title that requests the first model count")
	read := testwait.Receive(t, "the daemon to start a model totals request", held.started)
	reply := testwait.Receive(t, "the worker to hold the same model totals request", held.frames)
	if read.generation != original {
		t.Fatalf("the held request used worker generation %d, want %d", read.generation, original)
	}
	t.Logf("worker %s generation %d withheld model totals frame %s after the daemon started its request at %s",
		worker.token, original, reply.ID, read.started.UTC().Format(time.RFC3339Nano))
	waitEventProgress(r, held, read.ctx, setup)
	requireEventProgressApply(t, setupApplied)
	requests := worker.totalsRequests.Load()
	traceJoins.Store(true)

	first, firstApplied := eventProgressTitle(r, r.key, "First title while the model count is held")
	waitEventProgress(r, held, read.ctx, first)
	requireEventProgressApply(t, firstApplied)
	testwait.Receive(t, "the first event to join the pending stream read", joined)

	second, secondApplied := eventProgressTitle(r, r.key, "Second title while the model count is held")
	waitEventProgress(r, held, read.ctx, second)
	requireEventProgressApply(t, secondApplied)
	testwait.Receive(t, "the second event to join the pending stream read", joined)
	traceJoins.Store(false)
	if extra := worker.totalsRequests.Load() - requests; extra != 0 {
		t.Fatalf("two events sent %d duplicate totals requests while generation %d still had one pending", extra, original)
	}

	otherIssue := r.issues[1].key
	otherWorker := r.workerOf(otherIssue, claim.RoleArchitect)
	otherGeneration := r.d.claim(otherWorker.token).Generation
	otherHeld := watchEventProgress(&watch, otherWorker)
	close(otherHeld.release)
	_, otherSetup := eventProgressTitle(r, otherIssue, "Title that requests a count from the other issue")
	otherRead := testwait.Receive(t, "a request to start on the other issue while the original request is held", otherHeld.started)
	otherReply := testwait.Receive(t, "the other issue's worker to hold its own model totals response", otherHeld.frames)
	requireEventProgressApply(t, otherSetup)
	t.Logf("other issue %s worker %s generation %d withheld frame %s after its request started at %s",
		otherIssue, otherWorker.token, otherGeneration, otherReply.ID, otherRead.started.UTC().Format(time.RFC3339Nano))
	for _, title := range []string{"First title while the other issue withholds its count", "Second title while the other issue withholds its count"} {
		changed, applied := eventProgressTitle(r, r.key, title)
		waitEventProgress(r, otherHeld, otherRead.ctx, changed)
		requireEventProgressApply(t, applied)
	}
	otherWorker.send(otherReply)
	if got := testwait.Receive(t, "the other issue's worker to finish its model totals request", otherHeld.responded); got.err != nil || got.totals.Generation != otherGeneration {
		t.Fatalf("the other worker returned %+v, want a response from generation %d", got, otherGeneration)
	}
	if err := held.pending(read.ctx); err != nil {
		t.Fatalf("the original request stopped while the other issue's request was held: %v", err)
	}

	worker.send(reply)
	got := testwait.Receive(t, "the daemon transport to receive the original launch's reply", held.responded)
	if got.err != nil || got.totals.Generation != original {
		t.Fatalf("the daemon received %+v, want a successful read from generation %d", got, original)
	}
	worker.exit(false)
	failed := watchEventProgress(&watch, worker)
	close(failed.release)
	worker.relaunched()
	replacement := r.d.claim(worker.token).Generation
	if replacement <= original || !r.built.connected(worker.token) {
		t.Fatalf("replacement launch %s generation %d is not active after generation %d", worker.token, replacement, original)
	}
	select {
	case <-held.finished:
		t.Fatal("the ModelTotals call returned to the collector before the replacement became active")
	default:
		t.Logf("the transport had received the reply, and ModelTotals was still pending at the collector for generation %d when generation %d became active", original, replacement)
	}
	releaseResult()
	testwait.Receive(t, "the original launch's reply to leave the observer", held.finished)
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the original launch's retained model counts", func() bool {
		launches := eventProgressLaunches(r, worker.token, original)
		for _, generation := range []uint64{original, replacement} {
			launch := launches.At(generation)
			if launch != nil && launch.Newest != nil && launch.Newest.Totals.Read == reply.Totals.Read {
				return true
			}
		}
		return false
	})
	launches := eventProgressLaunches(r, worker.token, original)
	if next := launches.At(replacement); next == nil || next.Newest != nil {
		t.Fatalf("generation %d after the original reply = %+v, want its launch with an unknown count", replacement, next)
	}
	previous := launches.At(original)
	if previous == nil || previous.Newest == nil {
		t.Fatalf("original generation %d remained unknown after its reply %s", original, reply.ID)
	}
	totals := previous.Newest.Totals
	want := []shimwire.ModelCount{{Model: model, Calls: 2}}
	if totals.Unavailable || totals.Overflowed || totals.OutsideForm != 0 || !slices.Equal(totals.Counts, want) {
		t.Fatalf("original generation %d counted %+v, want exactly %+v", original, totals, want)
	}
	t.Logf("retained %d calls to %s on generation %d while generation %d was active", 2, model, original, replacement)

	_, applied := eventProgressTitle(r, r.key, "Title that requests a count the replacement will refuse")
	failedRead := testwait.Receive(t, "the daemon to request totals from the replacement", failed.started)
	refused := testwait.Receive(t, "the replacement to hold its response", failed.frames)
	requireEventProgressApply(t, applied)
	for _, title := range []string{"First change before the replacement refuses", "Second change before the replacement refuses"} {
		changed, applied := eventProgressTitle(r, r.key, title)
		waitEventProgress(r, failed, failedRead.ctx, changed)
		requireEventProgressApply(t, applied)
	}
	worker.send(shimwire.ModelTotalsResult{ID: refused.ID, Error: "fixture declined to count"})
	if got := testwait.Receive(t, "the daemon to receive the refusal", failed.responded); got.err == nil || got.totals.Generation != replacement {
		t.Fatalf("the replacement's totals response = %+v, want a refusal from generation %d", got, replacement)
	}
	testwait.ReceiveWithin(t, 5*time.Second, "the collection that issued the refused request to finish",
		"the transport can return before that collection finishes writing", failedRead.collection.Done())
	if cause := context.Cause(failedRead.collection); cause != context.Canceled {
		t.Fatalf("the refused request's collection ended with %v before readback", cause)
	}
	r.waitEmptyRead(worker.token, "refused: fixture declined to count")
	if newest := eventProgressLaunches(r, worker.token, replacement).At(replacement); newest == nil || newest.Newest != nil {
		t.Fatalf("generation %d after the refusal = %+v, want its launch with an unknown count", replacement, newest)
	}

	for _, tc := range []struct {
		name  string
		cause error
		end   func(eventProgressRead)
	}{
		{name: "cancellation while the worker still holds the reply", cause: context.Canceled,
			end: func(read eventProgressRead) { read.cancel(context.Canceled) }},
		{name: "the daemon's deadline while the worker still holds the reply", cause: errTotalsBound,
			end: func(eventProgressRead) { clock.fire(streamDrainBound) }},
	} {
		control := watchEventProgress(&watch, worker)
		close(control.release)
		_, applied := eventProgressTitle(r, r.key, tc.name)
		read := testwait.Receive(t, "the control's model totals request", control.started)
		testwait.Receive(t, "the worker to hold the control's reply", control.frames)
		tc.end(read)
		late, after := eventProgressTitle(r, r.issues[1].key, "Another issue after "+tc.name)
		testwait.Receive(t, "the control's read to end", control.finished)
		if _, err := observeEventProgress(r, control, read.ctx, late); !errors.Is(err, tc.cause) {
			t.Fatalf("%s: held-read observation returned %v, want %v", tc.name, err, tc.cause)
		}
		requireEventProgressApply(t, applied)
		requireEventProgressApply(t, after)
		t.Logf("observation rejected %s", tc.name)
	}

	watch.Store(nil)
	clock.fire(streamDrainBound)
	r.d.stop()
	missed := recordEventProgressChange(r, r.key, "Stop recorded while the daemon was down", "backlog")
	allowWorkflowRead := recoveryRead.hold(r.key)
	defer allowWorkflowRead()
	r.heldOutbox.hold(r.key, record.OutboxKindClaimRelease)
	r.heldOutbox.hold(r.key, record.OutboxKindSupervise)
	r.heldOutbox.hold(r.key, record.OutboxKindIssueSuspend)
	defer r.heldOutbox.release(r.key)
	r.reboot()
	recoveredClaim := r.d.claim(worker.token)
	if recoveredClaim.Locator == nil || recoveredClaim.Generation == 0 {
		t.Fatalf("no live process to recover for %s: %+v", worker.token, recoveredClaim)
	}
	lock, err := r.st.Pool().BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	var priorRevision int64
	if err := lock.QueryRow(t.Context(), `select last_dispatch_seq from issues where key = $1 for update`, missed.Key).Scan(&priorRevision); err != nil || priorRevision >= missed.LastSeq {
		t.Fatalf("hold recovery's issue write %s: committed revision %d, want below %d, error %v", missed.Key, priorRevision, missed.LastSeq, err)
	}
	recovery := watchEventProgress(&watch, worker)
	close(recovery.release)
	allowWorkflowRead()
	recoveredRead := testwait.Receive(t, "the reconciler to request totals after reading the missed stop", recovery.started)
	recoveredReply := testwait.Receive(t, "the worker to hold the recovery request", recovery.frames)
	if recoveredRead.generation != recoveredClaim.Generation {
		t.Fatalf("the held recovery request used worker generation %d, want %d", recoveredRead.generation, recoveredClaim.Generation)
	}
	var beforeStop int64
	if err := lock.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox where issue = $1`, missed.Key).Scan(&beforeStop); err != nil {
		t.Fatalf("read the existing outbox of %s before applying its recovered stop: %v", missed.Key, err)
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Logf("recovery request %s began at %s before unlocking the recovered issue's write",
		recoveredReply.ID, recoveredRead.started.UTC().Format(time.RFC3339Nano))
	revision, err := observeEventProgress(r, recovery, recoveredRead.ctx, missed)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("recovery committed issue %s at revision %d for withheld Dispatch event %s", missed.Key, revision, missed.id)
	row, request := eventProgressShutdown(r, beforeStop, worker.token)
	if err := recovery.pending(recoveredRead.ctx); err != nil {
		t.Fatalf("before observing shutdown row %d for %s: %v", row, worker.token, err)
	}
	t.Logf("committed shutdown row %d, claim %s, issue generation %d, while process generation %d incarnation %s still awaited its model totals",
		row, worker.token, request.Generation, recoveredClaim.Generation, recoveredClaim.Locator.Incarnation)
	following := recordEventProgressChange(r, r.issues[1].key, "Stop delivered while the recovered issue withholds totals", "backlog")
	r.relayIssueEvent(following.Key, following.status, "issue.updated", following.createdIssue)
	waitEventProgress(r, recovery, recoveredRead.ctx, following)
	worker.send(recoveredReply)
	if got := testwait.Receive(t, "the recovery request's answer after both stops committed", recovery.responded); got.err != nil || got.totals.Generation != recoveredClaim.Generation {
		t.Fatalf("the recovery request after release gave %+v, want process generation %d", got, recoveredClaim.Generation)
	}
	stillHeld := r.d.claim(worker.token)
	if stillHeld.Generation != recoveredClaim.Generation || stillHeld.Locator == nil ||
		stillHeld.Locator.Incarnation != recoveredClaim.Locator.Incarnation {
		t.Fatalf("the shutdown target changed before releasing its outbox row: %+v, originally %+v", stillHeld, recoveredClaim)
	}
	r.heldOutbox.release(r.key)
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the recovered stop to release its original process", func() bool {
		return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			ended := call.Released
			return call.Method == "Release" && ended.Claim == worker.token &&
				ended.Locator != nil && ended.Locator.Incarnation == recoveredClaim.Locator.Incarnation
		})
	})
	t.Logf("the runtime released process generation %d incarnation %s for %s",
		recoveredClaim.Generation, recoveredClaim.Locator.Incarnation, worker.token)
}

func TestDispatchLifecycleEventsCommitWhileModelTotalsArePending(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		other, refused bool
	}{
		{name: "same_issue"},
		{name: "other_issue", other: true},
		{name: "refused_request", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var watch atomic.Pointer[eventProgressRequest]
			var live atomic.Bool
			live.Store(true)
			diag := func(format string, args ...any) {
				if live.Load() {
					t.Logf("DIAG %s "+format, append([]any{time.Now().UTC().Format(time.RFC3339Nano)}, args...)...)
				}
			}
			r := newEventProgressRig(t, &watch, func(o *overrides) {
				o.beforeTaskSnapshot = func(_ context.Context, issue string) { diag("task snapshot of %s", issue) }
				o.modelTotalsJoined = func(token claim.Token) { diag("a fact joined the pending totals read of %s", token) }
			})
			t.Cleanup(func() {
				live.Store(false)
				t.Logf("DIAG the daemon's log of %s:\n%s", tc.name, r.logs.String())
			})
			diag("rig ready")
			requestIssue := r.key
			if tc.other {
				requestIssue = r.issues[1].key
			}
			worker := r.workerOf(requestIssue, claim.RoleArchitect)
			launch := r.d.claim(worker.token).Generation
			for _, issue := range []string{r.key, r.issues[1].key} {
				r.heldOutbox.hold(issue, record.OutboxKindClaimRelease)
				r.heldOutbox.hold(issue, record.OutboxKindSupervise)
				r.heldOutbox.hold(issue, record.OutboxKindIssueSuspend)
				defer r.heldOutbox.release(issue)
			}
			clock := holdReadClock(r.stepRecordsRig)
			held := watchEventProgress(&watch, worker)
			close(held.release)
			defer func() {
				watch.Store(nil)
				clock.fire(streamDrainBound)
			}()

			relay := func(issue, title, status string) eventProgressChange {
				change := recordEventProgressChange(r, issue, title, status)
				diag("Dispatch holds %s at revision %d (event %s); relaying it", issue, change.LastSeq, change.id)
				r.relayIssueEvent(change.Key, status, "issue.updated", change.createdIssue)
				diag("relayed %s revision %d", issue, change.LastSeq)
				return change
			}
			setup := relay(requestIssue, "Park to request model totals", "backlog")
			read := testwait.Receive(t, "the lifecycle event's model totals request", held.started)
			frame := testwait.Receive(t, "the authenticated worker to hold the reply", held.frames)
			if read.generation != launch {
				t.Fatalf("the lifecycle request used worker generation %d, want %d", read.generation, launch)
			}
			t.Logf("worker %s launch %d withheld reply %s after the request started at %s",
				worker.token, launch, frame.ID, read.started.UTC().Format(time.RFC3339Nano))
			waitEventProgress(r, held, read.ctx, setup)
			for _, status := range []string{"icebox", "backlog"} {
				change := relay(r.key, "Move the issue to "+status+" while the reply is held", status)
				waitEventProgress(r, held, read.ctx, change)
			}
			if tc.refused {
				frame.OK, frame.Totals, frame.Error = false, nil, "fixture refused the statistics request"
			}
			worker.send(frame)
			got := testwait.Receive(t, "the held statistics request to finish after both commits", held.responded)
			if got.totals.Generation != launch || (got.err != nil) != tc.refused {
				t.Fatalf("request after both commits returned %+v, want launch %d with refusal %t", got, launch, tc.refused)
			}
		})
	}
}

func TestAnotherIssueCommitsWhileTheCoveringTotalsWriterWaitsForItsLaunch(t *testing.T) {
	t.Parallel()
	var watch atomic.Pointer[eventProgressRequest]
	r := newEventProgressRig(t, &watch, nil)
	worker := r.worker(claim.RoleArchitect)
	generation := r.d.claim(worker.token).Generation
	worker.count("fixture", "row-lock")
	held := watchEventProgress(&watch, worker)
	close(held.release)
	defer watch.Store(nil)

	_, applied := eventProgressTitle(r, r.key, "Read a covering sample for the original issue")
	read := testwait.Receive(t, "the original launch's request to start", held.started)
	reply := testwait.Receive(t, "the original launch to hold its measured sample", held.frames)
	requireEventProgressApply(t, applied)
	if read.generation != generation || reply.Totals.Unavailable || reply.Totals.Read == 0 {
		t.Fatalf("worker launch %d returned %+v, want a measured sample for launch %d", read.generation, reply.Totals, generation)
	}

	pool := r.st.Pool()
	lock := holdLock(t, pool.Config(), fmt.Sprintf("%s generation %d", worker.token, generation),
		`select 1 from claim_launches where claim = $1 and generation = $2 for update`, worker.token, generation)
	defer func() { _ = lock.tx.Rollback(context.Background()) }()
	worker.send(reply)
	response := testwait.Receive(t, "the daemon transport to receive the measured sample", held.responded)
	if response.err != nil || response.totals.Generation != generation {
		t.Fatalf("covering sample returned %+v for launch %d", response, generation)
	}
	waiter := awaitWaiter(t, pool, nil, nil, "the covering totals upsert",
		"insert into claim_launches%on conflict (claim, generation) do update set newest%", lock)
	t.Logf("the covering totals writer backend %d is blocked by backend %d on %s", waiter.pid, lock.pid, lock.what)
	other, committed := eventProgressTitle(r, r.issues[1].key, "Unrelated issue commits while the launch is locked")
	requireProgressWithBlockedWriter(r, waiter, other, committed)
	lock.commit(t)
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the original launch to retain the covering sample", func() bool {
		launch := eventProgressLaunches(r, worker.token, generation).At(generation)
		return launch != nil && launch.Newest != nil && launch.Newest.Totals.Read == reply.Totals.Read &&
			slices.Equal(launch.Newest.Totals.Counts, []shimwire.ModelCount{{Model: "fixture/row-lock", Calls: 1}})
	})
}

func requireProgressWithBlockedWriter(r *ownerStepsRig, waiter lockWaiter, event eventProgressChange, applied <-chan error) {
	t := r.t
	t.Helper()
	var revision int64
	var title, status, stoppedBy string
	var receipt bool
	pool := r.st.Pool()
	if !testwait.Holds(2*time.Second, 20*time.Millisecond, func() bool {
		recorded, err := store.ReadOnly(t.Context(), pool, "read the event while the totals writer waits", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
			if event.source != "" {
				if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2)`,
					event.source, event.id).Scan(&receipt); err != nil {
					return nil, err
				}
			}
			return r.records.Issue(ctx, tx, event.Key)
		})
		if err != nil {
			t.Fatal(err)
		}
		if recorded != nil {
			title, revision, status, stoppedBy = recorded.Title, recorded.LastDispatchSeq, recorded.DispatchStatus, recorded.StoppedBy
		}
		return title == event.title && revision >= event.LastSeq && (event.source == "" || receipt) &&
			(event.status == "" || status == event.status && stoppedBy == event.Key)
	}) {
		blocked, err := waiter.stillWaits(t.Context(), pool)
		t.Fatalf("Dispatch event %s on %s did not commit revision %d while writer %d waited on row holder %d (still waiting: %t, error: %v); saw %q at %d, status %q, receipt %t",
			event.id, event.Key, event.LastSeq, waiter.pid, waiter.lock.pid, blocked, err, title, revision, status, receipt)
	}
	if blocked, err := waiter.stillWaits(t.Context(), pool); err != nil || !blocked {
		t.Fatalf("event %s committed after writer %d stopped waiting on row holder %d: blocked %t, error %v", event.id, waiter.pid, waiter.lock.pid, blocked, err)
	}
	if applied != nil {
		requireEventProgressApply(t, applied)
	}
	t.Logf("Dispatch event %s on %s committed revision %d while writer %d still waited on row holder %d",
		event.id, event.Key, revision, waiter.pid, waiter.lock.pid)
}

func newEventProgressRig(t *testing.T, watch *atomic.Pointer[eventProgressRequest], tune func(*overrides)) *ownerStepsRig {
	t.Helper()
	natsURL := workflowNATS(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	return newOwnerStepsRig(t, newLiveProofOn(t, natsURL), board, 2, config.Project{}, func(r *ownerStepsRig) {
		r.tune = func(o *overrides) {
			if tune != nil {
				tune(o)
			}
			original := o.supervising
			o.supervising = func(sup *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
				original(sup, apply)
				conns := sup.deps.Conns
				sup.deps.Conns = totalsConnLookup(func(token claim.Token) (runtime.Conn, bool) {
					conn, ok := conns.Conn(token)
					held := watch.Load()
					if !ok || held == nil || held.token != token {
						return conn, ok
					}
					authenticated, ok := conn.(interface{ Generation() uint64 })
					if !ok {
						t.Errorf("worker %s has no generation on its connection %T", token, conn)
						return conn, true
					}
					return eventProgressConn{
						totalsConn: totalsConn{Conn: conn, read: func(ctx context.Context) (runtime.LaunchTotals, error) {
							return held.read(ctx, authenticated.Generation(), conn)
						}},
						generation: authenticated.Generation(),
					}, true
				})
			}
		}
	})
}

func eventProgressShutdown(r *ownerStepsRig, after int64, token claim.Token) (int64, record.SuperviseRequest) {
	t := r.t
	t.Helper()
	rows, err := r.st.Pool().Query(t.Context(), `select o.id, o.payload, i.tree, i.generation
		from outbox o join issues i on i.key = o.issue
		where o.issue = $1 and o.kind = $2 and o.id > $3 order by o.id`, r.key, record.OutboxKindSupervise, after)
	if err != nil {
		t.Fatalf("read the supervise rows committed for the recovered stop of %s: %v", r.key, err)
	}
	defer rows.Close()
	var seen []record.SuperviseRequest
	for rows.Next() {
		row := record.OutboxRow{Issue: r.key, Kind: record.OutboxKindSupervise}
		var tree string
		var generation uint64
		if err := rows.Scan(&row.ID, &row.Payload, &tree, &generation); err != nil {
			t.Fatalf("read a committed supervise row for %s: %v", r.key, err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		request, ok := payload.(record.SuperviseRequest)
		if err != nil || !ok {
			t.Fatalf("decode committed supervise row %d: %T, %v", row.ID, payload, err)
		}
		seen = append(seen, request)
		target, err := request.ClaimOf(r.project, row.Issue)
		if err != nil {
			t.Fatalf("resolve the claim targeted by committed supervise row %d: %v", row.ID, err)
		}
		if request.Op == "end_session" && request.Release && target == token &&
			request.Tree == tree && request.Generation == generation {
			return row.ID, request
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read supervise rows of %s: %v", r.key, err)
	}
	t.Fatalf("the recovered stop of %s committed no shutdown for %s after row %d: %+v", r.key, token, after, seen)
	return 0, record.SuperviseRequest{}
}

type eventProgressRequest struct {
	token     claim.Token
	observed  atomic.Bool
	returned  atomic.Bool
	started   chan eventProgressRead
	frames    chan shimwire.ModelTotalsResult
	responded chan eventProgressResponse
	release   chan struct{}
	finished  chan struct{}
}

type eventProgressConn struct {
	totalsConn
	generation uint64
}

func (c eventProgressConn) Generation() uint64 { return c.generation }

type eventProgressRead struct {
	started    time.Time
	generation uint64
	ctx        context.Context
	cancel     context.CancelCauseFunc
	collection context.Context
}

type eventProgressResponse struct {
	totals runtime.LaunchTotals
	err    error
}

func watchEventProgress(watch *atomic.Pointer[eventProgressRequest], worker *stepClaimant) *eventProgressRequest {
	held := &eventProgressRequest{token: worker.token, started: make(chan eventProgressRead, 1),
		frames: make(chan shimwire.ModelTotalsResult, 1), responded: make(chan eventProgressResponse, 1),
		release: make(chan struct{}), finished: make(chan struct{})}
	worker.holdNextRead.Store(&held.frames)
	watch.Store(held)
	return held
}

func (h *eventProgressRequest) read(ctx context.Context, generation uint64, conn runtime.Conn) (runtime.LaunchTotals, error) {
	if !h.observed.CompareAndSwap(false, true) {
		return conn.ModelTotals(ctx)
	}
	read, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer close(h.finished)
	h.started <- eventProgressRead{ctx: read, cancel: cancel, started: time.Now(), collection: ctx, generation: generation}
	totals, err := conn.ModelTotals(read)
	h.returned.Store(true)
	h.responded <- eventProgressResponse{totals: totals, err: err}
	select {
	case <-h.release:
	case <-read.Done():
	}
	return totals, err
}

func (h *eventProgressRequest) pending(ctx context.Context) error {
	if err := context.Cause(ctx); err != nil {
		return fmt.Errorf("the daemon's model totals request ended: %w", err)
	}
	if h.returned.Load() {
		return fmt.Errorf("the daemon's model totals transport returned")
	}
	return nil
}

type eventProgressChange struct {
	createdIssue
	source, id, title, status string
	fact                      intake.Fact
}

func eventProgressTitle(r *ownerStepsRig, issue, title string) (eventProgressChange, <-chan error) {
	r.t.Helper()
	change := recordEventProgressChange(r, issue, title, "")
	change.source = "statistics-fixture"
	done := make(chan error, 1)
	go func() {
		result, err := r.apply(r.t.Context(), change.source, change.id, change.fact)
		if err == nil && (result.Refusal != nil || result.Duplicate || result.Unspent) {
			err = fmt.Errorf("apply event %s: %+v", change.id, result)
		}
		done <- err
	}()
	return change, done
}

func recordEventProgressChange(r *ownerStepsRig, issue, title, status string) eventProgressChange {
	r.t.Helper()
	write := map[string]any{"title": title}
	if status != "" {
		write["status"] = status
	}
	var changed createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+issue, write, http.StatusOK, &changed)
	if changed.Key != issue || changed.LastSeq <= 0 {
		r.t.Fatalf("Dispatch changed title: got issue %q revision %d, want %q at a positive revision", changed.Key, changed.LastSeq, issue)
	}
	var events []json.RawMessage
	if err := r.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=%d", issue, changed.LastSeq-1), &events); err != nil {
		r.t.Fatal(err)
	}
	for _, raw := range events {
		var event doneByChecksEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			r.t.Fatal(err)
		}
		if event.ID == 0 || event.Seq != changed.LastSeq || event.Type != "issue.updated" {
			continue
		}
		fact, _, err := intake.DecodeDispatchEvent(r.cfg.Project, issue, raw)
		if err != nil || fact == nil {
			r.t.Fatalf("decode Dispatch event %d: %v (%T)", event.ID, err, fact)
		}
		return eventProgressChange{createdIssue: changed, id: fmt.Sprint(event.ID), title: title, status: status, fact: fact}
	}
	r.t.Fatalf("Dispatch returned no issue.updated event for %s at revision %d", issue, changed.LastSeq)
	return eventProgressChange{}
}

func requireEventProgressApply(t *testing.T, applied <-chan error) {
	t.Helper()
	if err := testwait.Receive(t, "the daemon to finish applying the Dispatch event", applied); err != nil {
		t.Fatal(err)
	}
}

func waitEventProgress(r *ownerStepsRig, held *eventProgressRequest, readCtx context.Context, event eventProgressChange) {
	t := r.t
	t.Helper()
	revision, err := observeEventProgress(r, held, readCtx, event)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("committed %s for %s revision %d with title %q while the daemon's statistics read was pending", event.id, event.Key, revision, event.title)
}

func observeEventProgress(r *ownerStepsRig, held *eventProgressRequest, readCtx context.Context, event eventProgressChange) (int64, error) {
	t := r.t
	t.Helper()
	requireReceipt := event.source != ""
	var recordedTitle string
	var recordedSeq int64
	var processed bool
	var observed error
	var statusCommitted bool
	committed := func() bool {
		processed, observed = store.ReadOnly(t.Context(), r.st.Pool(), "read the committed Dispatch issue change", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			issue, err := r.records.Issue(ctx, tx, event.Key)
			if err == nil && issue != nil {
				recordedTitle, recordedSeq = issue.Title, issue.LastDispatchSeq
				statusCommitted = event.status == "" || issue.DispatchStatus == event.status && issue.StoppedBy == event.Key
			}
			var marked bool
			if err == nil && requireReceipt {
				err = tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2)`,
					event.source, event.id).Scan(&marked)
			}
			return marked, err
		})
		return held.pending(readCtx) != nil || ((!requireReceipt || processed) && observed == nil && recordedTitle == event.title && recordedSeq >= event.LastSeq && statusCommitted)
	}
	began := time.Now()
	applied := testwait.Holds(2*time.Second, 20*time.Millisecond, committed)
	if !applied {
		diagDump(r, fmt.Sprintf("%s revision %d not committed at the 2 s bound", event.Key, event.LastSeq))
		late := testwait.Holds(20*time.Second, 20*time.Millisecond, committed)
		t.Logf("DIAG %s: after %s, commit seen %t; read pending: %v; title %q revision %d",
			time.Now().UTC().Format(time.RFC3339Nano), time.Since(began), late, held.pending(readCtx), recordedTitle, recordedSeq)
		if !late {
			diagDump(r, "still not committed 20 s later")
		}
	}
	if err := held.pending(readCtx); err != nil {
		return recordedSeq, fmt.Errorf("before committing %q for %s at revision %d: %w", event.title, event.Key, event.LastSeq, err)
	}
	if !applied {
		return recordedSeq, fmt.Errorf("%s revision %d did not commit %s and title %q while the daemon's statistics read was pending: title %q revision %d, receipt %t, read error %v",
			event.Key, event.LastSeq, event.id, event.title, recordedTitle, recordedSeq, processed, observed)
	}
	return recordedSeq, nil
}

func eventProgressLaunches(r *ownerStepsRig, token claim.Token, generation uint64) record.AgentLaunches {
	r.t.Helper()
	launches, err := store.ReadOnly(r.t.Context(), r.st.Pool(), "read model totals at their launch identities", func(ctx context.Context, tx pgx.Tx) (record.AgentLaunches, error) {
		return r.records.AgentLaunches(ctx, tx, token, generation)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return launches
}

type eventProgressRecoveryRead struct {
	barrier atomic.Pointer[eventProgressWorkflowBarrier]
}

type eventProgressWorkflowBarrier struct {
	issue   string
	release chan struct{}
}

func (r *eventProgressRecoveryRead) beforeSnapshot(ctx context.Context, issue string) {
	if barrier := r.barrier.Load(); barrier != nil && issue == barrier.issue {
		select {
		case <-barrier.release:
		case <-ctx.Done():
		}
	}
}

func (r *eventProgressRecoveryRead) hold(issue string) func() {
	barrier := &eventProgressWorkflowBarrier{issue: issue, release: make(chan struct{})}
	r.barrier.Store(barrier)
	return sync.OnceFunc(func() {
		r.barrier.Store(nil)
		close(barrier.release)
	})
}

func diagDump(r *ownerStepsRig, label string) {
	t := r.t
	buf := make([]byte, 64<<20)
	n := goruntime.Stack(buf, true)
	var kept []string
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		if strings.Contains(g, "legion/daemon/internal/") && !strings.Contains(g, "diagDump") {
			kept = append(kept, g)
		}
	}
	t.Logf("DIAG %s %s: %d goroutines with daemon frames:\n%s", time.Now().UTC().Format(time.RFC3339Nano), label, len(kept), strings.Join(kept, "\n\n"))
	rows, err := r.st.Pool().Query(t.Context(), `select pid, coalesce(application_name, ''), coalesce(state, ''), coalesce(wait_event_type, ''),
		coalesce(wait_event, ''), coalesce((extract(epoch from now() - xact_start))::text, ''), left(coalesce(query, ''), 400)
		from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and coalesce(state, '') <> 'idle'`)
	if err != nil {
		t.Logf("DIAG pg_stat_activity: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var pid int
		var app, state, waitType, wait, age, query string
		if err := rows.Scan(&pid, &app, &state, &waitType, &wait, &age, &query); err != nil {
			t.Logf("DIAG pg_stat_activity row: %v", err)
			return
		}
		t.Logf("DIAG backend %d app %q state %q wait %s/%s xact age %s: %s", pid, app, state, waitType, wait, age, query)
	}
}
