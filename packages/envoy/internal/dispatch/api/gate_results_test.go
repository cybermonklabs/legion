package api

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// gateCheck is k1, a before_merge check, and gateCheckReworded the same check after its words
// moved.
const (
	gateCheck         = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe gate answers at the pull request's head.\n:::\n"
	gateCheckReworded = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe gate answers at the pull request's current head alone.\n:::\n"
)

// gateRig is an issue of acme/widgets with the Verification document verification, whose pull
// request #70 is open at headCommit, on a server whose GitHub answers check runs from github, and
// the merge bot's GateReader on that server's Deps. evidence is the snapshot's checks readinessAt
// hands the gate, as the bot hands the window's view of the asked pull request.
type gateRig struct {
	handler    http.Handler
	served     *server
	gate       *GateReader
	github     *ciEachHeadGitHub
	issue      string
	repo, base string
	evidence   mergebot.SnapshotChecks
	requests   *gateGitHubRequests
}

type gateGitHubRequests struct {
	mu  sync.Mutex
	all []string
}

func (r gateRig) gitHubRequests() []string {
	r.requests.mu.Lock()
	defer r.requests.mu.Unlock()
	return slices.Clone(r.requests.all)
}

// newGateRig is the gate's rig of an issue of acme/widgets whose Verification document is
// verification; the App's installation covers acme/widgets and each of more.
func newGateRig(t *testing.T, verification string, more ...string) gateRig {
	t.Helper()
	github := newCIEachHeadGitHub()
	repos := map[string]bool{"acme/widgets": true}
	for _, repo := range more {
		repos[repo] = true
	}
	options := resultsGitHubOptions(t, repos, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	upstream, err := url.Parse(options.githubAPIBase)
	if err != nil {
		t.Fatalf("parse GitHub stand-in URL: %v", err)
	}
	requests := &gateGitHubRequests{}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	transport := &http.Transport{}
	testcleanup.Add(t, transport.CloseIdleConnections)
	proxy.Transport = transport
	options.githubAPIBase = githubtest.Server(t, githubtest.Spec{
		Record: func(req *http.Request) {
			requests.mu.Lock()
			defer requests.mu.Unlock()
			requests.all = append(requests.all, req.Method+" "+req.URL.Path)
		},
		Handle: proxy.ServeHTTP,
	})
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "GATE", "acme/widgets", "The gate's answer at a head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	writeHead(t, database, "acme/widgets", 70, headCommit, "open", issue.Key)
	return gateRig{handler: handler, served: served, gate: NewGateReader(served.deps, nil), github: github, issue: issue.Key, repo: "acme/widgets", requests: requests}
}

// pass records a pass of check at commit, and answers its id.
func (r gateRig) pass(t *testing.T, check, commit string) string {
	t.Helper()
	response := recordResult(t, r.handler, r.issue, resultBody(check, "pass", commit, nil))
	if response.Code != http.StatusCreated {
		t.Fatalf("record a pass of %s at %s: status=%d body=%s", check, commit, response.Code, response.Body.String())
	}
	return decodeBody[recordedResult](t, response).Result.ID
}

// head stores the pull request number of the rig's repository on branch at commit, attributed to
// the rig's issue: open, or merged at mergedAt.
func (r gateRig) head(t *testing.T, number int, branch, commit string, mergedAt *time.Time) {
	t.Helper()
	r.headIn(t, r.repo, number, branch, commit, mergedAt)
}

// headIn is head for a pull request of repo.
func (r gateRig) headIn(t *testing.T, repo string, number int, branch, commit string, mergedAt *time.Time) {
	t.Helper()
	head := delivery.PullRequestHead{Repo: repo, Number: number, HeadRef: branch, HeadSHA: commit, BaseRef: "main",
		IssueKey: &r.issue, AttributionSource: "title", AttributionComplete: true, State: "open",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)}
	if mergedAt != nil {
		head.State, head.MergedAt = "merged", mergedAt
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), r.served.deps.Store.Pool, nil, head); err != nil {
		t.Fatalf("store the head of %s#%d: %v", repo, number, err)
	}
}

