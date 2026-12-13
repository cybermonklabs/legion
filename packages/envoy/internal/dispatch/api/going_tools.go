package api

// going_tools.go is the table of the dispatch tools a command-bar run reads and writes Dispatch
// through, one entry per tool spec of packages/contracts/src/dispatch-tools.ts, by the tool's own
// name: goingWriteTools, the tools that change something, each with the rows of the route table
// it writes, how a call becomes what each row's route takes, how its item is read before and
// after the write, how the write is undone, the class of change it is and the event its route
// appends; goingReadTools, the tools that change nothing, each with the rows it reads; and
// goingExcludedRoutes, the routes a person may call that no tool calls, each with its reason.
// TestEveryPersonRouteHasATool holds the three to the route table: every route a person's
// credential passes is a row of a tool or an excluded route.
//
// The write catalogue a run performs stays at /api/v1 (server.going). Reads use the version
// their tool names, including /api/v2-only reads. The route inventory follows the route table's
// successors for equivalent mounts, so an existing /api/v1 tool covers its /api/v2 successor,
// while a distinct /api/v2 route needs its own tool or an explicit exclusion.
//
// A tool whose spec binds its routes (contracts.DispatchTool.Routes) names no rows here: its rows
// are its bindings, each translated by goingTranslateBound, so the binding is written once, in the
// spec, and serves the `dispatch` command and this server alike (goingToolRows).

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// goingToolRoute is one row of the server's table a tool calls: how a call fills the row's path,
// the argument whose value picks the row where a tool calls two that differ by what it was asked
// to do, the graph relations a write of it makes, what the row's route takes of a call's
// arguments, and the rows a write's undo writes through.
type goingToolRoute struct {
	Method  string
	Pattern string
	// Path binds each placeholder of Pattern to the tool argument that fills it, or to
	// goingCallerSession. Every placeholder is bound and every binding is a placeholder, which
	// buildGoingCatalogue holds the table to.
	Path map[string]string
	// WhenArgument and WhenValue pick this row among the tool's: a claim and its release are
	// one tool and two rows, told apart by `release`. WhenValue goingAnID picks the row for a call
	// whose WhenArgument is a whole id, as an edit of a document named by id is told apart from one
	// named by slug. An empty WhenArgument is a row nothing guards.
	WhenArgument string
	WhenValue    any
	// Relations are the graph relations this row's write makes, each a structural edge kind
	// (model.GraphEdgeKinds) or a `block[]` attribute of a typed block (pmdoc.LinkKinds).
	Relations []string
	// Translate turns a call's arguments into what this row's route takes, as the route stands
	// (going_translate.go): a document named by slug resolved to the id its path takes, a
	// session named by title to its id, an argument the route reads under another name moved
	// there. Every write row has one, which buildGoingCatalogue holds the table to.
	Translate goingTranslator
	// UndoRoutes are the rows of the table an undo of this row's write writes through, none for
	// a write that is not undone (goingWriteTool.Undo).
	UndoRoutes []string
	// Body is the fixed part of the body a call of this row sends beside the tool's arguments:
	// the state a /api/v2 state route moves to, such as {"state": "resolved"} on PUT
	// /api/v2/asks/{id}/state. No member of it is an argument of the tool, which
	// buildGoingCatalogue holds the table to.
	Body map[string]any
}

// goingIDGuard is the type of goingAnID.
type goingIDGuard struct{}

// goingAnID, as a row's WhenValue, picks the row for a call whose WhenArgument is a whole id
// (goingIsID) rather than a name.
var goingAnID goingIDGuard

// String is how a refusal that names the row's guard says it (goingNoRouteReason).
func (goingIDGuard) String() string { return "a whole id" }

// The routes the undos write through beside the catalogue's own rows, named once each, and the
// three an upload writes through, whose owner a write reads before it (goingRouteUploadOwner).
const (
	goingIssueMessageRoute  = http.MethodPost + " /api/v1/issues/{key}/messages"
	goingIssuePatchRoute    = http.MethodPatch + " /api/v1/issues/{key}"
	goingClaimRoute         = http.MethodPost + " /api/v1/issues/{key}/claim"
	goingReleaseRoute       = http.MethodDelete + " /api/v1/issues/{key}/claim"
	goingAskResolveRoute    = http.MethodPost + " /api/v1/asks/{id}/resolve"
	goingAskEditRoute       = http.MethodPatch + " /api/v1/asks/{id}"
	goingCommentReopenRoute = http.MethodPost + " /api/v1/comments/{id}/reopen"
	goingCommentResolve     = http.MethodPost + " /api/v1/comments/{id}/resolve"
	goingCommentRejectRoute = http.MethodPost + " /api/v1/comments/{id}/reject"
	goingCommentEditRoute   = http.MethodPatch + " /api/v1/comments/{id}"
	goingMessageEditRoute   = http.MethodPatch + " /api/v1/messages/{id}"
	goingIssueUploadRoute   = http.MethodPost + " /api/v1/issues/{key}/artifacts"
	goingProjectUploadRoute = http.MethodPost + " /api/v1/projects/{key}/artifacts"
	goingAgentUploadRoute   = http.MethodPost + " /api/v1/agents/{session_id}/artifacts"
)

// The two routes of a project's proven-sessions setting, each the other's undo
// (dispatch_project_update).
const (
	goingProvenSessionsOnRoute  = http.MethodPut + " /api/v1/projects/{key}/proven-sessions"
	goingProvenSessionsOffRoute = http.MethodDelete + " /api/v1/projects/{key}/proven-sessions"
)

// goingUploadNames is the argument of each action that names the document its upload writes, by
// action: an upload whose name is the name or the slug of a document its owner already holds is
// that document's next version (artifactByNameOrSlugSQL), so a plan's row of such an action reads
// which document its name finds before anything of it is sent (rowUpload).
var goingUploadNames = map[string]string{"dispatch_artifact": "name"}

// goingRouteUploadOwner is the owner an upload's route writes to, resolved from the values of its
// path as that route resolves them: the issue (uploadArtifact), the project
// (uploadProjectArtifact) or the session (uploadAgentArtifact), each value exactly as the route
// reads it; false for a route that is no upload, or a value it lacks.
func goingRouteUploadOwner(route GoingRoute, values map[string]string) (artifactTarget, bool) {
	switch route.Method + " " + route.Pattern {
	case goingIssueUploadRoute:
		issue := values["key"]
		return artifactTarget{IssueKey: &issue}, issue != ""
	case goingProjectUploadRoute:
		return artifactTarget{Project: values["key"]}, values["key"] != ""
	case goingAgentUploadRoute:
		return artifactTarget{Session: values["session_id"]}, values["session_id"] != ""
	}
	return artifactTarget{}, false
}

// goingUndoKind is one of the four ways a write is undone.
type goingUndoKind string

const (
	// goingUndoReverse runs the write's reverse, a route of the table whether or not a tool
	// calls it: a claim is released, a resolved comment reopened and a reopened one resolved
	// again, an ask the run opened retracted, a suggestion the run posted rejected while it is
	// still open, a project's proven-sessions setting turned back the way it came.
	goingUndoReverse goingUndoKind = "reverse"
	// goingUndoWriteBack writes the value the write found back over it: an issue's fields, an
	// ask's text, a document's content, a comment's or an issue message's body.
	goingUndoWriteBack goingUndoKind = "write_back"
	// goingUndoCloseCreated closes an issue the run created, posting nothing on it.
	goingUndoCloseCreated goingUndoKind = "close_created"
	// goingUndoNotUndone is a write that stays as it is, named "sent, not undone": one that
	// reached a person or a session at once (a message, a broadcast, an answer, a review), or one
	// Dispatch serves no reverse of and whose value before no read keeps. A delete of a comment or
	// an issue message is named "deleted, not undone": nothing restores a deleted post. A record
	// of a deploy is named "recorded, not undone": no route removes a deploy's record. Each table
	// entry of this kind says which, beside it.
	goingUndoNotUndone goingUndoKind = "not_undone"
)

// goingWriteClass is the kind of change a write tool makes, which decides what waits for the
// person's approval.
type goingWriteClass string

const (
	goingClassField       goingWriteClass = "field"
	goingClassLink        goingWriteClass = "link"
	goingClassClaim       goingWriteClass = "claim"
	goingClassCreatePlain goingWriteClass = "create_plain"
	goingClassCreateText  goingWriteClass = "create_text"
	goingClassText        goingWriteClass = "text"
	goingClassSuggestion  goingWriteClass = "suggestion"
	goingClassMessage     goingWriteClass = "message"
	goingClassBroadcast   goingWriteClass = "broadcast"
	goingClassReview      goingWriteClass = "review"
	goingClassAskAnswer   goingWriteClass = "ask_answer"
	goingClassDecision    goingWriteClass = "decision"
	goingClassResult      goingWriteClass = "result"
	goingClassSetting     goingWriteClass = "setting"
	goingClassStop        goingWriteClass = "stop"
)

// goingWriteClasses is every class a write tool may name.
var goingWriteClasses = []goingWriteClass{
	goingClassField, goingClassLink, goingClassClaim, goingClassCreatePlain, goingClassCreateText,
	goingClassText, goingClassSuggestion, goingClassMessage, goingClassBroadcast, goingClassReview,
	goingClassAskAnswer, goingClassDecision, goingClassResult, goingClassSetting, goingClassStop,
}

// goingNoEvent is the event of a write tool whose route appends no event: a deployment setting
// the outbox never publishes, a person's own read mark.
const goingNoEvent = "none"

// goingObserve reads what a write of one tool changes: before it (answer nil) and after it, where
// answer is what the write's route answered, status its status and before what the read before
// saw (goingObserver.observe).
type goingObserve func(o goingObserver, ctx context.Context, prepared goingPrepared, answer []byte, status int, before goingObservation) (goingObservation, error)

