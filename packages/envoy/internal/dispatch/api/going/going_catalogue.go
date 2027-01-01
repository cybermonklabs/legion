package going

import (
	"fmt"
	"maps"

	"net/http"

	"slices"
	"sort"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"

	"encoding/json"
	"encoding/json/jsontext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"net/url"
)

var GoingToolsLeftOut = []struct{ Tool, Reason string }{
	{"dispatch_review", "a review records an approval or a changes request in a person's name"},
	{"dispatch_parent_approve", "a parent approval records the parent architect's own decision"},
	{"dispatch_answer", "an answer records a person's answer to an ask in their name"},
	{"dispatch_settle", "dispatch_settle, written by a person's credential, records that the person settled a proposal, which is the person's own call"},
	{"dispatch_state", "dispatch_state moves a node out of settled, which undoes a settle, or into gone, which is final"},
	{"dispatch_premortem_convert", "dispatch_premortem_convert retires a document once and moves its address to the lens it writes in its place"},
	{"dispatch_config", "dispatch_config changes project and deployment settings"},
	{"dispatch_artifact_rename", "dispatch_artifact_rename renames a document"},
	{"dispatch_accept_suggestion", "dispatch_accept_suggestion accepts a suggestion"},
	{"dispatch_reject_suggestion", "dispatch_reject_suggestion rejects a suggestion"},
	{"dispatch_reopen_comment", "dispatch_reopen_comment reopens a thread"},
	{"dispatch_api", "dispatch_api sends a request of any route of the table under /api/v1 and /api/v2, the writes the catalogue leaves out among them"},
	{"dispatch_issue_blocker_add", "dispatch_issue_blocker_add would send its blocked_by list as the body member of that name, since the catalogue's caller sends each argument as the member of its own name (GoingCaller.Do), and that member replaces the issue's whole list of blocked-by links"},
	{"dispatch_issue_blocker_remove", "dispatch_issue_blocker_remove would send its list the same way, so the catalogue has no action that changes an issue's blocked-by links"},
}

func goingToolsLeftOutNames() string {
	tools := make([]string, len(GoingToolsLeftOut))
	for index, left := range GoingToolsLeftOut {
		tools[index] = left.Tool
	}
	return checkkit.JoinAnd(tools)
}

func goingToolsAwaitingV2() string {
	var tools []string
	for _, tool := range toolspec.DispatchTools {
		if rows, writes := goingtools.WritesV2()[tool.Name]; writes && len(rows) == 0 {
			tools = append(tools, tool.Name)
		}
	}
	if len(tools) == 0 {
		return ""
	}
	return ", and not " + checkkit.JoinAnd(tools) + ", which this catalogue binds to no /api/v2 route yet"
}

func goingToolsLeftOutReasons() string {
	reasons := make([]string, len(GoingToolsLeftOut))
	for index, left := range GoingToolsLeftOut {
		reasons[index] = left.Reason
	}
	return strings.Join(reasons, ", ") + ", and the loop that proposes operations must never propose any of them"
}

func callableRoutes(routes []core.ApiRoute) (CallList, map[goingtools.Address][]string) {
	callable, cases := CallList{}, map[goingtools.Address][]string{}
	for _, route := range routes {
		if route.Version != core.ApiV2 {
			continue
		}
		if !route.HasCases() {
			callable[addressOf(route)] = true
			continue
		}
		if calledAsItsEntry(route) {
			callable[addressOf(route)] = true
		} else {
			cases[addressOf(route)] = slices.Sorted(maps.Keys(route.Cases))
		}
		for name := range route.Cases {
			address := addressOf(route)
			address.Case = name
			callable[address] = true
		}
	}
	return callable, cases
}

func calledAsItsEntry(route core.ApiRoute) bool {
	return route.By.Pick == nil && slices.ContainsFunc(route.Entries, func(entry core.CaseEntry) bool {
		return !entry.DryRun && addressOf(entry.Route) == addressOf(route)
	})
}

func edgeFamilies() []string {
	return append(slices.Clone(blockwire.GraphEdgeKinds), pmdoc.LinkKinds()...)
}

func goingPlaceholders(pattern string) []string {
	var placeholders []string
	for rest := pattern; ; {
		opened := strings.Index(rest, "{")
		if opened < 0 {
			return placeholders
		}
		rest = rest[opened+1:]
		closed := strings.Index(rest, "}")
		if closed < 0 {
			return placeholders
		}
		placeholders = append(placeholders, rest[:closed])
		rest = rest[closed+1:]
	}
}

