package githubbody

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// Project returns the JSON fields of a delivery's whole body projection, which a pull request's, a
// review's or a push's body copy carries, and an issue's, a comment's or a sub-issue change's own
// envelopes: those the decoder for event reads and those ctx-memory reads beside them (shapes.go),
// or an empty string for an unsupported event. The caller supplies a validated webhook object.
// Keep JSON values as sent: decoding and re-encoding them could round numbers or change the bytes
// read as json.RawMessage. For a body that lacks a field ctx-memory needs (githubbody:"required" in
// shapes.go), Project returns an error that wraps ErrIncomplete and names the field's path.
func Project(event string, raw []byte) (string, error) {
	if event == "sub_issues" && toSubIssue(raw) {
		event = subIssueSide
	}
	return project(bodyProjections, event, raw)
}

// ErrIncomplete is the error Project wraps for a body that lacks a field ctx-memory needs to build
// the delivery's record from it: a reader that took the projection for the whole body would build a
// wrong record or fail, so the delivery goes as the github_body_omitted marker.
var ErrIncomplete = errors.New("the GitHub body lacks a field its readers need")

// missingFields is an ErrIncomplete that names the missing fields' paths: dotted names, a name
// followed by [] standing for the items of an array.
type missingFields []string

func (m missingFields) Error() string { return ErrIncomplete.Error() + ": " + strings.Join(m, ", ") }

func (m missingFields) Unwrap() error { return ErrIncomplete }

// subIssueSide is the key in bodyProjections of a sub_issues delivery that GitHub sends to the
// sub-issue's repository.
const subIssueSide = "sub_issues/sub_issue"

// toSubIssue reports whether GitHub sent the sub_issues delivery to the sub-issue's repository
// (contracts.GithubSubIssueSide), which reads the action as the normalizer does: from the body
// decoded into a map, by the exact key "action".
func toSubIssue(raw []byte) bool {
	var body map[string]any
	return json.Unmarshal(raw, &body) == nil && contracts.GithubSubIssueSide(body) == "sub_issue"
}

// ProjectSlim returns the JSON fields of the body a delivery's own envelopes carry: those their
// remaining readers take (shapes.go), or an empty string for an unsupported event. Its values are
// as sent, as Project's are.
func ProjectSlim(event string, raw []byte) (string, error) {
	return project(slimProjections, event, raw)
}

func project(shapes map[string]projection, event string, raw []byte) (string, error) {
	shape, ok := shapes[event]
	if !ok {
		return "", nil
	}
	return shape.project(raw)
}

