//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// storedCompatBaseline is historical C, a main commit from before the one-engine switch. Each
// Historical398b row runs against that build alone: some assert readings that differ between it
// and this tree, which no previous build keeps once a release carries the switch.
// ci-job-dispatch-two-builds.yaml's HISTORICAL_398B_COMMIT holds the same commit.
const storedCompatBaseline = "398b70c60159342a5175dc81bf6a27d3dfde8aac"
const storedCompatMain = "47db61791228a58a99b917bcb3a630bedf5d3ede"

func historical398bBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	build := openBuild(t, "DISPATCH_HISTORICAL_398B_BUILD", "--commit "+storedCompatBaseline, true)
	if build.commit != storedCompatBaseline {
		t.Fatalf("historical C/398b requires %s; DISPATCH_HISTORICAL_398B_BUILD holds %s", storedCompatBaseline, build.commit)
	}
	return newTwoBuildsOf(t, build)
}

type compatText struct {
	Markdown string                `json:"markdown"`
	Token    string                `json:"token"`
	Tree     json.RawMessage       `json:"markdown_tree"`
	Blocks   []model.ArtifactBlock `json:"blocks"`
}

func compatRead(t *testing.T, p *dispatchProcess, id string) compatText {
	t.Helper()
	header := asReaderOfAsks(dispatchTestLogin)
	header.Set("Dispatch-Trees", "1")
	answer := p.send(t, http.MethodGet, "/api/v1/artifacts/"+id+"/text?blocks=true", "", header)
	var read compatText
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &read) != nil || read.Token == "" || len(read.Tree) == 0 {
		t.Fatalf("read document %s: %s", id, answer)
	}
	return read
}

func compatSameJSON(t *testing.T, what string, got, want json.RawMessage) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("kind (c), %s: H=%s B=%s", what, got, want)
	}
}

func compatRecord(t *testing.T, builds *twoBuilds, step, id string, readers ...*dispatchProcess) string {
	t.Helper()
	var state string
	err := builds.database.Pool.QueryRow(context.Background(), `select jsonb_build_object(
		'versions', coalesce((select jsonb_agg(jsonb_build_object('number',number,'named',named,'summary',summary,'renderer',renderer_version,'markdown',markdown) order by number) from artifact_versions where artifact_id=$1), '[]'::jsonb),
		'reviews', coalesce((select jsonb_agg(to_jsonb(r) order by version) from artifact_reviews r where artifact_id=$1), '[]'::jsonb),
		'approval', (select to_jsonb(a)->'approval' from artifacts a where id=$1))::text`, id).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("STORED step=%s document=%s state=%s", step, id, state)
	for _, reader := range readers {
		read := compatRead(t, reader, id)
		t.Logf("STORED step=%s build=%s document=%s text=%q token=%q blocks=%s tree=%s", step, builds.buildName(reader), id, read.Markdown, read.Token, jsonBody(t, read.Blocks), read.Tree)
	}
	return state
}

func compatVersionCount(t *testing.T, builds *twoBuilds, id string) int {
	t.Helper()
	var count int
	if err := builds.database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id=$1`, id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func compatEdit(t *testing.T, p *dispatchProcess, id, token, find, with string) []byte {
	t.Helper()
	body := map[string]any{"ops": []map[string]string{{"op": "replace", "find": find, "with": with}}, "actor": map[string]string{"kind": "session", "id": "stored-compat-agent"}}
	if token != "" {
		body["precondition"] = map[string]string{"document": token}
	}
	answer := p.send(t, http.MethodPost, "/api/v1/artifacts/"+id+"/edits", jsonBody(t, body), agentBearer())
	if answer.status != http.StatusOK {
		t.Errorf("kind (c), quote input=%q replacement=%q token=%q answer=%s", find, with, token, answer)
	}
	return answer.body
}

type compatInventoryMember struct {
	id, markdown string
	tree         *pmdoc.Node
}

func compatInventory(t *testing.T) []compatInventoryMember {
	t.Helper()
	root := filepath.Join("..", "..", "..", "proof-editor", "tests", "fixtures")
	var parts []compatInventoryMember
	var source string
	add := func(value map[string]any, markdown string, tree any) {
		name, _ := value["name"].(string)
		original, err := pmdoc.FromJSON([]byte(jsonBody(t, tree)))
		if err != nil {
			t.Fatalf("inventory %s/%s tree: %v", source, name, err)
		}
		parts = append(parts, compatInventoryMember{source + "/" + name, markdown, original})
	}
	var visit func(any)
	visit = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, child := range value {
				visit(child)
			}
		case map[string]any:
			if seed, ok := value["seed"].(string); ok {
				add(value, seed, value["input"])
				return
			}
			if runs, ok := value["runs"].([]any); ok {
				var content []any
				for _, raw := range runs {
					run := raw.(map[string]any)
					text, _ := run["text"].(string)
					marks, _ := run["marks"].([]any)
					var originalMarks []any
					for _, rawMark := range marks {
						mark := rawMark.(map[string]any)
						original := map[string]any{"type": mark["type"]}
						if marker, held := mark["marker"]; held {
							original["attrs"] = map[string]any{"marker": marker}
						}
						originalMarks = append(originalMarks, original)
					}
					content = append(content, map[string]any{"type": "text", "text": text, "marks": originalMarks})
				}
				var block any = map[string]any{"type": "paragraph", "content": content}
				switch value["block"] {
				case "blockquote":
					block = map[string]any{"type": "blockquote", "content": []any{block}}
				case "list_item":
					// One item holding one paragraph has no loose Markdown form, so every reader reads
					// it tight; the editor's default for an item is loose.
					item := map[string]any{"type": "list_item", "attrs": map[string]any{"spread": false}, "content": []any{block}}
					block = map[string]any{"type": "bullet_list", "content": []any{item}}
				}
				tree := map[string]any{"type": "doc", "content": []any{block}}
				// A runs fixture holds no Markdown of its own. The engine writes the whole tree in one
				// pass, so a mark that adjacent runs share is opened and closed once.
				written, err := pmdoc.FromJSON([]byte(jsonBody(t, tree)))
				if err != nil {
					t.Fatalf("inventory %s tree: %v", source, err)
				}
				markdown, err := pmdoc.Render(written)
				if err != nil {
					t.Fatalf("inventory %s write: %v", source, err)
				}
				add(value, markdown, tree)
				return
			}
			for _, key := range slices.Sorted(maps.Keys(value)) {
				visit(value[key])
			}
		}
	}
	// The later-slash file is read by field: each of its two sets must be present and loaded whole,
	// and each member is printed, since a renamed or emptied set would otherwise contribute nothing
	// unnoticed beside the other.
	for _, file := range []struct {
		name   string
		fields []string
	}{
		{name: "inline-unicode-boundaries.json"},
		{name: "inline-touching-edges.json"},
		{name: "inline-writer-trees.json"},
		{name: "html-unquoted-slash-trees.json", fields: []string{"htmlNodeTrees", "literalTextTrees"}},
	} {
		source = file.name
		raw, err := os.ReadFile(filepath.Join(root, file.name))
		if err != nil {
			t.Fatal(err)
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		before := len(parts)
		if file.fields == nil {
			visit(value)
		}
		sets, _ := value.(map[string]any)
		for _, field := range file.fields {
			source = file.name + "/" + field
			members, ok := sets[field].([]any)
			if !ok || len(members) == 0 {
				t.Fatalf("inventory %s is missing or empty", source)
			}
			start := len(parts)
			visit(members)
			if len(parts)-start != len(members) {
				t.Fatalf("inventory %s loaded %d of %d members", source, len(parts)-start, len(members))
			}
			for _, member := range parts[start:] {
				tree, err := member.tree.JSON()
				if err != nil {
					t.Fatalf("inventory %s tree: %v", member.id, err)
				}
				t.Logf("INVENTORY-MEMBER id=%q seed=%q tree=%s", member.id, member.markdown, tree)
			}
		}
		if len(parts) == before {
			t.Fatalf("inventory %s contributed no text", file.name)
		}
		t.Logf("INVENTORY file=%s inputs=%d", file.name, len(parts)-before)
	}
	return parts
}

// compatSeeded is one inventory member as B's own round trip keeps it: B's room took the member's
// authored tree as a browser edit reaches it, B's own Go writer stored it, and B read its own
// bytes back. kept is B's reading of the member's blocks, and whole says it equals the authored
// tree, editor defaults filled on both sides.
type compatSeeded struct {
	member compatInventoryMember
	kept   []json.RawMessage
	whole  bool
}

// compatSeparator is the paragraph that stands before the index-th member of a seeded document,
// by which B's reading is cut back into members.
func compatSeparator(index int) string { return fmt.Sprintf("Zz member %d.", index) }

// compatParagraph is a paragraph holding text, as JSON.
func compatParagraph(text string) map[string]any {
	return map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}}}
}

// compatSeedOnB writes members into a new document on B through B's room, as a browser tab of B's
// page writes a tree: the tree holds a heading, then each member's authored blocks after a
// separator paragraph (compatSeparator), then the edit target. B's own Go writer settles it into
// B's stored Markdown, and B's reading of those bytes, cut at the separators, is each member's
// baseline. A member whose separators B's reading does not hold in order has no baseline, and
// the row fails.
func compatSeedOnB(t *testing.T, builds *twoBuilds, previous *dispatchProcess, page pageParameters, defaults map[string]map[string]map[string]any, title string, members []compatInventoryMember) (string, string, []compatSeeded) {
	t.Helper()
	const placeholder = "Zz seed.\n"
	issue, id := createDocument(t, previous, "SC", title, placeholder)
	waitForSettled(t, builds, id)
	blocks := []any{map[string]any{"type": "heading", "attrs": map[string]any{"level": 1}, "content": []any{map[string]any{"type": "text", "text": "Stored compatibility"}}}}
	for index, member := range members {
		raw, err := member.tree.JSON()
		if err != nil {
			t.Fatalf("encode inventory tree %q: %v", member.id, err)
		}
		var doc struct {
			Content []any `json:"content"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, compatParagraph(compatSeparator(index)))
		blocks = append(blocks, doc.Content...)
	}
	blocks = append(blocks, compatParagraph("Compatibility edit target."))
	tree, err := pmdoc.FromJSON([]byte(jsonBody(t, map[string]any{"type": "doc", "content": blocks})))
	if err != nil {
		t.Fatalf("build the seed tree of %s: %v", title, err)
	}
	editor := openPageEditor(t, previous, id, page, placeholder)
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := editor.Send(func(txn *crdt.Transaction) { changeErr = pmdoc.Update(txn, fragment, tree) }); err != nil || changeErr != nil {
		t.Fatalf("seed %s through B's room: %v %v", title, err, changeErr)
	}
	testwait.Eventually(t, "B to store the tree its room took for "+title, func() bool {
		return strings.Contains(previous.documentText(t, id), "Compatibility edit target.")
	})
	waitForSettled(t, builds, id)
	var read struct {
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(compatRead(t, previous, id).Tree, &read); err != nil {
		t.Fatal(err)
	}
	at := make([]int, len(members)+1)
	next := 0
	for index, block := range read.Content {
		if next < len(members) && compatParagraphText(t, block) == compatSeparator(next) {
			at[next] = index
			next++
		}
	}
	if next != len(members) {
		t.Fatalf("B's reading of %s holds %d of its %d member separators in order: %s", title, next, len(members), compatRead(t, previous, id).Markdown)
	}
	at[len(members)] = len(read.Content) - 1
	seeded := make([]compatSeeded, len(members))
	for index, member := range members {
		kept := read.Content[at[index]+1 : at[index+1]]
		want, err := member.tree.JSON()
		if err != nil {
			t.Fatal(err)
		}
		whole := compatBlocksEqual(t, defaults, kept, want)
		seeded[index] = compatSeeded{member: member, kept: kept, whole: whole}
		t.Logf("BASELINE member=%q writer=room whole=%t kept=%s", member.id, whole, jsonBody(t, kept))
	}
	return issue, id, seeded
}

