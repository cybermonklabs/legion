package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestARoleMessageHeldByPauseReachesTheRoleWhoseProcessDiedDuringIt(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	role := r.running(issue, claim.RoleArchitect, supervise.StateIdle)
	r.seed(r.root(issue, phase.Implementing), role)
	r.envoy.gone(role.Token)
	trace := r.traced()
	r.boot()

	held := r.pauseProject()
	r.handle(role.Token, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *role.Locator, Kind: runtime.Gone, At: r.clock.Now(),
	}})
	if launches := r.rt.launchesOf(role.Token); len(launches) != 0 {
		t.Fatalf("the role launched %d times while paused, want no replacement yet", len(launches))
	}
	if n := r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2`, held.ID, role.Token); n != 0 {
		t.Fatalf("the pause recorded %d stops of the role, want none", n)
	}

	const body = "The checks of your head settled."
	message := r.enqueue(issue, record.RoleMessage{Role: string(role.Token), Body: body})
	r.awaitLanePass(trace, issue, record.OutboxKindRoleMessage)
	attempts := heldRowAttempts(t, r, message)
	if n := attempts(); n != 0 {
		t.Fatalf("the role message had %d attempts during the pause, want it held", n)
	}

	r.resumeProject()
	testwait.Eventually(t, "an attempt to deliver the held message before the role claims its topic", func() bool { return attempts() != 0 })
	if attempts() == -1 {
		t.Fatal("the held role message finished undelivered before the replacement held its topic")
	}
	r.awaitLaunch(role.Token, 1)
	r.ready(role.Token)
	r.envoy.hold(role.Token)
	passRowWait(t, r, message)
	testwait.Eventually(t, "the held message's row to end after the role claims its topic", func() bool { return attempts() == -1 })
	sent := r.envoy.publishedTo(role.Token)
	if n := len(slices.DeleteFunc(sent, func(p pauseEnvoyPublish) bool { return p.Message != body })); n != 1 {
		t.Fatalf("the role received %d copies of %q, want one", n, body)
	}
}

func TestARoleMessageThePauseHeldForARoleItStoppedIsDeliveredOnceAfterTheResume(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.envoy.gone(worker)
	trace := r.traced()
	r.bootTaskImplementers(issue)

	first := r.pauseProject()
	r.runLegacyPauseStop(first.ID, worker)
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
	workerBefore := len(r.rt.launchesOf(worker))
	r.resumeProject()
	testwait.Eventually(t, "the held role message's first attempt after the resume", func() bool { return attempts() != 0 })
	if attempts() == -1 {
		t.Fatalf("the held role message's row ended at its first attempt, with %d publishes taken for the role; want it waiting through the listener's gone answer for the role the pause stopped",
			len(r.envoy.publishedTo(worker)))
	}
	r.applyFact("listener", "held-role-message-gone", intake.ListenerWake{Kind: intake.ListenerWakeRole,
		Role: string(worker), At: r.clock.Now(), Report: "report-of-the-held-role-message"})
	r.awaitLaunch(worker, workerBefore+1)
	r.ready(worker)
	r.envoy.hold(worker)
	passRowWait(t, r, message)
	testwait.WithinPolling(t, 6*time.Minute, 200*time.Millisecond, "the held role message to reach the role after its launch", func() bool {
		return len(r.envoy.publishedTo(worker)) > 0 && attempts() == -1
	})
	noRowLeft(t, r, issue, "role_message/", "supervise/start")
	r.settled(worker)

	deliveredOnce := func() string {
		if sent := r.envoy.publishedTo(worker); len(sent) != 1 || sent[0].Message != body {
			return fmt.Sprintf("the role message reached the role %d times (%+v), want once with its body", len(sent), sent)
		}
		var launchedAfter int
		for _, launch := range r.rt.launches()[before:] {
			if launch.claim == worker {
				launchedAfter++
			}
		}
		if launchedAfter != 1 {
			return fmt.Sprintf("the implementer launched %d times after the resume, want once", launchedAfter)
		}
		if wakes := r.linesOf(supervise.WakeRanMessage, worker); len(wakes) != 1 {
			return fmt.Sprintf("the implementer took %d wakes after the resume, want one", len(wakes))
		}
		return ""
	}
	var again string
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		again = deliveredOnce()
		return again != ""
	}) {
		t.Fatal(again)
	}
}

func TestARoleMessageThePauseHeldForARoleItStoppedSurvivesTheGapBetweenItsReadyAndItsRoleClaim(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.envoy.gone(worker)
	r.bootTaskImplementers(issue)

	first := r.pauseProject()
	r.runLegacyPauseStop(first.ID, worker)
	const body = "The checks of your head settled."
	message := r.enqueue(issue, record.RoleMessage{Role: string(worker), Body: body})
	attempts := heldRowAttempts(t, r, message)
	workerBefore := len(r.rt.launchesOf(worker))
	r.resumeProject()
	testwait.Eventually(t, "the held role message's first attempt after the resume", func() bool { return attempts() != 0 })
	r.applyFact("listener", "held-role-message-gone", intake.ListenerWake{Kind: intake.ListenerWakeRole,
		Role: string(worker), At: r.clock.Now(), Report: "report-of-the-held-role-message"})
	r.awaitLaunch(worker, workerBefore+1)
	r.ready(worker)
	atReady := attempts()
	passRowWait(t, r, message)
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the row's next attempt after the role's ready, its topic not yet claimed", func() bool {
		n := attempts()
		return n == -1 || n > atReady
	})
	r.envoy.hold(worker)
	passRowWait(t, r, message)
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the held role message's row to end", func() bool { return attempts() == -1 })
	noRowLeft(t, r, issue, "role_message/")
	var sent []pauseEnvoyPublish
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		sent = r.envoy.publishedTo(worker)
		return len(sent) != 1 || sent[0].Message != body
	}) {
		t.Fatalf("the held role message reached the role %d times once its row ran between the role's ready and its role claim, want once with its body", len(sent))
	}
}

func TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseBeforeTheRoleIsBack(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.envoy.gone(worker)
	r.bootTaskImplementers(issue)

	first := r.pauseProject()
	r.runLegacyPauseStop(first.ID, worker)
	testwait.Eventually(t, "the first pause's stop to end stopped", func() bool {
		return r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped'`,
			first.ID, string(worker)) == 1
	})
	const body = "The checks of your head settled."
	message := r.enqueue(issue, record.RoleMessage{Role: string(worker), Body: body})
	attempts := heldRowAttempts(t, r, message)
	workerBefore := len(r.rt.launchesOf(worker))
	r.resumeProject()
	testwait.Eventually(t, "the held role message's first attempt after the first resume", func() bool { return attempts() != 0 })
	if attempts() == -1 {
		t.Fatalf("the held role message's row ended at its first attempt after the first resume, want it waiting for the role")
	}
	r.awaitLaunch(worker, workerBefore+1)
	testwait.Eventually(t, "the implementer's first launch to record its process before its ready", func() bool {
		c := r.claim(worker)
		return c.State == supervise.StateLaunching && c.Locator != nil
	})

	second := r.pauseProject()
	r.runLegacyPauseStop(second.ID, worker)
	stopped := r.claim(worker)
	if stopped.Locator != nil {
		t.Fatalf("the implementer retains its process %+v after the second pause, want it queued with no process", stopped.Locator)
	}
	testwait.Eventually(t, "the second pause's stop to end stopped, not cancelled", func() bool {
		return r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped'`,
			second.ID, string(worker)) == 1
	})
	if n := r.makeDue(record.OutboxKindRoleMessage, issue); n != 1 {
		t.Fatalf("%d role message rows of %s made due while the second pause stands, want the held one", n, issue)
	}
	mark := r.mark()
	r.resumeProject()
	var held int64
	if err := r.pool.QueryRow(r.ctx, `select coalesce((select coalesce(held_by_pause, 0) from outbox where id = $1), -1)`,
		message).Scan(&held); err != nil {
		t.Fatalf("read the pause outbox row %d is marked with: %v", message, err)
	}
	if held != second.ID {
		t.Fatalf("the held role message's row is marked with pause %d after the second resume (-1: the row has ended), want the second pause, %d",
			held, second.ID)
	}
	r.applyFact("listener", "held-role-message-gone-2", intake.ListenerWake{Kind: intake.ListenerWakeRole,
		Role: string(worker), At: r.clock.Now(), Report: "report-of-the-held-role-message-2"})
	r.awaitLaunch(worker, workerBefore+2)
	wakes := slices.DeleteFunc(r.linesAfter(mark, supervise.WakeRanMessage), func(line map[string]any) bool { return line["claim"] != string(worker) })
	if len(wakes) == 0 || wakes[len(wakes)-1]["paced"] != true {
		t.Fatalf("the implementer's launch after the second resume wrote %v, want a wake line that says paced", wakes)
	}
	r.ready(worker)
	r.envoy.hold(worker)
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the held role message's row to end", func() bool { return attempts() == -1 })
	noRowLeft(t, r, issue, "role_message/")
	var sent []pauseEnvoyPublish
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		sent = r.envoy.publishedTo(worker)
		return len(sent) != 1 || sent[0].Message != body
	}) {
		t.Fatalf("the held role message reached the role %d times across a second pause, want once with its body", len(sent))
	}
}

func TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseWhoseStopItsResumeCancels(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.envoy.gone(worker)
	r.bootTaskImplementers(issue)

	first := r.pauseProject()
	r.runLegacyPauseStop(first.ID, worker)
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
	launchesBeforeSecond := len(r.rt.launchesOf(worker))
	original := r.claim(worker)
	stopsBeforeSecond := r.rt.suspendedOf(worker)

	second := r.pauseProject()
	r.openLegacyPauseStop(second.ID, worker)
	stopsEnded := func(end string) int {
		return r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and coalesce(ended_as, '') = $3`,
			second.ID, string(worker), end)
	}
	if pending := stopsEnded(""); pending != 1 {
		t.Fatalf("the earlier daemon left %d pending stops under the second Pause, want one", pending)
	}
	if n := r.makeDue(record.OutboxKindRoleMessage, issue); n != 1 {
		t.Fatalf("%d role message rows of %s made due while the second pause stands, want the held one", n, issue)
	}
	if c := r.claim(worker); c.State != supervise.StateLaunching || c.Locator == nil || *c.Locator != *original.Locator {
		t.Fatalf("the second Pause changed the original launching worker: before %+v, after %+v", original, c)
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
	if after := r.claim(worker); after.Generation != original.Generation || after.Locator == nil || *after.Locator != *original.Locator ||
		len(r.rt.launchesOf(worker)) != launchesBeforeSecond || r.rt.suspendedOf(worker) != stopsBeforeSecond {
		t.Fatalf("the cancelled stop changed the original worker: before %+v, after %+v", original, after)
	}
	passRowWait(t, r, message)
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the held role message's row to end", func() bool { return attempts() == -1 })
	noRowLeft(t, r, issue, "role_message/")
	var sent []pauseEnvoyPublish
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		sent = r.envoy.publishedTo(worker)
		return len(sent) != 1 || sent[0].Message != body
	}) {
		t.Fatalf("the held role message reached the role %d times across a second pause whose stop its resume cancelled, want once with its body", len(sent))
	}
}

func TestAHeldRoleMessageIsOwedUntilAnEndEventOfItsDebt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	runner := &outbox{pool: pool, records: records, trees: outboxTreeStore(t, pool), project: "legion", log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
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
	stopped, cancelled := implementer("LEGION-1", "in_progress"), implementer("LEGION-2", "in_progress")
	left := implementer("LEGION-3", "backlog")
	takenOver, open := implementer("LEGION-5", "in_progress"), implementer("LEGION-6", "in_progress")
	failedSince, stoppedAgain := implementer("LEGION-7", "in_progress"), implementer("LEGION-8", "in_progress")
	returning := implementer("LEGION-9", "in_progress")
	departed := implementer("LEGION-10", "backlog")
	for _, of := range []role{stopped, cancelled, left, takenOver, open, failedSince, stoppedAgain} {
		stop(first, of, store.PauseStopStopped, base.Add(5*time.Minute))
	}
	stop(second, cancelled, store.PauseStopCancelled, base.Add(30*time.Minute))
	stop(second, takenOver, store.PauseStopTakenOver, base.Add(25*time.Minute))
	stop(standing, open, "", base.Add(45*time.Minute))
	stop(second, failedSince, store.PauseStopFailed, base.Add(25*time.Minute))
	stop(second, stoppedAgain, store.PauseStopStopped, base.Add(25*time.Minute))

	view := func(of role, state supervise.ClaimState) supervise.ClaimView {
		return supervise.ClaimView{Claim: supervise.Claim{Token: of.token, Project: "legion", Tree: of.issue, Issue: of.issue,
			Role: claim.RoleImplementer, State: state}}
	}
	awaitingStart := view(returning, supervise.StateQueued)
	awaitingStart.BootRelaunchOwed = true
	operatorStopped := awaitingStart
	operatorStopped.StoppedStartRow = -1
	missingIssue := role{token: mustClaimToken(t, "LEGION-11", claim.RoleImplementer), issue: "LEGION-11"}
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
		cases = append(cases, owedCase{string(state), second, view(stopped, state), want})
	}
	cases = append(cases,
		owedCase{"launching, a later stop of it cancelled", second, view(cancelled, supervise.StateLaunching), first},
		owedCase{"launching, a later stop of it taken over", second, view(takenOver, supervise.StateLaunching), first},
		owedCase{"launching, a later stop of it still open", second, view(open, supervise.StateLaunching), first},
		owedCase{"idle again, a later stop of it failed", second, view(failedSince, supervise.StateIdle), first},
		owedCase{"launching, stopped again by a later pause", second, view(stoppedAgain, supervise.StateLaunching), second},
		owedCase{"queued, its issue out of the workflow", second, view(left, supervise.StateQueued), 0},
		owedCase{"queued, its row held by no pause", 0, view(stopped, supervise.StateQueued), 0},
		owedCase{"launching without a pause stop", second, view(returning, supervise.StateLaunching), second},
		owedCase{"ready before claiming the topic, without a pause stop", second, view(returning, supervise.StateReady), second},
		owedCase{"queued without a launch or pause stop", second, view(returning, supervise.StateQueued), 0},
		owedCase{"queued with a launch owed", second, awaitingStart, second},
		owedCase{"queued after the operator stopped it", second, operatorStopped, 0},
		owedCase{"exhausted without a pause stop", second, view(returning, supervise.StateExhausted), 0},
		owedCase{"launching but its issue left the workflow, without a pause stop", second, view(departed, supervise.StateLaunching), 0},
		owedCase{"launching but its issue is absent", second, view(missingIssue, supervise.StateLaunching), 0},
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

// passRowWait moves the rig's clock to the time the row's last attempt set for its next one. The
// outbox reads the daemon's clock, which the rig moves only when a test moves it, so a row that waits
// through a back-off runs again only once the test moves that clock past the wait.
func passRowWait(t *testing.T, r *pauseDaemonRig, id int64) {
	t.Helper()
	var at time.Time
	r.eventually(fmt.Sprintf("outbox row %d out of a lane's lease", id), func() bool {
		var leased bool
		err := r.pool.QueryRow(r.ctx, `select lease_token <> '', next_at from outbox where id = $1`, id).Scan(&leased, &at)
		if errors.Is(err, pgx.ErrNoRows) {
			at = time.Time{}
			return true
		}
		if err != nil {
			t.Fatalf("read outbox row %d: %v", id, err)
		}
		return !leased
	})
	if !at.IsZero() {
		r.clock.advanceTo(at)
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
