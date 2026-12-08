package api

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The inbox list view: the reader's Inbox, as GET /api/v1/inbox answers it to that reader with the
// display trees on (Dispatch-Trees: 1, as the browser asks), held to what the reader may see
// (access.ItemOwnerClause over each ask's issue and document, which the route does not bind), its
// first rows whole up to the bound (listInboxBound, s.listInboxBound) and the count of every row.
// Its read is the route's (readInbox): one statement numbers every listed row in the Inbox's
// order, the rows within the bound come whole, and each row past it brings its id, issue, document
// and project alone; the details, threads and trees are read for the rows within the bound only.
//
// The view keeps five sets from every row it listed, within the bound and past it, and from its
// reader (inboxViewState): the asks, the issues, the documents and the projects of its rows; the
// routes of its rows within the bound, with the reach it sent for each; and the projects its
// reader sees. An event marks the view only where it can move a row of it for that reader, by
// the rule its type names (inboxMarkRules), tested against those sets, so a write that moves a row
// past the bound into the first page marks it too. A change of the listener's answer marks it
// where a route it sent moved its reach, which the process's roster refresher tells
// (live_list_roster.go, the kind's source). A change of what the reader may see moves the view to
// a view of the reader's new viewer (listKind.reresolve, moveViewers). A marked view reads no
// sooner than listInboxFloor after its last read.

// listInboxFloor is the least time from one read of an inbox view to its next.
const listInboxFloor = 2 * time.Second

// The rules by which an event marks an inbox view (inboxMarkRules, inboxTakesMark), each tested
// against the sets the view's last read kept (inboxViewState):
//   - ask: the event names an ask the view lists (an ask event's own id; a comment or follower
//     event's ask_id), or, for ask.opened, it opens one in a project the reader sees;
//   - issue: the event names an issue a listed ask is on, or, for an issue.updated whose changed
//     holds closed_at, it reopens one in a project the reader sees;
//   - document: the event names a document a listed ask is on, or the issue that owns it, which
//     an event of an issue's document names in its place (events.Broker: one owner an event).
//     A created primary or Verification document can fill an approval gate line
//     (gateArtifactsTerms, approvalGate); an ordinary document's create cannot.
//     A review of an issue's document moves the gate whatever ask the review names;
//   - project: the event moves the default assignee or gated steps of a listed ask's project.
//     A project.updated with absent or unreadable changed fields is kept for older writers;
//   - own-snooze: the reader's own snooze or un-snooze (askSnoozeEvent);
//   - none: no event of the type can move an Inbox row, for the reason its rule gives.
//
// Whatever its rule, an event whose reference change names an ask the view lists marks it, since
// each row shows its ask's backlink count (referenced_by_count), and so does one whose reference
// change cut asks past its limit, which may have moved any listed ask's count (listMark.Cited,
// CitedCut). An access change (accessChanged) has no rule and marks no view: the hub resolves each
// view's viewer again and moves each subscription whose viewer moved (listKind.reresolve).
const (
	inboxRuleAsk       = "ask"
	inboxRuleIssue     = "issue"
	inboxRuleDocument  = "document"
	inboxRuleProject   = "project"
	inboxRuleOwnSnooze = "own-snooze"
	inboxRuleNone      = "none"
)

// inboxMarkRule is the rule one event type marks an inbox view by, and why, for the rule none, no
// event of the type can move an Inbox row.
type inboxMarkRule struct {
	rule, why string
}

