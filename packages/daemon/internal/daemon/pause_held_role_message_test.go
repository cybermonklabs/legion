package daemon

import (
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

// R4 of dispatch://INFRA-3759: a resume launches each session the pause held something for,
// once, and what was held for it is delivered to it then. A role message of the daemon's own that
// the pause held for a role the pause stopped is such held work: the role was live when the pause
// stopped it, so without the pause it would have had the message.
//
// So after the resume the role is launched once, at the wake pacing, and the message reaches it
// once its session holds its topic. The listener answers the stopped role as production's does
// (pauseEnvoy's gone): a publish to it is refused 404
// `holder_lapsed` with `holder_state` `gone`, which notify reads as notify.ErrNoHolder. The row
// waits through that answer rather than ending undelivered, the listener reports the role's wake
// beside it, which the test applies, and the row reaches the role's session once the wake pacing
// has launched it. The role launches once after the resume. The row goes through the core, which
// retries a no-holder answer and holds a delivered message until Envoy's receipt that the session
// took it (the rig's receipt pump, pumpReceipts), so the row ends at that receipt.
//
// The negative control is roleMessage without its wait on notify.ErrNoHolder for such a row: the
// row ends undelivered at its first attempt, and the test fails where it reads the row after that
// attempt.
func TestARoleMessageThePauseHeldForARoleItStoppedIsDeliveredOnceAfterTheResume(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	r.envoy.gone(worker)
	r.boot()

	r.pauseProject()
	r.awaitState(worker, supervise.StateQueued, "the pause stops the idle implementer")
	const body = "The checks of your head settled."
	message := r.enqueue(issue, record.RoleMessage{Role: string(worker), Body: body})
	time.Sleep(time.Second)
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
	time.Sleep(time.Second)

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
}

// The gap between a woken role's ready and its role claim (R4 of dispatch://INFRA-3759). An agent
// says it is ready before its plugin claims the role's Envoy topic, which it does at the session's
// first turn or at the first-turn bound (supervise.SaidReady), and until then the listener answers
// a publish to the role as it answers the stopped session: 404 holder_lapsed gone
// (notify.ErrNoHolder). A role message the pause held for the role it stopped, whose row runs in
// that gap, still reaches the role once its session holds the topic. The test lets the row run once
// in the gap: the role ready, its topic not yet held.
func TestARoleMessageThePauseHeldForARoleItStoppedSurvivesTheGapBetweenItsReadyAndItsRoleClaim(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	r.envoy.gone(worker)
	r.boot()

	r.pauseProject()
	r.awaitState(worker, supervise.StateQueued, "the pause stops the idle implementer")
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
	time.Sleep(time.Second)
	if sent := r.envoy.publishedTo(worker); len(sent) != 1 || sent[0].message != body {
		t.Fatalf("the held role message reached the role %d times once its row ran between the role's ready and its role claim, want once with its body", len(sent))
	}
}

// A second pause whose stop of the returning role its resume cancels (R4 of
// dispatch://INFRA-3759). The first pause ends the idle role's session, whose session reads gone,
// and a role message is held for it. After the first resume the row's publish is answered gone,
// the listener reports the role's wake, and the wake pacing makes the role's launch. The second
// pause begins before that launch is ready, and its end of the role stops the launch under way
// (supervise's endSession); the rig holds that end in its runtime call, the runtime's stop of the
// launched process (pauseRuntime.gateStop), until the second resume has run. That resume cancels
// the second pause's stop, the role's newest stop, and its start pass reads the claim still
// launching. The end lands after the resume, leaving the claim queued, and the stop's
// row applies the resume's pass again for it (pauseStop, resumeAfterALateEnd), which starts the
// role once more at the wake pacing. The row runs again before the role is ready, its publish
// answered gone once more, and is still owed to the role under the first pause's stop, so the
// message reaches the role once, once its second launch is ready and holds its topic.
//
// The negative controls: store.StoppedByAPause reading the claim's newest stop whatever its end,
// where the cancelled stop answers no pause, the row's attempt after the second resume ends it
// undelivered, and the test fails where it reads the row after that attempt; and pauseStop
// without its resume after a late end, where the claim stands queued with no start and the test
// fails where it waits for the role's second launch.
func TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseWhoseStopItsResumeCancels(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	r.envoy.gone(worker)
	r.boot()

	r.pauseProject()
	r.awaitState(worker, supervise.StateQueued, "the first pause stops the idle implementer")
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
	firstLaunches := len(r.rt.launches())
	// The second pause's end of the launch is held in its runtime call, the runtime's stop of the
	// launched process, until the second resume has run (gateStop): the end lands after the resume.
	stopEntered, releaseStop := r.rt.gateStop(t, worker)

	second := r.pauseProject()
	stopsEnded := func(end string) int {
		return r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and coalesce(ended_as, '') = $3`,
			second.ID, string(worker), end)
	}
	testwait.Eventually(t, "the second pause's stop of the launching implementer, open while its end's runtime call runs", func() bool { return stopsEnded("") == 1 })
	testwait.Receive(t, "the second pause's end of the launch to reach the runtime's stop", stopEntered)
	if n := r.makeDue(record.OutboxKindRoleMessage, issue); n != 1 {
		t.Fatalf("%d role message rows of %s made due while the second pause stands, want the held one", n, issue)
	}
	if c := r.claim(worker); c.State != supervise.StateLaunching {
		t.Fatalf("the implementer is %s while the second pause stands, want its launch still shown while the end's runtime call runs", c.State)
	}
	held := attempts()
	r.resumeProject()
	if cancelled := stopsEnded(string(store.PauseStopCancelled)); cancelled != 1 {
		t.Fatalf("the second resume cancelled %d stops of the implementer, want the second pause's one open stop", cancelled)
	}
	// The resume's start pass has run and read the claim launching; the end lands now.
	releaseStop()
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the held role message's attempt after the second resume, the implementer not ready yet", func() bool {
		n := attempts()
		return n == -1 || n > held
	})
	if attempts() == -1 {
		t.Fatalf("the held role message's row ended at its attempt after the second resume, with %d publishes taken for the role; want it still owed to the role under the first pause's stop: the second pause's cancelled stop stopped nothing",
			len(r.envoy.publishedTo(worker)))
	}
	// The second pause's end of the launch has landed, leaving the claim queued, and the late end's
	// resume pass starts it again: the wake pacing makes its second launch.
	r.runPacing(firstLaunches, 1, func(launch waveLaunch) {
		if launch.claim == worker {
			r.ready(worker)
			r.envoy.hold(worker)
		}
	}, func(api.State) {})
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "the held role message's row to end", func() bool { return attempts() == -1 })
	time.Sleep(time.Second)
	if sent := r.envoy.publishedTo(worker); len(sent) != 1 || sent[0].message != body {
		t.Fatalf("the held role message reached the role %d times across a second pause whose stop its resume cancelled, want once with its body", len(sent))
	}
}

// heldRowAttempts reads the attempts of outbox row id, and -1 once the row has ended.
func heldRowAttempts(t *testing.T, r *pauseDaemonRig, id int64) func() int {
	return func() int {
		var n int
		if err := r.pool.QueryRow(r.ctx, `select coalesce(max(attempts), -1) from outbox where id = $1`, id).Scan(&n); err != nil {
			t.Fatalf("read outbox row %d: %v", id, err)
		}
		return n
	}
}
