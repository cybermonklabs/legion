package agentloop

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// strictKeywords is every JSON Schema keyword a Final schema may carry: the keywords both
// providers' documented structured-output subsets enforce and this package's SDK sends on, and
// the two annotations that constrain nothing. Anything else is refused by name — minLength,
// maximum, multipleOf, pattern, minItems, uniqueItems, const, a keyword a later draft adds —
// because a constraint that does not reach the provider's grammar is a constraint the caller
// believes in and the model never sees. The SDK's Anthropic provider is the clearest case: it
// strips every one of those keywords out of the schema and writes it into the node's
// description, which is prose to the model and binds nothing.
//
//	https://platform.claude.com/docs/en/build-with-claude/structured-outputs#json-schema-limitations
//	https://developers.openai.com/api/docs/guides/structured-outputs#supported-schemas
var strictKeywords = []string{
	"$defs", "$ref", "additionalProperties", "definitions", "description", "enum", "format",
	"items", "properties", "required", "title", "type",
}

// strictUnions is every keyword that joins subschemas. A Final schema takes none of them:
// OpenAI's strict mode refuses allOf, not, if, then and else outright and refuses an anyOf at
// the root, Anthropic refuses allOf with $ref and counts every anyOf and every type array
// against a per-request cap of sixteen union parameters, and one Request.Final rides to
// whichever provider the request names.
var strictUnions = []string{"allOf", "anyOf", "else", "if", "not", "oneOf", "then"}

// strictTypes is every type a Final schema's node may be: the basic types, each on its own.
var strictTypes = []string{"array", "boolean", "integer", "null", "number", "object", "string"}

// strictFormats is every string format both providers enforce: Anthropic's list without uri,
// which OpenAI's does not carry.
var strictFormats = []string{
	"date", "date-time", "duration", "email", "hostname", "ipv4", "ipv6", "time", "uuid",
}

// strictFinal is Request.Final held to the structured-output subset both providers enforce,
// which is how a run finds out that a schema would ride to the model and bind nothing. The
// error names the JSON path of the node at fault and what is wrong with it, so the caller fixes
// the schema rather than the symptom; the caller of this function gives it its prefix.
func strictFinal(final json.RawMessage) error {
	var s strictSchema
	return s.walk(final)
}

// schemaNode is one node of a Final schema, read into a field for each keyword of
// strictKeywords and no other (TestTheSchemaNodeHasAFieldForEachKeyword), each of the type its
// keyword takes. A node reads itself (UnmarshalJSONFrom), and whatever keeps it from reading is
// its fault rather than an error that ends the read of the whole schema: the walk reports a
// node's fault when it comes to the node, at the path it came to the node by, as it reports every
// other fault of the node. members is the keywords the node writes, in name order.
type schemaNode struct {
	Defs                 map[string]*schemaNode `json:"$defs"`
	Ref                  *string                `json:"$ref"`
	AdditionalProperties *bool                  `json:"additionalProperties"`
	Definitions          map[string]*schemaNode `json:"definitions"`
	Description          string                 `json:"description"`
	Enum                 []jsontext.Value       `json:"enum"`
	Format               *string                `json:"format"`
	Items                *schemaNode            `json:"items"`
	Properties           map[string]*schemaNode `json:"properties"`
	Required             []string               `json:"required"`
	Title                string                 `json:"title"`
	Type                 schemaType             `json:"type"`

	members []string
	fault   error
}

// schemaFields is a schemaNode's fields without its read, which read decodes a node's members
// into.
type schemaFields schemaNode

// UnmarshalJSONFrom reads one node from dec, whatever JSON value it is, and keeps what keeps it
// from being a node of a Final schema as its fault (read), so the read of the schema goes on.
func (n *schemaNode) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	n.fault = n.read(raw)
	return nil
}

// read is raw read into n: a JSON object each member of which is a keyword of strictKeywords
// with a value of the type its field takes. A member that names no field is refused by
// encoding/json/v2, whose error names it (memberFault). Every object of the schema had its
// members put in name order before the read (walk), so the first member refused is the first in
// name order. Then the names of the members are kept, in that order, and a member that is null
// is refused, since it would read as the keyword left out.
func (n *schemaNode) read(raw jsontext.Value) error {
	if raw.Kind() != '{' {
		return errors.New("not a JSON object")
	}
	if err := jsonv2.Unmarshal(raw, (*schemaFields)(n), jsonv2.RejectUnknownMembers(true)); err != nil {
		return memberFault(err)
	}
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	for dec.PeekKind() == '"' {
		token, err := dec.ReadToken()
		if err != nil {
			return err
		}
		name := token.String()
		if dec.PeekKind() == 'n' {
			return fmt.Errorf("%s is null", name)
		}
		if err := dec.SkipValue(); err != nil {
			return err
		}
		n.members = append(n.members, name)
	}
	return nil
}

