package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// owedReadVersion is the markdown of one version of the spec an owed-read row writes: decision d0
// with text d0, decision d1 holding reading g1 with text g1, and decision d2 with text other, which
// a row changes to make a version that leaves d0 and g1 alone. heavy puts the list past the block
// bound first, so the version's write leaves its blocks to the reconciliation. pasted names a
// block, d0 or g1, that the version holds twice byte for byte under its one parent, as a paste of
// the block beside itself stores it.
func owedReadVersion(heavy bool, d0, g1, other, pasted string) string {
	var markdown strings.Builder
	if heavy {
		for range itemsOverTheBlockBound {
			markdown.WriteString("- x\n")
		}
		markdown.WriteString("\n")
	}
	decision := ":::decision{#d0}\n" + d0 + "\n:::\n\n"
	reading := ":::reading{#g1}\n" + g1 + "\n:::\n"
	switch pasted {
	case "d0":
		decision += decision
	case "g1":
		reading += "\n" + reading
	}
	markdown.WriteString(decision)
	markdown.WriteString("::::decision{#d1}\nThe spec decides with a reading.\n\n" + reading + "::::\n\n")
	markdown.WriteString(":::decision{#d2}\n" + other + "\n:::\n")
	return markdown.String()
}

// writePastedVersion writes version number of document artifactID by its row, stamped with this
// build's renderer, as this build renders markdown, which holds block id twice, and with listed
// the listing a write records of that rendering (docs' listedBlock, each block's text sum
// included). No route stores a version that repeats an id (an upload mints a new id for the
// second holder), so the row and its listing are written here as the store would hold them.
func writePastedVersion(t *testing.T, database *store.Store, artifactID string, number int, markdown, id string, listed bool) {
	t.Helper()
	ctx := context.Background()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse version %d: %v", number, err)
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("render version %d: %v", number, err)
	}
	if held := blockIDsNamed(rendered, id); held != 2 {
		t.Fatalf("version %d renders %d blocks of id %s, want the two a paste leaves", number, held, id)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, renderer_version)
		select artifact_id, $2::integer, $3::text, authors, $4::integer from artifact_versions where artifact_id = $1::uuid and number = 1
	`, artifactID, number, rendered, pmdoc.RendererVersion); err != nil {
		t.Fatalf("write version %d by its row: %v", number, err)
	}
	if !listed {
		return
	}
	type listedBlock struct {
		ID         string                      `json:"id"`
		Type       string                      `json:"type"`
		From       int                         `json:"from"`
		To         int                         `json:"to"`
		Attributes []model.BlockAttributeValue `json:"attributes,omitempty"`
		Sum        string                      `json:"sum,omitempty"`
	}
	listing := make([]listedBlock, len(offsets))
	for index, offset := range offsets {
		listing[index] = listedBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To,
			Attributes: offset.Attributes, Sum: refs.BlockTextSum(rendered[offset.From:offset.To])}
	}
	encoded, err := json.Marshal(listing)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into document_version_listings (artifact_id, version, carried, blocks) values ($1, $2, false, $3)`,
		artifactID, number, encoded); err != nil {
		t.Fatalf("record the listing of version %d: %v", number, err)
	}
}

// blockIDsNamed is how many typed-block openers of markdown name id.
func blockIDsNamed(markdown, id string) int {
	return strings.Count(markdown, "{#"+id+"}") + strings.Count(markdown, "{#"+id+" ")
}

