//go:build testhooks

package writes_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
)

func takeSignals(t *testing.T, rooms *docstest.SignalRecorder, handler http.Handler, issueKey string) []roombus.Signal {
	t.Helper()
	fence := testserver.CreateIssueDocument(t, handler, issueKey, "fence-"+uuid.NewString()+".md", "Fence.\n")
	return rooms.TakeBefore(t, roombus.Signal{Room: fence.ID})
}
