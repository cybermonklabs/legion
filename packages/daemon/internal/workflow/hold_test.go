package workflow

import (
	"context"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestAFinishedRolesFailedClaimIsNoticedAndHoldsNothing(t *testing.T) {
	t.Parallel()
	root := "LEGION-208"
	until := time.Date(2026, 9, 26, 13, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		root      record.Issue
		child     record.Issue
		role      claim.Role
		wantPhase phase.Phase
		want      []record.OutboxPayload
	}{
		{
			name:  "the planner while the implementer works",
			root:  record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"},
			child: record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"},
			role:  claim.RolePlanner, wantPhase: phase.Implementing,
			want: []record.OutboxPayload{record.Notice{Kind: "worker-died", Role: claim.RolePlanner, Phase: phase.Implementing,
				Reason: "the planner does not work LEGION-209's phase implementing; nothing is held"}},
		},
		{
			name:  "the tester while the issue is merging",
			root:  record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"},
			child: record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "V"},
			role:  claim.RoleTester, wantPhase: phase.Merging,
			want: []record.OutboxPayload{record.Notice{Kind: "worker-died", Role: claim.RoleTester, Phase: phase.Merging,
				Reason: "the tester does not work LEGION-209's phase merging; nothing is held"}},
		},
		{
			name: "the tester while the owner's stop holds the implementer's phase",
			root: record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"},
			child: record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Held,
				Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}, Generation: 1, Status: "in_progress", Rank: "V"},
			role: claim.RoleTester, wantPhase: phase.Held,
			want: []record.OutboxPayload{record.Notice{Kind: "worker-died", Role: claim.RoleTester, Phase: phase.Held,
				Reason: "the tester does not work LEGION-209's phase implementing; nothing is held"}},
		},
		{
			name:  "the planner of a lingering tree",
			root:  record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until},
			child: record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"},
			role:  claim.RolePlanner, wantPhase: phase.Implementing,
		},
		{
			name:  "the tester of a child that left the workflow",
			root:  record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"},
			child: record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "V"},
			role:  claim.RoleTester, wantPhase: phase.Done,
		},
		{
			name:  "a child's sub-architect while the child's implementer works",
			root:  record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"},
			child: record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"},
			role:  claim.RoleArchitect, wantPhase: phase.Implementing,
			want: []record.OutboxPayload{record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Implementing,
				Reason: "LEGION-209's own architect failed; its notices come to you until it runs again, and the daemon starts it again at LEGION-209's next phase start"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			seedAt(t, pool, tc.root, tc.root.Phase)
			seedAt(t, pool, tc.child, tc.child.Phase)

			if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "supervise", "finished-role-failed", intake.ClaimFailed{Issue: "LEGION-209", Role: tc.role}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the %s's failed claim: %v", tc.role, err)
			}
			var gotPhase phase.Phase
			var heldFrom *string
			if err := pool.QueryRow(ctx, "select phase, held_from from issues where key = $1", "LEGION-209").Scan(&gotPhase, &heldFrom); err != nil {
				t.Fatalf("read the child: %v", err)
			}
			if wantHeld := tc.child.Hold != nil; gotPhase != tc.wantPhase || (heldFrom != nil) != wantHeld {
				t.Fatalf("after the %s's failure the child is in %s held from %v, want %s held %t", tc.role, gotPhase, heldFrom, tc.wantPhase, wantHeld)
			}
			if got := noticeRows(t, pool); !sameNotices(got, tc.want) {
				t.Fatalf("notice rows = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A held root moved out of the workflow ends its hold: its tree lingers with the root's phase done
// and no hold reason, so the state never shows a closed root held. The hold is its owner's stop of
// its task, which the state shows, while the tree runs, as the hold's reason.
func TestAClosedRootEndsItsHold(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Held,
		Hold: &record.Hold{From: phase.Planning, Reason: record.HoldTaskStopped}, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Held)
	if got, reason := projectedHold(t, pool, "LEGION-208"); got != phase.Held || reason != string(record.HoldTaskStopped) {
		t.Fatalf("premise: before the backlog move the state reads phase %s hold reason %q, want held and %s", got, reason, record.HoldTaskStopped)
	}
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "dispatch", "root-backlog", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("move the root to backlog: %v", err)
	}
	var held bool
	if err := pool.QueryRow(ctx, "select held_from is not null from issues where key = $1", "LEGION-208").Scan(&held); err != nil {
		t.Fatalf("read the root: %v", err)
	}
	if got, reason := projectedHold(t, pool, "LEGION-208"); got != phase.Done || reason != "" || held {
		t.Fatalf("after the backlog move the state reads phase %s hold reason %q, held from a phase %t; want done, none, and not held", got, reason, held)
	}
	assertOutboxCount(t, pool, "linger_close", 1)
}

// A held child keeps its hold when its tree closes, its reason included, since the tree's
// re-admission leaves it held: here its owner's stop of its task. While the tree lingers or is
// closed, the hold's reason waits on nobody, so the state the controller reads at every start shows
// the child held with no hold reason, and the record keeps the reason.
func TestAStoppedChildOfAClosedTreeKeepsItsHoldButShowsNoReason(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	root, from := "LEGION-208", phase.Implementing
	seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Held,
		Hold: &record.Hold{From: from, Reason: record.HoldTaskStopped}, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}, phase.Held)
	if got, reason := projectedHold(t, pool, "LEGION-209"); got != phase.Held || reason != string(record.HoldTaskStopped) {
		t.Fatalf("in a running tree the state reads the child's phase %s hold reason %q, want held and %s", got, reason, record.HoldTaskStopped)
	}
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "dispatch", "root-backlog", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("move the root to backlog: %v", err)
	}
	if got, reason := projectedHold(t, pool, "LEGION-209"); got != phase.Held || reason != "" {
		t.Fatalf("with its tree closed the state reads the child's phase %s hold reason %q, want held and none", got, reason)
	}
	var heldFrom, holdReason string
	if err := pool.QueryRow(ctx, "select held_from, hold_reason from issues where key = $1", "LEGION-209").Scan(&heldFrom, &holdReason); err != nil {
		t.Fatalf("read the child's hold: %v", err)
	}
	if heldFrom != string(from) || holdReason != string(record.HoldTaskStopped) {
		t.Fatalf("the child's record holds it from %q for %q, want from %s for %s", heldFrom, holdReason, from, record.HoldTaskStopped)
	}
}

