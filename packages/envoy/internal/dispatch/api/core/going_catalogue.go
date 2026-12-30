package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

const (
	GoingCataloguePath = "/api/v1/going/catalogue"
	goingActionsPath   = "/api/v2/going-actions"
)

var GoingCLIOnly = struct {
	Action, Argument, command string `json:"-" dispatch:"private"`
}{
	Action: "dispatch_issue_update", Argument: "remove_external_link", command: "dispatch issue-update --remove-external-link",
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
	WhenValue    any                          `json:"-" dispatch:"private"`
	Body         map[string]any               `json:"-" dispatch:"private"`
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
	Version       ApiVersion      `json:"-" dispatch:"private"`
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
	Method  string         `json:"method"`
	Pattern string         `json:"pattern"`
	Body    map[string]any `json:"body,omitempty"`
}

// GoingDoer is the one thing a caller needs of an HTTP client, so a test watches what was sent
// and whether anything was sent at all.
type GoingDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// GoingCaller performs an action an agent already chose. It holds the catalogue to the proposal
// before it builds anything: an action the catalogue does not hold, a call the action's schema
// refuses, and a call no row of the action takes, each answer an error of their own with no
// request made. A call that names an argument only the dispatch command performs is answered
// 400 GOING_INPUT, also with no request made (Do).
type GoingCaller struct {
	Catalogue GoingCatalogue
	BaseURL   string
	Session   string
	Run       string
	Doer      GoingDoer
}

// GoingUnknownActionError is the refusal of an action the catalogue does not hold. It is the
// caller's own error, raised before any request: there is nothing to send, since nothing names
// what to send it to. List is the route that lists every action of that catalogue.
type GoingUnknownActionError struct {
	Action string
	List   string
}

func (e GoingUnknownActionError) Error() string {
	return fmt.Sprintf("%q is no action of the catalogue: GET %s lists every action", e.Action, e.List)
}

func (c GoingCatalogue) list() string {
	if c.Version == ApiV2 {
		return goingActionsPath
	}
	return GoingCataloguePath
}

// GoingArgumentError is the refusal of a call the action's own schema does not accept, raised
// before any request for the same reason.
type GoingArgumentError struct {
	Action string
	Reason string
}

func (e GoingArgumentError) Error() string {
	return fmt.Sprintf("%s: %s", e.Action, e.Reason)
}

// Do performs one catalogue action with the arguments given: the action's first row the call
// fills (chooseGoingRoute) takes its path from the arguments its placeholders name, and every
// other argument becomes the request's JSON body, beside the row's fixed body part where it has
// one. Nothing is sent until the catalogue holds the action and the tool's own schema accepts the
// call. An argument naming a document by slug is the caller's to resolve to the id a row's path
// takes. Every action of the catalogue writes, so every request Do sends names the caller's Run,
// where it has one.
//
// On the /api/v2 catalogue an argument that picks a fixed value among an action's rows is not
// sent: the row it picked, its method and its fixed body, already says what the argument said.
// An argument whose presence picks the row goes in its body. The /api/v1 rows are sent every argument their
// path does not take, as they always were.
//
// An argument only the dispatch command performs (goingCLIOnly) is refused 400 GOING_INPUT before
// any request instead of being forwarded as a field the route ignores.
func (c GoingCaller) Do(ctx context.Context, action string, arguments map[string]any) (*http.Response, error) {
	entry, held := c.Catalogue.Lookup(action)
	if !held {
		return nil, GoingUnknownActionError{Action: action, List: c.Catalogue.list()}
	}
	if _, named := arguments[GoingCLIOnly.Argument]; action == GoingCLIOnly.Action && named {
		response := httptest.NewRecorder()
		WriteVersionedError(response, c.Catalogue.Version, apicode.GoingInput, 0,
			GoingCLIOnly.Argument+" is CLI-only. Use "+GoingCLIOnly.command+".")
		return response.Result(), nil
	}
	if reason := CheckGoingArguments(entry.Request, arguments); reason != "" {
		return nil, GoingArgumentError{Action: action, Reason: reason}
	}
	if reason := CheckGoingOneOf(action, arguments); reason != "" {
		return nil, GoingArgumentError{Action: action, Reason: reason}
	}
	route, path, chosen := ChooseGoingRoute(entry, arguments, c.Session)
	if !chosen {
		return nil, GoingArgumentError{Action: action, Reason: GoingNoRouteReason(entry)}
	}
	encoded, err := json.Marshal(GoingRequestBody(entry, route, arguments, c.Catalogue.Version))
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", action, err)
	}
	request, err := http.NewRequestWithContext(ctx, route.Method, c.BaseURL+path, bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if c.Run != "" {
		request.Header.Set(contracts.GoingRunHeader, c.Run)
	}
	return c.Doer.Do(request)
}

