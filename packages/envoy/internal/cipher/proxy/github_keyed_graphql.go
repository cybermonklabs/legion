// packages/envoy/internal/cipher/proxy/github_keyed_graphql.go
// The marker class of a GraphQL mutation (github_keyed_class.go): where the mutation's input holds
// its text and its subject, how each attempt's text is ended with its marker, and which part of
// the answer the mutation asked for is the object it made, so that an answer can be rebuilt from
// that object once a claimer has found it (github_keyed_look.go).
package proxy

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"unicode/utf8"
)

// graphqlMarkerSpec is one marker-class mutation: the path of the object it makes inside its
// payload, that object's type, and the searches a claimer reads its subject's newest objects with,
// the first whose input member the mutation's input holds being the one used.
type graphqlMarkerSpec struct {
	path     []string
	object   string
	searches []graphqlSearch
}

// graphqlSearch reads the newest objects of one subject, a page of keyedPage at a time back from a
// cursor: input is the member of the mutation's input that names the subject, query the document
// (variables $id, $page and $before), and conn the connection the page is read from: the subject's
// own, or, for via, that of the object the subject's via field holds (a review's pull request).
// Each node of the page is an object whose id and body it holds, or, for nested, a node whose
// nested connection holds such objects, its last 20, with their page info and creation times, or,
// for firstComment, a review thread whose text is its first comment's.
type graphqlSearch struct {
	input        string
	query        string
	via          string
	conn         string
	nested       string
	firstComment bool
}

// graphqlSearchQuery is the search document whose subject fragment is fragment, its %s each the
// page's selection: the page's cursor and nodes.
func graphqlSearchQuery(fragment, nodes string) string {
	page := "pageInfo { hasPreviousPage startCursor } " + nodes
	return "query($id: ID!, $page: Int!, $before: String) { node(id: $id) { " + strings.ReplaceAll(fragment, "%s", page) + " } }"
}

// graphqlInput is where a marker-class mutation's input holds its text and its subject: the input
// variable and its value, where the input is a variable ($input), or the text's string token or
// variable, where the input is an object written in the document; the text; the subject's node id
// and the search it chose; and the input's clientMutationId as JSON, which the payload echoes.
type graphqlInput struct {
	variable         string
	object           map[string]json.RawMessage
	textToken        int
	textVariable     string
	text             string
	subject          string
	search           graphqlSearch
	clientMutationID json.RawMessage
}

// graphqlPayload is what of a marker-class mutation's payload the mutation selected, which a
// claimer rebuilds: the keys its clientMutationId is answered under, the keys of the path to the
// object made, and that object's selection set as the document wrote it.
type graphqlPayload struct {
	clientMutationID []string
	path             []string
	selection        string
}

// variables is the request's variables, by name; none where it sent none.
func (g *graphqlWrite) variables() map[string]json.RawMessage {
	var variables map[string]json.RawMessage
	if raw, ok := g.members["variables"]; ok {
		_ = json.Unmarshal(raw, &variables)
	}
	return variables
}

// markable reads g's one field as spec's mutation: its input's text and subject, and its payload's
// object. It answers false, and the write is unmarked, where the input is neither a variable nor
// an object the document writes, where it names no subject a search of spec reads, where an
// object input writes its text as neither a string nor a variable, where the text is empty or
// absent (as restMarker leaves it), where the marker would take the text past GitHub's bound, and
// where the payload selects anything but clientMutationId and the path to the object, so an answer
// in the shape it asked for could not be rebuilt.
func (g *graphqlWrite) markable(spec *graphqlMarkerSpec) bool {
	field := g.fields[0]
	value, ok := field.arg("input")
	if !ok {
		return false
	}
	variables := g.variables()
	in := graphqlInput{textToken: -1}
	member := map[string]json.RawMessage{}
	switch value.kind {
	case '$':
		raw, ok := variables[value.name]
		if !ok || json.Unmarshal(raw, &in.object) != nil || in.object == nil {
			return false
		}
		in.variable, member = value.name, in.object
		if raw, ok := in.object["body"]; ok && strings.TrimSpace(string(raw)) != "null" {
			if json.Unmarshal(raw, &in.text) != nil {
				return false
			}
		}
	case 'o':
		hasText := false
		for _, f := range value.fields {
			raw, ok := literalJSON(f.value, variables)
			if !ok {
				continue
			}
			member[f.name] = raw
			if f.name != "body" {
				continue
			}
			switch f.value.kind {
			case 's':
				in.text, in.textToken, hasText = f.value.str, f.value.token, true
			case '$':
				if json.Unmarshal(raw, &in.text) == nil {
					in.textVariable, hasText = f.value.name, true
				}
			}
		}
		if !hasText {
			return false
		}
	default:
		return false
	}
	for _, search := range spec.searches {
		var subject string
		if raw, ok := member[search.input]; ok && json.Unmarshal(raw, &subject) == nil && subject != "" {
			in.subject, in.search = subject, search
			break
		}
	}
	if in.subject == "" || in.text == "" || utf8.RuneCountInString(in.text)+writeMarkerRunes > githubCommentRunes {
		return false
	}
	in.clientMutationID = member["clientMutationId"]
	payload, ok := rebuildablePayload(g.document, field.selection, spec.path)
	if !ok {
		return false
	}
	g.spec, g.input, g.payload = spec, in, payload
	return true
}

