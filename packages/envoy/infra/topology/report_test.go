package topology

import (
	"slices"
	"testing"

	reconcile "github.com/sjawhar/envoy/internal/topology"
)

// The owed reasons the record can write are exactly the strings the production check accepts, each
// owed kind of the reconciler mapping to one of them. The break it catches is an owed change written
// with any other reason.
func TestTheRecordWritesOnlyTheAgreedOwedReasons(t *testing.T) {
	t.Parallel()
	agreed := []string{"first age", "first limit", "lane key", "newer release", "smaller value", "unresolved"}
	var written []string
	for kind := reconcile.Owing(0); kind < 64; kind++ {
		reason := owedReason(kind)
		if reason == "" {
			continue
		}
		written = append(written, reason)
	}
	slices.Sort(written)
	if !slices.Equal(written, agreed) {
		t.Fatalf("the record writes the owed reasons %v, want %v", written, agreed)
	}
	o := outcomeOf([]reconcile.Change{{Stream: "ENVOY_NOTIFICATIONS", Owed: "of no kind"}, {Stream: "ENVOY_NOTIFICATIONS", Held: true}}, nil)
	if !slices.Equal(o.owed, []owedEntry{{Store: "ENVOY_NOTIFICATIONS", Reason: "topology hold"}}) || len(o.failure) != 1 {
		t.Fatalf("an owed change of no kind and a held row made the outcome %+v, want the held row owed alone and one failure", o)
	}
}
