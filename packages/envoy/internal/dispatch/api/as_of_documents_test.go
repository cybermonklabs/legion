package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func documentRead(t *testing.T, handler http.Handler, target string) asOfAnswer {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	return asOfAnswer{status: response.Code, header: response.Header().Clone(), body: bytes.Clone(response.Body.Bytes())}
}

func settleServed(t *testing.T, served *server) {
	t.Helper()
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
}

func requireRefusedAtCut(t *testing.T, what string, answer asOfAnswer, status int, code string) {
	t.Helper()
	var refusal refusalAnswer
	_ = json.Unmarshal(answer.body, &refusal)
	if answer.status != status || refusal.Code != code {
		t.Errorf("%s answers %d %s, want %d %s", what, answer.status, abbreviateAnswer(answer.body), status, code)
	}
}

const notesAtTheCut = "# Notes\n\nThe notes as the cut finds them.\n\n" +
	":::requirement{#r1}\nThe notes hold a requirement.\n:::\n\n" +
	"To be decided.\n\nTo be decided.\n\n" +
	"| Name | Value |\n| --- | --- |\n| cut | before |\n"

const repeatedBlockText = "To be decided."

func TestADocumentReadAtACutIsTheVersionThen(t *testing.T) {
	t.Parallel()
	documentService, handler, database := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "ASDV", "Documents read at a cut", "# Spec\n\nThe spec.\n")
	notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", notesAtTheCut).Artifact
	text := "/api/v1/artifacts/" + notes.ID + "/text"
	reads := []struct{ name, route, target, blocks string }{
		{name: "the document's text", route: "GET /api/v1/artifacts/{id}/text", target: text},
		{name: "the document's text with its blocks", route: "GET /api/v1/artifacts/{id}/text", target: text + "?blocks=true", blocks: "/blocks"},
		{name: "the document's blocks under its issue", route: "GET /api/v1/issues/{key}/artifacts/{slug}/blocks", target: "/api/v1/issues/" + issue.Key + "/artifacts/" + notes.Slug + "/blocks"},
		{name: "the document itself", route: "GET /api/v1/artifacts/{id}", target: "/api/v1/artifacts/" + notes.ID},
		{name: "the document's first version", route: "GET /api/v1/artifacts/{id}/versions/{number}", target: "/api/v1/artifacts/" + notes.ID + "/versions/1"},
	}
	then := make([]asOfAnswer, len(reads))
	for index, read := range reads {
		if then[index] = documentRead(t, handler, read.target); then[index].status != http.StatusOK {
			t.Fatalf("GET %s at the cut: status=%d body=%s", read.target, then[index].status, then[index].body)
		}
	}
	var thenText artifactText
	if err := json.Unmarshal(then[1].body, &thenText); err != nil {
		t.Fatalf("decode the text read at the cut: %v", err)
	}
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())

	editIssueDocument(t, handler, issue.Key, notes.Slug, []map[string]any{{"op": "insert", "after": "end", "markdown": "A version made after the cut.\n"}})
	peer := connectBrowserPeer(t, documentService, notes.ID)
	testcleanup.Add(t, peer.close)
	peer.appendParagraph(t, "Typed after the cut and versioned by nobody.")
	waitForLiveText(t, documentService, notes.ID, "versioned by nobody")
	var present artifactText
	if err := json.Unmarshal(documentRead(t, handler, text+"?blocks=true").body, &present); err != nil {
		t.Fatalf("decode the present text: %v", err)
	}
	if !strings.Contains(present.Markdown, "A version made after the cut.") || !strings.Contains(present.Markdown, "versioned by nobody") ||
		present.Version == nil || *present.Version != 2 {
		t.Fatalf("the present text is version %v %q, want version 2 holding the version and the edit made after the cut", present.Version, present.Markdown)
	}

	for index, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			asOf := documentRead(t, handler, withAsOf(t, read.target, cut))
			comparison := asOfComparison{route: read.route, cut: cut, world: &asOfWorld{}}
			for _, problem := range comparison.problems(then[index], asOf) {
				t.Errorf("%s: %s", read.target, problem)
			}
			if read.blocks == "" && !strings.HasSuffix(read.target, "/blocks") {
				return
			}
			doc, err := decodeAsOfBody(asOf.body)
			if err != nil {
				t.Fatalf("decode the answer at the cut: %v: %s", err, abbreviateAnswer(asOf.body))
			}
			blocks, markdown := doc, thenText.Markdown
			if read.blocks != "" {
				blocks = doc.(map[string]any)["blocks"]
				markdown, _ = doc.(map[string]any)["markdown"].(string)
			}
			listed, _ := blocks.([]any)
			if len(listed) == 0 {
				t.Fatalf("the answer at the cut lists no block: %s", abbreviateAnswer(asOf.body))
			}
			absent := absentPointers(asOf.header.Get(contracts.DispatchAsOfAbsentHeader))
			for _, member := range []string{"token", "embedding", "references", "id", "table/rows/*/id", "table/rows/*/cells/*/id"} {
				if pointer := read.blocks + "/*/" + member; !slices.Contains(absent, pointer) {
					t.Errorf("the answer at the cut names %v absent, want %s", absent, pointer)
				}
			}
			repeated := 0
			for position, element := range listed {
				block := element.(map[string]any)
				from, _ := block["from"].(json.Number).Int64()
				to, _ := block["to"].(json.Number).Int64()
				if from < 0 || to < from || int(to) > len(markdown) {
					t.Fatalf("block %d spans %d to %d, outside the %d bytes of the markdown at the cut", position, from, to, len(markdown))
				}
				blockText := markdown[from:to]
				id, given := block["id"]
				switch {
				case blockText == repeatedBlockText:
					repeated++
					if given {
						t.Errorf("block %d (%q) gives the id %v at the cut: a version that holds its text twice records no id of either", position, blockText, id)
					}
				case !given || id == "":
					t.Errorf("block %d (%q) gives no id at the cut, which the version's block index records", position, blockText)
				}
				for _, member := range []string{"token", "embedding", "references"} {
					if value, ok := block[member]; ok {
						t.Errorf("block %d (%q) gives %s %v at the cut, which the version does not record", position, blockText, member, value)
					}
				}
				if table, ok := block["table"].(map[string]any); ok {
					for _, row := range table["rows"].([]any) {
						if _, ok := row.(map[string]any)["id"]; ok {
							t.Errorf("a row of table %v gives an id at the cut, which the block index does not record", id)
						}
						for _, cell := range row.(map[string]any)["cells"].([]any) {
							if _, ok := cell.(map[string]any)["id"]; ok {
								t.Errorf("a cell of table %v gives an id at the cut, which the block index does not record", id)
							}
						}
					}
				}
			}
			if repeated != 2 {
				t.Errorf("the answer at the cut lists %d blocks of the text %q, want the 2 the version holds", repeated, repeatedBlockText)
			}
		})
	}
}