func TestALingeringTreesFailedClaimHoldsNothingAndItsArchitectsIsStillTold(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	root, until := "LEGION-208", time.Date(2026, 9, 26, 13, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until}, phase.Done)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "V"}, phase.Testing)

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "supervise", "tester-failed", intake.ClaimFailed{Issue: "LEGION-209", Role: claim.RoleTester}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the tester's failed claim: %v", err)
	}
	var gotPhase phase.Phase
	var held bool
	if err := pool.QueryRow(ctx, "select phase, held_from is not null from issues where key = $1", "LEGION-209").Scan(&gotPhase, &held); err != nil {
		t.Fatalf("read the child: %v", err)
	}
	if gotPhase != phase.Testing || held {
		t.Fatalf("the lingering tree's child is in %s, held %t; want testing and not held", gotPhase, held)
	}
	if got := noticeRows(t, pool); len(got) != 0 {
		t.Fatalf("notice rows after the child's failed claim = %+v, want none", got)
	}

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "supervise", "architect-failed", intake.ClaimFailed{Issue: root, Role: claim.RoleArchitect}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the architect's failed claim: %v", err)
	}
	died := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Done}
	if got, want := noticeRows(t, pool), []record.OutboxPayload{died}; !reflect.DeepEqual(got, want) {
		t.Fatalf("notice rows = %+v, want %+v, to the issue alone and none to the controller", got, want)
	}
}

