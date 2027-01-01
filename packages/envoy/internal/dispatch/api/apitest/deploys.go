//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const AfterMergeC2 = NewHeadCommit

type ObservedDeploy struct {
	ID         int64     `json:"id"`
	Repo       string    `json:"repo"`
	Program    string    `json:"program"`
	Commit     string    `json:"commit"`
	DeployedAt time.Time `json:"deployed_at"`
	Source     string    `json:"source"`
	RecordedBy struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"recorded_by"`
}

func SendDeploy(t *testing.T, handler http.Handler, body map[string]any, status int) *httptest.ResponseRecorder {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v2/deploys", body, "alice")
	if response.Code != status {
		t.Fatalf("POST /api/v2/deploys %v: HTTP %d, want %d: %s", body, response.Code, status, response.Body)
	}
	return response
}

func PostDeploy(t *testing.T, handler http.Handler, body map[string]any, status int) ObservedDeploy {
	t.Helper()
	return DecodeBody[ObservedDeploy](t, SendDeploy(t, handler, body, status))
}

func DeployBody(program, commit string) map[string]any {
	return map[string]any{"repo": "acme/widgets", "program": program, "commit": commit}
}

type liveCheckAnswer struct {
	BlockID    string `json:"block_id"`
	PassStands struct {
		Answer  string          `json:"answer"`
		Reason  string          `json:"reason"`
		Commit  string          `json:"commit"`
		Results []string        `json:"results"`
		Deploy  *ObservedDeploy `json:"deploy"`
	} `json:"pass_stands"`
	Results []struct {
		ID         string `json:"id"`
		NotCounted string `json:"not_counted"`
	} `json:"results"`
}

func ReadLiveCheck(t *testing.T, handler http.Handler, issue, query string) liveCheckAnswer {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read live results: %d %s", response.Code, response.Body)
	}
	read := DecodeBody[struct {
		Checks []liveCheckAnswer `json:"checks"`
	}](t, response)
	for _, check := range read.Checks {
		if check.BlockID == "live" {
			return check
		}
	}
	t.Fatal("the results route omitted the live check")
	return liveCheckAnswer{}
}

func RequireLiveDecision(t *testing.T, what string, got liveCheckAnswer, answer, reason, commit string, deploy *ObservedDeploy) {
	t.Helper()
	if got.PassStands.Answer != answer || got.PassStands.Reason != reason || got.PassStands.Commit != commit {
		t.Fatalf("%s: pass_stands %+v, want %s/%s at %s", what, got.PassStands, answer, reason, commit)
	}
	if deploy != nil && (got.PassStands.Deploy == nil || got.PassStands.Deploy.Program != deploy.Program ||
		got.PassStands.Deploy.Commit != deploy.Commit || !got.PassStands.Deploy.DeployedAt.Equal(deploy.DeployedAt)) {
		t.Fatalf("%s: deploy %+v, want program %s at %s since %s", what, got.PassStands.Deploy, deploy.Program, deploy.Commit, deploy.DeployedAt)
	}
}

func RequireNotCounted(t *testing.T, check liveCheckAnswer, id, reason string) {
	t.Helper()
	for _, result := range check.Results {
		if result.ID == id {
			if result.NotCounted != reason {
				t.Fatalf("result %s not_counted = %q, want %q", id, result.NotCounted, reason)
			}
			return
		}
	}
	t.Fatalf("the route omitted result %s", id)
}
