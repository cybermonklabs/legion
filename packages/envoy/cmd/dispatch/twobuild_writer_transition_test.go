//go:build twobuild

// The crossing of a writer change between two builds: documents whose list item opens with an
// empty paragraph before a paragraph of words, seeded through the room and then written, read and
// written again through every write route of each build while a release rolls (both builds
// serve) and across a cutover and a rollback (one build serves). The witness changes no product
// code and chooses no release route: it reports, cell by cell, what each build stores and serves.
//
// Each cell is held to its input's authored tree (testdata/twobuild-writer-transition.json, or the
// file DISPATCH_WRITER_TRANSITION_INPUTS names), never to a tree read from a build's own writing,
// and empty paragraphs are compared, so that the loss the change fixes is a failing cell wherever
// a build still makes it. The authored trees are read through the room's own encoding with
// pmdoc.Read, since pmdoc decodes ProseMirror JSON only in its own tests.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ───── the input file ───────────────────────────────────────────────────────

type writerTransitionFile struct {
	ChangeMarker string                      `json:"change_marker"`
	Admitted     []writerTransitionAdmission `json:"admitted"`
	Inputs       []writerTransitionInput     `json:"inputs"`
}

type writerTransitionAdmission struct {
	Input   string `json:"input"`
	Mode    string `json:"mode"`
	Route   string `json:"route"`
	Read    string `json:"read"`
	Build   string `json:"build"`
	Outcome string `json:"outcome"`
}

type writerTransitionWritings struct {
	Live     *string `json:"live"`
	Headless *string `json:"headless"`
}

type writerTransitionInput struct {
	Name             string                              `json:"name"`
	Seed             json.RawMessage                     `json:"seed"`
	Expected         json.RawMessage                     `json:"expected"`
	Allowed          []json.RawMessage                   `json:"allowed"`
	Delete           []int                               `json:"delete"`
	Deleted          json.RawMessage                     `json:"deleted"`
	RoomExpected     json.RawMessage                     `json:"room_expected"`
	RoomDeleted      json.RawMessage                     `json:"room_deleted"`
	Approve          bool                                `json:"approve"`
	PreviousWritings map[string]writerTransitionWritings `json:"previous_writings"`
	CurrentWritings  map[string]writerTransitionWritings `json:"current_writings"`

	seed, expected, roomExpected, deleted, roomDeleted *pmdoc.Node
	allowed                                            []*pmdoc.Node
}

// writerTransitionNode is ProseMirror's JSON form of a node.
type writerTransitionNode struct {
	Type    string                 `json:"type"`
	Attrs   map[string]any         `json:"attrs"`
	Content []writerTransitionNode `json:"content"`
	Text    string                 `json:"text"`
	Marks   []struct {
		Type  string         `json:"type"`
		Attrs map[string]any `json:"attrs"`
	} `json:"marks"`
}

// writerTransitionXML writes nodes into fragment as y-prosemirror writes a ProseMirror tree into
// the room: an element per node with each attribute that is not null, and one text node per run of
// text nodes, each run's marks as its formatting.
func writerTransitionXML(txn *crdt.Transaction, fragment *crdt.YXmlFragment, nodes []writerTransitionNode) {
	for index := 0; index < len(nodes); {
		if nodes[index].Type == "text" {
			var delta []crdt.Delta
			for ; index < len(nodes) && nodes[index].Type == "text"; index++ {
				var attributes crdt.Attributes
				for _, mark := range nodes[index].Marks {
					if attributes == nil {
						attributes = crdt.Attributes{}
					}
					markAttrs := mark.Attrs
					if markAttrs == nil {
						markAttrs = map[string]any{}
					}
					attributes[mark.Type] = markAttrs
				}
				delta = append(delta, crdt.Delta{Op: crdt.DeltaOpInsert, Insert: nodes[index].Text, Attributes: attributes})
			}
			text := crdt.NewYXmlText()
			text.ApplyDelta(txn, delta)
			fragment.InsertText(txn, fragment.Len(), text)
			continue
		}
		node := nodes[index]
		element := crdt.NewYXmlElement(node.Type)
		for name, value := range node.Attrs {
			if value != nil {
				element.SetAttributeValue(txn, name, value)
			}
		}
		writerTransitionXML(txn, &element.YXmlFragment, node.Content)
		fragment.InsertElement(txn, fragment.Len(), element)
		index++
	}
}

// writerTransitionDecode reads a ProseMirror JSON document as the room would hold it.
func writerTransitionDecode(raw json.RawMessage) (*pmdoc.Node, error) {
	var node writerTransitionNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, err
	}
	if node.Type != "doc" {
		return nil, fmt.Errorf("the tree is a %q, not a doc", node.Type)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) { writerTransitionXML(txn, fragment, node.Content) }, nil)
	var tree *pmdoc.Node
	var err error
	doc.Transact(func(txn *crdt.Transaction) { tree, err = pmdoc.ReadInTransaction(txn, fragment) }, nil)
	return tree, err
}

func writerTransitionLoad(t *testing.T) writerTransitionFile {
	t.Helper()
	path := os.Getenv("DISPATCH_WRITER_TRANSITION_INPUTS")
	if path == "" {
		path = filepath.Join("testdata", "twobuild-writer-transition.json")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the witness's inputs: %v", err)
	}
	var file writerTransitionFile
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if file.ChangeMarker == "" || filepath.Base(file.ChangeMarker) != file.ChangeMarker {
		t.Fatalf("%s: change_marker %q must be the base name of a file of pmdoc/testdata/corpus", path, file.ChangeMarker)
	}
	if len(file.Inputs) == 0 {
		t.Fatalf("%s holds no input", path)
	}
	names := map[string]bool{}
	for index := range file.Inputs {
		input := &file.Inputs[index]
		if input.Name == "" || strings.Trim(input.Name, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" || names[input.Name] {
			t.Fatalf("%s: input name %q is empty, repeated or holds more than lower-case letters, digits and -", path, input.Name)
		}
		names[input.Name] = true
		decode := func(member string, raw json.RawMessage) *pmdoc.Node {
			tree, err := writerTransitionDecode(raw)
			if err != nil {
				t.Fatalf("%s: input %s: %s: %v", path, input.Name, member, err)
			}
			return tree
		}
		input.seed = decode("seed", input.Seed)
		input.expected = decode("expected", input.Expected)
		input.roomExpected = input.expected
		if len(input.RoomExpected) > 0 {
			input.roomExpected = decode("room_expected", input.RoomExpected)
		}
		for _, allowed := range input.Allowed {
			input.allowed = append(input.allowed, decode("allowed", allowed))
		}
		if len(input.Deleted) > 0 {
			if _, err := writerTransitionAt(input.seed, input.Delete); err != nil {
				t.Fatalf("%s: input %s: delete: %v", path, input.Name, err)
			}
			input.deleted = decode("deleted", input.Deleted)
			input.roomDeleted = input.deleted
			if len(input.RoomDeleted) > 0 {
				input.roomDeleted = decode("room_deleted", input.RoomDeleted)
			}
		} else if len(input.Delete) > 0 || len(input.RoomDeleted) > 0 {
			t.Fatalf("%s: input %s names delete or room_deleted without deleted", path, input.Name)
		}
		for commit := range input.PreviousWritings {
			if len(commit) != 40 {
				t.Fatalf("%s: input %s: previous_writings is keyed by %q, not a full commit", path, input.Name, commit)
			}
		}
	}
	for _, admitted := range file.Admitted {
		if !names[admitted.Input] || admitted.Mode == "" || admitted.Route == "" || admitted.Read == "" || (admitted.Build != "earlier" && admitted.Build != "current") || admitted.Outcome == "" {
			t.Fatalf("%s: admitted entry %+v names no input of the file, or leaves a member empty", path, admitted)
		}
	}
	return file
}

// ───── trees ────────────────────────────────────────────────────────────────

func writerTransitionAt(tree *pmdoc.Node, path []int) (*pmdoc.Node, error) {
	for _, index := range path {
		if index < 0 || index >= len(tree.Children) {
			return nil, fmt.Errorf("child %d of a %s with %d children (path %v)", index, tree.Type, len(tree.Children), path)
		}
		tree = tree.Children[index]
	}
	return tree, nil
}

func writerTransitionClone(tree *pmdoc.Node) *pmdoc.Node {
	cloned := *tree
	cloned.Children = make([]*pmdoc.Node, len(tree.Children))
	for index, child := range tree.Children {
		cloned.Children[index] = writerTransitionClone(child)
	}
	return &cloned
}