func (r gateRig) readinessAt(t *testing.T, head string, number int) (mergebot.IssueResults, mergebot.Readiness) {
	t.Helper()
	results, err := r.gate.ResultsAt(t.Context(), r.issue, head, r.repo, r.base, number, r.evidence)
	if err != nil {
		t.Fatalf("the gate's answer of %s at %s: %v", r.issue, head, err)
	}
	priority := 1
	own := deliveryrank.Base{Issue: r.issue, Project: "GATE", Board: "a"}
	pr := mergewindow.PullRequest{Number: number, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b70", BaseRef: "main",
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: head}}, PassedChecks: []string{mergebot.CIOKCheck}, SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"},
		Mergeable: mergewindow.MergeableYes, Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: r.issue,
			Project: "GATE", Priority: &priority, BoardRank: "a", Ranked: deliveryrank.Ranked{Own: own, Effective: own}}}
	return results, mergebot.Ready(pr, mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Free}, results, nil, "main", mergewindow.ApprovalCheck{})
}

func TestTheGateAnswerAtAHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, verification, head string
		// arrange records the results of the case.
		arrange func(t *testing.T, r gateRig)
		// evidence is the snapshot's checks of the pull request at head (gateRig.evidence).
		evidence mergebot.SnapshotChecks
		ready    bool
	}{
		{name: "a pass at the current head", verification: gateCheck, head: headCommit, ready: true,
			arrange: func(t *testing.T, r gateRig) { r.pass(t, "k1", headCommit) }},
		{name: "a pass at an older head", verification: gateCheck, head: newHeadCommit,
			arrange: func(t *testing.T, r gateRig) {
				r.pass(t, "k1", headCommit)
				writeHead(t, r.served.deps.Store, "acme/widgets", 70, newHeadCommit, "open", r.issue)
			}},
		{name: "a retracted pass", verification: gateCheck, head: headCommit,
			arrange: func(t *testing.T, r gateRig) {
				id := r.pass(t, "k1", headCommit)
				if response := retractAsPerson(t, r.handler, id, "The run was against the wrong branch."); response.Code != http.StatusCreated {
					t.Fatalf("retract %s: status=%d body=%s", id, response.Code, response.Body.String())
				}
			}},
		{name: "a pass whose check words moved", verification: gateCheck, head: headCommit,
			arrange: func(t *testing.T, r gateRig) {
				r.pass(t, "k1", headCommit)
				uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue, "verification.md", gateCheckReworded)
			}},
		{name: "a check CI proves, whose run passed at the head", verification: ciEachHeadVerification, head: headCommit, ready: true,
			evidence: mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}},
			arrange: func(t *testing.T, r gateRig) {
				r.github.set("acme/widgets", headCommit, completedRun(81, "go-checks", "success"))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, row.verification)
			r.evidence = row.evidence
			row.arrange(t, r)
			results, readiness := r.readinessAt(t, row.head, 70)
			if row.ready {
				if !readiness.Ready || !results.Read || len(results.Failing) != 0 {
					t.Fatalf("at %s the gate answers %+v and the bot reads %+v; want the pull request ready", row.head, results, readiness)
				}
				return
			}
			if readiness.Ready || readiness.Reason != mergebot.LeftOutIssueResultsNotPassed || !slices.Equal(results.Failing, []string{"k1"}) {
				t.Fatalf("at %s the gate answers %+v and the bot reads %+v; want k1 failing and the pull request left out for its issue's results",
					row.head, results, readiness)
			}
		})
	}
	t.Run("a missing issue", func(t *testing.T) {
		t.Parallel()
		r := newGateRig(t, gateCheck)
		if results, err := r.gate.ResultsAt(t.Context(), "GATE-404", headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{}); err == nil {
			t.Fatalf("the gate's answer of an issue that does not exist is %+v; want an error", results)
		}
	})
	t.Run("assignee acceptance", testAssigneeAcceptanceAtAHead)
	t.Run("owner acceptance by another project's daemon", testOtherProjectsDaemonAcceptanceAtAHead)
}