// inboxMarkRules is the rule of every event type Dispatch writes (contracts.DispatchEventTypes,
// TestEveryEventTypeHasAnInboxMarkRule) but the access changes (listAccessEvents). A type it does
// not name, one a newer build writes, marks every view.
var inboxMarkRules = map[string]inboxMarkRule{
	"architecture.sync_failed":                  {inboxRuleNone, "a failed architecture sync writes no ask, issue or document"},
	"architecture.synced":                       {inboxRuleNone, "an architecture sync records its project's components, which no Inbox row shows"},
	"artifact.approved":                         {inboxRuleDocument, ""},
	"artifact.changes_requested":                {inboxRuleDocument, ""},
	"artifact.created":                          {inboxRuleDocument, ""},
	"artifact.human_edited":                     {inboxRuleDocument, ""},
	"artifact.removed":                          {inboxRuleDocument, ""},
	"artifact.renamed":                          {inboxRuleDocument, ""},
	"artifact.version":                          {inboxRuleDocument, ""},
	"ask.anchor_refreshed":                      {inboxRuleAsk, ""},
	"ask.answered":                              {inboxRuleAsk, ""},
	"ask.asked_of":                              {inboxRuleAsk, ""},
	"ask.edited":                                {inboxRuleAsk, ""},
	"ask.follower_added":                        {inboxRuleAsk, ""},
	"ask.follower_removed":                      {inboxRuleAsk, ""},
	"ask.handed_back":                           {inboxRuleAsk, ""},
	"ask.opened":                                {inboxRuleAsk, ""},
	"ask.resolved":                              {inboxRuleAsk, ""},
	"block.invalid":                             {inboxRuleDocument, ""},
	"block.repaired":                            {inboxRuleDocument, ""},
	"child.added":                               {inboxRuleNone, "it names the parent, whose rows it leaves as they are; the child's own issue.updated carries the child's move"},
	"child.removed":                             {inboxRuleNone, "it names the parent, whose rows it leaves as they are; the child's own issue.updated carries the child's move"},
	"child.status":                              {inboxRuleNone, "it names the parent, whose rows it leaves as they are; the child's own event carries the child's move"},
	"comment.anchor_refreshed":                  {inboxRuleAsk, ""},
	"comment.answered":                          {inboxRuleAsk, ""},
	"comment.created":                           {inboxRuleAsk, ""},
	"comment.deleted":                           {inboxRuleAsk, ""},
	"comment.delivery":                          {inboxRuleAsk, ""},
	"comment.edited":                            {inboxRuleAsk, ""},
	"comment.reopened":                          {inboxRuleAsk, ""},
	"comment.resolved":                          {inboxRuleAsk, ""},
	"decision.kept":                             {inboxRuleNone, "a Keep records a person's agreement and moves no ask"},
	"deploy.recorded":                           {inboxRuleNone, "a deploy is no part of an Inbox row"},
	"document.retired":                          {inboxRuleDocument, ""},
	"handoff.recorded":                          {inboxRuleNone, "a handoff is no part of an Inbox row"},
	"issue.claimed":                             {inboxRuleIssue, ""},
	"issue.closed":                              {inboxRuleIssue, ""},
	"issue.created":                             {inboxRuleNone, "a new issue holds no ask yet: an ask on it opens with an ask.opened of its own"},
	"issue.deployed":                            {inboxRuleNone, "a deployment is no part of an Inbox row"},
	"issue.pull_request_attribution_changed":    {inboxRuleNone, "a pull request is no part of an Inbox row"},
	"issue.pull_request_closed":                 {inboxRuleNone, "a pull request is no part of an Inbox row"},
	"issue.released":                            {inboxRuleIssue, ""},
	"issue.role_holders_changed":                {inboxRuleNone, "an issue's role holders are no part of an Inbox row, whose route's reach the roster says"},
	"issue.updated":                             {inboxRuleIssue, ""},
	"message.accepted":                          {inboxRuleNone, "a message is no part of an Inbox row"},
	"message.answered":                          {inboxRuleNone, "a message is no part of an Inbox row"},
	"message.created":                           {inboxRuleNone, "a message is no part of an Inbox row"},
	"message.deleted":                           {inboxRuleNone, "a message is no part of an Inbox row"},
	"message.delivery":                          {inboxRuleNone, "a message is no part of an Inbox row"},
	"message.edited":                            {inboxRuleNone, "a message is no part of an Inbox row"},
	"message.withdrawn":                         {inboxRuleNone, "a message is no part of an Inbox row"},
	"priority.updated":                          {inboxRuleNone, "a priority of the priorities page is no issue's priority"},
	"project.controller_changed":                {inboxRuleNone, "a project's controller is no part of an Inbox row"},
	"project.updated":                           {inboxRuleProject, ""},
	"result.recorded":                           {inboxRuleNone, "a check result is no part of an Inbox row"},
	"result.retracted":                          {inboxRuleNone, "a check result is no part of an Inbox row"},
	"role.undelivered":                          {inboxRuleNone, "a role's delivery is no part of an Inbox row"},
	"settings.architecture_source.updated":      {inboxRuleNone, "an architecture source is no part of an Inbox row"},
	"settings.project_default_assignee.updated": {inboxRuleProject, ""},
	"settings.repo_project.updated":             {inboxRuleNone, "a repository's project is no part of an Inbox row"},
	"settings.spec_source.updated":              {inboxRuleNone, "a spec source is no part of an Inbox row"},
	"subscription.remove_requested":             {inboxRuleNone, "a subscription is no part of an Inbox row"},
	"subscription.removed":                      {inboxRuleNone, "a subscription is no part of an Inbox row"},
	"suggestion.accepted":                       {inboxRuleAsk, ""},
	"suggestion.rejected":                       {inboxRuleAsk, ""},
	"thread.follower_added":                     {inboxRuleNone, "a comment thread's followers are no ask's: an ask's thread is followed through its ask"},
	"thread.follower_removed":                   {inboxRuleNone, "a comment thread's followers are no ask's: an ask's thread is followed through its ask"},
	"user_agent_state.updated":                  {inboxRuleNone, "a person's state of a conversation is no part of an Inbox row"},
	"user_state.updated":                        {inboxRuleOwnSnooze, ""},
	"user_thread_state.updated":                 {inboxRuleNone, "a person's read state of a reply thread is the Replies list's, no Inbox row's"},
}

