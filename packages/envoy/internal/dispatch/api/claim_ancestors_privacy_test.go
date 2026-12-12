package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Claim writes, explicit releases and close-induced releases all store the owner's complete
// chain. The existing event mask cuts each feed's copy before its first hidden ancestor.
func TestClaimAndReleaseFeedsKeepOnlyTheVisibleAncestorChain(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			live := &liveRegistry{}
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
				store: database, identity: headerIdentity(database), envoyURL: claimListener(t, live, nil).URL,
				claimWalkBound: pastTheRun,
			})
			w := hiddenParentWorld{handler: handler, database: database, served: served}
			w.file(t)
			if private {
				makeRLSPrivate(t, database, served.deps.Events, "PRIV")
			}
			for _, row := range []struct {
				key           string
				whole, prefix []string
			}{
				{"PUBA-2", []string{"PRIV-1"}, []string{}},
				{"PUBA-5", []string{"PUBA-6", "PRIV-1"}, []string{"PUBA-6"}},
			} {
				for _, write := range []struct {
					method, target, event, reason string
					body                          any
				}{
					{http.MethodPost, "/api/v1/issues/" + row.key + "/claim", "issue.claimed", "claimed", map[string]any{}},
					{http.MethodDelete, "/api/v2/issues/" + row.key + "/claim", "issue.released", "released", nil},
					{http.MethodPut, "/api/v2/issues/" + row.key + "/claim", "issue.claimed", "claimed", map[string]any{}},
					{http.MethodPatch, "/api/v1/issues/" + row.key, "issue.released", "closed", map[string]string{"status": "done"}},
				} {
					w.ok(t, "bob", write.method, write.target, write.body, http.StatusOK)
					stored := w.newestRecord(t, row.key, write.event)
					var owner struct {
						Ancestors []string `json:"ancestors"`
						Reason    string   `json:"reason"`
					}
					if err := json.Unmarshal(stored.payload, &owner); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(owner.Ancestors, row.whole) || owner.Reason != write.reason {
						t.Fatalf("%s %s stored chain %v reason %s, want %v %s", row.key, write.event, owner.Ancestors, owner.Reason, row.whole, write.reason)
					}
					for _, version := range []string{"v1", "v2"} {
						for _, login := range []string{"bob", "alice"} {
							feed, _ := w.feedEvents(t, login, feedTarget(version, row.key))
							copied, found := feed[stored.id]
							if !found || copied.Type != write.event {
								t.Fatalf("%s %s feed lost %s %d", login, version, write.event, stored.id)
							}
							if !private || login == "alice" {
								if !sameJSON(copied.Payload, stored.payload) {
									t.Errorf("%s %s %s lost the owner's complete payload: %s / %s", login, version, write.event, copied.Payload, stored.payload)
								}
								continue
							}
							if bytes.Contains(copied.Payload, []byte("PRIV-")) {
								t.Errorf("%s %s %s feed exposes hidden ancestor PRIV-1: %s", row.key, version, write.event, copied.Payload)
							}
							var masked struct {
								Ancestors []string `json:"ancestors"`
							}
							if err := json.Unmarshal(copied.Payload, &masked); err != nil {
								t.Fatal(err)
							}
							if !slices.Equal(masked.Ancestors, row.prefix) {
								t.Errorf("%s %s %s feed chain = %v, want visible prefix %v", row.key, version, write.event, masked.Ancestors, row.prefix)
							}
						}
					}
					if after := w.storedPayload(t, stored.id); !bytes.Equal(after, stored.payload) {
						t.Errorf("masking rewrote stored %s %d: %s / %s", write.event, stored.id, after, stored.payload)
					}
				}
			}
		})
	}
}
