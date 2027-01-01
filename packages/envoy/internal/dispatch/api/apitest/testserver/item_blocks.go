//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RequireCommentBlockText(t *testing.T, database *store.Store, commentID, blockID string, revision int, want *string) {
	t.Helper()
	got, found := apitest.CommentBlockText(t, database, commentID, blockID, revision)
	if !found || (got == nil) != (want == nil) || (got != nil && *got != *want) {
		t.Fatalf("text of %s at revision %d = %q (found %v, nil %v), want %q (nil %v)", blockID, revision, core.DerefForTest(got), found, got == nil, core.DerefForTest(want), want == nil)
	}
}
