package daemon

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type laneHold struct {
	issue  string
	armed  atomic.Bool
	held   atomic.Int64
	waited atomic.Int64
	until  func() bool
}

func (h *laneHold) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !h.armed.Load() || !strings.Contains(data.SQL, traceDueRowsOfIssue) || len(data.Args) != 10 {
		return ctx
	}
	names, ok := data.Args[8].([]string)
	if issue, _ := data.Args[9].(string); !ok || len(names) == 0 || issue != h.issue || record.LaneOf(record.OutboxKind(names[0])) != record.LaneOf(record.OutboxKindSupervise) {
		return ctx
	}
	h.held.Add(1)
	began := time.Now()
	for end := began.Add(5 * time.Second); time.Now().Before(end) && !h.until(); {
		time.Sleep(5 * time.Millisecond)
	}
	h.waited.Add(int64(time.Since(began)))
	return ctx
}

func (h *laneHold) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestARoleMessageThePauseHeldForARoleItStoppedIsDeliveredOnceAfterTheResume(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	if _, err := r.pool.Exec(r.ctx, `insert into pod_releases (project, issue, generation, roles, at)
		values ($1, $2, 1, 'implementer', $3)`, r.project, issue, r.clock.Now().UTC().Add(-2*time.Hour)); err != nil {
		t.Fatalf("record a release of %s's pod: %v", issue, err)
	}
	r.envoy.gone(worker)
	hold := &laneHold{issue: issue, until: func() bool {
		return strings.Contains(r.logs.String(), "given its phase's task")
	}}
	r.o.storeTracer = hold
	trace := r.traced()
	r.boot()

	pause := r.pauseProject()
	r.awaitState(worker, supervise.StateSuspended, "the pause stops the idle implementer")
	const body = "The checks of your head settled."
	message := r.enqueue(issue, record.RoleMessage{Role: string(worker), Body: body})
	r.awaitLanePass(trace, issue, record.OutboxKindRoleMessage)
	if sent := r.envoy.publishedTo(worker); len(sent) != 0 {
		t.Fatalf("the role message was published %d times while the project was paused, want it held", len(sent))
	}
	if n := r.count(`select count(*) from outbox where id = $1`, message); n != 1 {
		t.Fatalf("the role message's row is gone while the project is paused, want it held")
	}

	attempts := heldRowAttempts(t, r, message)
	before := len(r.rt.launches())
	r.resumeProject()
	testwait.Eventually(t, "the held role message's first attempt after the resume", func() bool { return attempts() != 0 })
	if attempts() == -1 {
		t.Fatalf("the held role message's row ended at its first attempt, with %d publishes taken for the role; want it waiting through the listener's gone answer for the role the pause stopped",
			len(r.envoy.publishedTo(worker)))
	}
	r.applyFact("listener", "held-role-message-gone", intake.ListenerWake{Kind: intake.ListenerWakeRole,
		Role: string(worker), At: r.clock.Now(), Report: "report-of-the-held-role-message"})
	r.runPacing(before, 1, func(launch waveLaunch) {
		if launch.claim == worker {
			hold.armed.Store(true)
			r.ready(worker)
			r.envoy.hold(worker)
		}
	}, func(api.State) {})
	testwait.WithinPolling(t, 6*time.Minute, 200*time.Millisecond, "the held role message to reach the role after its launch", func() bool {
		return len(r.envoy.publishedTo(worker)) > 0 && attempts() == -1
	})
	t.Logf("HOLD held %d passes of the queue for %v; rows at the look at %v: %v", hold.held.Load(), time.Duration(hold.waited.Load()), time.Now().UTC().Format("15:04:05.000000"), r.outboxRows(issue))
	defer func() { t.Logf("TIMELINE\n%s", r.tail(80)) }()
	noRowLeft(t, r, issue, "role_message/", "supervise/start")
	r.settled(worker)

	if sent := r.envoy.publishedTo(worker); len(sent) != 1 || sent[0].message != body {
		t.Fatalf("the role message reached the role %d times (%+v), want once with its body", len(sent), sent)
	}
	var launchedAfter int
	for _, launch := range r.rt.launches()[before:] {
		if launch.claim == worker {
			launchedAfter++
		}
	}
	if launchedAfter != 1 {
		t.Fatalf("the implementer launched %d times after the resume, want once", launchedAfter)
	}
	if wakes := r.count(`select count(*) from pod_resumes where issue = $1 and role = 'implementer'`, issue); wakes != 1 {
		t.Fatalf("the implementer took %d wakes after the resume, want one", wakes)
	}
	var held, release int64
	if err := r.pool.QueryRow(r.ctx, `select coalesce(pause_id, 0), release_id from pod_resumes where issue = $1 and role = 'implementer'`,
		issue).Scan(&held, &release); err != nil {
		t.Fatalf("read the implementer's wake: %v", err)
	}
	if held != pause.ID || release != 0 {
		t.Fatalf("the implementer's wake is marked with pause %d and release %d, want pause %d and no release", held, release, pause.ID)
	}
}

