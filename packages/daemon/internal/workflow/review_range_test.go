package workflow

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/reviewround"
)

func reviewerRow(t *testing.T, pool *pgxpool.Pool) record.PhaseRow {
	t.Helper()
	return roleRow(t, pool, claim.RoleReviewer)
}

func roleRow(t *testing.T, pool *pgxpool.Pool, role claim.Role) record.PhaseRow {
	t.Helper()
	row := phaseRowOf(t, pool, role)
	if row.Role != role {
		t.Fatalf("LEGION-208 holds no %s's row", role)
	}
	return row
}

func reviewerEntry(t *testing.T, pool *pgxpool.Pool) record.Run {
	t.Helper()
	return entryOf(t, pool, "LEGION-208", claim.RoleReviewer)
}

var reviewTestedAt = time.Date(2026, 9, 23, 0, 0, 5, 0, time.UTC)

func backToReviewing(t *testing.T, pool *pgxpool.Pool, engine *Engine, round int) {
	t.Helper()
	n := strconv.Itoa(round)
	complete(t, pool, engine, "implementer-"+n, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer),
		Summary: "fixed", Commit: "round-" + n, HandoffRecord: "implement-" + n, HandoffVersion: round})
	complete(t, pool, engine, "tester-"+n, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester),
		Summary: "tested", Verdict: "pass", HandoffRecord: "test-" + n, HandoffVersion: round})
}

type undecidingReview struct {
	name             string
	state            string
	recordedHead     string
	outsideReviewing bool
}

func reviewsThatDecideNothing(head string) []undecidingReview {
	return []undecidingReview{
		{name: "a comment", state: "commented", recordedHead: head},
		{name: "a review its recorded head refuses", state: "changes_requested", recordedHead: headEarlier},
		{name: "a review outside reviewing", state: "approved", recordedHead: head, outsideReviewing: true},
	}
}

func reviewedPartOf(head string) string {
	return " " + reviewround.CommitLabel + ": " + head + "."
}

func handoffPartOf(t *testing.T, issue, word string, version int) string {
	t.Helper()
	var writer claim.Role
	for _, p := range phase.All {
		if written, role, ok := phase.Handoff(p); ok && written == word {
			writer = role
		}
	}
	if writer == "" {
		t.Fatalf("no phase ends with a %s handoff", word)
	}
	lines, _, ok := strings.Cut(handoffSentence(t), "{report}")
	if !ok {
		t.Fatalf("%s names no {report}", handoffLineExtract)
	}
	filled := strings.NewReplacer("{word}", word, "{version}", strconv.Itoa(version), "{issue}", issue, "{role}", string(writer), "{session}", "")
	return " " + filled.Replace(lines)
}

func endsNamingNoCommit(task string, entry int64) bool {
	return strings.HasSuffix(task, reviewedPartOf("none")) && strings.Count(task, reviewround.CommitLabel) == 1
}

func readsReviewingTask(t *testing.T, round, task string, version int) {
	t.Helper()
	if !strings.Contains(task, " Phase: reviewing.") || !strings.Contains(task, handoffPartOf(t, "LEGION-208", "test", version)) {
		t.Fatalf("%s's task = %q, want the reviewing task the tester's handoff version %d started", round, task, version)
	}
}

func reviewRoundOne(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	standsIn(t, pool, phase.Testing, "testing")
	engine, apply := entersRoundOne(t, pool)
	return pool, engine, apply
}

func entersRoundOne(t *testing.T, pool *pgxpool.Pool) (*Engine, func(string, intake.Fact) intake.Result) {
	t.Helper()
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	complete(t, pool, engine, "round-one-tester", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester),
		Summary: "tested", Verdict: "pass", HandoffRecord: "test-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the tester passed round 1 the issue is in %s, want reviewing", got)
	}
	return engine, apply
}

func outboxRan(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "delete from outbox where kind = 'supervise'"); err != nil {
		t.Fatalf("run the outbox's supervise rows: %v", err)
	}
}

func onlyReviewerStart(t *testing.T, pool *pgxpool.Pool) record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, start := range superviseRowsOf(t, pool, "LEGION-208", "start") {
		if start.Role == claim.RoleReviewer {
			starts = append(starts, start)
		}
	}
	if len(starts) != 1 {
		t.Fatalf("the outbox holds the reviewer starts %+v, want one", starts)
	}
	return starts[0]
}

func liveRootOf(t *testing.T, pool *pgxpool.Pool, key string, index int) record.Issue {
	t.Helper()
	root := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key, Project: "LEGION",
		Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "T", LastDispatchSeq: 1}
	seedAt(t, pool, root, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: key, Index: index})
	return root
}

func testsIntoReviewing(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	issue := issueRecord(t, pool, "LEGION-208")
	if issue.Generation != 2 || issue.Phase != phase.Admitted {
		t.Fatalf("LEGION-208 is at generation %d in %s, want admitted at generation 2", issue.Generation, issue.Phase)
	}
	issue.Status = "testing"
	seedAt(t, pool, *issue, phase.Testing)
	tester := wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester})
	mustTake(t, "the generation 2 tester's pass", complete(t, pool, engine, "generation-2-tester", intake.HandoffComplete{Generation: 2, Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: tester, Summary: "tested", Verdict: "pass", HandoffRecord: "test-9", HandoffVersion: 9}))
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the tester passed generation 2 the issue is in %s, want reviewing", got)
	}
}
