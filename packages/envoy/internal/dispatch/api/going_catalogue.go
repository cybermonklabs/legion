package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

const (
	goingCataloguePath = "/api/v1/going/catalogue"
	goingActionsPath   = "/api/v2/going-actions"
)

const goingCallerSession = "@session"

type goingToolRoute struct {
	Method       string
	Pattern      string
	Path         map[string]string
	WhenArgument string
	WhenValue    any
	Relations    []string
	Body         map[string]any
}

var goingToolsLeftOut = []struct{ Tool, Reason string }{
	{"dispatch_review", "a review records an approval or a changes request in a person's name"},
	{"dispatch_answer", "an answer records a person's answer to an ask in their name"},
	{"dispatch_settle", "dispatch_settle, written by a person's credential, records that the person settled a proposal, which is the person's own call"},
	{"dispatch_state", "dispatch_state moves a node out of settled, which undoes a settle, or into gone, which is final"},
	{"dispatch_premortem_convert", "dispatch_premortem_convert retires a document once and moves its address to the lens it writes in its place"},
	{"dispatch_project_update", "dispatch_project_update turns a check of a project on or off (its proven-sessions setting)"},
	{"dispatch_spec_source", "dispatch_spec_source names which repositories' approved spec a project holds (its spec sources)"},
	{"dispatch_architecture_source", "dispatch_architecture_source names which repositories' architecture model a project holds (its architecture sources)"},
	{"dispatch_artifact_rename", "dispatch_artifact_rename renames a document"},
	{"dispatch_accept_suggestion", "dispatch_accept_suggestion accepts a suggestion"},
	{"dispatch_reject_suggestion", "dispatch_reject_suggestion rejects a suggestion"},
	{"dispatch_reopen_comment", "dispatch_reopen_comment reopens a thread"},
	{"dispatch_api", "dispatch_api sends a request of any route of the table under /api/v1, the writes the catalogue leaves out among them"},
	{"dispatch_issue_blocker_add", "dispatch_issue_blocker_add would send its blocked_by list as the body member of that name, since the catalogue's caller sends each argument as the member of its own name (GoingCaller.Do), and that member replaces the issue's whole list of blocked-by links"},
	{"dispatch_issue_blocker_remove", "dispatch_issue_blocker_remove would send its list the same way, so the catalogue has no action that changes an issue's blocked-by links"},
}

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
		if rows, writes := goingToolRoutesV2[tool.Name]; writes && len(rows) == 0 {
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

var goingToolRoutes = map[string][]goingToolRoute{
	"dispatch_issue": {{
		Method: http.MethodPost, Pattern: "/api/v1/issues", Path: map[string]string{},
		Relations: []string{"child_of", "blocked_by", "affects", "mentions"},
	}},
	"dispatch_issue_update": {
		{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/status-change",
			Path: map[string]string{"key": "issue"}, WhenArgument: optionIncludeChildren, WhenValue: true,
			Relations: []string{"child_of"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/status-change",
			Path: map[string]string{"key": "issue"}, WhenArgument: optionUnlinkChildren, WhenValue: true,
			Relations: []string{"child_of"},
		},
		{
			Method: http.MethodPatch, Pattern: "/api/v1/issues/{key}",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"child_of", "affects"},
		},
	},
	"dispatch_claim": {
		{
			Method: http.MethodDelete, Pattern: "/api/v1/issues/{key}/claim",
			Path: map[string]string{"key": "issue"}, WhenArgument: "release", WhenValue: true,
		},
		{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/claim",
			Path: map[string]string{"key": "issue"},
		},
	},
	"dispatch_ask": {
		{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/asks",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/asks",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
	},
	"dispatch_edit_ask": {{
		Method: http.MethodPatch, Pattern: "/api/v1/asks/{id}",
		Path: map[string]string{"id": "ask"}, Relations: []string{"mentions"},
	}},
	"dispatch_resolve_ask": {{
		Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve",
		Path: map[string]string{"id": "ask"},
	}},
	"dispatch_resolve_comment": {{
		Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/resolve",
		Path: map[string]string{"id": "comment"},
	}},
	"dispatch_follow": {
		{
			Method: http.MethodPut, Pattern: "/api/v1/asks/{id}/followers/{session_id}",
			Path:      map[string]string{"id": "ask", "session_id": goingCallerSession},
			Relations: []string{"followed_by"},
		},
		{
			Method: http.MethodPut, Pattern: "/api/v1/comments/{id}/followers/{session_id}",
			Path: map[string]string{"id": "comment", "session_id": goingCallerSession},
		},
	},
	"dispatch_unfollow": {
		{
			Method: http.MethodDelete, Pattern: "/api/v1/asks/{id}/followers/{session_id}",
			Path:      map[string]string{"id": "ask", "session_id": goingCallerSession},
			Relations: []string{"followed_by"},
		},
		{
			Method: http.MethodDelete, Pattern: "/api/v1/comments/{id}/followers/{session_id}",
			Path: map[string]string{"id": "comment", "session_id": goingCallerSession},
		},
	},
	"dispatch_comment": {
		{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/comments",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
	},
	"dispatch_suggest": {
		{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/comments",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
	},
	"dispatch_edit_comment": {{
		Method: http.MethodPatch, Pattern: "/api/v1/comments/{id}",
		Path: map[string]string{"id": "comment"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_comment": {{
		Method: http.MethodDelete, Pattern: "/api/v1/comments/{id}",
		Path: map[string]string{"id": "comment"},
	}},
	"dispatch_message": {
		{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/messages",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"replies_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v1/messages/{id}/reply",
			Path:      map[string]string{"id": "in_reply_to"},
			Relations: []string{"replies_to", "mentions"},
		},
	},
	"dispatch_edit_message": {{
		Method: http.MethodPatch, Pattern: "/api/v1/messages/{id}",
		Path: map[string]string{"id": "message"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_message": {{
		Method: http.MethodDelete, Pattern: "/api/v1/messages/{id}",
		Path: map[string]string{"id": "message"},
	}},
	"dispatch_send_to_agent": {{
		Method: http.MethodPost, Pattern: "/api/v1/agents/{session_id}/messages",
		Path: map[string]string{"session_id": "session"}, Relations: []string{"replies_to"},
	}},
	"dispatch_doc_edit": {
		{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/artifacts/{slug}/edits",
			Path:      map[string]string{"key": "issue", "slug": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v1/projects/{key}/artifacts/{slug}/edits",
			Path:      map[string]string{"key": "project", "slug": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/edits",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
	},
	"dispatch_request_approval": {{
		Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/approval-requests",
		Path: map[string]string{"id": "artifact"}, Relations: []string{"owned_by"},
	}},
	"dispatch_plan_approve": {{
		Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/plan-reviews",
		Path: map[string]string{"id": "artifact"},
	}},
	"dispatch_result": {
		{
			Method: http.MethodPost, Pattern: "/api/v1/results/{id}/retract",
			Path: map[string]string{"id": "retract"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/results",
			Path: map[string]string{"key": "issue"},
		},
	},
	"dispatch_deploy": {{Method: http.MethodPost, Pattern: "/api/v1/deploys"}},
	"dispatch_artifact": {
		{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/artifacts",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"attached_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v1/projects/{key}/artifacts",
			Path:      map[string]string{"key": "project"},
			Relations: []string{"mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v1/agents/{session_id}/artifacts",
			Path: map[string]string{"session_id": goingCallerSession},
		},
	},
	"dispatch_artifact_delete": {{
		Method: http.MethodDelete, Pattern: "/api/v1/artifacts/{id}",
		Path: map[string]string{"id": "artifact"},
	}},
	"dispatch_artifact_restore": {{
		Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/restores",
		Path: map[string]string{"id": "artifact"},
	}},
	"dispatch_project": {{
		Method: http.MethodPost, Pattern: "/api/v1/projects", Path: map[string]string{},
	}},
	"dispatch_architecture_sync": {{
		Method: http.MethodPost, Pattern: "/api/v1/projects/{key}/architecture-sources/sync",
		Path: map[string]string{"key": "project"}, Relations: []string{"depends_on", "affects"},
	}},
	"dispatch_handoff_write": {{
		Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/handoffs/{phase}",
		Path: map[string]string{"key": "issue", "phase": "phase"},
	}},
	"dispatch_lens": {{
		Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/lenses",
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "has_kind", "triggered_by", "authored_by"},
	}},
	"dispatch_finding": {{
		Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/findings",
		Path:      map[string]string{"key": "issue", "id": "lens"},
		Relations: []string{"part_of", "authored_by"},
	}},
	"dispatch_risk": {{
		Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/risks",
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "prevented_by", "authored_by"},
	}},
	"dispatch_constraint": {{
		Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/constraints",
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "authored_by"},
	}},
	"dispatch_pointer": {{
		Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/pointers",
		Path:      map[string]string{"key": "issue", "id": "node"},
		Relations: graphstore.PointerKinds(),
	}},
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_issue": {{
		Method: http.MethodPost, Pattern: "/api/v2/issues", Path: map[string]string{},
		Relations: []string{"child_of", "blocked_by", "affects", "mentions"},
	}},
	"dispatch_issue_update": {{
		Method: http.MethodPatch, Pattern: "/api/v2/issues/{key}",
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"child_of", "affects"},
	}},
	"dispatch_claim": {
		{
			Method: http.MethodDelete, Pattern: "/api/v2/issues/{key}/claim",
			Path: map[string]string{"key": "issue"}, WhenArgument: "release", WhenValue: true,
		},
		{
			Method: http.MethodPut, Pattern: "/api/v2/issues/{key}/claim",
			Path: map[string]string{"key": "issue"},
		},
	},
	"dispatch_ask": {
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/asks",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/asks",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
	},
	"dispatch_edit_ask": {{
		Method: http.MethodPatch, Pattern: "/api/v2/asks/{id}",
		Path: map[string]string{"id": "ask"}, Relations: []string{"mentions"},
	}},
	"dispatch_resolve_ask": {
		{
			Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/state",
			Path: map[string]string{"id": "ask"}, WhenArgument: "kind", WhenValue: "resolved",
			Body: map[string]any{"state": "resolved"},
		},
		{
			Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/state",
			Path: map[string]string{"id": "ask"}, WhenArgument: "kind", WhenValue: "retracted",
			Body: map[string]any{"state": "retracted"},
		},
	},
	"dispatch_resolve_comment": {{
		Method: http.MethodPut, Pattern: "/api/v2/comments/{id}/state",
		Path: map[string]string{"id": "comment"}, Body: map[string]any{"state": "resolved"},
	}},
	"dispatch_follow": {{
		Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/followers/{session_id}",
		Path:      map[string]string{"id": "ask", "session_id": goingCallerSession},
		Relations: []string{"followed_by"},
	}},
	"dispatch_unfollow": {{
		Method: http.MethodDelete, Pattern: "/api/v2/asks/{id}/followers/{session_id}",
		Path:      map[string]string{"id": "ask", "session_id": goingCallerSession},
		Relations: []string{"followed_by"},
	}},
	"dispatch_comment": {
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/comments",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/comments",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
	},
	"dispatch_suggest": {
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/comments",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/comments",
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
	},
	"dispatch_edit_comment": {{
		Method: http.MethodPatch, Pattern: "/api/v2/comments/{id}",
		Path: map[string]string{"id": "comment"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_comment": {{
		Method: http.MethodDelete, Pattern: "/api/v2/comments/{id}",
		Path: map[string]string{"id": "comment"},
	}},
	"dispatch_message": {
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/messages",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"replies_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/messages/{id}/replies",
			Path:      map[string]string{"id": "in_reply_to"},
			Relations: []string{"replies_to", "mentions"},
		},
	},
	"dispatch_edit_message": {{
		Method: http.MethodPatch, Pattern: "/api/v2/messages/{id}",
		Path: map[string]string{"id": "message"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_message": {{
		Method: http.MethodDelete, Pattern: "/api/v2/messages/{id}",
		Path: map[string]string{"id": "message"},
	}},
	"dispatch_send_to_agent": {{
		Method: http.MethodPost, Pattern: "/api/v2/agents/{session_id}/messages",
		Path: map[string]string{"session_id": "session"}, Relations: []string{"replies_to"},
	}},
	"dispatch_doc_edit": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/edits",
		Path:      map[string]string{"id": "artifact"},
		Relations: []string{"mentions", "needs", "serves"},
	}},
	"dispatch_request_approval": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/approval-requests",
		Path: map[string]string{"id": "artifact"}, Relations: []string{"owned_by"},
	}},
	"dispatch_plan_approve": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/plan-reviews",
		Path: map[string]string{"id": "artifact"},
	}},
	"dispatch_result": {
		{
			Method: http.MethodPut, Pattern: "/api/v2/results/{id}/state",
			Path: map[string]string{"id": "retract"}, Body: map[string]any{"state": "retracted"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/results",
			Path: map[string]string{"key": "issue"},
		},
	},
	"dispatch_deploy": {{Method: http.MethodPost, Pattern: "/api/v2/deploys"}},
	"dispatch_artifact": {
		{
			Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/artifacts",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"attached_to", "mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/projects/{key}/artifacts",
			Path:      map[string]string{"key": "project"},
			Relations: []string{"mentions"},
		},
		{
			Method: http.MethodPost, Pattern: "/api/v2/agents/{session_id}/artifacts",
			Path: map[string]string{"session_id": goingCallerSession},
		},
	},
	"dispatch_artifact_delete": {{
		Method: http.MethodDelete, Pattern: "/api/v2/artifacts/{id}",
		Path: map[string]string{"id": "artifact"},
	}},
	"dispatch_artifact_restore": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/restores",
		Path: map[string]string{"id": "artifact"},
	}},
	"dispatch_project": {{
		Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{},
	}},
	"dispatch_architecture_sync": {{
		Method: http.MethodPost, Pattern: "/api/v2/projects/{key}/architecture-syncs",
		Path: map[string]string{"key": "project"}, Relations: []string{"depends_on", "affects"},
	}},
	"dispatch_handoff_write": {{
		Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/handoffs",
		Path: map[string]string{"key": "issue"},
	}},
	"dispatch_lens": {{
		Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/lenses",
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "has_kind", "triggered_by", "authored_by"},
	}},
	"dispatch_finding":    nil,
	"dispatch_risk":       nil,
	"dispatch_constraint": nil,
	"dispatch_pointer":    nil,
}