func TestAVersionThisBuildCannotReadIsReadAtACutAsItsBlocksAre(t *testing.T) {
	t.Parallel()
	_, handler, database, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "ASDU", "Versions this build cannot read", "The spec.\n")
	const answerWord = "kestrel"
	newer := "Before.\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
	versions := []struct {
		name, markdown string
		holdsAsk       bool
	}{
		{name: "plain", markdown: newer},
		{name: "planned", markdown: newer + "\n:::plan_task{#t1}\nRead the version.\n:::\n"},
		{name: "asked", holdsAsk: true, markdown: newer + "\n" +
			`:::ask{#count urgency="low" multiple="false" state="answered" answered_by="alice" selected="[&#x22;Heron&#x22;]" answer="The ` +
			answerWord + ` count."}` + "\nWhich count goes first?\n\n- Heron: The first.\n- Egret: The second.\n:::\n"},
	}
	documents := make([]model.Artifact, len(versions))
	for index, version := range versions {
		documents[index] = uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, version.name+".md", "Before.\n").Artifact
	}
	settleServed(t, served)
	for index, version := range versions {
		written, err := database.Pool.Exec(t.Context(), `update artifact_versions set markdown = $2 where artifact_id = $1`,
			documents[index].ID, version.markdown)
		if err != nil || written.RowsAffected() != 1 {
			t.Fatalf("store the %s version a newer build wrote: %v, %d rows; want one", version.name, err, written.RowsAffected())
		}
	}
	cut := databaseCut(t, database)

	for index, version := range versions {
		for _, query := range []string{"", "?blocks=true"} {
			for _, readsAsks := range []bool{false, true} {
				target := withAsOf(t, "/api/v1/artifacts/"+documents[index].ID+"/text"+query, cut)
				response := textRead(t, handler, target, readsAsks)
				what := fmt.Sprintf("GET %s (the %s version, Dispatch-Asks %t)", target, version.name, readsAsks)
				if version.holdsAsk || query != "" {
					var refusal refusalAnswer
					_ = json.Unmarshal(response.Body.Bytes(), &refusal)
					if response.Code != http.StatusConflict || refusal.Code != "DOC_NEWER_CONTENT" {
						t.Errorf("%s answers %d %s, want 409 DOC_NEWER_CONTENT", what, response.Code, abbreviateAnswer(response.Body.Bytes()))
					}
					if strings.Contains(response.Body.String(), answerWord) {
						t.Errorf("%s shows %q, a word of the answer the stored version holds: %s", what, answerWord, response.Body.String())
					}
					continue
				}
				var text artifactText
				if err := json.Unmarshal(response.Body.Bytes(), &text); response.Code != http.StatusOK || err != nil {
					t.Errorf("%s answers %d %s (%v), want 200 with the stored markdown", what, response.Code, abbreviateAnswer(response.Body.Bytes()), err)
					continue
				}
				if text.Markdown != version.markdown {
					t.Errorf("%s serves the markdown %q, want the stored %q", what, text.Markdown, version.markdown)
				}
			}
		}
	}
}

