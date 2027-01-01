//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var UploadOwners = []apitest.UploadOwner{
	{
		Name: "issue",
		Path: func(issue model.Issue) string { return "/api/v1/issues/" + issue.Key + "/artifacts" },
		Hold: func(ctx context.Context, tx pgx.Tx, issue model.Issue) error {
			return store.LockOwner(ctx, tx, store.IssueOwner(issue.Key))
		},
	},
	{
		Name: "project",
		Path: func(model.Issue) string { return "/api/v1/projects/TEST/artifacts" },
		Hold: func(ctx context.Context, tx pgx.Tx, _ model.Issue) error {
			return docs.LockProjectArtifacts(ctx, tx, "TEST")
		},
	},
	{
		Name: "agent conversation",
		Path: func(model.Issue) string { return "/api/v1/agents/" + apitest.AgentSession + "/artifacts" },
		Hold: func(ctx context.Context, tx pgx.Tx, _ model.Issue) error {
			return documentkit.LockAgentArtifactsForTest(ctx, tx, apitest.AgentSession)
		},
	},
}

type FileUpload struct {
	Handler  http.Handler
	Database *store.Store
	File     apitest.UploadedFile
	Owner    apitest.UploadOwner
	Issue    model.Issue
	Memory   *filestest.Memory
}

func (c FileUpload) Upload(t *testing.T, content []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	fields := map[string]string{"name": c.File.Name}
	if token != "" {
		fields["precondition"] = apitest.EncodeUploadBase(t, map[string]string{"document": token})
	}
	return apitest.MultipartRequest(t, c.Handler, c.Owner.Path(c.Issue), fields, c.File.Name, c.File.ContentType, content, "alice")
}

func (c FileUpload) Create(t *testing.T) (string, string) {
	t.Helper()
	created := c.Upload(t, c.File.First, "")
	if created.Code != http.StatusCreated {
		t.Fatalf("first upload of %s = %d (want 201), body=%s", c.File.Name, created.Code, created.Body.String())
	}
	artifactID := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact.ID
	versions := apitest.ReadVersions(t, c.Handler, artifactID)
	if len(versions) != 1 || versions[0].Token == nil || *versions[0].Token != apitest.FileVersionTokenOf(c.File.First) {
		t.Fatalf("the read states versions %+v, want version 1 carrying token %s", versions, apitest.FileVersionTokenOf(c.File.First))
	}
	return artifactID, *versions[0].Token
}

func ForEachFileUpload(t *testing.T, check func(t *testing.T, c FileUpload)) {
	for _, file := range apitest.UploadedFiles {
		for _, owner := range UploadOwners {
			for _, withStore := range []bool{false, true} {
				name := file.Name + "/" + owner.Name + "/in its row"
				if withStore {
					name = file.Name + "/" + owner.Name + "/in a file store"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					options := TestServerOptions{DocumentClock: clocktest.New(time.Now())}
					var memory *filestest.Memory
					if withStore {
						memory = filestest.NewMemory()
						options.Files = memory
					}
					handler, database, _ := NewTestServer(t, options)
					issue := apitest.CreateArtifactIssue(t, handler)
					check(t, FileUpload{handler, database, file, owner, issue, memory})
				})
			}
		}
	}
}
