package api

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func TestTheCurrentTextTreeSchemaTakesEveryMarkAndRequiresAnAnchorsID(t *testing.T) {
	t.Parallel()
	const route = "/api/v2/artifacts/{id}"
	contract := newTourContract(t)
	answer := openAPIAnswerSchema(t, contract.document, route)
	ref, _ := answer["$ref"].(string)
	component, ok := strings.CutPrefix(ref, "#/components/schemas/")
	if !ok {
		t.Fatalf("GET %s 200 schema reference = %q, want a component schema", route, ref)
	}
	if openAPISchemaChild(contract.document, answer, "markdown_tree") == nil {
		t.Fatalf("GET %s declares no markdown_tree property", route)
	}
	schema := contract.schemaAt(t, "components", "schemas", component, "properties", "markdown_tree")

	file, err := os.Open("../pmdoc/testdata/display.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var fixtures []struct {
		Name    string
		Latest  any
		Version any
	}
	if err := json.NewDecoder(file).Decode(&fixtures); err != nil || len(fixtures) == 0 {
		t.Fatalf("read display corpus: %d fixtures, error %v", len(fixtures), err)
	}
	for _, fixture := range fixtures {
		t.Run(fixture.Name, func(t *testing.T) {
			for name, tree := range map[string]any{"latest": fixture.Latest, "version": fixture.Version} {
				if err := schema.Validate(tree); err != nil {
					t.Errorf("%s display tree is not valid as a current text tree: %v", name, err)
				}
			}
		})
	}

	validate := func(t *testing.T, marks []any, valid bool) {
		t.Helper()
		tree := map[string]any{"type": "doc", "content": []any{map[string]any{
			"type": "paragraph", "attrs": map[string]any{"blockId": "block-1"}, "content": []any{map[string]any{
				"type": "text", "text": "shore", "marks": marks,
			}},
		}}}
		err := schema.Validate(tree)
		if valid && err != nil {
			t.Errorf("markdown_tree schema rejected marks %v: %v", marks, err)
		} else if !valid && err == nil {
			t.Errorf("markdown_tree schema accepted invalid marks %v", marks)
		}
	}
	for _, kind := range []docs.MarkKind{docs.MarkComment, docs.MarkSuggestion, docs.MarkAsk} {
		t.Run(string(kind), func(t *testing.T) {
			attrs := map[string]any{"id": "mark-1", "by": "user:alice"}
			if kind == docs.MarkSuggestion {
				attrs["kind"], attrs["status"] = "replace", "pending"
			}
			validate(t, []any{
				map[string]any{"type": "link", "attrs": map[string]any{"href": "https://example.com"}},
				map[string]any{"type": "inlineCode"},
				map[string]any{"type": string(kind), "attrs": attrs},
			}, true)
			validate(t, []any{map[string]any{"type": string(kind)}}, false)
			validate(t, []any{map[string]any{"type": string(kind), "attrs": map[string]any{"by": "user:alice"}}}, false)
			attrs["id"] = json.Number("7")
			validate(t, []any{map[string]any{"type": string(kind), "attrs": attrs}}, false)
			if kind == docs.MarkSuggestion {
				attrs["id"], attrs["status"] = "mark-1", "unknown"
				validate(t, []any{map[string]any{"type": string(kind), "attrs": attrs}}, false)
			}
		})
	}

	// The emitted schema must describe the attribute, not merely permit arbitrary properties.
	tree := openAPISchemaChild(contract.document, answer, "markdown_tree")
	if !currentTreeSchemaHasBlockID(contract.document, tree) {
		t.Error("markdown_tree schema does not declare a string blockId")
	}
}

// Follow only the schema's own references: a blockId on an unrelated component proves nothing.
func currentTreeSchemaHasBlockID(document, tree map[string]any) bool {
	visited := make(map[string]bool)
	found := false
	var walk func(map[string]any)
	walk = func(schema map[string]any) {
		walkOpenAPI(schema, "", func(_ string, node map[string]any) {
			if properties, _ := node["properties"].(map[string]any); properties != nil {
				if id, _ := properties["blockId"].(map[string]any); id != nil && id["type"] == "string" {
					found = true
				}
			}
			ref, _ := node["$ref"].(string)
			if path, local := strings.CutPrefix(ref, "#/"); !found && local && !visited[path] {
				visited[path] = true
				walk(openAPIAt(document, strings.Split(path, "/")...))
			}
		})
	}
	walk(tree)
	return found
}