// compatParagraphText is the text of block where it is a paragraph holding one text node, else "".
func compatParagraphText(t *testing.T, block json.RawMessage) string {
	t.Helper()
	var paragraph struct {
		Type    string `json:"type"`
		Content []struct {
			Type  string `json:"type"`
			Text  string `json:"text"`
			Marks []any  `json:"marks"`
		} `json:"content"`
	}
	if json.Unmarshal(block, &paragraph) != nil || paragraph.Type != "paragraph" || len(paragraph.Content) != 1 || paragraph.Content[0].Type != "text" || len(paragraph.Content[0].Marks) != 0 {
		return ""
	}
	return paragraph.Content[0].Text
}

// compatBlocksEqual reports whether blocks, a run of a reading's top-level blocks, is the
// document want holds, editor defaults filled on both sides.
func compatBlocksEqual(t *testing.T, defaults map[string]map[string]map[string]any, blocks []json.RawMessage, want json.RawMessage) bool {
	t.Helper()
	got, err := pmdoc.FromJSON(compatWithDefaults(t, defaults, []byte(jsonBody(t, map[string]any{"type": "doc", "content": blocks}))))
	if err != nil {
		return false
	}
	wanted, err := pmdoc.FromJSON(compatWithDefaults(t, defaults, want))
	return err == nil && wanted.Equal(got)
}

// compatCharacter is one character of a reading: the types of the blocks holding it, the
// character, and the marks over it, each with its marker.
type compatCharacter struct {
	holders, character string
	marks              map[string]bool
}

// compatCharacters is every character of doc's blocks in document order, an atom as its type,
// with editor defaults filled.
func compatCharacters(t *testing.T, defaults map[string]map[string]map[string]any, doc json.RawMessage) []compatCharacter {
	t.Helper()
	var out []compatCharacter
	var visit func(node map[string]any, holders string)
	visit = func(node map[string]any, holders string) {
		kind, _ := node["type"].(string)
		marks := map[string]bool{}
		rawMarks, _ := node["marks"].([]any)
		for _, raw := range rawMarks {
			mark, _ := raw.(map[string]any)
			name, _ := mark["type"].(string)
			attrs, _ := mark["attrs"].(map[string]any)
			marker, _ := attrs["marker"].(string)
			marks[name+":"+marker] = true
		}
		if text, ok := node["text"].(string); ok {
			for _, character := range text {
				out = append(out, compatCharacter{holders, string(character), marks})
			}
			return
		}
		children, _ := node["content"].([]any)
		if len(children) == 0 {
			out = append(out, compatCharacter{holders, "<" + kind + ">", marks})
			return
		}
		for _, raw := range children {
			child, _ := raw.(map[string]any)
			visit(child, holders+"/"+kind)
		}
	}
	for _, block := range compatBlocksOf(t, compatWithDefaults(t, defaults, doc)) {
		var node map[string]any
		if err := json.Unmarshal(block, &node); err != nil {
			t.Fatal(err)
		}
		visit(node, "")
	}
	return out
}

// compatKeeps reports whether got holds what kept holds: the same characters in the same blocks,
// each still under every mark kept had over it, with its marker. It names the first loss.
func compatKeeps(t *testing.T, defaults map[string]map[string]map[string]any, kept, got []json.RawMessage) (bool, string) {
	t.Helper()
	before, after := compatCharacters(t, defaults, compatDoc(t, kept)), compatCharacters(t, defaults, compatDoc(t, got))
	if len(before) != len(after) {
		return false, fmt.Sprintf("%d characters kept, %d read", len(before), len(after))
	}
	for index, character := range before {
		read := after[index]
		if read.character != character.character || read.holders != character.holders {
			return false, fmt.Sprintf("character %d: kept %q in %s, read %q in %s", index, character.character, character.holders, read.character, read.holders)
		}
		for mark := range character.marks {
			if !read.marks[mark] {
				return false, fmt.Sprintf("character %d %q lost %s", index, character.character, mark)
			}
		}
	}
	return true, ""
}

// compatDoc is a document holding blocks, as JSON.
func compatDoc(t *testing.T, blocks []json.RawMessage) json.RawMessage {
	t.Helper()
	return []byte(jsonBody(t, map[string]any{"type": "doc", "content": blocks}))
}