func (p projection) project(raw []byte) (string, error) {
	dec := jsontext.NewDecoder(bytes.NewBuffer(raw), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var out strings.Builder
	if err := p.write(&out, dec); err != nil {
		return "", err
	}
	return out.String(), nil
}

var (
	bodyProjections = withShapes(projectionsOf(map[string][]reflect.Type{
		"pull_request":        {reflect.TypeFor[PullRequestEvent](), reflect.TypeFor[pullRequestCopyFields]()},
		"pull_request_review": {reflect.TypeFor[ReviewEvent](), reflect.TypeFor[reviewCopyFields]()},
		"push":                {reflect.TypeFor[PushEvent](), reflect.TypeFor[pushCopyFields]()},
	}), map[string]reflect.Type{
		"issues":                      reflect.TypeFor[issuesFields](),
		"issue_comment":               reflect.TypeFor[issueCommentFields](),
		"pull_request_review_comment": reflect.TypeFor[reviewCommentFields](),
		"sub_issues":                  reflect.TypeFor[subIssueFields](),
		subIssueSide:                  reflect.TypeFor[parentIssueFields](),
	})
	slimProjections = projectionsOf(map[string][]reflect.Type{
		"pull_request":        {reflect.TypeFor[slimPullRequestEvent]()},
		"pull_request_review": {reflect.TypeFor[slimReviewEvent]()},
		"push":                {reflect.TypeFor[slimPushEvent]()},
	})
)

// projectionsOf is, for each event, the union of its types' fields and the identity Of reads: the
// action, and the repository's full_name, name and owner's login.
func projectionsOf(types map[string][]reflect.Type) map[string]projection {
	identityFields := projectionOf(reflect.TypeFor[identity]()).fields
	named := projection{fields: map[string]projectionField{"action": identityFields["action"], "repository": identityFields["repository"]}}
	shapes := make(map[string]projection, len(types))
	for event, kinds := range types {
		shape := named
		for _, kind := range kinds {
			shape = merged(shape, projectionOf(kind))
		}
		shapes[event] = shape
	}
	return shapes
}

// withShapes adds to shapes, for each event, the fields of its type alone: an issue's, a comment's
// and a sub-issue change's are exactly what ctx-memory reads (shapes.go), whose action and
// repository full_name are all Of needs of a body that GitHub sent.
func withShapes(shapes map[string]projection, types map[string]reflect.Type) map[string]projection {
	for event, t := range types {
		shapes[event] = projectionOf(t)
	}
	return shapes
}

// merged is the projection that keeps each field either of a and b keeps, and the whole value where
// either keeps it whole.
func merged(a, b projection) projection {
	if a.raw || b.raw {
		return projection{raw: true}
	}
	var out projection
	if a.fields != nil || b.fields != nil {
		out.fields = make(map[string]projectionField, len(a.fields)+len(b.fields))
		for name, field := range a.fields {
			out.fields[name] = field
		}
		for name, field := range b.fields {
			if kept, ok := out.fields[name]; ok {
				field.name, field.key, field.value = kept.name, kept.key, merged(kept.value, field.value)
			}
			out.fields[name] = field
		}
	}
	if a.item != nil || b.item != nil {
		var left, right projection
		if a.item != nil {
			left = *a.item
		}
		if b.item != nil {
			right = *b.item
		}
		item := merged(left, right)
		out.item = &item
	}
	return out
}

type projection struct {
	fields     map[string]projectionField
	item       *projection
	raw        bool
	runes      int
	exactNames bool
}

// projectionField is a field a projection keeps: its name as its shape writes it, in that letter
// case, its JSON key as written, and whether a body without it is incomplete (ErrIncomplete).
type projectionField struct {
	name     string
	key      string
	required bool
	value    projection
}

// matchingExactly is p matching a member only by the name its shape writes, in that letter case.
func (p projection) matchingExactly() projection {
	p.exactNames = true
	if p.fields != nil {
		fields := make(map[string]projectionField, len(p.fields))
		for key, field := range p.fields {
			field.value = field.value.matchingExactly()
			fields[key] = field
		}
		p.fields = fields
	}
	if p.item != nil {
		item := p.item.matchingExactly()
		p.item = &item
	}
	return p
}

func projectionOf(t reflect.Type) projection {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if member, ok := reflect.Zero(t).Interface().(interface{ memberOf() reflect.Type }); ok {
		return projectionOf(member.memberOf())
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		return projection{raw: true}
	}
	if t == reflect.TypeFor[OutputText]() {
		return projection{runes: cievidence.OutputRunes}
	}
	if t == reflect.TypeFor[time.Time]() {
		return projection{}
	}
	switch t.Kind() {
	case reflect.Struct:
		fields := make(map[string]projectionField, t.NumField())
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || name == "-" {
				continue
			}
			if name == "" {
				if f.Anonymous {
					panic("body projection needs a JSON name for embedded field " + f.Name)
				}
				name = strings.ToLower(f.Name)
			}
			key, _ := json.Marshal(name)
			fields[strings.ToLower(name)] = projectionField{
				name: name, key: string(key) + ":", required: f.Tag.Get("githubbody") == "required", value: projectionOf(f.Type),
			}
		}
		return projection{fields: fields}
	case reflect.Slice:
		item := projectionOf(t.Elem())
		if item.raw {
			return projection{raw: true}
		}
		return projection{item: &item}
	case reflect.Bool, reflect.String, reflect.Int, reflect.Int64:
		return projection{}
	default:
		panic("unsupported GitHub body projection type: " + t.String())
	}
}

