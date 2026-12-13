//go:build testhooks

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// blockHistoryReadsKeyword is the keyword search of TestTheDocumentAtACutAndAMeaningHitReadTheSameBlockTexts:
// a heading every version of the block-text fixture's design document from the second on holds.
const blockHistoryReadsKeyword = "Multi-Legion Support"

// blockHistoryReader is who the inventory's searches read for: the author of every fixture
// version.
var blockHistoryReader = model.Actor{Kind: "user", ID: "alice"}

// The document at a cut, the covered block of a meaning hit and a keyword hit answer after the
// block-text rule as main's statements answer the same history before it, refs'
// TestEachBlockTextReadAnswersAsBeforeTheRule for this package's reads. Two databases are built
// by the same steps, each its own storetest.Open database: the
// block-text fixture (blocktexttest.History) in main's shape (refstest.AsMainLeavesThem), a later
// version this build writes, and one embeddings window over two blocks of a document. The oracle
// stops there; the subject runs the copy to its end (docs.Service.CopyBlockTextsToTheEndForTest)
// and takes the contract migrations, C1 and C2 (refstest.ApplyContract), so the spans alone serve
// its reads. The rows are:
//
//   - versionAtTheCut with blocks, this build's on the subject against main's
//     blockIndexAtTheCutStatement on the oracle under the same cut, at a cut before each
//     document's first version and at each version's own time, so the later edit of the third
//     phase, which deletes a block, is read at cuts before and after it, its deletion at the cut;
//     the markdown and the token are held to the version the fixture wrote;
//   - a meaning hit whose window covers two visible blocks, the second of which is a span held in
//     another row of its version on the subject and alone holds the word asked for, so it wins on
//     its text: the hit's block, this build's search on the subject against main's covered-block
//     lateral on the oracle, and the hit whole against this build's search on the oracle. Both
//     searches are at one cut after the window's write, since the meaning statements of the
//     present leave the document arm out (searchMeaningUnindexedKinds) and a search at a cut
//     keeps it;
//   - a keyword hit on the design document, whole: kind, id, rank, snippet, and no covered block,
//     as main's lateral answers for a hit with no window.
//
// The phases are: after the contract migrations on the subject; a restore of the subject
// (storetest.Restore); and a later edit of the typed-blocks document written to both, which the
// subject writes to the spans alone, after C2.
//
// A hit's kind, rank and snippet are read from no block text: only its covered block is, so the
// hits are held whole to this build's search on the oracle, and their covered block to main's
// lateral, the one statement of them that reads the block history.
func TestTheDocumentAtACutAndAMeaningHitReadTheSameBlockTexts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	oracle, subject := storetest.Open(t), storetest.Open(t)
	oracleFixture, subjectFixture := blocksAtACutHistory(t, oracle), blocksAtACutHistory(t, subject)

	service := docs.New(docs.Deps{Store: subject, Origins: testOrigins})
	defer func() {
		if err := service.Shutdown(ctx); err != nil {
			t.Errorf("shut the subject's copy service down: %v", err)
		}
	}()
	if err := service.CopyBlockTextsToTheEndForTest(ctx, 100); err != nil {
		t.Fatalf("copy the subject's block texts: %v", err)
	}
	window := chooseHeldWindow(t, subject)
	for _, database := range []*store.Store{oracle, subject} {
		window.write(t, database)
	}
	// Both databases are on one server, so a cut read off its clock after both writes holds the
	// window in each.
	windowCut := databaseCut(t, subject)
	refstest.ApplyContract(t, subject.Pool)

	embedder := &fakeEmbedder{vectors: map[string][]float32{window.word: queryVector()}}
	served := func(database *store.Store) *server {
		_, _, _, s := newRegisteredTestServer(t, testServerOptions{store: database, embedder: embedder})
		return s
	}
	oracleServed, subjectServed := served(oracle), served(subject)
	for _, phase := range []struct {
		name   string
		server func() *server
	}{
		{"after the contract migrations", func() *server { return subjectServed }},
		{"from a restore of the subject", func() *server { return served(storetest.Restore(t, subject)) }},
		{"after a later edit, written to the spans alone", func() *server {
			writeTypedBlocksEdit(t, oracleFixture)
			writeTypedBlocksEdit(t, subjectFixture)
			return subjectServed
		}},
	} {
		read := phase.server()
		requireSameBlocksAtTheCuts(t, phase.name, read, oracle)
		requireTheHeldBlockWins(t, phase.name, window, windowCut, read, oracleServed, oracle)
		requireTheSameKeywordHit(t, phase.name, oracleFixture.Documents[0].ID, read, oracleServed, oracle)
	}
}