func TestAVersionThatNamesNoTypeIsRefusedAtACut(t *testing.T) {
	t.Parallel()
	for _, variant := range []struct {
		name      string
		fileStore bool
		status    int
		code      string
	}{
		{name: "with a file store", fileStore: true, status: http.StatusInternalServerError, code: "FILE_MISSING"},
		{name: "with no file store", status: http.StatusServiceUnavailable, code: "FILE_STORE_UNAVAILABLE"},
	} {
		t.Run(variant.name, func(t *testing.T) {
			t.Parallel()
			options := testServerOptions{}
			if variant.fileStore {
				options.files = filestest.NewMemory()
			}
			handler, database, _, served := newRegisteredTestServer(t, options)
			type versionCase struct {
				stores, project, write string
				newer                  string
				typeless               bool
				issue                  string
				document               model.Artifact
				number                 int
				markdown               string
			}
			cases := []*versionCase{
				{stores: "no markdown, no bytes and no hash", project: "ASNT", typeless: true,
					write: `update artifact_versions set markdown = null, content = null, sha256 = null where artifact_id = $1`},
				{stores: "no markdown, no bytes and no hash, after a version that stores markdown", project: "ASNO", typeless: true,
					newer: twoChecks + "\nThe second version, whose row the test then empties.\n",
					write: `update artifact_versions set markdown = null, content = null, sha256 = null where artifact_id = $1 and number = 2`},
				{stores: "the empty markdown", project: "ASNE", write: `update artifact_versions set markdown = '' where artifact_id = $1`},
				{stores: "markdown", project: "ASNM"},
			}
			for _, c := range cases {
				c.issue = createInteractionIssue(t, handler, c.project, "A version read at a cut", "The spec.\n").Key
				c.document = uploadDocument(t, handler, "/api/v1/issues/"+c.issue, "verification.md", twoChecks).Artifact
				if c.newer != "" {
					uploadDocument(t, handler, "/api/v1/issues/"+c.issue, "verification.md", c.newer)
				}
			}
			settlePendingDocuments(t, database, served)
			settleServed(t, served)
			for _, c := range cases {
				if c.write != "" {
					if _, err := database.Pool.Exec(t.Context(), c.write, c.document.ID); err != nil {
						t.Fatalf("write the version that stores %s: %v", c.stores, err)
					}
				}
				var numbers []int
				var markdowns []*string
				var typeless []bool
				if err := database.Pool.QueryRow(t.Context(), `
					select array_agg(number order by number), array_agg(markdown order by number),
					       array_agg(markdown is null and content is null and sha256 is null order by number)
					from artifact_versions where artifact_id = $1`, c.document.ID).Scan(&numbers, &markdowns, &typeless); err != nil {
					t.Fatalf("read the versions of the document whose newest version stores %s: %v", c.stores, err)
				}
				storing := make([]bool, len(markdowns))
				for index, markdown := range markdowns {
					storing[index] = markdown != nil
				}
				want := []bool{!c.typeless}
				if c.newer != "" {
					want = []bool{true, !c.typeless}
				}
				newest := len(numbers) - 1
				if !slices.Equal(storing, want) || typeless[newest] != c.typeless {
					t.Fatalf("the document whose newest version stores %s holds the versions %v, storing markdown %v and naming no type %v; want %d versions, storing markdown %v, the newest naming no type %t",
						c.stores, numbers, storing, typeless, len(want), want, c.typeless)
				}
				c.number = numbers[newest]
				c.markdown = deref(markdowns[newest])
			}
			cut := databaseCut(t, database)

			refused := func(t *testing.T, what string, answer asOfAnswer) {
				t.Helper()
				requireRefusedAtCut(t, what, answer, variant.status, variant.code)
				if named := answer.header.Get(contracts.DispatchAsOfHeader); named != "" {
					t.Errorf("%s names the cut %s on a refusal", what, named)
				}
			}
			answered := func(t *testing.T, what string, answer asOfAnswer, body any) {
				t.Helper()
				if named := answer.header.Get(contracts.DispatchAsOfHeader); answer.status != http.StatusOK || named != cut.String() {
					t.Fatalf("%s answers %d %s=%q %s, want 200 at the cut %s", what, answer.status, contracts.DispatchAsOfHeader, named, abbreviateAnswer(answer.body), cut)
				}
				if err := json.Unmarshal(answer.body, body); err != nil {
					t.Fatalf("decode %s: %v: %s", what, err, abbreviateAnswer(answer.body))
				}
			}
			for _, c := range cases {
				t.Run(c.stores, func(t *testing.T) {
					numbered := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", c.document.ID, c.number)
					text := "/api/v1/artifacts/" + c.document.ID + "/text"
					blocks := "/api/v1/issues/" + c.issue + "/artifacts/" + c.document.Slug + "/blocks"
					results := "/api/v1/issues/" + c.issue + "/results"
					read := func(target string) (string, asOfAnswer) {
						asOf := withAsOf(t, target, cut)
						return "GET " + asOf, documentRead(t, handler, asOf)
					}
					if c.typeless {
						refused(t, "GET "+numbered+" now", documentRead(t, handler, numbered))
						for _, target := range []string{numbered, text, text + "?blocks=true", blocks, results} {
							what, answer := read(target)
							refused(t, what, answer)
						}
						return
					}

					var version artifactVersionText
					what, answer := read(numbered)
					answered(t, what, answer, &version)
					var plain, withBlocks artifactText
					what, answer = read(text)
					answered(t, what, answer, &plain)
					what, answer = read(text + "?blocks=true")
					answered(t, what, answer, &withBlocks)
					var listed []json.RawMessage
					what, answer = read(blocks)
					answered(t, what, answer, &listed)
					var checked struct {
						Checks []struct {
							BlockID string `json:"block_id"`
						} `json:"checks"`
					}
					what, answer = read(results)
					answered(t, what, answer, &checked)

					if version.Markdown != c.markdown || plain.Markdown != c.markdown || withBlocks.Markdown != c.markdown {
						t.Errorf("at the cut the version route reads %q, the text route %q and %q with its blocks; want the stored %q",
							version.Markdown, plain.Markdown, withBlocks.Markdown, c.markdown)
					}
					switch {
					case withBlocks.Blocks == nil:
						t.Errorf("the text route with ?blocks=true at the cut lists no blocks member")
					case c.markdown == "" && (len(*withBlocks.Blocks) != 0 || len(listed) != 0):
						t.Errorf("at the cut the empty document lists %d blocks on the text route and %d on the block route, want none",
							len(*withBlocks.Blocks), len(listed))
					case c.markdown != "" && (len(*withBlocks.Blocks) == 0 || len(listed) == 0):
						t.Errorf("at the cut the document lists %d blocks on the text route and %d on the block route, want the blocks of %q",
							len(*withBlocks.Blocks), len(listed), c.markdown)
					}
					checks := []string{}
					for _, check := range checked.Checks {
						checks = append(checks, check.BlockID)
					}
					want := []string{}
					if c.markdown != "" {
						want = []string{"k1", "k2"}
					}
					if !slices.Equal(checks, want) {
						t.Errorf("at the cut the results route reads the checks %v, want %v", checks, want)
					}

					var now artifactVersionText
					if answer := documentRead(t, handler, numbered); answer.status != http.StatusOK || json.Unmarshal(answer.body, &now) != nil || now.Markdown != c.markdown {
						t.Errorf("GET %s now answers %d %s, want 200 with the stored %q", numbered, answer.status, abbreviateAnswer(answer.body), c.markdown)
					}
					if c.write == "" {
						var live artifactText
						if answer := documentRead(t, handler, text); answer.status != http.StatusOK || json.Unmarshal(answer.body, &live) != nil || live.Markdown != c.markdown {
							t.Errorf("GET %s now answers %d %s, want 200 with the stored %q", text, answer.status, abbreviateAnswer(answer.body), c.markdown)
						}
					}
				})
			}
		})
	}
}

