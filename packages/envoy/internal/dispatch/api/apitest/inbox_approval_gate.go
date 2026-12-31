//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

type GateReadRow struct {
	ID       string `json:"id"`
	ThreadID string `json:"thread_id"`
	Kind     string `json:"kind"`
	Issue    *struct {
		Key string `json:"key"`
	} `json:"issue"`
	Gate json.RawMessage `json:"approval_gate"`
}

func RequireGateStatus(t *testing.T, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("status=%d, want %d: %s", response.Code, want, response.Body.String())
	}
}

func GateRows(t *testing.T, response *httptest.ResponseRecorder, target string) []GateReadRow {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	switch {
	case strings.HasPrefix(target, "/api/v1/inbox"):
		return DecodeBody[[]GateReadRow](t, response)
	case strings.HasPrefix(target, "/api/v2/me/inbox"):
		var asks []GateReadRow
		for _, item := range DecodeBody[struct {
			Items []struct {
				Ask *GateReadRow `json:"ask"`
			} `json:"items"`
		}](t, response).Items {
			if item.Ask != nil {
				asks = append(asks, *item.Ask)
			}
		}
		return asks
	case strings.HasPrefix(target, "/api/v2/me/threads"):
		return DecodeBody[struct {
			Items []GateReadRow `json:"items"`
		}](t, response).Items
	default:
		return DecodeBody[struct {
			Rows []GateReadRow `json:"rows"`
		}](t, response).Rows
	}
}

var GateVersionProbe = regexp.MustCompile(`\(select max\((\w+)\.number\) from artifact_versions (\w+) where (\w+)\.artifact_id = \w+\.id\)`)
