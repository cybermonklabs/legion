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

	"encoding/json"
	"encoding/json/jsontext"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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

const GoingCataloguePath = "/api/v1/going/catalogue"

var GoingCLIOnly = struct {
	Action, Argument string `json:"-" dispatch:"private"`
}{
	Action: "dispatch_issue_update", Argument: "remove_external_link",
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

type goingToolRoute struct {
	Route        core.RouteRef
	Path         map[string]string
	WhenArgument string
	WhenValue    goingtools.Guard
	Relations    []string
	Members      map[string]goingtools.Member
}

var goingToolRoutes = map[string][]goingToolRoute{
	"dispatch_issue": {{
		Route: apiissues.RoutePostV1Issues, Path: map[string]string{},
		Relations: []string{"child_of", "blocked_by", "affects", "mentions"},
	}},
	"dispatch_issue_update": {
		{
			Route: apiissues.RoutePostV1IssuesKeyStatusChange,
			Path:  map[string]string{"key": "issue"}, WhenArgument: core.OptionIncludeChildren, WhenValue: goingtools.GuardTrue{},
			Relations: []string{"child_of"},
		},
		{
			Route: apiissues.RoutePostV1IssuesKeyStatusChange,
			Path:  map[string]string{"key": "issue"}, WhenArgument: core.OptionUnlinkChildren, WhenValue: goingtools.GuardTrue{},
			Relations: []string{"child_of"},
		},
		{
			Route:     apiissues.RoutePatchV1IssuesKey,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"child_of", "affects"},
			Members:   map[string]goingtools.Member{"before": {To: "rank.before"}, "after": {To: "rank.after"}},
		},
	},
	"dispatch_claim": {
		{
			Route: apiissues.RouteDeleteV1IssuesKeyClaim,
			Path:  map[string]string{"key": "issue"}, WhenArgument: "release", WhenValue: goingtools.GuardTrue{},
		},
		{
			Route: apiissues.RoutePostV1IssuesKeyClaim,
			Path:  map[string]string{"key": "issue"},
		},
	},
	"dispatch_ask": {
		{
			Route:     apiasks.RoutePostV1IssuesKeyAsks,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
		{
			Route:     apiasks.RoutePostV1ArtifactsIdAsks,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "followed_by", "mentions"},
		},
	},
	"dispatch_edit_ask": {{
		Route: apiasks.RoutePatchV1AsksId,
		Path:  map[string]string{"id": "ask"}, Relations: []string{"mentions"},
	}},
	"dispatch_resolve_ask": {{
		Route: apiasks.RoutePostV1AsksIdResolve,
		Path:  map[string]string{"id": "ask"},
	}},
	"dispatch_resolve_comment": {{
		Route: conversations.RoutePostV1CommentsIdResolve,
		Path:  map[string]string{"id": "comment"},
	}},
	"dispatch_follow": {
		{
			Route:     apiasks.RoutePutV1AsksIdFollowersSessionId,
			Path:      map[string]string{"id": "ask", "session_id": goingtools.CallerSession},
			Relations: []string{"followed_by"},
		},
		{
			Route: conversations.RoutePutV1CommentsIdFollowersSessionId,
			Path:  map[string]string{"id": "comment", "session_id": goingtools.CallerSession},
		},
	},
	"dispatch_unfollow": {
		{
			Route:     apiasks.RouteDeleteV1AsksIdFollowersSessionId,
			Path:      map[string]string{"id": "ask", "session_id": goingtools.CallerSession},
			Relations: []string{"followed_by"},
		},
		{
			Route: conversations.RouteDeleteV1CommentsIdFollowersSessionId,
			Path:  map[string]string{"id": "comment", "session_id": goingtools.CallerSession},
		},
	},
	"dispatch_comment": {
		{
			Route:     conversations.RoutePostV1IssuesKeyComments,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
		{
			Route:     documents.RoutePostV1ArtifactsIdComments,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "answers", "replies_to", "mentions"},
		},
	},
	"dispatch_suggest": {
		{
			Route:     conversations.RoutePostV1IssuesKeyComments,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
		{
			Route:     documents.RoutePostV1ArtifactsIdComments,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"owned_by", "anchored_to", "mentions"},
		},
	},
	"dispatch_edit_comment": {{
		Route: conversations.RoutePatchV1CommentsId,
		Path:  map[string]string{"id": "comment"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_comment": {{
		Route: conversations.RouteDeleteV1CommentsId,
		Path:  map[string]string{"id": "comment"},
	}},
	"dispatch_message": {
		{
			Route:     conversations.RoutePostV1IssuesKeyMessages,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"replies_to", "mentions"},
		},
		{
			Route:     conversations.RoutePostV1MessagesIdReply,
			Path:      map[string]string{"id": "in_reply_to"},
			Relations: []string{"replies_to", "mentions"},
		},
	},
	"dispatch_edit_message": {{
		Route: conversations.RoutePatchV1MessagesId,
		Path:  map[string]string{"id": "message"}, Relations: []string{"mentions"},
	}},
	"dispatch_delete_message": {{
		Route: conversations.RouteDeleteV1MessagesId,
		Path:  map[string]string{"id": "message"},
	}},
	"dispatch_send_to_agent": {{
		Route: conversations.RoutePostV1AgentsSessionIdMessages,
		Path:  map[string]string{"session_id": "session"}, Relations: []string{"replies_to"},
	}},
	"dispatch_doc_edit": {
		{
			Route:     documents.RoutePostV1IssuesKeyArtifactsSlugEdits,
			Path:      map[string]string{"key": "issue", "slug": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
		{
			Route:     documents.RoutePostV1ProjectsKeyArtifactsSlugEdits,
			Path:      map[string]string{"key": "project", "slug": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
		{
			Route:     documents.RoutePostV1ArtifactsIdEdits,
			Path:      map[string]string{"id": "artifact"},
			Relations: []string{"mentions", "needs", "serves"},
		},
	},
	"dispatch_request_approval": {{
		Route: documents.RoutePostV1ArtifactsIdApprovalRequests,
		Path:  map[string]string{"id": "artifact"}, Relations: []string{"owned_by"},
	}},
	"dispatch_plan_approve": {{
		Route: documents.RoutePostV1ArtifactsIdPlanReviews,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_result": {
		{
			Route: checks.RoutePostV1ResultsIdRetract,
			Path:  map[string]string{"id": "retract"},
		},
		{
			Route: apiissues.RoutePostIssuesKeyResultCarries,
			Path:  map[string]string{"key": "issue"}, WhenArgument: "carried_from",
		},
		{
			Route: apiissues.RoutePostV1IssuesKeyResults,
			Path:  map[string]string{"key": "issue"},
		},
	},
	"dispatch_deploy": {{Route: apidelivery.RoutePostV1Deploys}},
	"dispatch_artifact": {
		{
			Route:     documents.RoutePostV1IssuesKeyArtifacts,
			Path:      map[string]string{"key": "issue"},
			Relations: []string{"attached_to", "mentions"},
		},
		{
			Route:     documents.RoutePostV1ProjectsKeyArtifacts,
			Path:      map[string]string{"key": "project"},
			Relations: []string{"mentions"},
		},
		{
			Route: documents.RoutePostV1AgentsSessionIdArtifacts,
			Path:  map[string]string{"session_id": goingtools.CallerSession},
		},
	},
	"dispatch_artifact_delete": {{
		Route: documents.RouteDeleteV1ArtifactsId,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_artifact_restore": {{
		Route: documents.RoutePostArtifactsIdRestores,
		Path:  map[string]string{"id": "artifact"},
	}},
	"dispatch_project": {{
		Route: apiaccess.RoutePostV1Projects, Path: map[string]string{},
	}},
	"dispatch_architecture_sync": {{
		Route: checks.RoutePostV1ProjectsKeyArchitectureSourcesSync,
		Path:  map[string]string{"key": "project"}, Relations: []string{"depends_on", "affects"},
	}},
	"dispatch_handoff_write": {{
		Route: apiissues.RoutePostV1IssuesKeyHandoffsPhase,
		Path:  map[string]string{"key": "issue", "phase": "phase"},
	}},
	"dispatch_lens": {{
		Route:     apiissues.RoutePostV1IssuesKeyLenses,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "has_kind", "triggered_by", "authored_by"},
	}},
	"dispatch_finding": {{
		Route:     apiissues.RoutePostV1IssuesKeyNodesIdFindings,
		Path:      map[string]string{"key": "issue", "id": "lens"},
		Relations: []string{"part_of", "authored_by"},
	}},
	"dispatch_risk": {{
		Route:     apiissues.RoutePostV1IssuesKeyRisks,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "prevented_by", "authored_by"},
	}},
	"dispatch_constraint": {{
		Route:     apiissues.RoutePostV1IssuesKeyConstraints,
		Path:      map[string]string{"key": "issue"},
		Relations: []string{"part_of", "authored_by"},
	}},
	"dispatch_pointer": {{
		Route:     apiissues.RoutePostV1IssuesKeyNodesIdPointers,
		Path:      map[string]string{"key": "issue", "id": "node"},
		Relations: graphstore.PointerKinds(),
	}},
}

func buildGoingCatalogue(routes []core.ApiRoute, version core.ApiVersion) (core.GoingCatalogue, error) {
	if version == core.ApiV2 {
		return BuildGoingCatalogueWith(routes, version, goingtools.WritesV2(), nil)
	}
	table, refusals := resolveGoingToolRoutes(routes, version, goingToolRoutes)
	return BuildGoingCatalogueWith(routes, version, table, refusals)
}

func resolveGoingToolRoutes(routes []core.ApiRoute, version core.ApiVersion, table map[string][]goingToolRoute) (map[string][]goingtools.Route, []string) {
	served := make(map[core.RouteRef]core.ApiRoute, len(routes))
	for _, route := range routes {
		if route.Version == version {
			served[route.Ref] = route
		}
	}
	resolved := make(map[string][]goingtools.Route, len(table))
	var refusals []string
	for tool, rows := range table {
		bound := make([]goingtools.Route, 0, len(rows))
		for index, row := range rows {
			route, held := served[row.Route]
			if !held {
				refusals = append(refusals, fmt.Sprintf("%s: its row %d names no route the table serves at %s", tool, index+1, core.VersionPrefix(version)))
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