// compatWithoutMarkers is tree with the marker of each strong and emphasis mark removed, so the
// schema's default fills it on both sides of a comparison.
func compatWithoutMarkers(t *testing.T, tree json.RawMessage) json.RawMessage {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatal(err)
	}
	var walk func(map[string]any)
	walk = func(node map[string]any) {
		marks, _ := node["marks"].([]any)
		for _, raw := range marks {
			mark, _ := raw.(map[string]any)
			if name, _ := mark["type"].(string); name == "strong" || name == "emphasis" {
				delete(mark, "attrs")
			}
		}
		children, _ := node["content"].([]any)
		for _, raw := range children {
			if child, ok := raw.(map[string]any); ok {
				walk(child)
			}
		}
	}
	walk(root)
	return []byte(jsonBody(t, root))
}

// compatSyntaxRanges is, for each strong and emphasis node of a syntax tree, the characters of
// the reading it covers, counted as compatCharacters counts them: each character of a text or
// inline code once, and each break, HTML node and picture as one. total is the count over the tree.
func compatSyntaxRanges(root *pmdoc.SyntaxNode) (nodes []*pmdoc.SyntaxNode, ranges [][2]int, total int) {
	var visit func(node *pmdoc.SyntaxNode)
	visit = func(node *pmdoc.SyntaxNode) {
		start := total
		switch node.Type {
		case "text", "inlineCode":
			if node.Value != nil {
				total += utf8.RuneCountInString(*node.Value)
			}
			return
		case "break", "html", "image":
			total++
			return
		}
		for index := range node.Children {
			visit(&node.Children[index])
		}
		if node.Type == "strong" || node.Type == "emphasis" {
			nodes = append(nodes, node)
			ranges = append(ranges, [2]int{start, total})
		}
	}
	visit(root)
	return nodes, ranges, total
}

// compatMarkerChange reports whether got, H's reading of its stored Markdown stored, differs from
// the authored tree want only by R2's one allowed change: a strong or emphasis mark held `_` that
// the writer wrote with `*`, at a place where `_` cannot open or close. Every text, mark type and
// range and every other attribute must be equal. Each such mark is written as one or more syntax
// nodes of its kind; stored with one node's two delimiter runs spelled `_` must not read back as a
// reading with the same text and the same marks over the same characters, whatever marker the
// reader reports: a mark that forms with `_` is one the writer could have kept. It names why it
// refuses.
func compatMarkerChange(t *testing.T, defaults map[string]map[string]map[string]any, want, got json.RawMessage, stored string) (bool, string) {
	t.Helper()
	wantTree, err := pmdoc.FromJSON(compatWithDefaults(t, defaults, compatWithoutMarkers(t, want)))
	if err != nil {
		return false, err.Error()
	}
	gotTree, err := pmdoc.FromJSON(compatWithDefaults(t, defaults, compatWithoutMarkers(t, got)))
	if err != nil {
		return false, err.Error()
	}
	if !wantTree.Equal(gotTree) {
		return false, "the trees differ beyond strong and emphasis markers"
	}
	wanted, read := compatCharacters(t, defaults, want), compatCharacters(t, defaults, got)
	changed := map[string][]int{}
	for index, character := range wanted {
		for mark := range character.marks {
			if read[index].marks[mark] {
				continue
			}
			kind, marker, _ := strings.Cut(mark, ":")
			if marker != "_" || !read[index].marks[kind+":*"] {
				return false, fmt.Sprintf("character %d %q: authored %s, read %v", index, character.character, mark, read[index].marks)
			}
			changed[kind] = append(changed[kind], index)
		}
	}
	if len(changed) == 0 {
		return false, "no marker changed"
	}
	syntax, err := pmdoc.ReadSyntax(stored)
	if err != nil {
		return false, err.Error()
	}
	nodes, ranges, total := compatSyntaxRanges(syntax)
	if total != len(read) {
		return false, fmt.Sprintf("the syntax tree covers %d characters, the reading %d", total, len(read))
	}
	plain := compatCharacters(t, defaults, compatWithoutMarkers(t, got))
	for kind, indices := range changed {
		for from := 0; from < len(indices); {
			to := from + 1
			for to < len(indices) && indices[to] == indices[to-1]+1 {
				to++
			}
			span := [2]int{indices[from], indices[to-1] + 1}
			from = to
			// A range the tree holds as one mark can be written as several nodes, where another
			// mark ends inside it: `***Mid*****End**` writes a strong over `MidEnd` as two.
			var tiles []int
			for index, candidate := range nodes {
				if candidate.Type == kind && span[0] <= ranges[index][0] && ranges[index][1] <= span[1] {
					tiles = append(tiles, index)
				}
			}
			slices.SortFunc(tiles, func(a, b int) int { return ranges[a][0] - ranges[b][0] })
			at := span[0]
			for _, index := range tiles {
				if ranges[index][0] != at {
					break
				}
				at = ranges[index][1]
			}
			if len(tiles) == 0 || at != span[1] {
				return false, fmt.Sprintf("no %s nodes tile characters %d to %d", kind, span[0], span[1])
			}
			size := 1
			if kind == "strong" {
				size = 2
			}
			run, underscores := strings.Repeat("*", size), strings.Repeat("_", size)
			for _, index := range tiles {
				node := nodes[index]
				if node.To-node.From < 2*size || stored[node.From:node.From+size] != run || stored[node.To-size:node.To] != run {
					return false, fmt.Sprintf("the %s at %d to %d is not written with %s", kind, node.From, node.To, run)
				}
				variant := stored[:node.From] + underscores + stored[node.From+size:node.To-size] + underscores + stored[node.To:]
				reading, err := pmdoc.Parse(variant)
				if err != nil {
					t.Logf("R2-MARKER-EVIDENCE kind=%s span=%v variant=%q refused=%v", kind, ranges[index], variant, err)
					continue
				}
				raw, err := reading.JSON()
				if err != nil {
					t.Fatal(err)
				}
				if compatSameCharacters(compatCharacters(t, defaults, compatWithoutMarkers(t, raw)), plain) {
					return false, fmt.Sprintf("the %s over characters %d to %d forms with `_`: %q", kind, ranges[index][0], ranges[index][1], variant)
				}
				t.Logf("R2-MARKER-EVIDENCE kind=%s span=%v variant=%q reads=%s", kind, ranges[index], variant, raw)
			}
		}
	}
	return true, ""
}

// compatSameCharacters reports whether a and b hold the same characters in the same blocks under
// the same marks.
func compatSameCharacters(a, b []compatCharacter) bool {
	return slices.EqualFunc(a, b, func(x, y compatCharacter) bool {
		return x.character == y.character && x.holders == y.holders && maps.Equal(x.marks, y.marks)
	})
}

