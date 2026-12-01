package writerhold

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
)

// prove names each --restored target that is no claim of the hub in one order, the targets'
// sorted, so its refusal, and the stop entry that records it, read the same on every run. The
// control is the loop over the --restored map as it stood, whose order Go varies from run to run.
func TestHoldProveNamesItsUnknownTargetsInOrder(t *testing.T) {
	read := map[string]string{holdtest.Claim(0): "7000000000000000000"}
	restored := map[string]string{holdtest.Claim(0): holdtest.Name(0)}
	var want []string
	for c := 'a'; c <= 'z'; c++ {
		target := fmt.Sprintf("claim-%c", c)
		restored[target] = "pvc-" + target
		want = append(want, "--restored names "+target+", which is no claim of the hub")
	}
	for range 10 {
		require.Equal(t, want, unclaimedRestored(restored, read))
	}
}
