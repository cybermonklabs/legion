package api

// going_catalogue.go holds the catalogue of the dispatch tools that write, which GoingCaller runs
// as its caller, and serves at GET /api/v1/going/catalogue the actions an agent may propose on
// Dispatch's graph, and at GET /api/v2/going-actions the /api/v2 catalogue, each naming the rows
// of its own version.
//
// The catalogue holds every write tool of goingWriteTools (going_tools.go), each carried whole
// through contracts.DispatchTools from its spec in packages/contracts/src/dispatch-tools.ts: its
// own curated description, which is what a model chooses on, and its own argument schema. The
// list of actions is read whole: nothing searches it, and no second schema is authored per route.
// How a model's choice among the actions holds up as the list grows is unmeasured.
// dispatch_review and dispatch_answer are no actions of them, on purpose: a review records an
// approval or a changes request in a person's name, an answer records a person's answer to an ask
// in their name, and the decision that proposes operations on Dispatch's graph must never propose
// either. Nor are dispatch_follow and dispatch_unfollow, a session's acts that a run cannot write
// (going_tools.go says why).
//
// Which tools write is not a field a tool spec carries. goingWriteTools names the rows of the
// server's own table each tool writes, and buildGoingCatalogue holds every one of them to the
// table it mounts: a row that is no row of that table, one the table does not class as a write
// (mutatingRoutes, the set TestEveryMutatingRouteIsClassed reads), a placeholder nothing fills,
// or a relation in neither edge family refuses to mount (register). The other direction is
// TestEveryPersonRouteHasATool's: every route a person may call is a row of a tool or a route
// goingExcludedRoutes names.
//
// Every row also carries what its route takes of a call (going_translate.go) and how a write of
// it is undone (GoingUndo, which going_undo.go runs), and the builder refuses a row missing
// either, so no row is left that cannot run or whose undo is unstated.
//
// Nothing here decides anything: the catalogue says what an action is and what it takes, and
// GoingCaller performs one already chosen. Which actions a run offers, and with what arguments,
// is going_decision.go's; running one as its caller and undoing it is going_writes.go's and
// going_undo.go's.
//
// The two versions name their own rows: goingWriteTools the /api/v1 rows, which GET
// /api/v1/going/catalogue serves, and goingToolRoutesV2 the /api/v2 rows that answer them. A v1
// row a v2 route answers in a state body is a v2 row with the fixed part of that body
// (goingToolRoute.Body), or two where the one v1 row moves to either of two states, as POST
// /api/v1/asks/{id}/resolve resolves or retracts; the v1 rows a v2 route replaced by one row
// with an id, such as the document edits by slug, are that one row; and a v2 row that answers no
// v1 row, as the comment body's PUT answers an edit naming etag, is one goingV2OnlyRows names.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// goingCataloguePath is the path of the route that serves the /api/v1 catalogue, and
// goingActionsPath that of the route that serves the /api/v2 one: the refusal of an action a
// catalogue does not hold points at its list by them (GoingCatalogue.list).
const (
	goingCataloguePath = "/api/v1/going/catalogue"
	goingActionsPath   = "/api/v2/going-actions"
)

// goingCallerSession stands, where a row's path binding names it, for the agent session the
// caller acts as rather than for an argument of the tool: a follow records the calling session
// as a follower of the ask or the comment thread it names, and a tool argument names no session
// at all.
const goingCallerSession = "@session"

// goingSendIssue stands, where a row's path binding names it, for the issue a send to an agent
// session is posted on (GoingCaller.sendIssue, going_messages.go) rather than for an argument of
// the tool: a send to a session that works on an issue goes on that issue's conversation. A
// caller that names no such issue fills none, and the call takes the tool's next row.
const goingSendIssue = "@issue"

// goingPresenceGuard is the type of goingArgumentPresent.
type goingPresenceGuard struct{}

// goingArgumentPresent, as a row's WhenValue, picks the row for a call that names its
// WhenArgument at all, whatever the value: the action's schema holds the value to its field
// before a row is chosen (prepare). A nil WhenValue under a WhenArgument picks the row for a call
// that does not name it, so two rows guarded on one argument this way split every call between
// them (GoingRoute.takes).
var goingArgumentPresent goingPresenceGuard

// String is how a refusal that names the row's guard says it (goingNoRouteReason).
func (goingPresenceGuard) String() string { return "present" }

// goingV2OnlyRows is, by tool, each /api/v2 row of goingToolRoutesV2 that answers none of the
// tool's /api/v1 rows: no /api/v1 route names it as its Successor.
// TestTheV2GoingTableIsTheSuccessorsOfTheV1Table holds a tool's /api/v2 rows to the successors of
// its /api/v1 rows and these, no more and no fewer. The comment body's PUT is one: an edit that
// names etag is held to it by a route of its own, which a build without that route refuses with
// nothing written, where a build that read no If-Match on the PATCH would write the edit over
// whatever the comment holds.
var goingV2OnlyRows = map[string][]string{
	"dispatch_edit_comment": {"PUT /api/v2/comments/{id}/body"},
}

// goingV2HeaderArguments is, by "<METHOD> <pattern>", each request header a /api/v2 row sends and
// the argument of its tool whose value the header carries. The row's translation sends that
// argument in the header and in no body (goingTranslateV2), GET /api/v2/going-actions serves the
// binding beside the row (goingRouteV2), and buildGoingCatalogue refuses a binding whose row the
// argument does not pick by naming it (goingArgumentPresent), so the header is sent on every call
// that takes the row and on no call that takes another.
var goingV2HeaderArguments = map[string]map[string]string{
	"PUT /api/v2/comments/{id}/body": {"If-Match": "etag"},
}

