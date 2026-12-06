package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAQuotedCommentRefusesAMalformedAnchor(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "left hit right\n")
	read := r.read(t)
	id, words := read.block(t, 0)
	prefix, quote, suffix := "left ", strings.TrimSuffix(strings.TrimPrefix(words, "left "), " right"), " right"
	place := quotedPlace(id, id, prefix, suffix)
	version := read.pinnedVersion(t)
	for _, test := range []struct {
		name, member string
		change       func(map[string]any)
	}{
		{"missing quote", "quote", func(a map[string]any) { delete(a, "quote") }},
		{"empty quote", "quote", func(a map[string]any) { a["quote"] = "" }},
		{"missing artifact", "artifact", func(a map[string]any) { delete(a, "artifact") }},
		{"token and version", "token", func(a map[string]any) { a["version"] = version }},
		{"no token or version", "token", func(a map[string]any) { delete(a, "token") }},
		{"token without its prefix", "token", func(a map[string]any) { a["token"] = strings.TrimPrefix(read.Token, "sha256:") }},
		{"short token", "token", func(a map[string]any) { a["token"] = read.Token[:len(read.Token)-1] }},
		{"nonhex token", "token", func(a map[string]any) { a["token"] = read.Token[:len(read.Token)-1] + "z" }},
		{"token without place", "place", func(a map[string]any) { delete(a, "place") }},
		{"token with occurrence", "occurrence", func(a map[string]any) { a["occurrence"] = 0 }},
		{"version with place and occurrence", "occurrence", func(a map[string]any) {
			delete(a, "token")
			a["version"], a["occurrence"] = version, 0
		}},
		{"version without place or occurrence", "occurrence", func(a map[string]any) {
			delete(a, "token")
			delete(a, "place")
			a["version"] = version
		}},
		{"negative occurrence", "occurrence", func(a map[string]any) {
			delete(a, "token")
			delete(a, "place")
			a["version"], a["occurrence"] = version, -1
		}},
		{"empty first block", "first_block", func(a map[string]any) { a["place"] = quotedPlace("", id, prefix, suffix) }},
		{"empty last block", "last_block", func(a map[string]any) { a["place"] = quotedPlace(id, "", prefix, suffix) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			anchor := quotedToken("spec", quote, read.Token, place)
			test.change(anchor)
			r.refuses(t, r.issueRoute(), quotedBody(anchor), http.StatusBadRequest, "INVALID_ANCHOR", test.member)
		})
	}
	t.Run("legacy anchor without quoted", func(t *testing.T) {
		r.refuses(t, r.issueRoute(), map[string]any{"body": "No quoted member", "anchor": map[string]any{
			"artifact": "spec", "quote": quote,
		}}, http.StatusBadRequest, "INVALID_ANCHOR", "quoted")
	})
	for _, member := range []string{"reply_to", "reply_to_block", "ask_id"} {
		t.Run(member, func(t *testing.T) {
			body := quotedBody(quotedToken("spec", quote, read.Token, place))
			body[member] = "00000000-0000-4000-8000-000000000001"
			r.refuses(t, r.issueRoute(), body, http.StatusBadRequest, "INVALID_COMMENT")
		})
	}
}

// A place's prefix and suffix are each at most 256 characters, Unicode code points counted as
// sent: one more is refused by its member's name and writes nothing, though the text around the
// quote holds it, and 256 lands. Each é is one code point and two bytes, so a bound counted in
// bytes would refuse the 256.
func TestAQuotedCommentBoundsItsPrefixAndSuffixInCharacters(t *testing.T) {
	t.Parallel()
	side := strings.Repeat("é", 300)
	r := newQuotedCommentRig(t, side+" hit "+side+"\n")
	read := r.read(t)
	id, words := read.block(t, 0)
	if words != side+" hit "+side {
		t.Fatalf("served block = %q, want 300 é on each side of hit", words)
	}
	prefix := func(characters int) string { return strings.Repeat("é", characters-1) + " " }
	suffix := func(characters int) string { return " " + strings.Repeat("é", characters-1) }
	for _, test := range []struct {
		name, member, prefix, suffix string
	}{
		{"a prefix of 257 characters", "quoted.place.prefix", prefix(257), suffix(256)},
		{"a suffix of 257 characters", "quoted.place.suffix", prefix(256), suffix(257)},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := quotedBody(quotedToken("spec", "hit", read.Token, quotedPlace(id, id, test.prefix, test.suffix)))
			r.refuses(t, r.issueRoute(), body, http.StatusBadRequest, "INVALID_ANCHOR", test.member, "at most 256 characters")
		})
	}
	r.lands(t, r.issueRoute(), quotedToken("spec", "hit", read.Token, quotedPlace(id, id, prefix(256), suffix(256))),
		quotedMarkPiece{id, side + " ", "hit"})
}

