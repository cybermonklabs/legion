//go:build twobuild

// The content element of this release beside an earlier build (DISPATCH_PREVIOUS_BUILD) on one
// database and one NATS: the processes of this build roll back to the earlier build with every
// ordinary document as it was (TestTheReaderProcessesRollBackToMainWithOrdinaryDocumentsUnchanged);
// and the store migration of the four types' content_versions entries and their creation version,
// applied by this build's runner at boot over a database an earlier release migrated, serves the
// capability creatable at this release's version and leaves the earlier build reading the store
// and refusing the shape (TestTheContentVersionsMigrationThroughTheRunnerServesTheCapabilityCreatable).

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rollSession is the session the shared agent bearer writes this file's documents as: decisions
// and readings are an agent's.
const rollSession = "ses_two_builds_content_versions"

func rollActor() map[string]string { return map[string]string{"kind": "session", "id": rollSession} }

// rollShape is the paragraph-only block of a typed block type, which every build creates and edits
// (plain). Each takes the suffix that makes its block ids and words its own in a document, and into
// is the id of the block an insert puts a paragraph inside.
type rollShape struct {
	name  string
	plain func(suffix string) string
	into  func(suffix string) string
	// asked is set on the shape whose block stands in an ask, which Dispatch takes only once a
	// person has answered that ask (INVALID_ASK_BLOCK otherwise), and the ask's row is written by
	// the document's settlement. So a document holds the ask alone (written) until
	// answerAskedReadings answers it and adds its reading. A write of a whole block or a new
	// document makes an ask no person has answered, so those writes leave it out (writerShapes).
	asked bool
}

// written is the Markdown of shape's paragraph-only twin that a write of a whole block carries:
// plain, or for asked shape its ask alone.
func (shape rollShape) written(s string) string {
	if shape.asked {
		return ":::ask{#q" + s + " urgency=\"med\" multiple=\"false\"}\nWhich reading " + s + "?\n:::\n"
	}
	return shape.plain(s)
}

// writerShapes is rollShapes but the asked one: the shapes whose whole block a shapeRollWriter
// writes.
func writerShapes() []rollShape {
	return slices.DeleteFunc(rollShapes(), func(shape rollShape) bool { return shape.asked })
}

// answerAskedReadings has the test's person answer, through p, the ask of each asked shape in the
// document id of issue key, whose block ids take suffix s, once the document's settlement has
// written its row, and the agent then insert that shape's reading into the answered ask.
func answerAskedReadings(t *testing.T, p *dispatchProcess, key, id, s string) {
	t.Helper()
	for _, shape := range rollShapes() {
		if !shape.asked {
			continue
		}
		block := "q" + s
		ask := testwait.Until(t, "the ask of block "+block+" to be indexed", func() (string, bool) {
			var asks []struct {
				ID      string  `json:"id"`
				BlockID *string `json:"block_id"`
			}
			getJSON(t, p, "/api/v1/issues/"+key+"/asks", &asks)
			for _, ask := range asks {
				if ask.BlockID != nil && *ask.BlockID == block {
					return ask.ID, true
				}
			}
			return "", false
		})
		answered := p.send(t, http.MethodPost, "/api/v1/asks/"+ask+"/answer", jsonBody(t, map[string]any{
			"text": "Answered, so the agent can write its reading " + s + ".", "expected_edited_at": nil,
		}), asUser(dispatchTestLogin))
		if answered.status != http.StatusOK {
			t.Fatalf("the person's answer of the ask of block %s: %s", block, answered)
		}
		reading := askedReading(s, "")
		added := p.send(t, http.MethodPost, "/api/v1/artifacts/"+id+"/edits", jsonBody(t, map[string]any{
			"ops": []map[string]any{{"op": "insert", "into": "block:" + block, "markdown": reading}}, "actor": rollActor(),
		}), agentBearer())
		if added.status != http.StatusOK {
			t.Fatalf("the agent's reading in the answered ask of block %s: %s", block, added)
		}
	}
}

// askedReading is the reading answerAskedReadings writes into the answered ask of block q<s>: a
// paragraph of its words and, where extra is not "", the Markdown of the blocks after it.
func askedReading(s, extra string) string {
	if extra != "" {
		extra = "\n" + extra
	}
	return ":::reading{#h" + s + "}\n" + askedReadingWords(s) + "\n" + extra + ":::\n"
}

func askedReadingWords(s string) string { return "Asked reading words " + s + "." }

func rollShapes() []rollShape {
	return []rollShape{
		{name: "a requirement",
			plain: func(s string) string { return ":::requirement{#r" + s + "}\nRequirement words " + s + ".\n:::\n" },
			into:  func(s string) string { return "r" + s }},
		{name: "a check",
			plain: func(s string) string { return ":::check{#c" + s + "}\nCheck words " + s + ".\n:::\n" },
			into:  func(s string) string { return "c" + s }},
		{name: "a plan task",
			plain: func(s string) string { return ":::plan_task{#t" + s + "}\nTask words " + s + ".\n:::\n" },
			into:  func(s string) string { return "t" + s }},
		{name: "a reading under a decision",
			plain: func(s string) string {
				return "::::decision{#d" + s + "}\nDecided " + s + ".\n\n:::reading{#g" + s + "}\nReading words " + s + ".\n:::\n::::\n"
			},
			into: func(s string) string { return "g" + s }},
		{name: "a reading under an ask",
			plain: func(s string) string {
				return "::::ask{#q" + s + " urgency=\"med\" multiple=\"false\"}\nWhich reading " + s + "?\n\n" + askedReading(s, "") + "::::\n"
			},
			into:  func(s string) string { return "h" + s },
			asked: true},
	}
}

