package workflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type admissionStub struct{}

func (admissionStub) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func TestOwnerDesignCompletionStartsPlanningWithoutAnApprovalRequirement(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedGatedTree(t, pool)
	engine := testEngine(config.DesignGateOff, nil)

	startUnblockedChildren(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Admitted {
		t.Fatalf("phase before design completion = %s, want admitted", got)
	}
	giveDesign(t, applyFactsRaw(t, pool, engine), gatedRoot, 1)
	startUnblockedChildren(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
		t.Fatalf("phase after design completion = %s, want planning", got)
	}
	if got := startsIn(t, pool, gatedRoot, claim.RolePlanner, phase.Planning); len(got) != 1 {
		t.Fatalf("planner starts = %+v, want one", got)
	}
	if got := gatesOf(t, pool, gatedRoot); len(got) != 0 {
		t.Fatalf("design completion wrote legacy gate rows: %+v", got)
	}
	assertOutboxCount(t, pool, "gate_seed", 0)
}

// A released child records its own work start before the waiting line starts its planner.
func TestReleasedChildStartsPlanningAfterItsOwnDesignCompletion(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	seedTreeLifecycle(t, pool, "LEGION-208")

	engine := testEngine(config.DesignGateRootIssues, nil)
	if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "dispatch", "child-todo", intake.DispatchIssue{
		Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 1, Type: "issue.updated", Status: "todo", Title: "child", Parent: "LEGION-208", Rank: "V",
	}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact: %v", err)
	}
	prepareChildDesign(t, pool, engine, "LEGION-209")
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("child phase before design completion = %s, want admitted", got)
	}
	giveDesign(t, applyFactsRaw(t, pool, engine), "LEGION-209", 4)
	startUnblockedChildren(t, pool, engine)

	var tree, gotPhase string
	if err := pool.QueryRow(ctx, "select tree, phase from issues where key = $1", "LEGION-209").Scan(&tree, &gotPhase); err != nil {
		t.Fatalf("read child: %v", err)
	}
	if tree != "LEGION-208" || gotPhase != string(phase.Planning) {
		t.Fatalf("child tree/phase = %q/%q, want LEGION-208/planning", tree, gotPhase)
	}
	if got := startsIn(t, pool, "LEGION-209", claim.RolePlanner, phase.Planning); len(got) != 1 {
		t.Fatalf("child planner starts = %+v, want one", got)
	}
	var branchIssue string
	var generation int
	if err := pool.QueryRow(ctx, "select issue, (payload->>'generation')::int from outbox where kind = 'issue_branch'").Scan(&branchIssue, &generation); err != nil {
		t.Fatalf("read the branch row: %v", err)
	}
	if branchIssue != "LEGION-209" || generation != 4 {
		t.Fatalf("branch row = %s at generation %d, want the child's at the generation it entered, 4", branchIssue, generation)
	}
}

// A pull request GitHub reopens is the same pull request: it keeps its newest review, which
// orders every review it will have, and takes the head the reopen names - commits pushed while it
// was closed reach no synchronize, so the reopen is the only fact that carries them.
func TestAReopenedPullRequestTakesItsNewHeadAndKeepsItsReview(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{
		Issue: "LEGION-208", Repo: "acme/widgets", Number: 7, Branch: "legion/LEGION-208", HeadSHA: "old",
		HeadUpdatedAt: time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC), Failing: []string{},
		ReviewSeen: record.ReviewOrder{ID: 91, SubmittedAt: time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)},
		State:      record.PullRequestOpen,
	})
	engine := testEngine(config.DesignGateRootIssues, nil)

	if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "github", "reopened", intake.PullRequestOpened{
		Repo: "acme/widgets", Number: 7, Branch: "legion/LEGION-208", HeadSHA: "new",
		UpdatedAt: time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC), Reopened: true,
	}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact reopened: %v", err)
	}

	var head string
	var review int64
	if err := pool.QueryRow(ctx, "select head_sha, review_seen from pull_requests where issue = $1", "LEGION-208").Scan(&head, &review); err != nil {
		t.Fatalf("read the reopened pull request: %v", err)
	}
	if head != "new" {
		t.Fatalf("reopened pull request head = %q, want the head the reopen named", head)
	}
	if review != 91 {
		t.Fatalf("reopened pull request review seen = %d, want the 91 it carried", review)
	}
}

func TestApprovalOfTheDecisionsDocumentIsNotDesignApprovalEvidence(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedGatedTree(t, pool)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	issue := &dispatch.Issue{Key: gatedRoot, PrimaryArtifactID: gateDoc, VerificationArtifactID: criteriaDoc}
	for _, doc := range []string{"decisions-208", gateDoc} {
		event := stepApproval(gatedRoot, doc, 5, askSeq(7))
		event.Issue = issue
		apply("approve-"+doc, event)
		var found bool
		if err := pool.QueryRow(t.Context(), `select exists (
			select 1 from design_approvals where issue = $1 and document = $2 and version = 5
		)`, gatedRoot, doc).Scan(&found); err != nil || found != (doc == gateDoc) {
			t.Fatalf("approval evidence of %s = %t, %v; want evidence only for the spec", doc, found, err)
		}
	}
}

func TestDesignCompletionWaitsForAStandingApprovalBeforeOpening(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedGatedTree(t, pool)
	apply := applyFactsRaw(t, pool, stepsEngine(twoSteps(), nil))
	view := &dispatch.Issue{Key: gatedRoot, PrimaryArtifactID: gateDoc, VerificationArtifactID: criteriaDoc}
	review := func(id, document string, kind intake.DispatchArtifactKind, seq int64, at time.Time) {
		t.Helper()
		fact := stepApproval(gatedRoot, document, 1, record.EventMark{Seq: seq, At: at})
		fact.Issue, fact.Kind = view, kind
		if result := apply(id, fact); result.Refusal != nil || result.Unspent || result.Duplicate {
			t.Fatalf("apply %s: %+v", id, result)
		}
	}
	check := func(wantStarted, wantOpen bool) {
		t.Helper()
		var started, open bool
		err := pool.QueryRow(t.Context(), `select work_start is not null,
			exists (select 1 from design_openings where issue = $1) from issues where key = $1`, gatedRoot).Scan(&started, &open)
		if err != nil || started != wantStarted || open != wantOpen {
			t.Fatalf("design started %t, opened %t, err %v; want started %t, opened %t", started, open, err, wantStarted, wantOpen)
		}
	}
	review("spec-approved", gateDoc, intake.DispatchArtifactApproved, 7, stepClock)
	review("verification-approved", criteriaDoc, intake.DispatchArtifactApproved, 8, stepClock)
	review("spec-changes-requested", gateDoc, intake.DispatchArtifactChangesRequested, 9, stepClock.Add(-time.Minute))
	check(false, false)
	result := apply("design-completed-withdrawn", intake.DesignCompleted{Issue: gatedRoot, Generation: 1,
		Start: record.WorkStart{Claim: claim.Token(treeRoleToken(t, gatedRoot, claim.RoleArchitect)), Session: "session-architect",
			Generation: 1, At: stepClock, Summary: "Use the issue plan.", Report: `{"summary":"Use the issue plan."}`},
		Approvals: dispatch.DesignStartBasis{Spec: gateDoc, Verification: criteriaDoc, VerificationApproved: 1, VerificationApprovedAt: stepClock},
	})
	if result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("apply design completion: %+v", result)
	}
	check(true, false)
	review("late-older-spec-approval", gateDoc, intake.DispatchArtifactApproved, 6, stepClock.Add(time.Minute))
	check(true, false)
	review("spec-reapproved", gateDoc, intake.DispatchArtifactApproved, 10, stepClock.Add(-time.Minute))
	check(true, true)
}