// compatBlocksOf is the top-level blocks of a document's JSON.
func compatBlocksOf(t *testing.T, doc json.RawMessage) []json.RawMessage {
	t.Helper()
	var root struct {
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(doc, &root); err != nil {
		t.Fatal(err)
	}
	return root.Content
}

// compatRawControlOutcome reports whether H stored a member whose mark holds U+000B as R2 has it:
// the writer writes U+000B itself, so the character and every other character are kept exactly
// and only the mark that cannot be delimited beside it is lost. The Markdown is the text alone,
// with no delimiter added.
func compatRawControlOutcome(t *testing.T, defaults map[string]map[string]map[string]any, want, got json.RawMessage, stored string) bool {
	t.Helper()
	wanted, read := compatCharacters(t, defaults, want), compatCharacters(t, defaults, got)
	if len(read) != len(wanted) {
		return false
	}
	var text strings.Builder
	control := false
	for index, character := range wanted {
		if read[index].character != character.character || read[index].holders != character.holders || len(read[index].marks) != 0 {
			return false
		}
		control = control || character.character == "\v" && len(character.marks) > 0
		text.WriteString(character.character)
	}
	return control && stored == text.String()+"\n"
}

// compatMarkerControls checks compatMarkerChange on two trees before the row relies on it: it
// must refuse an emphasis held `_` written with `*` where `_` forms, for that reason, and accept
// one where `_` cannot close before a letter.
func compatMarkerControls(t *testing.T, defaults map[string]map[string]map[string]any) {
	t.Helper()
	authored := func(before, between, after string) json.RawMessage {
		var content []any
		for _, run := range []struct {
			text  string
			marks []any
		}{
			{before, nil},
			{"Zed", []any{map[string]any{"type": "strong", "attrs": map[string]any{"marker": "*"}}}},
			{between, nil},
			{"Mid", []any{map[string]any{"type": "emphasis", "attrs": map[string]any{"marker": "_"}}}},
			{after, nil},
		} {
			if run.text == "" {
				continue
			}
			text := map[string]any{"type": "text", "text": run.text}
			if run.marks != nil {
				text["marks"] = run.marks
			}
			content = append(content, text)
		}
		return []byte(jsonBody(t, map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": content}}}))
	}
	for _, control := range []struct {
		stored, before, between, after string
		accepted                       bool
		why                            string
	}{
		{"a **Zed** *Mid* b\n", "a ", " ", " b", false, "forms with `_`"},
		{"x**Zed***Mid*y\n", "x", "", "y", true, ""},
	} {
		reading, err := pmdoc.Parse(control.stored)
		if err != nil {
			t.Fatalf("read the marker control %q: %v", control.stored, err)
		}
		got, err := reading.JSON()
		if err != nil {
			t.Fatal(err)
		}
		accepted, why := compatMarkerChange(t, defaults, authored(control.before, control.between, control.after), got, control.stored)
		if accepted != control.accepted || !strings.Contains(why, control.why) {
			t.Fatalf("the marker check answers %t (%s) for %q, want %t (%s)", accepted, why, control.stored, control.accepted, control.why)
		}
	}
}

// compatKeepsMembers fails t for each member whose blocks in a reader's reading of the document
// lose a text or mark of the member's baseline (compatKeeps): step (4) requires that saves through
// either build keep at least what B's own round trip kept. The member's blocks are those between
// its separator and the next one, or the edit target after the last.
func compatKeepsMembers(t *testing.T, builds *twoBuilds, defaults map[string]map[string]map[string]any, id string, members []compatSeeded, readers ...*dispatchProcess) {
	t.Helper()
	for _, reader := range readers {
		var read struct {
			Content []json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(compatRead(t, reader, id).Tree, &read); err != nil {
			t.Fatal(err)
		}
		at := 0
		for index, member := range members {
			for at < len(read.Content) && compatParagraphText(t, read.Content[at]) != compatSeparator(index) {
				at++
			}
			if at == len(read.Content) {
				t.Errorf("step (4): %s's reading lost the separator before member %q", builds.buildName(reader), member.member.id)
				break
			}
			start := at + 1
			for at = start; at < len(read.Content); at++ {
				if text := compatParagraphText(t, read.Content[at]); text == compatSeparator(index+1) || text == "Compatibility edit target." {
					break
				}
			}
			if ok, loss := compatKeeps(t, defaults, member.kept, read.Content[start:at]); !ok {
				t.Errorf("step (4), member %q: %s's reading loses what B's own round trip kept: %s", member.member.id, builds.buildName(reader), loss)
			}
		}
	}
}

// compatMemberChunks splits the inventory into the members of one seeded document each.
func compatMemberChunks(members []compatInventoryMember) [][]compatInventoryMember {
	return slices.Collect(slices.Chunk(members, 120))
}

// compatEditorDefaults is each node and mark attribute the editor's schema declares a default
// for, as pmdoc's generated inventory of it holds them. A display tree leaves out an attribute
// that stands at such a default, since the browser's NodeType.create puts it back
// (pmdoc/display_encode.go), so a tree from the wire is compared with those defaults filled.
func compatEditorDefaults(t *testing.T) map[string]map[string]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "dispatch", "pmdoc", "testdata", "editor-attributes.json"))
	if err != nil {
		t.Fatal(err)
	}
	type declaration struct {
		HasDefault bool `json:"hasDefault"`
		Default    any  `json:"default"`
	}
	var inventory struct {
		Nodes map[string]map[string]declaration `json:"nodes"`
		Marks map[string]map[string]declaration `json:"marks"`
	}
	if err := json.Unmarshal(raw, &inventory); err != nil {
		t.Fatal(err)
	}
	defaults := map[string]map[string]map[string]any{}
	for kind, declared := range map[string]map[string]map[string]declaration{"nodes": inventory.Nodes, "marks": inventory.Marks} {
		if len(declared) == 0 {
			t.Fatalf("editor-attributes.json declares no %s", kind)
		}
		defaults[kind] = map[string]map[string]any{}
		for name, attrs := range declared {
			defaults[kind][name] = map[string]any{}
			for attr, decl := range attrs {
				if decl.HasDefault && attr != pmdoc.BlockIDAttr {
					defaults[kind][name][attr] = decl.Default
				}
			}
		}
	}
	return defaults
}

func compatWithDefaults(t *testing.T, defaults map[string]map[string]map[string]any, tree json.RawMessage) []byte {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatal(err)
	}
	fill := func(object map[string]any, declared map[string]any) {
		if len(declared) == 0 {
			return
		}
		attrs, _ := object["attrs"].(map[string]any)
		if attrs == nil {
			attrs = map[string]any{}
		}
		for name, value := range declared {
			if _, held := attrs[name]; !held {
				attrs[name] = value
			}
		}
		object["attrs"] = attrs
	}
	var walk func(map[string]any)
	walk = func(node map[string]any) {
		name, _ := node["type"].(string)
		fill(node, defaults["nodes"][name])
		marks, _ := node["marks"].([]any)
		for _, raw := range marks {
			if mark, ok := raw.(map[string]any); ok {
				markName, _ := mark["type"].(string)
				fill(mark, defaults["marks"][markName])
			}
		}
		children, _ := node["content"].([]any)
		for _, raw := range children {
			if child, ok := raw.(map[string]any); ok {
				walk(child)
			}
		}
	}
	walk(root)
	return []byte(jsonBody(t, root))
}

func TestStoredCompatVersionsApprovalsAndRestore(t *testing.T) {
	storedCompatVersionsApprovalsAndRestore(t, newTwoBuilds)
}

func TestHistorical398bStoredCompatVersionsApprovalsAndRestore(t *testing.T) {
	storedCompatVersionsApprovalsAndRestore(t, historical398bBuilds)
}