// The words of the blocks the edits route's transforms and the suggestion aim at, each ending in
// the document's suffix so a quote of it finds one block.
func moveTargetWords(s string) string  { return "Move target words " + s + "." }
func replacedWords(s string) string    { return "Replaced words " + s + "." }
func suggestedWords(s string) string   { return "Suggested words " + s + "." }
func movedParagraph(s string) string   { return "A paragraph to move " + s + "." }
func readingParagraph(s string) string { return "A paragraph to move into the reading " + s + "." }
func movedItem(s string) string        { return "the item to move " + s }

// rollSeed is the document each build's writes start from: the paragraph-only block of each of
// shapes, as a write of a whole block carries it (written), three paragraph-only requirements the
// anchored insert and move, the replace and the suggestion aim at, a decision holding a list and
// one holding a paragraph for the retype, and a list and two paragraphs at the document's level
// for the moves.
func rollSeed(s string, shapes []rollShape) string {
	var seed strings.Builder
	seed.WriteString("The document opens with prose " + s + ".\n\n")
	for _, shape := range shapes {
		seed.WriteString(shape.written(s) + "\n")
	}
	seed.WriteString(":::requirement{#rm" + s + "}\n" + moveTargetWords(s) + "\n:::\n\n")
	seed.WriteString(":::requirement{#rr" + s + "}\n" + replacedWords(s) + "\n:::\n\n")
	seed.WriteString(":::requirement{#rs" + s + "}\n" + suggestedWords(s) + "\n:::\n\n")
	seed.WriteString(":::decision{#dl" + s + "}\nDecided with a list " + s + ".\n\n- an option of the decision " + s + "\n:::\n\n")
	seed.WriteString(":::decision{#dp" + s + "}\nDecided alone " + s + ".\n:::\n\n")
	seed.WriteString("- " + movedItem(s) + "\n\n" + movedParagraph(s) + "\n\n" + readingParagraph(s) + "\n")
	return seed.String()
}

// ───── the writes of one build ───────────────────────────────────────────────

// shapeRollWriter writes through one process of the roll, p, as the agent's session where the
// route takes a session and as the test's person where it takes a person, and keeps every document
// it made. index tells the writers of one row apart: it makes their block ids' suffix and the Yjs
// clients of their pages.
type shapeRollWriter struct {
	b       *twoBuilds
	p       *dispatchProcess
	index   int
	suffix  string
	project string
	// key and id are the issue the writes start from and its spec, rollSeed's document of shapes:
	// writerShapes, or rollShapes where the spec also holds an answered ask's reading
	// (answeredRollWriters).
	key, id string
	shapes  []rollShape
	// notes is the name of the issue document the import of ordinary made, which the uploads
	// replace.
	notes     string
	documents []string
}

// newShapeRollWriter makes the project and the issue whose spec is rollSeed of shapes through p: the
// import of a document of paragraph-only blocks, which every build takes.
func newShapeRollWriter(t *testing.T, b *twoBuilds, p *dispatchProcess, index int, shapes []rollShape) *shapeRollWriter {
	t.Helper()
	w := &shapeRollWriter{b: b, p: p, index: index, suffix: "-" + strconv.Itoa(index), shapes: shapes, project: uniqueProjectKey(t, "ROLL")}
	p.createProject(t, w.project, "Content shapes "+w.suffix)
	answer, key, id := w.createIssue(t, rollSeed(w.suffix, shapes))
	if answer.status != http.StatusCreated {
		t.Fatalf("the %s refused the import of a document of paragraph-only blocks: %s", b.buildName(p), answer)
	}
	w.key, w.id = key, id
	return w
}

// createIssue creates an issue of w's project whose spec is spec, and answers the API's answer
// with the issue's key and spec's id, "" where it refused it.
func (w *shapeRollWriter) createIssue(t *testing.T, spec string) (httpAnswer, string, string) {
	t.Helper()
	answer := w.p.send(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
		"project": w.project, "title": "Content shapes " + w.suffix, "spec": spec, "force": true, "actor": rollActor(),
	}), agentBearer())
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if answer.status == http.StatusCreated {
		if err := json.Unmarshal(answer.body, &issue); err != nil || issue.PrimaryArtifactID == "" {
			t.Fatalf("decode the created issue: %v: %s", err, answer)
		}
		w.documents = append(w.documents, issue.PrimaryArtifactID)
	}
	return answer, issue.Key, issue.PrimaryArtifactID
}

// upload posts content as the document name of w's issue (POST /api/v1/issues/{key}/artifacts),
// over the version it holds now where it holds one, and answers the API's answer and the
// document's id.
func (w *shapeRollWriter) upload(t *testing.T, name, content string) (httpAnswer, string) {
	t.Helper()
	artifacts := "/api/v1/issues/" + w.key + "/artifacts"
	body := map[string]any{"name": name, "content": content, "actor": rollActor()}
	if base := w.p.uploadBase(t, artifacts, name); base != nil {
		body["precondition"] = base
	}
	answer := w.p.send(t, http.MethodPost, artifacts, jsonBody(t, body), agentBearer())
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if answer.status == http.StatusCreated && json.Unmarshal(answer.body, &uploaded) == nil && uploaded.Artifact.ID != "" {
		if !slices.Contains(w.documents, uploaded.Artifact.ID) {
			w.documents = append(w.documents, uploaded.Artifact.ID)
		}
		return answer, uploaded.Artifact.ID
	}
	return answer, ""
}

// edit applies one operation to the spec through the edits route.
func (w *shapeRollWriter) edit(t *testing.T, op map[string]any) httpAnswer {
	t.Helper()
	return w.p.send(t, http.MethodPost, "/api/v1/artifacts/"+w.id+"/edits",
		jsonBody(t, map[string]any{"ops": []map[string]any{op}, "actor": rollActor()}), agentBearer())
}

