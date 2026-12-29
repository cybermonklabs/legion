//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestNativeImplementationWaitsForItsIndependentReadOnlyAttester(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	f := newComposedOutside(t, "join-attestation-820")
	f.sourceApp(f.home)
	issue := f.issue(f.home, "Keep the independent reader on the producer's exact work", "backlog", "")
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	team := f.planTeam(f.home, issue.Key)
	check := composedTaskAs("check", "reviewer")
	check["attests"], check["workspace"] = []string{"work"}, "issue"
	document := f.publishPlan("read-only-plan", team, issue.Key, composedPlanMarkdown("work", "check", "finish"))
	f.selectAs("select-read-only-plan", team, issue.Key, uuid.NewString(),
		composedPlanBody("owner", document, 1, composedOutsideTask("work"), check, composedOutsideTask("finish", "check")), http.StatusOK)
	producer := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(producer, issue.Key, f.workflow("producer-start", issue.Key).slot(t, "work"))
	const file = "producer.txt"
	const expected = "the producer's reviewed content"
	head := f.gitHome.Commit(t, claim.IssueBranch(issue.Key), map[string]string{file: expected + "\n"}, "Publish the producer's work")
	produced := f.report(producer, report.Facts{Summary: "Publish the exact work for the independent reader", Commit: head, Body: `{}`})
	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	before := f.workflow("checker-before-its-report", issue.Key)
	f.assertStart(reviewer, issue.Key, before.slot(t, "check"))
	if slot := before.slot(t, "finish"); slot.Ready || slot.Attempt != "" {
		t.Fatalf("the producer's own report released the task waiting for the independent check: %+v", slot)
	}
	bound := composedReviewAttemptAt(t, before, reviewer.start.Attempt)
	if !bound.launchedAt(reviewer.start, head) || !slices.Equal(bound.Inputs, []composedReviewInput{{Attempt: produced.Run, Attests: true}}) ||
		len(bound.Launches) != 1 || bound.Launches[0].Placement.PullRequest != 0 ||
		bound.Launches[0].Placement.Workspace != "issue" || bound.Launches[0].Placement.PlaceKey != issue.Key ||
		reviewer.start.Session == producer.start.Session || reviewer.start.Claim == producer.start.Claim {
		t.Fatalf("checker must be independent, pull-less and pinned in the issue workspace at %s: %+v", head, bound)
	}
	if !slices.ContainsFunc(f.workerRuntimes[f.home].launchesFor(issue.Key), func(launch composedLaunch) bool {
		return launch.attempt == reviewer.start.Attempt && launch.spec.Claim == reviewer.start.Claim &&
			launch.spec.Generation == reviewer.start.Generation && launch.spec.ReviewHead == head &&
			launch.spec.ReviewsRecordedCommits() && !launch.spec.PhaseCommits.Commits
	}) {
		t.Fatalf("the daemon did not start the original reviewer as a non-writing check at %s", head)
	}
	git := fixturegit.Isolated(t, t.TempDir())
	repository := f.gitHome.Dir()
	checkout := filepath.Join(t.TempDir(), "issue")
	git.Run(repository, "git", "clone", "--quiet", repository, checkout)
	beforeCopies := git.Run(checkout, "git", "worktree", "list", "--porcelain")
	beforeRefs := git.Run(repository, "git", "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
	if got := git.Run(checkout, "git", "show", bound.Launches[0].Placement.Revision+":"+file); got != expected {
		t.Fatalf("the exact pinned input at %s read %q, want %q", head, got, expected)
	}
	passed := f.report(reviewer, report.Facts{Summary: "Independently verify the producer's exact content", Commit: head, Verdict: "pass", Body: `{}`})
	f.assertStandingVerdict("independent-check-stands", issue.Key, passed)
	result := f.workflow("exact-independent-evidence", issue.Key)
	if !slices.ContainsFunc(result.Attempts, func(raw json.RawMessage) bool {
		var a dispatch.WorkflowAttempt
		if err := json.Unmarshal(raw, &a); err != nil {
			t.Fatal(err)
		}
		return a.ID == passed.Run && slices.Equal(a.Independent, []string{result.slot(t, "work").Key})
	}) {
		t.Fatalf("Dispatch did not credit checker %s independently for producer %s", passed.Run, produced.Run)
	}
	next := f.worker(f.home, issue.Key, claim.RoleImplementer, producer.start.Claim)
	after := f.workflow("independent-check-releases-consumer", issue.Key)
	f.assertStart(next, issue.Key, after.slot(t, "finish"))
	checker := composedReviewAttemptAt(t, after, reviewer.start.Attempt)
	if checker.Report == nil || checker.Report.ID != passed.ID || checker.Report.Commit != head || checker.Report.PullRequest != nil ||
		len(after.PullRequests) != 0 || f.gitHome.Head(t, claim.TaskBranch(issue.Key, "check")) != "" {
		t.Fatalf("the read-only check acquired a pull or branch, or lost its standing result: %+v, pulls %+v", checker, after.PullRequests)
	}
	if refs := git.Run(repository, "git", "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads"); refs != beforeRefs {
		t.Fatalf("the read-only check changed origin refs: before %q, after %q", beforeRefs, refs)
	}
	if copies := git.Run(checkout, "git", "worktree", "list", "--porcelain"); copies != beforeCopies {
		t.Fatalf("the read-only check changed the fixture's worktree list: before %q, after %q", beforeCopies, copies)
	}
	f.finish([]composedWorkerStart{producer.start, reviewer.start, next.start}, []report.Receipt{produced, passed})
}
