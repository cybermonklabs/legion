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

const blockHistoryReadsKeyword = "Multi-Legion Support"

var blockHistoryReader = model.Actor{Kind: "user", ID: "alice", Viewer: model.ServerViewer}

// The document at a cut, the covered block of a meaning hit and a keyword hit answer after the
// block-text rule as main's statements answer the same history before it, refs'
// TestEachBlockTextReadAnswersAsBeforeTheRule for this package's reads. The oracle is a clone of
// one template (blocksAtACutHistory): the block-text fixture without its replayed documents
// (blocktexttest.HistoryWithoutReplays) in main's shape (refstest.AsMainLeavesThem) and a later
// version this build writes. The subject is a clone of a second template, which copies the first,
// runs the copy to its end (docs.Service.CopyBlockTextsToTheEndForTest) and takes the contract
// migrations, C1 and C2 (refstest.ApplyContract), so the spans alone serve its reads. Each holds
// one embeddings window over two blocks of a document. The rows are:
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
//     searches are of the present, whose meaning statement ranks a document its keyword arm keeps
//     by that document's own windows (searchOwnWindowLegs), and the window's document is a keyword
//     hit for the word. A search at a cut has no document meaning arm (searchAsOfMeaningBody), so
//     no hit of it carries a document window;
//   - a keyword hit on the design document, whole: kind, id, rank, snippet, and no covered block,
//     as main's lateral answers for a hit with no window.
//
// This test holds the subject after the contract migrations, and two more, named as this one with
// an ending, hold one database each: FromARestore, a restore of the subject (storetest.Restore),
// whose hits are held to a restore of the oracle, since a restore builds the search indexes again
// and a hit's rank follows their statistics; and AfterALaterEdit, the subject after a later edit of
// the typed-blocks document written to both, which the subject writes to the spans alone, after C2.
//
// A hit's kind, rank and snippet are read from no block text: only its covered block is, so the
// hits are held whole to this build's search on the oracle, and their covered block to main's
// lateral, the one statement of them that reads the block history.
func TestTheDocumentAtACutAndAMeaningHitReadTheSameBlockTexts(t *testing.T) {
	t.Parallel()
	p := contractedCutPair(t)
	p.requireSameReads(t, "after the contract migrations", p.served(t, p.subject), p.served(t, p.oracle))
}

func TestTheDocumentAtACutAndAMeaningHitReadTheSameBlockTextsFromARestore(t *testing.T) {
	t.Parallel()
	p := contractedCutPair(t)
	p.requireSameReads(t, "from a restore of the subject",
		p.served(t, storetest.Restore(t, p.subject)), p.served(t, storetest.Restore(t, p.oracle)))
}

func TestTheDocumentAtACutAndAMeaningHitReadTheSameBlockTextsAfterALaterEdit(t *testing.T) {
	t.Parallel()
	p := contractedCutPair(t)
	read, oracleRead := p.served(t, p.subject), p.served(t, p.oracle)
	writeTypedBlocksEdit(t, p.oracleFixture)
	writeTypedBlocksEdit(t, p.subjectFixture)
	p.requireSameReads(t, "after a later edit, written to the spans alone", read, oracleRead)
}

type cutPair struct {
	oracle, subject               *store.Store
	oracleFixture, subjectFixture *blocktexttest.Fixture
	window                        heldWindow
}

const contractedCutTemplate = "the history read at a cut, its block texts copied and the contract migrations applied"

func contractedCutPair(t *testing.T) cutPair {
	t.Helper()
	var p cutPair
	p.oracle, p.oracleFixture = blocksAtACutHistory(t)
	built := blocksAtACutFilled(t)
	p.subject = storetest.OpenFilled(t, storetest.Filled{Key: contractedCutTemplate, From: &built, Fill: func(ctx context.Context, database *store.Store) error {
		service := docs.New(docs.Deps{Store: database, Origins: testOrigins})
		copied := service.CopyBlockTextsToTheEndForTest(ctx, 100)
		if err := errors.Join(copied, service.Shutdown(ctx)); err != nil {
			return fmt.Errorf("copy the block texts: %w", err)
		}
		refstest.ApplyContract(t, database.Pool)
		return nil
	}})
	p.subjectFixture = blocksAtACutBuilt.On(p.subject)
	p.window = chooseHeldWindow(t, p.subject)
	for _, database := range []*store.Store{p.oracle, p.subject} {
		p.window.write(t, database)
	}
	return p
}

func (p cutPair) served(t *testing.T, database *store.Store) *server {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{p.window.word: queryVector()}}
	_, _, _, s := newRegisteredTestServer(t, testServerOptions{store: database, embedder: embedder})
	return s
}

