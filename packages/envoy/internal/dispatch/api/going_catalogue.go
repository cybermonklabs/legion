package api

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
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

const (
	goingCataloguePath = "/api/v1/going/catalogue"
	goingActionsPath   = "/api/v2/going-actions"
)

var goingCLIOnly = struct{ action, argument, command string }{
	action: "dispatch_issue_update", argument: "remove_external_link", command: "dispatch issue-update --remove-external-link",
}

var goingToolsLeftOut = []struct{ Tool, Reason string }{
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
	{"dispatch_api", "dispatch_api sends a request of any route of the table under /api/v1, the writes the catalogue leaves out among them"},
	{"dispatch_issue_blocker_add", "dispatch_issue_blocker_add would send its blocked_by list as the body member of that name, since the catalogue's caller sends each argument as the member of its own name (GoingCaller.Do), and that member replaces the issue's whole list of blocked-by links"},
	{"dispatch_issue_blocker_remove", "dispatch_issue_blocker_remove would send its list the same way, so the catalogue has no action that changes an issue's blocked-by links"},
}

const (
	goingWriteNoToolYet       = "no dispatch tool performs it yet"
	goingWriteProjectAccess   = "who may see a project, and its members, is an owner's or an administrator's own decision"
	goingWriteArchitecture    = "dispatch_config's write of which repositories' architecture model a project holds"
	goingWriteProvenSessions  = "dispatch_config's write, which turns a check of a project on or off"
	goingWriteSpecSources     = "dispatch_config's write of which repositories' approved spec a project holds"
	goingWriteReview          = "a review records an approval or a changes request in a person's name"
	goingWriteReadAsPost      = "a read sent as a POST, which writes nothing"
	goingWriteLegionRecord    = "the Legion daemon's record of the issue's workflow, which its session alone writes"
	goingWriteLeftOutToolCall = "the write of a tool goingToolsLeftOut names"
	goingWritePushDevice      = "a signed-in browser's own push subscription, which it makes and ends itself and no agent's command does"
	goingWritePrivacyAck      = "a listed store acknowledges the project's privacy revision itself, which no agent's command does"
)

func goingToolsLeftOutNames() string {
	tools := make([]string, len(goingToolsLeftOut))
	for index, left := range goingToolsLeftOut {
		tools[index] = left.Tool
	}
	return joinAnd(tools)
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
	return ", and not " + joinAnd(tools) + ", whose /api/v1 routes have no /api/v2 route yet"
}

func goingToolsLeftOutReasons() string {
	reasons := make([]string, len(goingToolsLeftOut))
	for index, left := range goingToolsLeftOut {
		reasons[index] = left.Reason
	}
	return strings.Join(reasons, ", ") + ", and the loop that proposes operations must never propose any of them"
}

type goingToolRoute struct {
	Route        RouteRef
	Path         map[string]string
	WhenArgument string
	WhenValue    any
	Relations    []string
	Members      map[string]goingtools.Member
}