func GoingRequestBody(entry GoingAction, route GoingRoute, arguments map[string]any, version ApiVersion) map[string]any {
	unsent := make(map[string]bool, len(route.Path))
	for _, argument := range route.Path {
		unsent[argument] = true
	}
	if version == ApiV2 {
		for _, row := range entry.Routes {
			if row.WhenArgument != "" && row.WhenValue != nil {
				unsent[row.WhenArgument] = true
			}
		}
	}
	body := map[string]any{}
	if value, given := arguments["ref"]; entry.Action == "dispatch_edit_ask" && given && value == nil {
		arguments = maps.Clone(arguments)
		arguments["ref"] = ""
	}
	for _, field := range entry.Request {
		parent, _, nested := strings.Cut(route.Members[field.Name].To, ".")
		if _, given := arguments[field.Name]; field.Required && nested && !given {
			body[parent] = map[string]any{}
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
		member := route.Members[name]
		if !GoingJoinStarted(body, member.To) {
			continue
		}
		parent, rest, _ := strings.Cut(member.To, ".")
		object := body[parent].(map[string]any)
		if _, given := arguments[parent]; given {
			object = maps.Clone(object)
			body[parent] = object
		}
		setGoingMember(object, rest, member.Sent(arguments[name]))
	}
	for member, value := range route.Body {
		body[member] = value
	}
	return body
}

func GoingJoinStarted(body map[string]any, to string) bool {
	parent, _, _ := strings.Cut(to, ".")
	_, started := body[parent].(map[string]any)
	return started
}

func setGoingMember(body map[string]any, path string, value any) {
	for {
		name, rest, nested := strings.Cut(path, ".")
		if !nested {
			body[name] = value
			return
		}
		object, held := body[name].(map[string]any)
		if !held {
			object = map[string]any{}
			body[name] = object
		}
		body, path = object, rest
	}
}

var goingOneOfArguments = map[string][]string{
	"dispatch_follow":   {"ask", "comment"},
	"dispatch_unfollow": {"ask", "comment"},
}

func CheckGoingOneOf(action string, arguments map[string]any) string {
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

func ChooseGoingRoute(entry GoingAction, arguments map[string]any, session string) (GoingRoute, string, bool) {
	for _, route := range entry.Routes {
		if route.WhenArgument != "" {
			value, present := arguments[route.WhenArgument]
			if !present || value == nil || (route.WhenValue != nil && value != route.WhenValue) {
				continue
			}
		}
		path, filled := route.Pattern, true
		for placeholder, argument := range route.Path {
			value := session
			if argument != goingtools.CallerSession {
				named, held := arguments[argument]
				text, isText := named.(string)
				if !held || !isText {
					filled = false
					break
				}
				value = text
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

func CheckGoingArguments(fields []toolspec.ToolField, arguments map[string]any) string {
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

func CheckGoingValue(field toolspec.ToolField, value any) string {
	if value == nil {
		if field.Nullable {
			return ""
		}
		return "is null, which it may not be"
	}
	switch field.Kind {
	case toolspec.ToolFieldString:
		if _, ok := value.(string); !ok {
			return "must be a string"
		}
	case toolspec.ToolFieldEnum:
		text, ok := value.(string)
		if !ok || !slices.Contains(field.Values, text) {
			return "must be one of " + strings.Join(field.Values, ", ")
		}
	case toolspec.ToolFieldNumber:
		switch value.(type) {
		case float64, float32, int, int64, json.Number:
		default:
			return "must be a number"
		}
	case toolspec.ToolFieldBoolean:
		if _, ok := value.(bool); !ok {
			return "must be true or false"
		}
	case toolspec.ToolFieldArray:
		items, ok := value.([]any)
		if !ok {
			return "must be an array"
		}
		for index, item := range items {
			if reason := CheckGoingValue(*field.Item, item); reason != "" {
				return fmt.Sprintf("item %d %s", index, reason)
			}
		}
	case toolspec.ToolFieldObject:
		nested, ok := value.(map[string]any)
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
