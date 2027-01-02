package answertreetest

import (
	"maps"
	"reflect"
	"slices"
	"testing"
)

const synthetic = `{
  "openapi": "3.1.0",
  "paths": {
    "/api/v1/threads/{id}": {
      "get": {
        "responses": {
          "200": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Thread"}}}},
          "304": {"description": "Not Modified"},
          "409": {"content": {"application/json": {"schema": {"anyOf": [
            {"$ref": "#/components/schemas/AmbiguousIDError"}, {"$ref": "#/components/schemas/Error"}
          ]}}}},
          "default": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Error"}}}}
        }
      }
    },
    "/api/v2/me/answers": {"get": {"responses": {"200": {"content": {"application/json": {"schema": {
      "type": "object", "properties": {"items": {"type": "array", "items": {"$ref": "#/components/schemas/AnswerRow"}}}
    }}}}}}},
    "/api/v2/me/quotes": {"get": {"responses": {"200": {"content": {"application/json": {"schema": {
      "type": "object", "properties": {"items": {"type": "array", "items": {"$ref": "#/components/schemas/QuoteRow"}}}
    }}}}}}},
    "/api/v2/me/marks": {"get": {"responses": {"200": {"content": {"application/json": {"schema": {
      "type": "object", "properties": {"items": {"type": "array", "items": {"$ref": "#/components/schemas/MarkRow"}}}
    }}}}}}},
    "/api/v2/me/approvals": {"get": {"responses": {"200": {"content": {"application/json": {"schema": {
      "type": "object", "properties": {"items": {"type": "array", "items": {"$ref": "#/components/schemas/ApprovalRow"}}}
    }}}}}}},
    "/api/v2/problem-threads/{id}": {
      "get": {
        "responses": {
          "409": {"content": {"application/problem+json": {"schema": {"anyOf": [
            {"$ref": "#/components/schemas/AmbiguousIDError"}, {"$ref": "#/components/schemas/Error"}
          ]}}}}
        }
      }
    },
    "/api/v2/both-threads/{id}": {
      "get": {
        "responses": {
          "409": {"content": {
            "application/json": {"schema": {"anyOf": [
              {"$ref": "#/components/schemas/LegacyConflict"}, {"$ref": "#/components/schemas/Error"}
            ]}},
            "application/problem+json": {"schema": {"anyOf": [
              {"$ref": "#/components/schemas/ProblemConflict"}, {"$ref": "#/components/schemas/Error"}
            ]}}
          }}
        }
      }
    },
    "/api/v2/typed-trees/{id}": {
      "get": {
        "responses": {
          "409": {"content": {
            "application/json": {"schema": {"type": "object", "properties": {"trees": {"type": "object"}}}},
            "application/problem+json": {"schema": {"type": "object", "properties": {"trees": {"type": "array"}}}}
          }}
        }
      }
    }
  },
  "components": {
    "schemas": {
      "Tree": {"type": "object", "properties": {"type": {"type": "string"}}},
      "Error": {"type": "object", "properties": {"error": {"type": "string"}}},
      "AmbiguousIDError": {
        "type": "object",
        "properties": {
          "error": {"type": "string"},
          "candidates": {"type": ["array", "null"], "items": {"$ref": "#/components/schemas/Candidate"}}
        }
      },
      "LegacyConflict": {
        "type": "object",
        "properties": {
          "legacy_candidates": {"type": "array", "items": {"$ref": "#/components/schemas/LegacyCandidate"}}
        }
      },
      "ProblemConflict": {
        "type": "object",
        "properties": {
          "problem_candidates": {"type": "array", "items": {"$ref": "#/components/schemas/ProblemCandidate"}}
        }
      },
      "LegacyCandidate": {
        "type": "object",
        "properties": {
          "legacy_tree": {"$ref": "#/components/schemas/Tree"},
          "question_document": {"type": ["string", "null"]}
        }
      },
      "ProblemCandidate": {
        "type": "object",
        "properties": {
          "problem_tree": {"$ref": "#/components/schemas/Tree"},
          "ask_question_document": {"type": ["string", "null"]}
        }
      },
      "Candidate": {
        "type": "object",
        "properties": {
          "kind": {"type": "string"},
          "id": {"type": "string"},
          "first_line_tree": {"$ref": "#/components/schemas/Tree"},
          "question_document": {"type": ["string", "null"]}
        }
      },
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
      },
      "AnswerRow": {
        "type": "object",
        "properties": {"kind": {"type": "string", "enum": ["answer", "reply"]}},
        "required": ["kind"],
        "oneOf": [
          {"allOf": [{"$ref": "#/components/schemas/AnswerRowAnswer"}, {"type": "object", "properties": {"kind": {"enum": ["answer"]}}}]},
          {"allOf": [{"$ref": "#/components/schemas/AnswerRowReply"}, {"type": "object", "properties": {"kind": {"enum": ["reply"]}}}]}
        ]
      },
      "AnswerRowAnswer": {
        "type": "object",
        "properties": {
          "kind": {"type": "string"},
          "question_tree": {"$ref": "#/components/schemas/Tree"},
          "question_document": {"type": ["string", "null"]},
          "answer": {"$ref": "#/components/schemas/AskAnswer"}
        }
      },
      "AnswerRowReply": {
        "type": "object",
        "properties": {
          "kind": {"type": "string"},
          "body_tree": {"$ref": "#/components/schemas/Tree"},
          "question_document": {"type": ["string", "null"]},
          "answer": {"$ref": "#/components/schemas/AskAnswer"}
        }
      },
      "AskAnswer": {"type": "object", "properties": {"text_tree": {"$ref": "#/components/schemas/Tree"}}},
      "QuoteRow": {
        "type": "object",
        "properties": {"kind": {"type": "string", "enum": ["answer", "quote"]}},
        "oneOf": [{"$ref": "#/components/schemas/AnswerRowAnswer"}, {"$ref": "#/components/schemas/QuoteRowQuote"}]
      },
      "QuoteRowQuote": {
        "type": "object",
        "properties": {"kind": {"type": "string"}, "answer": {"$ref": "#/components/schemas/AskAnswer"}}
      },
      "MarkRow": {
        "type": "object",
        "properties": {"kind": {"type": "string", "enum": ["ask", "reply"]}, "question_document": {"type": ["string", "null"]}},
        "oneOf": [{"$ref": "#/components/schemas/MarkRowAsk"}, {"$ref": "#/components/schemas/MarkRowReply"}]
      },
      "MarkRowAsk": {
        "type": "object",
        "properties": {"kind": {"type": "string"}, "question_tree": {"$ref": "#/components/schemas/Tree"}}
      },
      "MarkRowReply": {
        "type": "object",
        "properties": {"kind": {"type": "string"}, "body_tree": {"$ref": "#/components/schemas/Tree"}}
      },
      "ApprovalRow": {
        "type": "object",
        "properties": {
          "question_tree": {"$ref": "#/components/schemas/Tree"},
          "body_tree": {"$ref": "#/components/schemas/Tree"},
          "question_document": {"type": ["string", "null"]}
        },
        "anyOf": [{"required": ["question_tree"]}, {"required": ["body_tree"]}]
      }
    }
  }
}`

