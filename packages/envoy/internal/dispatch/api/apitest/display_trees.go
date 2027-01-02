//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	TaskFormTask = "- [x] <!-- -->\n  # KEEP\n"
	TaskFormHead = TaskFormTask + "\n"
)

func TreesRequest(t *testing.T, handler http.Handler, target string, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s (trees=%v): status=%d body=%s", target, trees, response.Code, response.Body.String())
	}
	return response
}

func ValueAt(t *testing.T, response *httptest.ResponseRecorder, path string) (json.RawMessage, bool) {
	t.Helper()
	var value any
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode the answer %s: %v", response.Body.String(), err)
	}
	for _, step := range strings.Split(path, ".") {
		switch held := value.(type) {
		case map[string]any:
			next, ok := held[step]
			if !ok {
				return nil, false
			}
			value = next
		case []any:
			index := 0
			for _, digit := range step {
				index = index*10 + int(digit-'0')
			}
			if index >= len(held) {
				return nil, false
			}
			value = held[index]
		default:
			return nil, false
		}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the value at %s: %v", path, err)
	}
	return encoded, true
}

func RequireDisplayTree(t *testing.T, handler http.Handler, target, textPath, treePath string) {
	t.Helper()
	bare := TreesRequest(t, handler, target, false)
	if _, held := ValueAt(t, bare, treePath); held {
		t.Errorf("GET %s without the header carries %s", target, treePath)
	}
	raw, held := ValueAt(t, bare, textPath)
	if !held {
		t.Fatalf("GET %s carries no %s", target, textPath)
	}
	var markdown string
	if err := json.Unmarshal(raw, &markdown); err != nil {
		t.Fatalf("GET %s: %s is %s, not a text", target, textPath, raw)
	}
	got, held := ValueAt(t, TreesRequest(t, handler, target, true), treePath)
	if !held {
		t.Fatalf("GET %s with the header carries no %s", target, treePath)
	}
	want := SameShape(t, pmdoc.DisplayJSONWithout(markdown, pmdoc.DisplayLatest, nil))
	if !bytes.Equal(got, want) {
		t.Errorf("GET %s: %s is\n\t%s\nwant ReadForDisplay's tree of %q\n\t%s", target, treePath, got, markdown, want)
	}
}

