package daemon

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// An operator's spawn — a claim of an issue the daemon keeps no record of — that the pause stops
// owing a launch is launched by the resume itself, once, through the wake pacing
// (projectPause.Resumed). No start row can carry its launch, since the outbox's start reads the
// issue's record, and no wake reaches an issue with no record, so without the resume's own launch
// the claim would stay suspended until an operator resumed it (R4 of dispatch://INFRA-3759: a
// resume launches each session that the pause held something for, once). The spawn's task, which
// its agent never took, is delivered at the launch's ready.
func TestTheResumeLaunchesAnOperatorsSpawnThePauseStoppedOwingALaunch(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	r.boot()
	issue := r.issue(7)
	const task = "Summarize the incident for the operator."
	// The launch reads the issue's repository from Dispatch, so Dispatch holds the issue.
	r.board.place(issue, "todo", "", false)
	token := r.d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, Prompt: "Reply ready and wait.", Task: task})
	if got := r.count(`select count(*) from issues where key = $1`, issue); got != 0 {
		t.Fatalf("records of %s = %d, want none: the operator's spawn is of an issue the daemon keeps no record of", issue, got)
	}

	// The pause meets the spawn launching and holds its stop until the agent is ready; the stop then
	// runs at the ready, before the task is sent, and owes the role the launch that delivers it.
	pause := r.pauseProject()
	testwait.Eventually(t, "the pause's stop of the spawn to be held until its agent is ready", func() bool {
		return r.claim(token).SuspensionHeld
	})
	launched := r.claim(token)
	session := "ses-operator-spawn"
	r.handle(token, supervise.StreamHello{Claim: token, Generation: launched.Generation})
	r.handle(token, supervise.RequestRegister{Claim: token, Generation: launched.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
	r.handle(token, supervise.RequestReady{Claim: token, Generation: launched.Generation, Session: session})
	stopped := r.awaitState(token, supervise.StateSuspended, "the held stop runs at the agent's ready")
	if stopped.SuspendedBy != supervise.SuspendedByDaemon || stopped.Pending == nil || stopped.Pending.Task != task || !stopped.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the stopped spawn is %s by %s holding %+v, want it suspended by the daemon and holding its task unconfirmed",
			stopped.State, stopped.SuspendedBy, stopped.Pending)
	}
	if got := r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped' and launch_owed`,
		pause.ID, string(token)); got != 1 {
		t.Fatalf("the spawn's stops recorded stopped owing a launch = %d, want 1", got)
	}

	before := len(r.rt.launchesOf(token))
	r.resumeProject()
	if !testwait.Holds(testwait.Bounded(t, 20*time.Second, time.Second), testwait.Poll, func() bool {
		if len(r.rt.launchesOf(token)) > before {
			return true
		}
		for _, wake := range r.state().WakesWaiting {
			if wake.Claim == token {
				r.clock.advanceTo(wake.DueAt)
			}
		}
		return false
	}) {
		c := r.claim(token)
		t.Fatalf("after the resume the operator's spawn is %s by %s, launched %d times since its stop; want it launched once through the pacing",
			c.State, c.SuspendedBy, len(r.rt.launchesOf(token))-before)
	}
	if lines := r.linesOf(supervise.WakeRanMessage, token); len(lines) == 0 || lines[len(lines)-1]["paced"] != true {
		t.Fatalf("the spawn's launch after the resume wrote %v, want a wake line that says paced", lines)
	}

	// Its task is delivered once its agent, on the session it kept, is ready again.
	relaunched := r.claim(token)
	sh := r.dialShim(lastLaunch(t, r.rt.Runtime, token).BootToken)
	testwait.Eventually(t, "the relaunched spawn's shim to say hello", func() bool {
		return r.claim(token).State == supervise.StateShimConnected
	})
	r.handle(token, supervise.RequestRegister{Claim: token, Generation: relaunched.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
	r.handle(token, supervise.RequestReady{Claim: token, Generation: relaunched.Generation, Session: session})
	r.startTurn(sh, task)
	r.awaitState(token, supervise.StateWorking, "the spawn takes its task in a turn")
	if got := len(r.rt.launchesOf(token)) - before; got != 1 {
		t.Fatalf("the spawn was launched %d times after the resume, want once", got)
	}
}

// A claim of another project's issue is an operator's spawn the daemon keeps no issue record of,
// so the resume launches it only for the work the pause held for it, as it launches every such
// spawn (resumeOwedSpawns), and only through the wake pacing: one the pause met launching with its
// task untaken is stopped owing a launch and launched once after the resume, and one the pause
// found ready with nothing held is stopped owing nothing and stays stopped (R4 of
// dispatch://INFRA-3759: each other stopped session stays stopped until its next wake).
//
// The same holds where the database the daemon shares with another project's daemon holds that
// daemon's record of the issue (the issues table holds every project's issues, under its
// project). That record is not this daemon's (projectRecords.Issue): a start row built from it
// would be keyed by an issue whose rows the other project's daemon runs, so the stop queues none,
// and the resume finds the spawn as one with no record of its own and launches it. A message to
// the spawn the resume left stopped wakes it no more than a message to any operator's spawn does:
// it queues no start keyed by the other project's issue.
func TestTheResumeLaunchesAClaimOfAnotherProjectsIssueOnlyForTheWorkThePauseHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// recorded seeds another project's record of each spawned issue.
		recorded bool
	}{
		{name: "no record of the issues"},
		{name: "another project's daemon records the issues", recorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPauseDaemonRig(t, nil)
			r.boot()
			const owedIssue, idleIssue = "OTHERPROJECT-7", "OTHERPROJECT-8"
			if tc.recorded {
				for _, key := range []string{owedIssue, idleIssue} {
					seedOtherProjectIssue(t, r, key)
				}
			}
			startsOf := func(issue string) int {
				t.Helper()
				return r.count(`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, issue)
			}
			const task = "Summarize the incident for the operator."
			// The launch reads the issue's repository from Dispatch, so Dispatch holds the issue.
			r.board.place(owedIssue, "todo", "", false)
			r.board.place(idleIssue, "todo", "", false)
			owed := r.d.spawn(api.SpawnRequest{Tree: owedIssue, Issue: owedIssue, Role: claim.RoleArchitect,
				Prompt: "Reply ready and wait.", Task: task})
			idle := r.d.spawn(api.SpawnRequest{Tree: idleIssue, Issue: idleIssue, Role: claim.RoleArchitect, Prompt: "Reply ready and wait."})
			testwait.Eventually(t, "the idle spawn to launch", func() bool { return len(r.rt.launchesOf(idle)) == 1 })
			up := func(token claim.Token, session string) {
				t.Helper()
				launched := r.claim(token)
				r.handle(token, supervise.StreamHello{Claim: token, Generation: launched.Generation})
				r.handle(token, supervise.RequestRegister{Claim: token, Generation: launched.Generation, Session: session,
					SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
				r.handle(token, supervise.RequestReady{Claim: token, Generation: launched.Generation, Session: session})
			}
			up(idle, "ses-other-idle")
			testwait.Eventually(t, "the idle spawn's agent to be ready", func() bool {
				state := r.claim(idle).State
				return state == supervise.StateReady || state == supervise.StateIdle
			})

			// The pause stops the ready spawn at once, and holds the stop of the launching one until its
			// agent is ready, before its task is sent.
			pause := r.pauseProject()
			r.awaitState(idle, supervise.StateSuspended, "the pause stops the ready spawn of another project's issue")
			testwait.Eventually(t, "the pause's stop of the launching spawn to be held until its agent is ready", func() bool {
				return r.claim(owed).SuspensionHeld
			})
			up(owed, "ses-other-owed")
			r.awaitState(owed, supervise.StateSuspended, "the held stop runs at the agent's ready")
			for token, launchOwed := range map[claim.Token]bool{owed: true, idle: false} {
				if got := r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped' and launch_owed = $3`,
					pause.ID, string(token), launchOwed); got != 1 {
					t.Fatalf("the stops of %s recorded stopped owing a launch %t = %d, want 1", token, launchOwed, got)
				}
			}
			if got := startsOf(owedIssue); got != 0 {
				t.Errorf("start rows keyed %s after the stop = %d, want none: this daemon's outbox runs no row of another project's issue", owedIssue, got)
			}

			owedBefore, idleBefore := len(r.rt.launchesOf(owed)), len(r.rt.launchesOf(idle))
			r.resumeProject()
			if !testwait.Holds(testwait.Bounded(t, 20*time.Second, time.Second), testwait.Poll, func() bool {
				if len(r.rt.launchesOf(owed)) > owedBefore {
					return true
				}
				for _, wake := range r.state().WakesWaiting {
					if wake.Claim == owed {
						r.clock.advanceTo(wake.DueAt)
					}
				}
				return false
			}) {
				c := r.claim(owed)
				t.Fatalf("after the resume the spawn owed a launch is %s by %s; want it launched once through the pacing", c.State, c.SuspendedBy)
			}
			if lines := r.linesOf(supervise.WakeRanMessage, owed); len(lines) == 0 || lines[len(lines)-1]["paced"] != true {
				t.Fatalf("the owed spawn's launch after the resume wrote %v, want a wake line that says paced", lines)
			}
			time.Sleep(time.Second)
			if got := len(r.rt.launchesOf(owed)) - owedBefore; got != 1 {
				t.Fatalf("the spawn owed a launch was launched %d times after the resume, want once", got)
			}
			if c := r.claim(idle); c.State != supervise.StateSuspended || len(r.rt.launchesOf(idle)) != idleBefore {
				t.Fatalf("after the resume the spawn owed nothing is %s, launched %d times since its stop; want it stopped and not launched",
					c.State, len(r.rt.launchesOf(idle))-idleBefore)
			}
			for _, wake := range r.state().WakesWaiting {
				if wake.Claim == idle {
					t.Fatalf("the spawn owed nothing waits in the pacing for %+v, want no launch of it", wake)
				}
			}
			if got := startsOf(owedIssue); got != 0 {
				t.Fatalf("start rows keyed %s after the resume = %d, want none", owedIssue, got)
			}

			// A message to the stopped spawn's session, and one to its role token, each reach the
			// listener's wake, which finds the claim suspended under this daemon's token.
			idleRows := r.count(`select count(*) from outbox where issue = $1`, idleIssue)
			for n, wake := range []intake.ListenerWake{
				{Kind: intake.ListenerWakeAgent, Session: "ses-other-idle"},
				{Kind: intake.ListenerWakeRole, Role: string(idle)},
			} {
				wake.At, wake.Report = r.clock.Now(), fmt.Sprintf("report-idle-%d", n)
				r.applyFact("listener", fmt.Sprintf("wake-idle-%d", n), wake)
			}
			if got := r.count(`select count(*) from outbox where issue = $1`, idleIssue) - idleRows; got != 0 {
				t.Errorf("the message wakes of the stopped spawn wrote %d outbox rows keyed %s, want none: this daemon's outbox runs no row of another project's issue",
					got, idleIssue)
			}
			if c := r.claim(idle); c.State != supervise.StateSuspended {
				t.Errorf("after its message wakes the spawn owed nothing is %s, want it still stopped", c.State)
			}
		})
	}
}

