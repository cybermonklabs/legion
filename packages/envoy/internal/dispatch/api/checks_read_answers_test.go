package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const tourChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
	"The tour records a result against [the link text](https://example.com) of a check.\n" +
	":::\n"

func TestTheChecksReadNamesWhatLeftACheckNothingToCompareWith(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := readThroughGitHub(t, "acme/widgets")
	inRepository := issueInRepository(t, handler, "CMPR", "acme/widgets", "In a repository, no pull request")
	uploadDocument(t, handler, "/api/v1/issues/"+inRepository.Key, "verification.md", twoChecks)
	inNone := createInteractionIssue(t, handler, "CMPN", "In no repository", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+inNone.Key, "verification.md", twoChecks)

	type check struct {
		BlockID         string `json:"block_id"`
		ComparedNothing string `json:"compared_nothing"`
	}
	v2Reason := func(t *testing.T, key, blockID string) string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/checks", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/issues/%s/checks: %d %s", key, response.Code, response.Body.String())
		}
		for _, read := range decodeBody[page[check]](t, response).Items {
			if read.BlockID == blockID {
				return read.ComparedNothing
			}
		}
		t.Fatalf("the /api/v2 checks of %s hold no %s: %s", key, blockID, response.Body.String())
		return ""
	}
	for _, row := range []struct {
		name, key, blockID, v2 string
	}{
		{"a before_merge check of an issue holding no pull request", inRepository.Key, "k1", reasonNoPullRequest},
		{"a before_merge check of an issue in no repository", inNone.Key, "k1", reasonNoRepository},
		{"an after_merge check of an issue in no repository", inNone.Key, "k2", reasonNoRepository},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := v2Reason(t, row.key, row.blockID); got != row.v2 {
				t.Errorf("/api/v2 names compared_nothing %q, want %q", got, row.v2)
			}
			if got := checkOf(t, readResults(t, handler, row.key), row.blockID).ComparedNothing; got != model.ReasonNoPullRequestOrBranch {
				t.Errorf("/api/v1 names compared_nothing %q, want %q", got, model.ReasonNoPullRequestOrBranch)
			}
		})
	}
}

func decodeAnswer[T any](t *testing.T, body []byte) T {
	t.Helper()
	var decoded T
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return decoded
}
