package core

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

const GoingCataloguePath = "/api/v1/going/catalogue"

var GoingCLIOnly = struct {
	Action, Argument string `json:"-" dispatch:"private"`
}{
	Action: "dispatch_issue_update", Argument: "remove_external_link",
}

const (
	GoingWriteNoToolYet     = "no dispatch tool performs it yet"
	GoingWriteProjectAccess = "who may see a project, and its members, is an owner's or an administrator's own decision"

	GoingWriteReadAsPost = "a read sent as a POST, which writes nothing"

	GoingWriteLeftOutToolCall = "the write of a tool goingToolsLeftOut names"
)

// GoingRoute is one row of the server's table an action writes, as the catalogue serves it.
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

// GoingCatalogue is every action an agent may propose, read whole, at the rows of one version of
// the API.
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

// GoingDoer is the one thing a caller needs of an HTTP client, so a test watches what was sent
// and whether anything was sent at all.
type GoingDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// GoingArgumentError is the refusal of a call the action's own schema does not accept, raised
// before any request.
type GoingArgumentError struct {
	Action string
	Reason string
}

func (e GoingArgumentError) Error() string {
	return fmt.Sprintf("%s: %s", e.Action, e.Reason)
}

func GoingRequestBody(entry GoingAction, route GoingRoute, arguments goingtools.Arguments) goingtools.Arguments {
	unsent := make(map[string]bool, len(route.Path))
	for _, argument := range route.Path {
		unsent[argument] = true
	}
	for _, row := range entry.Routes {
		if row.WhenArgument != "" && row.WhenValue != nil {
			unsent[row.WhenArgument] = true
		}
	}
	body := goingtools.Arguments{}
	for _, field := range entry.Request {
		parent, _, nested := strings.Cut(route.Members[field.Name].To, ".")
		if _, given := arguments[field.Name]; field.Required && nested && !given {
			body[parent] = goingtools.Arguments{}.JSON()
		}
	}
	var joining []string
	for name, value := range arguments {
		member, mapped := route.Members[name]
		switch {
		case mapped && member.Joins:
			joining = append(joining, name)
		case mapped && member.To != "":
			setGoingMember(body, member.To, member.Sent(value))
		case !mapped && !unsent[name]:
			body[name] = value
		}
	}
	for _, name := range joining {
		if member := route.Members[name]; GoingJoinStarted(body, member.To) {
			setGoingMember(body, member.To, member.Sent(arguments[name]))
		}
	}
	if route.State != "" {
		body["state"] = goingtools.ArgumentString(string(route.State))
	}
	return body
}

func GoingJoinStarted(body goingtools.Arguments, to string) bool {
	parent, _, _ := strings.Cut(to, ".")
	return goingtools.ArgumentKind(body[parent]) == jsontext.KindBeginObject
}

func setGoingMember(body goingtools.Arguments, path string, value json.RawMessage) {
	name, rest, nested := strings.Cut(path, ".")
	if nested {
		object, held := goingtools.ArgumentObject(body[name])
		if !held {
			object = goingtools.Arguments{}
		}
		setGoingMember(object, rest, value)
		value = object.JSON()
	}
	body[name] = value
}

var goingOneOfArguments = map[string][]string{
	"dispatch_follow":   {"ask", "comment"},
	"dispatch_unfollow": {"ask", "comment"},
}

func CheckGoingOneOf(action string, arguments goingtools.Arguments) string {
	set, ruled := goingOneOfArguments[action]
	if !ruled {
		return ""
	}
	named := 0
	for _, argument := range set {
		if _, held := arguments[argument]; held {
			named++
		}
	}
	if named == 1 {
		return ""
	}
	return fmt.Sprintf("name exactly one of %s; this call names %d", strings.Join(set, " and "), named)
}

var endedCloseArguments = []string{"issue", "ended", "status", "reason", "expected_sequence"}

// CheckGoingEndedClose is the dispatch command's refusal of an ended close whose arguments it does
// not send, or "" where the call keeps the command's rule.
func CheckGoingEndedClose(action string, arguments goingtools.Arguments) string {
	if action != "dispatch_issue_update" || !arguments.Picks("ended", goingtools.GuardTrue{}) {
		return ""
	}
	var sequence int64
	sequenced := json.Unmarshal(arguments["expected_sequence"], &sequence) == nil && sequence >= 1
	alone := true
	for name := range arguments {
		option := name == "include_children" || name == "unlink_children"
		alone = alone && (slices.Contains(endedCloseArguments, name) || option && !arguments.Picks(name, goingtools.GuardTrue{}))
	}
	_, reasoned := arguments["reason"]
	switch {
	case arguments.Text("status") != "done" || !reasoned || !sequenced || !alone:
		return "ended goes with status done, reason and expected_sequence alone, and without folded_into: an ended close sends one close request " +
			"to Dispatch for work that was abandoned or superseded, and names no carrier. Use folded_into alone for a fold, and send other fields in a call of their own."
	case !visibleText(arguments.Text("reason")):
		return "an ended close's reason needs a visible character, a letter, digit, punctuation mark or symbol: " +
			"Dispatch records it on the cancelled close for the person who reads why the work ended."
	}
	return ""
}

func ChooseGoingRoute(entry GoingAction, arguments goingtools.Arguments, session string) (GoingRoute, string, bool) {
	for _, route := range entry.Routes {
		if route.WhenArgument != "" && !arguments.Picks(route.WhenArgument, route.WhenValue) {
			continue
		}
		path, filled := route.Pattern, true
		for placeholder, argument := range route.Path {
			value := session
			if argument != goingtools.CallerSession {
				value = arguments.Text(argument)
			}
			if value == "" {
				filled = false
				break
			}
			path = strings.ReplaceAll(path, "{"+placeholder+"}", url.PathEscape(value))
		}
		if filled {
			return route, path, true
		}
	}
	return GoingRoute{}, "", false
}

func GoingNoRouteReason(entry GoingAction) string {
	wants := make([]string, 0, len(entry.Routes))
	for _, route := range entry.Routes {
		named := make([]string, 0, len(route.Path))
		for _, argument := range route.Path {
			if argument == goingtools.CallerSession {
				argument = "the calling session"
			}
			named = append(named, argument)
		}
		sort.Strings(named)
		want := route.Method + " " + route.Pattern
		if len(named) > 0 {
			want += " needs " + strings.Join(named, ", ")
		}
		if route.WhenValue != nil {
			want += fmt.Sprintf(" with %s %v", route.WhenArgument, route.WhenValue)
		} else if route.WhenArgument != "" {
			want += " with " + route.WhenArgument
		}
		wants = append(wants, want)
	}
	return "these arguments name no route of this action: " + strings.Join(wants, "; ")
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
