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
	ChangeMarker   string `json:"change_marker"`
	PMarker        string `json:"p_marker"`
	FallbackMarker string `json:"fallback_marker"`
	OwnCopyMarker  string `json:"own_copy_marker"`
	// OwnLossLimit names the root's list of the other failing cells, under which a refusal or an
	// unreadable read of an own_loss copy's bytes is the earlier build's own loss where that build
	// refuses or cannot read the same bytes; empty, the limit does not hold.
	OwnLossLimit string                      `json:"own_loss_limit"`
	Admitted     []writerTransitionAdmission `json:"admitted"`
	Inputs       []writerTransitionInput     `json:"inputs"`
	// SharedWritings are the earlier builds' browser writings of the shared set's inputs, by input
	// name and then by commit. They live here, not in the shared file, because the record task's
	// script regenerates that file whole.
	SharedWritings map[string]map[string]writerTransitionWritings `json:"shared_writings"`

	// shared is the shared input set row A adds where DISPATCH_WRITER_TRANSITION_SHARED_INPUTS
	// names it.
	shared *writerTransitionShared
}

// writerTransitionShared is the shared input set (pmdoc/testdata/twobuild-shared-inputs.json): the
// head and main commits its generator ran at, and its inputs.
type writerTransitionShared struct {
	Recorded struct {
		Head string `json:"head"`
		Main string `json:"main"`
	} `json:"recorded"`
	Inputs []writerTransitionInput `json:"inputs"`

	path string
}