// inboxKind is the inbox list view kind, whose source is s's roster refresher (s.rosterRefresher,
// which register makes first).
func (s *server) inboxKind() listKind {
	return listKind{
		classes:   listLiveKinds[inboxLiveView],
		floor:     listInboxFloor,
		parse:     parseInboxView,
		read:      s.readInboxView,
		start:     s.rosterRefresher.start,
		marks:     inboxTakesMark,
		reresolve: accessChanged,
	}
}

// parseInboxView admits an inbox view of a credential that acts as its person, as GET
// /api/v1/inbox admits one (actingPerson), and refuses any other with that route's own code,
// OAUTH_SCOPE_REQUIRED, by the name /api/v1 gives it. Every view of the kind is one per reader, so
// its scope is empty.
func parseInboxView(actor model.Actor, _ LiveView) (string, *LiveError) {
	if !actor.Credential.Holds(model.ScopePerson) {
		refusal := liveRefusal("", apicode.OAuthScopeRequired.V1Name(), "this socket's credential does not hold the "+
			model.ScopePerson+" scope, which an inbox view requires")
		return "", &refusal
	}
	return "", nil
}

// readInboxView is an inbox view's read: the route's read of the Inbox for the view's person
// (readInbox) with the display trees on, the process's bound and the view's viewer, its body the
// rows within the bound and the count of every row, and the sets its marks test (inboxViewState).
func (s *server) readInboxView(ctx context.Context, view *listView) (listViewAnswer, error) {
	caller, err := actingPersonOf(view.actor)
	if err != nil {
		return listViewAnswer{}, err
	}
	viewer := view.viewer
	listing, err := s.readInbox(ctx, caller, inboxRead{trees: true, view: &inboxViewRead{bound: s.listInboxBound(), viewer: viewer}})
	if err != nil {
		return listViewAnswer{}, err
	}
	return listViewAnswer{
		body:   inboxLiveBody{Asks: listing.asks, Total: len(listing.listed)},
		source: listSourceDatabase,
		state:  newInboxViewState(viewer, listing),
	}, nil
}

