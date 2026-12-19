package storetest

import (
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
)

// ownServer retains this package's optional-resource behavior. The shared
// pgcluster implementation enforces the platform socket-path limit and cleans up
// each isolated cluster.
func ownServer(t *testing.T) url.URL {
	t.Helper()
	return pgcluster.Start(t, false)
}