// Branch placement is independent of whether another pull request is open.
func TestTheGateAtAHeadReadsTheChecksOfItsBranches(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	r.head(t, 70, partBranch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "p1", headCommit)
	r.pass(t, "w1", newHeadCommit)

	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the part's head the gate answers %+v and the bot reads %+v; want only p1 required, and passing", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); len(results.Failing) != 0 {
		t.Errorf("at the unnamed branch's head the gate answers %+v; want w1 passing", results)
	}
	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	r.head(t, 70, partBranch, headCommit, &merged)
	if results, readiness := r.readinessAt(t, newHeadCommit, 71); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the whole issue's head after the part merged the gate answers %+v and the bot reads %+v; want w1 passing and p1 not required", results, readiness)
	}
}

// gatePartHeads are the heads of the part rig's open pull requests (newPartCIGateRig), by number.
var gatePartHeads = map[int]string{70: headCommit, 71: newHeadCommit, 72: ciEachHeadH3}

// newPartCIGateRig is newGateRig with p1 and c1, a check CI proves, both naming the part's branch:
// #70, open on it, is a part and c1's one subject; #71 is open on the whole issue's branch and #72
// on another. Each head's go-checks run passed, and p1 passed at #70's head.
func newPartCIGateRig(t *testing.T) gateRig {
	t.Helper()
	const partBranch, wholeBranch, otherBranch = "legion/GATE-1-p1", "legion/GATE-1", "legion/GATE-1-other"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\" branches=\""+partBranch+"\"}\n"+
		"The part's server builds at its head.\n:::\n")
	r.head(t, 70, partBranch, gatePartHeads[70], nil)
	r.head(t, 71, wholeBranch, gatePartHeads[71], nil)
	r.head(t, 72, otherBranch, gatePartHeads[72], nil)
	for number, head := range gatePartHeads {
		r.github.set(r.repo, head, completedRun(int64(number), "go-checks", "success"))
	}
	r.pass(t, "p1", headCommit)
	return r
}

const gateBranchVerification = ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"legion/GATE-1-p1\"}\nThe part passes.\n:::\n\n" +
	":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe unnamed branch passes.\n:::\n"

func requireGateFailures(t *testing.T, r gateRig, head string, number int, want []string) {
	t.Helper()
	got, err := r.gate.ResultsAt(t.Context(), r.issue, head, r.repo, r.base, number, mergebot.SnapshotChecks{})
	if err != nil || !got.Read || !slices.Equal(got.Failing, want) {
		t.Fatalf("#%d at %s: got %+v (%v), want read with failing %v", number, head, got, err, want)
	}
}

func TestTheGateRequiresAtEachPullRequestTheChecksThatApplyToItsBranch(t *testing.T) {
	// Not parallel: it compares successive changes to the same stored heads.
	r := newGateRig(t, gateBranchVerification)
	r.head(t, 70, "legion/GATE-1-p1", headCommit, nil)
	r.head(t, 71, "legion/GATE-1", newHeadCommit, nil)
	r.head(t, 72, "legion/GATE-1-other", ciEachHeadH3, nil)
	r.pass(t, "w1", newHeadCommit)
	r.pass(t, "w1", ciEachHeadH3)
	requireGateFailures(t, r, headCommit, 70, []string{"p1"})
	requireGateFailures(t, r, newHeadCommit, 71, nil)
	requireGateFailures(t, r, ciEachHeadH3, 72, nil)
	r.pass(t, "p1", headCommit)
	requireGateFailures(t, r, headCommit, 70, nil)
}

func TestTheGatesAnswerForAPullRequestDoesNotChangeWhenASiblingOpensOrMerges(t *testing.T) {
	// Not parallel: it compares successive changes to the same stored heads.
	r := newGateRig(t, gateBranchVerification)
	if _, err := r.served.deps.Store.Pool.Exec(t.Context(), "delete from pull_request_heads where repo = $1 and number = $2", r.repo, 70); err != nil {
		t.Fatalf("remove initial fixture head: %v", err)
	}
	r.head(t, 71, "legion/GATE-1", newHeadCommit, nil)
	r.pass(t, "w1", newHeadCommit)
	requireGateFailures(t, r, newHeadCommit, 71, nil)
	r.head(t, 70, "legion/GATE-1-p1", headCommit, nil)
	requireGateFailures(t, r, newHeadCommit, 71, nil)
	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	r.head(t, 70, "legion/GATE-1-p1", headCommit, &merged)
	requireGateFailures(t, r, newHeadCommit, 71, nil)
	r.head(t, 72, "legion/GATE-1-other", ciEachHeadH3, nil)
	requireGateFailures(t, r, ciEachHeadH3, 72, []string{"w1"})
	requireGateFailures(t, r, newHeadCommit, 71, nil)
}