// A member of a lingering tree stays where it stood when the operator retries its phase's worker:
// the restart would start that worker inside a tree that has left the workflow, so the workflow
// core refuses it TREE_LINGERING and changes nothing, and re-admission finds the member where it
// stood.
func TestARestartInALingeringTreeChangesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	root, until := "LEGION-208", time.Date(2026, 9, 26, 13, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until}, phase.Done)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "V"}, phase.Implementing)

	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "restart", intake.RestartPhase{Issue: "LEGION-209", Role: claim.RoleImplementer}, testEngine(config.DesignGateRootIssues, nil), admissionStub{})
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if result.Refusal == nil || result.Refusal.Code != "TREE_LINGERING" {
		t.Fatalf("the restart in the lingering tree = %+v, want TREE_LINGERING", result.Refusal)
	}
	var gotPhase phase.Phase
	var heldFrom *string
	var starts int
	if err := pool.QueryRow(ctx, `select phase, held_from,
		(select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'start' and coalesce(payload->>'task', '') <> '')
		from issues where key = $1`, "LEGION-209").Scan(&gotPhase, &heldFrom, &starts); err != nil {
		t.Fatalf("read the child: %v", err)
	}
	if gotPhase != phase.Implementing || heldFrom != nil || starts != 0 {
		t.Fatalf("after the restart the child is in %s held from %v with %d starts; want implementing, not held, and no start", gotPhase, heldFrom, starts)
	}
}

func projectedHold(t *testing.T, pool *pgxpool.Pool, key string) (phase.Phase, string) {
	t.Helper()
	var state api.State
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		state, err = projection.Project(t.Context(), projection.Inputs{
			Tx: tx, Store: record.NewStore(), Project: "LEGION",
			Now: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC),
		})
		return err
	}); err != nil {
		t.Fatalf("project the state: %v", err)
	}
	return state.Issues[key].Phase, state.Issues[key].HoldReason
}

func sameNotices(got, want []record.OutboxPayload) bool {
	return len(got) == 0 && len(want) == 0 || reflect.DeepEqual(got, want)
}

func noticeRows(t *testing.T, pool *pgxpool.Pool) []record.OutboxPayload {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select id, kind, issue, payload from outbox where kind in ($1, $2) order by id",
		string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice))
	if err != nil {
		t.Fatalf("read the notice rows: %v", err)
	}
	defer rows.Close()
	payloads := []record.OutboxPayload{}
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan a notice row: %v", err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode notice row %d: %v", row.ID, err)
		}
		payloads = append(payloads, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the notice rows: %v", err)
	}
	return payloads
}

func TestAnAcceptedSessionTodoRestartsAStoppedRootAtStepOne(t *testing.T) {
	t.Parallel()
	for _, session := range []string{"ses", "ses-outsider"} {
		t.Run(session, func(t *testing.T) {
			pool := migratedPool(t)
			engine, _ := loggedEngine()
			root := stoppedAtTesting(t, pool, engine)
			if session == "ses" {
				seedPhaseWorker(t, pool, root.Key, claim.RoleArchitect, "")
			}
			writes := len(statusWrites(t, pool, root.Key))
			todo := personsTodo(root.Key)
			todo.ActorSession, todo.StatusChanged = session, true
			if result := applyFacts(t, pool, engine)("todo", todo); result.Refusal != nil {
				t.Fatalf("the accepted todo was refused: %+v", result.Refusal)
			}
			issue := storedIssue(t, pool, root.Key)
			if issue.Phase != phase.Implementing || issue.Hold != nil || issue.Generation != root.Generation || issue.DispatchStatus != "todo" || issue.LastDispatchSeq != todo.Seq {
				t.Fatalf("the root after the accepted todo = %+v, want implementing in its original generation with the Dispatch observation recorded", issue)
			}
			if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(1) {
				t.Fatalf("the task after the accepted todo = %+v, want it running again at step 1", task)
			}
			want := []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "todo", "")}
			if got := statusWrites(t, pool, root.Key)[writes:]; !reflect.DeepEqual(got, want) {
				t.Fatalf("the todo queued status writes %+v, want the ordinary implementing write %+v and no reversal", got, want)
			}
		})
	}
}

