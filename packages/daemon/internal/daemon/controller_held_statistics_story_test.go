package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheControllerIssueKeepsItsAgentsAndCommitsItsEventsWhileItsStatisticsReadIsHeld(t *testing.T) {
	t.Parallel()
	hooks := newCtlStatsHooks()
	r := newCtlCombinedRig(t, hooks.configure)
	trace := ctlCombinedStory(r, r.ctlCombinedTake())
	for _, agent := range []ctlCombinedTaskAgent{trace.build, trace.test} {
		if held := r.d.claim(agent.worker.token); held.Issue != r.key {
			t.Fatalf("task agent %s after the story works on %q, want %s", agent.worker.token, held.Issue, r.key)
		}
	}
	ctlStatsHeldReads(r.tasksRig, hooks)
}

type ctlStatsHooks struct {
	watch      atomic.Pointer[eventProgressRequest]
	traceJoins atomic.Bool
	joined     chan struct{}
	recovery   eventProgressRecoveryRead
}

func newCtlStatsHooks() *ctlStatsHooks {
	return &ctlStatsHooks{joined: make(chan struct{}, 8)}
}

func (h *ctlStatsHooks) configure(r *tasksRig) {
	ctlStatsSeedOtherIssue(r)
	previous := r.tune
	r.tune = func(o *overrides) {
		if previous != nil {
			previous(o)
		}
		o.holdOutbox = r.heldOutbox.holds
		before := o.beforeTaskSnapshot
		o.beforeTaskSnapshot = func(ctx context.Context, issue string) {
			if before != nil {
				before(ctx, issue)
			}
			h.recovery.beforeSnapshot(ctx, issue)
		}
		joined := o.modelTotalsJoined
		o.modelTotalsJoined = func(token claim.Token) {
			if joined != nil {
				joined(token)
			}
			if held := h.watch.Load(); h.traceJoins.Load() && held != nil && held.token == token {
				select {
				case h.joined <- struct{}{}:
				default:
				}
			}
		}
		supervising := o.supervising
		o.supervising = func(sup *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			if supervising != nil {
				supervising(sup, apply)
			}
			r.apply = apply
			conns := sup.deps.Conns
			sup.deps.Conns = totalsConnLookup(func(token claim.Token) (runtime.Conn, bool) {
				conn, ok := conns.Conn(token)
				held := h.watch.Load()
				if !ok || held == nil || held.token != token {
					return conn, ok
				}
				authenticated, ok := conn.(interface{ Generation() uint64 })
				if !ok {
					r.t.Errorf("agent %s has no launch generation on its connection %T", token, conn)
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
}

func ctlStatsSeedOtherIssue(r *tasksRig) {
	t := r.t
	t.Helper()
	first := r.issues[0]
	title := ownerStepsTitle(t, len(r.issues))
	var spec struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title,
		"spec": "A second issue whose architect answers statistics reads.\n"}, http.StatusCreated, &spec)
	if spec.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch created %s with no primary document", spec.Key)
	}
	created := spec.createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &created)
	r.specs[created.Key] = spec.PrimaryArtifactID
	r.issues = append(r.issues, walkIssue{key: created.Key, title: title, number: first.number + len(r.issues)})
	r.on(created.Key)
	r.seedAdmitted(created.Rank, created.LastSeq)
	r.on(first.key)
}

func ctlStatsRestart(r *tasksRig, whileDown func()) {
	t := r.t
	t.Helper()
	r.d.stop()
	whileDown()
	for _, c := range r.claims {
		if !c.exited.Load() && r.letGo(c.token) {
			c.closeConn()
			c.exited.Store(true)
		}
	}
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	for _, c := range r.claims {
		if !c.exited.Load() {
			c.reconnect()
		}
	}
}

func ctlStatsLaunchesOf(r *tasksRig, token claim.Token) []uint64 {
	var generations []uint64
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			generations = append(generations, call.Spec.Generation)
		}
	}
	return generations
}