// GoingUndo is how a write of one row is undone, as the catalogue serves it: the kind, and every
// row of the table the undo writes through, none for a write that is not undone.
type GoingUndo struct {
	Kind   goingUndoKind `json:"kind" enum:"reverse,write_back,close_created,not_undone"`
	Routes []string      `json:"routes"`
}

// goingToolRoutesV2 is goingWriteTools at /api/v2: for each tool it names, the /api/v2 rows that
// answer the /api/v1 rows it writes (each v1 row's successor), in the same order, which GET
// /api/v2/going-actions serves to clients. The bar performs none of them: every GoingCaller the
// server builds holds the /api/v1 catalogue (server.going). A /api/v1 row whose path the bar's own
// plan fills (goingSendIssue) has no row here, since no call of the tool names that issue. It
// names a subset of goingWriteTools. Where the v2 route is a state route its row carries the fixed
// part of its body: the ask's resolve and retract are one v2 route picked by the state, so they are
// two rows told apart by the tool's own `kind`. The document-edit rows of /api/v1 are one, the
// document's own by id, since /api/v2 edits a document by its id alone; a call naming a document by
// slug resolves it first, as a v1 call to the document's own row does. dispatch_issue_update's
// rows are one, PATCH /api/v2/issues/{key}, whose body takes the status-change options. And
// dispatch_edit_comment has a row its /api/v1 row has no successor of (goingV2OnlyRows): an edit
// naming etag takes PUT /api/v2/comments/{id}/body, an edit naming none the PATCH.
var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_issue": {{
		Method: http.MethodPost, Pattern: "/api/v2/issues", Path: map[string]string{},
		Relations: []string{"child_of", "blocked_by", "affects", "mentions"},
	}},
	"dispatch_issue_update": {{
		Method: http.MethodPatch, Pattern: "/api/v2/issues/{key}",
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"child_of", "blocked_by", "affects"},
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
	// A follow and an unfollow of an ask, the successors of their /api/v1 ask rows. Their /api/v1
	// comment thread rows await their /api/v2 routes (testdata/v1-awaiting-v2-routes.txt), so a
	// call at /api/v2 that names a comment fills no row here.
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
	// An edit that names no etag takes the PATCH. One that names etag takes the body's PUT, which
	// sends it as If-Match (goingV2HeaderArguments) and writes only over the body that tag names.
	"dispatch_edit_comment": {
		{
			Method: http.MethodPatch, Pattern: "/api/v2/comments/{id}",
			Path: map[string]string{"id": "comment"}, Relations: []string{"mentions"},
			WhenArgument: "etag",
		},
		{
			Method: http.MethodPut, Pattern: "/api/v2/comments/{id}/body",
			Path: map[string]string{"id": "comment"}, Relations: []string{"mentions"},
			WhenArgument: "etag", WhenValue: goingArgumentPresent,
		},
	},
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
	// A send to a session's own conversation. The /api/v1 row that posts the send on the issue the
	// session works on takes that issue from the bar's plan (goingSendIssue), and no call of the
	// tool names it, so it has no row here.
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
	"dispatch_project": {{
		Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{},
	}},
	"dispatch_architecture_sync": {{
		Method: http.MethodPost, Pattern: "/api/v2/projects/{key}/architecture-syncs",
		Path: map[string]string{"key": "project"}, Relations: []string{"depends_on", "affects"},
	}},
	// The phase is a member of the v2 body rather than a segment of the path, so the tool's own
	// phase argument is sent in the body with the handoff's text.
	"dispatch_handoff_write": {{
		Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/handoffs",
		Path: map[string]string{"key": "issue"},
	}},
	"dispatch_lens": {{
		Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/lenses",
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "has_kind", "triggered_by", "authored_by"},
	}},
}

// GoingRoute is one row of the server's table an action writes, as the catalogue serves it:
// the row, and how a write of it is undone.
type GoingRoute struct {
	Method  string    `json:"method"`
	Pattern string    `json:"pattern"`
	Undo    GoingUndo `json:"undo"`

	// path and the guard are how a call reaches this row (goingToolRoute), translate what the
	// row's route takes of the call, and auth and scopes are who the row's declaration lets call
	// it (routeDecl.Auth and routeDecl.OAuthScopes), which decides whether a caller is offered it
	// at all (GoingRoute.runnableBy); they are the caller's business rather than the reader's, so
	// GET /api/v1/going/catalogue serves none. body is the row's fixed body part, which GET
	// /api/v2/going-actions serves beside the guard where whether a call names an argument picks
	// the row, and the row's header bindings (goingRouteV2).
	path         map[string]string
	whenArgument string
	whenValue    any
	translate    goingTranslator
	auth         routeAuth
	scopes       routeScopeSet
	body         map[string]any
}

// GoingAction is one action an agent may propose: a dispatch tool that writes, with the
// description and the arguments the tool spec itself states.
type GoingAction struct {
	// Action is the catalogue's key: the tool's own name, such as "dispatch_issue".
	Action string `json:"action"`
	// Description is the tool spec's own description, whole and unchanged. It is what a model
	// chooses on, and the model bake-off measured the decision on these words, so nothing here
	// shortens or rewrites them.
	Description string `json:"description"`
	// Routes are the rows of the server's table this action writes, in the order a call is
	// matched against them.
	Routes []GoingRoute `json:"routes"`
	// Relations is every graph relation this action's verbs write, over all its rows, each a
	// structural edge kind (model.GraphEdgeKinds) or a `block[]` attribute of a typed block
	// (pmdoc.LinkKinds).
	Relations []string `json:"relations,omitempty"`
	// Request is the action's arguments: the tool spec's own schema.
	Request []contracts.ToolField `json:"request"`
	// Example is a call this action's schema accepts, the tool spec's own.
	Example json.RawMessage `json:"example"`

	// rule is the whole words of the cross-field rule the tool spec states beside its
	// arguments (contracts.DispatchTool.Validation), "" for none: the refusal of the action's
	// Go port of that rule where the spec words none of its own (goingToolRules). It is the
	// caller's, and not served.
	rule string
}

