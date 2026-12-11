package api

import (
	"net/http"
	"strings"
	"testing"
)

const quotedTypedTwins = ":::callout{#ash}\nleft hit right\n:::\n\n:::callout{#oak}\nleft hit right\n:::\n"
const quotedUntypedTwins = "left hit right\n\nleft hit right\n"

func TestAQuotedCommentOfAPinnedVersionLandsByItsOccurrence(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "hit beside ash\n\nhit beside oak\n")
	read := r.read(t)
	a, _ := read.block(t, 0)
	b, second := read.block(t, 1)
	version := read.pinnedVersion(t)
	pinned := r.readPinned(t, version)
	requireSourceIDs(t, pinned, []string{"", ""})
	_, words := quotedBlock(t, pinned, 1)
	if words != second {
		t.Fatalf("pinned block reads %q, live read of version %d gave %q", words, version, second)
	}
	quote, _, _ := strings.Cut(words, " ")
	r.edit(t, map[string]any{"op": "move", "block": a, "after": second})
	requireSourceIDs(t, r.read(t).Tree, []string{b, a})
	r.lands(t, r.issueRoute(), quotedOccurrence(quote, version, 1), quotedMarkPiece{b, "", quote})
}

func TestAQuotedCommentOfAPinnedVersionFollowsItsMovedBlock(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, quotedTypedTwins)
	read := r.read(t)
	a, _ := read.block(t, 0)
	b, words := read.block(t, 1)
	version := read.pinnedVersion(t)
	r.edit(t, map[string]any{"op": "move", "block": b, "before": "start"})
	requireSourceIDs(t, r.read(t).Tree, []string{b, a})
	r.lands(t, r.issueRoute(), quotedOccurrence(words, version, 1), quotedMarkPiece{b, "", words})
}

func TestAQuotedCommentOfAPinnedCarriageReturnVersionFollowsItsMovedBlock(t *testing.T) {
	t.Parallel()
	for _, ending := range []struct{ name, bytes string }{{"CRLF", "\r\n"}, {"CR", "\r"}} {
		for _, form := range []string{"occurrence", "place"} {
			t.Run(ending.name+"/"+form, func(t *testing.T) {
				r := newQuotedCommentRig(t, quotedTypedTwins)
				read := r.read(t)
				a, _ := read.block(t, 0)
				b, _ := read.block(t, 1)
				version := read.pinnedVersion(t)
				var stored string
				if err := r.database.Pool.QueryRow(t.Context(), "select markdown from artifact_versions where artifact_id = $1 and number = $2", r.artifact, version).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				legacy := strings.ReplaceAll(stored, "\n", ending.bytes)
				if _, err := r.database.Pool.Exec(t.Context(), "update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2", r.artifact, version, legacy); err != nil {
					t.Fatal(err)
				}
				pinned := r.readPinned(t, version)
				_, words := quotedBlock(t, pinned, 1)
				r.edit(t, map[string]any{"op": "move", "block": b, "before": "start"})
				requireSourceIDs(t, r.read(t).Tree, []string{b, a})
				anchor := quotedOccurrence(words, version, 1)
				if form == "place" {
					anchor = map[string]any{"artifact": "spec", "quote": words, "version": version, "place": quotedPlace(b, b, "", "")}
				}
				r.lands(t, r.issueRoute(), anchor, quotedMarkPiece{b, "", words})
			})
		}
	}
}

func TestAQuotedCommentOfAPinnedVersionPlaceLandsAfterWordsOutsideItsSuffixChanged(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, ":::callout{#ash}\nahead left hit right original\n:::\n")
	read := r.read(t)
	id, words := read.block(t, 0)
	version := read.pinnedVersion(t)
	quote := strings.Fields(words)[2]
	r.edit(t, map[string]any{"op": "replace", "find": "original", "with": "changed"})
	if now, text := r.read(t).block(t, 0); now != id || text != "ahead left hit right changed" {
		t.Fatalf("current block = %q (%q), want %q with words changed outside the selected context", now, text, id)
	}
	t.Run("place", func(t *testing.T) {
		anchor := map[string]any{"artifact": "spec", "quote": quote, "version": version, "place": quotedPlace(id, id, "left ", " right")}
		r.lands(t, r.issueRoute(), anchor, quotedMarkPiece{id, "ahead left ", quote})
	})
	t.Run("occurrence", func(t *testing.T) {
		r.refuses(t, r.issueRoute(), quotedBody(quotedOccurrence(quote, version, 0)), http.StatusConflict, "QUOTE_PLACE_NOT_FOUND")
	})
}

func TestAQuotedCommentOfAMissingVersionIsRefused(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "left hit right\n")
	read := r.read(t)
	_, words := read.block(t, 0)
	r.refuses(t, r.issueRoute(), quotedBody(quotedOccurrence(words, read.pinnedVersion(t)+100, 0)), http.StatusNotFound, "VERSION_NOT_FOUND")
}

func TestAQuotedCommentOfAQuoteItsVersionDoesNotHoldIsRefused(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, ":::callout{#ash}\nleft miss right\n:::\n")
	read := r.read(t)
	id, words := read.block(t, 0)
	version := read.pinnedVersion(t)
	t.Run("wrong occurrence", func(t *testing.T) {
		r.refuses(t, r.issueRoute(), quotedBody(quotedOccurrence(words, version, 1)), http.StatusConflict, "QUOTE_NOT_IN_VERSION")
	})
	t.Run("place only in current text", func(t *testing.T) {
		r.edit(t, map[string]any{"op": "replace", "find": strings.Fields(words)[1], "with": "hit"})
		now, changed := r.read(t).block(t, 0)
		if now != id || changed != "left hit right" {
			t.Fatalf("current block = %q (%q), want %q with the quote present", now, changed, id)
		}
		anchor := map[string]any{"artifact": "spec", "quote": strings.Fields(changed)[1], "version": version, "place": quotedPlace(now, now, "left ", " right")}
		r.refuses(t, r.issueRoute(), quotedBody(anchor), http.StatusConflict, "QUOTE_NOT_IN_VERSION")
	})
}

