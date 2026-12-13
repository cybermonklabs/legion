package api

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// gateCheck is k1, a before_merge check, and gateCheckReworded the same check after its words
// moved.
const (
	gateCheck         = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe gate answers at the pull request's head.\n:::\n"
	gateCheckReworded = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe gate answers at the pull request's current head alone.\n:::\n"
)

// gateRig is an issue of acme/widgets with the Verification document verification, whose pull
// request #70 is open at headCommit, on a server whose GitHub answers check runs from github, and
// the merge bot's GateReader on that server's Deps.
type gateRig struct {
	handler    http.Handler
	served     *server
	gate       *GateReader
	github     *ciEachHeadGitHub
	issue      string
	repo, base string
}

// results is the gate's answer as cmd/dispatch's merge bot asks it (newMergeBot): the server's own
// work, with no request viewer.
func (r gateRig) results(ctx context.Context, issue, head, repo, base string) (mergebot.IssueResults, error) {
	return r.gate.ResultsAt(store.WithSystemWork(ctx), issue, head, repo, base)
}

func newGateRig(t *testing.T, verification string) gateRig {
	t.Helper()
	github := newCIEachHeadGitHub()
	handler, database, served := resultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := issueInRepository(t, handler, "GATE", "acme/widgets", "The gate's answer at a head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	writeHead(t, database, "acme/widgets", 70, headCommit, "open", issue.Key)
	return gateRig{handler: handler, served: served, gate: NewGateReader(served.deps, nil), github: github, issue: issue.Key, repo: "acme/widgets"}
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

func (r gateRig) readinessAt(t *testing.T, head string) (mergebot.IssueResults, mergebot.Readiness) {
	t.Helper()
	results, err := r.results(t.Context(), r.issue, head, r.repo, r.base)
	if err != nil {
		t.Fatalf("the gate's answer of %s at %s: %v", r.issue, head, err)
	}
	priority := 1
	pr := mergewindow.PullRequest{Number: 70, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "b70", BaseRef: "main",
		Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: head, Proof: mergewindow.Readiness{Ready: true}}}, SuccessfulChecks: []string{mergebot.CIOKCheck},
		Mergeable: mergewindow.MergeableYes, Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: r.issue,
			Project: "GATE", Priority: &priority, BoardRank: "a"}}
	return results, mergebot.Ready(pr, mergewindow.Admission{Number: 70, Head: head, Kind: mergewindow.Free}, results, nil, mergewindow.ApprovalCheck{})
}

func TestTheGateAnswerAtAHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, verification, head string
		// arrange records the results of the case.
		arrange func(t *testing.T, r gateRig)
		ready   bool
	}{
		{name: "a pass at the current head", verification: gateCheck, head: headCommit, ready: true,
			arrange: func(t *testing.T, r gateRig) { r.pass(t, "k1", headCommit) }},
		{name: "a pass at an older head", verification: gateCheck, head: newHeadCommit,
			arrange: func(t *testing.T, r gateRig) {
				r.pass(t, "k1", headCommit)
				writeHead(t, r.served.deps.System, "acme/widgets", 70, newHeadCommit, "open", r.issue)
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
			arrange: func(t *testing.T, r gateRig) {
				r.github.set("acme/widgets", headCommit, completedRun(81, "go-checks", "success"))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, row.verification)
			row.arrange(t, r)
			results, readiness := r.readinessAt(t, row.head)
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
		if results, err := r.results(t.Context(), "GATE-404", headCommit, r.repo, r.base); err == nil {
			t.Fatalf("the gate's answer of an issue that does not exist is %+v; want an error", results)
		}
	})
}
