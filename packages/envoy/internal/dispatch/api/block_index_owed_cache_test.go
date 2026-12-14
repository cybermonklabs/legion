package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The tests of the cache of the owed versions' block texts (refs.VersionTexts) stand in a file of
// their own: block_index_owed_test.go reads only what the routes answer, and is copied alone onto
// a build without that cache as the routes' negative control, where it must compile.

// A second references read of an owed version, of another of its blocks, parses that version no
// more: the server parses each owed version once for its process (refs.VersionTexts) and answers a
// later read of it from the block texts it holds.
func TestASecondReferencesReadOfAnOwedVersionParsesItNoMore(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	before := rig.served.owedVersionTexts.Parses()
	first := rig.readNode("?to= d1, the first read of the owed version", "d1", "alice")
	second := rig.readNode("?to= d0, the second read of the owed version", "d0", "alice")
	if parses := rig.served.owedVersionTexts.Parses() - before; parses != 1 {
		t.Fatalf("two references reads of version %d parsed it %d times, want once: the second answers from the texts the first parsed",
			rig.owed, parses)
	}
	if !strings.Contains(first.Text, "The heavy spec decides once.") || !strings.Contains(second.Text, "The spec keeps one decision.") {
		t.Fatalf("?to= d1 answers the text %q and ?to= d0 %q, want each decision's words", first.Text, second.Text)
	}
}

// Another server process reads an owed history a first one walked without parsing it again: the
// first process's read of d0 parses the owed version's text and each version between that a build
// before the listings table left with no listing, and records those versions' block sums
// (document_version_sums), and a second process on the same database answers the same version
// for d0 parsing only the owed version's text. Once the block-index reconciliation indexes the
// owed versions, their recorded sums are gone.
func TestAnotherProcessReadsAnOwedHistoryWithoutParsingItAgain(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	ctx := context.Background()
	for index := range 3 {
		number := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "spec.md",
			rig.secondVersion()+fmt.Sprintf("\nA paragraph of version %d after the owed one.\n", index+1)).Version.Number
		if index < 2 {
			if _, err := rig.database.Pool.Exec(ctx, `delete from document_version_listings where artifact_id = $1::uuid and version = $2`, rig.specID, number); err != nil {
				t.Fatalf("leave version %d as a build before the listings table leaves it: %v", number, err)
			}
		}
	}
	summed := func() int {
		t.Helper()
		var rows int
		if err := rig.database.Pool.QueryRow(ctx, `select count(*) from document_version_sums where artifact_id = $1::uuid and block_id is null`, rig.specID).Scan(&rows); err != nil {
			t.Fatalf("count the spec's recorded block sums: %v", err)
		}
		return rows
	}

	before := rig.served.owedVersionTexts.Parses()
	first := rig.readNode("?to= d0 in the first process", "d0", "alice")
	if parses := rig.served.owedVersionTexts.Parses() - before; parses != 3 {
		t.Fatalf("the first process's read of d0 parsed %d versions, want 3: the owed version's text and the two unlisted versions", parses)
	}
	if rows := summed(); rows != 2 {
		t.Fatalf("the first process's read recorded the block sums of %d versions, want the 2 unlisted ones", rows)
	}
	otherHandler, _, _, other := newRegisteredTestServer(t, testServerOptions{settle: time.Hour, store: rig.database})
	second := decodeBody[struct {
		Node model.GraphNode `json:"node"`
	}](t, wantStatus(t, "?to= d0 in the second process", referencesAt(t, otherHandler, "to", rig.address("d0"), "alice"), http.StatusOK)).Node
	if parses := other.owedVersionTexts.Parses(); parses != 1 {
		t.Fatalf("the second process's read of d0 parsed %d versions, want only the owed version's text", parses)
	}
	if first.ChangedVersion != 1 || second.ChangedVersion != first.ChangedVersion {
		t.Fatalf("d0 reads as changed in version %d in the first process and %d in the second, want 1 in both", first.ChangedVersion, second.ChangedVersion)
	}

	reconcileBlockIndexPass(t, rig.deps)
	if indexed := blockIndexVersion(t, rig.database, rig.specID); indexed == nil {
		t.Fatal("the reconciliation left the spec's block index owed")
	}
	if rows := summed(); rows != 0 {
		t.Fatalf("once the reconciliation indexes the owed versions the spec keeps %d recorded block sums, want none", rows)
	}
}