// inboxViewState is what an inbox view keeps of its last read for its marks (listView.state): the
// asks, issues, documents and projects of every row it listed, within the bound and past it; the
// reach it sent for each route of a row within the bound; and the projects its reader sees, every
// project where allSeen is set. The reader's login is fixed by listView.reader before any read.
type inboxViewState struct {
	asks, issues, documents, projects map[string]struct{}
	routes                            map[string]model.IssueRouteReach
	sees                              map[string]struct{}
	allSeen                           bool
}

// newInboxViewState is the state of an Inbox read for viewer that answered listing. A viewer that
// sees every project (model.Viewer.SeesEveryProject) sees a project made after it was resolved
// too.
func newInboxViewState(viewer model.Viewer, listing inboxListing) *inboxViewState {
	state := &inboxViewState{
		asks: map[string]struct{}{}, issues: map[string]struct{}{}, documents: map[string]struct{}{}, projects: map[string]struct{}{},
		routes:  map[string]model.IssueRouteReach{},
		sees:    map[string]struct{}{},
		allSeen: viewer.SeesEveryProject(),
	}
	add := func(set map[string]struct{}, key string) {
		if key != "" {
			set[key] = struct{}{}
		}
	}
	for _, row := range listing.listed {
		add(state.asks, row.id)
		add(state.issues, row.issue)
		add(state.documents, row.document)
		add(state.projects, row.project)
	}
	for _, ask := range listing.asks {
		if route := ask.Thread.Route; route != nil {
			state.routes[*route] = ask.Thread.IssueRouteReach
		}
	}
	for _, project := range viewer.Sees {
		state.sees[project] = struct{}{}
	}
	return state
}

// seen reports whether the reader sees project. An event that names no project (a file of an
// agent's conversation, which ItemOwnerClause reads through its session) is taken as seen.
func (state *inboxViewState) seen(project string) bool {
	if state.allSeen || project == "" {
		return true
	}
	_, seen := state.sees[project]
	return seen
}

// inboxTakesMark is the inbox kind's marks: whether mark can move a row of view for its reader,
// by the rule of mark's type (inboxMarkRules), or by the asks its reference change names. The
// reader and viewer are fixed before its first read, so another reader's snooze and a known event
// in an unseen project never need a read. A dependency the last read did not list may be new to
// the running read: keep that mark for the hub to test again against the completed read's sets,
// without waiting on the relay's intake. A cited ask's project is not in the mark, so a citation
// is kept whatever project its ask is in.
func inboxTakesMark(view *listView, mark listMark) bool {
	if accessChanged(mark) {
		return false
	}
	rule, known := inboxMarkRules[mark.Type]
	if !known || mark.CitedCut {
		return true
	}
	state, _ := view.state.(*inboxViewState)
	if state != nil && slices.ContainsFunc(mark.Cited, func(ask string) bool { return inboxSetHolds(state.asks, ask) }) {
		return true
	}
	project, key, takes := mark.Project, "", false
	switch rule.rule {
	case inboxRuleOwnSnooze:
		return mark.Login == strings.TrimPrefix(view.reader, "person:") && changedHolds(mark.Changed, "snoozed")
	case inboxRuleAsk:
		if mark.Type == "ask.opened" {
			return inboxSeesProject(view, project)
		}
		key = mark.Ask
		if state != nil {
			takes = inboxSetHolds(state.asks, key)
		}
	case inboxRuleIssue:
		if mark.Type == "issue.updated" && !issueUpdateMovesInbox(mark.Changed) {
			break
		}
		if mark.Type == "issue.updated" && changedHolds(mark.Changed, "closed_at") {
			return inboxSeesProject(view, project)
		}
		key = mark.Issue
		if state != nil {
			takes = inboxSetHolds(state.issues, key)
		}
	case inboxRuleDocument:
		if mark.Type == "artifact.created" && !mark.GateDocument {
			break
		}
		key = cmp.Or(mark.Document, mark.Issue)
		if state != nil {
			takes = inboxSetHolds(state.documents, mark.Document) || inboxSetHolds(state.issues, mark.Issue)
		}
	case inboxRuleProject:
		if mark.Type == "project.updated" && !projectUpdateMovesInbox(mark.Changed) {
			break
		}
		project = cmp.Or(mark.PayloadProject, project)
		key = project
		if state != nil {
			takes = inboxSetHolds(state.projects, key)
		}
	}
	if takes {
		return true
	}
	if view.reading && !view.marked && (len(mark.Cited) > 0 || (key != "" && inboxSeesProject(view, project))) {
		view.pendingMarks = append(view.pendingMarks, mark)
	}
	return false
}