// goingWriteTool is one tool that changes something.
type goingWriteTool struct {
	// Routes are the tool's rows, tried in order: the row a call performs is the first whose
	// guard it satisfies and whose placeholders it fills. Nil for a tool whose spec binds its
	// routes, whose rows are those bindings (goingToolRows).
	Routes []goingToolRoute
	// Observe reads the tool's item before and after its write; nil reads nothing before a
	// write that makes an item and the made item's id after it (goingObserver.made).
	Observe goingObserve
	// Undo is how a write of the tool is undone. UndoRoutes are the rows a bound tool's undo
	// writes through; a tool that names its own rows names them on each row.
	Undo       goingUndoKind
	UndoRoutes []string
	// Class is the kind of change the write is.
	Class goingWriteClass
	// NoDelivery is a tool of the message class whose write stores no message of its own: its
	// row waits for the person as a message's does, and its result names no delivery
	// (goingRowDelivery).
	NoDelivery bool
	// Event is the event type (model.Event.Type) the tool's route appends, goingNoEvent for a
	// route that appends none.
	Event string
	// Proposed is a tool the answer run's decision offers (going_decision.go), the actions of the
	// catalogue it serves at GET /api/v1/going/catalogue. going/record_test.go says what
	// going/decision_models.json measured, and the follow tools' entry below why neither is offered.
	Proposed bool
	// Refused reads the body of an answer below 300 of the tool's route, for a route that answers
	// 2xx for an outcome in which nothing it was asked for was done: the code and the words a row
	// of the tool is kept failed with (recordRow), and true where the answer is such a refusal;
	// false for an answer that is the write done, and for a body that does not read, cut or
	// replayed with none. Nil for a tool whose every answer below 300 is its write done.
	Refused func(body []byte) (code, message string, refused bool)
}

// goingReadTool is one tool that changes nothing: the rows it reads. A tool whose spec binds its
// routes names none, and its rows are those bindings (goingToolRows). Every row binds a call's
// arguments to its path (Path), the answer run's own reads among them, which the bar's agent reads
// through their rows as the person does and the answer run reads in process.
type goingReadTool struct {
	Routes []goingToolRoute
	// Pick is the row of Routes a call reads, by "<METHOD> <pattern>", and what that row's route
	// takes of the call, for a tool whose command reads the item its arguments name rather than
	// the first of its rows they fill: an item named by a reference, above all. origins is the
	// server's origins (Deps.Origins), at any of which a dashboard URL names an item. Nil for a
	// tool whose call reads its first row whose guard the arguments satisfy and whose placeholders
	// they fill (goingReadCall).
	Pick func(arguments map[string]any, origins text.Origins) (string, goingCall, error)
	// Choose is the row of Routes a call is sent to, and what that row's route takes of it, for a
	// tool whose row hangs on what the item its arguments name is, which Choose reads through
	// read first: dispatch_doc_read reads an uploaded file at one of its versions where it reads
	// a document's text (goingChooseDocRead). Pick names the row such a call reads with no read
	// made (GoingReadRoute). Nil for a tool whose row its arguments pick alone.
	Choose func(ctx context.Context, read goingReader, arguments map[string]any, origins text.Origins) (string, goingCall, error)
}

// goingToolRows is the rows of the tool spec names: the rows its entry names, or, for a spec that
// binds its routes, one row per binding, each translated by goingTranslateBound and undone
// through undo. ok is false where the two disagree: an entry naming rows for a bound spec, which
// would state its routes twice, or none for a spec that binds none.
func goingToolRows(spec contracts.DispatchTool, named []goingToolRoute, undo []string) (rows []goingToolRoute, ok bool) {
	if len(spec.Routes) == 0 {
		return named, len(named) > 0
	}
	if len(named) > 0 {
		return nil, false
	}
	rows = make([]goingToolRoute, 0, len(spec.Routes))
	for _, binding := range spec.Routes {
		path := binding.Path
		if path == nil {
			path = map[string]string{}
		}
		rows = append(rows, goingToolRoute{
			Method: binding.Method, Pattern: binding.Pattern, Path: path,
			Translate: goingTranslateBound(binding), UndoRoutes: undo,
		})
	}
	return rows, true
}

// goingTranslateBound is the translation of a row a spec binds: the path as chooseGoingRoute
// filled it, each argument the binding sends in the query under its own name, a list sent as one
// parameter per item, and, for every method but GET, a JSON body of each argument the binding
// sends in it, under its own name, with the session the caller acts as in its actor where it
// acts as one, as the `dispatch` command's generic command sends it.
func goingTranslateBound(binding contracts.ToolRoute) goingTranslator {
	return func(ctx context.Context, read goingReader, call goingCallInput) (goingCall, error) {
		bound := goingCall{path: call.path}
		// Keep the resolved id in the prepared path used for the write and its landing.
		if binding.Method == http.MethodPost && binding.Pattern == "/api/v1/comments/{id}/reopen" {
			id, err := goingPostID(ctx, read, "comment", call.path["id"])
			if err != nil {
				return goingCall{}, err
			}
			bound.path = map[string]string{"id": id}
		}
		for _, name := range binding.Query {
			value, named := call.arguments[name]
			if !named || value == nil {
				continue
			}
			if bound.query == nil {
				bound.query = url.Values{}
			}
			items, many := value.([]any)
			if !many {
				items = []any{value}
			}
			for _, item := range items {
				text, isText := goingArgumentText(item)
				if !isText {
					return goingCall{}, goingUntranslatable(fmt.Sprintf("%s is sent in the query, which takes no %T", name, item))
				}
				bound.query.Add(name, text)
			}
		}
		if binding.Method != http.MethodGet {
			bound.body = goingPick(call.arguments, binding.Body...)
			if call.session != "" {
				bound.body["actor"] = goingActorSession(call.session)
			}
		}
		return bound, nil
	}
}

// goingArgumentText is an argument as a path segment or a query parameter carries it: a text as
// it is, a number in its shortest decimal form, and a boolean as true or false, the words every
// route that reads one takes. Any other value has none.
func goingArgumentText(value any) (string, bool) {
	switch value := value.(type) {
	case string:
		return value, true
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64), true
	case json.Number:
		return value.String(), true
	case int:
		return strconv.Itoa(value), true
	case bool:
		return strconv.FormatBool(value), true
	}
	return "", false
}

// goingTurnNotStopped is the code a row of a stop is kept failed with where its session stopped
// nothing (goingStopRefusal).
const goingTurnNotStopped = "TURN_NOT_STOPPED"

// goingStopRefusal reads the answer of a stop's route (agentInterruptResponse), which answers 200
// for each outcome the session gives: stopped is the stop done; nothing_to_stop, a turn that was
// not running, and cannot_stop, a session that does not stop its turns, are refused
// TURN_NOT_STOPPED in the words the live view's Stop shows for them (AgentConversationPage): that
// there was nothing to stop, or the session's reason.
func goingStopRefusal(body []byte) (code, message string, refused bool) {
	var answer agentInterruptResponse
	if json.Unmarshal(body, &answer) != nil {
		return "", "", false
	}
	switch answer.Outcome {
	case agentstream.NothingToStop:
		return goingTurnNotStopped, "There was nothing to stop.", true
	case agentstream.CannotStop:
		return goingTurnNotStopped, cmp.Or(answer.Reason, "This session could not stop the turn."), true
	}
	return "", "", false
}

