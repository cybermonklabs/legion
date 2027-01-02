package dispatch_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

var apiDocumentNames = []string{"v2", "internal"}

type apiDocument struct {
	paths   map[string]map[string]*apiOperation
	schemas map[string]*apiSchema
	named   *namedExceptions
}

type apiOperation struct {
	Description string                     `json:"description"`
	Parameters  []apiParameter             `json:"parameters"`
	RequestBody *apiContent                `json:"requestBody"`
	Responses   map[string]apiContent      `json:"responses"`
	Refusals    map[string]json.RawMessage `json:"x-refusal-codes"`
}

func (o *apiOperation) refuses(code string) bool {
	named := func(name string) bool {
		return name == code || strings.HasSuffix(code, "_") && strings.HasPrefix(name, code)
	}
	if o.Refusals == nil {
		return slices.ContainsFunc(strings.Fields(o.Description), named)
	}
	return slices.ContainsFunc(slices.Collect(maps.Keys(o.Refusals)), named)
}

type apiParameter struct {
	Name     string     `json:"name"`
	In       string     `json:"in"`
	Required bool       `json:"required"`
	Schema   *apiSchema `json:"schema"`
}

type apiContent struct {
	Content map[string]struct {
		Schema *apiSchema `json:"schema"`
	} `json:"content"`
}

func (c apiContent) json() *apiSchema { return c.Content["application/json"].Schema }

func (o *apiOperation) success() (int, *apiSchema) {
	for _, code := range slices.Sorted(maps.Keys(o.Responses)) {
		if status, err := strconv.Atoi(code); err == nil && status/100 == 2 {
			return status, o.Responses[code].json()
		}
	}
	return http.StatusOK, nil
}

type apiSchema struct {
	Ref        string                `json:"$ref"`
	Type       apiTypes              `json:"type"`
	Properties map[string]*apiSchema `json:"properties"`
	Required   []string              `json:"required"`
	Additional json.RawMessage       `json:"additionalProperties"`
	Items      *apiSchema            `json:"items"`
	AnyOf      []*apiSchema          `json:"anyOf"`
	OneOf      []*apiSchema          `json:"oneOf"`
	Enum       []any                 `json:"enum"`
	Format     string                `json:"format"`
	Minimum    *float64              `json:"minimum"`
	Maximum    *float64              `json:"maximum"`
	Pattern    string                `json:"pattern"`
}

type apiTypes []string

func (t *apiTypes) UnmarshalJSON(raw []byte) error {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		*t = apiTypes{one}
		return nil
	}
	var several []string
	err := json.Unmarshal(raw, &several)
	*t = several
	return err
}

