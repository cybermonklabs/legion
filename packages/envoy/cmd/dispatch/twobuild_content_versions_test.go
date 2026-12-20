//go:build twobuild

// The content element of this release beside an earlier build (DISPATCH_PREVIOUS_BUILD) on one
// database and one NATS: no build of the roll stores a list, a heading or another block where a
// requirement, a check, a plan task or a reading admits only paragraphs, through a page's socket,
// the edits route, an accepted suggestion, an upload or an import, while a paragraph-only block of
// each type is still created and edited through the same paths
// (TestNoBuildOfTheRollStoresTheWidenedShape); the processes of this build roll back to the
// earlier build with every ordinary document as it was
// (TestTheReaderProcessesRollBackToMainWithOrdinaryDocumentsUnchanged); and the store migration of
// the four types' content_versions entries, applied by this build's runner at boot over a database
// an earlier release migrated, serves the capability off and leaves the earlier build refusing the
// shape (TestTheContentVersionsMigrationThroughTheRunnerServesTheCapabilityOff).

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// applyCheckMerge is the merge that brought the page apply check (#10175): an earlier build
// refuses a page's update that puts a list in a requirement only where its commit holds this one.
const applyCheckMerge = "d569a0883c5d348cdae20b23e652abe7fb0aeeeb"

// rollSession is the session the shared agent bearer writes this file's documents as: decisions
// and readings are an agent's.
const rollSession = "ses_two_builds_content_versions"

func rollActor() map[string]string { return map[string]string{"kind": "session", "id": rollSession} }

// rollShape is one block whose children break its type's paragraph+ rule (widened), which no
// build of the roll may store in a document that holds none, and the paragraph-only block of the
// same type (plain), which every build creates and edits. Each takes the suffix that makes its
// block ids and words its own in a document. typ is the node type whose content the widened block
// breaks, into is the id of the block an insert puts listed inside, and listed what it puts there.
type rollShape struct {
	name            string
	typ             string
	widened, plain  func(suffix string) string
	into            func(suffix string) string
	listed          func(suffix string) string
	socketHolder    string
	socketTopLevel  bool
	socketHeadingIn bool
	// asked is set on the shape whose block stands in an ask, which Dispatch takes only once a
	// person has answered that ask (INVALID_ASK_BLOCK otherwise), and the ask's row is written by
	// the document's settlement. So a document holds the ask alone (written) until
	// answerAskedReadings answers it and adds its reading. A write of a whole block or a new
	// document makes an ask no person has answered, so those writes leave it out (writerShapes),
	// and the reading is written into only where answeredRollWriters made it.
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

// writerShapes is rollShapes but the asked one: the shapes whose whole block a rollWriter writes.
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
	list := func(s string) string { return "- listed-" + s + "\n" }
	return []rollShape{
		{name: "a list in a requirement", typ: "requirement",
			widened: func(s string) string {
				return ":::requirement{#r" + s + "}\nRequirement words " + s + ".\n\n" + list(s) + ":::\n"
			},
			plain:  func(s string) string { return ":::requirement{#r" + s + "}\nRequirement words " + s + ".\n:::\n" },
			into:   func(s string) string { return "r" + s },
			listed: list, socketHolder: "r"},
		{name: "a heading in a check", typ: "check",
			widened: func(s string) string {
				return ":::check{#c" + s + "}\n## Heading " + s + "\n\nCheck words " + s + ".\n:::\n"
			},
			plain:  func(s string) string { return ":::check{#c" + s + "}\nCheck words " + s + ".\n:::\n" },
			into:   func(s string) string { return "c" + s },
			listed: func(s string) string { return "## Heading " + s + "\n" }, socketHolder: "c", socketHeadingIn: true},
		{name: "a list-only plan task", typ: "plan_task",
			widened: func(s string) string { return ":::plan_task{#t" + s + "}\n" + list(s) + ":::\n" },
			plain:   func(s string) string { return ":::plan_task{#t" + s + "}\nTask words " + s + ".\n:::\n" },
			into:    func(s string) string { return "t" + s },
			listed:  list, socketHolder: "t", socketTopLevel: true},
		{name: "a list in a reading under a decision", typ: "reading",
			widened: func(s string) string {
				return "::::decision{#d" + s + "}\nDecided " + s + ".\n\n:::reading{#g" + s + "}\nReading words " + s + ".\n\n" + list(s) + ":::\n::::\n"
			},
			plain: func(s string) string {
				return "::::decision{#d" + s + "}\nDecided " + s + ".\n\n:::reading{#g" + s + "}\nReading words " + s + ".\n:::\n::::\n"
			},
			into:   func(s string) string { return "g" + s },
			listed: list, socketHolder: "g"},
		{name: "a list in a reading under an ask", typ: "reading",
			widened: func(s string) string {
				return "::::ask{#q" + s + " urgency=\"med\" multiple=\"false\"}\nWhich reading " + s + "?\n\n" + askedReading(s, list(s)) + "::::\n"
			},
			plain: func(s string) string {
				return "::::ask{#q" + s + " urgency=\"med\" multiple=\"false\"}\nWhich reading " + s + "?\n\n" + askedReading(s, "") + "::::\n"
			},
			into:   func(s string) string { return "h" + s },
			listed: list, socketHolder: "h", asked: true},
	}
}