func TestDelayedApprovalOfAWithdrawnVersionProducesNoDesignNews(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := seedAdmittedTree(t, pool, 1)
	const child, document = "LEGION-2", "artifact-child-spec"
	engine := stepsEngine(twoSteps(), nil)
	apply := applyFacts(t, pool, engine)
	ctx := t.Context()
	at := stepClock
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), testpg.Counted(pool), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, child)
		if err != nil {
			return err
		}
		return engine.designStarted(ctx, tx, *issue, dispatch.DesignStartBasis{Spec: document,
			ReviewedThrough: 12, SpecApproved: 4, SpecApprovedAt: at,
			SpecVerdicts: []dispatch.DesignReviewVerdict{{Version: 4, Approved: true, At: at}}})
	}); err != nil {
		t.Fatalf("record v4 review snapshot: %v", err)
	}
	review := func(id string, kind intake.DispatchArtifactKind, version int, mark record.EventMark) {
		t.Helper()
		fact := stepApproval(child, document, version, mark)
		fact.Kind = kind
		fact.Issue = &dispatch.Issue{Key: child, PrimaryArtifactID: document}
		if result := apply(id, fact); result.Refusal != nil || result.Unspent || result.Duplicate {
			t.Fatalf("apply %s: %+v", id, result)
		}
	}
	sequence := func(want int64) {
		t.Helper()
		var seq int64
		err := pool.QueryRow(ctx, `select approval_seq from design_approvals
			where issue = $1 and document = $2 and version = 4`, child, document).Scan(&seq)
		if err != nil || seq != want {
			t.Fatalf("approval v4 sequence = %d, %v; want %d", seq, err, want)
		}
	}
	sequence(0)
	review("approved-v4-event", intake.DispatchArtifactApproved, 4, record.EventMark{Seq: 8, At: at})
	sequence(8)
	if got := noticesOfKind(t, pool, child, "design-approved"); len(got) != 1 {
		t.Fatalf("snapshot and matching event yielded %d approval notices, want one", len(got))
	}
	if result, err := pool.Exec(ctx, `delete from outbox where issue = $1 and kind = $2`, root.Key, string(record.OutboxKindDesignChanges)); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("consume the v4 news reconcile: %v (%d rows), want one row", err, result.RowsAffected())
	}

	review("v5-withdrawn", intake.DispatchArtifactChangesRequested, 5, record.EventMark{Seq: 14, At: at.Add(-time.Minute)})
	review("late-v5-approval", intake.DispatchArtifactApproved, 5, record.EventMark{Seq: 13, At: at})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		facts, err := record.TreeNewsFacts(ctx, engine.store, tx, engine.cfg.Steps, root.Key)
		if err != nil {
			return err
		}
		if got := facts.Approvals[record.DesignStepSpec+":"+document].Version; got != 4 {
			t.Errorf("approved news version = %d, want v4 after the delayed v5 approval", got)
		}
		return nil
	})
	if got := noticesOfKind(t, pool, child, "design-approved"); len(got) != 1 {
		t.Errorf("approval notices after stale replay = %+v, want only the v4 notice", got)
	}
	var recorded bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from design_approvals
		where issue = $1 and document = $2 and version = 5)`, child, document).Scan(&recorded); err != nil || recorded {
		t.Errorf("v5 approval evidence = %t, %v; want the stale replay not recorded", recorded, err)
	}
	assertOutboxCount(t, pool, string(record.OutboxKindDesignChanges), 0)
}

func TestRestoredRootApprovalWakesAWaitingChildImplementation(t *testing.T) {
	t.Parallel()
	for _, restore := range []string{"event", "snapshot"} {
		t.Run(restore, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			root := record.Issue{Key: gatedRoot, Tree: gatedRoot, Project: "LEGION", Repo: "sjawhar/legion",
				GitHubRepo: "sjawhar/legion", DefaultBranch: "main", Title: "Root", Rank: "U",
				Phase: phase.Admitted, Generation: 1, Status: "in_progress"}
			const child = "LEGION-2"
			member := root
			member.Key, member.Parent, member.Title = child, record.ParentOf(root.Key), "Child"
			seedIssue(t, pool, root)
			seedIssue(t, pool, member)
			engine := stepsEngine(twoSteps(), nil)
			apply := applyFacts(t, pool, engine)
			now, later := engine.now(), engine.now().Add(10*time.Minute)
			applyReview := func(id, doc string, kind intake.DispatchArtifactKind, version int, seq int64) {
				t.Helper()
				fact := stepApproval(root.Key, doc, version, record.EventMark{Seq: seq, At: now})
				fact.Kind = kind
				fact.Issue = &dispatch.Issue{Key: root.Key, PrimaryArtifactID: gateDoc, VerificationArtifactID: criteriaDoc}
				if result := apply(id, fact); result.Refusal != nil || result.Unspent || result.Duplicate {
					t.Fatalf("apply %s: %+v", id, result)
				}
			}
			applyReview("verification-approved", criteriaDoc, intake.DispatchArtifactApproved, 2, 8)
			row, err := record.NewOutboxRow(child, record.SuperviseRequest{Op: "start", Tree: root.Key,
				Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1, Task: "Implement the plan."}, later)
			if err != nil {
				t.Fatal(err)
			}
			seedRecord(t, pool, func(tx pgx.Tx) error { return engine.store.Enqueue(ctx, tx, row) })
			dueAt := func(reason string, want time.Time) {
				t.Helper()
				var got time.Time
				err := pool.QueryRow(ctx, `select next_at from outbox where issue = $1 and kind = 'supervise'`, child).Scan(&got)
				if err != nil || !got.Equal(want) {
					t.Fatalf("%s: child implementation due at %s, %v; want %s", reason, got, err, want)
				}
			}
			dueAt("before approving", later)
			applyReview("v5-approved", gateDoc, intake.DispatchArtifactApproved, 5, 9)
			dueAt("first approval", now)
			applyReview("v5-withdrawn", gateDoc, intake.DispatchArtifactChangesRequested, 5, 10)
			result, err := pool.Exec(ctx, `update outbox set next_at = $1 where issue = $2 and kind = 'supervise'`, later, child)
			if err != nil || result.RowsAffected() != 1 {
				t.Fatalf("defer the child while the approval is withdrawn: %v (%d rows)", err, result.RowsAffected())
			}
			dueAt("after the child waits again", later)
			if restore == "event" {
				applyReview("v5-reapproved", gateDoc, intake.DispatchArtifactApproved, 5, 11)
			} else if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), testpg.Counted(pool), func(ctx context.Context, tx pgx.Tx) error {
				return engine.designStarted(ctx, tx, root, dispatch.DesignStartBasis{Spec: gateDoc, Verification: criteriaDoc,
					ReviewedThrough: 11, SpecApproved: 5, SpecApprovedAt: now,
					SpecVerdicts: []dispatch.DesignReviewVerdict{{Version: 5, Approved: true, At: now}}})
			}); err != nil {
				t.Fatalf("restore the approval from a snapshot: %v", err)
			}
			dueAt("re-approval of the same version", now)
		})
	}
}

func TestRestoredMiddleAncestorApprovalWakesOnlyTheCitingChild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	const root, ancestor, citing, unrelated = "LEGION-208", "LEGION-209", "LEGION-210", "LEGION-211"
	const document = "artifact-ancestor-spec"
	issue := func(key string) record.Issue {
		return record.Issue{Key: key, Tree: root, Project: "LEGION", Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion",
			DefaultBranch: "main", Title: key, Rank: "U", Phase: phase.Admitted, Generation: 1, Status: "in_progress"}
	}
	seedIssue(t, pool, issue(root))
	middle := issue(ancestor)
	middle.Parent = record.ParentOf(root)
	seedIssue(t, pool, middle)
	engine := stepsEngine(twoSteps(), nil)
	apply := applyFacts(t, pool, engine)
	now := engine.now()
	later := now.Add(10 * time.Minute)
	for _, key := range []string{citing, unrelated} {
		member := issue(key)
		member.Parent = record.ParentOf(ancestor)
		seedAt(t, pool, member, phase.Implementing)
		row, err := record.NewOutboxRow(key, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleImplementer,
			Generation: 1, Phase: phase.Implementing, PlanTask: plan.DefaultTask, Entry: 1, Task: "Implement the plan."}, later)
		if err != nil {
			t.Fatal(err)
		}
		seedRecord(t, pool, func(tx pgx.Tx) error { return engine.store.Enqueue(ctx, tx, row) })
	}
	seedNewsCitation(t, pool, citing, ancestor)
	dueAt := func(key, reason string, want time.Time) {
		t.Helper()
		var got time.Time
		err := pool.QueryRow(ctx, `select next_at from outbox where issue = $1 and kind = 'supervise'`, key).Scan(&got)
		if err != nil || !got.Equal(want) {
			t.Fatalf("%s: implementation of %s due at %s, %v; want %s", reason, key, got, err, want)
		}
	}
	review := func(id string, kind intake.DispatchArtifactKind, seq int64) {
		t.Helper()
		fact := stepApproval(ancestor, document, 5, record.EventMark{Seq: seq, At: now})
		fact.Kind = kind
		fact.Issue = &dispatch.Issue{Key: ancestor, Parent: record.ParentOf(root), PrimaryArtifactID: document}
		if result := apply(id, fact); result.Refusal != nil || result.Unspent || result.Duplicate {
			t.Fatalf("apply %s: %+v", id, result)
		}
	}
	review("approved", intake.DispatchArtifactApproved, 9)
	dueAt(citing, "first approval", now)
	dueAt(unrelated, "first approval", later)
	review("withdrawn", intake.DispatchArtifactChangesRequested, 10)
	result, err := pool.Exec(ctx, `update outbox set next_at = $1 where issue = $2 and kind = 'supervise'`, later, citing)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("defer the citing child while the approval is withdrawn: %v (%d rows)", err, result.RowsAffected())
	}
	dueAt(citing, "after the child waits again", later)
	review("re-approved", intake.DispatchArtifactApproved, 11)
	dueAt(citing, "re-approval of the same version", now)
	dueAt(unrelated, "re-approval of the same version", later)
}

func TestImplementationReachesTestingWhenHandoffAndPullRequestArriveInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, handoffFirst := range []bool{true, false} {
		name := "pull-request-first"
		if handoffFirst {
			name = "handoff-first"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			implementer := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer})
			engine := testEngine(config.DesignGateRootIssues, nil)
			handoff := func() {
				if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "api", "handoff", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, Commit: "head", HandoffRecord: "implement-1", HandoffVersion: 1, Verdict: "pass"}, completion(pool, engine, "handoff"), engine, admissionStub{}); err != nil {
					t.Fatalf("ApplyFact handoff: %v", err)
				}
			}
			pullRequest := func() {
				if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "github", "opened", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"}, engine, admissionStub{}); err != nil {
					t.Fatalf("ApplyFact pull request: %v", err)
				}
			}
			if handoffFirst {
				handoff()
				pullRequest()
			} else {
				pullRequest()
				handoff()
			}
			var gotPhase string
			if err := pool.QueryRow(ctx, "select phase from issues where key = $1", "LEGION-208").Scan(&gotPhase); err != nil {
				t.Fatalf("read issue: %v", err)
			}
			if gotPhase != string(phase.Testing) {
				t.Fatalf("issue phase = %q, want testing", gotPhase)
			}
			assertOutboxKinds(t, pool, []string{"dispatch_status", "supervise", "notice"})
		})
	}
}

func TestCapturedArtifactVersionAndApprovalFlowThroughConsume(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const issue, artifact = "CAPTURE-4", "0544d460-0931-4374-b20b-790408519edd"
	seedIssue(t, pool, record.Issue{Key: issue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: issue, Project: "CAPTURE", Title: "captured issue", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	seedGate(t, pool, record.DesignGate{Issue: issue, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: new(1)})
	before := gateState(t, pool, issue)
	engine := New(record.NewStore(), Config{Project: "CAPTURE", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Repositories: testRepositories, Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) }}, nil, testCore)

	js := testJetStream(t)
	stop := startConsume(t, js, pool, engine, nil)
	defer stop()
	for _, event := range []struct{ kind, id string }{{"version", "dispatch-25"}, {"approved", "dispatch-28"}} {
		publishCaptured(t, js, "notifications.dispatch.issue."+issue+".artifact."+event.kind, "../intake/testdata/dispatch/artifact-"+event.kind+".json")
		testwait.Eventually(t, "consume "+event.id, func() bool {
			var seen bool
			err := pool.QueryRow(t.Context(), `select exists(select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
				event.id).Scan(&seen)
			if err != nil {
				t.Fatalf("read processed event: %v", err)
			}
			return seen
		})
		if after := gateState(t, pool, issue); !reflect.DeepEqual(after, before) {
			t.Fatalf("%s changed the legacy gate: before %+v, after %+v", event.id, before, after)
		}
	}
}