func TestTheGateAppliesACheckThatNamesNoBranchInFull(t *testing.T) {
	// Not parallel: it compares successive results at the same stored head.
	r := newGateRig(t, gateBranchVerification)
	r.head(t, 70, "legion/GATE-1-p1", headCommit, nil)
	r.head(t, 71, "legion/GATE-1", newHeadCommit, nil)
	requireGateFailures(t, r, headCommit, 70, []string{"p1"})
	requireGateFailures(t, r, newHeadCommit, 71, []string{"w1"})
	response := recordResult(t, r.handler, r.issue, resultBody("w1", "fail", newHeadCommit, map[string]any{"failed": 1}))
	if response.Code != http.StatusCreated {
		t.Fatalf("record failure: status=%d body=%s", response.Code, response.Body.String())
	}
	requireGateFailures(t, r, newHeadCommit, 71, []string{"w1"})
}

func TestTheGateAsksGitHubNothingToPlaceItsChecks(t *testing.T) {
	// Not parallel: it compares the request log across consecutive reads.
	r := newPartCIGateRig(t)
	snapshot := mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}
	before := len(r.gitHubRequests())
	if _, _, _, err := r.served.readIssueChecks(t.Context(), r.issue, headCommit, &ciSnapshotEvidence{repo: r.repo, checks: snapshot}, nil); err != nil {
		t.Fatalf("read at head: %v", err)
	}
	afterHead := r.gitHubRequests()
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, snapshot)
	if err != nil || !got.Read || len(got.Failing) != 0 {
		t.Fatalf("gate = %+v (%v), want all applicable checks passing", got, err)
	}
	afterGate := r.gitHubRequests()
	baseline := slices.Clone(afterHead[before:])
	for _, request := range afterGate[len(afterHead):] {
		index := slices.Index(baseline, request)
		if index < 0 || strings.Contains(request, "/check-runs") ||
			strings.Contains(request, "/pulls") || strings.Contains(request, "/compare/") {
			t.Errorf("gate made an additional placement request: %s; head read requests: %v", request, afterHead[before:])
			continue
		}
		baseline = append(baseline[:index], baseline[index+1:]...)
	}
	readResults(t, r.handler, r.issue)
	control := r.gitHubRequests()[len(afterGate):]
	want := "GET /repos/acme/widgets/commits/" + headCommit + "/check-runs"
	if !slices.Contains(control, want) {
		t.Fatalf("ordinary results read made %v, want %s", control, want)
	}
}

func TestTheGateFailsAPullRequestDispatchHoldsNoHeadOf(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		verification string
		wantError    bool
	}{{gateCheck, true}, {"# Verification\n", false}} {
		r := newGateRig(t, row.verification)
		_, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 99, mergebot.SnapshotChecks{})
		if row.wantError && (err == nil || !strings.Contains(err.Error(), "acme/widgets#99")) {
			t.Errorf("missing #99: error %v, want an error naming acme/widgets#99", err)
		}
		if !row.wantError && err != nil {
			t.Errorf("no before_merge checks: error %v, want no error", err)
		}
	}
}

func TestTheGateFindsTheStoredPullRequestWithoutCase(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, gateCheck)
	r.pass(t, "k1", headCommit)
	want, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
	if err != nil || !want.Read || len(want.Failing) != 0 {
		t.Fatalf("#70 as stored, %s: got %+v, error %v; want k1 passing and no error", r.repo, want, err)
	}
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, "Acme/Widgets", r.base, 70, mergebot.SnapshotChecks{})
	if err != nil || fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("#70 asked as Acme/Widgets: got %+v, error %v; want %+v, the answer for %s, and no error", got, err, want, r.repo)
	}
}

