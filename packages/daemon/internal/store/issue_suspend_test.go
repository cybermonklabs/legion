package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
		seeds    []record.Issue
		state    supervise.ClaimState
		start    int64
		wantAct  bool
		wantWait string
	}{
		{name: "every role stopped", state: supervise.StateSuspended, wantAct: true},
		{name: "held turn", state: supervise.StateWorking, wantWait: "stored claim"},
		{name: "initial launch", state: supervise.StateLaunching, wantWait: "stored claim"},
		{name: "uncertain launch", state: supervise.StateLaunchUncertain, wantWait: "stored claim"},
		{name: "root readmitted before a new claim", state: supervise.StateSuspended, change: "update issues set generation=2, linger_until=null where key='LEGION-208'"},
		{name: "newer start already ran", state: supervise.StateWorking, start: 11},
		{name: "a queued start the outbox will decline", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantAct: true},
		{name: "a queued check look start", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"checkLook":1}',0,now(),'')`},
		{name: "a queued retro start of the implementer", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"retroRun":1}',0,now(),'')`},
		{name: "a queued wake of the root architect for an open retro", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"architect","generation":1,"retroWake":true,"wakeKind":"role_message"}',0,now(),'')`},
		{name: "role stop still pending", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (9,'supervise','LEGION-208','{"op":"suspend","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantWait: "role stop effects"},
		{name: "issue close still pending", state: supervise.StateRetired, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (9,'supervise','LEGION-208','{"op":"issue_close","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantWait: "role stop effects"},
		{name: "a stopped task's step stop still pending", state: supervise.StateSuspended, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (9,'supervise','LEGION-208','{"op":"step_stop","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantWait: "role stop effects"},
		{name: "tree cleanup already reserved", state: supervise.StateSuspended, change: `update tree_lifecycles set cleanup_started = true where tree = 'LEGION-208'`},
		{name: "a failed claim does not hold the close", state: supervise.StateFailed, wantAct: true},
		{name: "every claim retired", state: supervise.StateRetired, wantAct: true},
		{name: "a close of a run a newer start superseded", state: supervise.StateRetired, start: 11},
		{name: "a member of a lingering tree", issue: childIssue, state: supervise.StateSuspended, seeds: []record.Issue{{Key: childIssue, Tree: rootIssue,
			Project: "LEGION", Title: "member", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1}},
			change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-209','{"op":"start","tree":"LEGION-208","role":"implementer","generation":1}',0,now(),'')`, wantAct: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openLingeringTree(t, st)
			issue := tc.issue
			if issue == "" {
				issue = rootIssue
			}
			token, err := claim.NewToken("legion", issue, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: issue,
				Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: tc.state, LastStartRow: tc.start}
			if err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			for _, seed := range tc.seeds {
				putRunIssue(t, st, seed)
			}
			if tc.change != "" {
				if _, err := st.Pool().Exec(ctx, tc.change); err != nil {
					t.Fatal(err)
				}
			}
			reservedBefore := cleanupStarted(t, st)
			act, err := st.IssueSuspension(ctx, "legion", IssueClose{Issue: issue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: 10}, record.OutOfWorkflow)
			if tc.wantWait != "" {
				if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), tc.wantWait) || act {
					t.Fatalf("suspension = %t, %v; want the wait %q", act, err, tc.wantWait)
				}
			} else if err != nil || act != tc.wantAct {
				t.Fatalf("suspension = %t, %v; want act %t", act, err, tc.wantAct)
			}
			if !reservedBefore && cleanupStarted(t, st) {
				t.Fatal("suspension reserved destructive cleanup")
			}
		})
	}
}

func cleanupStarted(t *testing.T, st *Store) bool {
	t.Helper()
	var started bool
	if err := st.Pool().QueryRow(context.Background(), `select cleanup_started from tree_lifecycles
		where project = 'legion' and tree = $1`, rootIssue).Scan(&started); err != nil {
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
// issue whose claims all stand stopped. The test seeds two stored states for the tester's claim:
// retired (the row "the check closes first") or suspended by the daemon (the row "the checker
// suspended by the daemon"). Neither holds the pod, and neither changes what the agent's claim
// decides.
func TestAnIssueSuspensionWaitsForAnOpenRetroAfterItsCheckCloses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		checker supervise.Claim
	}{
		{name: "the check closes first", checker: supervise.Claim{State: supervise.StateRetired}},
		{name: "the checker suspended by the daemon", checker: supervise.Claim{State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openLingeringTree(t, st)
			putRunIssue(t, st, record.Issue{Key: childIssue, Tree: rootIssue, Project: "LEGION", Title: "child", Phase: phase.Done, Generation: 1,
				Status: "done", Rank: "B", LastDispatchSeq: 1})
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
					act, err := st.IssueSuspension(ctx, "legion", IssueClose{Issue: childIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: 10}, record.OutOfWorkflow)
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