func (p projection) field(name string) (projectionField, bool) {
	if p.exactNames {
		field, ok := p.fields[strings.ToLower(name)]
		return field, ok && field.name == name
	}
	if field, ok := p.fields[name]; ok {
		return field, true
	}
	for i := range len(name) {
		if name[i] < utf8.RuneSelf {
			continue
		}
		for key, field := range p.fields {
			if strings.EqualFold(key, name) {
				return field, true
			}
		}
		return projectionField{}, false
	}
	field, ok := p.fields[strings.ToLower(name)]
	return field, ok
}

func (p projection) write(out *strings.Builder, dec *jsontext.Decoder) error {
	kind := dec.PeekKind()
	object := kind == '{' && p.fields != nil
	array := kind == '[' && p.item != nil
	if !object && !array {
		if p.runes > 0 && kind == '"' {
			return p.writeText(out, dec)
		}
		if !p.raw && (kind == '{' || kind == '[') {
			if kind == '{' {
				out.WriteString("{}")
			} else {
				out.WriteString("[]")
			}
			return dec.SkipValue()
		}
		value, err := dec.ReadValue()
		out.Write(value)
		return err
	}
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	end := jsontext.Kind(']')
	if object {
		end = '}'
	}
	out.WriteByte(byte(kind))
	comma := false
	var seen []string
	var missing missingFields
	for dec.PeekKind() != end {
		var field projectionField
		if object {
			key, err := dec.ReadToken()
			if err != nil {
				return err
			}
			var ok bool
			field, ok = p.field(key.String())
			if !ok {
				if err := dec.SkipValue(); err != nil {
					return err
				}
				continue
			}
		} else {
			field.value = *p.item
		}
		if comma {
			out.WriteByte(',')
		}
		out.WriteString(field.key)
		if err := field.value.write(out, dec); err != nil {
			var below missingFields
			if !errors.As(err, &below) {
				return err
			}
			for _, path := range below {
				missing = append(missing, pathBelow(object, strings.ToLower(field.name), path))
			}
		}
		if field.required {
			seen = append(seen, strings.ToLower(field.name))
		}
		comma = true
	}
	out.WriteByte(byte(end))
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	for name, field := range p.fields {
		if object && field.required && !slices.Contains(seen, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	return slices.Compact(missing)
}

// pathBelow is the path of a missing field below the field name of an object, or below the items of
// an array.
func pathBelow(object bool, name, below string) string {
	if !object {
		name = "[]"
	}
	if strings.HasPrefix(below, "[") {
		return name + below
	}
	return name + "." + below
}

// writeText writes the string value dec holds next, cut to its shortest head that holds p.runes
// characters other than U+0000: a reader that drops U+0000 and keeps p.runes characters reads the
// same text from it as from the whole value. A value that needs no cut is written as sent.
func (p projection) writeText(out *strings.Builder, dec *jsontext.Decoder) error {
	value, err := dec.ReadValue()
	if err != nil {
		return err
	}
	end := len(value) - 1
	for offset, kept := 1, 0; offset < end; {
		if kept == p.runes {
			out.Write(value[:offset])
			out.WriteByte('"')
			return nil
		}
		width, nonNull := jsonStringRune(value[offset:end])
		offset += width
		if nonNull {
			kept++
		}
	}
	out.Write(value)
	return nil
}

func jsonStringRune(value []byte) (width int, nonNull bool) {
	if value[0] != '\\' {
		_, width := utf8.DecodeRune(value)
		return width, true
	}
	if value[1] != 'u' {
		return 2, true
	}
	code, _ := strconv.ParseUint(string(value[2:6]), 16, 16)
	if code >= 0xd800 && code <= 0xdbff && len(value) >= 12 && string(value[6:8]) == `\u` {
		next, _ := strconv.ParseUint(string(value[8:12]), 16, 16)
		if next >= 0xdc00 && next <= 0xdfff {
			return 12, true
		}
	}
	return 6, code != 0
}
