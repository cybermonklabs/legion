package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func TestPausedAnswerWakeStaysWithTheStoppedSessionUntilResume(t *testing.T) {
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleArchitect} {
		t.Run(string(role), func(t *testing.T) { pausedAnswerWake(t, role) })
	}
}

func pausedAnswerWake(t *testing.T, role claim.Role) {
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, role)
	active := r.running(issue, role, supervise.StateIdle)
	var work *pauseTaskWork
	if role == claim.RoleImplementer {
		active = inIssueWorkspace(active)
		r.seed(r.taskRoot(issue), active)
		work = r.taskWork()
		work.give(issue, role)
	} else {
		r.seed(r.root(issue, phase.Implementing), active)
		r.board.retainStatusChange(issue, 1, "in_progress", "", true)
	}
	r.envoy.gone(worker)
	trace := r.traced()
	r.boot()
	if work != nil {
		work.awaitGiven(role, issue)
	}
	check := func(session string, want bool) {
		t.Helper()
		held, err := r.st.PauseStoppedSession(r.ctx, worker, session)
		if err != nil || held != want {
			t.Fatalf("pause stop for %s = %t (%v), want %t", session, held, err, want)
		}
	}
	check(active.Session, false)
	r.pauseProject()
	stopped := r.awaitState(worker, supervise.StateQueued, "the pause stops the running agent")
	if stopped.ProjectReleased() || stopped.Session != active.Session {
		t.Fatalf("want a pause stop of %s, not a release or replacement: %+v", active.Session, stopped)
	}
	check(stopped.Session, true)
	check("older-session", false)
	before := len(r.rt.launchesOf(worker))
	stamp := r.clock.Now().UTC()
	if _, err := r.st.RegisterConversation(r.ctx, store.AgentConversation{
		Session: stopped.Session, Project: r.project, Issue: issue, Role: role, Token: worker,
		Harness: runtime.BackendOmp, Location: stopped.SessionFile, StartedAt: stamp, RecordedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	gate := newAnswerGate(nil, func(token claim.Token) (supervise.ClaimView, bool) {
		return r.machine(token).View(), true
	})
	box := &outbox{pool: r.pool, records: r.records, project: r.project, dispatchProject: r.cfg.Project}
	cfg := answerloop.Config{
		Project: r.project, Store: r.st, Gate: gate, Now: r.dueNow, Log: quietLogger(),
		Paused: func() bool { return r.state().Paused != nil }, PauseStopped: r.st.PauseStoppedSession,
		Wakes:     releasedWakes{outbox: box, now: r.dueNow, log: quietLogger()},
		Decisions: routedDecisions{outbox: box, now: r.dueNow, log: quietLogger()},
	}
	want := "The check completed while you were stopped."
	topic := "notifications.role." + string(worker)
	h := intake.Handoff{Project: r.project, OriginalTopic: topic, TargetSession: stopped.Session, RoleToken: string(worker),
		Envelope: intake.HandoffEnvelope{Source: "github", EventID: "check-completed", DedupeKey: "check-key", Topic: topic, Payload: want}}
	posted := make(chan string, 2)
	if role == claim.RoleArchitect {
		want = "Selected: B"
		h.Envelope.Source, h.Envelope.EventID, h.Envelope.DedupeKey = "dispatch", "dispatch-34", "dispatch-34"
		h.Envelope.Payload = fmt.Sprintf(`{"id":34,"type":"ask.answered","issue_key":%q,"actor":{"kind":"user","id":"person@example.com"},
			"payload":{"id":"pause-decision","kind":"question","issue_key":%q,"answer":{"selected":["B"],"text":"Use B. Why not A?"}}}`, issue, issue)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case req.Method == http.MethodGet && req.URL.Path == "/api/v1/asks/pause-decision":
				_, _ = fmt.Fprintf(w, `{"ask":{"id":"pause-decision","issue_key":%q,"author":{"kind":"session","id":%q}},"replies":[]}`, issue, stopped.Session)
			case req.Method == http.MethodPost && req.URL.Path == "/api/v1/issues/"+issue+"/comments":
				var post struct {
					Actor dispatch.Actor `json:"actor"`
					AskID string         `json:"ask_id"`
					Body  string         `json:"body"`
				}
				if err := json.NewDecoder(req.Body).Decode(&post); err != nil || post.AskID != "pause-decision" || post.Actor.Kind != "session" || post.Actor.ID != stopped.Session {
					t.Errorf("wrong reply on the paused ask: %+v, %v", post, err)
				}
				posted <- post.Body
				w.WriteHeader(http.StatusCreated)
			default:
				t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		t.Cleanup(server.Close)
		cfg.Dispatch = dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)
	}
	loop, err := answerloop.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if dropped, err := loop.Receive(r.ctx, h, raw); dropped || err != nil {
			t.Fatalf("original delivery or retry lost: dropped=%t err=%v", dropped, err)
		}
	}
	if role == claim.RoleArchitect {
		open, err := r.st.OpenQuestions(r.ctx, r.project)
		if err != nil || len(open) != 1 || !open[0].HoldsDecision || open[0].Session != stopped.Session {
			t.Fatalf("want one mixed decision in the stopped session: %+v, %v", open, err)
		}
		// Resume at the durable boundary after the model appended its answer.
		q := open[0]
		q.State, q.ReplyKind, q.ReplyText = store.QuestionAppended, string(answer.Answered), "A failed the checks."
		if err := r.st.UpdateQuestion(r.ctx, q, store.QuestionReceived); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(r.ctx)
		done := make(chan struct{})
		go func() { defer close(done); loop.Run(ctx) }()
		t.Cleanup(func() { stop(); <-done })
		r.eventually("the answer posted to the original ask before the resume", func() bool {
			stored, found, err := r.st.Question(r.ctx, q.ID)
			return err == nil && found && stored.State == store.QuestionPosted
		})
		if len(posted) != 1 || !strings.HasPrefix(<-posted, q.ReplyText) {
			t.Fatal("the mixed decision's answer did not post once before resume")
		}
	}
	r.awaitLanePass(trace, issue, record.OutboxKindAgentMessage)
	const rows = `select count(*) from outbox where issue = $1 and kind = 'agent_message'`
	if n := r.count(rows, issue); n != 1 || len(r.envoy.publishedTo(worker)) != 0 || len(r.envoy.sentDirect()) != 0 || len(r.rt.launchesOf(worker)) != before {
		t.Fatalf("wake not held once during the pause: rows=%d published=%d launches=%d", n, len(r.envoy.publishedTo(worker)), len(r.rt.launchesOf(worker))-before)
	}
	var row int64
	var created time.Time
	if err := r.pool.QueryRow(r.ctx, `select id, created_at from outbox where issue = $1 and kind = 'agent_message'`, issue).Scan(&row, &created); err != nil {
		t.Fatal(err)
	}
	key := record.OutboxPublishKey(row, created)
	// A resumed architect also receives a catch-up notice from the workflow.
	// Look for the held row itself and any copy of its payload on the role.
	publishedToRole := func() bool {
		return slices.ContainsFunc(r.envoy.publishedTo(worker), func(p pauseEnvoyPublish) bool {
			return p.DedupeKey == key || strings.Contains(p.Message, want) || strings.Contains(p.Message, "pause-decision") || strings.Contains(p.Message, "Why not A?")
		})
	}
	r.resumeProject()
	check(stopped.Session, false)
	r.awaitLaunch(worker, before+1)
	r.ready(worker)
	if got := r.claim(worker).Session; got != stopped.Session {
		t.Fatalf("resume replaced %s with %s", stopped.Session, got)
	}
	r.envoy.registered(worker, "different-holder")
	r.makeDue(record.OutboxKindAgentMessage, issue)
	r.awaitLanePass(trace, issue, record.OutboxKindAgentMessage)
	if publishedToRole() || len(r.envoy.sentDirect()) != 0 || r.count(rows, issue) != 1 {
		t.Fatal("the daemon sent a held message before its original session held the role")
	}
	r.envoy.registered(worker, stopped.Session)
	r.makeDue(record.OutboxKindAgentMessage, issue)
	r.eventually("the held delivery to finish after the role registers", func() bool {
		return r.count(rows, issue) == 0
	})
	r.settled(worker)
	sent := r.envoy.sentDirect()
	if len(sent) != 1 || sent[0].Target != stopped.Session || strings.Count(sent[0].Text, want) != 1 || sent[0].Key != key ||
		sent[0].Source != "legion-daemon:"+r.cfg.Project || sent[0].Handoff == nil || *sent[0].Handoff ||
		publishedToRole() || len(r.rt.launchesOf(worker)) != before+1 {
		t.Fatalf("resume did not address the original session exactly once: direct=%+v role=%+v", sent, r.envoy.publishedTo(worker))
	}
	if role == claim.RoleArchitect && (!strings.Contains(sent[0].Text, "pause-decision") || strings.Contains(sent[0].Text, "Why not A?") || len(posted) != 0) {
		t.Fatalf("resume lost the decision or repeated the answered question: %+v", sent)
	}
	if !sent[0].Live {
		t.Fatal("the wake did not require a connected session")
	}
	t.Logf("resume delivered once to %s from %s: %s", sent[0].Target, sent[0].Source, sent[0].Text)
}

