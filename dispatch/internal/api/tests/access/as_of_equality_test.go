//go:build testhooks

package access_test

import (
	"log/slog"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func newAsOfRigLoggingTo(t *testing.T, logger *slog.Logger) *testserver.AsOfRig {
	t.Helper()
	return testserver.NewTracedAsOfRig(t, testserver.TestServerOptions{Logger: logger})
}
