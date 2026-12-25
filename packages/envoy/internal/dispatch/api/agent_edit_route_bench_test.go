//go:build !race

// This file holds BenchmarkAgentEditRoute, which measures the memory and the work one agent edit
// costs through the HTTP route a Dispatch agent writes with. The race build must not compile it:
// the detector's shadow memory and its instrumented allocations change the bytes an operation
// reports, so the measurement would say nothing about the edit, and nothing here exercises
// concurrency for the detector to catch (docs/agent_edit_bench_test.go and
// docs/upload_memory_test.go give the same reason for their own build tag).

package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// agentEditRouteAnchors is how many open anchored comments the anchored rows' document holds, the
// count the document service's own benchmark measures (docs/agent_edit_bench_test.go's
// agentEditAnchors).
const agentEditRouteAnchors = 80

// agentEditRouteCommenter is who the anchored rows' comments are written by, as the comment
// route's caller is.
var agentEditRouteCommenter = model.Actor{Kind: "user", ID: "alice"}

// agentEditRouteWait bounds each wait the fixture makes on a room: a room that takes longer than
// this to load or to answer a peer is stuck rather than slow, and the row says which wait it
// stuck in rather than running to the binary's timeout.
const agentEditRouteWait = 2 * time.Minute

// agentEditRouteRow is one row of BenchmarkAgentEditRoute: the room the edit meets, how many open
// anchored comments the document holds, and whether the edit carries a summary, which takes the
// route's named-version path (applyEdits).
type agentEditRouteRow struct {
	warm    bool
	anchors int
	named   bool
}

// BenchmarkAgentEditRoute measures one agent edit of one paragraph in the middle of a document of
// 100 KiB and of 1 MiB of prose, sent to POST /api/v1/artifacts/{id}/edits on the server
// newTestServer mounts, timed through the response's last byte. The documents and the edit are
// BenchmarkAgentEdit's (docs/agent_edit_bench_test.go): the same prose, the same one-paragraph
// replace, the same anchored fixtures. What this measures beyond that benchmark is everything the
// route does around the four document calls - the transaction, the owner's status, the write
// advice, the event and the answer it writes (applyEdits).
//
// The rows are warm and cold, each plain, anchored and named, and the load and render arms of the
// cold rows:
//
//   - warm's room is held through the edit by a read-only peer running in a child copy of this
//     test binary, so the document it decodes is not in the measured process's heap;
//     the warm write speculates on that room, while cold decodes stored state;
//   - the anchored rows hold agentEditRouteAnchors open anchored comments, none of them on the
//     edited paragraph, so what they measure beyond the plain rows is the refresh of every open
//     anchor;
//   - the named rows send the same edit with a summary, which takes NamedVersion and
//     namedVersionDiff: it reads the two versions' stored markdown and renders nothing;
//   - load and render, and the anchored pair, are the two halves of what a cold edit of this
//     fixture's documents pays before it changes anything, measured on a stored history the row
//     never writes to: load the stored history's read and decode (loadFork), render the one render
//     the cold edit's load makes of what it decoded (renderLoaded). The cold rows' bounds subtract
//     them.
//
// Each iteration's setup runs outside the timer on a fresh document of the same shape and
// history, seeded and versioned once, and the settlement the edit arms stays outside the timed
// request: the server settles an hour after a write (write_bound_bench_test.go keeps a
// settlement out of its timed writes the same way), so no settlement runs inside a row.
//
// Every row reports the fixture's markdown length beside B/op, as the document service's rows do.
// Each finished document is compacted after the service quiesces, with the timer stopped:
// compact-B/op reports that later pass, not part of the edit's B/op.
func BenchmarkAgentEditRoute(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int
	}{
		{"size=100KiB", 100 << 10},
		{"size=1MiB", 1 << 20},
	} {
		b.Run(size.name, func(b *testing.B) {
			fixture := newAgentEditRouteFixture(b, agentEditRouteProse(b, size.bytes))
			b.Run("warm", func(b *testing.B) { fixture.run(b, agentEditRouteRow{warm: true}) })
			b.Run("cold", func(b *testing.B) { fixture.run(b, agentEditRouteRow{}) })
			b.Run("load", func(b *testing.B) { fixture.runRead(b, 0, false) })
			b.Run("render", func(b *testing.B) { fixture.runRead(b, 0, true) })
			b.Run("warm-anchored", func(b *testing.B) {
				fixture.run(b, agentEditRouteRow{warm: true, anchors: agentEditRouteAnchors})
			})
			b.Run("cold-anchored", func(b *testing.B) {
				fixture.run(b, agentEditRouteRow{anchors: agentEditRouteAnchors})
			})
			// Rows of their own rather than rows under cold-anchored, as the document service's
			// benchmark holds its own: a row that calls b.Run is not measured itself.
			b.Run("cold-anchored-load", func(b *testing.B) { fixture.runRead(b, agentEditRouteAnchors, false) })
			b.Run("cold-anchored-render", func(b *testing.B) { fixture.runRead(b, agentEditRouteAnchors, true) })
			b.Run("warm-named", func(b *testing.B) { fixture.run(b, agentEditRouteRow{warm: true, named: true}) })
			b.Run("cold-named", func(b *testing.B) { fixture.run(b, agentEditRouteRow{named: true}) })
		})
	}
}

