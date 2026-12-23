package workflow

import (
	"context"
	"reflect"
	"strconv"
	"strings"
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

// A tree's architect is who every notice of its tree reaches that no child's own architect takes,
// so its own claim failing — its launches or prompts ran out — would reach nobody unless the daemon
// says so: the failure is a worker-died notice naming the architect and the phase the root is in,
// written for the architect that owns the issue and for the controller. Nothing is held: a phase
// is its worker's, and the root's planner here keeps its phase.
func TestATreeArchitectsFailedClaimIsNoticedAndHoldsNoPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Planning)

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "supervise", "architect-failed", intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleArchitect}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the architect's failed claim: %v", err)
	}
	var gotPhase phase.Phase
	var heldFrom *string
	if err := pool.QueryRow(ctx, "select phase, held_from from issues where key = $1", "LEGION-208").Scan(&gotPhase, &heldFrom); err != nil {
		t.Fatalf("read the root: %v", err)
	}
	if gotPhase != phase.Planning || heldFrom != nil {
		t.Fatalf("root phase = %s held from %v, want planning and not held", gotPhase, heldFrom)
	}
	died := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Planning}
	if got, want := noticeRows(t, pool), []record.OutboxPayload{died, record.ControllerNotice(died)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("notice rows = %+v, want %+v, to the issue and then to the controller", got, want)
	}
}

// A role that finished its phase stays live until its issue closes, so its claim can fail while
// another role works the phase, or while its owner's stop holds the phase. The
// architect is told in a worker-died naming the role and saying the phase is not its, and the
// issue's phase stands: nothing is held for a role that holds no phase, and the controller is not
// told of a phase that is not stalled. A lingering tree and a child that left the workflow tell
// nobody, since their claims were suspended or closed. A child's own architect's failure holds
// nothing either, even at accepting, its own phase, since claimFailed answers an architect before
// it reads the phase: it is told in a worker-died of the architect on the child, which reaches the
// architect above it, and that architect takes the child's notices until the daemon starts the
// child's architect again (TestASubArchitectsFailedClaimTellsTheArchitectAboveIt).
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

// A lingering tree holds its members where they stood (TestNoFactMovesAMemberOfALingeringTree), so a
// phase worker's failed claim there holds nothing and tells neither the architect nor the
// controller. The tree architect's own failed claim holds no phase either, and is still told to the
// issue's topic, lingering or not. It is not told to the controller: a lingering root is done, and
// the controller's skill does nothing for a failed architect whose root is done, since the tree is
// parked or closed already (#4065).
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

// projectedHold is the issue's phase and hold reason as the state view shows them.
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

// sameNotices compares two notice-row lists as slices.Equal would — an empty list equals a nil
// want — through reflect.DeepEqual, since record.Notice holds a slice and is not comparable.
func sameNotices(got, want []record.OutboxPayload) bool {
	return len(got) == 0 && len(want) == 0 || reflect.DeepEqual(got, want)
}

// noticeRows is every notice and controller notice row's payload, oldest first.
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

// The operator's retry's task names the issue's pull request, as a backward move's does, so the
// restarted worker is told the pull request it works on.
func TestARetrysTaskNamesThePullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	root := stepRoot(t, pool, phase.Implementing)
	seedAt(t, pool, root, phase.Implementing)
	run := seedStandingEntry(t, pool, root.Key, claim.RoleImplementer, record.RunEntry{Entry: 1}, engine.now())
	applyRefusingNothing(t, pool, engine, intake.RestartPhase{Issue: root.Key, Role: claim.RoleImplementer, Claim: run.Claim})
	task := startTask(t, pool, claim.RoleImplementer)
	if !strings.Contains(task, "Pull request: sjawhar/legion#42.") {
		t.Fatalf("task = %q, want it to name pull request #42", task)
	}
}