func writerTransitionParagraph(words string) *pmdoc.Node {
	raw, err := json.Marshal(map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": words}}}}})
	if err != nil {
		panic(err)
	}
	tree, err := writerTransitionDecode(raw)
	if err != nil {
		panic(err)
	}
	return tree.Children[0]
}

// writerTransitionWith is tree with before's blocks ahead of its own and after's behind them.
func writerTransitionWith(tree *pmdoc.Node, before, after []*pmdoc.Node) *pmdoc.Node {
	with := writerTransitionClone(tree)
	with.Children = slices.Concat(before, with.Children, after)
	return with
}

// writerTransitionDifference names the first place actual departs from expected, or answers "".
// It compares every child, an empty paragraph included, and each node's own attributes and marks
// with pmdoc's Equal, which leaves out block identity alone.
func writerTransitionDifference(expected, actual *pmdoc.Node) string {
	var walk func(want, got *pmdoc.Node, at string) string
	walk = func(want, got *pmdoc.Node, at string) string {
		at += "/" + want.Type
		if got.Type != want.Type {
			return fmt.Sprintf("%s holds a %s", at, got.Type)
		}
		if got.Text != want.Text {
			return fmt.Sprintf("%s holds the text %q, want %q", at, got.Text, want.Text)
		}
		if len(got.Children) != len(want.Children) {
			return fmt.Sprintf("%s holds %d children (%s), want %d (%s)", at, len(got.Children), writerTransitionKinds(got), len(want.Children), writerTransitionKinds(want))
		}
		wantNode, gotNode := *want, *got
		wantNode.Children, gotNode.Children = nil, nil
		if !wantNode.Equal(&gotNode) {
			return fmt.Sprintf("%s is %s, want %s", at, writerTransitionJSONOf(got), writerTransitionJSONOf(want))
		}
		for index := range want.Children {
			if difference := walk(want.Children[index], got.Children[index], at+"["+strconv.Itoa(index)+"]"); difference != "" {
				return difference
			}
		}
		return ""
	}
	if actual == nil {
		return "no tree"
	}
	return walk(expected, actual, "")
}

// writerTransitionJSONOf is node's subtree as JSON, or why pmdoc will not encode it.
func writerTransitionJSONOf(node *pmdoc.Node) string {
	encoded, err := node.JSON()
	if err != nil {
		return fmt.Sprintf("a %s pmdoc does not encode (%v)", node.Type, err)
	}
	return string(encoded)
}

func writerTransitionKinds(node *pmdoc.Node) string {
	kinds := make([]string, len(node.Children))
	for index, child := range node.Children {
		kinds[index] = child.Type
		if child.Type == "paragraph" && len(child.Children) == 0 {
			kinds[index] = "empty paragraph"
		}
	}
	return strings.Join(kinds, ", ")
}

// writerTransitionMatch answers "" where actual is one of trees, and otherwise its difference from
// the first, the authored tree; the others are the allowances the input names.
func writerTransitionMatch(trees []*pmdoc.Node, actual *pmdoc.Node) string {
	for _, tree := range trees[1:] {
		if writerTransitionDifference(tree, actual) == "" {
			return ""
		}
	}
	difference := writerTransitionDifference(trees[0], actual)
	if difference != "" && actual != nil {
		if rendered, err := pmdoc.Render(actual); err == nil {
			difference += fmt.Sprintf("; the tree read writes as %q", rendered)
		}
	}
	return difference
}

// writerTransitionWant is what a document's reads must give: markdown for the saved version, the
// live text and the blocks, room for the room's tree, and version for the saved version while a
// room edit has made none.
type writerTransitionWant struct {
	markdown, room, version []*pmdoc.Node
}

// writerTransitionWritten is the want of a document whose input blocks the operation wrote, with
// before's and after's blocks beside them.
func writerTransitionWritten(input *writerTransitionInput, before, after []*pmdoc.Node) writerTransitionWant {
	var trees []*pmdoc.Node
	for _, tree := range append([]*pmdoc.Node{input.expected}, input.allowed...) {
		trees = append(trees, writerTransitionWith(tree, before, after))
	}
	return writerTransitionWant{markdown: trees, room: trees}
}

// writerTransitionUntouched is the want of a document whose input blocks no route wrote: a room
// update, an edit of another block, or a write the build answered as unchanged, none of which
// settles the room's list attributes.
func writerTransitionUntouched(input *writerTransitionInput, after []*pmdoc.Node) writerTransitionWant {
	want := writerTransitionWritten(input, nil, after)
	want.room = []*pmdoc.Node{writerTransitionWith(input.roomExpected, nil, after)}
	return want
}

// ───── cells ────────────────────────────────────────────────────────────────

type writerTransitionCell struct {
	phase, route, input, group, copy string
	mode, build, read                string
	outcome, detail, skip            string
	evidence                         bool
}

func (run *writerTransitionRun) add(doc *writerTransitionDocument, mode, build, read, outcome, detail string) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.cells = append(run.cells, writerTransitionCell{phase: doc.phase, route: doc.route, input: doc.input.Name,
		group: doc.group, copy: doc.copy, mode: mode, build: build, read: read, outcome: outcome, detail: detail})
}

func (run *writerTransitionRun) cell(cell writerTransitionCell) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.cells = append(run.cells, cell)
}

// report asserts every recorded cell in a subtest of its own, named
// <phase>/[cold-reads/]<route>/<input>/[previous-writings/]<copy>/<mode>-<build>-<read>, so that
// -run selects any cell and each fails on its own.
func (run *writerTransitionRun) report() {
	type node struct {
		name     string
		children []*node
		cells    []writerTransitionCell
	}
	root := &node{}
	child := func(parent *node, name string) *node {
		for _, existing := range parent.children {
			if existing.name == name {
				return existing
			}
		}
		created := &node{name: name}
		parent.children = append(parent.children, created)
		return created
	}
	for _, cell := range run.cells {
		at := child(root, cell.phase)
		if cell.mode == "cold" {
			at = child(at, "cold-reads")
		}
		at = child(child(at, cell.route), cell.input)
		if cell.group != "" {
			at = child(at, cell.group)
		}
		name := cell.copy
		if name == "" {
			name = "document"
		}
		at = child(at, name)
		at.cells = append(at.cells, cell)
	}
	var assert func(t *testing.T, at *node)
	assert = func(t *testing.T, at *node) {
		for _, below := range at.children {
			t.Run(below.name, func(t *testing.T) { assert(t, below) })
		}
		for _, cell := range at.cells {
			t.Run(cell.mode+"-"+cell.build+"-"+cell.read, func(t *testing.T) { run.judge(t, cell) })
		}
	}
	assert(run.t, root)
	run.t.Logf("writer transition timing: whole row %s, process stops and starts %s, cells %s; %d cells",
		time.Since(run.started).Round(time.Second), run.restarts.Round(time.Second), (time.Since(run.started) - run.restarts).Round(time.Second), len(run.cells))
}

func (run *writerTransitionRun) judge(t *testing.T, cell writerTransitionCell) {
	if cell.skip != "" {
		t.Skip(cell.skip)
	}
	label := fmt.Sprintf("input %s, mode %s, route %s, copy %s, build %s (%s), read %s", cell.input, cell.mode, cell.route, cell.copy, cell.build, run.buildName(cell.build), cell.read)
	if cell.detail != "" {
		t.Logf("%s: %s", label, cell.detail)
	}
	if cell.outcome == "" {
		return
	}
	if cell.evidence {
		t.Logf("%s, recorded as evidence: %s", label, cell.outcome)
		return
	}
	if !run.earlierCarries {
		for _, admitted := range run.file.Admitted {
			if admitted.Input == cell.input && admitted.Mode == cell.mode && admitted.Route == cell.route && admitted.Read == cell.read && admitted.Build == cell.build && admitted.Outcome == cell.outcome {
				t.Logf("%s, admitted: %s", label, cell.outcome)
				return
			}
		}
	}
	t.Errorf("%s: %s", label, cell.outcome)
}

// ───── the run ──────────────────────────────────────────────────────────────

type writerTransitionCopy struct {
	names       []string
	text, group string
	skip        string
}

type writerTransitionDocument struct {
	input                     *writerTransitionInput
	phase, route, group, copy string
	issue, id, name, writer   string
	want                      writerTransitionWant
	superseded                bool
}

type writerTransitionRun struct {
	t              *testing.T
	file           writerTransitionFile
	builds         *twoBuilds
	project, issue string
	phase          string
	pages          map[string]pageParameters
	earlierCarries bool
	copies         map[string][]writerTransitionCopy
	seeded         map[string]*writerTransitionDocument
	uploaded       map[string][]*writerTransitionDocument
	mu             sync.Mutex
	cells          []writerTransitionCell
	restarts       time.Duration
	started        time.Time
}

// writerTransitionSettleDelay is the rows' DISPATCH_TEST_SETTLE_DELAY: longer than a room edit's
// pending reads take, so that they read the document before its settlement writes a version.
const writerTransitionSettleDelay = 10 * time.Second

func writerTransitionEnv() map[string]string {
	env := referenceEnv()
	env["DISPATCH_TEST_SETTLE_DELAY"] = writerTransitionSettleDelay.String()
	return env
}

func writerTransitionNewRun(t *testing.T, file writerTransitionFile) *writerTransitionRun {
	started := time.Now()
	builds := newTwoBuilds(t)
	run := &writerTransitionRun{t: t, file: file, builds: builds, started: started, copies: map[string][]writerTransitionCopy{},
		seeded: map[string]*writerTransitionDocument{}, uploaded: map[string][]*writerTransitionDocument{}}
	sides := builds.documentSides(t)
	run.pages = map[string]pageParameters{"earlier": sides[0].page, "current": sides[1].page}
	switch _, err := os.Stat(builds.build.path("pmdoc", "testdata", "corpus", file.ChangeMarker)); {
	case err == nil:
		run.earlierCarries = true
	case !errors.Is(err, os.ErrNotExist):
		t.Fatalf("read %s in the earlier build's corpus: %v", file.ChangeMarker, err)
	}
	t.Logf("the earlier build %s %s the change (%s in its corpus)", builds.build.commit, map[bool]string{true: "carries", false: "lacks"}[run.earlierCarries], file.ChangeMarker)
	run.currentWritings()
	run.start("earlier")
	run.project = uniqueProjectKey(t, "WTR")
	builds.previous().createProject(t, run.project, "Writer transition")
	run.issue, _ = builds.previous().createIssueIn(t, run.project, "The writer transition's documents", "The documents of the writer transition.\n")
	return run
}

func (run *writerTransitionRun) buildName(build string) string {
	if build == "earlier" {
		return run.builds.previousName()
	}
	return run.builds.currentName()
}

func (run *writerTransitionRun) process(build string) *dispatchProcess {
	if build == "earlier" {
		return run.builds.previous()
	}
	return run.builds.current()
}

