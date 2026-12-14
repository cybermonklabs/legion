package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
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

// A references read of an owed decision whose last change would need more of the versions the
// index skipped than one request reads is 409 BLOCK_INDEX_OWED and reads none of those versions:
// more versions than the cache holds, or versions within it whose markdown is more than one
// document may hold (refs.RequestHistoryBytes). The spec's owed version, d0 and all, is written
// again as an older build writes one, by its row alone - padded copies first, where the row pads
// them, then plain ones - so d0's row, which version 1 wrote, would need every one of them. The
// read parses the newest version alone, to cut d0's text, and a second read parses nothing.
func TestAnOwedReadPastTheCachedHistoryIsOwedAndParsesNoHistory(t *testing.T) {
	t.Parallel()
	// padding makes 20 copies more than refs.RequestHistoryBytes, a mebibyte, of markdown.
	padding := "\n" + strings.Repeat("A paragraph pads the version past what a request reads. ", 1<<20/(57*16)) + "\n"
	for _, row := range []struct {
		name          string
		padded, plain int
	}{
		// 40 copies are more versions than refs.VersionTexts holds (32).
		{name: "more versions than the cache holds", plain: 40},
		{name: "more bytes than one document holds", padded: 20, plain: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOwedSpecRig(t)
			newest := rig.owed + row.padded + row.plain
			if _, err := rig.database.Pool.Exec(context.Background(), `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				select artifact_id, n, case when n <= $4::integer then markdown || $5::text else markdown end, authors
				from artifact_versions, generate_series($3::integer, $6::integer) as n
				where artifact_id = $1::uuid and number = $2::integer
			`, rig.specID, rig.owed, rig.owed+1, rig.owed+row.padded, padding, newest); err != nil {
				t.Fatalf("write versions %d to %d of the spec as an older build would: %v", rig.owed+1, newest, err)
			}
			version := strconv.Itoa(newest)
			before := rig.served.owedVersionTexts.Parses()
			requireRefusedNaming(t, "?to= d0 past what a request reads", referencesAt(t, rig.handler, "to", rig.address("d0"), "alice"),
				http.StatusConflict, "BLOCK_INDEX_OWED", rig.spec, version)
			if parses := rig.served.owedVersionTexts.Parses() - before; parses != 1 {
				t.Fatalf("the read past what a request reads parsed %d versions, want 1: the owed version %s alone, to cut d0's text", parses, version)
			}
			requireRefusedNaming(t, "?to= d0 past what a request reads again", referencesAt(t, rig.handler, "to", rig.address("d0"), "alice"),
				http.StatusConflict, "BLOCK_INDEX_OWED", rig.spec, version)
			if parses := rig.served.owedVersionTexts.Parses() - before; parses != 1 {
				t.Fatalf("a second read past what a request reads parsed %d more versions, want none", parses-1)
			}
		})
	}
}