// storedCompatVersionsApprovalsAndRestore reads its inventory before it opens its builds, so a
// fixture fault fails the row before any server starts.
func storedCompatVersionsApprovalsAndRestore(t *testing.T, open func(*testing.T) *twoBuilds) {
	t.Helper()
	inventory := compatInventory(t)
	builds := open(t)
	previous := builds.startPrevious(t, referenceEnv())
	previous.call(t, http.MethodPost, "/api/v1/projects", `{"key":"SC","name":"Stored compatibility"}`, http.StatusCreated)
	manifest := readManifest(t, builds.build.path("pmdoc", "schema", "blocks.json"))
	currentManifest := readManifest(t, filepath.Join("..", "..", "internal", "dispatch", "pmdoc", "schema", "blocks.json"))
	typed := typedBlocksMarkdown(t, manifest, currentManifest)
	bodyManifest := manifest
	bodyManifest.Types = slices.DeleteFunc(slices.Clone(manifest.Types), func(typed manifestType) bool { return typed.Name == "ask" })
	bodyTyped := typedBlocksMarkdown(t, bodyManifest, currentManifest)
	previousPage := manifest.page(pageSendsCreatable(t, builds.build.path("web")))
	defaults := compatEditorDefaults(t)
	type seeded struct {
		issue, id, pending, request, first, body string
		count                                    int
		bodies                                   map[string]string
		refusedBodies                            map[string]string
		members                                  []compatSeeded
	}
	var documents []seeded
	var partial []compatInventoryMember
	whole := 0
	for i, members := range compatMemberChunks(inventory) {
		issue, id, kept := compatSeedOnB(t, builds, previous, previousPage, defaults, fmt.Sprintf("Inventory %d", i), members)
		for _, member := range kept {
			if member.whole {
				whole++
			} else {
				partial = append(partial, member.member)
			}
		}
		seededText := previous.documentText(t, id)
		editExcerptDoc(t, previous, id, []map[string]any{{"op": "insert", "after": "end", "markdown": typed}}, "Typed blocks")
		body := previous.documentText(t, id)
		itemBody := seededText + "\n" + bodyTyped
		first := body
		editExcerptDoc(t, previous, id, []map[string]any{{"op": "insert", "after": "end", "markdown": "Named version tail.\n"}}, "Named before switch")
		previous.call(t, http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", `{"state":"approved"}`, http.StatusCreated)
		pending := uploadExcerptDoc(t, previous, issue, "pending.md", body)
		answer := previous.call(t, http.MethodPost, "/api/v1/artifacts/"+pending.ID+"/approval-requests", `{"summary":"Review the stored inventory","actor":{"kind":"session","id":"stored-compat-agent"}}`, http.StatusCreated)
		var request struct {
			Ask struct {
				ID string `json:"id"`
			} `json:"ask"`
		}
		if json.Unmarshal(answer, &request) != nil || request.Ask.ID == "" {
			t.Fatalf("approval request: %s", answer)
		}
		bodies := map[string]string{}
		refusedBodies := map[string]string{}
		for _, kind := range []string{"comments", "messages"} {
			refusal := previous.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/"+kind, jsonBody(t, map[string]string{"body": body}), asUser(dispatchTestLogin))
			var decoded struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if refusal.status != http.StatusBadRequest || json.Unmarshal(refusal.body, &decoded) != nil || decoded.Code != "DECISION_BLOCK_IN_BODY" || decoded.Error == "" {
				t.Fatalf("seed refusal %s with ask block on B: %s", kind, refusal)
			}
			refusedBodies[kind] = decoded.Error
			t.Logf("BODY-REFUSAL-PARITY build=%s kind=%s code=%s error=%q", builds.buildName(previous), kind, decoded.Code, decoded.Error)
			answer := previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/"+kind, jsonBody(t, map[string]string{"body": itemBody}), http.StatusCreated)
			var posted struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(answer, &posted) != nil || posted.ID == "" {
				t.Fatalf("seed %s: %s", kind, answer)
			}
			bodies[kind+":"+posted.ID] = itemBody
		}
		answer = previous.call(t, http.MethodPost, "/api/v1/priorities", jsonBody(t, map[string]string{"title": fmt.Sprintf("Inventory %d", i), "description": body}), http.StatusCreated)
		var priority struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(answer, &priority) != nil || priority.ID == "" {
			t.Fatalf("seed priority: %s", answer)
		}
		bodies["priorities:"+priority.ID] = body
		waitForSettled(t, builds, id)
		waitForSettled(t, builds, pending.ID)
		compatRecord(t, builds, "0-before-switch", id, previous)
		documents = append(documents, seeded{issue: issue, id: id, pending: pending.ID, request: request.Ask.ID, first: first, body: body, count: compatVersionCount(t, builds, id), bodies: bodies, refusedBodies: refusedBodies, members: kept})
	}
	t.Logf("BASELINE-KEPT-COUNTS whole=%d partial=%d total=%d", whole, len(partial), whole+len(partial))
	current := builds.startCurrent(t, referenceEnv())
	compatMarkerControls(t, defaults)
	storedPartial := 0
	for _, member := range partial {
		answer := current.send(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{"project": "SC", "title": "Inventory member B keeps in part", "spec": member.markdown, "force": true}), asUser(dispatchTestLogin))
		var issue struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		t.Logf("H-PARTIAL-MEMBER member=%q input=%q response=%s", member.id, member.markdown, answer)
		if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &issue) != nil || issue.PrimaryArtifactID == "" {
			t.Errorf("H did not store member %q, which B keeps in part: %s", member.id, answer)
			continue
		}
		read := compatRead(t, current, issue.PrimaryArtifactID)
		want, marshalErr := member.tree.JSON()
		if marshalErr != nil {
			t.Fatalf("encode inventory tree %q: %v", member.id, marshalErr)
		}
		wantTree, wantErr := pmdoc.FromJSON(compatWithDefaults(t, defaults, want))
		tree, err := pmdoc.FromJSON(compatWithDefaults(t, defaults, read.Tree))
		if err == nil && wantErr == nil && wantTree.Equal(tree) {
			storedPartial++
			continue
		}
		accepted, why := compatMarkerChange(t, defaults, want, read.Tree, read.Markdown)
		switch {
		case accepted:
			t.Logf("R2-MARKER member=%q stored=%q", member.id, read.Markdown)
			storedPartial++
		case compatRawControlOutcome(t, defaults, want, read.Tree, read.Markdown):
			t.Logf("R2-RAW-CONTROL member=%q stored=%q", member.id, read.Markdown)
			storedPartial++
		default:
			t.Errorf("H changed member %q, which B keeps in part: input=%q stored=%q want=%s got=%s decode=%v,%v marker-check=%s", member.id, member.markdown, read.Markdown, want, read.Tree, err, wantErr, why)
		}
	}
	t.Logf("H-PARTIAL-MEMBER-COUNTS stored-exactly=%d required=%d", storedPartial, len(partial))
	page := readManifest(t, filepath.Join("..", "..", "internal", "dispatch", "pmdoc", "schema", "blocks.json")).page(true)
	for _, doc := range documents {
		t.Run(doc.issue, func(t *testing.T) {
			compatRecord(t, builds, "1-before-open", doc.id, previous, current)
			beforeOpen := compatRead(t, current, doc.id)
			for record, want := range doc.bodies {
				parts := strings.SplitN(record, ":", 2)
				query := "select body from " + parts[0] + " where id=$1"
				if parts[0] == "priorities" {
					query = "select attributes->>'description' from priority_nodes where kind='priority' and id=$1"
				}
				var got string
				if err := builds.database.Pool.QueryRow(context.Background(), query, parts[1]).Scan(&got); err != nil {
					t.Fatalf("read stored %s: %v", record, err)
				}
				if got != want {
					t.Errorf("step (4), stored %s changed without a save: got=%q want=%q", record, got, want)
				}
			}
			for kind, wantError := range doc.refusedBodies {
				refusal := current.send(t, http.MethodPost, "/api/v1/issues/"+doc.issue+"/"+kind, jsonBody(t, map[string]string{"body": doc.body}), asUser(dispatchTestLogin))
				var decoded struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				t.Logf("BODY-REFUSAL-PARITY build=%s kind=%s status=%d answer=%s", builds.buildName(current), kind, refusal.status, refusal.body)
				if refusal.status != http.StatusBadRequest || json.Unmarshal(refusal.body, &decoded) != nil || decoded.Code != "DECISION_BLOCK_IN_BODY" || decoded.Error != wantError {
					t.Errorf("kind (c), %s body holding ask block refusal differs: B=%q H=%s", kind, wantError, refusal)
				}
			}
			socket := openDocumentSocket(t, current, doc.id, page)
			socket.awaitRoomAnswer(t)
			if err := socket.connection.Close(); err != nil {
				t.Fatal(err)
			}
			<-socket.ended
			compatEdit(t, current, doc.id, beforeOpen.Token, "Compatibility edit target.", "Compatibility edit target.")
			waitForSettled(t, builds, doc.id)
			if got := compatVersionCount(t, builds, doc.id); got != doc.count {
				t.Errorf("step (1): unchanged document wrote %d versions, had %d", got, doc.count)
			}
			compatSameJSON(t, "step (1) unchanged display", compatRead(t, current, doc.id).Tree, beforeOpen.Tree)
			compatRecord(t, builds, "1-after-close", doc.id, previous, current)
			for _, reader := range []*dispatchProcess{previous, current} {
				var reviews []servedReview
				getJSON(t, reader, "/api/v1/artifacts/"+doc.id+"/reviews", &reviews)
				if len(reviews) == 0 || reviews[0].State != "approved" {
					t.Errorf("step (2): reviews=%+v", reviews)
				}
				var read struct {
					Ask struct {
						State string `json:"state"`
					} `json:"ask"`
				}
				getJSON(t, reader, "/api/v1/asks/"+doc.request, &read)
				if read.Ask.State != "open" {
					t.Errorf("step (2): request=%s state=%s", doc.request, read.Ask.State)
				}
			}
			compatRecord(t, builds, "2-approvals-kept", doc.pending, previous, current)
			uploadExcerptDoc(t, current, doc.issue, "spec.md", doc.first)
			compatSameJSON(t, "step (3) restored version", compatRead(t, current, doc.id).Tree, pmdoc.DisplayJSON(doc.first, pmdoc.DisplayLatest))
			compatRecord(t, builds, "3-restored", doc.id, previous, current)
			for _, writer := range []*dispatchProcess{previous, current} {
				read := compatRead(t, writer, doc.id)
				before := compatVersionCount(t, builds, doc.id)
				compatEdit(t, writer, doc.id, read.Token, "Compatibility edit target.", "Compatibility edit target.")
				waitForSettled(t, builds, doc.id)
				if got := compatVersionCount(t, builds, doc.id); got != before {
					t.Errorf("step (5): spelling alone wrote a version: before=%d after=%d", before, got)
				}
				appendParagraph(t, writer, doc.id, "An edit through "+builds.buildName(writer)+".")
				for _, reader := range []*dispatchProcess{previous, current} {
					if !strings.Contains(reader.documentText(t, doc.id), "An edit through "+builds.buildName(writer)+".") {
						t.Errorf("step (5): edit lost on %s", builds.buildName(reader))
					}
				}
			}
			compatKeepsMembers(t, builds, defaults, doc.id, doc.members, previous, current)
			compatRecord(t, builds, "5-edits-kept", doc.id, previous, current)
		})
	}
	stop(t, previous)
	for _, doc := range documents {
		t.Run(doc.issue+"-H-alone", func(t *testing.T) {
			before := compatVersionCount(t, builds, doc.id)
			socket := openDocumentSocket(t, current, doc.id, page)
			socket.awaitRoomAnswer(t)
			if err := socket.connection.Close(); err != nil {
				t.Fatal(err)
			}
			<-socket.ended
			read := compatRead(t, current, doc.id)
			compatEdit(t, current, doc.id, read.Token, "Compatibility edit target.", "Compatibility edit target.")
			waitForSettled(t, builds, doc.id)
			if got := compatVersionCount(t, builds, doc.id); got != before {
				t.Errorf("step (1), H alone: versions before=%d after=%d", before, got)
			}
			compatKeepsMembers(t, builds, defaults, doc.id, doc.members, current)
			compatRecord(t, builds, "H-alone", doc.id, current)
		})
	}
}