// The captured review's author, `reviewer`, is not the review App, so the approval decides the round
// only because GitHub gives that account write access to the repository, which the consumer reads
// before the fact reaches the engine: the review's whole path, decode, permission read and apply,
// runs through the real consumer.
func TestCapturedApprovedReviewFlowsThroughConsumeToAccepting(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "captured review", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Reviewing)
	// The base requires no check, so the head's settlement gives no verdict, and an approval waits on none.
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head-captured", CheckedHead: "head-captured", Failing: []string{}})
	// The reviewer completed at the head the captured review approves, so a person's approval of it
	// ends the round (reviewRound).
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", HandoffCommit: "head-captured"})
	var mu sync.Mutex
	var asked []string
	writers := func(_ context.Context, review intake.PullRequestReview) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, review.Repo+" "+review.Author)
		return review.Repo == "sjawhar/legion" && review.Author == "reviewer", nil
	}
	js := testJetStream(t)
	stop := startConsume(t, js, pool, testEngine(config.DesignGateRootIssues, nil), writers)
	defer stop()
	publishCaptured(t, js, "notifications.github.sjawhar.legion.pr.42.review", "../intake/testdata/github/review.json")
	testwait.Eventually(t, "captured approval reaches accepting", func() bool {
		var gotPhase, status string
		if err := pool.QueryRow(ctx, "select phase, status from issues where key = $1", "LEGION-208").Scan(&gotPhase, &status); err != nil {
			return false
		}
		return gotPhase == string(phase.Accepting) && status == "needs_review"
	})
	// The reviewer's phase-finished and the owner-step that tells the owner its acceptance.
	assertOutboxKinds(t, pool, []string{"notice", "notice"})
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"sjawhar/legion reviewer"}; !slices.Equal(asked, want) {
		t.Fatalf("the consumer asked GitHub about %v, want %v", asked, want)
	}
}