// memberFault is why a node's members did not read, in the words check gives a node's other
// faults: a member that names no keyword, by its name, or a union keyword in its own words, and a
// member whose value is of a kind its keyword does not take, at the place of that value within
// the node.
func memberFault(err error) error {
	var semantic *jsonv2.SemanticError
	if !errors.As(err, &semantic) {
		return err
	}
	if errors.Is(err, jsonv2.ErrUnknownName) {
		member := semantic.JSONPointer.LastToken()
		if slices.Contains(strictUnions, member) {
			return fmt.Errorf("an %s union (a node of a Final schema takes one type)", member)
		}
		return fmt.Errorf("unsupported keyword %q", member)
	}
	if semantic.GoType == nil {
		return err
	}
	var takes string
	switch semantic.GoType.Kind() {
	case reflect.Bool:
		takes = "a boolean"
	case reflect.Map:
		takes = "an object"
	case reflect.Slice:
		takes = "an array"
	case reflect.String:
		takes = "a string"
	default:
		return err
	}
	return fmt.Errorf("%s is not %s", strings.Join(slices.Collect(semantic.JSONPointer.Tokens()), "."), takes)
}

// schemaType is the type a node writes: kind is the kind of JSON value it is written as, 0 where
// the node writes none, and name is the type's name where it is written as a string, the one
// form a node of a Final schema takes. check refuses each other form by what it is, an array, a
// type union, among them.
type schemaType struct {
	kind jsontext.Kind
	name string
}

// UnmarshalJSONFrom reads a node's type from dec, whatever JSON value it is.
func (t *schemaType) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	t.kind = dec.PeekKind()
	if t.kind == '"' {
		return jsonv2.UnmarshalDecode(dec, &t.name)
	}
	return dec.SkipValue()
}

// strictSchema is one walk of a Final schema: its root, which a $ref points into; how far the
// walk has come with each node, keyed by the pointer a $ref names the node by (node); the
// definitions the walk came to, in the order it came to them, which it walks once it is done
// with the root unless a $ref walked them first (defs); and how many nodes the walk checked
// (node), each once however many $refs name it.
type strictSchema struct {
	root    schemaNode
	states  map[string]strictState
	queue   []strictDef
	checked int
}

// walk is strictFinal's walk of final. It reads final as encoding/json reads it, so a schema that
// is no JSON is refused in its words; puts every object's members in name order, which refuses an
// object that holds a name twice and a string that is not UTF-8; and reads the schema into its
// nodes. It starts at the root, then takes each definition it came to off the queue, in the order
// it came to them, until none is left (defs), and walks it unless a $ref walked it first. No node
// is in progress when one of those walks starts, so a definition is not inside the node whose
// $defs holds it.
func (s *strictSchema) walk(final json.RawMessage) error {
	var doc jsontext.Value
	if err := json.Unmarshal(final, &doc); err != nil {
		return err
	}
	if err := doc.Format(jsontext.ReorderRawObjects(true)); err != nil {
		return err
	}
	if err := jsonv2.Unmarshal(doc, &s.root); err != nil {
		return err
	}
	s.states = map[string]strictState{}
	if err := s.node(&s.root, "", "#"); err != nil {
		return err
	}
	for len(s.queue) > 0 {
		def := s.queue[0]
		s.queue = s.queue[1:]
		if err := s.node(def.node, def.path, def.pointer); err != nil {
			return err
		}
	}
	return nil
}

// strictState is how far the walk has come with one node: not come to it yet, in progress, which
// is every node on the way from where the walk started to where it is now, or done, which is a
// node whose checks passed, with those of every node it leads to.
type strictState int

const (
	strictUnseen strictState = iota
	strictInProgress
	strictDone
)

// strictDef is a definition the walk came to, which walk takes off its queue unless a $ref
// walked it first: the definition itself, the path an error names it by, and the pointer a $ref
// names it by.
type strictDef struct {
	node          *schemaNode
	path, pointer string
}