// writerTransitionMark is a cell of a shared input whose reading c-writer-trees leaves unasserted:
// the head's writer whose writing it reads (go, live or headless), the reader (parse,
// parseForWrite or engine), the path of the subtree it leaves out, and the sentence that leaves it.
type writerTransitionMark struct {
	Writer   string `json:"writer"`
	Reader   string `json:"reader"`
	Path     string `json:"path"`
	Sentence string `json:"sentence"`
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

type writerTransitionVersionBaseline struct {
	Commit   string          `json:"commit"`
	Input    string          `json:"input"`
	Markdown *string         `json:"markdown"`
	Expected json.RawMessage `json:"expected"`

	tree *pmdoc.Node
}

type writerTransitionInput struct {
	Name             string                                     `json:"name"`
	Seed             json.RawMessage                            `json:"seed"`
	Inline           *writerTransitionInline                    `json:"inline"`
	Expected         json.RawMessage                            `json:"expected"`
	Allowed          []json.RawMessage                          `json:"allowed"`
	Delete           []int                                      `json:"delete"`
	DeleteCount      int                                        `json:"delete_count"`
	Deleted          json.RawMessage                            `json:"deleted"`
	RoomExpected     json.RawMessage                            `json:"room_expected"`
	RoomDeleted      json.RawMessage                            `json:"room_deleted"`
	RoomAllowed      []writerTransitionRoomAllowance            `json:"room_allowed"`
	Approve          bool                                       `json:"approve"`
	PCase            bool                                       `json:"p_case"`
	FallbackCase     bool                                       `json:"fallback_case"`
	RecordedControl  bool                                       `json:"recorded_control"`
	DeletionVersion  map[string]string                          `json:"deletion_version"`
	VersionBaselines map[string]writerTransitionVersionBaseline `json:"version_baselines"`
	FallbackEarlier  map[string]string                          `json:"fallback_earlier"`
	OwnLoss          map[string]map[string]string               `json:"own_loss"`
	OwnCopyLineFeed  string                                     `json:"own_copy_line_feed"`
	POpen            string                                     `json:"p_open"`
	PreviousWritings map[string]writerTransitionWritings        `json:"previous_writings"`
	CurrentWritings  map[string]writerTransitionWritings        `json:"current_writings"`
	Unasserted       []writerTransitionMark                     `json:"unasserted"`
	// ExpectedByWriter holds a writer's (go, live or headless) readings to its tree alone, in place
	// of expected and allowed.
	ExpectedByWriter map[string]json.RawMessage `json:"expected_by_writer"`

	seed, expected, roomExpected, deleted, roomDeleted *pmdoc.Node
	allowed                                            []*pmdoc.Node
	expectedByWriter                                   map[string]*pmdoc.Node
	// otherSeed and otherExpected are a task's seed and expected tree with the other checked
	// state; afterOnly is deleted as a plain item.
	otherSeed, otherExpected, afterOnly *pmdoc.Node
	// measured are each own_loss entry's copies, by its key.
	measured map[string][]writerTransitionMeasured
	// inlineDeletion is whether the deletion control removes inline nodes, which a doc-edit,
	// deleting blocks, cannot name: such a deletion runs by room update alone.
	inlineDeletion bool
}

// writerTransitionInline is one of LINUX-3461's old-client inputs: text, canonical on the
// predecessor, that only the inline `dispatch artifact` route writes, by client's command.
type writerTransitionInline struct {
	Text   string `json:"text"`
	Client string `json:"client"`
}

// writerTransitionMeasured is a copy the earlier build's writer made, measured before the run: its
// name (a copy, or the route of a host document holding the seed), its bytes, and their reading,
// nil where they do not read.
type writerTransitionMeasured struct {
	name, text string
	tree       *pmdoc.Node
}

// writerTransitionOwnLossCopies are the names an own_loss entry gives its measured texts: the
// earlier build's copies of the seed, its rendering of the tree this change's build stores (the
// text its own-result cells send it), and the host document holding the seed of each route that
// writes into one.
var writerTransitionOwnLossCopies = []string{"earlier-live-text", "earlier-version-download", "earlier-rendering", "previous-live", "previous-headless", "insert", "block-replace", "suggestion-accept"}

// writerTransitionRoomAllowance is a room tree that a block the writer build wrote through one of
// routes may hold beside the Markdown readings, for reason.
type writerTransitionRoomAllowance struct {
	Routes []string        `json:"routes"`
	Writer string          `json:"writer"`
	Tree   json.RawMessage `json:"tree"`
	Reason string          `json:"reason"`

	tree *pmdoc.Node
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

// writerTransitionTasked reads raw as writerTransitionDecode does, after change has rewritten the
// attributes of each list item; task answers whether one of them held a checked state.
func writerTransitionTasked(raw json.RawMessage, change func(attrs map[string]any)) (tree *pmdoc.Node, task bool, err error) {
	var node writerTransitionNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, false, err
	}
	var walk func(node *writerTransitionNode)
	walk = func(node *writerTransitionNode) {
		if node.Type == "list_item" && node.Attrs != nil {
			if _, held := node.Attrs["checked"].(bool); held {
				task = true
			}
			change(node.Attrs)
		}
		for index := range node.Content {
			walk(&node.Content[index])
		}
	}
	walk(&node)
	changed, err := json.Marshal(node)
	if err != nil {
		return nil, false, err
	}
	tree, err = writerTransitionDecode(changed)
	return tree, task, err
}

// writerTransitionLoad reads the witness's input file, and with withShared, row A's, the shared input
// set that DISPATCH_WRITER_TRANSITION_SHARED_INPUTS names, where it names one.
func writerTransitionLoad(t *testing.T, withShared bool) writerTransitionFile {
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
		t.Fatalf("%s: change_marker %q must be the base name of a file of pmdoc/testdata/corpus or pmdoc/testdata/corpus-display", path, file.ChangeMarker)
	}
	for member, marker := range map[string]string{"p_marker": file.PMarker, "fallback_marker": file.FallbackMarker, "own_copy_marker": file.OwnCopyMarker} {
		if filepath.Base(marker) != marker && marker != "" {
			t.Fatalf("%s: %s %q must be empty or the base name of a file of pmdoc/testdata/corpus or text/testdata", path, member, marker)
		}
	}
	if file.OwnLossLimit != "" && !strings.HasPrefix(file.OwnLossLimit, "dispatch://LINUX-2406/") {
		t.Fatalf("%s: own_loss_limit %q must be empty or name LINUX-2406's list of the other failing cells", path, file.OwnLossLimit)
	}
	if len(file.Inputs) == 0 {
		t.Fatalf("%s holds no input", path)
	}
	if sharedPath := os.Getenv("DISPATCH_WRITER_TRANSITION_SHARED_INPUTS"); withShared && sharedPath != "" {
		raw, err := os.ReadFile(sharedPath)
		if err != nil {
			t.Fatalf("read the shared input set: %v", err)
		}
		shared := &writerTransitionShared{path: sharedPath}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(shared); err != nil {
			t.Fatalf("decode %s: %v", sharedPath, err)
		}
		if file.Inputs, err = writerTransitionJoin(file.Inputs, shared.Inputs, file.SharedWritings); err != nil {
			t.Fatalf("%s and %s: %v", path, sharedPath, err)
		}
		file.shared = shared
	}
	names := map[string]bool{}
	for index := range file.Inputs {
		input := &file.Inputs[index]
		if input.Name == "" || strings.Trim(input.Name, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" || names[input.Name] {
			t.Fatalf("%s: input name %q is empty, repeated or holds more than lower-case letters, digits and -", path, input.Name)
		}
		names[input.Name] = true
		for _, mark := range input.Unasserted {
			if !slices.Contains([]string{"go", "live", "headless"}, mark.Writer) || !slices.Contains([]string{"parse", "parseForWrite", "engine"}, mark.Reader) ||
				mark.Sentence == "" || strings.Trim(mark.Path, "0123456789.") != "" {
				t.Fatalf("%s: input %s: unasserted mark %+v names no writer (go, live, headless), reader (parse, parseForWrite, engine), dotted path or sentence", path, input.Name, mark)
			}
		}
		decode := func(member string, raw json.RawMessage) *pmdoc.Node {
			tree, err := writerTransitionDecode(raw)
			if err != nil {
				t.Fatalf("%s: input %s: %s: %v", path, input.Name, member, err)
			}
			return tree
		}
		keyed := func(member string, entries map[string]string, values ...string) {
			for key, value := range entries {
				validKey := writerTransitionEarlierKey(key) || key == "carrying"
				if earlier, deleting, routed := strings.Cut(key, "/"); member == "deletion_version" && routed {
					validKey = (len(earlier) == 40 && slices.Contains([]string{"genuine-deletion-by-room-update", "genuine-deletion-by-doc-edit"}, deleting)) ||
						(writerTransitionEarlierKey(earlier) && deleting == "carrying")
				}
				if !validKey || !slices.Contains(values, value) {
					t.Fatalf("%s: input %s: %s entry %q: %q; a key is a full commit, gate-open or carrying (deletion_version also takes a running commit/deletion route, and an earlier key/carrying for a deletion a build carrying the change makes), a value one of %v", path, input.Name, member, key, value, values)
				}
			}
		}
		keyed("deletion_version", input.DeletionVersion, "none", "deleted")
		keyed("fallback_earlier", input.FallbackEarlier, "keeps", "takes")
		if !slices.Contains([]string{"", "keeps", "takes"}, input.OwnCopyLineFeed) {
			t.Fatalf("%s: input %s: own_copy_line_feed %q is neither keeps nor takes", path, input.Name, input.OwnCopyLineFeed)
		}
		for key, copies := range input.OwnLoss {
			if !writerTransitionEarlierKey(key) || len(copies) == 0 {
				t.Fatalf("%s: input %s: own_loss is keyed by %q, not a full commit or gate-open, or measures no copy", path, input.Name, key)
			}
			if input.measured == nil {
				input.measured = map[string][]writerTransitionMeasured{}
			}
			for _, name := range writerTransitionOwnLossCopies {
				text, measured := copies[name]
				if !measured {
					continue
				}
				copy := writerTransitionMeasured{name: name, text: text}
				if tree, err := pmdoc.Parse(text); err == nil {
					copy.tree = tree
				}
				input.measured[key] = append(input.measured[key], copy)
			}
			if len(input.measured[key]) != len(copies) {
				t.Fatalf("%s: input %s: own_loss entry %q names a copy outside %v", path, input.Name, key, writerTransitionOwnLossCopies)
			}
		}
		if input.Inline != nil {
			if input.Inline.Text == "" || input.Inline.Client == "" || len(input.Seed) > 0 || len(input.Expected) > 0 || len(input.Deleted) > 0 || input.PCase || input.FallbackCase || input.Approve || input.OwnCopyLineFeed != "" {
				t.Fatalf("%s: input %s: an inline input holds its text and client and no tree, control or approval", path, input.Name)
			}
			// The authored tree of an old client's text is the reading of its exact bytes.
			var err error
			if input.expected, err = pmdoc.Parse(input.Inline.Text); err != nil {
				t.Fatalf("%s: input %s: the inline text does not read: %v", path, input.Name, err)
			}
			input.roomExpected = input.expected
			continue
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
		for writer, tree := range input.ExpectedByWriter {
			if !slices.Contains([]string{"go", "live", "headless"}, writer) {
				t.Fatalf("%s: input %s: expected_by_writer names %q, not go, live or headless", path, input.Name, writer)
			}
			if input.expectedByWriter == nil {
				input.expectedByWriter = map[string]*pmdoc.Node{}
			}
			input.expectedByWriter[writer] = decode("expected_by_writer "+writer, tree)
		}
		for index := range input.RoomAllowed {
			allowance := &input.RoomAllowed[index]
			if len(allowance.Routes) == 0 || (allowance.Writer != "earlier" && allowance.Writer != "current") || allowance.Reason == "" {
				t.Fatalf("%s: input %s: a room_allowed entry names its routes, its writer (earlier or current) and its reason", path, input.Name)
			}
			allowance.tree = decode("room_allowed", allowance.Tree)
		}
		if input.DeleteCount == 0 {
			input.DeleteCount = 1
		}
		if len(input.Deleted) > 0 {
			parent, err := writerTransitionAt(input.seed, input.Delete[:max(len(input.Delete)-1, 0)])
			if err == nil && (len(input.Delete) == 0 || input.DeleteCount < 1 || input.Delete[len(input.Delete)-1] < 0 || input.Delete[len(input.Delete)-1]+input.DeleteCount > len(parent.Children)) {
				err = fmt.Errorf("the seed holds no %d nodes from %v", input.DeleteCount, input.Delete)
			}
			if err != nil {
				t.Fatalf("%s: input %s: delete: %v", path, input.Name, err)
			}
			input.deleted = decode("deleted", input.Deleted)
			input.inlineDeletion = parent.Type == "paragraph" || parent.Type == "heading"
			input.roomDeleted = input.deleted
			if len(input.RoomDeleted) > 0 {
				input.roomDeleted = decode("room_deleted", input.RoomDeleted)
			}
			plain, _, err := writerTransitionTasked(input.Deleted, func(attrs map[string]any) { delete(attrs, "checked") })
			if err != nil {
				t.Fatalf("%s: input %s: deleted as a plain item: %v", path, input.Name, err)
			}
			input.afterOnly = plain
			for key, baseline := range input.VersionBaselines {
				if len(baseline.Commit) != 40 || baseline.Input != input.Name || (key != baseline.Commit && key != "carrying" && key != "gate-open") || baseline.Markdown == nil || len(baseline.Expected) == 0 {
					t.Fatalf("%s: input %s: version_baselines entry %q needs its full producer commit, exact input, markdown and expected reading", path, input.Name, key)
				}
				baseline.tree = decode("version_baselines "+key+" expected", baseline.Expected)
				input.VersionBaselines[key] = baseline
			}
		} else if len(input.Delete) > 0 || len(input.RoomDeleted) > 0 || input.DeletionVersion != nil || input.VersionBaselines != nil {
			t.Fatalf("%s: input %s names delete, room_deleted, deletion_version or version_baselines without deleted", path, input.Name)
		}
		if (input.PCase && input.FallbackCase) || (input.RecordedControl && (input.PCase || input.FallbackCase)) || (input.FallbackEarlier != nil && (input.PCase || input.RecordedControl)) || ((input.PCase || input.FallbackCase) && input.deleted == nil) {
			t.Fatalf("%s: input %s: p_case, fallback_case and recorded_control exclude each other, p_case and fallback_case need deleted, and fallback_earlier excludes p_case and recorded_control", path, input.Name)
		}
		flip := func(attrs map[string]any) {
			if checked, ok := attrs["checked"].(bool); ok {
				attrs["checked"] = !checked
			}
		}
		if input.PCase {
			other, task, err := writerTransitionTasked(input.Seed, flip)
			if err == nil && task {
				input.otherSeed = other
				input.otherExpected, _, err = writerTransitionTasked(input.Expected, flip)
			}
			if err != nil {
				t.Fatalf("%s: input %s: the task with the other checked state: %v", path, input.Name, err)
			}
		}
		for key := range input.PreviousWritings {
			if !writerTransitionEarlierKey(key) {
				t.Fatalf("%s: input %s: previous_writings is keyed by %q, not a full commit or gate-open", path, input.Name, key)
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

// writerTransitionJoin is the default file's inputs and then the shared set's, each shared input
// holding the earlier builds' writings shared_writings records for it. A name that stands twice
// across both files is refused. An entry for an input the set lacks is left unread, so that a part
// of the set runs alone.
func writerTransitionJoin(defaults, shared []writerTransitionInput, writings map[string]map[string]writerTransitionWritings) ([]writerTransitionInput, error) {
	names := map[string]bool{}
	for _, input := range defaults {
		names[input.Name] = true
	}
	joined := slices.Clone(defaults)
	for _, input := range shared {
		if names[input.Name] {
			return nil, fmt.Errorf("the input name %q stands twice across both files", input.Name)
		}
		names[input.Name] = true
		input.PreviousWritings = writings[input.Name]
		joined = append(joined, input)
	}
	return joined, nil
}

// writerTransitionSharedNote names the commits the shared set records and the head this run is at,
// which the run does not check against each other.
func writerTransitionSharedNote(shared *writerTransitionShared, head string) string {
	return fmt.Sprintf("the shared input set %s, %d inputs, recorded at head %s and main %s; this run is at %s",
		shared.path, len(shared.Inputs), shared.Recorded.Head, shared.Recorded.Main, head)
}

// writerTransitionEarlierKey answers whether key names an earlier build in the input file: its full
// commit, or gate-open, the selector for an earlier build that holds p_marker and lacks
// change_marker whose own commit no key names.
func writerTransitionEarlierKey(key string) bool {
	return len(key) == 40 || key == "gate-open"
}

// writerTransitionSelect is the key of an earlier-build entry the run reads, given has, whether the
// file holds a key: carrying beside an earlier build that carries the change; else the earlier
// build's full commit where the file holds it; else gate-open in a gate-open pairing where the file
// holds that; else the commit, which then names the missing entry.
func writerTransitionSelect(has func(key string) bool, commit string, carries, gateOpen bool) string {
	switch {
	case carries:
		return "carrying"
	case !has(commit) && gateOpen && has("gate-open"):
		return "gate-open"
	}
	return commit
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

// writerTransitionWritten is the want of a document whose input blocks the operation wrote from
// copy, with before's and after's blocks beside them.
func writerTransitionWritten(input *writerTransitionInput, copy string, before, after []*pmdoc.Node) writerTransitionWant {
	var trees []*pmdoc.Node
	for _, tree := range input.expectedFor(copy) {
		trees = append(trees, writerTransitionWith(tree, before, after))
	}
	return writerTransitionWant{markdown: trees, room: trees}
}

// writerTransitionUntouched is the want of a document whose input blocks no route wrote: a room
// update, an edit of another block, or a write the build answered as unchanged, none of which
// settles the room's list attributes.
func writerTransitionUntouched(input *writerTransitionInput, copy string, after []*pmdoc.Node) writerTransitionWant {
	want := writerTransitionWritten(input, copy, nil, after)
	want.room = []*pmdoc.Node{writerTransitionWith(input.roomExpected, nil, after)}
	return want
}

// writerTransitionCopyWriter is the writer whose writing each browser copy holds; every other copy,
// and a document a room holds, is a build's Go writing.
var writerTransitionCopyWriter = map[string]string{"current-live": "live", "previous-live": "live", "current-headless": "headless", "previous-headless": "headless"}

// expectedFor is each tree a reading of a document written from copy may give: for each writer
// whose writing copy holds, its expected_by_writer tree where the input has one, else expected
// and allowed.
func (input *writerTransitionInput) expectedFor(copy string) []*pmdoc.Node {
	names, _, _ := strings.Cut(copy, "-to-")
	writers := map[string]bool{}
	for _, name := range strings.Split(names, "+") {
		writer, browser := writerTransitionCopyWriter[name]
		if !browser {
			writer = "go"
		}
		writers[writer] = true
	}
	var trees []*pmdoc.Node
	general := false
	for _, writer := range []string{"go", "live", "headless"} {
		if !writers[writer] {
			continue
		}
		if tree, held := input.expectedByWriter[writer]; held {
			trees = append(trees, tree)
		} else {
			general = true
		}
	}
	if general {
		trees = append(append(trees, input.expected), input.allowed...)
	}
	return trees
}

// writerTransitionWantOf is the want of a document every read of which must give tree, an
// authored tree other than the input's expected one, with after's blocks behind it.
func writerTransitionWantOf(tree *pmdoc.Node, after []*pmdoc.Node) writerTransitionWant {
	with := []*pmdoc.Node{writerTransitionWith(tree, nil, after)}
	return writerTransitionWant{markdown: with, room: with}
}

// roomAllowedFor is each room tree the input allows a block that writer wrote through route to
// hold, with before's blocks ahead of it and after's behind it.
func (input *writerTransitionInput) roomAllowedFor(route, writer string, before, after []*pmdoc.Node) []*pmdoc.Node {
	var trees []*pmdoc.Node
	for _, allowance := range input.RoomAllowed {
		if allowance.Writer == writer && slices.Contains(allowance.Routes, route) {
			trees = append(trees, writerTransitionWith(allowance.tree, before, after))
		}
	}
	return trees
}

// ───── cells ────────────────────────────────────────────────────────────────

type writerTransitionCell struct {
	phase, route, input, group, copy   string
	mode, build, read                  string
	outcome, detail, skip              string
	evidence                           bool
	prerequisite, class1, knownOutcome bool
	// ownLoss and recorded are the evidence kinds, beside class1, that the gate-open pairing still
	// excuses in row A: the earlier build's own loss and a recorded control.
	ownLoss, recorded bool
	// stored marks a refusal after which the run found the document, a version or its text stored.
	stored bool
	// writer is the build whose write the document last took, doc its id, and kept whether it is a
	// kept outcome's upload; authored is input where the document's authored tree is the input's
	// alone, host where it is the input behind the host paragraph of an insert, a block replace or
	// an accepted suggestion, and empty otherwise; newWriting marks a document written from this
	// change's writing where it differs from every copy of the earlier build.
	writer, doc, authored string
	kept, newWriting      bool
	// text is the bytes the cell sent or was served, tree their reading, and number the version a
	// version read asked for; unserved marks a version read the build answered with a refusal.
	text     string
	tree     *pmdoc.Node
	number   int
	unserved bool
}

// writerTransitionHostRoutes are the routes that write a copy into a host document.
var writerTransitionHostRoutes = []string{"insert", "block-replace", "suggestion-accept"}

// cellOf is a cell of doc's read on build in mode; a response's bytes are the text doc was sent.
func (doc *writerTransitionDocument) cellOf(mode, build, read, outcome, detail string) writerTransitionCell {
	authored := ""
	if doc.input.expected != nil && len(doc.want.markdown) > 0 {
		authoredTree := doc.input.expectedFor(doc.copy)[0]
		switch {
		case writerTransitionDifference(authoredTree, doc.want.markdown[0]) == "":
			authored = "input"
		case slices.Contains(writerTransitionHostRoutes, doc.route) &&
			writerTransitionDifference(writerTransitionWith(authoredTree, []*pmdoc.Node{writerTransitionParagraph("Host.")}, nil), doc.want.markdown[0]) == "":
			authored = "host"
		}
	}
	cell := writerTransitionCell{phase: doc.phase, route: doc.route, input: doc.input.Name, group: doc.group, copy: doc.copy,
		mode: mode, build: build, read: read, outcome: outcome, detail: detail, writer: doc.writer, doc: doc.id, authored: authored, kept: doc.kept, newWriting: doc.newWriting}
	if read == "response" {
		cell.text = doc.text
	}
	return cell
}

func (run *writerTransitionRun) add(doc *writerTransitionDocument, mode, build, read, outcome, detail string) {
	run.cell(run.classified(doc, doc.cellOf(mode, build, read, outcome, detail)))
}

// classified applies doc's standing to cell, and, beside an earlier build that lacks the change and
// before the consumer-readiness gate opens, the R1 ruling's own loss of the earlier build.
func (run *writerTransitionRun) classified(doc *writerTransitionDocument, cell writerTransitionCell) writerTransitionCell {
	cell = doc.mark(cell)
	if run.earlierLoss(doc, cell) {
		cell.evidence = true
		cell.outcome = "the earlier build's own loss of a shape the R1 ruling adds, recorded as evidence: " + cell.outcome
	}
	return cell
}

// earlierLoss answers whether a failing cell of an input the R1 ruling adds is the earlier build's
// own loss: beside an earlier build that lacks the change, a read of a document whose content is
// that build's writing, seeded by it or written from its copies, and holds no writing of the
// current build. Every other cell, and every read of the current build's writing on either build,
// stays graded. In the gate-open pairing block release's own-loss rule applies instead (verdict).
func (run *writerTransitionRun) earlierLoss(doc *writerTransitionDocument, cell writerTransitionCell) bool {
	earlierWriting := doc.writer == "earlier" || strings.HasPrefix(doc.copy, "earlier-") || strings.HasPrefix(doc.copy, "previous-")
	return doc.input.RecordedControl && len(doc.evidenceTrees) == 0 && !run.self && !run.earlierCarries && !run.gateOpen && !cell.evidence && cell.skip == "" && cell.outcome != "" &&
		!strings.HasPrefix(cell.outcome, "not observed") && earlierWriting &&
		!strings.Contains(doc.copy, "current-live") && !strings.Contains(doc.copy, "current-headless")
}

// writerTransitionVersionReads are the reads of a saved version and of the versions a write made.
var writerTransitionVersionReads = []string{"version", "version-bytes", "version-json", "version-json-blocks", "version-number", "version-count", "automatic-version"}

// mark applies doc's standing to a cell of it: a named skip of its version reads, or evidence
// rather than a preservation pass. A read the phase took and could not observe fails as it is.
func (doc *writerTransitionDocument) mark(cell writerTransitionCell) writerTransitionCell {
	if doc.versionSkip != "" && slices.Contains(writerTransitionVersionReads, cell.read) {
		cell.skip = doc.versionSkip
		return cell
	}
	if (doc.prerequisite || len(doc.evidenceTrees) != 0) && cell.outcome != "" && !cell.knownOutcome &&
		!(cell.read == "approval" && strings.HasPrefix(cell.outcome, "the approval ")) &&
		!(cell.read == "version-number" && strings.HasPrefix(doc.route, "genuine-deletion") && strings.HasPrefix(cell.outcome, "the deletion wrote")) {
		return cell
	}
	if !strings.HasPrefix(cell.outcome, "not observed") && doc.evidence != "" && (doc.evidenceReads == nil || slices.Contains(doc.evidenceReads, cell.read)) &&
		(cell.outcome != "" || strings.HasPrefix(doc.route, "own-copy")) {
		cell.evidence = true
		cell.prerequisite = doc.prerequisite
		cell.recorded = doc.recorded
		if cell.outcome == "" {
			cell.outcome = "the expected outcome was observed"
		}
		cell.outcome = doc.evidence + ": " + cell.outcome
	}
	return cell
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
	if run.file.shared != nil {
		run.t.Log(writerTransitionSharedNote(run.file.shared, run.currentCommit))
	}
}

func (run *writerTransitionRun) judge(t *testing.T, cell writerTransitionCell) {
	label := cell.label(run)
	if cell.detail != "" {
		t.Logf("%s: %s", label, cell.detail)
	}
	switch verdict, message := run.verdict(cell); verdict {
	case "skip":
		t.Skip(message)
	case "fail":
		t.Errorf("%s: %s", label, message)
	default:
		if message != "" {
			t.Logf("%s, %s", label, message)
		}
	}
}

// label names cell's input, mode, route, copy, build and read, as each failure and log line does.
func (cell writerTransitionCell) label(run *writerTransitionRun) string {
	return fmt.Sprintf("input %s, mode %s, route %s, copy %s, build %s (%s), read %s", cell.input, cell.mode, cell.route, cell.copy, cell.build, run.buildName(cell.build), cell.read)
}

// name is cell's subtest, as report names it.
func (cell writerTransitionCell) name() string {
	parts := []string{cell.phase}
	if cell.mode == "cold" {
		parts = append(parts, "cold-reads")
	}
	parts = append(parts, cell.route, cell.input)
	if cell.group != "" {
		parts = append(parts, cell.group)
	}
	copy := cell.copy
	if copy == "" {
		copy = "document"
	}
	return strings.Join(append(parts, copy, cell.mode+"-"+cell.build+"-"+cell.read), "/")
}

// verdict is how judge grades cell: skip, fail or pass, and the message it reports.
func (run *writerTransitionRun) verdict(cell writerTransitionCell) (string, string) {
	switch {
	case cell.skip != "" && run.gateOpen:
		return "fail", "a missing entry or capture fails the cell in the gate-open pairing, never a skip: " + cell.skip
	case cell.skip != "":
		return "skip", cell.skip
	}
	if mark, marked := run.markOf(cell); marked && !cell.stored {
		observed := cell.outcome
		if observed == "" {
			observed = "the authored tree"
		}
		return "pass", fmt.Sprintf("marked evidence, which the release check does not grade: left unasserted by its mark, writer %s, reader %s, path %q (%s); observed: %s", mark.Writer, mark.Reader, mark.Path, mark.Sentence, observed)
	}
	switch {
	case cell.outcome == "":
		return "pass", ""
	case cell.stored && !run.cutoverEvidence():
		return "fail", cell.outcome
	case cell.evidence && run.evidenceAllowed(cell):
		if reason := run.unexcused(cell); reason != "" {
			return "fail", reason + ": " + cell.outcome
		}
		return "pass", "recorded as evidence: " + cell.outcome
	case run.cutoverEvidence():
		return "pass", "recorded as evidence beside an earlier build that lacks the change: " + cell.outcome
	}
	if message, loss := run.gateOpenOwnLoss(cell); loss {
		return "pass", message + ": " + cell.outcome
	}
	if message, excepted := run.exception(cell); excepted {
		return "pass", message + ": " + cell.outcome
	}
	if !run.self && !run.earlierCarries {
		for _, admitted := range run.file.Admitted {
			if admitted.Input == cell.input && admitted.Mode == cell.mode && admitted.Route == cell.route && admitted.Read == cell.read && admitted.Build == cell.build && admitted.Outcome == cell.outcome {
				return "pass", "admitted: " + cell.outcome
			}
		}
	}
	return "fail", cell.outcome
}

// cutoverEvidence reports whether every failing cell of the run is evidence: row B's beside an earlier
// build that lacks the change. Beside one that carries it, every cell of both rows is graded.
func (run *writerTransitionRun) cutoverEvidence() bool {
	return run.cutover && !run.self && !run.earlierCarries
}

// writerTransitionMarkedCopies are the current build's copies whose writing a mark's writer names.
var writerTransitionMarkedCopies = map[string]string{"go": "current-live-text", "live": "current-live", "headless": "current-headless"}

// markOf answers the mark of the shared input that leaves cell unasserted. Only a reading cell is
// marked: a write's answer, its refusal included, and every count stay graded. A marked cell holds
// the head's marked reading of the marked writer's copy: under reader parse, a read on the current
// build of exactly that copy's bytes; under parseForWrite, a read of a document that copy's write
// to the current build stored, and was not since written by the other build, since every read of
// it holds what that write parsed. The witness takes no reading of the browser engine, so an
// engine mark leaves no cell of it unasserted.
func (run *writerTransitionRun) markOf(cell writerTransitionCell) (writerTransitionMark, bool) {
	if !slices.Contains(writerTransitionTextReads, cell.read) && cell.read != "room" {
		return writerTransitionMark{}, false
	}
	for _, mark := range run.marks[cell.input] {
		name := writerTransitionMarkedCopies[mark.Writer]
		switch mark.Reader {
		case "parse":
			if cell.build != "current" || cell.read == "room" {
				continue
			}
			for _, copy := range run.copies[cell.input] {
				if copy.skip == "" && slices.Contains(copy.names, name) && cell.text == copy.text {
					return mark, true
				}
			}
		case "parseForWrite":
			names, target, _ := strings.Cut(cell.copy, "-to-")
			if strings.HasPrefix(target, "current") && cell.writer == "current" && slices.Contains(strings.Split(names, "+"), name) {
				return mark, true
			}
		}
	}
	return writerTransitionMark{}, false
}

// evidenceAllowed keeps predecessor and recorded-control exemptions out of every pairing whose
// earlier build carries the change, including the same-source pairing.
func (run *writerTransitionRun) evidenceAllowed(cell writerTransitionCell) bool {
	return (!run.self && !run.earlierCarries) || cell.prerequisite || cell.class1
}

// unexcused names why the gate-open pairing grades an evidence cell of row A, or answers "": there
// only an own_loss cell, a recorded control and a class-1 record stay evidence, and a class-1 record
// only as narrowed.
func (run *writerTransitionRun) unexcused(cell writerTransitionCell) string {
	switch {
	case !run.gateOpen || run.cutover || cell.ownLoss || cell.recorded:
		return ""
	case cell.class1:
		return run.narrowed(cell)
	}
	return "evidence of a kind the gate-open pairing does not excuse in row A, where only an own_loss cell, a recorded control and a class-1 record stay evidence"
}

// writerTransitionCopyWriters are the builds whose writers made the text of a copy, by the names in
// its label: the earlier build's copies and the version the earlier build stored for a document it
// seeded, which the current build downloads; and the current build's browser and live-text copies.
func writerTransitionCopyWriters(copy string) map[string]bool {
	names, _, _ := strings.Cut(copy, "-to-")
	writers := map[string]bool{}
	for _, name := range strings.Split(names, "+") {
		switch {
		case strings.HasPrefix(name, "earlier-"), strings.HasPrefix(name, "previous-"), name == "current-version-download":
			writers["earlier"] = true
		case strings.HasPrefix(name, "current-live"), strings.HasPrefix(name, "current-headless"):
			writers["current"] = true
		}
	}
	return writers
}

// narrowed answers why a class-1 record does not stand in the gate-open pairing, or "": the inline
// CLI's refusal of text Dispatch would store under another spelling is class 1 only where the build
// whose writer made the text would also store it under another spelling, as its own inline cell of
// the same text shows in this run; a refusal of text that build stores unchanged is graded as a
// refusal by the other build.
func (run *writerTransitionRun) narrowed(cell writerTransitionCell) string {
	writers := writerTransitionCopyWriters(cell.copy)
	if cell.route == "cli-force" {
		// cli-force writes the current build's live text into a seeded document named for its route.
		writers = map[string]bool{"current": true}
	}
	shown := ""
	for _, other := range run.cells {
		if other.input != cell.input || other.route != "inline-cli" || other.read != "response" || other.text != cell.text || !writers[other.build] {
			continue
		}
		if !other.class1 {
			return fmt.Sprintf("graded as a refusal by the other build: the %s build, whose writer made the text, does not refuse it as stored under another spelling (%s)", other.build, other.name())
		}
		shown = other.name()
	}
	if shown == "" {
		return "no inline cell of this run shows whether the build whose writer made the text stores it under another spelling"
	}
	return ""
}

// writerTransitionTextReads are the reads that return stored or served text.
var writerTransitionTextReads = []string{"version", "live", "blocks", "version-json", "version-json-blocks", "description"}

// earlierWriting answers whether the bytes cell reads were made by the earlier build's writer: the
// live text it serves, or a version or text of a document it last wrote or that was written from its
// copies, whichever build stores or serves it. Any other read of a document that holds this change's
// own writing never is.
func (cell writerTransitionCell) earlierWriting() bool {
	if cell.build == "earlier" && (cell.read == "live" || cell.read == "blocks") {
		return true
	}
	writers := writerTransitionCopyWriters(cell.copy)
	return !writers["current"] && (writers["earlier"] || cell.writer == "earlier")
}

// writerTransitionGateOpen answers whether a pairing is the gate-open one: beside an earlier build,
// not this checkout's, that holds p_marker and lacks change_marker.
func writerTransitionGateOpen(self, earlierCarries, earlierHoldsP bool) bool {
	return !self && !earlierCarries && earlierHoldsP
}

// gateOpenOwnLoss answers, in the gate-open pairing's row A, whether a failing cell is the earlier
// build's own loss as block release says, and how it is reported. A read whose bytes the earlier
// build's writer made, byte-equal to a measured copy of the input's own_loss entry and read as that
// copy reads, is its own loss, reported and not graded. While own_loss_limit names the list of the
// other failing cells, so is a refusal or an unreadable read, on either build, of a measured copy's
// bytes, graded against the earlier build's own result for the same bytes in this run, its refusal
// or unreadable read of its own write of them, which the report names; and so is a version this
// change's build refuses to serve, where the earlier build fails to serve the same version. A kept
// outcome, an own copy and a read of this change's own writing never are.
func (run *writerTransitionRun) gateOpenOwnLoss(cell writerTransitionCell) (string, bool) {
	if !run.gateOpen || run.cutover || cell.kept || strings.HasPrefix(cell.route, "own-copy") || !cell.earlierWriting() {
		return "", false
	}
	refusal := cell.read == "response" && strings.HasPrefix(cell.outcome, "refused: ")
	unreadable := strings.HasPrefix(cell.outcome, "served a text that does not read")
	limited := refusal || unreadable || cell.unserved
	if limited && run.file.OwnLossLimit == "" {
		return "", false
	}
	for _, copy := range run.ownLoss[cell.input] {
		// A refusal is of the copy sent; a read of a host document reads the host copy of its route.
		host := slices.Contains(writerTransitionHostRoutes, copy.name)
		if (refusal && host) || (!refusal && host != (cell.authored == "host")) || (host && copy.name != cell.route) {
			continue
		}
		var shows func(other writerTransitionCell) bool
		switch {
		case cell.unserved && cell.text == copy.text:
			shows = func(other writerTransitionCell) bool {
				return other.unserved && other.doc == cell.doc && other.number == cell.number && other.read == cell.read
			}
		case (refusal || unreadable) && cell.text == copy.text:
			shows = func(other writerTransitionCell) bool {
				return other.writer == "earlier" && other.text == copy.text && !other.stored &&
					((other.read == "response" && strings.Contains(other.outcome, "refused: ")) || strings.Contains(other.outcome, "served a text that does not read"))
			}
		case limited || cell.authored == "" || copy.tree == nil || cell.tree == nil || writerTransitionDifference(copy.tree, cell.tree) != "":
			continue
		case cell.read == "room" || (slices.Contains(writerTransitionTextReads, cell.read) && cell.text == copy.text):
			return fmt.Sprintf("the earlier build %s's own loss, its writer's %s copy read as that copy reads (own_loss), recorded as evidence", run.earlierCommit, copy.name), true
		default:
			continue
		}
		if shown, found := run.earlierResult(shows); found {
			return fmt.Sprintf("the earlier build %s's own loss inside the limit of %s, recorded as evidence and graded against its own result for the same bytes in this run (%s)", run.earlierCommit, run.file.OwnLossLimit, shown), true
		}
	}
	return "", false
}

// writerTransitionExceptionRoutes are the routes on which the earlier build's refusal of this
// change's new writing can be the root's exception, by the route whose words its refusal carries:
// the seven witness routes, and the keyed uploads, option 1's control and the inline writes that
// send this change's writing through two of them.
var writerTransitionExceptionRoutes = map[string]string{
	"whole-upload": "whole-upload", "new-spec": "new-spec", "rebuild-with-text": "rebuild-with-text", "insert": "insert", "block-replace": "block-replace",
	"suggestion-accept": "suggestion-accept", "inline-cli": "inline-cli", "keyed-committed": "whole-upload", "keyed-refused": "whole-upload",
	"other-checked-upload": "whole-upload", "cli-force": "inline-cli",
}

// writerTransitionRefusalWords, once set, gives for a route of writerTransitionExceptionRoutes the
// error code main's refusal keeps and the sentences of R9 that the earlier build's refusal of this
// change's new writing carries, read from the definitions that block refusal-message exports. The
// file that sets it lands with that block's merge; until then it is nil.
var writerTransitionRefusalWords func(route string) (code string, sentences []string)

// exception answers, in the gate-open pairing's row A, whether a failing cell is the earlier build's
// refusal of a write of this change's new writing that is the root's exception, and how it is
// reported: on a route of writerTransitionExceptionRoutes, with nothing stored and no version
// written, keeping main's error code and carrying R9's words for its route. Before the head holds
// block refusal-message's merge, whose sentences those words are, such a refusal is evidence that
// names the missing merge. Any other refusal is no exception.
func (run *writerTransitionRun) exception(cell writerTransitionCell) (string, bool) {
	route, covered := writerTransitionExceptionRoutes[cell.route]
	if !run.gateOpen || run.cutover || !covered || cell.build != "earlier" || cell.read != "response" || !cell.newWriting || cell.stored || !strings.HasPrefix(cell.outcome, "refused: ") {
		return "", false
	}
	if writerTransitionRefusalWords == nil {
		return "the earlier build's refusal of this change's new writing, which stored nothing, recorded as evidence: the head lacks the merge of block refusal-message, whose exported sentences the root's exception carries", true
	}
	code, sentences := writerTransitionRefusalWords(route)
	if !strings.Contains(cell.outcome, code) {
		return "", false
	}
	for _, sentence := range sentences {
		if !strings.Contains(cell.outcome, sentence) {
			return "", false
		}
	}
	return "the root's exception: the earlier build refused this change's new writing, stored nothing and carried R9's words for the " + route + " route", true
}

// earlierResult names the first cell of the earlier build that matches, or answers false.
func (run *writerTransitionRun) earlierResult(matches func(other writerTransitionCell) bool) (string, bool) {
	for _, other := range run.cells {
		if other.build == "earlier" && other.skip == "" && matches(other) {
			return other.name(), true
		}
	}
	return "", false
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
	// evidence names why a failing cell of the document, or of its evidenceReads where those are
	// given, is recorded as evidence.
	evidence      string
	evidenceReads []string
	prerequisite  bool
	evidenceTrees []*pmdoc.Node
	// versionSkip is the named skip of the document's version reads.
	versionSkip string
	// approval, where set, is whether every read must find the approval standing at the latest
	// version; versions, where set, is the latest version no automatic path may pass.
	approval *bool
	versions int
	deletion *writerTransitionDeletion
	retained *writerTransitionDeletion
	// kept marks a kept outcome's upload, which the earlier build's own-loss rule never excuses;
	// recorded, a recorded control, held to no kept outcome; newWriting, a document written from
	// this change's writing where it differs from every copy of the earlier build.
	kept, recorded, newWriting bool
	// text is the bytes the document was written from, and priority the priority an old page's
	// description save writes.
	text, priority string
}

// writerTransitionDeletion captures a deletion control's saved version, whose reading is checked
// against an independently pinned producer fixture before the edit, not an authored preservation tree.
type writerTransitionDeletion struct {
	build   string
	number  int
	bytes   string
	version []*pmdoc.Node
}

type writerTransitionRun struct {
	t              *testing.T
	file           writerTransitionFile
	builds         *twoBuilds
	project, issue string
	phase          string
	pages          map[string]pageParameters
	earlierCarries bool
	// currentCarries is whether the current build holds change_marker, which this change's head does
	// and a copied negative control does not.
	currentCarries bool
	// gateOpen is the pairing beside an earlier build that holds p_marker and lacks change_marker:
	// the gate-open build, or a later release before this change merges.
	gateOpen      bool
	earlierCommit string
	currentCommit string
	self          bool
	// cutover is row B's run (TestAWriterChangeCrossesACutover). Beside an earlier build that lacks
	// the change its failing cells are recorded as evidence, for the release check names row A alone;
	// beside one that carries it they are graded as row A's are.
	cutover bool
	// carriesP, carriesFallback and carriesOwnCopy are, by build, whether it holds p_marker,
	// fallback_marker and own_copy_marker.
	carriesP, carriesFallback, carriesOwnCopy map[string]bool
	copies                                    map[string][]writerTransitionCopy
	seeded                                    map[string]*writerTransitionDocument
	uploaded                                  map[string][]*writerTransitionDocument
	// unrelated are the documents of this change's writing that the unrelated edits take, by phase,
	// control and input.
	unrelated map[string]*writerTransitionDocument
	// ownLoss are each input's measured copies of the own_loss entry the run reads.
	ownLoss map[string][]writerTransitionMeasured
	// marks are the unasserted marks of each shared input that holds any.
	marks    map[string][]writerTransitionMark
	mu       sync.Mutex
	cells    []writerTransitionCell
	restarts time.Duration
	started  time.Time
}

// writerTransitionSettleDelay is the rows' DISPATCH_TEST_SETTLE_DELAY: longer than a room edit's
// pending reads take, so that they read the document before its settlement writes a version.
const writerTransitionSettleDelay = 10 * time.Second

// writerTransitionEnv starts each process with the settle delay and with a room cap above the
// rooms a row opens within a room's idle minute: under production's cap of 1000 a process refuses
// a row's later room dials with a 503 that is no part of the crossing.
func writerTransitionEnv() map[string]string {
	env := referenceEnv()
	env["DISPATCH_TEST_SETTLE_DELAY"] = writerTransitionSettleDelay.String()
	env["DISPATCH_MAX_LIVE_ROOMS"] = "100000"
	return env
}

func writerTransitionNewRun(t *testing.T, file writerTransitionFile) *writerTransitionRun {
	started := time.Now()
	builds := newTwoBuilds(t)
	run := &writerTransitionRun{t: t, file: file, builds: builds, started: started, copies: map[string][]writerTransitionCopy{},
		seeded: map[string]*writerTransitionDocument{}, uploaded: map[string][]*writerTransitionDocument{}, unrelated: map[string]*writerTransitionDocument{},
		ownLoss: map[string][]writerTransitionMeasured{}, earlierCommit: builds.build.commit}
	sides := builds.documentSides(t)
	run.pages = map[string]pageParameters{"earlier": sides[0].page, "current": sides[1].page}
	run.earlierCarries = writerTransitionHolds(t, builds.build.path, writerTransitionChangeRoots, file.ChangeMarker)
	t.Logf("the earlier build %s %s the change (%s in its corpus)", builds.build.commit, map[bool]string{true: "carries", false: "lacks"}[run.earlierCarries], file.ChangeMarker)
	current := func(parts ...string) string {
		return filepath.Join(append([]string{"..", "..", "internal", "dispatch"}, parts...)...)
	}
	run.currentCarries = writerTransitionHolds(t, current, writerTransitionChangeRoots, file.ChangeMarker)
	run.carriesP = map[string]bool{"earlier": writerTransitionHolds(t, builds.build.path, writerTransitionMarkerRoots, file.PMarker), "current": writerTransitionHolds(t, current, writerTransitionMarkerRoots, file.PMarker)}
	run.carriesFallback = map[string]bool{"earlier": writerTransitionHolds(t, builds.build.path, writerTransitionMarkerRoots, file.FallbackMarker), "current": writerTransitionHolds(t, current, writerTransitionMarkerRoots, file.FallbackMarker)}
	run.carriesOwnCopy = map[string]bool{"earlier": writerTransitionHolds(t, builds.build.path, writerTransitionMarkerRoots, file.OwnCopyMarker), "current": writerTransitionHolds(t, current, writerTransitionMarkerRoots, file.OwnCopyMarker)}
	run.currentCommit = defectsCheckoutCommit(t)
	run.self = run.builds.build.commit == run.currentCommit
	if file.shared != nil {
		t.Log(writerTransitionSharedNote(file.shared, run.currentCommit))
	}
	run.marks = map[string][]writerTransitionMark{}
	for _, input := range file.Inputs {
		if len(input.Unasserted) > 0 {
			run.marks[input.Name] = input.Unasserted
		}
	}
	run.gateOpen = writerTransitionGateOpen(run.self, run.earlierCarries, run.carriesP["earlier"])
	t.Logf("P (p_marker %q): the earlier build %t, the current build %t; the equal-byte fallback (fallback_marker %q): the earlier build %t, the current build %t; the own-rendering rule (own_copy_marker %q): the earlier build %t, the current build %t; the current build %s the change; the gate-open pairing %t, whose entries a missing commit key reads under gate-open; own_loss_limit %q",
		file.PMarker, run.carriesP["earlier"], run.carriesP["current"], file.FallbackMarker, run.carriesFallback["earlier"], run.carriesFallback["current"],
		file.OwnCopyMarker, run.carriesOwnCopy["earlier"], run.carriesOwnCopy["current"], map[bool]string{true: "carries", false: "lacks"}[run.currentCarries], run.gateOpen, file.OwnLossLimit)
	run.currentWritings()
	run.start("earlier")
	run.project = uniqueProjectKey(t, "WTR")
	builds.previous().createProject(t, run.project, "Writer transition")
	run.issue, _ = builds.previous().createIssueIn(t, run.project, "The writer transition's documents", "The documents of the writer transition.\n")
	return run
}

// writerTransitionChangeRoots and writerTransitionMarkerRoots are where change_marker and the
// capability markers may stand under a build's internal/dispatch. An earlier build's directory
// holds only the test data build-dispatch-build.sh copies, so a root it lacks reads as absent.
var (
	writerTransitionChangeRoots = [][]string{{"pmdoc", "testdata", "corpus"}, {"pmdoc", "testdata", "corpus-display"}}
	writerTransitionMarkerRoots = [][]string{{"pmdoc", "testdata", "corpus"}, {"text", "testdata"}}
)

// writerTransitionHolds answers whether the build whose files path names holds marker under one of
// roots. No build holds an empty marker.
func writerTransitionHolds(t *testing.T, path func(parts ...string) string, roots [][]string, marker string) bool {
	if marker == "" {
		return false
	}
	for _, root := range roots {
		at := append(slices.Clone(root), marker)
		switch _, err := os.Stat(path(at...)); {
		case err == nil:
			return true
		case !errors.Is(err, os.ErrNotExist):
			t.Fatalf("read %s: %v", path(at...), err)
		}
	}
	return false
}

// writerTransitionPairing is the key of an entry of entries this run reads: carrying beside an
// earlier build that carries the change, else the earlier build's full commit, else, in the
// gate-open pairing, gate-open.
func writerTransitionPairing[V any](run *writerTransitionRun, entries map[string]V) string {
	return writerTransitionSelect(func(key string) bool { _, held := entries[key]; return held }, run.earlierCommit, run.earlierCarries, run.gateOpen)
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
	commit := run.currentCommit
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
		if input.Inline != nil {
			run.copies[input.Name] = []writerTransitionCopy{{names: []string{"old-client"}, text: input.Inline.Text}}
			continue
		}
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

// write sends a write of doc to build and records its answer as the cell's response read; a refusal
// is held to the storage read before the write.
func (run *writerTransitionRun) write(doc *writerTransitionDocument, build, method, path, body string, header http.Header) (httpAnswer, bool) {
	before, err := run.storage(doc, build)
	if err != nil {
		run.add(doc, "once", build, "response", "not observed: the storage before the write: "+err.Error(), method+" "+path)
		return httpAnswer{}, false
	}
	answer, err := writerTransitionRequest(run.process(build), method, path, body, header)
	switch {
	case err != nil:
		run.add(doc, "once", build, "response", "not observed: "+err.Error(), method+" "+path)
		return answer, false
	case answer.status < 200 || answer.status > 299:
		run.refused(doc, build, "refused: "+answer.String(), method+" "+path+" "+body, before)
		return answer, false
	}
	run.add(doc, "once", build, "response", "", method+" "+path+" answered "+strconv.Itoa(answer.status))
	return answer, true
}

// writerTransitionStorage is what a write of a document could store: the documents named as it is
// and the issues a new spec titled after it makes, the versions and the room update ceiling of the
// document it writes into, and the description of the priority an old page's save writes.
type writerTransitionStorage struct {
	documents, issues, versions int
	latest                      string
	ceiling                     int64
	description                 string
	described                   bool
}

func (storage writerTransitionStorage) String() string {
	return fmt.Sprintf("%d documents and %d issues named after it, %d versions (the latest %q), room update %d, priority description %q (held %t)",
		storage.documents, storage.issues, storage.versions, storage.latest, storage.ceiling, storage.description, storage.described)
}

// storage reads what a write of doc to build could store.
func (run *writerTransitionRun) storage(doc *writerTransitionDocument, build string) (writerTransitionStorage, error) {
	var storage writerTransitionStorage
	pool, ctx := run.builds.database.Pool, context.Background()
	if err := pool.QueryRow(ctx, `select (select count(*) from artifacts where name = $1), (select count(*) from issues where title = $2)`,
		doc.name, "Writer transition "+doc.name).Scan(&storage.documents, &storage.issues); err != nil {
		return storage, err
	}
	if doc.id != "" {
		if err := pool.QueryRow(ctx, `select count(*), coalesce((select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1), '') from artifact_versions where artifact_id = $1`,
			doc.id).Scan(&storage.versions, &storage.latest); err != nil {
			return storage, err
		}
		ceiling, err := run.roomCeiling(doc.id)
		if err != nil {
			return storage, err
		}
		storage.ceiling = ceiling
	}
	if doc.priority != "" {
		description, described, err := run.priorityDescription(build, doc.priority)
		if err != nil {
			return storage, err
		}
		storage.description, storage.described = description, described
	}
	return storage, nil
}

// writerTransitionRefusal is the outcome of refusal, given the storage read before and after it: the
// refusal as it is where nothing was stored, else a refusal that stored, which fails.
func writerTransitionRefusal(refusal string, before, after writerTransitionStorage) (string, bool) {
	if before == after {
		return refusal, false
	}
	return fmt.Sprintf("refused, and stored %s where before the write the store held %s: %s", after, before, refusal), true
}

// refused records build's refusal of a write of doc, read against before, the storage the write
// found. A refusal after which anything was stored fails whatever else would excuse it.
func (run *writerTransitionRun) refused(doc *writerTransitionDocument, build, refusal, detail string, before writerTransitionStorage) {
	cell := doc.cellOf("once", build, "response", refusal, detail)
	if after, err := run.storage(doc, build); err != nil {
		cell.outcome = "not observed: the storage after the refusal: " + err.Error()
	} else {
		cell.outcome, cell.stored = writerTransitionRefusal(refusal, before, after)
		cell.detail += "; the store after the refusal holds " + after.String()
	}
	run.cell(run.classified(doc, cell))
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
		name: route + "-" + input.Name + "-" + uuid.NewString()[:8] + ".md", writer: build, want: writerTransitionUntouched(input, "", after)}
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
// edit, so the version tree held while the edit had made none is dropped; a deletion control's
// version is then held to its deletion_version entry.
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
		if doc.deletion != nil {
			run.deletionVersion(doc)
		}
	}
}

// deletionExpectation is the deletion_version entry for a deletion, made on the build running
// commit, of the version the earlier build wrote: a measured entry for that commit and route; else,
// for a deletion that a build carrying the change makes, the entry for such a build beside the
// pairing's earlier build (pairing/carrying, or carrying where the earlier build carries the change
// too); else the earlier build's own entry, pairing. The deleting build's own rule decides whether
// the deletion versions, since a renderer change can make one build write a version where another
// writes none.
func (input *writerTransitionInput) deletionExpectation(running, route, pairing string, byCarrying, requireRoute bool) (key, value string, found bool) {
	key = running + "/" + route
	if value, found = input.DeletionVersion[key]; found || requireRoute {
		return key, value, found
	}
	key = pairing
	if byCarrying && pairing != "carrying" {
		key = pairing + "/carrying"
	}
	value, found = input.DeletionVersion[key]
	return key, value, found
}

// deletionVersion holds the versions a settled deletion control wrote to the input's
// deletion_version entry for the build that made the deletion (deletionExpectation). With deleted,
// the deletion writes one version, held to deleted. With none, a build with P, and an earlier build
// that lacks the change by its own rule, writes none, and the saved version keeps its number and
// bytes and is held to its own tree; a version that a build carrying the change without P writes
// there is an observed extra version, the crossing's known failure, recorded as evidence. A
// carrying build's none for an input whose p_open question LINUX-3832 has not answered rests on
// that answer, so on a build with P its version reads are recorded as evidence. Without an entry,
// the version reads are a named skip, which guard 7 counts as a failure.
func (run *writerTransitionRun) deletionVersion(doc *writerTransitionDocument) {
	deletion := doc.deletion
	doc.deletion = nil
	doc.retained = nil
	commit := run.currentCommit
	if deletion.build == "earlier" {
		commit = run.earlierCommit
	}
	requireRoute := false
	if run.currentCommit == "8d26bf9c73068d797d594ec9899c0e6901d83fb9" {
		for routed := range doc.input.DeletionVersion {
			requireRoute = requireRoute || strings.HasPrefix(routed, commit+"/")
		}
	}
	byCarrying := deletion.build == "current" && run.currentCarries
	suffix := map[bool]string{true: "/carrying"}[byCarrying]
	pairing := writerTransitionSelect(func(key string) bool { _, held := doc.input.DeletionVersion[key+suffix]; return held }, run.earlierCommit, run.earlierCarries, run.gateOpen)
	key, value, found := doc.input.deletionExpectation(commit, doc.route, pairing, byCarrying, requireRoute)
	if !found {
		if requireRoute {
			run.add(doc, "once", deletion.build, "version-number", "deletion_version holds no measured running-build/route entry "+key, "")
			return
		}
		doc.versionSkip = fmt.Sprintf("deletion_version holds no entry %s for %s, so the deletion's versions are not judged", key, doc.input.Name)
		run.add(doc, "once", deletion.build, "version-number", "", "")
		return
	}
	number, stored, err := run.latestVersion(doc.id)
	if err != nil {
		run.add(doc, "once", deletion.build, "version-number", "not observed: "+err.Error(), "")
		return
	}
	detail := fmt.Sprintf("deletion_version %s is %s; version %d (%q) before the deletion, %d (%q) after", key, value, deletion.number, deletion.bytes, number, stored)
	outcome := ""
	if value == "none" && key == "carrying" && run.carriesP[deletion.build] && doc.input.POpen != "" {
		doc.evidence = "the carrying build's none, recorded as evidence until LINUX-3832's checked contract states " + doc.input.POpen
		doc.evidenceReads = writerTransitionVersionReads
		doc.prerequisite = true
		doc.evidenceTrees = []*pmdoc.Node{doc.input.expected, doc.input.deleted}
	}
	switch {
	case value == "deleted":
		if number != deletion.number+1 {
			outcome = fmt.Sprintf("the deletion wrote %d versions, want 1", number-deletion.number)
		}
	case number == deletion.number:
		doc.want.version = deletion.version
		doc.retained = deletion
		if stored != deletion.bytes {
			outcome = "the saved version kept its number and changed its bytes"
		}
	case run.carriesP[deletion.build] || (deletion.build == "earlier" && !run.earlierCarries):
		outcome = fmt.Sprintf("the deletion wrote %d versions, want none", number-deletion.number)
	default:
		run.cell(writerTransitionCell{phase: doc.phase, route: doc.route, input: doc.input.Name, group: doc.group, copy: doc.copy, mode: "once", build: deletion.build, read: "version-number",
			outcome: fmt.Sprintf("an observed extra version, the crossing's known failure named by its prerequisite P (LINUX-3832), recorded as evidence: the %s holds no p_marker: the deletion wrote %d versions where deletion_version is none",
				run.buildName(deletion.build), number-deletion.number),
			detail:   detail,
			evidence: true, prerequisite: true})
		return
	}
	run.add(doc, "once", deletion.build, "version-number", outcome, detail)
}

func (run *writerTransitionRun) latestVersion(id string) (int, string, error) {
	var number int
	var markdown string
	err := run.builds.database.Pool.QueryRow(context.Background(),
		`select number, coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1`, id).Scan(&number, &markdown)
	return number, markdown, err
}

// writerTransitionBlocksTree is the document the blocks of a text read stand for: each block that
// no other block holds, read from its own range of the markdown with the document's footnote
// definitions in scope, as a reader of the whole document reads it, so that a footnote call keeps
// its definition; only the tree of the block's own range is kept.
func writerTransitionBlocksTree(markdown string, blocks []model.ArtifactBlock) (*pmdoc.Node, error) {
	sorted := slices.Clone(blocks)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].From != sorted[j].From {
			return sorted[i].From < sorted[j].From
		}
		return sorted[i].To > sorted[j].To
	})
	var kept []model.ArtifactBlock
	var definitions string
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
		kept = append(kept, block)
		if block.Type == "footnote_definition" {
			definitions += "\n\n" + markdown[block.From:block.To]
		}
		end = block.To
	}
	doc := &pmdoc.Node{Type: "doc"}
	for _, block := range kept {
		text := markdown[block.From:block.To]
		read := text
		if block.Type != "footnote_definition" {
			read += definitions
		}
		tree, err := pmdoc.Parse(read)
		if err != nil {
			return nil, fmt.Errorf("block %s (%s, %q): %w", block.ID, block.Type, text, err)
		}
		if len(tree.Children) == 0 || tree.Children[0].Type != block.Type || (block.Type == "footnote_definition" && len(tree.Children) != 1) {
			return nil, fmt.Errorf("block %s is a %s whose range %q reads as %s", block.ID, block.Type, text, writerTransitionKinds(tree))
		}
		if block.Type != "footnote_definition" {
			if alone, err := pmdoc.Parse(text); err != nil || len(alone.Children) != 1 {
				return nil, fmt.Errorf("block %s is a %s whose range %q reads as more than one block", block.ID, block.Type, text)
			}
		}
		doc.Children = append(doc.Children, tree.Children[0])
	}
	return doc, nil
}

// writerTransitionFootnoteBlocks holds the blocks read to the footnote calls a stored text holds:
// a paragraph whose call is defined in another block reads with its call, and a stored paragraph
// that lost its call still departs from the authored tree that holds one.
func writerTransitionFootnoteBlocks(t *testing.T) {
	authored, err := pmdoc.Parse("x[^f]\n\n[^f]: a\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, stored := range []struct {
		name, markdown string
		lost           bool
	}{{"a-stored-call", "x[^f]\n\n[^f]: a\n", false}, {"a-stored-text-that-lost-its-call", "x\n\n[^f]: a\n", true}} {
		t.Run(stored.name, func(t *testing.T) {
			definition := strings.Index(stored.markdown, "[^f]:")
			tree, err := writerTransitionBlocksTree(stored.markdown, []model.ArtifactBlock{
				{ID: "p", Type: "paragraph", From: 0, To: strings.Index(stored.markdown, "\n")},
				{ID: "d", Type: "footnote_definition", From: definition, To: len(stored.markdown) - 1},
			})
			if err != nil {
				t.Fatalf("read the blocks of %q: %v", stored.markdown, err)
			}
			if difference := writerTransitionMatch([]*pmdoc.Node{authored}, tree); (difference != "") != stored.lost {
				t.Fatalf("the blocks of %q against the authored tree with the call: difference %q, want one only where the call was lost", stored.markdown, difference)
			}
		})
	}
}

// read takes every read of doc on build in mode: the saved version's bytes (and, with versionJSON,
// the version's JSON without and with blocks), the live text, the blocks and the room's tree, each
// against its tree, and, where the document asks for them, the approval and the versions no
// automatic path may write.
func (run *writerTransitionRun) read(doc *writerTransitionDocument, build, mode string, versionJSON bool) {
	process := run.process(build)
	number, stored, err := run.latestVersion(doc.id)
	if err != nil {
		run.add(doc, mode, build, "version", "not observed: "+err.Error(), "")
		return
	}
	if retained := doc.retained; retained != nil {
		run.cell(writerTransitionCell{phase: doc.phase, route: doc.route, input: doc.input.Name, group: doc.group, copy: doc.copy,
			mode: mode, build: build, read: "retained-version", outcome: writerTransitionRetainedOutcome(retained, number, stored)})
	}
	if doc.versions != 0 {
		outcome := ""
		if number != doc.versions {
			outcome = fmt.Sprintf("an automatic path wrote a version after the requested ones: version %d became %d", doc.versions, number)
		}
		run.add(doc, mode, build, "automatic-version", outcome, "")
	}
	if doc.approval != nil {
		run.approval(doc, build, mode, number, *doc.approval)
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
		cell := doc.cellOf(mode, build, read.name, "", read.path)
		cell.number = number
		answer, err := writerTransitionRequest(process, http.MethodGet, read.path, "", asReaderOfAsks(dispatchTestLogin))
		if err != nil || answer.status != http.StatusOK {
			cell.outcome = fmt.Sprintf("not observed: %v %s", err, answer)
			if err == nil && read.name != "live" && read.name != "blocks" {
				cell.unserved, cell.text = true, stored
			}
			run.cell(run.classified(doc, cell))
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
		cell.text = markdown
		var tree *pmdoc.Node
		if read.list {
			tree, err = writerTransitionBlocksTree(markdown, body.Blocks)
		} else {
			tree, err = pmdoc.Parse(markdown)
		}
		if err != nil {
			cell.outcome, cell.detail = "served a text that does not read: "+err.Error(), strconv.Quote(markdown)
			run.cell(run.classified(doc, cell))
			continue
		}
		cell.detail = fmt.Sprintf("version %d, %q", number, markdown)
		run.tree(doc, cell, read.want, tree)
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
	run.tree(doc, doc.cellOf(mode, build, "room", "", ""), doc.want.room, tree)
}

// tree records cell, a read of doc, against want. Before the consumer-readiness gate, beside an
// earlier build whose own_loss entry measures copies of the input, a read that departs from want
// only by holding the reading of one of those copies, with want's blocks around it, is that build's
// own loss: it is recorded as evidence, save in a kept outcome's document. In the gate-open pairing,
// verdict grades it by block release's own-loss rule instead.
func (run *writerTransitionRun) tree(doc *writerTransitionDocument, cell writerTransitionCell, want []*pmdoc.Node, tree *pmdoc.Node) {
	cell.tree = tree
	cell.outcome = writerTransitionMatch(want, tree)
	if (doc.prerequisite || len(doc.evidenceTrees) != 0) && cell.outcome != "" {
		cell.knownOutcome = tree != nil && len(doc.evidenceTrees) != 0 && writerTransitionMatch(doc.evidenceTrees, tree) == ""
		run.cell(doc.mark(cell))
		return
	}
	if cell.outcome == "" || tree == nil || doc.kept || strings.HasPrefix(doc.route, "own-copy") || run.gateOpen {
		run.cell(run.classified(doc, cell))
		return
	}
	around := len(want[0].Children) - len(doc.input.expected.Children)
	for _, loss := range run.ownLoss[doc.input.Name] {
		for before := 0; loss.tree != nil && before <= around && around >= 0; before++ {
			after := want[0].Children[len(want[0].Children)-(around-before):]
			if writerTransitionDifference(writerTransitionWith(loss.tree, want[0].Children[:before], after), tree) == "" {
				cell.evidence, cell.ownLoss = true, true
				cell.outcome = fmt.Sprintf("the earlier build %s's own loss, held to the reading of its own copy (own_loss): %s", run.earlierCommit, cell.outcome)
				run.cell(cell)
				return
			}
		}
	}
	run.cell(run.classified(doc, cell))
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
// earlier build's own commit, or under gate-open in the gate-open pairing, or the current build's
// writings where that commit is this checkout's (the same-source pairing). A copy no entry holds is
// a named skip of each cell that submits it.
func (run *writerTransitionRun) previousWritings() {
	commit := run.earlierCommit
	sameSource := commit == defectsCheckoutCommit(run.t)
	for _, input := range run.file.Inputs {
		if input.Inline != nil {
			continue
		}
		key := writerTransitionSelect(func(key string) bool { _, held := input.PreviousWritings[key]; return held }, commit, false, run.gateOpen)
		writing, found := input.PreviousWritings[key]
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
				copy.skip = fmt.Sprintf("previous_writings holds no %s writing of %s at the earlier build's commit %s or under its selector", strings.TrimPrefix(pair.name, "previous-"), input.Name, commit)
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

// newWriting answers whether text, a writing of input by the current build, differs from every copy
// the earlier build's writer made of it, so that it is this change's new writing.
func (run *writerTransitionRun) newWriting(input *writerTransitionInput, text string) bool {
	for _, copy := range run.copies[input.Name] {
		if copy.skip == "" && copy.text == text && writerTransitionCopyWriters(strings.Join(copy.names, "+"))["earlier"] {
			return false
		}
	}
	return true
}

// ───── the routes ───────────────────────────────────────────────────────────

var writerTransitionRoutes = []string{"whole-upload", "new-spec", "rebuild-with-text", "insert", "block-replace", "suggestion-accept", "inline-cli"}

func (run *writerTransitionRun) document(input *writerTransitionInput, route, group, copy, build string) *writerTransitionDocument {
	return &writerTransitionDocument{input: input, phase: run.phase, route: route, group: group, copy: copy, issue: run.issue,
		name: route + "-" + input.Name + "-" + uuid.NewString()[:8] + ".md", writer: build, want: writerTransitionWritten(input, copy, nil, nil)}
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
		if input.Inline != nil && route != "inline-cli" {
			continue
		}
		doc := run.document(input, route, copy.group, label, build)
		doc.text = copy.text
		writers := writerTransitionCopyWriters(label)
		doc.newWriting = writers["current"] && !writers["earlier"]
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
			doc.want = writerTransitionWritten(input, doc.copy, host, nil)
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
			var before []*pmdoc.Node
			if route == "insert" || route == "block-replace" || route == "suggestion-accept" {
				before = host
			}
			doc.want.room = slices.Concat(doc.want.room, input.roomAllowedFor(route, build, before, nil))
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

// refusal records a CLI write that exited nonzero, read against before, the storage the write found.
// With nothing stored, the existing refusal of a text the store would spell otherwise is recorded
// and neither passes nor fails, since it is neither a preservation pass nor an effect of either
// build, except for an old client's text, canonical on the predecessor, whose refusal is a
// compatibility failure (class 2); any other refusal fails, and so does a refusal after which
// anything was stored.
func (run *writerTransitionRun) refusal(doc *writerTransitionDocument, build string, invocation cliRun, before writerTransitionStorage, detail string) {
	cell := doc.cellOf("once", build, "response", "refused: "+invocation.String(), detail)
	after, err := run.storage(doc, build)
	if err != nil {
		cell.outcome = "not observed: the storage after the refusal: " + err.Error()
		run.cell(cell)
		return
	}
	cell.detail += "; the store after the refusal holds " + after.String()
	switch cell.outcome, cell.stored = writerTransitionRefusal(cell.outcome, before, after); {
	case cell.stored:
	case strings.Contains(invocation.stdout, writerTransitionRespelled) && doc.input.Inline != nil:
		cell.outcome = "class 2, a compatibility failure: the " + run.buildName(build) + " refuses LINUX-3461's old-client text, which the predecessor stores unchanged: " + invocation.String()
	case strings.Contains(invocation.stdout, writerTransitionRespelled):
		cell.evidence = true
		cell.class1 = true
	}
	run.cell(cell)
}

// inline runs `dispatch artifact --content` of copy with cli against build. Its cells are of one
// of three classes: the existing refusal of a text the store would spell otherwise, with nothing
// stored, which is recorded and neither passes nor fails; any other refusal, which fails; and an
// accepted text, recorded with its exact strings and held to the input's tree. An old client's
// accepted text must also be stored byte for byte.
func (run *writerTransitionRun) inline(doc *writerTransitionDocument, cli cliBuild, build string, copy writerTransitionCopy) []*writerTransitionDocument {
	before, err := run.storage(doc, build)
	if err != nil {
		run.add(doc, "once", build, "response", "not observed: the storage before the write: "+err.Error(), "")
		return nil
	}
	invocation := cli.run(run.t, run.process(build), run.t.TempDir(), "artifact", "--issue", run.issue, "--name", doc.name, "--content", copy.text)
	id, stored := run.artifactNamed(run.issue, doc.name)
	detail := fmt.Sprintf("client %s, server %s, route inline-cli, text %q, response %s, stored %t", cli.name, run.buildName(build), copy.text, invocation, stored)
	if doc.input.Inline != nil {
		detail = fmt.Sprintf("command %q; %s", doc.input.Inline.Client, detail)
	}
	if invocation.code != 0 {
		run.refusal(doc, build, invocation, before, detail)
		return nil
	}
	if !stored {
		run.add(doc, "once", build, "response", "the command exited 0 and stored no document", detail)
		return nil
	}
	doc.id = id
	run.add(doc, "once", build, "response", "", detail)
	if doc.input.Inline != nil {
		_, markdown, err := run.latestVersion(id)
		outcome := ""
		switch {
		case err != nil:
			outcome = "not observed: " + err.Error()
		case markdown != copy.text:
			outcome = fmt.Sprintf("stored %q, not the bytes sent", markdown)
		}
		run.add(doc, "once", build, "stored", outcome, "")
	}
	return []*writerTransitionDocument{doc}
}

// ───── the controls ─────────────────────────────────────────────────────────

// writerTransitionControls are the controls that need a document the earlier build seeded, the
// fallback set's control on a room the current build seeds, the current build's own copies, and the
// earlier build's unrelated edits of a document of this change's writing.
var writerTransitionControls = []string{"unchanged-reupload", "byte-identical-replace", "doc-edit", "old-page-append", "genuine-deletion-by-room-update", "genuine-deletion-by-doc-edit", "cli-force", "restore", "unrelated-append", "unrelated-insert", "unrelated-block-replace", "unrelated-suggestion-accept", "other-checked-upload", "fallback-after-edit", "fallback-current-seeded", "own-copy", "own-copy-line-feed", "own-copy-after-edit"}

// writerTransitionUnrelatedEdits are the edits the earlier build makes of an unrelated paragraph of
// a document that holds this change's writing, which the root's exception never covers.
var writerTransitionUnrelatedEdits = []string{"unrelated-insert", "unrelated-block-replace", "unrelated-suggestion-accept"}

// pending makes edit through a room on build with page's parameters and takes build's reads while
// the edit has made no version: the saved version keeps its number and bytes, and the live text,
// the blocks and the room read as the edit left them. The other build's room learns of the edit
// only once it is stored, so its reads wait for the settled version. It answers whether the edit
// was sent; a document whose edit was not sent has nothing more to observe.
func (run *writerTransitionRun) pending(doc *writerTransitionDocument, build string, page pageParameters, edit func(*pmdoc.Node) error) bool {
	number, stored, err := run.latestVersion(doc.id)
	if err != nil {
		run.add(doc, "pending", build, "version", "not observed: "+err.Error(), "")
		return false
	}
	editor, err := run.dial(build, doc.id, page, nil)
	if err != nil {
		run.add(doc, "pending", build, "room", "not observed: "+err.Error(), "")
		return false
	}
	defer editor.Close()
	if err := writerTransitionEdit(editor, edit); err != nil {
		run.add(doc, "pending", build, "room", "not observed: the edit was not sent: "+err.Error(), "")
		return false
	}
	doc.writer = build
	if _, err := writerTransitionRoom(editor); err != nil {
		run.add(doc, "pending", build, "room", "not observed: "+err.Error(), "")
		return true
	}
	run.read(doc, build, "pending", false)
	if after, afterBytes, err := run.latestVersion(doc.id); err != nil || after != number || afterBytes != stored {
		run.add(doc, "pending", build, "version-number", fmt.Sprintf("the room edit's settlement ran within the pending reads: version %d became %d (%v)", number, after, err), "")
	}
	return true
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
		doc.want = writerTransitionWritten(doc.input, doc.copy, nil, nil)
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
		if !writerTransitionApplies(input, control) {
			continue
		}
		if slices.Contains(writerTransitionUnrelatedEdits, control) {
			if build == "earlier" {
				written = append(written, run.unrelatedEdit(input, control)...)
			}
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
			if input.PCase {
				if !run.unchangedUnderP(doc, build, text) {
					continue
				}
				break
			}
			if (input.FallbackCase || input.RecordedControl || input.FallbackEarlier != nil) && control == "unchanged-reupload" {
				if !run.matchedUpload(doc, build, text) {
					continue
				}
				break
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
			doc.want = writerTransitionUntouched(input, doc.copy, []*pmdoc.Node{writerTransitionParagraph("Tail, edited.")})
		case "old-page-append":
			paragraph := writerTransitionParagraph("Appended by a page of the earlier build.")
			doc.want = writerTransitionUntouched(input, doc.copy, []*pmdoc.Node{paragraph})
			doc.want.version = writerTransitionWritten(input, doc.copy, nil, nil).markdown
			if !run.pending(doc, build, run.pages["earlier"], func(tree *pmdoc.Node) error {
				tree.Children = append(tree.Children, writerTransitionClone(paragraph))
				return nil
			}) {
				continue
			}
		case "genuine-deletion-by-room-update":
			if !run.deleting(doc, build) {
				continue
			}
			doc.want = writerTransitionWant{markdown: []*pmdoc.Node{input.deleted}, room: []*pmdoc.Node{input.roomDeleted}, version: doc.deletion.version}
			if !run.pending(doc, build, run.pages[build], func(tree *pmdoc.Node) error {
				parent, err := writerTransitionAt(tree, input.Delete[:len(input.Delete)-1])
				if err != nil {
					return err
				}
				first := input.Delete[len(input.Delete)-1]
				if first+input.DeleteCount > len(parent.Children) {
					return fmt.Errorf("the room's tree holds no %d nodes from %v", input.DeleteCount, input.Delete)
				}
				parent.Children = slices.Delete(parent.Children, first, first+input.DeleteCount)
				return nil
			}) {
				continue
			}
		case "genuine-deletion-by-doc-edit":
			editor, err := run.dial(build, doc.id, run.pages[build], nil)
			if err != nil {
				run.add(doc, "once", build, "room", "not observed: "+err.Error(), "")
				continue
			}
			tree, err := writerTransitionRoom(editor)
			editor.Close()
			var ops []map[string]string
			for offset := range input.DeleteCount {
				var target *pmdoc.Node
				at := slices.Clone(input.Delete)
				at[len(at)-1] += offset
				if err == nil {
					target, err = writerTransitionAt(tree, at)
				}
				if err == nil && target.ID() == "" {
					err = errors.New("the node has no block id")
				}
				if err != nil {
					break
				}
				ops = append(ops, map[string]string{"op": "delete", "block": target.ID()})
			}
			if err != nil {
				run.add(doc, "once", build, "room", fmt.Sprintf("not observed: no block id for each of the %d nodes from %v: %v", input.DeleteCount, input.Delete, err), "")
				continue
			}
			if !run.deleting(doc, build) {
				continue
			}
			// Without a summary a doc-edit versions only where the latest version does not hold its
			// rendering (SnapshotVersion); a summary would version it unconditionally.
			if _, ok := run.write(doc, build, http.MethodPost, "/api/v1/artifacts/"+doc.id+"/edits", writerTransitionBody(map[string]any{"ops": ops}), user); !ok {
				doc.deletion = nil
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
			doc.text, doc.newWriting = text, run.newWriting(input, text)
			storage, err := run.storage(doc, build)
			if err != nil {
				run.add(doc, "once", build, "response", "not observed: the storage before the write: "+err.Error(), "")
				continue
			}
			invocation := run.builds.currentCLI(run.t).run(run.t, run.process(build), run.t.TempDir(), "artifact", "--issue", run.issue, "--name", doc.name, "--content", text, "--force")
			if invocation.code != 0 {
				run.refusal(doc, build, invocation, storage, strconv.Quote(text))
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
			// The editor stays in the room until the delete has gone: a room's last browser leaving
			// settles its edits at once (docs' settleLastPeer), and the delete must cross the edit
			// unsettled.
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
			if err != nil {
				editor.Close()
				run.add(doc, "once", other, "room", "not observed: "+err.Error(), "")
				continue
			}
			deadline := time.Now().Add(writerTransitionSettleDelay)
			for !settlementOwed(run.t, run.builds.database, doc.id) && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if !settlementOwed(run.t, run.builds.database, doc.id) {
				editor.Close()
				run.add(doc, "once", other, "settlement", "the room edit was never stored as owing a settlement, so the delete does not cross one", "")
				continue
			}
			_, deleted := run.write(doc, other, http.MethodDelete, "/api/v1/artifacts/"+doc.id, "", user)
			editor.Close()
			if !deleted {
				continue
			}
			answer, err := writerTransitionRequest(run.process(build), http.MethodPost, "/api/v1/artifacts/"+doc.id+"/restores", "", user)
			if err != nil || answer.status != http.StatusOK {
				run.add(doc, "once", build, "response", fmt.Sprintf("refused: %v %s", err, answer), "")
				continue
			}
			run.add(doc, "once", build, "response", "", "restored")
			doc.writer = build
			doc.want = writerTransitionUntouched(input, doc.copy, []*pmdoc.Node{paragraph})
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
		case "other-checked-upload":
			text, err := pmdoc.Render(input.otherSeed)
			if err != nil {
				run.t.Fatalf("render %s with the other checked state: %v", input.Name, err)
			}
			if build == "earlier" && !run.earlierCarries && !run.gateOpen {
				doc.evidence = "option 1's control beside an earlier build that lacks the change, recorded as evidence"
			}
			doc.text, doc.newWriting = text, run.newWriting(input, text)
			if !run.upload(doc, build, text, user) {
				continue
			}
			doc.want = writerTransitionWantOf(input.otherExpected, nil)
		case "fallback-after-edit", "own-copy-after-edit":
			copyName, what, marker := "earlier-version-download", "the fallback set's control", "fallback_marker"
			if control == "own-copy-after-edit" {
				copyName, what, marker = build+"-live-text", writerTransitionOwnCopyFailure, "own_copy_marker"
			}
			text, found := run.copyText(input, copyName)
			if control == "own-copy-after-edit" {
				text, found = run.rendered(input), true
			}
			if !found {
				run.add(doc, "once", build, "response", "not observed: no "+copyName+" copy", "")
				continue
			}
			reading, err := pmdoc.Parse(text)
			if err != nil {
				run.add(doc, "once", build, "response", "not observed: the copy does not read: "+err.Error(), strconv.Quote(text))
				continue
			}
			if control == "own-copy-after-edit" {
				if difference := writerTransitionMatch(writerTransitionWritten(input, "", nil, nil).markdown, reading); difference != "" {
					run.add(doc, "once", build, "own-copy", "the own copy departs from its authored reading: "+difference, strconv.Quote(text))
					continue
				}
			}
			run.settle([]*writerTransitionDocument{doc})
			run.ungraded(doc, build, what, marker)
			if !run.upload(doc, build, text, user) {
				continue
			}
			doc.want = writerTransitionWantOf(reading, nil)
			carried := false
			doc.approval = &carried
		case "fallback-current-seeded":
			text, err := pmdoc.Render(input.deleted)
			if err != nil {
				run.t.Fatalf("render %s's deleted tree: %v", input.Name, err)
			}
			run.settle([]*writerTransitionDocument{doc})
			run.ungraded(doc, build, "the fallback set's control", "fallback_marker")
			if !run.upload(doc, build, text, user) {
				continue
			}
			doc.want = writerTransitionWantOf(input.deleted, nil)
		case "own-copy", "own-copy-line-feed":
			text := run.rendered(input)
			if !run.ownCopy(doc, build, text, control == "own-copy-line-feed") {
				continue
			}
		}
		written = append(written, doc)
	}
	return written
}

// writerTransitionUnrelatedTarget is the unrelated paragraph behind a document of this change's
// writing that the earlier build's unrelated edits act on.
const writerTransitionUnrelatedTarget = "Unrelated target."

// unrelatedSources uploads to the current build, for each of phases and each unrelated edit, a
// document of this change's writing of each input with an unrelated paragraph behind it, so that
// the earlier build can edit that paragraph in a phase it serves alone.
func (run *writerTransitionRun) unrelatedSources(phases []string) {
	target := []*pmdoc.Node{writerTransitionParagraph(writerTransitionUnrelatedTarget)}
	for index := range run.file.Inputs {
		input := &run.file.Inputs[index]
		if input.Inline != nil {
			continue
		}
		text, err := pmdoc.Render(writerTransitionWith(input.seed, nil, target))
		if err != nil {
			run.t.Fatalf("render %s's seed with an unrelated paragraph: %v", input.Name, err)
		}
		for _, phase := range phases {
			for _, control := range writerTransitionUnrelatedEdits {
				doc := run.document(input, control, "", "source-for-"+phase, "current")
				doc.text = text
				if !run.upload(doc, "current", text, asUser(dispatchTestLogin)) {
					continue
				}
				doc.want = writerTransitionWritten(input, "", nil, target)
				doc.want.room = slices.Concat(doc.want.room, input.roomAllowedFor("whole-upload", "current", nil, target))
				run.unrelated[phase+"|"+control+"|"+input.Name] = doc
			}
		}
	}
}

// unrelatedEdit sends the earlier build control, an edit of the unrelated paragraph of a document of
// this change's writing that the current build saved: an insert after it, a replacement of it, or
// an accepted suggestion that replaces it. Each must succeed, for the root's exception covers no
// unrelated edit. Before the insert, refusalControl sends an insert the earlier build refuses.
func (run *writerTransitionRun) unrelatedEdit(input *writerTransitionInput, control string) []*writerTransitionDocument {
	key := run.phase + "|" + control + "|" + input.Name
	doc := run.unrelated[key]
	delete(run.unrelated, key)
	if doc == nil {
		run.cell(writerTransitionCell{phase: run.phase, route: control, input: input.Name, copy: "through-earlier", mode: "once", build: "earlier", read: "response",
			outcome: "not observed: the current build saved no document of this change's writing for the edit"})
		return nil
	}
	doc.phase, doc.route, doc.copy = run.phase, control, "through-earlier"
	user := asUser(dispatchTestLogin)
	edits := "/api/v1/artifacts/" + doc.id + "/edits"
	tail := []*pmdoc.Node{writerTransitionParagraph(writerTransitionUnrelatedTarget)}
	ok := false
	switch control {
	case "unrelated-insert":
		run.refusalControl(doc)
		tail = append(tail, writerTransitionParagraph("An inserted paragraph."))
		doc.text = "An inserted paragraph.\n"
		_, ok = run.write(doc, "earlier", http.MethodPost, edits, writerTransitionBody(map[string]any{"ops": []map[string]string{
			{"op": "insert", "after": writerTransitionUnrelatedTarget, "markdown": doc.text}}}), user)
	case "unrelated-block-replace":
		tail = []*pmdoc.Node{writerTransitionParagraph("Unrelated, replaced.")}
		doc.text = "Unrelated, replaced."
		_, ok = run.write(doc, "earlier", http.MethodPost, edits, writerTransitionBody(map[string]any{"ops": []map[string]string{
			{"op": "replace", "find": writerTransitionUnrelatedTarget, "with": doc.text}}}), user)
	case "unrelated-suggestion-accept":
		tail = []*pmdoc.Node{writerTransitionParagraph("Unrelated, suggested.")}
		doc.text = "Unrelated, suggested."
		answer, sent := run.write(doc, "earlier", http.MethodPost, "/api/v1/issues/"+doc.issue+"/comments", writerTransitionBody(map[string]any{
			"body": "Replace the unrelated paragraph.", "anchor": map[string]any{"artifact": doc.id, "quote": writerTransitionUnrelatedTarget}, "suggestion": map[string]string{"replace_with": doc.text}}), user)
		var comment struct {
			ID string `json:"id"`
		}
		if sent && json.Unmarshal(answer.body, &comment) == nil && comment.ID != "" {
			_, ok = run.write(doc, "earlier", http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", "{}", user)
		} else if sent {
			run.add(doc, "once", "earlier", "response", "not observed: the suggestion's answer names no comment: "+answer.String(), "")
		}
	}
	if !ok {
		return nil
	}
	doc.writer = "earlier"
	doc.want = writerTransitionWant{markdown: writerTransitionRetailed(doc.want.markdown, tail), room: writerTransitionRetailed(doc.want.room, tail)}
	return []*writerTransitionDocument{doc}
}

// writerTransitionRetailed is trees with their last block replaced by tail.
func writerTransitionRetailed(trees []*pmdoc.Node, tail []*pmdoc.Node) []*pmdoc.Node {
	out := make([]*pmdoc.Node, len(trees))
	for index, tree := range trees {
		out[index] = writerTransitionClone(tree)
		out[index].Children = append(out[index].Children[:len(out[index].Children)-1], tail...)
	}
	return out
}

// refusalControl sends the earlier build an unrelated insert into doc that it refuses, after a
// paragraph doc does not hold, and requires the run to grade that refusal as a failure: neither the
// root's exception nor any other rule may excuse the earlier build's refusal of an unrelated edit
// of a document that holds this change's writing.
func (run *writerTransitionRun) refusalControl(doc *writerTransitionDocument) {
	control := *doc
	control.route, control.text = "unrelated-refused-control", "A refused paragraph.\n"
	outcome, detail := "", ""
	before, err := run.storage(&control, "earlier")
	if err == nil {
		var answer httpAnswer
		answer, err = writerTransitionRequest(run.process("earlier"), http.MethodPost, "/api/v1/artifacts/"+doc.id+"/edits", writerTransitionBody(map[string]any{"ops": []map[string]string{
			{"op": "insert", "after": "A paragraph the document does not hold.", "markdown": control.text}}}), asUser(dispatchTestLogin))
		detail = "the earlier build answered " + answer.String()
		if err == nil && answer.status >= 200 && answer.status <= 299 {
			err = errors.New("the earlier build accepted the control's insert after a paragraph the document does not hold")
		}
		if err == nil {
			var after writerTransitionStorage
			if after, err = run.storage(&control, "earlier"); err == nil {
				refusal := control.cellOf("once", "earlier", "response", "", "")
				refusal.outcome, refusal.stored = writerTransitionRefusal("refused: "+answer.String(), before, after)
				outcome = writerTransitionRefusalControl(run.verdict(run.classified(&control, refusal)))
			}
		}
	}
	if err != nil {
		outcome = "not observed: " + err.Error()
	}
	run.cell(control.cellOf("once", "earlier", "refusal-fails", outcome, detail))
}

// writerTransitionRefusalControl is the refusal control's outcome from the verdict on the earlier
// build's refusal of an unrelated edit: none where the run fails that refusal, else why it fails.
func writerTransitionRefusalControl(verdict, message string) string {
	if verdict == "fail" {
		return ""
	}
	return fmt.Sprintf("the run would %s the earlier build's refusal of an unrelated edit, which no exception covers: %s", verdict, message)
}

// writerTransitionOwnRenderings are, by input, the texts the earlier build served unreadable for a
// document the current build wrote that no cell of the earlier build's own write shows: its own
// rendering of a tree this change stored, whose own result for those bytes the run has not taken.
func writerTransitionOwnRenderings(cells []writerTransitionCell) map[string][]string {
	shown := map[[2]string]bool{}
	for _, cell := range cells {
		if cell.build == "earlier" && cell.writer == "earlier" && cell.text != "" {
			shown[[2]string{cell.input, cell.text}] = true
		}
	}
	renderings := map[string][]string{}
	for _, cell := range cells {
		key := [2]string{cell.input, cell.text}
		if cell.build == "earlier" && cell.writer == "current" && strings.HasPrefix(cell.outcome, "served a text that does not read") && !shown[key] {
			shown[key] = true
			renderings[cell.input] = append(renderings[cell.input], cell.text)
		}
	}
	return renderings
}

// earlierOwnResults sends the earlier build each text of writerTransitionOwnRenderings and reads it
// there, so that the run shows that build's own result for those exact bytes: a refusal, or an
// unreadable live or block read, is recorded as that result, and a text it stores and reads fails,
// since its reads of the same bytes elsewhere are then no loss of its own.
func (run *writerTransitionRun) earlierOwnResults() {
	renderings := writerTransitionOwnRenderings(run.cells)
	for index := range run.file.Inputs {
		input := &run.file.Inputs[index]
		for number, text := range renderings[input.Name] {
			doc := run.document(input, "earlier-own-rendering", fmt.Sprintf("rendering-%d", number+1), "earlier-rendering-to-earlier", "earlier")
			doc.text, doc.recorded = text, true
			doc.evidence, doc.evidenceReads = "the earlier build's own result for its own rendering, recorded as evidence", []string{"response"}
			if !run.upload(doc, "earlier", text, asUser(dispatchTestLogin)) {
				continue
			}
			readable := true
			for _, read := range []struct{ name, path string }{{"live", "/api/v1/artifacts/" + doc.id + "/text"}, {"blocks", "/api/v1/artifacts/" + doc.id + "/text?blocks=true"}} {
				cell := doc.cellOf("once", "earlier", read.name, "", read.path)
				answer, err := writerTransitionRequest(run.process("earlier"), http.MethodGet, read.path, "", asReaderOfAsks(dispatchTestLogin))
				var body struct {
					Markdown string                `json:"markdown"`
					Blocks   []model.ArtifactBlock `json:"blocks"`
				}
				if err == nil && answer.status != http.StatusOK {
					err = errors.New(answer.String())
				}
				if err == nil {
					err = json.Unmarshal(answer.body, &body)
				}
				if err != nil {
					cell.outcome = "not observed: " + err.Error()
					run.cell(cell)
					readable = false
					continue
				}
				cell.text, cell.detail = body.Markdown, strconv.Quote(body.Markdown)
				if read.name == "blocks" {
					cell.tree, err = writerTransitionBlocksTree(body.Markdown, body.Blocks)
				} else {
					cell.tree, err = pmdoc.Parse(body.Markdown)
				}
				if err != nil {
					readable = false
					cell.outcome, cell.evidence, cell.recorded = "served a text that does not read, the earlier build's own result for its own rendering, recorded as evidence: "+err.Error(), true, true
				}
				run.cell(cell)
			}
			run.cell(doc.cellOf("once", "earlier", "own-result", writerTransitionOwnResult(text, readable), ""))
		}
	}
}

// writerTransitionOwnResult is the outcome of the earlier build's own result for its rendering text:
// none where it cannot read its own write of those bytes, and a failure where it stores and reads
// them, since its unreadable reads of the same bytes elsewhere are then no loss of its own.
func writerTransitionOwnResult(text string, readable bool) string {
	if !readable {
		return ""
	}
	return fmt.Sprintf("the earlier build stores and reads its own rendering %q, so its unreadable reads of those bytes elsewhere are no loss of its own", text)
}

// writerTransitionOwnCopyFailure names why an own copy's failing cell on a build without
// own_copy_marker is evidence.
const writerTransitionOwnCopyFailure = "the crossing's known failure named by the root's own-rendering rule (LINUX-3832)"

// ungraded records doc's failing cells as evidence, as what, on a build that does not hold marker:
// the fallback set's controls are graded only on a build that carries the equal-byte fallback
// (fallback_marker), and the own copies only on one that carries the root's own-rendering rule
// (own_copy_marker). Without the fallback only the approval rests on it, since today's comparator
// carries an approval to any upload holding the approved version's bytes; the same cells' room,
// live text, blocks and versions stay graded.
func (run *writerTransitionRun) ungraded(doc *writerTransitionDocument, build, what, marker string) {
	carries := run.carriesFallback
	if marker == "own_copy_marker" {
		carries = run.carriesOwnCopy
	}
	if !carries[build] {
		doc.evidence = what + ", graded only on a build that holds " + marker + ", recorded as evidence: the " + run.buildName(build) + " holds none"
		doc.evidenceTrees = append([]*pmdoc.Node{doc.input.expected, doc.input.roomExpected}, doc.input.allowed...)
		doc.prerequisite = true
		if marker == "fallback_marker" {
			doc.evidenceReads = []string{"approval"}
		}
	}
}

// ownCopy uploads text, build's own copy of doc's unchanged room, into it. Under the root's
// own-rendering rule the room keeps its tree, the upload makes its one version and no automatic
// path another, and the approval carries. With lineFeed the copy is one line feed longer, so it
// goes on to P and the stored-version fallback and is held to the outcome own_copy_line_feed names
// from LINUX-3832's table: the room kept, or the copy's reading taken and the approval left behind;
// for an input whose p_open question LINUX-3832 has not answered that cell is evidence. Otherwise a
// room whose final hard breaks follow another inline node keeps only through P's omission of them,
// so on a build without P that cell is the absent-P exception.
func (run *writerTransitionRun) ownCopy(doc *writerTransitionDocument, build, text string, lineFeed bool) bool {
	// A failure of the current build's own writing is not a predecessor loss.
	doc.writer = build
	number, _, err := run.latestVersion(doc.id)
	if err != nil {
		run.add(doc, "once", build, "version-count", "not observed: "+err.Error(), "")
		return false
	}
	run.ungraded(doc, build, writerTransitionOwnCopyFailure, "own_copy_marker")
	doc.want = writerTransitionUntouched(doc.input, doc.copy, nil)
	reading, err := pmdoc.Parse(text)
	if err != nil {
		run.add(doc, "once", build, "own-copy", "the own copy does not read: "+err.Error(), strconv.Quote(text))
		return false
	}
	if difference := writerTransitionMatch(writerTransitionWritten(doc.input, doc.copy, nil, nil).markdown, reading); difference != "" {
		run.add(doc, "once", build, "own-copy", "the own copy departs from its authored reading: "+difference, strconv.Quote(text))
		return false
	}
	keeps := true
	if lineFeed {
		text += "\n"
		switch {
		case doc.input.POpen != "":
			doc.evidence = "the own copy one line feed longer, recorded as evidence until LINUX-3832's checked contract states " + doc.input.POpen
			doc.prerequisite = true
			doc.evidenceTrees = append([]*pmdoc.Node{doc.input.expected, doc.input.roomExpected}, doc.input.allowed...)
		case !run.carriesP[build] && writerTransitionEndsInBreaksAfterInline(doc.input.seed):
			doc.evidence = "the own copy one line feed longer, which keeps the room only through P's omission of final hard breaks after an inline node (LINUX-3832), recorded as evidence: the " + run.buildName(build) + " holds no p_marker"
			doc.prerequisite = true
			doc.evidenceTrees = append([]*pmdoc.Node{doc.input.expected, doc.input.roomExpected}, doc.input.allowed...)
		}
		if doc.input.OwnCopyLineFeed == "takes" {
			reading, err := pmdoc.Parse(text)
			if err != nil {
				run.add(doc, "once", build, "response", "not observed: the copy does not read: "+err.Error(), strconv.Quote(text))
				return false
			}
			keeps = false
			doc.want = writerTransitionWantOf(reading, nil)
		}
	}
	run.add(doc, "once", build, "own-copy", "", fmt.Sprintf("the %s's own copy %q", run.buildName(build), text))
	if !run.upload(doc, build, text, asUser(dispatchTestLogin)) {
		return false
	}
	doc.versions = run.versionCount(doc, build, number)
	doc.approval = &keeps
	return true
}

// writerTransitionEndsInBreaksAfterInline answers whether tree holds a paragraph or heading whose
// final run of hard breaks follows another inline node, the only final hard breaks P omits; a
// paragraph of hard breaks alone stays significant.
func writerTransitionEndsInBreaksAfterInline(tree *pmdoc.Node) bool {
	if tree.Type == "paragraph" || tree.Type == "heading" {
		end := len(tree.Children)
		for end > 0 && tree.Children[end-1].Type == "hardbreak" {
			end--
		}
		return end > 0 && end < len(tree.Children)
	}
	for _, child := range tree.Children {
		if writerTransitionEndsInBreaksAfterInline(child) {
			return true
		}
	}
	return false
}

func writerTransitionFinalBreakFamily(t *testing.T) {
	for _, test := range []struct {
		name, tree string
		want       bool
	}{
		{"paragraph-ending-in-a-hard-break", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"a"},{"type":"hardbreak","attrs":{"isInline":false}}]}]}`, true},
		{"paragraph-ending-in-two-hard-breaks", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"a"},{"type":"hardbreak","attrs":{"isInline":false}},{"type":"hardbreak","attrs":{"isInline":false}}]}]}`, true},
		{"heading-ending-in-a-hard-break", `{"type":"doc","content":[{"type":"heading","attrs":{"id":"","level":1},"content":[{"type":"text","text":"h"},{"type":"hardbreak","attrs":{"isInline":false}}]}]}`, true},
		{"paragraph-of-a-hard-break-alone", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"hardbreak","attrs":{"isInline":false}}]}]}`, false},
		{"hard-break-first-item", `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"*","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"hardbreak","attrs":{"isInline":false}}]},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`, false},
		{"hard-break-before-text", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"hardbreak","attrs":{"isInline":false}},{"type":"text","text":"a"}]}]}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := writerTransitionDecode(json.RawMessage(test.tree))
			if err != nil {
				t.Fatal(err)
			}
			if got := writerTransitionEndsInBreaksAfterInline(tree); got != test.want {
				t.Fatalf("ends in hard breaks after an inline node: %t, want %t", got, test.want)
			}
		})
	}
}

