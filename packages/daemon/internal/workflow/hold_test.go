package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestAFinishedRolesFailedClaimTellsNobodyAndHoldsNothing(t *testing.T) {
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
		logged    bool
	}{
		{
			name:  "the planner while the implementer works",
			root:  record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"},
			child: record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"},
			role:  claim.RolePlanner, wantPhase: phase.Implementing,
			logged: true,
		},
		{
			name:  "the tester while the issue is merging",
			root:  record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"},
			child: record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "V"},
			role:  claim.RoleTester, wantPhase: phase.Merging,
			logged: true,
		},
		{
			name: "the tester while the owner's stop holds the implementer's phase",
			root: record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"},
			child: record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Held,
				Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}, Generation: 1, Status: "in_progress", Rank: "V"},
			role: claim.RoleTester, wantPhase: phase.Held,
			logged: true,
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
				ChildArchitectFailure: &record.ChildArchitectFailure{Generation: 1, Launch: 1}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			seedAt(t, pool, tc.root, tc.root.Phase)
			seedAt(t, pool, tc.child, tc.child.Phase)
			failed := intake.ClaimFailed{Issue: tc.child.Key, Role: tc.role, Reason: "the budget ran out", PodEnd: "the pod was evicted"}
			if tc.role == claim.RoleArchitect {
				seedIssuesArchitect(t, pool, tc.child.Key, supervise.StateFailed)
				failed.Launch = 1
			}
			before := noticeRows(t, pool)
			wantNotices := append(before, tc.want...)

			var log bytes.Buffer
			engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&log, nil)))
			if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "supervise", "finished-role-failed", failed, engine, admissionStub{}); err != nil {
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
			got := noticeRows(t, pool)
			if tc.role == claim.RoleArchitect && len(got) >= len(before) {
				retry := checkChildArchitectRetryNotice(t, tc.child.Key, got[len(before):])
				got = append(got[:len(before)], retry...)
			}
			if !sameNotices(got, wantNotices) {
				t.Fatalf("notice rows after the failed claim = %+v, want %+v", got, wantNotices)
			}
			line := failedClaimHeldNothing + `" issue=LEGION-209 tree=LEGION-208 role=` + string(tc.role)
			if got := strings.Contains(log.String(), line); got != tc.logged {
				t.Fatalf("the log names the failure of a claim that held nothing: %t, want %t:\n%s", got, tc.logged, log.String())
			}
			if tc.logged && (!strings.Contains(log.String(), `reason="the budget ran out"`) || !strings.Contains(log.String(), `pod_end="the pod was evicted"`)) {
				t.Fatalf("the log lacks why the claim failed:\n%s", log.String())
			}
		})
	}
}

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
		name   string
		key    string
		at     phase.Phase
		child  bool
		events []string
		want   []record.OutboxPayload
	}{
		{
			name: "the tree's architect while its root stands at admitted", key: root, at: phase.Admitted,
			want: []record.OutboxPayload{
				record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Admitted},
			},
		},
		{
			name: "a child's sub-architect while the child is in accepting", key: "LEGION-209", at: phase.Accepting, child: true,
			want: []record.OutboxPayload{record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Accepting,
				ChildArchitectFailure: &record.ChildArchitectFailure{Generation: 1, Launch: 1}}},
		},
		{
			name: "a replay of the child's failure while its retry is queued", key: "LEGION-209", at: phase.Accepting, child: true,
			events: []string{"architect-failed", "architect-failed", "architect-failed-again"},
			want: []record.OutboxPayload{
				record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Accepting,
					ChildArchitectFailure: &record.ChildArchitectFailure{Generation: 1, Launch: 1}},
				record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Accepting,
					ChildArchitectFailure: &record.ChildArchitectFailure{Generation: 1, Launch: 1}},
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
			failed := intake.ClaimFailed{Issue: tc.key, Role: claim.RoleArchitect}
			if tc.child {
				parent := root
				seedAt(t, pool, record.Issue{Key: tc.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
					Parent: &parent, Project: "LEGION", Title: "child", Phase: tc.at, Generation: 1, Status: "needs_review", Rank: "V"}, tc.at)
				seedIssuesArchitect(t, pool, tc.key, supervise.StateFailed)
				failed.Launch = 1
			}

			events := tc.events
			if len(events) == 0 {
				events = []string{"architect-failed"}
			}
			for _, event := range events {
				if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "supervise", event, failed,
					testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
					t.Fatalf("ApplyFact the architect's failed claim from %s: %v", event, err)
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
			got := noticeRows(t, pool)
			if tc.child {
				starts := architectStartsOf(t, pool, tc.key)
				if len(starts) != 1 || starts[0].RetryFailedLaunch == nil || *starts[0].RetryFailedLaunch != 1 {
					t.Fatalf("the child's failed architect queued starts %+v, want one retry of launch 1", starts)
				}
				for i := range got {
					got[i] = checkChildArchitectRetryNotice(t, tc.key, got[i:i+1])[0]
				}
			}
			if !sameNotices(got, tc.want) {
				t.Fatalf("notice rows = %+v, want %+v: no held notice is written for an architect", got, tc.want)
			}
		})
	}
}

func checkChildArchitectRetryNotice(t *testing.T, child string, notices []record.OutboxPayload) []record.OutboxPayload {
	t.Helper()
	if len(notices) != 1 {
		t.Fatalf("the child's failure queued %d notices, want one", len(notices))
	}
	notice, ok := notices[0].(record.Notice)
	if !ok || notice.Kind != "worker-died" || notice.Role != claim.RoleArchitect || notice.ChildArchitectFailure == nil ||
		!strings.Contains(notice.Reason, "move "+child+" to Backlog") || strings.Contains(strings.ToLower(notice.Reason), "phase start") {
		t.Fatalf("notice %+v, want the identified failure of %s's architect and the managing architect's Backlog direction", notices[0], child)
	}
	notice.Reason = ""
	return []record.OutboxPayload{notice}
}