// The architect learns what a phase produced from its phase-finished notice: the worker's own
// summary, and beside it the verdict the tester gave. Neither stands in for the other; a notice
// that carried the verdict in its summary told the architect "pass" and nothing the tester wrote.
func TestAPhaseFinishedNoticeCarriesTheWorkersSummaryAndItsVerdict(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	tester := wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester})

	engine := testEngine(config.DesignGateRootIssues, nil)
	result, err := intake.ApplyFact(ctx, countedFixturePool(pool), "api", "tester-passed", intake.HandoffComplete{
		Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester, Generation: 1, Summary: "twelve scenarios pass against the head", Verdict: "pass", HandoffRecord: "test-handoff", HandoffVersion: 1,
	}, completion(pool, engine, "tester-passed"), engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("ApplyFact tester completion = %+v, %v; want it taken", result.Refusal, err)
	}
	var payload []byte
	if err := pool.QueryRow(ctx, "select payload from outbox where kind = 'notice' and payload->>'kind' = 'phase-finished'").Scan(&payload); err != nil {
		t.Fatalf("read the phase-finished notice: %v", err)
	}
	var notice map[string]any
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode notice %s: %v", payload, err)
	}
	if notice["role"] != "tester" || notice["phase"] != "testing" || notice["summary"] != "twelve scenarios pass against the head" || notice["verdict"] != "pass" {
		t.Fatalf("phase-finished notice = %s, want the tester's summary and its verdict pass", payload)
	}
}

// A root's merge while a child runs records the merge and waits in verifying, so the close is the
// one the read after its last child's departure brings. That close lingers once: linger suspends,
// and its expiry stops, every claim the tree holds — the root architect admission started and a
// worker that never reported a handoff included, neither of which has a phase row. A redelivered
// merge changes nothing. Every expiry row names the root generation whose linger it expires, a
// child's too, which keeps the earlier generation of the run that admitted it. The project runs no
// production check, so each close comes at the read after its merge. No child of such a tree is
// left mid-run, so the expiry hands none over; the hand-over of a root a person closed is admit's
// cover (finished_root_test.go).
func TestTheCloseLingersOnceAndExpiryStopsTreeAndRemovesEveryWorkspace(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	now := time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 7, Status: "retro", Rank: "U"}, phase.Merging)
	parent := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Merging, Generation: 3, Status: "retro", Rank: "V", LastDispatchSeq: 1}, phase.Merging)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleMerger, Claim: "merger", HandoffCommit: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleImplementer, Claim: "child-implementer"})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head", Failing: []string{}})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209", HeadSHA: "head-43", Failing: []string{}})
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Repositories: testRepositories, Clock: func() time.Time { return now }}, nil, testCore)
	read := func(issue string, generation uint64) {
		t.Helper()
		if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "outbox", "read:"+issue, intake.CloseChecksRead{Issue: issue, Generation: generation, ReadAt: now.Add(time.Second),
			Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: issue}}}, engine, admissionStub{}); err != nil {
			t.Fatalf("ApplyFact the read of %s's checks: %v", issue, err)
		}
	}

	merged := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge"}
	if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "github", "merged", merged, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact merged: %v", err)
	}
	if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "github", "merged-echo", merged, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact merged echo: %v", err)
	}
	assertPhase(t, pool, phase.Verifying)
	assertOutboxCount(t, pool, "linger_close", 0)
	assertOutboxCount(t, pool, "dispatch_status", 1)

	if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "github", "child-merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the child's merge: %v", err)
	}
	read("LEGION-209", 3)
	assertPhase(t, pool, phase.Verifying)
	read("LEGION-208", 7)
	assertPhase(t, pool, phase.Done)
	var lingerUntil time.Time
	if err := pool.QueryRow(ctx, "select linger_until from issues where key = $1", "LEGION-208").Scan(&lingerUntil); err != nil {
		t.Fatalf("read linger deadline: %v", err)
	}
	if !lingerUntil.Equal(now.Add(time.Hour)) {
		t.Fatalf("LingerUntil = %s, want %s", lingerUntil, now.Add(time.Hour))
	}
	everyClaim := map[string]int{}
	for _, issue := range []string{"LEGION-208", "LEGION-209"} {
		for _, role := range claim.Roles {
			everyClaim[issue+"/"+string(role)]++
		}
	}
	// The close suspends every claim once, the merger whose READY the merge ended among them: no
	// transition suspends a worker of its own.
	suspended := superviseRequests(t, pool, "suspend")
	if !sameCounts(suspended, everyClaim) {
		t.Fatalf("linger suspended %v, want each tree claim once: %v", suspended, everyClaim)
	}
	assertOutboxCount(t, pool, "linger_close", 1)
	// Each issue wrote testing at its merge and done at its close.
	assertOutboxCount(t, pool, "dispatch_status", 4)
	if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "timer", "linger-current", intake.LingerExpired{Issue: "LEGION-208", Generation: 7}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact current linger expiry: %v", err)
	}
	if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "timer", "linger-stale", intake.LingerExpired{Issue: "LEGION-208", Generation: 6}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact stale linger expiry: %v", err)
	}
	if stopped := superviseRequests(t, pool, "tree_close"); !sameCounts(stopped, everyClaim) {
		t.Fatalf("linger expiry stopped %v, want each tree claim once: %v", stopped, everyClaim)
	}
	assertOutboxCount(t, pool, "workspace_remove", 2)
	var handedOver int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'dispatch_status' and payload->>'kind' = 'hand-over'`).Scan(&handedOver); err != nil || handedOver != 0 {
		t.Fatalf("hand-over writes = %d, %v; want none: the close waited until no child was running", handedOver, err)
	}
	assertOutboxCount(t, pool, "dispatch_status", 4)
	var other int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where (kind = 'workspace_remove' or (kind = 'supervise' and payload->>'op' = 'tree_close'))
		and payload->>'linger' is distinct from '7'`).Scan(&other); err != nil || other != 0 {
		t.Fatalf("expiry rows naming another linger than the root's generation 7 = %d, %v; want none", other, err)
	}
}

