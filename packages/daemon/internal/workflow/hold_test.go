package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
			name: "the tester while the implementer's phase is held",
			root: record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"},
			child: record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing},
				Generation: 1, Status: "in_progress", Rank: "V"},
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

const fixtureDispatchParent claim.Token = "legion-legion-legion-1-architect"
const fixtureEscalationID = "0b6f3c1e-4a2d-4f8b-9c7e-1d2a3b4c5d6e"

func heldAndParentNotices(t *testing.T, pool *pgxpool.Pool, parent claim.Token) []record.OutboxPayload {
	t.Helper()
	var held []record.OutboxPayload
	var parentCount int
	for _, payload := range noticeRows(t, pool) {
		if notice, ok := payload.(record.Notice); ok && notice.Kind == record.ParentEscalationNotice {
			if notice.Claim != parent {
				t.Fatalf("escalation addressed %s, want %s", notice.Claim, parent)
			}
			parentCount++
			continue
		}
		held = append(held, payload)
	}
	if parentCount != 1 {
		t.Fatalf("found %d addressed parent notices, want one", parentCount)
	}
	return held
}

func TestAnEscalationLeavesItsHoldUntilTheArchitectRetries(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Held, Hold: &record.Hold{From: phase.Planning}, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Held)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "architect", "escalate", intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.EscalateDecision,
		To: intake.EscalationParent, RequestID: fixtureEscalationID, Parent: intake.EscalationCustody{Claim: fixtureDispatchParent}}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("escalate: %v", err)
	}
	if got, reason := projectedHold(t, pool, "LEGION-208"); got != phase.Held || reason != "escalated" {
		t.Fatalf("after the escalation the state reads phase %s hold reason %q, want held and escalated", got, reason)
	}
	escalated := record.Notice{Kind: "held", Phase: phase.Planning, Reason: "escalated"}
	if got, want := heldAndParentNotices(t, pool, fixtureDispatchParent), []record.OutboxPayload{escalated}; !sameNoticesExceptSummary(got, want) {
		t.Fatalf("notice rows = %+v, want only %+v to the issue", got, want)
	}
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "architect", "retry", intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got, reason := projectedHold(t, pool, "LEGION-208"); got != phase.Planning || reason != "" {
		t.Fatalf("after the retry the state reads phase %s hold reason %q, want planning and none", got, reason)
	}
}

func TestAnEscalationCarriesTheArchitectsReason(t *testing.T) {
	t.Parallel()
	const said = "the tester has failed twice on the same flake; a person should look at the runner"
	for _, tc := range []struct {
		name   string
		reason string
	}{
		{name: "the architect names a reason", reason: said},
		{name: "the architect names none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Held, Hold: &record.Hold{From: phase.Testing}, Generation: 1, Status: "testing", Rank: "U"}, phase.Held)
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "architect", "escalate",
				intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.EscalateDecision, To: intake.EscalationParent,
					RequestID: fixtureEscalationID, Parent: intake.EscalationCustody{Claim: fixtureDispatchParent}, Reason: tc.reason},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("escalate: %v", err)
			}
			escalated := record.Notice{Kind: "held", Phase: phase.Testing, Reason: "escalated", Escalation: tc.reason}
			if got, want := heldAndParentNotices(t, pool, fixtureDispatchParent), []record.OutboxPayload{escalated}; !sameNoticesExceptSummary(got, want) {
				t.Fatalf("notice rows = %+v, want %+v with the architect's words and no controller copy", got, want)
			}
			var keys []string
			if err := pool.QueryRow(t.Context(), `select array(select jsonb_object_keys(payload))
				from outbox where kind = $1 and payload->>'kind' = 'held'`, string(record.OutboxKindNotice)).Scan(&keys); err != nil {
				t.Fatalf("read the held notice's keys: %v", err)
			}
			if slices.Contains(keys, "escalation") != (tc.reason != "") {
				t.Fatalf("the held notice's keys = %v, want the escalation key only where the architect named a reason", keys)
			}
		})
	}
}