// GoingCatalogue is every write tool GoingCaller runs, and the actions of them an agent may
// propose, at the rows of one version of the API.
type GoingCatalogue struct {
	actions []GoingAction
	// byAction is the index into actions of each action's name.
	byAction map[string]int
	// proposed is the actions of the tools goingWriteTools marks Proposed.
	proposed []GoingAction
	// version is the version whose rows the actions name.
	version apiVersion
	// actionsV2 is the actions as GET /api/v2/going-actions serves them, rendered once when the
	// /api/v2 catalogue is built; nil for the /api/v1 one.
	actionsV2 []goingActionV2
}

// Actions is the actions an agent may propose, in the order the tool specs state the tools: the
// tools goingWriteTools marks Proposed, which GET /api/v1/going/catalogue serves and the answer
// run's decision offers. Lookup holds every write tool.
func (c GoingCatalogue) Actions() []GoingAction {
	return c.proposed
}

// Lookup is the action that name holds, and whether the catalogue holds one at all.
func (c GoingCatalogue) Lookup(name string) (GoingAction, bool) {
	index, held := c.byAction[name]
	if !held {
		return GoingAction{}, false
	}
	return c.actions[index], true
}

// mutatingRoutes is every route of the table at version that changes something, in the shape
// TestEveryMutatingRouteIsClassed reads the table in: a route whose method is not GET, each of
// which must state a write class, a route file in its declaration's WriteClass and a routeRow in
// its Scope column (undecidableWrites).
// Each catalogue is held to the routes of its own version.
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

// edgeFamilies is every relation name a catalogue entry may declare: the global relation names
// and the `block[]` attributes of the typed blocks, which are the two families of edge the graph
// holds and the two GET /api/v1/references?kind= accepts (references.go).
func edgeFamilies() []string {
	return append(slices.Clone(model.GraphEdgeKinds), pmdoc.LinkKinds()...)
}

// goingPlaceholders is the placeholders of a pattern, in the order it spells them.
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