// goingWriteTools is every dispatch tool that changes something, by the tool's own name.
//
// The rows of a tool that names its own are tried in order, so the row a call performs is the
// first whose guard it satisfies and whose placeholders it fills: a document write names its
// issue, else its project, else the document itself.
var goingWriteTools = map[string]goingWriteTool{
	// A created issue is closed by its undo, with nothing posted on it.
	"dispatch_issue": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/issues", Path: map[string]string{},
			Relations:  []string{"child_of", "blocked_by", "affects", "mentions"},
			Translate:  goingArgumentsAsBody,
			UndoRoutes: []string{goingIssuePatchRoute},
		}},
		Observe: goingObserver.issueCreated, Undo: goingUndoCloseCreated,
		Class: goingClassCreatePlain, Event: "issue.created", Proposed: true,
	},
	"dispatch_issue_update": {
		Routes: []goingToolRoute{{
			Method: http.MethodPatch, Pattern: "/api/v1/issues/{key}",
			Path:       map[string]string{"key": "issue"},
			Relations:  []string{"child_of", "affects"},
			Translate:  goingTranslateIssueUpdate,
			UndoRoutes: []string{goingIssuePatchRoute},
		}},
		Observe: goingObserver.issueUpdated, Undo: goingUndoWriteBack,
		Class: goingClassField, Event: "issue.updated", Proposed: true,
	},
	// A blocker add or remove changes only the links it names, under the issue route's own locks
	// (needs_add, needs_remove), so another writer's link made meanwhile stays. Its undo writes the
	// issue's whole blocked-by list it found back while the issue still holds the list it left.
	//
	// Neither is an action of the answer run's decision (Proposed): going/decision_models.json
	// measured the decision model on neither, and bakeoff/cases.json asks for neither, which
	// TestTheCaseSetCoversTheCatalogue holds every proposed action to. The decision's choice names
	// the line on top alone (goingLineOnTopOf). The run's agent finds both with find_tools, and its
	// plan takes a row of either (AgentListener.planCall).
	"dispatch_issue_blocker_add": {
		Routes: []goingToolRoute{{
			Method: http.MethodPatch, Pattern: "/api/v1/issues/{key}",
			Path:       map[string]string{"key": "issue"},
			Relations:  []string{"blocked_by"},
			Translate:  goingTranslateBlockers(goingNeedsAdd),
			UndoRoutes: []string{goingIssuePatchRoute},
		}},
		Observe: goingObserver.blockersChanged, Undo: goingUndoWriteBack,
		Class: goingClassField, Event: "issue.updated",
	},
	"dispatch_issue_blocker_remove": {
		Routes: []goingToolRoute{{
			Method: http.MethodPatch, Pattern: "/api/v1/issues/{key}",
			Path:       map[string]string{"key": "issue"},
			Relations:  []string{"blocked_by"},
			Translate:  goingTranslateBlockers(goingNeedsRemove),
			UndoRoutes: []string{goingIssuePatchRoute},
		}},
		Observe: goingObserver.blockersChanged, Undo: goingUndoWriteBack,
		Class: goingClassField, Event: "issue.updated",
	},
	// A release is undone by taking the claim back only where the caller held it before, and a
	// claim by releasing it.
	"dispatch_claim": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodDelete, Pattern: "/api/v1/issues/{key}/claim",
				Path: map[string]string{"key": "issue"}, WhenArgument: "release", WhenValue: true,
				Translate:  goingTranslateClaim,
				UndoRoutes: []string{goingClaimRoute},
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/claim",
				Path:       map[string]string{"key": "issue"},
				Translate:  goingTranslateClaim,
				UndoRoutes: []string{goingReleaseRoute},
			},
		},
		Observe: goingObserver.claimed, Undo: goingUndoReverse,
		Class: goingClassClaim, Event: "issue.claimed", Proposed: true,
	},
	// An ask the turn opened is retracted.
	"dispatch_ask": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/asks",
				Path:       map[string]string{"key": "issue"},
				Relations:  []string{"owned_by", "anchored_to", "followed_by", "mentions"},
				Translate:  goingTranslateIssueAsk,
				UndoRoutes: []string{goingAskResolveRoute},
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/asks",
				Path:       map[string]string{"id": "artifact"},
				Relations:  []string{"owned_by", "anchored_to", "followed_by", "mentions"},
				Translate:  goingTranslateDocumentAsk,
				UndoRoutes: []string{goingAskResolveRoute},
			},
		},
		Observe: goingObserver.askOpened, Undo: goingUndoReverse,
		Class: goingClassMessage, Event: "ask.opened", Proposed: true,
	},
	"dispatch_edit_ask": {
		Routes: []goingToolRoute{{
			Method: http.MethodPatch, Pattern: "/api/v1/asks/{id}",
			Path: map[string]string{"id": "ask"}, Relations: []string{"mentions"},
			Translate:  goingTranslateEditAsk,
			UndoRoutes: []string{goingAskEditRoute},
		}},
		Observe: goingObserver.askEdited, Undo: goingUndoWriteBack,
		Class: goingClassText, Event: "ask.edited", Proposed: true,
	},
	// A resolved ask stays resolved: Dispatch serves no reopen of an ask.
	"dispatch_resolve_ask": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve",
			Path:      map[string]string{"id": "ask"},
			Translate: goingTranslateResolveAsk,
		}},
		Observe: goingObserver.askResolved, Undo: goingUndoNotUndone,
		Class: goingClassAskAnswer, Event: "ask.resolved", Proposed: true,
	},
	// A resolved comment is reopened by the route dispatch_reopen_comment calls.
	"dispatch_resolve_comment": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/resolve",
			Path:       map[string]string{"id": "comment"},
			Translate:  goingTranslateCommentID,
			UndoRoutes: []string{goingCommentReopenRoute},
		}},
		Observe: goingObserver.commentResolvedBy, Undo: goingUndoReverse,
		Class: goingClassField, Event: "comment.resolved", Proposed: true,
	},
	// A follow and an unfollow each name an ask or a comment, never both and never neither (the
	// tools' rule, goingToolRules), so the row of the one it names is the one whose placeholders
	// fill. A comment thread's follow records the session's choice on the thread and makes no edge
	// of the graph. Each tool's event is its ask row's; its thread row appends
	// thread.follower_added or thread.follower_removed, which the outbox routes as it routes the
	// ask's, to the session the event names.
	//
	// Neither is an action of the answer run's decision (Proposed), and neither is undone: every
	// row of each binds {session_id} to the calling session (goingCallerSession), and a bar run acts
	// as a person with no session, so its plan refuses every such row (goingReadRow, going_plan.go)
	// and no run writes one. A person's "follow this ask" goes to the full run, whose plan refuses
	// a follow row. Both
	// tools keep their rows here because a person with the `person` scope may call the follower
	// routes, and TestEveryPersonRouteHasATool holds every route a person may call to a tool's
	// row or goingExcludedRoutes.
	"dispatch_follow": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodPut, Pattern: "/api/v1/asks/{id}/followers/{session_id}",
				Path:      map[string]string{"id": "ask", "session_id": goingCallerSession},
				Relations: []string{"followed_by"},
				Translate: goingTranslateNoBody,
			},
			{
				Method: http.MethodPut, Pattern: "/api/v1/comments/{id}/followers/{session_id}",
				Path:      map[string]string{"id": "comment", "session_id": goingCallerSession},
				Translate: goingTranslateCommentID,
			},
		},
		Undo: goingUndoNotUndone, Class: goingClassLink, Event: "ask.follower_added",
	},
	"dispatch_unfollow": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodDelete, Pattern: "/api/v1/asks/{id}/followers/{session_id}",
				Path:      map[string]string{"id": "ask", "session_id": goingCallerSession},
				Relations: []string{"followed_by"},
				Translate: goingTranslateNoBody,
			},
			{
				Method: http.MethodDelete, Pattern: "/api/v1/comments/{id}/followers/{session_id}",
				Path:      map[string]string{"id": "comment", "session_id": goingCallerSession},
				Translate: goingTranslateCommentID,
			},
		},
		Undo: goingUndoNotUndone, Class: goingClassLink, Event: "ask.follower_removed",
	},
	// A comment reaches the people and sessions it mentions when it is posted, so it stays.
	"dispatch_comment": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments",
				Path:      map[string]string{"key": "issue"},
				Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
				Translate: goingTranslateIssueComment,
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/comments",
				Path:      map[string]string{"id": "artifact"},
				Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
				Translate: goingTranslateDocumentComment,
			},
		},
		Undo: goingUndoNotUndone, Class: goingClassText, Event: "comment.created", Proposed: true,
	},
	// A suggestion the run posted is rejected by its undo while it is still open.
	"dispatch_suggest": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments",
				Path:       map[string]string{"key": "issue"},
				Relations:  []string{"owned_by", "anchored_to", "mentions"},
				Translate:  goingTranslateIssueSuggest,
				UndoRoutes: []string{goingCommentRejectRoute},
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/comments",
				Path:       map[string]string{"id": "artifact"},
				Relations:  []string{"owned_by", "anchored_to", "mentions"},
				Translate:  goingTranslateDocumentSuggest,
				UndoRoutes: []string{goingCommentRejectRoute},
			},
		},
		Undo: goingUndoReverse, Class: goingClassSuggestion, Event: "comment.created", Proposed: true,
	},
	// A message reaches its session when it is sent, so it stays.
	"dispatch_message": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/messages",
				Path:      map[string]string{"key": "issue"},
				Relations: []string{"replies_to", "mentions"},
				Translate: goingTranslateIssueMessage,
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/messages/{id}/reply",
				Path:      map[string]string{"id": "in_reply_to"},
				Relations: []string{"replies_to", "mentions"},
				Translate: goingTranslateMessageReply,
			},
		},
		Undo: goingUndoNotUndone, Class: goingClassMessage, Event: "message.created", Proposed: true,
	},
	// The four corrections of a post: an edit replaces its body, a delete removes it. Each names
	// its own post, so the one placeholder binds to the tool's own argument. An edit re-indexes the
	// new body, which is the one edge family a body writes; a delete clears the body, so it writes
	// no edge at all and removes the ones the post had. Each reads the post before it, its author
	// and its body, which its row shows (goingObserver.postEdited, postDeleted). An edit is written
	// back: its route answers the body it replaced (commentEdited, messageEdited), and the undo
	// writes that body back through the same route under a condition that the post still holds
	// the body the edit left (goingCondition.ExpectBody), so words its author wrote since are kept.
	// A delete is not undone: no route restores a deleted post, so it waits for the person in
	// both modes, as every change of text does (going_modes.go), and is named deleted, not undone.
	"dispatch_edit_comment": {
		Routes: []goingToolRoute{{
			Method: http.MethodPatch, Pattern: "/api/v1/comments/{id}",
			Path: map[string]string{"id": "comment"}, Relations: []string{"mentions"},
			Translate:  goingTranslateEditPost,
			UndoRoutes: []string{goingCommentEditRoute},
		}},
		Observe: goingObserver.postEdited, Undo: goingUndoWriteBack, Class: goingClassText, Event: "comment.edited",
	},
	"dispatch_delete_comment": {
		Routes: []goingToolRoute{{
			Method: http.MethodDelete, Pattern: "/api/v1/comments/{id}",
			Path:      map[string]string{"id": "comment"},
			Translate: goingTranslateDeletePost,
		}},
		Observe: goingObserver.postDeleted, Undo: goingUndoNotUndone, Class: goingClassText, Event: "comment.deleted",
	},
	"dispatch_edit_message": {
		Routes: []goingToolRoute{{
			Method: http.MethodPatch, Pattern: "/api/v1/messages/{id}",
			Path: map[string]string{"id": "message"}, Relations: []string{"mentions"},
			Translate:  goingTranslateEditPost,
			UndoRoutes: []string{goingMessageEditRoute},
		}},
		Observe: goingObserver.postEdited, Undo: goingUndoWriteBack, Class: goingClassText, Event: "message.edited",
	},
	"dispatch_delete_message": {
		Routes: []goingToolRoute{{
			Method: http.MethodDelete, Pattern: "/api/v1/messages/{id}",
			Path:      map[string]string{"id": "message"},
			Translate: goingTranslateDeletePost,
		}},
		Observe: goingObserver.postDeleted, Undo: goingUndoNotUndone, Class: goingClassText, Event: "message.deleted",
	},
	// A send to one session, which reaches it when it is sent, so it stays. A send to a session
	// that works on an issue is posted on that issue (going_messages.go) as a message that targets
	// the session, so it is kept and threaded in the issue's conversation: the first row, whose
	// {key} is that issue (goingSendIssue), with the mention and reply edges every issue message
	// makes. A send to a session that works on no issue goes to the session's own conversation,
	// which belongs to no issue: the second row, whose path names the session the tool was asked
	// to reach, not the calling session, so the placeholder binds to the tool's own argument. That
	// body is indexed without its references counted (createStoredMessage: a message with no issue
	// takes refs.IndexItem alone), so it makes no mention edge; a send naming in_reply_to makes
	// the replies_to edge every message reply makes.
	"dispatch_send_to_agent": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/messages",
				Path:      map[string]string{"key": goingSendIssue},
				Relations: []string{"replies_to", "mentions"},
				Translate: goingTranslateSendOnIssue,
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/agents/{session_id}/messages",
				Path: map[string]string{"session_id": "session"}, Relations: []string{"replies_to"},
				Translate: goingTranslateSendToAgent,
			},
		},
		Observe: goingObserver.sentToAgent, Undo: goingUndoNotUndone,
		Class: goingClassMessage, Event: "message.created", Proposed: true,
	},
	// A document's content is written back by an upload of the content read before the edit,
	// under the document's own name, through its owner's upload route. A call naming the
	// document by id, beside the issue or the project its spec requires, takes the first row,
	// the document's own route, since the owner's slug routes read a slug or a filename and
	// never an id. The issue row binds both its placeholders to the issue, so a call naming the
	// issue alone takes it and edits the issue's spec, as the tool's spec says; the translation
	// reads the document's slug from artifact (goingTranslateIssueDocEdit).
	"dispatch_doc_edit": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/edits",
				Path:         map[string]string{"id": "artifact"},
				WhenArgument: "artifact", WhenValue: goingAnID,
				Relations:  []string{"mentions", "needs", "serves"},
				Translate:  goingTranslateDocEdit,
				UndoRoutes: []string{goingIssueUploadRoute, goingProjectUploadRoute},
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/artifacts/{slug}/edits",
				Path:       map[string]string{"key": "issue", "slug": "issue"},
				Relations:  []string{"mentions", "needs", "serves"},
				Translate:  goingTranslateIssueDocEdit,
				UndoRoutes: []string{goingIssueUploadRoute},
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/projects/{key}/artifacts/{slug}/edits",
				Path:       map[string]string{"key": "project", "slug": "artifact"},
				Relations:  []string{"mentions", "needs", "serves"},
				Translate:  goingTranslateDocEdit,
				UndoRoutes: []string{goingProjectUploadRoute},
			},
		},
		Observe: goingObserver.documentEditedBy, Undo: goingUndoWriteBack,
		Class: goingClassText, Event: "artifact.version", Proposed: true,
	},
	// An approval request opens an ask, so its undo is that ask's retraction. The first row binds
	// the request's document to the issue the call names, whose spec, or whose document the call
	// names, the translation reads; the second takes a call naming the project, whose document
	// the call names by id or by slug.
	"dispatch_request_approval": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/approval-requests",
				Path: map[string]string{"id": "issue"}, Relations: []string{"owned_by"},
				Translate:  goingTranslateRequestApproval,
				UndoRoutes: []string{goingAskResolveRoute},
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/approval-requests",
				Path: map[string]string{"id": "artifact"}, Relations: []string{"owned_by"},
				Translate:  goingTranslateRequestApproval,
				UndoRoutes: []string{goingAskResolveRoute},
			},
		},
		Observe: goingObserver.approvalRequested, Undo: goingUndoReverse,
		Class: goingClassMessage, Event: "ask.opened", Proposed: true,
	},
	// A plan review's approval is the review's own word, so it stays. The row binds the review's
	// document to the issue the call names, whose plan.md, or whose document the call names, the
	// translation reads.
	"dispatch_plan_approve": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/plan-reviews",
			Path:      map[string]string{"id": "issue"},
			Translate: goingTranslatePlanApprove,
		}},
		Undo: goingUndoNotUndone, Class: goingClassReview, Event: "artifact.approved", Proposed: true,
	},
	// A review is the person's own word on a version, which answers the approval request and
	// reaches whoever asked, so it stays. The row binds the review's document to the issue the
	// call names, whose spec, or whose document the call names, the translation reads.
	"dispatch_review": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/versions/{number}/reviews",
			Path:      map[string]string{"id": "issue", "number": "version"},
			Translate: goingTranslateReview,
		}},
		Undo: goingUndoNotUndone, Class: goingClassReview, Event: "artifact.approved",
	},
	// An answer is the person's own word on an ask, which reaches whoever asked, so it stays. The
	// row takes the ask by its whole id or by a dispatch:// reference that holds it, which the
	// translation reads the id out of; it reads the ask, and refuses an approval request, whose
	// answer is a review the person records on the document's page (goingTranslateAnswer).
	"dispatch_answer": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/answer",
			Path:      map[string]string{"id": "ask"},
			Translate: goingTranslateAnswer,
		}},
		Undo: goingUndoNotUndone, Class: goingClassAskAnswer, Event: "ask.answered",
	},
	// The writes of the reasoning nodes under an issue (reasoning_routes.go, constraint_routes.go
	// and pointer_routes.go): a lens on a node, a finding of a lens, a risk, a constraint and one
	// pointer out of a node. Each node stands under its parent by its part_of tuple and states who
	// wrote it by authored_by where the credential proves an author. Every write of these routes is
	// at graphstore.NoEvent, so none appends an event, and no route removes such a node, so each
	// stays. The pointer row's {id} is the node's store address or its dispatch:// address.
	"dispatch_lens": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/lenses",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"part_of", "has_kind", "triggered_by", "authored_by"},
			Translate: goingTranslatePick("on", "kind", "verdict", "findings", "triggered_by", "visibility"),
		}},
		Undo: goingUndoNotUndone, Class: goingClassCreateText, Event: goingNoEvent,
	},
	"dispatch_finding": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/findings",
			Path:      map[string]string{"key": "issue", "id": "lens"},
			Relations: []string{"part_of", "authored_by"},
			Translate: goingTranslatePick("text", "visibility"),
		}},
		Undo: goingUndoNotUndone, Class: goingClassCreateText, Event: goingNoEvent,
	},
	"dispatch_risk": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/risks",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"part_of", "prevented_by", "authored_by"},
			Translate: goingTranslatePick("lens", "heading", "early_warning", "prevention", "prevented_by", "visibility"),
		}},
		Undo: goingUndoNotUndone, Class: goingClassCreateText, Event: goingNoEvent,
	},
	"dispatch_constraint": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/constraints",
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"part_of", "authored_by"},
			Translate: goingTranslatePick("standard", "reference", "measurement", "value", "taken_where", "visibility"),
		}},
		Undo: goingUndoNotUndone, Class: goingClassCreateText, Event: goingNoEvent,
	},
	"dispatch_pointer": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/pointers",
			Path:      map[string]string{"key": "issue", "id": "node"},
			Relations: graphstore.PointerKinds(),
			Translate: goingTranslatePick("kind", "action", "to", "from"),
		}},
		Undo: goingUndoNotUndone, Class: goingClassLink, Event: goingNoEvent,
	},
	// A node's state and its settle are the person's own call: the state route moves a node out of
	// settled, which undoes a settle, or into gone, which is final, and a settle records that the
	// person settled a proposal. So the decision never offers either, and the agent makes one only
	// in a plan the person approves, as it does a review or an answer; neither is undone.
	"dispatch_state": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/state",
			Path:      map[string]string{"key": "issue", "id": "node"},
			Translate: goingTranslatePick("state"),
		}},
		Undo: goingUndoNotUndone, Class: goingClassField, Event: goingNoEvent,
	},
	"dispatch_settle": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/settle",
			Path:      map[string]string{"key": "issue", "id": "node"},
			Translate: goingTranslateNoBody,
		}},
		Undo: goingUndoNotUndone, Class: goingClassReview, Event: goingNoEvent,
	},
	// A premortem's conversion retires its document once and moves the document's address to the
	// lens it writes in its place, so it is the person's own call too and is not undone; its
	// preview is the route's dry run (goingTranslatePremortemConvert).
	"dispatch_premortem_convert": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
			Path:      map[string]string{"key": "issue", "slug": "artifact"},
			Translate: goingTranslatePremortemConvert,
		}},
		Undo: goingUndoNotUndone, Class: goingClassText, Event: "document.retired",
	},
	// A retraction and a record are two shapes of one tool: the retraction's row names the
	// result in its path, so a call carrying `retract` fills it and a record, which carries
	// none, falls through to the row below. A result is evidence others read at once, and a
	// retraction is itself the record that undoes a result, so neither is undone.
	"dispatch_result": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodPost, Pattern: "/api/v1/results/{id}/retract",
				Path:      map[string]string{"id": "retract"},
				Translate: goingTranslateResultRetract,
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/results",
				Path:      map[string]string{"key": "issue"},
				Translate: goingTranslateResultRecord,
			},
		},
		Undo: goingUndoNotUndone, Class: goingClassResult, Event: "result.recorded", Proposed: true,
	},
	// Dispatch serves no removal of an upload's version, so an upload stays.
	"dispatch_artifact": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/artifacts",
				Path:      map[string]string{"key": "issue"},
				Relations: []string{"attached_to", "mentions"},
				Translate: goingTranslateUpload,
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/projects/{key}/artifacts",
				Path:      map[string]string{"key": "project"},
				Relations: []string{"mentions"},
				Translate: goingTranslateUpload,
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/agents/{session_id}/artifacts",
				Path:      map[string]string{"session_id": goingCallerSession},
				Translate: goingTranslateAgentUpload,
			},
		},
		Observe: goingObserver.uploaded, Undo: goingUndoNotUndone,
		Class: goingClassCreateText, Event: "artifact.created", Proposed: true,
	},
	// Dispatch serves no removal of a project, so a project stays.
	"dispatch_project": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/projects", Path: map[string]string{},
			Translate: goingArgumentsAsBody,
		}},
		Undo: goingUndoNotUndone, Class: goingClassCreatePlain, Event: "project.created", Proposed: true,
	},
	// A sync names one source by its repository, else every source of the project. The one-source
	// row is first, so a call carrying `repo` fills it and one without falls through to the
	// every-source row. An import replaces the components it imported before, which no route
	// puts back, so it stays.
	"dispatch_architecture_sync": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodPost, Pattern: "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
				Path:      map[string]string{"key": "project", "owner": "repo", "repo": "repo"},
				Relations: []string{"depends_on", "affects"},
				Translate: goingTranslateArchitectureSyncRepo,
			},
			{
				Method: http.MethodPost, Pattern: "/api/v1/projects/{key}/architecture-sources/sync",
				Path: map[string]string{"key": "project"}, Relations: []string{"depends_on", "affects"},
				Translate: goingTranslateNoBody,
			},
		},
		Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "architecture.synced", Proposed: true,
	},
	// A handoff's earlier versions stay beside each new one, so a handoff stays.
	"dispatch_handoff_write": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/handoffs/{phase}",
			Path:      map[string]string{"key": "issue", "phase": "phase"},
			Translate: goingTranslateHandoff,
		}},
		Undo: goingUndoNotUndone, Class: goingClassResult, Event: "handoff.recorded", Proposed: true,
	},
	// A deploy's record is the build a program runs, which the program's production checks read
	// their results against from then on, so it is the person's own word, as a check result is,
	// and waits for them in every mode. No route removes a deploy's record, so it stays, named
	// recorded, not undone (goingNotUndoneWords). Its row shows the commit and the URL it records
	// beside the program's current deploy (goingObserver.deployRecorded).
	"dispatch_deploy": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/deploys", Path: map[string]string{},
			Translate: goingTranslateDeploy,
		}},
		Observe: goingObserver.deployRecorded, Undo: goingUndoNotUndone,
		Class: goingClassResult, Event: "deploy.recorded",
	},
	// A project's proven-sessions setting is one tool and two rows of one path, told apart by
	// proven_sessions: on is the PUT and off the DELETE, which needs the person scope, so a run
	// whose credential holds none is refused 403 OAUTH_SCOPE_REQUIRED at the row. Each is the
	// other's undo, which puts the setting back only while the project holds what the run left
	// and no write since has changed it (goingUndoer.provenSessions). A write that finds the
	// setting as asked changes nothing and lands nothing, so it has nothing to undo. Its class
	// is a setting of Dispatch, so its row waits for the person in both modes; it is no action
	// of the answer run's decision (Proposed), as dispatch_deploy is none.
	"dispatch_project_update": {
		Routes: []goingToolRoute{
			{
				Method: http.MethodDelete, Pattern: "/api/v1/projects/{key}/proven-sessions",
				Path:         map[string]string{"key": "project"},
				WhenArgument: "proven_sessions", WhenValue: "off",
				Translate:  goingTranslateNoBody,
				UndoRoutes: []string{goingProvenSessionsOnRoute},
			},
			{
				Method: http.MethodPut, Pattern: "/api/v1/projects/{key}/proven-sessions",
				Path:       map[string]string{"key": "project"},
				Translate:  goingTranslateNoBody,
				UndoRoutes: []string{goingProvenSessionsOffRoute},
			},
		},
		Observe: goingObserver.provenSessionsSet, Undo: goingUndoReverse,
		Class: goingClassSetting, Event: "project.updated",
	},
	// The person's own state of one issue. Its route replaces the stored list of the issue's
	// pinned and dismissed items whole, so the translation reads that state first and sends the
	// list with the call's items added, under the next seq of the row it read
	// (goingTranslateIssueState). The state before is not kept, so a change is not undone.
	"dispatch_set_issue_state": {
		Routes: []goingToolRoute{{
			Method: http.MethodPut, Pattern: "/api/v1/me/issues/{key}/state",
			Path:      map[string]string{"key": "issue"},
			Translate: goingTranslateIssueState,
		}},
		Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "user_state.updated",
	},

	// The tools whose spec binds their routes. A setting's value before is not read, so a
	// setting's change is not undone: the person changes it again to put it back.
	"dispatch_save_architecture_source":       {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "settings.architecture_source.updated"},
	"dispatch_remove_architecture_source":     {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "settings.architecture_source.updated"},
	"dispatch_sync_first_architecture_source": {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "architecture.synced"},
	"dispatch_save_spec_source":               {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "settings.spec_source.updated"},
	"dispatch_remove_spec_source":             {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "settings.spec_source.updated"},
	"dispatch_set_default_assignee":           {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "settings.project_default_assignee.updated"},
	"dispatch_set_default_repository":         {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "project.updated"},
	"dispatch_set_delivery_settings":          {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: goingNoEvent},
	"dispatch_set_legion_daemon":              {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: goingNoEvent},
	"dispatch_unset_legion_daemon":            {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: goingNoEvent},
	"dispatch_set_project_controller":         {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "project.controller_changed"},
	// A session group the run made stays: no route reads one group or names who changed it, and
	// its delete takes no condition, so an undo that deleted it could take with it the sessions
	// another writer put in it since. The person deletes it to take it back.
	"dispatch_create_session_group": {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: goingNoEvent},
	"dispatch_edit_session_group":   {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: goingNoEvent},
	// A deleted group's sessions are not read before, so a delete is not undone.
	"dispatch_delete_session_group": {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: goingNoEvent},
	// A priority the run made stays: a delete is final, since no route makes a deleted priority
	// live again, and takes no condition, so an undo that deleted it could end a priority another
	// writer edited, or tied issues to, since. The person deletes it to take it back.
	"dispatch_create_priority": {Undo: goingUndoNotUndone, Class: goingClassCreateText, Event: "priority.updated"},
	// A priority's fields before the edit are not read, so an edit is not undone.
	"dispatch_edit_priority": {Undo: goingUndoNotUndone, Class: goingClassField, Event: "priority.updated"},
	// Dispatch serves no route that makes a deleted priority live again.
	"dispatch_delete_priority": {Undo: goingUndoNotUndone, Class: goingClassField, Event: "priority.updated"},
	// A session subscribes itself; no route subscribes another session.
	"dispatch_unsubscribe_issue":    {Undo: goingUndoNotUndone, Class: goingClassLink, Event: "subscription.remove_requested"},
	"dispatch_unsubscribe_document": {Undo: goingUndoNotUndone, Class: goingClassLink, Event: "subscription.remove_requested"},
	// A delivery reaches its session when it is made.
	"dispatch_redeliver_message":       {Undo: goingUndoNotUndone, Class: goingClassMessage, Event: "message.delivery"},
	"dispatch_accept_message_delivery": {Undo: goingUndoNotUndone, Class: goingClassMessage, Event: "message.accepted"},
	"dispatch_redeliver_comment":       {Undo: goingUndoNotUndone, Class: goingClassMessage, Event: "comment.delivery"},
	"dispatch_reply_comment_delivery":  {Undo: goingUndoNotUndone, Class: goingClassMessage, Event: "comment.answered"},
	// A stop ends the session's running turn when the session answers it, and the messages it
	// withdraws run only when they are sent again. Its receipt (message.withdrawn) is never
	// published to a session, so no row of it waits on a delivery. Its route answers 200 for a
	// stop that stopped nothing too, which keeps its row failed (goingStopRefusal).
	"dispatch_stop_agent_turn": {Undo: goingUndoNotUndone, Class: goingClassStop, Event: "message.withdrawn", Refused: goingStopRefusal},
	// A read mark only moves forward, and a dismissal's rows are not read before.
	"dispatch_mark_thread_read":   {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "user_thread_state.updated"},
	"dispatch_mark_inbox_read":    {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "user_thread_state.updated"},
	"dispatch_dismiss_inbox":      {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "user_thread_state.updated"},
	"dispatch_mark_document_read": {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: goingNoEvent},
	"dispatch_set_agent_state":    {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "user_agent_state.updated"},
	// A broadcast reaches every session it names when it is sent.
	"dispatch_broadcast": {Undo: goingUndoNotUndone, Class: goingClassBroadcast, Event: "message.created"},
	// The ask's holder before the hand-on is not read, so a hand-on is not undone.
	"dispatch_hand_ask": {Undo: goingUndoNotUndone, Class: goingClassField, Event: "ask.asked_of"},
	// A decline reaches whoever asked when it is written.
	"dispatch_decline_ask": {Undo: goingUndoNotUndone, Class: goingClassAskAnswer, Event: "ask.resolved"},
	// Both may question the asking session, so neither runs without the person's approval.
	// Rewrite records acceptance, not a completed wording change. Neither has a safe reverse.
	// Neither stores a message whose delivery its row could say: Rewrite's side question goes
	// out from its run after the route answered, and a Define's, where it asks one, is a frame
	// with no message row.
	"dispatch_rewrite_ask": {
		Observe: goingObserver.rewriteRequested, Undo: goingUndoNotUndone,
		Class: goingClassMessage, NoDelivery: true, Event: "ask.rewriting",
	},
	// Define keeps a caller-private record and appends no issue or document event.
	"dispatch_define_words": {
		Observe: goingObserver.definitionCreated, Undo: goingUndoNotUndone,
		Class: goingClassMessage, NoDelivery: true, Event: goingNoEvent,
	},
	// A thread the run reopened is resolved again by its undo, while it is still open.
	"dispatch_reopen_comment": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/reopen",
			Path:       map[string]string{"id": "comment"},
			Translate:  goingTranslateCommentID,
			UndoRoutes: []string{goingCommentResolve},
		}},
		Observe: goingObserver.commentResolvedBy, Undo: goingUndoReverse,
		Class: goingClassField, Event: "comment.reopened",
	},
	// An accepted suggestion's change is the document's next version, which no route takes back
	// out, and a rejection reaches the suggestion's writer when it is made.
	"dispatch_accept_suggestion": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/accept",
			Path:      map[string]string{"id": "comment"},
			Translate: goingTranslateCommentID,
		}},
		Undo: goingUndoNotUndone, Class: goingClassSuggestion, Event: "suggestion.accepted",
	},
	"dispatch_reject_suggestion": {
		Routes: []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/reject",
			Path:      map[string]string{"id": "comment"},
			Translate: goingTranslateCommentID,
		}},
		Undo: goingUndoNotUndone, Class: goingClassSuggestion, Event: "suggestion.rejected",
	},
	// Rename and version writes keep no safe reverse. Delete and restore can settle edits
	// and change ask state, so they are separate approved actions rather than each other's Undo.
	"dispatch_rename_document":  {Undo: goingUndoNotUndone, Class: goingClassField, Event: "artifact.renamed"},
	"dispatch_remove_document":  {Undo: goingUndoNotUndone, Class: goingClassText, Event: "artifact.removed"},
	"dispatch_restore_document": {Undo: goingUndoNotUndone, Class: goingClassText, Event: "artifact.restored"},
	"dispatch_rebuild_document": {Undo: goingUndoNotUndone, Class: goingClassText, Event: "artifact.version"},
	"dispatch_name_version":     {Undo: goingUndoNotUndone, Class: goingClassField, Event: "artifact.version"},
	// A review is the person's own word, which answers the approval request and reaches whoever
	// asked.
	"dispatch_review_document": {Undo: goingUndoNotUndone, Class: goingClassReview, Event: "artifact.approved"},
	// Keeping a decision records that the person read it, which no route unrecords.
	"dispatch_keep_decision": {Undo: goingUndoNotUndone, Class: goingClassDecision, Event: "decision.kept"},
	// A snooze stays: its route keeps no record of the snooze it replaced, so an undo that ended
	// it could wake an ask the person had snoozed before the run. The person ends it to take it
	// back.
	"dispatch_snooze_ask":   {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "user_state.updated"},
	"dispatch_unsnooze_ask": {Undo: goingUndoNotUndone, Class: goingClassSetting, Event: "user_state.updated"},
}

