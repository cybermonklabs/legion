//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
)

// UploadFileVersion uploads content as the first version of the file named name on issueKey,
// declared as contentType, holds the upload to 201, and answers the artifact's id and the
// version's number.
func UploadFileVersion(t *testing.T, handler http.Handler, issueKey, name, contentType string, content []byte) (string, int) {
	t.Helper()
	return UploadFileOver(t, handler, issueKey, name, contentType, content, nil)
}

// UploadFileOver is UploadFileVersion over the version that base names, if it names one.
func UploadFileOver(t *testing.T, handler http.Handler, issueKey, name, contentType string, content []byte, base map[string]string) (string, int) {
	t.Helper()
	fields := map[string]string{"name": name}
	if len(base) > 0 {
		fields["precondition"] = apitest.EncodeUploadBase(t, base)
	}
	response := apitest.MultipartRequest(t, handler, "/api/v2/artifacts?issue="+issueKey, fields, name, contentType, content, "alice")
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
