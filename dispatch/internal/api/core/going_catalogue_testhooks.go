//go:build testhooks

package core

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/goingtools"
	"github.com/cybermonklabs/legion/dispatch/internal/toolspec"
)

// GoingDoer is the one thing a caller needs of an HTTP client, so a test watches what was sent
// and whether anything was sent at all.
type GoingDoer interface {
	Do(*http.Request) (*http.Response, error)
}

func CheckGoingArguments(fields []toolspec.ToolField, arguments goingtools.Arguments) string {
	declared := make(map[string]toolspec.ToolField, len(fields))
	for _, field := range fields {
		declared[field.Name] = field
	}
	for _, field := range fields {
		value, named := arguments[field.Name]
		if !named {
			if field.Required {
				return "argument " + strconv.Quote(field.Name) + " is required"
			}
			continue
		}
		if reason := CheckGoingValue(field, value); reason != "" {
			return "argument " + strconv.Quote(field.Name) + " " + reason
		}
	}
	names := make([]string, 0, len(arguments))
	for name := range arguments {
		if _, takes := declared[name]; !takes {
			names = append(names, strconv.Quote(name))
		}
	}
	if len(names) > 0 {
		sort.Strings(names)
		return "this action takes no argument " + strings.Join(names, ", ")
	}
	return ""
}

func CheckGoingValue(field toolspec.ToolField, value json.RawMessage) string {
	kind := goingtools.ArgumentKind(value)
	if kind == jsontext.KindNull {
		if field.Nullable {
			return ""
		}
		return "is null, which it may not be"
	}
	switch field.Kind {
	case toolspec.ToolFieldString:
		if kind != jsontext.KindString {
			return "must be a string"
		}
	case toolspec.ToolFieldEnum:
		if kind != jsontext.KindString || !slices.Contains(field.Values, goingtools.ArgumentText(value)) {
			return "must be one of " + strings.Join(field.Values, ", ")
		}
	case toolspec.ToolFieldNumber:
		if kind != jsontext.KindNumber {
			return "must be a number"
		}
	case toolspec.ToolFieldBoolean:
		if kind != jsontext.KindTrue && kind != jsontext.KindFalse {
			return "must be true or false"
		}
	case toolspec.ToolFieldArray:
		items, ok := goingtools.ArgumentList[json.RawMessage](value)
		if !ok {
			return "must be an array"
		}
		for index, item := range items {
			if reason := CheckGoingValue(*field.Item, item); reason != "" {
				return fmt.Sprintf("item %d %s", index, reason)
			}
		}
	case toolspec.ToolFieldObject:
		nested, ok := goingtools.ArgumentObject(value)
		if !ok {
			return "must be an object"
		}
		if reason := CheckGoingArguments(field.Fields, nested); reason != "" {
			return "holds no valid value: " + reason
		}
	case toolspec.ToolFieldAny:
	}
	return ""
}