// currentWritings takes the current build's browser writings of each seed: an input's own
// current_writings at this checkout's commit, else the engine's serialize and serialize-headless
// answers of the current tree, asked with the seed's own compact JSON text. A missing answer fails
// the row, which still runs every cell that needs none.
func (run *writerTransitionRun) currentWritings() {
	commit := defectsCheckoutCommit(run.t)
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "dispatch", "pmdoc", "testdata", "engine-answers.json"))
	if err != nil {
		run.t.Fatalf("read the engine's answers: %v", err)
	}
	var rows []struct {
		Kind   string          `json:"kind"`
		Input  string          `json:"input"`
		Answer json.RawMessage `json:"answer"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		run.t.Fatalf("decode the engine's answers: %v", err)
	}
	answers := map[[2]string]json.RawMessage{}
	for _, row := range rows {
		if row.Kind == "serialize" || row.Kind == "serialize-headless" {
			answers[[2]string{row.Kind, row.Input}] = row.Answer
		}
	}
	for _, input := range run.file.Inputs {
		live, headless := input.CurrentWritings[commit].Live, input.CurrentWritings[commit].Headless
		if live == nil || headless == nil {
			var seed bytes.Buffer
			if err := json.Compact(&seed, input.Seed); err != nil {
				run.t.Fatal(err)
			}
			for _, kind := range []struct {
				name    string
				writing **string
			}{{"serialize", &live}, {"serialize-headless", &headless}} {
				answer, found := answers[[2]string{kind.name, seed.String()}]
				var text string
				if !found || json.Unmarshal(answer, &text) != nil {
					run.t.Errorf("input %s: the current tree's engine-answers.json holds no %s answer for the seed %s, and current_writings holds no entry for %s: the current build's browser copies of it are not submitted",
						input.Name, kind.name, seed.String(), commit)
					continue
				}
				*kind.writing = &text
			}
		}
		for _, writing := range []struct {
			name string
			text *string
		}{{"current-live", live}, {"current-headless", headless}} {
			if writing.text != nil {
				run.copies[input.Name] = append(run.copies[input.Name], writerTransitionCopy{names: []string{writing.name}, text: *writing.text})
			}
		}
	}
}

func (run *writerTransitionRun) start(build string) {
	started := time.Now()
	if build == "earlier" {
		run.builds.startPrevious(run.t, writerTransitionEnv())
	} else {
		run.builds.startCurrent(run.t, writerTransitionEnv())
	}
	run.restarts += time.Since(started)
}

// stop stops build as a deploy does and requires that it answers nothing afterwards.
func (run *writerTransitionRun) stop(build string) {
	started := time.Now()
	process := run.process(build)
	stop(run.t, process)
	client := http.Client{Timeout: 2 * time.Second}
	if response, err := client.Get(process.url("/healthz")); err == nil {
		response.Body.Close()
		run.t.Errorf("the %s still answers /healthz (%s) after it stopped", run.buildName(build), response.Status)
	}
	run.restarts += time.Since(started)
}

func writerTransitionBody(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// writerTransitionRequest is trySend with a bound, so a build that hangs fails one cell.
func writerTransitionRequest(process *dispatchProcess, method, path, body string, header http.Header) (httpAnswer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, process.url(path), strings.NewReader(body))
	if err != nil {
		return httpAnswer{}, err
	}
	request.Header = header.Clone()
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return httpAnswer{}, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return httpAnswer{status: response.StatusCode, header: response.Header, body: answer}, err
}

// write sends a write of doc to build and records its answer as the cell's response read.
func (run *writerTransitionRun) write(doc *writerTransitionDocument, build, method, path, body string, header http.Header) (httpAnswer, bool) {
	answer, err := writerTransitionRequest(run.process(build), method, path, body, header)
	switch {
	case err != nil:
		run.add(doc, "once", build, "response", "not observed: "+err.Error(), method+" "+path)
		return answer, false
	case answer.status < 200 || answer.status > 299:
		run.add(doc, "once", build, "response", "refused: "+answer.String(), method+" "+path+" "+body)
		return answer, false
	}
	run.add(doc, "once", build, "response", "", method+" "+path+" answered "+strconv.Itoa(answer.status))
	return answer, true
}

// writerTransitionT is the testing.TB docstest.Dial takes, whose Fatalf becomes a panic the
// dialler recovers, so a refused dial fails its cell as not observed rather than the row.
type writerTransitionT struct{ testing.TB }

func (t writerTransitionT) Fatalf(format string, args ...any) { panic(fmt.Sprintf(format, args...)) }
func (t writerTransitionT) Fatal(args ...any)                 { panic(fmt.Sprint(args...)) }

// dial opens doc's room on build as a page with page's parameters does, keeping retained as the
// page's own copy where it reconnects, and answers once the room has answered the dial's own ask.
func (run *writerTransitionRun) dial(build, id string, page pageParameters, retained *crdt.Doc) (editor *docstest.Peer, err error) {
	defer func() {
		if failed := recover(); failed != nil {
			editor, err = nil, fmt.Errorf("%v", failed)
		}
	}()
	if retained == nil {
		retained = crdt.New()
	}
	address := "ws://127.0.0.1:" + strconv.Itoa(run.process(build).port) + "/ws/doc/" + id + "?" + page.query.Encode()
	editor = docstest.Dial(writerTransitionT{run.t}, address, asUser(dispatchTestLogin), id, retained)
	if _, err := editor.Authenticate(page.token, 15*time.Second); err != nil {
		editor.Close()
		return nil, err
	}
	// The answer to the dial's own ask carries only what retained lacks, so it is awaited, not read.
	select {
	case <-editor.Answers:
	case <-editor.Ended:
		editor.Close()
		return nil, errors.New(editor.Ending())
	case <-time.After(15 * time.Second):
		editor.Close()
		return nil, errors.New("the room sent no answer to the page's open within 15s")
	}
	return editor, nil
}

func writerTransitionAnswer(editor *docstest.Peer) (*pmdoc.Node, error) {
	select {
	case answer := <-editor.Answers:
		doc, err := docspeer.AnswerDoc(answer)
		if err != nil {
			return nil, err
		}
		fragment := doc.GetXmlFragment("prosemirror")
		var tree *pmdoc.Node
		doc.Transact(func(txn *crdt.Transaction) { tree, err = pmdoc.ReadInTransaction(txn, fragment) }, nil)
		return tree, err
	case <-editor.Ended:
		return nil, errors.New(editor.Ending())
	case <-time.After(15 * time.Second):
		return nil, errors.New("the room sent no answer within 15s")
	}
}

// writerTransitionRoom asks the room for its document and reads the server's answer, never the
// asking page's own copy, which a send has already changed.
func writerTransitionRoom(editor *docstest.Peer) (*pmdoc.Node, error) {
	for drained := false; !drained; {
		select {
		case <-editor.Answers:
		default:
			drained = true
		}
	}
	if err := editor.AskForDocument(); err != nil {
		return nil, err
	}
	return writerTransitionAnswer(editor)
}

// writerTransitionEdit makes change on the page's copy of the tree and sends the room the update
// it makes, as a page's keystroke does.
func writerTransitionEdit(editor *docstest.Peer, change func(*pmdoc.Node) error) error {
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	var failed error
	_, err := editor.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			failed = err
			return
		}
		if failed = change(tree); failed != nil {
			return
		}
		pmdoc.EnsureBlockIDs(tree)
		failed = pmdoc.Update(txn, fragment, tree)
	})
	if failed != nil {
		return failed
	}
	return err
}

// seed makes a document on build and writes the input's seed into it through the room, as a
// page's first open with that build's page parameters sends it.
func (run *writerTransitionRun) seed(input *writerTransitionInput, build, route string, after []*pmdoc.Node) *writerTransitionDocument {
	doc := &writerTransitionDocument{input: input, phase: run.phase, route: route, issue: run.issue,
		name: route + "-" + input.Name + "-" + uuid.NewString()[:8] + ".md", writer: build, want: writerTransitionUntouched(input, after)}
	doc.id, _ = uploadVersionedDocument(run.t, run.process(build), run.issue, doc.name, "Seeding.\n")
	editor := openPageEditor(run.t, run.process(build), doc.id, run.pages[build], "Seeding.\n")
	// openPageEditor returns with the answer to one of its asks still on its way.
	if _, err := writerTransitionAnswer(editor); err != nil {
		run.t.Fatalf("seed %s: the room's answer to the page's open: %v", input.Name, err)
	}
	seed := writerTransitionWith(input.seed, nil, after)
	if err := writerTransitionEdit(editor, func(tree *pmdoc.Node) error { tree.Children = writerTransitionClone(seed).Children; return nil }); err != nil {
		run.t.Fatalf("seed %s: %v", input.Name, err)
	}
	if _, err := writerTransitionRoom(editor); err != nil {
		run.t.Fatalf("seed %s: the room's answer after the seed: %v", input.Name, err)
	}
	editor.Close()
	return doc
}

// settle waits until no document of docs owes a settlement, which a room edit owes once the
// settle delay has passed since it. A settled document's version then reads as the tree after its
// edit, so the version tree held while the edit had made none is dropped.
func (run *writerTransitionRun) settle(docs []*writerTransitionDocument) {
	deadline := time.Now().Add(writerTransitionSettleDelay + 2*time.Minute)
	for _, doc := range docs {
		for settlementOwed(run.t, run.builds.database, doc.id) {
			if time.Now().After(deadline) {
				run.add(doc, "once", doc.writer, "settlement", "not observed: the room edit's settlement never ran", "")
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		doc.want.version = nil
	}
}

func (run *writerTransitionRun) latestVersion(id string) (int, string, error) {
	var number int
	var markdown string
	err := run.builds.database.Pool.QueryRow(context.Background(),
		`select number, coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1`, id).Scan(&number, &markdown)
	return number, markdown, err
}

// writerTransitionBlocksTree is the document the blocks of a text read stand for: each block that
// no other block holds, read from its own range of the markdown.
func writerTransitionBlocksTree(markdown string, blocks []model.ArtifactBlock) (*pmdoc.Node, error) {
	sorted := slices.Clone(blocks)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].From != sorted[j].From {
			return sorted[i].From < sorted[j].From
		}
		return sorted[i].To > sorted[j].To
	})
	doc := &pmdoc.Node{Type: "doc"}
	end := -1
	for _, block := range sorted {
		// A block that starts inside the last block kept, or ends where it ends, is held by it: an
		// empty node at the end of a list item has an empty range at the end of its list's range.
		if block.From < end || block.To <= end {
			continue
		}
		if block.From < 0 || block.To > len(markdown) || block.To < block.From {
			return nil, fmt.Errorf("block %s's range %d..%d is outside the markdown's %d bytes", block.ID, block.From, block.To, len(markdown))
		}
		tree, err := pmdoc.Parse(markdown[block.From:block.To])
		if err != nil {
			return nil, fmt.Errorf("block %s (%s, %q): %w", block.ID, block.Type, markdown[block.From:block.To], err)
		}
		if len(tree.Children) != 1 || tree.Children[0].Type != block.Type {
			return nil, fmt.Errorf("block %s is a %s whose range %q reads as %s", block.ID, block.Type, markdown[block.From:block.To], writerTransitionKinds(tree))
		}
		doc.Children = append(doc.Children, tree.Children[0])
		end = block.To
	}
	return doc, nil
}

// read takes every read of doc on build in mode: the saved version's bytes (and, with versionJSON,
// the version's JSON without and with blocks), the live text, the blocks and the room's tree, each
// against its tree.
func (run *writerTransitionRun) read(doc *writerTransitionDocument, build, mode string, versionJSON bool) {
	process := run.process(build)
	number, stored, err := run.latestVersion(doc.id)
	if err != nil {
		run.add(doc, mode, build, "version", "not observed: "+err.Error(), "")
		return
	}
	version := doc.want.markdown
	if doc.want.version != nil {
		version = doc.want.version
	}
	versionPath := "/api/v1/artifacts/" + doc.id + "/versions/" + strconv.Itoa(number)
	reads := []struct {
		name, path   string
		object, list bool
		want         []*pmdoc.Node
	}{
		{"version", versionPath + "?download=true", false, false, version},
		{"live", "/api/v1/artifacts/" + doc.id + "/text", true, false, doc.want.markdown},
		{"blocks", "/api/v1/artifacts/" + doc.id + "/text?blocks=true", true, true, doc.want.markdown},
	}
	if versionJSON {
		reads = append(reads, struct {
			name, path   string
			object, list bool
			want         []*pmdoc.Node
		}{"version-json", versionPath, true, false, version}, struct {
			name, path   string
			object, list bool
			want         []*pmdoc.Node
		}{"version-json-blocks", versionPath + "?blocks=true", true, false, version})
	}
	for _, read := range reads {
		answer, err := writerTransitionRequest(process, http.MethodGet, read.path, "", asReaderOfAsks(dispatchTestLogin))
		if err != nil || answer.status != http.StatusOK {
			run.add(doc, mode, build, read.name, fmt.Sprintf("not observed: %v %s", err, answer), read.path)
			continue
		}
		markdown := string(answer.body)
		var body struct {
			Markdown string                `json:"markdown"`
			Blocks   []model.ArtifactBlock `json:"blocks"`
		}
		if read.object {
			if err := json.Unmarshal(answer.body, &body); err != nil {
				run.add(doc, mode, build, read.name, "not observed: "+err.Error(), string(answer.body))
				continue
			}
			markdown = body.Markdown
		}
		if read.name == "version" && markdown != stored {
			run.add(doc, mode, build, "version-bytes", fmt.Sprintf("served %q for version %d, which artifact_versions holds as %q", markdown, number, stored), "")
		}
		var tree *pmdoc.Node
		if read.list {
			tree, err = writerTransitionBlocksTree(markdown, body.Blocks)
		} else {
			tree, err = pmdoc.Parse(markdown)
		}
		if err != nil {
			run.add(doc, mode, build, read.name, "served a text that does not read: "+err.Error(), strconv.Quote(markdown))
			continue
		}
		run.add(doc, mode, build, read.name, writerTransitionMatch(read.want, tree), fmt.Sprintf("version %d, %q", number, markdown))
	}
	editor, err := run.dial(build, doc.id, run.pages[build], nil)
	if err != nil {
		run.add(doc, mode, build, "room", "not observed: "+err.Error(), "")
		return
	}
	defer editor.Close()
	tree, err := writerTransitionRoom(editor)
	if err != nil {
		run.add(doc, mode, build, "room", "not observed: "+err.Error(), "")
		return
	}
	run.add(doc, mode, build, "room", writerTransitionMatch(doc.want.room, tree), "")
}

// readAll takes each read of docs on each of builds, mode chosen by mode, beside one another.
func (run *writerTransitionRun) readAll(docs []*writerTransitionDocument, builds []string, mode func(doc *writerTransitionDocument, build string) string) {
	work := make(chan func())
	var done sync.WaitGroup
	for range 8 {
		done.Add(1)
		go func() {
			defer done.Done()
			for read := range work {
				read()
			}
		}()
	}
	for _, doc := range docs {
		if doc.superseded {
			continue
		}
		for _, build := range builds {
			work <- func() { run.read(doc, build, mode(doc, build), false) }
		}
	}
	close(work)
	done.Wait()
}

// served is the mode of a read on build of a document whose last write was doc.writer's.
func writerTransitionServed(doc *writerTransitionDocument, build string) string {
	if doc.writer == build {
		return "warm"
	}
	return "after-other"
}

// cold stops every build that serves and starts it again, since a room stays resident a minute
// after its last peer leaves, and takes each read of docs on each.
func (run *writerTransitionRun) cold(docs []*writerTransitionDocument, builds []string) {
	for _, build := range builds {
		run.stop(build)
	}
	for _, build := range builds {
		run.start(build)
	}
	started := time.Now()
	run.readAll(docs, builds, func(*writerTransitionDocument, string) string { return "cold" })
	run.t.Logf("writer transition: %s's cold reads of %d documents on %v took %s; the row has run %s", run.phase, len(docs), builds, time.Since(started).Round(time.Second), time.Since(run.started).Round(time.Second))
}

// ───── the copies ───────────────────────────────────────────────────────────

// capture reads a build's copies of a seeded document: its live text, its version download and
// its blocks' text.
func (run *writerTransitionRun) capture(doc *writerTransitionDocument, build string) {
	number, _, err := run.latestVersion(doc.id)
	if err != nil {
		run.t.Fatal(err)
	}
	for _, read := range []struct{ name, path string }{
		{build + "-live-text", "/api/v1/artifacts/" + doc.id + "/text"},
		{build + "-version-download", "/api/v1/artifacts/" + doc.id + "/versions/" + strconv.Itoa(number) + "?download=true"},
	} {
		answer, err := writerTransitionRequest(run.process(build), http.MethodGet, read.path, "", asReaderOfAsks(dispatchTestLogin))
		if err != nil || answer.status != http.StatusOK {
			run.add(doc, "once", build, read.name, fmt.Sprintf("not observed: %v %s", err, answer), "")
			continue
		}
		text := string(answer.body)
		if strings.HasSuffix(read.name, "live-text") {
			var body struct {
				Markdown string `json:"markdown"`
			}
			if err := json.Unmarshal(answer.body, &body); err != nil {
				run.add(doc, "once", build, read.name, "not observed: "+err.Error(), "")
				continue
			}
			text = body.Markdown
		}
		run.copies[doc.input.Name] = append(run.copies[doc.input.Name], writerTransitionCopy{names: []string{read.name}, text: text})
	}
}

// previousWritings adds the earlier build's browser copies of each seed: previous_writings at the
// earlier build's own commit, or the current build's writings where that commit is this
// checkout's (the same-source pairing). A copy no entry holds is a named skip of each cell that
// submits it.
func (run *writerTransitionRun) previousWritings() {
	commit := run.builds.build.commit
	sameSource := commit == defectsCheckoutCommit(run.t)
	for _, input := range run.file.Inputs {
		writing, found := input.PreviousWritings[commit]
		for _, pair := range []struct {
			name, current string
			text          *string
		}{{"previous-live", "current-live", writing.Live}, {"previous-headless", "current-headless", writing.Headless}} {
			copy := writerTransitionCopy{names: []string{pair.name}, group: "previous-writings"}
			switch {
			case found && pair.text != nil:
				copy.text = *pair.text
			case sameSource:
				for _, current := range run.copies[input.Name] {
					if slices.Contains(current.names, pair.current) {
						copy.text = current.text
					}
				}
			default:
				copy.skip = fmt.Sprintf("previous_writings holds no %s writing of %s at the earlier build's commit %s", strings.TrimPrefix(pair.name, "previous-"), input.Name, commit)
			}
			run.copies[input.Name] = append(run.copies[input.Name], copy)
		}
	}
}

// distinct is the input's copies with each text once, under every name it carries; a copy that
// stands in a previous-writings cell keeps its group.
func (run *writerTransitionRun) distinct(input *writerTransitionInput) []writerTransitionCopy {
	var out []writerTransitionCopy
	for _, copy := range run.copies[input.Name] {
		if copy.skip != "" {
			out = append(out, copy)
			continue
		}
		merged := false
		for index := range out {
			if out[index].skip == "" && out[index].text == copy.text {
				out[index].names = append(out[index].names, copy.names...)
				if copy.group != "" {
					out[index].group = copy.group
				}
				merged = true
			}
		}
		if !merged {
			out = append(out, writerTransitionCopy{names: slices.Clone(copy.names), text: copy.text, group: copy.group})
		}
	}
	return out
}

func (run *writerTransitionRun) copyText(input *writerTransitionInput, name string) (string, bool) {
	for _, copy := range run.copies[input.Name] {
		if slices.Contains(copy.names, name) && copy.skip == "" {
			return copy.text, true
		}
	}
	return "", false
}

// ───── the routes ───────────────────────────────────────────────────────────

var writerTransitionRoutes = []string{"whole-upload", "new-spec", "rebuild-with-text", "insert", "block-replace", "suggestion-accept", "inline-cli"}

func (run *writerTransitionRun) document(input *writerTransitionInput, route, group, copy, build string) *writerTransitionDocument {
	return &writerTransitionDocument{input: input, phase: run.phase, route: route, group: group, copy: copy, issue: run.issue,
		name: route + "-" + input.Name + "-" + uuid.NewString()[:8] + ".md", writer: build, want: writerTransitionWritten(input, nil, nil)}
}

func (run *writerTransitionRun) upload(doc *writerTransitionDocument, build, text string, header http.Header) bool {
	answer, ok := run.write(doc, build, http.MethodPost, "/api/v1/issues/"+doc.issue+"/artifacts", writerTransitionBody(map[string]string{"name": doc.name, "content": text}), header)
	if !ok {
		return false
	}
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer.body, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		run.add(doc, "once", build, "response", fmt.Sprintf("not observed: the upload's answer names no document (%v): %s", err, answer), "")
		return false
	}
	doc.id, doc.writer = uploaded.Artifact.ID, build
	return true
}

func (run *writerTransitionRun) artifactNamed(issue, name string) (string, bool) {
	var id string
	err := run.builds.database.Pool.QueryRow(context.Background(), `select id from artifacts where issue_key = $1 and name = $2`, issue, name).Scan(&id)
	return id, err == nil
}

// submit writes copy through each route to build, and answers each document a route wrote.
func (run *writerTransitionRun) submit(input *writerTransitionInput, copy writerTransitionCopy, build string) []*writerTransitionDocument {
	label := strings.Join(copy.names, "+") + "-to-" + build
	var written []*writerTransitionDocument
	host := []*pmdoc.Node{writerTransitionParagraph("Host.")}
	for _, route := range writerTransitionRoutes {
		doc := run.document(input, route, copy.group, label, build)
		if copy.skip != "" {
			run.cell(writerTransitionCell{phase: run.phase, route: route, input: input.Name, group: copy.group, copy: label, mode: "once", build: build, read: "response", skip: copy.skip})
			continue
		}
		user := asUser(dispatchTestLogin)
		ok := false
		switch route {
		case "whole-upload":
			ok = run.upload(doc, build, copy.text, user)
		case "new-spec":
			answer, sent := run.write(doc, build, http.MethodPost, "/api/v1/issues", writerTransitionBody(map[string]any{"project": run.project, "title": "Writer transition " + doc.name, "spec": copy.text, "force": true}), user)
			var issue struct {
				Key string `json:"key"`
				ID  string `json:"primary_artifact_id"`
			}
			if sent && json.Unmarshal(answer.body, &issue) == nil && issue.ID != "" {
				doc.issue, doc.id, ok = issue.Key, issue.ID, true
			} else if sent {
				run.add(doc, "once", build, "response", "not observed: the issue's answer names no spec: "+answer.String(), "")
			}
		case "rebuild-with-text":
			doc.id, _ = uploadVersionedDocument(run.t, run.process(build), run.issue, doc.name, "To be rebuilt.\n")
			// A rebuild takes only a document whose history no build can load.
			for _, statement := range []string{
				`delete from doc_checkpoints where artifact_id = $1`,
				`delete from doc_updates where artifact_id = $1 and version < (select max(version) from doc_updates where artifact_id = $1)`,
				`update doc_updates set update = decode('deadbeef', 'hex') where artifact_id = $1`,
			} {
				if _, err := run.builds.database.Pool.Exec(context.Background(), statement, doc.id); err != nil {
					run.t.Fatalf("make %s's history unloadable: %v", doc.name, err)
				}
			}
			_, ok = run.write(doc, build, http.MethodPost, "/api/v1/artifacts/"+doc.id+"/rebuild", writerTransitionBody(map[string]string{"markdown": copy.text}), user)
		case "insert", "block-replace", "suggestion-accept":
			doc.id, _ = uploadVersionedDocument(run.t, run.process(build), run.issue, doc.name, "Host.\n\nTarget.\n")
			doc.want = writerTransitionWritten(input, host, nil)
			edits := "/api/v1/artifacts/" + doc.id + "/edits"
			switch route {
			case "insert":
				_, ok = run.write(doc, build, http.MethodPost, edits, writerTransitionBody(map[string]any{"ops": []map[string]string{
					{"op": "insert", "after": "Target.", "markdown": copy.text}, {"op": "delete", "find": "Target."}}}), user)
			case "block-replace":
				_, ok = run.write(doc, build, http.MethodPost, edits, writerTransitionBody(map[string]any{"ops": []map[string]string{
					{"op": "replace", "find": "Target.", "with": copy.text}}}), user)
			case "suggestion-accept":
				answer, sent := run.write(doc, build, http.MethodPost, "/api/v1/issues/"+run.issue+"/comments", writerTransitionBody(map[string]any{
					"body": "Replace the target.", "anchor": map[string]any{"artifact": doc.id, "quote": "Target."}, "suggestion": map[string]string{"replace_with": copy.text}}), user)
				var comment struct {
					ID string `json:"id"`
				}
				if sent && json.Unmarshal(answer.body, &comment) == nil && comment.ID != "" {
					_, ok = run.write(doc, build, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", "{}", user)
				} else if sent {
					run.add(doc, "once", build, "response", "not observed: the suggestion's answer names no comment: "+answer.String(), "")
				}
			}
		case "inline-cli":
			for _, client := range []struct {
				role string
				cli  cliBuild
			}{{"earlier", run.builds.previousCLI()}, {"current", run.builds.currentCLI(run.t)}} {
				inline := *doc
				inline.copy = label + "-by-" + client.role + "-cli"
				inline.name = "inline-cli-" + client.role + "-" + input.Name + "-" + uuid.NewString()[:8] + ".md"
				written = append(written, run.inline(&inline, client.cli, build, copy)...)
			}
			continue
		}
		if ok {
			written = append(written, doc)
			if route == "whole-upload" {
				run.uploaded[input.Name+"|"+build] = append(run.uploaded[input.Name+"|"+build], doc)
			}
		}
	}
	return written
}

// writerTransitionRespelled opens the CLI's refusal of inline text the store would spell
// otherwise (envoy-client's stored-spelling.ts), which the CLI makes before it writes anything.
const writerTransitionRespelled = "Dispatch stores this text under another spelling"

// refusal records a CLI write that exited nonzero. With nothing stored, the existing refusal of a
// text the store would spell otherwise is recorded and neither passes nor fails, since it is
// neither a preservation pass nor an effect of either build; any other refusal fails, and so does
// a refusal that stored the document anyway.
func (run *writerTransitionRun) refusal(doc *writerTransitionDocument, build string, invocation cliRun, stored bool, detail string) {
	cell := writerTransitionCell{phase: doc.phase, route: doc.route, input: doc.input.Name, group: doc.group, copy: doc.copy, mode: "once", build: build, read: "response",
		outcome: "refused: " + invocation.String(), detail: detail}
	switch {
	case stored:
		cell.outcome = "refused, and stored the document anyway: " + invocation.String()
	case strings.Contains(invocation.stdout, writerTransitionRespelled):
		cell.evidence = true
	}
	run.cell(cell)
}

// inline runs `dispatch artifact --content` of copy with cli against build. Its cells are of one
// of three classes: the existing refusal of a text the store would spell otherwise, with nothing
// stored, which is recorded and neither passes nor fails; any other refusal, which fails; and an
// accepted text, recorded with its exact strings and held to the input's tree.
func (run *writerTransitionRun) inline(doc *writerTransitionDocument, cli cliBuild, build string, copy writerTransitionCopy) []*writerTransitionDocument {
	invocation := cli.run(run.t, run.process(build), run.t.TempDir(), "artifact", "--issue", run.issue, "--name", doc.name, "--content", copy.text)
	id, stored := run.artifactNamed(run.issue, doc.name)
	detail := fmt.Sprintf("client %s, server %s, route inline-cli, text %q, response %s, stored %t", cli.name, run.buildName(build), copy.text, invocation, stored)
	if invocation.code != 0 {
		run.refusal(doc, build, invocation, stored, detail)
		return nil
	}
	if !stored {
		run.add(doc, "once", build, "response", "the command exited 0 and stored no document", detail)
		return nil
	}
	doc.id = id
	run.add(doc, "once", build, "response", "", detail)
	return []*writerTransitionDocument{doc}
}

// ───── the controls ─────────────────────────────────────────────────────────

// writerTransitionControls are the controls that need a document the earlier build seeded.
var writerTransitionControls = []string{"unchanged-reupload", "byte-identical-replace", "doc-edit", "old-page-append", "genuine-deletion-by-room-update", "genuine-deletion-by-doc-edit", "cli-force", "restore", "unrelated-append"}

// pending makes edit through a room on build with page's parameters and takes build's reads while
// the edit has made no version: the saved version keeps its number and bytes, and the live text,
// the blocks and the room read as the edit left them. The other build's room learns of the edit
// only once it is stored, so its reads wait for the settled version.
func (run *writerTransitionRun) pending(doc *writerTransitionDocument, build string, page pageParameters, edit func(*pmdoc.Node) error) {
	number, stored, err := run.latestVersion(doc.id)
	if err != nil {
		run.add(doc, "pending", build, "version", "not observed: "+err.Error(), "")
		return
	}
	editor, err := run.dial(build, doc.id, page, nil)
	if err != nil {
		run.add(doc, "pending", build, "room", "not observed: "+err.Error(), "")
		return
	}
	defer editor.Close()
	if err := writerTransitionEdit(editor, edit); err != nil {
		run.add(doc, "pending", build, "room", "not observed: the edit was not sent: "+err.Error(), "")
		return
	}
	if _, err := writerTransitionRoom(editor); err != nil {
		run.add(doc, "pending", build, "room", "not observed: "+err.Error(), "")
		return
	}
	doc.writer = build
	run.read(doc, build, "pending", false)
	if after, afterBytes, err := run.latestVersion(doc.id); err != nil || after != number || afterBytes != stored {
		run.add(doc, "pending", build, "version-number", fmt.Sprintf("the room edit's settlement ran within the pending reads: version %d became %d (%v)", number, after, err), "")
	}
}

// roomCeiling is the last update the room of id holds: the latest of its stored updates and the
// ceiling a compaction folded them under.
func (run *writerTransitionRun) roomCeiling(id string) (int64, error) {
	var ceiling int64
	err := run.builds.database.Pool.QueryRow(context.Background(), `select greatest(
		coalesce((select max(version) from doc_updates where artifact_id = $1), 0),
		coalesce((select ceiling from doc_checkpoints where artifact_id = $1), 0))`, id).Scan(&ceiling)
	return ceiling, err
}

// writtenUnlessUnchanged holds doc to the written tree where a whole write over it changed its
// room. A whole write whose text the build renders as it renders the room's tree leaves the room
// as it was and appends no update to it (docs' ReplaceText), so its items count as not written;
// the room's update ceiling, taken before the write as before, tells the two apart.
func (run *writerTransitionRun) writtenUnlessUnchanged(doc *writerTransitionDocument, before int64) {
	after, err := run.roomCeiling(doc.id)
	switch {
	case err != nil:
		run.add(doc, "once", doc.writer, "room", "not observed: "+err.Error(), "")
	case after != before:
		doc.want = writerTransitionWritten(doc.input, nil, nil)
	default:
		run.add(doc, "once", doc.writer, "response", "", "the build answered the write as unchanged: its room took no update")
	}
}

// restoreMissing names the first of builds that serves no restore route, which came with
// b91375c6: a build's router answers a path no route serves with a 404 that says "no route for",
// where a build serving the route answers a document id no document holds otherwise.
func (run *writerTransitionRun) restoreMissing(builds ...string) string {
	for _, build := range builds {
		answer, err := writerTransitionRequest(run.process(build), http.MethodPost, "/api/v1/artifacts/"+uuid.NewString()+"/restores", "", asUser(dispatchTestLogin))
		if err == nil && answer.status == http.StatusNotFound && strings.Contains(string(answer.body), "no route for ") {
			return build
		}
	}
	return ""
}

func (run *writerTransitionRun) seededFor(input *writerTransitionInput, control, build string) *writerTransitionDocument {
	doc := run.seeded[run.phase+"|"+control+"|"+build+"|"+input.Name]
	if doc == nil {
		return nil
	}
	doc.phase, doc.route, doc.copy = run.phase, control, "through-"+build
	return doc
}

// controls runs each control of the phase on build and answers the documents it wrote; a control
// that edits through a room takes its pending reads at once, and its other reads once settled.
func (run *writerTransitionRun) controls(input *writerTransitionInput, build string, readers, controls []string) []*writerTransitionDocument {
	var written []*writerTransitionDocument
	other := map[string]string{"earlier": "current", "current": "earlier"}[build]
	user := asUser(dispatchTestLogin)
	for _, control := range controls {
		if strings.HasPrefix(control, "genuine-deletion") && input.deleted == nil {
			continue
		}
		doc := run.seededFor(input, control, build)
		if doc == nil && control != "unrelated-append" {
			continue
		}
		switch control {
		case "unchanged-reupload", "byte-identical-replace":
			copyName := "earlier-version-download"
			if control == "byte-identical-replace" {
				copyName = "earlier-live-text"
			}
			text, found := run.copyText(input, copyName)
			if !found {
				run.add(doc, "once", build, "response", "not observed: no "+copyName+" copy", "")
				continue
			}
			before, err := run.roomCeiling(doc.id)
			if err != nil {
				run.t.Fatal(err)
			}
			if !run.upload(doc, build, text, user) {
				continue
			}
			run.writtenUnlessUnchanged(doc, before)
		case "doc-edit":
			if _, ok := run.write(doc, build, http.MethodPost, "/api/v1/artifacts/"+doc.id+"/edits", writerTransitionBody(map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Tail.", "with": "Tail, edited."}}}), user); !ok {
				continue
			}
			doc.writer = build
			doc.want = writerTransitionUntouched(input, []*pmdoc.Node{writerTransitionParagraph("Tail, edited.")})
		case "old-page-append":
			paragraph := writerTransitionParagraph("Appended by a page of the earlier build.")
			doc.want = writerTransitionUntouched(input, []*pmdoc.Node{paragraph})
			doc.want.version = writerTransitionWritten(input, nil, nil).markdown
			run.pending(doc, build, run.pages["earlier"], func(tree *pmdoc.Node) error {
				tree.Children = append(tree.Children, writerTransitionClone(paragraph))
				return nil
			})
		case "genuine-deletion-by-room-update":
			doc.want = writerTransitionWant{markdown: []*pmdoc.Node{input.deleted}, room: []*pmdoc.Node{input.roomDeleted}, version: writerTransitionWritten(input, nil, nil).markdown}
			run.pending(doc, build, run.pages[build], func(tree *pmdoc.Node) error {
				parent, err := writerTransitionAt(tree, input.Delete[:len(input.Delete)-1])
				if err != nil {
					return err
				}
				last := input.Delete[len(input.Delete)-1]
				if last >= len(parent.Children) {
					return fmt.Errorf("the room's tree has no node at %v", input.Delete)
				}
				parent.Children = slices.Delete(parent.Children, last, last+1)
				return nil
			})
		case "genuine-deletion-by-doc-edit":
			editor, err := run.dial(build, doc.id, run.pages[build], nil)
			if err != nil {
				run.add(doc, "once", build, "room", "not observed: "+err.Error(), "")
				continue
			}
			tree, err := writerTransitionRoom(editor)
			editor.Close()
			var target *pmdoc.Node
			if err == nil {
				target, err = writerTransitionAt(tree, input.Delete)
			}
			if err != nil || target.ID() == "" {
				run.add(doc, "once", build, "room", fmt.Sprintf("not observed: no block id at %v: %v", input.Delete, err), "")
				continue
			}
			if _, ok := run.write(doc, build, http.MethodPost, "/api/v1/artifacts/"+doc.id+"/edits", writerTransitionBody(map[string]any{"ops": []map[string]string{{"op": "delete", "block": target.ID()}}}), user); !ok {
				continue
			}
			doc.writer = build
			room := writerTransitionClone(input.roomDeleted)
			if len(room.Children) == len(input.deleted.Children) {
				room.Children[input.Delete[0]] = input.deleted.Children[input.Delete[0]]
			}
			doc.want = writerTransitionWant{markdown: []*pmdoc.Node{input.deleted}, room: []*pmdoc.Node{room}}
		case "cli-force":
			text, found := run.copyText(input, "current-live-text")
			if !found {
				continue
			}
			before, err := run.roomCeiling(doc.id)
			if err != nil {
				run.t.Fatal(err)
			}
			invocation := run.builds.currentCLI(run.t).run(run.t, run.process(build), run.t.TempDir(), "artifact", "--issue", run.issue, "--name", doc.name, "--content", text, "--force")
			if invocation.code != 0 {
				run.refusal(doc, build, invocation, false, strconv.Quote(text))
				continue
			}
			run.add(doc, "once", build, "response", "", fmt.Sprintf("current CLI --force against the %s: %q", run.buildName(build), text))
			doc.writer = build
			run.writtenUnlessUnchanged(doc, before)
		case "restore":
			if len(readers) < 2 {
				continue
			}
			if missing := run.restoreMissing(build, other); missing != "" {
				run.cell(writerTransitionCell{phase: run.phase, route: control, input: input.Name, copy: doc.copy, mode: "once", build: build, read: "response",
					skip: "the " + run.buildName(missing) + " serves no restore route (POST /api/v1/artifacts/{id}/restores), which came with b91375c6"})
				continue
			}
			paragraph := writerTransitionParagraph("Written before the delete.")
			editor, err := run.dial(other, doc.id, run.pages[other], nil)
			if err != nil {
				run.add(doc, "once", other, "room", "not observed: "+err.Error(), "")
				continue
			}
			err = writerTransitionEdit(editor, func(tree *pmdoc.Node) error {
				tree.Children = append(tree.Children, writerTransitionClone(paragraph))
				return nil
			})
			if err == nil {
				_, err = writerTransitionRoom(editor)
			}
			editor.Close()
			if err != nil {
				run.add(doc, "once", other, "room", "not observed: "+err.Error(), "")
				continue
			}
			deadline := time.Now().Add(writerTransitionSettleDelay)
			for !settlementOwed(run.t, run.builds.database, doc.id) && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if !settlementOwed(run.t, run.builds.database, doc.id) {
				run.add(doc, "once", other, "settlement", "the room edit was never stored as owing a settlement, so the delete does not cross one", "")
				continue
			}
			if _, ok := run.write(doc, other, http.MethodDelete, "/api/v1/artifacts/"+doc.id, "", user); !ok {
				continue
			}
			answer, err := writerTransitionRequest(run.process(build), http.MethodPost, "/api/v1/artifacts/"+doc.id+"/restores", "", user)
			if err != nil || answer.status != http.StatusOK {
				run.add(doc, "once", build, "response", fmt.Sprintf("refused: %v %s", err, answer), "")
				continue
			}
			run.add(doc, "once", build, "response", "", "restored")
			doc.writer = build
			doc.want = writerTransitionUntouched(input, []*pmdoc.Node{paragraph})
		case "unrelated-append":
			var source *writerTransitionDocument
			if uploads := run.uploaded[input.Name+"|"+other]; build == "earlier" && len(uploads) > 0 {
				source = uploads[len(uploads)-1]
				run.uploaded[input.Name+"|"+other] = uploads[:len(uploads)-1]
			} else if build == "current" {
				source = run.seeded["unrelated-append|"+input.Name]
			}
			if source == nil {
				run.cell(writerTransitionCell{phase: run.phase, route: control, input: input.Name, copy: "through-" + build, mode: "once", build: build, read: "response",
					outcome: "not observed: no document whose latest version the " + run.buildName(other) + " saved is left to append to"})
				continue
			}
			source.superseded = true
			doc = &writerTransitionDocument{input: input, phase: run.phase, route: control, copy: "through-" + build + "-after-" + source.writer, issue: source.issue, id: source.id, name: source.name, want: source.want}
			paragraph := writerTransitionParagraph("An unrelated paragraph.")
			if _, ok := run.write(doc, build, http.MethodPost, "/api/v1/artifacts/"+doc.id+"/edits", paragraphEdit(run.t, "An unrelated paragraph."), user); !ok {
				continue
			}
			doc.writer = build
			doc.want = writerTransitionWant{
				markdown: writerTransitionAppended(source.want.markdown, paragraph),
				room:     writerTransitionAppended(source.want.room, paragraph),
			}
		}
		written = append(written, doc)
	}
	return written
}

func writerTransitionAppended(trees []*pmdoc.Node, paragraph *pmdoc.Node) []*pmdoc.Node {
	out := make([]*pmdoc.Node, len(trees))
	for index, tree := range trees {
		out[index] = writerTransitionWith(tree, nil, []*pmdoc.Node{paragraph})
	}
	return out
}

// description saves a page's text as a priority's description, as PriorityDescription.tsx saves
// it: the priority is made with the current build's writing of the seed, and its description then
// replaced with copy. A description has no version, blocks or room, and neither build validates
// its write, so the cell reads the stored description; beside an earlier build that lacks the
// change its tree is the predicted loss, recorded as evidence, while a stored text other than the
// one sent fails.
func (run *writerTransitionRun) description(input *writerTransitionInput, build string, copy writerTransitionCopy) {
	doc := run.document(input, "old-page-description", copy.group, strings.Join(copy.names, "+")+"-to-"+build, build)
	if copy.skip != "" {
		run.cell(writerTransitionCell{phase: run.phase, route: doc.route, input: input.Name, group: copy.group, copy: doc.copy, mode: "once", build: build, read: "description", skip: copy.skip})
		return
	}
	created, err := pmdoc.Render(input.seed)
	if err != nil {
		run.t.Fatal(err)
	}
	id := "writer-transition-" + strings.ToLower(uuid.NewString()[:8])
	user := asUser(dispatchTestLogin)
	if _, ok := run.write(doc, build, http.MethodPost, "/api/v1/priorities", writerTransitionBody(map[string]string{"id": id, "title": "Writer transition " + id, "description": created}), user); !ok {
		return
	}
	if _, ok := run.write(doc, build, http.MethodPatch, "/api/v1/priorities/"+id, writerTransitionBody(map[string]string{"description": copy.text}), user); !ok {
		return
	}
	answer, err := writerTransitionRequest(run.process(build), http.MethodGet, "/api/v1/priorities", "", asUser(dispatchTestLogin))
	var listed struct {
		Priorities []struct {
			ID          string `json:"id"`
			Description string `json:"description"`
		} `json:"priorities"`
	}
	if err != nil || answer.status != http.StatusOK || json.Unmarshal(answer.body, &listed) != nil {
		run.add(doc, "once", build, "description", fmt.Sprintf("not observed: GET /api/v1/priorities: %v %s", err, answer), "")
		return
	}
	index := slices.IndexFunc(listed.Priorities, func(priority struct {
		ID          string `json:"id"`
		Description string `json:"description"`
	}) bool {
		return priority.ID == id
	})
	if index < 0 {
		run.add(doc, "once", build, "description", "not observed: GET /api/v1/priorities lists no priority "+id, "")
		return
	}
	stored := listed.Priorities[index].Description
	if stored != copy.text {
		run.add(doc, "once", build, "description-bytes", fmt.Sprintf("stored %q, not the text sent, %q", stored, copy.text), "")
	}
	outcome := ""
	if tree, err := pmdoc.Parse(stored); err != nil {
		outcome = "the stored description does not read: " + err.Error()
	} else {
		outcome = writerTransitionMatch(writerTransitionWritten(input, nil, nil).markdown, tree)
	}
	run.cell(writerTransitionCell{phase: run.phase, route: doc.route, input: input.Name, group: copy.group, copy: doc.copy, mode: "once", build: build, read: "description",
		outcome: outcome, detail: fmt.Sprintf("stored %q", stored), evidence: outcome != "" && !run.earlierCarries})
}

// writerTransitionKey is one keyed write: its request, the key and its first answer.
type writerTransitionKey struct {
	doc       *writerTransitionDocument
	key, body string
	answer    httpAnswer
	first     string
}

// key sends an upload of text under a key of its own to build, and keeps the answer, which the
// keyed layer stores for its key whether it is a success or a refusal (api/request_keys.go).
// Beside an earlier build that carries the change, every first answer is a success.
func (run *writerTransitionRun) key(input *writerTransitionInput, control, build, text string) writerTransitionKey {
	doc := run.document(input, control, "", "first-on-"+build, build)
	key := writerTransitionKey{doc: doc, key: uuid.NewString(), body: writerTransitionBody(map[string]string{"name": doc.name, "content": text}), first: build}
	answer, err := writerTransitionRequest(run.process(build), http.MethodPost, "/api/v1/issues/"+run.issue+"/artifacts", key.body, asKeyed(dispatchTestLogin, key.key))
	key.answer = answer
	switch {
	case err != nil:
		run.add(doc, "once", build, "response", "not observed: "+err.Error(), "")
	case answer.status >= 200 && answer.status <= 299:
		doc.id, _ = run.artifactNamed(run.issue, doc.name)
		run.add(doc, "once", build, "response", "", "accepted "+answer.String())
	case answer.status >= 400 && answer.status <= 499 && build == "earlier" && !run.earlierCarries:
		run.add(doc, "once", build, "response", "", "refused, as the keyed schedule predicts beside an earlier build that lacks the change: "+answer.String())
	default:
		run.add(doc, "once", build, "response", "refused: "+answer.String(), "")
	}
	return key
}

// replay sends key's request again under its key to build, which must answer the first answer
// exactly and store no second document or version; with fresh, a new request of the same text
// under a new key follows, which must succeed and keep the tree.
func (run *writerTransitionRun) replay(key writerTransitionKey, build string, fresh bool) []*writerTransitionDocument {
	doc := *key.doc
	doc.phase, doc.copy = run.phase, "first-on-"+key.first+"-replayed-on-"+build
	var written []*writerTransitionDocument
	versions := func() int {
		var count int
		if err := run.builds.database.Pool.QueryRow(context.Background(),
			`select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = $1 and a.name = $2`, run.issue, doc.name).Scan(&count); err != nil {
			run.t.Fatal(err)
		}
		return count
	}
	before := versions()
	answer, err := writerTransitionRequest(run.process(build), http.MethodPost, "/api/v1/issues/"+run.issue+"/artifacts", key.body, asKeyed(dispatchTestLogin, key.key))
	switch {
	case err != nil:
		run.add(&doc, "once", build, "replay", "not observed: "+err.Error(), "")
	case answer.status != key.answer.status || !bytes.Equal(answer.body, key.answer.body) || answer.header.Get("Idempotency-Replayed") != "?1":
		run.add(&doc, "once", build, "replay", fmt.Sprintf("answered %s (Idempotency-Replayed %q), not the recorded first answer %s", answer, answer.header.Get("Idempotency-Replayed"), key.answer), "")
	default:
		run.add(&doc, "once", build, "replay", "", "replayed "+key.answer.String())
	}
	if after := versions(); after != before {
		run.add(&doc, "once", build, "duplicate", fmt.Sprintf("the retry under the key wrote: %d versions became %d", before, after), "")
	}
	if doc.id != "" {
		written = append(written, &doc)
	}
	if fresh {
		next := run.document(key.doc.input, key.doc.route, "", "fresh-on-"+build, build)
		var body map[string]string
		if err := json.Unmarshal([]byte(key.body), &body); err != nil {
			run.t.Fatal(err)
		}
		header := asKeyed(dispatchTestLogin, uuid.NewString())
		if run.upload(next, build, body["content"], header) {
			written = append(written, next)
		}
	}
	return written
}

// writerTransitionApproval is the approved document's room held open on build with no edit, from
// opened on: once the settle delay has passed, no version may have been written and the approval
// must still stand.
type writerTransitionApproval struct {
	doc     *writerTransitionDocument
	build   string
	editor  *docstest.Peer
	version int
	opened  time.Time
}

func (run *writerTransitionRun) approvedRoom(doc *writerTransitionDocument, build string) *writerTransitionApproval {
	approval := &writerTransitionApproval{doc: &writerTransitionDocument{input: doc.input, phase: run.phase, route: "approved-idle", copy: "on-" + build, issue: doc.issue, id: doc.id, name: doc.name, writer: doc.writer, want: doc.want}, build: build, opened: time.Now()}
	var err error
	if approval.version, _, err = run.latestVersion(doc.id); err != nil {
		run.t.Fatal(err)
	}
	if approval.editor, err = run.dial(build, doc.id, run.pages[build], nil); err != nil {
		run.add(approval.doc, "once", build, "room", "not observed: "+err.Error(), "")
		return nil
	}
	tree, err := writerTransitionRoom(approval.editor)
	if err != nil {
		run.add(approval.doc, "once", build, "room", "not observed: "+err.Error(), "")
	} else {
		run.add(approval.doc, "resident", build, "room", writerTransitionMatch(doc.want.room, tree), "")
	}
	run.read(approval.doc, build, "resident", false)
	return approval
}

func (run *writerTransitionRun) idle(approval *writerTransitionApproval) {
	if approval == nil {
		return
	}
	defer approval.editor.Close()
	time.Sleep(time.Until(approval.opened.Add(writerTransitionSettleDelay + 2*time.Second)))
	if number, _, err := run.latestVersion(approval.doc.id); err != nil || number != approval.version {
		run.add(approval.doc, "idle", approval.build, "version", fmt.Sprintf("the idle room wrote a version: %d became %d (%v)", approval.version, number, err), "")
	} else {
		run.add(approval.doc, "idle", approval.build, "version", "", "")
	}
	var reviews []servedReview
	answer, err := writerTransitionRequest(run.process(approval.build), http.MethodGet, "/api/v1/artifacts/"+approval.doc.id+"/reviews", "", asUser(dispatchTestLogin))
	if err != nil || answer.status != http.StatusOK || json.Unmarshal(answer.body, &reviews) != nil {
		run.add(approval.doc, "idle", approval.build, "approval", fmt.Sprintf("not observed: %v %s", err, answer), "")
		return
	}
	if len(reviews) == 0 || reviews[0].State != "approved" {
		run.add(approval.doc, "idle", approval.build, "approval", fmt.Sprintf("the approval no longer stands: %+v", reviews), "")
	} else {
		run.add(approval.doc, "idle", approval.build, "approval", "", fmt.Sprintf("approved at version %d", reviews[0].Version))
	}
}

// returning opens a page of build on each document of docs and keeps it, for its connection to
// return to the other build once build stops.
func (run *writerTransitionRun) returning(docs []*writerTransitionDocument, build string) map[*writerTransitionDocument]*docstest.Peer {
	pages := map[*writerTransitionDocument]*docstest.Peer{}
	for _, doc := range docs {
		editor, err := run.dial(build, doc.id, run.pages[build], nil)
		if err != nil {
			run.add(doc, "once", build, "room", "not observed: "+err.Error(), "")
			continue
		}
		pages[doc] = editor
	}
	return pages
}

// returned reconnects each kept page to build with its own copy of the document and its own page
// parameters, as a provider reconnects to a replacement process, sends an appended paragraph and
// takes the reads.
func (run *writerTransitionRun) returned(pages map[*writerTransitionDocument]*docstest.Peer, from, build string, readers []string) []*writerTransitionDocument {
	var written []*writerTransitionDocument
	paragraph := writerTransitionParagraph("Appended by a page whose connection returned.")
	for doc, editor := range pages {
		doc.phase, doc.route, doc.copy = run.phase, "returned-page", "page-of-"+from+"-to-"+build
		select {
		case <-editor.Ended:
		case <-time.After(30 * time.Second):
			run.add(doc, "once", build, "room", "not observed: the page's connection to the stopped build never ended", "")
			continue
		}
		reconnected, err := run.dial(build, doc.id, run.pages[from], editor.Doc)
		editor.Close()
		if err != nil {
			run.add(doc, "once", build, "room", "not observed: "+err.Error(), "")
			continue
		}
		doc.want = writerTransitionUntouched(doc.input, []*pmdoc.Node{paragraph})
		doc.want.version = writerTransitionWritten(doc.input, nil, nil).markdown
		err = writerTransitionEdit(reconnected, func(tree *pmdoc.Node) error {
			tree.Children = append(tree.Children, writerTransitionClone(paragraph))
			return nil
		})
		if err == nil {
			_, err = writerTransitionRoom(reconnected)
		}
		reconnected.Close()
		if err != nil {
			run.add(doc, "once", build, "room", "not observed: "+err.Error(), "")
			continue
		}
		doc.writer = build
		for _, reader := range readers {
			run.read(doc, reader, "pending", false)
		}
		doc.want.version = nil
		written = append(written, doc)
	}
	return written
}

// ───── the phases ───────────────────────────────────────────────────────────

// writerTransitionSlot is a document of the earlier build's seeding that a phase's control takes.
type writerTransitionSlot struct{ phase, control, build string }

// seedAll seeds each input on the earlier build alone through the room, once for the copies and
// once for each slot, waits for all of them to settle together, takes their cold reads on a
// fresh process of the earlier build, and keeps the earlier build's copies.
func (run *writerTransitionRun) seedAll(slots []writerTransitionSlot) []*writerTransitionDocument {
	run.phase = "seeded-on-the-earlier-build"
	var copies, all []*writerTransitionDocument
	for index := range run.file.Inputs {
		input := &run.file.Inputs[index]
		doc := run.seed(input, "earlier", "room-seed", nil)
		copies, all = append(copies, doc), append(all, doc)
		for _, slot := range slots {
			if strings.HasPrefix(slot.control, "genuine-deletion") && input.deleted == nil {
				continue
			}
			var after []*pmdoc.Node
			if slot.control == "doc-edit" {
				after = []*pmdoc.Node{writerTransitionParagraph("Tail.")}
			}
			seeded := run.seed(input, "earlier", slot.control, after)
			run.seeded[slot.phase+"|"+slot.control+"|"+slot.build+"|"+input.Name] = seeded
			all = append(all, seeded)
		}
		unrelated := run.seed(input, "earlier", "unrelated-append", nil)
		run.seeded["unrelated-append|"+input.Name] = unrelated
		all = append(all, unrelated)
	}
	run.settle(all)
	for index, doc := range copies {
		if !run.file.Inputs[index].Approve {
			continue
		}
		run.builds.previous().call(run.t, http.MethodPost, "/api/v1/artifacts/"+doc.id+"/reviews", `{"state":"approved"}`, http.StatusCreated)
	}
	run.stop("earlier")
	run.start("earlier")
	for _, doc := range copies {
		run.read(doc, "earlier", "cold", false)
		run.capture(doc, "earlier")
	}
	run.previousWritings()
	run.t.Logf("writer transition: seeding %d documents and their cold reads took the row to %s", len(all), time.Since(run.started).Round(time.Second))
	return copies
}

// writes submits every copy of every input through every route to each of targets, runs the
// phase's controls there and the old CLI, and takes each write's reads on readers.
func (run *writerTransitionRun) writes(targets, readers, controls []string, oldCLI bool) []*writerTransitionDocument {
	var written []*writerTransitionDocument
	started := time.Now()
	for index := range run.file.Inputs {
		input := &run.file.Inputs[index]
		for _, build := range targets {
			var batch []*writerTransitionDocument
			for _, copy := range run.distinct(input) {
				batch = append(batch, run.submit(input, copy, build)...)
			}
			run.readAll(batch, readers, writerTransitionServed)
			written = append(written, batch...)
		}
	}
	var settling []*writerTransitionDocument
	for index := range run.file.Inputs {
		input := &run.file.Inputs[index]
		for _, build := range targets {
			settling = append(settling, run.controls(input, build, readers, controls)...)
			for _, copy := range run.distinct(input) {
				if copy.group == "previous-writings" || copy.skip != "" {
					run.description(input, build, copy)
				}
			}
			if !oldCLI {
				continue
			}
			text, found := run.copyText(input, "earlier-version-download")
			if !found {
				continue
			}
			doc := run.document(input, "old-cli", "", "earlier-version-download-to-"+build, build)
			invocation := run.builds.previousCLI().run(run.t, run.process(build), run.t.TempDir(), "artifact", "--issue", run.issue, "--name", doc.name, "--content", text)
			id, stored := run.artifactNamed(run.issue, doc.name)
			switch {
			case invocation.code != 0:
				run.refusal(doc, build, invocation, stored, strconv.Quote(text))
			case !stored:
				run.add(doc, "once", build, "response", "the command exited 0 and stored no document", strconv.Quote(text))
			default:
				doc.id = id
				run.add(doc, "once", build, "response", "", fmt.Sprintf("the earlier build's CLI against the %s: %q", run.buildName(build), text))
				settling = append(settling, doc)
			}
		}
	}
	run.settle(settling)
	run.readAll(settling, readers, writerTransitionServed)
	run.t.Logf("writer transition: %s's writes to %v took %s; the row has run %s", run.phase, targets, time.Since(started).Round(time.Second), time.Since(run.started).Round(time.Second))
	return append(written, settling...)
}

func (run *writerTransitionRun) keys(texts func(input *writerTransitionInput) string, control, build string) []writerTransitionKey {
	var keys []writerTransitionKey
	for index := range run.file.Inputs {
		input := &run.file.Inputs[index]
		keys = append(keys, run.key(input, control, build, texts(input)))
	}
	return keys
}

func (run *writerTransitionRun) rendered(input *writerTransitionInput) string {
	text, err := pmdoc.Render(input.seed)
	if err != nil {
		run.t.Fatalf("render %s's seed: %v", input.Name, err)
	}
	return text
}

func (run *writerTransitionRun) seedPages(build string) []*writerTransitionDocument {
	var docs []*writerTransitionDocument
	for index := range run.file.Inputs {
		docs = append(docs, run.seed(&run.file.Inputs[index], build, "returned-page", nil))
	}
	run.settle(docs)
	return docs
}

// ───── the rows ─────────────────────────────────────────────────────────────

// Route A's crossing: the current build starts beside the earlier one, which seeded every input,
// and each build's texts and the other's copies go through every route to both, then the rollback
// stops the current build and the earlier one serves alone. Each read is taken where the writing
// build holds the room, after the other build's version, while a room edit has made no version,
// and cold on processes started anew after the phase's writes.
func TestAWriterChangeCrossesWhileBothBuildsServe(t *testing.T) {
	file := writerTransitionLoad(t)
	t.Run("comparison-holds-an-empty-first-paragraph", func(t *testing.T) { writerTransitionComparison(t, file) })
	run := writerTransitionNewRun(t, file)
	defer run.report()
	both := []string{"earlier", "current"}
	var slots []writerTransitionSlot
	for _, control := range writerTransitionControls {
		for _, build := range both {
			if control != "unrelated-append" {
				slots = append(slots, writerTransitionSlot{"overlap", control, build})
			}
		}
		if control != "cli-force" && control != "restore" && control != "unrelated-append" {
			slots = append(slots, writerTransitionSlot{"rollback", control, "earlier"})
		}
	}
	copies := run.seedAll(slots)

	run.start("current")
	run.phase = "overlap"
	var approvals []*writerTransitionApproval
	for index, doc := range copies {
		doc.phase, doc.route, doc.copy = run.phase, "current-reads", "seeded-on-earlier"
		run.read(doc, "current", "after-other", true)
		run.capture(doc, "current")
		if run.file.Inputs[index].Approve {
			approvals = append(approvals, run.approvedRoom(doc, "current"))
		}
	}
	written := run.writes(both, both, writerTransitionControls, true)
	committed := run.keys(run.rendered, "keyed-committed", "current")
	refused := run.keys(run.rendered, "keyed-refused", "earlier")
	for index := range committed {
		written = append(written, run.replay(committed[index], "earlier", false)...)
		written = append(written, run.replay(refused[index], "current", true)...)
	}
	for _, approval := range approvals {
		run.idle(approval)
	}
	pages := run.seedPages("current")
	run.cold(written, both)

	kept := run.returning(pages, "current")
	run.stop("current")
	run.phase = "rollback"
	written = run.returned(kept, "current", "earlier", []string{"earlier"})
	for index := range committed {
		written = append(written, run.replay(committed[index], "earlier", false)...)
		written = append(written, run.replay(refused[index], "earlier", true)...)
	}
	approvals = nil
	for index, doc := range copies {
		if run.file.Inputs[index].Approve {
			approvals = append(approvals, run.approvedRoom(doc, "earlier"))
		}
	}
	rollback := []string{"unchanged-reupload", "byte-identical-replace", "doc-edit", "old-page-append", "genuine-deletion-by-room-update", "genuine-deletion-by-doc-edit", "unrelated-append"}
	written = append(written, run.writes([]string{"earlier"}, []string{"earlier"}, rollback, false)...)
	for _, approval := range approvals {
		run.idle(approval)
	}
	run.settle(written)
	run.cold(written, []string{"earlier"})
}

// Route B's and route C's activation: the earlier build alone, its stop, the current build alone
// on the same database, and the rollback to the earlier build alone. Each phase submits the texts
// a page or a client of either build holds through every route, and reads back.
func TestAWriterChangeCrossesACutover(t *testing.T) {
	file := writerTransitionLoad(t)
	run := writerTransitionNewRun(t, file)
	defer run.report()
	earlierControls := []string{"unchanged-reupload", "genuine-deletion-by-room-update", "genuine-deletion-by-doc-edit"}
	cutoverControls := []string{"unchanged-reupload", "old-page-append", "genuine-deletion-by-room-update", "genuine-deletion-by-doc-edit"}
	rollbackControls := []string{"genuine-deletion-by-room-update", "genuine-deletion-by-doc-edit", "unrelated-append"}
	var slots []writerTransitionSlot
	for _, control := range earlierControls {
		slots = append(slots, writerTransitionSlot{"earlier-alone", control, "earlier"})
	}
	for _, control := range cutoverControls {
		slots = append(slots, writerTransitionSlot{"cutover", control, "current"})
	}
	for _, control := range rollbackControls {
		slots = append(slots, writerTransitionSlot{"rollback", control, "earlier"})
	}
	copies := run.seedAll(slots)

	run.phase = "earlier-alone"
	earlier := []string{"earlier"}
	var written []*writerTransitionDocument
	for index := range run.file.Inputs {
		written = append(written, run.controls(&run.file.Inputs[index], "earlier", earlier, earlierControls)...)
	}
	run.settle(written)
	run.readAll(written, earlier, writerTransitionServed)
	lost := run.keys(func(input *writerTransitionInput) string {
		text, _ := run.copyText(input, "earlier-live-text")
		return text
	}, "keyed-lost-at-the-stop", "earlier")
	refused := run.keys(run.rendered, "keyed-refused", "earlier")
	pages := run.seedPages("earlier")
	kept := run.returning(pages, "earlier")
	run.stop("earlier")

	run.start("current")
	run.phase = "cutover"
	current := []string{"current"}
	for _, doc := range copies {
		doc.phase, doc.route, doc.copy = run.phase, "current-reads", "seeded-on-earlier"
		run.read(doc, "current", "after-other", true)
		run.capture(doc, "current")
	}
	written = run.returned(kept, "earlier", "current", current)
	for index := range lost {
		written = append(written, run.replay(lost[index], "current", false)...)
		written = append(written, run.replay(refused[index], "current", true)...)
	}
	written = append(written, run.writes(current, current, cutoverControls, true)...)
	pages = run.seedPages("current")
	run.cold(written, current)

	kept = run.returning(pages, "current")
	run.stop("current")
	run.start("earlier")
	run.phase = "rollback"
	written = run.returned(kept, "current", "earlier", earlier)
	written = append(written, run.writes(earlier, earlier, rollbackControls, false)...)
	run.cold(written, earlier)
}

// writerTransitionComparison feeds the cells' comparison an authored tree and the same tree
// without its empty first paragraph, and requires a failure that names the difference: no helper
// that drops an empty paragraph stands between a read and its tree.
func writerTransitionComparison(t *testing.T, file writerTransitionFile) {
	for _, input := range file.Inputs {
		withEmpty := writerTransitionFirstEmpty(input.expected)
		if withEmpty == nil {
			continue
		}
		t.Run(input.Name, func(t *testing.T) {
			if difference := writerTransitionMatch([]*pmdoc.Node{input.expected}, input.expected); difference != "" {
				t.Fatalf("the authored tree differs from itself: %s", difference)
			}
			without := writerTransitionClone(input.expected)
			item := writerTransitionFirstEmpty(without)
			item.Children = item.Children[1:]
			difference := writerTransitionMatch([]*pmdoc.Node{input.expected}, without)
			if !strings.Contains(difference, "empty paragraph") {
				t.Fatalf("the comparison passes the tree without its empty first paragraph, or does not name it: %q", difference)
			}
			t.Logf("%s", difference)
		})
	}
}

// writerTransitionFirstEmpty is the first list item of tree whose first child is an empty
// paragraph followed by another child, or nil.
func writerTransitionFirstEmpty(tree *pmdoc.Node) *pmdoc.Node {
	if tree.Type == "list_item" && len(tree.Children) > 1 && tree.Children[0].Type == "paragraph" && len(tree.Children[0].Children) == 0 {
		return tree
	}
	for _, child := range tree.Children {
		if found := writerTransitionFirstEmpty(child); found != nil {
			return found
		}
	}
	return nil
}