// TestACopiedAskAtACutNamesItsSource: the text at a cut of a document that copies an ask block from
// another document of its issue, or of its project where neither is on an issue, names the ask it
// copies, open as it was then, though the ask was answered since.
func TestACopiedAskAtACutNamesItsSource(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{clock: clock.Real(), settle: 20 * time.Millisecond})
	issue := createInteractionIssue(t, handler, "COPY", "The documents of an issue", "").Key
	for _, owner := range []string{"/api/v1/issues/" + issue, "/api/v1/projects/COPY"} {
		source := uploadDocument(t, handler, owner, "source.md", "Context\n\n"+waveAsk).Artifact.ID
		awaitIndexedAskBlock(t, handler, source, "wave", "How many regions take the first wave?")
		var wave string
		if err := database.Pool.QueryRow(t.Context(), `select id::text from asks where block_artifact_id = $1`, source).Scan(&wave); err != nil {
			t.Fatalf("read the ask of the source on %s: %v", owner, err)
		}
		copied := uploadDocument(t, handler, owner, "copy.md", documentMarkdown(t, handler, source)).Artifact.ID
		awaitTextShows(t, handler, copied, "its open source", contains(`state="open" copied_from="`+wave+`"`), nil)
		settleServed(t, served)
		cut := databaseCut(t, database)
		awaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
		answerDecisionBlock(t, handler, wave, "alice", []string{"Two"}, "", nil)
		awaitTextShows(t, handler, copied, "its answered source", contains(`state="answered"`, `copied_from="`+wave+`"`), nil)
		then := textRead(t, handler, withAsOf(t, "/api/v1/artifacts/"+copied+"/text", cut), true)
		asks := askLines(decodeBody[struct {
			Asks []model.TextAsk `json:"asks"`
		}](t, then).Asks)
		if then.Code != http.StatusOK || !strings.Contains(asks, `#wave state="open" copied_from="`+wave+`"`) {
			t.Errorf("the text of a copy on %s as of the cut: status=%d with these asks, want its block open and copied from %s:\n%s", owner, then.Code, wave, asks)
		}
	}
}

// TestAMovedAskBlockStandsAtACutWhereItStoodThen: the decisions step moves an ask's block to another
// document of its issue and leaves no event. The text at a cut before the move shows the ask in the
// document that its newest event names, and in a copy of that document. An event that names no
// document says where the block stood only while the ask's row holds the same block: once the move
// gave it a new id, the document it stands in now does not show it in place of its own ask, whichever
// of the two rows was written last.
func TestAMovedAskBlockStandsAtACutWhereItStoodThen(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, clock: clock.Real(), settle: 20 * time.Millisecond})
	issue := createInteractionIssue(t, handler, "MOVE", "A block that moves", "Context\n\n"+regionAsk)
	owner := "/api/v1/issues/" + issue.Key
	region := indexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"region": "Which region goes first?"})["region"]
	source := uploadDocument(t, handler, owner, "source.md", "Context\n\n"+waveAsk).Artifact.ID
	wave := indexedDecisionBlocks(t, handler, issue.Key, source, map[string]string{"wave": "How many regions take the first wave?"})["wave"]
	copied := uploadDocument(t, handler, owner, "copy.md", documentMarkdown(t, handler, source)).Artifact.ID
	awaitTextShows(t, handler, copied, "its open source", contains(`state="open" copied_from="`+wave+`"`), nil)
	answerDecisionBlock(t, handler, wave, "alice", []string{"Two"}, "", nil)
	awaitTextShows(t, handler, copied, "its answered source", contains(`state="answered"`, `copied_from="`+wave+`"`), nil)
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
	settleServed(t, served)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
	write := func(statement string, args ...any) {
		t.Helper()
		if tag, err := database.Pool.Exec(t.Context(), statement, args...); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s: %v, %v", statement, tag, err)
		}
	}
	shows := func(when, document, want string) {
		t.Helper()
		then := textRead(t, handler, withAsOf(t, "/api/v1/artifacts/"+document+"/text", cut), true)
		asks := askLines(decodeBody[struct {
			Asks []model.TextAsk `json:"asks"`
		}](t, then).Asks)
		if then.Code != http.StatusOK || !strings.Contains(asks, want) {
			t.Errorf("%s, the text at the cut: status=%d with these asks, want %s:\n%s", when, then.Code, want, asks)
		}
	}
	write(`update asks set block_artifact_id = $2, block_id = 'moved' where id = $1`, wave, issue.PrimaryArtifactID)
	shows("moved, the document it stood in", source, `#wave state="answered"`)
	shows("moved, the copy", copied, `#wave state="answered"`)
	shows("moved, the copy", copied, `copied_from="`+wave+`"`)

	write(`update events set payload = (payload - 'block_artifact') || '{"block_id": "region"}' where payload->>'id' = $1 and type like 'ask.%'`, wave)
	shows("its events name no document, the document it moved to", issue.PrimaryArtifactID, `#region state="open"`)
	write(`update asks set question = question where id = $1`, region)
	shows("the document's own ask written last", issue.PrimaryArtifactID, `#region state="open"`)
	write(`update asks set question = question where id = $1`, wave)
	shows("the moved ask written last", issue.PrimaryArtifactID, `#region state="open"`)
}

