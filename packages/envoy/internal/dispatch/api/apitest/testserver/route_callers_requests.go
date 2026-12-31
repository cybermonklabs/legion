//go:build testhooks

package testserver

import (
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func ReceivingRequestKey(t *testing.T, served *api.ServerForTest, prefix string) string {
	t.Helper()
	key := prefix + uuid.NewString()
	body, stop := core.ReceivingBodiesStartForTest(api.ServerReceivingForTest(served), *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: model.CanonicalLogin("alice"), Key: key}), io.NopCloser(strings.NewReader("arriving")), int64(len("arriving")))
	testcleanup.Add(t, stop)
	if _, err := io.CopyN(io.Discard, body, 3); err != nil {
		t.Fatalf("read the keyed body: %v", err)
	}
	return key
}