func TestHistorical398bStoredCompatDisplayTreeUsesReadersVersion(t *testing.T) {
	builds := historical398bBuilds(t)
	previous := builds.startPrevious(t, referenceEnv())
	previous.call(t, http.MethodPost, "/api/v1/projects", `{"key":"SCD","name":"Display compatibility"}`, http.StatusCreated)
	issue, _ := createDocument(t, previous, "SCD", "Reader version", "A plain spec.\n")
	const input = "x\\\n</ div>\n"
	answer := previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]string{"body": input}), http.StatusCreated)
	var posted struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(answer, &posted) != nil || posted.ID == "" {
		t.Fatalf("comment=%s", answer)
	}
	readTree := func(p *dispatchProcess) json.RawMessage {
		header := asUser(dispatchTestLogin)
		header.Set("Dispatch-Trees", "1")
		answer := p.send(t, http.MethodGet, "/api/v1/comments/"+posted.ID, "", header)
		var read struct {
			Comment struct {
				BodyTree json.RawMessage `json:"body_tree"`
			} `json:"comment"`
		}
		if answer.status != http.StatusOK || json.Unmarshal(answer.body, &read) != nil || len(read.Comment.BodyTree) == 0 {
			t.Fatalf("comment read=%s", answer)
		}
		return read.Comment.BodyTree
	}
	before := readTree(previous)
	current := builds.startCurrent(t, referenceEnv())
	engine := pmdoc.DisplayJSON(input, pmdoc.DisplayBody)
	if reflect.DeepEqual(jsonValue(t, before), jsonValue(t, engine)) {
		t.Fatalf("step (6) needs differing readings: B=%s H=%s input=%q", before, engine, input)
	}
	for _, phase := range []string{"both", "H-alone"} {
		if phase == "H-alone" {
			stop(t, previous)
		}
		got := readTree(current)
		t.Logf("STORED step=6 phase=%s input=%q B-tree=%s H-tree=%s engine=%s B-display-stamp=8 H-display-stamp=%d", phase, input, before, got, engine, pmdoc.DisplayTreeVersion)
		compatSameJSON(t, "step (6) reader-specific kept tree", got, engine)
	}
}

