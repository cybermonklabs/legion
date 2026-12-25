package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

func TestANamedAgentResultReadDoesNotNeedPullRequestAttribution(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	id := eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	seedExec(t, rig.database, "make pull request heads unreadable",
		`alter table pull_request_heads rename to pull_request_heads_unreadable`)

	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/results?at="+eachHeadH1, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("ordinary named result read: status=%d body=%s, want 200", response.Code, response.Body)
	}
	read := decodeBody[struct {
		Checks []struct {
			BlockID    string          `json:"block_id"`
			Report     json.RawMessage `json:"report"`
			PassStands struct {
				Answer  string   `json:"answer"`
				Results []string `json:"results"`
			} `json:"pass_stands"`
		} `json:"checks"`
	}](t, response)
	for _, check := range read.Checks {
		if check.BlockID != "k1" {
			continue
		}
		if len(check.Report) != 0 || check.PassStands.Answer != "yes" || !slices.Equal(check.PassStands.Results, []string{id}) {
			t.Fatalf("ordinary named result read returned %+v, report %s; want yes from %s without a report", check.PassStands, check.Report, id)
		}
		return
	}
	t.Fatalf("ordinary named result read omitted k1: %s", response.Body)
}