var goingToolRoutes = map[string][]goingToolRoute{
	"dispatch_issue": {{
		Route: routePostV1Issues, Path: map[string]string{},
		Relations: []string{"child_of", "blocked_by", "affects", "mentions"},
	}},
	"dispatch_issue_update": {
		{
			Route: routePostV1IssuesKeyStatusChange,
			Path:  map[string]string{"key": "issue"}, WhenArgument: optionIncludeChildren, WhenValue: true,
			Relations: []string{"child_of"},
		},
		{
			Route: routePostV1IssuesKeyStatusChange,
			Path:  map[string]string{"key": "issue"}, WhenArgument: optionUnlinkChildren, WhenValue: true,
			Relations: []string{"child_of"},
		},
		{
			Route:     routePatchV1IssuesKey,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"child_of", "affects"},
			Members:   map[string]goingtools.Member{"before": {To: "rank.before"}, "after": {To: "rank.after"}},
		},
	},
	"dispatch_claim": {
		{
			Route: routeDeleteV1IssuesKeyClaim,
			Path:  map[string]string{"key": "issue"}, WhenArgument: "release", WhenValue: true,
		},
		{
			Route: routePostV1IssuesKeyClaim,
			Path:  map[string]string{"key": "issue"},
		},
	},
	"dispatch_ask": {
		{
			Route:     routePostV1IssuesKeyAsks,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
		{
			Route:     routePostV1ArtifactsIdAsks,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
	},
	"dispatch_edit_ask": {{
		Route: routePatchV1AsksId,
		Path:  map[string]string{"id": "ask"}, Relations: []string{"mentions"},
	}},
	"dispatch_resolve_ask": {{
		Route: routePostV1AsksIdResolve,
		Path:  map[string]string{"id": "ask"},
	}},
	"dispatch_resolve_comment": {{
		Route: routePostV1CommentsIdResolve,
		Path:  map[string]string{"id": "comment"},
	}},
	"dispatch_follow": {
		{
			Route:     routePutV1AsksIdFollowersSessionId,
			Path:      map[string]string{"id": "ask", "session_id": goingtools.CallerSession},
			Relations: []string{"followed_by"},
		},
		{
			Route: routePutV1CommentsIdFollowersSessionId,
			Path:  map[string]string{"id": "comment", "session_id": goingtools.CallerSession},
		},
	},
	"dispatch_unfollow": {
		{
			Route:     routeDeleteV1AsksIdFollowersSessionId,
			Path:      map[string]string{"id": "ask", "session_id": goingtools.CallerSession},
			Relations: []string{"followed_by"},
		},
		{
			Route: routeDeleteV1CommentsIdFollowersSessionId,
			Path:  map[string]string{"id": "comment", "session_id": goingtools.CallerSession},
		},
	},
	"dispatch_comment": {
		{
			Route:     routePostV1IssuesKeyComments,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
		{
			Route:     routePostV1ArtifactsIdComments,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
	},
	"dispatch_suggest": {
		{
			Route:     routePostV1IssuesKeyComments,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
		{
			Route:     routePostV1ArtifactsIdComments,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
	},
	"dispatch_edit_comment": {{
		Route: routePatchV1CommentsId,
		Path:  map[string]string{"id": "comment"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_comment": {{
		Route: routeDeleteV1CommentsId,
		Path:  map[string]string{"id": "comment"},
	}},
	"dispatch_message": {
		{
			Route:     routePostV1IssuesKeyMessages,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"replies_to", "mentions"},
		},
		{
			Route:     routePostV1MessagesIdReply,
			Path:      map[string]string{"id": "in_reply_to"},
			Relations: []string{"replies_to", "mentions"},
		},
	},
	"dispatch_edit_message": {{
		Route: routePatchV1MessagesId,
		Path:  map[string]string{"id": "message"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_message": {{
		Route: routeDeleteV1MessagesId,
		Path:  map[string]string{"id": "message"},
	}},
	"dispatch_send_to_agent": {{
		Route: routePostV1AgentsSessionIdMessages,
		Path:  map[string]string{"session_id": "session"}, Relations: []string{"replies_to"},
	}},
	"dispatch_doc_edit": {
		{
			Route:     routePostV1IssuesKeyArtifactsSlugEdits,
			Path:      map[string]string{"key": "issue", "slug": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
		{
			Route:     routePostV1ProjectsKeyArtifactsSlugEdits,
			Path:      map[string]string{"key": "project", "slug": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
		{
			Route:     routePostV1ArtifactsIdEdits,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
	},
	"dispatch_request_approval": {{
		Route: routePostV1ArtifactsIdApprovalRequests,
		Path:  map[string]string{"id": "artifact"}, Relations: []string{"owned_by"},
	}},
	"dispatch_plan_approve": {{
		Route: routePostV1ArtifactsIdPlanReviews,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_result": {
		{
			Route: routePostV1ResultsIdRetract,
			Path:  map[string]string{"id": "retract"},
		},
		{
			Route: routePostIssuesKeyResultCarries,
			Path:  map[string]string{"key": "issue"}, WhenArgument: "carried_from",
		},
		{
			Route: routePostV1IssuesKeyResults,
			Path:  map[string]string{"key": "issue"},
		},
	},
	"dispatch_deploy": {{Route: routePostV1Deploys}},
	"dispatch_artifact": {
		{
			Route:     routePostV1IssuesKeyArtifacts,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"attached_to", "mentions"},
		},
		{
			Route:     routePostV1ProjectsKeyArtifacts,
			Path:      map[string]string{"key": "project"},
			Relations: []string{"mentions"},
		},
		{
			Route: routePostV1AgentsSessionIdArtifacts,
			Path:  map[string]string{"session_id": goingtools.CallerSession},
		},
	},
	"dispatch_artifact_delete": {{
		Route: routeDeleteV1ArtifactsId,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_artifact_restore": {{
		Route: routePostArtifactsIdRestores,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_project": {{
		Route: routePostV1Projects, Path: map[string]string{},
	}},
	"dispatch_architecture_sync": {{
		Route: routePostV1ProjectsKeyArchitectureSourcesSync,
		Path:  map[string]string{"key": "project"}, Relations: []string{"depends_on", "affects"},
	}},
	"dispatch_handoff_write": {{
		Route: routePostV1IssuesKeyHandoffsPhase,
		Path:  map[string]string{"key": "issue", "phase": "phase"},
	}},
	"dispatch_lens": {{
		Route:     routePostV1IssuesKeyLenses,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "has_kind", "triggered_by", "authored_by"},
	}},
	"dispatch_finding": {{
		Route:     routePostV1IssuesKeyNodesIdFindings,
		Path:      map[string]string{"key": "issue", "id": "lens"},
		Relations: []string{"part_of", "authored_by"},
	}},
	"dispatch_risk": {{
		Route:     routePostV1IssuesKeyRisks,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "prevented_by", "authored_by"},
	}},
	"dispatch_constraint": {{
		Route:     routePostV1IssuesKeyConstraints,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "authored_by"},
	}},
	"dispatch_pointer": {{
		Route:     routePostV1IssuesKeyNodesIdPointers,
		Path:      map[string]string{"key": "issue", "id": "node"},
		Relations: graphstore.PointerKinds(),
	}},
}

// GoingRoute is one row of the server's table an action writes, as the catalogue serves it.
type GoingRoute struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`

	path         map[string]string
	whenArgument string
	whenValue    any
	body         map[string]any
	members      map[string]goingtools.Member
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
	actions   []GoingAction
	byAction  map[string]int
	version   apiVersion
	actionsV2 []goingActionV2
}

// Actions is the catalogue in the order the tool specs state the tools.
func (c GoingCatalogue) Actions() []GoingAction {
	return c.actions
}

// Lookup is the action that name holds, and whether the catalogue holds one at all.
func (c GoingCatalogue) Lookup(name string) (GoingAction, bool) {
	index, held := c.byAction[name]
	if !held {
		return GoingAction{}, false
	}
	return c.actions[index], true
}

func mutatingRoutes(routes []apiRoute, version apiVersion) map[string]bool {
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

// BuildGoingCatalogue is the /api/v1 catalogue of the server's own route table, with no test
// hooks: what `envoy-dispatch` serves and what a caller outside a request builds. register builds
// the server's two from the table it mounts.
func BuildGoingCatalogue() (GoingCatalogue, error) {
	return buildGoingCatalogue((&server{}).routes(), apiV1)
}

func buildGoingCatalogue(routes []apiRoute, version apiVersion) (GoingCatalogue, error) {
	if version == apiV2 {
		return buildGoingCatalogueFrom(routes, version, goingtools.WritesV2())
	}
	table, refusals := resolveGoingToolRoutes(routes, version, goingToolRoutes)
	return buildGoingCatalogueWith(routes, version, table, refusals)
}

func resolveGoingToolRoutes(routes []apiRoute, version apiVersion, table map[string][]goingToolRoute) (map[string][]goingtools.Route, []string) {
	served := make(map[RouteRef]apiRoute, len(routes))
	for _, route := range routes {
		if route.Version == version {
			served[route.ref] = route
		}
	}
	resolved := make(map[string][]goingtools.Route, len(table))
	var refusals []string
	for tool, rows := range table {
		bound := make([]goingtools.Route, 0, len(rows))
		for index, row := range rows {
			route, held := served[row.Route]
			if !held {
				refusals = append(refusals, fmt.Sprintf("%s: its row %d names no route the table serves at %s", tool, index+1, versionPrefix(version)))
				continue
			}
			bound = append(bound, goingtools.Route{
				Method: route.Method, Pattern: route.Pattern, Path: row.Path,
				WhenArgument: row.WhenArgument, WhenValue: row.WhenValue, Relations: row.Relations, Members: row.Members,
			})
		}
		resolved[tool] = bound
	}
	return resolved, refusals
}

func buildGoingCatalogueFrom(routes []apiRoute, version apiVersion, table map[string][]goingtools.Route) (GoingCatalogue, error) {
	return buildGoingCatalogueWith(routes, version, table, nil)
}

func buildGoingCatalogueWith(routes []apiRoute, version apiVersion, table map[string][]goingtools.Route, refusals []string) (GoingCatalogue, error) {
	mutating := mutatingRoutes(routes, version)
	served := make(map[string]bool, len(routes))
	for _, route := range routes {
		if route.Version == version {
			served[route.Method+" "+route.Pattern] = true
		}
	}
	families := edgeFamilies()
	catalogue := GoingCatalogue{
		actions:  make([]GoingAction, 0, len(table)),
		byAction: make(map[string]int, len(table)),
		version:  version,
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
		entry := GoingAction{
			Action:      tool.Name,
			Description: tool.Description,
			Routes:      make([]GoingRoute, 0, len(rows)),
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
			for member := range row.Body {
				if takes[member] {
					refusals = append(refusals, fmt.Sprintf("%s: %s fixes the body member %q, which is an argument of the tool", tool.Name, name, member))
				}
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
			entry.Routes = append(entry.Routes, GoingRoute{
				Method:       row.Method,
				Pattern:      row.Pattern,
				path:         row.Path,
				whenArgument: row.WhenArgument,
				whenValue:    row.WhenValue,
				body:         row.Body,
				members:      row.Members,
			})
		}
		catalogue.byAction[tool.Name] = len(catalogue.actions)
		catalogue.actions = append(catalogue.actions, entry)
	}
	for name := range table {
		if _, held := catalogue.byAction[name]; !held && !awaiting[name] {
			refusals = append(refusals, name+": no dispatch tool of that name (packages/contracts/src/dispatch-tools.ts)")
		}
	}
	if len(refusals) > 0 {
		sort.Strings(refusals)
		return GoingCatalogue{}, fmt.Errorf("%d catalogue entry problem(s):\n%s", len(refusals), strings.Join(refusals, "\n"))
	}
	if version == apiV2 {
		catalogue.actionsV2 = goingActionsV2(catalogue)
	}
	return catalogue, nil
}

type goingCatalogueBody struct {
	Total   int           `json:"total"`
	Actions []GoingAction `json:"actions"`
}

func (s *server) getGoingCatalogue(w http.ResponseWriter, r *http.Request) {
	actions := s.going.Actions()
	WriteJSON(w, http.StatusOK, goingCatalogueBody{Total: len(actions), Actions: actions})
}

type goingActionV2 struct {
	Action      string               `json:"action"`
	Description string               `json:"description"`
	Routes      []goingRouteV2       `json:"routes"`
	Relations   []string             `json:"relations,omitempty"`
	Request     []toolspec.ToolField `json:"request"`
	Example     json.RawMessage      `json:"example"`
}

type goingRouteV2 struct {
	Method  string         `json:"method"`
	Pattern string         `json:"pattern"`
	Body    map[string]any `json:"body,omitempty"`
}

func goingActionsV2(catalogue GoingCatalogue) []goingActionV2 {
	actions := make([]goingActionV2, len(catalogue.actions))
	for index, action := range catalogue.actions {
		routes := make([]goingRouteV2, len(action.Routes))
		for at, route := range action.Routes {
			routes[at] = goingRouteV2{Method: route.Method, Pattern: route.Pattern, Body: route.body}
		}
		actions[index] = goingActionV2{
			Action: action.Action, Description: action.Description, Routes: routes,
			Relations: action.Relations, Request: action.Request, Example: action.Example,
		}
	}
	return actions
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
	if c.version == apiV2 {
		return goingActionsPath
	}
	return goingCataloguePath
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
	if _, named := arguments[goingCLIOnly.argument]; action == goingCLIOnly.action && named {
		response := httptest.NewRecorder()
		writeVersionedError(response, c.Catalogue.version, apicode.GoingInput, 0,
			goingCLIOnly.argument+" is CLI-only. Use "+goingCLIOnly.command+".")
		return response.Result(), nil
	}
	if reason := checkGoingArguments(entry.Request, arguments); reason != "" {
		return nil, GoingArgumentError{Action: action, Reason: reason}
	}
	if reason := checkGoingOneOf(action, arguments); reason != "" {
		return nil, GoingArgumentError{Action: action, Reason: reason}
	}
	route, path, chosen := chooseGoingRoute(entry, arguments, c.Session)
	if !chosen {
		return nil, GoingArgumentError{Action: action, Reason: goingNoRouteReason(entry)}
	}
	encoded, err := json.Marshal(goingRequestBody(entry, route, arguments, c.Catalogue.version))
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

func goingRequestBody(entry GoingAction, route GoingRoute, arguments map[string]any, version apiVersion) map[string]any {
	unsent := make(map[string]bool, len(route.path))
	for _, argument := range route.path {
		unsent[argument] = true
	}
	if version == apiV2 {
		for _, row := range entry.Routes {
			if row.whenArgument != "" && row.whenValue != nil {
				unsent[row.whenArgument] = true
			}
		}
	}
	body := map[string]any{}
	for _, field := range entry.Request {
		parent, _, nested := strings.Cut(route.members[field.Name].To, ".")
		if _, given := arguments[field.Name]; field.Required && nested && !given {
			body[parent] = map[string]any{}
		}
	}
	var joining []string
	for name, value := range arguments {
		member, mapped := route.members[name]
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
		member := route.members[name]
		if !goingJoinStarted(body, member.To) {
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
	for member, value := range route.body {
		body[member] = value
	}
	return body
}

func goingJoinStarted(body map[string]any, to string) bool {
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

func checkGoingOneOf(action string, arguments map[string]any) string {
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

func chooseGoingRoute(entry GoingAction, arguments map[string]any, session string) (GoingRoute, string, bool) {
	for _, route := range entry.Routes {
		if route.whenArgument != "" {
			value, present := arguments[route.whenArgument]
			if !present || value == nil || (route.whenValue != nil && value != route.whenValue) {
				continue
			}
		}
		path, filled := route.Pattern, true
		for placeholder, argument := range route.path {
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

func goingNoRouteReason(entry GoingAction) string {
	wants := make([]string, 0, len(entry.Routes))
	for _, route := range entry.Routes {
		named := make([]string, 0, len(route.path))
		for _, argument := range route.path {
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
		if route.whenValue != nil {
			want += fmt.Sprintf(" with %s %v", route.whenArgument, route.whenValue)
		} else if route.whenArgument != "" {
			want += " with " + route.whenArgument
		}
		wants = append(wants, want)
	}
	return "these arguments name no route of this action: " + strings.Join(wants, "; ")
}

func checkGoingArguments(fields []toolspec.ToolField, arguments map[string]any) string {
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
		if reason := checkGoingValue(field, value); reason != "" {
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

func checkGoingValue(field toolspec.ToolField, value any) string {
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
			if reason := checkGoingValue(*field.Item, item); reason != "" {
				return fmt.Sprintf("item %d %s", index, reason)
			}
		}
	case toolspec.ToolFieldObject:
		nested, ok := value.(map[string]any)
		if !ok {
			return "must be an object"
		}
		if reason := checkGoingArguments(field.Fields, nested); reason != "" {
			return "holds no valid value: " + reason
		}
	case toolspec.ToolFieldAny:
	}
	return ""
}