// suggestAndAccept suggests replacing quote with with on the spec, as the test's person, and
// accepts the suggestion, answering the accept's answer.
func (w *shapeRollWriter) suggestAndAccept(t *testing.T, quote, with string) httpAnswer {
	t.Helper()
	created := w.p.send(t, http.MethodPost, "/api/v1/issues/"+w.key+"/comments", jsonBody(t, map[string]any{
		"body": "A suggestion.", "anchor": map[string]any{"artifact": "spec", "quote": quote},
		"suggestion": map[string]string{"replace_with": with},
	}), asUser(dispatchTestLogin))
	var comment struct {
		ID string `json:"id"`
	}
	if created.status != http.StatusCreated || json.Unmarshal(created.body, &comment) != nil || comment.ID == "" {
		t.Fatalf("the %s's suggestion over %q: %s", w.b.buildName(w.p), quote, created)
	}
	return w.p.send(t, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", "{}", asUser(dispatchTestLogin))
}

// blockID is the id of the block of type typ of the spec whose Markdown range holds words, read
// with the text from the one tree the blocks are read from (?blocks=true), so the range indexes
// the text served; false, reported, where the spec holds no such block.
func (w *shapeRollWriter) blockID(t *testing.T, typ, words string) (string, bool) {
	t.Helper()
	var read struct {
		Markdown string `json:"markdown"`
		Blocks   []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			From int    `json:"from"`
			To   int    `json:"to"`
		} `json:"blocks"`
	}
	path := "/api/v1/artifacts/" + w.id + "/text?blocks=true"
	answer := w.p.send(t, http.MethodGet, path, "", asReaderOfAsks(dispatchTestLogin))
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &read) != nil {
		t.Errorf("GET %s: %s", path, answer)
		return "", false
	}
	at := strings.Index(read.Markdown, words)
	found, span := "", -1
	for _, block := range read.Blocks {
		if at >= 0 && block.Type == typ && block.From <= at && at < block.To && (span < 0 || block.To-block.From < span) {
			found, span = block.ID, block.To-block.From
		}
	}
	if found == "" {
		t.Errorf("the spec %s serves holds no %s around %q: %q", w.b.buildName(w.p), typ, words, read.Markdown)
		return "", false
	}
	return found, true
}

// refusal is the refusal a write must meet: a 400 whose code is code and whose error names phrase,
// so that a write refused for another reason, a target not found or another rule, does not pass
// for the refusal its case proves.
type refusal struct {
	code, phrase string
}

// The code a build's refusal of an edits-route write carries.
const editRefusedCode = "INVALID_OP"

// shapeRefused is the refusal, carrying code, of a write that puts a content shape into a block of
// type typ in a document that holds none, by a build that reads that shape where reads is true: it
// names the shape's element, which it reads and does not create, and a build before it names the
// type's own rule.
func shapeRefused(reads bool, code, typ string) refusal {
	if reads {
		return refusal{code: code, phrase: `this Dispatch build reads content "block+" of typed block "` + typ + `" but cannot write it yet`}
	}
	return refusal{code: code, phrase: `typed block "` + typ + `" content "paragraph+" requires one or more paragraphs`}
}

