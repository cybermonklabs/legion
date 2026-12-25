package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func naming(fact intake.Fact, statuses ...record.CommitStatus) intake.PullRequestChecks {
	checks := fact.(intake.PullRequestChecks)
	checks.Statuses = statuses
	return checks
}

func statusAt(minute int) time.Time { return time.Date(2026, 11, 17, 5, minute, 0, 0, time.UTC) }

func status(context string, state record.CommitStatusState, minute int) record.CommitStatus {
	return record.CommitStatus{Context: context, State: state, CreatedAt: statusAt(minute)}
}

func keptStatus(context string, state record.CommitStatusState, minute int, head string) record.CommitStatus {
	kept := status(context, state, minute)
	kept.Head = head
	return kept
}

func seedSettlingRound(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim"})
}

func tell(t *testing.T, messages []record.RoleMessage, settled string) []record.RoleMessage {
	t.Helper()
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer} {
		messages = append(messages, record.RoleMessage{Role: roleToken(t, role), Body: toldBody(settled)})
	}
	return messages
}

func TestTheCIMessageNamesEachStatus(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	engine := mergingEngine()
	messages := []record.RoleMessage{}
	for i, step := range []struct {
		fact    intake.Fact
		settled string
	}{
		{naming(settledAt("head", 1, "unit"), status("sched-suite", "error", 1), status("ci/untested-draft", "failure", 1), status("deploy", "success", 1)),
			`CI settled at head: "build" succeeded, "unit" failed; commit statuses: "ci/untested-draft" failure, "deploy" success, "sched-suite" error`},
		{naming(settledAt("head", 2, "unit"), status("ci/untested-draft", "failure", 1), status("deploy", "failure", 2), status("sched-suite", "error", 1)),
			`CI settled at head: "build" succeeded, "unit" failed; commit statuses: "ci/untested-draft" failure, "deploy" failure, "sched-suite" error`},
	} {
		applyRefusingNothing(t, pool, engine, step.fact)
		messages = tell(t, messages, step.settled)
		assertRoleMessages(t, pool, "LEGION-208", messages)
		if got := issuePhase(t, pool); got != phase.Testing {
			t.Fatalf("after settlement %d the issue is in %s, want testing", i+1, got)
		}
	}
	want := []record.CommitStatus{keptStatus("ci/untested-draft", "failure", 1, "head"), keptStatus("deploy", "failure", 2, "head"),
		keptStatus("sched-suite", "error", 1, "head")}
	if got := recordedPR(t, pool, "LEGION-208").Statuses; !reflect.DeepEqual(got, want) {
		t.Fatalf("the pull request keeps %+v, want the newest status of each context, each stamped with the head: %+v", got, want)
	}
}

func TestAFailedStatusMovesNoIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from   phase.Phase
		status string
		roles  []claim.Role
	}{
		{phase.Implementing, "in_progress", []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{phase.Testing, "testing", []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer}},
		{phase.Reviewing, "needs_review", []claim.Role{claim.RoleArchitect, claim.RoleReviewer, claim.RoleImplementer}},
		{phase.Accepting, "needs_review", []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{phase.Merging, "retro", []claim.Role{claim.RoleArchitect, claim.RoleMerger}},
	} {
		t.Run(string(tc.from), func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
				Phase: tc.from, Generation: 1, Status: tc.status, Rank: "U"}, tc.from)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			if role := recordtest.LineRole(tc.from); role != "" && role != claim.RoleImplementer {
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: claim.Token(string(role) + "-claim")})
			}
			applyRefusingNothing(t, pool, mergingEngine(), naming(settledAt("head", 1), status("ci", "failure", 1), status("deploy", "error", 1)))

			if got := issuePhase(t, pool); got != tc.from {
				t.Fatalf("after a settlement naming failed statuses the issue is in %s, want it left in %s", got, tc.from)
			}
			if got := noticeKinds(t, pool, "LEGION-208"); len(got) != 0 {
				t.Fatalf("the architect was told %v, want nothing but the role message", got)
			}
			assertOutboxCount(t, pool, "supervise", 0)
			assertOutboxCount(t, pool, "dispatch_status", 0)
			if pass := implementerPass(t, pool); pass != 0 {
				t.Fatalf("pass = %d, want none counted: nothing went back", pass)
			}
			want := make([]record.RoleMessage, 0, len(tc.roles))
			for _, role := range tc.roles {
				want = append(want, record.RoleMessage{Role: roleToken(t, role),
					Body: toldBody(`CI settled at head: "build" succeeded, "unit" succeeded; commit statuses: "ci" failure, "deploy" error`)})
			}
			assertRoleMessages(t, pool, "LEGION-208", want)
		})
	}
}