const syntheticRoute = "GET /api/v1/threads/{id}"

func syntheticDocument(t *testing.T) *Document {
	t.Helper()
	document, err := Read([]byte(synthetic))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return document
}

func readSynthetic(t *testing.T) []Object {
	t.Helper()
	return syntheticAnswers(t)[syntheticRoute+" 200"]
}

func syntheticAnswers(t *testing.T) map[string][]Object {
	t.Helper()
	return syntheticAnswersOf(t, "/api/v1/threads/{id}")
}

func syntheticAnswersOf(t *testing.T, path string) map[string][]Object {
	t.Helper()
	answers, err := syntheticDocument(t).Answers("GET", path)
	if err != nil {
		t.Fatalf("Answers: %v", err)
	}
	named := map[string][]Object{}
	for status, objects := range answers {
		named["GET "+path+" "+status] = objects
	}
	return named
}

func syntheticItems(t *testing.T, path string) []Object {
	t.Helper()
	var items []Object
	for _, object := range syntheticAnswersOf(t, path)["GET "+path+" 200"] {
		if object.Path == "items[]" {
			items = append(items, object)
		}
	}
	return items
}

// The walk finds each object that holds a display tree where the answer holds it, in the
// inventory's notation, through every kind of schema, with its tree members and the document
// members it has, and it enters a recursive shape once at each place: the comment's replies are
// walked where the thread holds them and not again inside a comment.
func TestAnswersFindEachObjectThatHoldsATreeWhereTheAnswerHoldsIt(t *testing.T) {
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
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the walk found\n%+v\nwant\n%+v", got, want)
	}
}

