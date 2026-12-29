//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestResultForChildCheckSkipsUnindexedApprovedAncestor(t *testing.T) {
	t.Parallel()
	const (
		bound   = 20
		project = "RESPA"
	)
	handler, database, deps := newTestServer(t, testServerOptions{deferBlockIndexBlocks: bound})
	parent := createInteractionIssue(t, handler, project, "Parent with unindexed approval", "A spec\n")
	publishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	owner := "/api/v1/issues/" + parent.Key
	padding := "\n" + strings.Repeat("- item\n", bound)
	document := uploadDocument(t, handler, owner, "verification.md",
		checkStatesBlock("parent", ciCheckOrdinary, "The parent check runs.")+padding).Artifact.ID
	approveVersion(t, handler, document, "alice", 1)
	uploadDocument(t, handler, owner, "verification.md",
		checkStatesBlock("parent", ciCheckOrdinary, "The parent check prints a receipt.")+padding)
	reconcileBlockIndexPass(t, deps)
	requireIndexedAt(t, database, document, 2)
	var indexed bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = 1)
	`, document).Scan(&indexed); err != nil || indexed {
		t.Fatalf("the parent's approved version was indexed = %t (%v), want only the draft indexed", indexed, err)
	}

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Child", "parent": parent.Key, "force": true}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create child of %s: status=%d body=%s", parent.Key, response.Code, response.Body.String())
	}
	child := decodeBody[model.Issue](t, response)
	uploadDocument(t, handler, "/api/v1/issues/"+child.Key, "verification.md",
		checkStatesBlock("child", ciCheckOrdinary, "The child check runs."))
	recorded := recordStored(t, handler, child.Key, "child", headCommit)
	if recorded.CheckIssueKey != child.Key {
		t.Errorf("result attaches to %s, want the child's own check on %s", recorded.CheckIssueKey, child.Key)
	}

	for _, tc := range []struct {
		name     string
		markdown *string
		missing  bool
		code     int
		refusal  string
	}{
		{"newer content", new(tourNewerContentVersion), false, http.StatusConflict, apicode.DocNewerContent.V1Name()},
		{"missing Markdown", nil, false, http.StatusInternalServerError, ""},
		{"missing version", nil, true, http.StatusInternalServerError, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.markdown == nil {
				if _, err := database.Pool.Exec(t.Context(), `
					delete from artifact_version_forms f using artifact_versions v
					where f.version_id = v.id and v.artifact_id = $1 and v.number = 1
				`, document); err != nil {
					t.Fatal(err)
				}
			}
			if tc.missing {
				if _, err := database.Pool.Exec(t.Context(), `
					delete from artifact_versions where artifact_id = $1 and number = 1
				`, document); err != nil {
					t.Fatal(err)
				}
			} else if _, err := database.Pool.Exec(t.Context(), `
				update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
			`, document, tc.markdown); err != nil {
				t.Fatal(err)
			}
			body := resultBody("parent", "pass", headCommit, nil)
			for _, got := range []*httptest.ResponseRecorder{
				dispatchRequest(t, handler, http.MethodGet, owner+"/results", nil, "alice"),
				recordResult(t, handler, parent.Key, body),
			} {
				if got.Code != tc.code || !strings.Contains(got.Body.String(), tc.refusal) ||
					strings.Contains(got.Body.String(), apicode.BlockIndexOwed.V1Name()) {
					t.Errorf("unusable approval: status=%d body=%s, want %d %s, not block index owed",
						got.Code, got.Body.String(), tc.code, tc.refusal)
				}
			}
			written := recordStored(t, handler, child.Key, "child", headCommit)
			if written.CheckIssueKey != child.Key {
				t.Errorf("result attaches to %s, want child's own check on %s", written.CheckIssueKey, child.Key)
			}
		})
	}
}
