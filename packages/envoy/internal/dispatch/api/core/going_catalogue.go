package core

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"

	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

<<<<<<< refs/x/p316f
=======
var GoingCLIOnly = struct {
	Action, Argument string `json:"-" dispatch:"private"`
}{
	Action: "dispatch_issue_update", Argument: "remove_external_link",
}

>>>>>>> refs/x/c2real10
const (
	GoingWriteNoToolYet = "no dispatch tool performs it yet"

	GoingWriteLeftOutToolCall = "the write of a tool goingToolsLeftOut names"
)

// GoingRoute is one row of the server's table an action writes.
type GoingRoute struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`

	Path         map[string]string            `json:"-" dispatch:"private"`
	WhenArgument string                       `json:"-" dispatch:"private"`
	WhenValue    goingtools.Guard             `json:"-" dispatch:"private"`
	State        goingtools.State             `json:"-" dispatch:"private"`
	Members      map[string]goingtools.Member `json:"-" dispatch:"private"`
}

// GoingAction is one action an agent may propose: a dispatch tool that writes, with the
// description and the arguments the tool spec itself states.
type GoingAction struct {
	Action      string               `json:"action"`
	Description string               `json:"description"`
	Routes      []GoingRoute         `json:"routes"`
	Relations   []string             `json:"relations,omitempty"`
	Request     []toolspec.ToolField `json:"request"`
	Example     json.RawMessage      `json:"example"`
}

// GoingCatalogue is every action an agent may propose, read whole, at its /api/v2 rows.
type GoingCatalogue struct {
	ActionsForAPI []GoingAction   `json:"-" dispatch:"private"`
	ByAction      map[string]int  `json:"-" dispatch:"private"`
	ActionsV2     []GoingActionV2 `json:"-" dispatch:"private"`
}

// Actions is the catalogue in the order the tool specs state the tools.
func (c GoingCatalogue) Actions() []GoingAction {
	return c.ActionsForAPI
}

// Lookup is the action that name holds, and whether the catalogue holds one at all.
func (c GoingCatalogue) Lookup(name string) (GoingAction, bool) {
	index, held := c.ByAction[name]
	if !held {
		return GoingAction{}, false
	}
	return c.ActionsForAPI[index], true
}

type GoingActionV2 struct {
	Action      string               `json:"action"`
	Description string               `json:"description"`
	Routes      []GoingRouteV2       `json:"routes"`
	Relations   []string             `json:"relations,omitempty"`
	Request     []toolspec.ToolField `json:"request"`
	Example     json.RawMessage      `json:"example"`
}

type GoingRouteV2 struct {
	Method  string                     `json:"method"`
	Pattern string                     `json:"pattern"`
	Body    map[string]json.RawMessage `json:"body,omitempty"`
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