// A todo a session wrote on a held root whose tree runs is not the person's todo that releases its
// owner's stop (TestATodoOnAStoppedRootStartsItsTaskAtStepOne): the workflow reads who wrote the
// status before it reads the hold (sessionStatusWrite), and a session's lifecycle status is set
// back. The hold stays from the phase it is from, and the root keeps its generation and its counts.
// The record keeps its own status, in_progress, and takes the observation: Dispatch shown at todo,
// at the event's sequence. Legion writes no status of a phase the issue works: it writes its own
// status back over the todo, in a set-back that names the todo and its sequence
// (record.ReassertStatusWrite). No worker is started, so no worker is told anything. A session that
// holds a claim in the tree, the tree's architect here, is an agent, and nobody is told; a session
// that holds none, from outside the tree, has the tree's architect told, in a status-reasserted
// notice.
func TestASessionsTodoOnAHeldRootKeepsTheHold(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	for _, tc := range []struct {
		name string
		// session is the session that writes the todo, and claims says it holds a claim in the tree.
		session string
		claims  bool
		// told is the kind of the one notice the todo writes for the tree's architect, "" for none.
		told record.NoticeKind
	}{
		{name: "the tree's architect", session: "ses", claims: true},
		{name: "a session outside the tree", session: "ses-outsider", told: "status-reasserted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION",
				Title: "root", Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}, Generation: 3, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: "U", HandedOver: true, LastDispatchSeq: 4}, phase.Held)
			seedSlot(t, pool, record.Slot{Issue: root, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)})
			// The counts three reviews that requested changes and two tester fails leave, on the
			// root's one task (seedReturnCounts).
			counted := record.ReturnCounts{Pass: 6,
				BackwardMoves: map[string]int{"reviewing-implementing": 3, "testing-implementing": 2}}
			seedReturnCounts(t, pool, root, counted)
			if tc.claims {
				seedPhaseWorker(t, pool, root, claim.RoleArchitect, "")
			}
			notices := len(noticeRows(t, pool))

			apply("todo", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated", Status: "todo",
				Title: "root", Rank: "U", HandedOver: true, ActorSession: tc.session})

			kept := storedIssue(t, pool, root)
			if kept.Phase != phase.Held || kept.Hold == nil || *kept.Hold != (record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}) {
				t.Fatalf("the root after the session's todo stands in %s with hold %+v, want it still held from implementing for its stopped task", kept.Phase, kept.Hold)
			}
			if kept.Generation != 3 || kept.Status != "in_progress" || kept.DispatchStatus != "todo" || kept.LastDispatchSeq != 5 {
				t.Fatalf("the root after the session's todo = %#v, want generation 3, in_progress kept, Dispatch shown at todo and the event's sequence 5 recorded", kept)
			}
			want := []record.StatusWrite{record.ReassertStatusWrite("in_progress", "todo", 5)}
			if got := statusWrites(t, pool, root); !reflect.DeepEqual(got, want) {
				t.Fatalf("status writes = %+v, want the one set-back %+v", got, want)
			}
			if starts := superviseRowsOf(t, pool, root, "start"); len(starts) != 0 {
				t.Fatalf("start rows = %+v, want none: no worker starts, so none is told why", starts)
			}
			added := noticeRows(t, pool)[notices:]
			switch {
			case tc.told == "" && len(added) != 0:
				t.Fatalf("the todo wrote notices %+v, want none", added)
			case tc.told != "":
				if len(added) != 1 {
					t.Fatalf("the todo wrote notices %+v, want one %s for the architect", added, tc.told)
				}
				if notice, ok := added[0].(record.Notice); !ok || notice.Kind != tc.told || notice.Role != claim.RoleArchitect {
					t.Fatalf("the todo's notice = %+v, want a %s for the architect", added[0], tc.told)
				}
				// The notice reaches the architect that owns the issue its row names: the root's.
				if onRoot := noticesOf(t, pool, root, tc.told); len(onRoot) != 1 {
					t.Fatalf("the %s notices on %s's rows = %+v, want the one the todo wrote", tc.told, root, onRoot)
				}
			}
			if got := returnCountsOf(t, pool, root); !reflect.DeepEqual(got, counted) {
				t.Fatalf("the counts after the session's todo = %+v, want the %+v the hold left", got, counted)
			}
		})
	}
}

// storedIssue is the record of key.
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

// slotCount is how many admission slots issue holds.
func slotCount(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	var got int
	if err := pool.QueryRow(t.Context(), "select count(*) from slots where issue = $1", issue).Scan(&got); err != nil {
		t.Fatalf("count the slots of %s: %v", issue, err)
	}
	return got
}

// R2: an architect's claim failing holds nothing and writes no held notice, at admitted as at
// accepting. Both phases are the architect's own (its admission, and the owner's acceptance on
// today's line, recordtest.LineRole), and claimFailed answers an architect before it asks which
// role works the phase: a tree's own architect is told in a
// worker-died, and a child's own architect's failure, at accepting as anywhere, is told only in a
// worker-died of the architect on the child, which reaches the architect above it, with no
// controller copy (TestASubArchitectsFailedClaimTellsTheArchitectAboveIt). Nothing here reaches
// HeldNotice, which is why no hold is ever recorded from either phase.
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
			// The second failure finds the start the first queued still queued, and its notice says
			// how to stop the owner as the first's does.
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