func TestTheGateDecidesEachApplicableCheckByItsAnswerAtTheHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		answer      displaymodel.CheckPassStands
		applicable  []string
		known, read bool
		failing     []string
	}{
		{"failed read", displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}, []string{"c1"}, true, false, []string{"c1"}},
		{"no result", displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult}, []string{"c1"}, true, true, []string{"c1"}},
		{"pass", displaymodel.CheckPassStands{Answer: model.PassStandsYes}, []string{"c1"}, true, true, nil},
		{"unknown head", displaymodel.CheckPassStands{Answer: model.PassStandsYes}, []string{"c1"}, false, true, []string{"c1"}},
		{"not applicable", displaymodel.CheckPassStands{Answer: model.PassStandsNo}, nil, true, true, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			check := displaymodel.CheckBlock{BlockID: "c1", When: docs.CheckWhenBeforeMerge, PassStands: row.answer}
			got := gateResultsOf([]displaymodel.CheckBlock{check}, row.applicable, row.known)
			if got.Read != row.read || !slices.Equal(got.Failing, row.failing) {
				t.Errorf("gate = %+v, want Read %t and failing %v", got, row.read, row.failing)
			}
		})
	}
}

func TestTheGatesReadListsNoCheckRunOfAnyHead(t *testing.T) {
	t.Parallel()
	r := newPartCIGateRig(t)
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70,
		mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}})
	if err != nil || !got.Read || len(got.Failing) != 0 {
		t.Errorf("at the part's head the gate answers %+v (%v); want p1 and c1 passing", got, err)
	}
	listed := map[int]int{}
	for number, head := range gatePartHeads {
		listed[number] = r.github.requests(r.repo, head)
	}
	if want := map[int]int{70: 0, 71: 0, 72: 0}; !maps.Equal(listed, want) {
		t.Errorf("the gate listed GitHub's check runs %v times, by pull request; want %v", listed, want)
	}
}

// TestTheGateAtAHeadKeepsEachCheckToItsRepository asks the gate about the issue's pull request 9
// of acme/gadgets, on the issue's own branch, whose head is headCommit, the head of the issue's
// pull request 70 in acme/widgets. p1 names 70's branch, so its subject is acme/widgets#70; c1
// names acme/widgets as its ci_repo, also in the spellings Dispatch reads as acme/widgets (`.git`,
// capitals, spaces). Neither is a check of the acme/gadgets pull request at the same commit. At
// acme/widgets' own head each is required, and fails, since neither has a pass.
func TestTheGateAtAHeadKeepsEachCheckToItsRepository(t *testing.T) {
	t.Parallel()
	const partBranch = "legion/GATE-1-p1"
	ciRepoCheck := func(ciRepo string) string {
		return ":::check{#c1 surface=\"cli\" run=\"go test ./...\" ci_repo=\"" + ciRepo + "\"}\nThe widgets repository passes at its head.\n:::\n"
	}
	for _, row := range []struct {
		name, check, verification string
		other                     []string
	}{
		{name: "a branch check", check: "p1", verification: ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"" + partBranch + "\"}\nThe part passes at its own head.\n:::\n"},
		{name: "a ci_repo check", check: "c1", verification: ciRepoCheck("acme/widgets")},
		{name: "a ci_repo check spelled with .git", check: "c1", verification: ciRepoCheck("acme/widgets.git")},
		{name: "a ci_repo check spelled in capitals with .GIT", check: "c1", verification: ciRepoCheck("Acme/Widgets.GIT")},
		{name: "a ci_repo check spelled with spaces around it", check: "c1", verification: ciRepoCheck(" acme/widgets ")},
		// A blank ci_repo names no repository, so the ordinary read compares the check with every
		// head, and the gate requires it at the other repository's pull request too.
		{name: "a blank ci_repo", check: "c1", verification: ciRepoCheck(" "), other: []string{"c1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGateRig(t, row.verification)
			r.head(t, 70, partBranch, headCommit, nil)
			r.headIn(t, "acme/gadgets", 9, "legion/GATE-1", headCommit, nil)
			own, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(own.Failing, []string{row.check}) {
				t.Errorf("at acme/widgets#70's head the gate answers %+v (%v); want %s required and failing", own, err, row.check)
			}
			other, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, "acme/gadgets", r.base, 9, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(other.Failing, row.other) {
				t.Errorf("at an acme/gadgets pull request's head, the same commit, the gate answers %+v (%v); want failing %v", other, err, row.other)
			}
		})
	}
}

