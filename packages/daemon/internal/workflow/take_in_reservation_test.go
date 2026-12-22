package workflow

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestReparentingATakeoverDoesNotLeaveALiveChildWithoutItsLifecycleRoot(t *testing.T) {
	t.Parallel()
	const source, child, receiver, otherParent = "LEGION-208", "LEGION-209", "LEGION-210", "LEGION-211"
	for _, tc := range []struct {
		name              string
		childPhase        phase.Phase
		childStatus       string
		logicalChild      bool
		childGovernedAway bool
		keepParent        bool
		includeChildren   bool
		wantRefusal       bool
		wantIssues        []string
	}{
		{name: "running child moved in Dispatch only", childPhase: phase.Implementing, childStatus: "in_progress", wantRefusal: true},
		{name: "include children cannot select a detached running child", childPhase: phase.Implementing, childStatus: "in_progress", includeChildren: true, wantRefusal: true},
		{name: "keeping the lifecycle root", childPhase: phase.Implementing, childStatus: "in_progress", keepParent: true, wantIssues: []string{source}},
		{name: "running child already governed elsewhere", childPhase: phase.Implementing, childStatus: "in_progress", childGovernedAway: true, wantIssues: []string{source}},
		{name: "terminal record", childPhase: phase.Done, childStatus: record.DoneStatus, wantIssues: []string{source}},
		{name: "open Dispatch child without a record", childStatus: "backlog", logicalChild: true, wantRefusal: true},
		{name: "explicitly included running descendant", childPhase: phase.Implementing, childStatus: "in_progress", logicalChild: true, includeChildren: true, wantIssues: []string{source, child}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := seedAdmittedTree(t, pool, 1)
			seedLiveRoot(t, pool, receiver, 1)
			seedTreeLifecycle(t, pool, receiver)
			seedArchitectClaimIn(t, pool, receiver, receiver, 1, supervise.StateReady, "")
			seedAt(t, pool, record.Issue{Key: source, Tree: source, Project: root.Project, Repo: root.Repo,
				DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo, Title: source, Generation: 2, Status: "in_progress", Rank: "W"}, phase.Implementing)
			seedRunClaim(t, pool, source, claim.RoleArchitect, 2, string(supervise.StateReady), "", "source-architect")
			seedTreeLifecycle(t, pool, source)
			childParent := otherParent
			if tc.logicalChild {
				childParent = source
			} else {
				seedIssue(t, pool, record.Issue{Key: otherParent, Tree: otherParent, Project: root.Project, Repo: root.Repo,
					DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo, Title: otherParent, Generation: 1, Phase: phase.Admitted, Status: "todo", Rank: "X"})
			}
			if tc.childPhase != "" {
				seedAt(t, pool, record.Issue{Key: child, Tree: source, Parent: &childParent, Project: root.Project, Repo: root.Repo,
					DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo, Title: child, Generation: 3, Status: tc.childStatus, Rank: "Y"}, tc.childPhase)
			}
			if tc.childPhase == phase.Implementing {
				seedRunClaim(t, pool, child, claim.RoleImplementer, 3, string(supervise.StateWorking), "", "child-worker")
			}

			childLifecycle := source
			if tc.childGovernedAway {
				childLifecycle = otherParent
				seedTreeLifecycle(t, pool, otherParent)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().PutIssueManager(t.Context(), tx, child, record.Manager{
						Tree: otherParent, ManagedAway: true, Operation: uuid.NewString(),
					})
				})
			}

			parent := receiver
			if tc.keepParent {
				parent = ""
			}
			f := intake.TakeIn{Issue: dispatch.Issue{Key: source, Status: "in_progress"}, Operation: uuid.NewString(),
				Tree: receiver, Parent: parent, Session: "ses", Architect: claim.Token(treeRoleToken(t, receiver, claim.RoleArchitect)), IncludeChildren: tc.includeChildren}
			if tc.logicalChild {
				f.Descendants = []dispatch.Issue{{Key: child, Parent: &childParent, Status: tc.childStatus}}
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.PutTakeoverAcknowledgement(t.Context(), tx, record.TakeoverAcknowledgement{
					Operation: f.Operation, Issue: source, Tree: receiver, Parent: parent, Session: "source-architect",
				})
			})

			engine := stepEngine(nil)
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				member, err := engine.store.Issue(ctx, tx, child)
				if err != nil {
					return err
				}
				if tc.childPhase == "" {
					if member != nil {
						t.Fatalf("Dispatch-only child %s already has a daemon record: %+v", child, member)
					}
				} else {
					runs, err := engine.store.OpenRuns(ctx, tx, []string{child})
					if err != nil {
						return err
					}
					if member == nil || member.Tree != source || member.LifecycleTree() != childLifecycle || member.Parent == nil || *member.Parent != childParent ||
						record.InWorkflow(*member) != (tc.childPhase == phase.Implementing) || (len(runs) == 1) != (tc.childPhase == phase.Implementing) {
						t.Fatalf("wrong child fixture: record %+v, open runs %+v", member, runs)
					}
				}
				var before string
				if tc.wantRefusal {
					before = takeInReservationSnapshot(t, ctx, tx, source, child)
				}
				take, refusal, err := engine.TakeIn(ctx, tx, f)
				if err != nil {
					return err
				}
				if tc.wantRefusal {
					if refusal == nil || refusal.Code != "TAKE_IN_CHILDREN" || !strings.Contains(refusal.Message, child) || take.State != "" {
						t.Errorf("TakeIn = %+v, refusal %+v; want TAKE_IN_CHILDREN naming %s and no reservation", take, refusal, child)
					}
					if after := takeInReservationSnapshot(t, ctx, tx, source, child); after != before {
						t.Error("a refused reservation changed the source or child record, claims, runs, management, reservations, or outbox")
					}
				} else if refusal != nil || take.Kind != record.TakeInKindTakeover || !slices.Equal(take.Issues, tc.wantIssues) {
					t.Errorf("TakeIn = %+v, refusal %+v; want takeover of %v", take, refusal, tc.wantIssues)
				}
				return nil
			})
		})
	}
}

