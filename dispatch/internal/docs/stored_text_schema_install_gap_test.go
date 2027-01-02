//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs block schemas for the whole process.
func TestAfterAnInstallTheStoredTextReadAndAResidentReadAgree(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	settleCurrentGeneration(t, service, id)
	closeDocumentRoom(t, service, id)
	if storedDigest := latestVersionDigest(t, service, id); storedDigest != pmdoc.ServedSchema().Digest() {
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

// An install that overtakes an agent's edit after it rendered stamps the version the edit stores
// with the installed schema, whose whole render the version holds, and not with the schema the
// edit started under.
//
//nolint:paralleltest // it installs block schemas for the whole process.
func TestAVersionAcrossAnInstallNamesTheSchemaThatProducedItsText(t *testing.T) {
	useCalloutKindUncreatable(t)
	service, id := newResidentReadService(t, calloutsDocument)
	newRoomPeer(t, service, id, 1, reuseAlice, nil)
	waitForLandedAppends(t, service, id)
	started := pmdoc.ServedSchema()
	installAtFirstWriteCheck(t, service, pmdoctest.CalloutKindCreatableSince(t, 1))
	if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
		op := model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."}
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{op}, reuseAgent, nil); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, id, reuseAgent)
		return err
	}); err != nil {
		t.Fatalf("an edit an install overtook answered %v, want it taken", err)
	}
	installed := pmdoc.ServedSchema()
	if installed == started {
		t.Fatal("no install overtook the edit")
	}
	stored, digest := latestVersionMarkdown(t, service, id), latestVersionDigest(t, service, id)
	if strings.Count(stored, calloutKindDefault) != 2 || !strings.Contains(stored, "edited by an agent") {
		t.Fatalf("the edit stored %q, want the edit in the installed schema's spelling", stored)
	}
	if digest != installed.Digest() || digest == started.Digest() {
		t.Errorf("the version holding the installed schema's spelling names schema %q; want the installed %q, not the edit's first %q",
			digest, installed.Digest(), started.Digest())
	}
}
