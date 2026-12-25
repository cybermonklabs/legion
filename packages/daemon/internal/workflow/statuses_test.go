package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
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
		assertRoleMessages(t, pool, "LEGION-208", nil)
		if got := settledChecks(recordedPR(t, pool, "LEGION-208")); got != step.settled {
			t.Fatalf("after settlement %d the check list is %q, want %q", i+1, got, step.settled)
		}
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

func TestTheStuckNoticeNamesStatusesOfTheCurrentHeadAlone(t *testing.T) {
	t.Parallel()
	const earlier = "0000000000000000000000000000000000000abc"
	t.Run("the current head's statuses", func(t *testing.T) {
		pool := migratedPool(t)
		seedMergeStateRound(t, pool, record.MergeStateDraft)
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		apply("settled", naming(settledRunsAt(headOne, 1, []record.AttemptRun{{Name: "unit tests", ID: 2}}),
			status("deploy", "success", 1), status("ci", "failure", 1)))
		apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
			HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})
		standsUntold(t, pool, phase.Reviewing, "GitHub's statuses leave the review waiting for Dispatch")
		assertRoleMessages(t, pool, "LEGION-208", nil)
		_, _, got, left := readListed(t, checksListed(recordedPR(t, pool, "LEGION-208"), false))
		want := []listedStatus{{context: "ci", state: "failure"}, {context: "deploy", state: "success"}}
		if !slices.Equal(got, want) || left != 0 {
			t.Fatalf("the check list has statuses %+v, %d left out, want %+v", got, left, want)
		}
	})
	t.Run("a new head whose settlement names none", func(t *testing.T) {
		pool := migratedPool(t)
		seedMergeStateRound(t, pool, record.MergeStateDraft)
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		apply("settled", naming(settledRunsAt(headOne, 1, []record.AttemptRun{{Name: "unit tests", ID: 2}}), status("ci", "failure", 1)))
		apply("push", intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: headOne, After: headTwo, Pusher: "legion-implementer[bot]"})
		apply("sync", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo})
		if got := recordedPR(t, pool, "LEGION-208"); !reflect.DeepEqual(got.Statuses, []record.CommitStatus{keptStatus("ci", "failure", 1, headOne)}) {
			t.Fatalf("after the move the record keeps %+v, want ci failed at %s: this test proves nothing without it", got.Statuses, headOne)
		}
		apply("settled-new-head", settledRunsAt(headTwo, 1, []record.AttemptRun{{Name: "unit tests", ID: 3}}))
		apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headTwo,
			HeadSHA: headTwo, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headTwo)})
		apply("draft", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headTwo,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft})
		standsUntold(t, pool, phase.Reviewing, "the new head has no settled Dispatch answer")
		assertRoleMessages(t, pool, "LEGION-208", nil)
		if _, _, got, left := readListed(t, checksListed(recordedPR(t, pool, "LEGION-208"), false)); len(got) != 0 || left != 0 {
			t.Fatalf("the new head's check list has statuses %+v, %d left out, want none from %s", got, left, headOne)
		}
	})
	t.Run("a list an earlier release left beside its checked head", func(t *testing.T) {
		pool := migratedPool(t)
		seedMergeStateRound(t, pool, record.MergeStateDraft)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
			Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{}, Cancelled: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateDraft,
			CheckedHead: headOne, CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 1, Head: headOne, Conclusion: record.RunSucceeded}},
			Statuses: []record.CommitStatus{keptStatus("ci", "failure", 1, earlier)}})
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
		apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
			HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})
		standsUntold(t, pool, phase.Reviewing, "the stored GitHub answer leaves the review waiting for Dispatch")
		if _, _, got, left := readListed(t, checksListed(recordedPR(t, pool, "LEGION-208"), false)); len(got) != 0 || left != 0 {
			t.Fatalf("the head's check list has statuses %+v, %d left out, want none from %s", got, left, earlier)
		}
	})
}

func TestAFailedStatusMovesNoIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from   phase.Phase
		status string
	}{
		{phase.Implementing, "in_progress"},
		{phase.Testing, "testing"},
		{phase.Reviewing, "needs_review"},
		{phase.Accepting, "needs_review"},
		{phase.Merging, "retro"},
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
				t.Fatalf("GitHub's settlement produced notices %v, want none", got)
			}
			assertOutboxCount(t, pool, "supervise", 0)
			assertOutboxCount(t, pool, "dispatch_status", 0)
			if pass := implementerPass(t, pool); pass != 0 {
				t.Fatalf("pass = %d, want none counted: nothing went back", pass)
			}
			assertRoleMessages(t, pool, "LEGION-208", nil)
			want := []record.CommitStatus{keptStatus("ci", "failure", 1, "head"), keptStatus("deploy", "error", 1, "head")}
			if got := recordedPR(t, pool, "LEGION-208").Statuses; !slices.Equal(got, want) {
				t.Fatalf("the record holds statuses %+v, want %+v", got, want)
			}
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
		assertRoleMessages(t, pool, "LEGION-208", nil)
		pr := recordedPR(t, pool, "LEGION-208")
		if line := settledChecks(pr); step.settled != "" && line != step.settled {
			t.Fatalf("after settlement %d the check list is %q, want %q", i+1, line, step.settled)
		}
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

