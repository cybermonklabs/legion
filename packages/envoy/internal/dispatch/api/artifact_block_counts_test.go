package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A document's creation and each version it is given carry the version's typed-block counts,
// which the event store's signals read (model.RecordEventFields): artifact.created the first
// version's, artifact.version each later one's, counted from the text the version stores.
func TestADocumentsEventsCarryEachVersionsBlockCounts(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "BLKS", "Block counts", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks+"\n"+
		":::check{#k3 when=\"after_merge\"}\nA third check.\n:::\n")

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?after=0&limit=200", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%.300s", response.Code, response.Body.String())
	}
	type documentEvent struct {
		Type    string `json:"type"`
		Payload struct {
			Artifact *struct {
				Name string `json:"name"`
			} `json:"artifact"`
			Name   string             `json:"name"`
			Blocks *model.BlockCounts `json:"blocks"`
		} `json:"payload"`
	}
	var got []string
	var counts []model.BlockCounts
	for _, event := range decodeBody[[]documentEvent](t, response) {
		name := event.Payload.Name
		if event.Payload.Artifact != nil {
			name = event.Payload.Artifact.Name
		}
		if (event.Type != "artifact.created" && event.Type != "artifact.version") || name != "verification.md" {
			continue
		}
		if event.Payload.Blocks == nil {
			t.Fatalf("%s of verification.md carries no blocks", event.Type)
		}
		got = append(got, event.Type)
		counts = append(counts, *event.Payload.Blocks)
	}
	want := []model.BlockCounts{{Check: 2}, {Check: 3}}
	if len(got) != 2 || got[0] != "artifact.created" || got[1] != "artifact.version" || counts[0] != want[0] || counts[1] != want[1] {
		t.Fatalf("verification.md's events %v carry %+v, want artifact.created with %+v and artifact.version with %+v", got, counts, want[0], want[1])
	}
}
