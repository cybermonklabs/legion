package evidence

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Value struct {
	path   string
	lookup func() (any, bool)
}

func observed(path string, value any) Value {
	return Value{path, func() (any, bool) { return value, true }}
}

type unreadEvidence string

func (e unreadEvidence) Error() string { return string(e) }

func (e Value) Unread(reason string) {
	panic(unreadEvidence(e.path + ": " + reason))
}

func Decision(decide func()) (err error) {
	defer func() {
		if value := recover(); value != nil {
			if unread, ok := value.(unreadEvidence); ok {
				err = unread
			} else {
				panic(value)
			}
		}
	}()
	decide()
	return nil
}

func (e Value) read(shape Shape) evidenceRead {
	if e.lookup == nil {
		return evidenceRead{}
	}
	value, present := e.lookup()
	if shape.presenceOnly {
		return evidenceRead{value: value, present: present, readable: present}
	}
	switch raw := value.(type) {
	case *yaml.Node:
		value = e.decodeYAML(raw)
	case json.RawMessage:
		var err error
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		err = decoder.Decode(&value)
		if err != nil {
			e.Unread(err.Error())
		}
	}
	block, isBlock := value.(yamlBlock)
	if isBlock {
		value = string(block)
	}
	return evidenceRead{value, present, present && shape.accepts(value), isBlock}
}

type evidenceRead struct {
	value             any
	present, readable bool
	block             bool
}

func (e Value) require(shape Shape, reason string) any {
	read := e.read(shape)
	if !read.readable {
		if !read.present {
			panic(unreadEvidence("recording is missing " + e.path + " (" + reason + ")"))
		}
		e.Unread(reason)
	}
	return read.value
}

func (e Value) Field(key string) Value {
	return Value{strictPath(e.path, key), func() (any, bool) {
		object := e.object()
		value, present := object[key]
		return value, present
	}}
}

func (e Value) object() map[string]any {
	return e.require(objectValue, fmt.Sprintf("%q is not an object", e.path)).(map[string]any)
}

func (e Value) Keys() []string {
	return slices.Sorted(maps.Keys(e.object()))
}

func (e Value) Items(allowEmpty bool, reason string) []Value {
	list := e.require(List(Shape{}, allowEmpty), reason).([]any)
	items := make([]Value, len(list))
	for i, item := range list {
		items[i] = observed(fmt.Sprintf("%s[%d]", e.path, i), item)
	}
	return items
}

func (e Value) Text() string {
	return e.RequireText("is not a non-empty string")
}

func (e Value) Integer() int64 {
	value := e.require(Integer, "is missing or is not an integer").(json.Number)
	number, err := value.Int64()
	if err != nil {
		e.Unread("is not an integer")
	}
	return number
}

func (e Value) Boolean() bool {
	return e.require(Boolean, "is missing or is not a boolean").(bool)
}

func (e Value) Timestamp() time.Time {
	at, err := time.Parse(time.RFC3339Nano, e.Text())
	if err != nil {
		e.Unread("is not an RFC 3339 timestamp")
	}
	return at
}

func (e Value) Missing() bool {
	return !e.read(Shape{presenceOnly: true}).present
}

func (e Value) Null() bool {
	read := e.read(Shape{Nullable: true})
	return read.readable && read.value == nil
}

func (e Value) TextList(allowEmpty bool, reason string) []string {
	items := e.Items(allowEmpty, reason)
	texts := make([]string, 0, len(items))
	for _, item := range items {
		texts = append(texts, item.Text())
	}
	return texts
}

func (e Value) OptionalText() string {
	if e.Missing() {
		return ""
	}
	return e.Text()
}

func (e Value) OptionalInteger() *int64 {
	if e.Missing() || e.Null() {
		return nil
	}
	return new(e.Integer())
}

func (e Value) ParameterObject() Value {
	if e.Missing() {
		return observed(e.path, map[string]any{})
	}
	return e
}

func (e Value) Path() string { return e.path }

func (e Value) RequireText(reason string) string { return e.require(Text, reason).(string) }

func (e Value) IsObject() bool { return e.read(objectValue).readable }

func (e Value) RequireObject(reason string) { e.require(objectValue, reason) }

func (e Value) MatchesText(want, reason string) bool {
	text, ok := e.require(Shape{}, reason).(string)
	return ok && text == want
}

