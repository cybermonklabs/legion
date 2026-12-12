// The live-write pause helpers are shared by the multiprocess suite (multiprocess_test.go,
// tagged multiprocess) and the deferred-version checks (deferred_typed_nodes_test.go, untagged).
// Like block_index_lease_test.go, this file carries no build tag so both builds compile it.
// Each suite keeps its own parked wait: the multiprocess wait has a ten-second guard, and the
// deferred-version wait also fails if the upload answers before its write parks.

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// liveWritePausePath is the test hook route of the pause of the document's live writes at point.
func liveWritePausePath(artifactID string, point docs.LiveWritePausePoint) string {
	return "/api/v1/artifacts/" + artifactID + "/_test/live-write-pauses/" + string(point)
}

// armLiveWritePause makes the next live write of the document on this process park at point
// until releaseLiveWritePause. Arm it before sending the write and waiting for it to park.
func (p *dispatchProcess) armLiveWritePause(t *testing.T, artifactID string, point docs.LiveWritePausePoint) {
	t.Helper()
	p.call(t, http.MethodPut, liveWritePausePath(artifactID, point), "", http.StatusNoContent)
}

// releaseLiveWritePause lets the write parked at point go on and disarms the pause, answering
// whether a write had parked there.
func (p *dispatchProcess) releaseLiveWritePause(t *testing.T, artifactID string, point docs.LiveWritePausePoint) bool {
	t.Helper()
	answer := p.call(t, http.MethodDelete, liveWritePausePath(artifactID, point), "", http.StatusOK)
	var released struct {
		Parked bool `json:"parked"`
	}
	if err := json.Unmarshal(answer, &released); err != nil {
		t.Fatalf("decode the live write release: %v: %s", err, answer)
	}
	return released.Parked
}
