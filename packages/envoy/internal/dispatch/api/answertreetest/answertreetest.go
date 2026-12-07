// Package answertreetest reads an OpenAPI document of Dispatch's API and finds every object an
// answer of one of its operations can hold, at each status it declares a body for (a 200, a 409
// ID_AMBIGUOUS's candidates): where the answer holds it, in the notation of the text-read
// inventory of internal/dispatch/api (text_read_inventory_test.go), which of its members hold a
// display tree, and whether it names a text's document (question_document,
// ask_question_document). The coverage step of that package's TestEachTextReadNamesItsDocument
// reads the committed documents through it. It imports nothing of internal/dispatch/api, so it and
// its tests build without that package. It is an ordinary package rather than a _test.go file
// because Go cannot share test-only code across packages (see internal/ordertest).
package answertreetest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// The members that name the document a text's `#id`s resolve against: a text's own, and the one a
// comment.created event carries for the ask its reply quotes.
const (
	QuestionDocument    = "question_document"
	AskQuestionDocument = "ask_question_document"
)

// schemaRef is the prefix of every reference the documents hold: each names a schema of
// components.schemas.
const schemaRef = "#/components/schemas/"

// Document is one decoded OpenAPI document: its operations by path and the schemas it declares.
type Document struct {
	paths   map[string]any
	schemas map[string]any
}

// Read decodes an OpenAPI document.
func Read(raw []byte) (*Document, error) {
	var document struct {
		Paths      map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("decode the document: %w", err)
	}
	if len(document.Paths) == 0 {
		return nil, fmt.Errorf("the document holds no path")
	}
	return &Document{paths: document.Paths, schemas: document.Components.Schemas}, nil
}

// Object is one object an answer can hold.
type Object struct {
	// Path is where the answer holds the object, in the inventory's notation: one step per dot, a
	// step naming an object's member; "[]" after a step for each element of the array it names,
	// and "[]" alone for each element of an answer that is an array; "{}" after a step for each
	// value of the map it names. The empty path is the answer itself. An alternative of a oneOf or
	// an anyOf, and each arm of an allOf, stands at the path of the schema that holds it.
	Path string
	// Schema is the component schema the object was reached through, empty for one written in
	// place.
	Schema string
	// Trees are the members that hold a display tree, sorted: each whose name ends in `_tree` or
	// `_trees`, and an object member named `trees` (an event's, the trees of its payload's texts).
	Trees []string
	// QuestionDocument and AskQuestionDocument report whether it has that member.
	QuestionDocument, AskQuestionDocument bool
}

// HoldsTree reports whether the object has a member that holds a display tree.
func (o Object) HoldsTree() bool { return len(o.Trees) > 0 }

// names reports whether the object has member, QuestionDocument or AskQuestionDocument.
func (o Object) names(member string) bool {
	switch member {
	case QuestionDocument:
		return o.QuestionDocument
	case AskQuestionDocument:
		return o.AskQuestionDocument
	}
	return false
}

// Answer is every object the answer of the operation method path gives at status can hold, sorted
// by path and schema. The walk follows each $ref, each member of `properties`, `items`, the
// schema of `additionalProperties` and each arm of `allOf`, `oneOf` and `anyOf`, whose members
// it reads as the members of one object where they are an allOf's. It does not enter a schema
// that is already on the path it walks, so a recursive shape (a reply holding replies) is read
// once at each place it stands, and not again inside itself.
func (d *Document) Answer(method, path, status string) ([]Object, error) {
	responses, err := d.responses(method, path)
	if err != nil {
		return nil, err
	}
	response, ok := responses[status].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s %s declares no answer at status %s", method, path, status)
	}
	schema, ok := jsonSchema(response)
	if !ok {
		return nil, fmt.Errorf("%s %s declares no application/json answer at status %s", method, path, status)
	}
	return d.walk(schema, method, path, status)
}

// Answers is every answer the operation method path declares with an application/json body, by
// its status as the document keys it ("200", "409", "default"), each the objects Answer finds in
// it. A status that declares no such body, a 304 or a 204, has no entry: its answer holds no
// object. An answer whose objects hold no tree, an error's body, gives Classes.Check nothing to
// hold to a class.
func (d *Document) Answers(method, path string) (map[string][]Object, error) {
	responses, err := d.responses(method, path)
	if err != nil {
		return nil, err
	}
	answers := map[string][]Object{}
	for status, declared := range responses {
		response, _ := declared.(map[string]any)
		schema, ok := jsonSchema(response)
		if !ok {
			continue
		}
		if answers[status], err = d.walk(schema, method, path, status); err != nil {
			return nil, err
		}
	}
	return answers, nil
}

// walk is every object schema, the answer of the operation method path at status, can hold,
// sorted by path and schema.
func (d *Document) walk(schema any, method, path, status string) ([]Object, error) {
	w := walker{schemas: d.schemas, found: map[string]Object{}}
	w.walk(schema, "")
	if w.err != nil {
		return nil, fmt.Errorf("%s %s at status %s: %w", method, path, status, w.err)
	}
	objects := slices.Collect(maps.Values(w.found))
	slices.SortFunc(objects, func(a, b Object) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Schema, b.Schema),
			slices.Compare(a.Trees, b.Trees))
	})
	return objects, nil
}

