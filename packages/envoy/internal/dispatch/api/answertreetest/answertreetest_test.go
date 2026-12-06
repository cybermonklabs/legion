package answertreetest

import (
	"slices"
	"testing"
)

// synthetic is a document of one read whose answer reaches every kind of schema the walk follows:
// a $ref, a property, an array's items, a map's values, an allOf whose arms are one object, an
// anyOf of an object and null, a oneOf of two shapes at the same place, and a comment whose
// replies are comments, so a walk that entered a schema already on its path would not end. Beside
// them stand a node that names a document and holds no tree, and an excerpt it holds.
const synthetic = `{
  "openapi": "3.1.0",
  "paths": {
    "/api/v1/threads/{id}": {
      "get": {
        "responses": {
          "200": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Thread"}}}},
          "default": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Error"}}}}
        }
      }
    }
  },
  "components": {
    "schemas": {
      "Tree": {"type": "object", "properties": {"type": {"type": "string"}}},
      "Error": {"type": "object", "properties": {"error": {"type": "string"}}},
      "Thread": {
        "type": "object",
        "properties": {
          "comment": {"$ref": "#/components/schemas/Comment"},
          "replies": {"type": "array", "items": {"$ref": "#/components/schemas/Comment"}},
          "notes": {"type": "object", "additionalProperties": {"$ref": "#/components/schemas/Note"}},
          "node": {"type": "object", "properties": {"kind": {"type": "string"}, "question_document": {"type": ["string", "null"]}}},
          "excerpt": {"type": "object", "properties": {"text_tree": {"$ref": "#/components/schemas/Tree"}}},
          "page": {"oneOf": [
            {"type": "array", "items": {"$ref": "#/components/schemas/Ask"}},
            {"type": "object", "properties": {"asks": {"type": "array", "items": {"$ref": "#/components/schemas/Ask"}}}}
          ]}
        }
      },
      "Comment": {
        "type": "object",
        "properties": {
          "id": {"type": "string"},
          "body_tree": {"$ref": "#/components/schemas/Tree"},
          "question_document": {"type": ["string", "null"]},
          "ask_question_document": {"type": ["string", "null"]},
          "replies": {"type": "array", "items": {"$ref": "#/components/schemas/Comment"}},
          "ask": {"anyOf": [{"$ref": "#/components/schemas/Ask"}, {"type": "null"}]}
        }
      },
      "Ask": {"allOf": [
        {"$ref": "#/components/schemas/AskBase"},
        {"type": "object", "properties": {
          "options": {"type": "array", "items": {"type": "object", "properties": {"label_tree": {"$ref": "#/components/schemas/Tree"}}}}
        }}
      ]},
      "AskBase": {
        "type": "object",
        "properties": {
          "question_tree": {"$ref": "#/components/schemas/Tree"},
          "question_document": {"type": ["string", "null"]},
          "answer": {"type": "object", "properties": {"selected_trees": {"type": "array", "items": {"$ref": "#/components/schemas/Tree"}}}}
        }
      },
      "Note": {
        "type": "object",
        "properties": {
          "text_tree": {"$ref": "#/components/schemas/Tree"},
          "trees": {"type": "object", "additionalProperties": {}}
        }
      }
    }
  }
}`

// readSynthetic is the objects the synthetic read's answer holds.
func readSynthetic(t *testing.T) []Object {
	t.Helper()
	document, err := Read([]byte(synthetic))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	objects, err := document.Answer("GET", "/api/v1/threads/{id}", "200")
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	return objects
}

