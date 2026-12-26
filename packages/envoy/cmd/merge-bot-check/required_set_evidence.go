package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type evidence struct {
	path   string
	lookup func() (any, bool)
}

func observed(path string, value any) evidence {
	return evidence{path, func() (any, bool) { return value, true }}
}

type unreadEvidence string

func (e unreadEvidence) Error() string { return string(e) }

func (e evidence) unread(reason string) {
	panic(unreadEvidence(e.path + ": " + reason))
}

func evidenceDecision(decide func()) (err error) {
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

func judgeEvidence(out *result, decide func()) bool {
	failures, summary := len(out.failures), len(out.summary)
	if err := evidenceDecision(decide); err != nil {
		out.failures, out.summary = out.failures[:failures], out.summary[:summary]
		out.unread("%v", err)
		return false
	}
	return true
}

func evidenceVerdict(audit func(*result)) result {
	var out result
	judgeEvidence(&out, func() { audit(&out) })
	return out
}

func (e evidence) read(shape evidenceShape) evidenceRead {
	value, present := e.lookup()
	if shape.presenceOnly {
		return evidenceRead{value: value, present: present, readable: present}
	}
	switch raw := value.(type) {
	case *yaml.Node:
		value = e.decodeYAML(raw)
	case json.RawMessage:
		var err error
		value, err = evidenceJSON(raw)
		if err != nil {
			e.unread(err.Error())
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

func (e evidence) require(shape evidenceShape, reason string) any {
	read := e.read(shape)
	if !read.readable {
		if !read.present {
			panic(unreadEvidence("recording is missing " + e.path + " (" + reason + ")"))
		}
		e.unread(reason)
	}
	return read.value
}

func (e evidence) field(key string) evidence {
	return evidence{strictPath(e.path, key), func() (any, bool) {
		object := e.object()
		value, present := object[key]
		return value, present
	}}
}

func (e evidence) object() map[string]any {
	return e.require(objectValue, fmt.Sprintf("%q is not an object", e.path)).(map[string]any)
}

func (e evidence) keys() []string {
	return slices.Sorted(maps.Keys(e.object()))
}

func (e evidence) items(allowEmpty bool, reason string) []evidence {
	list := e.require(evidenceListOf(evidenceShape{}, allowEmpty), reason).([]any)
	items := make([]evidence, len(list))
	for i, item := range list {
		items[i] = observed(fmt.Sprintf("%s[%d]", e.path, i), item)
	}
	return items
}

func (e evidence) text() string {
	return e.require(evidenceText, "is not a non-empty string").(string)
}

func (e evidence) integer() int64 {
	value := e.require(evidenceNumber, "is missing or is not an integer").(json.Number)
	number, err := value.Int64()
	if err != nil {
		e.unread("is not an integer")
	}
	return number
}

func (e evidence) boolean() bool {
	return e.require(evidenceBool, "is missing or is not a boolean").(bool)
}

func (e evidence) timestamp() time.Time {
	at, err := time.Parse(time.RFC3339Nano, e.text())
	if err != nil {
		e.unread("is not an RFC 3339 timestamp")
	}
	return at
}

func (e evidence) missing() bool {
	return !e.read(evidenceShape{presenceOnly: true}).present
}

func (e evidence) null() bool {
	read := e.read(evidenceShape{nullable: true})
	return read.readable && read.value == nil
}

func (e evidence) textList(allowEmpty bool, reason string) []string {
	items := e.items(allowEmpty, reason)
	texts := make([]string, 0, len(items))
	for _, item := range items {
		texts = append(texts, item.text())
	}
	return texts
}

func (e evidence) optionalText() string {
	if e.missing() {
		return ""
	}
	return e.text()
}

func (e evidence) optionalInteger() *int64 {
	if e.missing() || e.null() {
		return nil
	}
	return new(e.integer())
}

func (e evidence) parameterObject() evidence {
	if e.missing() {
		return observed(e.path, map[string]any{})
	}
	return e
}

func (e evidence) sortedList() evidence {
	read := e.read(evidenceListOf(evidenceShape{}, true))
	if !read.readable {
		return e
	}
	return observed(e.path, slices.SortedFunc(slices.Values(read.value.([]any)), func(a, b any) int {
		return strings.Compare(jsonValue(a), jsonValue(b))
	}))
}

func (e evidence) rendered() any {
	return e.read(evidenceShape{presenceOnly: true}).value
}

func (e evidence) display() string {
	return jsonValue(e.rendered())
}

func evidenceJSON(raw []byte) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	return readStrictJSONValue(decoder, nil, "")
}
