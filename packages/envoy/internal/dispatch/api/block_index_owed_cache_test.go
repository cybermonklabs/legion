package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// A references read of a decision whose document's block index stands one version below the owed
// one answers the last change the reconciliation records for it where only the spelling moved.
// Version 1 spells the decision's list with this build's bullet. Version 2, another renderer's,
// spells it with the other bullet and is indexed in its own bytes, so the decision keeps version 1
// and its row holds version 2's slice. Version 3, this build's, spells the list as version 1 did:
// the decision reads the same in versions 2 and 3, so the read keeps version 1, as the
// reconciliation does once it indexes version 3. The read parses version 3 for the decision's text
// and version 2 whole, each once for the process, and a second read parses nothing. A real change
// one version on, and the same respelling two versions on, answer the owed version; the second
// parses no version but the owed one.
func TestAnOwedReadKeepsADecisionTheNextVersionOnlyRespelled(t *testing.T) {
	t.Parallel()
	type later struct {
		// other writes the version as another renderer does, with the other bullet; last is the
		// words of the list's last item.
		other bool
		last  string
	}
	for _, row := range []struct {
		name     string
		versions []later
		kept     bool
		parses   uint64
	}{
		{name: "respelled one version on", versions: []later{{last: "bravo"}}, kept: true, parses: 2},
		{name: "changed one version on", versions: []later{{last: "brava"}}, parses: 2},
		{name: "respelled two versions on", versions: []later{{other: true, last: "bravo"}, {last: "bravo"}}, parses: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
			issue := createInteractionIssue(t, handler, "OWED", "A respelled decision",
				":::decision{#d0}\nThe spec keeps one decision:\n\n- alpha\n- bravo\n:::\n")
			rig := owedSpecRig{t: t, handler: handler, database: database, deps: deps, served: served, issue: issue.Key,
				spec: "dispatch://" + issue.Key + "/spec", specID: issue.PrimaryArtifactID}
			var first string
			if err := database.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1::uuid and number = 1`,
				rig.specID).Scan(&first); err != nil {
				t.Fatalf("read version 1 of the spec: %v", err)
			}
			write := func(stamp int, markdown string) {
				t.Helper()
				rig.owed++
				if _, err := database.Pool.Exec(ctx, `
					insert into artifact_versions (artifact_id, number, markdown, authors, renderer_version)
					values ($1::uuid, $2, $3, '[{"kind":"user","id":"alice"}]', $4)
				`, rig.specID, rig.owed, markdown, stamp); err != nil {
					t.Fatalf("write version %d of the spec: %v", rig.owed, err)
				}
			}
			rig.owed = 1
			respelled := otherBullets(t, first)
			write(pmdoc.RendererVersion-1, respelled)
			if _, err := database.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1::uuid`, rig.specID); err != nil {
				t.Fatalf("settle the spec: %v", err)
			}
			rig.reconcile()
			var sum string
			var changed int
			var changedAt time.Time
			if err := database.Pool.QueryRow(ctx, `
				select text_sha256, changed_version, changed_at from document_blocks where artifact_id = $1::uuid and block_id = 'd0'
			`, rig.specID).Scan(&sum, &changed, &changedAt); err != nil {
				t.Fatalf("read the row of d0: %v", err)
			}
			if sum != refs.BlockTextSum(strings.TrimSuffix(respelled, "\n")) || changed != 1 {
				t.Fatalf("version 2 leaves d0's row at version %d with sum %s; the test needs version 1 kept and version 2's own bytes, %q",
					changed, sum, respelled)
			}
			for _, version := range row.versions {
				markdown, stamp := strings.Replace(first, "bravo", version.last, 1), pmdoc.RendererVersion
				if version.other {
					markdown, stamp = otherBullets(t, markdown), pmdoc.RendererVersion-1
				}
				write(stamp, markdown)
			}

			before := served.owedVersionTexts.Parses()
			cold := rig.readNode("?to= d0, the first read of the owed version", "d0", "alice")
			parsed := served.owedVersionTexts.Parses() - before
			warm := rig.readNode("?to= d0 again", "d0", "alice")
			if again := served.owedVersionTexts.Parses() - before - parsed; parsed != row.parses || again != 0 {
				t.Errorf("the first read of d0 at owed version %d parsed %d versions and the second %d, want %d and none",
					rig.owed, parsed, again, row.parses)
			}
			wantVersion := rig.owed
			if row.kept {
				wantVersion = 1
			}
			for _, read := range []struct {
				name string
				node model.GraphNode
			}{{"the first read", cold}, {"the second read", warm}} {
				node := read.node
				if node.ChangedVersion != wantVersion || node.ParentVersion == nil || *node.ParentVersion != wantVersion ||
					!strings.Contains(node.Text, "The spec keeps one decision:") {
					t.Errorf("%s of d0 at owed version %d answers changed version %d with the text %q, want version %d",
						read.name, rig.owed, node.ChangedVersion, node.Text, wantVersion)
				}
				if row.kept && (node.ChangedAt == nil || !node.ChangedAt.Equal(changedAt)) {
					t.Errorf("%s of d0 answers changed_at %v, want %s, the time of the change the index records", read.name, node.ChangedAt, changedAt)
				}
			}
			if !row.kept {
				return
			}
			rig.reconcile()
			if indexed := rig.readNode("?to= d0 once indexed", "d0", "alice"); indexed.ChangedVersion != 1 || indexed.ChangedAt == nil ||
				!indexed.ChangedAt.Equal(changedAt) {
				t.Errorf("?to= d0 once version %d is indexed answers changed version %d at %v, want version 1 at %s, as the owed read did",
					rig.owed, indexed.ChangedVersion, indexed.ChangedAt, changedAt)
			}
		})
	}
}

// otherBullets is markdown, whose list this build writes, with each item's bullet the other one,
// as only another renderer's spelling holds it.
func otherBullets(t *testing.T, markdown string) string {
	t.Helper()
	switch {
	case strings.Contains(markdown, "\n- alpha\n"):
		return strings.ReplaceAll(markdown, "\n- ", "\n* ")
	case strings.Contains(markdown, "\n* alpha\n"):
		return strings.ReplaceAll(markdown, "\n* ", "\n- ")
	}
	t.Fatalf("%q holds no list item alpha", markdown)
	return ""
}
