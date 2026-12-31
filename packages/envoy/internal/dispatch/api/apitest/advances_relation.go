//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func CreateAdvancingIssue(t *testing.T, handler http.Handler, body map[string]any, login string) model.Issue {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %v: status=%d body=%s", body["title"], response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}

func ReadTestIssue(t *testing.T, handler http.Handler, key string) model.Issue {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}

func ListedIssueKeys(t *testing.T, handler http.Handler, target string) []string {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	rows := DecodeBody[[]displaymodel.IssueSummary](t, response)
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, row.Key)
	}
	return keys
}

func ListedIssue(t *testing.T, handler http.Handler, target, key string) displaymodel.IssueSummary {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	for _, row := range DecodeBody[[]displaymodel.IssueSummary](t, response) {
		if row.Key == key {
			return row
		}
	}
	t.Fatalf("%s answers no row for %s", target, key)
	return displaymodel.IssueSummary{}
}

func AdvanceEntries(entries []model.IssueAdvance) []string {
	written := make([]string, 0, len(entries))
	for _, entry := range entries {
		how := "own"
		if entry.Inherited {
			how = "inherited"
		}
		written = append(written, entry.ID+" "+how)
	}
	return written
}