func TestAClosedRootEndsItsHoldAndItsEscalation(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Held, Hold: &record.Hold{From: phase.Planning}, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Held)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "architect", "escalate", intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.EscalateDecision,
		To: intake.EscalationParent, RequestID: fixtureEscalationID, Parent: intake.EscalationCustody{Claim: fixtureDispatchParent}}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("escalate: %v", err)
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

func TestAnEscalatedChildOfAClosedTreeKeepsItsHoldButShowsNoEscalation(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	root, from := "LEGION-208", phase.Implementing
	seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Held, Hold: &record.Hold{From: from}, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}, phase.Held)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "architect", "escalate", intake.RetryOrEscalate{Issue: "LEGION-209", Decision: intake.EscalateDecision,
		To: intake.EscalationParent, RequestID: fixtureEscalationID, Parent: intake.EscalationCustody{Claim: "legion-legion-legion-208-architect"}}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("escalate the child: %v", err)
	}
	if got, reason := projectedHold(t, pool, "LEGION-209"); got != phase.Held || reason != "escalated" {
		t.Fatalf("in a running tree the state reads the child's phase %s hold reason %q, want held and escalated", got, reason)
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
	if heldFrom != string(from) || holdReason != "escalated" {
		t.Fatalf("the child's record holds it from %q for %q, want from %s for escalated", heldFrom, holdReason, from)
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

func TestARetryInALingeringTreeKeepsTheHoldAndItsReason(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	root, until := "LEGION-208", time.Date(2026, 9, 26, 13, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until}, phase.Done)
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Held,
		Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}, Generation: 1, Status: "in_progress", Rank: "V"}, phase.Held)

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "architect", "retry", intake.RetryOrEscalate{Issue: "LEGION-209", Decision: intake.RetryDecision}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	var gotPhase phase.Phase
	var heldFrom, holdReason *string
	var starts int
	if err := pool.QueryRow(ctx, `select phase, held_from, hold_reason,
		(select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'start' and coalesce(payload->>'task', '') <> '')
		from issues where key = $1`, "LEGION-209").Scan(&gotPhase, &heldFrom, &holdReason, &starts); err != nil {
		t.Fatalf("read the child: %v", err)
	}
	if gotPhase != phase.Held || heldFrom == nil || *heldFrom != string(phase.Implementing) || holdReason == nil || *holdReason != string(record.HoldEscalated) || starts != 0 {
		t.Fatalf("after the retry the child is in %s held from %v for %v with %d starts; want held from implementing, escalated, and no start", gotPhase, heldFrom, holdReason, starts)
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

func sameNoticesExceptSummary(got, want []record.OutboxPayload) bool {
	if len(got) != len(want) {
		return false
	}
	withoutSummary := func(payload record.OutboxPayload) record.OutboxPayload {
		switch notice := payload.(type) {
		case record.Notice:
			notice.Summary = ""
			return notice
		case record.ControllerNotice:
			notice.Summary = ""
			return notice
		default:
			return payload
		}
	}
	for i := range got {
		if !reflect.DeepEqual(withoutSummary(got[i]), withoutSummary(want[i])) {
			return false
		}
	}
	return true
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

func TestATodoOnAHeldRootReleasesTheHold(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	const reason = "Reason: the issue was set to todo while its phase was held."
	for _, tc := range []struct {
		name string
		own  bool
	}{
		{name: "a person's move in the Dispatch dashboard"},
		{name: "the daemon's own write", own: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			var logged bytes.Buffer
			engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
			apply := applyFacts(t, pool, engine)
			seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION",
				Title: "root", Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing}, Generation: 3, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: "U", HandedOver: true, LastDispatchSeq: 4}, phase.Held)
			seedSlot(t, pool, record.Slot{Issue: root, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)})
			counted := record.ReturnCounts{Pass: 6,
				BackwardMoves: map[string]int{"reviewing-implementing": 3, "testing-implementing": 2}}
			seedReturnCounts(t, pool, root, counted)
			todo := func(seq int64, own bool) intake.DispatchIssue {
				fact := intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: "todo",
					Title: "root", Rank: "U", HandedOver: true, DaemonActor: own}
				if own {
					fact.StatusMoveSeq = seq
				}
				return fact
			}

			apply("todo", todo(5, tc.own))

			released := storedIssue(t, pool, root)
			if released.Phase != phase.Implementing || released.Hold != nil || released.Generation != 3 {
				t.Fatalf("the root after the todo = %#v, want it back in implementing, its hold cleared and its generation 3", released)
			}
			if released.Status != "in_progress" || released.DispatchStatus != "todo" || released.LastDispatchSeq != 5 {
				t.Fatalf("the root after the todo = %#v, want in_progress kept, Dispatch shown at todo and the event's sequence 5 recorded", released)
			}
			want := record.OrdinaryStatusWrite("in_progress", "todo", "")
			if got := statusWrites(t, pool, root); len(got) != 1 || got[0] != want {
				t.Fatalf("status writes = %+v, want the one %+v: the status of the phase the issue ends in", got, want)
			}
			starts := superviseRowsOf(t, pool, root, "start")
			if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].Phase != phase.Implementing || !strings.Contains(starts[0].Task, reason) {
				t.Fatalf("start rows = %+v, want one implementer start of implementing whose task carries %q", starts, reason)
			}
			if got := returnCountsOf(t, pool, root); !reflect.DeepEqual(got, counted) {
				t.Fatalf("the implementer's counts after the release = %+v, want the %+v the hold left", got, counted)
			}
			if got := slotCount(t, pool, root); got != 1 {
				t.Fatalf("%s holds %d slots, want the one it held while it was held", root, got)
			}
			if line := logged.String(); !strings.Contains(line, "workflow: a held phase is released") ||
				!strings.Contains(line, "the issue was set to todo while its phase was held") {
				t.Fatalf("the log of the release = %q, want the released line naming the daemon's own reason", line)
			}

			heldByFailure(t, pool, engine, root, claim.RoleImplementer, "")
			if held := storedIssue(t, pool, root); held.Phase != phase.Held || held.Hold == nil || held.Hold.From != phase.Implementing {
				t.Fatalf("the root after its worker failed again = %#v, want it held from implementing", held)
			}

			apply("todo-again", todo(6, true))

			again := storedIssue(t, pool, root)
			if again.Phase != phase.Implementing || again.Hold != nil || again.Generation != 3 || again.LastDispatchSeq != 6 {
				t.Fatalf("the root after the second todo = %#v, want it back in implementing at generation 3, its hold cleared, the second event recorded", again)
			}
			if got := statusWrites(t, pool, root); len(got) != 2 || got[1] != want {
				t.Fatalf("status writes after the second release = %+v, want a second %+v", got, want)
			}
			if got := startTask(t, pool, claim.RoleImplementer); !strings.Contains(got, reason) {
				t.Fatalf("the implementer the second release started is told %q, want the daemon's own reason %q", got, reason)
			}
			if got := returnCountsOf(t, pool, root); !reflect.DeepEqual(got, counted) {
				t.Fatalf("the implementer's counts after the second release = %+v, want the %+v the hold left", got, counted)
			}
		})
	}

	t.Run("a hold from reviewing whose round is decided", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		apply := applyFacts(t, pool, engine)
		seedReview(t, pool, "green")
		apply("merge-state", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
		complete(t, pool, engine, "reviewer-completed", intake.HandoffComplete{Generation: 1, Issue: root, Role: claim.RoleReviewer, Claim: reviewClaim,
			Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1})
		heldByFailure(t, pool, engine, root, claim.RoleReviewer, "")
		apply("approved", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "approved", CommitID: headOne, Author: testReviewApp, Body: "the review", Submitted: reviewerSubmitted(headOne)})
		if held := storedIssue(t, pool, root); held.Phase != phase.Held || held.Hold == nil || held.Hold.From != phase.Reviewing {
			t.Fatalf("the root after the review = %#v, want it still held from reviewing: a held round decides nothing", held)
		}

		apply("todo", intake.DispatchIssue{Key: root, ResolvedRepo: "sjawhar/legion", Seq: 5, Type: "issue.updated", Status: "todo",
			Title: "root", Rank: "U", HandedOver: true})

		released := storedIssue(t, pool, root)
		if released.Phase != phase.Accepting || released.Hold != nil || released.DispatchStatus != "todo" {
			t.Fatalf("the root after the todo = %#v, want the round to have settled it into accepting, its hold cleared and the todo recorded", released)
		}
		want := []record.StatusWrite{record.OrdinaryStatusWrite("needs_review", "todo", "")}
		if got := statusWrites(t, pool, root); !reflect.DeepEqual(got, want) {
			t.Fatalf("status writes = %+v, want the one %+v: the status of the phase the issue ends in", got, want)
		}
	})
}