// The bound of a held role message's wait through the listener's gone answer for the role the
// pause stopped (TestARoleMessageThePauseHeldForARoleItStoppedIsDeliveredOnceAfterTheResume): it
// waits only while that role can come back for it (outbox.heldMessageOwed). An operator's
// suspension of the stopped role while the project is paused takes the suspension over from the
// pause's release (supervise.SuspendedByOperator), and nothing of the daemon's brings that role
// back, so once the resume lets the row run it takes main's path: it is published, the listener
// answers that the role's session is gone, and the row ends undelivered, with no launch and no
// wake.
//
// The negative control is the wait counted whatever the claim's state: the row waits for a role
// that is not coming back, and the test fails where it waits for the row to end.
func TestAHeldRoleMessageForARoleAnOperatorSuspendedDuringThePauseEndsUndelivered(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.token(issue, claim.RoleImplementer)
	r.seed(r.root(issue, phase.Implementing), r.running(issue, claim.RoleImplementer, supervise.StateIdle))
	r.envoy.gone(worker)
	r.boot()

	r.pauseProject()
	r.awaitState(worker, supervise.StateSuspended, "the pause stops the idle implementer")
	message := r.enqueue(issue, record.RoleMessage{Role: string(worker), Body: "The checks of your head settled."})
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(worker)+"/suspend", nil, true); status != http.StatusOK {
		t.Fatalf("the operator's suspension of the implementer = %d; body %s", status, body)
	}
	if c := r.claim(worker); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByOperator {
		t.Fatalf("the implementer after the operator's suspension is %s by %s, want suspended by the operator", c.State, c.SuspendedBy)
	}
	before := len(r.rt.launches())
	r.resumeProject()
	testwait.Eventually(t, "the held role message for the role the operator suspended to end after the resume", func() bool {
		return r.count(`select count(*) from outbox where id = $1`, message) == 0
	})
	time.Sleep(time.Second)

	if sent := r.envoy.publishedTo(worker); len(sent) != 0 {
		t.Fatalf("the role message was taken %d times for a role the operator suspended, want none", len(sent))
	}
	if launched := len(r.rt.launches()) - before; launched != 0 || len(r.state().WakesWaiting) != 0 {
		t.Fatalf("the held role message launched %d roles and left %d wakes waiting, want none", launched, len(r.state().WakesWaiting))
	}
	if c := r.claim(worker); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByOperator {
		t.Fatalf("the implementer after the resume is %s by %s, want still suspended by the operator", c.State, c.SuspendedBy)
	}
}