func TestTheWakeTaskNamesAFailedStatus(t *testing.T) {
	t.Parallel()
	checks := func(failing, cancelled []string, statuses ...record.CommitStatus) intake.PullRequestChecks {
		fact := settlement("head1", failing...)
		fact.Cancelled, fact.Statuses = cancelled, statuses
		return fact
	}
	for _, shape := range []struct {
		name   string
		fact   intake.PullRequestChecks
		detail string
	}{
		{"a failed check run", checks([]string{"build"}, nil, status("deploy", "success", 1), status("ci", "failure", 1)),
			"head1 failed build; failed commit status ci"},
		{"a cancelled check run", checks(nil, []string{"build"}, status("sched-suite", "error", 1), status("ci/untested-draft", "failure", 1)),
			"head1 had build cancelled; failed commit statuses ci/untested-draft, sched-suite"},
		{"no failed check run", checks(nil, nil, status("ci/untested-draft", "failure", 1)),
			"head1 passed every check run; failed commit status ci/untested-draft"},
	} {
		t.Run(shape.name, func(t *testing.T) {
			if got := settlementDetail(shape.fact); got != shape.detail {
				t.Fatalf("settlementDetail = %q, want %q", got, shape.detail)
			}
			rig := newWakeRig(t)
			rig.apply("settled", shape.fact)
			oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "The wake is a CI settlement on your pull request's head: "+shape.detail)
		})
	}
	t.Run("a list the daemon could not read", func(t *testing.T) {
		rig := newWakeRig(t)
		seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
			Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head1", Failing: []string{}, Cancelled: []string{},
			CheckedHead: "head1", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1, Head: "head1", Conclusion: record.RunSucceeded}},
			Generation: 1, Snapshot: "head1-snapshot",
			Statuses: []record.CommitStatus{keptStatus("ci", "failure", 1, "head1"), keptStatus("deploy", "success", 1, "head1")}})
		unread := checks(nil, nil)
		unread.Generation, unread.Snapshot, unread.StatusesUnread = 2, "head1-2", true
		rig.apply("settled", unread)
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks,
			"The wake is a CI settlement on your pull request's head: head1 passed every check run; failed commit status ci")
	})
	for _, today := range []struct {
		name   string
		fact   intake.PullRequestChecks
		detail string
	}{
		{"no failed status", checks(nil, nil, status("deploy", "success", 1)), "head1 passed every check"},
		{"no status", checks(nil, nil), "head1 passed every check"},
		{"a failed check run and no failed status", checks([]string{"build"}, nil, status("deploy", "success", 1)), "head1 failed build"},
		{"a cancelled check run and no status", checks(nil, []string{"build"}), "head1 had build cancelled"},
	} {
		if got := settlementDetail(today.fact); got != today.detail {
			t.Errorf("%s: settlementDetail = %q, want today's %q", today.name, got, today.detail)
		}
	}
}