// The walk finds each object that holds a display tree where the answer holds it, in the
// inventory's notation, through every kind of schema, with its tree members and the document
// members it has, and it enters a recursive shape once at each place: the comment's replies are
// walked where the thread holds them and not again inside a comment.
func TestAnswerFindsEachObjectThatHoldsATreeWhereTheAnswerHoldsIt(t *testing.T) {
	t.Parallel()
	var got []Object
	for _, object := range readSynthetic(t) {
		if object.HoldsTree() {
			got = append(got, object)
		}
	}
	want := []Object{
		{Path: "comment", Schema: "Comment", Trees: []string{"body_tree"}, QuestionDocument: true, AskQuestionDocument: true},
		{Path: "comment.ask", Schema: "Ask", Trees: []string{"question_tree"}, QuestionDocument: true},
		{Path: "comment.ask.answer", Trees: []string{"selected_trees"}},
		{Path: "comment.ask.options[]", Trees: []string{"label_tree"}},
		{Path: "excerpt", Trees: []string{"text_tree"}},
		{Path: "notes{}", Schema: "Note", Trees: []string{"text_tree", "trees"}},
		{Path: "page.asks[]", Schema: "Ask", Trees: []string{"question_tree"}, QuestionDocument: true},
		{Path: "page.asks[].answer", Trees: []string{"selected_trees"}},
		{Path: "page.asks[].options[]", Trees: []string{"label_tree"}},
		{Path: "page[]", Schema: "Ask", Trees: []string{"question_tree"}, QuestionDocument: true},
		{Path: "page[].answer", Trees: []string{"selected_trees"}},
		{Path: "page[].options[]", Trees: []string{"label_tree"}},
		{Path: "replies[]", Schema: "Comment", Trees: []string{"body_tree"}, QuestionDocument: true, AskQuestionDocument: true},
		{Path: "replies[].ask", Schema: "Ask", Trees: []string{"question_tree"}, QuestionDocument: true},
		{Path: "replies[].ask.answer", Trees: []string{"selected_trees"}},
		{Path: "replies[].ask.options[]", Trees: []string{"label_tree"}},
	}
	if !slices.EqualFunc(got, want, func(a, b Object) bool {
		return a.Path == b.Path && a.Schema == b.Schema && slices.Equal(a.Trees, b.Trees) &&
			a.QuestionDocument == b.QuestionDocument && a.AskQuestionDocument == b.AskQuestionDocument
	}) {
		t.Errorf("the walk found\n%+v\nwant\n%+v", got, want)
	}
}

// An object that holds no tree is still found, so a part's holder can be looked up where it holds
// none; a member named trees that holds no object is no tree.
func TestAnswerFindsAnObjectThatHoldsNoTree(t *testing.T) {
	t.Parallel()
	objects := readSynthetic(t)
	node := slices.IndexFunc(objects, func(object Object) bool { return object.Path == "node" })
	if node < 0 || objects[node].HoldsTree() || !objects[node].QuestionDocument {
		t.Errorf("the answer holds %+v, want a node at node that names a document and holds no tree", objects)
	}
	if isTree("trees", map[string]any{"type": "integer"}) {
		t.Error("an integer member named trees is a tree")
	}
}

// A read the document does not declare, at a status it does not declare, is no answer to walk.
func TestAnswerRefusesWhatTheDocumentDoesNotDeclare(t *testing.T) {
	t.Parallel()
	document, err := Read([]byte(synthetic))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	for _, read := range [][3]string{
		{"GET", "/api/v1/nothing", "200"},
		{"POST", "/api/v1/threads/{id}", "200"},
		{"GET", "/api/v1/threads/{id}", "404"},
	} {
		if _, err := document.Answer(read[0], read[1], read[2]); err == nil {
			t.Errorf("Answer(%s %s at %s) found an answer", read[0], read[1], read[2])
		}
	}
}

