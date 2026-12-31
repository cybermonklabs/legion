package going

import (
	"fmt"

	"net/http"

	"slices"
	"sort"

	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/blockwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/toolspec"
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
	return core.JoinAnd(tools)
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
	return ", and not " + core.JoinAnd(tools) + ", whose /api/v1 routes have no /api/v2 route yet"
}

func goingToolsLeftOutReasons() string {
	reasons := make([]string, len(GoingToolsLeftOut))
	for index, left := range GoingToolsLeftOut {
		reasons[index] = left.Reason
	}
	return strings.Join(reasons, ", ") + ", and the loop that proposes operations must never propose any of them"
}

func mutatingRoutes(routes []core.ApiRoute, version core.ApiVersion) map[string]bool {
	mutating := make(map[string]bool, len(routes))
	for _, route := range routes {
		if route.Method == http.MethodGet || route.Version != version {
			continue
		}
		mutating[route.Method+" "+route.Pattern] = true
	}
	return mutating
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

func BuildGoingCatalogueWith(routes []core.ApiRoute, version core.ApiVersion, table map[string][]goingtools.Route, refusals []string) (core.GoingCatalogue, error) {
	mutating := mutatingRoutes(routes, version)
	served := make(map[string]bool, len(routes))
	for _, route := range routes {
		if route.Version == version {
			served[route.Method+" "+route.Pattern] = true
		}
	}
	families := edgeFamilies()
	catalogue := core.GoingCatalogue{
		ActionsForAPI: make([]core.GoingAction, 0, len(table)),
		ByAction:      make(map[string]int, len(table)),
	}
	awaiting := map[string]bool{}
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
			name := row.Method + " " + row.Pattern
			switch {
			case !served[name]:
				refusals = append(refusals, fmt.Sprintf("%s: %s is no row of the route table", tool.Name, name))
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
	if version == core.ApiV2 {
		catalogue.ActionsV2 = goingActionsV2(catalogue)
	}
	return catalogue, nil
}

type goingCatalogueBody struct {
	Total   int                `json:"total"`
	Actions []core.GoingAction `json:"actions"`
}

func (s *Server) getGoingCatalogue(w http.ResponseWriter, r *http.Request) {
	actions := s.Going.Actions()
	core.WriteJSON(w, http.StatusOK, goingCatalogueBody{Total: len(actions), Actions: actions})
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