func TestAnOlderCheckRunSetChangesItsNewerStatusesAlone(t *testing.T) {
	t.Parallel()
	build1, build2 := []record.AttemptRun{{Name: "build", ID: 1}}, []record.AttemptRun{{Name: "build", ID: 2}}
	for _, tc := range []struct {
		name                 string
		newerRuns, olderRuns []record.AttemptRun
		newer                []record.CommitStatus
		told, toldOlder      string
	}{
		{"a status created later than the kept one", build2, build1, []record.CommitStatus{status("ci", "success", 1)},
			`CI settled at head: "build" succeeded, "e2e" cancelled; commit statuses: "ci" success`,
			`CI settled at head: "build" succeeded, "e2e" cancelled; commit statuses: "ci" failure`},
		{"a context the newer settlement left out", build2, build1, nil,
			`CI settled at head: "build" succeeded, "e2e" cancelled`,
			`CI settled at head: "build" succeeded, "e2e" cancelled; commit statuses: "ci" failure`},
		{"the same runs as the newer settlement but the check name it added", []record.AttemptRun{{Name: "build", ID: 2}, {Name: "lint", ID: 3}}, build2, nil,
			`CI settled at head: "build" succeeded, "e2e" cancelled, "lint" succeeded`,
			`CI settled at head: "build" succeeded, "e2e" cancelled, "lint" succeeded; commit statuses: "ci" failure`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedSettlingRound(t, pool)
			base := issueRecord(t, pool, "LEGION-208").MovedAt.Add(time.Minute)
			newer := intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head", CheckRuns: tc.newerRuns,
				Generation: 6, Snapshot: "head-6", Failing: []string{}, Cancelled: []string{"e2e"}, Statuses: tc.newer}
			older := intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head", CheckRuns: tc.olderRuns,
				Generation: 5, Snapshot: "head-5", Failing: []string{"e2e"}, Cancelled: []string{}, Statuses: []record.CommitStatus{status("ci", "failure", 2)}}
			fence := make([]record.AttemptRun, 0, len(tc.newerRuns))
			for _, run := range tc.newerRuns {
				fence = append(fence, record.AttemptRun{Name: run.Name, ID: run.ID, Head: "head", Conclusion: record.RunSucceeded})
			}

			applyRefusingNothing(t, pool, mergingEngineAt(base), newer)
			settled := recordedPR(t, pool, "LEGION-208")
			if !reflect.DeepEqual(settled.CheckRuns, fence) || len(settled.Failing) != 0 || !reflect.DeepEqual(settled.Cancelled, []string{"e2e"}) ||
				settled.Generation != 6 || settled.Snapshot != "head-6" {
				t.Fatalf("the newer settlement left %+v; want the runs %+v, e2e cancelled at generation 6, head-6: this test proves nothing without it", settled, fence)
			}
			assertRoleMessages(t, pool, "LEGION-208", nil)
			if got := settledChecks(settled); got != tc.told {
				t.Fatalf("the newer check list is %q, want %q", got, tc.told)
			}

			applyRefusingNothing(t, pool, mergingEngineAt(base.Add(time.Minute)), older)
			want := settled
			want.Statuses = []record.CommitStatus{keptStatus("ci", "failure", 2, "head")}
			want.SettledHeads = slices.Clone(settled.SettledHeads)
			for i := range want.SettledHeads {
				if want.SettledHeads[i].Head == "head" {
					want.SettledHeads[i].Statuses = want.Statuses
				}
			}
			if got := recordedPR(t, pool, "LEGION-208"); !reflect.DeepEqual(got, want) {
				t.Fatalf("after the older settlement the pull request is\n  %+v\nwant the newer settlement's record with ci's failure its one change:\n  %+v", got, want)
			}
			assertRoleMessages(t, pool, "LEGION-208", nil)
			if got := settledChecks(recordedPR(t, pool, "LEGION-208")); got != tc.toldOlder {
				t.Fatalf("after the older settlement the check list is %q, want %q", got, tc.toldOlder)
			}
			moved := issueRecord(t, pool, "LEGION-208").MovedAt

			applyRefusingNothing(t, pool, mergingEngineAt(base.Add(2*time.Minute)), newer)
			if got := recordedPR(t, pool, "LEGION-208"); !reflect.DeepEqual(got, want) {
				t.Fatalf("after the newer settlement delivered again the pull request is\n  %+v\nwant it as it was:\n  %+v", got, want)
			}
			assertRoleMessages(t, pool, "LEGION-208", nil)
			if got := issueRecord(t, pool, "LEGION-208").MovedAt; !got.Equal(moved) {
				t.Fatalf("the newer settlement delivered again marked the issue moved at %s, want it last moved at %s still", got, moved)
			}
		})
	}
}

func TestARecreatedRecordStillNamesARedStatus(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSettlingRound(t, pool)
	engine := mergingEngine()
	recreated := naming(settledAt("head", 4), status("ci", "failure", 2))
	recreated.Generation, recreated.Snapshot = 0, "head-recreated"
	for _, step := range []struct {
		fact    intake.Fact
		settled string
	}{
		{naming(settledAt("head", 4), status("ci", "success", 1)),
			`CI settled at head: "build" succeeded, "unit" succeeded; commit statuses: "ci" success`},
		{recreated, `CI settled at head: "build" succeeded, "unit" succeeded; commit statuses: "ci" failure`},
	} {
		applyRefusingNothing(t, pool, engine, step.fact)
		assertRoleMessages(t, pool, "LEGION-208", nil)
		if got := settledChecks(recordedPR(t, pool, "LEGION-208")); got != step.settled {
			t.Fatalf("the check list is %q, want %q", got, step.settled)
		}
	}
	pr := recordedPR(t, pool, "LEGION-208")
	if want := []record.CommitStatus{keptStatus("ci", "failure", 2, "head")}; !reflect.DeepEqual(pr.Statuses, want) || pr.Generation != 4 || pr.Snapshot != "head-4" {
		t.Fatalf("the pull request keeps %+v at generation %d, snapshot %q; want %+v at its own 4, head-4: the recreated record's settlement changes its statuses alone",
			pr.Statuses, pr.Generation, pr.Snapshot, want)
	}
}