func readAPIDocument(t *testing.T) *apiDocument {
	t.Helper()
	document := &apiDocument{paths: map[string]map[string]*apiOperation{}, schemas: map[string]*apiSchema{}}
	for _, name := range apiDocumentNames {
		file := "../../../contracts/generated/dispatch-api-" + name + "/openapi.json"
		raw, err := readDispatchDocument(file, name)
		if err != nil {
			t.Fatalf("read or render Dispatch's %s document: %v", name, err)
		}
		var read struct {
			Paths      map[string]json.RawMessage `json:"paths"`
			Components struct {
				Schemas map[string]json.RawMessage `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(raw, &read); err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		readEach(t, file, read.Paths, document.paths, reflect.DeepEqual)
		readEach(t, file, read.Components.Schemas, document.schemas, sameButForRecipients)
	}
	return document
}

func readDispatchDocument(file, name string) ([]byte, error) {
	if os.Getenv("TEST_SRCDIR") != "" {
		return os.ReadFile(file)
	}
	return testbuild.DispatchDocument(name)
}

// sameButForRecipients compares what the two documents state of one answer. Only the public document has
// write_recipients, for the calls that may write into a conversation.
func sameButForRecipients(known, stated any) bool {
	without := func(schema any) apiSchema {
		bare := *schema.(*apiSchema)
		bare.Properties = maps.Clone(bare.Properties)
		delete(bare.Properties, "write_recipients")
		return bare
	}
	return reflect.DeepEqual(without(known), without(stated))
}

func readEach[T any](t *testing.T, file string, entries map[string]json.RawMessage, into map[string]T, same func(known, stated any) bool) {
	t.Helper()
	if len(entries) == 0 {
		t.Fatalf("Dispatch's document %s states no paths or no schemas", file)
	}
	for name, raw := range entries {
		var value T
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("read %s of Dispatch's document: %v", name, err)
		}
		known, twice := into[name]
		if !twice {
			into[name] = value
		} else if !same(known, value) {
			t.Fatalf("Dispatch's two documents each state another %s", name)
		}
	}
}

type resolvedSchema struct {
	*apiSchema
	name string
	null bool
}

func (d *apiDocument) resolve(schema *apiSchema, at string) resolvedSchema {
	resolved := resolvedSchema{apiSchema: schema, name: at}
	for resolved.Ref != "" {
		resolved.name = strings.TrimPrefix(resolved.Ref, "#/components/schemas/")
		target := d.schemas[resolved.name]
		if target == nil {
			panic("Dispatch's document has no schema " + resolved.name)
		}
		resolved.apiSchema = target
	}
	resolved.null = slices.Contains(resolved.Type, "null") || resolved.takesAnything()
	var branches []resolvedSchema
	for _, branch := range slices.Concat(resolved.AnyOf, resolved.OneOf) {
		if slices.Equal(branch.Type, apiTypes{"null"}) {
			resolved.null = true
			continue
		}
		branches = append(branches, d.resolve(branch, resolved.name))
	}
	switch len(branches) {
	case 0:
		return resolved
	case 1:
		branches[0].null = branches[0].null || resolved.null
		return branches[0]
	}
	joined := resolvedSchema{null: resolved.null, apiSchema: &apiSchema{
		Properties: map[string]*apiSchema{}, Required: slices.Clone(branches[0].Required),
	}}
	var names []string
	for _, branch := range branches {
		joined.Type = append(joined.Type, branch.Type...)
		for name, property := range branch.Properties {
			if other := joined.Properties[name]; other != nil && !reflect.DeepEqual(other, property) {
				panic(fmt.Sprintf("the branches of %s have different members %s: compare each branch", resolved.name, name))
			}
			joined.Properties[name] = property
		}
		joined.Required = slices.DeleteFunc(joined.Required, func(name string) bool { return !slices.Contains(branch.Required, name) })
		joined.null = joined.null || branch.null
		names = append(names, branch.name)
	}
	slices.Sort(joined.Type)
	joined.Type = slices.Compact(joined.Type)
	joined.name = strings.Join(slices.Compact(names), "|")
	return joined
}

func (s *apiSchema) takesAnything() bool {
	return len(s.Type)+len(s.Enum)+len(s.AnyOf)+len(s.OneOf) == 0
}

func (s resolvedSchema) kinds() []string {
	return slices.DeleteFunc(slices.Clone([]string(s.Type)), func(kind string) bool { return kind == "null" })
}

func (s resolvedSchema) additional() (of *apiSchema, open bool) {
	switch raw := string(s.Additional); raw {
	case "", "true":
		return nil, true
	case "false":
		return nil, false
	}
	if err := json.Unmarshal(s.Additional, &of); err != nil {
		panic(err)
	}
	return of, true
}

func (d *apiDocument) holdsActor(schema *apiSchema, seen map[string]bool) bool {
	if schema == nil {
		return false
	}
	if name := strings.TrimPrefix(schema.Ref, "#/components/schemas/"); name != "" {
		if seen[name] {
			return false
		}
		seen[name] = true
		return name == "Actor" || name == "ActorInput" || d.holdsActor(d.schemas[name], seen)
	}
	of, _ := resolvedSchema{apiSchema: schema}.additional()
	parts := slices.Concat([]*apiSchema{schema.Items, of}, schema.AnyOf, schema.OneOf, slices.Collect(maps.Values(schema.Properties)))
	return slices.ContainsFunc(parts, func(part *apiSchema) bool { return d.holdsActor(part, seen) })
}

func (d *apiDocument) sample(schema *apiSchema, inside ...string) (value any, ok bool) {
	if len(schema.OneOf) > 0 {
		return d.sample(schema.OneOf[0], inside...)
	}
	s := d.resolve(schema, "")
	if s.name != "" {
		if slices.Contains(inside, s.name) {
			return nil, s.null
		}
		inside = append(slices.Clone(inside), s.name)
	}
	if len(s.Enum) > 0 {
		return s.Enum[0], true
	}
	if len(s.Type) == 0 {
		return map[string]any{}, true
	}
	switch s.kinds()[0] {
	case "object":
		object := map[string]any{}
		for name, property := range s.Properties {
			if member, ok := d.sample(property, inside...); ok {
				object[name] = member
			}
		}
		if of, _ := s.additional(); of != nil {
			if member, ok := d.sample(of, inside...); ok {
				object["sample"] = member
			}
		}
		return object, true
	case "array":
		if item, ok := d.sample(s.Items, inside...); ok {
			return []any{item}, true
		}
		return []any{}, true
	case "integer", "number":
		if s.Minimum != nil && *s.Minimum > 1 {
			return *s.Minimum, true
		}
		return 1, true
	case "boolean":
		return true, true
	}
	switch s.Format {
	case "date-time":
		return "2026-12-31T00:00:00Z", true
	case "uuid":
		return callUUID, true
	}
	if s.Pattern == "^[A-Za-z0-9_-]{43}$" {
		return strings.Repeat("A", 43), true
	}
	return "sample", true
}

func put(value any, path string, member any) bool {
	name, rest, deeper := strings.Cut(path, ".")
	switch value := value.(type) {
	case []any:
		return len(value) == 1 && put(value[0], path, member)
	case map[string]any:
		if deeper {
			return put(value[name], rest, member)
		}
		_, found := value[name]
		value[name] = member
		return found
	}
	return false
}

func decodeNumbers(t *testing.T, raw []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %.200s: %v", raw, err)
	}
	return value
}

var apiUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func (s resolvedSchema) allowsText(value string) bool {
	switch {
	case s.Format == "uuid" && !apiUUID.MatchString(value), s.Pattern != "" && !regexp.MustCompile(s.Pattern).MatchString(value):
		return false
	case s.Format == "date-time":
		_, err := time.Parse(time.RFC3339Nano, value)
		return err == nil
	}
	return true
}

func (d *apiDocument) checkValue(value any, schema *apiSchema, at string, fault func(string, ...any)) {
	s := d.resolve(schema, at)
	if len(s.Enum) > 0 && !slices.ContainsFunc(s.Enum, func(allowed any) bool { return fmt.Sprint(allowed) == fmt.Sprint(value) }) {
		fault("%s is %v, which is none of %v", at, value, s.Enum)
	}
	if len(s.Type) == 0 {
		return
	}
	kind := ""
	switch value := value.(type) {
	case nil:
		if !s.null {
			fault("%s is null, which the document does not allow", at)
		}
		return
	case map[string]any:
		kind = "object"
	case []any:
		kind = "array"
	case bool:
		kind = "boolean"
	case string:
		kind = "string"
		if !s.allowsText(value) {
			fault("%s is %q, which the document does not allow: format %q, pattern %q", at, value, s.Format, s.Pattern)
		}
	case json.Number:
		kind = "number"
		if _, err := value.Int64(); err == nil && !slices.Contains(s.Type, "number") {
			kind = "integer"
		}
		number, _ := value.Float64()
		if s.Minimum != nil && number < *s.Minimum || s.Maximum != nil && number > *s.Maximum {
			fault("%s is %v, which is outside the document's range", at, value)
		}
	}
	if !slices.Contains(s.Type, kind) {
		fault("%s is of the type %s, and the document has %v", at, kind, s.Type)
		return
	}
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			d.checkValue(item, s.Items, at+"[]", fault)
		}
	case map[string]any:
		of, open := s.additional()
		for _, name := range s.Required {
			if _, ok := value[name]; !ok && !d.named.has(notSent, s.name+"."+name) {
				fault("%s lacks %s, which the document requires", at, name)
			}
		}
		for name, member := range value {
			switch property := s.Properties[name]; {
			case property != nil:
				d.checkValue(member, property, at+"."+name, fault)
			case of != nil:
				d.checkValue(member, of, at+"."+name, fault)
			case !open || len(s.Properties) > 0:
				fault("%s.%s is not in the document", at, name)
			}
		}
	}
}

func (d *apiDocument) checkQuery(operation *apiOperation, query url.Values, fault func(string, ...any)) {
	for name, values := range query {
		at := slices.IndexFunc(operation.Parameters, func(p apiParameter) bool { return p.In == "query" && p.Name == name })
		if at < 0 {
			fault("the query key %s is not in the document", name)
			continue
		}
		for _, value := range values {
			schema, parts := operation.Parameters[at].Schema, []string{value}
			if s := d.resolve(schema, name); slices.Contains(s.Type, "array") {
				schema, parts = s.Items, strings.Split(value, ",")
			} else if len(values) > 1 {
				fault("the query key %s stands there %d times, and the document has one value", name, len(values))
			}
			for _, part := range parts {
				d.checkValue(queryValue(d.resolve(schema, name), part), schema, "the query key "+name, fault)
			}
		}
	}
	for _, parameter := range operation.Parameters {
		if parameter.Required && parameter.In == "query" && !query.Has(parameter.Name) {
			fault("the query lacks %s, which the document requires", parameter.Name)
		}
	}
}

func queryValue(schema resolvedSchema, value string) any {
	switch {
	case slices.Contains(schema.Type, "integer"), slices.Contains(schema.Type, "number"):
		if _, err := strconv.ParseInt(value, 10, 64); err == nil {
			return json.Number(value)
		}
	case slices.Contains(schema.Type, "boolean"):
		if parsed, err := strconv.ParseBool(value); err == nil {
			return parsed
		}
	}
	return value
}

type jsonField struct {
	name      string
	typ       reflect.Type
	omitempty bool
	exported  bool
}

func jsonFields(t reflect.Type) []jsonField {
	exported := strings.HasPrefix(t.PkgPath(), envoyModule+"/")
	var fields, promoted []jsonField
	for field := range t.Fields() {
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		embedded := field.Type
		if field.Anonymous && embedded.Kind() == reflect.Pointer {
			embedded = embedded.Elem()
		}
		switch {
		case name == "-":
		case field.Anonymous && name == "" && embedded.Kind() == reflect.Struct:
			promoted = append(promoted, jsonFields(embedded)...)
		case field.IsExported():
			if name == "" {
				name = strings.ToLower(field.Name)
			}
			fields = append(fields, jsonField{name: name, typ: field.Type, omitempty: strings.Contains(options, "omit"), exported: exported})
		}
	}
	for _, field := range promoted {
		if !slices.ContainsFunc(fields, func(own jsonField) bool { return own.name == field.name }) {
			fields = append(fields, field)
		}
	}
	return fields
}

var (
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	jsonMarshaler   = reflect.TypeFor[json.Marshaler]()
	timeType        = reflect.TypeFor[time.Time]()
)

type goTypes struct {
	document *apiDocument
	named    *namedExceptions
	query    url.Values
	write    bool
	actor    bool
	exported bool
	fault    func(string, ...any)
	seen     map[string]bool
}

func (g goTypes) compare(t reflect.Type, schema *apiSchema, at string, omitted bool) {
	s := g.document.resolve(schema, at)
	nullable := slices.Contains([]reflect.Kind{reflect.Slice, reflect.Map, reflect.Interface, reflect.Pointer}, t.Kind())
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	custom := jsonUnmarshaler
	if g.write {
		custom = jsonMarshaler
	}
	raw := t.Kind() == reflect.Interface || t != timeType && reflect.PointerTo(t).Implements(custom)
	if raw {
		if value, ok := g.named.rawValue(at); ok {
			g.compare(value, schema, at+" (raw)", true)
			return
		}
	}
	if !g.write && s.null && !nullable && !raw && !g.named.has(nullReadsAsZero, at) {
		g.fault("%s can be null in the document, and the Go type %s cannot", at, t)
	}
	if g.write && nullable && !omitted && !s.null && !g.named.has(neverNil, at) {
		g.fault("%s cannot be null in the document, and the Go type %s sends null", at, t)
	}
	if len(s.Type) == 0 && len(s.Enum) == 0 {
		return
	}
	if kinds, ok := g.named.rawKind(at); ok {
		if !slices.Equal(s.kinds(), kinds) {
			g.fault("%s reads each of %v in Go, and the document has the type %v", at, kinds, s.kinds())
		}
		return
	}
	if raw {
		g.fault("%s is %s in Go: name in rawValues the Go type of its value", at, t)
		return
	}
	kind := "integer"
	switch t.Kind() {
	case reflect.Struct, reflect.Map:
		kind = "object"
		if t == timeType {
			kind = "string"
			if s.Format != "date-time" {
				g.fault("%s is a time in Go, and the document has the format %q", at, s.Format)
			}
		}
	case reflect.Slice, reflect.Array:
		kind = "array"
	case reflect.String:
		kind = "string"
	case reflect.Bool:
		kind = "boolean"
	case reflect.Float32, reflect.Float64:
		kind = "number"
	}
	if kinds := s.kinds(); !slices.Equal(kinds, []string{kind}) {
		g.fault("%s is %s in Go, and the document has the type %v", at, t, kinds)
		return
	}
	switch {
	case kind == "array":
		g.compare(t.Elem(), s.Items, s.name+"[]", false)
	case t.Kind() == reflect.Map:
		if len(s.Properties) > 0 {
			g.fault("%s is %s in Go, and the document names its members: read it into a struct", at, t)
		}
		if of, _ := s.additional(); of != nil {
			g.compare(t.Elem(), of, s.name+"{}", false)
		}
	case kind == "object":
		g.compareFields(t, s)
	}
}

func (g goTypes) own(t reflect.Type, s resolvedSchema, actor bool) {
	reason := untilExported
	switch {
	case actor:
		reason = holdsActor
	case g.named.exported[s.name]:
		reason = exportedUnused
	case g.named.joinsExported(s.name):
		reason = joinsAnswers
	case g.actor:
		reason = besideActor
	}
	g.named.own(t, s.name, reason)
	for field := range t.Fields() {
		embedded := field.Type
		if field.Anonymous && embedded.Kind() == reflect.Pointer {
			embedded = embedded.Elem()
		}
		if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); field.Anonymous && name == "" && embedded.Kind() == reflect.Struct &&
			!strings.HasPrefix(embedded.PkgPath(), envoyModule+"/") {
			g.own(embedded, s, slices.ContainsFunc(jsonFields(embedded), func(member jsonField) bool {
				return g.document.holdsActor(s.Properties[member.name], map[string]bool{})
			}))
		}
	}
}

func (g goTypes) compareFields(t reflect.Type, s resolvedSchema) {
	visit := t.String() + " " + s.name
	if g.seen[visit] {
		return
	}
	g.seen[visit] = true
	exported := strings.HasPrefix(t.PkgPath(), envoyModule+"/") || t.Name() == "" && g.exported
	if !exported {
		g.own(t, s, s.name == "Actor" || s.name == "ActorInput" || g.document.holdsActor(s.apiSchema, map[string]bool{}))
	}
	fields := jsonFields(t)
	for _, field := range fields {
		at := s.name + "." + field.name
		property := s.Properties[field.name]
		if property == nil {
			if !g.named.has(undeclared, at) {
				g.fault("%s is not in the document", at)
			}
			continue
		}
		madeFromTheType := exported && field.omitempty
		if !g.write && !madeFromTheType && !slices.Contains(s.Required, field.name) {
			switch include := g.named.include(at); {
			case include != "" && !slices.Contains(strings.Split(g.query.Get("include"), ","), include):
				g.fault("%s comes only with include=%s, and the call does not ask for it", at, include)
			case include == "" && !g.named.has(leftOut, at):
				g.fault("the document does not require %s: name why it may be absent", at)
			}
		}
		g.exported = field.exported || exported
		g.compare(field.typ, property, at, field.omitempty)
	}
	if !g.write {
		return
	}
	for _, name := range s.Required {
		at := slices.IndexFunc(fields, func(field jsonField) bool { return field.name == name })
		if (at < 0 || fields[at].omitempty) && !g.named.has(notSent, s.name+"."+name) {
			g.fault("the document requires %s.%s, and the Go type %s can leave it out", s.name, name, t)
		}
	}
}
