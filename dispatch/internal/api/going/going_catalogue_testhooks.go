//go:build testhooks

package going

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/goingtools"
)

var GoingCLIOnly = struct {
	Action, Argument string `json:"-" dispatch:"private"`
}{
	Action: "dispatch_issue_update", Argument: "remove_external_link",
}

func GoingRequestBody(entry core.GoingAction, route core.GoingRoute, arguments goingtools.Arguments) goingtools.Arguments {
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

func ChooseGoingRoute(entry core.GoingAction, arguments goingtools.Arguments, session string) (core.GoingRoute, string, bool) {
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
	return core.GoingRoute{}, "", false
}

func GoingNoRouteReason(entry core.GoingAction) string {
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