// writerTransitionApplies answers whether control runs on input: a deletion needs the input's
// deleted tree, and a doc-edit deletion a deletion of blocks; option 1's control a task of P's
// named case, the fallback controls an input of the fallback set, the own copies an input that
// names own_copy_line_feed, and no control an inline input, which only the inline route writes.
func writerTransitionApplies(input *writerTransitionInput, control string) bool {
	switch {
	case input.Inline != nil:
		return false
	case control == "genuine-deletion-by-doc-edit":
		return input.deleted != nil && !input.inlineDeletion
	case strings.HasPrefix(control, "genuine-deletion"):
		return input.deleted != nil
	case control == "other-checked-upload":
		return input.otherSeed != nil
	case strings.HasPrefix(control, "fallback-"):
		return input.FallbackCase
	case strings.HasPrefix(control, "own-copy"):
		return input.OwnCopyLineFeed != ""
	}
	return true
}

// writerTransitionApproved answers whether the earlier build approves the document it seeds for
// control and input, whose reads then require the approval to carry or not: the unchanged
// re-uploads of P's named case, the matched upload of each input that names fallback_earlier or is
// a recorded control, the fallback set's upload after an edit, and the own copies.
func writerTransitionApproved(input *writerTransitionInput, control string) bool {
	switch control {
	case "unchanged-reupload":
		return input.PCase || input.FallbackCase || input.RecordedControl || input.FallbackEarlier != nil
	case "byte-identical-replace":
		return input.PCase
	case "fallback-after-edit":
		return input.FallbackCase
	case "own-copy", "own-copy-line-feed", "own-copy-after-edit":
		return input.OwnCopyLineFeed != ""
	}
	return false
}