func BuildGoingCatalogueWith(routes []core.ApiRoute, table map[string][]goingtools.Route) (core.GoingCatalogue, error) {
	callable, cases := callableRoutes(routes)
	families := edgeFamilies()
	catalogue := core.GoingCatalogue{
		ActionsForAPI: make([]core.GoingAction, 0, len(table)),
		ByAction:      make(map[string]int, len(table)),
	}
	awaiting := map[string]bool{}
	var refusals []string
	for _, tool := range toolspec.DispatchTools {
		rows, writes := table[tool.Name]
		if !writes {
			continue
		}
		if len(rows) == 0 {
			awaiting[tool.Name] = true
			continue
		}
		takes := make(map[string]bool, len(tool.Arguments))
		for _, argument := range tool.Arguments {
			takes[argument.Name] = true
		}
		entry := core.GoingAction{
			Action:      tool.Name,
			Description: tool.Description,
			Routes:      make([]core.GoingRoute, 0, len(rows)),
			Request:     tool.Arguments,
			Example:     tool.Example,
		}
		for _, row := range rows {
			name := row.Address().String()
			switch names := cases[row.Address()]; {
			case len(names) > 0:
				refusals = append(refusals, fmt.Sprintf("%s: %s is a route with cases (%s), and the row names none", tool.Name, name, strings.Join(names, ", ")))
			case !callable[row.Address()]:
				refusals = append(refusals, fmt.Sprintf("%s: %s is no row of the route table", tool.Name, name))
			case row.Method == http.MethodGet:
				refusals = append(refusals, fmt.Sprintf("%s: %s is no write of the route table", tool.Name, name))
			}
			for _, placeholder := range goingPlaceholders(row.Pattern) {
				if _, bound := row.Path[placeholder]; !bound {
					refusals = append(refusals, fmt.Sprintf("%s: %s binds nothing to {%s}", tool.Name, name, placeholder))
				}
			}
			for placeholder, argument := range row.Path {
				if !strings.Contains(row.Pattern, "{"+placeholder+"}") {
					refusals = append(refusals, fmt.Sprintf("%s: %s has no placeholder {%s}", tool.Name, name, placeholder))
				}
				if argument != goingtools.CallerSession && !takes[argument] {
					refusals = append(refusals, fmt.Sprintf("%s: {%s} is bound to %q, which is no argument of the tool", tool.Name, placeholder, argument))
				}
			}
			if row.WhenArgument != "" && !takes[row.WhenArgument] {
				refusals = append(refusals, fmt.Sprintf("%s: %s is picked by %q, which is no argument of the tool", tool.Name, name, row.WhenArgument))
			}
			for argument, member := range row.Members {
				if !takes[argument] {
					refusals = append(refusals, fmt.Sprintf("%s: %s maps %q to a body member, which is no argument of the tool", tool.Name, name, argument))
				}
				if (member.To == "") == (member.Unsent == "") || (member.Joins && !strings.Contains(member.To, ".")) || (member.List && member.To == "") {
					refusals = append(refusals, fmt.Sprintf("%s: %s says of %q neither or both of a member it is sent as and why it is unsent, "+
						"joins it to no object's member, or sends it as a list at no member", tool.Name, name, argument))
				}
			}
			if row.State != "" && takes["state"] {
				refusals = append(refusals, fmt.Sprintf("%s: %s fixes the body member \"state\", which is an argument of the tool", tool.Name, name))
			}
			for _, relation := range row.Relations {
				if !slices.Contains(families, relation) {
					refusals = append(refusals, fmt.Sprintf("%s: relation %q is neither a structural edge kind (%s) nor a block[] attribute (%s)",
						tool.Name, relation, strings.Join(blockwire.GraphEdgeKinds, ", "), strings.Join(pmdoc.LinkKinds(), ", ")))
				}
				if !slices.Contains(entry.Relations, relation) {
					entry.Relations = append(entry.Relations, relation)
				}
			}
			entry.Routes = append(entry.Routes, core.GoingRoute{
				Method:       row.Method,
				Pattern:      row.Pattern,
				Path:         row.Path,
				WhenArgument: row.WhenArgument,
				WhenValue:    row.WhenValue,
				State:        row.State,
				Members:      row.Members,
			})
		}
		catalogue.ByAction[tool.Name] = len(catalogue.ActionsForAPI)
		catalogue.ActionsForAPI = append(catalogue.ActionsForAPI, entry)
	}
	for name := range table {
		if _, held := catalogue.ByAction[name]; !held && !awaiting[name] {
			refusals = append(refusals, name+": no dispatch tool of that name (packages/contracts/src/dispatch-tools.ts)")
		}
	}
	if len(refusals) > 0 {
		sort.Strings(refusals)
		return core.GoingCatalogue{}, fmt.Errorf("%d catalogue entry problem(s):\n%s", len(refusals), strings.Join(refusals, "\n"))
	}
	catalogue.ActionsV2 = goingActionsV2(catalogue)
	return catalogue, nil
}

func goingActionsV2(catalogue core.GoingCatalogue) []core.GoingActionV2 {
	actions := make([]core.GoingActionV2, len(catalogue.ActionsForAPI))
	for index, action := range catalogue.ActionsForAPI {
		routes := make([]core.GoingRouteV2, len(action.Routes))
		for at, route := range action.Routes {
			routes[at] = core.GoingRouteV2{Method: route.Method, Pattern: route.Pattern}
			if route.State != "" {
				routes[at].Body = goingtools.Arguments{"state": goingtools.ArgumentString(string(route.State))}
			}
		}
		actions[index] = core.GoingActionV2{
			Action: action.Action, Description: action.Description, Routes: routes,
			Relations: action.Relations, Request: action.Request, Example: action.Example,
		}
	}
	return actions
}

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
	case !core.VisibleText(arguments.Text("reason")):
		return "an ended close's reason needs a visible character, a letter, digit, punctuation mark or symbol: " +
			"Dispatch records it on the cancelled close for the person who reads why the work ended."
	}
	return ""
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
