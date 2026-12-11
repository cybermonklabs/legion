// results_ci_merge_group_test.go holds the results reader to the merged-removal rule: only a
// merged pull request's final head may use its merge commit's run, after its last queue removal
// says merged and names that commit. The answer remains at the final head with both evidence ids.
// The tests use route answers and existing harness types so they also build before the repair.
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// These are the final heads, merge commits and queue removals of the two pull requests whose
// GitHub records exercise the rule. Removals are listed oldest first in ciQueuePullOf.
const (
	ciQueueRepo         = "theorem-labs/agent-infra"
	ciQueueName         = "model-gateway-litellm / model-gateway/litellm"
	ciQueueHead11417    = "7894e9d1cb1bc4a98e46b87c8940c09360cb9246"
	ciQueueMerge11417   = "ecd79509ebfa7ec144ad91247be3b6077898e0df"
	ciQueueFailed11417  = "87f5ccc16efb0cf306243dde55c6f18d547cf113"
	ciQueueEvent11417   = "RFMQE_lADOVIZMms8AAAABnE-pvs8AAAAJEdNJ6Q"
	ciQueueHead11569    = "e1b01924a955592dfbb1800246f07ec24d56a1f8"
	ciQueueMerge11569   = "84fd4314ed57da4c37c3ff8cd3572c6223409705"
	ciQueueEvent11569   = "RFMQE_lADOVIZMms8AAAABnWgKOs8AAAAJE5NfLQ"
	ciQueueVerification = ":::check{#c1 negative_control=\"A required merge-group job that fails.\" ci_check=\"" + ciQueueName + "\"}\n" +
		"The server builds at the head.\n:::\n"
)

// ciQueueRemoval is one queue removal, with its reason as GitHub's lower-case string.
type ciQueueRemoval struct {
	ID           string         `json:"id"`
	Reason       string         `json:"reason"`
	BeforeCommit *ciQueueCommit `json:"beforeCommit"`
}

// ciQueueCommit is the oid a merge commit or removal's beforeCommit names.
type ciQueueCommit struct {
	OID string `json:"oid"`
}

// ciQueuePull holds the fields the association reads. The fixture retains every removal so the
// GraphQL handler can answer exactly the last one the query requests.
type ciQueuePull struct {
	Merged        bool           `json:"merged"`
	HeadRefOID    string         `json:"headRefOid"`
	MergeCommit   *ciQueueCommit `json:"mergeCommit"`
	TimelineItems struct {
		Nodes []ciQueueRemoval `json:"nodes"`
	} `json:"timelineItems"`
}

// ciQueuePullOf supplies the exact records for #11417 and #11569, including earlier removals
// whose failed_checks and manual reasons must never establish an association.
func ciQueuePullOf(number int) ciQueuePull {
	pull := ciQueuePull{Merged: true}
	if number == 11417 {
		pull.HeadRefOID, pull.MergeCommit = ciQueueHead11417, &ciQueueCommit{ciQueueMerge11417}
		pull.TimelineItems.Nodes = []ciQueueRemoval{
			{"RFMQE_lADOVIZMms8AAAABnE-pvs8AAAAJD4ZX7Q", "failed_checks", &ciQueueCommit{ciQueueFailed11417}},
			{"RFMQE_lADOVIZMms8AAAABnE-pvs8AAAAJD-IXpg", "manual", &ciQueueCommit{"29f6a3a2fa68c8b51a4b310d6b08be6ae627f08e"}},
			{ciQueueEvent11417, "merged", &ciQueueCommit{ciQueueMerge11417}},
		}
	} else {
		pull.HeadRefOID, pull.MergeCommit = ciQueueHead11569, &ciQueueCommit{ciQueueMerge11569}
		pull.TimelineItems.Nodes = []ciQueueRemoval{
			{"RFMQE_lADOVIZMms8AAAABnWgKOs8AAAAJE2ZkiA", "failed_checks", &ciQueueCommit{"2e4a5b628736156f96edf20b3bca8678c8f14549"}},
			{ciQueueEvent11569, "merged", &ciQueueCommit{ciQueueMerge11569}},
		}
	}
	return pull
}

// ciQueueGitHub answers GraphQL per pull request number, counts requests, and can refuse or
// corrupt the envelope without changing the check-run stand-in.
type ciQueueGitHub struct {
	pulls           map[int]ciQueuePull
	asked           atomic.Int32
	status          int
	body            string
	groupUnreadable bool
}

