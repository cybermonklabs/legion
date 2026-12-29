//go:build e2e

package daemon

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestNativeMergeWaitsForTheStandingAttestedJoin(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	var origin atomic.Pointer[githubtest.GitRepo]
	var comparisons sync.Map
	const prefix = "/repos/" + composedSourceRepo
	f := newComposedOutsideWithGitHub(t, "join-attestation-821", func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodGet {
			return false
		}
		if strings.HasPrefix(req.URL.Path, prefix+"/compare/") {
			comparisons.Store(req.URL.Path, true)
		}
		if sha, ok := strings.CutPrefix(req.URL.Path, prefix+"/git/commits/"); ok && len(sha) == 40 {
			if repo := origin.Load(); repo != nil {
				out, err := exec.CommandContext(req.Context(), "git", "-C", repo.Dir(), "rev-parse", "--verify", "--end-of-options", sha+"^{tree}").Output()
				if err != nil {
					http.Error(w, "missing Git commit", http.StatusNotFound)
					return true
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha, "tree": map[string]string{"sha": strings.TrimSpace(string(out))}})
				return true
			}
		}
		return false
	})
	origin.Store(f.gitHome)
	f.sourceApp(f.home)
	issue := f.issue(f.home, "A dependent merge must carry the tester's exact joined input", "backlog", "")
	listener := f.deliveryListener()
	git := fixturegit.Isolated(t, t.TempDir())
	repository := f.gitHome.Dir()
	w := f.openDeliveryPull(listener, issue.Key, "producer", "main")
	git.Run(repository, "git", "branch", "tested-input", w.head)
	v := f.openDeliveryPull(listener, issue.Key, "tested-input", "main")
	git.Run(repository, "git", "branch", "dependent", w.head)
	d := f.openDeliveryPull(listener, issue.Key, "dependent", "main")
	if common := git.Run(repository, "git", "merge-base", v.head, d.head); common != w.head {
		t.Fatalf("the first candidate must contain producer %s and omit the tested join %s, merge base %s", w.head, v.head, common)
	}
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	team := f.planTeam(f.home, issue.Key)
	bind := func(task map[string]any, pull composedPull) map[string]any {
		task["repository"], task["pull_request"] = composedSourceRepo, pull.number
		return task
	}
	a := bind(composedOutsideTask("w"), w)
	proof := bind(composedTaskAs("proof", "joiner", "w"), v)
	dependent := bind(composedOutsideTask("dependent", "proof"), d)
	dependent["merges"] = true
	wCheck := composedTaskAs("review-w", "reviewer")
	wCheck["attests"] = []string{"w"}
	vCheck := composedTaskAs("test-proof", "tester")
	vCheck["attests"] = []string{"proof"}
	dCheck := composedTaskAs("review-dependent", "reviewer", "test-proof", "review-w")
	dCheck["attests"] = []string{"dependent"}
	plan := f.publishPlan("attested-fence-plan", team, issue.Key, composedPlanMarkdown("w", "proof", "dependent", "review-w", "test-proof", "review-dependent"))
	f.selectAs("choose-attested-fence-plan", team, issue.Key, uuid.NewString(),
		composedPlanBody("owner", plan, 1, a, proof, dependent, wCheck, vCheck, dCheck), http.StatusOK)
	producer := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(producer, issue.Key, f.workflow("producer", issue.Key).slot(t, "w"))
	produced := f.report(producer, report.Facts{Summary: "Report W", Commit: w.head, Body: `{}`, PullRequest: w.result()})
	wReviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	f.assertStart(wReviewer, issue.Key, f.workflow("producer-review", issue.Key).slot(t, "review-w"))
	wPass := f.report(wReviewer, report.Facts{Summary: "Independently pass W", Commit: w.head, Verdict: "pass", Body: `{}`})
	proofWorker := f.worker(f.home, issue.Key, claim.RoleImplementer, producer.start.Claim)
	f.assertStart(proofWorker, issue.Key, f.workflow("joined-input", issue.Key).slot(t, "proof"))
	proofReport := f.report(proofWorker, report.Facts{Summary: "Report the exact extra input on top of W", Commit: v.head, Body: `{}`, PullRequest: v.result()})
	dWorker := f.worker(f.home, issue.Key, claim.RoleImplementer, producer.start.Claim, proofWorker.start.Claim)
	f.assertStart(dWorker, issue.Key, f.workflow("dependent-starts-before-test", issue.Key).slot(t, "dependent"))
	tester := f.worker(f.home, issue.Key, claim.RoleTester)
	checking := f.workflow("tester-reads-joined-input", issue.Key)
	f.assertStart(tester, issue.Key, checking.slot(t, "test-proof"))
	if got := composedReviewAttemptAt(t, checking, tester.start.Attempt); !got.launchedAt(tester.start, v.head) ||
		!slices.Equal(got.Inputs, []composedReviewInput{{Attempt: proofReport.Run, Attests: true}}) {
		t.Fatalf("the tester did not bind the distinct exact revision %s: %+v", v.head, got)
	}
	f.reviewPassChecks(listener, v, []composedReviewCheck{{name: "proof-test", state: "completed", conclusion: "success", id: 851}})
	tested := f.report(tester, report.Facts{Summary: "Verify the distinct joined input", Commit: v.head, Body: `{}`})
	testwait.Eventually(t, "the exact joined input's test to stand", func() bool {
		return composedReviewAttemptAt(t, f.workflow("tester-verdict", issue.Key), tested.Run).PassStands
	})
	stale := f.submitWorkerReport(dWorker, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Report a candidate containing only W", Commit: d.head, Body: `{}`, PullRequest: d.result()}})
	f.reviewPassChecks(listener, d, []composedReviewCheck{{name: "dependent-ci", state: "completed", conclusion: "success", id: 852}})
	testwait.Eventually(t, "the merge decision to compare the candidate with the exact tested input", func() bool {
		_, found := comparisons.Load(prefix + "/compare/" + d.head + "..." + v.head)
		return found
	})
	merger := func(view dispatch.WorkflowSnapshot) bool {
		return slices.ContainsFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Role == "merger" && slot.Serves != nil && (slot.Ready || slot.Attempt != "")
		})
	}
	view := func() dispatch.WorkflowSnapshot {
		var current dispatch.WorkflowSnapshot
		body := f.call("read-merge-eligibility", http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, http.StatusOK)
		if err := json.Unmarshal(body, &current); err != nil {
			t.Fatal(err)
		}
		return current
	}
	if merger(view()) {
		t.Fatalf("candidate %s became mergeable without the tested joined revision %s", d.head, v.head)
	}
	dependentReviewer := f.worker(f.home, issue.Key, claim.RoleReviewer, wReviewer.start.Claim)
	f.assertStart(dependentReviewer, issue.Key, f.workflow("review-first-dependent", issue.Key).slot(t, "review-dependent"))
	failure := f.submitWorkerReport(dependentReviewer, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "The dependent does not contain the verified input " + v.head, Commit: d.head,
			Verdict: "fail", FailedTasks: []string{"dependent"}, Body: `{}`}})
	retry := f.nextWorkerDelivery(dWorker)
	afterReturn := f.workflow("dependent-returns-with-attested-input", issue.Key)
	f.assertStart(retry, issue.Key, afterReturn.slot(t, "dependent"))
	if current := composedReviewAttemptAt(t, afterReturn, retry.start.Attempt); !slices.Contains(current.Findings, failure.ID) ||
		!slices.Equal(current.Inputs, []composedReviewInput{{Attempt: proofReport.Run}}) {
		t.Fatalf("the corrective implementation lacks its failure or the exact tested input: %+v", current)
	}
	candidate := d
	tree := git.Run(repository, "git", "merge-tree", "--write-tree", d.head, v.head)
	candidate.head = git.Run(repository, "git", "commit-tree", tree, "-p", d.head, "-p", v.head, "-m", "Join the tested input into the dependent")
	git.Run(repository, "git", "update-ref", "refs/heads/"+d.branch, candidate.head, d.head)
	git.Run(repository, "git", "merge-base", "--is-ancestor", v.head, candidate.head)
	candidate.object = maps.Clone(d.object)
	head := maps.Clone(d.object["head"].(map[string]any))
	head["sha"] = candidate.head
	candidate.object["head"], candidate.object["updated_at"] = head, time.Now().UTC().Format(time.RFC3339Nano)
	f.deliveryObservation(listener, "synchronize", candidate, candidate.object)
	testwait.Eventually(t, "Dispatch to observe the corrected pull head", func() bool {
		return slices.ContainsFunc(view().PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Repository == composedSourceRepo && p.Number == d.number && p.Head == candidate.head
		})
	})
	corrected := f.report(retry, report.Facts{Summary: "Report the dependent with the exact tested input", Commit: candidate.head, Body: `{}`, PullRequest: candidate.result()})
	recheck := f.nextWorkerDelivery(dependentReviewer)
	f.assertStart(recheck, issue.Key, f.workflow("review-corrected-dependent", issue.Key).slot(t, "review-dependent"))
	passed := f.report(recheck, report.Facts{Summary: "Pass the corrected dependent at its new head", Commit: candidate.head, Verdict: "pass", Body: `{}`})
	f.reviewPassChecks(listener, candidate, []composedReviewCheck{{name: "dependent-ci", state: "completed", conclusion: "success", id: 853}})
	testwait.Eventually(t, "make exactly the corrected candidate eligible to merge", func() bool { return merger(view()) })
	f.completed("first-dependent-report-remains-exact", issue.Key, dWorker, stale)
	f.finish([]composedWorkerStart{producer.start, wReviewer.start, proofWorker.start, dWorker.start, tester.start,
		dependentReviewer.start, retry.start, recheck.start}, []report.Receipt{produced, wPass, proofReport, tested, stale, failure, corrected, passed})
}
