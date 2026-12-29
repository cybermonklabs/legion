//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

//nolint:paralleltest // it installs block schemas for the whole process.
func TestAfterAnInstallTheStoredTextReadAndAResidentReadAgree(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	settleCurrentGeneration(t, service, id)
	closeDocumentRoom(t, service, id)
	var storedDigest string
	if err := service.store.Pool.QueryRow(t.Context(), `select f.schema_digest from artifact_version_forms f
		join artifact_versions v on v.id = f.version_id where v.artifact_id = $1 order by v.number desc limit 1`, id).Scan(&storedDigest); err != nil {
		t.Fatalf("read the stored spelling's schema: %v", err)
	}
	if storedDigest != pmdoc.ServedSchema().Digest() {
		t.Fatalf("the version's schema is %q, want the rendering's %q", storedDigest, pmdoc.ServedSchema().Digest())
	}
	installRespellingSchema(t)
	if err := service.warmLiveDocument(context.Background(), id); err != nil {
		t.Fatalf("load the room after the install: %v", err)
	}
	resident, _, err := service.TextWithBlocks(context.Background(), id)
	if err != nil {
		t.Fatalf("the resident read: %v", err)
	}
	text, _, err := service.TextWithToken(context.Background(), id)
	if err != nil {
		t.Fatalf("the text read: %v", err)
	}
	if !strings.Contains(resident, calloutKindDefault) {
		t.Fatalf("the install did not respell the resident text: %q", resident)
	}
	if text != resident {
		t.Errorf("the stored text read answered %q, resident %q; want one answer", text, resident)
	}
}
