//go:build testhooks

package apitest

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type AskBacklinkCount struct {
	ID                string `json:"id"`
	ReferencedByCount *int   `json:"referenced_by_count"`
}

func RequireAskBacklinkCount(t *testing.T, counts map[string]*int, askID string, want int) {
	t.Helper()
	got, found := counts[askID]
	if !found || got == nil || *got != want {
		t.Fatalf("ask %q backlink count = %v, want %d", askID, got, want)
	}
}

type ReferenceWriteEvent struct {
	Seq     int64  `json:"seq"`
	Type    string `json:"type"`
	Payload struct {
		ID                string                   `json:"id"`
		ReferencesChanged []model.ChangedReference `json:"references_changed"`
	} `json:"payload"`
}

func RequireReferencesChanged(
	t *testing.T,
	handler http.Handler,
	issueKey, eventType, id string,
	want []model.ChangedReference,
) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", response.Code, response.Body.String())
	}
	newest := ReferenceWriteEvent{}
	for _, event := range DecodeBody[[]ReferenceWriteEvent](t, response) {
		if event.Type == eventType && event.Payload.ID == id && event.Seq >= newest.Seq {
			newest = event
		}
	}
	if newest.Type == "" {
		t.Fatalf("no %s event for %q in %s", eventType, id, response.Body.String())
	}
	if !reflect.DeepEqual(newest.Payload.ReferencesChanged, want) {
		t.Fatalf("%s %q references_changed = %#v, want %#v", eventType, id, newest.Payload.ReferencesChanged, want)
	}
}

type WrittenRecord struct {
	ID string `json:"id"`
}

func RequireIssueBacklinkCount(t *testing.T, handler http.Handler, key string, want int) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"?include=referenced_by_count", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue: status=%d body=%s", response.Code, response.Body.String())
	}
	count := DecodeBody[struct {
		ReferencedByCount int `json:"referenced_by_count"`
	}](t, response).ReferencedByCount
	if count != want {
		t.Fatalf("issue %q referenced_by_count = %d, want %d", key, count, want)
	}
}

func RequireArtifactEventNames(t *testing.T, handler http.Handler, path, artifactID string, want []model.ChangedReference) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", response.Code, response.Body.String())
	}
	newest := ReferenceWriteEvent{}
	for _, event := range DecodeBody[[]ReferenceWriteEvent](t, response) {
		if (event.Type == "artifact.version" || event.Type == "artifact.created") && event.Seq >= newest.Seq {
			newest = event
		}
	}
	if newest.Type == "" {
		t.Fatalf("no artifact event for %q in %s", artifactID, response.Body.String())
	}
	if !reflect.DeepEqual(newest.Payload.ReferencesChanged, want) {
		t.Fatalf("%s references_changed = %#v, want %#v", newest.Type, newest.Payload.ReferencesChanged, want)
	}
}