func TestPauseCatchUpDoesNotTakeAnAlreadyQueuedSession(t *testing.T) {
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	prior := r.stopped(issue, claim.RoleArchitect)
	r.seed(r.root(issue, phase.Implementing), prior, r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	r.boot()
	if c := r.claim(prior.Token); c.State != supervise.StateQueued || c.Session != prior.Session || c.Locator != nil {
		t.Fatalf("need an already queued supervised session before the pause: %+v", c)
	}
	held := r.pauseProject()
	r.awaitState(r.token(issue, claim.RoleImplementer), supervise.StateQueued, "a running peer stops for this pause")
	if n := r.count(`select count(*) from claims where token = $1 and not over and session = $2`, string(prior.Token), prior.Session); n != 1 {
		t.Fatalf("expected the original non-over queued claim, got %d", n)
	}
	stopped, err := r.st.PauseStoppedSession(r.ctx, prior.Token, prior.Session)
	if n := r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2`, held.ID, string(prior.Token)); n != 0 || err != nil || stopped {
		t.Fatalf("catch-up claimed an already queued session: stops=%d paused=%t err=%v", n, stopped, err)
	}
}

func TestAnOldWakeNeverReachesTheReplacementSession(t *testing.T) {
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	current := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	current.Session = "replacement-session"
	r.seed(r.root(issue, phase.Implementing), current)
	r.envoy.registered(current.Token, current.Session)
	r.boot()
	if got := r.claim(current.Token).Session; got != current.Session {
		t.Fatalf("want the replacement registered before the row runs: %s", got)
	}
	id := r.enqueue(issue, record.AgentMessage{Claim: current.Token, Role: current.Role, Session: "earlier-session", Text: "Only for the earlier session."})
	attempts := heldRowAttempts(t, r, id)
	r.eventually("the outbox to try the old session's wake", func() bool { return attempts() != 0 })
	if got := attempts(); got < 1 || len(r.envoy.publishedTo(current.Token)) != 0 || len(r.envoy.sentDirect()) != 0 {
		t.Fatalf("the replacement took the old session's wake: attempts=%d role=%+v direct=%+v", got, r.envoy.publishedTo(current.Token), r.envoy.sentDirect())
	}
}

func TestRestorationGateRejectsAHandOffAfterFailedBackfill(t *testing.T) {
	r := newPauseRig(t)
	sup, _ := r.supervisor()
	p := plan{project: "legion", clock: supervise.RealClock{}, answers: answersReads{backfillDSN: "postgres://[invalid"}}
	s := &supervision{supervisor: sup, log: quietLogger(), restoreRegistry: func(context.Context) error { return nil }}
	gate := intake.NewHandoffGate(func(context.Context, intake.Handoff, []byte) (bool, error) {
		t.Fatal("failed backfill made a missing history conclusive")
		return true, nil
	})
	s.enableAnswers(config.Config{}, p, r.st, nil, gate.Restored)
	if err := s.restoreRegistry(r.ctx); err == nil || !strings.Contains(err.Error(), "open the conversation store") {
		t.Fatalf("the controlled invalid DSN did not fail backfill: %v", err)
	}
	ctx, cancel := context.WithTimeout(r.ctx, time.Second)
	defer cancel()
	if dropped, err := gate.Receive(ctx, intake.Handoff{}, nil); dropped || err == nil || !strings.Contains(err.Error(), "open the conversation store") {
		t.Fatalf("a failure to restore should keep the original handoff open: %t, %v", dropped, err)
	}
}

func TestPauseDoesNotClaimAnAgentsOwnExitAfterRestart(t *testing.T) {
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	active := r.running(issue, claim.RoleArchitect, supervise.StateWorking)
	peer := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	r.seed(r.root(issue, phase.Implementing), active, peer)
	r.boot()
	held := r.pauseProject()
	r.awaitState(peer.Token, supervise.StateQueued, "the pause stops the idle peer")
	const open = `select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_at is null`
	if r.claim(active.Token).State != supervise.StateWorking || r.count(open, held.ID, string(active.Token)) != 1 {
		t.Fatal("need an open pause stop of an agent still in its turn")
	}
	r.handle(active.Token, supervise.RequestExit{Claim: active.Token, Generation: active.Generation, Session: active.Session, Reason: "the agent finished its work"})
	r.awaitState(active.Token, supervise.StateQueued, "the agent's own exit commits before the pause retries")
	check := func(stage string) {
		t.Helper()
		for _, c := range []supervise.Claim{peer, active} {
			if got := r.claim(c.Token); got.Session != c.Session || got.State != supervise.StateQueued {
				t.Fatalf("%s: lost queued session %s: %+v", stage, c.Session, got)
			}
			paused, err := r.st.PauseStoppedSession(r.ctx, c.Token, c.Session)
			if err != nil || paused != (c.Token == peer.Token) {
				t.Errorf("%s: wrong pause attribution for %s: paused=%t err=%v", stage, c.Role, paused, err)
			}
		}
	}
	check("after natural exit")
	r.restart()
	r.eventually("the rebooted daemon to settle the outstanding stop", func() bool {
		return r.count(open, held.ID, string(active.Token)) == 0
	})
	check("after restart")
}

func TestAbandonedSessionFinishesItsWakeAndPassesItsDecision(t *testing.T) {
	testUndeliverableWake(t, true)
}

func TestRefusedSessionWakePassesItsDecision(t *testing.T) {
	testUndeliverableWake(t, false)
}

func testUndeliverableWake(t *testing.T, abandoned bool) {
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	target := worker.Session
	if abandoned {
		worker.Abandoned = supervise.AbandonedSession{Session: target, SessionFile: worker.SessionFile, At: r.clock.Now(), Why: "fresh session requested"}
		worker.Session, worker.SessionFile = "replacement-session", "/sessions/replacement-session.jsonl"
	} else {
		r.envoy.sendStatus = http.StatusForbidden
	}
	r.seed(r.root(issue, phase.Implementing), worker)
	r.envoy.registered(worker.Token, worker.Session)
	r.boot()
	r.controllerUp()
	r.envoy.registered(r.controller(), r.claim(r.controller()).Session)
	decision := &record.AgentMessageDecision{ID: "dispatch:paused-choice", Asker: "user:person@example.com", Text: "Proceed with B.", Ref: "dispatch://" + issue + "/ask/paused-choice"}
	for range 2 {
		id := r.enqueue(issue, record.AgentMessage{Claim: worker.Token, Role: worker.Role, Session: target, Text: "Act on the saved decision.", Decision: decision})
		attempts := heldRowAttempts(t, r, id)
		r.eventually("the daemon to try the decision", func() bool { return attempts() != 0 })
		if attempts() != -1 {
			t.Fatalf("undeliverable wake still retrying: abandoned=%t rows=%v", abandoned, r.outboxRows(issue))
		}
	}
	if count := r.count(`select count(*) from processed_events where source = 'agent-decision' and event_id = $1`, decision.ID); count != 1 {
		t.Fatalf("the undelivered decision was passed %d times", count)
	}
	if abandoned && len(r.envoy.sentDirect()) != 0 {
		t.Fatal("the replacement received a wake for an abandoned session")
	}
	if !abandoned && len(r.envoy.sentDirect()) != 2 {
		t.Fatal("both rows must reach the listener's permanent refusal")
	}
	passed := func() int {
		n := 0
		for _, publication := range r.envoy.publishedTo(r.controller()) {
			var notice record.Notice
			if err := json.Unmarshal([]byte(publication.Payload), &notice); err != nil || notice.AgentDecision == nil {
				continue
			}
			if d := notice.AgentDecision; d.ID == decision.ID && d.Session == target && d.Ref == decision.Ref && strings.Contains(d.Text, decision.Text) {
				n++
			}
		}
		return n
	}
	r.eventually("the controller to receive the undelivered decision", func() bool { return passed() > 0 })
	if n := passed(); n != 1 {
		t.Fatalf("two rows passed the same decision %d times", n)
	}
	t.Logf("abandoned=%t: the controller received one decision for %s", abandoned, target)
}

func TestTemporarySessionLossKeepsTheDecisionUntilTheSameSessionReturns(t *testing.T) {
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	r.seed(r.root(issue, phase.Implementing), worker)
	r.envoy.registered(worker.Token, worker.Session)
	r.boot()
	decision := &record.AgentMessageDecision{ID: "dispatch:temporary", Text: "Choose B.", Ref: "dispatch://" + issue + "/ask/temporary"}
	var id int64
	for i, response := range []struct {
		status int
		body   string
	}{
		{http.StatusConflict, ""},
		{http.StatusNotFound, ""},
		{0, fmt.Sprintf(`{"recipient":%q,"state":"stopped"}`, worker.Session)},
		{0, `{"recipient":"successor","state":"connected","recipient_state":"live"}`},
		{0, ""},
	} {
		r.envoy.mu.Lock()
		r.envoy.sendStatus, r.envoy.sendReply = response.status, response.body
		r.envoy.mu.Unlock()
		if i == 0 {
			id = r.enqueue(issue, record.AgentMessage{Claim: worker.Token, Role: worker.Role, Session: worker.Session, Text: "Act on B.", Decision: decision})
		} else if r.makeDue(record.OutboxKindAgentMessage, issue) != 1 {
			t.Fatal("lost the pending session wake")
		}
		attempts := heldRowAttempts(t, r, id)
		r.eventually("a stored result for this attempt", func() bool { return attempts() == -1 || attempts() > i })
		if done := attempts() == -1; done != (response.status == 0 && response.body == "") {
			t.Fatalf("session wake finished=%t after status %d and body %s", done, response.status, response.body)
		}
		sent := r.envoy.sentDirect()
		if len(sent) != i+1 || sent[i].Key != sent[0].Key || sent[i].Target != worker.Session {
			t.Fatalf("session or delivery key changed: %+v", sent)
		}
	}
	if r.count(`select count(*) from processed_events where source = 'agent-decision' and event_id = $1`, decision.ID) != 0 {
		t.Fatal("temporary absence passed on the original session's decision")
	}
}

// TestPauseAcrossSupervisorUpgrade runs the writer in a separate binary
// with the previous supervisor. Only the test's own database crosses over.
func TestPauseAcrossSupervisorUpgrade(t *testing.T) {
	type fixture struct{ Project, Database, Issue, Session, SessionFile string }
	if os.Getenv("LEGION_TEST_PAUSE_WRITER") == "1" {
		var f fixture
		if err := json.NewDecoder(os.Stdin).Decode(&f); err != nil || f.Database == "" || f.Project == "" {
			t.Fatal("missing scratch pause fixture")
		}
		r := pauseRigOn(t, nil, f.Project, f.Database)
		issue := r.issue(1)
		if f.Issue != "" {
			issue = f.Issue
		}
		working := r.running(issue, claim.RoleArchitect, supervise.StateWorking)
		if f.Issue != "" {
			if f.Session == "" || f.SessionFile == "" {
				t.Fatal("missing registered native fixture")
			}
			working.Session, working.SessionFile = f.Session, f.SessionFile
		}
		idle := inIssueWorkspace(r.running(issue, claim.RoleImplementer, supervise.StateIdle))
		queued := r.stopped(issue, claim.RoleTester)
		root := r.root(issue, phase.Implementing)
		root.LastDispatchSeq = pauseTaskWorkRevision
		r.seed(root, working, idle, queued)
		r.boot()
		if got := r.claim(queued.Token); got.State != supervise.StateQueued || got.Session != queued.Session {
			t.Fatal("missing the already queued peer")
		}
		held := r.pauseProject()
		r.awaitState(idle.Token, supervise.StateQueued, "the previous supervisor to stop the idle agent")
		if r.claim(working.Token).State != supervise.StateWorking || r.count(`select count(*) from project_pause_stops where pause_id=$1 and claim=$2 and ended_at is null`, held.ID, string(working.Token)) != 1 {
			t.Fatal("the working agent must have a pending stop before it exits")
		}
		r.handle(working.Token, supervise.RequestExit{Claim: working.Token, Generation: working.Generation, Session: working.Session, Reason: "worker completed independently"})
		r.awaitState(working.Token, supervise.StateQueued, "independent exit before the pause retries")
		r.restart()
		r.eventually("both stop requests to settle under the previous build", func() bool {
			return r.count(`select count(*) from project_pause_stops where pause_id=$1 and issue=$2
				and role in ('architect', 'implementer') and ended_as='stopped'`, held.ID, issue) == 2
		})
		// The old catch-up may leave a stop for the already queued tester.
		// Seed a peer with no such stop for the successor's boot control.
		if _, err := r.st.AdmitClaim(r.ctx, r.stopped(issue, claim.RoleReviewer)); err != nil {
			t.Fatal(err)
		}
		t.Logf("legacy stop writer: pause=%d paused=%s independent=%s", held.ID, idle.Session, working.Session)
		return
	}
	writer := os.Getenv("LEGION_TEST_PREVIOUS_SUPERVISOR")
	if writer == "" {
		t.Skip("the cross-version proof needs the previous supervisor binary")
	}
	// Each binary takes the exclusive NATS fixture lease on its first boot.
	// Allocate the scratch database now and acquire NATS only after the old
	// binary exits and releases its lease.
	pool := isolatedOutboxPool(t)
	f := fixture{Project: "T" + randomSuffix(t)[:9], Database: pool.Config().ConnString()}
	cmd := exec.CommandContext(t.Context(), writer, "-test.v", "-test.run=^TestPauseAcrossSupervisorUpgrade$")
	cmd.Env = append(os.Environ(), "LEGION_TEST_PAUSE_WRITER=1")
	input, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdin = strings.NewReader(string(input))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	r := pauseRigOn(t, nil, f.Project, f.Database)
	issue := r.issue(1)
	if n := r.count(`select count(*) from claims c join project_pause_stops s on s.claim=c.token join project_pauses p on s.pause_id=p.id
		where c.issue=$1 and c.state='queued' and c.locator is null and not (c.session_run ? 'pauseEnd')
		and c.role in ('architect', 'implementer') and p.ended_at is null and s.ended_as='stopped'`, issue); n != 2 {
		t.Fatalf("legacy stop writer left %d ambiguous claims, want two", n)
	}
	r.board.show(issue, "in_progress")
	r.board.retainStatusChange(issue, pauseTaskWorkRevision, "in_progress", "", true)
	r.taskWork().give(issue, claim.RoleImplementer)
	r.rt.holdPod(issue)
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester} {
		writePrompt(t, r.cfg, r.token(issue, role))
	}
	r.boot()
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		c := r.claim(r.token(issue, role))
		if _, err := r.st.RegisterConversation(r.ctx, store.AgentConversation{Session: c.Session, Project: r.project, Issue: issue,
			Role: role, Token: c.Token, Harness: runtime.BackendOmp, Location: c.SessionFile, StartedAt: r.clock.Now(), RecordedAt: r.clock.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	afterResume := legacyPauseDelivery(t, r, issue)
	cleanQueued := r.stopped(issue, claim.RoleReviewer)
	for _, stage := range []string{"upgrade", "restart"} {
		if stage == "restart" {
			r.restart()
		}
		if n := r.count(`select count(*) from claims where token=$1 and session=$2 and state='queued' and locator is null`,
			string(cleanQueued.Token), cleanQueued.Session); n != 1 {
			t.Fatalf("legacy stop after %s: the queued reviewer is missing", stage)
		}
		paused, err := r.st.PauseStoppedSession(r.ctx, cleanQueued.Token, cleanQueued.Session)
		if stops := r.count(`select count(*) from project_pause_stops where claim=$1`, string(cleanQueued.Token)); paused || err != nil || stops != 0 {
			t.Fatalf("legacy stop after %s claimed the already queued reviewer: %t, %d stops, %v", stage, paused, stops, err)
		}
		t.Logf("legacy stop after %s: already queued reviewer excluded", stage)
		prior := r.claim(r.token(issue, claim.RoleTester))
		paused, err = r.st.PauseStoppedSession(r.ctx, prior.Token, prior.Session)
		if prior.Session == "" || prior.State != supervise.StateQueued || paused || !errors.Is(err, store.ErrPauseCauseUnknown) {
			t.Fatalf("older tester stop after %s did not stay ambiguous: %t %v", stage, paused, err)
		}
		t.Logf("legacy stop after %s: older tester stop stayed ambiguous", stage)
		for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
			c := r.claim(r.token(issue, role))
			if c.Session == "" || c.State != supervise.StateQueued || r.state().Paused == nil {
				t.Fatalf("legacy stop after %s: missing the paused %s", stage, role)
			}
			paused, err := r.st.PauseStoppedSession(r.ctx, c.Token, c.Session)
			if paused || err == nil || !strings.Contains(err.Error(), "pause cause") {
				t.Errorf("legacy stop after %s: %s lacks a cause but returned paused=%t err=%v", stage, role, paused, err)
			} else {
				t.Logf("legacy stop after %s: %s: %v", stage, role, err)
			}
		}
	}
	r.resumeProject()
	afterResume()
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		c := r.claim(r.token(issue, role))
		if paused, err := r.st.PauseStoppedSession(r.ctx, c.Token, c.Session); paused || err != nil {
			t.Errorf("legacy stop after resume still blocks %s: paused=%t err=%v", role, paused, err)
		}
	}
}

// The old supervisor could not tell a pause stop from an unrelated exit.
// Deliver through the durable reader, including its real give-up transaction.
func legacyPauseDelivery(t *testing.T, r *pauseDaemonRig, issue string) func() {
	t.Helper()
	c := r.claim(r.token(issue, claim.RoleImplementer))
	box := &outbox{pool: r.pool, records: r.records, project: r.project, dispatchProject: r.cfg.Project}
	gate := newAnswerGate(r.st, func(token claim.Token) (supervise.ClaimView, bool) { return r.machine(token).View(), true })
	loop, err := answerloop.New(answerloop.Config{Project: r.project, Store: r.st, Gate: gate, Now: r.dueNow, Log: quietLogger(),
		Wakes: releasedWakes{outbox: box, now: r.dueNow, log: quietLogger()},
		Paused: func() bool { return r.state().Paused != nil }, PauseStopped: r.st.PauseStoppedSession})
	if err != nil {
		t.Fatal(err)
	}
	js := workflowJetStream(t, r.cfg.NatsURLs[0])
	var elapsed atomic.Int64
	start := time.Now()
	clock := daemonIntakeClock{now: func() time.Time { return start.Add(time.Duration(elapsed.Load())) }}
	reader, err := intake.OpenHandoffs(r.ctx, js, r.pool, intake.ConsumerSpec{
		Project: r.cfg.Project, Clock: clock, Logger: quietLogger(), AckWait: 10 * time.Second,
		NakDelay: time.Millisecond, NakDelayCap: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan error, 1)
	var tries atomic.Int64
	go func() {
		done <- reader.Run(ctx, func(ctx context.Context, h intake.Handoff, raw []byte) (bool, error) {
			if tries.Add(1) > 1 {
				elapsed.Store(int64(2 * time.Hour))
			}
			return loop.Receive(ctx, h, raw)
		})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	topic := "notifications.role." + string(c.Token)
	const text = "Legacy check completed during the pause."
	input := intake.Handoff{Project: r.project, OriginalTopic: topic, TargetSession: c.Session, RoleToken: string(c.Token),
		Envelope: intake.HandoffEnvelope{Source: "github", EventID: "legacy-check", DedupeKey: "legacy-check", Topic: topic, Payload: text}}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := js.Publish(ctx, listenerwire.LegionHandoffSubject(r.project, c.Session), raw)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := js.Consumer(ctx, stored.Stream, "legion-go-"+r.project+"-answers")
	if err != nil {
		t.Fatal(err)
	}
	r.eventually("the durable consumer to settle the legacy handoff", func() bool {
		info, err := consumer.Info(ctx)
		return err == nil && info.AckFloor.Stream >= stored.Sequence && info.NumAckPending == 0
	})
	elapsed.Store(int64(2 * time.Hour))
	const pending = `select count(*) from outbox where issue=$1 and kind='agent_message' and payload->>'session'=$2`
	lost := r.count(`select count(*) from intake_failures where stream_seq=$1 and given_up_at is not null`, int64(stored.Sequence))
	if n := r.count(pending, issue, c.Session); n != 1 || tries.Load() < 1 || lost != 0 || len(r.rt.launchesOf(c.Token)) != 0 {
		t.Fatalf("legacy handoff lost after %d deliveries and %s: given up=%d durable wakes=%d", tries.Load(), clock.Now().Sub(start), lost, n)
	}
	t.Logf("legacy consumer accepted stream %d, deliveries=%d, held %s, durable wakes=1", stored.Sequence, tries.Load(), clock.Now().Sub(start))
	architect := r.claim(r.token(issue, claim.RoleArchitect))
	questionTopic := "notifications.role." + string(architect.Token)
	question := intake.Handoff{Project: r.project, OriginalTopic: questionTopic, TargetSession: architect.Session, RoleToken: string(architect.Token),
		Envelope: intake.HandoffEnvelope{Source: "agent", SourceSession: "ses_asker", EventID: "legacy-question", DedupeKey: "legacy-question", Topic: questionTopic, PayloadSummary: "What did the architect choose?"}}
	body, err := json.Marshal(question)
	if err != nil {
		t.Fatal(err)
	}
	ask, err := js.Publish(ctx, listenerwire.LegionHandoffSubject(r.project, architect.Session), body)
	if err != nil {
		t.Fatal(err)
	}
	r.eventually("a durable question before acknowledgment", func() bool {
		info, err := consumer.Info(ctx)
		return err == nil && info.AckFloor.Stream >= ask.Sequence && info.NumAckPending == 0
	})
	read := func() {
		open, err := r.st.OpenQuestions(r.ctx, r.project)
		if err != nil || len(open) != 1 || open[0].Session != architect.Session || open[0].State != store.QuestionReceived {
			t.Fatalf("legacy question missing: %+v %v", open, err)
		}
		handoff, err := intake.DecodeHandoff(open[0].Handoff)
		if err != nil || handoff.Envelope.EventID != question.Envelope.EventID || handoff.Envelope.PayloadSummary != question.Envelope.PayloadSummary || handoff.TargetSession != architect.Session {
			t.Fatalf("legacy question lost its original delivery: %+v %v", handoff, err)
		}
		t.Logf("durable legacy question %s retained for %s", open[0].ID, architect.Session)
	}
	read()
	return func() {
		read()
		r.awaitLaunch(c.Token, 1)
		r.ready(c.Token)
		r.envoy.registered(c.Token, c.Session)
		r.makeDue(record.OutboxKindAgentMessage, issue)
		r.eventually("the original worker to receive the legacy wake", func() bool { return r.count(pending, issue, c.Session) == 0 })
		sent := r.envoy.sentDirect()
		if len(sent) != 1 || sent[0].Target != c.Session || !strings.Contains(sent[0].Text, text) {
			t.Fatalf("legacy wake lost or rerouted: %+v", sent)
		}
		t.Logf("legacy wake after restart and resume: one delivery to %s, key %s", sent[0].Target, sent[0].Key)
	}
}

func TestAnEarlierAbandonmentSurvivesTwoReplacements(t *testing.T) {
	testReplacementAfterWake(t, "queued")
}

func TestAnAcceptedWakeIsNotRelayedAfterRestart(t *testing.T) {
	testReplacementAfterWake(t, "recorded")
}

func TestDelayedDecisionAfterTwoReplacements(t *testing.T) {
	testReplacementAfterWake(t, "delayed")
}

func TestStoredWakeBeforeNoticeCommit(t *testing.T) {
	testReplacementAfterWake(t, "stored")
}

func TestUnstoredWakeAfterLostResponse(t *testing.T) {
	testReplacementAfterWake(t, "unstored")
}

func TestMissingWakeStreamIdentityDoesNotProveAbsence(t *testing.T) {
	testReplacementAfterWake(t, "legacy")
}

func TestReplacedWakeStreamDoesNotProveAbsence(t *testing.T) {
	testReplacementAfterWake(t, "replaced")
}

func TestTruncatedWakeStreamDoesNotProveAbsence(t *testing.T) {
	testReplacementAfterWake(t, "truncated")
}

func testReplacementAfterWake(t *testing.T, boundary string) {
	unknown := boundary == "legacy" || boundary == "replaced" || boundary == "truncated"
	accepted := boundary == "recorded" || boundary == "stored"
	interrupted := boundary == "stored" || boundary == "unstored" || unknown
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	original := worker.Session
	r.seed(r.root(issue, phase.Implementing), worker)
	decision := &record.AgentMessageDecision{ID: "dispatch:pending", Asker: "user:person@example.com", Text: "Keep B.", Ref: "dispatch://" + issue + "/ask/pending"}
	message := record.AgentMessage{Claim: worker.Token, Role: worker.Role, Session: original, Text: "Act on B.", Decision: decision}
	var delivered jetstream.Consumer
	if interrupted {
		js := workflowJetStream(t, r.cfg.NatsURLs[0])
		topic := "notifications.agent." + original
		r.envoy.registered(worker.Token, original)
		r.envoy.sendStatus = http.StatusServiceUnavailable
		r.envoy.storeDirect = func(body pauseDirectSend) error {
			// The response is lost in both runs. Read the original recipient's
			// consumer before stopping the daemon, including a different key.
			envelope := intake.HandoffEnvelope{Source: "agent", SourceSession: body.Source, EventID: "unrelated", Topic: topic,
				DedupeKey: "agent." + original + ".unrelated", PayloadSummary: body.Text}
			for _, event := range []string{"unrelated", "original"} {
				if event == "original" {
					if boundary == "unstored" || unknown {
						break
					}
					envelope.EventID, envelope.DedupeKey = event, "agent."+body.Target+"."+body.Key
				}
				raw, err := json.Marshal(envelope)
				if err != nil {
					return err
				}
				if _, err := js.Publish(r.ctx, topic, raw); err != nil {
					return err
				}
			}
			return nil
		}
		r.boot()
		var err error
		delivered, err = js.CreateConsumer(r.ctx, "ENVOY_NOTIFICATIONS", jetstream.ConsumerConfig{
			FilterSubject: topic, DeliverPolicy: jetstream.DeliverNewPolicy, AckPolicy: jetstream.AckExplicitPolicy,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if boundary == "recorded" {
		// Fail only the completion transaction, after the listener's response
		// and the separate worker notice transaction have both committed.
		if _, err := r.pool.Exec(r.ctx, `create function interrupt_completion() returns trigger language plpgsql as $$
		begin
			if old.kind='agent_message' and exists (select from claims where token=old.payload->>'claim' and abandoned_session is null) then
				raise exception 'interrupted after listener acceptance';
			end if;
			return old;
		end $$`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(r.ctx, `create trigger interrupt_completion before delete on outbox for each row execute function interrupt_completion()`); err != nil {
			t.Fatal(err)
		}
		r.envoy.registered(worker.Token, original)
		r.boot()
	}
	var id int64
	if boundary != "delayed" {
		id = r.enqueue(issue, message)
	}
	if interrupted {
		r.eventually("lost response before notice commit", func() bool {
			return r.count(`select count(*) from outbox where id=$1 and attempts>0 and first_publish is not null and not first_publish ? 'notice_recorded'`, id) == 1
		})
		r.d.stop()
		sent := r.envoy.sentDirect()
		if len(sent) != 1 || sent[0].Target != original || sent[0].Key == "" {
			t.Fatalf("wrong first send: %+v", sent)
		}
		want := []string{"unrelated"}
		if accepted {
			want = append(want, "original")
		}
		for _, event := range want {
			item, err := delivered.Next(jetstream.FetchMaxWait(3 * time.Second))
			if err != nil {
				t.Fatal(err)
			}
			var got intake.HandoffEnvelope
			if err := json.Unmarshal(item.Data(), &got); err != nil || got.EventID != event || got.Topic != "notifications.agent."+original || got.SourceSession != dispatch.DaemonSession(r.cfg.Project) ||
				(got.DedupeKey == "agent."+original+"."+sent[0].Key) != (event == "original") || got.PayloadSummary != message.Text {
				t.Fatalf("wrong consumer receipt: %+v %v", got, err)
			}
			if err := item.DoubleAck(r.ctx); err != nil {
				t.Fatal(err)
			}
			t.Logf("pre-marker consumer %s acknowledged %s key %s", got.Topic, event, got.DedupeKey)
		}
		if unknown {
			// Keep the actual messages. Mutate only the saved receipt cursor
			// to represent the information still present after each failure.
			if _, err := r.pool.Exec(r.ctx, `update outbox set first_publish = case $2::text
				when 'legacy' then first_publish - 'stream_created' - 'stream_seq'
				when 'replaced' then first_publish || jsonb_build_object('stream_created','previous-stream')
				else first_publish || jsonb_build_object('stream_seq',9000000000) end where id=$1`, id, boundary); err != nil {
				t.Fatal(err)
			}
		}
		rebindHeldPorts(t, &r.cfg)
	} else if boundary == "recorded" {
		r.eventually("durable listener receipt before row completion", func() bool {
			return r.count(`select count(*) from outbox where id=$1 and first_publish->>'notice_recorded'='true'`, id) == 1
		})
		r.d.stop()
		sent := r.envoy.sentDirect()
		if len(sent) != 1 || sent[0].Target != original || r.count(`select count(*) from outbox where id=$1 and first_publish->>'dedupe_key'=$2 and payload->>'session'=$3`, id, sent[0].Key, original) != 1 {
			t.Fatalf("need acceptance of this row by its original session: %+v", sent)
		}
		var recipient string
		if err := r.pool.QueryRow(r.ctx, `select first_publish->>'notice_recipient' from outbox where id=$1`, id).Scan(&recipient); err != nil || recipient != original || recipient != sent[0].Target {
			t.Fatalf("persisted notice recipient %q, expected %q: %v", recipient, original, err)
		}
		t.Logf("durable notice_recorded=true on row %d recipient %s key %s", id, recipient, sent[0].Key)
		rebindHeldPorts(t, &r.cfg)
	} else if n := r.count(`select count(*) from outbox where id=$1 and attempts=0 and lease_token='' and first_publish is null`, id); boundary != "delayed" && n != 1 {
		t.Fatal("A's row was already claimed")
	}
	replace := func(next string) {
		t.Helper()
		worker.Abandoned = supervise.AbandonedSession{Session: worker.Session, SessionFile: worker.SessionFile, At: r.clock.Now(), Why: "fresh session requested"}
		worker.Session, worker.SessionFile = next, "/sessions/"+next+".jsonl"
		if _, err := r.st.PutClaim(r.ctx, worker); err != nil {
			t.Fatal(err)
		}
	}
	replace("ses_second")
	if !accepted {
		replace("ses_third")
	}
	if boundary == "delayed" {
		box := &outbox{pool: r.pool, records: r.records, project: r.project, dispatchProject: r.cfg.Project}
		wakes := releasedWakes{outbox: box, now: r.dueNow, log: quietLogger()}
		for range 2 {
			if err := wakes.Wake(r.ctx, answerloop.Wake{Key: "mixed-after-post", Issue: issue, Role: worker.Role, Token: worker.Token, Session: original, Text: message.Text, Decision: decision}); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.pool.QueryRow(r.ctx, `select id from outbox where kind='agent_message' and issue=$1 and payload->>'session'=$2`, issue, original).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Logf("delayed wake for %s queued after A to B to C, row %d", original, id)
	}
	if _, err := r.pool.Exec(r.ctx, `update outbox set lease_token='', lease_until=null, attempts=0, next_at=now()-interval '1 minute' where id=$1`, id); err != nil {
		t.Fatal(err)
	}
	r.envoy.registered(worker.Token, worker.Session)
	r.boot()
	r.controllerUp()
	r.envoy.registered(r.controller(), r.claim(r.controller()).Session)
	got := r.claim(worker.Token)
	if got.Session != worker.Session || got.Abandoned.Session != worker.Abandoned.Session {
		t.Fatalf("replacement was not persisted: %+v", got)
	}
	attempts := heldRowAttempts(t, r, id)
	r.eventually("claim the original session's pending wake", func() bool { return attempts() != 0 })
	count := r.count(`select count(*) from processed_events where source='agent-decision' and event_id=$1`, decision.ID)
	publications := func() int {
		n := 0
		for _, post := range r.envoy.publishedTo(r.controller()) {
			var notice record.Notice
			if json.Unmarshal([]byte(post.Payload), &notice) == nil && notice.AgentDecision != nil && notice.AgentDecision.Session == original && notice.AgentDecision.ID == decision.ID {
				n++
			}
		}
		return n
	}
	if unknown {
		want := "incomplete notification history"
		if boundary == "replaced" {
			want = "notification stream was replaced"
		}
		var why string
		if err := r.pool.QueryRow(r.ctx, `select last_error from outbox where id=$1 and attempts>0 and first_publish is not null`, id).Scan(&why); err != nil {
			t.Fatalf("lost uncertain wake: %v", err)
		}
		if !strings.Contains(why, want) || count != 0 || publications() != 0 || len(r.envoy.sentDirect()) != 1 {
			t.Fatalf("%s history: %q decisions=%d publications=%d sends=%d", boundary, why, count, publications(), len(r.envoy.sentDirect()))
		}
		t.Logf("%s history: original wake pending, no relay or resend: %s", boundary, why)
		return
	}
	if attempts() != -1 {
		t.Fatalf("after A to B to C the original decision is still retrying: attempts=%d", attempts())
	}
	if accepted {
		if count != 0 || publications() != 0 || len(r.envoy.sentDirect()) != 1 {
			t.Fatalf("accepted wake relayed after restart: decisions=%d sends=%d", count, len(r.envoy.sentDirect()))
		}
		t.Log("accepted wake completed after restart with one direct send and zero decision relays")
		return
	}
	wantDirect := 0
	if interrupted {
		wantDirect = 1
	}
	if count != 1 || len(r.envoy.sentDirect()) != wantDirect {
		t.Fatalf("after A to B to C got %d decision passes, direct sends=%d", count, len(r.envoy.sentDirect()))
	}
	r.eventually("the original decision to reach the controller", func() bool { return publications() != 0 })
	if got := publications(); got != 1 {
		t.Fatalf("original decision published %d times", got)
	}
	if interrupted {
		t.Log("lost response without a matching receipt: one controller decision, no additional send")
	} else {
		t.Log("after A to B to C, one decision pass for A, zero direct sends")
	}
}

// The answer callback supplies the missing-exit fault. The real answer loop,
// gate, question store and controller outbox handle both incoming questions.
type exitFixture struct{ answerloop.Tool }

func (exitFixture) Facts(context.Context, string) (answerloop.IssueFacts, error) {
	return answerloop.IssueFacts{Recorded: true, DispatchStatus: "done", Phase: "done", Repository: ghrepo.MustParse("acme/widgets")}, nil
}

func (f exitFixture) Open(context.Context, ghtool.Agent, string) (answerloop.Tool, error) {
	return f, nil
}

func (exitFixture) Close() error { return nil }

func TestOneControllerNoticePerUnresolvedRunnerExit(t *testing.T) {
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.stopped(issue, claim.RoleArchitect)
	r.seed(r.root(issue, phase.Implementing), worker, r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	file := t.TempDir() + "/session.jsonl"
	if err := os.WriteFile(file, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stamp := r.clock.Now().UTC()
	if _, err := r.st.RegisterConversation(r.ctx, store.AgentConversation{Session: worker.Session, Project: r.project, Issue: issue,
		Role: worker.Role, Token: worker.Token, Harness: runtime.BackendOmp, Location: file, StartedAt: stamp, RecordedAt: stamp}); err != nil {
		t.Fatal(err)
	}
	r.boot()
	r.controllerUp()
	r.envoy.registered(r.controller(), r.claim(r.controller()).Session)
	var starts int
	question := func(event string) *answerGate {
		t.Helper()
		gate := newAnswerGate(r.st, func(token claim.Token) (supervise.ClaimView, bool) { return r.machine(token).View(), true })
		gate.remoteAnswers, gate.exits = true, r.st
		loop, err := answerloop.New(answerloop.Config{
			Project: r.project, Store: r.st, Gate: gate, Issues: exitFixture{}, Tools: exitFixture{}, Now: r.dueNow, Log: quietLogger(),
			Answers: config.Answers{Bounds: config.AnswerBounds{DailyUSD: 50}},
			PassOn: controllerPassOn{pool: r.pool, records: r.records, now: r.dueNow, log: quietLogger()},
			Answer: func(context.Context, answer.Request) (answer.Reply, error) {
				starts++
				return answer.Reply{}, answer.ErrRunnerExitUnknown
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		topic := "notifications.agent." + worker.Session
		h := intake.Handoff{Project: r.project, OriginalTopic: topic, TargetSession: worker.Session, RoleToken: string(worker.Token),
			Envelope: intake.HandoffEnvelope{Source: "agent", SourceSession: "ses_asker", EventID: event, DedupeKey: event, Topic: topic, PayloadSummary: "Which answer for " + event + "?"}}
		raw, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		if dropped, err := loop.Receive(r.ctx, h, raw); dropped || err != nil {
			t.Fatalf("incoming %s: dropped=%t err=%v", event, dropped, err)
		}
		ctx, stop := context.WithCancel(r.ctx)
		done := make(chan struct{})
		go func() { defer close(done); loop.Run(ctx) }()
		defer func() { stop(); <-done }()
		id := answerloop.QuestionID(r.project, event, string(worker.Token))
		r.eventually("the blocked question to be retained for the controller", func() bool {
			q, found, err := r.st.Question(r.ctx, id)
			return err == nil && found && q.State == store.QuestionPassedOn && q.PassReason == string(answer.RunnerExitUnknown)
		})
		if err := gate.CheckLaunch(r.ctx, worker); !errors.Is(err, answer.ErrRunnerExitUnknown) {
			t.Fatalf("automatic launch escaped the unresolved runner exit: %v", err)
		}
		return gate
	}
	notices := func() int {
		n := 0
		for _, post := range r.envoy.publishedTo(r.controller()) {
			var notice record.Notice
			if json.Unmarshal([]byte(post.Payload), &notice) == nil && notice.Question != nil && notice.Question.Claim == string(worker.Token) && notice.Reason == string(answer.RunnerExitUnknown) {
				n++
			}
		}
		return n
	}
	question("runner-first")
	r.eventually("the first missing-exit notice to reach the controller", func() bool { return notices() == 1 })
	r.restart()
	if r.claim(r.controller()).Session != "ses_controller" {
		t.Fatal("the restarted controller lost its registered session")
	}
	gate := question("runner-second")
	r.eventually("both questions' notice transactions to finish", func() bool {
		return r.count(`select count(*) from outbox where issue=$1 and payload->>'reason'=$2`, issue, string(answer.RunnerExitUnknown)) == 0
	})
	if marks := r.count(`select count(*) from processed_events where source=$1`, store.QuestionPassedSource); marks != 2 || starts != 1 || notices() != 1 {
		t.Fatalf("one unresolved invocation across restart: retained=%d starts=%d controller notices=%d", marks, starts, notices())
	}
	if err := gate.clearRunnerExitFence(r.ctx, worker.Token); err != nil {
		t.Fatal(err)
	}
	question("runner-next-invocation")
	r.eventually("a distinct missing exit to get its own notice", func() bool { return notices() == 2 })
	if starts != 2 {
		t.Fatalf("after explicit clearance: %d starts, want two", starts)
	}
	t.Log("two questions across restart: one blocked invocation, one controller notice; a second invocation received its own notice after clearance")
}

func TestSessionWakeRecordsItsOwedNoticeBeforeDeletion(t *testing.T) {
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	r.seed(r.root(issue, phase.Implementing), worker)
	r.envoy.registered(worker.Token, worker.Session)
	r.boot()
	// Sequence advances survive rollback. Only the first marker write fails.
	// The audit records the actual worker event and permits every deletion.
	for _, ddl := range []string{
		`create sequence notice_write_attempt`,
		`create table notice_witness (kind text, recipient text, publish_key text)`,
		`create function fail_first_marker() returns trigger language plpgsql as $$
		begin
			if tg_op='DELETE' then
				if old.kind='agent_message' then
					insert into notice_witness values ('deleted',old.first_publish->>'notice_recipient',old.first_publish->>'dedupe_key');
				end if;
				return old;
			elsif tg_op='INSERT' and new.kind='worker_event' then
				insert into notice_witness select 'event', e->>'session', null from jsonb_array_elements(new.payload->'events') e
					where e->>'notice'='agent_message';
			elsif tg_op='UPDATE' and new.kind='agent_message' and new.first_publish ? 'notice_recorded' and not old.first_publish ? 'notice_recorded' then
				if nextval('notice_write_attempt')=1 then raise exception 'first marker write interrupted'; end if;
			end if;
			return new;
		end $$`,
		`create trigger first_marker before insert or delete or update of first_publish on outbox for each row execute function fail_first_marker()`,
	} {
		if _, err := r.pool.Exec(r.ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	id := r.enqueue(issue, record.AgentMessage{Claim: worker.Token, Role: worker.Role, Session: worker.Session, Text: "Apply the saved decision."})
	r.eventually("deletion of the sent row", func() bool { return r.count(`select count(*) from outbox where id=$1`, id) == 0 })
	sent := r.envoy.sentDirect()
	if len(sent) != 1 || sent[0].Target != worker.Session || sent[0].Key == "" {
		t.Fatalf("expected one original direct send, got %+v", sent)
	}
	writes := r.count(`select case when is_called then last_value else 0 end from notice_write_attempt`)
	deleted := r.count(`select count(*) from notice_witness where kind='deleted'`)
	matched := r.count(`select count(*) from notice_witness where kind='deleted' and recipient=$1 and publish_key=$2`, worker.Session, sent[0].Key)
	events := r.count(`select count(*) from notice_witness where kind='event' and recipient=$1`, worker.Session)
	t.Logf("marker writes=%d deletes=%d marked deletes=%d worker events=%d original sends=%d recipient=%s key=%s", writes, deleted, matched, events, len(sent), worker.Session, sent[0].Key)
	if writes != 2 || deleted != 1 || matched != 1 || events != 1 {
		t.Fatal("the row was deleted without its owed worker notice")
	}
}


// This test runs as the daemon half of a registered pause delivery. Its only
// input is the private pipe from the answer process using the same scratch DB.
func TestRegisteredPauseBridge(t *testing.T) {
    if os.Getenv("LEGION_TEST_PAUSE_BRIDGE") != "1" { t.Skip("requires the native answer child") }
    reply := os.NewFile(3, "bridge-response")
    defer reply.Close()
    out := json.NewEncoder(reply)
    input := json.NewDecoder(os.Stdin)
    var seed struct{ Project, Database, Issue, Session, SessionFile string }
    if err := input.Decode(&seed); err != nil || seed.Session == "" || seed.Database == "" { t.Fatal("missing private fixture") }
    issue := seed.Issue
    r := pauseRigOn(t,nil,seed.Project,seed.Database)
    r.board.show(issue,"in_progress")
    r.rt.holdPod(issue)
    roles := []claim.Role{claim.RoleArchitect,claim.RoleImplementer,claim.RoleTester}
    for _,role := range roles { writePrompt(t,r.cfg,r.token(issue,role)) }
    worker := r.token(issue,claim.RoleArchitect)
    trace := r.traced()
    r.boot()
    if r.state().Paused==nil || r.claim(worker).Session!=seed.Session { t.Fatal("missing legacy pause") }
    if err:=out.Encode("paused");err!=nil {t.Fatal(err)}
    var msg struct { Question, Comment, Body, Person string; Wake answerloop.Wake }
    if err:=input.Decode(&msg);err!=nil{t.Fatal(err)}
    w:=msg.Wake
    ref:="dispatch://"+issue+"/comment/"+msg.Comment
    id:="dispatch:"+msg.Comment
    if msg.Comment=="" || msg.Body=="" || msg.Person=="" || msg.Question=="" || w.Key!=msg.Question || w.Token!=worker || w.Session!=seed.Session || w.Role!=claim.RoleArchitect || w.Issue!=issue { t.Fatal("the registered question targeted another conversation") }
    // Use the daemon's real outbox twice. A repeated wake at this boundary
    // must not give the runtime a second decision after restart.
    box:=&outbox{pool:r.pool,records:r.records,project:r.project,dispatchProject:r.cfg.Project}
    dispatchWake:=releasedWakes{outbox:box,now:r.dueNow,log:quietLogger()}
    for range 2 {if err:=dispatchWake.Wake(r.ctx,w);err!=nil{t.Fatal(err)}}
    r.awaitLanePass(trace,issue,record.OutboxKindAgentMessage)
    const rows=`select count(*) from outbox where issue=$1 and kind='agent_message'`
    get:=func()(record.AgentMessage,string){
        var raw string
        var row int64
        var created time.Time
        if r.count(rows,issue)!=1 { t.Fatal("one durable decision was required") }
        if err:=r.pool.QueryRow(r.ctx,`select id,created_at,payload::text from outbox where issue=$1 and kind='agent_message'`,issue).Scan(&row,&created,&raw);err!=nil{t.Fatal(err)}
        var m record.AgentMessage
        if err:=json.Unmarshal([]byte(raw),&m);err!=nil{t.Fatal(err)}
        return m,record.OutboxPublishKey(row,created)
    }
    held,key:=get()
    verifyRow:=func(m record.AgentMessage)string{
        if m.Claim!=worker || m.Role!=claim.RoleArchitect || m.Session!=seed.Session {return "wrong claim or session"}
        d:=m.Decision
        if d==nil || d.ID!=id || d.Ref!=ref || d.AskIssue!=issue || d.Asker!="user:"+msg.Person || d.Relayed {return "wrong decision"}
        if strings.Contains(m.Text,msg.Body)||strings.Contains(d.Text,msg.Body){return "question replay"}
        if !strings.Contains(m.Text,ref)||!strings.Contains(d.Text,ref)||!strings.Contains(m.Text,d.Text){return "missing decision reference"}
        return ""
    }
    reject:=func(want,got string){t.Helper();if got!=want {t.Fatalf("control %q got %q",want,got)};t.Logf("A25 %s rejected %s",issue,want)}
    if held.Decision==nil {t.Fatal("missing durable decision")}
    changed:=held;changed.Session="replacement";reject("wrong claim or session",verifyRow(changed))
    changed=held;copyDecision:=*held.Decision;copyDecision.ID="another";changed.Decision=&copyDecision;reject("wrong decision",verifyRow(changed))
    changed=held;changed.Text+=msg.Body;reject("question replay",verifyRow(changed))
    if why:=verifyRow(held);why!=""{t.Fatalf("durable row: %s %+v %+v",why,held,held.Decision)}
    relays:=func()int{
        n:=r.count(`select count(*) from processed_events where source='agent-decision' and event_id=$1`,id)
        for _,token:=range []claim.Token{worker,r.controller()} {
            for _,post:=range r.envoy.publishedTo(token){
                if post.DedupeKey==key||strings.Contains(post.Payload,msg.Comment)||strings.Contains(post.Message,msg.Comment)||strings.Contains(post.Message,msg.Body){n++}
            }
        }
        return n
    }
    noEarly:=func(launches []waveLaunch,sent []pauseDirectSend,forwarded int)string{
        for _,run:=range launches {if run.claim!=r.controller(){return "early worker"}}
        if len(sent)!=0{return "early delivery"}
        if forwarded!=0{return "early relay"}
        return ""
    }
    reject("early worker",noEarly([]waveLaunch{{claim:worker}},nil,0))
    reject("early delivery",noEarly(nil,[]pauseDirectSend{{Target:seed.Session}},0))
    reject("early relay",noEarly(nil,nil,1))
    checkHeld:=func(when string){
        if r.state().Paused==nil{t.Fatal("lost pause")}
        m,actual:=get()
        if actual!=key||verifyRow(m)!=""||m.Text!=held.Text||*m.Decision!=*held.Decision {t.Fatal("changed held decision")}
        if why:=noEarly(r.rt.launches(),r.envoy.sentDirect(),relays());why!=""{t.Fatal(why)}
        t.Logf("A25 %s %s claim=%s session=%s question=%s decision=%s ref=%s key=%s durable=1 tree starts=0 direct=0 relays=0",issue,when,worker,seed.Session,w.Key,id,ref,key)
    }
    checkHeld("before-restart")
    if err:=out.Encode("recorded");err!=nil {t.Fatal(err)}
    var done string
    if err:=input.Decode(&done);err!=nil||done!="posted"{t.Fatalf("no posted reply: %v",err)}
    q,ok,err:=r.st.Question(r.ctx,w.Key)
    if err!=nil||!ok||q.State!=store.QuestionPosted||!q.HoldsDecision||q.Session!=seed.Session||q.Token!=worker{t.Fatalf("question did not post before resume: %s %v",q.State,err)}
    r.restart()
    checkHeld("after-restart")
    t.Logf("A25 trace %s begin resume API", issue)
    resumed := r.resumeProject()
    t.Logf("A25 trace %s resume response=%+v", issue, resumed)
    t.Logf("A25 trace %s end resume API", issue)
    t.Logf("A25 trace %s before launch phase=%s state=%s architect launches=%d implementer launches=%d architect starts=%v implementer starts=%v", issue, r.recordOf(issue).Phase, r.claim(worker).State, len(r.rt.launchesOf(worker)), len(r.rt.launchesOf(r.token(issue,claim.RoleImplementer))), r.startRows(issue,claim.RoleArchitect), r.startRows(issue,claim.RoleImplementer))
    t.Logf("A25 trace %s begin await architect launch", issue)
    r.awaitLaunch(worker,1)
    t.Logf("A25 trace %s end await architect launch", issue)
    t.Logf("A25 trace %s begin mark architect ready", issue)
    r.ready(worker)
    t.Logf("A25 trace %s end mark architect ready", issue)
    t.Logf("A25 trace %s begin read resumed session", issue)
    if r.claim(worker).Session!=seed.Session {t.Fatal("resume replaced native session")}
    t.Logf("A25 trace %s end read resumed session", issue)
    t.Logf("A25 trace %s begin register original recipient", issue)
    r.envoy.registered(worker,seed.Session)
    t.Logf("A25 trace %s end register original recipient", issue)
    t.Logf("A25 trace %s begin make held row due", issue)
    r.makeDue(record.OutboxKindAgentMessage,issue)
    t.Logf("A25 trace %s end make held row due", issue)
    t.Logf("A25 trace %s outbox rows=%d lane attempts=%+v", issue, r.count(rows,issue), trace.passes(record.LaneKey{Issue:issue,Lane:record.LaneOf(record.OutboxKindAgentMessage)}))
    t.Logf("A25 trace %s begin await held row removal", issue)
    r.eventually("original decision completed after resume",func()bool{return r.count(rows,issue)==0})
    t.Logf("A25 trace %s end await held row removal", issue)
    t.Logf("A25 trace %s begin await supervisor settlement", issue)
    r.settled(worker)
    t.Logf("A25 trace %s end await supervisor settlement", issue)
    sent:=r.envoy.sentDirect()
    checkSent:=func(items []pauseDirectSend)string{
        if len(items)!=1{return "delivery count"}
        got:=items[0]
        if got.Target!=seed.Session||got.Source!="legion-daemon:"+seed.Project||got.Key!=key||!got.Live||got.Handoff==nil||*got.Handoff{return "wrong recipient"}
        if strings.Contains(got.Text,msg.Body){return "repeated answerable question"}
        if got.Text!=held.Text||!strings.Contains(got.Text,ref){return "lost decision"}
        return ""
    }
    if len(sent)!=1{t.Fatalf("expected one direct send, got %d",len(sent))}
    reject("delivery count",checkSent(append(slices.Clone(sent),sent[0])))
    other:=slices.Clone(sent);other[0].Target="replacement";reject("wrong recipient",checkSent(other))
    repeated:=slices.Clone(sent);repeated[0].Text+=msg.Body;reject("repeated answerable question",checkSent(repeated))
    if why:=checkSent(sent);why!=""||relays()!=0||len(r.rt.launchesOf(worker))!=1 {t.Fatalf("resume check %q: %+v",why,sent)}
    t.Logf("A25 %s resumed session=%s decision=%s ref=%s key=%s direct=1 relays=0 architect launches=1 repeated question=0",issue,sent[0].Target,id,ref,sent[0].Key)
    if err:=out.Encode("delivered");err!=nil{t.Fatal(err)}
}