// The references read of a decision or a reading of a spec whose block index is owed answers no
// earlier version than the block-index reconciliation records, and no later one than the owed
// version: version 1, written with the issue and indexed by its own write, reads A; versions 2 and
// 3 are owed. Where versions 2 and 3 hold the block in the same bytes (A, A, A), the read answers
// version 1, which the reconciliation keeps. Where version 2 changed it and version 3 restored it
// (A, B, A), it answers version 3, which the reconciliation records. Where version 2 holds no
// markdown, or markdown the parse refuses (A, X, A), its history is unknown and the read answers
// the owed version, 3. Where version 2 holds the block twice under its one parent and version 3
// restores one copy (A, P, A), the reconciliation indexes the first copy of a listed version 2 and
// keeps version 1, which the read answers; it carries no row through an unlisted version 2 whose
// group of identical siblings changed its count, and records version 3, which the read answers.
// Where a version 4 holds A as version 3 does (A, B, A, A), the reconciliation records version 3
// and the read answers 3 or 4, the owed one, since a change between the indexed version and the
// owed one may leave the owed version standing. A listed version is uploaded through the route,
// which records its listing; an unlisted one is uploaded and its listing deleted, as a build
// before the listings table leaves it; a version with no markdown or with refused markdown is
// written by its row alone, since the route writes neither.
func TestTheOwedReadOfABlockAnswersNoEarlierVersionThanTheReconciliationRecords(t *testing.T) {
	t.Parallel()
	const a, b = "The text the block starts with.", "The text the block changes to."
	type kind int
	const (
		listed kind = iota
		unlisted
		noMarkdown
		refused
		pastedListed
		pastedUnlisted
	)
	for _, block := range []string{"d0", "g1"} {
		for _, row := range []struct {
			name   string
			second kind
			text   string
			third  kind
			fourth bool
			// records is the version the reconciliation records, where the row fixes it.
			records int
			want    []int
		}{
			{"A, A, A listed", listed, a, listed, false, 1, []int{1}},
			{"A, A, A unlisted", unlisted, a, unlisted, false, 1, []int{1}},
			{"A, B, A listed", listed, b, listed, false, 3, []int{3}},
			{"A, B, A unlisted", unlisted, b, unlisted, false, 3, []int{3}},
			{"A, B, A, A listed", listed, b, listed, true, 3, []int{3, 4}},
			{"A, X, A with no markdown", noMarkdown, a, listed, false, 0, []int{3}},
			{"A, X, A refused by the parse", refused, a, listed, false, 0, []int{3}},
			{"A, P, A listed", pastedListed, a, listed, false, 1, []int{1}},
			{"A, P, A unlisted", pastedUnlisted, a, unlisted, false, 3, []int{3}},
		} {
			t.Run(block+" "+row.name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
				texts := func(text string) (string, string) {
					if block == "d0" {
						return text, a
					}
					return a, text
				}
				issue := createInteractionIssue(t, handler, "OWED", "An owed read", owedReadVersion(false, a, a, "First.", ""))
				spec, specID := "dispatch://"+issue.Key+"/spec", issue.PrimaryArtifactID
				if indexed := blockIndexVersion(t, database, specID); indexed == nil || *indexed != 1 {
					t.Fatalf("the spec's first version is indexed at %v, want version 1", indexed)
				}
				write := func(number int, k kind, d0Text, g1Text, other string) {
					t.Helper()
					switch k {
					case listed, unlisted:
						if got := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "spec.md", owedReadVersion(true, d0Text, g1Text, other, "")).Version.Number; got != number {
							t.Fatalf("the upload wrote version %d, want %d", got, number)
						}
						if k == unlisted {
							if _, err := database.Pool.Exec(ctx, `delete from document_version_listings where artifact_id = $1::uuid and version = $2`, specID, number); err != nil {
								t.Fatalf("delete the listing of version %d: %v", number, err)
							}
						}
					case pastedListed, pastedUnlisted:
						writePastedVersion(t, database, specID, number, owedReadVersion(true, d0Text, g1Text, other, block), block, k == pastedListed)
					case noMarkdown, refused:
						var markdown *string
						if k == refused {
							refusedText := owedReadVersion(true, d0Text, g1Text, other, "") + "\n| one | two |\n| --- | --- |\n| 1 | 2 | 3 |\n"
							markdown = &refusedText
						}
						if _, err := database.Pool.Exec(ctx, `
							insert into artifact_versions (artifact_id, number, markdown, authors)
							select artifact_id, $2::integer, $3::text, authors from artifact_versions where artifact_id = $1::uuid and number = 1
						`, specID, number, markdown); err != nil {
							t.Fatalf("write version %d by its row alone: %v", number, err)
						}
					}
				}
				d0Two, g1Two := texts(row.text)
				write(2, row.second, d0Two, g1Two, "Second.")
				write(3, row.third, a, a, "Third.")
				owed := 3
				if row.fourth {
					owed = 4
					write(4, row.third, a, a, "Fourth.")
				}
				if indexed := blockIndexVersion(t, database, specID); indexed != nil {
					t.Fatalf("the spec is indexed at version %d, want its block index owed", *indexed)
				}
				address := refs.BlockRef(spec, block)
				read := func(name string) int {
					t.Helper()
					var answers []int
					for _, route := range []string{"/api/v1/references", "/api/v2/references"} {
						answers = append(answers, decodeBody[struct {
							Node struct {
								ChangedVersion int `json:"changed_version"`
							} `json:"node"`
						}](t, wantStatus(t, name+" through "+route, dispatchRequest(t, handler, http.MethodGet, route+"?to="+url.QueryEscape(address), nil, "alice"), http.StatusOK)).Node.ChangedVersion)
					}
					if answers[0] != answers[1] {
						t.Fatalf("%s: the v1 route answers version %d and the v2 route version %d", name, answers[0], answers[1])
					}
					return answers[0]
				}
				owedRead := read("?to= " + block + " while owed")
				for passes := 0; ; passes++ {
					if indexed := blockIndexVersion(t, database, specID); indexed != nil && *indexed == owed {
						break
					}
					if passes == 5 {
						t.Fatalf("the reconciliation left the spec indexed at %v after %d passes, want version %d", blockIndexVersion(t, database, specID), passes, owed)
					}
					reconcileBlockIndexPass(t, deps)
				}
				recorded := read("?to= " + block + " once indexed")
				if row.records != 0 && recorded != row.records {
					t.Errorf("the reconciliation records %s at version %d, want version %d", block, recorded, row.records)
				}
				if owedRead < recorded || owedRead > owed {
					t.Errorf("the owed read answers %s at version %d, and the reconciliation records version %d: want a version from %d to %d, the owed one",
						block, owedRead, recorded, recorded, owed)
				}
				if !slices.Contains(row.want, owedRead) {
					t.Errorf("the owed read answers %s at version %d, want one of %v", block, owedRead, row.want)
				}
			})
		}
	}
}