// blocksAtACutHistory writes the history both databases hold before the copy: the fixture in
// main's shape and a later version of the design document this build writes.
func blocksAtACutHistory(t *testing.T, database *store.Store) *blocktexttest.Fixture {
	t.Helper()
	fixture := blocktexttest.History(t, database)
	refstest.AsMainLeavesThem(t, database.Pool)
	design := fixture.Documents[0]
	design.Write(t, design.Versions[len(design.Versions)-1].Markdown+"\nOne more paragraph, written by this build after the history took main's shape.\n")
	return fixture
}

// writeTypedBlocksEdit writes the later edit of fixture's typed-blocks document through this
// build's writer: the callout's last item reworded and the code block deleted. After the contract
// migrations the write names neither dropped table, so it commits.
func writeTypedBlocksEdit(t *testing.T, fixture *blocktexttest.Fixture) {
	t.Helper()
	typed := fixture.Documents[2]
	markdown := typed.Versions[len(typed.Versions)-1].Markdown
	const item, code = "Serve port auto-assigned similarly (base 13381).", "```bash"
	at := strings.Index(markdown, code)
	if !strings.Contains(markdown, item) || at < 0 {
		t.Fatalf("the typed-blocks document's last version holds no %q or no %q: the fixture moved, so the later edit must be written again", item, code)
	}
	edited := strings.Replace(markdown[:at], item, "Serve port auto-assigned similarly, from base 13381.", 1)
	typed.Write(t, strings.TrimRight(edited, "\n")+"\n")
}

// historyCut is one cut of one document: its time, and the version the fixture wrote that it
// reads, by number and by the sha256 and the bytes of its markdown, none for a cut before the
// first.
type historyCut struct {
	document, slug string
	number         int
	cut            asof.Cut
	markdown       string
}

// historyCuts is a cut before each document's first version and one at each version's own time,
// as the oracle's artifact_versions dates them.
func historyCuts(t *testing.T, oracle *store.Store) []historyCut {
	t.Helper()
	rows, err := oracle.Pool.Query(context.Background(), `
		select a.id::text, a.slug, v.number, v.created_at,
		       encode(sha256(convert_to(v.markdown, 'UTF8')), 'hex') || ' (' || octet_length(v.markdown) || ' bytes)'
		from artifacts a join artifact_versions v on v.artifact_id = a.id
		where a.issue_key = $1 order by a.slug, v.number
	`, blocktexttest.Issue)
	if err != nil {
		t.Fatalf("read the oracle's versions: %v", err)
	}
	var cuts []historyCut
	for rows.Next() {
		var version historyCut
		var at time.Time
		if err := rows.Scan(&version.document, &version.slug, &version.number, &at, &version.markdown); err != nil {
			t.Fatalf("read the oracle's versions: %v", err)
		}
		if version.number == 1 {
			cuts = append(cuts, historyCut{document: version.document, slug: version.slug, cut: asof.CutAt(at.Add(-time.Second)), markdown: markdownDigest("")})
		}
		version.cut = asof.CutAt(at)
		cuts = append(cuts, version)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the oracle's versions: %v", err)
	}
	return cuts
}

// markdownDigest is markdown as historyCuts names it: its sha256 and its bytes.
func markdownDigest(markdown string) string {
	sum := sha256.Sum256([]byte(markdown))
	return fmt.Sprintf("%s (%d bytes)", hex.EncodeToString(sum[:]), len(markdown))
}

// shownBlockText is a block's text as a row's answer names it: quoted, or, past 160 bytes, its
// head, its bytes and the head of its sha256, so an answer stays small however long the text.
func shownBlockText(text string) string {
	if len(text) <= 160 {
		return strconv.Quote(text)
	}
	sum := sha256.Sum256([]byte(text))
	return fmt.Sprintf("%s… (%d bytes, sha256 %s)", strconv.Quote(text[:80]), len(text), hex.EncodeToString(sum[:8]))
}