// superviseRequests counts the enqueued supervise requests of one operation by issue/role. A
// phase worker's start is one row, which carries the worker's task (StartOrOwe); a child's own
// architect's plain start (childArchitectStart) carries none.
func superviseRequests(t *testing.T, pool *pgxpool.Pool, op string) map[string]int {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select issue, payload->>'role' from outbox
		where kind = 'supervise' and payload->>'op' = $1`, op)
	if err != nil {
		t.Fatalf("read %s requests: %v", op, err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var issue, role string
		if err := rows.Scan(&issue, &role); err != nil {
			t.Fatalf("scan %s request: %v", op, err)
		}
		counts[issue+"/"+role]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s requests: %v", op, err)
	}
	return counts
}

func sameCounts(got, want map[string]int) bool {
	for key, n := range got {
		if n != want[key] {
			return false
		}
	}
	for key, n := range want {
		if n != got[key] {
			return false
		}
	}
	return true
}

// assertOutboxCount counts the rows of one kind.
func assertOutboxCount(t *testing.T, pool *pgxpool.Pool, kind string, want int) {
	t.Helper()
	var got int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1`, kind).Scan(&got); err != nil {
		t.Fatalf("count %s rows: %v", kind, err)
	}
	if got != want {
		t.Fatalf("%s rows = %d, want %d", kind, got, want)
	}
}

// Every forward row short of the close applies through intake with its status, start and notice,
// and none suspends the worker whose phase it ends: a role stays live from its first assignment
// until its issue closes. (The merge's row is the close itself, which suspends the tree:
// TestTheCloseLingersOnceAndExpiryStopsTreeAndRemovesEveryWorkspace.)
func TestRemainingForwardRowsApplyThroughIntake(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		current phase.Phase
		role    claim.Role
		setup   func(t *testing.T, pool *pgxpool.Pool)
		// fact is the fact of the row, as its route builds it over the record pool holds.
		fact       func(t *testing.T, pool *pgxpool.Pool) intake.Fact
		wantPhase  phase.Phase
		wantStatus string
		wantOutbox []string
	}{
		{
			name: "planner completion", current: phase.Planning, role: claim.RolePlanner,
			fact: func(t *testing.T, _ *pgxpool.Pool) intake.Fact {
				return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RolePlanner, Claim: wakeTokenOf(t, "LEGION-208", claim.RolePlanner), HandoffRecord: "plan", HandoffVersion: 1}
			},
			wantPhase: phase.Implementing, wantStatus: "in_progress", wantOutbox: []string{"supervise", "notice"},
		},
		{
			name: "tester pass", current: phase.Testing, role: claim.RoleTester,
			fact: func(t *testing.T, _ *pgxpool.Pool) intake.Fact {
				return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester), Verdict: "pass", HandoffRecord: "test", HandoffVersion: 1}
			},
			wantPhase: phase.Reviewing, wantStatus: "needs_review", wantOutbox: []string{"dispatch_status", "supervise", "notice"},
		},
		{
			name: "tester fail", current: phase.Testing, role: claim.RoleTester,
			fact: func(t *testing.T, _ *pgxpool.Pool) intake.Fact {
				return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester), Verdict: "fail", HandoffRecord: "test", HandoffVersion: 1}
			},
			wantPhase: phase.Implementing, wantStatus: "in_progress", wantOutbox: []string{"dispatch_status", "supervise", "notice"},
		},
		{
			name: "approved review", current: phase.Reviewing, role: claim.RoleReviewer,
			setup: func(t *testing.T, pool *pgxpool.Pool) {
				// The reviewer has completed its round, so GitHub's approval on a green head is the
				// review's second half and ends it.
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "claim", HandoffRecord: "review-1", HandoffVersion: 1})
				seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})
			},
			fact: func(*testing.T, *pgxpool.Pool) intake.Fact {
				return intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)}
			},
			// The reviewer's phase-finished and the owner-step that tells the owner its acceptance.
			wantPhase: phase.Accepting, wantStatus: "needs_review", wantOutbox: []string{"notice", "notice"},
		},
		{
			name: "retro completion", current: phase.Retro, role: claim.RoleImplementer,
			fact: func(t *testing.T, _ *pgxpool.Pool) intake.Fact {
				return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Commit: "retro"}
			},
			wantPhase: phase.Merging, wantStatus: "retro", wantOutbox: []string{"supervise", "notice"},
		},
		{
			name: "sign-off", current: phase.Accepting,
			// The root's architect signs off the run of accepting the seed opened (seedAt), which
			// its route reads (rootsSignOff).
			fact: func(t *testing.T, pool *pgxpool.Pool) intake.Fact {
				return rootsSignOff(t, pool, testEngine(config.DesignGateRootIssues, nil), "LEGION-208")
			},
			wantPhase: phase.Retro, wantStatus: "retro", wantOutbox: []string{"dispatch_status", "supervise"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "row", Phase: tc.current, Generation: 1, Status: PhaseStatus(tc.current), Rank: "U"}, tc.current)
			if tc.role != "" {
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: tc.role, Claim: "claim"})
			}
			if tc.setup != nil {
				tc.setup(t, pool)
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "fact", tc.name, tc.fact(t, pool), completion(pool, engine, tc.name), engine, admissionStub{}); err != nil {
				t.Fatalf("ApplyFact: %v", err)
			}
			var gotPhase, gotStatus string
			if err := pool.QueryRow(t.Context(), "select phase, status from issues where key = $1", "LEGION-208").Scan(&gotPhase, &gotStatus); err != nil {
				t.Fatalf("read row: %v", err)
			}
			if gotPhase != string(tc.wantPhase) || gotStatus != tc.wantStatus {
				t.Fatalf("phase/status = %q/%q, want %q/%q", gotPhase, gotStatus, tc.wantPhase, tc.wantStatus)
			}
			assertOutboxKinds(t, pool, tc.wantOutbox)
			if suspended := superviseRequests(t, pool, "suspend"); len(suspended) != 0 {
				t.Fatalf("the %s suspended %v, want no worker stopped by a phase change", tc.name, suspended)
			}
			assertStartTasksNamePhase(t, pool, tc.wantPhase)
		})
	}
}

