//go:build testhooks

package apitest

import (
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

func ReceivingRequestKey(t *testing.T, set func(*testing.T, sidebyside.State), prefix string) string {
	t.Helper()
	key := prefix + uuid.NewString()
	set(t, sidebyside.State{Receiving: &sidebyside.Receiving{Login: "alice", Key: key, Read: 3, Length: int64(len("arriving"))}})
	return key
}