// serve answers only the requested last removal, or the configured unreadable envelope.
func (g *ciQueueGitHub) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	g.asked.Add(1)
	var request struct {
		Query     string `json:"query"`
		Variables struct {
			Owner, Name string
			Number      int
		} `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Errorf("decode GraphQL request: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if request.Variables.Owner != "theorem-labs" || request.Variables.Name != "agent-infra" ||
		!strings.Contains(request.Query, "timelineItems(last:1, itemTypes:[REMOVED_FROM_MERGE_QUEUE_EVENT])") {
		t.Errorf("merge-group query does not ask for this repository's last removal: %+v", request)
	}
	if g.status != 0 {
		w.WriteHeader(g.status)
	}
	if g.body != "" {
		fmt.Fprint(w, g.body)
		return
	}
	pull, found := g.pulls[request.Variables.Number]
	if !found {
		t.Errorf("GraphQL asked for unexpected pull request #%d", request.Variables.Number)
		fmt.Fprint(w, `{"errors":[{"message":"unexpected pull request"}]}`)
		return
	}
	if nodes := pull.TimelineItems.Nodes; len(nodes) > 1 {
		pull.TimelineItems.Nodes = nodes[len(nodes)-1:]
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": pull}}})
}

// ciQueueRead reads c1 through the real results route, with the head and merge commit's runs
// supplied independently. at names a final head, or is empty for the newest-head read.
func ciQueueRead(t *testing.T, number int, pull ciQueuePull, state, at string, headRuns, groupRuns []map[string]any, graph *ciQueueGitHub) (displaymodel.CheckBlock, *ciEachHeadGitHub) {
	t.Helper()
	github := newCIEachHeadGitHub()
	head, merge := ciQueueHead11417, ciQueueMerge11417
	if number == 11569 {
		head, merge = ciQueueHead11569, ciQueueMerge11569
	}
	graph.pulls = map[int]ciQueuePull{number: pull}
	handler, database, _ := resultsGitHubServed(t, map[string]bool{ciQueueRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve,
		gitHubRoute{"POST /graphql", func(w http.ResponseWriter, r *http.Request) { graph.serve(t, w, r) }})
	issue := issueInRepository(t, handler, "RESMG", ciQueueRepo, "A merge-group run at a merged final head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciQueueVerification)
	writeHead(t, database, ciQueueRepo, number, head, state, issue.Key)
	github.set(ciQueueRepo, head, headRuns...)
	if !graph.groupUnreadable {
		github.set(ciQueueRepo, merge, groupRuns...)
	}
	github.set(ciQueueRepo, ciQueueFailed11417, completedRun(999, ciQueueName, "success"))
	if at != "" {
		return checkOf(t, readResultsAt(t, handler, issue.Key, at), "c1"), github
	}
	return checkOf(t, readResults(t, handler, issue.Key), "c1"), github
}

// TestACheckCIProvesFromAStrictMergedQueueRemoval holds both the association and its run to the
// rule, including no association for an open head and no replacement of a deciding head run.
func TestACheckCIProvesFromAStrictMergedQueueRemoval(t *testing.T) {
	t.Parallel()
	for _, each := range []struct {
		name                        string
		number                      int
		change                      func(*ciQueuePull)
		state                       string
		headRun                     map[string]any
		groupRun                    map[string]any
		wantState, wantCase, detail string
		queries, groupReads         int
	}{
		{name: "merged success", number: 11417, groupRun: completedRun(901, ciQueueName, "success"), wantState: "pass", wantCase: "success", queries: 1, groupReads: 1},
		{name: "failed removal", number: 11569, change: func(p *ciQueuePull) { p.TimelineItems.Nodes = p.TimelineItems.Nodes[:1] }, groupRun: completedRun(901, ciQueueName, "success"), wantState: "no_result", wantCase: "absent", detail: "failed_checks", queries: 1},
		{name: "manual removal", number: 11417, change: func(p *ciQueuePull) { p.TimelineItems.Nodes = p.TimelineItems.Nodes[:2] }, wantState: "no_result", wantCase: "absent", detail: "manual", queries: 1},
		{name: "missing run", number: 11417, wantState: "no_result", wantCase: "absent", detail: "No CI run named " + ciQueueName + " is on the merge-group commit", queries: 1, groupReads: 1},
		{name: "another commit", number: 11417, change: func(p *ciQueuePull) { p.TimelineItems.Nodes[2].BeforeCommit.OID = ciQueueFailed11417 }, wantState: "no_result", wantCase: "absent", detail: "beforeCommit", queries: 1},
		{name: "different head", number: 11417, change: func(p *ciQueuePull) { p.HeadRefOID = ciQueueHead11569 }, wantState: "no_result", wantCase: "absent", detail: "headRefOid", queries: 1},
		{name: "not merged on GitHub", number: 11417, change: func(p *ciQueuePull) { p.Merged = false }, wantState: "no_result", wantCase: "absent", detail: "not report the pull request as merged", queries: 1},
		{name: "no merge commit", number: 11417, change: func(p *ciQueuePull) { p.MergeCommit = nil }, wantState: "no_result", wantCase: "absent", detail: "no merge commit", queries: 1},
		{name: "no removal", number: 11417, change: func(p *ciQueuePull) { p.TimelineItems.Nodes = nil }, wantState: "no_result", wantCase: "absent", detail: "no last merge-queue removal", queries: 1},
		{name: "merge commit equals head", number: 11417, change: func(p *ciQueuePull) {
			p.MergeCommit.OID = ciQueueHead11417
			p.TimelineItems.Nodes[2].BeforeCommit.OID = ciQueueHead11417
		}, wantState: "no_result", wantCase: "absent", detail: "head itself", queries: 1},
		{name: "group pending", number: 11417, groupRun: pendingRun(901, ciQueueName, "in_progress"), wantState: "no_result", wantCase: "absent", detail: `status "in_progress"`, queries: 1, groupReads: 1},
		{name: "group skipped", number: 11417, groupRun: completedRun(901, ciQueueName, "skipped"), wantState: "no_result", wantCase: "absent", detail: `conclusion "skipped"`, queries: 1, groupReads: 1},
		{name: "group cancelled", number: 11417, groupRun: completedRun(901, ciQueueName, "cancelled"), wantState: "no_result", wantCase: "absent", detail: `conclusion "cancelled"`, queries: 1, groupReads: 1},
		{name: "group failed", number: 11569, groupRun: completedRun(901, ciQueueName, "failure"), wantState: "fail", wantCase: "failure", queries: 1, groupReads: 1},
		{name: "skipped head uses group", number: 11417, headRun: completedRun(900, ciQueueName, "skipped"), groupRun: completedRun(901, ciQueueName, "success"), wantState: "pass", wantCase: "success", queries: 1, groupReads: 1},
		{name: "pending head uses group", number: 11417, headRun: pendingRun(900, ciQueueName, "in_progress"), groupRun: completedRun(901, ciQueueName, "success"), wantState: "pass", wantCase: "success", queries: 1, groupReads: 1},
		{name: "open head", number: 11417, state: "open", groupRun: completedRun(901, ciQueueName, "success"), wantState: "no_result", wantCase: "absent"},
		{name: "own pass", number: 11417, headRun: completedRun(900, ciQueueName, "success"), groupRun: completedRun(901, ciQueueName, "failure"), wantState: "pass", wantCase: "success"},
		{name: "own fail", number: 11417, headRun: completedRun(900, ciQueueName, "failure"), groupRun: completedRun(901, ciQueueName, "success"), wantState: "fail", wantCase: "failure"},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			pull := ciQueuePullOf(each.number)
			if each.change != nil {
				each.change(&pull)
			}
			state := each.state
			if state == "" {
				state = "merged"
			}
			var heads, groups []map[string]any
			if each.headRun != nil {
				heads = append(heads, each.headRun)
			}
			if each.groupRun != nil {
				groups = append(groups, each.groupRun)
			}
			graph := &ciQueueGitHub{}
			check, github := ciQueueRead(t, each.number, pull, state, "", heads, groups, graph)
			if check.CI == nil || check.CI.State != each.wantState || check.CI.Case != each.wantCase {
				t.Fatalf("ci = %+v, want %s/%s", check.CI, each.wantState, each.wantCase)
			}
			head, merge, event := ciQueueHead11417, ciQueueMerge11417, ciQueueEvent11417
			if each.number == 11569 {
				head, merge, event = ciQueueHead11569, ciQueueMerge11569, ciQueueEvent11569
			}
			if check.CI.Commit != head || check.CI.Repo != ciQueueRepo {
				t.Fatalf("ci lost its head: %+v", check.CI)
			}
			if !strings.Contains(check.CI.Detail, each.detail) {
				t.Fatalf("detail %q does not explain %q", check.CI.Detail, each.detail)
			}
			if each.wantState == "pass" || each.wantState == "fail" {
				if len(check.Results) != 1 {
					t.Fatalf("results = %+v, want one derived result", check.Results)
				}
				result := check.Results[0]
				id := "ci-run:901"
				if each.queries == 0 {
					id = "ci-run:900"
				}
				if result.ID != id || check.CI.Result != id || result.CommitSHA != head || result.Verdict != each.wantState ||
					check.CI.Line != ciVerdictLineOf("c1", ciQueueName, each.wantState, head) {
					t.Fatalf("derived answer = %+v / %+v", check.CI, result)
				}
				if each.queries != 0 {
					for _, evidence := range []string{merge, event} {
						if !strings.Contains(result.Observed, evidence) || !strings.Contains(check.CI.Detail, evidence) {
							t.Fatalf("missing evidence %s in %+v / %+v", evidence, result, check.CI)
						}
					}
					if !strings.Contains(check.CI.Detail, fmt.Sprintf("%s#%d", ciQueueRepo, each.number)) {
						t.Fatalf("detail names no pull request: %s", check.CI.Detail)
					}
				}
			} else if len(check.Results) != 0 {
				t.Fatalf("nondeciding evidence derived %+v", check.Results)
			}
			wantAnswer := "no"
			if each.wantState == "pass" {
				wantAnswer = "yes"
			}
			if check.PassStands.Answer != wantAnswer {
				t.Fatalf("pass_stands = %+v, want %s", check.PassStands, wantAnswer)
			}
			if asked := int(graph.asked.Load()); asked != each.queries {
				t.Fatalf("GraphQL requests = %d, want %d", asked, each.queries)
			}
			if asked := github.requests(ciQueueRepo, merge); asked != each.groupReads {
				t.Fatalf("merge-commit run reads = %d, want %d", asked, each.groupReads)
			}
			if asked := github.requests(ciQueueRepo, ciQueueFailed11417); asked != 0 {
				t.Fatalf("read another removal's commit %d times", asked)
			}
		})
	}
}

// TestACheckCIProvesReportsUnreadableMergeGroupEvidence refuses incomplete GraphQL answers,
// including errors beside data, and failed merge-commit reads. A directly deciding run at the
// same merged head keeps its verdict and provenance when another name's group read fails.
func TestACheckCIProvesReportsUnreadableMergeGroupEvidence(t *testing.T) {
	t.Parallel()
	for _, each := range []struct {
		name         string
		status       int
		body, detail string
		groupReads   int
	}{
		{"HTTP 502", http.StatusBadGateway, `{"message":"merge association unavailable"}`, "502", 0},
		{"null data and errors", 0, `{"data":null,"errors":[{"message":"queue unavailable"}]}`, "queue unavailable", 0},
		{"data and errors", 0, `{"data":{"repository":{}},"errors":[{"message":"partial queue answer"}]}`, "partial queue answer", 0},
		{"invalid JSON", 0, `{`, "decode", 0},
		{"invalid data", 0, `{"data":{"repository":[]}}`, "decode", 0},
		{"null data", 0, `{"data":null}`, "no data", 0},
		{"merge commit unreadable", 0, "", "422", 1},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			graph := &ciQueueGitHub{status: each.status, body: each.body, groupUnreadable: each.groupReads != 0}
			check, github := ciQueueRead(t, 11417, ciQueuePullOf(11417), "merged", "", nil, []map[string]any{completedRun(901, ciQueueName, "success")}, graph)
			if check.CI == nil || check.CI.State != "unread" || check.CI.Case != "github_unreadable" || check.CI.Commit != ciQueueHead11417 ||
				len(check.Results) != 0 || check.PassStands.Answer != "unknown" || check.PassStands.Reason != "read_failed" {
				t.Fatalf("unreadable merge-group evidence answered %+v", check)
			}
			for _, word := range []string{"merge-group", each.detail} {
				if !strings.Contains(check.CI.Detail, word) {
					t.Fatalf("detail %q lacks %q", check.CI.Detail, word)
				}
			}
			if graph.asked.Load() != 1 || github.requests(ciQueueRepo, ciQueueMerge11417) != each.groupReads {
				t.Fatalf("unexpected reads: GraphQL=%d group=%d", graph.asked.Load(), github.requests(ciQueueRepo, ciQueueMerge11417))
			}
		})
	}
	for _, failedRead := range []string{"association", "merge commit"} {
		t.Run("mixed names/"+failedRead, func(t *testing.T) {
			t.Parallel()
			github := newCIEachHeadGitHub()
			graph := &ciQueueGitHub{pulls: map[int]ciQueuePull{11417: ciQueuePullOf(11417)}}
			if failedRead == "association" {
				graph.status, graph.body = http.StatusBadGateway, `{"message":"queue unavailable"}`
			}
			handler, database, _ := resultsGitHubServed(t, map[string]bool{ciQueueRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve,
				gitHubRoute{"POST /graphql", func(w http.ResponseWriter, r *http.Request) { graph.serve(t, w, r) }})
			issue := issueInRepository(t, handler, "RESMX", ciQueueRepo, "A deciding head beside unreadable group evidence")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciQueueVerification+
				"\n:::check{#c2 negative_control=\"A required merge-group job that fails.\" ci_check=\"merge-only / required\"}\nThe queue job passes.\n:::\n")
			writeHead(t, database, ciQueueRepo, 11417, ciQueueHead11417, "merged", issue.Key)
			github.set(ciQueueRepo, ciQueueHead11417, completedRun(900, ciQueueName, "success"))
			// The merge commit is deliberately not listed, so its check-run read answers 422.
			read := readResults(t, handler, issue.Key)
			direct, unread := checkOf(t, read, "c1"), checkOf(t, read, "c2")
			if direct.CI == nil || direct.CI.State != "pass" || direct.CI.Case != "success" || direct.CI.Commit != ciQueueHead11417 ||
				direct.CI.Result != "ci-run:900" || direct.PassStands.Answer != "yes" || len(direct.Results) != 1 ||
				direct.Results[0].Observed != "conclusion: success\n"+ciRunURL(900) ||
				direct.CI.Detail != fmt.Sprintf("CI run %s concluded success at %s, the head of %s#11417.", ciQueueName, ciQueueHead11417, ciQueueRepo) {
				t.Fatalf("a failed %s read changed the directly decided check: %+v", failedRead, direct)
			}
			if unread.CI == nil || unread.CI.State != "unread" || unread.CI.Case != "github_unreadable" ||
				unread.PassStands.Answer != "unknown" || len(unread.Results) != 0 {
				t.Fatalf("the undecided check did not retain its failed %s read: %+v", failedRead, unread)
			}
			wantGroupReads := 0
			if failedRead == "merge commit" {
				wantGroupReads = 1
			}
			if graph.asked.Load() != 1 || github.requests(ciQueueRepo, ciQueueHead11417) != 1 ||
				github.requests(ciQueueRepo, ciQueueMerge11417) != wantGroupReads {
				t.Fatalf("mixed-name read did not share its head and association: GraphQL=%d head=%d group=%d",
					graph.asked.Load(), github.requests(ciQueueRepo, ciQueueHead11417), github.requests(ciQueueRepo, ciQueueMerge11417))
			}
		})
	}
}

// TestACheckCIProvesUsesMergeGroupAtANamedFinalHead keeps the derived result at the named final
// head and takes the newest id at its merge commit. Neither a newer failure nor a cancellation
// inherits the pass of a prior successful attempt.
func TestACheckCIProvesUsesMergeGroupAtANamedFinalHead(t *testing.T) {
	t.Parallel()
	for _, conclusion := range []string{"failure", "cancelled"} {
		t.Run(conclusion, func(t *testing.T) {
			t.Parallel()
			graph := &ciQueueGitHub{}
			check, _ := ciQueueRead(t, 11569, ciQueuePullOf(11569), "merged", ciQueueHead11569, nil,
				[]map[string]any{completedRun(902, ciQueueName, conclusion), completedRun(901, ciQueueName, "success")}, graph)
			if conclusion == "failure" {
				if check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Case != "failure" || check.CI.Commit != ciQueueHead11569 ||
					check.CI.Result != "ci-run:902" || len(check.Results) != 1 || check.Results[0].CommitSHA != ciQueueHead11569 || check.Results[0].ID != "ci-run:902" ||
					check.PassStands.Answer != model.PassStandsNo || check.PassStands.Reason != model.PassStandsReasonFail {
					t.Fatalf("named final head reads %+v, want merge-group run 902's failure at %s", check, ciQueueHead11569)
				}
			} else if check.CI == nil || check.CI.State != "no_result" || check.CI.Case != "absent" ||
				!strings.Contains(check.CI.Detail, `conclusion "cancelled"`) || len(check.Results) != 0 || check.PassStands.Answer != "no" {
				t.Fatalf("newer cancellation inherited an older pass: %+v", check)
			}
			if graph.asked.Load() != 1 {
				t.Fatalf("GraphQL requests = %d, want one", graph.asked.Load())
			}
		})
	}
}
