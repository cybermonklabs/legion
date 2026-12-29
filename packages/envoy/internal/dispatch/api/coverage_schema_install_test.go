package api

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

type typedSchemaInstallDocs struct {
	docs.API
	artifact string
	after    func()
}

func (d *typedSchemaInstallDocs) TextWithBlocks(ctx context.Context, id string) (string, []model.ArtifactBlock, error) {
	markdown, blocks, err := d.API.TextWithBlocks(ctx, id)
	if err == nil && id == d.artifact && d.after != nil {
		d.after()
	}
	return markdown, blocks, err
}

//nolint:paralleltest // it installs the process-wide block schema during typed-block selection.
func TestCoverageRetriesTypedSelectionAndTreesTogether(t *testing.T) {
	for _, moves := range []int{0, 1, 2} {
		t.Run(string(rune('0'+moves))+"-moves", func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, handler, "COVSCHEMA", "Coverage under one schema", "::::requirement{#r}\n"+schemaCommentBody+"::::\n")
			target := "/api/v1/issues/" + issue.Key + "/coverage"
			before := schemaPageRequest(t, handler, target)
			if before.Code != http.StatusOK || !bytes.Contains(before.Body.Bytes(), []byte(`"text_tree"`)) {
				t.Fatalf("coverage fixture: %d %s", before.Code, before.Body.Bytes())
			}
			reads := 0
			wrapped := &typedSchemaInstallDocs{API: served.deps.Docs, artifact: issue.PrimaryArtifactID}
			served.deps.Docs = wrapped
			wrapped.after = func() {
				reads++
				if reads > moves {
					return
				}
				since := 1
				if reads == 2 {
					since = pmdoc.BuiltSchemaVersion() + 1
				}
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
					t.Error(err)
				}
			}
			response := schemaPageRequest(t, handler, target)
			wrapped.after = nil
			wantReads := 1
			if moves != 0 {
				wantReads = 2
			}
			if reads != wantReads {
				t.Fatalf("typed selection read %d times, want %d", reads, wantReads)
			}
			if moves == 2 {
				if response.Code != http.StatusServiceUnavailable || bytes.Contains(response.Body.Bytes(), []byte(`"requirements"`)) {
					t.Fatalf("two moves: %d %s, want a refusal without coverage", response.Code, response.Body.Bytes())
				}
				return
			}
			stable := schemaPageRequest(t, handler, target)
			if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), stable.Body.Bytes()) {
				t.Fatalf("coverage mixed attempts: %d %s; stable %d %s", response.Code, response.Body.Bytes(), stable.Code, stable.Body.Bytes())
			}
			if moves == 1 && bytes.Equal(before.Body.Bytes(), stable.Body.Bytes()) {
				t.Fatal("negative control: the fixture did not change its display under the effective install")
			}
		})
	}
}
