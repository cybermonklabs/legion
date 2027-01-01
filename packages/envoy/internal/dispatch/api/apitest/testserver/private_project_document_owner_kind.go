//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (place DocumentPlace) OtherKindPath(pattern string) string {
	swapped := place
	swapped.Issue, swapped.Project = place.Project, place.Issue
	swapped.IssueSlug, swapped.DocumentSlug = place.DocumentSlug, place.IssueSlug
	return swapped.Path(pattern)
}

func (rig *PrivateDocumentRig) DocumentState(t *testing.T) string {
	t.Helper()
	var state strings.Builder
	for _, path := range []string{
		rig.Private.Path("/api/v1/issues/{key}/artifacts/{slug}"), rig.Private.Path("/api/v1/issues/{key}/artifacts/{slug}/text"),
		rig.Private.Path("/api/v1/projects/{key}/artifacts/{slug}"), rig.Private.Path("/api/v1/projects/{key}/artifacts/{slug}/text"),
	} {
		read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, apitest.BrokerTestPerson)
		apitest.RequireTaken(t, "read "+path, read, http.StatusOK)
		fmt.Fprintf(&state, "%s: %s\n", path, apitest.ReadTimeField.ReplaceAllString(read.Body.String(), ""))
	}
	var versions, updates, events int64
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.project_key = $1),
		       (select count(*) from doc_updates u join artifacts a on a.id = u.artifact_id where a.project_key = $1),
		       (select count(*) from events e where e.project_key = $1
		          or e.issue_key in (select key from issues where project_key = $1)
		          or e.artifact_id in (select id from artifacts where project_key = $1))
	`, rig.Private.Project).Scan(&versions, &updates, &events); err != nil {
		t.Fatalf("count the rows stored for the private project's documents: %v", err)
	}
	fmt.Fprintf(&state, "artifact_versions: %d, doc_updates: %d, events: %d\n", versions, updates, events)
	return state.String()
}

func (rig *PrivateDocumentRig) AwaitHandbookAskOpened(t *testing.T, place DocumentPlace) {
	t.Helper()
	path := place.Path("/api/v1/projects/{key}/artifacts/{slug}/text")
	testwait.Until(t, "the settlement that opens the ask of "+path, func() (string, bool) {
		read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, apitest.BrokerTestPerson)
		apitest.RequireTaken(t, "read "+path, read, http.StatusOK)
		for _, ask := range apitest.DecodeBody[struct {
			Asks []struct {
				BlockID string `json:"block_id"`
				State   string `json:"state"`
			} `json:"asks"`
		}](t, read).Asks {
			if ask.BlockID == apitest.HandbookQuestion && ask.State != "" {
				return read.Body.String(), true
			}
		}
		return read.Body.String(), false
	})
}