// manifestReadsContentShape is whether the blocks.json at path declares the content_versions entry
// block+ on the typed block typ: the manifest of a build that reads that shape.
func manifestReadsContentShape(t *testing.T, path, typ string) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the block manifest: %v", err)
	}
	var manifest struct {
		Types []struct {
			Name            string                     `json:"name"`
			ContentVersions map[string]json.RawMessage `json:"content_versions"`
		} `json:"types"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode the block manifest %s: %v", path, err)
	}
	for _, declared := range manifest.Types {
		if declared.Name == typ {
			_, reads := declared.ContentVersions[string(pmdoc.BlockContentBlocks)]
			return reads
		}
	}
	return false
}

// shapeRefused is shapeRefused by the build of w's process: this build reads every content shape
// its manifest declares, and the previous build those its own blocks.json declares.
func (w *shapeRollWriter) shapeRefused(t *testing.T, code, typ string) refusal {
	t.Helper()
	if w.p != w.b.previous() {
		_, reads := pmdoc.Element{Kind: pmdoc.ContentElement, Block: typ, Name: string(pmdoc.BlockContentBlocks)}.ContentVersions()
		return shapeRefused(reads, code, typ)
	}
	return shapeRefused(manifestReadsContentShape(t, w.b.build.path("pmdoc", "schema", "blocks.json"), typ), code, typ)
}

// expectRefused reports an answer that took a write it must refuse, and one that refused it
// otherwise than want.
func expectRefused(t *testing.T, what string, answer httpAnswer, want refusal) {
	t.Helper()
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if answer.status != http.StatusBadRequest || json.Unmarshal(answer.body, &body) != nil ||
		body.Code != want.code || !strings.Contains(body.Error, want.phrase) {
		t.Errorf("%s: answered %s, want 400 %s naming %q", what, answer, want.code, want.phrase)
		return
	}
	t.Logf("%s: refused %s", what, answer)
}

// expectTaken reports an answer that did not take a write it must take, status want, and logs
// one that did, so the row's log names every case with the answer it got.
func expectTaken(t *testing.T, what string, answer httpAnswer, want int) {
	t.Helper()
	if answer.status != want {
		t.Errorf("%s: answered %s, want %d", what, answer, want)
		return
	}
	t.Logf("%s: taken %d", what, answer.status)
}

// notesText is the Markdown the upload replaces the notes document with, a paragraph of its own
// before what the upload adds.
func (w *shapeRollWriter) notesText(at string) string {
	return "Notes " + at + ".\n"
}

// ordinary writes through w's process, through the same paths, a paragraph-only block of each
// type and edits of them, and requires each taken.
func (w *shapeRollWriter) ordinary(t *testing.T) {
	t.Helper()
	build := w.b.buildName(w.p)
	s := w.suffix
	for i, shape := range writerShapes() {
		at := s + "-p" + strconv.Itoa(i)
		expectTaken(t, build+": the edits route's insert of a paragraph-only block, "+shape.name,
			w.edit(t, map[string]any{"op": "insert", "after": "end", "markdown": shape.plain(at)}), http.StatusOK)
		expectTaken(t, build+": the edits route's insert of a paragraph into "+shape.name,
			w.edit(t, map[string]any{"op": "insert", "into": "block:" + shape.into(s), "markdown": "Another paragraph " + at + ".\n"}), http.StatusOK)
	}
	expectTaken(t, build+": the edits route's insert of a paragraph anchored in a requirement",
		w.edit(t, map[string]any{"op": "insert", "after": moveTargetWords(s), "markdown": "An anchored paragraph " + s + ".\n"}), http.StatusOK)
	expectTaken(t, build+": the edits route's retype of a decision holding a paragraph into a requirement",
		w.edit(t, map[string]any{"op": "retype", "block": "dp" + s, "type": "requirement"}), http.StatusOK)
	if paragraph, ok := w.blockID(t, "paragraph", movedParagraph(s)); ok {
		expectTaken(t, build+": the edits route's move of a paragraph into a paragraph-only requirement",
			w.edit(t, map[string]any{"op": "move", "block": paragraph, "after": moveTargetWords(s)}), http.StatusOK)
	}
	expectTaken(t, build+": the edits route's replace of a one-paragraph requirement's text",
		w.edit(t, map[string]any{"op": "replace", "find": replacedWords(s), "with": "Words replaced " + s + "."}), http.StatusOK)
	expectTaken(t, build+": the accept of a suggestion over a requirement's text",
		w.suggestAndAccept(t, suggestedWords(s), "Words accepted "+s+"."), http.StatusOK)
	var plain strings.Builder
	for i, shape := range writerShapes() {
		plain.WriteString(shape.plain(s+"-i"+strconv.Itoa(i)) + "\n")
	}
	answer, notes := w.upload(t, "notes"+s+".md", "Imported prose.\n\n"+plain.String())
	expectTaken(t, build+": the import of a document of paragraph-only blocks", answer, http.StatusCreated)
	if notes == "" {
		t.Fatalf("%s: the import of the notes made no document: %s", build, answer)
	}
	w.notes = "notes" + s + ".md"
	answer, _ = w.upload(t, w.notes, w.notesText(s)+"\n"+plain.String()+"\n"+rollShapes()[0].plain(s+"-up"))
	expectTaken(t, build+": the upload of a paragraph-only requirement into an existing document", answer, http.StatusCreated)
}

// ───── what persists ─────────────────────────────────────────────────────────

// expectNothingWidenedStored reports each of documents whose stored load holds a widened block
// (pmdoc.WidenedBlocks).
func expectNothingWidenedStored(t *testing.T, database *store.Store, documents []string) {
	t.Helper()
	for _, id := range documents {
		doc := checkedPageStored(t, database, id)
		tree, err := pmdoc.Read(doc.GetXmlFragment("prosemirror"))
		if err != nil {
			t.Errorf("the stored load of %s does not read: %v", id, err)
			continue
		}
		if widened := pmdoc.WidenedBlocks(tree); len(widened) > 0 {
			t.Errorf("the stored load of %s holds %v, blocks whose own children break their type's own rule", id, widened)
		}
	}
}

// ───── the rows ──────────────────────────────────────────────────────────────

// The processes of this build roll back to the previous build: after ordinary writes, of
// paragraph-only blocks, through both builds, this build's process stops, and a process of the
// previous build boots alone over the store this build migrated. It serves every document byte for
// byte as the previous build served it before, which is also what this build served, and still
// refuses a list in a requirement.
func TestTheReaderProcessesRollBackToMainWithOrdinaryDocumentsUnchanged(t *testing.T) {
	t.Parallel()
	b := newTwoBuilds(t)
	skipBesideThisRelease(t, b.build, "a rollback whose previous build refuses a list in a requirement")
	dispatchSlots.reserve(t, 2)
	b.startPrevious(t, checkedPageSettleEnv)
	b.startCurrent(t, checkedPageSettleEnv)
	var writers []*shapeRollWriter
	for i, p := range []*dispatchProcess{b.previous(), b.current()} {
		w := newShapeRollWriter(t, b, p, i, writerShapes())
		w.ordinary(t)
		writers = append(writers, w)
	}
	before := map[string]string{}
	for _, w := range writers {
		for _, id := range w.documents {
			previous, current := b.previous().documentText(t, id), b.current().documentText(t, id)
			if previous != current {
				t.Errorf("document %s before the roll back: the %s serves %q and this build %q", id, b.previousName(), previous, current)
			}
			before[id] = previous
		}
	}
	stop(t, b.current(), b.previous())
	rolled := b.startPrevious(t, checkedPageSettleEnv)
	t.Logf("the %s booted alone over the store this build migrated", b.previousName())
	for id, text := range before {
		if after := rolled.documentText(t, id); after != text {
			t.Errorf("after the roll back the %s serves document %s as %q, want %q, as before", b.previousName(), id, after, text)
		}
	}
	w := writers[len(writers)-1]
	w.p = rolled
	expectRefused(t, "the rolled-back "+b.previousName()+": the edits route's insert of a list into a requirement",
		w.edit(t, map[string]any{"op": "insert", "into": "block:r" + w.suffix, "markdown": "- listed-after-the-roll-back\n"}), w.shapeRefused(t, editRefusedCode, "requirement"))
	var documents []string
	for _, w := range writers {
		documents = append(documents, w.documents...)
	}
	expectNothingWidenedStored(t, b.database, documents)
}

// migrationRows is every version schema_migrations records, with its name.
func migrationRows(t *testing.T, database *store.Store) map[int64]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select version, name from schema_migrations order by version`)
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	defer rows.Close()
	recorded := map[int64]string{}
	for rows.Next() {
		var version int64
		var name string
		if err := rows.Scan(&version, &name); err != nil {
			t.Fatalf("read a row of schema_migrations: %v", err)
		}
		recorded[version] = name
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return recorded
}

