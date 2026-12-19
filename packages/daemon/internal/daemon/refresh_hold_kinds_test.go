package daemon

// The acts a refresh-held telling names are the ones that end that role's hold: every role is
// offered the end of its work in its own session, the suspension and resume, and a fresh session
// outside a turn; every role but a tree's root architect, whose stop the daemon refuses, is offered
// the stop; and every role that a move of its issue to backlog or icebox stops is offered that move,
// which the workflow answers from the reads its own leave makes (workflow.Engine.LeaveKeeps). The
// telling is queued on the held role's issue, and the outbox's owner walk names the issue's
// architect, the one above it where that architect does not hold its role, or a held architect
// itself.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// heldMerged records pull request #43 of issue merged, into the root's branch where intoRootsBranch
// (a stacked merge, which proves no merge of issue) and into main otherwise.
func (r *heldRig) heldMerged(issue string, intoRootsBranch bool) {
	r.t.Helper()
	base := "main"
	if intoRootsBranch {
		base = claim.IssueBranch(tellerRoot)
	}
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPullRequest(r.ctx, tx, record.PullRequest{Issue: issue, Repo: "acme/widgets", Number: 43,
			Branch: claim.IssueBranch(issue), Base: base, HeadSHA: "head-43", MergeSHA: "merge-43", MergedAt: tellerStart.Add(-3 * time.Hour),
			MergedIntoIssueBase: intoRootsBranch, State: record.PullRequestMerged, Failing: []string{}})
	})
}

// heldCheckOpen records the production check of issue's merge #43 open on its tester, of run 1.
func (r *heldRig) heldCheckOpen(issue string) {
	r.t.Helper()
	opened := tellerStart.Add(-2 * time.Hour)
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutProductionCheck(r.ctx, tx, record.ProductionCheck{Issue: issue, Project: "LEGION", Tree: tellerRoot,
			Repo: "acme/widgets", Number: 43, MergeSHA: "merge-43", OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour),
			Role: claim.RoleTester, Looks: 1, LookOpen: true, Generation: 1, OpenedGeneration: 1})
	})
}

// heldRetroOpen records the retro of no phase of issue's run 1 open on agent: beside the merge
// where besideMerge, after the close otherwise.
func (r *heldRig) heldRetroOpen(issue string, besideMerge bool, agent claim.Token) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(r.ctx, tx, issue, 1, tellerRoot, tellerStart.Add(-48*time.Hour), besideMerge); err != nil {
			return err
		}
		if err := r.records.MarkRetroStarted(r.ctx, tx, issue, 1, tellerStart.Add(-2*time.Hour)); err != nil {
			return err
		}
		return r.records.OpenRetroAfterClose(r.ctx, tx, issue, 1, tellerRoot, tellerStart.Add(-time.Hour), tellerStart.Add(24*time.Hour), agent, 0)
	})
}

// leaveKeeps is engine's answer to whether a move of token's issue to backlog or icebox leaves the
// claim running, as the record holds it now.
func (r *heldRig) leaveKeeps(engine *workflow.Engine, token claim.Token) bool {
	r.t.Helper()
	var kept bool
	r.inTx(func(tx pgx.Tx) (err error) {
		kept, err = engine.LeaveKeeps(r.ctx, tx, token)
		return err
	})
	return kept
}

