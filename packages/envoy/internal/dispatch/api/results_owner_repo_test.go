package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The Verification documents of TestEachCheckOfTheResultsAnswerNamesItsOwnersRepository: one check
// each, under a block id of its own, so the result the child records against k1 names the
// parent's check alone.
const (
	ownerRepoParentChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
		"The parent's work holds.\n" +
		":::\n"
	ownerRepoChildChecks = ":::check{#c1 surface=\"cli\" run=\"go test ./...\"}\n" +
		"The child's work holds.\n" +
		":::\n"
	ownerRepoGrandchildChecks = ":::check{#g1 surface=\"cli\" run=\"go test ./...\"}\n" +
		"The grandchild's work holds.\n" +
		":::\n"
	ownerRepoNoRepositoryChecks = ":::check{#n1 surface=\"cli\" run=\"go test ./...\"}\n" +
		"Work in no repository holds.\n" +
		":::\n"
)

// ownerRepoReads are the two answers each check of which names its issue's repository: GET
// /api/v1/issues/{key}/results, which holds the checks under checks, and GET
// /api/v2/issues/{key}/checks, whose page holds them under items.
var ownerRepoReads = []struct{ name, target, list string }{
	{name: "v1", target: "/api/v1/issues/%s/results", list: "checks"},
	{name: "v2", target: "/api/v2/issues/%s/checks", list: "items"},
}

// checksByBlockID is each check of the answer to a GET of target, as its JSON gives it, by block
// id, from the array the answer holds under list.
func checksByBlockID(t *testing.T, handler http.Handler, target, list string) map[string]map[string]any {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode GET %s: %v", target, err)
	}
	var checks []map[string]any
	if err := json.Unmarshal(answer[list], &checks); err != nil {
		t.Fatalf("decode the %s of GET %s: %v", list, target, err)
	}
	byID := map[string]map[string]any{}
	for _, check := range checks {
		id, _ := check["block_id"].(string)
		byID[id] = check
	}
	return byID
}