func storedIssue(t *testing.T, pool *pgxpool.Pool, key string) record.Issue {
	t.Helper()
	var got *record.Issue
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		got, err = record.NewStore().Issue(t.Context(), tx, key)
		return err
	}); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	if got == nil {
		t.Fatalf("%s is not recorded", key)
	}
	return *got
}

func slotCount(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	var got int
	if err := pool.QueryRow(t.Context(), "select count(*) from slots where issue = $1", issue).Scan(&got); err != nil {
		t.Fatalf("count the slots of %s: %v", issue, err)
	}
	return got
}

func TestAnArchitectsClaimFailedHoldsNoIssueAndWritesNoHeldNotice(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	for _, tc := range []struct {
		name     string
		key      string
		at       phase.Phase
		child    bool
		failures int
		want     []record.OutboxPayload
	}{
		{
			name: "the tree's architect while its root stands at admitted", key: root, at: phase.Admitted,
			want: []record.OutboxPayload{
				record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Admitted},
				record.ControllerNotice(record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Admitted}),
			},
		},
		{
			name: "a child's sub-architect while the child is in accepting", key: "LEGION-209", at: phase.Accepting, child: true,
			want: []record.OutboxPayload{record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Accepting,
				Reason: "LEGION-209's own architect failed at its acceptance, which only it is told: the daemon starts it again now, and its notices come to you until it runs again. " +
					"Where it fails at each start for a cause that stays, stop its task with stop_task, or, where stop_task answers PLAN_NOT_TAKEN, ask a person whether to park LEGION-209"}},
		},
		{
			name: "a child's sub-architect that fails again while its start is queued", key: "LEGION-209", at: phase.Accepting, child: true, failures: 2,
			want: []record.OutboxPayload{
				record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Accepting,
					Reason: "LEGION-209's own architect failed at its acceptance, which only it is told: the daemon starts it again now, and its notices come to you until it runs again. " +
						"Where it fails at each start for a cause that stays, stop its task with stop_task, or, where stop_task answers PLAN_NOT_TAKEN, ask a person whether to park LEGION-209"},
				record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Accepting,
					Reason: "LEGION-209's own architect failed at its acceptance, which only it is told: a start of it is queued already, and its notices come to you until it runs again. " +
						"Where it fails at each start for a cause that stays, stop its task with stop_task, or, where stop_task answers PLAN_NOT_TAKEN, ask a person whether to park LEGION-209"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			rootPhase := tc.at
			if tc.child {
				rootPhase = phase.Implementing
			}
			seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
				Project: "LEGION", Title: "root", Phase: rootPhase, Generation: 1, Status: "in_progress", Rank: "U"}, rootPhase)
			if tc.child {
				parent := root
				seedAt(t, pool, record.Issue{Key: tc.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
					Parent: &parent, Project: "LEGION", Title: "child", Phase: tc.at, Generation: 1, Status: "needs_review", Rank: "V"}, tc.at)
			}

			for n := 0; n < max(tc.failures, 1); n++ {
				if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "supervise", "architect-failed-"+strconv.Itoa(n), intake.ClaimFailed{Issue: tc.key, Role: claim.RoleArchitect},
					testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
					t.Fatalf("ApplyFact the architect's failed claim %d: %v", n, err)
				}
			}

			var gotPhase phase.Phase
			var heldFrom *string
			if err := pool.QueryRow(ctx, "select phase, held_from from issues where key = $1", tc.key).Scan(&gotPhase, &heldFrom); err != nil {
				t.Fatalf("read %s: %v", tc.key, err)
			}
			if gotPhase != tc.at || heldFrom != nil {
				t.Fatalf("after the architect's failure %s is in %s held from %v, want %s and no hold", tc.key, gotPhase, heldFrom, tc.at)
			}
			if got := noticeRows(t, pool); !sameNotices(got, tc.want) {
				t.Fatalf("notice rows = %+v, want %+v: no held notice is written for an architect", got, tc.want)
			}
		})
	}
}