// TestTheGateRequiresACheckWhoseCIRepoIsNoRepositoryAtEveryHead holds the gate closed for a check
// whose ci_repo the rule of ci_repo refuses, which only a browser write can leave until settlement
// removes it: with no pass, it blocks a pull request of every repository, as a check with a blank
// ci_repo does. A valid ci_repo of another repository is the control: no check of that pull
// request.
func TestTheGateRequiresACheckWhoseCIRepoIsNoRepositoryAtEveryHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		ciRepo string
		want   []string
	}{
		{"acme", []string{"c1"}},
		{"acme/widgets/extra", []string{"c1"}},
		{"acme/..", []string{"c1"}},
		{"acme/widgets", nil},
	} {
		t.Run(row.ciRepo, func(t *testing.T) {
			t.Parallel()
			check := displaymodel.CheckBlock{BlockID: "c1", When: docs.CheckWhenBeforeMerge, CIRepo: row.ciRepo,
				PassStands: displaymodel.CheckPassStands{Answer: model.PassStandsNo}}
			applicable := checkapply.ChecksForPR(checkapply.DocOf(checkapplyChecks([]displaymodel.CheckBlock{check})), "acme/gadgets", "legion/work")
			if got := gateResultsOf([]displaymodel.CheckBlock{check}, applicable, true); !slices.Equal(got.Failing, row.want) {
				t.Errorf("at an acme/gadgets pull request, c1 with ci_repo %q and no pass: the gate answers failing %v, want %v", row.ciRepo, got.Failing, row.want)
			}
		})
	}
}

func TestTheGatePlacesAPullRequestOfAnIssueWithoutARepositoryByItsStoredHead(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, _, served := resultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := createInteractionIssue(t, handler, "NOREPO", "No repository", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"part\"}\nThe part passes.\n:::\n")
	r := gateRig{handler: handler, served: served, gate: NewGateReader(served.deps, nil), issue: issue.Key, repo: "acme/widgets"}
	r.head(t, 70, "part", headCommit, nil)
	subjects := checkOf(t, readResults(t, handler, issue.Key), "p1").PassStands.Subjects
	if len(subjects) != 1 || subjects[0].Basis.Repo != "" || subjects[0].Basis.PullRequest == nil ||
		*subjects[0].Basis.PullRequest != 70 || subjects[0].Basis.Commit != headCommit {
		t.Fatalf("ordinary read subjects = %+v; want #70 at the head with no repository", subjects)
	}
	for _, pass := range []bool{false, true} {
		if pass {
			r.pass(t, "p1", headCommit)
			passed := checkOf(t, readResults(t, handler, issue.Key), "p1").PassStands.Subjects
			if len(passed) != 1 || passed[0].Answer != model.PassStandsYes {
				t.Fatalf("after the pass the ordinary read subject = %+v; want #70 reading yes, so the match by commit alone would have passed it", passed)
			}
		}
		got, err := r.gate.ResultsAt(t.Context(), issue.Key, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
		want := []string{"p1"}
		if pass {
			want = nil
		}
		if err != nil || !slices.Equal(got.Failing, want) {
			t.Errorf("stored #70, pass=%t: got %+v, error %v; want failing %v", pass, got, err, want)
		}
	}
}

func TestABranchCheckThatMatchesNoPullRequestGatesNone(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"legion/GATE-1-other\"}\nThe part passes at its own head.\n:::\n")
	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at #70's head the gate answers %+v and the bot reads %+v; want no failing check and the pull request ready", results, readiness)
	}
}

func TestTheGateLetsAPartMergeBeforeItsSiblingOpens(t *testing.T) {
	t.Parallel()
	const p1Branch, p2Branch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1-p2", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+p1Branch+"\"}\nThe first part passes at its own head.\n:::\n\n"+
		":::check{#p2 surface=\"cli\" run=\"go test ./...\" branches=\""+p2Branch+"\"}\nThe second part passes at its own head.\n:::\n")
	r.head(t, 70, p1Branch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "p1", headCommit)
	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the first part's head, before the second part's pull request opens, the gate answers %+v and the bot reads %+v; want p1 passing, p2 not required, and the pull request ready", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); len(results.Failing) != 0 {
		t.Errorf("at the unnamed branch's head the gate answers %+v; want no failing checks", results)
	}
}

