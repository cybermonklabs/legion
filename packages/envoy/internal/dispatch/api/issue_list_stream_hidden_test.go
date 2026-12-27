package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// The answers of a reader who does not see every project are held whole to hide what they name
// (actorAnswer). A streamed listing hides it in each block instead, so its first rows go out before
// its last are read.
func TestAnUnpagedListingIsStreamedToAReaderWithAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	const rows = 4
	for row := range rows {
		rig.issue(t, brokerTestProject, fmt.Sprintf("Row %d %s", row, strings.Repeat("of the listing ", 20)), nil)
	}
	hidden := rig.issue(t, privateTestProject, "A row of the hidden project", nil)
	rig.makePrivate(t)

	setIssueStreamBlockSize(rig.served, rows/2)
	response := httptest.NewRecorder()
	early := ""
	setIssueStreamBeforeFetch(rig.served, func(_ context.Context, fetch int, _ pgx.Tx) error {
		if fetch == 2 {
			early = response.Body.String()
		}
		return nil
	})
	rig.handler.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, "/api/v1/issues", nil, "bob"))
	requireTaken(t, "list the issues", response, http.StatusOK)
	if !strings.HasPrefix(early, `[{`) {
		t.Errorf("before the second fetch the reader holds %q, want the first block's rows", early)
	}
	if issues := decodeBody[[]displaymodel.IssueSummary](t, response); len(issues) != rows {
		t.Errorf("the listing answered %d issues, want the visible project's %d", len(issues), rows)
	}
	if strings.Contains(response.Body.String(), hidden) {
		t.Errorf("the listing names %s, an issue of the hidden project", hidden)
	}
}