// assertStartTasksNamePhase requires every worker start a fact enqueued to name the phase it starts:
// the implementer runs implementing and retro under one role, and the task is all that tells a
// resumed implementer which one it is in.
func assertStartTasksNamePhase(t *testing.T, pool *pgxpool.Pool, want phase.Phase) {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload->>'task' from outbox where kind = 'supervise' and payload->>'op' = 'start' and coalesce(payload->>'task', '') <> ''")
	if err != nil {
		t.Fatalf("read start requests: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var task string
		if err := rows.Scan(&task); err != nil {
			t.Fatalf("scan start task: %v", err)
		}
		if !strings.Contains(task, "Phase: "+string(want)+".") {
			t.Fatalf("start task %q does not name phase %s", task, want)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate start requests: %v", err)
	}
}

// Every backward edge applies through intake, and the worker that asked for it is not stopped: its
// assignment ends with the move, and the start of the phase it moved to delivers the next one.
// Every move a backward row serves applies, and counts the implementer one pass, as every move
// back to an earlier phase does; the review rounds stand, since no review requested changes. A
// move onto accepting starts no worker: the architect that owns the issue, whose phase it is, is
// already live.
func TestEveryBackwardEdgeAppliesThroughIntake(t *testing.T) {
	t.Parallel()
	for _, from := range []phase.Phase{phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging} {
		for _, to := range requiredBackwardTargets(phase.Order, from) {
			t.Run(string(from)+"-to-"+string(to), func(t *testing.T) {
				pool := migratedPool(t)
				role := recordtest.LineRole(from)
				seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "backward", Phase: from, Generation: 1, Status: "in_progress", Rank: "U"}, from)
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: "claim"})
				engine := testEngine(config.DesignGateRootIssues, nil)
				move := intake.BackwardMove{Issue: "LEGION-208", Requester: role, To: to, Reason: "correct"}
				if role == claim.RoleArchitect {
					move = rootsMoveBack(t, pool, engine, "LEGION-208", to, "correct")
				}
				if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", string(from)+"-"+string(to), move, engine, admissionStub{}); err != nil {
					t.Fatalf("ApplyFact backward: %v", err)
				}
				if got, pass := issuePhase(t, pool), implementerPass(t, pool); got != to || pass != 1 {
					t.Fatalf("phase = %q, pass %d; want %q and one pass", got, pass, to)
				}
				if suspended := superviseRequests(t, pool, "suspend"); len(suspended) != 0 {
					t.Fatalf("the move back from %s to %s suspended %v, want the requesting %s left running", from, to, suspended, role)
				}
				started := superviseRequests(t, pool, "start")
				if recordtest.LineRole(to) == claim.RoleArchitect {
					if len(started) != 0 {
						t.Fatalf("the move back to %s started %v, want nobody started for the architect's phase", to, started)
					}
					return
				}
				if started["LEGION-208/"+string(recordtest.LineRole(to))] != 1 {
					t.Fatalf("the move back to %s started %v, want its %s started once", to, started, recordtest.LineRole(to))
				}
			})
		}
	}
}

// A move back into planning writes planning's own status, in_progress, over the one the issue
// stood at: every row writes its target phase's (PhaseStatus), so Dispatch stops showing
// needs_review while Legion plans the issue again (dispatch://INFRA-714/spec R4). The queued
// write carries the status the record held as the status it was observed at, so a person's move
// since is not written over.
func TestAMoveBackIntoPlanningWritesInProgress(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "backward", Phase: phase.Reviewing, Generation: 1, Status: PhaseStatus(phase.Reviewing), Rank: "U"}, phase.Reviewing)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim"})
	if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", "reviewing-planning", intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleReviewer, To: phase.Planning, Reason: "the plan is wrong"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact backward: %v", err)
	}
	var gotPhase, gotStatus string
	if err := pool.QueryRow(t.Context(), "select phase, status from issues where key = $1", "LEGION-208").Scan(&gotPhase, &gotStatus); err != nil {
		t.Fatalf("read the row: %v", err)
	}
	if gotPhase != string(phase.Planning) || gotStatus != "in_progress" {
		t.Fatalf("phase/status = %q/%q, want planning/in_progress", gotPhase, gotStatus)
	}
	var status, observed string
	if err := pool.QueryRow(t.Context(), "select payload->>'status', payload->>'observedStatus' from outbox where kind = $1", string(record.OutboxKindDispatchStatus)).Scan(&status, &observed); err != nil {
		t.Fatalf("read the status write the move queued: %v", err)
	}
	if status != "in_progress" || observed != "needs_review" {
		t.Fatalf("the queued write sets %q over %q, want in_progress over needs_review", status, observed)
	}
}

// A backward move no backward row serves is refused, and nothing moves or is counted: to the
// phase the issue is already in, save step with an earlier step at step, or a later one; by a role that does not run the phase, the
// implementer's from accepting among them; or to no phase at all, which the row lookup would
// otherwise take to match any row.
func TestABackwardMoveNoRowServesIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		from      phase.Phase
		requester claim.Role
		to        phase.Phase
	}{
		{"accepting by the implementer", phase.Accepting, claim.RoleImplementer, phase.Implementing},
		{"implementing to implementing", phase.Implementing, claim.RoleImplementer, phase.Implementing},
		{"testing to a later phase", phase.Testing, claim.RoleTester, phase.Reviewing},
		{"by a role that does not run the phase", phase.Testing, claim.RoleReviewer, phase.Implementing},
		{"to no phase", phase.Testing, claim.RoleTester, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "backward", Phase: tc.from, Generation: 1, Status: PhaseStatus(tc.from), Rank: "U"}, tc.from)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", "backward", intake.BackwardMove{Issue: "LEGION-208", Requester: tc.requester, To: tc.to, Reason: "probe"}, testEngine(config.DesignGateRootIssues, nil), admissionStub{})
			if err != nil || refusalCode(result) != "BACKWARD_REFUSED" {
				t.Fatalf("the move = %+v, %v; want BACKWARD_REFUSED", result.Refusal, err)
			}
			if got, pass := issuePhase(t, pool), implementerPass(t, pool); got != tc.from || pass != 0 {
				t.Fatalf("phase = %q, pass %d; want %q and no pass", got, pass, tc.from)
			}
			assertOutboxKinds(t, pool, []string{})
		})
	}
}

func seedIssue(t *testing.T, pool *pgxpool.Pool, issue record.Issue) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin seed transaction: %v", err)
	}
	defer tx.Rollback(t.Context())
	if err := recordtest.WriteIssue(t.Context(), tx, record.NewStore(), issue); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit seed issue: %v", err)
	}
}

func seedGate(t *testing.T, pool *pgxpool.Pool, gate record.DesignGate) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutGate(t.Context(), tx, gate) })
}

// seedSlot grants the slot and opens the tree lifecycle of the issue holding it under the
// workflow's authority, as promotion's own admission does in one transaction. The lifecycle, not
// the slot row, is what says a tree runs (record.TreeLive), so a fixture that granted a slot and
// nothing else would describe a tree the daemon reads as never opened.
func seedSlot(t *testing.T, pool *pgxpool.Pool, slot record.Slot) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutSlot(t.Context(), tx, slot) })
	seedTreeLifecycle(t, pool, slot.Issue)
}