// requireSameBlocksAtTheCuts holds versionAtTheCut, on read's database, to main's
// blockIndexAtTheCutStatement on the oracle under the same cut, for every cut of historyCuts:
// each block it reads and its text, and beside them the markdown and the token, which are the
// version's as the oracle holds it and no token. Each cut is compared on its own, and its answers
// dropped before the next.
func requireSameBlocksAtTheCuts(t *testing.T, phase string, read *server, oracle *store.Store) {
	t.Helper()
	ctx := context.Background()
	differ, blocks := 0, 0
	for _, version := range historyCuts(t, oracle) {
		at := fmt.Sprintf("%s at the cut %s (version %d)", version.slug, version.cut, version.number)
		markdown, token, texts, err := read.versionAtTheCut(asof.WithCut(ctx, version.cut), version.document, true)
		if err != nil {
			t.Fatalf("%s: versionAtTheCut of %s: %v", phase, at, err)
		}
		got := map[string]string{at: fmt.Sprintf("markdown %s, token %v", markdownDigest(markdown.Text), token)}
		want := map[string]string{at: fmt.Sprintf("markdown %s, token %v", version.markdown, (*string)(nil))}
		for block, body := range texts {
			got[at+" "+block] = shownBlockText(body)
		}
		rows, err := oracle.Pool.Query(asof.WithCut(ctx, version.cut), refstest.MainE4cb76f8BlockIndexAtTheCut, version.document)
		if err != nil {
			t.Fatalf("%s: main's blockIndexAtTheCutStatement of %s on the oracle: %v", phase, at, err)
		}
		for rows.Next() {
			var block, body string
			if err := rows.Scan(&block, &body); err != nil {
				t.Fatalf("%s: main's blockIndexAtTheCutStatement of %s on the oracle: %v", phase, at, err)
			}
			want[at+" "+block] = shownBlockText(body)
			blocks++
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: main's blockIndexAtTheCutStatement of %s on the oracle: %v", phase, at, err)
		}
		differ += requireSameCutAnswers(t, phase, "versionAtTheCut", got, want, differ)
	}
	if blocks == 0 {
		t.Fatalf("%s: main's blockIndexAtTheCutStatement read no block at any cut, so the row holds nothing", phase)
	}
	if differ > 10 {
		t.Errorf("%s: versionAtTheCut answers otherwise than main at %d keys in all", phase, differ)
	}
}

// requireSameCutAnswers fails t for each key got and want answer otherwise, naming phase, the
// read and the key, while shown, the keys the phase has named so far, is under ten, and answers
// how many keys differ.
func requireSameCutAnswers(t *testing.T, phase, read string, got, want map[string]string, shown int) int {
	t.Helper()
	keys := slices.Sorted(maps.Keys(want))
	for key := range got {
		if _, wanted := want[key]; !wanted {
			keys = append(keys, key)
		}
	}
	differ := 0
	for _, key := range keys {
		answer, answered := got[key]
		expected, expectedHeld := want[key]
		if answered && expectedHeld && answer == expected {
			continue
		}
		if differ++; shown+differ > 10 {
			continue
		}
		if !answered {
			answer = "nothing"
		}
		if !expectedHeld {
			expected = "nothing"
		}
		t.Errorf("%s: %s of %s: this build answers %s on the subject, where main's statement answers %s on the oracle", phase, read, key, answer, expected)
	}
	return differ
}

// heldWindow is the embeddings window of the meaning row: a window of document over first and
// second, two of its current blocks, second a span held in another row of its version on the
// subject, and word, which second's current text holds and first's does not.
type heldWindow struct {
	document, first, second, word string
}

// heldWord finds a word of a text the search reads as one term: letters alone, six or more.
var heldWord = regexp.MustCompile(`\b[A-Za-z]{6,}\b`)