func TestTheGateTakesAPartFromABranchCheckOfAnyWhen(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part's merge carries its commit.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	r.head(t, 70, partBranch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "w1", newHeadCommit)
	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the after_merge part's head the gate answers %+v and the bot reads %+v; want w1 not required and the pull request ready", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); len(results.Failing) != 0 {
		t.Errorf("at the unnamed branch's head the gate answers %+v; want w1 passing", results)
	}
}

// Pull requests at one commit can have different applicable checks.
func TestTheGateDistinguishesPullRequestsAtTheSameCommit(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	t.Run("after merge part shares the whole issue head", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part merges.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		r.head(t, 70, partBranch, headCommit, nil)
		r.head(t, 71, wholeBranch, headCommit, nil)
		r.pass(t, "w1", headCommit)
		for _, row := range []struct {
			number int
			want   []string
		}{{70, nil}, {71, nil}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, row.number, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d at the shared head: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
	t.Run("merged part shares the whole issue head", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		r.head(t, 70, partBranch, headCommit, &merged)
		r.head(t, 73, partBranch, ciEachHeadH3, nil)
		r.head(t, 71, wholeBranch, headCommit, nil)
		r.pass(t, "w1", headCommit)
		for _, row := range []struct {
			number int
			head   string
			want   []string
		}{{71, headCommit, nil}, {73, ciEachHeadH3, []string{"p1"}}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, row.head, r.repo, r.base, row.number, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
	t.Run("branch subject belongs to the other pull request", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
		r.head(t, 70, partBranch, headCommit, nil)
		r.head(t, 71, wholeBranch, headCommit, nil)
		for _, row := range []struct {
			number int
			want   []string
		}{{70, []string{"p1"}}, {71, nil}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, row.number, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d at the shared head: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
}

// The stored head of the requested pull request must still be the head the bot asks about.
func TestTheGateFailsClosedForAnUnknownPullRequestHead(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	for _, row := range []struct {
		name, repo string
		number     int
	}{
		{"another pull request in the same repository", "acme/widgets", 71},
		{"another repository at the old commit", "acme/gadgets", 9},
		{"same number in another repository", "acme/gadgets", 70},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
			r.head(t, 70, partBranch, newHeadCommit, nil)
			r.headIn(t, row.repo, row.number, wholeBranch, headCommit, nil)
			r.pass(t, "p1", headCommit)
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(got.Failing, []string{"p1"}) {
				t.Errorf("moved #70 at its old head: got %+v, error %v; want p1 failing", got, err)
			}
			current, err := r.gate.ResultsAt(t.Context(), r.issue, newHeadCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(current.Failing, []string{"p1"}) {
				t.Errorf("current #70 without a pass: got %+v, error %v; want p1 failing", current, err)
			}
			r.pass(t, "p1", newHeadCommit)
			current, err = r.gate.ResultsAt(t.Context(), r.issue, newHeadCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
			if err != nil || len(current.Failing) != 0 {
				t.Errorf("current #70 with a pass: got %+v, error %v; want no failures", current, err)
			}
		})
	}
	t.Run("requested pull request is merged", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
		merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		r.head(t, 70, partBranch, headCommit, &merged)
		r.pass(t, "p1", headCommit)
		got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
		if err != nil || !slices.Equal(got.Failing, []string{"p1"}) {
			t.Errorf("merged #70 at its final head: got %+v, error %v; want p1 failing", got, err)
		}
	})
	t.Run("a check that names no branch never applies to a pull request on a named branch", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part merges.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		r.head(t, 70, partBranch, newHeadCommit, nil)
		r.head(t, 71, wholeBranch, ciEachHeadH3, nil)
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, newHeadCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{}); err != nil || len(got.Failing) != 0 {
			t.Fatalf("#70 at its current head: got %+v, error %v; want no failures", got, err)
		}
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{}); err != nil || len(got.Failing) != 0 {
			t.Errorf("#70 at a stale head: got %+v, error %v; want no failures", got, err)
		}
	})
}