func (e Value) IsList() bool { return e.read(List(Shape{}, true)).readable }

func (e Value) IsText() bool { return e.read(Text).readable }

func (e Value) IsBlockText() bool { return e.read(Text).block }

func EmptyObject(path string) Value { return observed(path, map[string]any{}) }

// FromDecodedJSON copies the transport's parsed tree into an opaque value.
func FromDecodedJSON(path string, value any) Value { return observed(path, copyJSON(value)) }

func copyJSON(value any) any {
	switch value := value.(type) {
	case map[string]any:
		fields := make(map[string]any, len(value))
		for key, child := range value {
			fields[key] = copyJSON(child)
		}
		return fields
	case []any:
		items := make([]any, len(value))
		for i, item := range value {
			items[i] = copyJSON(item)
		}
		return items
	case json.RawMessage:
		return slices.Clone(value)
	default:
		return value
	}
}

func strictPath(path, key string) string {
	if path == "" {
		return key
	}
	if key == "" {
		return path
	}
	return path + "." + key
}
func (e Value) Positive() int64 {
	if id := e.Integer(); id > 0 {
		return id
	}
	panic(unreadEvidence("recording is missing a positive " + e.path))
}

func FromYAML(text string) (Value, error) {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	var doc, next yaml.Node
	if err := decoder.Decode(&doc); err != nil {
		return Value{}, fmt.Errorf("not YAML: %w", err)
	}
	if err := decoder.Decode(&next); !errors.Is(err, io.EOF) {
		if err != nil {
			return Value{}, fmt.Errorf("not YAML: %w", err)
		}
		return Value{}, errors.New("it holds more than one YAML document")
	}
	return observed("", &doc), nil
}

type yamlBlock string

func (e Value) decodeYAML(node *yaml.Node) any {
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 1 {
			return e.decodeYAML(node.Content[0])
		}
	case yaml.AliasNode:
		return e.decodeYAML(node.Alias)
	case yaml.MappingNode:
		fields := make(map[string]any)
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := observed(e.path, node.Content[i])
			if node.Content[i].ShortTag() == "!!merge" {
				e.Unread("uses a merge key (<<), which this check does not read")
			}
			read := key.read(Text)
			name, scalar := read.value.(string)
			if !scalar {
				e.Unread("has a key that is not a scalar string")
			}
			if !read.readable {
				key.Unread("names an event that is not a non-empty string")
			}
			if _, repeated := fields[name]; repeated {
				e.Unread(fmt.Sprintf("repeats the key %q", name))
			}
			fields[name] = node.Content[i+1]
		}
		return fields
	case yaml.SequenceNode:
		items := make([]any, len(node.Content))
		for i, child := range node.Content {
			items[i] = child
		}
		return items
	case yaml.ScalarNode:
		switch node.ShortTag() {
		case "!!str":
			if node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
				return yamlBlock(node.Value)
			}
			return node.Value
		case "!!null":
			return nil
		case "!!bool":
			return strings.EqualFold(node.Value, "true")
		}
	}
	return node
}

type Shape struct {
	Kind         reflect.Kind
	Required     map[string]Shape
	Optional     map[string]Shape
	Items        *Shape
	AllowEmpty   bool
	Nullable     bool
	presenceOnly bool
	requireBoth  bool
	unordered    bool
}

var (
	Text        = Shape{Kind: reflect.String}
	Boolean     = Shape{Kind: reflect.Bool}
	Integer     = Shape{Kind: reflect.Int64}
	objectValue = Shape{Kind: reflect.Map, AllowEmpty: true}
)

func List(item Shape, allowEmpty bool) Shape {
	return Shape{Kind: reflect.Slice, Items: &item, AllowEmpty: allowEmpty}
}

func UnorderedList(item Shape) Shape {
	list := List(item, false)
	list.unordered = true
	return list
}

func Object(fields map[string]Shape) Shape {
	return Shape{Kind: reflect.Map, Required: fields}
}

func (shape Shape) child(key string) Shape {
	if required, ok := shape.Required[key]; ok {
		return required
	}
	return shape.Optional[key]
}