// agentEditRouteProseBytes is how long the prose of each size is, the lengths the document
// service's fixture measures (docs/prose_fixture_test.go's TestTheProseFixturesMeasureAsPlanned).
// The two fixtures must be the same bytes, since the two benchmarks' rows are read beside each
// other, so each size's length is held here.
var agentEditRouteProseBytes = map[int]int{100 << 10: 101_112, 1 << 20: 1_048_360}

// agentEditRouteProse is the markdown every document of a size holds: whole sections of up to
// size bytes, each a heading, a paragraph with inline marks, a list, a table and a code block.
// It stays a local copy of docs' proseMarkdown because the measurement Job copies only added
// test/fixture files onto the base, not production support packages or modified files.
// It fails the benchmark where it is not that fixture's length to the byte.
func agentEditRouteProse(tb testing.TB, size int) string {
	tb.Helper()
	padding := " " + strings.Repeat("word ", 279) + "word"
	var markdown, next strings.Builder
	for section := 0; ; section++ {
		next.Reset()
		writeAgentEditRouteSection(&next, section, padding)
		if markdown.Len()+next.Len() > size {
			break
		}
		markdown.WriteString(next.String())
	}
	text := markdown.String()
	want, named := agentEditRouteProseBytes[size]
	if !named {
		tb.Fatalf("no prose length is recorded for %d bytes", size)
	}
	if len(text) != want {
		tb.Fatalf("the prose of %d bytes is %d bytes, want the document service's fixture, %d", size, len(text), want)
	}
	return text
}

// writeAgentEditRouteSection writes one section of the prose, byte for byte as docs'
// writeProseSection writes it.
func writeAgentEditRouteSection(markdown *strings.Builder, section int, padding string) {
	fmt.Fprintf(markdown, "## Section %d\n\n", section)
	fmt.Fprintf(markdown, "Paragraph %d holds **bold text**, `inline code`, *emphasis* and a "+
		"[link](https://example.com/%d) among the ordinary words a spec's paragraph runs to.%s\n\n",
		section, section, padding)
	markdown.WriteString("- the first item\n- the second item with `code`\n- the third item\n\n")
	fmt.Fprintf(markdown, "| Column | Value |\n| --- | --- |\n| row %d | cell |\n| other | cell |\n\n", section)
	markdown.WriteString("```go\nfunc example() int {\n\treturn 1\n}\n```\n\n")
}

// agentEditRouteFixture is one API server on a database of its own, with the document websocket
// the warm rows' peer connects to, and the prose every document it makes holds.
type agentEditRouteFixture struct {
	handler  http.Handler
	database *store.Store
	// documents is the server's own document service, for the room checks and the fixture's
	// writes: the rows measure the route over this service, not over one of their own.
	documents *docs.Service
	// serverURL is the address of the document socket the warm rows' peer connects to, served
	// with every socket's schema version rewritten to one the fleet does not admit, so that peer
	// is admitted read-only, as the document service's own benchmark admits its peer.
	serverURL string
	markdown  string
	// sections is how many numbered sections the prose holds, one paragraph each.
	sections int
	// made numbers the issues, documents and comments the fixture makes, so each iteration's
	// document is its own.
	made     atomic.Int64
	comments atomic.Int64
}

// newAgentEditRouteFixture builds the server every row of one size measures on: an hour's
// settlement delay, so no settlement runs inside a timed request, and the document socket, so a
// warm row's peer is admitted.
func newAgentEditRouteFixture(b *testing.B, markdown string) *agentEditRouteFixture {
	b.Helper()
	handler, database, deps := newTestServer(b, testServerOptions{settle: time.Hour, documentSocket: true})
	documents, isService := deps.Docs.(*docs.Service)
	if !isService {
		b.Fatalf("the test server's document service is %T, want a *docs.Service", deps.Docs)
	}
	fixture := &agentEditRouteFixture{
		handler:   handler,
		database:  database,
		documents: documents,
		markdown:  markdown,
		sections:  strings.Count(markdown, "## Section "),
	}
	if fixture.sections < 3 {
		b.Fatalf("the prose holds %d sections, too few to edit one in the middle", fixture.sections)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The socket presents a schema version the live fleet does not admit, so its admission is
		// read-only whatever the page is (docs.Service.authorize), and the Hocuspocus token the
		// peer sends is answered from that same admission, so the peer is granted the readonly
		// scope (docs/agent_edit_bench_test.go's newAgentEditFixture does this).
		query := r.URL.Query()
		query.Set("schema_version", "0")
		query.Del("schema_creatable")
		r.URL.RawQuery = query.Encode()
		documents.ServeHTTP(w, r)
	}))
	testcleanup.Add(b, server.Close)
	fixture.serverURL = server.URL
	return fixture
}

