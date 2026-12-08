package storetest

import (
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
)

// ownServer retains this package's optional-resource behavior. The cluster
// implementation is shared with the required role/bootstrap and command tests.
func ownServer(t *testing.T) url.URL {
	t.Helper()
	return pgcluster.Start(t, false)
}