// goingReadTools is every dispatch tool that changes nothing, by the tool's own name, and the
// answer run's own reads, by going's names for them (going/reads.go), which no tool spec states:
// the answer run makes those in process, through the same functions the rows they name answer with
// (going_reads.go), and a caller is offered one only where its credential may call every row it
// names (goingReadsFor). The bar's agent reads each of those through its rows, as the person reads
// them, each row binding the arguments going's spec of the read names (goingReadRoutesOf), and a
// call that names no issue or project reads the run's page's, as the answer run's read does
// (goingPageArguments).
var goingReadTools = map[string]goingReadTool{
	// A run's roster read names how many sessions it lists (goingTranslateRoster), so the agents
	// list reads no more of a roster than it answers.
	going.ReadRoster: {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/agents", Path: map[string]string{}, Translate: goingTranslateRoster},
	}},
	// A progress read of an issue is the issue's read, which carries its progress and its
	// children; one of a project is a page of the listing of its issues, with their total
	// (goingTranslateProjectIssues).
	going.ReadProgress: {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}", Path: map[string]string{"key": "issue"}, Translate: goingTranslateNoBody},
		{Method: http.MethodGet, Pattern: "/api/v1/issues", Path: map[string]string{}, Translate: goingTranslateProjectIssues},
	}},
	going.ReadArchitecture: {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/projects/{key}/architecture", Path: map[string]string{"key": "project"}},
	}},
	going.ReadProjectActivity: {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/projects/{key}/activity", Path: map[string]string{"key": "project"}},
	}},
	// A delivery read's view picks its row, and its window is the route's query
	// (goingTranslateDeliveryWindow, goingTranslateDeliveryPipeline).
	going.ReadDelivery: {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/delivery/measures", Path: map[string]string{},
			WhenArgument: "view", WhenValue: goingDeliveryMeasures, Translate: goingTranslateDeliveryWindow},
		{Method: http.MethodGet, Pattern: "/api/v1/delivery/timeline", Path: map[string]string{},
			WhenArgument: "view", WhenValue: goingDeliveryTimeline, Translate: goingTranslateDeliveryWindow},
		{Method: http.MethodGet, Pattern: "/api/v1/delivery/pipeline", Path: map[string]string{},
			WhenArgument: "view", WhenValue: goingDeliveryPipeline, Translate: goingTranslateDeliveryPipeline},
	}},

	// The tools whose command is written by hand, each with the rows its command reads and the
	// argument that fills each of their placeholders.
	//
	// dispatch_read reads the item its arguments name (goingPickRead); the reference that names an
	// ask or a comment fills those rows' {id}, and an issue's dispatch://KEY/comments reads the
	// list of its comments. With history, the reference that names a comment or an issue message
	// fills its history row's {id}. The lists of an issue's asks and of a document's asks and
	// comments, and a project document's summary, are reads its command makes to find an item,
	// which no call picks.
	"dispatch_read": {Pick: goingPickRead, Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}", Path: map[string]string{"key": "issue"}},
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/events", Path: map[string]string{"key": "issue"}},
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/asks", Path: map[string]string{"key": "issue"}},
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/comments", Path: map[string]string{"key": "issue"}},
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/messages/{id}", Path: map[string]string{"key": "issue", "id": "message"}},
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/artifacts/{slug}", Path: map[string]string{"key": "issue", "slug": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/projects/{key}/artifacts", Path: map[string]string{"key": "project"}},
		{Method: http.MethodGet, Pattern: "/api/v1/projects/{key}/artifacts/{slug}", Path: map[string]string{"key": "project", "slug": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/projects/{key}/artifacts/{slug}/summary", Path: map[string]string{"key": "project", "slug": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}/asks", Path: map[string]string{"id": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}/comments", Path: map[string]string{"id": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/asks/{id}", Path: map[string]string{"id": "ref"}},
		{Method: http.MethodGet, Pattern: "/api/v1/comments/{id}", Path: map[string]string{"id": "ref"}},
		{Method: http.MethodGet, Pattern: "/api/v1/comments/{id}/history", Path: map[string]string{"id": "ref"}},
		{Method: http.MethodGet, Pattern: "/api/v1/messages/{id}", Path: map[string]string{"id": "message"}},
		{Method: http.MethodGet, Pattern: "/api/v1/messages/{id}/history", Path: map[string]string{"id": "ref"}},
		{Method: http.MethodGet, Pattern: "/api/v1/references", Path: map[string]string{}},
	}},
	// dispatch_doc_read reads the document its arguments name (goingPickDocRead), or a version of
	// the uploaded file they name, which a read of its record tells (goingChooseDocRead); the
	// reference that names a file of an agent's conversation fills those rows' session and slug.
	// The list of an issue's documents and the blocks rows are reads its command makes beside the
	// text, which no call picks.
	"dispatch_doc_read": {Pick: goingPickDocRead, Choose: goingChooseDocRead, Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/artifacts", Path: map[string]string{"key": "issue"}},
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/artifacts/{slug}/text", Path: map[string]string{"key": "issue", "slug": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/artifacts/{slug}/blocks", Path: map[string]string{"key": "issue", "slug": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/artifacts/{slug}/versions/{number}", Path: map[string]string{"key": "issue", "slug": "artifact", "number": "version"}},
		{Method: http.MethodGet, Pattern: "/api/v1/projects/{key}/artifacts/{slug}/text", Path: map[string]string{"key": "project", "slug": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/projects/{key}/artifacts/{slug}/blocks", Path: map[string]string{"key": "project", "slug": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/projects/{key}/artifacts/{slug}/versions/{number}", Path: map[string]string{"key": "project", "slug": "artifact", "number": "version"}},
		{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}/text", Path: map[string]string{"id": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}/blocks", Path: map[string]string{"id": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}/versions/{number}", Path: map[string]string{"id": "artifact", "number": "version"}},
		{Method: http.MethodGet, Pattern: "/api/v1/agents/{session_id}/artifacts/{slug}", Path: map[string]string{"session_id": "ref", "slug": "ref"}},
		{Method: http.MethodGet, Pattern: "/api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}", Path: map[string]string{"session_id": "ref", "slug": "ref", "number": "version"}},
	}},
	// dispatch_spec_form reads the form of The Spec in the document its arguments name through that
	// document's spec-form row (goingPickSpecForm): at once for a document named by its id, and
	// otherwise by the id the record of the document its issue or project names gives, which a read
	// of that record tells (goingChooseSpecForm). The record rows are the reads its command makes
	// to find the document (resolveDocument). A call naming root reads nothing
	// (goingSpecFormRootRule).
	"dispatch_spec_form": {Pick: goingPickSpecForm, Choose: goingChooseSpecForm, Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}/spec-form", Path: map[string]string{"id": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/artifacts/{slug}", Path: map[string]string{"key": "issue", "slug": "artifact"}},
		{Method: http.MethodGet, Pattern: "/api/v1/projects/{key}/artifacts/{slug}", Path: map[string]string{"key": "project", "slug": "artifact"}},
	}},
	// A call names one of issue and project, which fills its row: an issue's checks with their
	// results, or the results CI jobs stored for checks of a project's spec files, at commit and of
	// check where the call names it, which the project's row sends in its query.
	"dispatch_results": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/results", Path: map[string]string{"key": "issue"}},
		{Method: http.MethodGet, Pattern: "/api/v1/projects/{key}/results", Path: map[string]string{"key": "project"}},
	}},
	// A read of the deploys of one repository: its repo is the route's query.
	"dispatch_deploys": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/deploys", Path: map[string]string{}},
	}},
	// The CLI's json flag selects its renderer, not the route's query. The bar always reads the
	// unchanged wire answer (goingTranslateMergeBotShadow).
	"dispatch_merge_bot_shadow": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v2/merge-bot/shadow", Path: map[string]string{}, Translate: goingTranslateMergeBotShadow},
	}},
	// A search's words are the route's q (goingTranslateSearch).
	"dispatch_search": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/search", Path: map[string]string{}, Translate: goingTranslateSearch},
		{Method: http.MethodGet, Pattern: "/api/v1/search/results", Path: map[string]string{}, Translate: goingTranslateSearch},
	}},
	// A POST that writes nothing: the related-item check over a text as long as a spec.
	"dispatch_related": {Routes: []goingToolRoute{
		{Method: http.MethodPost, Pattern: "/api/v1/projects/{key}/related", Path: map[string]string{"key": "project"}},
	}},
	// An issue with no priority is the route's `none` (goingTranslateIssueList).
	"dispatch_issues": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/issues", Path: map[string]string{}, Translate: goingTranslateIssueList},
	}},
	"dispatch_projects":   {Routes: []goingToolRoute{{Method: http.MethodGet, Pattern: "/api/v1/projects", Path: map[string]string{}}}},
	"dispatch_priorities": {Routes: []goingToolRoute{{Method: http.MethodGet, Pattern: "/api/v1/priorities", Path: map[string]string{}}}},
	"dispatch_open_asks":  {Routes: []goingToolRoute{{Method: http.MethodGet, Pattern: "/api/v1/asks/open", Path: map[string]string{}}}},
	"dispatch_answers": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/agents/{session_id}/answers", Path: map[string]string{"session_id": goingCallerSession}},
	}},
	"dispatch_whoami": {Routes: []goingToolRoute{{Method: http.MethodGet, Pattern: "/api/v1/whoami", Path: map[string]string{}}}},
	"dispatch_limits": {Routes: []goingToolRoute{{Method: http.MethodGet, Pattern: "/api/v1/limits", Path: map[string]string{}}}},
	// A version names a handoff Dispatch reads by its id alone (goingTranslateHandoffVersion).
	"dispatch_handoff_read": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/handoffs/{id}", Path: map[string]string{"id": "version"}, Translate: goingTranslateHandoffVersion},
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/handoffs/{phase}/latest", Path: map[string]string{"key": "issue", "phase": "phase"}},
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/handoffs", Path: map[string]string{"key": "issue"}},
	}},
	"dispatch_steps": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/steps", Path: map[string]string{"key": "issue"}},
	}},
	"dispatch_plans": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/projects/{key}/plans", Path: map[string]string{"key": "project"}},
	}},
	// The reads of the reasoning nodes: an issue's constraints, the lenses on a node (its `on`,
	// the route's query) and an issue's proposed nodes.
	"dispatch_constraints": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/constraints", Path: map[string]string{"key": "issue"}},
	}},
	"dispatch_lenses": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/lenses", Path: map[string]string{}},
	}},
	"dispatch_proposed": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/proposed", Path: map[string]string{"key": "issue"}},
	}},
	"dispatch_inbox": {Routes: []goingToolRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/inbox", Path: map[string]string{}},
		{Method: http.MethodGet, Pattern: "/api/v1/me/replies", Path: map[string]string{}},
	}},

	// The tools whose spec binds their routes.
	"dispatch_list_routes":                       {},
	"dispatch_read_block_schema":                 {},
	"dispatch_check_markdown":                    {},
	"dispatch_find_related":                      {},
	"dispatch_check_result":                      {},
	"dispatch_check_app_installation":            {},
	"dispatch_read_merge_window_tail":            {},
	"dispatch_read_merge_bot_groups":             {},
	"dispatch_read_openapi":                      {},
	"dispatch_list_document_versions":            {},
	"dispatch_read_comment_body":                 {},
	"dispatch_read_role_holder_sessions":         {},
	"dispatch_list_issue_steps":                  {},
	"dispatch_read_legion_admission_blocks":      {},
	"dispatch_list_lens_kinds":                   {},
	"dispatch_list_project_issues":               {},
	"dispatch_read_forward_merge":                {},
	"dispatch_read_source_map":                   {},
	"dispatch_read_event_pages":                  {},
	"dispatch_read_agent_states":                 {},
	"dispatch_read_session_ask_counts":           {},
	"dispatch_read_asks_waiting_count":           {},
	"dispatch_read_project_asks_waiting_count":   {},
	"dispatch_read_delivery_rank":                {},
	"dispatch_list_architecture_sources":         {},
	"dispatch_list_project_architecture_sources": {},
	"dispatch_read_first_architecture_source":    {},
	"dispatch_list_project_spec_sources":         {},
	"dispatch_list_default_assignees":            {},
	"dispatch_read_new_issue_settings":           {},
	"dispatch_read_delivery_settings":            {},
	"dispatch_read_legion_daemon":                {},
	"dispatch_read_project_controller":           {},
	"dispatch_list_search_records":               {},
	"dispatch_read_legion_board":                 {},
	"dispatch_read_legion_observations":          {},
	"dispatch_read_issue_legion":                 {},
	"dispatch_read_delivery_run":                 {},
	"dispatch_list_ci_reconcile_passes":          {},
	"dispatch_list_users":                        {},
	"dispatch_list_people":                       {},
	"dispatch_list_person_nodes":                 {},
	"dispatch_read_dashboard_builds":             {},
	"dispatch_read_priority_history":             {},
	"dispatch_resolve_issue":                     {},
	"dispatch_read_issue_summary":                {},
	"dispatch_read_issue_map":                    {},
	"dispatch_read_issue_references":             {},
	"dispatch_list_collaborators":                {},
	"dispatch_read_question_map":                 {},
	"dispatch_read_reference_targets":            {},
	"dispatch_read_block_links":                  {},
	"dispatch_list_issue_subscribers":            {},
	"dispatch_read_coverage":                     {},
	"dispatch_list_issue_messages":               {},
	"dispatch_read_role_holders":                 {},
	"dispatch_read_handoff":                      {},
	"dispatch_read_message_blocks":               {},
	"dispatch_list_my_answers":                   {},
	"dispatch_list_my_reviews":                   {},
	"dispatch_read_definition":                   {},
	"dispatch_list_my_definitions":               {},
	"dispatch_list_reader_words":                 {},
	"dispatch_read_search_coverage":              {},
	"dispatch_count_related_checks":              {},
	"dispatch_list_near_copy_checks":             {},
	"dispatch_read_near_copy_check":              {},
	"dispatch_list_agent_messages":               {},
	"dispatch_list_agent_documents":              {},
	"dispatch_read_agent_document":               {},
	"dispatch_read_agent_history":                {},
	"dispatch_read_known_sessions":               {},
	"dispatch_list_broadcasts":                   {},
	"dispatch_read_broadcast":                    {},
	"dispatch_list_decisions":                    {},
	"dispatch_read_ask":                          {},
	"dispatch_list_ask_followers":                {},
	"dispatch_list_comment_followers":            {},
	"dispatch_read_comment":                      {},
	"dispatch_read_comment_blocks":               {},
	"dispatch_list_document_events":              {},
	"dispatch_read_document_references":          {},
	"dispatch_read_document_changes":             {},
	"dispatch_list_document_subscribers":         {},
	"dispatch_read_document":                     {},
	"dispatch_list_reviews":                      {},
	"dispatch_read_block":                        {},
	"dispatch_read_my_state":                     {},
	"dispatch_read_my_agent_state":               {},
	"dispatch_read_document_read_mark":           {},
	"dispatch_read_event_log":                    {},
}