// chooseHeldWindow chooses the meaning row's window on the subject, once its copy has ended: the
// first current block of a document of production's shape, in document and block order, whose
// latest row the spans hold as a span of another row, a word of its text, and the first other
// current block of its document, in block order, whose text does not hold that word as the
// search reads them. The document's every version is dated at or before the database's clock, so
// a search at a cut after the window's write reads the document: the fixture dates each document
// a day after the one before it, from blocktexttest's epoch on, so its later documents can be
// dated after the clock. The later edit of the third phase leaves those documents alone.
func chooseHeldWindow(t *testing.T, subject *store.Store) heldWindow {
	t.Helper()
	ctx := context.Background()
	rows, err := subject.Pool.Query(ctx, `
		select s.artifact_id::text, s.block_id, h.text
		from document_block_spans s
		join artifacts a on a.id = s.artifact_id
		join document_block_history h on h.artifact_id = s.artifact_id and h.block_id = s.block_id and h.version = s.version
		join document_blocks d on d.artifact_id = s.artifact_id and d.block_id = s.block_id
		where s.held_in is not null and h.text is not null and a.slug like 'shaped-%'
		  and (select max(v.created_at) from artifact_versions v where v.artifact_id = s.artifact_id) <= now()
		  and s.version = (select max(l.version) from document_block_spans l where l.artifact_id = s.artifact_id and l.block_id = s.block_id)
		order by s.artifact_id, s.block_id limit 200
	`)
	if err != nil {
		t.Fatalf("read the held blocks of the subject: %v", err)
	}
	type held struct{ Document, Block, Text string }
	candidates, err := pgx.CollectRows(rows, pgx.RowToStructByPos[held])
	if err != nil {
		t.Fatalf("read the held blocks of the subject: %v", err)
	}
	for _, candidate := range candidates {
		for _, word := range heldWord.FindAllString(candidate.Text, -1) {
			var first *string
			if err := subject.Pool.QueryRow(ctx, `
				with q as (select websearch_to_tsquery('english', $3) as tsq),
				latest as (
					select d.block_id, (select x.text from document_block_history x
					                    where x.artifact_id = d.artifact_id and x.block_id = d.block_id
					                    order by x.version desc limit 1) as text
					from document_blocks d where d.artifact_id = $1 and d.block_id <> $2
				)
				select (select l.block_id from latest l, q
				        where l.text is not null and not to_tsvector('english', search_text(l.text)) @@ q.tsq
				        order by l.block_id limit 1)
				from q where to_tsvector('english', search_text($4)) @@ q.tsq
			`, candidate.Document, candidate.Block, word, candidate.Text).Scan(&first); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("choose the window's first block: %v", err)
			}
			if first != nil {
				return heldWindow{document: candidate.Document, first: *first, second: candidate.Block, word: word}
			}
		}
	}
	t.Fatal("no current block of the subject is a held span with a word of its own, so the meaning row has no window")
	return heldWindow{}
}