// A role of each kind, held past the limit, is told once, and its telling names exactly the acts
// that end that kind's hold, as each row writes them: a phase worker, the held worker of a
// child whose own architect does not hold its role and a child's architect are offered every act; a
// root's architect every act but the stop; a role its issue's leave keeps — an open retro's
// agent after a close and beside the merge, a lingering root's checking worker, the checking worker
// of a root in verifying before its leave, a done child's checking worker whose check is open and
// one whose check waits for its base (an issue closed with no proof that its work merged) — every
// act but the move to backlog or icebox, and a role of a tree the operator runs, which is its root's
// architect here, neither the stop nor that move. A done child's checking worker under a project
// whose production check is off is stopped by that move, and its telling names it. Each row
// first holds its premise: what the workflow answers of the move, which is the workflow's own test
// to hold for each kind (TestLeaveKeepsWhatAMoveToBacklogOrIceboxSpares). The same role's next
// launch, held past the limit in a daemon with no workflow, is told to the operator in the daemon's
// log, and that line names the operator's commands for the kind as each row writes them: the
// suspend and then the resume, and the stop for every kind but a tree's root architect (root).
func TestAHeldRefreshTellsEachKindOfRoleTheActsThatEndItsHold(t *testing.T) {
	t.Parallel()
	every := heldActions(endInTheSession, askToStop, askToSuspend, askFresh, moveToBacklog)
	kept := heldActions(endInTheSession, askToStop, askToSuspend, askFresh)
	for _, tc := range []struct {
		name string
		// build seeds the kind's state and answers its held claim, and the engine the daemon runs.
		build   func(r *heldRig) (supervise.Claim, *workflow.Engine)
		kept    bool
		root    bool
		actions string
	}{
		{name: "a phase worker", actions: every, build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			worker := tellerClaim(r.t, tellerRoot, claim.RoleImplementer)
			r.seedRoot(tellerIssue(tellerRoot, "", phase.Implementing, "in_progress"), worker)
			return worker, r.engine
		}},
		{name: "the held worker of a child whose own architect does not hold its role", actions: every, build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			worker, architect := tellerClaim(r.t, tellerChild, claim.RoleImplementer), tellerClaim(r.t, tellerChild, claim.RoleArchitect)
			architect.State = supervise.StateFailed
			r.seedRoot(tellerIssue(tellerRoot, "", phase.Implementing, "in_progress"), tellerClaim(r.t, tellerRoot, claim.RoleArchitect))
			r.seedIssue(tellerIssue(tellerChild, tellerRoot, phase.Implementing, "in_progress"), worker, architect)
			return worker, r.engine
		}},
		{name: "a child's architect", actions: every, build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			architect := tellerClaim(r.t, tellerChild, claim.RoleArchitect)
			r.seedRoot(tellerIssue(tellerRoot, "", phase.Implementing, "in_progress"))
			r.seedIssue(tellerIssue(tellerChild, tellerRoot, phase.Implementing, "in_progress"), architect)
			return architect, r.engine
		}},
		{name: "a root's architect", root: true, actions: heldActions(endInTheSession, askToSuspend, askFresh, moveToBacklog), build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			architect := tellerClaim(r.t, tellerRoot, claim.RoleArchitect)
			r.seedRoot(tellerIssue(tellerRoot, "", phase.Implementing, "in_progress"), architect)
			return architect, r.engine
		}},
		{name: "an open retro's agent after a close", kept: true, actions: kept, build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			agent := tellerClaim(r.t, tellerChild, claim.RoleImplementer)
			r.seedRoot(tellerIssue(tellerRoot, "", phase.Implementing, "in_progress"))
			r.seedIssue(tellerIssue(tellerChild, tellerRoot, phase.Done, record.DoneStatus), agent)
			r.heldMerged(tellerChild, false)
			r.heldRetroOpen(tellerChild, false, agent.Token)
			return agent, r.engine
		}},
		{name: "an open retro's agent beside the merge", kept: true, actions: kept, build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			agent := tellerClaim(r.t, tellerChild, claim.RoleImplementer)
			r.seedRoot(tellerIssue(tellerRoot, "", phase.Implementing, "in_progress"))
			r.seedIssue(tellerIssue(tellerChild, tellerRoot, phase.Merging, "in_progress"), agent)
			r.heldRetroOpen(tellerChild, true, agent.Token)
			return agent, r.engine
		}},
		{name: "a lingering root's checking worker", kept: true, actions: kept, build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			tester := tellerClaim(r.t, tellerRoot, claim.RoleTester)
			root := tellerIssue(tellerRoot, "", phase.Done, record.DoneStatus)
			until := tellerStart.Add(time.Hour)
			root.LingerUntil = &until
			r.seedRoot(root, tester)
			r.heldMerged(tellerRoot, false)
			r.heldCheckOpen(tellerRoot)
			return tester, r.engine
		}},
		{name: "the checking worker of a root in verifying before its leave", kept: true, actions: kept, build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			tester := tellerClaim(r.t, tellerRoot, claim.RoleTester)
			r.seedRoot(tellerIssue(tellerRoot, "", phase.Verifying, "in_progress"), tester)
			r.heldMerged(tellerRoot, false)
			r.heldCheckOpen(tellerRoot)
			return tester, r.engine
		}},
		{name: "a role of a tree the operator runs", kept: true, root: true, actions: heldActions(endInTheSession, askToSuspend, askFresh), build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			architect := tellerClaim(r.t, tellerRoot, claim.RoleArchitect)
			root := tellerIssue(tellerRoot, "", phase.Admitted, "todo")
			r.inTx(func(tx pgx.Tx) error {
				_, err := seedIssueAt(r.ctx, tx, r.records, root, root.Phase)
				return err
			})
			if _, err := r.st.OpenTreeLifecycle(r.ctx, "legion", tellerRoot, treelifecycle.AuthorityOperator); err != nil {
				r.t.Fatalf("open the operator's lifecycle of %s: %v", tellerRoot, err)
			}
			if _, err := r.st.AdmitClaim(r.ctx, architect); err != nil {
				r.t.Fatalf("put %s: %v", architect.Token, err)
			}
			return architect, r.engine
		}},
		{name: "a done child's checking worker whose check is open", kept: true, actions: kept, build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			return r.doneChildsCheckWorker(false, true), r.engine
		}},
		{name: "a done child's checking worker whose check waits for its base", kept: true, actions: kept, build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			return r.doneChildsCheckWorker(true, false), r.engine
		}},
		{name: "a done child's checking worker once the production check is off", actions: every, build: func(r *heldRig) (supervise.Claim, *workflow.Engine) {
			return r.doneChildsCheckWorker(false, true), r.engineChecking("")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldRig(t)
			held, engine := tc.build(r)
			if got := r.leaveKeeps(engine, held.Token); got != tc.kept {
				t.Fatalf("premise: a move of %s to backlog keeps %s: %t, want %t", held.Issue, held.Token, got, tc.kept)
			}
			r.s = r.daemonWith(r.records, engine)
			decision := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
			r.tell(held, decision)
			r.clock.advance(tellerLimit + time.Second)
			r.tell(held, decision)
			told := r.soleTelling("past the limit")
			if told.issue != held.Issue || told.notice.Role != held.Role {
				t.Fatalf("the telling is of %s on %s, want of %s on %s", told.notice.Role, told.issue, held.Role, held.Issue)
			}
			wantSentences(t, told.notice.Reason, []string{
				"The plugin refresh of " + string(held.Role) + " on " + held.Issue + " is held since " + tellerStartText + ".",
				"The limit is " + tellerLimitText + ".",
				"Reason: the process reported that its background work runs.",
				"Last report: none for this launch.",
				"No task waits for the refresh.",
				"The hold continues and the work continues.",
				tc.actions,
				heldLastSentence,
			})

			r.s = r.noWorkflow()
			relaunched, next := held, supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 2}
			relaunched.Generation = 2
			r.tell(relaunched, next)
			r.clock.advance(tellerLimit + time.Second)
			r.tell(relaunched, next)
			lines := operatorLines(t, r.logs)
			if len(lines) != 1 {
				t.Fatalf("the daemon with no workflow wrote %d lines to the operator of the next launch, want one: %v", len(lines), lines)
			}
			telling, _ := lines[0]["telling"].(string)
			if got, want := operatorCommands(telling), unheardCommands(held.Token, tc.root); !slices.Equal(got, want) {
				t.Errorf("the line to the operator names the commands %q, want %q", got, want)
			}
		})
	}
}

