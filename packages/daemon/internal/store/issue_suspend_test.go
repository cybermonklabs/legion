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
		{name: "every role stopped", state: supervise.StateQueued, wantAct: true},
		{name: "held turn", state: supervise.StateWorking, wantWait: "stored claim"},
		{name: "initial launch", state: supervise.StateLaunching, wantWait: "stored claim"},
		{name: "uncertain launch", state: supervise.StateLaunching, wantWait: "stored claim"},
		{name: "root readmitted before a new claim", state: supervise.StateQueued, change: "update issues set generation=2, linger_until=null where key='LEGION-208'"},
		{name: "newer start already ran", state: supervise.StateWorking, start: 11},
		{name: "a queued start the outbox will decline", state: supervise.StateQueued, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantAct: true},
		{name: "a queued check look start", state: supervise.StateQueued, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"checkLook":1}',0,now(),'')`},
		{name: "a queued retro start of the implementer", state: supervise.StateQueued, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"retroRun":1}',0,now(),'')`},
		{name: "a queued wake of the root architect for an open retro", state: supervise.StateQueued, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (11,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"architect","generation":1,"retroWake":true,"wakeKind":"role_message"}',0,now(),'')`},
		{name: "role stop still pending", state: supervise.StateQueued, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (9,'supervise','LEGION-208','{"op":"end_session","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantWait: "role stop effects"},
		{name: "issue close still pending", state: supervise.StateQueued, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (9,'supervise','LEGION-208','{"op":"issue_close","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantWait: "role stop effects"},
		{name: "a stopped task's step stop still pending", state: supervise.StateQueued, change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values (9,'supervise','LEGION-208','{"op":"step_stop","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`, wantWait: "role stop effects"},
		{name: "tree cleanup already reserved", state: supervise.StateQueued, change: `update tree_lifecycles set cleanup_started = true where tree = 'LEGION-208'`},
		{name: "a failed claim does not hold the close", state: supervise.StateFailed, wantAct: true},
		{name: "every claim retired", state: supervise.StateQueued, wantAct: true},
		{name: "a close of a run a newer start superseded", state: supervise.StateQueued, start: 11},
		{name: "a member of a lingering tree", issue: childIssue, state: supervise.StateQueued, seeds: []record.Issue{{Key: childIssue, Tree: rootIssue,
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
			if _, err := st.PutClaim(ctx, c); err != nil {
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

func TestAnIssueSuspensionWaitsForAnOpenRetroAfterItsCheckCloses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		checker supervise.Claim
	}{
		{name: "the checker's session ended", checker: supervise.Claim{State: supervise.StateQueued}},
		{name: "the checker failed", checker: supervise.Claim{State: supervise.StateFailed}},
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
				if _, err := st.PutClaim(ctx, c); err != nil {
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
				{name: "the retro's agent whose session ended", agent: supervise.Claim{State: supervise.StateQueued}},
				{name: "the retro's agent failed", agent: supervise.Claim{State: supervise.StateFailed}},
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

// The order: the old root's close queues the suspension of its unfinished child's Sandbox, which waits for the
// child's last turn; while that turn runs, the root's linger closes and its hand-over of the child is written (or not,
// or the child closes too); then the turn ends and the suspension is asked again.
func TestALateSuspensionOfTheOldRootsCloseKeepsTheSandboxOfAChildWhoseHandOverStands(t *testing.T) {
	t.Parallel()
	const handOver = `insert into handovers (issue, tree, linger_generation) values ('LEGION-209', 'LEGION-208', 1)`
	for _, tc := range []struct {
		name    string
		changes []string
		wantAct bool
	}{
		{name: "the child's hand-over stands: the Sandbox stays for the child's own tree", changes: []string{handOver}},
		{name: "no hand-over: the close deletes the Sandbox, as an earlier end of the turn would", wantAct: true},
		{name: "the child closed after its hand-over: the close deletes the Sandbox nobody needs", wantAct: true,
			changes: []string{handOver, `update issues set phase = 'done', status = 'done' where key = 'LEGION-209'`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			openLingeringTree(t, st)
			putRunIssue(t, st, record.Issue{Key: childIssue, Tree: rootIssue, Project: "LEGION", Title: "unfinished child",
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1})
			token, err := claim.NewToken("legion", childIssue, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			put := func(state supervise.ClaimState) {
				t.Helper()
				if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: childIssue,
					Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: state}); err != nil {
					t.Fatal(err)
				}
			}
			closing := IssueClose{Issue: childIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: 10}

			put(supervise.StateWorking)
			act, err := st.IssueSuspension(ctx, "legion", closing, record.OutOfWorkflow)
			if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "stored claim") || act {
				t.Fatalf("the suspension during the child's last turn = %t, %v; want it to wait for that turn", act, err)
			}
			for _, change := range tc.changes {
				if _, err := st.Pool().Exec(ctx, change); err != nil {
					t.Fatal(err)
				}
			}
			put(supervise.StateQueued)
			act, err = st.IssueSuspension(ctx, "legion", closing, record.OutOfWorkflow)
			if err != nil || act != tc.wantAct {
				t.Fatalf("the suspension after the child's last turn = %t, %v; want act %t", act, err, tc.wantAct)
			}
		})
	}
}