// deleting keeps the saved version doc holds before build runs its deletion control.
func (run *writerTransitionRun) deleting(doc *writerTransitionDocument, build string) bool {
	number, stored, err := run.latestVersion(doc.id)
	if err != nil {
		run.add(doc, "once", build, "version-number", "not observed: "+err.Error(), "")
		return false
	}
	baseline, selector, found := doc.input.versionBaseline(run.earlierCommit, run.earlierCarries, run.gateOpen)
	if !found {
		run.cell(writerTransitionCell{phase: doc.phase, route: doc.route, input: doc.input.Name, group: doc.group, copy: doc.copy,
			mode: "once", build: build, read: "version-baseline", outcome: "version_baselines holds no independently pinned baseline for " + selector})
		return false
	}
	outcome := writerTransitionBaselineOutcome(baseline, stored)
	run.cell(writerTransitionCell{phase: doc.phase, route: doc.route, input: doc.input.Name, group: doc.group, copy: doc.copy,
		mode: "once", build: build, read: "version-baseline", outcome: outcome,
		detail: fmt.Sprintf("capture producer %s for %s, %q; seeded version writer %s; deleting %s build %s; initial version %d, %q",
			baseline.Commit, doc.input.Name, *baseline.Markdown, run.builds.build.commit, build, map[string]string{"earlier": run.builds.build.commit, "current": run.currentCommit}[build], number, stored)})
	if outcome != "" {
		return false
	}
	doc.deletion = &writerTransitionDeletion{build: build, number: number, bytes: stored, version: []*pmdoc.Node{baseline.tree}}
	doc.retained = doc.deletion
	return true
}