// responses are the answers the operation method path declares, by status.
func (d *Document) responses(method, path string) (map[string]any, error) {
	item, ok := d.paths[path].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the document holds no path %s", path)
	}
	operation, ok := item[strings.ToLower(method)].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the document holds no operation %s %s", method, path)
	}
	responses, _ := operation["responses"].(map[string]any)
	return responses, nil
}

// jsonSchema is the schema of response's application/json body, and false where it declares none.
func jsonSchema(response map[string]any) (any, bool) {
	content, _ := response["content"].(map[string]any)
	media, ok := content["application/json"].(map[string]any)
	if !ok {
		return nil, false
	}
	return media["schema"], true
}

// walker walks one answer's schema.
type walker struct {
	schemas map[string]any
	// onPath are the component schemas entered on the way to the schema walked now.
	onPath []string
	// found is each object found, by path, schema and members.
	found map[string]Object
	err   error
}

// shape is a schema with its $refs followed and its allOf arms merged: the members of the object
// it describes, the schemas of its elements and map values, its alternatives, and the component
// schemas it entered.
type shape struct {
	name         string
	members      map[string]any
	elements     []any
	values       []any
	alternatives []any
	entered      []string
}

// walk records the object node describes at path, if it describes one, and walks what it holds.
func (w *walker) walk(node any, path string) {
	s := shape{members: map[string]any{}}
	w.flatten(node, &s)
	if w.err != nil {
		return
	}
	w.onPath = append(w.onPath, s.entered...)
	defer func() { w.onPath = w.onPath[:len(w.onPath)-len(s.entered)] }()
	names := slices.Sorted(maps.Keys(s.members))
	if len(s.members) > 0 {
		w.record(path, s, names)
	}
	for _, name := range names {
		w.walk(s.members[name], step(path, name))
	}
	for _, element := range s.elements {
		w.walk(element, path+"[]")
	}
	for _, value := range s.values {
		w.walk(value, path+"{}")
	}
	for _, alternative := range s.alternatives {
		w.walk(alternative, path)
	}
}

// flatten reads node into s: it follows a $ref to the schema it names, unless that schema is on
// the walked path or already entered for s, and merges each allOf arm into s.
func (w *walker) flatten(node any, s *shape) {
	schema, ok := node.(map[string]any)
	if !ok {
		// `true` or `false`, which describe no object.
		return
	}
	if ref, ok := schema["$ref"].(string); ok {
		name, ok := strings.CutPrefix(ref, schemaRef)
		if !ok {
			w.err = fmt.Errorf("a $ref names %s, which is no schema of components.schemas", ref)
			return
		}
		if slices.Contains(w.onPath, name) || slices.Contains(s.entered, name) {
			return
		}
		target, ok := w.schemas[name]
		if !ok {
			w.err = fmt.Errorf("a $ref names %s, which the document does not declare", ref)
			return
		}
		s.name = cmp.Or(s.name, name)
		s.entered = append(s.entered, name)
		w.flatten(target, s)
		return
	}
	if properties, ok := schema["properties"].(map[string]any); ok {
		maps.Copy(s.members, properties)
	}
	if items, ok := schema["items"]; ok {
		s.elements = append(s.elements, items)
	}
	if values, ok := schema["additionalProperties"].(map[string]any); ok {
		s.values = append(s.values, values)
	}
	for _, keyword := range []string{"oneOf", "anyOf"} {
		arms, _ := schema[keyword].([]any)
		s.alternatives = append(s.alternatives, arms...)
	}
	arms, _ := schema["allOf"].([]any)
	for _, arm := range arms {
		w.flatten(arm, s)
	}
}

// record adds the object s describes at path to what the walk found; names are its members,
// sorted.
func (w *walker) record(path string, s shape, names []string) {
	object := Object{Path: path, Schema: s.name}
	for _, name := range names {
		if isTree(name, s.members[name]) {
			object.Trees = append(object.Trees, name)
		}
	}
	_, object.QuestionDocument = s.members[QuestionDocument]
	_, object.AskQuestionDocument = s.members[AskQuestionDocument]
	key := strings.Join(append([]string{path, s.name}, names...), "\x00")
	w.found[key] = object
}

// isTree reports whether a member holds a display tree: a name ending in `_tree` (one text's
// tree) or `_trees` (a list or map of them), or `trees` holding an object, as an event's does.
func isTree(name string, member any) bool {
	if strings.HasSuffix(name, "_tree") || strings.HasSuffix(name, "_trees") {
		return true
	}
	if name != "trees" {
		return false
	}
	schema, _ := member.(map[string]any)
	switch declared := schema["type"].(type) {
	case string:
		return declared == "object"
	case []any:
		return slices.Contains(declared, any("object"))
	}
	return false
}

// step is path with one step into the member name.
func step(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}