// editedSection is the section the measured edit rewrites: the one in the middle of the document,
// so the anchored rows' anchors lie on both sides of it.
func (f *agentEditRouteFixture) editedSection() int { return f.sections / 2 }

// editedPhrase is the phrase the edit replaces, the opening of the edited section's paragraph,
// which stands once in the document and which no anchor covers.
func (f *agentEditRouteFixture) editedPhrase() string {
	return fmt.Sprintf("Paragraph %d holds", f.editedSection())
}

// run measures one agent edit of the row's kind per iteration, sent through the route. Every
// iteration builds its own document, holds or refuses its room, and lets the room go again, all
// outside the timer.
func (f *agentEditRouteFixture) run(b *testing.B, row agentEditRouteRow) {
	var compactBytes uint64
	b.ReportAllocs()
	b.ResetTimer()
	for iteration := range b.N {
		b.StopTimer()
		artifactID := f.newDocument(b, row.anchors)
		var peer *agentEditRoutePeer
		if row.warm {
			peer = f.holdRoom(b, artifactID)
		} else {
			f.refuseResidentRoom(b, artifactID, "before the cold edit")
		}
		// The replacement names the document, so no two iterations write one markdown.
		replacement := fmt.Sprintf("Paragraph %d keeps edit %d of %s", f.editedSection(), iteration, artifactID)
		body := map[string]any{
			"actor": sessionActor(),
			"ops":   []map[string]any{{"op": "replace", "find": f.editedPhrase(), "with": replacement}},
		}
		if row.named {
			body["summary"] = fmt.Sprintf("Edit %d of %s", iteration, artifactID)
		}
		request := f.editRequest(b, artifactID, body)
		response := httptest.NewRecorder()
		b.StartTimer()
		f.handler.ServeHTTP(response, request)
		b.StopTimer()
		f.checkEdit(b, row, artifactID, response)
		f.releaseDocument(b, peer, artifactID)
		if err := f.documents.Quiesce(context.Background()); err != nil {
			b.Fatalf("quiesce after the edit of %s: %v", artifactID, err)
		}
		var compactBefore, compactAfter runtime.MemStats
		runtime.ReadMemStats(&compactBefore)
		deleted, err := docs.NewPgVersioned(f.database).Compact(context.Background(), artifactID, 1)
		runtime.ReadMemStats(&compactAfter)
		compactBytes += compactAfter.TotalAlloc - compactBefore.TotalAlloc
		if err != nil {
			b.Fatalf("compact after the edit of %s: %v", artifactID, err)
		}
		if row.anchors > 0 && deleted == 0 {
			b.Fatalf("the anchored document %s compacted no update rows", artifactID)
		}
		b.StartTimer()
	}
	b.StopTimer()
	b.ReportMetric(float64(compactBytes)/float64(b.N), "compact-B/op")
	b.ReportMetric(float64(len(f.markdown)), "markdown-bytes")
}