// goingExclusion is the reason goingExcludedRoutes gives a route a person's credential may call
// that no tool calls: its kind, and what that kind names. goingRouteInventory holds each to its
// route by these fields, and String puts it in words for the inventory's failures.
type goingExclusion struct {
	kind goingExclusionKind
	// tool and why are a goingExcludedThroughTool's alone (goingExcludedThrough): the tool of the
	// bar that meets the route's need, and why it meets that need.
	tool, why string
	// code is a goingExcludedDaemon's alone, where its reason names one
	// (goingExcludedDaemonRefusing): the code the gate its declaration states refuses every other
	// writer with (daemonWrite.code).
	code apicode.Code
}

// goingExclusionKind is a kind of reason goingExcludedRoutes gives a route, and the inventory
// tells a reason's kind by its constant alone. The eight kinds:
//
//   - R12's six, the routes the command bar's spec leaves out: a credential
//     (goingExcludedCredential), an agent token (goingExcludedAgentToken), a sign-in
//     (goingExcludedSignIn), a test hook (goingExcludedTestHook), the bar's own route
//     (goingExcludedBar), and a route only the Legion daemon writes, in one of two forms, each a
//     constant of its own: a route whose declaration states the daemon's gate
//     (routeDecl.DaemonWrites, refuseNonDaemon), which refuses every session but the daemon's
//     (goingExcludedDaemon, which goingExcludedDaemonRefusing builds where the reason names the
//     code the gate refuses with); or one of the two publications whose declarations name the
//     deployment's daemon as their one writer and whose server refuses no other caller
//     (goingExcludedDaemonUngated), which the inventory names in a list of its own;
//   - reached through another tool (goingExcludedThroughTool, which goingExcludedThrough builds):
//     a route whose need another tool of the bar meets, the reason naming that tool, which must be
//     one goingWriteTools or goingReadTools names and going.UnofferedTools does not leave out;
//   - no person may call it (goingExcludedNoPerson): a route whose auth passes a person's
//     credential and whose declaration states ResultsScope, the route a CI run's results token
//     writes, whose handler refuses every other credential.
//
// The kinds that hold of a route's declaration are held to it: a daemon gate's reason to a
// declaration that states DaemonWrites (and, where it names a code, to its gate's code), and the
// results token's to one that states ResultsScope.
type goingExclusionKind int