func TestAQuotedCommentOfADeletedTypedBlockIsNotMarkedOnItsTwin(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, quotedTypedTwins)
	read := r.read(t)
	a, _ := read.block(t, 0)
	b, words := read.block(t, 1)
	r.edit(t, map[string]any{"op": "delete", "block": b})
	requireSourceIDs(t, r.read(t).Tree, []string{a})
	r.refuses(t, r.issueRoute(), quotedBody(quotedOccurrence(words, read.pinnedVersion(t), 1)), http.StatusConflict, "QUOTE_PLACE_NOT_FOUND")
}

func TestAQuotedCommentOfAVersionPlaceItCannotProveIsRefused(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "left hit right\n")
	read := r.read(t)
	id, words := read.block(t, 0)
	version := read.pinnedVersion(t)
	requireSourceIDs(t, r.readPinned(t, version), []string{""})
	anchor := map[string]any{"artifact": "spec", "quote": words, "version": version, "place": quotedPlace(id, id, "", "")}
	r.refuses(t, r.issueRoute(), quotedBody(anchor), http.StatusConflict, "QUOTE_NOT_IN_VERSION")
}

func TestAQuotedCommentOfADeletedUntypedTwinLandsOnTheSurvivor(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, quotedUntypedTwins)
	read := r.read(t)
	a, _ := read.block(t, 0)
	b, words := read.block(t, 1)
	r.edit(t, map[string]any{"op": "delete", "block": b})
	requireSourceIDs(t, r.read(t).Tree, []string{a})
	r.lands(t, r.issueRoute(), quotedOccurrence(words, read.pinnedVersion(t), 1), quotedMarkPiece{a, "", words})
}

func TestAQuotedCommentOfAVersionTwinBothStillHeldIsRefused(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, quotedUntypedTwins)
	read := r.read(t)
	_, words := read.block(t, 1)
	r.refuses(t, r.issueRoute(), quotedBody(quotedOccurrence(words, read.pinnedVersion(t), 1)), http.StatusConflict, "QUOTE_PLACE_AMBIGUOUS")
}

func TestAQuotedCommentOfAnEndpointTwoCurrentBlocksHoldIsRefused(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "alpha\n\nbeta\n")
	read := r.read(t)
	a, first := read.block(t, 0)
	b, last := read.block(t, 1)
	r.edit(t, map[string]any{"op": "insert", "after": "end", "markdown": first})
	current := r.read(t)
	other, text := current.block(t, 2)
	if other == a || text != first {
		t.Fatalf("third block = %q (%q), want another ID holding %q", other, text, first)
	}
	requireSourceIDs(t, current.Tree, []string{a, b, other})
	r.refuses(t, r.issueRoute(), quotedBody(quotedOccurrence(first+" "+last, read.pinnedVersion(t), 0)), http.StatusConflict, "QUOTE_PLACE_AMBIGUOUS")
}

func TestAQuotedCommentOfAPinnedBlockSplitInTheCurrentTextIsRefused(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "alpha beta\n")
	read := r.read(t)
	_, words := read.block(t, 0)
	first, last, _ := strings.Cut(words, " ")
	r.edit(t, map[string]any{"op": "replace", "find": words, "with": first + "\n\n" + last})
	current := r.read(t)
	_, splitFirst := current.block(t, 0)
	_, splitLast := current.block(t, 1)
	if splitFirst != first || splitLast != last {
		t.Fatalf("current blocks read %q and %q, want %q and %q", splitFirst, splitLast, first, last)
	}
	r.refuses(t, r.issueRoute(), quotedBody(quotedOccurrence(words, read.pinnedVersion(t), 0)), http.StatusConflict, "QUOTE_PLACE_NOT_FOUND")
}

func TestAQuotedCommentOfAnUntypedPinnedBlockLandsOnTheOneBlockHoldingItsText(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "left hit right\n\nA different paragraph\n")
	read := r.read(t)
	a, replaced := read.block(t, 0)
	b, other := read.block(t, 1)
	quote := strings.Fields(replaced)[1]
	anchor := quotedOccurrence(quote, read.pinnedVersion(t), 0)
	r.edit(t, map[string]any{"op": "delete", "block": a}, map[string]any{"op": "replace", "find": other, "with": replaced})
	requireSourceIDs(t, r.read(t).Tree, []string{b})
	t.Run("one block holds the version text", func(t *testing.T) {
		r.lands(t, r.issueRoute(), anchor, quotedMarkPiece{b, "left ", quote})
	})
	t.Run("another block gets the same text", func(t *testing.T) {
		r.edit(t, map[string]any{"op": "insert", "after": "end", "markdown": replaced})
		if id, text := r.read(t).block(t, 1); id == b || text != replaced {
			t.Fatalf("new block = %q (%q), want another ID holding %q", id, text, replaced)
		}
		r.refuses(t, r.issueRoute(), quotedBody(anchor), http.StatusConflict, "QUOTE_PLACE_AMBIGUOUS")
	})
}