// buildGoingCatalogue is one entry per dispatch tool that writes, at the rows of version's own
// table - goingWriteTools at /api/v1, goingToolRoutesV2 at /api/v2 - and an error naming every row
// the catalogue cannot hold: a row that is no row of this table at that version, a row the table
// does not class as a write, a placeholder no argument of the tool fills, a binding to no
// placeholder, a row picked by an argument the tool does not take (WhenArgument), a fixed body
// member that is also an argument of the tool, a relation in neither edge family, and a tool name
// no tool spec has; and at /api/v1 a row with no translation, a row whose undo is none of the four
// or writes through a row that is no write of this table, a tool whose entry and spec disagree on
// its rows (goingToolRows), and a tool of Dispatch the bar neither serves nor leaves out
// (goingUnheldTool); and at /api/v2 a header binding (goingV2HeaderArguments) whose row the
// call does not take by naming the bound argument, and one of a row the catalogue does not hold.
// A /api/v2 row's translation is goingTranslateV2's, made of the row itself.
// register refuses to mount a table it answers an error for, so a catalogue entry can only ever
// name an action the server serves, and every /api/v1 row states how its write is undone.
func buildGoingCatalogue(routes []apiRoute, version apiVersion) (GoingCatalogue, error) {
	mutating := mutatingRoutes(routes, version)
	served := make(map[string]apiRoute, len(routes))
	for _, route := range routes {
		if route.Version == version {
			served[route.Method+" "+route.Pattern] = route
		}
	}
	families := edgeFamilies()
	catalogue := GoingCatalogue{
		actions:  make([]GoingAction, 0, len(goingWriteTools)),
		byAction: make(map[string]int, len(goingWriteTools)),
		version:  version,
	}
	var refusals []string
	// bound is each row of goingV2HeaderArguments the /api/v2 catalogue holds.
	bound := map[string]bool{}
	for _, tool := range contracts.DispatchTools {
		written, writes := goingWriteTools[tool.Name]
		var rows []goingToolRoute
		switch {
		case version == apiV2:
			rows, writes = goingToolRoutesV2[tool.Name]
		case !writes:
			if refusal := goingUnheldTool(tool); refusal != "" {
				refusals = append(refusals, refusal)
			}
		default:
			var agree bool
			if rows, agree = goingToolRows(tool, written.Routes, written.UndoRoutes); !agree {
				refusals = append(refusals, tool.Name+": its rows are stated by its entry and its spec's routes both, or by neither")
			}
		}
		if !writes {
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
			rule:        tool.Validation,
		}
		// Arguments that pick among the tool's rows stay out of a /api/v2 call's JSON body.
		// A row may send one as a header instead (goingTranslateV2).
		var picks []string
		for _, row := range rows {
			if row.WhenArgument != "" {
				picks = append(picks, row.WhenArgument)
			}
		}
		for _, row := range rows {
			name := row.Method + " " + row.Pattern
			mounted, isServed := served[name]
			switch {
			case !isServed:
				refusals = append(refusals, fmt.Sprintf("%s: %s is no row of the route table", tool.Name, name))
			case !mutating[name]:
				refusals = append(refusals, fmt.Sprintf("%s: %s is no write of the route table", tool.Name, name))
			}
			refusals = append(refusals, goingBindingProblems(tool.Name, row, takes)...)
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
			route := GoingRoute{
				Method:       row.Method,
				Pattern:      row.Pattern,
				path:         row.Path,
				whenArgument: row.WhenArgument,
				whenValue:    row.WhenValue,
				translate:    row.Translate,
				auth:         mounted.Auth,
				scopes:       mounted.OAuthScopes,
				body:         row.Body,
			}
			if version == apiV2 {
				route.translate = goingTranslateV2(row, picks)
				for _, header := range slices.Sorted(maps.Keys(goingV2HeaderArguments[name])) {
					argument := goingV2HeaderArguments[name][header]
					bound[name] = true
					if !takes[argument] || row.WhenArgument != argument || row.WhenValue != goingArgumentPresent {
						refusals = append(refusals, fmt.Sprintf("%s: %s sends %q as %s, and the row is not the one a call takes by naming %q",
							tool.Name, name, argument, header, argument))
					}
				}
			} else {
				if row.Translate == nil {
					refusals = append(refusals, fmt.Sprintf("%s: %s takes no translation of the call's arguments", tool.Name, name))
				}
				route.Undo = GoingUndo{Kind: written.Undo, Routes: row.UndoRoutes}
				if route.Undo.Routes == nil {
					route.Undo.Routes = []string{}
				}
				refusals = append(refusals, goingUndoProblems(tool.Name+": "+name, route.Undo, mutating)...)
			}
			entry.Routes = append(entry.Routes, route)
		}
		catalogue.byAction[tool.Name] = len(catalogue.actions)
		catalogue.actions = append(catalogue.actions, entry)
		if written.Proposed {
			catalogue.proposed = append(catalogue.proposed, entry)
		}
	}
	if version == apiV2 {
		for name := range goingToolRoutesV2 {
			if _, held := catalogue.byAction[name]; !held {
				refusals = append(refusals, name+": no dispatch tool of that name (packages/contracts/src/dispatch-tools.ts)")
			}
		}
		for name := range goingV2HeaderArguments {
			if !bound[name] {
				refusals = append(refusals, "goingV2HeaderArguments binds a header of "+name+", which is no /api/v2 row of the catalogue")
			}
		}
	} else {
		for name := range goingWriteTools {
			if _, held := catalogue.byAction[name]; !held {
				refusals = append(refusals, name+": no dispatch tool of that name (packages/contracts/src/dispatch-tools.ts)")
			}
			if _, reads := goingReadTools[name]; reads {
				refusals = append(refusals, name+": goingWriteTools and goingReadTools both name it")
			}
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

// goingUnheldTool is the refusal of tool, a tool of Dispatch goingWriteTools does not name, where
// the bar neither serves it nor leaves it out, "" for any other: a spec that binds its routes and
// that goingReadTools does not name, and a spec that binds none, that goingReadTools does not name
// and that going.UnofferedTools does not name, which the bar's model would find with find_tools,
// which answers every tool of Dispatch that list leaves in, and be refused when it called it.
func goingUnheldTool(tool contracts.DispatchTool) string {
	if _, reads := goingReadTools[tool.Name]; reads {
		return ""
	}
	if len(tool.Routes) > 0 {
		return tool.Name + ": its spec binds its routes, and neither goingWriteTools nor goingReadTools names it"
	}
	if _, unoffered := going.UnofferedTools[tool.Name]; !unoffered {
		return tool.Name + ": its spec binds no route, neither goingWriteTools nor goingReadTools names it, and going.UnofferedTools does not leave it out, so find_tools offers the bar's model a tool no row serves"
	}
	return ""
}

// goingBindingProblems is what is wrong with how one row of tool binds a call's arguments: a
// placeholder its Path binds nothing to, a binding of no placeholder, a binding to an argument the
// tool does not take (takes), and a guard on such an argument.
func goingBindingProblems(tool string, row goingToolRoute, takes map[string]bool) []string {
	name := row.Method + " " + row.Pattern
	var problems []string
	for _, placeholder := range goingPlaceholders(row.Pattern) {
		if _, bound := row.Path[placeholder]; !bound {
			problems = append(problems, fmt.Sprintf("%s: %s binds nothing to {%s}", tool, name, placeholder))
		}
	}
	for placeholder, argument := range row.Path {
		if !strings.Contains(row.Pattern, "{"+placeholder+"}") {
			problems = append(problems, fmt.Sprintf("%s: %s has no placeholder {%s}", tool, name, placeholder))
		}
		if argument != goingCallerSession && argument != goingSendIssue && !takes[argument] {
			problems = append(problems, fmt.Sprintf("%s: {%s} is bound to %q, which is no argument of the tool", tool, placeholder, argument))
		}
	}
	if row.WhenArgument != "" && !takes[row.WhenArgument] {
		problems = append(problems, fmt.Sprintf("%s: %s is picked by %q, which is no argument of the tool", tool, name, row.WhenArgument))
	}
	return problems
}

// goingUndoProblems is what is wrong with one row's undo: a kind that is none of the four, a
// write that is not undone and names a route it would write, any other kind that names none,
// and a route named that is no write of the table.
func goingUndoProblems(row string, undo GoingUndo, mutating map[string]bool) []string {
	var problems []string
	switch undo.Kind {
	case goingUndoNotUndone:
		if len(undo.Routes) > 0 {
			problems = append(problems, fmt.Sprintf("%s: its write is not undone, so its undo writes nothing, and names %s", row, strings.Join(undo.Routes, ", ")))
		}
	case goingUndoReverse, goingUndoWriteBack, goingUndoCloseCreated:
		if len(undo.Routes) == 0 {
			problems = append(problems, fmt.Sprintf("%s: its undo %s names no route it writes through", row, undo.Kind))
		}
	default:
		problems = append(problems, fmt.Sprintf("%s: its undo %q is none of %s, %s, %s and %s", row, undo.Kind,
			goingUndoReverse, goingUndoWriteBack, goingUndoCloseCreated, goingUndoNotUndone))
	}
	for _, route := range undo.Routes {
		if !mutating[route] {
			problems = append(problems, fmt.Sprintf("%s: its undo writes through %s, which is no write of the route table", row, route))
		}
	}
	return problems
}

// goingCatalogueBody is what GET /api/v1/going/catalogue answers: every action, each carrying
// the description it is chosen on and the arguments it takes.
type goingCatalogueBody struct {
	Total   int           `json:"total"`
	Actions []GoingAction `json:"actions"`
}

// getGoingCatalogue serves the catalogue whole. Its actions are a list a reader scans, so there is
// nothing to search and nothing to page.
func (s *server) getGoingCatalogue(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	actions := s.going.Actions()
	WriteJSON(w, http.StatusOK, goingCatalogueBody{Total: len(actions), Actions: actions})
}

// goingActionV2 is one action as GET /api/v2/going-actions serves it: GoingAction's members, its
// routes the /api/v2 rows with each one's fixed body part. It is a type of its own, so GET
// /api/v1/going/catalogue's shape does not change (dispatch://INFRA-4071/spec R3).
type goingActionV2 struct {
	Action      string                `json:"action"`
	Description string                `json:"description"`
	Routes      []goingRouteV2        `json:"routes"`
	Relations   []string              `json:"relations,omitempty"`
	Request     []contracts.ToolField `json:"request"`
	Example     json.RawMessage       `json:"example"`
}

// goingRouteV2 is one /api/v2 row an action writes: its method and pattern; the fixed part of the
// body a call of it sends beside the action's arguments, such as {"state": "resolved"} on PUT
// /api/v2/asks/{id}/state; where whether a call names one argument picks the row, that argument
// (WhenArgument) and whether the row takes the calls that name it or those that do not
// (WhenPresent); each request header the row sends, with the argument whose value it carries and
// which no body then carries (goingV2HeaderArguments); and those two in words. Each is absent where
// the row has none.
type goingRouteV2 struct {
	Method       string            `json:"method"`
	Pattern      string            `json:"pattern"`
	Body         map[string]any    `json:"body,omitempty"`
	WhenArgument string            `json:"when_argument,omitempty"`
	WhenPresent  *bool             `json:"when_present,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	Description  string            `json:"description,omitempty"`
}

// goingActionsV2 is the /api/v2 catalogue's actions as GET /api/v2/going-actions serves them.
func goingActionsV2(catalogue GoingCatalogue) []goingActionV2 {
	actions := make([]goingActionV2, len(catalogue.actions))
	for index, action := range catalogue.actions {
		routes := make([]goingRouteV2, len(action.Routes))
		for at, route := range action.Routes {
			served := goingRouteV2{
				Method: route.Method, Pattern: route.Pattern, Body: route.body,
				Headers: goingV2HeaderArguments[route.Method+" "+route.Pattern],
			}
			var words []string
			if route.whenArgument != "" {
				switch route.whenValue {
				case nil:
					served.WhenArgument, served.WhenPresent = route.whenArgument, new(false)
					words = append(words, "A call that names no "+route.whenArgument+" takes this route.")
				case goingArgumentPresent:
					served.WhenArgument, served.WhenPresent = route.whenArgument, new(true)
					words = append(words, "A call that names "+route.whenArgument+" takes this route.")
				}
			}
			for _, header := range slices.Sorted(maps.Keys(served.Headers)) {
				words = append(words, fmt.Sprintf("It sends %s as the %s header, and in no body.", served.Headers[header], header))
			}
			served.Description = strings.Join(words, " ")
			routes[at] = served
		}
		actions[index] = goingActionV2{
			Action: action.Action, Description: action.Description, Routes: routes,
			Relations: action.Relations, Request: action.Request, Example: action.Example,
		}
	}
	return actions
}

// goingTranslateV2 is the translation of row, a /api/v2 row (goingToolRoutesV2), which picks are
// the arguments that pick among its tool's rows: the path the call's arguments fill; each header
// goingV2HeaderArguments binds for the row, carrying its argument's value, as the comment body's
// PUT sends etag in If-Match; and a JSON body of every other argument but the picks and those
// headers' arguments, with the row's fixed body part beside them. It carries no in-process
// condition (goingCondition), so a call sends another server exactly what it sends in-process.
func goingTranslateV2(row goingToolRoute, picks []string) goingTranslator {
	headerArguments := goingV2HeaderArguments[row.Method+" "+row.Pattern]
	unsent := make(map[string]bool, len(row.Path)+len(picks)+len(headerArguments))
	for _, argument := range row.Path {
		unsent[argument] = true
	}
	for _, pick := range picks {
		unsent[pick] = true
	}
	for _, argument := range headerArguments {
		unsent[argument] = true
	}
	return func(_ context.Context, _ goingReader, call goingCallInput) (goingCall, error) {
		body := make(map[string]any, len(call.arguments)+len(row.Body))
		for name, value := range call.arguments {
			if !unsent[name] {
				body[name] = value
			}
		}
		maps.Copy(body, row.Body)
		var header http.Header
		if len(headerArguments) > 0 {
			header = make(http.Header, len(headerArguments))
			for name, argument := range headerArguments {
				header.Set(name, goingText(call.arguments, argument))
			}
		}
		return goingCall{path: call.path, header: header, body: body}, nil
	}
}

// GoingDoer is the one thing a caller needs of an HTTP client, so a test watches what was sent
// and whether anything was sent at all.
type GoingDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// GoingCaller performs an action an agent already chose. It holds the catalogue to the proposal
// before it builds anything: an action the catalogue does not hold, a call the action's schema
// refuses - a value outside its bounds among them - a call the bar can never send as written
// (goingUnsendable), a call that breaks the rule the tool's spec states beside its arguments
// (goingToolRules), and a call no row of the action takes, each answer an error of their own with
// no request made. What the chosen row's route takes is that row's translation's to say
// (goingToolRoute.Translate), and every read the translation makes to say it - a document's id
// from its slug, a session's id from its title - goes through the same Doer as the write. A call
// that names an argument only the dispatch command performs is answered 400 GOING_INPUT, also
// with no request made (Do).
type GoingCaller struct {
	Catalogue GoingCatalogue
	// BaseURL is the Dispatch server the action is performed against, without a trailing slash;
	// empty for the server's own route table called in-process (server.goingDoer).
	BaseURL string
	// Session is the agent session the caller acts as, which fills the rows addressing it: a
	// follow records this session as a follower of the ask or the comment thread it names. A
	// caller that is no session leaves it empty, and the rows needing one are passed over.
	Session string
	// Run is the run of the command bar the caller acts for, the id its POST answered, which send
	// names in contracts.GoingRunHeader on every write it makes, so each node the write creates or
	// changes carries a changed_by_run tuple to that run's interaction. A caller acting for no run
	// leaves it empty, and no header is sent. Each going_runs id names one interaction node,
	// distinct from the conversation it belongs to.
	Run  string
	Doer GoingDoer

	// resumeAfter says what of a call's first requests an earlier try of its call landed
	// (goingLandedBefore), which a translation's own refusal words for what of the write already
	// stands (goingCallInput.resumes); nil for none.
	resumeAfter func(specs []goingSend) []goingWriteRequest
	// knownSession is the listener's own lookup of one session, running or not
	// (server.goingKnownSession), which a send to an agent resolves its recipient by
	// (goingReader.recipient); nil for a call to another server's table, which reads the roster
	// alone.
	knownSession func(ctx context.Context, id string) (bool, error)
	// sendIssue is the issue a send to an agent session is posted on, which fills the rows that
	// bind goingSendIssue: the issue a row of a run's plan names (going_messages.go). Empty for a
	// call that names none, which takes the tool's row that sends to the session itself.
	sendIssue string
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

// list is the route that serves this catalogue: GET /api/v1/going/catalogue for the /api/v1
// catalogue, GET /api/v2/going-actions for the /api/v2 one.
func (c GoingCatalogue) list() string {
	if c.version == apiV2 {
		return goingActionsPath
	}
	return goingCataloguePath
}

// GoingArgumentError is the refusal of a call the action's own schema or its spec's rule does not
// accept, that no row of the action takes, or that the bar can never send as written
// (goingUnsendable, a translation's goingUntranslatable), raised before any request for the same
// reason. Reason is the refusal alone, which the bar's panel shows as it stands; Error names the
// action before it, for a caller that holds no line naming the action.
type GoingArgumentError struct {
	Action string
	Reason string
}

func (e GoingArgumentError) Error() string {
	return fmt.Sprintf("%s: %s", e.Action, e.Reason)
}

// goingPrepared is one call made ready to send: the action, the row it performs, the arguments
// it was given and what the row's translation made of them.
type goingPrepared struct {
	action    string
	route     GoingRoute
	arguments map[string]any
	call      goingCall
}

// Do performs one catalogue action with the arguments given: the action's first row the call
// fills (chooseGoingRoute), with what that row's translation makes of the arguments. Nothing is
// sent until the catalogue holds the action and the tool's own schema accepts the call; a write
// that must land first (a reasoned close's reason) is sent first, and a refusal of it is the
// answer, with the row's own write not sent. Every action of the catalogue writes, so every request
// Do sends names the caller's Run, where it has one.
//
// On the /api/v2 catalogue a row's translation is goingTranslateV2. An argument that picks a
// row stays out of the JSON body, and a header binding sends it as that header instead. Every
// other argument its path does not take is sent beside the row's fixed body part.
//
// remove_external_link is CLI-only: that command reads, filters and fences the remaining set.
// The catalogue refuses it with 400 before any request instead of forwarding an ignored field;
// prepare, which a plan's rows and the agent's calls go through, refuses it as a call the bar can
// never send, in the words of the person reading the bar's panel (goingUnsendable).
func (c GoingCaller) Do(ctx context.Context, action string, arguments map[string]any) (*http.Response, error) {
	if _, named := arguments["remove_external_link"]; action == "dispatch_issue_update" && named {
		response := httptest.NewRecorder()
		writeVersionedError(response, c.Catalogue.version, apicode.GoingInput, 0,
			"remove_external_link is CLI-only. Use dispatch issue-update --remove-external-link.")
		return response.Result(), nil
	}
	prepared, err := c.prepare(ctx, action, arguments)
	if err != nil {
		return nil, err
	}
	response, _, err := c.send(ctx, prepared, nil)
	return response, err
}

// prepare holds a call to the catalogue and the action's schema, reads a write's `ref` as the
// place it names (goingRefPlace), refuses a call the bar can never send (goingUnsendable), in the
// words its person reads, and one that breaks the tool's rule (goingToolRules), in the spec's,
// chooses its row and translates it, reading what the translation needs through the Doer, and
// sends no write. Each row of a plan is prepared when the agent proposes it, when the person
// approves it and when it runs (goingReadRow, routeSends).
func (c GoingCaller) prepare(ctx context.Context, action string, arguments map[string]any) (goingPrepared, error) {
	entry, held := c.Catalogue.Lookup(action)
	if !held {
		return goingPrepared{}, GoingUnknownActionError{Action: action, List: c.Catalogue.list()}
	}
	if reason := checkGoingArguments(entry.Request, arguments); reason != "" {
		return goingPrepared{}, GoingArgumentError{Action: action, Reason: reason}
	}
	arguments, why := goingRefPlace(action, arguments)
	if why == "" {
		why = goingUnsendable(action, arguments)
	}
	if why != "" {
		return goingPrepared{}, GoingArgumentError{Action: action, Reason: why}
	}
	if rule := goingToolRules[action]; rule != nil {
		if reason := rule(arguments, entry.rule); reason != "" {
			return goingPrepared{}, GoingArgumentError{Action: action, Reason: reason}
		}
	}
	choosing := arguments
	if c.sendIssue != "" {
		// The issue fills its binding alone: the tool's schema took no argument of the name.
		choosing = maps.Clone(arguments)
		choosing[goingSendIssue] = c.sendIssue
	}
	route, values, chosen := chooseGoingRoute(entry, choosing, c.Session)
	if !chosen {
		return goingPrepared{}, GoingArgumentError{Action: action, Reason: goingNoRouteReason(entry)}
	}
	call, err := route.translate(ctx, c.reader(), goingCallInput{arguments: arguments, path: values, session: c.Session, resumed: c.resumeAfter})
	if err != nil {
		var untranslatable goingUntranslatable
		if errors.As(err, &untranslatable) {
			return goingPrepared{}, GoingArgumentError{Action: action, Reason: string(untranslatable)}
		}
		return goingPrepared{}, err
	}
	return goingPrepared{action: action, route: route, arguments: arguments, call: call}, nil
}

// send sends a prepared call: each write that must land first, then the row's own, and answers
// the answer of the request that ended it - the row's own, or one sent first that did not land -
// beside how each request it sent went (goingWriteRequest). A request landed where it was
// answered below 300. landed is the requests an earlier write of the same invocation already
// landed that the call starts with: each the call still starts with, by method, path and body
// (goingSameSend), is not sent again and stands in the record as it was, and the call resumes at
// the first after them. A call every one of whose requests landed before sends nothing and answers
// no response. A request that could not be built or sent ends the call with its error and the
// requests before it.
func (c GoingCaller) send(ctx context.Context, prepared goingPrepared, landed []goingWriteRequest) (*http.Response, []goingWriteRequest, error) {
	requests, err := prepared.call.requests(prepared.route)
	if err != nil {
		return nil, nil, fmt.Errorf("encode %s: %w", prepared.action, err)
	}
	sent := make([]goingWriteRequest, 0, len(requests))
	resuming := true
	for index, spec := range requests {
		resuming = resuming && index < len(landed) && goingSameSend(landed[index], spec)
		if resuming {
			sent = append(sent, landed[index])
			continue
		}
		request, err := spec.build(ctx, c.BaseURL)
		if err != nil {
			return nil, sent, err
		}
		if c.Run != "" {
			request.Header.Set(contracts.GoingRunHeader, c.Run)
		}
		response, err := c.Doer.Do(request)
		if err != nil {
			return nil, sent, err
		}
		record := goingWriteRequest{Method: spec.method, Path: spec.path, BodySHA256: spec.digest(),
			Outcome: goingWriteOutcome{OK: response.StatusCode < http.StatusMultipleChoices, Status: response.StatusCode}}
		if index == len(requests)-1 || !record.Outcome.OK {
			return response, append(sent, record), nil
		}
		answer, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		record.Made = goingMadeID(answer)
		sent = append(sent, record)
	}
	return nil, sent, nil
}

// reader is the reads a translation makes, through the caller's own Doer, and the listener's own
// lookup of a send's recipient where the caller carries one.
func (c GoingCaller) reader() goingReader {
	return goingReader{doer: c.Doer, base: c.BaseURL, knownSession: c.knownSession}
}

// chooseGoingRoute is the row a call performs and the value of each placeholder of its path: the
// action's first row whose guard the call satisfies and every one of whose placeholders the call
// fills, with a text or a number (goingArgumentText: a document's version), so a document write
// naming its issue takes the issue's row and the same write naming the document alone takes the
// document's.
func chooseGoingRoute(entry GoingAction, arguments map[string]any, session string) (GoingRoute, map[string]string, bool) {
	for _, route := range entry.Routes {
		if !route.takes(arguments) {
			continue
		}
		values, filled := make(map[string]string, len(route.path)), true
		for placeholder, argument := range route.path {
			value := session
			if argument != goingCallerSession {
				named, held := arguments[argument]
				_, isBoolean := named.(bool)
				text, isText := goingArgumentText(named)
				if !held || !isText || isBoolean {
					filled = false
					break
				}
				value = text
			}
			if value == "" {
				filled = false
				break
			}
			values[placeholder] = value
		}
		if filled {
			return route, values, true
		}
	}
	return GoingRoute{}, nil, false
}

// takes reports whether the call satisfies the row's guard. A nil guard value requires the
// argument to be absent; goingArgumentPresent requires it to be named, even if its value is
// empty or nil. The schema, checked before route selection, decides whether that value is valid.
func (route GoingRoute) takes(arguments map[string]any) bool {
	switch {
	case route.whenArgument == "":
		return true
	case route.whenValue == goingArgumentPresent:
		_, present := arguments[route.whenArgument]
		return present
	case route.whenValue == nil:
		_, present := arguments[route.whenArgument]
		return !present
	case route.whenValue == goingAnID:
		reference, _ := arguments[route.whenArgument].(string)
		return goingIsID(reference)
	}
	return arguments[route.whenArgument] == route.whenValue
}

// goingPath is pattern with each placeholder replaced by its value, escaped for a path.
func goingPath(pattern string, values map[string]string) string {
	path := pattern
	for placeholder, value := range values {
		path = strings.ReplaceAll(path, "{"+placeholder+"}", url.PathEscape(value))
	}
	return path
}

// goingNoRouteReason says what each of the action's rows wanted and the call did not name, so a
// proposal missing the one argument that chooses a row is told which. A row that binds two
// placeholders to one argument names it once.
func goingNoRouteReason(entry GoingAction) string {
	wants := make([]string, 0, len(entry.Routes))
	for _, route := range entry.Routes {
		named := make([]string, 0, len(route.path))
		for _, argument := range route.path {
			switch argument {
			case goingCallerSession:
				argument = "the calling session"
			case goingSendIssue:
				argument = "an issue the session works on"
			}
			named = append(named, argument)
		}
		sort.Strings(named)
		named = slices.Compact(named)
		want := route.Method + " " + route.Pattern
		if len(named) > 0 {
			want += " needs " + strings.Join(named, ", ")
		}
		switch {
		case route.whenArgument == "":
		case route.whenValue == nil:
			want += " without " + route.whenArgument
		default:
			want += fmt.Sprintf(" with %s %v", route.whenArgument, route.whenValue)
		}
		wants = append(wants, want)
	}
	return "these arguments name no route of this action: " + strings.Join(wants, "; ")
}

// checkGoingArguments holds a proposed call to one action's schema: every required argument is
// named, every named argument is one the action takes, and each value is what its field holds,
// within the bounds its field states. The answer is the refusal, empty for a call the schema
// accepts.
func checkGoingArguments(fields []contracts.ToolField, arguments map[string]any) string {
	// The names first, whole: the "takes no argument" check below reads every field, not the
	// ones a refusal did not stop at.
	declared := make(map[string]contracts.ToolField, len(fields))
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

// checkGoingValue answers why value is not what field holds, empty where it is: of another kind,
// or outside the bounds field states (goingTextBound, goingCountBound, goingNumberBound).
func checkGoingValue(field contracts.ToolField, value any) string {
	if value == nil {
		if field.Nullable {
			return ""
		}
		return "is null, which it may not be"
	}
	switch field.Kind {
	case contracts.ToolFieldString:
		text, ok := value.(string)
		if !ok {
			return "must be a string"
		}
		return goingTextBound(field, itemblocks.Units16(text))
	case contracts.ToolFieldEnum:
		text, ok := value.(string)
		if !ok || !slices.Contains(field.Values, text) {
			return "must be one of " + strings.Join(field.Values, ", ")
		}
	case contracts.ToolFieldNumber:
		number, ok := goingNumber(value)
		if !ok {
			return "must be a number"
		}
		return goingNumberBound(field, number)
	case contracts.ToolFieldBoolean:
		if _, ok := value.(bool); !ok {
			return "must be true or false"
		}
	case contracts.ToolFieldArray:
		items, ok := value.([]any)
		if !ok {
			return "must be an array"
		}
		if reason := goingCountBound(field, len(items)); reason != "" {
			return reason
		}
		for index, item := range items {
			if reason := checkGoingValue(*field.Item, item); reason != "" {
				return fmt.Sprintf("item %d %s", index, reason)
			}
		}
	case contracts.ToolFieldObject:
		nested, ok := value.(map[string]any)
		if !ok {
			return "must be an object"
		}
		if reason := checkGoingArguments(field.Fields, nested); reason != "" {
			return "holds no valid value: " + reason
		}
	case contracts.ToolFieldAny:
	}
	return ""
}

// goingTextBound is why a text of length UTF-16 units, as its spec and every route count a text
// (itemblocks.Units16), is outside the bounds field states, "" where it is within them: over its
// most, in the words a route refuses a text over its cap with (capExceededError).
func goingTextBound(field contracts.ToolField, length int) string {
	switch {
	case field.Min != nil && float64(length) < *field.Min:
		return fmt.Sprintf("is %s long, and must be at least %s", goingCount(length, "character"), goingNumberText(*field.Min))
	case field.Max != nil && float64(length) > *field.Max:
		limit := int(*field.Max)
		return fmt.Sprintf("is %d characters over the %d-character limit (%d/%d)", length-limit, limit, length, limit)
	}
	return ""
}

// goingCountBound is why a list of count items is outside the bounds field states, "" where it
// is within them.
func goingCountBound(field contracts.ToolField, count int) string {
	switch {
	case field.Min != nil && float64(count) < *field.Min:
		return fmt.Sprintf("holds %s, and must hold at least %s", goingCount(count, "item"), goingNumberText(*field.Min))
	case field.Max != nil && float64(count) > *field.Max:
		return fmt.Sprintf("holds %s, and may hold at most %s", goingCount(count, "item"), goingNumberText(*field.Max))
	}
	return ""
}

// goingNumberBound is why number is outside the bounds field states, "" where it is within them.
func goingNumberBound(field contracts.ToolField, number float64) string {
	switch {
	case field.Min != nil && number < *field.Min:
		return fmt.Sprintf("is %s, and must be at least %s", goingNumberText(number), goingNumberText(*field.Min))
	case field.Max != nil && number > *field.Max:
		return fmt.Sprintf("is %s, and may be at most %s", goingNumberText(number), goingNumberText(*field.Max))
	}
	return ""
}

// goingCount is count of unit, the unit plural for any count but one.
func goingCount(count int, unit string) string {
	if count == 1 {
		return "1 " + unit
	}
	return strconv.Itoa(count) + " " + unit + "s"
}

// goingNumberText is number in its shortest decimal form.
func goingNumberText(number float64) string {
	return strconv.FormatFloat(number, 'f', -1, 64)
}

// goingNumber is value as a number, and whether it is one, whatever Go type decoded it: a JSON
// number decodes to float64, or json.Number, and a call a test or the server builds may hold an
// int.
func goingNumber(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case json.Number:
		parsed, err := number.Float64()
		return parsed, err == nil
	}
	return 0, false
}