// logMigrations records the newest versions of recorded, and every version of it that earlier
// lacks.
func logMigrations(t *testing.T, when string, recorded, earlier map[int64]string) {
	t.Helper()
	versions := make([]int64, 0, len(recorded))
	for version := range recorded {
		versions = append(versions, version)
	}
	slices.Sort(versions)
	t.Logf("schema_migrations %s: %d versions, the newest %v", when, len(versions), versions[max(0, len(versions)-5):])
	for _, version := range versions {
		if _, held := earlier[version]; !held && earlier != nil {
			t.Logf("  applied %s: %d %s", when, version, recorded[version])
		}
	}
}

// rollDocumentOfEachType is a document holding a paragraph-only block of each of
// widenedTypes, a reading under a decision and the ask whose reading answerAskedReadings adds.
func rollDocumentOfEachType(s string) string {
	var seed strings.Builder
	seed.WriteString("One document of each type " + s + ".\n\n")
	for _, shape := range rollShapes() {
		seed.WriteString(shape.written(s) + "\n")
	}
	return seed.String()
}

// servedBlockType is what a test reads of one type of the block schema a process serves: its
// name, its base content rule as JSON, and each content_versions entry's members as JSON.
type servedBlockType struct {
	Name            string                                `json:"name"`
	Content         json.RawMessage                       `json:"content"`
	ContentVersions map[string]map[string]json.RawMessage `json:"content_versions"`
}

// schemaVersionFields are the numbers of a block schema element servedLikeMain compares: the
// version that first reads it, the one that first creates it and, for a pointer attribute, the one
// that first creates a pointer into the issue tree.
var schemaVersionFields = []string{"since", "creatable_since", "issue_tree_creatable_since"}