func jsonValue(t *testing.T, raw []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestHistorical398bStoredCompatRendererStampIsAboveMain(t *testing.T) {
	builds := historical398bBuilds(t)
	command := exec.Command("git", "show", storedCompatMain+":packages/envoy/internal/dispatch/pmdoc/render.go")
	command.Dir = filepath.Join("..", "..")
	source, err := command.Output()
	if err != nil {
		t.Fatalf("read main's renderer stamp at %s: %v", storedCompatMain, err)
	}
	match := regexp.MustCompile(`(?m)^const RendererVersion = ([0-9]+)$`).FindSubmatch(source)
	if len(match) != 2 {
		t.Fatal("main's renderer stamp was not found")
	}
	mainStamp, err := strconv.Atoi(string(match[1]))
	if err != nil {
		t.Fatal(err)
	}
	if pmdoc.RendererVersion != mainStamp+1 {
		t.Errorf("step (7): H renderer stamp=%d N=%d, want N+1", pmdoc.RendererVersion, mainStamp)
	}
	previous := builds.startPrevious(t, referenceEnv())
	previous.call(t, http.MethodPost, "/api/v1/projects", `{"key":"SCS","name":"Renderer stamps"}`, http.StatusCreated)
	_, id := createDocument(t, previous, "SCS", "Stamp the changed version", "Before the change.\n")
	compatRecord(t, builds, "7-before", id, previous)
	current := builds.startCurrent(t, referenceEnv())
	appendParagraph(t, current, id, "Changed on H.")
	var old, head int
	if err := builds.database.Pool.QueryRow(context.Background(), `select min(renderer_version), max(renderer_version) from artifact_versions where artifact_id=$1`, id).Scan(&old, &head); err != nil {
		t.Fatal(err)
	}
	if head != mainStamp+1 || old >= head {
		t.Errorf("step (7): stored B=%d H=%d N=%d; H must be N+1 and above every B stamp", old, head, mainStamp)
	}
	compatRecord(t, builds, "7-after", id, previous, current)
}

type compatSpelling struct {
	name, old, next, oldQuote, nextQuote string
}

var compatSpellings = []compatSpelling{
	{"backslash escape", "See [**RFC** [7231]](https://x.test) for details.\n", "See [**RFC** \\[7231\\]](https://x.test) for details.\n", "See [**RFC** [7231]](https://x.test) for details.", "See [**RFC** \\[7231\\]](https://x.test) for details."},
	{"reference to escape", "Plain &#126;a&#126;&#126; text.\n", "Plain \\~a\\~\\~ text.\n", "Plain &#126;a&#126;&#126; text.", "Plain \\~a\\~\\~ text."},
	{"table cell padding", "| header |\n| --- |\n| cell |\n", "| header |\n| ------ |\n| cell   |\n", "cell", "cell"},
	{"bullet marker", "- a\n- b\n", "* a\n* b\n", "- b", "* b"},
	{"rule", "first\n\n---\n", "first\n\n***\n", "first", "first"},
	{"whitespace-only code line", "x[^f1]\n\n[^f1]: > ```\n    > \n    > ```\n", "x[^f1]\n\n[^f1]: > ```\n    > ```\n", "x", "x"},
	{"empty attribute bare", ":::callout{#c kind=\"note\" title=\"\"}\ntext\n:::\n", ":::callout{#c kind=\"note\" title}\ntext\n:::\n", "text", "text"},
	{"email autolink", "Write to [a@b.test](mailto:a@b.test).\n", "Write to <a@b.test>.\n", "Write to [a@b.test](mailto:a@b.test).", "Write to <a@b.test>."},
	{"URL autolink", "see https://example.com/docs\n", "see <https://example.com/docs>\n", "see https://example.com/docs", "see <https://example.com/docs>"},
	{"blank quote line", "> ```\n> a\n> \n> b\n> ```\n", "> ```\n> a\n>\n> b\n> ```\n", "a", "a"},
	{"blank line before sublist", "* [x] P\n\n  more\n  * [x] C\n  * [ ] D\n* [ ] S\n", "* [x] P\n\n  more\n\n  * [x] C\n  * [ ] D\n* [ ] S\n", "more", "more"},
	{"destination escape", "see [https://x.y/a\\<b](https://x.y/a<b)\n", "see [https://x.y/a\\<b](https://x.y/a\\<b)\n", "see [https://x.y/a<b](https://x.y/a<b)", "see [https://x.y/a\\<b](https://x.y/a\\<b)"},
	{"www explicit link", "see www.x.test b\n", "see [www.x.test](http://www.x.test) b\n", "see www.x.test b", "see [www.x.test](http://www.x.test) b"},
	{"empty heading without trailing space", "Intro.\n\n# \n\nAfter.\n", "Intro.\n\n#\n\nAfter.\n", "Intro.", "Intro."},
	{"empty item without trailing space", "- \n- b\n", "*\n* b\n", "b", "b"},
	{"decimal to hex reference", "Moved.\n\n**Sami said&#32;**.\n", "Moved.\n\n**Sami said&#x20;**.\n", "Moved.", "Moved."},
	{"unnecessary backslash", "## 4\\. Design\n", "## 4. Design\n", "Design", "Design"},
	{"nested or merged mark delimiters", "Intro *Sami&#32;****X****&#32;bold* end.\n", "Intro *Sami **X** bold* end.\n", "Intro", "Intro"},
	{"destination colon escape", "Mail [*a@b.test*](mailto:a@b.test) end\n", "Mail [*a@b.test*](mailto\\:a@b.test) end\n", "Mail", "Mail"},
	{"trailing line feed", "*(***&#120;*y***", "*(***&#x78;*y***\n", "y", "y"},
	{"loose list blank lines", "- first\n- second\n\n- third\n", "* first\n\n* second\n\n* third\n", "second", "second"},
	{"typed block fence length", "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\n> ::::callout{#c2 kind=\"note\" title=\"\"}\n> ```\n> a\n> :::\n> b\n> ```\n> ::::\n:::\n\nAfter.\n", "Intro.\n\n::::callout{#c1 kind=\"note\" title}\n> ::::callout{#c2 kind=\"note\" title}\n> ```\n> a\n> :::\n> b\n> ```\n> ::::\n::::\n\nAfter.\n", "Intro.", "Intro."},
}

func TestHistorical398bStoredCompatSpellingClassCallers(t *testing.T) {
	builds := historical398bBuilds(t)
	previous := builds.startPrevious(t, referenceEnv())
	previous.call(t, http.MethodPost, "/api/v1/projects", `{"key":"SCP","name":"Spelling callers"}`, http.StatusCreated)
	type seeded struct {
		issue, id string
		read      compatText
	}
	documents := make([]seeded, len(compatSpellings))
	for i, row := range compatSpellings {
		issue, id := createDocument(t, previous, "SCP", row.name, row.old+"\nZz qq.\n")
		waitForSettled(t, builds, id)
		previous.call(t, http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", `{"state":"approved"}`, http.StatusCreated)
		documents[i] = seeded{issue, id, compatRead(t, previous, id)}
	}
	current := builds.startCurrent(t, referenceEnv())
	for i, row := range compatSpellings {
		t.Run(row.name, func(t *testing.T) {
			doc := documents[i]
			before := compatVersionCount(t, builds, doc.id)
			read := compatRead(t, current, doc.id)
			t.Logf("CALLER class=%q input=%q B-text=%q H-text=%q B-token=%q H-token=%q", row.name, row.old, doc.read.Markdown, read.Markdown, doc.read.Token, read.Token)
			if doc.read.Markdown == read.Markdown {
				t.Errorf("class %q did not exercise a differing B/H spelling", row.name)
			}
			if doc.read.Token != read.Token {
				t.Errorf("kind (c), %s: unchanged document token differs: B=%q H=%q", row.name, doc.read.Token, read.Token)
			}
			compatSameJSON(t, row.name+" unchanged content", read.Tree, doc.read.Tree)
			for _, pair := range []struct {
				writer       *dispatchProcess
				quote, token string
			}{{current, row.oldQuote, doc.read.Token}, {previous, row.nextQuote, read.Token}} {
				if row.name == "reference to escape" {
					for _, writer := range []*dispatchProcess{previous, current} {
						compatQuoteBoundary(t, writer, doc.id, pair.quote)
					}
				} else {
					answer := compatEdit(t, pair.writer, doc.id, pair.token, pair.quote, pair.quote)
					t.Logf("CALLER class=%q build=%s operation=old-new-quote-noop answer=%s", row.name, builds.buildName(pair.writer), answer)
				}
			}
			waitForSettled(t, builds, doc.id)
			if got := compatVersionCount(t, builds, doc.id); got != before {
				t.Errorf("step (5), kind (c), %s: spelling alone wrote a version: B=%d H=%d", row.name, before, got)
			}
			for _, writer := range []*dispatchProcess{current, previous} {
				quote := compatRead(t, writer, doc.id)
				compatEdit(t, writer, doc.id, quote.Token, "Zz qq.", "Zz rr.")
				compatEdit(t, writer, doc.id, "", "Zz rr.", "Zz qq.")
				waitForSettled(t, builds, doc.id)
				var reviews []servedReview
				getJSON(t, writer, "/api/v1/artifacts/"+doc.id+"/reviews", &reviews)
				if len(reviews) < 2 || reviews[0].State != "approved" {
					t.Errorf("kind (c), %s: approval did not carry after restore: %+v", row.name, reviews)
				}
			}
			compatBlockCallers(t, builds, previous, current, row, doc.issue, doc.id, doc.read)
			for _, pair := range []struct {
				writer *dispatchProcess
				source compatText
				quote  string
			}{{current, doc.read, row.oldQuote}, {previous, read, row.nextQuote}} {
				t.Run("quote-"+builds.buildName(pair.writer), func(t *testing.T) {
					if strings.Count(pair.source.Markdown, pair.quote) != 1 {
						t.Fatalf("class=%q quote=%q is not unique in the source read %q", row.name, pair.quote, pair.source.Markdown)
					}
					if row.name == "reference to escape" {
						compatQuoteBoundary(t, pair.writer, doc.id, pair.quote)
						return
					}
					const replacement = "Selected passage was replaced."
					before := compatRead(t, pair.writer, doc.id)
					compatEdit(t, pair.writer, doc.id, before.Token, pair.quote, replacement)
					expectedReplacement, restore := replacement, pair.quote
					if row.name == "bullet marker" {
						expectedReplacement, restore = pair.quote[:2]+replacement, "b"
					}
					want := strings.Replace(pair.source.Markdown, pair.quote, expectedReplacement, 1)
					for _, reader := range []*dispatchProcess{previous, current} {
						got := compatRead(t, reader, doc.id)
						compatSameJSON(t, row.name+" selected range after replacement on "+builds.buildName(reader), got.Tree, pmdoc.DisplayJSON(want, pmdoc.DisplayLatest))
					}
					compatEdit(t, pair.writer, doc.id, "", replacement, restore)
					compatSameJSON(t, row.name+" quote restore", compatRead(t, current, doc.id).Tree, doc.read.Tree)
				})
			}
			t.Run("results", func(t *testing.T) { compatResultCallers(t, builds, previous, current, row) })
			t.Run("decision-Keep", func(t *testing.T) { compatDecisionKeep(t, builds, previous, current, row) })
			compatRecord(t, builds, "spelling-callers-"+row.name, doc.id, previous, current)
		})
	}
}

func TestHistorical398bStoredCompatSpellingAloneKeepsVersion(t *testing.T) {
	builds := historical398bBuilds(t)
	previous := builds.startPrevious(t, referenceEnv())
	previous.createProject(t, "SCS", "Spelling-only version")
	current := builds.startCurrent(t, referenceEnv())
	anchors := map[string]string{"backslash escape": "for details.", "typed block fence length": "After."}
	for _, index := range []int{0, len(compatSpellings) - 1} {
		row := compatSpellings[index]
		t.Run(row.name, func(t *testing.T) {
			issue, id := createDocument(t, previous, "SCS", "One spelling change "+row.name, row.old)
			waitForSettled(t, builds, id)
			before := compatVersionCount(t, builds, id)
			read := compatRead(t, current, id)
			if read.Markdown == previous.documentText(t, id) {
				t.Fatalf("%s: the spelling-only control needs different B and H bytes", row.name)
			}
			compatEdit(t, current, id, read.Token, row.oldQuote, row.oldQuote)
			current.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]any{
				"body":   "Pin an anchor without changing document content.",
				"anchor": map[string]string{"artifact": id, "quote": anchors[row.name]},
			}), http.StatusCreated)
			waitForSettled(t, builds, id)
			if got := compatVersionCount(t, builds, id); got != before {
				t.Errorf("step (5): spelling alone wrote a version: before=%d after=%d", before, got)
			}
			compatRecord(t, builds, "5-spelling-alone-"+row.name, id, previous, current)
		})
	}
}

