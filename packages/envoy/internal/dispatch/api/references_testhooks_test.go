//go:build testhooks

package api

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A deploy that reads markdown differently moves an issue's references validator, however the
// answer itself comes out: the display parser version is hashed into it, so no ETag the build
// before it gave is matched by this one.
//
//nolint:paralleltest // it moves the process's display parser version (pmdoc.SetDisplayTreeVersionForTest).
func TestADeployOfANewDisplayParserVersionChangesTheIssueReferencesETag(t *testing.T) {
	handler, issueKey, _ := issueReferencesNameFixture(t)
	target := "/api/v1/issues/" + issueKey + "/references"
	before := listETagOf(t, listRead(t, handler, target, listReadOptions{trees: true}), "GET "+target)

	restore := pmdoc.SetDisplayTreeVersionForTest(pmdoc.DisplayTreeVersion + 1)
	defer restore()
	answered := listRead(t, handler, target, listReadOptions{trees: true, etag: before})
	what := fmt.Sprintf("GET %s at display parser version %d", target, pmdoc.DisplayTreeVersionNow())
	if got := listETagOf(t, answered, what); got == before {
		t.Errorf("%s answers the ETag %s the version before it gave", what, before)
	}
}