func seedPhase(t *testing.T, pool *pgxpool.Pool, row record.PhaseRow) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutPhase(t.Context(), tx, row) })
}

// seedPR records pr. A seeded settlement names the head it is of (CheckedHead), as the engine
// records one. A pull request seeded with no merge state at all takes GitHub's clean, the state
// of a head with nothing against it: the merge state is what an approval waits on (reviewRound),
// so a test about that wait names the state it means, and every other test is left saying what it
// is about.
func seedPR(t *testing.T, pool *pgxpool.Pool, pr record.PullRequest) {
	t.Helper()
	if pr.MergeState == record.MergeStateUnread {
		pr.MergeState = record.MergeStateClean
	}
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutPullRequest(t.Context(), tx, pr) })
}

func seedRecord(t *testing.T, pool *pgxpool.Pool, put func(pgx.Tx) error) {
	t.Helper()
	tx, err := testpg.Counted(pool).BeginTx(pg.InClass(t.Context(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin seed transaction: %v", err)
	}
	defer tx.Rollback(t.Context())
	if err := put(tx); err != nil {
		t.Fatalf("seed record: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit seed record: %v", err)
	}
}

// testReviewApp is the review App's bot login the test engines configure: a review it submits
// decides a round.
const testReviewApp = "legion-reviewer[bot]"

// testEngine is the engine the workflow tests drive, under the design gate policy given and
// logging to log (the default logger when nil).
func testEngine(policy config.DesignGate, log *slog.Logger) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Steps: policy.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) },
	}, log, testCore)
}