// requireRollShapesRead holds the fixtures to what this build makes of them, before any process
// runs: each widened block reads, a write of it into a document that holds none is refused, and
// each plain block is written. A row whose fixture this build refuses for another reason would
// prove nothing of the content element. Only a fixture this build cannot read stops the row: the
// other two report and let the row go on, so a build that creates a shape, or refuses a plain
// block, also fails the row's writes through the real processes.
func requireRollShapesRead(t *testing.T) {
	t.Helper()
	for _, shape := range rollShapes() {
		if _, err := pmdoc.Parse(shape.widened("-fixture")); err != nil {
			t.Fatalf("this build does not read %s: %v", shape.name, err)
		}
		if _, err := pmdoc.ParseForWrite(shape.widened("-fixture"), nil); err == nil {
			t.Errorf("this build writes %s into a document that holds none", shape.name)
		}
		if _, err := pmdoc.ParseForWrite(shape.plain("-fixture"), nil); err != nil {
			t.Errorf("this build refuses the paragraph-only twin of %s: %v", shape.name, err)
		}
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

// rollWriter writes through one process of the roll, p, as the agent's session where the route
// takes a session and as the test's person where it takes a person, and keeps every document it
// made. index tells the writers of one row apart: it makes their block ids' suffix and the Yjs
// clients of their pages.
type rollWriter struct {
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

// newRollWriter makes the project and the issue whose spec is rollSeed of shapes through p: the
// import of a document of paragraph-only blocks, which every build takes.
func newRollWriter(t *testing.T, b *twoBuilds, p *dispatchProcess, index int, shapes []rollShape) *rollWriter {
	t.Helper()
	w := &rollWriter{b: b, p: p, index: index, suffix: "-" + strconv.Itoa(index), shapes: shapes, project: uniqueProjectKey(t, "ROLL")}
	p.createProject(t, w.project, "Content shapes "+w.suffix)
	answer, key, id := w.createIssue(t, rollSeed(w.suffix, shapes))
	if answer.status != http.StatusCreated {
		t.Fatalf("the %s refused the import of a document of paragraph-only blocks: %s", b.buildName(p), answer)
	}
	w.key, w.id = key, id
	return w
}

// answeredRollWriters makes count rollWriters whose specs also hold the ask of each asked shape,
// which the test's person answers and the agent writes that shape's reading into
// (answerAskedReadings). The ask's row is written by the document's settlement, which the row's
// processes run an hour after a change (checkedPageSettleEnv), so a process of the previous build
// that settles at the server's default delay makes them, as the answered asks a roll meets were
// made before it, and stops once each spec has settled, before either process of the row starts.
// Each writer writes through that process until the row sets its own.
func answeredRollWriters(t *testing.T, b *twoBuilds, count int) []*rollWriter {
	t.Helper()
	seeder := b.startPrevious(t, nil)
	writers := make([]*rollWriter, count)
	for i := range writers {
		w := newRollWriter(t, b, seeder, i, rollShapes())
		answerAskedReadings(t, seeder, w.key, w.id, w.suffix)
		waitForSettled(t, b, w.id)
		writers[i] = w
	}
	stop(t, seeder)
	return writers
}

// createIssue creates an issue of w's project whose spec is spec, and answers the API's answer
// with the issue's key and spec's id, "" where it refused it.
func (w *rollWriter) createIssue(t *testing.T, spec string) (httpAnswer, string, string) {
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
func (w *rollWriter) upload(t *testing.T, name, content string) (httpAnswer, string) {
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
func (w *rollWriter) edit(t *testing.T, op map[string]any) httpAnswer {
	t.Helper()
	return w.p.send(t, http.MethodPost, "/api/v1/artifacts/"+w.id+"/edits",
		jsonBody(t, map[string]any{"ops": []map[string]any{op}, "actor": rollActor()}), agentBearer())
}

// suggestAndAccept suggests replacing quote with with on the spec, as the test's person, and
// accepts the suggestion, answering the accept's answer.
func (w *rollWriter) suggestAndAccept(t *testing.T, quote, with string) httpAnswer {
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
func (w *rollWriter) blockID(t *testing.T, typ, words string) (string, bool) {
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

// The code a build's refusal of a write carries, by the route the write took: the edits route's,
// and an upload's or an import's.
const (
	editRefusedCode   = "INVALID_OP"
	uploadRefusedCode = "INVALID_MARKDOWN"
)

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
func (w *rollWriter) shapeRefused(t *testing.T, code, typ string) refusal {
	t.Helper()
	if w.p != w.b.previous() {
		_, reads := pmdoc.Element{Kind: pmdoc.ContentElement, Block: typ, Name: string(pmdoc.BlockContentBlocks)}.ContentVersions()
		return shapeRefused(reads, code, typ)
	}
	return shapeRefused(manifestReadsContentShape(t, w.b.build.path("pmdoc", "schema", "blocks.json"), typ), code, typ)
}

// replaceRefused is the refusal of a replace whose text writes a list where a block of type typ
// holds the match, which the block's rule does not let stand there.
func replaceRefused(typ string) refusal {
	return refusal{code: editRefusedCode, phrase: "writes a bullet list, and the " + typ + " holding the match cannot hold them"}
}

// fitRefused is the refusal of an insert or a move that lands a list inside a block whose own rule
// cannot hold it there, which both builds judge by the type's own rule at any creation state.
var fitRefused = refusal{code: "INSERT_DOES_NOT_FIT", phrase: "cannot hold a bullet list there"}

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

// widenedEdits tries every edit of the spec that would introduce a shape through w's process, and
// requires each refused: the edits route's insert of each whole widened block and of each shape's
// content into its block, an anchored insert of a list into a requirement, the retype of a
// decision holding a list into a requirement, the move of a list into a requirement, and a replace
// that writes a list where a one-paragraph requirement's text stands. An accepted suggestion that
// writes a list after a requirement's text must store no list inside it. It runs before ordinary,
// whose edits change the text they aim at.
func (w *rollWriter) widenedEdits(t *testing.T) {
	t.Helper()
	build := w.b.buildName(w.p)
	s := w.suffix
	for i, shape := range writerShapes() {
		at := s + "-w" + strconv.Itoa(i)
		expectRefused(t, build+": the edits route's insert of "+shape.name,
			w.edit(t, map[string]any{"op": "insert", "after": "end", "markdown": shape.widened(at)}), w.shapeRefused(t, editRefusedCode, shape.typ))
		expectRefused(t, build+": the edits route's insert into the block of "+shape.name,
			w.edit(t, map[string]any{"op": "insert", "into": "block:" + shape.into(s), "markdown": shape.listed(at)}), w.shapeRefused(t, editRefusedCode, shape.typ))
	}
	expectRefused(t, build+": the edits route's insert of a list anchored in a requirement",
		w.edit(t, map[string]any{"op": "insert", "after": moveTargetWords(s), "markdown": "- listed-anchored" + s + "\n"}), fitRefused)
	expectRefused(t, build+": the edits route's retype of a decision holding a list into a requirement",
		w.edit(t, map[string]any{"op": "retype", "block": "dl" + s, "type": "requirement"}), w.shapeRefused(t, editRefusedCode, "requirement"))
	if list, ok := w.blockID(t, "bullet_list", movedItem(s)); ok {
		expectRefused(t, build+": the edits route's move of a list into a paragraph-only requirement",
			w.edit(t, map[string]any{"op": "move", "block": list, "after": moveTargetWords(s)}), fitRefused)
	}
	expectRefused(t, build+": the edits route's replace of a one-paragraph requirement's text with a list",
		w.edit(t, map[string]any{"op": "replace", "find": replacedWords(s), "with": "- listed-replaced" + s + "\n"}), replaceRefused("requirement"))
	// Both builds take this accept (200); what it must not do is store a list inside the
	// requirement, which the stored load answers.
	accepted := w.suggestAndAccept(t, suggestedWords(s), suggestedWords(s)+"\n\n- listed-suggested"+s+"\n")
	t.Logf("%s: the accept of a suggestion that writes a list after a requirement's text: %s", build, accepted)
	if accepted.status < 300 {
		tree, err := pmdoc.Read(checkedPageStored(t, w.b.database, w.id).GetXmlFragment("prosemirror"))
		if err != nil {
			t.Fatalf("%s: the stored load after the accept does not read: %v", build, err)
		}
		if widened := widenedBlocks(tree); len(widened) > 0 {
			t.Errorf("%s: the accept of a suggestion stored %v, blocks whose children break their type's paragraph+", build, widened)
		}
	}
}

// widenedUploads tries, through w's process, an upload of each widened block into the notes
// document ordinary imported, and the import of each, as a new document and as a new issue's
// spec, and requires each refused.
func (w *rollWriter) widenedUploads(t *testing.T) {
	t.Helper()
	build := w.b.buildName(w.p)
	s := w.suffix
	for i, shape := range writerShapes() {
		at := s + "-u" + strconv.Itoa(i)
		answer, _ := w.upload(t, w.notes, w.notesText(at)+"\n"+shape.widened(at))
		expectRefused(t, build+": the upload of "+shape.name+" into an existing document", answer, w.shapeRefused(t, uploadRefusedCode, shape.typ))
		answer, _ = w.upload(t, "import"+at+".md", "Imported prose.\n\n"+shape.widened(at))
		expectRefused(t, build+": the import of "+shape.name+" as a new document", answer, w.shapeRefused(t, uploadRefusedCode, shape.typ))
		answer, _, _ = w.createIssue(t, "Imported spec.\n\n"+shape.widened(at))
		expectRefused(t, build+": the import of "+shape.name+" as a new issue's spec", answer, w.shapeRefused(t, uploadRefusedCode, shape.typ))
	}
}

// notesText is the Markdown the upload replaces the notes document with, a paragraph of its own
// before what the upload adds.
func (w *rollWriter) notesText(at string) string {
	return "Notes " + at + ".\n"
}

// ordinary writes through w's process, through the same paths, a paragraph-only block of each
// type and edits of them, and requires each taken.
func (w *rollWriter) ordinary(t *testing.T) {
	t.Helper()
	build := w.b.buildName(w.p)
	s := w.suffix
	for i, shape := range writerShapes() {
		at := s + "-p" + strconv.Itoa(i)
		expectTaken(t, build+": the edits route's insert of the paragraph-only twin of "+shape.name,
			w.edit(t, map[string]any{"op": "insert", "after": "end", "markdown": shape.plain(at)}), http.StatusOK)
		expectTaken(t, build+": the edits route's insert of a paragraph into the block of "+shape.name,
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

// answeredReadingWrites tries, through w's process, to put a list into the reading the answered
// ask of each asked shape holds in the spec (answeredRollWriters), and requires each refused: the
// edits route's insert of a reading holding a list into the ask and of a list into the reading,
// its move of the seed's list into the reading, an upload of the spec in which the reading holds
// a list, and last the replace of the reading's words with a list, which would leave the others
// no words to aim at if a build took it. The same paths then write paragraphs alone, and each is
// taken: a paragraph-only reading into the ask, a paragraph into the reading, the move of the
// seed's paragraph into it, a replace of its words, and an upload of the spec that adds a
// paragraph to it. Each case reports and lets the next run, so a build that takes one write fails
// every case it takes. No import reaches such a reading: a new document's ask is one no person has
// answered.
func (w *rollWriter) answeredReadingWrites(t *testing.T) {
	t.Helper()
	build := w.b.buildName(w.p)
	s := w.suffix
	for i, shape := range w.shapes {
		if !shape.asked {
			continue
		}
		ask, reading, words := "block:q"+s, "block:"+shape.into(s), askedReadingWords(s)
		at := s + "-a" + strconv.Itoa(i)
		expectRefused(t, build+": the edits route's insert of a reading holding a list into the answered ask of "+shape.name,
			w.edit(t, map[string]any{"op": "insert", "into": ask, "markdown": askedReading(at, shape.listed(at))}), w.shapeRefused(t, editRefusedCode, shape.typ))
		expectRefused(t, build+": the edits route's insert of a list into the reading of "+shape.name,
			w.edit(t, map[string]any{"op": "insert", "into": reading, "markdown": shape.listed(at)}), w.shapeRefused(t, editRefusedCode, shape.typ))
		if list, ok := w.blockID(t, "bullet_list", movedItem(s)); ok {
			expectRefused(t, build+": the edits route's move of a list into the reading of "+shape.name,
				w.edit(t, map[string]any{"op": "move", "block": list, "after": words}), fitRefused)
		}
		if spec, ok := w.specWith(t, words+"\n", words+"\n\n"+shape.listed(at)); ok {
			answer, _ := w.upload(t, "spec.md", spec)
			expectRefused(t, build+": the upload of the spec in which the reading of "+shape.name+" holds a list", answer, w.shapeRefused(t, uploadRefusedCode, shape.typ))
		}
		expectRefused(t, build+": the edits route's replace of the words of the reading of "+shape.name+" with a list",
			w.edit(t, map[string]any{"op": "replace", "find": words, "with": shape.listed(at)}), replaceRefused(shape.typ))

		plain := s + "-ap" + strconv.Itoa(i)
		added := "Another paragraph " + plain + "."
		expectTaken(t, build+": the edits route's insert of a paragraph-only reading into the answered ask of "+shape.name,
			w.edit(t, map[string]any{"op": "insert", "into": ask, "markdown": askedReading(plain, "")}), http.StatusOK)
		expectTaken(t, build+": the edits route's insert of a paragraph into the reading of "+shape.name,
			w.edit(t, map[string]any{"op": "insert", "into": reading, "markdown": added + "\n"}), http.StatusOK)
		if paragraph, ok := w.blockID(t, "paragraph", readingParagraph(s)); ok {
			expectTaken(t, build+": the edits route's move of a paragraph into the reading of "+shape.name,
				w.edit(t, map[string]any{"op": "move", "block": paragraph, "after": words}), http.StatusOK)
		}
		expectTaken(t, build+": the edits route's replace of the words of the reading of "+shape.name,
			w.edit(t, map[string]any{"op": "replace", "find": words, "with": "Replaced reading words " + s + "."}), http.StatusOK)
		if spec, ok := w.specWith(t, added+"\n", added+"\n\nUploaded paragraph "+plain+".\n"); ok {
			answer, _ := w.upload(t, "spec.md", spec)
			expectTaken(t, build+": the upload of the spec that adds a paragraph to the reading of "+shape.name, answer, http.StatusCreated)
		}
	}
}

// specWith is the spec as w's process serves it (documentText) with its one old replaced by with,
// and false, reported, where the spec does not hold old once.
func (w *rollWriter) specWith(t *testing.T, old, with string) (string, bool) {
	t.Helper()
	text := w.p.documentText(t, w.id)
	if held := strings.Count(text, old); held != 1 {
		t.Errorf("the spec %s serves holds %q %d times, want once: %q", w.b.buildName(w.p), old, held, text)
		return "", false
	}
	return strings.Replace(text, old, with, 1), true
}

// ───── a page of each build ──────────────────────────────────────────────────

// rollPage dials the document on p as a page presenting page, and returns once the room has
// granted its token read-write and sent it the document.
func rollPage(t *testing.T, p *dispatchProcess, id string, page schemaNumbers) *docstest.Peer {
	t.Helper()
	url := fmt.Sprintf("ws://127.0.0.1:%d/ws/doc/%s?schema_version=%d&schema_creatable=%d", p.port, id, page.version, page.creatable)
	peer := docstest.Dial(t, url, asUser(dispatchTestLogin), id, crdt.New())
	scope, err := peer.AwaitAuthentication(t, strconv.Itoa(page.version))
	if err != nil {
		t.Fatalf("authenticate a page at %d/%d: %v\n%s", page.version, page.creatable, err, p.Output.String())
	}
	if scope != "read-write" {
		t.Fatalf("the room admitted a page at %d/%d %q, want read-write: the page of the build itself", page.version, page.creatable, scope)
	}
	testwait.Receive(t, "the room to send the page the document", peer.Answers)
	return peer
}

// elementWithID is the element of doc's tree whose block id is id.
func elementWithID(t *testing.T, doc *crdt.Doc, id string) *crdt.YXmlElement {
	t.Helper()
	var find func(*crdt.YXmlFragment) *crdt.YXmlElement
	find = func(parent *crdt.YXmlFragment) *crdt.YXmlElement {
		for _, child := range parent.Children() {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				continue
			}
			if value, held := element.GetAttribute(pmdoc.BlockIDAttr); held && value == id {
				return element
			}
			if found := find(&element.YXmlFragment); found != nil {
				return found
			}
		}
		return nil
	}
	element := find(doc.GetXmlFragment("prosemirror"))
	if element == nil {
		t.Fatalf("the document holds no block %s: %s", id, doc.GetXmlFragment("prosemirror").ToXML())
	}
	return element
}

// widenOverSocket is the update a page writes, as client, over state to put shape's content into
// its block of the document whose suffix is s: a bullet list of one item, or a heading for a
// check, inside the block; a plan task holding only a list at the document's end.
func widenOverSocket(t *testing.T, state []byte, client crdt.ClientID, shape rollShape, s string) []byte {
	t.Helper()
	doc := checkedPageCopy(t, state, client)
	fragment := doc.GetXmlFragment("prosemirror")
	words := "listed-socket" + s
	textIn := func(txn *crdt.Transaction, element *crdt.YXmlElement) {
		text := crdt.NewYXmlText()
		element.InsertText(txn, 0, text)
		text.Insert(txn, 0, words, nil)
	}
	listIn := func(txn *crdt.Transaction, holder *crdt.YXmlElement, at int) {
		list := crdt.NewYXmlElement("bullet_list")
		holder.InsertElement(txn, at, list)
		item := crdt.NewYXmlElement("list_item")
		list.InsertElement(txn, 0, item)
		paragraph := crdt.NewYXmlElement("paragraph")
		item.InsertElement(txn, 0, paragraph)
		textIn(txn, paragraph)
	}
	if shape.socketTopLevel {
		return docspeer.Transact(doc, func(txn *crdt.Transaction) {
			task := crdt.NewYXmlElement("plan_task")
			fragment.InsertElement(txn, fragment.Len(), task)
			task.SetAttributeValue(txn, pmdoc.BlockIDAttr, "t-socket"+s)
			listIn(txn, task, 0)
		})
	}
	holder := elementWithID(t, doc, shape.socketHolder+s)
	return docspeer.Transact(doc, func(txn *crdt.Transaction) {
		if shape.socketHeadingIn {
			heading := crdt.NewYXmlElement("heading")
			holder.InsertElement(txn, holder.Len(), heading)
			heading.SetAttributeValue(txn, "level", float64(2))
			textIn(txn, heading)
			return
		}
		listIn(txn, holder, holder.Len())
	})
}

// pageNumbers is the schema numbers each build's process registered, by process: what that build's
// own page presents. It waits for both processes of the pair to be registered.
func pageNumbers(t *testing.T, b *twoBuilds) map[*dispatchProcess]schemaNumbers {
	t.Helper()
	live := testwait.Until(t, "both processes of the roll to register", func() ([]processes.Process, bool) {
		live, err := processes.Live(context.Background(), b.database.Pool)
		if err != nil {
			t.Fatalf("read the live processes: %v", err)
		}
		return live, len(live) == 2
	})
	numbers := map[*dispatchProcess]schemaNumbers{}
	for _, process := range live {
		p := b.current()
		if process.Commit == b.build.commit {
			p = b.previous()
		}
		numbers[p] = schemaNumbers{version: process.SchemaVersion, creatable: process.SchemaCreatable}
		t.Logf("the %s registered schema %d, creatable %d", b.buildName(p), process.SchemaVersion, process.SchemaCreatable)
	}
	if len(numbers) != 2 {
		t.Fatalf("the registry %+v does not hold one process of the previous build's commit %s and one of another", live, b.build.commit)
	}
	return numbers
}

// holdsApplyCheck is whether commit holds applyCheckMerge, read from this checkout's history.
func holdsApplyCheck(t *testing.T, commit string) bool {
	t.Helper()
	cmd := exec.Command("git", "merge-base", "--is-ancestor", applyCheckMerge, commit)
	cmd.Dir = testcheckout.Dir(t)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false
	default:
		t.Fatalf("read whether %s holds %s: git merge-base --is-ancestor: %v: %s", commit, applyCheckMerge, err, output)
		return false
	}
}

// socketWrites has a page of p's own build put each of w's shapes into its block of w's spec, each
// frame on a socket of its own, and requires the room to refuse it: the room's close frame 4413,
// one refusal line of that process naming the frame's client, and nothing of the frame stored.
// Pages then make a paragraph-only requirement, check and plan task at the document's level and a
// paragraph-only reading in the seed's decision, and add a paragraph to a paragraph-only
// requirement, and the room stores each frame and answers a sync step 1 the page sends after it,
// the page's socket still open.
func socketWrites(t *testing.T, w *rollWriter, page schemaNumbers) {
	t.Helper()
	build := w.b.buildName(w.p)
	for i, shape := range w.shapes {
		client := crdt.ClientID(73100 + 10*w.index + i)
		peer := rollPage(t, w.p, w.id, page)
		state := crdt.EncodeStateAsUpdateV1(peer.Doc, nil)
		update := widenOverSocket(t, state, client, shape, w.suffix)
		t.Logf("%s: a page sends %s (%d bytes): %x", build, shape.name, len(update), update)
		if err := peer.Write(ygsync.EncodeUpdate(update)); err != nil {
			t.Fatalf("send the update: %v", err)
		}
		closed := testwait.Until(t, build+" to store the page's update or close the page", func() (bool, bool) {
			select {
			case <-peer.Ended:
				return true, true
			default:
			}
			return false, checkedPageStoredHolds(t, w.b.database, w.id, client)
		})
		if !closed {
			t.Errorf("%s stored a page's update that puts %s into a document that holds none", build, shape.name)
			continue
		}
		frame := peer.CloseFrame()
		if frame != contracts.DocumentTooLargeCloseCode {
			t.Errorf("%s closed the page that sent %s with close frame %d, want %d: %s", build, shape.name, frame, contracts.DocumentTooLargeCloseCode, peer.Ending())
		}
		// The process writes its refusal line before it closes the socket, and the test reads the
		// process's output as it comes.
		refusals := testwait.Until(t, build+" to log its refusal of the page's update", func() ([]string, bool) {
			lines := w.p.logLines(checkedPageImmediateLog, "room="+w.id, fmt.Sprintf("client=%d ", client))
			return lines, len(lines) > 0
		})
		if len(refusals) != 1 {
			t.Errorf("%s logged %d refusals naming the client %d of the page that sent %s, want one: %q", build, len(refusals), client, shape.name, refusals)
		} else {
			t.Logf("%s: a page that sends %s: close frame %d, refusal %s", build, shape.name, frame, refusals[0])
		}
		if checkedPageStoredHolds(t, w.b.database, w.id, client) {
			t.Errorf("%s stored a part of the refused update that puts %s into the document", build, shape.name)
		}
	}
	paragraphIn := func(txn *crdt.Transaction, holder *crdt.YXmlElement, words string) {
		paragraph := crdt.NewYXmlElement("paragraph")
		holder.InsertElement(txn, holder.Len(), paragraph)
		text := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, text)
		text.Insert(txn, 0, words, nil)
	}
	// made makes a paragraph-only block of type typ whose id is id, put in its place by place.
	made := func(typ, id string, place func(*crdt.Transaction, *crdt.YXmlElement)) func(*crdt.Transaction) {
		return func(txn *crdt.Transaction) {
			block := crdt.NewYXmlElement(typ)
			place(txn, block)
			block.SetAttributeValue(txn, pmdoc.BlockIDAttr, id+w.suffix)
			paragraphIn(txn, block, "A paragraph-only "+typ+" a page made "+w.suffix+".")
		}
	}
	atTheEnd := func(typ, id string) func(*crdt.Doc) func(*crdt.Transaction) {
		return func(doc *crdt.Doc) func(*crdt.Transaction) {
			fragment := doc.GetXmlFragment("prosemirror")
			return made(typ, id, func(txn *crdt.Transaction, block *crdt.YXmlElement) {
				fragment.InsertElement(txn, fragment.Len(), block)
			})
		}
	}
	// Each write reads the elements it writes into before its transaction, which holds the
	// document's lock that GetXmlFragment takes, and answers what the transaction writes.
	for i, write := range []struct {
		what  string
		write func(*crdt.Doc) func(*crdt.Transaction)
	}{
		{"makes a paragraph-only requirement", atTheEnd("requirement", "rn")},
		{"makes a paragraph-only check", atTheEnd("check", "cn")},
		{"makes a paragraph-only plan task", atTheEnd("plan_task", "tn")},
		{"makes a paragraph-only reading in a decision", func(doc *crdt.Doc) func(*crdt.Transaction) {
			decision := elementWithID(t, doc, "d"+w.suffix)
			return made("reading", "gn", func(txn *crdt.Transaction, block *crdt.YXmlElement) {
				decision.InsertElement(txn, decision.Len(), block)
			})
		}},
		{"adds a paragraph to a paragraph-only requirement", func(doc *crdt.Doc) func(*crdt.Transaction) {
			requirement := elementWithID(t, doc, "r"+w.suffix)
			return func(txn *crdt.Transaction) { paragraphIn(txn, requirement, "A paragraph a page added "+w.suffix+".") }
		}},
	} {
		peer := rollPage(t, w.p, w.id, page)
		client := crdt.ClientID(73160 + 10*w.index + i)
		doc := checkedPageCopy(t, crdt.EncodeStateAsUpdateV1(peer.Doc, nil), client)
		update := docspeer.Transact(doc, write.write(doc))
		if err := peer.Write(ygsync.EncodeUpdate(update)); err != nil {
			t.Fatalf("send the update: %v", err)
		}
		stored := testwait.Until(t, build+" to store the page's write or close the page", func() (bool, bool) {
			select {
			case <-peer.Ended:
				return false, true
			default:
			}
			held := checkedPageStoredHolds(t, w.b.database, w.id, client)
			return held, held
		})
		if !stored {
			t.Errorf("%s closed the page that %s: %s", build, write.what, peer.Ending())
			continue
		}
		// The room reads a page's frames in order, so its answer to a sync step 1 sent after the
		// write, with the socket still open, says the write closed nothing.
		if err := peer.AskForDocument(); err != nil {
			t.Fatalf("ask for the document after the write: %v", err)
		}
		open := testwait.Until(t, build+" to answer the page's sync step 1 or close the page", func() (bool, bool) {
			select {
			case <-peer.Ended:
				return false, true
			default:
			}
			select {
			case <-peer.Answers:
				return true, true
			default:
				return false, false
			}
		})
		if !open {
			t.Errorf("%s stored the write of the page that %s and then closed the page: %s", build, write.what, peer.Ending())
			continue
		}
		t.Logf("%s: a page that %s: stored, and its socket open", build, write.what)
		peer.Close()
	}
}

// ───── what persists ─────────────────────────────────────────────────────────

// widenedBlocks is each block of tree whose type is one of widenedTypes and whose children
// are not paragraphs alone, as type#id.
func widenedBlocks(tree *pmdoc.Node) []string {
	var found []string
	var walk func(*pmdoc.Node)
	walk = func(n *pmdoc.Node) {
		if slices.Contains(widenedTypes, n.Type) && slices.ContainsFunc(n.Children, func(child *pmdoc.Node) bool { return child.Type != "paragraph" }) {
			found = append(found, n.Type+"#"+n.ID())
		}
		for _, child := range n.Children {
			walk(child)
		}
	}
	walk(tree)
	return found
}

// expectNothingWidenedStored reports each of documents whose stored load holds a widened block, and
// each read floor the store holds for one: a floor is raised only by a write that introduced a
// content shape.
func expectNothingWidenedStored(t *testing.T, database *store.Store, documents []string) {
	t.Helper()
	for _, id := range documents {
		doc := checkedPageStored(t, database, id)
		tree, err := pmdoc.Read(doc.GetXmlFragment("prosemirror"))
		if err != nil {
			t.Errorf("the stored load of %s does not read: %v", id, err)
			continue
		}
		if widened := widenedBlocks(tree); len(widened) > 0 {
			t.Errorf("the stored load of %s holds %v, blocks whose children break their type's paragraph+", id, widened)
		}
	}
	var floors []string
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(array_agg(artifact_id::text || '@' || read_version), '{}') from document_read_floors where artifact_id = any($1::uuid[])`,
		documents).Scan(&floors); err != nil {
		t.Fatalf("read the documents' read floors: %v", err)
	}
	if len(floors) > 0 {
		t.Errorf("the store holds read floors %v for the row's documents: a write introduced a content shape", floors)
	}
}

// ───── the rows ──────────────────────────────────────────────────────────────

// A process of the previous build and a process of this build on one database: through each, on a
// document that holds no content shape, a page of its own build, the edits route's inserts,
// anchored insert, retype, move and replace, an accepted suggestion, an upload and an import try
// to add a list to a requirement, a heading to a check, a list-only plan task, and a list in a
// reading under a decision (writerShapes), and every one is refused; a paragraph-only block of
// each type is created and edited through the same paths on both. The same document holds a
// reading in an ask a person answered, which a process of the previous build made before the
// row's processes started (answeredRollWriters), and a page, the edits route's inserts, replace
// and move, and an upload of the document try to put a list into it through each build, and every
// one is refused, while the same writes of paragraphs are taken (answeredReadingWrites). No
// document stores a widened block or a read floor; and each build registers the schema_creatable of
// its own manifest, below the content shape's since: neither build creates the content shape. A
// previous build without the page apply check stores a page's list, so its page's writes are
// skipped, naming it.
func TestNoBuildOfTheRollStoresTheWidenedShape(t *testing.T) {
	t.Parallel()
	requireRollShapesRead(t)
	b := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	writers := answeredRollWriters(t, b, 2)
	b.startPrevious(t, checkedPageSettleEnv)
	b.startCurrent(t, checkedPageSettleEnv)
	numbers := pageNumbers(t, b)
	// creatable is R of each process's own build: a previous build reads it from the manifest it
	// was built with, which may create fewer elements than this build's.
	creatable := map[*dispatchProcess]int{
		b.previous(): readManifest(t, b.build.path("pmdoc", "schema", "blocks.json")).creatable(),
		b.current():  pmdoc.SchemaCreatable(),
	}
	content, declared := pmdoc.Element{Kind: pmdoc.ContentElement, Block: "requirement", Name: string(pmdoc.BlockContentBlocks)}.ContentVersions()
	if !declared {
		t.Fatal("this build's manifest declares no content_versions entry block+ on requirement")
	}
	for p, registered := range numbers {
		if registered.creatable != creatable[p] || registered.creatable >= content.Since {
			t.Errorf("the %s registered schema_creatable %d, want %d, its own build's, below %d: neither build creates the content shape", b.buildName(p), registered.creatable, creatable[p], content.Since)
		}
	}
	checked := holdsApplyCheck(t, b.build.commit)
	var documents []string
	for i, p := range []*dispatchProcess{b.previous(), b.current()} {
		w := writers[i]
		w.p = p
		t.Run(b.buildName(p), func(t *testing.T) {
			t.Run("socket", func(t *testing.T) {
				if p == b.previous() && !checked {
					t.Skipf("the %s's commit does not hold %s, the page apply check, so its page's list would be stored", b.previousName(), applyCheckMerge)
				}
				socketWrites(t, w, numbers[p])
			})
			w.widenedEdits(t)
			w.ordinary(t)
			w.widenedUploads(t)
			w.answeredReadingWrites(t)
			documents = append(documents, w.documents...)
		})
	}
	expectNothingWidenedStored(t, b.database, documents)
}

// The processes of this build roll back to the previous build: after the ordinary writes of
// TestNoBuildOfTheRollStoresTheWidenedShape through both builds, this build's process stops, and a
// process of the previous build boots alone over the store this build migrated. It serves every
// document byte for byte as the previous build served it before, which is also what this build
// served, and still refuses a list in a requirement.
func TestTheReaderProcessesRollBackToMainWithOrdinaryDocumentsUnchanged(t *testing.T) {
	t.Parallel()
	b := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	b.startPrevious(t, checkedPageSettleEnv)
	b.startCurrent(t, checkedPageSettleEnv)
	var writers []*rollWriter
	for i, p := range []*dispatchProcess{b.previous(), b.current()} {
		w := newRollWriter(t, b, p, i, writerShapes())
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

// elementNumbers is the since and creatable_since schema gives the typed block typ, or its
// attribute where attribute is not empty, and whether schema declares it.
func elementNumbers(schema pmdoc.BlockSchema, typ, attribute string) (pmdoc.BlockElementVersions, bool) {
	index := slices.IndexFunc(schema.Types, func(declared pmdoc.BlockTypeSchema) bool { return declared.Name == typ })
	if index < 0 {
		return pmdoc.BlockElementVersions{}, false
	}
	if attribute == "" {
		return pmdoc.BlockElementVersions{Since: schema.Types[index].Since, CreatableSince: schema.Types[index].CreatableSince}, true
	}
	declared, ok := schema.Types[index].Attributes.Lookup(attribute)
	return pmdoc.BlockElementVersions{Since: declared.Since, CreatableSince: declared.CreatableSince}, ok
}

// The store migration of the four types' content_versions entries runs through this build's
// runner: a database a build of the release before migrates first (DISPATCH_RELEASE_BEFORE_BUILD,
// else the previous build) stands at that release's migrations, this build boots on it and its
// runner applies the pending ones, schema_migrations before and after and the runner's lines
// recorded. The block schema it serves is at this build's version, E is one above main's, the
// version of the previous build's blocks.json, and the first build's store stands at main's
// version or below it, since the rollout migrates the store of a release at or before main. The
// four types hold content paragraph+ and content_versions {"block+":{"since":E,"creatable_since":
// null}}, and plan_role, check's ci_repo and branches and plan_task's size and issue are served at
// the numbers main gives them, created at main's version. Then a process of the previous build
// boots on the same database, serves a document of each type and refuses a list in a
// requirement. The row skips, naming it, where the build that migrated the database first applied
// this release's migration already, as in a pairing whose previous build is this build.
func TestTheContentVersionsMigrationThroughTheRunnerServesTheCapabilityOff(t *testing.T) {
	t.Parallel()
	previous := openPreviousBuild(t)
	first, set := openReleaseBeforeBuild(t)
	if !set {
		first = previous
	}
	t.Logf("the build that migrates the database first: %s (commit %s); the previous build: %s (commit %s)", first.dir, first.commit, previous.dir, previous.commit)
	database := migratedDatabase(t, "content versions migrated first by "+first.dir, func(url string) {
		migrateInOrder(t, url, first.executable())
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
	if _, held := after[contentVersionsMigration]; !held {
		t.Errorf("this build's runner did not apply migration %d", contentVersionsMigration)
	}

	t.Run("the runner serves the capability off", func(t *testing.T) {
		var served struct {
			Version int               `json:"version"`
			Types   []servedBlockType `json:"types"`
		}
		raw := booted.call(t, http.MethodGet, "/api/v2/block-schema", "", http.StatusOK)
		if err := json.Unmarshal(raw, &served); err != nil {
			t.Fatalf("decode the served block schema: %v: %.300s", err, raw)
		}
		var schema pmdoc.BlockSchema
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("decode the served block schema's elements: %v: %.300s", err, raw)
		}
		t.Logf("this build serves block schema version %d", served.Version)
		if served.Version != pmdoc.BuiltSchemaVersion() {
			t.Errorf("this build serves block schema version %d, want its own, %d", served.Version, pmdoc.BuiltSchemaVersion())
		}
		for _, typ := range widenedTypes {
			entry, declared := pmdoc.Element{Kind: pmdoc.ContentElement, Block: typ, Name: string(pmdoc.BlockContentBlocks)}.ContentVersions()
			if !declared {
				t.Fatalf("this build's manifest declares no content_versions entry block+ on %s", typ)
			}
			if entry.Since != mainSchema.Version+1 {
				t.Errorf("this build reads %s's block+ from %d, want %d, one above main's version %d", typ, entry.Since, mainSchema.Version+1, mainSchema.Version)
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
			want := fmt.Sprintf(`{"block+":{"creatable_since":null,"since":%d}}`, entry.Since)
			gotEntry, err := json.Marshal(got.ContentVersions)
			if err != nil {
				t.Fatal(err)
			}
			if string(gotEntry) != want {
				t.Errorf("the served %s has content_versions %s, want %s", typ, gotEntry, want)
			}
		}
		declaredByMain := mainSchema.declared()
		for _, element := range []struct{ typ, attribute string }{
			{"plan_role", ""}, {"check", "ci_repo"}, {"check", "branches"}, {"plan_task", "size"}, {"plan_task", "issue"},
		} {
			name := element.typ
			if element.attribute != "" {
				name += "." + element.attribute
			}
			numbers, held := declaredByMain[name]
			since, creatableSince := numbers.numbers()
			if !held || !mainSchema.creates(numbers) {
				t.Errorf("main declares %s (declared %t) at since %d, creatable_since %d, want it created at its version %d", name, held, since, creatableSince, mainSchema.Version)
				continue
			}
			want := pmdoc.BlockElementVersions{Since: since, CreatableSince: creatableSince}
			if now, declared := elementNumbers(schema, element.typ, element.attribute); !declared || now != want {
				t.Errorf("this build serves %s at %+v (declared %t), want main's numbers, %+v", name, now, declared, want)
			}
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
}
