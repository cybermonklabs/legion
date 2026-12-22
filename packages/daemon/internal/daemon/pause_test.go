package daemon

import (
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

// The ready of an operator's spawn of another project's root architect reads the root's record by
// key (workflow's claimReady). On a database shared with another project's daemon that record is
// that daemon's, and it is no record of this daemon's: the daemon's records answer it as none
// (projectRecords.Issue). A catch-up built from it would be a row keyed by an issue whose rows the
// other project's daemon runs, and its drop of the root's queued catch-ups would delete that
// daemon's own. So the spawn's ready queues no row keyed by the other project's issue and deletes
// none of that daemon's rows.
func TestTheSpawnOfAnotherProjectsRootArchitectTouchesNoRowOfThatProjectAtItsReady(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	r.boot()
	const issue = "OTHERPROJECT-9"
	seedOtherProjectIssue(t, r, issue)
	const task = "Summarize the incident for the operator."
	// The launch reads the issue's repository from Dispatch, so Dispatch holds the issue.
	r.board.place(issue, "todo", "", false)
	token := r.d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, Prompt: "Reply ready and wait.", Task: task})
	testwait.Eventually(t, "the spawn to launch", func() bool { return len(r.rt.launchesOf(token)) == 1 })
	const session = "ses-other-root-architect"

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

	launched := r.claim(token)
	r.handle(token, supervise.StreamHello{Claim: token, Generation: launched.Generation})
	r.handle(token, supervise.RequestRegister{Claim: token, Generation: launched.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
	r.handle(token, supervise.RequestReady{Claim: token, Generation: launched.Generation, Session: session})
	testwait.Eventually(t, "the spawn's agent to be ready", func() bool {
		state := r.claim(token).State
		return state == supervise.StateReady || state == supervise.StateWorking || state == supervise.StateIdle
	})
	// The ready's fact is applied after the machine records the ready, in a transaction of its
	// own; two seconds is ample for it, and what this test reads is the absence of its rows.
	time.Sleep(2 * time.Second)

	after := rowsOf()
	if _, kept := after[theirs]; !kept {
		t.Errorf("the other project's daemon's catch-up row %d keyed %s is gone after the spawn's ready: this daemon deleted a row of another project's issue",
			theirs, issue)
	}
	for id, what := range after {
		if _, had := before[id]; !had {
			t.Errorf("the spawn's ready queued outbox row %d (%s) keyed %s, want none: this daemon's outbox runs no row of another project's issue, and that project's daemon runs every one",
				id, what, issue)
		}
	}
}

// A fact of an operator's spawn of another project's issue reads the issue's record by key, as its
// ready does: the claim's failure (workflow's claimFailed), the loss of the session it recorded
// (sessionLost), a fault of the session store at its start (sessionStoreFault) and a memory
// guard's kill of one of its processes (memoryGuardKill). On a database shared with another
// project's daemon that record is that daemon's, and this daemon's records answer it as no record
// (projectRecords.Issue). So each fact is applied as a fact of a claim of an issue the daemon
// keeps no record of: it tells nobody and writes nothing of the other project's record, it queues
// no row keyed by that project's issue and deletes none of that daemon's, and a memory guard's
// kill is logged as one that names an issue the daemon does not record. The spawn is of the
// root's architect, as the operator's spawn of a tree's root makes one, so its failure is one that
// would tell the tree's architect and the controller were the record this daemon's.
func TestAFactOfTheSpawnOfAnotherProjectsIssueTouchesNoRowOfThatProject(t *testing.T) {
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
			testwait.Eventually(t, "the spawn to launch", func() bool { return len(r.rt.launchesOf(token)) == 1 })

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
// own row while that daemon runs it changes the lease that daemon holds. The pause's stop ends the
// spawn's session and leaves it queued, which keeps its session and its role (supervise.HoldsRole),
// so its claim write changes no holder and queues no publication of any issue; the test holds that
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
	r.awaitState(token, supervise.StateQueued, "the pause stops the ready spawn")
	// The stop's claim write, which changes no holder and so queues no publication, is committed
	// before the claim reads queued; a second of settling is for nothing else.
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