func TestAQuotedCommentLandsOnTheQuotedOccurrenceAfterItsBlockMoved(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "hit beside ash\n\nhit beside oak\n")
	read := r.read(t)
	a, first := read.block(t, 0)
	b, second := read.block(t, 1)
	quote, suffix, _ := strings.Cut(second, " ")
	r.edit(t, map[string]any{"op": "move", "block": a, "after": second})
	moved := r.read(t)
	requireSourceIDs(t, moved.Tree, []string{b, a})
	if _, words := moved.block(t, 1); words != first {
		t.Fatalf("moved spec's second block = %q, want %q", words, first)
	}
	r.lands(t, r.issueRoute(), quotedToken("spec", quote, read.Token, quotedPlace(b, b, "", " "+suffix)), quotedMarkPiece{b, "", quote})
}

func TestAQuotedCommentTellsSwappedIdenticalParagraphsApartByTheirIDs(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "left hit right\n\nleft hit right\n")
	read := r.read(t)
	a, first := read.block(t, 0)
	b, second := read.block(t, 1)
	if a == b || first != second {
		t.Fatalf("need two IDs and one paragraph text, got %q (%q) and %q (%q)", a, first, b, second)
	}
	peer := r.peer(t)
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children[0], tree.Children[1] = tree.Children[1], tree.Children[0]
		return nil
	})
	peer.barrier(t)
	swapped := r.read(t)
	requireSourceIDs(t, swapped.Tree, []string{b, a})
	if swapped.Token != read.Token {
		t.Fatalf("token changed when identical paragraphs swapped: %q -> %q", read.Token, swapped.Token)
	}
	r.lands(t, r.issueRoute(), quotedToken("spec", second, read.Token, quotedPlace(b, b, "", "")), quotedMarkPiece{b, "", second})
}

func TestAQuotedCommentWithAStaleTokenLandsWhereItsPlaceStands(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "hit beside ash\n\nA separate paragraph\n")
	read := r.read(t)
	id, words := read.block(t, 0)
	quote, suffix, _ := strings.Cut(words, " ")
	_, separate := read.block(t, 1)
	r.edit(t, map[string]any{"op": "replace", "find": separate, "with": "Unrelated words changed"})
	current := r.read(t)
	if current.Token == read.Token {
		t.Fatalf("edit kept token %q; this request must carry a stale token", read.Token)
	}
	r.lands(t, r.issueRoute(), quotedToken("spec", quote, read.Token, quotedPlace(id, id, "", " "+suffix)), quotedMarkPiece{id, "", quote})
}

func TestAQuotedCommentPicksTheSecondOfTwoMatchesInOneBlockByItsContext(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "first hit stops. second hit stays.\n")
	read := r.read(t)
	id, words := read.block(t, 0)
	before, rest, found := strings.Cut(words, "second ")
	if !found || !strings.Contains(before, "hit") {
		t.Fatalf("served block %q does not have two matches", words)
	}
	quote, suffix, _ := strings.Cut(rest, " ")
	r.lands(t, r.issueRoute(), quotedToken("spec", quote, read.Token, quotedPlace(id, id, "second ", " "+suffix)), quotedMarkPiece{id, before + "second ", quote})
}

func TestAQuotedCommentOverTwoParagraphsMarksBoth(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "left alpha\n\nbeta right\n")
	read := r.read(t)
	a, first := read.block(t, 0)
	b, last := read.block(t, 1)
	prefix, from, _ := strings.Cut(first, " ")
	to, suffix, _ := strings.Cut(last, " ")
	quote := from + "\n\t " + to
	r.lands(t, r.issueRoute(), quotedToken("spec", quote, read.Token, quotedPlace(a, b, prefix+" ", " "+suffix)),
		quotedMarkPiece{a, prefix + " ", from}, quotedMarkPiece{b, "", to})
}

func TestAQuotedCommentOfChangedWordsIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "left hit right\n")
	read := r.read(t)
	id, words := read.block(t, 0)
	quote := strings.Fields(words)[1]
	r.edit(t, map[string]any{"op": "replace", "find": quote, "with": "miss"})
	requireSourceIDs(t, r.read(t).Tree, []string{id})
	r.refuses(t, r.issueRoute(), quotedBody(quotedToken("spec", quote, read.Token, quotedPlace(id, id, "left ", " right"))),
		http.StatusConflict, "QUOTE_PLACE_NOT_FOUND")
}

func TestAQuotedCommentWhoseContextChangedIsRefused(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "left hit right\n")
	read := r.read(t)
	id, words := read.block(t, 0)
	prefix, rest, _ := strings.Cut(words, " ")
	quote, suffix, _ := strings.Cut(rest, " ")
	r.edit(t, map[string]any{"op": "replace", "find": suffix, "with": "different"})
	if now, text := r.read(t).block(t, 0); now != id || text != prefix+" "+quote+" different" {
		t.Fatalf("current block = %q (%q), want %q with only its suffix changed", now, text, id)
	}
	r.refuses(t, r.issueRoute(), quotedBody(quotedToken("spec", quote, read.Token, quotedPlace(id, id, prefix+" ", " "+suffix))),
		http.StatusConflict, "QUOTE_PLACE_NOT_FOUND")
}

func TestAQuotedCommentThatMatchesTwoPlacesIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "left hit right; left hit right\n")
	read := r.read(t)
	id, words := read.block(t, 0)
	parts := strings.Fields(words)
	r.refuses(t, r.issueRoute(), quotedBody(quotedToken("spec", parts[1], read.Token, quotedPlace(id, id, parts[0]+" ", " "+parts[5]))),
		http.StatusConflict, "QUOTE_PLACE_AMBIGUOUS")
}

func TestAQuotedCommentOnAProjectDocumentLandsThroughItsCommentRoute(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "Words in an issue document\n")
	t.Run("project document", func(t *testing.T) {
		const name = "quoted.md"
		artifact := createProjectDocument(t, r.handler, "TEST", name, "hit beside ash\n\nhit beside oak\n")
		r := r
		r.artifact = artifact.ID
		read := r.read(t)
		a, _ := read.block(t, 0)
		b, second := read.block(t, 1)
		quote, suffix, _ := strings.Cut(second, " ")
		r.edit(t, map[string]any{"op": "move", "block": a, "after": second})
		requireSourceIDs(t, r.read(t).Tree, []string{b, a})
		r.lands(t, r.artifactRoute(), quotedToken(artifact.Slug, quote, read.Token, quotedPlace(b, b, "", " "+suffix)), quotedMarkPiece{b, "", quote})
	})
	t.Run("issue document at the artifact route", func(t *testing.T) {
		read := r.read(t)
		id, words := read.block(t, 0)
		body := quotedBody(quotedToken("spec", words, read.Token, quotedPlace(id, id, "", "")))
		r.refuses(t, r.artifactRoute(), body, http.StatusBadRequest, "ARTIFACT_LINKED")
	})
}

func TestAQuotedCommentOnAClosedIssuesDocumentLandsWithNoRoom(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "hit beside ash\n\nA separate paragraph\n")
	first := r.read(t)
	if version := first.pinnedVersion(t); version != 1 {
		t.Fatalf("initial version = %d, want 1", version)
	}
	_, separate := first.block(t, 1)
	r.edit(t, map[string]any{"op": "replace", "find": separate, "with": "Version two changed these words"})
	waitForArtifactVersion(t, r.handler, r.artifact, 2)
	closed := dispatchRequest(t, r.handler, http.MethodPatch, "/api/v1/issues/"+r.issue, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	// Another process has no resident room for the document. Its text read must fold the stored state.
	r.handler, r.documents = newerBuildDocuments(t, r.database, xidFixtureSettlesNothing)
	read := r.read(t)
	if version := read.pinnedVersion(t); version != 2 {
		t.Fatalf("closed document's version = %d, want 2", version)
	}
	id, words := read.block(t, 0)
	if rooms := r.documents.ResidentRooms(); slices.Contains(rooms, r.artifact) {
		t.Fatalf("closed issue's document %s has a room before the comment: %v", r.artifact, rooms)
	}
	r.lands(t, r.issueRoute(), quotedToken("spec", words, read.Token, quotedPlace(id, id, "", "")), quotedMarkPiece{id, "", words})
	if rooms := r.documents.ResidentRooms(); slices.Contains(rooms, r.artifact) {
		t.Fatalf("closed issue's document %s has a room after reading back the comment: %v", r.artifact, rooms)
	}
}