// The owed read of decision d0 of the owed spec rig answers no earlier version than the
// reconciliation records once it indexes version 4: the spec's version 1 is indexed and its
// version 2 owed (newOwedSpecRig), both holding d0 as A, and versions 3 and 4, uploaded past the
// block bound so each leaves the index owed, each change decision d1 so every upload writes a
// version. Where d0 reads A, A, B, A, version 3's change and version 4's exact revert, the
// reconciliation records version 4; the unchanged and kept-change rows hold version 1 and 3.
func TestTheOwedReadOfARevertedDecisionAnswersNoEarlierVersionThanTheReconciliation(t *testing.T) {
	t.Parallel()
	const keptD0, changedD0 = "The spec keeps one decision.", "The spec changes its one decision."
	const d1 = "The heavy spec decides once."
	for _, row := range []struct {
		name string
		// third and fourth say whether versions 3 and 4 hold d0 changed (B) rather than as A.
		third, fourth bool
		// want is the changed version the reconciliation records for d0.
		want int
	}{
		{name: "A A A A, unchanged", third: false, fourth: false, want: 1},
		{name: "A A B B, a kept change", third: true, fourth: true, want: 3},
		{name: "A A B A, a change then its exact revert", third: true, fourth: false, want: 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOwedSpecRig(t)
			if rig.owed != 2 {
				t.Fatalf("the rig's owed version is %d, want 2", rig.owed)
			}
			second := rig.secondVersion()
			if !strings.Contains(second, keptD0) || !strings.Contains(second, d1) {
				t.Fatalf("the spec's second version holds no %q or no %q", keptD0, d1)
			}
			version := func(number int, isB bool) string {
				markdown := strings.Replace(second, d1, d1+" Edit "+string(rune('0'+number))+".", 1)
				if isB {
					markdown = strings.Replace(markdown, keptD0, changedD0, 1)
				}
				return markdown
			}
			for _, next := range []struct {
				number int
				isB    bool
			}{{3, row.third}, {4, row.fourth}} {
				uploaded := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "spec.md", version(next.number, next.isB))
				if uploaded.Artifact.ID != rig.specID || uploaded.Version.Number != next.number {
					t.Fatalf("the upload wrote document %s version %d, want the spec %s version %d",
						uploaded.Artifact.ID, uploaded.Version.Number, rig.specID, next.number)
				}
				if indexed := blockIndexVersion(t, rig.database, rig.specID); indexed != nil {
					t.Fatalf("the upload of version %d left the spec indexed at %d, want its block index owed", next.number, *indexed)
				}
			}
			before := rig.readNode("?to= d0 while owed", "d0", "alice")
			for range 8 {
				if indexed := blockIndexVersion(t, rig.database, rig.specID); indexed != nil && *indexed == 4 {
					break
				}
				reconcileBlockIndexPass(t, rig.deps)
			}
			if indexed := blockIndexVersion(t, rig.database, rig.specID); indexed == nil || *indexed != 4 {
				t.Fatalf("the reconciliation left the spec indexed at %v, want version 4", indexed)
			}
			after := rig.readNode("?to= d0 once indexed", "d0", "alice")
			if after.ChangedVersion != row.want {
				t.Errorf("the reconciliation records d0 changed at version %d, want %d", after.ChangedVersion, row.want)
			}
			if before.ChangedVersion < after.ChangedVersion {
				t.Errorf("while owed d0 answers changed version %d, earlier than %d, which the reconciliation records",
					before.ChangedVersion, after.ChangedVersion)
			}
		})
	}
}