func (shape Shape) comparisonKeys(left, right map[string]any) []string {
	all := make(map[string]struct{})
	for key := range left {
		all[key] = struct{}{}
	}
	for key := range right {
		all[key] = struct{}{}
	}
	keys := slices.Collect(maps.Keys(all))
	for key := range shape.Required {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (shape Shape) accepts(value any) bool {
	switch value := value.(type) {
	case nil:
		return shape.Nullable
	case string:
		return (shape.Kind == reflect.Invalid || shape.Kind == reflect.String) && strings.TrimSpace(value) != ""
	case bool:
		return shape.Kind == reflect.Invalid || shape.Kind == reflect.Bool
	case json.Number:
		_, err := value.Int64()
		return shape.Kind == reflect.Invalid || shape.Kind == reflect.Int64 && err == nil
	case []any:
		return (shape.Kind == reflect.Invalid || shape.Kind == reflect.Slice) && (len(value) > 0 || shape.AllowEmpty)
	case map[string]any:
		return (shape.Kind == reflect.Invalid || shape.Kind == reflect.Map) && (len(value) > 0 || shape.AllowEmpty || len(shape.Required) > 0)
	default:
		return false
	}
}

func (comparison *Comparison) difference(left, right Value) {
	comparison.Differences = append(comparison.Differences, Difference{LeftPath: left.Path(), RightPath: right.Path()})
}

func (comparison *Comparison) compare(shape Shape, left, right Value) {
	l, r := left.read(shape), right.read(shape)
	if !l.readable || !r.readable {
		switch {
		case !shape.requireBoth && l.readable && knownComparisonDifference(shape, r):
			comparison.compare(shape, left, left)
			comparison.difference(left, right)
		case !shape.requireBoth && r.readable && knownComparisonDifference(shape, l):
			comparison.compare(shape, right, right)
			comparison.difference(left, right)
		default:
			if !l.readable {
				comparison.Unread = append(comparison.Unread, left.path)
			}
			if !r.readable && (l.readable || left.path != right.path) {
				comparison.Unread = append(comparison.Unread, right.path)
			}
		}
		return
	}
	switch value := l.value.(type) {
	case map[string]any:
		rightMap, ok := r.value.(map[string]any)
		if !ok {
			comparison.difference(left, right)
			return
		}
		for _, key := range shape.comparisonKeys(value, rightMap) {
			comparison.compare(shape.child(key), left.Field(key), right.Field(key))
		}
	case []any:
		rightList, ok := r.value.([]any)
		if !ok {
			comparison.difference(left, right)
			return
		}
		var item Shape
		if shape.Items != nil {
			item = *shape.Items
		}
		if len(value) != len(rightList) {
			comparison.difference(left, right)
		}
		leftItems, rightItems := left.Items(true, ""), right.Items(true, "")
		if shape.unordered {
			sortItems(leftItems)
			sortItems(rightItems)
		}
		for i := range max(len(leftItems), len(rightItems)) {
			switch {
			case i >= len(leftItems):
				comparison.compare(item, rightItems[i], rightItems[i])
			case i >= len(rightItems):
				comparison.compare(item, leftItems[i], leftItems[i])
			default:
				comparison.compare(item, leftItems[i], rightItems[i])
			}
		}
	default:
		if !reflect.DeepEqual(l.value, r.value) {
			comparison.difference(left, right)
		}
	}
}

func sortItems(items []Value) {
	slices.SortStableFunc(items, func(a, b Value) int {
		return strings.Compare(jsonValue(a.read(Shape{presenceOnly: true}).value), jsonValue(b.read(Shape{presenceOnly: true}).value))
	})
}

func knownComparisonDifference(shape Shape, unread evidenceRead) bool {
	text, blank := unread.value.(string)
	return !unread.present || shape.Kind == reflect.String && blank && strings.TrimSpace(text) == ""
}

func Both(shape Shape) Shape {
	shape.requireBoth = true
	return shape
}

func jsonValue(value any) string {
	if value == nil {
		return "none"
	}
	b, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(b)
}

func (shape Shape) Child(key string) Shape { return shape.child(key) }

func (shape Shape) ComparisonKeys(left, right Value) []string {
	return shape.comparisonKeys(left.object(), right.object())
}

// Difference identifies the compared locations whose recorded evidence disagreed.
type Difference struct {
	LeftPath, RightPath string
}

// Comparison reports paths for readable differences and unread evidence.
type Comparison struct {
	Differences []Difference
	Unread      []string
}

func Compare(shape Shape, left, right Value) Comparison {
	var comparison Comparison
	comparison.compare(shape, left, right)
	return comparison
}