const (
	goingExcludedCredential goingExclusionKind = iota + 1
	goingExcludedAgentToken
	goingExcludedSignIn
	goingExcludedTestHook
	goingExcludedBar
	// goingExcludedDaemon is the kind of a route whose declaration states the daemon's gate
	// (routeDecl.DaemonWrites, refuseNonDaemon): the gate refuses every session but the
	// daemon's, before the route's handler does anything with the write. A person's sign-in is
	// refused, and so is a person's token, whether it proves its own session, names its own or
	// names the daemon's; a bearer that proves no session, acts for no person and names the
	// daemon's in its body, such as the shared token, is taken for the daemon (daemonWrite,
	// isIssueDaemon).
	goingExcludedDaemon
	// goingExcludedDaemonUngated is the kind of PUT /api/v1/issues/{key}/design-gates and PUT
	// /api/v1/projects/{key}/gated-steps, the two publications R12 names beside the role-holder
	// publication as the routes only the Legion daemon writes. Both declarations name the
	// deployment's daemon as the one writer (their descriptions, and issue_design_gates.go's and
	// project_gated_steps.go's comments): the daemon publishes the record of its own gate and
	// configuration, which no person chooses here. Neither states the daemon's gate
	// (routeDecl.DaemonWrites), so the server refuses no other caller of them, and the reason says
	// so: a machine credential naming another session writes them as the daemon does, which
	// tests of this package, of the browser, of the CLI and of the daemon publish them with.
	goingExcludedDaemonUngated
	goingExcludedThroughTool
	goingExcludedNoPerson
)