// schemaElements is every element raw, a blocks.json or a served block schema, declares, keyed as
// blockManifest.declared keys them, with the numbers of schemaVersionFields it gives each: a
// since or creatable_since it leaves out is 1, the manifest's rule (elementVersions.numbers), and
// an issue_tree_creatable_since it leaves out is 0. A type's content_versions entries are left
// out: the row reads the four types' entries on their own.
func schemaElements(t *testing.T, what string, raw []byte) map[string]map[string]int {
	t.Helper()
	var schema struct {
		Nodes []map[string]any `json:"nodes"`
		Marks []map[string]any `json:"marks"`
		Types []map[string]any `json:"types"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	numbers := func(fields map[string]any) map[string]int {
		read := map[string]int{"since": 1, "creatable_since": 1, "issue_tree_creatable_since": 0}
		for _, field := range schemaVersionFields {
			if value, held := fields[field].(float64); held {
				read[field] = int(value)
			}
		}
		return read
	}
	elements := map[string]map[string]int{}
	for _, node := range schema.Nodes {
		elements["node "+fmt.Sprint(node["name"])] = numbers(node)
	}
	for _, mark := range schema.Marks {
		elements["mark "+fmt.Sprint(mark["name"])] = numbers(mark)
	}
	for _, typed := range schema.Types {
		name := fmt.Sprint(typed["name"])
		elements[name] = numbers(typed)
		attributes, _ := typed["attributes"].(map[string]any)
		for attribute, declared := range attributes {
			fields, _ := declared.(map[string]any)
			elements[name+"."+attribute] = numbers(fields)
			choices, _ := fields["choice_versions"].(map[string]any)
			for choice, versions := range choices {
				held, _ := versions.(map[string]any)
				elements[name+"."+attribute+"="+choice] = numbers(held)
			}
		}
	}
	return elements
}

// servedLikeMain compares each element of main's blocks.json, mainRaw, with the block schema this
// build serves, servedRaw, and answers each difference: an element served at other numbers than
// main's, but a creatable_since or issue_tree_creatable_since main set to version, this build's,
// which this build serves at version+1, since main staged it for the version this release takes.
func servedLikeMain(t *testing.T, mainRaw, servedRaw []byte, version int) []string {
	t.Helper()
	byMain := schemaElements(t, "main's blocks.json", mainRaw)
	served := schemaElements(t, "the served block schema", servedRaw)
	var moved []string
	for _, name := range slices.Sorted(maps.Keys(byMain)) {
		now, held := served[name]
		if !held {
			moved = append(moved, fmt.Sprintf("this build serves no %s, which main declares at %v", name, byMain[name]))
			continue
		}
		for _, field := range schemaVersionFields {
			want := byMain[name][field]
			if field != "since" && want == version {
				want = version + 1
			}
			if now[field] != want {
				moved = append(moved, fmt.Sprintf("this build serves %s's %s at %d, want %d (main's %d)", name, field, now[field], want, byMain[name][field]))
			}
		}
	}
	return moved
}

// stagedWrite is a write of one element a served block schema creates only above a version: what
// it names, the version it is created from, and its Markdown, a plan task given an id of its own
// by the write's index.
type stagedWrite struct {
	what     string
	from     int
	markdown func(index int) string
}

// stagedWrites is a write of each attribute of plan_task, and each choice of one, whose served
// creatable_since is above version, and of a needs at another issue's task where needs' served
// issue_tree_creatable_since is above it. A block[] attribute names ours, a task of the document's
// own; a needs into the tree names theirs. A staged element the row cannot write, a node, a mark, a
// typed block, a content shape or an attribute of another type or kind, fails the row, so that a
// later stage is not passed over.
func stagedWrites(t *testing.T, raw []byte, version int, ours, theirs string) []stagedWrite {
	t.Helper()
	type contentEntries map[string]struct {
		CreatableSince *int `json:"creatable_since"`
	}
	type element struct {
		Name            string         `json:"name"`
		CreatableSince  int            `json:"creatable_since"`
		ContentVersions contentEntries `json:"content_versions"`
	}
	var served struct {
		Nodes []element `json:"nodes"`
		Marks []element `json:"marks"`
		Types []struct {
			Name            string         `json:"name"`
			CreatableSince  int            `json:"creatable_since"`
			ContentVersions contentEntries `json:"content_versions"`
			Attributes      map[string]struct {
				Kind                    string                    `json:"kind"`
				Choices                 []string                  `json:"choices"`
				ChoiceVersions          map[string]map[string]int `json:"choice_versions"`
				CreatableSince          int                       `json:"creatable_since"`
				IssueTreeCreatableSince int                       `json:"issue_tree_creatable_since"`
			} `json:"attributes"`
		} `json:"types"`
	}
	if err := json.Unmarshal(raw, &served); err != nil {
		t.Fatalf("decode the served block schema: %v: %.300s", err, raw)
	}
	task := func(attribute, value string) func(int) string {
		return func(index int) string {
			return fmt.Sprintf(":::plan_task{#s%d %s=%q}\nStaged.\n:::\n", index, attribute, value)
		}
	}
	for _, node := range append(served.Nodes, served.Marks...) {
		if node.CreatableSince > version {
			t.Fatalf("the served schema creates %s from %d, above %d, and this row writes no node or mark: give it one", node.Name, node.CreatableSince, version)
		}
		for rule, entry := range node.ContentVersions {
			if entry.CreatableSince != nil && *entry.CreatableSince > version {
				t.Fatalf("the served schema creates %s's %s content from %d, above %d, and this row writes no content shape: give it one", node.Name, rule, *entry.CreatableSince, version)
			}
		}
	}
	var writes []stagedWrite
	for _, typ := range served.Types {
		if typ.CreatableSince > version {
			t.Fatalf("the served schema creates typed block %s from %d, above %d, and this row writes no typed block: give it one", typ.Name, typ.CreatableSince, version)
		}
		for rule, entry := range typ.ContentVersions {
			if entry.CreatableSince != nil && *entry.CreatableSince > version {
				t.Fatalf("the served schema creates %s's %s content from %d, above %d, and this row writes no content shape: give it one", typ.Name, rule, *entry.CreatableSince, version)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(typ.Attributes)) {
			attribute := typ.Attributes[name]
			what := typ.Name + "'s " + name
			if attribute.IssueTreeCreatableSince > version {
				if typ.Name != "plan_task" || name != "needs" {
					t.Fatalf("the served schema creates %s into the issue tree from %d, and this row writes only plan_task's needs there: give it one", what, attribute.IssueTreeCreatableSince)
				}
				writes = append(writes, stagedWrite{"a needs at another issue's task", attribute.IssueTreeCreatableSince, task(name, theirs)})
			}
			for _, choice := range slices.Sorted(maps.Keys(attribute.ChoiceVersions)) {
				if from := attribute.ChoiceVersions[choice]["creatable_since"]; from > version {
					if typ.Name != "plan_task" {
						t.Fatalf("the served schema creates %s=%s from %d, and this row writes only plan_task's attributes: give it one", what, choice, from)
					}
					writes = append(writes, stagedWrite{what + "=" + choice, from, task(name, choice)})
				}
			}
			if attribute.CreatableSince <= version {
				continue
			}
			if typ.Name != "plan_task" {
				t.Fatalf("the served schema creates %s from %d, and this row writes only plan_task's attributes: give it one", what, attribute.CreatableSince)
			}
			var value string
			switch attribute.Kind {
			case "block[]":
				value = ours
			case "string":
				value = "acme/widgets#41"
			case "enum":
				value = attribute.Choices[0]
			default:
				t.Fatalf("the served schema creates %s, of kind %s, from %d, and this row has no value of that kind: give it one", what, attribute.Kind, attribute.CreatableSince)
			}
			writes = append(writes, stagedWrite{what, attribute.CreatableSince, task(name, value)})
		}
	}
	return writes
}

// contentVersionsCreatableMigration is 20261222210100_content_versions_creatable, which makes the
// four types' content_versions entries creatable from their since.
const contentVersionsCreatableMigration = 20261222210100

// The store migrations of the four types' content_versions entries and their creation version run
// through this build's runner: a database a build of the release before migrates first
// (DISPATCH_RELEASE_BEFORE_BUILD, else the previous build) stands at that release's migrations,
// this build boots on it and its runner applies the pending ones, schema_migrations before and
// after and the runner's lines recorded. The block schema it serves is at this build's version, V,
// above main's, the version of the previous build's blocks.json, and the first build's store
// stands at main's version or below it, since the rollout migrates the store of a release at or
// before main. The four types hold content paragraph+ and content_versions
// {"block+":{"since":V,"creatable_since":V}}, and every other element of main's blocks.json is
// served at the numbers main gives it, but a creatable_since or issue_tree_creatable_since main set
// to V, which this build serves at V+1 (servedLikeMain). This build refuses, with 400 and the words
// of a creation refusal, a write of each element its served schema creates only above V
// (stagedWrites), and takes a needs inside its own document. Then a process of the previous build
// boots on the same database, serves a document of each type and refuses a list in a requirement,
// and the database holds nothing of the read floors, the storage guard, the guarded parts' reads
// or the daemons' declarations (removedChecksLeft). The row skips, naming it, beside a previous
// build that reads this build's block schema version (skipBesideThisRelease), and where the build
// that migrated the database first applied this release's migration already.
func TestTheContentVersionsMigrationThroughTheRunnerServesTheCapabilityCreatable(t *testing.T) {
	t.Parallel()
	previous := openPreviousBuild(t)
	skipBesideThisRelease(t, previous, "a content_versions entry one above main's version, and a previous build that refuses a list,")
	first, set := openReleaseBeforeBuild(t)
	if !set {
		first = previous
	}
	t.Logf("the build that migrates the database first: %s (commit %s); the previous build: %s (commit %s)", first.dir, first.commit, previous.dir, previous.commit)
	database := migratedDatabase(t, "content versions migrated first by "+first.dir, func(url string) {
		migrateInOrder(t, url, laneStep{first.executable(), "boot"})
	})
	before := migrationRows(t, database)
	logMigrations(t, "after the first build's boot", before, nil)
	if name, held := before[contentVersionsMigration]; held {
		t.Skipf("the build that migrated the database first (%s) applied this release's migration %d %s already: the runner has nothing of this release to apply",
			shortCommit(first.commit), contentVersionsMigration, name)
	}
	earlier, err := schemanodes.Read(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the block schema the first build's migrations left in the store: %v", err)
	}
	t.Logf("the first build's store holds block schema version %d", earlier.Version)
	mainSchema := readManifest(t, previous.path("pmdoc", "schema", "blocks.json"))
	t.Logf("main, the previous build's blocks.json, is at block schema version %d", mainSchema.Version)
	if earlier.Version > mainSchema.Version {
		t.Errorf("the first build's store holds block schema version %d, above main's %d", earlier.Version, mainSchema.Version)
	}

	current := currentTwoBuildExecutable(t)
	if previous.commit == defectsCheckoutCommit(t) {
		current = unstampedTwoBuildExecutable(t, "same-source-pair")
	}
	_, nats := multiprocessNATS(t)
	url := databaseURLOf(t, database)
	options := dispatchOptions{NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey}
	booted := current.start(t, url, options)
	if err := booted.healthyOrGiveUp(); err != nil {
		t.Fatalf("this build did not boot over the database at the earlier release's migrations; a store read that refuses an entry names the field it lacks (creatable_since) in this output: %v", err)
	}
	recordTwoBuildServer(t, booted)
	for line := range strings.Lines(booted.Output.String()) {
		if strings.Contains(strings.ToLower(line), "migrat") {
			t.Logf("runner: %s", strings.TrimSpace(line))
		}
	}
	after := migrationRows(t, database)
	logMigrations(t, "after this build's boot", after, before)
	for _, migration := range []int64{contentVersionsMigration, contentVersionsCreatableMigration} {
		if _, held := after[migration]; !held {
			t.Errorf("this build's runner did not apply migration %d", migration)
		}
	}

	t.Run("the runner serves the capability creatable", func(t *testing.T) {
		var served struct {
			Version int               `json:"version"`
			Types   []servedBlockType `json:"types"`
		}
		raw := booted.call(t, http.MethodGet, "/api/v2/block-schema", "", http.StatusOK)
		if err := json.Unmarshal(raw, &served); err != nil {
			t.Fatalf("decode the served block schema: %v: %.300s", err, raw)
		}
		t.Logf("this build serves block schema version %d", served.Version)
		if served.Version != pmdoc.BuiltSchemaVersion() {
			t.Errorf("this build serves block schema version %d, want its own, %d", served.Version, pmdoc.BuiltSchemaVersion())
		}
		version := pmdoc.SchemaVersion()
		if version <= mainSchema.Version {
			t.Errorf("this build reads block schema version %d, want one above main's %d", version, mainSchema.Version)
		}
		for _, typ := range widenedTypes {
			entry, declared := pmdoc.Element{Kind: pmdoc.ContentElement, Block: typ, Name: string(pmdoc.BlockContentBlocks)}.ContentVersions()
			if !declared {
				t.Fatalf("this build's manifest declares no content_versions entry block+ on %s", typ)
			}
			creatable := "null"
			if entry.CreatableSince != nil {
				creatable = strconv.Itoa(*entry.CreatableSince)
			}
			if entry.Since != version || creatable != strconv.Itoa(entry.Since) {
				t.Errorf("this build reads %s's block+ from %d and creates it from %s, want both %d, this build's version",
					typ, entry.Since, creatable, version)
			}
			index := slices.IndexFunc(served.Types, func(served servedBlockType) bool { return served.Name == typ })
			if index < 0 {
				t.Errorf("the served block schema has no type %s", typ)
				continue
			}
			got := served.Types[index]
			if string(got.Content) != `"paragraph+"` {
				t.Errorf("the served %s has content %s, want \"paragraph+\"", typ, got.Content)
			}
			want := fmt.Sprintf(`{"block+":{"creatable_since":%d,"since":%d}}`, version, version)
			gotEntry, err := json.Marshal(got.ContentVersions)
			if err != nil {
				t.Fatal(err)
			}
			if string(gotEntry) != want {
				t.Errorf("the served %s has content_versions %s, want %s", typ, gotEntry, want)
			}
		}
		mainRaw, err := os.ReadFile(previous.path("pmdoc", "schema", "blocks.json"))
		if err != nil {
			t.Fatalf("read main's blocks.json: %v", err)
		}
		for _, moved := range servedLikeMain(t, mainRaw, raw, version) {
			t.Error(moved)
		}
	})

	t.Run("a build at this version refuses each staged write", func(t *testing.T) {
		version := pmdoc.SchemaVersion()
		project := uniqueProjectKey(t, "RSTG")
		booted.createProject(t, project, "The entries staged above this version")
		rootKey, _ := booted.createIssueIn(t, project, "A root holding a task", ":::plan_task{#t9}\nTheirs.\n:::\n")
		childKey, childID := booted.createIssueIn(t, project, "A child holding a task", ":::plan_task{#t1}\nOurs.\n:::\n")
		booted.call(t, http.MethodPatch, "/api/v1/issues/"+childKey, jsonBody(t, map[string]string{"parent": rootKey}), http.StatusOK)
		ours := "dispatch://" + childKey + "/spec#b-t1"
		theirs := "dispatch://" + rootKey + "/spec#b-t9"
		staged := stagedWrites(t, booted.call(t, http.MethodGet, "/api/v2/block-schema", "", http.StatusOK), version, ours, theirs)
		if len(staged) == 0 {
			t.Logf("the served schema stages nothing above version %d", version)
		}
		for index, write := range staged {
			before := booted.documentText(t, childID)
			answer := editsWrite(t, booted, childID, []map[string]any{{"op": "insert", "after": "end", "markdown": write.markdown(index)}})
			if answer.status != http.StatusBadRequest || !strings.Contains(string(answer.body), "but cannot") {
				t.Errorf("this build answered the write of %s, which the served schema creates from %d, with %s; want 400 refusing it for its creation version", write.what, write.from, answer)
			}
			if after := booted.documentText(t, childID); after != before {
				t.Errorf("the refused write of %s changed the document: %q, before %q", write.what, after, before)
			}
		}
		taken := editsWrite(t, booted, childID, []map[string]any{{"op": "insert", "after": "end", "markdown": ":::plan_task{#t5 needs=\"" + ours + "\"}\nAfter ours.\n:::\n"}})
		if taken.status != http.StatusOK {
			t.Fatalf("this build's write of a needs inside its own document: %s, want 200", taken)
		}
		if text := booted.documentText(t, childID); !strings.Contains(text, "After ours.") {
			t.Errorf("the document after the taken needs reads %q, without it", text)
		}
	})

	stop(t, booted)

	t.Run("the previous build reads it and still refuses a list", func(t *testing.T) {
		options := options
		options.WebDist = previous.path("web")
		p := previous.executable().start(t, url, options)
		waitTwoBuildHealthy(t, p)
		project := uniqueProjectKey(t, "MIGR")
		p.createProject(t, project, "The previous build over the migrated store")
		seed := rollDocumentOfEachType("-m")
		answer := p.send(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
			"project": project, "title": "One document of each type", "spec": seed, "force": true, "actor": rollActor(),
		}), agentBearer())
		var issue struct {
			Key               string `json:"key"`
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &issue) != nil || issue.PrimaryArtifactID == "" {
			t.Fatalf("the %s refused a document of each type over the migrated store: %s", shortCommit(previous.commit), answer)
		}
		answerAskedReadings(t, p, issue.Key, issue.PrimaryArtifactID, "-m")
		text := p.documentText(t, issue.PrimaryArtifactID)
		for _, shape := range rollShapes() {
			for line := range strings.Lines(shape.plain("-m")) {
				// The served text writes each block's attributes in full, so a fence line is not
				// plain's; the lines inside the fences are compared.
				if strings.HasPrefix(line, ":::") {
					continue
				}
				if !strings.Contains(text, strings.TrimSpace(line)) {
					t.Errorf("the previous build serves the document without %q of %s: %q", strings.TrimSpace(line), shape.name, text)
				}
			}
		}
		refused := p.send(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", jsonBody(t, map[string]any{
			"ops": []map[string]any{{"op": "insert", "into": "block:r-m", "markdown": "- listed-over-the-migrated-store\n"}}, "actor": rollActor(),
		}), agentBearer())
		expectRefused(t, "the previous build's insert of a list into a requirement over the migrated store", refused,
			shapeRefused(manifestReadsContentShape(t, previous.path("pmdoc", "schema", "blocks.json"), "requirement"), editRefusedCode, "requirement"))
		if after := p.documentText(t, issue.PrimaryArtifactID); after != text {
			t.Errorf("the previous build's document changed after the refused list: %q, before %q", after, text)
		}
		stop(t, p)
	})

	t.Run("the database holds nothing of the removed checks", func(t *testing.T) {
		if left := removedChecksLeft(t, database); len(left) > 0 {
			t.Errorf("the migrated database holds %q, want nothing of the read floors, the storage guard, the guarded parts' reads or the daemons' declarations", left)
		}
	})
}

// removedChecksStatement lists what a database holds of the read floors, the storage guard, the
// guarded parts' reads and the Legion daemons' declarations, one line each, as the store's
// TestTheMigratedDatabaseHoldsNothingOfTheRemovedChecks reads a database this tree migrated from
// empty: their two tables, the three columns the guarded parts' reads add to doc_guarded_ranges,
// and every function and trigger whose name the storage guard's begin with.
const removedChecksStatement = `
	select 'table ' || name from unnest(array['document_read_floors', 'legion_daemon_declarations']) name
	where to_regclass('public.' || name) is not null
	union all
	select 'column doc_guarded_ranges.' || column_name from information_schema.columns
	where table_schema = 'public' and table_name = 'doc_guarded_ranges'
	  and column_name in ('read_rows', 'read_declared', 'read_at')
	union all
	select 'function ' || p.proname from pg_proc p join pg_namespace n on n.oid = p.pronamespace
	where n.nspname = 'public' and p.proname like 'dispatch\_storage\_guard%'
	union all
	select 'trigger ' || t.tgrelid::regclass::text || '.' || t.tgname from pg_trigger t
	where not t.tgisinternal and t.tgname like 'dispatch\_storage\_guard%'
	order by 1`

func removedChecksLeft(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), removedChecksStatement)
	if err != nil {
		t.Fatalf("read the migrated database's catalog: %v", err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the migrated database's catalog: %v", err)
	}
	return left
}