// The resume launches an operator's spawn of another project's root architect that the pause
// stopped owing a launch (resumeOwedSpawns), and that launch's ready reads the root's record by
// key (workflow's claimReady). On a database shared with another project's daemon that record is
// that daemon's, and it is no record of this daemon's: the daemon's records answer it as none
// (projectRecords.Issue). A catch-up built from it would be a row keyed by an issue whose rows the
// other project's daemon runs, and its drop of the root's queued catch-ups would delete that
// daemon's own. So after the resume the relaunched spawn's ready queues no row keyed by the other
// project's issue and deletes none of that daemon's rows.
func TestTheResumedSpawnOfAnotherProjectsRootArchitectTouchesNoRowOfThatProjectAtItsReady(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	r.boot()
	const issue = "OTHERPROJECT-9"
	seedOtherProjectIssue(t, r, issue)
	const task = "Summarize the incident for the operator."
	// The launch reads the issue's repository from Dispatch, so Dispatch holds the issue.
	r.board.place(issue, "todo", "", false)
	token := r.d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, Prompt: "Reply ready and wait.", Task: task})
	pause := r.pauseProject()
	testwait.Eventually(t, "the pause's stop of the spawn to be held until its agent is ready", func() bool {
		return r.claim(token).SuspensionHeld
	})
	launched := r.claim(token)
	const session = "ses-other-root-architect"
	r.handle(token, supervise.StreamHello{Claim: token, Generation: launched.Generation})
	r.handle(token, supervise.RequestRegister{Claim: token, Generation: launched.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
	r.handle(token, supervise.RequestReady{Claim: token, Generation: launched.Generation, Session: session})
	r.awaitState(token, supervise.StateSuspended, "the held stop runs at the agent's ready")
	if got := r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped' and launch_owed`,
		pause.ID, string(token)); got != 1 {
		t.Fatalf("the spawn's stops recorded stopped owing a launch = %d, want 1", got)
	}

	// The other project's daemon has a catch-up of its own architect of the root queued.
	theirs := r.enqueue(issue, record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "OTHERPROJECT's own catch-up of its root",
		CatchUp: &record.CatchUp{Generation: 1, Launch: 1, Gates: []record.CatchUpGate{}, Issues: []record.CatchUpIssue{}}})
	rowsOf := func() map[int64]string {
		t.Helper()
		rows, err := r.pool.Query(r.ctx, `select id, kind || '/' || coalesce(payload->>'kind', payload->>'op', '') from outbox where issue = $1`, issue)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		found := map[int64]string{}
		for rows.Next() {
			var id int64
			var what string
			if err := rows.Scan(&id, &what); err != nil {
				t.Fatal(err)
			}
			found[id] = what
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return found
	}
	before := rowsOf()

	launches := len(r.rt.launchesOf(token))
	r.resumeProject()
	if !testwait.Holds(testwait.Bounded(t, 20*time.Second, time.Second), testwait.Poll, func() bool {
		if len(r.rt.launchesOf(token)) > launches {
			return true
		}
		for _, wake := range r.state().WakesWaiting {
			if wake.Claim == token {
				r.clock.advanceTo(wake.DueAt)
			}
		}
		return false
	}) {
		c := r.claim(token)
		t.Fatalf("after the resume the spawn owed a launch is %s by %s; want it launched once through the pacing", c.State, c.SuspendedBy)
	}
	relaunched := r.claim(token)
	r.dialShim(lastLaunch(t, r.rt.Runtime, token).BootToken)
	testwait.Eventually(t, "the relaunched spawn's shim to say hello", func() bool {
		return r.claim(token).State == supervise.StateShimConnected
	})
	r.handle(token, supervise.RequestRegister{Claim: token, Generation: relaunched.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
	r.handle(token, supervise.RequestReady{Claim: token, Generation: relaunched.Generation, Session: session})
	testwait.Eventually(t, "the relaunched spawn's agent to be ready", func() bool {
		state := r.claim(token).State
		return state == supervise.StateReady || state == supervise.StateWorking || state == supervise.StateIdle
	})
	// The ready's fact is applied after the machine records the ready, in a transaction of its
	// own; two seconds is ample for it, and what this test reads is the absence of its rows.
	time.Sleep(2 * time.Second)

	after := rowsOf()
	if _, kept := after[theirs]; !kept {
		t.Errorf("the other project's daemon's catch-up row %d keyed %s is gone after the resumed spawn's ready: this daemon deleted a row of another project's issue",
			theirs, issue)
	}
	for id, what := range after {
		if _, had := before[id]; !had {
			t.Errorf("the resumed spawn's ready queued outbox row %d (%s) keyed %s, want none: this daemon's outbox runs no row of another project's issue, and that project's daemon runs every one",
				id, what, issue)
		}
	}
}

// A fact of a claim of another project's issue that the resume launched again reads the issue's
// record by key, as its ready does: the claim's failure (workflow's claimFailed), the loss of the
// session it recorded (sessionLost), a fault of the session store at its start
// (sessionStoreFault) and a memory guard's kill of one of its processes (memoryGuardKill). On a
// database shared with another project's daemon that record is that daemon's, and this daemon's
// records answer it as no record (projectRecords.Issue). So each fact is applied as a fact of a
// claim of an issue the daemon keeps no record of: it tells nobody and writes nothing of the
// other project's record, it queues no row keyed by that project's issue and deletes none of that
// daemon's, and a memory guard's kill is logged as one that names an issue the daemon does not
// record. The spawn is of the root's architect, as the operator's spawn of a tree's root makes
// one, so its failure is one that would tell the tree's architect and the controller were the
// record this daemon's.
func TestAFactOfTheResumedSpawnOfAnotherProjectsIssueTouchesNoRowOfThatProject(t *testing.T) {
	t.Parallel()
	const issue = "OTHERPROJECT-9"
	const role = claim.RoleArchitect
	for _, tc := range []struct {
		name string
		fact func(token claim.Token) intake.Fact
		// logged is the line the daemon writes of the fact, "" for none.
		logged string
	}{
		{name: "its claim failed", fact: func(claim.Token) intake.Fact {
			return intake.ClaimFailed{Issue: issue, Role: role, Reason: "the claim's start budget ran out"}
		}},
		{name: "its session was lost", fact: func(claim.Token) intake.Fact {
			return intake.SessionLost{Issue: issue, Role: role, Detail: "/sessions/ses-other-root-architect.jsonl is in no session store"}
		}},
		{name: "the session store faulted at its start", fact: func(claim.Token) intake.Fact {
			return intake.SessionStoreFault{Issue: issue, Role: role, Detail: "the session store refused the connection"}
		}},
		{name: "a memory guard killed one of its processes", fact: func(token claim.Token) intake.Fact {
			return intake.MemoryGuardKill{Issue: issue, Token: token, PodUID: "pod-other-9", Report: shimwire.LauncherMemoryKill{
				Guard: "launcher", Sequence: 1, PID: 4242, Executable: "go", SizeBytes: 6 << 30, ReadingBytes: 7 << 30, LimitBytes: 8 << 30}}
		}, logged: "workflow: a memory guard kill names an issue the daemon does not record, so no role is told"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPauseDaemonRig(t, nil)
			r.boot()
			seedOtherProjectIssue(t, r, issue)
			// The launch reads the issue's repository from Dispatch, so Dispatch holds the issue.
			r.board.place(issue, "todo", "", false)
			token := r.d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: role, Prompt: "Reply ready and wait.",
				Task: "Summarize the incident for the operator."})
			r.pauseProject()
			testwait.Eventually(t, "the pause's stop of the spawn to be held until its agent is ready", func() bool {
				return r.claim(token).SuspensionHeld
			})
			launched := r.claim(token)
			const session = "ses-other-root-architect"
			r.handle(token, supervise.StreamHello{Claim: token, Generation: launched.Generation})
			r.handle(token, supervise.RequestRegister{Claim: token, Generation: launched.Generation, Session: session,
				SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
			r.handle(token, supervise.RequestReady{Claim: token, Generation: launched.Generation, Session: session})
			r.awaitState(token, supervise.StateSuspended, "the held stop runs at the agent's ready")
			launches := len(r.rt.launchesOf(token))
			r.resumeProject()
			if !testwait.Holds(testwait.Bounded(t, 20*time.Second, time.Second), testwait.Poll, func() bool {
				if len(r.rt.launchesOf(token)) > launches {
					return true
				}
				for _, wake := range r.state().WakesWaiting {
					if wake.Claim == token {
						r.clock.advanceTo(wake.DueAt)
					}
				}
				return false
			}) {
				c := r.claim(token)
				t.Fatalf("after the resume the spawn owed a launch is %s by %s; want it launched once through the pacing", c.State, c.SuspendedBy)
			}

			// The other project's daemon has a catch-up of its own queued for the issue.
			theirs := r.enqueue(issue, record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "OTHERPROJECT's own catch-up of its root",
				CatchUp: &record.CatchUp{Generation: 1, Launch: 1, Gates: []record.CatchUpGate{}, Issues: []record.CatchUpIssue{}}})
			before, held := r.outboxRows(issue), r.recordOf(issue)
			mark := r.mark()
			event := "fact-of-" + string(token)
			r.applyFact("supervise", event, tc.fact(token))

			after := r.outboxRows(issue)
			if _, kept := after[theirs]; !kept {
				t.Errorf("the other project's daemon's catch-up row %d keyed %s is gone after the fact: this daemon deleted a row of another project's issue",
					theirs, issue)
			}
			for id, what := range after {
				if _, had := before[id]; !had {
					t.Errorf("the fact queued outbox row %d (%s) keyed %s, want none: this daemon's outbox runs no row of another project's issue, and that project's daemon runs every one",
						id, what, issue)
				}
			}
			if now := r.recordOf(issue); now == nil || !reflect.DeepEqual(*now, *held) {
				t.Errorf("OTHERPROJECT's record of %s after the fact = %+v, want it as that daemon wrote it: %+v", issue, now, held)
			}
			if got := r.count(`select count(*) from processed_events where source = 'supervise' and event_id = $1`, event); got != 1 {
				t.Errorf("the fact's processed marks = %d, want 1: it is applied as a fact of an issue the daemon keeps no record of", got)
			}
			if tc.logged == "" {
				return
			}
			lines := r.linesAfter(mark, tc.logged)
			if len(lines) != 1 || lines[0]["issue"] != issue {
				t.Errorf("the daemon wrote %v of the fact, want one %q naming %s", lines, tc.logged, issue)
			}
		})
	}
}