// inboxSeesProject tests the view's fixed viewer, using the last read's set where it has one and
// the viewer itself before the first read ends. It needs no database read in either case.
func inboxSeesProject(view *listView, project string) bool {
	if state, _ := view.state.(*inboxViewState); state != nil {
		return state.seen(project)
	}
	return project == "" || view.viewer.SeesEveryProject() || slices.Contains(view.viewer.Sees, project)
}

// inboxSetHolds reports whether set holds key, which an empty key, an event that names none, never
// is.
func inboxSetHolds(set map[string]struct{}, key string) bool {
	if key == "" {
		return false
	}
	_, held := set[key]
	return held
}

// changedHolds reports whether changed, an event payload's `changed` list, names field. A payload
// without one, or one that is no list of strings, names none.
func changedHolds(changed json.RawMessage, field string) bool {
	var fields []string
	if len(changed) == 0 || json.Unmarshal(changed, &fields) != nil {
		return false
	}
	return slices.Contains(fields, field)
}

// projectUpdateMovesInbox skips only known fields that no Inbox read uses. Older writers carry
// no changed list; an empty, malformed or unknown list cannot rule out a gated-steps update.
func projectUpdateMovesInbox(changed json.RawMessage) bool {
	var fields []string
	if json.Unmarshal(changed, &fields) != nil || len(fields) == 0 {
		return true
	}
	for _, field := range fields {
		switch field {
		case "key", "name", "open_asks", "default_repo", "proven_sessions", "rank_order", "created_at":
		default:
			return true
		}
	}
	return false
}

// issueUpdateMovesInbox leaves out fields absent from the row, its priority, reach and gate.
// Missing, malformed or unknown change metadata cannot rule out a visible change.
func issueUpdateMovesInbox(changed json.RawMessage) bool {
	var fields []string
	if json.Unmarshal(changed, &fields) != nil || fields == nil {
		return true
	}
	for _, field := range fields {
		switch field {
		case "status", "rank", "labels", "repo", "due_date", "components", "advances", "blocked_by", "external_links":
		default:
			return true
		}
	}
	return false
}

// inboxRouteMoved answers, for roster, a listener answer the roster refresher read, whether an
// inbox view sent a route whose reach roster judges otherwise (routeRoster.reach), judging each
// route once across the views it is asked of. A view whose first read has not ended sent no route
// yet: that read judges its routes itself.
func inboxRouteMoved(roster routeRoster) func(view *listView) bool {
	reaches := map[string]model.IssueRouteReach{}
	return func(view *listView) bool {
		state, _ := view.state.(*inboxViewState)
		if state == nil {
			return false
		}
		for route, sent := range state.routes {
			now, judged := reaches[route]
			if !judged {
				now = roster.reach(&route)
				reaches[route] = now
			}
			if !sameRouteReach(now, sent) {
				return true
			}
		}
		return false
	}
}

// sameRouteReach reports whether two reaches of one route say the same: status, holder and reason.
func sameRouteReach(a, b model.IssueRouteReach) bool {
	same := func(x, y *string) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return same(a.RouteStatus, b.RouteStatus) && same(a.RouteHolder, b.RouteHolder) && same(a.RouteStatusReason, b.RouteStatusReason)
}
