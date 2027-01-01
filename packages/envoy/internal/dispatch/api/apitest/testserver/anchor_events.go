//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func PeerDeletesTheAnchoredBlock(t *testing.T, rig *AnchorRig) {
	t.Helper()
	peer := rig.Peer(t)
	peer.Edit(t, func(tree *pmdoc.Node) error { return apitest.DropPeerBlock(tree, "Alpha ") })
	peer.Barrier(t)
}

func (r *AnchorRig) PostPatch(t *testing.T, what, target string, body any) {
	t.Helper()
	response := apitest.DispatchRequest(t, r.Handler, http.MethodPatch, target, body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
}

func (r *AnchorRig) RequireRefreshNamesItsOpenedEvent(t *testing.T, askID string) {
	t.Helper()
	opened := apitest.KindEventsAfter(t, r.Database, "ask.opened", askID, 0)[0].ID
	for _, refresh := range apitest.KindEventsAfter(t, r.Database, "ask.anchor_refreshed", askID, 0) {
		var payload struct {
			OpenedEventID json.RawMessage `json:"opened_event_id"`
		}
		if err := json.Unmarshal(refresh.Payload, &payload); err != nil {
			t.Fatalf("decode the stored ask.anchor_refreshed %d (%s): %v", refresh.ID, refresh.Payload, err)
		}
		if string(payload.OpenedEventID) != strconv.FormatInt(opened, 10) {
			t.Errorf("the stored ask.anchor_refreshed %d of %s carries opened_event_id %q, want %d, the id of its ask.opened event",
				refresh.ID, askID, payload.OpenedEventID, opened)
		}
	}
}