// goingExcludedDaemonRefusing is the goingExcludedDaemon reason of a route whose daemon's gate
// refuses every other writer with code, such as apicode.StepWriter: the code its declaration's
// DaemonWrites refuses with (daemonWrite.code).
func goingExcludedDaemonRefusing(code apicode.Code) goingExclusion {
	return goingExclusion{kind: goingExcludedDaemon, code: code}
}

// goingExcludedThrough is the reason of a route the bar reaches through tool, another tool of its
// own that meets the route's need, for why.
func goingExcludedThrough(tool, why string) goingExclusion {
	return goingExclusion{kind: goingExcludedThroughTool, tool: tool, why: why}
}

// String is exclusion in words: its kind's, then the code, or the tool and why, that it names;
// "" for the zero goingExclusion, which is no reason.
func (exclusion goingExclusion) String() string {
	switch exclusion.kind {
	case goingExcludedCredential:
		return "a credential: the bar never reads, grants or revokes one"
	case goingExcludedAgentToken:
		return "an agent token: the bar never mints, lists, changes or revokes one"
	case goingExcludedSignIn:
		return "a sign-in: the bar never lists or ends one"
	case goingExcludedTestHook:
		return "a test hook, which a deployment serves only with its test hooks on"
	case goingExcludedBar:
		return "the command bar's own route"
	case goingExcludedDaemon:
		const refused = "only the Legion daemon writes it: every other caller is refused (403)"
		if exclusion.code.IsZero() {
			return refused
		}
		return refused + " " + exclusion.code.V1Name()
	case goingExcludedDaemonUngated:
		return "only the Legion daemon writes it, as its declaration says; the server does not refuse other callers"
	case goingExcludedThroughTool:
		return "reached through " + exclusion.tool + ": " + exclusion.why
	case goingExcludedNoPerson:
		return "no person may call it: only a CI run's results token writes it"
	}
	return ""
}

