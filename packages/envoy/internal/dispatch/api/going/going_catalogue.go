package going

import (
	"fmt"

	"net/http"

	"slices"
	"sort"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

var GoingToolsLeftOut = []struct{ Tool, Reason string }{
	{"dispatch_review", "a review records an approval or a changes request in a person's name"},
	{"dispatch_parent_approve", "a parent approval records the parent architect's own decision"},
	{"dispatch_answer", "an answer records a person's answer to an ask in their name"},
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

func goingToolsLeftOutReasons() string {
	reasons := make([]string, len(GoingToolsLeftOut))
	for index, left := range GoingToolsLeftOut {
		reasons[index] = left.Reason
	}
	return strings.Join(reasons, ", ") + ", and the loop that proposes operations must never propose any of them"
}

func mutatingRoutes(routes []core.ApiRoute) map[string]bool {
	mutating := make(map[string]bool, len(routes))
	for _, route := range routes {
		if route.Method == http.MethodGet || route.Version != core.ApiV2 {
			continue
		}
		mutating[route.Method+" "+route.Pattern] = true
	}
	return mutating
}

func servedAtV2(routes []core.ApiRoute) map[string]bool {
	served := make(map[string]bool, len(routes))
	for _, route := range routes {
		if route.Version == core.ApiV2 && !route.AtInternal() {
			served[route.Method+" "+route.Pattern] = true
		}
	}
	return served
}

// UnservedTools names each address that a tool of table calls and that routes do not serve under /api/v2.
func UnservedTools(routes []core.ApiRoute, table map[string][]goingtools.Route) []string {
	served := servedAtV2(routes)
	var unserved []string
	for tool, rows := range table {
		for _, row := range rows {
			if name := row.Method + " " + row.Pattern; !served[name] {
				unserved = append(unserved, fmt.Sprintf("the tool %s calls %s, which no module serves under /api/v2", tool, name))
			}
		}
	}
	slices.Sort(unserved)
	return slices.Compact(unserved)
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

// BuildGoingCatalogueWith is the catalogue of the tools of table over routes. It leaves out a tool that
// calls an address which none of routes has: a server composed of modules never starts with such a tool
// (UnservedTools), and one without modules serves no operation.
func BuildGoingCatalogueWith(routes []core.ApiRoute, table map[string][]goingtools.Route) (core.GoingCatalogue, error) {
	return buildGoingCatalogueOf(toolspec.DispatchTools, routes, table)
}

func buildGoingCatalogueOf(tools []toolspec.DispatchTool, routes []core.ApiRoute, table map[string][]goingtools.Route) (core.GoingCatalogue, error) {
	mutating := mutatingRoutes(routes)
	served, unserved := servedAtV2(routes), map[string]bool{}
	families := edgeFamilies()
	catalogue := core.GoingCatalogue{
		ActionsForAPI: make([]core.GoingAction, 0, len(table)),
		ByAction:      make(map[string]int, len(table)),
	}
	var refusals []string
	for _, tool := range tools {
		rows, writes := table[tool.Name]
		if !writes {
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
			name := row.Method + " " + row.Pattern
			switch {
			case !served[name]:
				unserved[tool.Name] = true
			case !mutating[name]:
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
		if unserved[tool.Name] {
			continue
		}
		catalogue.ByAction[tool.Name] = len(catalogue.ActionsForAPI)
		catalogue.ActionsForAPI = append(catalogue.ActionsForAPI, entry)
	}
	for name := range table {
		if _, held := catalogue.ByAction[name]; !held && !unserved[name] {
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