// doneChildsCheckWorker seeds tellerChild closed under the root in implementing, its pull request
// #43 merged (into the root's branch where stacked, which proves no merge of the child), its check
// open on its tester where open, and answers that tester's claim.
func (r *heldRig) doneChildsCheckWorker(stacked, open bool) supervise.Claim {
	r.t.Helper()
	tester := tellerClaim(r.t, tellerChild, claim.RoleTester)
	r.seedRoot(tellerIssue(tellerRoot, "", phase.Implementing, "in_progress"))
	r.seedIssue(tellerIssue(tellerChild, tellerRoot, phase.Done, record.DoneStatus), tester)
	r.heldMerged(tellerChild, stacked)
	if open {
		r.heldCheckOpen(tellerChild)
	}
	return tester
}

// The telling of a held role is queued on that role's issue, and the outbox's owner walk for the
// queued row (noticeArchitect, as deliverNotice reads it) names its owner: for a child's
// phase worker, the child's architect where it holds its role and the root's where it failed; for a
// child's architect and for a root's architect, that architect itself.
func TestAHeldRefreshIsToldToTheOwnerOfItsIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		held  claim.Role
		issue string
		// childArchitect is the state of the child's architect.
		childArchitect supervise.ClaimState
		owner          string
	}{
		{name: "a child's phase worker under its running architect", held: claim.RoleImplementer, issue: tellerChild,
			childArchitect: supervise.StateIdle, owner: tellerChild},
		{name: "a child's phase worker whose architect failed", held: claim.RoleImplementer, issue: tellerChild,
			childArchitect: supervise.StateFailed, owner: tellerRoot},
		{name: "a child's architect", held: claim.RoleArchitect, issue: tellerChild, childArchitect: supervise.StateIdle, owner: tellerChild},
		{name: "a root's architect", held: claim.RoleArchitect, issue: tellerRoot, childArchitect: supervise.StateIdle, owner: tellerRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldRig(t)
			rootArchitect := tellerClaim(r.t, tellerRoot, claim.RoleArchitect)
			childArchitect := tellerClaim(r.t, tellerChild, claim.RoleArchitect)
			childArchitect.State = tc.childArchitect
			worker := tellerClaim(r.t, tellerChild, claim.RoleImplementer)
			r.seedRoot(tellerIssue(tellerRoot, "", phase.Implementing, "in_progress"), rootArchitect)
			r.seedIssue(tellerIssue(tellerChild, tellerRoot, phase.Implementing, "in_progress"), childArchitect, worker)
			held := map[claim.Role]map[string]supervise.Claim{
				claim.RoleImplementer: {tellerChild: worker},
				claim.RoleArchitect:   {tellerChild: childArchitect, tellerRoot: rootArchitect},
			}[tc.held][tc.issue]
			decision := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
			r.tell(held, decision)
			r.clock.advance(tellerLimit + time.Second)
			r.tell(held, decision)
			told := r.soleTelling("past the limit")
			if told.issue != tc.issue {
				t.Fatalf("the telling is queued on %s, want the held role's issue %s", told.issue, tc.issue)
			}
			states := map[claim.Token]supervise.ClaimState{rootArchitect.Token: rootArchitect.State, childArchitect.Token: childArchitect.State}
			tree := map[string]record.Issue{}
			r.inTx(func(tx pgx.Tx) error {
				for _, key := range []string{tellerRoot, tellerChild} {
					issue, err := r.records.Issue(context.Background(), tx, key)
					if err != nil || issue == nil {
						t.Fatalf("read %s: %+v, %v", key, issue, err)
					}
					tree[key] = *issue
				}
				return nil
			})
			owner, err := noticeArchitect("legion", tree, tree[told.issue], told.notice, func(token claim.Token) bool {
				return holdsRole(supervise.ClaimView{Claim: supervise.Claim{State: states[token]}})
			})
			if want := mustClaimToken(t, tc.owner, claim.RoleArchitect); err != nil || owner != want {
				t.Fatalf("the owner walk of the telling names %s, %v; want %s", owner, err, want)
			}
		})
	}
}