// An object that holds no tree is still found, so a part's holder can be looked up where it holds
// none; a member named trees that holds no object is no tree.
func TestAnswersFindAnObjectThatHoldsNoTree(t *testing.T) {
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

// Answers walks every answer the read declares with a body, each by its status: the 200, the 409
// whose anyOf holds an ambiguous id's candidates beside the error, and the default error. The 304,
// which declares no body, holds nothing to walk, and a status the read does not declare (a 404) has
// no entry; a read the document does not declare, at a path it does not hold or by a method the
// path does not declare, is refused.
func TestAnswersWalksEachDeclaredAnswerThatHasABody(t *testing.T) {
	t.Parallel()
	document := syntheticDocument(t)
	answers, err := document.Answers("GET", "/api/v1/threads/{id}")
	if err != nil {
		t.Fatalf("Answers: %v", err)
	}
	if statuses := slices.Sorted(maps.Keys(answers)); !slices.Equal(statuses, []string{"200", "409", "default"}) {
		t.Fatalf("Answers walked the statuses %v, want 200, 409 and default", statuses)
	}
	for status, want := range map[string][]Object{
		"409": {
			{Path: "", Schema: "AmbiguousIDError"},
			{Path: "", Schema: "Error"},
			{Path: "candidates[]", Schema: "Candidate", Trees: []string{"first_line_tree"}, QuestionDocument: true},
			{Path: "candidates[].first_line_tree", Schema: "Tree"},
		},
		"default": {{Path: "", Schema: "Error"}},
	} {
		if !reflect.DeepEqual(answers[status], want) {
			t.Errorf("the %s answer holds\n%+v\nwant\n%+v", status, answers[status], want)
		}
	}
	for _, read := range [][2]string{{"GET", "/api/v1/nothing"}, {"POST", "/api/v1/threads/{id}"}} {
		if _, err := document.Answers(read[0], read[1]); err == nil {
			t.Errorf("Answers(%s %s) found answers", read[0], read[1])
		}
	}
}

// The walk records each arm of a union whose top level declares members, as one keyed by kind
// does, at the union's path under the arm's schema name, with the union's members beside the
// arm's own: here the union names the document and its arms hold the trees. The top level is no
// object of its own.
func TestAnswersMergeAUnionsMembersIntoEachArm(t *testing.T) {
	t.Parallel()
	want := []Object{
		{Path: "items[]", Schema: "MarkRowAsk", Trees: []string{"question_tree"}, QuestionDocument: true},
		{Path: "items[]", Schema: "MarkRowReply", Trees: []string{"body_tree"}, QuestionDocument: true},
	}
	if got := syntheticItems(t, "/api/v2/me/marks"); !reflect.DeepEqual(got, want) {
		t.Errorf("the walk found at items[]\n%+v\nwant\n%+v", got, want)
	}
}

// An arm that only constrains the union's members, as a list of the members it requires does, has
// no schema of its own, so its object is recorded under the union's name.
func TestAnswersNameAnArmThatOnlyConstrainsTheUnionByTheUnion(t *testing.T) {
	t.Parallel()
	want := []Object{
		{Path: "items[]", Schema: "ApprovalRow", Trees: []string{"body_tree", "question_tree"}, QuestionDocument: true},
	}
	if got := syntheticItems(t, "/api/v2/me/approvals"); !reflect.DeepEqual(got, want) {
		t.Errorf("the walk found at items[]\n%+v\nwant\n%+v", got, want)
	}
}

func TestAnswersWalksProblemOnly409AndBothMedia(t *testing.T) {
	t.Parallel()
	document := syntheticDocument(t)
	for _, row := range []struct {
		name string
		path string
		want []Object
	}{
		{
			name: "problem only",
			path: "/api/v2/problem-threads/{id}",
			want: []Object{
				{Path: "", Schema: "AmbiguousIDError"},
				{Path: "", Schema: "Error"},
				{Path: "candidates[]", Schema: "Candidate", Trees: []string{"first_line_tree"}, QuestionDocument: true},
				{Path: "candidates[].first_line_tree", Schema: "Tree"},
			},
		},
		{
			name: "both media",
			path: "/api/v2/both-threads/{id}",
			want: []Object{
				{Path: "", Schema: "Error"},
				{Path: "", Schema: "LegacyConflict"},
				{Path: "", Schema: "ProblemConflict"},
				{Path: "legacy_candidates[]", Schema: "LegacyCandidate", Trees: []string{"legacy_tree"}, QuestionDocument: true},
				{Path: "legacy_candidates[].legacy_tree", Schema: "Tree"},
				{Path: "problem_candidates[]", Schema: "ProblemCandidate", Trees: []string{"problem_tree"}, AskQuestionDocument: true},
				{Path: "problem_candidates[].problem_tree", Schema: "Tree"},
			},
		},
		{
			name: "both media with a differently typed trees member",
			path: "/api/v2/typed-trees/{id}",
			want: []Object{
				{Path: "", Schema: ""},
				{Path: "", Schema: "", Trees: []string{"trees"}},
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			answers, err := document.Answers("GET", row.path)
			if err != nil {
				t.Fatalf("Answers: %v", err)
			}
			if statuses := slices.Sorted(maps.Keys(answers)); !slices.Equal(statuses, []string{"409"}) {
				t.Fatalf("Answers walked the statuses %v, want 409 alone", statuses)
			}
			if !reflect.DeepEqual(answers["409"], row.want) {
				t.Errorf("the 409 answer holds\n%+v\nwant\n%+v", answers["409"], row.want)
			}
		})
	}
}

func syntheticClasses() Classes {
	cases := map[Case]bool{}
	for _, path := range []string{"comment", "comment.ask", "replies[]", "replies[].ask", "page[]", "page.asks[]", "node"} {
		cases[Case{Answer: syntheticRoute + " 200", Path: path, Member: QuestionDocument}] = true
	}
	for _, path := range []string{"comment", "replies[]"} {
		cases[Case{Answer: syntheticRoute + " 200", Path: path, Member: AskQuestionDocument}] = true
	}
	cases[Case{Answer: syntheticRoute + " 409", Path: "candidates[]", Member: QuestionDocument}] = true
	parts := []Part{{Path: "excerpt", Holders: []string{"node"}}}
	for _, ask := range []string{"comment.ask", "replies[].ask", "page[]", "page.asks[]"} {
		parts = append(parts, Part{Path: ask + ".answer", Holders: []string{ask}}, Part{Path: ask + ".options[]", Holders: []string{ask}})
	}
	return Classes{
		Cases: cases,
		Parts: parts,
		Own:   map[string]string{"Note.text_tree": "a note of no record", "Note.trees": "the note's trees"},
	}
}

func TestPartsWithTheSamePathCanUseDifferentAnswerHolders(t *testing.T) {
	t.Parallel()
	const inbox = "GET /api/v2/me/inbox 200"
	const search = "GET /api/v2/search-results 200"
	const ask = "items[].ask"
	const hit = "items[]"
	part := Object{Schema: "AskAnswerWithTrees", Path: ask + ".answer", Trees: []string{"text_tree"}}
	answers := map[string][]Object{
		inbox:  {{Path: ask, Trees: []string{"question_tree"}, QuestionDocument: true}, part},
		search: {{Path: hit, Trees: []string{"body_tree"}, QuestionDocument: true}, part},
	}
	c := Classes{
		Cases: map[Case]bool{
			{Answer: inbox, Path: ask, Member: QuestionDocument}:  true,
			{Answer: search, Path: hit, Member: QuestionDocument}: true,
		},
		Parts: []Part{
			{Answer: inbox, Schema: part.Schema, Path: part.Path, Holders: []string{ask}},
			{Answer: search, Schema: part.Schema, Path: part.Path, Holders: []string{hit}},
		},
	}
	if findings := c.Check(answers); len(findings) != 0 {
		t.Fatalf("the same part in two answers must use each answer's holder: %v", findings)
	}
	c.Parts[0].Answer = ""
	if findings := c.Check(answers); len(findings) == 0 {
		t.Fatal("a shared part without the answer qualifier let the Inbox holder match Search")
	}
}

// Each object that holds a tree, in each answer, is in exactly one class; each holder of a part
// names its document and is judged by a case; each entry of the two lists matches an object; and
// each case names an object of its answer that has its member. Each way of breaking that is found,
// and nothing else: among them the candidates of a 409 that no case judges, a case keyed by an
// answer that holds no such object (a 409 form's case read against the 200), a 409 answer that
// gains a tree in no class, and a 409 declared as the error alone, whose case then names nothing.
func TestCheckFindsEachObjectOutsideTheClassesAndEachStaleEntry(t *testing.T) {
	t.Parallel()
	ok, conflict := syntheticRoute+" 200", syntheticRoute+" 409"
	if findings := syntheticClasses().Check(syntheticAnswers(t)); len(findings) != 0 {
		t.Fatalf("the synthetic read's classes found %v", findings)
	}
	for _, row := range []struct {
		name   string
		change func(c *Classes, answers map[string][]Object)
		want   []Problem
	}{
		{"a new object with a tree that names no document", func(_ *Classes, answers map[string][]Object) {
			answers[ok] = append(answers[ok], Object{Path: "quote", Schema: "Quote", Trees: []string{"body_tree"}})
		}, []Problem{InNoClass}},
		{"an object that names its document and has no case", func(c *Classes, _ map[string][]Object) {
			delete(c.Cases, Case{Answer: ok, Path: "replies[]", Member: QuestionDocument})
		}, []Problem{NoCase}},
		{"an object that names its quoted ask's document and has no case for it", func(c *Classes, _ map[string][]Object) {
			delete(c.Cases, Case{Answer: ok, Path: "comment", Member: AskQuestionDocument})
		}, []Problem{NoCase}},
		{"the candidates of a 409 that no case judges", func(c *Classes, _ map[string][]Object) {
			delete(c.Cases, Case{Answer: conflict, Path: "candidates[]", Member: QuestionDocument})
		}, []Problem{NoCase}},
		{"a holder that names no document, whose case then names nothing", func(_ *Classes, answers map[string][]Object) {
			for index := range answers[ok] {
				if answers[ok][index].Path == "node" {
					answers[ok][index].QuestionDocument = false
				}
			}
		}, []Problem{HolderNamesNoDocument, StaleCase}},
		{"a holder no case judges", func(c *Classes, _ map[string][]Object) {
			delete(c.Cases, Case{Answer: ok, Path: "node", Member: QuestionDocument})
		}, []Problem{HolderNotCased}},
		{"a holder the answer does not hold", func(c *Classes, _ map[string][]Object) {
			c.Parts[0].Holders = []string{"elsewhere"}
		}, []Problem{NoHolder}},
		{"a part that is also listed as a text of no record", func(c *Classes, _ map[string][]Object) {
			c.Parts = append(c.Parts, Part{Schema: "Note", Path: "notes{}"})
		}, []Problem{InTwoClasses}},
		{"a text of no record whose other tree is not named", func(c *Classes, _ map[string][]Object) {
			delete(c.Own, "Note.trees")
		}, []Problem{InNoClass}},
		{"a part that matches no object", func(c *Classes, _ map[string][]Object) {
			c.Parts = append(c.Parts, Part{Path: "gone[]", Holders: []string{""}})
		}, []Problem{StalePart}},
		{"a text of no record that matches no object", func(c *Classes, _ map[string][]Object) {
			c.Own["Gone.body_tree"] = "gone"
		}, []Problem{StaleOwn}},
		{"a case keyed by an answer that holds no object at its path", func(c *Classes, _ map[string][]Object) {
			c.Cases[Case{Answer: ok, Path: "candidates[]", Member: QuestionDocument}] = true
		}, []Problem{StaleCase}},
		{"a case whose object does not have its member", func(c *Classes, _ map[string][]Object) {
			c.Cases[Case{Answer: ok, Path: "excerpt", Member: QuestionDocument}] = true
		}, []Problem{StaleCase}},
		{"a case of an answer that is not walked", func(c *Classes, _ map[string][]Object) {
			c.Cases[Case{Answer: syntheticRoute + " 404", Path: "candidates[]", Member: QuestionDocument}] = true
		}, []Problem{StaleCase}},
		{"a tree in a 409 answer that is in no class", func(_ *Classes, answers map[string][]Object) {
			answers[conflict] = append(answers[conflict], Object{Path: "candidates[].note", Schema: "CandidateNote",
				Trees: []string{"note_tree"}})
		}, []Problem{InNoClass}},
		{"a 409 declared as the error alone", func(_ *Classes, answers map[string][]Object) {
			answers[conflict] = []Object{{Path: "", Schema: "Error"}}
		}, []Problem{StaleCase}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			classes := syntheticClasses()
			answers := syntheticAnswers(t)
			row.change(&classes, answers)
			findings := classes.Check(answers)
			var problems []Problem
			for _, finding := range findings {
				problems = append(problems, finding.Problem)
			}
			slices.Sort(problems)
			problems = slices.Compact(problems)
			if !slices.Equal(problems, row.want) {
				t.Errorf("Check found %v, want the problems %v alone", findings, row.want)
			}
		})
	}
}

