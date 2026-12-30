//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (w CommandWitness) RowsAndEnd(t *testing.T, path string) []apitest.StreamedRun {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/events", nil, "")
	apitest.RequireCommandStatus(t, "read the run's events", res, http.StatusOK)
	var told []apitest.StreamedRun
	for frame := range strings.SplitSeq(res.Body.String(), "\n\n") {
		var name, data string
		for line := range strings.SplitSeq(frame, "\n") {
			if value, ok := strings.CutPrefix(line, "event: "); ok {
				name = value
			} else if value, ok := strings.CutPrefix(line, "data: "); ok {
				data = value
			}
		}
		if name != "row" && name != "end" {
			continue
		}
		event := apitest.StreamedRun{Name: name}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatalf("the %s event holds %q: %v", name, data, err)
		}
		event.Name = name
		if name == "end" {
			event.Reason = ""
		}
		told = append(told, event)
	}
	return told
}

func (w CommandWitness) VaultIssue(t *testing.T) string {
	t.Helper()
	private := CreateTestIssue(t, w.Bob, "VAULT", "Vault work")
	apitest.SeedExec(t, w.Db, "make VAULT private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessBob)
	SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessAlice, "full", "VAULT")
	return private
}

func (w CommandWitness) LeaveVault(t *testing.T, private string) {
	t.Helper()
	tag, err := w.Db.Pool.Exec(t.Context(), `delete from project_access where project_key = 'VAULT' and principal_kind = 'person' and principal = $1`, apitest.CommandWitnessAlice)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take VAULT from alice: %s %v", tag, err)
	}
	apitest.RequireCommandStatus(t, "alice no longer reads "+private, apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+private, nil, ""), http.StatusNotFound)
}

func (w CommandWitness) FerryToken(t *testing.T) string {
	t.Helper()
	minted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "ferry only", "projects": []string{apitest.CommandWitnessProject}}, "")
	apitest.RequireCommandStatus(t, "mint a token for one project", minted, http.StatusCreated)
	return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
}
