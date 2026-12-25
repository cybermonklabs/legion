package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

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
			r.ready(worker)
			r.envoy.hold(worker)
		}
	}, func(api.State) {})
	testwait.WithinPolling(t, 6*time.Minute, 200*time.Millisecond, "the held role message to reach the role after its launch", func() bool {
		return len(r.envoy.publishedTo(worker)) > 0 && attempts() == -1
	})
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
	attempts := heldRowAttempts(t, r, message)
	r.resumeProject()
	testwait.Eventually(t, "the held role message's first attempt after the resume", func() bool { return attempts() != 0 })
	if attempts() == -1 {
		t.Fatalf("the held role message's row ended at its first attempt after the resume, want it owed to the released role the core starts")
	}
	testwait.Eventually(t, "the core's start of the released implementer", func() bool {
		return r.count(`select count(*) from pod_resumes where issue = $1 and role = 'implementer'`, issue) == 1
	})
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
	if _, out := r.supervisor().deps.WakePace.Pacer.Join(wakepace.Second).Let(); !out {
		t.Fatal("the fresh bucket did not let its burst out")
	}
	r.resumeProject()
	testwait.Eventually(t, "the held role message's first attempt after the first resume", func() bool { return attempts() != 0 })
	if attempts() == -1 {
		t.Fatalf("the held role message's row ended at its first attempt after the first resume, want it waiting for the role")
	}
	second := r.pauseProject()
	if n := r.makeDue(record.OutboxKindRoleMessage, issue); n != 1 {
		t.Fatalf("%d role message rows of %s made due while the second pause stands, want the held one", n, issue)
	}
	if launches := r.rt.launchesOf(worker); len(launches) != 0 {
		t.Fatalf("the implementer already launched before the second resume: %+v", launches)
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
