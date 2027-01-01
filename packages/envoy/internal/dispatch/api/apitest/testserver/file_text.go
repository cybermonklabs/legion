//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/hubtest"
)

// UploadFileVersion uploads content as the next version of the file named name on issueKey,
// declared as contentType, holds the upload to 201, and answers the artifact's id and the
// version's number.
func UploadFileVersion(t *testing.T, handler http.Handler, issueKey, name, contentType string, content []byte) (string, int) {
	t.Helper()
	response := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{"name": name}, name, contentType, content, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	created := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, response)
	if created.Artifact.Kind != "file" {
		t.Fatalf("upload %s stored a %s, want a file", name, created.Artifact.Kind)
	}
	return created.Artifact.ID, created.Version.Number
}

func StartFileTextExtractor(t *testing.T, database *store.Store, objects files.Store) {
	t.Helper()
	wakes := hubtest.Wakes(t, database, events.SearchQueueChannel, events.SearchQueueChannel, processes.MembershipChannel)
	apitest.RunUntilStopped(t, database, func(ctx context.Context, database *store.Store) {
		documents.RunFileTextExtractor(ctx, database, objects, "", documents.FileTextWakes{Fresh: wakes[0], Backlog: wakes[1], Membership: wakes[2]})
	})
}