func TestHistorical398bStoredCompatSublistLedgerThroughBaselineRoutes(t *testing.T) {
	builds := historical398bBuilds(t)
	previous := builds.startPrevious(t, referenceEnv())
	previous.createProject(t, "SCL", "Sublist ledger routes")
	const input = "* [x] P\n\n  more\n  * [x] C\n  * [ ] D\n* [ ] S\n"
	issue, id := createDocument(t, previous, "SCL", "Ledger sublist", input)
	current := builds.startCurrent(t, referenceEnv())
	reproduced := 0
	record := func(route, document string) {
		t.Helper()
		b, h := compatRead(t, previous, document), compatRead(t, current, document)
		t.Logf("SUBLIST-LEDGER route=%q document=%s input=%q B-bytes=%q H-bytes=%q B-tree=%s H-tree=%s", route, document, input, b.Markdown, h.Markdown, b.Tree, h.Tree)
		compatSameJSON(t, "sublist route "+route, h.Tree, b.Tree)
		if strings.Contains(b.Markdown, "more\n  * [x] C") || strings.Contains(b.Markdown, "more\n  - [x] C") {
			if strings.Contains(h.Markdown, "more\n\n  * [x] C") || strings.Contains(h.Markdown, "more\n\n  - [x] C") {
				reproduced++
			}
		}
	}
	record("issue create", id)
	before := compatRead(t, previous, id)
	compatEdit(t, previous, id, before.Token, "more", "more changed by B")
	compatEdit(t, previous, id, "", "more changed by B", "more")
	waitForSettled(t, builds, id)
	record("server-side quote edit and restore inside the list", id)
	uploaded := uploadExcerptDoc(t, previous, issue, "ledger.md", input)
	record("artifact upload", uploaded.ID)
	appendParagraph(t, previous, uploaded.ID, "A server-side edit outside the list.")
	waitForSettled(t, builds, uploaded.ID)
	record("server-side insert outside the list", uploaded.ID)
	t.Logf("SUBLIST-LEDGER-COVERAGE blank-line-reproduced=%d routes=4; zero reproductions count only under bullet marker", reproduced)
}

func TestHistorical398bStoredCompatTrailingLineFeedDecisionKeepsFootnoteSeparate(t *testing.T) {
	builds := historical398bBuilds(t)
	previous := builds.startPrevious(t, referenceEnv())
	previous.createProject(t, "SCP", "Trailing line feed decision")
	current := builds.startCurrent(t, referenceEnv())
	for _, row := range compatSpellings {
		if row.name == "trailing line feed" {
			compatDecisionKeep(t, builds, previous, current, row)
			return
		}
	}
	t.Fatal("no trailing line feed representative")
}

func TestStoredCompatTablesThenEmptyItemsAcrossBuilds(t *testing.T) {
	builds := newTwoBuildsOf(t, openPreviousBuild(t))
	previous := builds.startPrevious(t, referenceEnv())
	previous.createProject(t, "SCT", "Tables then empty items")
	issue, _ := createDocument(t, previous, "SCT", "Mixed-build table reading", "A document for the read comparison.\n")
	current := builds.startCurrent(t, referenceEnv())
	input, err := os.ReadFile(filepath.Join("..", "..", "internal", "dispatch", "pmdoc", "testdata", "corpus", "tables-then-empty-items.md"))
	if err != nil {
		t.Fatal(err)
	}
	for index, writer := range []*dispatchProcess{previous, current} {
		t.Run(builds.buildName(writer), func(t *testing.T) {
			attempt := writer.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", jsonBody(t, map[string]any{
				"name": fmt.Sprintf("tables-%d.md", index), "content": string(input), "actor": typedNodesActor(),
			}), agentBearer())
			t.Logf("TABLES-WRITE baseline=%s writer=%s input=%q status=%d answer=%s", builds.build.commit, builds.buildName(writer), input, attempt.status, attempt.body)
			if attempt.status != http.StatusCreated {
				if writer == current {
					t.Errorf("H did not store the table comparison input: %s", attempt)
				}
				return
			}
			var upload struct {
				Artifact struct {
					ID string `json:"id"`
				} `json:"artifact"`
			}
			if err := json.Unmarshal(attempt.body, &upload); err != nil || upload.Artifact.ID == "" {
				t.Fatalf("read table upload: %s", attempt)
			}
			id := upload.Artifact.ID
			waitForSettled(t, builds, id)
			var markdown string
			var renderer, version int
			if err := builds.database.Pool.QueryRow(context.Background(), `select markdown, renderer_version, number from artifact_versions where artifact_id=$1 order by number desc limit 1`, id).Scan(&markdown, &renderer, &version); err != nil {
				t.Fatal(err)
			}
			t.Logf("TABLES-STORED baseline=%s writer=%s version=%d renderer=%d markdown=%q", builds.build.commit, builds.buildName(writer), version, renderer, markdown)
			for _, reader := range []*dispatchProcess{previous, current} {
				for _, route := range []string{
					"/api/v1/artifacts/" + id + "/text?blocks=true",
					fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", id, version),
				} {
					header := asUser(dispatchTestLogin)
					header.Set("Dispatch-Trees", "1")
					answer := reader.send(t, http.MethodGet, route, "", header)
					t.Logf("TABLES-READ baseline=%s writer=%s reader=%s route=%s status=%d answer=%s", builds.build.commit, builds.buildName(writer), builds.buildName(reader), route, answer.status, answer.body)
					var displayed struct {
						Tree json.RawMessage `json:"markdown_tree"`
					}
					if err := json.Unmarshal(answer.body, &displayed); err == nil {
						mode := "latest"
						if strings.Contains(route, "/versions/") {
							mode = "version"
						}
						t.Logf("TABLES-DISPLAY baseline=%s writer=%s reader=%s mode=%s status=%d tree=%s", builds.build.commit, builds.buildName(writer), builds.buildName(reader), mode, answer.status, displayed.Tree)
					}
				}
			}
			edited := previous.send(t, http.MethodPost, "/api/v1/artifacts/"+id+"/edits", jsonBody(t, map[string]any{
				"ops": []map[string]string{{
					"op": "replace", "find": "Empty list items opening in a container on the line after a table.",
					"with": "Edited list items opening in a container on the line after a table.",
				}},
				"actor": map[string]string{"kind": "session", "id": "stored-compat-agent"},
			}), agentBearer())
			t.Logf("TABLES-AGENT-EDIT baseline=%s writer=%s editor=%s status=%d answer=%s", builds.build.commit, builds.buildName(writer), builds.buildName(previous), edited.status, edited.body)
			var versions json.RawMessage
			if err := builds.database.Pool.QueryRow(context.Background(), `select coalesce(jsonb_agg(jsonb_build_object('number',number,'renderer',renderer_version,'markdown',markdown) order by number),'[]'::jsonb) from artifact_versions where artifact_id=$1`, id).Scan(&versions); err != nil {
				t.Fatal(err)
			}
			t.Logf("TABLES-AFTER-AGENT-STORED baseline=%s writer=%s versions=%s", builds.build.commit, builds.buildName(writer), versions)
			header := asUser(dispatchTestLogin)
			header.Set("Dispatch-Trees", "1")
			after := previous.send(t, http.MethodGet, "/api/v1/artifacts/"+id+"/text?blocks=true", "", header)
			t.Logf("TABLES-AFTER-AGENT-READ baseline=%s writer=%s reader=%s status=%d answer=%s", builds.build.commit, builds.buildName(writer), builds.buildName(previous), after.status, after.body)
		})
	}
}