func SameShape(t *testing.T, tree json.RawMessage) json.RawMessage {
	t.Helper()
	var value any
	if err := json.Unmarshal(tree, &value); err != nil {
		t.Fatalf("decode the tree %s: %v", tree, err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the tree: %v", err)
	}
	return encoded
}

// RequireTreeInAnswerSchema holds document to a display tree at treePath of the answer of GET pattern. No
// document describes a route that has ended.
func RequireTreeInAnswerSchema(t *testing.T, document map[string]any, pattern, treePath string) {
	t.Helper()
	if HasEnded(http.MethodGet + " " + pattern) {
		return
	}
	schema := openAPIAnswerSchema(t, document, pattern)
	for _, step := range strings.Split(treePath, ".") {
		child := openAPISchemaChild(document, schema, step)
		if child == nil {
			t.Fatalf("the 200 schema of GET %s reaches no %q on the way to %s", pattern, step, treePath)
		}
		schema = child
	}
	want := displayTreeSchema(t)
	if !reflect.DeepEqual(schema, want) {
		t.Errorf("GET %s declares %s as %v, and the display tree is %v", pattern, treePath, schema, want)
	}
}

func openAPIAnswerSchema(t *testing.T, document map[string]any, pattern string) map[string]any {
	t.Helper()
	paths, _ := document["paths"].(map[string]any)
	item, _ := paths[pattern].(map[string]any)
	get, _ := item["get"].(map[string]any)
	responses, _ := get["responses"].(map[string]any)
	answer, _ := responses["200"].(map[string]any)
	content, _ := answer["content"].(map[string]any)
	body, _ := content["application/json"].(map[string]any)
	schema, declared := body["schema"].(map[string]any)
	if !declared {
		t.Fatalf("the document declares no JSON 200 answer for GET %s", pattern)
	}
	return schema
}

func openAPISchemaChild(document, schema map[string]any, step string) map[string]any {
	if reference, names := schema["$ref"].(string); names {
		components, _ := document["components"].(map[string]any)
		schemas, _ := components["schemas"].(map[string]any)
		declared, found := schemas[strings.TrimPrefix(reference, "#/components/schemas/")].(map[string]any)
		if !found {
			return nil
		}
		return openAPISchemaChild(document, declared, step)
	}
	if _, isIndex := strconv.Atoi(step); isIndex == nil {
		if items, holds := schema["items"].(map[string]any); holds {
			return items
		}
	} else if properties, holds := schema["properties"].(map[string]any); holds {
		if child, declared := properties[step].(map[string]any); declared {
			return child
		}
	} else if values, holds := schema["additionalProperties"].(map[string]any); holds {
		return values
	}
	for _, choice := range []string{"anyOf", "allOf", "oneOf"} {
		arms, _ := schema[choice].([]any)
		for _, arm := range arms {
			armSchema, isObject := arm.(map[string]any)
			if !isObject {
				continue
			}
			if child := openAPISchemaChild(document, armSchema, step); child != nil {
				return child
			}
		}
	}
	return nil
}

func displayTreeSchema(t *testing.T) map[string]any {
	t.Helper()
	raw, err := displaymodel.DisplayTree{}.JSONSchemaBytes()
	if err != nil {
		t.Fatalf("the display tree's own schema: %v", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("read the display tree's own schema: %v", err)
	}
	return schema
}

type SnippetNode struct {
	Type    string         `json:"type"`
	Text    string         `json:"text"`
	Attrs   map[string]any `json:"attrs"`
	Marks   []SnippetMark  `json:"marks"`
	Content []SnippetNode  `json:"content"`
}

type SnippetMark struct {
	Type string `json:"type"`
}

func TreeText(t *testing.T, tree json.RawMessage) string {
	t.Helper()
	var root SnippetNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the snippet tree %s: %v", tree, err)
	}
	var out strings.Builder
	var walk func(SnippetNode)
	walk = func(node SnippetNode) {
		out.WriteString(node.Text)
		for _, child := range node.Content {
			walk(child)
		}
	}
	walk(root)
	return out.String()
}

func HighlightedText(t *testing.T, tree json.RawMessage) []string {
	t.Helper()
	var root SnippetNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the snippet tree %s: %v", tree, err)
	}
	var found []string
	var walk func(SnippetNode)
	walk = func(node SnippetNode) {
		for _, mark := range node.Marks {
			if mark.Type == pmdoc.DisplayHighlightMark {
				found = append(found, node.Text)
				break
			}
		}
		for _, child := range node.Content {
			walk(child)
		}
	}
	walk(root)
	return found
}

const BodyTreeFooter = `<!-- legion: {"session":"s1","phase":"retro"} -->`

func FootedBody(words string) string {
	return UnshownText(words) + "\n\n" + BodyTreeFooter
}

func TreeStrings(t *testing.T, tree json.RawMessage) []string {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(tree, &decoded); err != nil {
		t.Fatalf("decode the tree %s: %v", tree, err)
	}
	var held []string
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case string:
			held = append(held, value)
		case []any:
			for _, item := range value {
				walk(item)
			}
		case map[string]any:
			for _, item := range value {
				walk(item)
			}
		}
	}
	walk(decoded)
	return held
}

func RequireTreeWithoutTheFooter(t *testing.T, what string, tree json.RawMessage, words ...string) {
	t.Helper()
	found := false
	for _, text := range TreeStrings(t, tree) {
		if strings.Contains(text, "<!--") || strings.Contains(text, "legion:") {
			t.Errorf("%s's body tree holds the footer as %q, want it drawn as nothing:\n\t%s", what, text, tree)
		}
		for _, word := range words {
			found = found || text == word
		}
	}
	if !found {
		t.Errorf("%s's body tree holds no text node of %q, want the body's own words kept:\n\t%s", what, words, tree)
	}
}

func RequireTreeKeepsTheFooter(t *testing.T, what, want string, tree json.RawMessage) {
	t.Helper()
	for _, text := range TreeStrings(t, tree) {
		if text == BodyTreeFooter {
			return
		}
	}
	t.Errorf("%s holds no %q, want %s:\n\t%s", what, BodyTreeFooter, want, tree)
}

func DrawnTask(node SnippetNode) (*SnippetNode, bool) {
	var task *SnippetNode
	html := node.Type == "html"
	if _, boxed := node.Attrs["checked"].(bool); node.Type == "list_item" && boxed {
		task = &node
	}
	for _, child := range node.Content {
		held, holds := DrawnTask(child)
		if task == nil {
			task = held
		}
		html = html || holds
	}
	return task, html
}