func ctlStatsHeldReads(r *tasksRig, h *ctlStatsHooks) {
	t := r.t
	t.Helper()
	rig := r.ownerStepsRig
	active, other := r.issues[0].key, r.issues[1].key
	r.on(active)
	worker := r.workerOf(active, claim.RoleArchitect)
	otherWorker := r.workerOf(other, claim.RoleArchitect)
	if !r.built.connected(worker.token) {
		worker.relaunched()
	}
	original := r.d.claim(worker.token)
	if original.Locator == nil || original.Generation == 0 {
		t.Fatalf("the architect of %s has no live launch to ask for its count: %+v", active, original)
	}
	const model = "fixture/original"
	worker.count("fixture", "original")
	worker.count("fixture", "original")
	worker.holdReads.Store(true)

	clock := holdReadClock(r.stepRecordsRig)
	held := watchEventProgress(&h.watch, worker)
	releaseHeld := sync.OnceFunc(func() { close(held.release) })
	defer releaseHeld()
	defer func() {
		h.watch.Store(nil)
		clock.fire(streamDrainBound)
	}()

	setup, setupApplied := eventProgressTitle(rig, active, "Title that asks the architect for its model count")
	read := testwait.Receive(t, "the daemon to start a statistics read of the architect", held.started)
	reply := testwait.Receive(t, "the architect to hold its statistics reply", held.frames)
	if read.generation != original.Generation {
		t.Fatalf("the held statistics read went to launch %d of %s, want its live launch %d", read.generation, worker.token, original.Generation)
	}
	t.Logf("the daemon started its statistics read of %s launch %d at %s; the architect holds reply %s",
		worker.token, original.Generation, read.started.UTC().Format(time.RFC3339Nano), reply.ID)
	waitEventProgress(rig, held, read.ctx, setup)
	requireEventProgressApply(t, setupApplied)
	requests := worker.totalsRequests.Load()
	h.traceJoins.Store(true)
	for i, title := range []string{"First event while the architect holds its count", "Second event while the architect holds its count"} {
		event, applied := eventProgressTitle(rig, active, title)
		waitEventProgress(rig, held, read.ctx, event)
		requireEventProgressApply(t, applied)
		testwait.Receive(t, fmt.Sprintf("event %d to join the pending statistics read", i+1), h.joined)
	}
	h.traceJoins.Store(false)
	if extra := worker.totalsRequests.Load() - requests; extra != 0 {
		t.Fatalf("the two events sent %d more statistics requests while launch %d had one pending", extra, original.Generation)
	}

	otherGeneration := r.d.claim(otherWorker.token).Generation
	otherHeld := watchEventProgress(&h.watch, otherWorker)
	close(otherHeld.release)
	_, otherSetup := eventProgressTitle(rig, other, "Title that asks the other issue's architect for its count")
	otherRead := testwait.Receive(t, "a statistics read of the other issue's architect", otherHeld.started)
	otherReply := testwait.Receive(t, "the other issue's architect to hold its reply", otherHeld.frames)
	requireEventProgressApply(t, otherSetup)
	if otherRead.generation != otherGeneration {
		t.Fatalf("the other issue's held read went to launch %d, want %d", otherRead.generation, otherGeneration)
	}
	for _, title := range []string{"First event while the other issue holds its count", "Second event while the other issue holds its count"} {
		event, applied := eventProgressTitle(rig, active, title)
		waitEventProgress(rig, otherHeld, otherRead.ctx, event)
		requireEventProgressApply(t, applied)
	}
	otherWorker.send(otherReply)
	if got := testwait.Receive(t, "the other issue's statistics reply", otherHeld.responded); got.err != nil || got.totals.Generation != otherGeneration {
		t.Fatalf("the other issue's read returned %+v, want a reply of launch %d", got, otherGeneration)
	}
	if err := held.pending(read.ctx); err != nil {
		t.Fatalf("the architect's read of %s ended while the other issue held its reply: %v", active, err)
	}

	worker.send(reply)
	if got := testwait.Receive(t, "the daemon's transport to receive the original launch's reply", held.responded); got.err != nil || got.totals.Generation != original.Generation {
		t.Fatalf("the daemon received %+v, want the reply of launch %d", got, original.Generation)
	}
	startsBefore := ctlStatsLaunchesOf(r, worker.token)
	worker.exit(false)
	refusing := watchEventProgress(&h.watch, worker)
	close(refusing.release)
	worker.relaunched()
	replacement := r.d.claim(worker.token)
	starts := ctlStatsLaunchesOf(r, worker.token)[len(startsBefore):]
	if replacement.Generation <= original.Generation || !r.built.connected(worker.token) || !slices.Equal(starts, []uint64{replacement.Generation}) ||
		replacement.Locator == nil || replacement.Locator.Incarnation == original.Locator.Incarnation {
		t.Fatalf("after the architect's exit the daemon started launches %v (claim %+v), want one replacement launch after %d", starts, replacement, original.Generation)
	}
	select {
	case <-held.finished:
		t.Fatalf("the original launch's read returned to its collector before replacement launch %d was active", replacement.Generation)
	default:
	}
	releaseHeld()
	testwait.Receive(t, "the original launch's reply to reach its collector", held.finished)
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the delayed count to be kept", func() bool {
		launches := eventProgressLaunches(rig, worker.token, original.Generation)
		for _, generation := range []uint64{original.Generation, replacement.Generation} {
			if launch := launches.At(generation); launch != nil && launch.Newest != nil && launch.Newest.Totals.Read == reply.Totals.Read {
				return true
			}
		}
		return false
	})
	launches := eventProgressLaunches(rig, worker.token, original.Generation)
	if next := launches.At(replacement.Generation); next == nil || next.Newest != nil {
		t.Fatalf("replacement launch %d after the delayed reply of launch %d = %+v, want the replacement with an unknown count", replacement.Generation, original.Generation, next)
	}
	previous := launches.At(original.Generation)
	if previous == nil || previous.Newest == nil {
		t.Fatalf("original launch %d stayed unknown after its delayed reply %s", original.Generation, reply.ID)
	}
	want := []shimwire.ModelCount{{Model: model, Calls: 2}}
	if totals := previous.Newest.Totals; totals.Unavailable || totals.Overflowed || totals.OutsideForm != 0 || !slices.Equal(totals.Counts, want) {
		t.Fatalf("original launch %d counted %+v, want exactly %+v", original.Generation, totals, want)
	}
	t.Logf("the delayed reply kept %d calls to %s on launch %d while replacement launch %d stayed unknown", 2, model, original.Generation, replacement.Generation)

	_, refusedSetup := eventProgressTitle(rig, active, "Title that asks the replacement for a count it refuses")
	refusedRead := testwait.Receive(t, "the daemon to ask the replacement for its count", refusing.started)
	refused := testwait.Receive(t, "the replacement to hold its answer", refusing.frames)
	requireEventProgressApply(t, refusedSetup)
	if refusedRead.generation != replacement.Generation {
		t.Fatalf("the refused read went to launch %d, want replacement launch %d", refusedRead.generation, replacement.Generation)
	}
	for _, title := range []string{"First event before the replacement refuses", "Second event before the replacement refuses"} {
		event, applied := eventProgressTitle(rig, active, title)
		waitEventProgress(rig, refusing, refusedRead.ctx, event)
		requireEventProgressApply(t, applied)
	}
	worker.send(shimwire.ModelTotalsResult{ID: refused.ID, Error: "fixture declined to count"})
	if got := testwait.Receive(t, "the daemon to receive the refusal", refusing.responded); got.err == nil || got.totals.Generation != replacement.Generation {
		t.Fatalf("the replacement answered %+v, want a refusal from launch %d", got, replacement.Generation)
	}
	testwait.ReceiveWithin(t, 5*time.Second, "the refused read's collection to finish", "the transport returns before its collection writes", refusedRead.collection.Done())
	r.waitEmptyRead(worker.token, "refused: fixture declined to count")
	if newest := eventProgressLaunches(rig, worker.token, replacement.Generation).At(replacement.Generation); newest == nil || newest.Newest != nil {
		t.Fatalf("replacement launch %d after its refused read = %+v, want its count unknown", replacement.Generation, newest)
	}

	for _, tc := range []struct {
		name   string
		reject func(error, *eventProgressRequest) bool
		end    func(eventProgressRead, shimwire.ModelTotalsResult)
	}{
		{name: "cancellation while the worker still holds the reply",
			reject: func(err error, _ *eventProgressRequest) bool { return errors.Is(err, context.Canceled) },
			end:    func(read eventProgressRead, _ shimwire.ModelTotalsResult) { read.cancel(context.Canceled) }},
		{name: "the daemon's deadline while the worker still holds the reply",
			reject: func(err error, _ *eventProgressRequest) bool { return errors.Is(err, errTotalsBound) },
			end:    func(eventProgressRead, shimwire.ModelTotalsResult) { clock.fire(streamDrainBound) }},
		{name: "a reply before the event commits",
			reject: func(err error, control *eventProgressRequest) bool { return err != nil && control.returned.Load() },
			end:    func(_ eventProgressRead, frame shimwire.ModelTotalsResult) { worker.send(frame) }},
	} {
		control := watchEventProgress(&h.watch, worker)
		close(control.release)
		_, applied := eventProgressTitle(rig, active, tc.name)
		controlRead := testwait.Receive(t, "the trial's statistics read", control.started)
		frame := testwait.Receive(t, "the architect to hold the trial's reply", control.frames)
		tc.end(controlRead, frame)
		late, after := eventProgressTitle(rig, other, "Other issue after "+tc.name)
		testwait.Receive(t, "the trial's read to end", control.finished)
		if _, err := observeEventProgress(rig, control, controlRead.ctx, late); !tc.reject(err, control) {
			t.Fatalf("%s: held-read observation returned %v, want %v", tc.name, err, ctlStatsWant(tc.name))
		}
		requireEventProgressApply(t, applied)
		requireEventProgressApply(t, after)
		t.Logf("the observation rejected %s", tc.name)
	}

	h.watch.Store(nil)
	clock.fire(streamDrainBound)
	otherRecovery := h.recovery.hold(other)
	defer otherRecovery()
	var otherMissed eventProgressChange
	ctlStatsRestart(r, func() {
		otherMissed = recordEventProgressChange(rig, other, "Other issue parked while the daemon was down", "backlog")
	})
	otherRecovered := r.d.claim(otherWorker.token)
	if otherRecovered.Locator == nil || otherRecovered.Generation != otherGeneration {
		t.Fatalf("the restart did not keep the other issue's architect at launch %d: %+v", otherGeneration, otherRecovered)
	}
	otherLock := ctlStatsLockIssue(r, otherMissed)
	defer func() { _ = otherLock.Rollback(context.Background()) }()
	cut := watchEventProgress(&h.watch, otherWorker)
	close(cut.release)
	otherRecovery()
	cutRead := testwait.Receive(t, "the recovery to ask the other issue's architect for its count", cut.started)
	testwait.Receive(t, "the other issue's architect to hold its recovery reply", cut.frames)
	if cutRead.generation != otherRecovered.Generation {
		t.Fatalf("the other issue's recovery read went to launch %d, want %d", cutRead.generation, otherRecovered.Generation)
	}
	clock.fire(streamDrainBound)
	testwait.Receive(t, "the other issue's recovery read to end at the daemon's deadline", cut.finished)
	if err := otherLock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := observeEventProgress(rig, cut, cutRead.ctx, otherMissed); !errors.Is(err, errTotalsBound) {
		t.Fatalf("recovery, the daemon's deadline before the recovered stop commits: held-read observation returned %v, want %v", err, errTotalsBound)
	}

	h.watch.Store(nil)
	allowRecovery := h.recovery.hold(active)
	defer allowRecovery()
	for _, kind := range []record.OutboxKind{record.OutboxKindClaimRelease, record.OutboxKindSupervise, record.OutboxKindIssueSuspend} {
		r.heldOutbox.hold(active, kind)
	}
	defer r.heldOutbox.release(active)
	var missed eventProgressChange
	ctlStatsRestart(r, func() {
		missed = recordEventProgressChange(rig, active, "Stop recorded while the daemon was down", "backlog")
	})
	recovered := r.d.claim(worker.token)
	if recovered.Locator == nil || recovered.Generation != replacement.Generation || recovered.Locator.Incarnation != replacement.Locator.Incarnation {
		t.Fatalf("the restart did not keep replacement launch %d of the architect: %+v", replacement.Generation, recovered)
	}
	lock := ctlStatsLockIssue(r, missed)
	defer func() { _ = lock.Rollback(context.Background()) }()
	recovery := watchEventProgress(&h.watch, worker)
	close(recovery.release)
	allowRecovery()
	recoveredRead := testwait.Receive(t, "the recovery to ask the architect for its count after reading the missed stop", recovery.started)
	recoveredReply := testwait.Receive(t, "the architect to hold its recovery reply", recovery.frames)
	if recoveredRead.generation != recovered.Generation {
		t.Fatalf("the recovery read went to launch %d, want %d", recoveredRead.generation, recovered.Generation)
	}
	var beforeStop int64
	if err := lock.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox where issue = $1`, active).Scan(&beforeStop); err != nil {
		t.Fatalf("read the outbox of %s before its recovered stop: %v", active, err)
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Logf("recovery read %s of launch %d began at %s", recoveredReply.ID, recovered.Generation, recoveredRead.started.UTC().Format(time.RFC3339Nano))
	waitEventProgress(rig, recovery, recoveredRead.ctx, missed)
	row, request := eventProgressShutdown(rig, beforeStop, worker.token)
	if err := recovery.pending(recoveredRead.ctx); err != nil {
		t.Fatalf("before observing the recovered shutdown row %d: %v", row, err)
	}
	t.Logf("shutdown row %d for %s at issue generation %d committed while launch %d awaited its count", row, worker.token, request.Generation, recovered.Generation)
	following := recordEventProgressChange(rig, other, "Move the issue to icebox while the reply is held", "icebox")
	r.relayIssueEvent(following.Key, following.status, "issue.updated", following.createdIssue)
	waitEventProgress(rig, recovery, recoveredRead.ctx, following)
	worker.send(recoveredReply)
	if got := testwait.Receive(t, "the recovery read's reply after both effects", recovery.responded); got.err != nil || got.totals.Generation != recovered.Generation {
		t.Fatalf("the recovery read returned %+v, want the reply of launch %d", got, recovered.Generation)
	}
	if still := r.d.claim(worker.token); still.Generation != recovered.Generation || still.Locator == nil || still.Locator.Incarnation != recovered.Locator.Incarnation {
		t.Fatalf("the shutdown target changed before its outbox row ran: %+v, recovered %+v", still, recovered)
	}
	r.heldOutbox.release(active)
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the recovered stop to release the architect's launch", func() bool {
		return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			return call.Method == "Release" && call.Released.Claim == worker.token &&
				call.Released.Locator != nil && call.Released.Locator.Incarnation == recovered.Locator.Incarnation
		})
	})
}

func ctlStatsWant(name string) string {
	switch {
	case strings.HasPrefix(name, "cancellation"):
		return context.Canceled.Error()
	case strings.HasPrefix(name, "the daemon's deadline"):
		return errTotalsBound.Error()
	}
	return "a rejection after the daemon's model totals transport returned"
}

func ctlStatsLockIssue(r *tasksRig, missed eventProgressChange) pgx.Tx {
	t := r.t
	t.Helper()
	lock, err := r.st.Pool().BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var revision int64
	if err := lock.QueryRow(t.Context(), `select last_dispatch_seq from issues where key = $1 for update`, missed.Key).Scan(&revision); err != nil || revision >= missed.LastSeq {
		_ = lock.Rollback(context.Background())
		t.Fatalf("hold the recovered write of %s: committed revision %d, want below %d (%v)", missed.Key, revision, missed.LastSeq, err)
	}
	return lock
}