func TestASessionsTodoOnAHeldRootKeepsTheHold(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	for _, tc := range []struct {
		name    string
		session string
		claims  bool
		told    record.NoticeKind
	}{
		{name: "the tree's architect", session: "ses", claims: true},
		{name: "a session outside the tree", session: "ses-outsider", told: "status-reasserted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION",
				Title: "root", Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing}, Generation: 3, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: "U", HandedOver: true, LastDispatchSeq: 4}, phase.Held)
			seedSlot(t, pool, record.Slot{Issue: root, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)})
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
			if kept.Phase != phase.Held || kept.Hold == nil || *kept.Hold != (record.Hold{From: phase.Implementing}) {
				t.Fatalf("the root after the session's todo stands in %s with hold %+v, want it still held from implementing", kept.Phase, kept.Hold)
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

func TestATodoOnARootWithAHoldNoPlanMadeKeepsTheCountsUntilAReviewRoundSettles(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	before := record.ReturnCounts{Pass: 4, BackwardMoves: map[string]int{"reviewing-implementing": 3}}
	raised := record.ReturnCounts{Pass: 5, BackwardMoves: map[string]int{"reviewing-implementing": 4}}
	changesRequested := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11, State: "changes_requested", CommitID: headOne,
		Author: testReviewApp, Body: "Name the rollback path.", Submitted: reviewerSubmitted(headOne)}
	todo := intake.DispatchIssue{Key: root, ResolvedRepo: "sjawhar/legion", Seq: 5, Type: "issue.updated", Status: "todo",
		Title: "root", Rank: "U", HandedOver: true}
	wantHold := &record.Hold{From: phase.Reviewing, Since: new(time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC))}
	heldFromReviewing := func(t *testing.T) (*pgxpool.Pool, func(string, intake.Fact) intake.Result, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		apply := applyFacts(t, pool, engine)
		seedReview(t, pool, "green")
		seedSlot(t, pool, record.Slot{Issue: root, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)})
		seedPhase(t, pool, record.PhaseRow{Issue: root, Role: claim.RoleImplementer, Claim: "implement-claim"})
		seedReturnCounts(t, pool, root, before)
		heldByFailure(t, pool, engine, root, claim.RoleReviewer, "")
		held := storedIssue(t, pool, root)
		if held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, wantHold) {
			t.Fatalf("the root after its reviewer failed stands in %s with hold %+v, want held with %+v", held.Phase, held.Hold, wantHold)
		}
		if got := returnCountsOf(t, pool, root); !reflect.DeepEqual(got, before) {
			t.Fatalf("the counts before the todo = %+v, want the %+v seeded", got, before)
		}
		if got := slotCount(t, pool, root); got != 1 {
			t.Fatalf("%s holds %d slots before the todo, want 1", root, got)
		}
		return pool, apply, held
	}

	t.Run("the review that requests changes comes after the todo", func(t *testing.T) {
		pool, apply, held := heldFromReviewing(t)

		apply("todo", todo)

		released := storedIssue(t, pool, root)
		if released.Phase != phase.Reviewing || released.Hold != nil || released.Generation != held.Generation {
			t.Fatalf("the root after the todo stands in %s with hold %+v at generation %d, want reviewing, no hold and generation %d",
				released.Phase, released.Hold, released.Generation, held.Generation)
		}
		if got := slotCount(t, pool, root); got != 1 {
			t.Fatalf("%s holds %d slots after the todo, want the 1 it held", root, got)
		}
		if got := returnCountsOf(t, pool, root); !reflect.DeepEqual(got, before) {
			t.Fatalf("the counts after the todo = %+v, want the %+v the hold left", got, before)
		}

		apply("changes-requested", changesRequested)

		if moved := storedIssue(t, pool, root); moved.Phase != phase.Implementing || moved.Generation != held.Generation {
			t.Fatalf("the root after the request for changes stands in %s at generation %d, want implementing at generation %d", moved.Phase, moved.Generation, held.Generation)
		}
		if got := returnCountsOf(t, pool, root); !reflect.DeepEqual(got, raised) {
			t.Fatalf("the counts after the round settled = %+v, want %+v", got, raised)
		}
	})

	t.Run("the review that requests changes comes while the root is held, and the todo settles it", func(t *testing.T) {
		pool, apply, held := heldFromReviewing(t)

		apply("changes-requested", changesRequested)

		if still := storedIssue(t, pool, root); still.Phase != phase.Held || !reflect.DeepEqual(still.Hold, wantHold) {
			t.Fatalf("the root after the request for changes stands in %s with hold %+v, want held with %+v: a held round decides nothing", still.Phase, still.Hold, wantHold)
		}
		if decision := reviewerDecision(t, pool); decision == nil || decision.State != "changes_requested" {
			t.Fatalf("the reviewer's decision after the request for changes = %+v, want changes_requested recorded on the held round", decision)
		}
		if got := returnCountsOf(t, pool, root); !reflect.DeepEqual(got, before) {
			t.Fatalf("the counts after the request for changes, before the todo = %+v, want the %+v the hold left: the round has not settled", got, before)
		}

		apply("todo", todo)

		moved := storedIssue(t, pool, root)
		if moved.Phase != phase.Implementing || moved.Hold != nil || moved.Generation != held.Generation {
			t.Fatalf("the root after the todo stands in %s with hold %+v at generation %d, want implementing, no hold and generation %d",
				moved.Phase, moved.Hold, moved.Generation, held.Generation)
		}
		if got := slotCount(t, pool, root); got != 1 {
			t.Fatalf("%s holds %d slots after the todo, want the 1 it held", root, got)
		}
		if got := returnCountsOf(t, pool, root); !reflect.DeepEqual(got, raised) {
			t.Fatalf("the counts after the todo settled the round = %+v, want %+v", got, raised)
		}
		want := []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "needs_review", ""), record.OrdinaryStatusWrite("in_progress", "todo", "")}
		if got := statusWrites(t, pool, root); !reflect.DeepEqual(got, want) {
			t.Fatalf("status writes = %+v, want the move's %+v and the release's %+v, the status of the phase the root ends in over the todo", got, want[0], want[1])
		}
	})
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
			want: []record.OutboxPayload{record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Admitted,
				Failure: &record.NoticeFailure{Cause: "died", Detail: "the launch failed"}}},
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
				failure := intake.ClaimFailed{Issue: tc.key, Role: claim.RoleArchitect}
				if !tc.child {
					failure.Cause, failure.Reason = supervise.CauseDied, "the launch failed"
				}
				if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "supervise", "architect-failed-"+strconv.Itoa(n), failure,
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
