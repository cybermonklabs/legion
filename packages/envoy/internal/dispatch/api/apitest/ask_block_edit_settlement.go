//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func SeedBlockAsk(t *testing.T, handler http.Handler, title, blockID, markdown, question string) (struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}, string) {
	t.Helper()
	issue := CreateInteractionIssue(t, handler, "TEST", title, "Context\n")
	return issue, WriteBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, blockID, markdown, question)
}

func WriteBlockAsk(t *testing.T, handler http.Handler, issueKey, artifactID, blockID, markdown, question string) string {
	t.Helper()
	written := SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": SessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write ask block: status=%d body=%s", written.Code, written.Body.String())
	}
	AwaitIndexedAskBlock(t, handler, artifactID, blockID, question)
	return BlockAskID(t, handler, issueKey, blockID)
}

func BlockAskID(t *testing.T, handler http.Handler, issueKey, blockID string) string {
	t.Helper()
	asks := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/asks?state=all", nil, "alice")
	if asks.Code != http.StatusOK {
		t.Fatalf("list asks: status=%d body=%s", asks.Code, asks.Body.String())
	}
	found := ""
	for _, ask := range DecodeBody[[]model.Ask](t, asks) {
		if ask.BlockID == nil || *ask.BlockID != blockID {
			continue
		}
		if found != "" {
			t.Fatalf("block %q has more than one ask: %s and %s", blockID, found, ask.ID)
		}
		found = ask.ID
	}
	if found == "" {
		t.Fatalf("no ask indexed from block %q on %s", blockID, issueKey)
	}
	return found
}

func DocumentVersions(t *testing.T, handler http.Handler, artifactID string) []model.Version {
	t.Helper()
	listed := DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifactID+"/versions?limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list the versions of %s: status=%d body=%s", artifactID, listed.Code, listed.Body.String())
	}
	page := DecodeBody[core.PageForTest[model.Version]](t, listed)
	if len(page.Items) != page.Total {
		t.Fatalf("the versions of %s: one page holds %d of %d", artifactID, len(page.Items), page.Total)
	}
	return page.Items
}

func AwaitSettledVersion(t *testing.T, published <-chan model.Event, artifactID string, number int) {
	t.Helper()
	for {
		event := testwait.Receive(t, fmt.Sprintf("settlement to publish version %d of %s", number, artifactID), published)
		if event.Type == "" {
			t.Fatalf("the broker's subscription closed before version %d of %s was published", number, artifactID)
		}
		if event.Type != model.ArtifactVersion.Type() {
			continue
		}
		payload, err := model.ArtifactVersion.Payload(event)
		if err != nil {
			t.Fatalf("read the published version: %v", err)
		}
		if payload.ArtifactID == artifactID && payload.Version.Number == number {
			return
		}
	}
}

func SettleDocument(t *testing.T, handler http.Handler, artifactID, issueKey, marker string) {
	t.Helper()
	AppendMarkerAsk(t, handler, artifactID, marker)
	AwaitIndexedAskBlock(t, handler, artifactID, marker, "Marker "+marker+"?")
}

func AppendMarkerAsk(t *testing.T, handler http.Handler, artifactID, marker string) {
	t.Helper()
	edited := DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": []map[string]string{{
			"op":       "insert",
			"after":    "end",
			"markdown": ":::ask{#" + marker + " urgency=\"low\" multiple=\"false\"}\nMarker " + marker + "?\n:::\n",
		}},
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the document to trigger settlement: status=%d body=%s", edited.Code, edited.Body.String())
	}
}

type AskEvent struct {
	Type    string      `json:"type"`
	Actor   model.Actor `json:"actor"`
	Payload struct {
		ID         string               `json:"id"`
		BlockID    *string              `json:"block_id"`
		Question   string               `json:"question"`
		State      string               `json:"state"`
		Resolution *model.AskResolution `json:"resolution"`
		Restored   bool                 `json:"restored"`
	} `json:"payload"`
}

func IssueAskEvents(t *testing.T, handler http.Handler, issueKey string) []AskEvent {
	t.Helper()
	events := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events?limit=100", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", events.Code, events.Body.String())
	}
	return DecodeBody[[]AskEvent](t, events)
}

const TransportAsk = ":::ask{#decision urgency=\"high\" multiple=\"false\"}\nWhich transport?\n\n" +
	"- REST: Matches the platform\n- gRPC: Adds streaming\n:::\n"

func RemoveBlockAsABrowserDoes(t *testing.T, documentService *docs.Service, artifactID, blockID string) {
	t.Helper()
	peer := ConnectBrowserPeer(t, documentService, artifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		kept := make([]*pmdoc.Node, 0, len(tree.Children))
		for _, child := range tree.Children {
			if child.ID() == blockID {
				continue
			}
			kept = append(kept, child)
		}
		if len(kept) == len(tree.Children) {
			return fmt.Errorf("the document holds no block %q to delete", blockID)
		}
		tree.Children = kept
		return nil
	})
	peer.Barrier(t)
}
