//go:build twobuild

// The typed-opening half of the two-build suite: a typed block's opening line that spaces or a tab
// end, which both builds read as no opening, in the comments and messages each build cuts into
// blocks and in the documents each takes (twobuild_harness_test.go holds the harness both builds
// start with).

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// openerParagraph is one paragraph of the body past a block's bound: three of them are each under
// contracts.DispatchBlockUnits, and together over it.
var openerParagraph = strings.Repeat("The roll keeps one opener rule. ", 375)

// openerBodies are the bodies the row writes as a comment and as a message through each build,
// with the type of each block both builds cut it into. A typed block's opening line that spaces or
// a tab end is no opening (pmdoc.ParseTypedDirectiveOpen): where a block can open there, the parse
// refuses the body as a malformed directive and the body is cut at its blank lines into text
// blocks (itemblocks.Split); four columns into a quote, it continues the quote's paragraph. The
// last body writes the same opening with nothing after it, which opens a callout.
var openerBodies = []struct {
	name  string
	body  string
	types []string
}{
	{
		name:  "a callout opening then a space, between two paragraphs",
		body:  "Before.\n\n:::callout{kind=\"note\"} \nInside.\n\nMore inside.\n:::\n\nAfter.",
		types: []string{"text", "text", "text", "text"},
	},
	{
		name:  "a callout opening then a tab, between two paragraphs",
		body:  "Before.\n\n:::callout{kind=\"note\"}\t\nInside.\n\nMore inside.\n:::\n\nAfter.",
		types: []string{"text", "text", "text", "text"},
	},
	{
		name:  "a callout opening then a space, inside a quote",
		body:  "> :::callout{} \n> Inside.\n> :::",
		types: []string{"text"},
	},
	{
		name:  "a quoted line four columns in that reads a callout opening then two spaces",
		body:  "> Some text\n>     :::callout{}  \n> more text",
		types: []string{"blockquote"},
	},
	{
		// Cut at its blank lines, each block is under the bound; read as one callout, the body
		// would be refused past it (itemblocks.CapExceeded).
		name:  "a callout opening then a space, around three paragraphs past a block's bound together",
		body:  ":::callout{} \n" + openerParagraph + "\n\n" + openerParagraph + "\n\n" + openerParagraph + "\n:::",
		types: []string{"text", "text", "text"},
	},
	{
		name:  "a callout opening with nothing after it, between two paragraphs",
		body:  "Before.\n\n:::callout{kind=\"note\"}\nInside.\n\nMore inside.\n:::\n\nAfter.",
		types: []string{"paragraph", "callout", "paragraph"},
	},
}

// openerItem is one item the row wrote: its kind, the index in openerBodies of the body it holds,
// the process of the build that wrote it, and its id.
type openerItem struct {
	kind   blockItemKind
	body   int
	writer *dispatchProcess
	id     string
}

func (item openerItem) label(builds *twoBuilds) string {
	return fmt.Sprintf("the %s %s holding %s, written through the %s",
		item.kind.name, item.id, openerBodies[item.body].name, builds.buildName(item.writer))
}

