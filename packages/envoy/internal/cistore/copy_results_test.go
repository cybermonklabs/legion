package cistore

import (
	"testing"

	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
)

// Every call of a copy's local results in this package has its row in the table "The callers of a
// copy's local results": whether it can carry a result for a key the copy holds no entry for, and
// the forced-order row that proves such a result at or below the revision the copy is complete
// through changes nothing. A read of the fence for a key the copy holds carries none. The verify
// watch's write of a request (verify.go) is a bus.KeyValue write, no copy's, and is no row.
func TestEveryLocalResultOfACopyIsHeldToTheForgottenKeyRule(t *testing.T) {
	kvwatchtest.RequireLocalResultRows(t, "github.com/sjawhar/envoy/internal/cistore", []kvwatchtest.LocalResultRow{
		{Call: kvwatchtest.LocalResult{File: "cistore.go", Function: "Store.casState", Method: "Put"}, Carries: true,
			Proof: "kvwatch.TestAPutBelowTheCompleteThroughRevisionForAForgottenKeyStoresNothing"},
		{Call: kvwatchtest.LocalResult{File: "cistore.go", Function: "Store.movedLocked", Method: "FenceFor"}},
		{Call: kvwatchtest.LocalResult{File: "cistore.go", Function: "ciCache.BeginRead", Method: "FenceFor"}},
	})
}