// versionBaseline selects the pinned baseline by the build that wrote the seeded version: its own
// commit's entry, else carrying where that build carries the change, else gate-open where it holds
// p_marker and lacks change_marker. A missing historical entry never borrows the carrying capture.
func (input *writerTransitionInput) versionBaseline(writer string, carries, gateOpen bool) (writerTransitionVersionBaseline, string, bool) {
	if baseline, found := input.VersionBaselines[writer]; found {
		return baseline, writer, true
	}
	selector := writerTransitionSelect(func(key string) bool { _, held := input.VersionBaselines[key]; return held }, writer, carries, gateOpen)
	baseline, found := input.VersionBaselines[selector]
	return baseline, selector, found
}

func writerTransitionBaselineOutcome(baseline writerTransitionVersionBaseline, stored string) string {
	if stored != *baseline.Markdown {
		return fmt.Sprintf("the pre-deletion version's bytes are %q, not the pinned baseline %q", stored, *baseline.Markdown)
	}
	initial, err := pmdoc.Parse(stored)
	if err != nil {
		return "the pre-deletion version does not read: " + err.Error()
	}
	return writerTransitionMatch([]*pmdoc.Node{baseline.tree}, initial)
}

func writerTransitionRetainedOutcome(retained *writerTransitionDeletion, number int, stored string) string {
	if number == retained.number && stored == retained.bytes {
		return ""
	}
	return fmt.Sprintf("the retained version changed: version %d (%q) became %d (%q)", retained.number, retained.bytes, number, stored)
}

func writerTransitionVersionBaselineControls(t *testing.T) {
	pinned := "- After\n"
	baselineTree, err := pmdoc.Parse(pinned)
	if err != nil {
		t.Fatal(err)
	}
	other, err := pmdoc.Parse("Unrelated.\n")
	if err != nil {
		t.Fatal(err)
	}
	const historical = "497e31d84cba23496552152d7d30d45b53b01400"
	const producer = "0bc4fc6f60c671b5408ba0da84ef370a694de4e0"
	carryingMarkdown := "- \n\n  After\n"
	input := writerTransitionInput{VersionBaselines: map[string]writerTransitionVersionBaseline{
		historical: {Commit: historical, Input: "class-tight", Markdown: &pinned, tree: baselineTree},
		"carrying": {Commit: producer, Input: "class-tight", Markdown: &carryingMarkdown, tree: baselineTree},
	}}
	for _, test := range []struct {
		name, writer, selector string
		carries, found         bool
	}{
		{"historical", historical, historical, false, true},
		{"carrying-by-version-writer", "1111111111111111111111111111111111111111", "carrying", true, true},
		{"no-historical-fallback", "2222222222222222222222222222222222222222", "2222222222222222222222222222222222222222", false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, selector, found := input.versionBaseline(test.writer, test.carries, false)
			if selector != test.selector || found != test.found {
				t.Fatalf("selector %q, found %t; want %q, %t", selector, found, test.selector, test.found)
			}
		})
	}
	baseline := input.VersionBaselines[historical]
	t.Run("deleted-outcome-pending-old-version-matches-baseline", func(t *testing.T) {
		if outcome := writerTransitionBaselineOutcome(baseline, pinned); outcome != "" {
			t.Fatal(outcome)
		}
	})
	t.Run("changed-historical-bytes", func(t *testing.T) {
		if outcome := writerTransitionBaselineOutcome(baseline, "- After  \n"); !strings.Contains(outcome, "not the pinned baseline") {
			t.Fatalf("changed bytes passed: %q", outcome)
		}
	})
	t.Run("reading-mismatch", func(t *testing.T) {
		mismatch := baseline
		mismatch.tree = other
		if outcome := writerTransitionBaselineOutcome(mismatch, pinned); outcome == "" {
			t.Fatal("a reading unlike the literal baseline passed")
		}
	})
	retained := &writerTransitionDeletion{number: 2, bytes: pinned}
	for _, test := range []struct {
		name   string
		number int
		stored string
		ok     bool
	}{
		{"fixed-retained-baseline", 2, pinned, true},
		{"retained-number-changed", 3, pinned, false},
		{"retained-bytes-changed", 2, "- After  \n", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if outcome := writerTransitionRetainedOutcome(retained, test.number, test.stored); (outcome == "") != test.ok {
				t.Fatalf("outcome %q, want ok %t", outcome, test.ok)
			}
		})
	}
}

// versionCount holds a write of doc on build to exactly one version after before, and answers the
// latest version.
func (run *writerTransitionRun) versionCount(doc *writerTransitionDocument, build string, before int) int {
	after, _, err := run.latestVersion(doc.id)
	outcome := ""
	switch {
	case err != nil:
		outcome = "not observed: " + err.Error()
	case after != before+1:
		outcome = fmt.Sprintf("the write made %d versions, want 1: version %d became %d", after-before, before, after)
	}
	run.add(doc, "once", build, "version-count", outcome, "")
	return after
}

// oldCopy records the earlier build's old copy of doc's input, its bytes and its reading, and
// names it as evidence, a record of the earlier build's copy, where it does not read as the item
// holding only After (as a plain item for a task), the writing of P's named case that the root's
// rule rests on. An earlier build that carries the change writes no such loss, so there its copy is
// held to the input's authored tree.
func (run *writerTransitionRun) oldCopy(doc *writerTransitionDocument, build, text string) {
	cell := writerTransitionCell{phase: doc.phase, route: doc.route, input: doc.input.Name, group: doc.group, copy: doc.copy, mode: "once", build: build, read: "old-copy",
		detail: fmt.Sprintf("the earlier build's old copy %q", text)}
	want, wanted := []*pmdoc.Node{doc.input.afterOnly}, "the item holding only After"
	if run.earlierCarries {
		want, wanted = writerTransitionWritten(doc.input, doc.copy, nil, nil).markdown, "the input's authored tree"
	}
	difference := ""
	if tree, err := pmdoc.Parse(text); err != nil {
		difference = "it does not read: " + err.Error()
	} else {
		difference = writerTransitionMatch(want, tree)
	}
	if difference != "" {
		cell.outcome, cell.evidence, cell.recorded = "the old copy does not read as "+wanted+": "+difference, !run.earlierCarries, !run.earlierCarries
	}
	run.cell(cell)
}

// unchangedUnderP uploads text, the earlier build's copy, into doc's room, which holds T2 of P's
// named case. On a build with P the room, the live text and the blocks keep T2, the upload makes
// its one version, which reads as T2, and the approval carries. Beside an earlier build that lacks
// the change, the version's bytes and reading and the approval are the predecessor's outcome,
// recorded as evidence, since it stores ReplaceText's return, L. On a build that carries the
// change without P, a failing cell of the unchanged re-upload is the crossing's known failure,
// named by P and recorded as evidence, while the byte-identical replacement's stays a failure
// until admitted names it.
func (run *writerTransitionRun) unchangedUnderP(doc *writerTransitionDocument, build, text string) bool {
	number, _, err := run.latestVersion(doc.id)
	if err != nil {
		run.add(doc, "once", build, "version-count", "not observed: "+err.Error(), "")
		return false
	}
	run.oldCopy(doc, build, text)
	switch {
	case run.carriesP[build]:
	case build == "earlier" && !run.earlierCarries:
		doc.evidence = "the predecessor's outcome, recorded as evidence and not held to T2"
		doc.evidenceReads = []string{"version", "version-bytes", "version-json", "version-json-blocks", "version-count", "approval"}
	case doc.route == "unchanged-reupload":
		doc.evidence = "the crossing's known failure, named by its prerequisite P (LINUX-3832), recorded as evidence: the " + run.buildName(build) + " holds no p_marker"
	}
	if doc.evidence != "" {
		doc.evidenceTrees = append([]*pmdoc.Node{doc.input.expected, doc.input.roomExpected, doc.input.afterOnly}, doc.input.allowed...)
	}
	doc.text = text
	if !run.upload(doc, build, text, asUser(dispatchTestLogin)) {
		return false
	}
	doc.want = writerTransitionUntouched(doc.input, doc.copy, nil)
	run.versionCount(doc, build, number)
	carried := true
	doc.approval = &carried
	return true
}