// TestADocumentsTextAtACutBuildsNoAskOfAnotherIssue: the text of a document that holds an ask block,
// and the text of a copy of that document on the same issue, read at a cut no more rows of any table
// once another project has more asks, issues and documents, some of each before the cut and some
// after it, and write no temporary file. The issue has 300 asks of its own that no document holds.
// The first count is of a database that already holds as many of each as are added.
func TestADocumentsTextAtACutBuildsNoAskOfAnotherIssue(t *testing.T) {
	t.Parallel()
	recorder := &eventReads{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: recorder, clock: clock.Real(), settle: 20 * time.Millisecond})
	issue := createInteractionIssue(t, handler, "TEXT", "A text with an ask", "Context\n\n"+waveAsk)
	wave := indexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"wave": "How many regions take the first wave?"})["wave"]
	copied := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "copy.md", documentMarkdown(t, handler, issue.PrimaryArtifactID)).Artifact.ID
	awaitTextShows(t, handler, copied, "its open source", contains(`copied_from="`+wave+`"`), nil)
	createInteractionIssue(t, handler, "OTHER", "Another project's first issue", "")
	settleServed(t, served)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(askedQuestions, issue.Key, 300, databaseClock(t, database).Add(-time.Hour), "asks-here", false)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
	want := map[string]string{
		"/api/v1/artifacts/" + issue.PrimaryArtifactID + "/text?blocks=true": `"asks":[{"block_id":"wave","state":"open"}]`,
		"/api/v1/artifacts/" + copied + "/text?blocks=true":                  `"asks":[{"block_id":"wave","state":"open","copied_from":"` + wave + `"`,
	}
	read := func(target string) rowsRead {
		t.Helper()
		took := recorder.readAtTheCut(t, handler, database, target, cut)
		if !strings.Contains(took.answer, want[target]) {
			t.Fatalf("GET %s as of the cut answers other asks than %s: %s", target, want[target], took.answer)
		}
		if took.temporary > 0 {
			t.Errorf("GET %s as of the cut wrote %.0f blocks to temporary files, want none", target, took.temporary)
		}
		return took
	}
	const added = 1000
	requireNoMoreWork(t, slices.Sorted(maps.Keys(want)), 0, read, func() {
		t.Helper()
		for _, from := range []time.Time{cut.Time().Add(-10 * time.Minute), cut.Time().Add(time.Millisecond)} {
			exec(unaskedOwners, "OTHER", added, from)
			exec(askedOnEachIssue, "OTHER", from)
		}
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum (analyze)`); err != nil {
			t.Fatal(err)
		}
	})
}

func TestARemovedDocumentIsAbsentAtACutBeforeItsRemoval(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "ASDR", "A document removed after the cut", "The spec.\n")
	scratch := emptyDocument(t, handler, issue.Key, "Scratch")
	lists := []struct{ route, target string }{
		{"GET /api/v1/issues/{key}/artifacts", "/api/v1/issues/" + issue.Key + "/artifacts"},
		{"GET /api/v1/issues/{key}", "/api/v1/issues/" + issue.Key},
	}
	reads := []string{
		"/api/v1/artifacts/" + scratch.ID,
		"/api/v1/artifacts/" + scratch.ID + "/text",
		"/api/v1/artifacts/" + scratch.ID + "/versions/1",
		"/api/v1/issues/" + issue.Key + "/artifacts/" + scratch.Slug,
		"/api/v1/issues/" + issue.Key + "/artifacts/" + scratch.Slug + "/blocks",
	}
	settleServed(t, served)
	then := make([]asOfAnswer, len(lists))
	for index, list := range lists {
		then[index] = documentRead(t, handler, list.target)
		doc, err := decodeAsOfBody(then[index].body)
		if err != nil || then[index].status != http.StatusOK {
			t.Fatalf("GET %s at the cut: status=%d body=%s", list.target, then[index].status, then[index].body)
		}
		if _, held := withoutElement(doc, scratch.ID); held != 1 {
			t.Fatalf("GET %s at the cut lists the document %d times, want once: %s", list.target, held, abbreviateAnswer(then[index].body))
		}
	}
	for _, target := range reads {
		if answer := documentRead(t, handler, target); answer.status != http.StatusOK {
			t.Fatalf("GET %s at the cut: status=%d body=%s", target, answer.status, answer.body)
		}
	}
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	removedDocument(t, handler, scratch.ID)
	settleServed(t, served)

	for _, target := range reads {
		code := "ARTIFACT_NOT_FOUND"
		if target == "/api/v1/artifacts/"+scratch.ID+"/text" {
			code = "ARTIFACT_TEXT_NOT_FOUND"
		}
		requireRefusedAtCut(t, "GET "+target+" now", documentRead(t, handler, target), http.StatusNotFound, code)
		requireRefusedAtCut(t, "GET "+target+" as of the cut", documentRead(t, handler, withAsOf(t, target, cut)), http.StatusNotFound, code)
	}
	for index, list := range lists {
		asOf := documentRead(t, handler, withAsOf(t, list.target, cut))
		comparison := asOfComparison{route: list.route, cut: cut, world: &asOfWorld{removed: scratch.ID}}
		for _, problem := range comparison.problems(then[index], asOf) {
			t.Errorf("GET %s as of the cut: %s", list.target, problem)
		}
	}
}

func TestAVersionMadeAfterTheCutIsNotFound(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "ASDN", "Versions read at a cut", "The spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "notes.md", "# Notes\n\nThe first version.\n")
	notes := uploadDocument(t, handler, owner, "notes.md", "# Notes\n\nThe second version.\n").Artifact
	uploadFile := func(content string) model.Artifact {
		t.Helper()
		response := multipartRequest(t, handler, owner+"/artifacts", map[string]string{"name": "data.txt"}, "data.txt", "text/plain", []byte(content), "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload data.txt: status=%d body=%s", response.Code, response.Body.String())
		}
		return decodeBody[uploadedArtifact](t, response).Artifact
	}
	data := uploadFile("The data as first sent.")
	route := "GET /api/v1/artifacts/{id}/versions/{number}"
	versions, files := "/api/v1/artifacts/"+notes.ID+"/versions/", "/api/v1/artifacts/"+data.ID+"/versions/"
	reads := []struct {
		name    string
		target  string
		missing bool
	}{
		{name: "the document's newest version", target: versions + "2"},
		{name: "the document's newest version downloaded", target: versions + "2?download=true"},
		{name: "the file's version", target: files + "1"},
		{name: "a document version made after the cut", target: versions + "3", missing: true},
		{name: "a document version made after the cut, downloaded", target: versions + "3?download=true", missing: true},
		{name: "a file version made after the cut", target: files + "2", missing: true},
	}
	settleServed(t, served)
	then := make([]asOfAnswer, len(reads))
	for index, read := range reads {
		want := http.StatusOK
		if read.missing {
			want = http.StatusNotFound
		}
		if then[index] = documentRead(t, handler, read.target); then[index].status != want {
			t.Fatalf("GET %s at the cut: status=%d body=%s, want %d", read.target, then[index].status, then[index].body, want)
		}
	}
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	uploadDocument(t, handler, owner, "notes.md", "# Notes\n\nThe third version, made after the cut.\n")
	uploadFile("The data as sent again after the cut.")
	settleServed(t, served)

	for index, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			now := documentRead(t, handler, read.target)
			if now.status != http.StatusOK {
				t.Fatalf("GET %s now: status=%d body=%s", read.target, now.status, now.body)
			}
			asOf := documentRead(t, handler, withAsOf(t, read.target, cut))
			comparison := asOfComparison{route: route, cut: cut, world: &asOfWorld{}}
			for _, problem := range comparison.problems(then[index], asOf) {
				t.Errorf("%s: %s", read.target, problem)
			}
			if named := then[index].header.Get("Content-Disposition"); named != "" {
				if disposition := asOf.header.Get("Content-Disposition"); disposition != named || disposition == now.header.Get("Content-Disposition") {
					t.Errorf("the download as of the cut is named %q; at the cut it was named %q and now %q", disposition, named, now.header.Get("Content-Disposition"))
				}
			}
		})
	}
}

func TestADocumentAtACutAwaitsAnApprovalRequestWrittenBeforeItsDocuments(t *testing.T) {
	t.Parallel()
	world, takeCut := newAsOfThreadWorld(t, "ASDA")
	issue := asOfIssue(t, world.handler, map[string]any{
		"project": "ASDA", "title": "An approval from before its documents", "spec": "# Spec\n\nApprove this.\n",
	})
	requested := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, asOfSessionWrite(t, world.handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"summary": "Approve the spec."})).Ask.ID
	world.settle(t)
	if _, err := world.served.deps.Store.Pool.Exec(context.Background(), `
		update events set payload = payload #- '{approval,documents}'
		where payload->>'id' = $1 and type like 'ask.%'`, requested); err != nil {
		t.Fatalf("write the request's events as an older build wrote them: %v", err)
	}
	cut := takeCut()
	for _, read := range []struct{ name, target, list, absent string }{
		{name: "the document's own read", target: "/api/v1/artifacts/" + issue.PrimaryArtifactID, absent: "/approval/documents"},
		{name: "the issue's documents", target: "/api/v1/issues/" + issue.Key + "/artifacts", absent: "/*/approval/documents"},
		{name: "the issue with its documents", target: "/api/v1/issues/" + issue.Key, list: "artifacts", absent: "/artifacts/*/approval/documents"},
		{name: "the issue's approval gate", target: "/api/v1/issues/" + issue.Key, list: "approval_gate", absent: "/approval_gate/*/approval/documents"},
		{name: "the Inbox's approval gate", target: "/api/v1/inbox?project=ASDA", list: "approval_gate", absent: "/*/approval_gate/*/approval/documents"},
	} {
		t.Run(read.name, func(t *testing.T) {
			approval := func(doc any) map[string]any {
				t.Helper()
				for _, candidate := range approvalDocumentsInAnswer(t, doc, read.list) {
					if document, _ := candidate.(map[string]any); approvalDocumentID(document, read.list) == issue.PrimaryArtifactID {
						found, _ := document["approval"].(map[string]any)
						return found
					}
				}
				t.Fatalf("the answer holds no approval of the spec %s: %s", issue.PrimaryArtifactID, abbreviateValue(doc))
				return nil
			}
			if now := approval(world.readNow(t, read.target)); now["state"] != "awaiting" {
				t.Fatalf("the spec's approval now is %s, want awaiting the request", abbreviateValue(now))
			}
			doc, absent := world.readAt(t, read.target, cut)
			atCut := approval(doc)
			if atCut["state"] != "awaiting" || atCut["ask_id"] != requested {
				t.Errorf("the spec's approval at the cut is %s, want awaiting the request %s", abbreviateValue(atCut), requested)
			}
			if value, given := atCut["documents"]; given {
				t.Errorf("approval/documents at the cut is %s, which no event at the cut gives: the answer leaves it out", abbreviateValue(value))
			}
			if !slices.Contains(absent, read.absent) {
				t.Errorf("the answer at the cut names %v absent, want %s", absent, read.absent)
			}
		})
	}
}

func approvalDocumentsInAnswer(t *testing.T, answer any, list string) []any {
	t.Helper()
	if listed, ok := answer.([]any); ok {
		if list == "" {
			return listed
		}
		if len(listed) != 1 {
			t.Fatalf("Inbox answered %d rows, want one", len(listed))
		}
		answer = listed[0]
	}
	if list == "" {
		return []any{answer}
	}
	documents, _ := answer.(map[string]any)[list].([]any)
	return documents
}

func approvalDocumentID(document map[string]any, list string) any {
	if list == "approval_gate" {
		return document["artifact_id"]
	}
	return document["id"]
}

func TestAReviewHashTheBootFillPinnedIsAbsentAtEveryCut(t *testing.T) {
	t.Parallel()
	world, takeCut := newAsOfThreadWorld(t, "ASDH")
	ctx := context.Background()
	pool := world.served.deps.Store.Pool
	issue := asOfIssue(t, world.handler, map[string]any{
		"project": "ASDH", "title": "A review the boot fill pinned", "spec": "# Spec\n\nApprove this.\n",
	})
	spec, owner := issue.PrimaryArtifactID, "/api/v1/issues/"+issue.Key
	publishGatedSteps(t, world.handler, "ASDH", []string{model.GatedStepCriteria, model.GatedStepSpec})
	createIssueAsk(t, world.handler, issue.Key, "Which version did you review?")
	uploadDocument(t, world.handler, owner, "verification.md", "# Notes\n\nThe notes as approved.\n")
	uploaded := uploadDocument(t, world.handler, owner, "verification.md", "# Notes\n\nThe notes as changed since.\n").Artifact
	notes := uploaded.ID
	reviewDocument(t, world.handler, spec, "alice", "approved", "")
	world.settle(t)

	legacy, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the older build's review: %v", err)
	}
	defer legacy.Rollback(ctx)
	write := func(statement string, args ...any) {
		t.Helper()
		if _, err := legacy.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write the notes' review as an older build wrote it: %s: %v", statement, err)
		}
	}
	write(`alter table artifact_reviews disable trigger artifact_reviews_content_sha256_insert`)
	write(`insert into artifact_reviews (artifact_id, version, state, actor) values ($1, 1, 'approved', '{"kind":"user","id":"alice"}')`, notes)
	write(`set constraints all immediate`)
	write(`alter table artifact_reviews enable trigger artifact_reviews_content_sha256_insert`)
	if err := legacy.Commit(ctx); err != nil {
		t.Fatalf("commit the older build's review: %v", err)
	}

	specHash := contentHash(versionMarkdown(t, world.handler, spec, 1))
	notesHash := contentHash(versionMarkdown(t, world.handler, notes, 1))
	if notesHash == contentHash(versionMarkdown(t, world.handler, notes, 2)) {
		t.Fatal("the two versions of the notes have one hash: the fixture cannot tell which version the fill pinned")
	}
	type pin struct{ hash, source string }
	pins := func(t *testing.T) map[string]pin {
		t.Helper()
		rows, err := pool.Query(ctx, `
			select artifact_id::text, coalesce(content_sha256, ''), coalesce(content_sha256_source, '')
			from artifact_reviews where artifact_id::text = any($1)`, []string{spec, notes})
		if err != nil {
			t.Fatalf("read the reviews' pins: %v", err)
		}
		defer rows.Close()
		held := map[string]pin{}
		for rows.Next() {
			var id string
			var row pin
			if err := rows.Scan(&id, &row.hash, &row.source); err != nil {
				t.Fatalf("read the reviews' pins: %v", err)
			}
			if _, twice := held[id]; twice {
				t.Fatalf("document %s holds two reviews, want one", id)
			}
			held[id] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the reviews' pins: %v", err)
		}
		return held
	}
	inserted := pin{hash: specHash, source: "insert"}
	if held := pins(t); !maps.Equal(held, map[string]pin{spec: inserted, notes: {}}) {
		t.Fatalf("the reviews hold the pins %+v, want the spec's pinned by its insert and the notes' with none", held)
	}

	named := map[string]string{spec: "the spec", notes: "verification.md"}
	states := map[string]string{spec: "approved", notes: "stale"}
	latest := map[string]json.Number{spec: "1", notes: "2"}
	reads := []struct {
		name, target, list, prefix string
		holds                      []string
	}{
		{name: "the spec's own read", target: "/api/v1/artifacts/" + spec, holds: []string{spec}},
		{name: "the notes' own read", target: "/api/v1/artifacts/" + notes, holds: []string{notes}},
		{name: "the notes by their slug", target: owner + "/artifacts/" + uploaded.Slug, holds: []string{notes}},
		{name: "the issue's documents", target: owner + "/artifacts", prefix: "/*", holds: []string{spec, notes}},
		{name: "the issue with its documents", target: owner, list: "artifacts", prefix: "/artifacts/*", holds: []string{spec, notes}},
		{name: "the issue's approval gate", target: owner, list: "approval_gate", prefix: "/approval_gate/*", holds: []string{spec, notes}},
		{name: "the Inbox's approval gate", target: "/api/v1/inbox?project=ASDH", list: "approval_gate", prefix: "/*/approval_gate/*", holds: []string{spec, notes}},
	}
	approvalsIn := func(t *testing.T, doc any, list string) map[string]map[string]any {
		t.Helper()
		documents := approvalDocumentsInAnswer(t, doc, list)
		approvals := map[string]map[string]any{}
		for _, candidate := range documents {
			document, _ := candidate.(map[string]any)
			if id, _ := approvalDocumentID(document, list).(string); id == spec || id == notes {
				approval, ok := document["approval"].(map[string]any)
				if !ok {
					t.Fatalf("%s in the answer holds no approval: %s", named[id], abbreviateValue(document))
				}
				approvals[id] = approval
			}
		}
		return approvals
	}
	readAll := func(t *testing.T, cut asof.Cut, notesPin pin) {
		t.Helper()
		filled := notesPin.source == "backfill"
		want := map[string]pin{spec: inserted, notes: notesPin}
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				now := approvalsIn(t, world.readNow(t, read.target), read.list)
				doc, absent := world.readAt(t, read.target, cut)
				atCut := approvalsIn(t, doc, read.list)
				if len(now) != len(read.holds) || len(atCut) != len(read.holds) {
					t.Fatalf("the answer holds the approvals of %d documents now and %d at the cut, want %d", len(now), len(atCut), len(read.holds))
				}
				for _, id := range read.holds {
					present, then := now[id], atCut[id]
					hash, _ := present["content_sha256"].(string)
					source, _ := present["content_sha256_source"].(string)
					if got := (pin{hash: hash, source: source}); got != want[id] {
						t.Errorf("the approval of %s now gives the pin %+v, want %+v", named[id], got, want[id])
					}
					if present["state"] != states[id] || present["version"] != json.Number("1") || present["latest_version"] != latest[id] {
						t.Errorf("the approval of %s now is %s, want %s at version 1 of %s", named[id], abbreviateValue(present), states[id], latest[id])
					}
					expected := maps.Clone(present)
					if id == notes && filled {
						for _, member := range []string{"content_sha256", "content_sha256_source"} {
							if value, given := then[member]; given {
								t.Errorf("approval/%s of %s at the cut is %s, which no record at the cut gives: the answer leaves it out", member, named[id], abbreviateValue(value))
							}
							delete(expected, member)
						}
					}
					if !reflect.DeepEqual(then, expected) {
						t.Errorf("the approval of %s at the cut is %s, want %s", named[id], abbreviateValue(then), abbreviateValue(expected))
					}
				}
				leftOut := filled && slices.Contains(read.holds, notes)
				for _, member := range []string{"/approval/content_sha256", "/approval/content_sha256_source"} {
					if pointer := read.prefix + member; slices.Contains(absent, pointer) != leftOut {
						t.Errorf("the answer at the cut names %v absent; naming %s is %t, want %t", absent, pointer, !leftOut, leftOut)
					}
				}
			})
		}
	}

	beforeFill := takeCut()
	t.Run("before the fill", func(t *testing.T) { readAll(t, beforeFill, pin{}) })

	world.settle(t)
	newest := lastEventID(t, world.served.deps.Store)
	if filled, err := docs.FillReviewContentHashes(ctx, pool); err != nil || filled != (docs.ReviewHashFill{Filled: 1, Unhashable: 0}) {
		t.Fatalf("the fill = %+v, %v; want the notes' review alone filled and none left unhashable", filled, err)
	}
	if after := lastEventID(t, world.served.deps.Store); after != newest {
		t.Fatalf("the newest event was %d before the fill and is %d after it, want the fill to append none", newest, after)
	}
	backfilled := pin{hash: notesHash, source: "backfill"}
	if held := pins(t); !maps.Equal(held, map[string]pin{spec: inserted, notes: backfilled}) {
		t.Fatalf("after the fill the reviews hold the pins %+v, want the spec's as its insert pinned it and the notes' version 1 filled as backfill", held)
	}

	t.Run("after the fill, at the cut before it", func(t *testing.T) { readAll(t, beforeFill, backfilled) })
	afterFill := takeCut()
	t.Run("at a cut after the fill", func(t *testing.T) { readAll(t, afterFill, backfilled) })
}