// syntheticClasses puts every object of the synthetic read that holds a tree in one class: the
// comments and asks name their documents and have cases, the parts of an ask are held by it, the
// excerpt is held by the node, and the note is a text of no record.
func syntheticClasses() Classes {
	cased := map[string]bool{}
	for _, path := range []string{"comment", "comment.ask", "replies[]", "replies[].ask", "page[]", "page.asks[]", "node"} {
		cased[path+" "+QuestionDocument] = true
	}
	for _, path := range []string{"comment", "replies[]"} {
		cased[path+" "+AskQuestionDocument] = true
	}
	parts := []Part{{Path: "excerpt", Holders: []string{"node"}}}
	for _, ask := range []string{"comment.ask", "replies[].ask", "page[]", "page.asks[]"} {
		parts = append(parts, Part{Path: ask + ".answer", Holders: []string{ask}}, Part{Path: ask + ".options[]", Holders: []string{ask}})
	}
	return Classes{
		Cased: func(_, path, member string) bool { return cased[path+" "+member] },
		Parts: parts,
		Own:   map[string]string{"Note.text_tree": "a note of no record", "Note.trees": "the note's trees"},
	}
}

// Each object that holds a tree is in exactly one class, each holder of a part names its document
// and is judged by a case, and each entry of the two lists matches an object; each way of breaking
// that is found, and nothing else.
func TestCheckFindsEachObjectOutsideTheClassesAndEachStaleEntry(t *testing.T) {
	t.Parallel()
	answers := map[string][]Object{"GET /api/v1/threads/{id}": readSynthetic(t)}
	if findings := syntheticClasses().Check(answers); len(findings) != 0 {
		t.Fatalf("the synthetic read's classes found %v", findings)
	}
	for _, row := range []struct {
		name   string
		change func(c *Classes, objects *[]Object)
		want   Problem
	}{
		{"a new object with a tree that names no document", func(_ *Classes, objects *[]Object) {
			*objects = append(*objects, Object{Path: "quote", Schema: "Quote", Trees: []string{"body_tree"}})
		}, InNoClass},
		{"an object that names its document and has no case", func(c *Classes, _ *[]Object) {
			cased := c.Cased
			c.Cased = func(route, path, member string) bool { return path != "replies[]" && cased(route, path, member) }
		}, NoCase},
		{"an object that names its quoted ask's document and has no case for it", func(c *Classes, _ *[]Object) {
			cased := c.Cased
			c.Cased = func(route, path, member string) bool {
				return (path != "comment" || member != AskQuestionDocument) && cased(route, path, member)
			}
		}, NoCase},
		{"a holder that names no document", func(_ *Classes, objects *[]Object) {
			for index := range *objects {
				if (*objects)[index].Path == "node" {
					(*objects)[index].QuestionDocument = false
				}
			}
		}, HolderNamesNoDocument},
		{"a holder no case judges", func(c *Classes, _ *[]Object) {
			cased := c.Cased
			c.Cased = func(route, path, member string) bool { return path != "node" && cased(route, path, member) }
		}, HolderNotCased},
		{"a holder the answer does not hold", func(c *Classes, _ *[]Object) {
			c.Parts[0].Holders = []string{"elsewhere"}
		}, NoHolder},
		{"a part that is also listed as a text of no record", func(c *Classes, _ *[]Object) {
			c.Parts = append(c.Parts, Part{Schema: "Note", Path: "notes{}"})
		}, InTwoClasses},
		{"a text of no record whose other tree is not named", func(c *Classes, _ *[]Object) {
			delete(c.Own, "Note.trees")
		}, InNoClass},
		{"a part that matches no object", func(c *Classes, _ *[]Object) {
			c.Parts = append(c.Parts, Part{Path: "gone[]", Holders: []string{""}})
		}, StalePart},
		{"a text of no record that matches no object", func(c *Classes, _ *[]Object) {
			c.Own["Gone.body_tree"] = "gone"
		}, StaleOwn},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			classes := syntheticClasses()
			objects := readSynthetic(t)
			row.change(&classes, &objects)
			findings := classes.Check(map[string][]Object{"GET /api/v1/threads/{id}": objects})
			if len(findings) == 0 || slices.ContainsFunc(findings, func(f Finding) bool { return f.Problem != row.want }) {
				t.Errorf("Check found %v, want problem %d alone", findings, row.want)
			}
		})
	}
}