func TestARoleMessageThePauseHeldForARoleReleasedBeforeThePauseKeepsMainsRule(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.seed(r.root(issue, phase.Implementing), r.released(issue, claim.RoleImplementer))
	if _, err := r.pool.Exec(r.ctx, `insert into pod_releases (project, issue, generation, roles, at)
		values ($1, $2, 1, 'implementer', $3)`, r.project, issue, r.clock.Now().UTC().Add(-2*time.Hour)); err != nil {
		t.Fatalf("record a release of %s's pod: %v", issue, err)
	}
	trace := r.traced()
	r.boot()

	r.pauseProject()
	message := r.enqueue(issue, record.RoleMessage{Role: string(worker), Body: "The checks of your head settled."})
	r.awaitLanePass(trace, issue, record.OutboxKindRoleMessage)
	if n := r.count(`select count(*) from outbox where id = $1`, message); n != 1 {
		t.Fatalf("the role message's row is gone while the project is paused, want it held")
	}
	before := len(r.rt.launches())
	r.resumeProject()
	testwait.Eventually(t, "the held role message's row to finish after the resume", func() bool {
		return r.count(`select count(*) from outbox where id = $1`, message) == 0
	})
	if starts := r.startRows(issue, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the held role message's end left the starts %v of %s's implementer, want none", starts, issue)
	}
	r.settled(worker)
	if sent := r.envoy.publishedTo(worker); len(sent) != 0 {
		t.Fatalf("the role message was published %d times to a role released before the pause, want none", len(sent))
	}
	if launched := len(r.rt.launches()) - before; launched != 0 || len(r.state().WakesWaiting) != 0 {
		t.Fatalf("the held role message launched %d roles and left %d wakes waiting, want none", launched, len(r.state().WakesWaiting))
	}
	if wakes := r.count(`select count(*) from pod_resumes where issue = $1 and role = 'implementer'`, issue); wakes != 0 {
		t.Fatalf("the implementer took %d wakes, want none", wakes)
	}
}

func TestARoleMessageThePauseHeldForARoleItStoppedSurvivesTheGapBetweenItsReadyAndItsRoleClaim(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	r.envoy.gone(worker)
	r.boot()

	r.pauseProject()
	r.awaitState(worker, supervise.StateSuspended, "the pause stops the idle implementer")
	const body = "The checks of your head settled."
	message := r.enqueue(issue, record.RoleMessage{Role: string(worker), Body: body})
	attempts := heldRowAttempts(t, r, message)
	before := len(r.rt.launches())
	r.resumeProject()
	testwait.Eventually(t, "the held role message's first attempt after the resume", func() bool { return attempts() != 0 })
	r.applyFact("listener", "held-role-message-gone", intake.ListenerWake{Kind: intake.ListenerWakeRole,
		Role: string(worker), At: r.clock.Now(), Report: "report-of-the-held-role-message"})
	r.runPacing(before, 1, func(launch waveLaunch) {
		if launch.claim == worker {
			r.ready(worker)
		}
	}, func(api.State) {})
	atReady := attempts()
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the row's next attempt after the role's ready, its topic not yet claimed", func() bool {
		n := attempts()
		return n == -1 || n > atReady
	})
	r.envoy.hold(worker)
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the held role message's row to end", func() bool { return attempts() == -1 })
	noRowLeft(t, r, issue, "role_message/")
	if sent := r.envoy.publishedTo(worker); len(sent) != 1 || sent[0].message != body {
		t.Fatalf("the held role message reached the role %d times once its row ran between the role's ready and its role claim, want once with its body", len(sent))
	}
}

func TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseBeforeTheRoleIsBack(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	r.envoy.gone(worker)
	r.boot()

	r.pauseProject()
	r.awaitState(worker, supervise.StateSuspended, "the first pause stops the idle implementer")
	const body = "The checks of your head settled."
	message := r.enqueue(issue, record.RoleMessage{Role: string(worker), Body: body})
	attempts := heldRowAttempts(t, r, message)
	r.resumeProject()
	testwait.Eventually(t, "the held role message's first attempt after the first resume", func() bool { return attempts() != 0 })
	if attempts() == -1 {
		t.Fatalf("the held role message's row ended at its first attempt after the first resume, want it waiting for the role")
	}
	second := r.pauseProject()
	if n := r.makeDue(record.OutboxKindRoleMessage, issue); n != 1 {
		t.Fatalf("%d role message rows of %s made due while the second pause stands, want the held one", n, issue)
	}
	before := len(r.rt.launches())
	r.resumeProject()
	if held := r.heldByPause(message); held != second.ID {
		t.Fatalf("the held role message's row is marked with pause %d after the second resume (-1: the row has ended), want the second pause, %d",
			held, second.ID)
	}
	r.applyFact("listener", "held-role-message-gone-2", intake.ListenerWake{Kind: intake.ListenerWakeRole,
		Role: string(worker), At: r.clock.Now(), Report: "report-of-the-held-role-message-2"})
	r.runPacing(before, 1, func(launch waveLaunch) {
		if launch.claim == worker {
			r.ready(worker)
			r.envoy.hold(worker)
		}
	}, func(api.State) {})
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the held role message's row to end", func() bool { return attempts() == -1 })
	noRowLeft(t, r, issue, "role_message/")
	if sent := r.envoy.publishedTo(worker); len(sent) != 1 || sent[0].message != body {
		t.Fatalf("the held role message reached the role %d times across a second pause, want once with its body", len(sent))
	}
}

func TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseWhoseStopItsResumeCancels(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	r.envoy.gone(worker)
	r.boot()

	r.pauseProject()
	r.awaitState(worker, supervise.StateSuspended, "the first pause stops the idle implementer")
	const body = "The checks of your head settled."
	message := r.enqueue(issue, record.RoleMessage{Role: string(worker), Body: body})
	attempts := heldRowAttempts(t, r, message)
	before := len(r.rt.launches())
	r.resumeProject()
	testwait.Eventually(t, "the held role message's first attempt after the first resume", func() bool { return attempts() != 0 })
	if attempts() == -1 {
		t.Fatalf("the held role message's row ended at its first attempt after the first resume, want it waiting for the role")
	}
	r.applyFact("listener", "held-role-message-gone", intake.ListenerWake{Kind: intake.ListenerWakeRole,
		Role: string(worker), At: r.clock.Now(), Report: "report-of-the-held-role-message"})
	r.runPacing(before, 1, func(waveLaunch) {}, func(api.State) {})
	testwait.Eventually(t, "the implementer's launch to record its process", func() bool {
		c := r.claim(worker)
		return c.State == supervise.StateLaunching && c.Locator != nil
	})

	second := r.pauseProject()
	stopsEnded := func(end string) int {
		return r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and coalesce(ended_as, '') = $3`,
			second.ID, string(worker), end)
	}
	testwait.Eventually(t, "the second pause's stop of the launching implementer, open until its ready", func() bool { return stopsEnded("") == 1 })
	if n := r.makeDue(record.OutboxKindRoleMessage, issue); n != 1 {
		t.Fatalf("%d role message rows of %s made due while the second pause stands, want the held one", n, issue)
	}
	if c := r.claim(worker); c.State != supervise.StateLaunching {
		t.Fatalf("the implementer is %s while the second pause stands, want its launch still waiting for its ready", c.State)
	}
	held := attempts()
	r.resumeProject()
	if cancelled := stopsEnded(string(store.PauseStopCancelled)); cancelled != 1 {
		t.Fatalf("the second resume cancelled %d stops of the implementer, want the second pause's one open stop", cancelled)
	}
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the held role message's attempt after the second resume, the implementer not ready yet", func() bool {
		n := attempts()
		return n == -1 || n > held
	})
	if attempts() == -1 {
		t.Fatalf("the held role message's row ended at its attempt after the second resume, with %d publishes taken for the role; want it still owed to the role under the first pause's stop: the second pause's cancelled stop stopped nothing",
			len(r.envoy.publishedTo(worker)))
	}
	r.ready(worker)
	r.envoy.hold(worker)
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the held role message's row to end", func() bool { return attempts() == -1 })
	noRowLeft(t, r, issue, "role_message/")
	if sent := r.envoy.publishedTo(worker); len(sent) != 1 || sent[0].message != body {
		t.Fatalf("the held role message reached the role %d times across a second pause whose stop its resume cancelled, want once with its body", len(sent))
	}
}

func TestAHeldRoleMessageIsOwedUntilAnEndEventOfItsDebt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	runner := &outbox{pool: pool, records: records, trees: outboxTreeStore(t, pool), project: "legion", log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	base := time.Now().UTC().Add(-time.Hour)
	pauseOf := func(began, ended time.Time) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
			values ('LEGION', $1, 'operator', 'a pause of the test', $2, 'operator', '') returning id`, began, ended).Scan(&id); err != nil {
			t.Fatalf("record a pause: %v", err)
		}
		return id
	}
	first, second := pauseOf(base, base.Add(10*time.Minute)), pauseOf(base.Add(20*time.Minute), base.Add(30*time.Minute))
	var standing int64
	if err := pool.QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', $1, 'operator', 'a pause of the test that stands') returning id`, base.Add(40*time.Minute)).Scan(&standing); err != nil {
		t.Fatalf("record the pause that stands: %v", err)
	}
	type role struct {
		token claim.Token
		issue string
	}
	implementer := func(key, status string) role {
		t.Helper()
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: key, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 5})
		return role{token: mustClaimToken(t, key, claim.RoleImplementer), issue: key}
	}
	stop := func(pause int64, of role, end store.PauseStopEnd, at time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as)
			values ($1, 'LEGION', $2, $3, 'implementer', $4, case when $5::text = '' then null else $4::timestamptz end, nullif($5::text, ''))`,
			pause, string(of.token), of.issue, at, string(end)); err != nil {
			t.Fatalf("record pause %d's stop of %s: %v", pause, of.token, err)
		}
	}
	release := func(of role, at time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into pod_releases (project, issue, generation, roles, at) values ('legion', $1, 1, 'implementer', $2)`,
			of.issue, at); err != nil {
			t.Fatalf("record a release of %s's pod: %v", of.issue, err)
		}
	}
	stopped, cancelled := implementer("LEGION-1", "in_progress"), implementer("LEGION-2", "in_progress")
	left, releasedSince := implementer("LEGION-3", "backlog"), implementer("LEGION-4", "in_progress")
	takenOver, open := implementer("LEGION-5", "in_progress"), implementer("LEGION-6", "in_progress")
	failedSince, stoppedAgain := implementer("LEGION-7", "in_progress"), implementer("LEGION-8", "in_progress")
	releasedElsewhere := implementer("LEGION-9", "in_progress")
	for _, of := range []role{stopped, cancelled, left, releasedSince, takenOver, open, failedSince, stoppedAgain, releasedElsewhere} {
		stop(first, of, store.PauseStopStopped, base.Add(5*time.Minute))
	}
	release(stopped, base.Add(-time.Hour))
	stop(second, cancelled, store.PauseStopCancelled, base.Add(30*time.Minute))
	release(releasedSince, base.Add(15*time.Minute))
	stop(second, takenOver, store.PauseStopTakenOver, base.Add(25*time.Minute))
	stop(standing, open, "", base.Add(45*time.Minute))
	stop(second, failedSince, store.PauseStopFailed, base.Add(25*time.Minute))
	release(stoppedAgain, base.Add(15*time.Minute))
	stop(second, stoppedAgain, store.PauseStopStopped, base.Add(25*time.Minute))
	if _, err := pool.Exec(ctx, `insert into pod_releases (project, issue, generation, roles, at) values ('otherproject', $1, 1, 'implementer', $2)`,
		releasedElsewhere.issue, base.Add(15*time.Minute)); err != nil {
		t.Fatalf("record another project's release of %s's pod: %v", releasedElsewhere.issue, err)
	}

	view := func(of role, state supervise.ClaimState, by supervise.SuspendSource) supervise.ClaimView {
		return supervise.ClaimView{Claim: supervise.Claim{Token: of.token, Project: "legion", Tree: of.issue, Issue: of.issue,
			Role: claim.RoleImplementer, State: state, SuspendedBy: by}}
	}
	type owedCase struct {
		name string
		held int64
		view supervise.ClaimView
		want int64
	}
	var cases []owedCase
	for _, state := range supervise.States() {
		want := first
		if supervise.IsGone(state) {
			want = 0
		}
		cases = append(cases, owedCase{string(state), second, view(stopped, state, ""), want})
	}
	for _, by := range supervise.SuspendSources() {
		want := int64(0)
		if by == supervise.SuspendedByReleased {
			want = first
		}
		cases = append(cases, owedCase{"suspended by " + string(by), second, view(stopped, supervise.StateSuspended, by), want})
	}
	cases = append(cases,
		owedCase{"launching, a later stop of it cancelled", second, view(cancelled, supervise.StateLaunching, ""), first},
		owedCase{"launching, a later stop of it taken over", second, view(takenOver, supervise.StateLaunching, ""), first},
		owedCase{"launching, a later stop of it still open", second, view(open, supervise.StateLaunching, ""), first},
		owedCase{"idle again, a later stop of it failed", second, view(failedSince, supervise.StateIdle, ""), first},
		owedCase{"launching, stopped again after a release of its pod", second, view(stoppedAgain, supervise.StateLaunching, ""), second},
		owedCase{"released, its issue out of the workflow", second, view(left, supervise.StateSuspended, supervise.SuspendedByReleased), 0},
		owedCase{"released, its row held by no pause", 0, view(stopped, supervise.StateSuspended, supervise.SuspendedByReleased), 0},
		owedCase{"released, its pod released after the stop", second, view(releasedSince, supervise.StateSuspended, supervise.SuspendedByReleased), 0},
		owedCase{"released, its issue's pod released after the stop by another project's daemon", second,
			view(releasedElsewhere, supervise.StateSuspended, supervise.SuspendedByReleased), first},
	)
	for _, c := range cases {
		if got, err := runner.heldMessageOwed(ctx, record.OutboxRow{Issue: c.view.Issue, HeldByPause: c.held}, c.view); err != nil || got != c.want {
			t.Errorf("%s: heldMessageOwed = %d, %v; want %d", c.name, got, err, c.want)
		}
	}
}

func heldRowAttempts(t *testing.T, r *pauseDaemonRig, id int64) func() int {
	return func() int {
		var n int
		if err := r.pool.QueryRow(r.ctx, `select coalesce(max(attempts), -1) from outbox where id = $1`, id).Scan(&n); err != nil {
			t.Fatalf("read outbox row %d: %v", id, err)
		}
		return n
	}
}

func noRowLeft(t *testing.T, r *pauseDaemonRig, issue string, kinds ...string) {
	t.Helper()
	for id, what := range r.outboxRows(issue) {
		for _, kind := range kinds {
			if strings.HasPrefix(what, kind) {
				t.Fatalf("the outbox holds row %d (%s) of %s after the held role message ended, want none of %q left", id, what, issue, kinds)
			}
		}
	}
}