// matchedUpload uploads text, the earlier build's latest stored source, into doc's unchanged room,
// and the same bytes once more. Where the earlier build's outcome, its fallback_earlier entry for
// this pairing, keeps the room, the cell is a kept outcome: the earlier build keeps the room's
// tree, makes each requested version and no other, and carries the approval, and so does a
// current build carrying the equal-byte fallback, while on one without it a failing cell is the
// crossing's known failure, recorded as evidence; no read of a kept outcome is excused as the
// earlier build's own loss. Every other old-copy cell, and each of an input the R1 ruling adds
// (recorded_control), is a recorded control on both builds: it records the room tree, the versions
// and the approval, held to no kept outcome, as evidence. Without an entry for the pairing, the
// cell is a named skip.
func (run *writerTransitionRun) matchedUpload(doc *writerTransitionDocument, build, text string) bool {
	pairing := writerTransitionPairing(run, doc.input.FallbackEarlier)
	outcome, found := doc.input.FallbackEarlier[pairing]
	switch {
	case doc.input.RecordedControl:
		outcome = "takes"
	case !found:
		run.cell(writerTransitionCell{phase: doc.phase, route: doc.route, input: doc.input.Name, copy: doc.copy, mode: "once", build: build, read: "response",
			skip: fmt.Sprintf("fallback_earlier holds no entry %s for %s", pairing, doc.input.Name)})
		return false
	}
	keeps := run.earlierCarries || run.self || outcome == "keeps"
	switch {
	case !keeps:
		doc.evidence, doc.recorded = "a recorded control, held to no kept outcome and recorded as evidence", true
	case !run.earlierCarries && !run.self && build == "current" && !run.carriesFallback[build]:
		doc.evidence = "the crossing's known failure named by the equal-byte fallback (LINUX-3832), recorded as evidence: the current build holds no fallback_marker"
	}
	reading, err := pmdoc.Parse(text)
	if err != nil {
		run.add(doc, "once", build, "response", "not observed: the old copy does not read: "+err.Error(), strconv.Quote(text))
		return false
	}
	doc.want = writerTransitionUntouched(doc.input, doc.copy, nil)
	if !keeps {
		doc.want = writerTransitionWantOf(reading, nil)
	}
	if doc.evidence != "" {
		doc.evidenceTrees = append([]*pmdoc.Node{doc.input.expected, doc.input.roomExpected, reading}, doc.input.allowed...)
	}
	doc.approval = &keeps
	doc.kept = keeps
	doc.text = text
	second := *doc
	second.copy += "-second-upload"
	for _, upload := range []*writerTransitionDocument{doc, &second} {
		number, _, err := run.latestVersion(doc.id)
		if err != nil {
			run.add(upload, "once", build, "version-count", "not observed: "+err.Error(), "")
			return false
		}
		if !run.upload(upload, build, text, asUser(dispatchTestLogin)) {
			return false
		}
		doc.versions = run.versionCount(upload, build, number)
	}
	doc.writer = build
	return true
}

// approval reads doc's reviews on build and holds the approval to carried: standing at number,
// the latest version, where it carries, and not standing there where it does not.
func (run *writerTransitionRun) approval(doc *writerTransitionDocument, build, mode string, number int, carried bool) {
	var reviews []servedReview
	answer, err := writerTransitionRequest(run.process(build), http.MethodGet, "/api/v1/artifacts/"+doc.id+"/reviews", "", asUser(dispatchTestLogin))
	if err != nil || answer.status != http.StatusOK || json.Unmarshal(answer.body, &reviews) != nil {
		run.add(doc, mode, build, "approval", fmt.Sprintf("not observed: %v %s", err, answer), "")
		return
	}
	stands := len(reviews) > 0 && reviews[0].State == "approved" && reviews[0].Version == number
	outcome := ""
	switch {
	case carried && !stands:
		outcome = fmt.Sprintf("the approval does not stand at the latest version %d", number)
	case !carried && stands:
		outcome = fmt.Sprintf("the approval carried to the latest version %d", number)
	}
	run.add(doc, mode, build, "approval", outcome, fmt.Sprintf("reviews, newest first: %+v", reviews))
}

// prepare readies the phase's after-edit controls and current-seeded controls on the current build
// ahead of its writes, so that their settlements run beside the writes: an unrelated paragraph
// appended through the room of each after-edit document, and a room the current build seeds for
// each current-seeded control.
func (run *writerTransitionRun) prepare(targets, controls []string) {
	if !slices.Contains(targets, "current") {
		return
	}
	paragraph := writerTransitionParagraph("An unrelated paragraph through the room.")
	for index := range run.file.Inputs {
		input := &run.file.Inputs[index]
		for _, control := range []string{"fallback-after-edit", "own-copy-after-edit"} {
			key := run.phase + "|" + control + "|current|" + input.Name
			doc := run.seeded[key]
			if doc == nil || !slices.Contains(controls, control) {
				continue
			}
			editor, err := run.dial("current", doc.id, run.pages["current"], nil)
			if err == nil {
				err = writerTransitionEdit(editor, func(tree *pmdoc.Node) error {
					tree.Children = append(tree.Children, writerTransitionClone(paragraph))
					return nil
				})
				if err == nil {
					_, err = writerTransitionRoom(editor)
				}
				editor.Close()
			}
			if err != nil {
				doc.phase, doc.route, doc.copy = run.phase, control, "through-current"
				run.add(doc, "once", "current", "room", "not observed: the edit before the upload: "+err.Error(), "")
				delete(run.seeded, key)
			}
			doc.writer = "current"
		}
		if input.FallbackCase && slices.Contains(controls, "fallback-current-seeded") {
			run.seeded[run.phase+"|fallback-current-seeded|current|"+input.Name] = run.seed(input, "current", "fallback-current-seeded", nil)
		}
	}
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
// change its tree is the predicted loss, recorded as evidence before the consumer-readiness gate
// and graded by block release's own-loss rule beside the gate-open build, while a stored text other
// than the one sent fails.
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
	doc.priority = "writer-transition-" + strings.ToLower(uuid.NewString()[:8])
	user := asUser(dispatchTestLogin)
	if _, ok := run.write(doc, build, http.MethodPost, "/api/v1/priorities", writerTransitionBody(map[string]string{"id": doc.priority, "title": "Writer transition " + doc.priority, "description": created}), user); !ok {
		return
	}
	doc.text = copy.text
	if _, ok := run.write(doc, build, http.MethodPatch, "/api/v1/priorities/"+doc.priority, writerTransitionBody(map[string]string{"description": copy.text}), user); !ok {
		return
	}
	stored, described, err := run.priorityDescription(build, doc.priority)
	switch {
	case err != nil:
		run.add(doc, "once", build, "description", "not observed: "+err.Error(), "")
		return
	case !described:
		run.add(doc, "once", build, "description", "not observed: GET /api/v1/priorities lists no priority "+doc.priority, "")
		return
	case stored != copy.text:
		run.add(doc, "once", build, "description-bytes", fmt.Sprintf("stored %q, not the text sent, %q", stored, copy.text), "")
	}
	cell := doc.cellOf("once", build, "description", "", fmt.Sprintf("stored %q", stored))
	cell.text = stored
	if cell.tree, err = pmdoc.Parse(stored); err != nil {
		cell.outcome = "the stored description does not read: " + err.Error()
	} else {
		cell.outcome = writerTransitionMatch(writerTransitionWritten(input, doc.copy, nil, nil).markdown, cell.tree)
	}
	cell.evidence = cell.outcome != "" && !run.earlierCarries && !run.gateOpen
	run.cell(cell)
}