func (p cutPair) requireSameReads(t *testing.T, phase string, read, oracleRead *server) {
	t.Helper()
	requireSameBlocksAtTheCuts(t, phase, read, p.oracle)
	requireTheHeldBlockWins(t, phase, p.window, read, oracleRead, p.oracle)
	requireTheSameKeywordHit(t, phase, p.oracleFixture.Documents[0].ID, read, oracleRead, p.oracle)
}

const blocksAtACutTemplate = "the block-text fixture in main's shape, with a later version of this build"

var blocksAtACutBuilt *blocktexttest.Fixture

func blocksAtACutHistory(t *testing.T) (*store.Store, *blocktexttest.Fixture) {
	t.Helper()
	database := storetest.OpenFilled(t, blocksAtACutFilled(t))
	return database, blocksAtACutBuilt.On(database)
}

func blocksAtACutFilled(t *testing.T) storetest.Filled {
	return storetest.Filled{Key: blocksAtACutTemplate, Fill: func(_ context.Context, database *store.Store) error {
		fixture := blocktexttest.HistoryWithoutReplays(t, database)
		refstest.AsMainLeavesThem(t, database.Pool)
		design := fixture.Documents[0]
		design.Write(t, design.Versions[len(design.Versions)-1].Markdown+"\nOne more paragraph, written by this build after the history took main's shape.\n")
		blocksAtACutBuilt = fixture
		return nil
	}}
}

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

type historyCut struct {
	document, slug string
	number         int
	cut            asof.Cut
	markdown       string
}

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

func markdownDigest(markdown string) string {
	sum := sha256.Sum256([]byte(markdown))
	return fmt.Sprintf("%s (%d bytes)", hex.EncodeToString(sum[:]), len(markdown))
}

func shownBlockText(text string) string {
	if len(text) <= 160 {
		return strconv.Quote(text)
	}
	sum := sha256.Sum256([]byte(text))
	return fmt.Sprintf("%s… (%d bytes, sha256 %s)", strconv.Quote(text[:80]), len(text), hex.EncodeToString(sum[:8]))
}

func requireSameBlocksAtTheCuts(t *testing.T, phase string, read *server, oracle *store.Store) {
	t.Helper()
	ctx := context.Background()
	differ, blocks := 0, 0
	for _, version := range historyCuts(t, oracle) {
		at := fmt.Sprintf("%s at the cut %s (version %d)", version.slug, version.cut, version.number)
		stored, token, texts, err := read.versionAtTheCut(asof.WithCut(ctx, version.cut), version.document, 0, true)
		if err != nil {
			t.Fatalf("%s: versionAtTheCut of %s: %v", phase, at, err)
		}
		got := map[string]string{at: fmt.Sprintf("markdown %s, token %v", markdownDigest(stored.Text), token)}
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

type heldWindow struct {
	document, first, second, word string
}

var heldWord = regexp.MustCompile(`\b[A-Za-z]{6,}\b`)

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
				  and exists (select from document_search ds where ds.artifact_id = $1 and ds.search @@ q.tsq)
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

func (w heldWindow) write(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		values ('document_block', $1::text || '#' || $5, 'A window of two blocks', md5($1::text), md5($1::text), $2, $3::vector, now(), $4, $6)
	`, w.document, embed.BedrockModel, embed.Literal(queryVector()), []string{w.first, w.second}, w.first, blocktexttest.Project); err != nil {
		t.Fatalf("write the meaning row's window over %s and %s of %s: %v", w.first, w.second, w.document, err)
	}
}

func searchHitOf(t *testing.T, read *server, parameters searchParameters, kind, id string) (displaymodel.SearchResult, bool) {
	t.Helper()
	ctx := context.Background()
	viewer, err := access.Resolve(ctx, read.deps.Store.Pool, model.BrowserActor(parameters.who.ID))
	if err != nil {
		t.Fatalf("resolve what %s may read: %v", parameters.who.ID, err)
	}
	parameters.viewer = viewer
	response, err := read.runSearch(withHeldViewer(ctx, viewer), directSearchOrigin(), parameters)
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

func writtenHit(t *testing.T, hit displaymodel.SearchResult) string {
	t.Helper()
	written, err := json.Marshal(hit)
	if err != nil {
		t.Fatalf("write out a hit: %v", err)
	}
	return string(written)
}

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

func requireTheHeldBlockWins(t *testing.T, phase string, window heldWindow, read, oracleRead *server, oracle *store.Store) {
	t.Helper()
	parameters := searchParameters{text: window.word, limit: searchDefaultLimit, who: blockHistoryReader}
	hit, found := searchHitOf(t, read, parameters, "document", window.document)
	oracleHit, oracleFound := searchHitOf(t, oracleRead, parameters, "document", window.document)
	if !found || !oracleFound {
		t.Fatalf("%s: the meaning search for %q answers a hit on %s: %t on the subject and %t on the oracle, want both",
			phase, window.word, window.document, found, oracleFound)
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