func takeInReservationSnapshot(t *testing.T, ctx context.Context, tx pgx.Tx, source, child string) string {
	t.Helper()
	var snapshot string
	if err := tx.QueryRow(ctx, `select jsonb_build_array(
		(select jsonb_agg(to_jsonb(i) order by key) from issues i where key = any($1)),
		(select jsonb_agg(to_jsonb(c) order by token) from claims c where issue = any($1)),
		(select jsonb_agg(to_jsonb(s) order by issue, generation, task, kind, place, starts) from step_starts s where issue = any($1)),
		(select jsonb_agg(to_jsonb(m) order by issue) from issue_managers m where issue = any($1)),
		(select jsonb_agg(to_jsonb(t) order by operation) from take_ins t where issue = any($1)),
		(select jsonb_agg(to_jsonb(o) order by id) from outbox o where issue = any($1))
	)::text`, []string{source, child}).Scan(&snapshot); err != nil {
		t.Fatalf("read the reservation snapshot of %s and %s: %v", source, child, err)
	}
	return snapshot
}

func TestKeptParentTakeoverChecksRootAuthorityBeforeStaleRevisionOrChildren(t *testing.T) {
	t.Parallel()
	const source, root, parent, child, priorReceiver = "LEGION-208", "LEGION-210", "LEGION-211", "LEGION-212", "LEGION-213"
	for _, tc := range []struct {
		name, architect string
		existing, stale bool
		children        bool
		wantStatus      int
		wantCode        string
	}{
		{name: "sub-architect with stale acknowledgement", architect: parent, existing: true, stale: true, wantStatus: http.StatusForbidden, wantCode: "TAKE_IN_NOT_PERMITTED"},
		{name: "root architect with stale acknowledgement", architect: root, existing: true, stale: true, wantStatus: http.StatusConflict, wantCode: "ISSUE_CHANGED"},
		{name: "sub-architect with a takeover and children", architect: parent, existing: true, children: true, wantStatus: http.StatusForbidden, wantCode: "TAKE_IN_NOT_PERMITTED"},
		{name: "root architect with a takeover and children", architect: root, existing: true, children: true, wantStatus: http.StatusConflict, wantCode: "TAKE_IN_CHILDREN"},
		{name: "sub-architect with ordinary take-in and children", architect: parent, children: true, wantStatus: http.StatusConflict, wantCode: "TAKE_IN_CHILDREN"},
		{name: "sub-architect with ordinary take-in", architect: parent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedLiveRoot(t, pool, root, 1)
			seedTreeLifecycle(t, pool, root)
			seedAt(t, pool, record.Issue{Key: parent, Tree: root, Parent: new(root), Project: "LEGION", Repo: "sjawhar/legion",
				DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Title: parent, Generation: 1, Status: "in_progress", Rank: "V"}, phase.Planning)
			seedArchitectClaimIn(t, pool, root, tc.architect, 1, supervise.StateReady, "")
			if tc.existing {
				seedAt(t, pool, record.Issue{Key: source, Tree: source, Parent: new(parent), Project: "LEGION", Repo: "sjawhar/legion",
					DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Title: source, Generation: 2, Status: "in_progress", Rank: "W"}, phase.Implementing)
				seedRunClaim(t, pool, source, claim.RoleImplementer, 2, string(supervise.StateWorking), "", "source-worker")
			}
			f := intake.TakeIn{Issue: dispatch.Issue{Key: source, Parent: new(parent), Status: "in_progress"},
				Chain: []string{parent, root}, Operation: uuid.NewString(), Tree: root, Parent: parent,
				Session: "ses", Architect: claim.Token(treeRoleToken(t, tc.architect, claim.RoleArchitect))}
			if tc.children {
				f.Descendants = []dispatch.Issue{{Key: child, Parent: new(source), Status: "backlog"}}
			}
			if tc.stale {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					ctx := t.Context()
					if err := record.PutTakeoverAcknowledgement(ctx, tx, record.TakeoverAcknowledgement{
						Operation: f.Operation, Issue: source, Tree: root, Parent: parent, Session: "earlier-source-architect",
					}); err != nil {
						return err
					}
					return record.NewStore().PutTakeIn(ctx, tx, record.TakeIn{
						Operation: uuid.NewString(), Issue: source, Tree: priorReceiver, Session: "prior-receiver-architect",
						Kind: record.TakeInKindTakeover, State: record.TakeInTaken, Issues: []string{source},
					})
				})
			}
			engine := stepEngine(nil)
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				take, refusal, err := engine.TakeIn(ctx, tx, f)
				if err != nil {
					return err
				}
				if tc.wantCode == "" {
					if refusal != nil || take.Kind != record.TakeInKindTakeIn || take.Parent != parent || take.State != record.TakeInPending {
						t.Errorf("TakeIn = %+v, refusal %+v; want ordinary take-in by the architect of %s", take, refusal, parent)
					}
				} else if refusal == nil || refusal.Status != tc.wantStatus || refusal.Code != tc.wantCode || take.State != "" {
					t.Errorf("TakeIn = %+v, refusal %+v; want %d %s and no reservation", take, refusal, tc.wantStatus, tc.wantCode)
				}
				return nil
			})
		})
	}
}