// goingExcludedStatusChange is why dispatch_issue_update meets the need of the status change.
// The status change writes several issues, each in a transaction of its own, so no landing of
// one request records it and no Undo walks it back. The bar never calls it: a plan that sets
// an option of dispatch_issue_update is written out as one update row for each issue the
// option reaches (expandStatusOptions), each with its own landing and its own Undo.
const goingExcludedStatusChange = "a status change with an option: the bar reaches its outcome through one update row for each issue it reaches"

// goingCommentBodyPutReason is why PUT /api/v2/comments/{id}/body needs no tool of its own
// (routeRow.GoingExcluded): what dispatch_edit_comment meets of its need, and what it leaves out.
const goingCommentBodyPutReason = "the same author-only body replacement through editCommentAs and correctionActor: carried block ids, and with etag the PUT's precondition, the body and block index read under the comment's lock and held to that ETag (409 PRECONDITION_FAILED with nothing written where another save or a block index moved it), the blocks' base revision taken from that read, and a body equal to the stored one writing nothing; the bar's edit carries etag on its in-process PATCH condition, never a header or member another build ignores, and keeps the PATCH's answer with the replaced body, which Undo writes back. Left out: the PUT's answer, the written body under its new ETag, which a later edit takes from another dispatch_read_comment_body"

// goingExcludedRoutes is every route of a route file a person's credential may call that no tool
// calls, by "<METHOD> <pattern>", each with its reason. An /api/v2 row states its own in its file
// (routeRow.GoingExcluded).
var goingExcludedRoutes = map[string]goingExclusion{
	"GET /api/v1/credential-requests":                               {kind: goingExcludedCredential},
	"POST /api/v1/credential-requests/{id}/approve":                 {kind: goingExcludedCredential},
	"POST /api/v1/credential-requests/{id}/deny":                    {kind: goingExcludedCredential},
	"POST /api/v1/credential-requests/{id}/dismiss":                 {kind: goingExcludedCredential},
	"POST /api/v1/credential-requests/machine-lookup":               {kind: goingExcludedCredential},
	"GET /api/v1/credential-grants":                                 {kind: goingExcludedCredential},
	"POST /api/v1/credential-grants/{id}/revoke":                    {kind: goingExcludedCredential},
	"GET /api/v1/machine-logins":                                    {kind: goingExcludedCredential},
	"POST /api/v1/machine-logins/{id}/revoke":                       {kind: goingExcludedCredential},
	"GET /api/v1/credentials/capabilities":                          {kind: goingExcludedCredential},
	"GET /api/v1/me/agent-tokens":                                   {kind: goingExcludedAgentToken},
	"POST /api/v1/me/agent-tokens":                                  {kind: goingExcludedAgentToken},
	"PATCH /api/v1/me/agent-tokens/{id}":                            {kind: goingExcludedAgentToken},
	"DELETE /api/v1/me/agent-tokens/{id}":                           {kind: goingExcludedAgentToken},
	"GET /api/v1/signins":                                           {kind: goingExcludedSignIn},
	"POST /api/v1/signins/{id}/revoke":                              {kind: goingExcludedSignIn},
	"POST /api/v1/going/requests":                                   {kind: goingExcludedBar},
	"GET /api/v1/going/requests/{id}/stream":                        {kind: goingExcludedBar},
	"POST /api/v1/going/requests/{id}/cancel":                       {kind: goingExcludedBar},
	"POST /api/v1/going/runs":                                       {kind: goingExcludedBar},
	"GET /api/v1/going/runs/{id}":                                   {kind: goingExcludedBar},
	"GET /api/v1/going/runs/{id}/events":                            {kind: goingExcludedBar},
	"POST /api/v1/going/runs/{id}/stop":                             {kind: goingExcludedBar},
	"GET /api/v1/going/runs/{id}/plan":                              {kind: goingExcludedBar},
	"POST /api/v1/going/runs/{id}/plan/approve":                     {kind: goingExcludedBar},
	"POST /api/v1/going/runs/{id}/plan/revise":                      {kind: goingExcludedBar},
	"POST /api/v1/going/runs/{id}/plan/reject":                      {kind: goingExcludedBar},
	"POST /api/v1/going/runs/{id}/undo":                             {kind: goingExcludedBar},
	"GET /api/v1/me/going/settings":                                 {kind: goingExcludedBar},
	"PUT /api/v1/me/going/settings":                                 {kind: goingExcludedBar},
	"GET /api/v1/going/capability":                                  {kind: goingExcludedBar},
	"GET " + goingCataloguePath:                                     {kind: goingExcludedBar},
	"GET /api/v1/me/going-runs":                                     {kind: goingExcludedBar},
	"GET /api/v1/me/going-plans":                                    {kind: goingExcludedBar},
	"POST /api/v1/search-records/{id}/opened-hits":                  {kind: goingExcludedBar},
	"POST /api/v1/markdown/file-round-trip":                         goingExcludedThrough("dispatch_check_markdown", "the check of a local file's bytes before their upload: the bar opens no file, so it checks a text"),
	"GET /api/v1/issues/{key}/handoffs/bodies":                      goingExcludedThrough("dispatch_handoff_read", "the issue page's timeline reads the bodies of several handoffs at once; the bar reads one handoff of a phase, its newest or a named version"),
	"POST /api/v1/me/inbox/read-by-type":                            goingExcludedThrough("dispatch_mark_inbox_read", "the Inbox's Type filter marking read every thread of the types it draws its rows as; the bar marks the Inbox read under its kind narrowing through POST /api/v1/me/inbox/read, the same write"),
	"POST /api/v1/me/inbox/dismiss-by-type":                         goingExcludedThrough("dispatch_dismiss_inbox", "the Inbox's Type filter taking out every thread of the types it draws its rows as; the bar takes rows out by id or under its kind narrowing through POST /api/v1/me/inbox/dismiss, the same write"),
	"PUT /api/v1/issues/{key}/design-gates":                         {kind: goingExcludedDaemonUngated},
	"PUT /api/v1/projects/{key}/gated-steps":                        {kind: goingExcludedDaemonUngated},
	"PUT /api/v1/issues/{key}/role-holders":                         {kind: goingExcludedDaemon},
	"PUT /api/v1/issues/{key}/steps/{id}":                           goingExcludedDaemonRefusing(apicode.StepWriter),
	"PUT /api/v1/issues/{key}/steps/{id}/rating":                    goingExcludedDaemonRefusing(apicode.StepWriter),
	"PUT /api/v1/issues/{key}/steps/{id}/experiment":                goingExcludedDaemonRefusing(apicode.StepWriter),
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set":                goingExcludedDaemonRefusing(apicode.StepWriter),
	"PUT /api/v1/issues/{key}/plans/{id}":                           goingExcludedDaemonRefusing(apicode.StepWriter),
	"POST /api/v1/projects/{key}/results":                           {kind: goingExcludedNoPerson},
	"POST /api/v1/issues/{key}/status-change":                       goingExcludedThrough(goingIssueUpdateTool, goingExcludedStatusChange),
	"POST /api/v1/issues/{key}/status-writes":                       goingExcludedThrough(goingIssueUpdateTool, "the PATCH's status write marked with a UUID its caller reads back from the event: the bar writes the same status through its update row, whose landing records the write as the run's"),
	"POST /api/v1/issues/{key}/_test/ask-repair":                    {kind: goingExcludedTestHook},
	"POST /api/v1/live/_test/disconnect":                            {kind: goingExcludedTestHook},
	"POST /api/v1/live/_test/rotate":                                {kind: goingExcludedTestHook},
	"POST /api/v1/artifacts/_test/quiesce":                          {kind: goingExcludedTestHook},
	"POST /api/v1/artifacts/{id}/_test/emptied-task":                {kind: goingExcludedTestHook},
	"POST /api/v1/artifacts/{id}/_test/outside-schema":              {kind: goingExcludedTestHook},
	"POST /api/v1/artifacts/{id}/_test/newer-content":               {kind: goingExcludedTestHook},
	"GET /api/v1/artifacts/{id}/_test/ask-attributes":               {kind: goingExcludedTestHook},
	"POST /api/v1/agents/{session_id}/stream/_test/publish":         {kind: goingExcludedTestHook},
	"GET /api/v1/artifacts/_test/rooms":                             {kind: goingExcludedTestHook},
	"GET /api/v1/artifacts/{id}/_test/room-counters":                {kind: goingExcludedTestHook},
	"POST /api/v1/artifacts/{id}/_test/hold-persistence":            {kind: goingExcludedTestHook},
	"PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}":    {kind: goingExcludedTestHook},
	"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}":    {kind: goingExcludedTestHook},
	"DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}": {kind: goingExcludedTestHook},
	"POST /api/v1/writes/_test/slow":                                {kind: goingExcludedTestHook},
	"POST /api/v1/settings/new-issue/_test":                         {kind: goingExcludedTestHook},
	"GET /api/v1/messages/_test/queued":                             {kind: goingExcludedTestHook},
}