func TestAStatusThatTurnsGreenLeavesNoRedName(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	engine := mergingEngine()
	unread := naming(settledAt("head", 3))
	unread.StatusesUnread = true
	messages := []record.RoleMessage{}
	for i, step := range []struct {
		fact    intake.Fact
		settled string
		kept    []record.CommitStatus
	}{
		{naming(settledAt("head", 1), status("ci", "failure", 1)),
			`CI settled at head: "build" succeeded, "unit" succeeded; commit statuses: "ci" failure`,
			[]record.CommitStatus{keptStatus("ci", "failure", 1, "head")}},
		{naming(settledAt("head", 2), status("ci", "success", 2)),
			`CI settled at head: "build" succeeded, "unit" succeeded; commit statuses: "ci" success`,
			[]record.CommitStatus{keptStatus("ci", "success", 2, "head")}},
		{unread, "", []record.CommitStatus{keptStatus("ci", "success", 2, "head")}},
	} {
		applyRefusingNothing(t, pool, engine, step.fact)
		if step.settled != "" {
			messages = tell(t, messages, step.settled)
		}
		assertRoleMessages(t, pool, "LEGION-208", messages)
		pr := recordedPR(t, pool, "LEGION-208")
		if !reflect.DeepEqual(pr.Statuses, step.kept) {
			t.Fatalf("after settlement %d the pull request keeps %+v, want %+v", i+1, pr.Statuses, step.kept)
		}
		if i > 0 {
			for _, kept := range pr.Statuses {
				if kept.Failed() {
					t.Fatalf("after settlement %d the pull request keeps %+v failed, want no red name once ci turned green", i+1, kept)
				}
			}
			if line := settledChecks(pr); strings.Contains(line, "failure") {
				t.Fatalf("after settlement %d the CI line reads %q, want no failed status in it", i+1, line)
			}
		}
	}
}

func TestARecreatedRecordStillNamesARedStatus(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	engine := mergingEngine()
	recreated := naming(settledAt("head", 4), status("ci", "failure", 2))
	recreated.Generation, recreated.Snapshot = 0, "head-recreated"
	messages := []record.RoleMessage{}
	for _, step := range []struct {
		fact    intake.Fact
		settled string
	}{
		{naming(settledAt("head", 4), status("ci", "success", 1)),
			`CI settled at head: "build" succeeded, "unit" succeeded; commit statuses: "ci" success`},
		{recreated, `CI settled at head: "build" succeeded, "unit" succeeded; commit statuses: "ci" failure`},
	} {
		applyRefusingNothing(t, pool, engine, step.fact)
		messages = tell(t, messages, step.settled)
		assertRoleMessages(t, pool, "LEGION-208", messages)
	}
	pr := recordedPR(t, pool, "LEGION-208")
	if want := []record.CommitStatus{keptStatus("ci", "failure", 2, "head")}; !reflect.DeepEqual(pr.Statuses, want) || pr.Generation != 4 || pr.Snapshot != "head-4" {
		t.Fatalf("the pull request keeps %+v at generation %d, snapshot %q; want %+v at its own 4, head-4: the recreated record's settlement changes its statuses alone",
			pr.Statuses, pr.Generation, pr.Snapshot, want)
	}
}