// literalJSON is a value written in the document as JSON, for a string or a variable, and false
// for any other value, which nothing here reads.
func literalJSON(value graphqlValue, variables map[string]json.RawMessage) (json.RawMessage, bool) {
	switch value.kind {
	case 's':
		raw, err := json.Marshal(value.str)
		return raw, err == nil
	case '$':
		raw, ok := variables[value.name]
		return raw, ok
	}
	return nil, false
}

// rebuildablePayload reads a marker-class mutation's payload selection as one a claimer can answer
// in the shape it asked for: at its top, clientMutationId and the first part of path, each under
// any alias and nothing else; below, each part of path the one field of the part above; and the
// object, at the end of path, a selection set holding no fragment. A payload that selects
// clientMutationId alone is one too, with no object to read.
func rebuildablePayload(document *graphqlDocument, payload *graphqlSelection, path []string) (graphqlPayload, bool) {
	if payload == nil || payload.spread {
		return graphqlPayload{}, false
	}
	var p graphqlPayload
	var object *graphqlSelection
	for _, field := range payload.fields {
		switch {
		case field.name == "clientMutationId" && field.selection == nil:
			p.clientMutationID = append(p.clientMutationID, field.key())
		case field.name == path[0] && object == nil:
			p.path = append(p.path, field.key())
			object = field.selection
		default:
			return graphqlPayload{}, false
		}
	}
	if len(p.path) == 0 {
		// The payload selects clientMutationId alone, as gh's own review does: nothing of the
		// object made is read to rebuild it.
		return p, len(p.clientMutationID) > 0
	}
	for _, part := range path[1:] {
		if object == nil || object.spread || len(object.fields) != 1 || object.fields[0].name != part {
			return graphqlPayload{}, false
		}
		p.path = append(p.path, object.fields[0].key())
		object = object.fields[0].selection
	}
	if object == nil || holdsSpread(object) {
		return graphqlPayload{}, false
	}
	p.selection = document.graphql.document[object.start:object.end]
	return p, true
}

// holdsSpread says whether s or any selection under it holds a fragment.
func holdsSpread(s *graphqlSelection) bool {
	if s.spread {
		return true
	}
	for _, field := range s.fields {
		if field.selection != nil && holdsSpread(field.selection) {
			return true
		}
	}
	return false
}

// mark is the request attempt sends: the caller's, its text ended with attempt's marker where the
// input holds it - in the input variable's body, in the text's own variable, or in the string the
// document writes, which is written again as a JSON string, a form GraphQL reads alike - and every
// other member sent as it came.
func (g *graphqlWrite) mark(attempt string) ([]byte, error) {
	text, err := jsonText(g.input.text + writeMarker(attempt))
	if err != nil {
		return nil, err
	}
	members := maps.Clone(g.members)
	switch {
	case g.input.variable != "":
		object := maps.Clone(g.input.object)
		object["body"] = text
		if err := g.setVariable(members, g.input.variable, object); err != nil {
			return nil, err
		}
	case g.input.textVariable != "":
		if err := g.setVariable(members, g.input.textVariable, json.RawMessage(text)); err != nil {
			return nil, err
		}
	case g.input.textToken >= 0:
		document := g.document.graphql.document
		token := g.document.graphql.tokens[g.input.textToken]
		query, err := jsonText(document[:token.start] + string(text) + document[token.end:])
		if err != nil {
			return nil, err
		}
		members["query"] = query
	default:
		return nil, fmt.Errorf("the mutation's input holds no text to mark")
	}
	return jsonText(members)
}

// setVariable sets the variable name of members' variables to value.
func (g *graphqlWrite) setVariable(members map[string]json.RawMessage, name string, value any) error {
	variables := maps.Clone(g.variables())
	if variables == nil {
		variables = map[string]json.RawMessage{}
	}
	raw, err := jsonText(value)
	if err != nil {
		return err
	}
	variables[name] = raw
	encoded, err := jsonText(variables)
	if err != nil {
		return err
	}
	members["variables"] = encoded
	return nil
}

// answerWith is the answer to g's mutation rebuilt around node, the object a claimer found and
// read with the payload's own selection, or nil where the payload selects no object: the payload
// holds that object at the end of its path and the input's clientMutationId under each key the
// mutation selected it.
func (g *graphqlWrite) answerWith(node json.RawMessage) ([]byte, error) {
	payload := map[string]any{}
	if len(g.payload.path) > 0 {
		object := any(node)
		for i := len(g.payload.path) - 1; i > 0; i-- {
			object = map[string]any{g.payload.path[i]: object}
		}
		payload[g.payload.path[0]] = object
	}
	clientMutationID := g.input.clientMutationID
	if clientMutationID == nil {
		clientMutationID = json.RawMessage("null")
	}
	for _, key := range g.payload.clientMutationID {
		payload[key] = clientMutationID
	}
	return jsonText(map[string]any{"data": map[string]any{g.fields[0].key(): payload}})
}