// write writes the window into database: a settled document window over first and second under
// the fake embedder's identity, at the vector the query embeds to.
func (w heldWindow) write(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		values ('document_block', $1::text || '#' || $5, 'A window of two blocks', md5($1::text), md5($1::text), $2, $3::vector, now(), $4, $6)
	`, w.document, embed.BedrockModel, embed.Literal(queryVector()), []string{w.first, w.second}, w.first, blocktexttest.Project); err != nil {
		t.Fatalf("write the meaning row's window over %s and %s of %s: %v", w.first, w.second, w.document, err)
	}
}

// searchHitOf runs the search parameters asks for on read and answers its hit of kind and id,
// and whether it answered one. It resolves the caller's present browser access before setting
// a content cut. A search whose parameters carry the keyword table at a cut
// (searchParameters.versions) runs with that cut on its context too, as the search handler sets
// both.
func searchHitOf(t *testing.T, read *server, parameters searchParameters, kind, id string) (displaymodel.SearchResult, bool) {
	t.Helper()
	ctx := context.Background()
	viewer, err := access.Resolve(ctx, read.deps.Store.Pool, model.BrowserActor(parameters.who.ID))
	if err != nil {
		t.Fatalf("resolve what %s may read: %v", parameters.who.ID, err)
	}
	parameters.viewer = viewer
	if parameters.versions != nil {
		ctx = asof.WithCut(ctx, asof.CutAt(parameters.versions.Cut))
	}
	response, err := read.runSearch(ctx, directSearchOrigin(), parameters)
	read.detached.Wait()
	if err != nil {
		t.Fatalf("search for %q: %v", parameters.text, err)
	}
	if response.Degraded != "" && !parameters.keywordsOnly {
		t.Fatalf("the search for %q degraded (%s), want the meaning arm's answer", parameters.text, response.Degraded)
	}
	for _, result := range response.Results {
		if result.Kind == kind && result.ID == id {
			return result, true
		}
	}
	return displaymodel.SearchResult{}, false
}

// writtenHit writes out a hit whole.
func writtenHit(t *testing.T, hit displaymodel.SearchResult) string {
	t.Helper()
	written, err := json.Marshal(hit)
	if err != nil {
		t.Fatalf("write out a hit: %v", err)
	}
	return string(written)
}

// mainCoveredBlock is main's covered-block lateral over one document hit on the oracle: the block
// of covers it picks for words, for blockHistoryReader, or nil for none.
func mainCoveredBlock(t *testing.T, oracle *store.Store, document string, covers []string, words string) *string {
	t.Helper()
	statement := refstest.MainE4cb76f8SearchCoveredBlock(refs.VisibleEnd(refs.AnyKind, refstest.MainE4cb76f8CoveredBlockKind, refstest.MainE4cb76f8CoveredBlockAddress, true, "$6"))
	var block *string
	if err := oracle.Pool.QueryRow(context.Background(), statement, "document", document, document, covers, words,
		refs.VisibilityArg(blockHistoryReader)).Scan(&block); err != nil {
		t.Fatalf("main's covered-block lateral on the oracle: %v", err)
	}
	return block
}

// requireTheHeldBlockWins holds the meaning row: read's hit on the window's document, in a search
// at cut, which holds the window's write, names the window's second block, the held span, which
// main's lateral picks on the oracle too, and the hit is the oracle's hit at the same cut whole.
func requireTheHeldBlockWins(t *testing.T, phase string, window heldWindow, cut asof.Cut, read, oracleRead *server, oracle *store.Store) {
	t.Helper()
	versions := store.TextVersions{Cut: cut.Time()}
	parameters := searchParameters{text: window.word, limit: searchDefaultLimit, who: blockHistoryReader, versions: &versions}
	hit, found := searchHitOf(t, read, parameters, "document", window.document)
	oracleHit, oracleFound := searchHitOf(t, oracleRead, parameters, "document", window.document)
	if !found || !oracleFound {
		t.Fatalf("%s: the meaning search for %q at the cut %s answers a hit on %s: %t on the subject and %t on the oracle, want both",
			phase, window.word, cut, window.document, found, oracleFound)
	}
	main := mainCoveredBlock(t, oracle, window.document, []string{window.first, window.second}, window.word)
	switch {
	case hit.BlockID == nil || *hit.BlockID != window.second:
		t.Errorf("%s: the meaning hit on %s names the block %v on the subject, want %s, the held span whose text holds %q",
			phase, window.document, hit.BlockID, window.second, window.word)
	case main == nil || *main != *hit.BlockID:
		t.Errorf("%s: the meaning hit on %s names the block %s on the subject, where main's covered-block lateral picks %v on the oracle",
			phase, window.document, *hit.BlockID, main)
	}
	if written, oracleWritten := writtenHit(t, hit), writtenHit(t, oracleHit); written != oracleWritten {
		t.Errorf("%s: the meaning hit on %s reads\n%s\non the subject, and\n%s\non the oracle", phase, window.document, written, oracleWritten)
	}
}

// requireTheSameKeywordHit holds the keyword row: read's keyword hit on design is the oracle's
// whole, and carries no covered block, as main's lateral picks none for a hit with no window.
func requireTheSameKeywordHit(t *testing.T, phase, design string, read, oracleRead *server, oracle *store.Store) {
	t.Helper()
	parameters := searchParameters{text: blockHistoryReadsKeyword, limit: searchDefaultLimit, keywordsOnly: true, who: blockHistoryReader}
	hit, found := searchHitOf(t, read, parameters, "document", design)
	oracleHit, oracleFound := searchHitOf(t, oracleRead, parameters, "document", design)
	if !found || !oracleFound {
		t.Fatalf("%s: the keyword search for %q answers a hit on the design document %s: %t on the subject and %t on the oracle, want both",
			phase, blockHistoryReadsKeyword, design, found, oracleFound)
	}
	if main := mainCoveredBlock(t, oracle, design, nil, blockHistoryReadsKeyword); main != nil || hit.BlockID != nil {
		t.Errorf("%s: the keyword hit on %s names the block %v on the subject and main's lateral %v on the oracle, want none", phase, design, hit.BlockID, main)
	}
	if written, oracleWritten := writtenHit(t, hit), writtenHit(t, oracleHit); written != oracleWritten {
		t.Errorf("%s: the keyword hit on %s reads\n%s\non the subject, and\n%s\non the oracle", phase, design, written, oracleWritten)
	}
}
