package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestDesignGatePublicationRetainsOpenState(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	createAdviceProject(t, handler, "GSTATE")
	spec := "# Design\n"
	issue := createAdviceIssue(t, handler, "GSTATE", "Published gate", &spec)
	response := publishDesignGatesResponse(t, handler, issue.Key, map[string]any{
		"gates": []map[string]any{{"step": "spec", "artifact_id": issue.PrimaryArtifactID, "holds": true}},
		"open":  false,
		"actor": sessionActor(),
	})
	if response.Code != http.StatusOK {
		t.Fatalf("publish: %d %s", response.Code, response.Body.String())
	}
	var body struct {
		Gates       []map[string]any `json:"gates"`
		Open        *bool            `json:"open"`
		PublishedAt *time.Time       `json:"published_at"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Open == nil || *body.Open || body.PublishedAt == nil || body.PublishedAt.IsZero() || len(body.Gates) != 1 {
		t.Fatalf("published closed state lost: %s", response.Body.String())
	}
}

func TestDesignGatePublicationDistinguishesMissingAndNullOpen(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createAdviceProject(t, handler, "GLEGACY")
	spec := "# Design\n"
	issue := createAdviceIssue(t, handler, "GLEGACY", "Gate publication", &spec)
	for _, tc := range []struct {
		name string
		body map[string]any
		want bool
	}{
		{"legacy", map[string]any{"gates": []any{}, "actor": sessionActor()}, false},
		{"unknown", map[string]any{"gates": []any{}, "open": nil, "actor": sessionActor()}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := publishDesignGatesResponse(t, handler, issue.Key, tc.body)
			if response.Code != http.StatusOK {
				t.Fatalf("publish: %d %s", response.Code, response.Body.String())
			}
			var present bool
			err := database.Pool.QueryRow(t.Context(), `select open_present from design_gate_publications where issue=$1`, issue.Key).Scan(&present)
			if err != nil || present != tc.want {
				t.Fatalf("publication open_present=%t err=%v, want %t", present, err, tc.want)
			}
		})
	}
}

func TestEmptyGatePublicationIsRecorded(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createAdviceProject(t, handler, "GEMPTY")
	spec := "# Design\n"
	issue := createAdviceIssue(t, handler, "GEMPTY", "Empty gates", &spec)
	response := publishDesignGatesResponse(t, handler, issue.Key, map[string]any{
		"gates": []any{}, "open": true, "actor": sessionActor(),
	})
	if response.Code != http.StatusOK {
		t.Fatalf("publish: %d %s", response.Code, response.Body.String())
	}
	var open, present bool
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select open,open_present,published_at from design_gate_publications where issue=$1`, issue.Key).Scan(&open, &present, &at); err != nil || !open || !present || at.IsZero() {
		t.Fatalf("empty publication: open=%t present=%t at=%v err=%v", open, present, at, err)
	}
}

func TestGatePatchInvalidatesPublishedOpenVerdict(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createAdviceProject(t, handler, "GPATCH")
	spec := "# Design\n"
	issue := createAdviceIssue(t, handler, "GPATCH", "Gate patch", &spec)
	response := publishDesignGatesResponse(t, handler, issue.Key, map[string]any{
		"gates": []any{}, "open": true, "actor": sessionActor(),
	})
	if response.Code != http.StatusOK {
		t.Fatalf("publish: %d %s", response.Code, response.Body.String())
	}
	response = dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+issue.Key,
		map[string]any{"design_gates": []any{}}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", response.Code, response.Body.String())
	}
	var open *bool
	var present bool
	if err := database.Pool.QueryRow(t.Context(), `select open,open_present from design_gate_publications where issue=$1`, issue.Key).Scan(&open, &present); err != nil || open != nil || !present {
		t.Fatalf("patch should leave an explicitly unknown verdict: open=%v present=%t err=%v", open, present, err)
	}
}