// writeOpenerItem posts openerBodies[body] as an item of kind on issue through p and answers the
// item it wrote, or false where p refused it.
func writeOpenerItem(t *testing.T, builds *twoBuilds, p *dispatchProcess, kind blockItemKind, issue string, body int) (openerItem, bool) {
	t.Helper()
	path := "/api/v1/issues/" + issue + "/" + kind.route
	answer := p.send(t, http.MethodPost, path, jsonBody(t, map[string]string{"body": openerBodies[body].body}), asUser(dispatchTestLogin))
	var written struct {
		ID string `json:"id"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &written) != nil || written.ID == "" {
		t.Errorf("the %s answers POST %s of %s with %.300s, want 201: the previous build takes it",
			builds.buildName(p), path, openerBodies[body].name, answer)
		return openerItem{}, false
	}
	return openerItem{kind: kind, body: body, writer: p, id: written.ID}, true
}

// requireOpenerItemReadAlike reads item's blocks through each of readers, the last of them this
// tree, and requires each to answer them indexed and alike, each block with the type openerBodies
// gives and with its stored row's id.
func requireOpenerItemReadAlike(t *testing.T, builds *twoBuilds, readers []*dispatchProcess, item openerItem, rows []storedBlockRow) {
	t.Helper()
	label := item.label(builds)
	path := "/api/v1/" + item.kind.route + "/" + item.id + "/blocks"
	answers := make([]model.ItemBlocks, len(readers))
	for index, reader := range readers {
		getJSON(t, reader, path, &answers[index])
		if !answers[index].Indexed {
			t.Errorf("%s: the %s answers GET %s with indexed false, want true: a build reads an item as indexed only where its own split of the stored body holds the item's block rows by position and text hash",
				label, builds.buildName(reader), path)
			return
		}
	}
	current := servedBlocks(answers[len(answers)-1])
	for index, reader := range readers[:len(readers)-1] {
		if other := servedBlocks(answers[index]); !slices.Equal(other, current) {
			t.Errorf("%s: GET %s answers the blocks\n%+v\nthrough the %s, and\n%+v\nthrough the %s: want the same id, position, type, text, from and to for each block",
				label, path, other, builds.buildName(reader), current, builds.currentName())
			return
		}
	}
	types := make([]string, len(current))
	for index, block := range current {
		types[index] = block.Type
		if index < len(rows) && (rows[index].BlockID != block.ID || rows[index].Type != block.Type) {
			t.Errorf("%s: GET %s answers the block %+v where its block index holds the row %+v: want the row's id and type", label, path, block, rows[index])
		}
	}
	if want := openerBodies[item.body].types; !slices.Equal(types, want) || len(rows) != len(want) {
		t.Errorf("%s: the builds that read it cut it into the blocks %v, and its block index holds %d rows: want the blocks %v", label, types, len(rows), want)
	}
}

// commentBodyRead is GET /api/v2/comments/{id}/body through p: the ETag the dashboard's editor
// holds its save to, and the body.
func commentBodyRead(t *testing.T, builds *twoBuilds, p *dispatchProcess, id string) (string, string) {
	t.Helper()
	path := "/api/v2/comments/" + id + "/body"
	answer := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
	var read struct {
		Body string `json:"body"`
	}
	if answer.status != http.StatusOK || answer.header.Get("ETag") == "" || json.Unmarshal(answer.body, &read) != nil {
		t.Fatalf("the %s answers GET %s with %.300s and the ETag %q, want 200 under an ETag", builds.buildName(p), path, answer, answer.header.Get("ETag"))
	}
	return answer.header.Get("ETag"), read.Body
}

// commentBodySave is PUT /api/v2/comments/{id}/body of body through p, held to etag, as the
// dashboard's editor saves a comment.
func commentBodySave(t *testing.T, p *dispatchProcess, id, etag, body string) httpAnswer {
	t.Helper()
	header := asUser(dispatchTestLogin)
	header.Set("If-Match", etag)
	return p.send(t, http.MethodPut, "/api/v2/comments/"+id+"/body", jsonBody(t, map[string]string{"body": body}), header)
}

// openerUpload is POST /api/v1/issues/{key}/artifacts of markdown as the document name through p,
// as `dispatch artifact --content-file` uploads it, and the id of the document it wrote, if any.
func openerUpload(t *testing.T, p *dispatchProcess, issue, name, markdown string) (httpAnswer, string) {
	t.Helper()
	answer := p.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", jsonBody(t, map[string]string{"name": name, "content": markdown}), asUser(dispatchTestLogin))
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	_ = json.Unmarshal(answer.body, &uploaded)
	return answer, uploaded.Artifact.ID
}

// openerAsk is an ask block with the id id whose opening line after ends.
func openerAsk(id, after string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}" + after + "\nWhich one?\n\n- A: first\n- B: second\n:::\n"
}

// openerBuild is the word a document's name and an ask's id carry for the build of writer:
// "current" for this tree's process, "previous" for the other.
func openerBuild(writer, current *dispatchProcess) string {
	if writer == current {
		return "current"
	}
	return "previous"
}

// TestTwoBuildsReadATypedOpeningThatSpacesOrATabEndAsThePreviousBuildDoes proves that the previous
// build and this tree, serving one database, read a typed block's opening line that spaces or a tab
// end alike: as no opening (pmdoc.ParseTypedDirectiveOpen), and a quoted line four columns in that
// reads one as the text of the quote's paragraph (pmdoc's paragraphDirectiveReason). The two builds
// share one block index while a release rolls and again after a rollback, and a page or a plugin of
// either build writes through whichever build serves it.
//
// Comments and messages: through each build's process the row writes each body of openerBodies as
// a comment and as an issue message, every write answered 201, and waits until the block index of
// each item has settled at its body (waitForItemIndexed). Then the rows the two builds wrote for
// one body are equal, and each build answers GET /api/v1/{comments,messages}/{id}/blocks of every
// item, whichever build wrote it, with indexed true and the same blocks, each with the type
// openerBodies gives and its stored row's id.
//
// A comment's body saved through the other build: the dashboard's editor reads a comment through
// GET /api/v2/comments/{id}/body and saves it through PUT /api/v2/comments/{id}/body held to that
// read's ETag, which covers the comment's block ids; a read and a save of one comment can reach
// two builds. A comment written through one build, read through it and saved through the other is
// saved (200). Saved again under the same ETag, which the first save moved, it is refused 409
// PRECONDITION_FAILED: the control that shows the save is held to the ETag.
//
// Documents: an upload (POST /api/v1/issues/{key}/artifacts) of an ask block whose opening line two
// spaces end, and an edit (POST /api/v1/artifacts/{id}/edits) that inserts one, are refused by both
// builds alike (400), so no ask opens that an agent's ask gate, which reads no such opening, did not
// check; an upload of a quoted line four columns in that reads a callout opening then two spaces is
// stored by both, and both read the document each stored alike. Controls: the same ask block whose
// opening line nothing ends is stored and inserted by both, and the same quoted line with nothing
// after the opening is refused by both.
//
// Negative control: were this tree's ParseTypedDirectiveOpen to read the opening without the spaces
// and tabs that end it, this tree would cut the first body into a paragraph, a callout and a
// paragraph where the previous build cuts four text blocks, refuse the fifth body past a block's
// bound, answer every item the other build wrote indexed false, refuse each comment save made over
// the other build's read 409 PRECONDITION_FAILED, store the ask block the previous build refuses,
// and, judging a continuing line without the blanks that end it (paragraphDirectiveReason), refuse
// the quoted line the previous build stores.
//
// This tree's side runs beside every previous build: what it writes, cuts, serves and saves of the
// bodies and documents above, read and saved through this tree. The previous build writes, reads
// and saves only where it reads such an opening as no opening, which its own files say: its CLI's
// ask gate copies its server's rule for a typed opening line (typedOpenerAt in
// packages/envoy-client/src/typed-block-opener.ts), and in a release with that rule the line must
// end at the `}`. A release that takes spaces and tabs after the `}` reads that line otherwise, and
// beside it the comment saves are a save through this tree of this tree's read.
func TestTwoBuildsReadATypedOpeningThatSpacesOrATabEndAsThePreviousBuildDoes(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, referenceEnv())
	current := builds.startCurrent(t, referenceEnv())
	project := uniqueProjectKey(t, "OPEN")
	current.createProject(t, project, "Typed openings")
	issue, _ := current.createIssueIn(t, project, "Typed openings that spaces or a tab end", "A spec.")
	writers := []*dispatchProcess{current}
	saves := [][2]*dispatchProcess{{current, current}}
	if builds.judgesPrevious(t, builds.build.holds(t, "dispatch.js", `if (brace === -1 || !text.endsWith("}"))`),
		"the rule that a typed opening line ends at its `}`: the ask gate of its dispatch.js, which copies its server's rule, holds no opener that must end there") {
		writers = []*dispatchProcess{previous, current}
		saves = [][2]*dispatchProcess{{previous, current}, {current, previous}}
	}

	t.Run("comments and messages", func(t *testing.T) {
		written := map[*dispatchProcess][]openerItem{}
		for _, writer := range writers {
			for _, kind := range blockItemKinds {
				for body := range openerBodies {
					if item, ok := writeOpenerItem(t, builds, writer, kind, issue, body); ok {
						written[writer] = append(written[writer], item)
					}
				}
			}
		}
		for _, items := range written {
			for _, item := range items {
				waitForItemIndexed(t, builds, item.kind, item.id, item.label(builds))
			}
		}
		for _, ofCurrent := range written[current] {
			currentRows := readStoredBlockRows(t, builds.database, ofCurrent.kind, ofCurrent.id)
			requireOpenerItemReadAlike(t, builds, writers, ofCurrent, currentRows)
			index := slices.IndexFunc(written[previous], func(item openerItem) bool {
				return item.kind == ofCurrent.kind && item.body == ofCurrent.body
			})
			if index < 0 {
				continue
			}
			ofPrevious := written[previous][index]
			previousRows := readStoredBlockRows(t, builds.database, ofPrevious.kind, ofPrevious.id)
			if !slices.Equal(previousRows, currentRows) {
				t.Errorf("the %s holding %s: the %s wrote the block rows\n%+v\nand the %s wrote\n%+v\nwant the same rows for one body, each with its position, block id, type, text hash and excerpt",
					ofPrevious.kind.name, openerBodies[ofPrevious.body].name, builds.previousName(), previousRows, builds.currentName(), currentRows)
			}
			requireOpenerItemReadAlike(t, builds, writers, ofPrevious, previousRows)
		}
	})

	t.Run("a comment's body saved through the other build", func(t *testing.T) {
		comments := blockItemKinds[0]
		for _, pair := range saves {
			reader, saver := pair[0], pair[1]
			item, ok := writeOpenerItem(t, builds, reader, comments, issue, 0)
			if !ok {
				continue
			}
			label := item.label(builds)
			waitForItemIndexed(t, builds, item.kind, item.id, label)
			etag, body := commentBodyRead(t, builds, reader, item.id)
			if saved := commentBodySave(t, saver, item.id, etag, body+"\n\nEdited."); saved.status != http.StatusOK {
				t.Errorf("%s: read through the %s under %s, the %s answers its save with %.300s, want 200: the save is made over the body the comment holds",
					label, builds.buildName(reader), etag, builds.buildName(saver), saved)
			}
			if again := commentBodySave(t, saver, item.id, etag, body+"\n\nEdited twice."); again.status != http.StatusConflict || again.code() != "PRECONDITION_FAILED" {
				t.Errorf("%s: the %s answers a second save under %s, which the first save moved, with %.300s, want 409 PRECONDITION_FAILED",
					label, builds.buildName(saver), etag, again)
			}
		}
	})

	t.Run("documents", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			slug   string
			status int
			// markdown is the document each build uploads, given the build's name for the id of
			// its own ask block.
			markdown func(build string) string
		}{
			{
				name: "an ask block whose opening line two spaces end", slug: "spaced-ask", status: http.StatusBadRequest,
				markdown: func(build string) string { return "# Notes\n\n" + openerAsk("spaced-"+build, "  ") },
			},
			{
				name: "an ask block whose opening line nothing ends", slug: "bare-ask", status: http.StatusCreated,
				markdown: func(build string) string { return "# Notes\n\n" + openerAsk("bare-"+build, "") },
			},
			{
				name: "a quoted line four columns in that reads a callout opening then two spaces", slug: "spaced-quote", status: http.StatusCreated,
				markdown: func(string) string { return "> Some text\n>     :::callout{}  \n> more text\n" },
			},
			{
				name: "a quoted line four columns in that reads a callout opening with nothing after it", slug: "bare-quote", status: http.StatusBadRequest,
				markdown: func(string) string { return "> Some text\n>     :::callout{}\n> more text\n" },
			},
		} {
			builtBy := map[*dispatchProcess]string{}
			var answers []httpAnswer
			for _, writer := range writers {
				build := openerBuild(writer, current)
				answer, id := openerUpload(t, writer, issue, row.slug+"-"+build+".md", row.markdown(build))
				answers = append(answers, answer)
				if answer.status != row.status {
					t.Errorf("%s: the %s answers its upload with %.300s, want %d", row.name, builds.buildName(writer), answer, row.status)
				}
				if id != "" {
					builtBy[writer] = id
				}
			}
			if len(answers) == 2 && (answers[0].status != answers[1].status || answers[0].code() != answers[1].code()) {
				t.Errorf("%s: the %s answers its upload with %.300s and the %s with %.300s: want one answer from both",
					row.name, builds.previousName(), answers[0], builds.currentName(), answers[1])
			}
			for _, id := range builtBy {
				texts := make([]string, len(writers))
				for index, reader := range writers {
					texts[index] = documentText(t, reader, id)
				}
				if texts[0] != texts[len(texts)-1] {
					t.Errorf("%s: the %s reads the document %s as\n%s\nand the %s as\n%s\nwant one text", row.name, builds.previousName(), id, texts[0], builds.currentName(), texts[len(texts)-1])
				}
			}
			if row.slug != "bare-ask" {
				continue
			}
			// An edit inserting an ask block into the document each build stored: refused where its
			// opening line two spaces end, inserted where nothing ends it.
			for _, writer := range writers {
				build := openerBuild(writer, current)
				id := builtBy[writer]
				if id == "" {
					continue
				}
				for _, insert := range []struct {
					name, markdown string
					status         int
				}{
					{"an ask block whose opening line two spaces end", openerAsk("inserted-spaced-"+build, "  "), http.StatusBadRequest},
					{"an ask block whose opening line nothing ends", openerAsk("inserted-bare-"+build, ""), http.StatusOK},
				} {
					path := "/api/v1/artifacts/" + id + "/edits"
					edit := jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": insert.markdown}}})
					if answer := writer.send(t, http.MethodPost, path, edit, asUser(dispatchTestLogin)); answer.status != insert.status {
						t.Errorf("the %s answers POST %s inserting %s with %.300s, want %d", builds.buildName(writer), path, insert.name, answer, insert.status)
					}
				}
			}
		}
	})
}