// A role-holder change of an operator's spawn of another project's issue — its agent's ready — and
// the pause's stop of it touch no role_holders_publish row of that issue. That row is keyed by the
// issue, which the other project's daemon records, so only that daemon's outbox runs it and this
// daemon's never does (record's DueRows reads the rows of its own project's keys): a row this
// daemon writes there is a row of another project's issue, and a write that meets that daemon's
// own row while that daemon runs it changes the lease that daemon holds. The pause's stop
// suspends the spawn as released, which keeps its session and its role (supervise.HoldsRole), so
// its claim write changes no holder and queues no publication of any issue; the test holds that
// the stop leaves that daemon's row and its lease as they stood.
func TestThePausesStopOfASpawnOfAnotherProjectsIssueTouchesNoRoleHoldersRowOfThatProject(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	r.boot()
	const issue = "OTHERPROJECT-9"
	seedOtherProjectIssue(t, r, issue)
	holderRows := func() (int, string) {
		t.Helper()
		var n int
		var lease *string
		if err := r.pool.QueryRow(r.ctx, `select count(*), max(lease_token) from outbox where kind = 'role_holders_publish' and issue = $1`,
			issue).Scan(&n, &lease); err != nil {
			t.Fatal(err)
		}
		if lease == nil {
			return n, ""
		}
		return n, *lease
	}
	// The launch reads the issue's repository from Dispatch, so Dispatch holds the issue.
	r.board.place(issue, "todo", "", false)
	token := r.d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, Prompt: "Reply ready and wait."})
	testwait.Eventually(t, "the spawn to launch", func() bool { return len(r.rt.launchesOf(token)) == 1 })
	launched := r.claim(token)
	const session = "ses-other-architect"
	r.handle(token, supervise.StreamHello{Claim: token, Generation: launched.Generation})
	r.handle(token, supervise.RequestRegister{Claim: token, Generation: launched.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
	r.handle(token, supervise.RequestReady{Claim: token, Generation: launched.Generation, Session: session})
	testwait.Eventually(t, "the spawn's agent to be ready", func() bool {
		state := r.claim(token).State
		return state == supervise.StateReady || state == supervise.StateIdle
	})
	if n, _ := holderRows(); n != 0 {
		t.Errorf("the spawn's ready left %d role_holders_publish rows keyed %s, want none: this daemon's outbox runs no row of another project's issue",
			n, issue)
	}

	// The other project's daemon is running its own publication of the issue: it holds the row's
	// lease when the pause stops this daemon's spawn.
	if _, err := r.pool.Exec(r.ctx, `delete from outbox where kind = 'role_holders_publish' and issue = $1`, issue); err != nil {
		t.Fatal(err)
	}
	const theirLease = "otherproject-lease"
	var theirs int64
	if err := r.pool.QueryRow(r.ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until)
		values ('role_holders_publish', $1, jsonb_build_object('issue', $1::text), 0, now(), '', $2, now() + interval '5 minutes')
		returning id`, issue, theirLease).Scan(&theirs); err != nil {
		t.Fatalf("queue the other project's daemon's role-holders row of %s: %v", issue, err)
	}
	before := r.outboxRows(issue)
	r.pauseProject()
	r.awaitState(token, supervise.StateSuspended, "the pause stops the ready spawn")
	// The stop's claim write, which changes no holder and so queues no publication, is committed
	// before the claim reads suspended; a second of settling is for nothing else.
	time.Sleep(time.Second)

	if n, lease := holderRows(); n != 1 || lease != theirLease {
		t.Errorf("after the pause's stop of the spawn the role_holders_publish rows keyed %s = %d with lease %q, want the other project's daemon's one row with its lease %q",
			issue, n, lease, theirLease)
	}
	after := r.outboxRows(issue)
	if _, kept := after[theirs]; !kept {
		t.Errorf("the other project's daemon's role-holders row %d keyed %s is gone after the pause's stop", theirs, issue)
	}
	for id, what := range after {
		if _, had := before[id]; !had {
			t.Errorf("the pause's stop of the spawn queued outbox row %d (%s) keyed %s, want none", id, what, issue)
		}
	}
}

// seedOtherProjectIssue records issue as the OTHERPROJECT daemon's record of it, a root of that
// project in planning, standing there on the rows that daemon's workflow wrote (seedIssueAt).
func seedOtherProjectIssue(t *testing.T, r *pauseDaemonRig, issue string) {
	t.Helper()
	recorded := r.root(issue, phase.Planning)
	recorded.Project = "OTHERPROJECT"
	putOutboxIssue(t, r.st.Pool(), r.records, recorded)
}
