package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/inbox"
)

//nolint:paralleltest // it clones the corpus templates that the round-trip tests make.
func TestMyInboxTakesAsManyRoundTripsForAThousandItemsAsForOne(t *testing.T) {
	const target = "/api/v2/me/inbox?waiting_on=anyone"
	taken := map[int]int{}
	for _, n := range []int{1, 1000} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			database, _ := openRoundTripCorpus(t, n)
			rig := newReadWireRig(t, database, 2, testServerOptions{})
			served := rig.handler
			rig.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				served.ServeHTTP(w, r.WithContext(inbox.WithImportFirst(r.Context())))
			})
			response, read := rig.request(t, target, true)
			requireTaken(t, "read my Inbox", response, http.StatusOK)
			body := decodeBody[meInbox](t, response)
			if len(body.Items) < n || body.Total == nil || *body.Total != len(body.Items) {
				t.Fatalf("GET %s listed %d items of the total %v, want all of at least %d", target, len(body.Items), body.Total, n)
			}
			for _, trip := range read.trips {
				if len(trip.Statements) != 0 {
					taken[n]++
				}
			}
			t.Logf("%d items in %d round trips", len(body.Items), taken[n])
		})
	}
	if taken[1] == 0 || taken[1000] != taken[1] {
		t.Errorf("GET %s took %d round trips over the corpus of 1,000 items, want the %d that it took over one", target, taken[1000], taken[1])
	}
}