// node is one node walked. The walk goes from a node to each of its properties, to its items,
// and from a $ref to the node it names, depth first; a node's definitions are walked later
// (defs). pointer is where the node lies in the schema, as a $ref names it, "#" at the root,
// and the node's key: a node that is done holds wherever the walk comes to it again, so its
// checks run once however many $refs name it, and a node in progress that the walk comes to
// again ends a chain of properties, items and $refs that leads from the node back to itself.
// That is a recursive schema, which Anthropic does not serve, and the error names the path the
// walk came to the node by the second time and the pointer of the node. Each node whose checks
// run counts once in checked.
func (s *strictSchema) node(n *schemaNode, path, pointer string) error {
	switch s.states[pointer] {
	case strictDone:
		return nil
	case strictInProgress:
		return fmt.Errorf("%s: a recursive schema, which comes back to %q", at(path), pointer)
	}
	s.states[pointer] = strictInProgress
	s.checked++
	if err := s.check(n, path, pointer); err != nil {
		return err
	}
	s.states[pointer] = strictDone
	return nil
}

// check is one node's checks: that it read, which a null property or definition did not, its
// type, then what that type brings with it, each node inside it walked through node, so no part
// of a schema is left unread. The pointers of the nodes inside it are its own with their place
// after it.
func (s *strictSchema) check(n *schemaNode, path, pointer string) error {
	switch {
	case n == nil:
		return fmt.Errorf("%s: not a JSON object", at(path))
	case n.fault != nil:
		return fmt.Errorf("%s: %w", at(path), n.fault)
	}
	if n.Ref != nil {
		// The shape a schema generator writes when the type it reflects is named:
		// a root that is one $ref into $defs. Neither provider takes it.
		if path == "" {
			return fmt.Errorf("%s: the schema itself is a $ref, not an object", at(path))
		}
		return s.ref(n, path)
	}

	kind := ""
	switch n.Type.kind {
	case 0:
	case '"':
		kind = n.Type.name
		if !slices.Contains(strictTypes, kind) {
			return fmt.Errorf("%s: unsupported type %q", at(path), kind)
		}
	case '[':
		return fmt.Errorf("%s: a type union (type is an array)", at(path))
	default:
		return fmt.Errorf("%s: type is not a string", at(path))
	}
	if path == "" && kind != "object" {
		return fmt.Errorf("%s: the schema itself is not an object", at(path))
	}
	if kind == "" {
		return fmt.Errorf("%s: no type (a node of a Final schema takes one type)", at(path))
	}
	if err := scalar(n, path); err != nil {
		return err
	}

	if kind == "object" || n.Properties != nil || n.Required != nil || n.AdditionalProperties != nil {
		if err := s.object(n, path, pointer); err != nil {
			return err
		}
	}
	if kind == "array" || n.Items != nil {
		if err := s.array(n, path, pointer); err != nil {
			return err
		}
	}
	s.defs(n, path, pointer)
	return nil
}

// ref is a $ref node: it names a place in this schema and nothing else, and the walk goes on at
// what it names, at the path of the $ref and under the pointer of the place it names however
// the $ref writes it (resolve), so one node has one key.
func (s *strictSchema) ref(n *schemaNode, path string) error {
	for _, key := range n.members {
		if key != "$ref" && key != "description" && key != "title" {
			return fmt.Errorf("%s: a $ref that carries %q as well", at(path), key)
		}
	}
	target, place, err := s.resolve(*n.Ref, path)
	if err != nil {
		return err
	}
	return s.node(target, path, place)
}

// resolve is the node a pointer names, and the pointer of that place written again from its
// names as within writes the pointers of the nodes the walk comes to, so two ways of writing
// one place are one key. A pointer goes from a node to its items, or through $defs, definitions
// or properties to the node of one name there, and names no other place: an external $ref is a
// document neither provider loads, and a pointer that names nothing, or a place that is no node,
// is a schema that cannot be compiled at all. A node on the way that did not read is refused for
// its own fault, at its own place, as the walk refuses it when it comes to it.
func (s *strictSchema) resolve(pointer, path string) (*schemaNode, string, error) {
	if pointer == "#" {
		return &s.root, pointer, nil
	}
	if !strings.HasPrefix(pointer, "#/") {
		return nil, "", fmt.Errorf("%s: $ref %q points outside this schema", at(path), pointer)
	}
	refused := func(what string) (*schemaNode, string, error) {
		return nil, "", fmt.Errorf("%s: $ref %q names %s", at(path), pointer, what)
	}
	names := slices.Collect(jsontext.Pointer(strings.TrimPrefix(pointer, "#")).Tokens())
	node := &s.root
	// The name after $defs, definitions or properties is taken with it, in the same turn.
	for i := 0; i < len(names); i++ {
		switch {
		case node == nil:
			return refused("nothing in this schema")
		case node.fault != nil:
			return nil, "", fmt.Errorf("%s: %w", at(under("", names[:i]...)), node.fault)
		}
		var nodes map[string]*schemaNode
		switch names[i] {
		case "items":
			if node.Items == nil {
				return refused("nothing in this schema")
			}
			node = node.Items
			continue
		case "$defs":
			nodes = node.Defs
		case "definitions":
			nodes = node.Definitions
		case "properties":
			nodes = node.Properties
		default:
			return refused("no node of this schema")
		}
		if i++; i == len(names) {
			return refused("no node of this schema")
		}
		next, ok := nodes[names[i]]
		if !ok {
			return refused("nothing in this schema")
		}
		node = next
	}
	return node, within("#", names...), nil
}