func unionClasses(answer string) Classes {
	return Classes{
		Cases: map[Case]bool{{Answer: answer, Path: "items[]", Member: QuestionDocument}: true},
		Parts: []Part{{Answer: answer, Schema: "AskAnswer", Path: "items[].answer", Holders: []string{"items[]"}}},
	}
}

// A part whose holder is a union keyed by kind, as an item of GET /api/v2/me/answers is, is held to
// the union's arms, each of which names the document. The union's top level, which holds only the
// key, is no holder of its own, so Check finds nothing.
func TestCheckHoldsAPartToEachArmOfTheUnionThatHoldsIt(t *testing.T) {
	t.Parallel()
	const path = "/api/v2/me/answers"
	if findings := unionClasses("GET " + path + " 200").Check(syntheticAnswersOf(t, path)); len(findings) != 0 {
		t.Errorf("Check found %v, want nothing", findings)
	}
}

// An arm of a holder's union that names no document, in its own members or in the union's, is
// found, though another arm of the union names it.
func TestCheckFindsAUnionArmThatHoldsAPartAndNamesNoDocument(t *testing.T) {
	t.Parallel()
	const path = "/api/v2/me/quotes"
	findings := unionClasses("GET " + path + " 200").Check(syntheticAnswersOf(t, path))
	var problems []Problem
	for _, finding := range findings {
		problems = append(problems, finding.Problem)
	}
	if !slices.Equal(problems, []Problem{HolderNamesNoDocument}) {
		t.Errorf("Check found %v, want HolderNamesNoDocument alone", findings)
	}
}