// assertOutboxKinds is every row the transition left, by kind and in the order it wrote them. A
// phase worker's start is one of them: one row, which carries the task (StartOrOwe). A step record
// is left out: each start and end of a step writes one beside the move's own rows, and the tests
// of the step sites (step_sites_test.go, step_sites_linger_test.go) read those rows exactly
// (stepWrites). So is a core point: each obligation the workflow core opens queues its three
// points (work, controller, outage) on the runner's own lane, which the point lane's tests read
// exactly (corerun's TestRunnerKeepsObligations, daemon's obligation_sweep_test.go). Every row of
// any other kind is still compared here.
func assertOutboxKinds(t *testing.T, pool *pgxpool.Pool, want []string) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select kind from outbox where kind <> all($1) order by id`,
		[]string{string(record.OutboxKindStepRecord), string(record.OutboxKindCorePoint)})
	if err != nil {
		t.Fatalf("read outbox: %v", err)
	}
	defer rows.Close()
	got := []string{}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatalf("scan outbox kind: %v", err)
		}
		got = append(got, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate outbox kinds: %v", err)
	}
	if !sameStrings(got, want) {
		t.Fatalf("outbox kinds = %v, want %v", got, want)
	}
}

func gateState(t *testing.T, pool *pgxpool.Pool, issue string) record.DesignGate {
	t.Helper()
	var gate *record.DesignGate
	seedRecord(t, pool, func(tx pgx.Tx) error {
		gates, err := record.NewStore().GatesOf(t.Context(), tx, issue)
		gate = record.SpecGate(gates)
		return err
	})
	if gate == nil {
		t.Fatalf("gate %s is missing", issue)
	}
	return *gate
}

func testJetStream(t *testing.T) jetstream.JetStream {
	t.Helper()
	js := testnats.JetStream(t)
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	return js
}

// startConsume runs the consumers on js, applying through engine, with permission as the
// consumer's ReviewPermission (nil reads none), reading each Dispatch fact back from the captured
// events (capturedDispatchEvent).
func startConsume(t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, engine *Engine, permission func(context.Context, intake.PullRequestReview) (bool, error)) func() {
	t.Helper()
	consumers, err := intake.OpenConsumers(t.Context(), js, countedFixturePool(pool), intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}, AckWait: time.Second, NakDelay: time.Millisecond,
		Logger: slog.Default(), ReviewPermission: permission, ReadDispatchEvent: capturedDispatchEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the workflow's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- consumers.Run(ctx, engine, admissionStub{}) }()
	return func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}
}

func publishCaptured(t *testing.T, js jetstream.JetStream, subject, path string) {
	t.Helper()
	captured, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read captured event %s: %v", path, err)
	}
	if _, err := js.Publish(t.Context(), subject, captured); err != nil {
		t.Fatalf("publish captured event %s: %v", path, err)
	}
}

// capturedDispatchEvent is startConsume's reader of Dispatch's events
// (intake.ConsumerSpec.ReadDispatchEvent): the event that the captured envelope of
// ../intake/testdata/dispatch whose event_id names it (dispatch-<id>) carries, as Dispatch stores
// it, where that event is key's, and false where none is.
func capturedDispatchEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	files, err := filepath.Glob(filepath.Join("..", "intake", "testdata", "dispatch", "*.json"))
	if err != nil {
		return nil, false, err
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, false, err
		}
		var envelope struct {
			EventID string `json:"event_id"`
			Payload string `json:"payload"`
		}
		var event struct {
			IssueKey string `json:"issue_key"`
		}
		if json.Unmarshal(data, &envelope) != nil || envelope.EventID != fmt.Sprintf("dispatch-%d", id) ||
			json.Unmarshal([]byte(envelope.Payload), &event) != nil || event.IssueKey != key {
			continue
		}
		return json.RawMessage(envelope.Payload), true, nil
	}
	return nil, false, nil
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// migratedPool is a pool on a database carrying every migration, cloned from the package's
// template (testpg.ClonePool), on which each run starts a legacy-mode run: its row of run_retros
// takes task_attestations false (record.RunRetro.TaskAttestations). This package's engine tests
// drive phases by raw transitions and facts that bypass the completion route, the join executor
// and the outbox's ancestry read, so the runs they walk are legacy-mode runs, which production
// still runs for every run that started before this release: migration 20261206214137 writes
// false on each row it finds, record.Postgres.MarkRunStarted writes false for a run whose retro
// step starts with no row (the workflow's markRunStartedAtRetro) and keeps a row's mode, and
// CarryRunRetro carries it. A test of task attestation takes attestationPool.
func migratedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testpg.ClonePool(t, "legion_workflow_test")
	if _, err := pool.Exec(t.Context(), "alter table run_retros alter column task_attestations set default false"); err != nil {
		t.Fatalf("start the runs of the clone in legacy mode: %v", err)
	}
	return pool
}

// attestationPool is migratedPool's clone with the production default left as the migration set
// it: each run's start writes task_attestations true (record.Postgres.MarkRunStarted), so the run
// selects task attestation. Its tests check that their run did (assertAttestationRun).
func attestationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testpg.ClonePool(t, "legion_workflow_test")
}

func randomSuffix(t *testing.T) string {
	t.Helper()
	var bytes [8]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		t.Fatalf("random suffix: %v", err)
	}
	return hex.EncodeToString(bytes[:])
}

// A backward move's task names the issue's pull request and the move's reason, which the role the
// move sends the issue back to keys its new round on — here the merger's own words for a merge it
// would not make (request_backward_move).
func TestABackwardMovesTaskNamesThePullRequestAndTheReason(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "backward", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Merging)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleMerger, Claim: "claim"})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208"})
	reason := "the head GitHub shows is not the head this merger read"
	if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", "merging-reviewing", intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger, To: phase.Reviewing, Reason: reason}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact backward: %v", err)
	}
	task := startTask(t, pool, claim.RoleReviewer)
	for _, want := range []string{"Phase: reviewing.", "Pull request: sjawhar/legion#42.", "Reason: " + reason + "."} {
		if !strings.Contains(task, want) {
			t.Fatalf("task = %q, want it to carry %q", task, want)
		}
	}
}

// A merged change never moves back: the backward move of an issue whose pull request has merged
// is refused BACKWARD_REFUSED with that reason, in whichever phase the issue stands — a root in
// merging, which its merged pull request finished and which the merge leaves for verifying, an
// issue still in reviewing whose pull request merged early, and an issue in accepting, where an
// approval of a merged pull request's head ends the review round
// (TestAnApprovalStandingOnAMergedPullRequestsHeadEndsTheReviewRound)
// — and nothing moves, is counted or is started. The controls are the same moves on an issue in
// merging and in accepting whose pull request is still open, and on an issue in merging and in
// reviewing whose pull request merged into another issue's branch
// (record.PullRequest.MergedIntoIssueBase), which is no merge of the issue: each goes back and
// starts the phase's worker, so the issue's own merge alone is what refuses the others.
func TestABackwardMoveOfAMergedIssueIsRefused(t *testing.T) {
	t.Parallel()
	const reason = "its pull request has merged; a merged change never moves back"
	for _, tc := range []struct {
		name    string
		from    phase.Phase
		to      phase.Phase
		state   record.PullRequestState
		stacked bool
		refused bool
	}{
		{"the merger's on a root in merging whose pull request merged", phase.Merging, phase.Reviewing, record.PullRequestMerged, false, true},
		{"the reviewer's on an issue in reviewing whose pull request merged early", phase.Reviewing, phase.Implementing, record.PullRequestMerged, false, true},
		{"the architect's on an issue in accepting whose pull request merged", phase.Accepting, phase.Implementing, record.PullRequestMerged, false, true},
		{"the merger's on an issue in merging whose pull request is open", phase.Merging, phase.Reviewing, record.PullRequestOpen, false, false},
		{"the architect's on an issue in accepting whose pull request is open", phase.Accepting, phase.Implementing, record.PullRequestOpen, false, false},
		{"the merger's on a root in merging whose pull request merged into another issue's branch", phase.Merging, phase.Reviewing, record.PullRequestMerged, true, false},
		{"the reviewer's on an issue in reviewing whose pull request merged into another issue's branch", phase.Reviewing, phase.Implementing, record.PullRequestMerged, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			role := recordtest.LineRole(tc.from)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "backward", Phase: tc.from, Generation: 1, Status: PhaseStatus(tc.from), Rank: "U"}, tc.from)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: claim.Token(string(role) + "-claim")})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			pr := record.PullRequest{State: tc.state, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{}}
			if tc.state == record.PullRequestMerged {
				pr.MergeSHA = "merge-42"
			}
			if tc.stacked {
				pr.Base, pr.MergedIntoIssueBase = "legion/LEGION-300", true
			}
			seedPR(t, pool, pr)
			engine := testEngine(config.DesignGateRootIssues, nil)
			move := intake.BackwardMove{Issue: "LEGION-208", Requester: role, To: tc.to, Reason: "the spec changed"}
			if role == claim.RoleArchitect {
				// An architect's request names the claim, the generation and the run of accepting
				// its route read, which the workflow judges again (rootsMoveBack).
				move = rootsMoveBack(t, pool, engine, "LEGION-208", tc.to, "the spec changed")
			}
			result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", "backward", move, engine, admissionStub{})
			if err != nil {
				t.Fatalf("ApplyFact backward: %v", err)
			}
			if !tc.refused {
				if result.Refusal != nil {
					t.Fatalf("the move = %+v, want it applied: the pull request is open, or merged into another issue's branch", result.Refusal)
				}
				if got, pass := issuePhase(t, pool), implementerPass(t, pool); got != tc.to || pass != 1 {
					t.Fatalf("phase = %q, pass %d; want %q and one pass", got, pass, tc.to)
				}
				if started := superviseRequests(t, pool, "start"); started["LEGION-208/"+string(recordtest.LineRole(tc.to))] != 1 {
					t.Fatalf("the move back to %s started %v, want its %s started once", tc.to, started, recordtest.LineRole(tc.to))
				}
				return
			}
			if refusalCode(result) != "BACKWARD_REFUSED" || !strings.Contains(result.Refusal.Message, reason) {
				t.Fatalf("the move = %+v; want BACKWARD_REFUSED saying %q", result.Refusal, reason)
			}
			if got, pass := issuePhase(t, pool), implementerPass(t, pool); got != tc.from || pass != 0 {
				t.Fatalf("phase = %q, pass %d; want %q and no pass", got, pass, tc.from)
			}
			assertOutboxKinds(t, pool, []string{})
		})
	}
}

// A worker's own backward move (request_backward_move) tells the architect under the same
// phase-finished kind its prompt routes on, and the handoff row such a move writes is empty — no
// summary, no verdict. Without a reason of its own the architect reads that notice as a completion
// that said nothing, which is how a tester's return to implementing looked like a phase that
// finished with no verdict. So the notice names the move: the phase it went back to, the role that
// asked, and that role's own words.
func TestABackwardMovesNoticeNamesTheMoveAndItsReason(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim"})

	if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "api", "tester-back", intake.BackwardMove{
		Issue: "LEGION-208", Requester: claim.RoleTester, To: phase.Implementing, Reason: "the harness needs a fixture the plan does not name",
	}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("ApplyFact the tester's backward move: %v", err)
	}
	var payload []byte
	if err := pool.QueryRow(ctx, "select payload from outbox where kind = 'notice' and payload->>'kind' = 'phase-finished'").Scan(&payload); err != nil {
		t.Fatalf("read the phase-finished notice: %v", err)
	}
	var notice map[string]any
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode notice %s: %v", payload, err)
	}
	want := "moved back to implementing by the tester: the harness needs a fixture the plan does not name"
	if notice["role"] != "tester" || notice["phase"] != "testing" || notice["reason"] != want {
		t.Fatalf("the backward move's notice = %s, want the tester's phase-finished for testing reading %q", payload, want)
	}
	if notice["summary"] != nil || notice["verdict"] != nil {
		t.Fatalf("the backward move's notice = %s, want no summary and no verdict: the row a move writes is empty", payload)
	}
}
