package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestIssueSuspensionFencesReadmissionAndWaitsForAllStoredRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		issue    string
		change   string
		state    supervise.ClaimState
		start    int64
		wantAct  bool
		wantWait string
	}{
		{name: "every role stopped", state: supervise.StateSuspended, wantAct: true},
		{name: "held turn", state: supervise.StateWorking, wantWait: "stored claim"},
		{name: "initial launch", state: supervise.StateLaunching, wantWait: "stored claim"},
		{name: "uncertain launch", state: supervise.StateLaunchUncertain, wantWait: "stored claim"},
		{name: "the issue's next run opened before a new claim", state: supervise.StateSuspended, change: "update issues set generation=2 where key='LEGION-208'"},
		{name: "newer start already ran", state: supervise.StateWorking, start: 11},
		// A queued start row is not a start yet, and most such rows never become one: the outbox's
		// own start fence declines a start of an issue out of Legion's work. Finishing the
		// suspension on a row like that would release nothing and leave the Sandbox, the pod and
		// its disk standing with no row left to try, so the close acts and the declined row costs
		// the issue nothing.
		{name: "a queued start the outbox will decline", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantAct: true},
		// A production check's look is the one start an issue out of work still runs, so this row will
		// take the pod the close would delete under it. Its role is the implementer's because a
		// look is only ever a role that works a check (record.SuperviseRequest's own validation
		// refuses a checkLook on any other), where the declined row above it is a plain start of
		// the architect; the fence reads the look and not the role.
		{name: "a queued check look start", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"checkLook":1}',0,now(),'')`},
		// The two starts of the retro Legion runs after a close run on an issue out of the workflow
		// too, as a look does: the retro's own start of its agent, which resumes or launches in the
		// pod the close would delete, and the root architect's wake for the finding that retro
		// publishes to its role topic. The retro's own end queues the next close.
		{name: "a queued retro start of the implementer", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"retroRun":1}',0,now(),'')`},
		{name: "a queued wake of the root architect for an open retro", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"architect","generation":1,"retroWake":true,"wakeKind":"role_message"}',0,now(),'')`},
		{name: "role stop still pending", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (9,'supervise','LEGION-208','{"op":"suspend","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantWait: "role stop effects"},
		{name: "issue close still pending", state: supervise.StateRetired, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (9,'supervise','LEGION-208','{"op":"issue_close","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantWait: "role stop effects"},
		// A stopped task's step stop is a role stop like a suspend (workflow's stopTask), so a close
		// waits for it too, rather than deleting the Sandbox under the stop.
		{name: "a stopped task's step stop still pending", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (9,'supervise','LEGION-208','{"op":"step_stop","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantWait: "role stop effects"},
		{name: "the issue's own cleanup already reserved", state: supervise.StateSuspended, change: `update issue_lifecycles set cleanup_started = true where project = 'legion' and issue = 'LEGION-208'`},
		// The close deletes the issue's Sandbox in every case, so the state a stop left a claim in
		// decides nothing beyond whether it may still hold a process: the suspended claim of the
		// first case, a failed one and a retired one each let the close through, since the Sandbox
		// owns nothing any of them still needs — its disk went with the pod, and the issue's next
		// launch writes the role Secrets again.
		{name: "a failed claim does not hold the close", state: supervise.StateFailed, wantAct: true},
		{name: "every claim retired", state: supervise.StateRetired, wantAct: true},
		{name: "a close of a run a newer start superseded", state: supervise.StateRetired, start: 11},
		// A child closed while the issue above it still runs is closed by its own status alone (R17
		// and R20 of dispatch://INFRA-3320): nothing of the issue above decides the close, and a
		// queued start row the outbox will decline holds the child's Sandbox open no more than the
		// root's.
		{name: "a child closed under a parent at work", issue: childIssue, state: supervise.StateSuspended, change: `insert into issues
			(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-209', 'LEGION-208', 'LEGION', 'member', 'implementing', 1, 'done', 'B', 1);
			update issues set phase = 'implementing', status = 'in_progress' where key = 'LEGION-208';
			insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-209','{"op":"start","tree":"LEGION-208","role":"implementer","generation":1}',0,now(),'')`, wantAct: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openLingeringTree(t, st)
			// Every case but the child's closes the root itself, the issue whose claim token the
			// table's claim carries. The closed issue's own lifecycle stands open, as its admission
			// left it, so a suspension that reserved its cleanup would show there.
			issue := tc.issue
			if issue == "" {
				issue = rootIssue
			}
			openIssueLifecycle(t, st, issue)
			token, err := claim.NewToken("legion", issue, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: issue,
				Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: tc.state, LastStartRow: tc.start}
			if err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			if tc.change != "" {
				if _, err := st.Pool().Exec(ctx, tc.change); err != nil {
					t.Fatal(err)
				}
			}
			reservedBefore := cleanupStarted(t, st, issue)
			act, err := st.IssueSuspension(ctx, "legion", IssueClose{Issue: issue, Generation: 1, Row: 10}, record.OutOfWorkflow)
			if tc.wantWait != "" {
				if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), tc.wantWait) || act {
					t.Fatalf("suspension = %t, %v; want the wait %q", act, err, tc.wantWait)
				}
			} else if err != nil || act != tc.wantAct {
				t.Fatalf("suspension = %t, %v; want act %t", act, err, tc.wantAct)
			}
			if !reservedBefore && cleanupStarted(t, st, issue) {
				t.Fatal("suspension reserved destructive cleanup")
			}
		})
	}
}

// cleanupStarted is whether issue's own cleanup is reserved, false where it has no lifecycle at
// all.
func cleanupStarted(t *testing.T, st *Store, issue string) bool {
	t.Helper()
	var started bool
	if err := st.Pool().QueryRow(context.Background(), `select coalesce((select cleanup_started from issue_lifecycles
		where project = 'legion' and issue = $1), false)`, issue).Scan(&started); err != nil {
		t.Fatal(err)
	}
	return started
}

// The tester's production check and the implementer's retro after the close are open together
// (the child's pull request merged before its `done`, and its architect's `done` spared both
// roles). When the check closes first, its close queues an issue_suspend for the child, and the
// retro's agent still holds the pod: the suspension reads no retro, only the claims of the issue,
// so it waits on the agent's claim for as long as that claim may run, working or idle, and acts
// once the idle pass released the agent or the retro's end retired its claim, as it acts on any
// issue whose claims all stand stopped. The tester's claim is retired where the check closed (the
// row "the check closes first", INFRA-5602's s22) and suspended where a look ended pending and left
// the check waiting for its next look (the row "a pending look", s23, whose endLookPending queues
// the same suspension): neither holds the pod, and neither changes what the agent's claim decides.
func TestAnIssueSuspensionWaitsForAnOpenRetroAfterItsCheckCloses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		checker supervise.Claim
	}{
		{name: "the check closes first", checker: supervise.Claim{State: supervise.StateRetired}},
		{name: "a pending look", checker: supervise.Claim{State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openLingeringTree(t, st)
			if _, err := st.Pool().Exec(ctx, `insert into issues
				(key, tree, project, title, phase, generation, status, rank, linger_until, last_dispatch_seq)
				values ('LEGION-209', 'LEGION-208', 'LEGION', 'child', 'done', 1, 'done', 'B', null, 1)`); err != nil {
				t.Fatal(err)
			}
			implementer, err := claim.NewToken("legion", childIssue, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			tester, err := claim.NewToken("legion", childIssue, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			put := func(c supervise.Claim) {
				t.Helper()
				c.Project, c.Tree, c.Issue, c.TreeEpoch, c.Generation = "legion", rootIssue, childIssue, 1, 1
				if err := st.PutClaim(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			checker := tc.checker
			checker.Token, checker.Role = tester, claim.RoleTester
			put(checker)

			for _, step := range []struct {
				name     string
				agent    supervise.Claim
				wantWait bool
			}{
				{name: "the retro's agent working", agent: supervise.Claim{State: supervise.StateWorking}, wantWait: true},
				{name: "the retro's agent idle", agent: supervise.Claim{State: supervise.StateIdle}, wantWait: true},
				{name: "the retro's agent released by the idle pass", agent: supervise.Claim{State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased}},
				{name: "the retro's agent retired", agent: supervise.Claim{State: supervise.StateRetired}},
			} {
				t.Run(step.name, func(t *testing.T) {
					agent := step.agent
					agent.Token, agent.Role = implementer, claim.RoleImplementer
					put(agent)
					act, err := st.IssueSuspension(ctx, "legion", IssueClose{Issue: childIssue, Generation: 1, Row: 10}, record.OutOfWorkflow)
					if step.wantWait {
						if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), string(implementer)) || act {
							t.Fatalf("suspension = %t, %v; want the wait on the retro's agent, claim %s", act, err, implementer)
						}
						return
					}
					if err != nil || !act {
						t.Fatalf("suspension = %t, %v; want it to act", act, err)
					}
				})
			}
		})
	}
}