// editRequest is the edit the row sends, built outside the timer so what is timed is the request
// the server serves and the answer it writes.
func (f *agentEditRouteFixture) editRequest(b *testing.B, artifactID string, body map[string]any) *http.Request {
	b.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		b.Fatalf("encode the edit of %s: %v", artifactID, err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	// The caller is an agent's session, as the edits route's caller is (sessionRequest).
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

// checkEdit fails the row unless the route answered the edit it measured - 200, a changed
// document and a version - and unless the room stood where the row says: a cold edit loads none,
// and a warm one keeps the room it was made in.
func (f *agentEditRouteFixture) checkEdit(b *testing.B, row agentEditRouteRow, artifactID string, response *httptest.ResponseRecorder) {
	b.Helper()
	if response.Code != http.StatusOK {
		b.Fatalf("the edit of %s = %d, want 200: %s", artifactID, response.Code, response.Body.String())
	}
	var answer struct {
		Changed bool           `json:"changed"`
		Version *model.Version `json:"version"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		b.Fatalf("decode the edit's answer: %v", err)
	}
	if !answer.Changed || answer.Version == nil {
		b.Fatalf("the edit of %s answered changed=%v version=%v, want a changed document with a version",
			artifactID, answer.Changed, answer.Version)
	}
	if row.named && !answer.Version.Named {
		b.Fatalf("the named edit of %s wrote version %d, which is not named", artifactID, answer.Version.Number)
	}
	if row.warm {
		f.awaitResidentRoom(b, artifactID, "after the warm edit")
		return
	}
	f.refuseResidentRoom(b, artifactID, "after the cold edit")
}

// routeColdLoad and routeColdLoadRendering are the head's cold load and the one render that load
// makes of what it decoded, the cold edit's own calls (docs.Service.ColdLoadForTest and
// ColdLoadRenderingForTest), which a package outside docs reaches through those methods alone.
// agent_edit_route_bench_hooks_test.go installs them. job.sh lists that file in copySkipped, so in
// the base tree they stay nil and the arms make the exported calls that tree has.
var (
	routeColdLoad          func(ctx context.Context, documents *docs.Service, artifactID string) (*crdt.Doc, error)
	routeColdLoadRendering func(ctx context.Context, documents *docs.Service, artifactID string, fork *crdt.Doc) (string, error)
)

// runRead measures, on a stored history it never writes to, what a cold edit of this fixture's
// documents pays before it changes anything: load, the stored history's read and decode
// (loadFork), and render, the one render the cold edit's load makes of the document that load
// decoded (renderLoaded), in a transaction opened and joined as the route opens the edit's. Each
// iteration runs the row's calls on the same history, and the check outside the timer is that they
// answered the document the store holds.
func (f *agentEditRouteFixture) runRead(b *testing.B, anchors int, render bool) {
	artifactID := f.newDocument(b, anchors)
	f.refuseResidentRoom(b, artifactID, "before the reads")
	want := forkMarkdown(b, artifactID, f.loadFork(b, artifactID))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		var fork *crdt.Doc
		ctx, end := context.Background(), func() {}
		if render {
			fork = f.loadFork(b, artifactID)
			ctx, end = f.joinedRead(b)
		}
		b.StartTimer()
		var markdown string
		if render {
			var err error
			if markdown, err = f.renderLoaded(ctx, artifactID, fork); err != nil {
				b.Fatalf("render the stored document of %s: %v", artifactID, err)
			}
		} else {
			fork = f.loadFork(b, artifactID)
		}
		b.StopTimer()
		end()
		if !render {
			markdown = forkMarkdown(b, artifactID, fork)
		}
		if markdown != want {
			b.Fatalf("the row read %d bytes of %s, want the stored document's %d", len(markdown), artifactID, len(want))
		}
		b.StartTimer()
	}
	b.StopTimer()
	if err := f.documents.Quiesce(context.Background()); err != nil {
		b.Fatalf("quiesce after reading %s: %v", artifactID, err)
	}
	b.ReportMetric(float64(len(f.markdown)), "markdown-bytes")
}

// loadFork is the load arm: the stored history read and decoded under a client of its own, as the
// cold edit's load makes them (routeColdLoad). In the base tree it is the exported calls that load
// makes there: the store's versioned read (docs.PgVersioned.Load), and the decode of what it read
// into a document with its format cleanup off, as a fork decodes it.
func (f *agentEditRouteFixture) loadFork(b *testing.B, artifactID string) *crdt.Doc {
	b.Helper()
	ctx := context.Background()
	if routeColdLoad != nil {
		fork, err := routeColdLoad(ctx, f.documents, artifactID)
		if err != nil {
			b.Fatalf("load the stored history of %s: %v", artifactID, err)
		}
		return fork
	}
	loaded, err := docs.NewPgVersioned(f.database).Load(ctx, artifactID)
	if err != nil {
		b.Fatalf("load the stored history of %s: %v", artifactID, err)
	}
	fork := crdt.New(crdt.WithClientID(crdt.NewClientID()), crdt.WithFormatCleanup(false))
	if err := crdt.ApplyUpdateV1(fork, loaded.Update, nil); err != nil {
		b.Fatalf("decode the stored history of %s: %v", artifactID, err)
	}
	return fork
}

// renderLoaded is the render arm: the one render the cold edit's load makes of fork, the document
// it decoded of artifactID (routeColdLoadRendering), answering its markdown. The base's cold edit
// renders no layout, so in that tree the arm is the comparison measurement made by the exported
// calls the head's makes that the base has: the unshared read of the document and its render with
// its layout.
func (f *agentEditRouteFixture) renderLoaded(ctx context.Context, artifactID string, fork *crdt.Doc) (string, error) {
	if routeColdLoadRendering != nil {
		return routeColdLoadRendering(ctx, f.documents, artifactID, fork)
	}
	valid, err := pmdoc.ReadUnshared(fork.GetXmlFragment("prosemirror"))
	if err != nil {
		return "", err
	}
	markdown, _, _, err := valid.RenderWithLayout()
	return markdown, err
}

// joinedRead opens a transaction as the route opens an edit's (server.begin) and joins it with
// Docs.Join, for the render arm to read in; end rolls it back, since the arm writes nothing.
func (f *agentEditRouteFixture) joinedRead(b *testing.B) (joined context.Context, end func()) {
	b.Helper()
	ctx := context.Background()
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		b.Fatalf("begin the render arm's transaction: %v", err)
	}
	if err := limitToTransactionBound(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		b.Fatalf("bound the render arm's transaction: %v", err)
	}
	joined, ledger := f.documents.Join(ctx, tx)
	return joined, func() {
		ledger.Discard()
		_ = tx.Rollback(ctx)
	}
}

// forkMarkdown is the document fork holds of artifactID, rendered as a peer renders what it syncs.
func forkMarkdown(b *testing.B, artifactID string, fork *crdt.Doc) string {
	b.Helper()
	tree, err := pmdoc.Read(fork.GetXmlFragment("prosemirror"))
	if err != nil {
		b.Fatalf("read the stored document of %s: %v", artifactID, err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		b.Fatalf("render the stored document of %s: %v", artifactID, err)
	}
	return markdown
}

// newDocument stores one more document of the fixture's prose, on an issue of its own, as artifact
// creation does: docs.CreateDocument, which writes the document's row and its node
// (docs.QueueNewArtifact), seeds its text and writes and indexes its version 1
// (docs.WriteDocumentText), in one transaction. The fixture records no creation event, so what the
// node write and the index stated is appended at none (graphstore.NoEvent). A version past the
// write's bound leaves its blocks owed to the block-index reconciliation, which a deployment runs
// every BlockIndexReconcileInterval; it runs here once the create has committed, so every document
// a row edits holds the index of its version 1, as a document an agent edits has by then. With
// anchors above zero it then opens that many anchored comments over it, each on a phrase of a text
// block of its own and none on the edited paragraph (anchorSites), each written as the comment
// route writes one: MarkQuote, then the comment row carrying the anchor it returned. The rows are
// written here rather than through the API because the prose is longer than a JSON request body
// may be (contracts.JSONRequestMaxBytes), and because these are the document service benchmark's
// own fixtures, built as it builds them (docs/agent_edit_bench_test.go's newDocument).
func (f *agentEditRouteFixture) newDocument(b *testing.B, anchors int) string {
	b.Helper()
	number := int(f.made.Add(1))
	issueKey := fmt.Sprintf("BENCH-%d", number)
	project := "BENCH"
	var artifactID string
	f.commit(b, func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger) error {
		if _, err := tx.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('BENCH', 'Benchmark', 'alice')
			on conflict (key) do nothing
		`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'BENCH', $2, 'Benchmark', '{"kind":"user","id":"alice"}', 'U')
		`, issueKey, number); err != nil {
			return err
		}
		artifact, written, err := docs.CreateDocument(ctx, f.documents, docs.NewArtifact{
			IssueKey: &issueKey, Project: &project, RefPrefix: issueKey,
			Slug: fmt.Sprintf("benchmark-%d", number), Name: "benchmark.md", CreatedBy: agentEditRouteCommenter,
		}, f.markdown)
		if err != nil {
			return err
		}
		artifactID = artifact.ID
		return ledger.Queue(func(batch *store.WriteBatch) error {
			graphstore.QueueCaused(batch, written.Node, graphstore.NoEvent)
			graphstore.QueueCaused(batch, written.Blocks, graphstore.NoEvent)
			return nil
		})
	})
	for range 4 {
		tick, err := f.documents.ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil)
		if err != nil {
			b.Fatalf("index the fixture's document: %v", err)
		}
		if tick.Documents == 0 {
			break
		}
	}
	if anchors == 0 {
		return artifactID
	}
	sites := f.anchorSites(b, anchors)
	f.commit(b, func(ctx context.Context, tx pgx.Tx, _ *docs.Ledger) error {
		for _, site := range sites {
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", f.comments.Add(1))
			anchored, err := f.documents.MarkQuote(ctx, artifactID, docs.MarkSpec{
				Kind: docs.MarkComment, ID: id, By: agentEditRouteCommenter,
			}, site.quote, site.occurrence)
			if err != nil {
				return fmt.Errorf("anchor a comment on %q: %w", site.quote, err)
			}
			if anchored.Quote != site.quote {
				return fmt.Errorf("the comment on %q anchored %q", site.quote, anchored.Quote)
			}
			anchor := model.Anchor{ArtifactID: artifactID, MarkID: id, Version: 1, Quote: anchored.Quote}
			if anchored.BlockID != "" {
				anchor.BlockID = &anchored.BlockID
			}
			encoded, err := json.Marshal(anchor)
			if err != nil {
				return err
			}
			// The comment's owner is the document's issue: a row names one owner
			// (comments_one_owner).
			if _, err := tx.Exec(ctx, `
				insert into comments (id, issue_key, author, body, anchor)
				values ($1, $2, '{"kind":"user","id":"alice"}', 'Anchored comment', $3)
			`, id, issueKey, encoded); err != nil {
				return err
			}
		}
		return nil
	})
	return artifactID
}

// agentEditRouteSite is one quote an anchored comment covers, with the occurrence that tells it
// from the same text elsewhere in the document (pmdoc.FindQuote's zero-based occurrence), nil
// where the quote stands once.
type agentEditRouteSite struct {
	quote      string
	occurrence *int
}

// anchorSites spreads anchors evenly over the document's sections, never over the edited one, as
// the document service's benchmark spreads its own: a section's paragraph opening stands once in
// the document, and where there are fewer sections than anchors a section carries a second and a
// third anchor on list items of its own, found by the occurrence its section number is.
func (f *agentEditRouteFixture) anchorSites(b *testing.B, anchors int) []agentEditRouteSite {
	b.Helper()
	usable := make([]int, 0, f.sections)
	for section := range f.sections {
		if section != f.editedSection() {
			usable = append(usable, section)
		}
	}
	if anchors > 3*len(usable) {
		b.Fatalf("%d anchors over %d sections: a section holds three anchorable blocks", anchors, len(usable))
	}
	sites := make([]agentEditRouteSite, 0, anchors)
	taken := make(map[int]int, len(usable))
	for index := range anchors {
		section := usable[index*len(usable)/anchors]
		occurrence := section
		switch taken[section] {
		case 0:
			sites = append(sites, agentEditRouteSite{quote: fmt.Sprintf("Paragraph %d holds", section)})
		case 1:
			sites = append(sites, agentEditRouteSite{quote: "the first item", occurrence: &occurrence})
		default:
			sites = append(sites, agentEditRouteSite{quote: "the third item", occurrence: &occurrence})
		}
		taken[section]++
	}
	return sites
}

// commit runs write inside a transaction joined with Docs.Join and commits it, as every document
// write runs. write is handed the ledger the join made, which a create queues its rows on
// (docs.QueueNewArtifact).
func (f *agentEditRouteFixture) commit(b *testing.B, write func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger) error) {
	b.Helper()
	ctx := context.Background()
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		b.Fatalf("begin the fixture's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // After the commit the rollback does nothing.
	joined, ledger := f.documents.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined, tx, ledger); err != nil {
		b.Fatalf("write the fixture's document: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		b.Fatalf("commit the fixture's document: %v", err)
	}
}

// holdRoom opens the document's room and keeps it resident for the iteration: a read-only peer,
// running in a child copy of this test binary, that asks for the document and holds its socket
// open. The peer's own copy of the document is decoded in that child, before the measured
// request starts, since connect answers only once the room has answered it.
func (f *agentEditRouteFixture) holdRoom(b *testing.B, artifactID string) *agentEditRoutePeer {
	b.Helper()
	peer := startAgentEditRoutePeer(b, f.serverURL, artifactID, "alice")
	peer.connect(b, "readonly")
	f.awaitResidentRoom(b, artifactID, "while the peer held it")
	return peer
}

// awaitResidentRoom waits until this process holds a room of the document, which a peer's
// connection loads, and fails the row naming when it waited where it never does.
func (f *agentEditRouteFixture) awaitResidentRoom(b *testing.B, artifactID, when string) {
	b.Helper()
	deadline := time.Now().Add(agentEditRouteWait)
	for time.Now().Before(deadline) {
		if slices.Contains(f.documents.ResidentRooms(), artifactID) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	b.Fatalf("no room of %s %s, within %s", artifactID, when, agentEditRouteWait)
}

// refuseResidentRoom fails the row where a room of the document is resident, which is what makes
// a cold row's write a cold one.
func (f *agentEditRouteFixture) refuseResidentRoom(b *testing.B, artifactID, when string) {
	b.Helper()
	if slices.Contains(f.documents.ResidentRooms(), artifactID) {
		b.Fatalf("a room of %s is resident %s", artifactID, when)
	}
}

// releaseDocument ends the iteration's hold on the document: the peer leaves, and the room is
// evicted, so the next iteration's document is the only one this process holds.
func (f *agentEditRouteFixture) releaseDocument(b *testing.B, peer *agentEditRoutePeer, artifactID string) {
	b.Helper()
	if peer != nil {
		peer.leave(b)
	}
	if err := f.documents.Evict(context.Background(), artifactID); err != nil {
		b.Fatalf("evict the room of %s: %v", artifactID, err)
	}
}

// The warm rows' room holder runs in a child copy of this test binary: B/op counts the
// allocations of every goroutine of the measured process, so a peer in this process would charge
// the measured request with its own apply of the update the room relays to it, and would hold
// its copy of the document in the measured heap (docs/testing.md, "A Go test that starts a copy
// of its own test binary"; docs/room_heap_test.go's heap peer and docs/agent_edit_bench_test.go's
// benchPeer are the same child).
//
// The copy is started with -test.run of the one test below, which reads the marker in its
// environment and runs as the peer. That is the form docs/testing.md names as needing no role in
// the package's TestMain and no copy refusal beside it: a copy started that way runs that one
// test even in a build of the tests without TestMain, so no copy of it can run the package's
// tests and start copies of its own.
const (
	agentEditRoutePeerChildEnv = "API_AGENT_EDIT_ROUTE_PEER_CHILD"
	agentEditRoutePeerURLEnv   = "API_AGENT_EDIT_ROUTE_PEER_URL"
	agentEditRoutePeerRoomEnv  = "API_AGENT_EDIT_ROUTE_PEER_ROOM"
	agentEditRoutePeerUserEnv  = "API_AGENT_EDIT_ROUTE_PEER_USER"
)

// agentEditRoutePeerTest names the test a copy runs as the room holder, for the -test.run the
// copy is started with.
const agentEditRoutePeerTest = "TestAgentEditRoutePeerChild"

// agentEditRoutePeerCommand is one command the benchmark sends its peer on the child's stdin, as
// one JSON line: connect, which opens the room's socket and waits for the room's document, and
// leave, which closes it.
type agentEditRoutePeerCommand struct {
	Op    string `json:"op"`
	Scope string `json:"scope,omitempty"`
}

// agentEditRoutePeerReply is the child's answer to one command, as one JSON line.
type agentEditRoutePeerReply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// TestAgentEditRoutePeerChild runs this process as a warm row's room holder when the benchmark
// started it as one, and runs nothing otherwise: a copy is started with this test's name and the
// marker in its environment (startAgentEditRoutePeer), and every other run of the package's
// tests skips it.
//
//nolint:paralleltest // in the copy that runs it, it is the only test, and it ends that process.
func TestAgentEditRoutePeerChild(t *testing.T) {
	if os.Getenv(agentEditRoutePeerChildEnv) != "1" {
		t.Skip("this process was not started as a warm row's room holder (" + agentEditRoutePeerChildEnv + " is not 1)")
	}
	os.Exit(runAgentEditRoutePeerChild())
}

// runAgentEditRoutePeerChild runs the room holder: a websocket peer of the room named in the
// environment, driven by JSON lines on stdin and answering on stdout. It answers the exit code of
// the copy, writing what went wrong to its stderr, which the benchmark prints with its failure.
func runAgentEditRoutePeerChild() int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(os.Stderr, "agent edit route peer: "+format+"\n", args...)
		return 1
	}
	serverURL := os.Getenv(agentEditRoutePeerURLEnv)
	artifactID := os.Getenv(agentEditRoutePeerRoomEnv)
	login := os.Getenv(agentEditRoutePeerUserEnv)
	if serverURL == "" || artifactID == "" || login == "" {
		return fail("missing environment (%s, %s, %s)", agentEditRoutePeerURLEnv, agentEditRoutePeerRoomEnv, agentEditRoutePeerUserEnv)
	}
	var peer *docspeer.Peer
	defer func() {
		if peer != nil {
			peer.Close()
		}
	}()
	writeReply := func(reply agentEditRoutePeerReply) error {
		encoded, err := json.Marshal(reply)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(append(encoded, '\n'))
		return err
	}
	reader := bufio.NewReader(os.Stdin)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) == 0 && errors.Is(err, io.EOF) {
			return 0
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return fail("read command: %v", err)
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			if errors.Is(err, io.EOF) {
				return 0
			}
			continue
		}
		var command agentEditRoutePeerCommand
		if decodeErr := json.Unmarshal([]byte(trimmed), &command); decodeErr != nil {
			_ = writeReply(agentEditRoutePeerReply{Error: fmt.Sprintf("decode command: %v", decodeErr)})
			return fail("decode command: %v", decodeErr)
		}
		switch command.Op {
		case "connect":
			if peer != nil {
				_ = writeReply(agentEditRoutePeerReply{Error: "peer already connected"})
				return fail("peer already connected")
			}
			connected, connectErr := connectAgentEditRoutePeer(serverURL, artifactID, login, command.Scope)
			if connectErr != nil {
				_ = writeReply(agentEditRoutePeerReply{Error: connectErr.Error()})
				return fail("connect: %v", connectErr)
			}
			peer = connected
			if writeErr := writeReply(agentEditRoutePeerReply{OK: true}); writeErr != nil {
				return fail("write connect reply: %v", writeErr)
			}
		case "leave":
			if peer != nil {
				peer.Close()
				peer = nil
			}
			if writeErr := writeReply(agentEditRoutePeerReply{OK: true}); writeErr != nil {
				return fail("write leave reply: %v", writeErr)
			}
			return 0
		default:
			_ = writeReply(agentEditRoutePeerReply{Error: "unknown command " + command.Op})
			return fail("unknown command %q", command.Op)
		}
	}
}

// connectAgentEditRoutePeer opens the room's socket in the child, authenticates as a browser's
// provider does and waits until the room has answered with the document, so the whole of the
// peer's copy is decoded here before the benchmark times anything. It refuses an admission that
// granted another scope than the row asks for: the fixture's socket presents a schema version the
// fleet does not admit, so a peer of it is granted readonly.
func connectAgentEditRoutePeer(serverURL, artifactID, login, scope string) (*docspeer.Peer, error) {
	wsURL := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + artifactID
	ctx, cancel := context.WithTimeout(context.Background(), agentEditRouteWait)
	defer cancel()
	peer, err := docspeer.DialContext(ctx, wsURL, http.Header{"X-Dispatch-User": []string{login}}, artifactID, crdt.New())
	if err != nil {
		return nil, err
	}
	granted, authErr := peer.Authenticate(strconv.Itoa(pmdoc.SchemaVersion()), agentEditRouteWait)
	if authErr != nil {
		peer.Close()
		return nil, fmt.Errorf("authenticate: %w", authErr)
	}
	if granted != scope {
		peer.Close()
		return nil, fmt.Errorf("the room granted scope %q, want %q", granted, scope)
	}
	select {
	case <-peer.Answers:
	case <-peer.Ended:
		peer.Close()
		return nil, fmt.Errorf("the room closed the connection before it answered with the document")
	case <-time.After(agentEditRouteWait):
		peer.Close()
		return nil, fmt.Errorf("the room did not answer with the document within %s", agentEditRouteWait)
	}
	return peer, nil
}

// agentEditRoutePeer is a browser holding a room open in a child copy of this test binary,
// driven by JSON lines on stdin. Its driver belongs to this binary's re-executed peer test;
// docs' benchPeer drives the corresponding child test in that package's binary.
type agentEditRoutePeer struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *storetest.LockedLog
	done   bool
}

// startAgentEditRoutePeer starts the child and leaves it waiting for its first command.
func startAgentEditRoutePeer(tb testing.TB, serverURL, artifactID, login string) *agentEditRoutePeer {
	tb.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+agentEditRoutePeerTest+"$")
	cmd.Env = append(
		withoutAgentEditRoutePeerEnv(os.Environ()),
		agentEditRoutePeerChildEnv+"=1",
		agentEditRoutePeerURLEnv+"="+serverURL,
		agentEditRoutePeerRoomEnv+"="+artifactID,
		agentEditRoutePeerUserEnv+"="+login,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		tb.Fatalf("open the peer's stdin: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		tb.Fatalf("open the peer's stdout: %v", err)
	}
	stderr := &storetest.LockedLog{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		tb.Fatalf("start the peer's child process: %v", err)
	}
	peer := &agentEditRoutePeer{cmd: cmd, stdin: stdin, stdout: bufio.NewReader(stdout), stderr: stderr}
	testcleanup.Add(tb, peer.stop)
	return peer
}

// withoutAgentEditRoutePeerEnv is env less every variable the child reads, so a copy is told what
// this row wants of it and nothing an earlier one left.
func withoutAgentEditRoutePeerEnv(env []string) []string {
	drop := map[string]struct{}{
		agentEditRoutePeerChildEnv: {}, agentEditRoutePeerURLEnv: {},
		agentEditRoutePeerRoomEnv: {}, agentEditRoutePeerUserEnv: {},
	}
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if _, omit := drop[name]; !omit {
			kept = append(kept, entry)
		}
	}
	return kept
}

// connect has the peer open the room's socket and wait until it holds the room's document,
// granted scope and no other.
func (p *agentEditRoutePeer) connect(tb testing.TB, scope string) {
	tb.Helper()
	p.send(tb, agentEditRoutePeerCommand{Op: "connect", Scope: scope})
}

// leave closes the peer's socket and waits for the child to exit.
func (p *agentEditRoutePeer) leave(tb testing.TB) {
	tb.Helper()
	p.send(tb, agentEditRoutePeerCommand{Op: "leave"})
	_ = p.stdin.Close()
	err := p.cmd.Wait()
	logged := p.stderr.String()
	p.done = true
	p.cmd, p.stdin, p.stdout, p.stderr = nil, nil, nil, nil
	if err != nil {
		tb.Fatalf("the peer's child exited with an error after it left: %v\nstderr: %s", err, logged)
	}
}

// stop kills a child that is still running, for a row that failed before its peer left.
func (p *agentEditRoutePeer) stop() {
	if p.done || p.cmd == nil {
		return
	}
	p.done = true
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	_ = p.cmd.Wait()
	p.cmd, p.stdin, p.stdout, p.stderr = nil, nil, nil, nil
}

// send writes one command to the child and waits for its reply, failing on a refusal with what
// the child wrote to its stderr.
func (p *agentEditRoutePeer) send(tb testing.TB, command agentEditRoutePeerCommand) {
	tb.Helper()
	encoded, err := json.Marshal(command)
	if err != nil {
		tb.Fatalf("encode the peer's command %q: %v", command.Op, err)
	}
	if _, err := p.stdin.Write(append(encoded, '\n')); err != nil {
		tb.Fatalf("write the peer's command %q: %v\nstderr: %s", command.Op, err, p.stderr.String())
	}
	type readResult struct {
		line []byte
		err  error
	}
	replies := make(chan readResult, 1)
	go func() {
		line, readErr := p.stdout.ReadBytes('\n')
		replies <- readResult{line: line, err: readErr}
	}()
	result := testwait.Receive(tb, fmt.Sprintf("the peer's reply to %q", command.Op), replies)
	if result.err != nil {
		tb.Fatalf("read the peer's reply to %q: %v\nstderr: %s", command.Op, result.err, p.stderr.String())
	}
	var reply agentEditRoutePeerReply
	if err := json.Unmarshal(bytes.TrimSpace(result.line), &reply); err != nil {
		tb.Fatalf("decode the peer's reply %q: %v\nstderr: %s", result.line, err, p.stderr.String())
	}
	if !reply.OK {
		tb.Fatalf("the peer's command %q failed: %s\nstderr: %s", command.Op, reply.Error, p.stderr.String())
	}
}