var goingToolTables = map[apiVersion]map[string][]goingToolRoute{apiV1: goingToolRoutes, apiV2: goingToolRoutesV2}

// GoingRoute is one row of the server's table an action writes, as the catalogue serves it.
type GoingRoute struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`

	path         map[string]string
	whenArgument string
	whenValue    any
	body         map[string]any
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
	return append(slices.Clone(model.GraphEdgeKinds), pmdoc.LinkKinds()...)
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
	table := goingToolTables[version]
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
	var refusals []string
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
				if argument != goingCallerSession && !takes[argument] {
					refusals = append(refusals, fmt.Sprintf("%s: {%s} is bound to %q, which is no argument of the tool", tool.Name, placeholder, argument))
				}
			}
			if row.WhenArgument != "" && !takes[row.WhenArgument] {
				refusals = append(refusals, fmt.Sprintf("%s: %s is picked by %q, which is no argument of the tool", tool.Name, name, row.WhenArgument))
			}
			for member := range row.Body {
				if takes[member] {
					refusals = append(refusals, fmt.Sprintf("%s: %s fixes the body member %q, which is an argument of the tool", tool.Name, name, member))
				}
			}
			for _, relation := range row.Relations {
				if !slices.Contains(families, relation) {
					refusals = append(refusals, fmt.Sprintf("%s: relation %q is neither a structural edge kind (%s) nor a block[] attribute (%s)",
						tool.Name, relation, strings.Join(model.GraphEdgeKinds, ", "), strings.Join(pmdoc.LinkKinds(), ", ")))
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
	if !s.requireAuthenticated(w, r) {
		return
	}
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
// On the /api/v2 catalogue an argument that picks among an action's rows (WhenArgument) is sent
// to none of them: the row it picked, its method and its fixed body, already says what the
// argument said. The /api/v1 rows are sent every argument their
// path does not take, as they always were.
//
// remove_external_link is CLI-only: that command reads, filters and fences the remaining set.
// The catalogue refuses it with 400 before any request instead of forwarding an ignored field.
func (c GoingCaller) Do(ctx context.Context, action string, arguments map[string]any) (*http.Response, error) {
	entry, held := c.Catalogue.Lookup(action)
	if !held {
		return nil, GoingUnknownActionError{Action: action, List: c.Catalogue.list()}
	}
	if _, named := arguments["remove_external_link"]; action == "dispatch_issue_update" && named {
		response := httptest.NewRecorder()
		writeVersionedError(response, c.Catalogue.version, apicode.GoingInput, 0,
			"remove_external_link is CLI-only. Use dispatch issue-update --remove-external-link.")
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
	unsent := make(map[string]bool, len(route.path))
	for _, argument := range route.path {
		unsent[argument] = true
	}
	if c.Catalogue.version == apiV2 {
		for _, row := range entry.Routes {
			if row.whenArgument != "" {
				unsent[row.whenArgument] = true
			}
		}
	}
	body := map[string]any{}
	for name, value := range arguments {
		if unsent[name] {
			continue
		}
		body[name] = value
	}
	for member, value := range route.body {
		body[member] = value
	}
	encoded, err := json.Marshal(body)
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
		if route.whenArgument != "" && arguments[route.whenArgument] != route.whenValue {
			continue
		}
		path, filled := route.Pattern, true
		for placeholder, argument := range route.path {
			value := session
			if argument != goingCallerSession {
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
			if argument == goingCallerSession {
				argument = "the calling session"
			}
			named = append(named, argument)
		}
		sort.Strings(named)
		want := route.Method + " " + route.Pattern
		if len(named) > 0 {
			want += " needs " + strings.Join(named, ", ")
		}
		if route.whenArgument != "" {
			want += fmt.Sprintf(" with %s %v", route.whenArgument, route.whenValue)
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