// TestEachCheckOfTheResultsAnswerNamesItsOwnersRepository: R4. Each check of GET
// /api/v1/issues/{key}/results and of GET /api/v2/issues/{key}/checks carries repo, the repository
// its own issue resolves to, so a client reads it from the one answer and reads no owner issue.
// The project's default repository is acme/widgets. The parent names no repository of its own,
// so its check k1 carries the project's default. The child names acme/gadgets, so its check c1
// carries its own repository, not the project's default. The grandchild names none under that
// child, so its check g1 carries the nearest repository above it, the child's. The child records
// a pass against the parent's k1 through its own route, and k1 still carries the parent's
// repository, not the repository of the issue the result was recorded on. An issue of a project
// with no default repository resolves to none, and its check carries no repo. A read of the
// parent's results at a cut leaves repo out and names it in Dispatch-As-Of-Absent, as it leaves
// out pass_stands; /api/v2 answers no as_of.
func TestEachCheckOfTheResultsAnswerNamesItsOwnersRepository(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	parent := issueInRepository(t, handler, "ROWN", "acme/widgets", "The parent names no repository").Key
	uploadDocument(t, handler, "/api/v1/issues/"+parent, "verification.md", ownerRepoParentChecks)
	child := createdIssue(t, "create the child", createIssueUnder(t, handler, "ROWN", "The child names its own repository", parent,
		map[string]any{"repo": "acme/gadgets"})).Key
	uploadDocument(t, handler, "/api/v1/issues/"+child, "verification.md", ownerRepoChildChecks)
	grandchild := createdIssue(t, "create the grandchild", createIssueUnder(t, handler, "ROWN", "The grandchild names none", child, nil)).Key
	uploadDocument(t, handler, "/api/v1/issues/"+grandchild, "verification.md", ownerRepoGrandchildChecks)
	createTestProject(t, handler, "RONR")
	unresolved := issueOfProject(t, handler, "RONR", "No repository at all", ownerRepoNoRepositoryChecks)
	if recorded := recordResult(t, handler, child, resultBody("k1", "pass", headCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("the child records a pass of the parent's k1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}

	for _, read := range ownerRepoReads {
		t.Run(read.name, func(t *testing.T) {
			for _, row := range []struct {
				issue, check, repo, why string
			}{
				{parent, "k1", "acme/widgets", "the project's default repository, not acme/gadgets of the child that recorded its pass"},
				{child, "c1", "acme/gadgets", "the child's own repository, not the project's default"},
				{grandchild, "g1", "acme/gadgets", "the child's repository, the nearest above the grandchild"},
			} {
				check, held := checksByBlockID(t, handler, fmt.Sprintf(read.target, row.issue), read.list)[row.check]
				if !held {
					t.Errorf("the read of %s holds no check %s", row.issue, row.check)
					continue
				}
				if repo, given := check["repo"]; repo != row.repo {
					t.Errorf("check %s of %s carries repo %v (given %v), want %s: %s", row.check, row.issue, repo, given, row.repo, row.why)
				}
			}
			checks := checksByBlockID(t, handler, fmt.Sprintf(read.target, parent), read.list)
			if results, _ := checks["k1"]["results"].([]any); len(results) != 1 {
				t.Errorf("the parent's k1 holds the results %v, want the child's one pass", checks["k1"]["results"])
			} else if result, _ := results[0].(map[string]any); result["issue_key"] != child {
				t.Errorf("the parent's k1 holds a result recorded on %v, want the child %s", result["issue_key"], child)
			}
			check, held := checksByBlockID(t, handler, fmt.Sprintf(read.target, unresolved), read.list)["n1"]
			if !held {
				t.Fatalf("the read of %s holds no check n1", unresolved)
			}
			if repo, given := check["repo"]; given {
				t.Errorf("check n1 of %s, whose issue resolves to no repository, carries repo %v, want none", unresolved, repo)
			}
		})
	}

	cut := settledResultsCut(t, database, served)
	checks, absent := readChecksAtTheCut(t, handler, "/api/v1/issues/"+parent+"/results", cut)
	k1 := checks["k1"]
	if k1.place == "" {
		t.Fatalf("the read of %s at the cut holds no check k1: %v", parent, checks)
	}
	if repo, given := k1.members["repo"]; given {
		t.Errorf("check k1 of %s carries repo %v at the cut, want it left out", parent, repo)
	}
	if !namedAbsent(absentPointers(absent), k1.place+"/repo") {
		t.Errorf("the read at the cut names %s %q, which does not name %s/repo", contracts.DispatchAsOfAbsentHeader, absent, k1.place)
	}
}

// TestAReadAtACommitTakesTheRepositoryFromItsReadOfTheVerificationDocument: R4 within R5's bound.
// A read at a commit (?at=) of an issue whose check is no check CI proves compares the check with
// that commit alone, so nothing in it but repo needs the issue's repository, and a read without
// repo resolves none. The read takes repo from its read of the issue's Verification document, a
// statement it makes for the checks in any case, so repo costs no statement: of the statements the
// request sends (requestStatements), one walks the issue's parent chain for its repository
// (refs.IssueRepoTerms' repo_chain), and that one reads the Verification document. A resolve of the
// repository in a statement of its own, as refs.IssueRepository makes one, fails it. The check
// still carries repo, in both answers.
func TestAReadAtACommitTakesTheRepositoryFromItsReadOfTheVerificationDocument(t *testing.T) {
	t.Parallel()
	statements := &requestStatements{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{tracer: statements})
	issue := issueInRepository(t, handler, "ROWA", "acme/widgets", "A check read at a commit").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", ownerRepoParentChecks)

	for _, read := range ownerRepoReads {
		t.Run(read.name, func(t *testing.T) {
			since := statements.mark()
			check, held := checksByBlockID(t, handler, fmt.Sprintf(read.target, issue)+"?at="+headCommit, read.list)["k1"]
			if !held {
				t.Fatalf("the read of %s at %s holds no check k1", issue, headCommit)
			}
			if repo := check["repo"]; repo != "acme/widgets" {
				t.Errorf("check k1 of %s read at %s carries repo %v, want acme/widgets", issue, headCommit, repo)
			}
			statements.mu.Lock()
			var walks []string
			for _, sent := range statements.sent[since:] {
				if strings.Contains(sent.sql, "repo_chain") {
					walks = append(walks, sent.sql)
				}
			}
			statements.mu.Unlock()
			if len(walks) != 1 || !strings.Contains(walks[0], "from artifacts") {
				t.Errorf("the read of %s at %s sent %d statements that walk its parent chain for its repository, want one, its read of the Verification document:\n%s",
					issue, headCommit, len(walks), strings.Join(walks, "\n----\n"))
			}
		})
	}
}
