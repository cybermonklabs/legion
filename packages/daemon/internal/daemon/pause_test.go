package daemon

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheSpawnOfAnotherProjectsRootArchitectTouchesNoRowOfThatProjectAtItsReady(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	r.boot()
	const issue = "OTHERPROJECT-9"
	seedOtherProjectIssue(t, r, issue)
	const task = "Summarize the incident for the operator."
	r.board.place(issue, "todo", "", false)
	token := r.d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait.", Task: task})
	testwait.Eventually(t, "the spawn to launch", func() bool { return len(r.rt.launchesOf(token)) == 1 })
	const session = "ses-other-root-architect"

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

	launched := r.claim(token)
	r.handle(token, supervise.StreamHello{Claim: token, Generation: launched.Generation})
	r.handle(token, supervise.RequestRegister{Claim: token, Generation: launched.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
	r.handle(token, supervise.RequestReady{Claim: token, Generation: launched.Generation, Session: session})
	testwait.Eventually(t, "the spawn's agent to be ready", func() bool {
		state := r.claim(token).State
		return state == supervise.StateReady || state == supervise.StateWorking || state == supervise.StateIdle
	})
	readyFact := terminalEventID(launched, supervise.StateReady)
	testwait.Eventually(t, "the spawn's ready fact "+readyFact+" applied", func() bool {
		return r.count(`select count(*) from processed_events where source = 'supervise' and event_id = $1`, readyFact) == 1
	})

	touched := func() []string {
		var failures []string
		after := rowsOf()
		if _, kept := after[theirs]; !kept {
			failures = append(failures, fmt.Sprintf("the other project's daemon's catch-up row %d keyed %s is gone after the spawn's ready: this daemon deleted a row of another project's issue",
				theirs, issue))
		}
		for id, what := range after {
			if _, had := before[id]; !had {
				failures = append(failures, fmt.Sprintf("the spawn's ready queued outbox row %d (%s) keyed %s, want none: this daemon's outbox runs no row of another project's issue, and that project's daemon runs every one",
					id, what, issue))
			}
		}
		return failures
	}
	var failures []string
	if testwait.Holds(2*time.Second, testwait.Poll, func() bool {
		failures = touched()
		return len(failures) != 0
	}) {
		for _, failure := range failures {
			t.Error(failure)
		}
	}
}

func TestThePauseResumeAndListenerWakesOfAnotherProjectsClaimTouchNoOutboxRowOfThatProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		recorded bool
	}{
		{name: "no record of the issue"},
		{name: "another project's daemon records the issue", recorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPauseDaemonRig(t, nil)
			r.boot()
			const issue, taskIssue = "OTHERPROJECT-7", "OTHERPROJECT-8"
			for _, key := range []string{issue, taskIssue} {
				if tc.recorded {
					seedOtherProjectIssue(t, r, key)
				}
				r.board.place(key, "todo", "", false)
			}
			token := r.d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."})
			testwait.Eventually(t, "the foreign spawn to launch", func() bool { return len(r.rt.launchesOf(token)) == 1 })
			launched := r.claim(token)
			const session = "ses-other-paused-architect"
			r.handle(token, supervise.StreamHello{Claim: token, Generation: launched.Generation})
			r.handle(token, supervise.RequestRegister{Claim: token, Generation: launched.Generation, Session: session,
				SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
			r.handle(token, supervise.RequestReady{Claim: token, Generation: launched.Generation, Session: session})
			testwait.Eventually(t, "the foreign spawn's agent to be ready", func() bool {
				state := r.claim(token).State
				return state == supervise.StateReady || state == supervise.StateIdle
			})
			readyFact := terminalEventID(launched, supervise.StateReady)
			testwait.Eventually(t, "the foreign spawn's ready fact applied", func() bool {
				return r.count(`select count(*) from processed_events where source = 'supervise' and event_id = $1`, readyFact) == 1
			})
			if tc.recorded {
				r.enqueue(issue, record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "OTHERPROJECT's own catch-up of its root",
					CatchUp: &record.CatchUp{Generation: 1, Launch: 1, Gates: []record.CatchUpGate{}, Issues: []record.CatchUpIssue{}}})
			}
			const task = "Summarize the incident for the operator."
			tasked := r.d.spawn(api.SpawnRequest{Tree: taskIssue, Issue: taskIssue, Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait.", Task: task})
			testwait.Eventually(t, "the foreign spawn with a task to record its process before its ready", func() bool {
				c := r.claim(tasked)
				return c.State == supervise.StateLaunching && c.Locator != nil
			})
			before := r.outboxRows(issue)
			launches := len(r.rt.launchesOf(token))
			unchanged := func(when string) []string {
				var failures []string
				if starts := r.count(`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, taskIssue); starts != 0 {
					failures = append(failures, fmt.Sprintf("%s left %d start rows keyed %s, whose spawn holds a task, want none: this daemon's outbox runs no row of another project's issue",
						when, starts, taskIssue))
				}
				after := r.outboxRows(issue)
				for id, what := range before {
					if _, kept := after[id]; !kept {
						failures = append(failures, fmt.Sprintf("%s deleted the other project's outbox row %d (%s) keyed %s, want it preserved",
							when, id, what, issue))
					}
				}
				for id, what := range after {
					if _, had := before[id]; !had {
						failures = append(failures, fmt.Sprintf("%s queued outbox row %d (%s) keyed %s, want none: this daemon's outbox runs no row of another project's issue",
							when, id, what, issue))
					}
				}
				if c := r.claim(token); c.State != supervise.StateQueued || c.Locator != nil || len(r.rt.launchesOf(token)) != launches {
					failures = append(failures, fmt.Sprintf("%s left the foreign spawn %s with process %+v and %d new launches, want it queued with no process and no new launch",
						when, c.State, c.Locator, len(r.rt.launchesOf(token))-launches))
				}
				for _, wake := range r.state().WakesWaiting {
					if wake.Claim == token {
						failures = append(failures, fmt.Sprintf("%s left the foreign spawn waiting for %+v, want no launch of it", when, wake))
					}
				}
				return failures
			}
			watch := func(when string) {
				t.Helper()
				var failures []string
				if testwait.Holds(time.Second, testwait.Poll, func() bool {
					failures = unchanged(when)
					return len(failures) != 0
				}) {
					for _, failure := range failures {
						t.Error(failure)
					}
				}
			}

			pause := r.pauseProject()
			r.awaitState(token, supervise.StateQueued, "the pause ends the foreign spawn's session")
			if c := r.awaitState(tasked, supervise.StateQueued, "the pause ends the launch of the foreign spawn with a task"); c.Locator != nil ||
				c.Pending == nil || c.Pending.Task != task || !c.Pending.ConfirmedAt.IsZero() {
				t.Fatalf("the foreign spawn with a task is stopped with process %+v and delivery %+v, want no process and its task still unconfirmed", c.Locator, c.Pending)
			}
			testwait.Eventually(t, "the foreign spawns' pause stops to finish", func() bool {
				return r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = any($2) and ended_as = 'stopped'`,
					pause.ID, []string{string(token), string(tasked)}) == 2
			})
			r.settled(token)
			r.settled(tasked)
			watch("the pause's stop of the foreign spawns")
			r.resumeProject()
			r.settled(token)
			r.settled(tasked)
			watch("the project's resume")
			for n, wake := range []intake.ListenerWake{
				{Kind: intake.ListenerWakeAgent, Session: session},
				{Kind: intake.ListenerWakeRole, Role: string(token)},
			} {
				wake.At, wake.Report = r.clock.Now(), fmt.Sprintf("report-foreign-%d", n)
				r.applyFact("listener", fmt.Sprintf("wake-foreign-%d", n), wake)
				watch(fmt.Sprintf("the foreign spawn's %s listener wake", wake.Kind))
			}
		})
	}
}

func TestAFactOfTheSpawnOfAnotherProjectsIssueTouchesNoRowOfThatProject(t *testing.T) {
	t.Parallel()
	const issue = "OTHERPROJECT-9"
	const role = claim.RoleArchitect
	for _, tc := range []struct {
		name   string
		fact   func(token claim.Token) intake.Fact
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
			r.board.place(issue, "todo", "", false)
			token := r.d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: role, OldPrompt: "Reply ready and wait.",
				Task: "Summarize the incident for the operator."})
			testwait.Eventually(t, "the spawn to launch", func() bool { return len(r.rt.launchesOf(token)) == 1 })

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
	r.board.place(issue, "todo", "", false)
	token := r.d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."})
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
	r.awaitState(token, supervise.StateQueued, "the pause stops the ready spawn")
	r.settled(token)

	touched := func() []string {
		var failures []string
		if n, lease := holderRows(); n != 1 || lease != theirLease {
			failures = append(failures, fmt.Sprintf("after the pause's stop of the spawn the role_holders_publish rows keyed %s = %d with lease %q, want the other project's daemon's one row with its lease %q",
				issue, n, lease, theirLease))
		}
		after := r.outboxRows(issue)
		if _, kept := after[theirs]; !kept {
			failures = append(failures, fmt.Sprintf("the other project's daemon's role-holders row %d keyed %s is gone after the pause's stop", theirs, issue))
		}
		for id, what := range after {
			if _, had := before[id]; !had {
				failures = append(failures, fmt.Sprintf("the pause's stop of the spawn queued outbox row %d (%s) keyed %s, want none", id, what, issue))
			}
		}
		return failures
	}
	var failures []string
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		failures = touched()
		return len(failures) != 0
	}) {
		for _, failure := range failures {
			t.Error(failure)
		}
	}
}

func seedOtherProjectIssue(t *testing.T, r *pauseDaemonRig, issue string) {
	t.Helper()
	recorded := r.root(issue, phase.Planning)
	recorded.Project = "OTHERPROJECT"
	putOutboxIssue(t, r.st.Pool(), r.records, recorded)
}