// priorityDescription reads the description build serves for the priority id, and whether it lists
// that priority.
func (run *writerTransitionRun) priorityDescription(build, id string) (string, bool, error) {
	answer, err := writerTransitionRequest(run.process(build), http.MethodGet, "/api/v1/priorities", "", asUser(dispatchTestLogin))
	var listed struct {
		Priorities []struct {
			ID          string `json:"id"`
			Description string `json:"description"`
		} `json:"priorities"`
	}
	if err == nil && answer.status != http.StatusOK {
		err = errors.New("GET /api/v1/priorities answered " + answer.String())
	}
	if err == nil {
		err = json.Unmarshal(answer.body, &listed)
	}
	if err != nil {
		return "", false, err
	}
	for _, priority := range listed.Priorities {
		if priority.ID == id {
			return priority.Description, true, nil
		}
	}
	return "", false, nil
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
// Beside an earlier build that carries the change, every first answer is a success; beside the
// gate-open build, the earlier build's refusal is graded as the root's exception or fails.
func (run *writerTransitionRun) key(input *writerTransitionInput, control, build, text string) writerTransitionKey {
	doc := run.document(input, control, "", "first-on-"+build, build)
	doc.text, doc.newWriting = text, text == run.rendered(input) && run.newWriting(input, text)
	key := writerTransitionKey{doc: doc, key: uuid.NewString(), body: writerTransitionBody(map[string]string{"name": doc.name, "content": text}), first: build}
	before, err := run.storage(doc, build)
	if err != nil {
		run.add(doc, "once", build, "response", "not observed: the storage before the write: "+err.Error(), "")
		return key
	}
	answer, err := writerTransitionRequest(run.process(build), http.MethodPost, "/api/v1/issues/"+run.issue+"/artifacts", key.body, asKeyed(dispatchTestLogin, key.key))
	key.answer = answer
	switch {
	case err != nil:
		run.add(doc, "once", build, "response", "not observed: "+err.Error(), "")
	case answer.status >= 200 && answer.status <= 299:
		doc.id, _ = run.artifactNamed(run.issue, doc.name)
		run.add(doc, "once", build, "response", "", "accepted "+answer.String())
	case answer.status >= 400 && answer.status <= 499 && build == "earlier" && !run.earlierCarries && !run.gateOpen:
		after, err := run.storage(doc, build)
		switch outcome, stored := writerTransitionRefusal("refused: "+answer.String(), before, after); {
		case err != nil:
			run.add(doc, "once", build, "response", "not observed: the storage after the refusal: "+err.Error(), "")
		case stored:
			cell := doc.cellOf("once", build, "response", outcome, "")
			cell.stored = true
			run.cell(cell)
		default:
			run.add(doc, "once", build, "response", "", "refused, as the keyed schedule predicts beside an earlier build that lacks the change, and stored nothing: "+answer.String())
		}
	default:
		run.refused(doc, build, "refused: "+answer.String(), "", before)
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
		next.text, next.newWriting = key.doc.text, key.doc.newWriting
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
		doc.want = writerTransitionUntouched(doc.input, doc.copy, []*pmdoc.Node{paragraph})
		doc.want.version = writerTransitionWritten(doc.input, doc.copy, nil, nil).markdown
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

// seedAll seeds each input but an inline one on the earlier build alone through the room, once
// for the copies and once for each slot, waits for all of them to settle together, approves the
// documents whose reads take the approval, takes the copies' cold reads on a fresh process of the
// earlier build, and keeps the earlier build's copies.
func (run *writerTransitionRun) seedAll(slots []writerTransitionSlot) []*writerTransitionDocument {
	run.phase = "seeded-on-the-earlier-build"
	var copies, all, approved []*writerTransitionDocument
	for index := range run.file.Inputs {
		input := &run.file.Inputs[index]
		if input.Inline != nil {
			continue
		}
		doc := run.seed(input, "earlier", "room-seed", nil)
		copies, all = append(copies, doc), append(all, doc)
		if input.Approve {
			approved = append(approved, doc)
		}
		for _, slot := range slots {
			if !writerTransitionApplies(input, slot.control) {
				continue
			}
			var after []*pmdoc.Node
			if slot.control == "doc-edit" {
				after = []*pmdoc.Node{writerTransitionParagraph("Tail.")}
			}
			seeded := run.seed(input, "earlier", slot.control, after)
			run.seeded[slot.phase+"|"+slot.control+"|"+slot.build+"|"+input.Name] = seeded
			all = append(all, seeded)
			if writerTransitionApproved(input, slot.control) {
				approved = append(approved, seeded)
			}
		}
		unrelated := run.seed(input, "earlier", "unrelated-append", nil)
		run.seeded["unrelated-append|"+input.Name] = unrelated
		all = append(all, unrelated)
	}
	run.settle(all)
	for _, doc := range approved {
		run.builds.previous().call(run.t, http.MethodPost, "/api/v1/artifacts/"+doc.id+"/reviews", `{"state":"approved"}`, http.StatusCreated)
	}
	run.stop("earlier")
	run.start("earlier")
	for _, doc := range copies {
		run.capture(doc, "earlier")
	}
	run.previousWritings()
	run.ownLosses()
	for _, doc := range copies {
		run.read(doc, "earlier", "cold", false)
	}
	run.t.Logf("writer transition: seeding %d documents and their cold reads took the row to %s", len(all), time.Since(run.started).Round(time.Second))
	return copies
}

// ownLosses selects each input's own_loss entry for the earlier build, its commit's or, in the
// gate-open pairing, gate-open's: the copies that build's writer makes otherwise than the merge base
// does, measured before the run, which the run compares with and never with a copy it reads.
func (run *writerTransitionRun) ownLosses() {
	if run.self {
		return
	}
	for _, input := range run.file.Inputs {
		key := writerTransitionSelect(func(key string) bool { _, held := input.measured[key]; return held }, run.earlierCommit, false, run.gateOpen)
		run.ownLoss[input.Name] = input.measured[key]
		for _, copy := range input.measured[key] {
			if copy.tree == nil {
				run.t.Logf("input %s: own_loss %s measures the earlier build's %s copy %q, which does not read", input.Name, key, copy.name, copy.text)
			}
		}
	}
}

// writes submits every copy of every input through every route to each of targets, runs the
// phase's controls there and the old CLI, and takes each write's reads on readers.
func (run *writerTransitionRun) writes(targets, readers, controls []string, oldCLI bool) []*writerTransitionDocument {
	var written []*writerTransitionDocument
	started := time.Now()
	run.prepare(targets, controls)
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
			doc.text = text
			before, err := run.storage(doc, build)
			if err != nil {
				run.add(doc, "once", build, "response", "not observed: the storage before the write: "+err.Error(), "")
				continue
			}
			invocation := run.builds.previousCLI().run(run.t, run.process(build), run.t.TempDir(), "artifact", "--issue", run.issue, "--name", doc.name, "--content", text)
			id, stored := run.artifactNamed(run.issue, doc.name)
			switch {
			case invocation.code != 0:
				run.refusal(doc, build, invocation, before, strconv.Quote(text))
			case !stored:
				run.add(doc, "once", build, "response", "the command exited 0 and stored no document", strconv.Quote(text))
			default:
				doc.id = id
				run.add(doc, "once", build, "response", "", fmt.Sprintf("the earlier build's CLI against the %s: %q", run.buildName(build), text))
				settling = append(settling, doc)
			}
		}
	}
	if run.phase == "overlap" && slices.Contains(targets, "current") {
		for index := range run.file.Inputs {
			input := &run.file.Inputs[index]
			key := input.Name + "|current"
			if input.Inline != nil || len(run.uploaded[key]) != 0 {
				continue
			}
			// Equal copies collapse to one upload, which overlap's append already consumed;
			// rollback still needs a document whose latest version the current build stamped.
			doc := run.document(input, "whole-upload", "", "reserved-for-rollback-append", "current")
			if run.upload(doc, "current", run.rendered(input), asUser(dispatchTestLogin)) {
				run.uploaded[key] = append(run.uploaded[key], doc)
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
		if input.Inline == nil {
			keys = append(keys, run.key(input, control, build, texts(input)))
		}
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
		if run.file.Inputs[index].Inline == nil {
			docs = append(docs, run.seed(&run.file.Inputs[index], build, "returned-page", nil))
		}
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
	file := writerTransitionLoad(t, true)
	t.Run("comparison-holds-an-empty-first-paragraph", func(t *testing.T) { writerTransitionComparison(t, file) })
	t.Run("blocks-read-holds-footnote-calls", writerTransitionFootnoteBlocks)
	t.Run("deletion-version-uses-running-build-and-route", writerTransitionDeletionVersionUsesTheRunningBuildAndRoute)
	t.Run("prerequisite-evidence-does-not-hide-unrelated-failures", writerTransitionPrerequisiteEvidenceDoesNotHideAnUnrelatedFailure)
	t.Run("version-baselines-select-and-retain-the-pre-deletion-version", writerTransitionVersionBaselineControls)
	t.Run("final-hard-break-family-rests-on-p", writerTransitionFinalBreakFamily)
	t.Run("a-refusal-that-stored-anything-fails", writerTransitionRefusalThatStoredFails)
	t.Run("the-earlier-build-shows-its-own-result-for-its-rendering", writerTransitionEarlierOwnRenderingCells)
	t.Run("an-unrelated-edit-refused-by-the-earlier-build-fails", writerTransitionUnrelatedEditRefusalFails)
	t.Run("gate-open-selector", writerTransitionGateOpenSelector)
	t.Run("gate-open-own-loss-by-measured-bytes", writerTransitionGateOpenOwnLoss)
	t.Run("gate-open-row-a-parity", writerTransitionGateOpenParity)
	t.Run("gate-open-exempt-refusal", writerTransitionGateOpenException)
	t.Run("shared-input-set", writerTransitionSharedInputSet)
	run := writerTransitionNewRun(t, file)
	defer run.report()
	both := []string{"earlier", "current"}
	rollback := []string{"unchanged-reupload", "byte-identical-replace", "doc-edit", "old-page-append", "genuine-deletion-by-room-update", "genuine-deletion-by-doc-edit", "unrelated-append", "unrelated-insert", "unrelated-block-replace", "unrelated-suggestion-accept"}
	unseeded := func(control string) bool {
		return control == "unrelated-append" || control == "fallback-current-seeded" || slices.Contains(writerTransitionUnrelatedEdits, control)
	}
	var slots []writerTransitionSlot
	for _, control := range writerTransitionControls {
		for _, build := range both {
			switch {
			case unseeded(control):
			case build == "earlier" && (control == "fallback-after-edit" || strings.HasPrefix(control, "own-copy")):
			default:
				slots = append(slots, writerTransitionSlot{"overlap", control, build})
			}
		}
	}
	for _, control := range rollback {
		if !unseeded(control) {
			slots = append(slots, writerTransitionSlot{"rollback", control, "earlier"})
		}
	}
	copies := run.seedAll(slots)

	run.start("current")
	run.phase = "overlap"
	var approvals []*writerTransitionApproval
	for _, doc := range copies {
		doc.phase, doc.route, doc.copy = run.phase, "current-reads", "seeded-on-earlier"
		run.read(doc, "current", "after-other", true)
		run.capture(doc, "current")
		if doc.input.Approve {
			approvals = append(approvals, run.approvedRoom(doc, "current"))
		}
	}
	run.unrelatedSources([]string{"overlap", "rollback"})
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
	for _, doc := range copies {
		if doc.input.Approve {
			approvals = append(approvals, run.approvedRoom(doc, "earlier"))
		}
	}
	written = append(written, run.writes([]string{"earlier"}, []string{"earlier"}, rollback, false)...)
	for _, approval := range approvals {
		run.idle(approval)
	}
	run.settle(written)
	run.cold(written, []string{"earlier"})
	run.earlierOwnResults()
}

// Route B's and route C's activation: the earlier build alone, its stop, the current build alone
// on the same database, and the rollback to the earlier build alone. Each phase submits the texts
// a page or a client of either build holds through every route, and reads back.
func TestAWriterChangeCrossesACutover(t *testing.T) {
	file := writerTransitionLoad(t, false)
	run := writerTransitionNewRun(t, file)
	run.cutover = true
	defer run.report()
	earlierControls := []string{"unchanged-reupload", "genuine-deletion-by-room-update", "genuine-deletion-by-doc-edit", "other-checked-upload"}
	cutoverControls := []string{"unchanged-reupload", "old-page-append", "genuine-deletion-by-room-update", "genuine-deletion-by-doc-edit", "other-checked-upload", "fallback-after-edit", "fallback-current-seeded", "own-copy", "own-copy-line-feed", "own-copy-after-edit"}
	rollbackControls := []string{"genuine-deletion-by-room-update", "genuine-deletion-by-doc-edit", "unrelated-append"}
	var slots []writerTransitionSlot
	for _, control := range earlierControls {
		slots = append(slots, writerTransitionSlot{"earlier-alone", control, "earlier"})
	}
	for _, control := range cutoverControls {
		if control != "fallback-current-seeded" {
			slots = append(slots, writerTransitionSlot{"cutover", control, "current"})
		}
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

func writerTransitionDeletionVersionUsesTheRunningBuildAndRoute(t *testing.T) {
	const earlier = "497e31d84cba23496552152d7d30d45b53b01400"
	const current = "8d26bf9c73068d797d594ec9899c0e6901d83fb9"
	const main = "b5d250267c3126086841c5cf2901874bfeb7a212"
	input := writerTransitionInput{DeletionVersion: map[string]string{
		earlier: "deleted", main: "none", "carrying": "deleted",
		earlier + "/genuine-deletion-by-room-update": "deleted",
		earlier + "/genuine-deletion-by-doc-edit":    "deleted",
		current + "/genuine-deletion-by-room-update": "none",
		current + "/genuine-deletion-by-doc-edit":    "deleted",
	}}
	for _, test := range []struct {
		commit, route, pairing, key, value string
	}{
		{earlier, "genuine-deletion-by-room-update", earlier, earlier + "/genuine-deletion-by-room-update", "deleted"},
		{earlier, "genuine-deletion-by-doc-edit", earlier, earlier + "/genuine-deletion-by-doc-edit", "deleted"},
		{current, "genuine-deletion-by-room-update", earlier, current + "/genuine-deletion-by-room-update", "none"},
		{current, "genuine-deletion-by-doc-edit", earlier, current + "/genuine-deletion-by-doc-edit", "deleted"},
		{main, "genuine-deletion-by-room-update", main, main, "none"},
		{main, "genuine-deletion-by-doc-edit", "carrying", "carrying", "deleted"},
	} {
		t.Run(test.commit+"/"+test.route+"/"+test.pairing, func(t *testing.T) {
			key, value, found := input.deletionExpectation(test.commit, test.route, test.pairing, false, test.commit == earlier || test.commit == current)
			if !found || key != test.key || value != test.value {
				t.Fatalf("deletion expectation = (%q, %q, %t), want (%q, %q, true)", key, value, found, test.key, test.value)
			}
		})
	}
	t.Run("missing-routed-entry-is-not-a-pairing-fallback", func(t *testing.T) {
		delete(input.DeletionVersion, current+"/genuine-deletion-by-room-update")
		key, _, found := input.deletionExpectation(current, "genuine-deletion-by-room-update", earlier, false, true)
		if found || key != current+"/genuine-deletion-by-room-update" {
			t.Fatalf("missing routed expectation fell back to %q, found %t", key, found)
		}
	})
	// Production writes a final hard break as a backslash and versions its deletion, while a build
	// carrying the change writes the block alike before and after it and versions none.
	const production = "6cece6d2631cdcae657df24b08c873a9acc6e08d"
	const head = "1111111111111111111111111111111111111111"
	byBuild := writerTransitionInput{DeletionVersion: map[string]string{
		production: "deleted", production + "/carrying": "none", main: "deleted",
		"carrying": "deleted", "gate-open": "deleted", "gate-open/carrying": "none",
	}}
	for _, test := range []struct {
		name, running, pairing string
		byCarrying, found      bool
		key, value             string
	}{
		{"the-earlier-build-deletes", production, production, false, true, production, "deleted"},
		{"a-current-build-carrying-the-change-deletes", head, production, true, true, production + "/carrying", "none"},
		{"both-builds-carry-the-change", head, "carrying", true, true, "carrying", "deleted"},
		{"a-current-build-beside-the-gate-open-build", head, "gate-open", true, true, "gate-open/carrying", "none"},
		{"no-entry-for-the-deleting-build-is-no-earlier-entry", head, main, true, false, main + "/carrying", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			key, value, found := byBuild.deletionExpectation(test.running, "genuine-deletion-by-room-update", test.pairing, test.byCarrying, false)
			if found != test.found || key != test.key || value != test.value {
				t.Fatalf("deletion expectation = (%q, %q, %t), want (%q, %q, %t)", key, value, found, test.key, test.value, test.found)
			}
		})
	}
}

func writerTransitionPrerequisiteEvidenceDoesNotHideAnUnrelatedFailure(t *testing.T) {
	written, err := pmdoc.Parse("Held.\n")
	if err != nil {
		t.Fatal(err)
	}
	unrelated, err := pmdoc.Parse("Unrelated content.\n")
	if err != nil {
		t.Fatal(err)
	}
	held := writerTransitionClone(written)
	held.Children[0].Children = append(held.Children[0].Children, &pmdoc.Node{Type: "hardbreak"})
	input := &writerTransitionInput{Name: "no-own-copy-marker", expected: written, roomExpected: held}
	doc := &writerTransitionDocument{input: input, route: "own-copy",
		evidence: writerTransitionOwnCopyFailure + ": no own_copy_marker", prerequisite: true,
		evidenceTrees: []*pmdoc.Node{written, held}}
	run := &writerTransitionRun{self: true}
	for _, test := range []struct {
		name     string
		tree     *pmdoc.Node
		evidence bool
	}{
		{"known-loss", written, true},
		{"unrelated-tree", unrelated, false},
		{"missing-tree", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			run.tree(doc, doc.cellOf("once", "current", "room", "", ""), []*pmdoc.Node{held}, test.tree)
			cell := run.cells[len(run.cells)-1]
			if cell.outcome == "" || cell.evidence != test.evidence {
				t.Fatalf("outcome %q, evidence %t; want nonempty outcome and evidence %t", cell.outcome, cell.evidence, test.evidence)
			}
		})
	}
	for _, test := range []struct{ read, outcome string }{
		{"response", "refused: unrelated write failure"},
		{"live", "served a text that does not read"},
		{"room", "not observed: socket failure"},
		{"automatic-version", "an automatic path wrote an unrelated version"},
		{"version-bytes", "the saved version changed its bytes"},
		{"approval", "unrelated review read failure"},
	} {
		t.Run(test.read, func(t *testing.T) {
			cell := doc.mark(writerTransitionCell{read: test.read, outcome: test.outcome})
			if cell.evidence || cell.outcome != test.outcome {
				t.Fatalf("unrelated failure was changed or excused: %+v", cell)
			}
		})
	}
	for _, reason := range []string{"fallback_marker", "recorded_control"} {
		t.Run(reason+"-does-not-hide-unrelated-failures", func(t *testing.T) {
			control := *doc
			control.route, control.evidence, control.prerequisite = "unchanged-reupload", reason, false
			run.tree(&control, control.cellOf("once", "current", "room", "", ""), []*pmdoc.Node{held}, unrelated)
			cell := run.cells[len(run.cells)-1]
			if cell.evidence || cell.outcome == "" {
				t.Fatalf("unrelated control tree was excused: %+v", cell)
			}
			cell = control.mark(writerTransitionCell{read: "response", outcome: "refused: unrelated write failure"})
			if cell.evidence {
				t.Fatalf("unrelated control write was excused: %+v", cell)
			}
			recorded := *control.input
			recorded.RecordedControl = true
			control.input, control.writer = &recorded, "earlier"
			mixed := &writerTransitionRun{}
			if mixed.earlierLoss(&control, cell) {
				t.Fatal("the rejected unrelated write was reclassified as a predecessor loss")
			}
		})
	}
	t.Run("fallback_marker-exempts-only-the-approval-read", func(t *testing.T) {
		fallback := &writerTransitionRun{self: true, carriesFallback: map[string]bool{"current": false}}
		control := &writerTransitionDocument{input: input, route: "fallback-after-edit"}
		fallback.ungraded(control, "current", "the fallback set's control", "fallback_marker")
		approval := control.mark(writerTransitionCell{read: "approval", outcome: "the approval carried to the latest version 4"})
		if !approval.evidence || !fallback.evidenceAllowed(approval) || !strings.Contains(approval.outcome, "fallback_marker") {
			t.Fatalf("the capability-dependent approval read is not absent-capability evidence: %+v", approval)
		}
		for _, read := range []string{"room", "live", "blocks", "version"} {
			fallback.tree(control, control.cellOf("once", "current", read, "", ""), []*pmdoc.Node{unrelated}, written)
			if cell := fallback.cells[len(fallback.cells)-1]; cell.evidence || cell.outcome == "" {
				t.Fatalf("a %s read failure of a fallback cell was excused: %+v", read, cell)
			}
		}
	})
	t.Run("row-b-fails-as-evidence-only-beside-a-build-that-lacks-the-change", func(t *testing.T) {
		for _, test := range []struct {
			name string
			run  *writerTransitionRun
			want bool
		}{
			{"row B beside an earlier build without change_marker", &writerTransitionRun{cutover: true}, true},
			{"row B beside an earlier build that holds change_marker", &writerTransitionRun{cutover: true, earlierCarries: true}, false},
			{"row B beside its own build", &writerTransitionRun{cutover: true, self: true}, false},
			{"row A beside an earlier build without change_marker", &writerTransitionRun{}, false},
		} {
			if got := test.run.cutoverEvidence(); got != test.want {
				t.Errorf("%s: a failing cell is evidence: %t, want %t", test.name, got, test.want)
			}
		}
	})
	t.Run("a-corpus-display-change-marker-is-found", func(t *testing.T) {
		dir := t.TempDir()
		at := func(parts ...string) string { return filepath.Join(append([]string{dir}, parts...)...) }
		if writerTransitionHolds(t, at, writerTransitionChangeRoots, "lists-after-indented-code.md") {
			t.Fatal("an absent change marker was found")
		}
		if err := os.MkdirAll(at("pmdoc", "testdata", "corpus-display"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at("pmdoc", "testdata", "corpus-display", "lists-after-indented-code.md"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !writerTransitionHolds(t, at, writerTransitionChangeRoots, "lists-after-indented-code.md") {
			t.Fatal("a change marker under pmdoc/testdata/corpus-display was not found")
		}
	})
	for _, test := range []struct {
		name string
		cell writerTransitionCell
		want bool
	}{
		{"prerequisite", writerTransitionCell{prerequisite: true}, true},
		{"class-1", writerTransitionCell{class1: true}, true},
		{"predecessor-or-recorded-control", writerTransitionCell{evidence: true}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, pairing := range []*writerTransitionRun{run, &writerTransitionRun{earlierCarries: true}} {
				if got := pairing.evidenceAllowed(test.cell); got != test.want {
					t.Fatalf("self=%t, earlierCarries=%t: evidence allowed %t, want %t", pairing.self, pairing.earlierCarries, got, test.want)
				}
			}
		})
	}
}

// writerTransitionTree reads markdown for a build-free case, which fails where it does not read.
func writerTransitionTree(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("read %q: %v", markdown, err)
	}
	return tree
}

// writerTransitionClassItem is the class item's authored tree: an empty paragraph, then After.
func writerTransitionClassItem(t *testing.T) *pmdoc.Node {
	t.Helper()
	tree, err := writerTransitionDecode(json.RawMessage(`{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph"},{"type":"paragraph","content":[{"type":"text","text":"After"}]}]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// writerTransitionRefusalThatStoredFails holds the storage check after every refusal: a refusal
// keeps its outcome only where the store holds after it what it held before, and a refusal that
// stored anything fails even where another rule would record it as evidence.
func writerTransitionRefusalThatStoredFails(t *testing.T) {
	const refusal = `refused: 400 {"code":"INVALID_MARKDOWN"}`
	before := writerTransitionStorage{documents: 1, versions: 2, latest: "Host.\n\nTarget.\n", ceiling: 7}
	t.Run("nothing-stored", func(t *testing.T) {
		if outcome, stored := writerTransitionRefusal(refusal, before, before); outcome != refusal || stored {
			t.Fatalf("a refusal after which the store held what it held before became %q (stored %t)", outcome, stored)
		}
	})
	for _, test := range []struct {
		name   string
		change func(storage *writerTransitionStorage)
	}{
		{"a-document", func(storage *writerTransitionStorage) { storage.documents++ }},
		{"a-new-spec", func(storage *writerTransitionStorage) { storage.issues++ }},
		{"a-version", func(storage *writerTransitionStorage) { storage.versions++ }},
		{"the-latest-version-bytes", func(storage *writerTransitionStorage) { storage.latest = "- []()\n" }},
		{"a-room-update", func(storage *writerTransitionStorage) { storage.ceiling++ }},
		{"a-priority-description", func(storage *writerTransitionStorage) { storage.description, storage.described = "- []()\n", true }},
	} {
		t.Run("stored-"+test.name, func(t *testing.T) {
			after := before
			test.change(&after)
			if outcome, stored := writerTransitionRefusal(refusal, before, after); !stored || !strings.HasPrefix(outcome, "refused, and stored") || !strings.HasSuffix(outcome, refusal) {
				t.Fatalf("a refusal that stored %s was recorded as %q (stored %t)", test.name, outcome, stored)
			}
		})
	}
	t.Run("a-stored-refusal-is-never-evidence-in-row-a", func(t *testing.T) {
		input := &writerTransitionInput{Name: "two-empty-paragraphs-only", RecordedControl: true, expected: writerTransitionTree(t, "Held.\n")}
		doc := &writerTransitionDocument{input: input, phase: "overlap", route: "whole-upload", copy: "earlier-live-text-to-current", writer: "earlier"}
		after := before
		after.versions++
		run := &writerTransitionRun{}
		cell := doc.cellOf("once", "current", "response", "", "")
		cell.outcome, cell.stored = writerTransitionRefusal(refusal, before, after)
		cell = run.classified(doc, cell)
		if !cell.evidence {
			t.Fatalf("the earlier build's own loss of a shape the R1 ruling adds no longer records this refusal as evidence, so the case shows nothing: %+v", cell)
		}
		if verdict, message := run.verdict(cell); verdict != "fail" {
			t.Fatalf("a refusal that stored a version was graded %s: %s", verdict, message)
		}
		cell.stored = false
		if verdict, message := run.verdict(cell); verdict != "pass" {
			t.Fatalf("the same refusal with nothing stored is no longer evidence (%s: %s), so the case shows nothing", verdict, message)
		}
	})
}

// writerTransitionEarlierOwnRenderingCells holds the cells that show the earlier build's own result
// for its rendering of a tree this change stored: the run sends it each text it served unreadable for
// a document the current build wrote, unless a write of its own already shows those bytes, and a
// text it stores and reads fails.
func writerTransitionEarlierOwnRenderingCells(t *testing.T) {
	const rendering = "- \n\n  ```\n  x\n  ```\n"
	const seam = "- Words\n  | a |\n  | --- |\n  | b |\n  - \n"
	unreadable := "served a text that does not read: block b is a bullet_list whose range reads as more than one block"
	cells := []writerTransitionCell{
		{input: "two-empty-paragraphs-then-code", build: "earlier", writer: "current", read: "blocks", text: rendering, outcome: unreadable},
		{input: "two-empty-paragraphs-then-code", build: "earlier", writer: "current", read: "live", text: rendering, outcome: "/doc holds 2 children (bullet_list, code_block), want 1 (bullet_list)"},
		{input: "two-empty-paragraphs-then-code", build: "earlier", writer: "current", read: "blocks", text: rendering, outcome: unreadable},
		{input: "seam-after-a-table-emptied-task", build: "earlier", writer: "current", read: "blocks", text: seam, outcome: unreadable},
		{input: "seam-after-a-table-emptied-task", build: "earlier", writer: "earlier", read: "blocks", text: seam, outcome: unreadable},
		{input: "class-tight", build: "current", writer: "current", read: "blocks", text: "- After\n", outcome: unreadable},
	}
	renderings := writerTransitionOwnRenderings(cells)
	if len(renderings) != 1 || len(renderings["two-empty-paragraphs-then-code"]) != 1 || renderings["two-empty-paragraphs-then-code"][0] != rendering {
		t.Fatalf("the texts sent to the earlier build for its own result are %q, want only the code block's rendering %q", renderings, rendering)
	}
	if outcome := writerTransitionOwnResult(rendering, false); outcome != "" {
		t.Fatalf("the earlier build's unreadable read of its own rendering failed: %s", outcome)
	}
	if outcome := writerTransitionOwnResult(rendering, true); outcome == "" {
		t.Fatal("the earlier build's read of its own rendering passed, so the reads of those bytes would not go to the root")
	}
}

// writerTransitionUnrelatedEditRefusalFails holds the unrelated edits: the earlier build's refusal of
// an unrelated edit of a document of this change's writing fails in every pairing that lacks the
// change, the gate-open one among them where an own_loss copy and the earlier build's own refusal
// hold the same bytes, and the refusal control fails a run that would excuse it.
func writerTransitionUnrelatedEditRefusalFails(t *testing.T) {
	const sent = "A refused paragraph.\n"
	input := &writerTransitionInput{Name: "class-tight", expected: writerTransitionClassItem(t)}
	doc := &writerTransitionDocument{input: input, phase: "overlap", route: "unrelated-refused-control", copy: "through-earlier", writer: "current", text: sent}
	earlierRefusal := writerTransitionCell{input: "class-tight", build: "earlier", writer: "earlier", read: "response", text: sent, outcome: "refused: 400 {}"}
	for _, pairing := range []struct {
		name string
		run  *writerTransitionRun
	}{
		{"beside-an-earlier-build-that-lacks-the-change", &writerTransitionRun{}},
		{"beside-the-gate-open-build", &writerTransitionRun{gateOpen: true, file: writerTransitionFile{OwnLossLimit: "dispatch://LINUX-2406/comment/list"},
			ownLoss: map[string][]writerTransitionMeasured{"class-tight": {{name: "earlier-live-text", text: sent}}}, cells: []writerTransitionCell{earlierRefusal}}},
	} {
		t.Run(pairing.name, func(t *testing.T) {
			cell := pairing.run.classified(doc, doc.cellOf("once", "earlier", "response", "refused: 400 {}", ""))
			verdict, message := pairing.run.verdict(cell)
			if verdict != "fail" {
				t.Fatalf("the earlier build's refusal of an unrelated edit was graded %s: %s", verdict, message)
			}
			if outcome := writerTransitionRefusalControl(verdict, message); outcome != "" {
				t.Fatalf("the refusal control failed a run that fails the refusal: %s", outcome)
			}
		})
	}
	t.Run("the-control-fails-a-run-that-excuses-the-refusal", func(t *testing.T) {
		if outcome := writerTransitionRefusalControl("pass", "recorded as evidence: refused: 400 {}"); outcome == "" {
			t.Fatal("the refusal control passed a run that recorded the earlier build's refusal of an unrelated edit as evidence")
		}
	})
}

// writerTransitionGateOpenSelector holds the gate-open selector: the loader takes gate-open as a key
// of each earlier-build member, and the run reads it beside an earlier build that holds p_marker and
// lacks change_marker where no key of that build's commit is present; an exact commit key wins, and
// carrying wins beside a build that holds change_marker. There a missing entry fails, never a skip.
func writerTransitionGateOpenSelector(t *testing.T) {
	const commit = "6cece6d2631cdcae657df24b08c873a9acc6e08d"
	const other = "1111111111111111111111111111111111111111"
	keys := func(held ...string) func(string) bool {
		return func(key string) bool { return slices.Contains(held, key) }
	}
	for _, test := range []struct {
		name              string
		has               func(string) bool
		commit            string
		carries, gateOpen bool
		want              string
	}{
		{"an-exact-commit-key-wins", keys(commit, "gate-open"), commit, false, true, commit},
		{"gate-open-beside-a-build-with-p-marker-and-without-change-marker", keys(commit, "gate-open"), other, false, true, "gate-open"},
		{"no-gate-open-beside-a-build-without-p-marker", keys(commit, "gate-open"), other, false, false, other},
		{"carrying-beside-a-build-with-change-marker", keys(commit, "gate-open", "carrying"), commit, true, true, "carrying"},
		{"a-missing-gate-open-entry-names-the-commit", keys(commit), other, false, true, other},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := writerTransitionSelect(test.has, test.commit, test.carries, test.gateOpen); got != test.want {
				t.Fatalf("selected %q, want %q", got, test.want)
			}
		})
	}
	for _, test := range []struct {
		name                                string
		self, earlierCarries, earlierHoldsP bool
		want                                bool
	}{
		{"p-marker-without-change-marker", false, false, true, true},
		{"p-marker-and-change-marker", false, true, true, false},
		{"the-same-source-pairing", true, true, true, false},
		{"no-p-marker", false, false, false, false},
	} {
		t.Run("pairing-"+test.name, func(t *testing.T) {
			if got := writerTransitionGateOpen(test.self, test.earlierCarries, test.earlierHoldsP); got != test.want {
				t.Fatalf("gate-open pairing %t, want %t", got, test.want)
			}
		})
	}
	t.Run("version-baselines-read-gate-open", func(t *testing.T) {
		markdown := "- After\n"
		input := writerTransitionInput{VersionBaselines: map[string]writerTransitionVersionBaseline{"gate-open": {Commit: commit, Markdown: &markdown}}}
		if _, selector, found := input.versionBaseline(other, false, true); !found || selector != "gate-open" {
			t.Fatalf("selector %q, found %t; want gate-open", selector, found)
		}
		if _, selector, found := input.versionBaseline(other, false, false); found {
			t.Fatalf("a build without p_marker read the gate-open baseline %q", selector)
		}
	})
	t.Run("a-missing-entry-fails-in-the-gate-open-pairing", func(t *testing.T) {
		cell := writerTransitionCell{skip: "deletion_version holds no entry " + other}
		if verdict, _ := (&writerTransitionRun{gateOpen: true}).verdict(cell); verdict != "fail" {
			t.Fatalf("a missing entry beside the gate-open build was graded %s", verdict)
		}
		if verdict, _ := (&writerTransitionRun{}).verdict(cell); verdict != "skip" {
			t.Fatalf("a missing entry before the gate was graded %s, want a named skip", verdict)
		}
	})
	t.Run("the-loader-takes-gate-open-keys", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "inputs.json")
		doc := func(paragraphs ...string) map[string]any {
			var content []any
			for _, words := range paragraphs {
				content = append(content, map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": words}}})
			}
			return map[string]any{"type": "doc", "content": content}
		}
		raw := writerTransitionBody(map[string]any{"change_marker": "task-words-then-a-paragraph.md", "inputs": []any{map[string]any{
			"name": "two-paragraphs", "seed": doc("a", "b"), "expected": doc("a", "b"), "delete": []int{1}, "deleted": doc("a"),
			"deletion_version":  map[string]string{"gate-open": "deleted", "gate-open/carrying": "none"},
			"fallback_earlier":  map[string]string{"gate-open": "keeps"},
			"version_baselines": map[string]any{"gate-open": map[string]any{"commit": commit, "input": "two-paragraphs", "markdown": "a\n\nb\n", "expected": doc("a", "b")}},
			"own_loss":          map[string]map[string]string{"gate-open": {"earlier-live-text": "a\n\nb\n", "insert": "Host.\n\na\n\nb\n"}},
			"previous_writings": map[string]any{"gate-open": map[string]string{"live": "a\n\nb\n"}},
		}}})
		if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DISPATCH_WRITER_TRANSITION_INPUTS", path)
		input := writerTransitionLoad(t, false).Inputs[0]
		if copies := input.measured["gate-open"]; len(copies) != 2 || copies[0].name != "earlier-live-text" || copies[0].tree == nil || copies[1].name != "insert" {
			t.Fatalf("own_loss under gate-open measured %+v", copies)
		}
	})
}

// writerTransitionGateOpenOwnLoss holds block release's own-loss rule beside the gate-open build: a
// read of the earlier build's writing byte-equal to a measured copy and read as it is its own loss,
// reported and not graded; while own_loss_limit names the list, so is a refusal or an unreadable read
// of those bytes, graded against the earlier build's refusal or unreadable read of the same bytes in
// this run, which the report names, and a version this change's build will not serve where the
// earlier build will not either. This change's own writing, a read that also loses another block,
// other bytes, a limit cell without its earlier-build result and a kept outcome each fail.
func writerTransitionGateOpenOwnLoss(t *testing.T) {
	const copyText, previousText, hostText = "- After\n", "* After\n", "Host.\n\n- After\n"
	copyTree, previousTree, hostTree := writerTransitionTree(t, copyText), writerTransitionTree(t, previousText), writerTransitionTree(t, hostText)
	measured := []writerTransitionMeasured{{"earlier-live-text", copyText, copyTree}, {"previous-live", previousText, previousTree}, {"insert", hostText, hostTree}}
	gate := func(limit string, cells ...writerTransitionCell) *writerTransitionRun {
		return &writerTransitionRun{gateOpen: true, earlierCommit: "6cece6d2631cdcae657df24b08c873a9acc6e08d", file: writerTransitionFile{OwnLossLimit: limit},
			ownLoss: map[string][]writerTransitionMeasured{"class-tight": measured}, cells: cells}
	}
	const list = "dispatch://LINUX-2406/comment/9dedb761-8193-4ab6-82f1-5b8ce339ba50"
	read := func(build, writer, route, copy, read, authored, text string, tree *pmdoc.Node) writerTransitionCell {
		return writerTransitionCell{phase: "overlap", route: route, input: "class-tight", copy: copy, mode: "warm", build: build, read: read,
			writer: writer, authored: authored, text: text, tree: tree, outcome: "/doc[0]/bullet_list[0]/list_item holds 1 children (paragraph), want 2 (empty paragraph, paragraph)"}
	}
	ownWrite := read("earlier", "earlier", "room-seed", "", "live", "input", copyText, copyTree)
	earlierRefusal := writerTransitionCell{phase: "overlap", route: "whole-upload", input: "class-tight", copy: "earlier-live-text-to-earlier", mode: "once", build: "earlier", read: "response",
		writer: "earlier", text: copyText, outcome: "refused: 400 {}"}
	earlierUnreadable := read("earlier", "earlier", "room-seed", "", "blocks", "input", copyText, nil)
	earlierUnreadable.outcome = "served a text that does not read: block b reads as more than one block"
	refusal := writerTransitionCell{phase: "overlap", route: "whole-upload", input: "class-tight", copy: "earlier-live-text-to-current", mode: "once", build: "current", read: "response",
		writer: "current", authored: "input", text: copyText, outcome: "refused: 400 {}"}
	unreadable := read("current", "earlier", "room-seed", "", "version", "input", copyText, nil)
	unreadable.outcome = "served a text that does not read: outside Proof schema"
	unserved := writerTransitionCell{phase: "overlap", route: "room-seed", input: "class-tight", mode: "warm", build: "current", read: "version", writer: "earlier", doc: "d", number: 2,
		unserved: true, text: copyText, outcome: "not observed: <nil> 409 {}"}
	earlierUnserved := unserved
	earlierUnserved.build = "earlier"
	earlierServed := earlierUnserved
	earlierServed.unserved, earlierServed.outcome = false, ""
	kept := read("current", "current", "unchanged-reupload", "through-current", "version", "input", copyText, copyTree)
	kept.kept, kept.writer = true, "earlier"
	alsoLost := read("earlier", "earlier", "doc-edit", "through-earlier", "live", "", copyText, copyTree)
	hosted := read("earlier", "earlier", "insert", "earlier-live-text-to-earlier", "live", "host", hostText, hostTree)
	earlierAccepts := earlierRefusal
	earlierAccepts.outcome = ""
	for _, test := range []struct {
		name    string
		run     *writerTransitionRun
		cell    writerTransitionCell
		loss    bool
		shownBy *writerTransitionCell
	}{
		{"the-earlier-build's-own-write", gate(""), ownWrite, true, nil},
		{"an-earlier-build-copy-the-current-build-stores", gate(""), read("current", "current", "whole-upload", "earlier-live-text+earlier-version-download-to-current", "version", "input", copyText, copyTree), true, nil},
		{"an-old-page's-description-save", gate(""), read("current", "current", "old-page-description", "previous-live-to-current", "description", "input", previousText, previousTree), true, nil},
		{"an-insert-read-equal-to-the-measured-host-document", gate(""), hosted, true, nil},
		{"a-refusal-where-the-earlier-build-refuses-the-same-bytes", gate(list, earlierRefusal), refusal, true, &earlierRefusal},
		{"an-unreadable-read-where-the-earlier-build-cannot-read-them", gate(list, earlierUnreadable), unreadable, true, &earlierUnreadable},
		{"a-version-neither-build-serves", gate(list, earlierUnserved), unserved, true, &earlierUnserved},
		{"this-change's-own-writing-read-as-the-copy", gate(""), read("current", "current", "whole-upload", "current-live+current-headless-to-current", "version", "input", copyText, copyTree), false, nil},
		{"a-read-that-also-loses-another-block", gate(""), alsoLost, false, nil},
		{"a-read-whose-bytes-differ-from-the-copy", gate(""), read("earlier", "earlier", "room-seed", "", "live", "input", "- After\n\n", copyTree), false, nil},
		{"a-kept-outcome", gate(""), kept, false, nil},
		{"a-refusal-without-the-list", gate("", earlierRefusal), refusal, false, nil},
		{"a-refusal-without-the-earlier-build's-result-in-the-run", gate(list), refusal, false, nil},
		{"a-refusal-of-bytes-the-earlier-build-accepts", gate(list, earlierAccepts), refusal, false, nil},
		{"a-version-the-earlier-build-serves", gate(list, earlierServed), unserved, false, nil},
		{"before-the-gate", &writerTransitionRun{ownLoss: map[string][]writerTransitionMeasured{"class-tight": measured}}, ownWrite, false, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			message, loss := test.run.gateOpenOwnLoss(test.cell)
			if loss != test.loss {
				t.Fatalf("own loss %t (%q), want %t", loss, message, test.loss)
			}
			verdict, graded := test.run.verdict(test.cell)
			if (verdict == "pass") != test.loss {
				t.Fatalf("graded %s (%s), want an own loss %t", verdict, graded, test.loss)
			}
			if test.shownBy != nil && !strings.Contains(graded, "("+test.shownBy.name()+")") {
				t.Fatalf("the own loss does not name the earlier build's cell %s that shows it: %s", test.shownBy.name(), graded)
			}
		})
	}
}

// writerTransitionGateOpenParity holds row A's parity beside the gate-open build: an evidence cell
// of any kind but an own_loss cell, a recorded control and a class-1 record fails there, a class-1
// record only where the build whose writer made the text also refuses it, while row B's failing
// cells and every evidence cell before the gate stay evidence.
func writerTransitionGateOpenParity(t *testing.T) {
	const text = "* After\n"
	class1 := writerTransitionCell{phase: "overlap", route: "inline-cli", input: "class-tight", copy: "previous-live-to-current-by-current-cli", mode: "once", build: "current", read: "response",
		text: text, outcome: "refused: exit 1", evidence: true, class1: true}
	writerRespells := class1
	writerRespells.build, writerRespells.copy = "earlier", "previous-live-to-earlier-by-current-cli"
	writerStores := writerRespells
	writerStores.outcome, writerStores.evidence, writerStores.class1 = "", false, false
	for _, test := range []struct {
		name    string
		run     *writerTransitionRun
		cell    writerTransitionCell
		verdict string
	}{
		{"a-prerequisite-cell-fails", &writerTransitionRun{gateOpen: true}, writerTransitionCell{outcome: "P is missing", evidence: true, prerequisite: true}, "fail"},
		{"a-predecessor-outcome-fails", &writerTransitionRun{gateOpen: true}, writerTransitionCell{outcome: "the predecessor's outcome", evidence: true}, "fail"},
		{"an-own-loss-cell-stays-evidence", &writerTransitionRun{gateOpen: true}, writerTransitionCell{outcome: "own loss", evidence: true, ownLoss: true}, "pass"},
		{"a-recorded-control-stays-evidence", &writerTransitionRun{gateOpen: true}, writerTransitionCell{outcome: "a recorded control", evidence: true, recorded: true}, "pass"},
		{"a-class-1-record-the-writer's-build-also-refuses", &writerTransitionRun{gateOpen: true, cells: []writerTransitionCell{class1, writerRespells}}, class1, "pass"},
		{"a-class-1-record-of-text-the-writer's-build-stores", &writerTransitionRun{gateOpen: true, cells: []writerTransitionCell{class1, writerStores}}, class1, "fail"},
		{"row-b-keeps-its-evidence", &writerTransitionRun{gateOpen: true, cutover: true}, writerTransitionCell{outcome: "P is missing", evidence: true, prerequisite: true}, "pass"},
		{"row-b-keeps-a-failing-cell-as-evidence", &writerTransitionRun{gateOpen: true, cutover: true}, writerTransitionCell{outcome: "lost a block"}, "pass"},
		{"evidence-before-the-gate", &writerTransitionRun{}, writerTransitionCell{outcome: "the predecessor's outcome", evidence: true}, "pass"},
		{"a-class-1-record-before-the-gate", &writerTransitionRun{cells: []writerTransitionCell{class1, writerStores}}, class1, "pass"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if verdict, message := test.run.verdict(test.cell); verdict != test.verdict {
				t.Fatalf("graded %s (%s), want %s", verdict, message, test.verdict)
			}
		})
	}
	t.Run("a-cli-force-refusal-of-the-current-build's-text-it-stores-unchanged", func(t *testing.T) {
		forced := class1
		forced.route, forced.copy, forced.build, forced.text = "cli-force", "through-earlier", "earlier", "- []()\n\n  After\n"
		stores := writerStores
		stores.copy, stores.build, stores.text = "current-live-text-to-current-by-current-cli", "current", forced.text
		verdict, message := (&writerTransitionRun{gateOpen: true, cells: []writerTransitionCell{forced, stores}}).verdict(forced)
		if verdict != "fail" || !strings.Contains(message, "graded as a refusal by the other build: the current build") {
			t.Fatalf("graded %s (%s), want a failure naming the current build, whose writer made the text and stores it", verdict, message)
		}
	})
}

// writerTransitionGateOpenException holds the root's exception beside the gate-open build: the
// earlier build's refusal of this change's new writing that stored nothing is evidence naming the
// missing merge while the head lacks block refusal-message's sentences, and the root's exception
// once they are there only where it keeps main's code and carries R9's words for its route; a
// refusal that stored, a refusal by the current build, a refusal of the earlier build's own
// writing, a refused unrelated edit, a refusal outside the gate-open pairing and, with the
// sentences, one in the old words or another code each fail.
func writerTransitionGateOpenException(t *testing.T) {
	saved := writerTransitionRefusalWords
	t.Cleanup(func() { writerTransitionRefusalWords = saved })
	refused := writerTransitionCell{phase: "overlap", route: "whole-upload", input: "class-tight", copy: "current-live+current-headless-to-earlier", mode: "once", build: "earlier", read: "response",
		writer: "earlier", newWriting: true, text: "* []()\n\n  After\n", outcome: `refused: 400 {"code":"INVALID_MARKDOWN","error":"the old words"}`}
	stored := refused
	stored.stored, stored.outcome = true, "refused, and stored 1 documents: "+refused.outcome
	byCurrent := refused
	byCurrent.build, byCurrent.writer = "current", "current"
	unrelated := writerTransitionCell{phase: "overlap", route: "unrelated-insert", input: "class-tight", copy: "through-earlier", mode: "once", build: "earlier", read: "response",
		writer: "current", text: "An inserted paragraph.\n", outcome: refused.outcome}
	appended := unrelated
	appended.route, appended.copy, appended.text = "unrelated-append", "through-earlier-after-current", ""
	ownWriting := refused
	ownWriting.copy, ownWriting.newWriting = "earlier-live-text-to-earlier", false
	gate := &writerTransitionRun{gateOpen: true}
	grade := func(t *testing.T, run *writerTransitionRun, cell writerTransitionCell, want, says string) {
		t.Helper()
		if verdict, message := run.verdict(cell); verdict != want || !strings.Contains(message, says) {
			t.Fatalf("route %s, build %s: graded %s (%s), want %s saying %q", cell.route, cell.build, verdict, message, want, says)
		}
	}
	t.Run("before-the-head-holds-the-merge", func(t *testing.T) {
		writerTransitionRefusalWords = nil
		grade(t, gate, refused, "pass", "lacks the merge of block refusal-message")
		for _, cell := range []writerTransitionCell{stored, byCurrent, unrelated, appended, ownWriting} {
			grade(t, gate, cell, "fail", "")
		}
		grade(t, &writerTransitionRun{}, refused, "fail", "")
	})
	t.Run("once-the-merge-supplies-r9's-words", func(t *testing.T) {
		writerTransitionRefusalWords = func(route string) (string, []string) {
			return `"code":"INVALID_MARKDOWN"`, []string{"first sentence of " + route, "second sentence"}
		}
		withWords := refused
		withWords.outcome = `refused: 400 {"code":"INVALID_MARKDOWN","error":"first sentence of whole-upload second sentence"}`
		grade(t, gate, withWords, "pass", "the root's exception")
		keyed := withWords
		keyed.route = "keyed-refused"
		grade(t, gate, keyed, "pass", "the root's exception")
		otherCode := withWords
		otherCode.outcome = strings.Replace(withWords.outcome, "INVALID_MARKDOWN", "INVALID_OP", 1)
		storedWithWords := withWords
		storedWithWords.stored = true
		unrelatedWithWords := unrelated
		unrelatedWithWords.outcome = withWords.outcome
		for _, cell := range []writerTransitionCell{refused, otherCode, storedWithWords, unrelatedWithWords} {
			grade(t, gate, cell, "fail", "")
		}
	})
}

// writerTransitionSharedInputSet holds row A's reading of the shared input set: the set joins the
// default file's inputs under names unique across both, with the earlier builds' writings the
// default file records for it; the row's result names the set's recorded head and main and the
// head the run is at; a marked input leaves only the reading cells that hold its marked reading
// unasserted, passing them with their mark as marked evidence in every pairing, while each other
// cell of it, a write's answer included, is graded; and a writer's expected_by_writer tree alone
// holds the readings of a document written from that writer's copy.
func writerTransitionSharedInputSet(t *testing.T) {
	const head, mainCommit, at = "a31d4534a1717f0ba5ee98078f9c33379b484f22", "fd466c8eb29549598b0eaa4e26aba8b8429543ab", "e3be56707d7b805e1b30c66ab4e0fc30a2d31ee7"
	t.Run("the-result-names-the-recorded-commits-and-its-head", func(t *testing.T) {
		shared := &writerTransitionShared{path: "shared.json", Inputs: make([]writerTransitionInput, 3)}
		shared.Recorded.Head, shared.Recorded.Main = head, mainCommit
		note := writerTransitionSharedNote(shared, at)
		for _, want := range []string{"shared.json", "3 inputs", "head " + head, "main " + mainCommit, "at " + at} {
			if !strings.Contains(note, want) {
				t.Fatalf("%q does not name %q", note, want)
			}
		}
	})
	t.Run("the-join-keeps-names-unique-and-takes-the-recorded-writings", func(t *testing.T) {
		live := "- \n"
		defaults := []writerTransitionInput{{Name: "class-tight"}}
		writings := map[string]map[string]writerTransitionWritings{"shared-one": {mainCommit: {Live: &live}}, "shared-two": {}}
		joined, err := writerTransitionJoin(defaults, []writerTransitionInput{{Name: "shared-one"}}, writings)
		if err != nil || len(joined) != 2 || joined[1].PreviousWritings[mainCommit].Live != &live {
			t.Fatalf("joined %+v, %v; want class-tight and then shared-one with its recorded writing", joined, err)
		}
		if _, err := writerTransitionJoin(defaults, []writerTransitionInput{{Name: "class-tight"}}, nil); err == nil {
			t.Fatal("a shared input named as a default input joined")
		}
		if _, err := writerTransitionJoin(defaults, []writerTransitionInput{{Name: "shared-one"}, {Name: "shared-one"}}, nil); err == nil {
			t.Fatal("a name the shared set repeats joined")
		}
	})
	t.Run("a-one-input-shared-file-joins-row-a-only", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "shared.json")
		raw := `{"recorded":{"head":"` + head + `","main":"` + mainCommit + `"},"inputs":[{"name":"shared-one",` +
			`"seed":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"One."}]}]},` +
			`"expected":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"One."}]}]},` +
			`"expected_by_writer":{"live":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"One"}]}]}},` +
			`"unasserted":[{"writer":"live","reader":"parse","path":"0","sentence":"The live editor's reading of the paragraph is such a path."}]}]}`
		if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DISPATCH_WRITER_TRANSITION_SHARED_INPUTS", path)
		withShared, without := writerTransitionLoad(t, true), writerTransitionLoad(t, false)
		last := withShared.Inputs[len(withShared.Inputs)-1]
		if len(withShared.Inputs) != len(without.Inputs)+1 || last.Name != "shared-one" || len(last.Unasserted) != 1 || last.expected == nil || last.expectedByWriter["live"] == nil || without.shared != nil {
			t.Fatalf("row A loaded %d inputs ending in %+v, and without the set %d inputs (set %v); want the default inputs and then shared-one with its mark, its trees and live's own tree, and row B without it",
				len(withShared.Inputs), last.Unasserted, len(without.Inputs), without.shared)
		}
		if withShared.shared == nil || withShared.shared.Recorded.Head != head || withShared.shared.Recorded.Main != mainCommit {
			t.Fatalf("the set's recorded commits are %+v", withShared.shared)
		}
	})
	t.Run("a-marked-input-leaves-only-its-marked-cells-unasserted", func(t *testing.T) {
		const written = "* One\n"
		mark := func(writer, reader string) []writerTransitionMark {
			return []writerTransitionMark{{Writer: writer, Reader: reader, Path: "0", Sentence: "the c-writer-trees sentence"}}
		}
		stored := writerTransitionCell{phase: "overlap", route: "whole-upload", input: "shared-one", copy: "current-live+current-headless-to-current", mode: "once", build: "current", read: "live",
			writer: "current", outcome: "the tree read differs"}
		served := writerTransitionCell{phase: "overlap", route: "whole-upload", input: "shared-one", copy: "current-live-to-current", mode: "once", build: "current", read: "version",
			writer: "current", text: written, outcome: "the tree read differs"}
		other := func(cell writerTransitionCell, change func(*writerTransitionCell)) writerTransitionCell {
			change(&cell)
			return cell
		}
		copies := map[string][]writerTransitionCopy{"shared-one": {{names: []string{"current-live", "current-headless"}, text: written}}}
		for _, pairing := range []struct {
			name                           string
			self, earlierCarries, gateOpen bool
		}{{"beside-an-earlier-build", false, false, false}, {"the-same-build", true, true, false}, {"the-gate-open-pairing", false, false, true}} {
			for _, test := range []struct {
				name   string
				marks  []writerTransitionMark
				cell   writerTransitionCell
				passes bool
			}{
				{"parse-for-write-holds-a-read-of-the-written-document", mark("live", "parseForWrite"), stored, true},
				{"parse-for-write-holds-the-earlier-build's-read-of-it", mark("live", "parseForWrite"), other(stored, func(cell *writerTransitionCell) { cell.build = "earlier" }), true},
				{"parse-for-write-holds-a-matching-read", mark("live", "parseForWrite"), other(stored, func(cell *writerTransitionCell) { cell.outcome = "" }), true},
				{"parse-for-write-leaves-another-writer's-copy-graded", mark("headless", "parseForWrite"), other(stored, func(cell *writerTransitionCell) { cell.copy = "current-live-to-current" }), false},
				{"parse-for-write-leaves-a-write-to-the-earlier-build-graded", mark("live", "parseForWrite"), other(stored, func(cell *writerTransitionCell) { cell.copy, cell.writer = "current-live-to-earlier", "earlier" }), false},
				{"parse-for-write-leaves-a-document-the-earlier-build-wrote-since-graded", mark("live", "parseForWrite"), other(stored, func(cell *writerTransitionCell) { cell.writer = "earlier" }), false},
				{"parse-for-write-leaves-a-refusal-that-stored-graded", mark("live", "parseForWrite"), other(stored, func(cell *writerTransitionCell) { cell.read, cell.stored = "response", true }), false},
				{"parse-for-write-leaves-the-write's-refusal-graded", mark("live", "parseForWrite"), other(stored, func(cell *writerTransitionCell) { cell.read, cell.outcome = "response", "refused: 400" }), false},
				{"parse-for-write-leaves-a-version-count-graded", mark("live", "parseForWrite"), other(stored, func(cell *writerTransitionCell) { cell.read = "version-count" }), false},
				{"parse-holds-the-current-build's-read-of-the-writing", mark("live", "parse"), served, true},
				{"parse-leaves-other-bytes-graded", mark("live", "parse"), other(served, func(cell *writerTransitionCell) { cell.text = "* Two\n" }), false},
				{"parse-leaves-the-earlier-build's-read-graded", mark("live", "parse"), other(served, func(cell *writerTransitionCell) { cell.build = "earlier" }), false},
				{"parse-leaves-a-room-read-graded", mark("live", "parse"), other(served, func(cell *writerTransitionCell) { cell.read = "room" }), false},
				{"a-go-mark-leaves-the-browser-copy-graded", mark("go", "parse"), served, false},
				{"an-engine-mark-leaves-the-witness's-cells-graded", mark("live", "engine"), stored, false},
				{"another-input-stays-graded", mark("live", "parseForWrite"), other(stored, func(cell *writerTransitionCell) { cell.input = "class-tight" }), false},
			} {
				t.Run(pairing.name+"/"+test.name, func(t *testing.T) {
					run := &writerTransitionRun{self: pairing.self, earlierCarries: pairing.earlierCarries, gateOpen: pairing.gateOpen,
						marks: map[string][]writerTransitionMark{"shared-one": test.marks}, copies: copies}
					verdict, message := run.verdict(test.cell)
					if test.passes && (verdict != "pass" || !strings.Contains(message, "left unasserted by its mark") || !strings.Contains(message, test.marks[0].Sentence)) {
						t.Fatalf("graded %s (%s), want a pass that logs the mark", verdict, message)
					}
					if !test.passes && verdict != "fail" {
						t.Fatalf("graded %s (%s), want the cell graded, and failed for its outcome", verdict, message)
					}
				})
			}
		}
	})
	t.Run("a-writer's-own-expected-tree-holds-its-copies-alone", func(t *testing.T) {
		expected, allowed := writerTransitionTree(t, "One *two*\n"), writerTransitionTree(t, "One *two* \n")
		live := writerTransitionTree(t, "One *two *\n")
		input := &writerTransitionInput{expected: expected, allowed: []*pmdoc.Node{allowed}, expectedByWriter: map[string]*pmdoc.Node{"live": live}}
		for _, test := range []struct {
			copy string
			want []*pmdoc.Node
		}{
			{"current-live-to-current", []*pmdoc.Node{live}},
			{"previous-live-to-earlier", []*pmdoc.Node{live}},
			{"current-headless-to-current", []*pmdoc.Node{expected, allowed}},
			{"current-live-text-to-current-by-current-cli", []*pmdoc.Node{expected, allowed}},
			{"", []*pmdoc.Node{expected, allowed}},
			{"current-live+current-headless-to-earlier", []*pmdoc.Node{live, expected, allowed}},
		} {
			got := writerTransitionWritten(input, test.copy, nil, nil).markdown
			if len(got) != len(test.want) {
				t.Fatalf("copy %q: %d trees, want %d", test.copy, len(got), len(test.want))
			}
			for index := range got {
				if difference := writerTransitionDifference(test.want[index], got[index]); difference != "" {
					t.Fatalf("copy %q, tree %d: %s", test.copy, index, difference)
				}
			}
		}
		withGo := &writerTransitionInput{expected: expected, roomExpected: expected, expectedByWriter: map[string]*pmdoc.Node{"go": live}}
		if got := writerTransitionUntouched(withGo, "", nil); len(got.markdown) != 1 || writerTransitionDifference(live, got.markdown[0]) != "" || writerTransitionDifference(expected, got.room[0]) != "" {
			t.Fatalf("a document the room seeded: versions held to %d trees, room to %v; want go's tree alone and the room's authored tree", len(got.markdown), got.room)
		}
	})
}
