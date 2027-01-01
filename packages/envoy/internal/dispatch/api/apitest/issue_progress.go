//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ProgressOf(t *testing.T, handler http.Handler, key string) model.IssueProgress {
	t.Helper()
	_, progress := ReadIssuePart[model.IssueProgress](t, handler, key, "progress", "alice")
	return progress
}

func WantCount(t *testing.T, what string, got *model.ProgressCount, done, total int) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = null, want %d/%d", what, done, total)
	}
	if got.Done != done || got.Total != total {
		t.Fatalf("%s = %d/%d, want %d/%d", what, got.Done, got.Total, done, total)
	}
}