// object is an object node: every object a provider generates holds the properties the schema
// names and no others, so additionalProperties is false and every property is required. A
// property left out of required is the defect this check exists for: the schema rides to the
// provider, the provider does not hold the model to it, and the reply is whatever the model
// writes.
func (s *strictSchema) object(n *schemaNode, path, pointer string) error {
	switch {
	case n.AdditionalProperties == nil:
		return fmt.Errorf("%s: no additionalProperties: false", at(path))
	case *n.AdditionalProperties:
		return fmt.Errorf("%s: additionalProperties is %v, want false", at(path), *n.AdditionalProperties)
	}
	required := map[string]bool{}
	for _, name := range n.Required {
		if _, ok := n.Properties[name]; !ok {
			return fmt.Errorf("%s: required names %q, which is no property of this object", at(path), name)
		}
		required[name] = true
	}
	names := slices.Sorted(maps.Keys(n.Properties))
	for _, name := range names {
		if !required[name] {
			return fmt.Errorf("%s: optional property (not in required)", at(under(path, "properties", name)))
		}
	}
	for _, name := range names {
		if err := s.node(n.Properties[name], under(path, "properties", name), within(pointer, "properties", name)); err != nil {
			return err
		}
	}
	return nil
}

// array is an array node: it says what its items are, since a provider constrains what it
// generates and can constrain no item it has no schema for. How many items there are is not a
// Final schema's to say: Anthropic enforces no array constraint but a minItems of 0 or 1, and
// the SDK takes minItems out of the schema before the call either way.
func (s *strictSchema) array(n *schemaNode, path, pointer string) error {
	if n.Items == nil {
		return fmt.Errorf("%s: an array with no items schema", at(path))
	}
	return s.node(n.Items, under(path, "items"), within(pointer, "items"))
}

// scalar is what a node says about the value itself: an enum of plain values, since neither
// provider takes an object or an array in one, each number within what a float64 holds, as a
// reader of JSON numbers into float64 reads it, and a format both providers know.
func scalar(n *schemaNode, path string) error {
	for _, value := range n.Enum {
		switch value.Kind() {
		case 'n', 'f', 't', '"':
		case '0':
			var number float64
			if err := jsonv2.Unmarshal(value, &number); err != nil {
				return fmt.Errorf("%s: enum holds %s, which no float64 holds", at(path), value)
			}
		default:
			return fmt.Errorf("%s: enum holds %s, which is no plain value", at(path), value)
		}
	}
	if n.Format != nil && !slices.Contains(strictFormats, *n.Format) {
		return fmt.Errorf("%s: unsupported format %s", at(path), *n.Format)
	}
	return nil
}

// defs is the node's own definitions put in the walk's queue, each with the path an error names
// it by and the pointer a $ref names it by, the node's own with the keyword and the definition's
// name after it. Once the walk that came to them is over, walk takes each of them that a
// $ref did not walk first, so a definition the schema never uses is held to the same subset, and
// a definition that names the node holding it is no recursive schema unless that node leads back
// to the definition.
func (s *strictSchema) defs(n *schemaNode, path, pointer string) {
	for _, held := range []struct {
		keyword string
		defs    map[string]*schemaNode
	}{{"$defs", n.Defs}, {"definitions", n.Definitions}} {
		for _, name := range slices.Sorted(maps.Keys(held.defs)) {
			s.queue = append(s.queue, strictDef{
				node:    held.defs[name],
				path:    under(path, held.keyword, name),
				pointer: within(pointer, held.keyword, name),
			})
		}
	}
}

// under is the path of a node inside path, which is empty at the schema's root.
func under(path string, segments ...string) string {
	if path != "" {
		segments = append([]string{path}, segments...)
	}
	return strings.Join(segments, ".")
}

// within is the pointer of a node inside the node at pointer: pointer with each name after it,
// escaped as RFC 6901 escapes a name.
func within(pointer string, names ...string) string {
	p := jsontext.Pointer(pointer)
	for _, name := range names {
		p = p.AppendToken(name)
	}
	return string(p)
}

// at is a path as an error names it.
func at(path string) string {
	if path == "" {
		return "the root"
	}
	return path
}
