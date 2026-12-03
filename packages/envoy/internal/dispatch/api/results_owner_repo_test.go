package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	create := func(fields map[string]any) string {
		t.Helper()
		body := map[string]any{"project": "ROWN", "force": true}
		for name, value := range fields {
			body[name] = value
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %v: status=%d body=%s", fields["title"], response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response).Key
	}
	child := create(map[string]any{"title": "The child names its own repository", "parent": parent, "repo": "acme/gadgets"})
	uploadDocument(t, handler, "/api/v1/issues/"+child, "verification.md", ownerRepoChildChecks)
	grandchild := create(map[string]any{"title": "The grandchild names none", "parent": child})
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
