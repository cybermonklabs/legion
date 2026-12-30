package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

const defaultAssigneeEvent = "settings.project_default_assignee.updated"

// LimitedProjectEvents are the types of an event on a project alone, with neither an issue nor a document, that every limited
// member of the project reads. The people whom the member does not know are taken out. An event of any other type on a project
// alone reaches a limited member only where its payload's login is their own.
var LimitedProjectEvents = []string{
	"architecture.sync_failed", "architecture.synced", "deploy.written", "merge_bot.group_recorded", "merge_window.stack_lending_changed",
	"project.access_changed", ProjectControllerChangedEvent, "project.created", "project.updated",
	"settings.architecture_source.updated", defaultAssigneeEvent, "settings.repo_project.updated", "settings.spec_source.updated",
}

func onProjectAlone(event model.Event) bool {
	return event.IssueKey == nil && event.ArtifactID == nil && event.Project != ""
}

const approvalFollowersKey = "approval_followers"

var askSessionsMember = []byte(`"ask_sessions"`)

var errEventPayloadNotJSON = errors.New("the payload is no JSON text")

// EventSight is what one reader sees of the things that a page of events names. It says nothing of whether the reader may read the
// events themselves.
type EventSight struct {
	everyRow               bool
	viewer                 model.Viewer
	seesUnknownReplySource func() bool
	people                 map[string][]string
	sessions               map[string]bool
	seesAgent              func(session string) bool
	seesEveryWriter        bool
	follows                map[string]map[string][]asks.FollowEntry
	agents                 agentJudge
	posts                  map[string]postSight
	items                  map[referencedItem]bool
	pullRequests           map[delivery.PullRequestKey]bool
	resultRoles            map[string]string
}

type sightOfEvent struct {
	EventSight
	hiddenActs map[string]bool
}

type eventNames struct {
	projects, followers, sessions, asks, results []string
	agents                                       []contracts.DispatchWorkflowActor
	posts                                        []namedPost
	items                                        []referencedItem
	pullRequests                                 []delivery.PullRequestKey
}

// ReadEventSight reads what viewer sees of the things that the events name.
func (s *Server) ReadEventSight(ctx context.Context, viewer model.Viewer, events []model.Event) (EventSight, error) {
	if access.SeesEveryRow(viewer) {
		return EventSight{everyRow: true, viewer: viewer}, nil
	}
	var names eventNames
	for _, event := range events {
		if err := names.add(event); err != nil {
			return EventSight{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
	}
	sight := EventSight{viewer: viewer, seesUnknownReplySource: s.EventSeesUnknownReplySource(ctx, viewer)}
	ctx = store.WithViewer(asof.WithoutCut(ctx), storeViewerOf(viewer))
	pool := s.Deps.Store.Pool
	var err error
	if !viewer.Open {
		people := namedPeopleFilter{ctx: ctx, q: pool, viewer: viewer}
		for _, project := range names.projects {
			if _, err := people.names(project); err != nil {
				return EventSight{}, err
			}
		}
		sight.people = people.byScope
	}
	if len(names.asks) != 0 {
		if err := sight.readFollows(WithHeldViewer(ctx, viewer), pool, &names); err != nil {
			return EventSight{}, err
		}
	}
	if len(names.posts) != 0 {
		if sight.posts, err = readablePosts(ctx, pool, viewer, names.posts); err != nil {
			return EventSight{}, err
		}
		names.agents = append(names.agents, replyWriters(names.posts, sight.posts)...)
	}
	if sight.agents, err = judgeAgents(ctx, pool, viewer, names.agents); err != nil {
		return EventSight{}, err
	}
	if sight.items, err = readableItems(ctx, pool, viewer, names.items); err != nil {
		return EventSight{}, err
	}
	if sight.pullRequests, err = readablePullRequests(ctx, pool, names.pullRequests); err != nil {
		return EventSight{}, err
	}
	if sight.resultRoles, err = readableResultRoles(ctx, pool, names.results); err != nil {
		return EventSight{}, err
	}
	if sight.seesAgent, err = ShownSessionsTo(ctx, pool, viewer, names.sessions); err != nil {
		return EventSight{}, err
	}
	if len(names.followers) != 0 {
		if sight.sessions, err = s.SessionsInList(ctx, names.followers, viewer); err != nil {
			return EventSight{}, err
		}
	}
	return sight, nil
}

func (sight *EventSight) readFollows(ctx context.Context, q store.Queryer, names *eventNames) error {
	var err error
	if sight.seesEveryWriter, err = SeesEveryWriter(ctx, q); err != nil || sight.seesEveryWriter {
		return err
	}
	if sight.follows, err = asks.FollowEntries(ctx, q, names.asks); err != nil {
		return err
	}
	for _, bySession := range sight.follows {
		for session, entries := range bySession {
			for _, entry := range entries {
				if AgentsOwn(entry.By, session) {
					names.agents = append(names.agents, workflowActor(entry.By))
				}
			}
		}
	}
	return nil
}

func (names *eventNames) add(event model.Event) error {
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return errEventPayloadNotJSON
	}
	if onProjectAlone(event) {
		names.projects = append(names.projects, event.Project)
	}
	names.agents = append(names.agents, workflowActor(event.Actor), agentOfAct(event.Actor))
	agents, err := contracts.FindDispatchAgents(payload)
	if err != nil {
		return err
	}
	names.agents = append(names.agents, agents.Named()...)
	names.posts = append(names.posts, namedPosts(payload)...)
	items, err := unplacedItems(payload)
	if err != nil {
		return err
	}
	names.items = append(names.items, items...)
	if !isJSONObject(payload) {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return err
	}
	if _, err := hideSessions(event.Type, fields, func(session string) bool {
		names.sessions = append(names.sessions, session)
		return true
	}); err != nil {
		return err
	}
	followers, err := eventFollowersOf(event.Type, payload)
	if err != nil {
		return err
	}
	for _, session := range followers.named() {
		names.followers = append(names.followers, session)
		names.agents = append(names.agents, contracts.DispatchWorkflowActor{Kind: "session", ID: session})
	}
	if len(followers.Sessions) != 0 && apiform.CanonicalUUID(followers.AskID) {
		names.asks = append(names.asks, followers.AskID)
	}
	pullRequests, err := eventPullRequests(event.Type, payload)
	if err != nil {
		return err
	}
	names.pullRequests = append(names.pullRequests, pullRequests...)
	results, err := eventResults(event.Type, payload)
	names.results = append(names.results, results...)
	return err
}

type eventFollowers struct {
	AskID     string   `json:"ask_id"`
	SessionID string   `json:"session_id"`
	Sessions  []string `json:"ask_sessions"`
}

func (followers eventFollowers) named() []string {
	return slices.DeleteFunc(append([]string{followers.SessionID}, followers.Sessions...), func(session string) bool { return session == "" })
}

func eventFollowersOf(kind string, payload json.RawMessage) (eventFollowers, error) {
	var followers eventFollowers
	ofFollower := frameprojects.IsFollowerEvent(kind)
	if !ofFollower && !bytes.Contains(payload, askSessionsMember) {
		return followers, nil
	}
	err := json.Unmarshal(payload, &followers)
	if !ofFollower {
		followers.SessionID = ""
	}
	return followers, err
}

func hideSessions(kind string, fields map[string]json.RawMessage, sees func(session string) bool) (bool, error) {
	changed := false
	for _, hide := range [...]func(string, map[string]json.RawMessage, func(string) bool) (bool, error){
		hideDeliverySessions, hideApprovalFollowers, hideHolders,
	} {
		hidden, err := hide(kind, fields, sees)
		if err != nil {
			return false, err
		}
		changed = changed || hidden
	}
	return changed, nil
}

func hideDeliverySessions(kind string, fields map[string]json.RawMessage, sees func(session string) bool) (bool, error) {
	return frameprojects.HideDeliveries(kind, fields, func(session, target string) bool {
		if addressed, named := strings.CutPrefix(target, "session:"); named && session == "" {
			session = addressed
		}
		return session == "" || sees(session)
	})
}

func hideApprovalFollowers(_ string, fields map[string]json.RawMessage, sees func(session string) bool) (bool, error) {
	raw, present := fields[approvalFollowersKey]
	if !present {
		return false, nil
	}
	var followers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &followers); err != nil {
		return false, err
	}
	count := len(followers)
	maps.DeleteFunc(followers, func(session string, _ json.RawMessage) bool { return !sees(session) })
	if len(followers) == count {
		return false, nil
	}
	var err error
	fields[approvalFollowersKey], err = json.Marshal(followers)
	return true, err
}

func hideHolders(kind string, fields map[string]json.RawMessage, sees func(session string) bool) (bool, error) {
	hide, members := hideHolder(`null`), []string{"session", "previous_session"}
	switch kind {
	case ProjectControllerChangedEvent:
	case model.StepRecordedEventType:
		hide, members = hideHolder(`""`), []string{"session"}
	case RoleHoldersChangedEvent:
		hide, members = hideRoleHolders, []string{"holders", "previous_holders"}
	default:
		return false, nil
	}
	changed := false
	for _, member := range members {
		raw, present := fields[member]
		if !present {
			continue
		}
		shown, err := hide(raw, sees)
		if err != nil {
			return false, err
		}
		if shown != nil {
			fields[member], changed = shown, true
		}
	}
	return changed, nil
}

func hideHolder(none string) func(raw json.RawMessage, sees func(session string) bool) (json.RawMessage, error) {
	return func(raw json.RawMessage, sees func(session string) bool) (json.RawMessage, error) {
		var session *string
		if err := json.Unmarshal(raw, &session); err != nil || Deref(session) == "" || sees(*session) {
			return nil, err
		}
		return json.RawMessage(none), nil
	}
}

func hideRoleHolders(raw json.RawMessage, sees func(session string) bool) (json.RawMessage, error) {
	var holders []IssueRoleHolderRecord
	if err := json.Unmarshal(raw, &holders); err != nil {
		return nil, err
	}
	seen := SeenRoleHolders(holders, sees)
	if len(seen) == len(holders) {
		return nil, nil
	}
	return json.Marshal(seen)
}

func eventResults(kind string, payload json.RawMessage) ([]string, error) {
	if kind != model.CheckStateChangedEventType {
		return nil, nil
	}
	var named struct {
		Results []string `json:"results"`
	}
	err := json.Unmarshal(payload, &named)
	return slices.DeleteFunc(named.Results, func(id string) bool { return !apiform.CanonicalUUID(id) }), err
}

func readableResultRoles(ctx context.Context, q store.Queryer, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select id::text, role from check_results where id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the results that decide a check's state: %w", err)
	}
	roles := make(map[string]string, len(ids))
	var id, role string
	if _, err := pgx.ForEachRow(rows, []any{&id, &role}, func() error {
		roles[id] = role
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the results that decide a check's state: %w", err)
	}
	return roles, nil
}

func eventPullRequests(kind string, payload json.RawMessage) ([]delivery.PullRequestKey, error) {
	if kind != model.CheckStateChangedEventType && kind != model.StepRecordedEventType {
		return nil, nil
	}
	var named struct {
		Repo         string `json:"repo"`
		PullRequest  *int   `json:"pull_request"`
		PullRequests []int  `json:"pull_requests"`
	}
	if err := json.Unmarshal(payload, &named); err != nil {
		return nil, err
	}
	if named.PullRequest != nil {
		named.PullRequests = append(named.PullRequests, *named.PullRequest)
	}
	pullRequests := make([]delivery.PullRequestKey, len(named.PullRequests))
	for index, number := range named.PullRequests {
		pullRequests[index] = delivery.PullRequestKey{Repo: strings.ToLower(named.Repo), Number: number}
	}
	return pullRequests, nil
}

const readablePullRequestsStatement = `
	select distinct lower(d.repo), d.number
	from public.delivery_pull_requests d
	join unnest($1::text[], $2::bigint[]) as named(repo, number) on d.number = named.number and lower(d.repo) = named.repo`

func readablePullRequests(ctx context.Context, q store.Queryer, named []delivery.PullRequestKey) (map[delivery.PullRequestKey]bool, error) {
	if len(named) == 0 {
		return nil, nil
	}
	repos, numbers := make([]string, len(named)), make([]int, len(named))
	for index, pullRequest := range named {
		repos[index], numbers[index] = pullRequest.Repo, pullRequest.Number
	}
	rows, err := q.Query(ctx, readablePullRequestsStatement, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the pull requests that events name: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[delivery.PullRequestKey])
	if err != nil {
		return nil, fmt.Errorf("read the pull requests that events name: %w", err)
	}
	readable := make(map[delivery.PullRequestKey]bool, len(found))
	for _, pullRequest := range found {
		readable[pullRequest] = true
	}
	return readable, nil
}

// Project takes out of event what the reader of sight does not see, and reports whether that changed it. The issues that the tasks
// of a recorded plan name are not judged here (projectRecordedPlans).
func (sight EventSight) Project(event *model.Event) (bool, error) {
	if sight.everyRow {
		return false, nil
	}
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false, fmt.Errorf("project event %d: %w", event.ID, errEventPayloadNotJSON)
	}
	projected, payloadChanged, err := sight.projectPayload(*event, payload)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	actor, actorChanged := sight.actorOf(*event)
	parentHidden := contracts.IsDispatchChildEvent(event.Type) && projectChildEventParent(event, sight.viewer)
	event.Actor, event.Payload = actor, projected
	return payloadChanged || actorChanged || parentHidden, nil
}

func (sight EventSight) sees(project string) bool {
	return project == "" && sight.viewer.Open || slices.Contains(sight.viewer.Sees, project)
}

func (sight EventSight) actorOf(event model.Event) (model.Actor, bool) {
	if !sight.viewer.Open && onProjectAlone(event) && (event.Type == defaultAssigneeEvent || sight.hidesPerson(event.Project, event.Actor)) {
		return hiddenActor, true
	}
	return sight.agents.shown(event.Actor)
}

var hiddenActor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}

func (sight EventSight) hidesPerson(project string, actor model.Actor) bool {
	person := Deref(actor.Owner)
	if actor.Kind == "user" {
		person = actor.ID
	}
	_, known := slices.BinarySearch(sight.people[project], person)
	return person != "" && !known
}

func (sight EventSight) of(event model.Event, payload json.RawMessage) (sightOfEvent, error) {
	agents, err := contracts.FindDispatchAgents(payload)
	if err != nil {
		return sightOfEvent{}, err
	}
	hidden := map[string]bool{}
	for _, agent := range append(agents.Named(), workflowActor(event.Actor), agentOfAct(event.Actor)) {
		if sight.agents.hides(agent) {
			for _, session := range agent.Sessions() {
				hidden[session] = true
			}
		}
	}
	return sightOfEvent{sight, hidden}, nil
}

func (sight sightOfEvent) seesSession(session string) bool {
	return !sight.hiddenActs[session] && sight.seesAgent(session)
}

func (sight EventSight) projectPayload(event model.Event, payload json.RawMessage) (json.RawMessage, bool, error) {
	changed := false
	if isJSONObject(payload) {
		ofEvent, err := sight.of(event, payload)
		if err != nil {
			return nil, false, err
		}
		projected, err := ofEvent.projectFields(event, payload)
		if err != nil {
			return nil, false, err
		}
		if projected != nil {
			payload, changed = projected, true
		}
	}
	if shown, blanked := blankPosts(payload, namedPosts(payload), sight.posts, sight.agents.hides); blanked {
		payload, changed = shown, true
	}
	agents, err := contracts.FindDispatchAgents(payload)
	if err != nil {
		return nil, false, err
	}
	shown, hidden := agents.HideAndUntitle(sight.agents.hides, sight.agents.untitled)
	return shown, changed || hidden, nil
}

func (sight sightOfEvent) projectFields(event model.Event, payload json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	changed := false
	for _, hide := range [...]func(model.Event, json.RawMessage, map[string]json.RawMessage) (bool, error){
		sight.hideFollowers, sight.hideNamedSessions, sight.hideReplyQuote, sight.hidePullRequests, sight.hideCheckResults,
		sight.hidePriorities, sight.hidePeople,
	} {
		hidden, err := hide(event, payload, fields)
		if err != nil {
			return nil, err
		}
		changed = changed || hidden
	}
	hidden, err := contracts.KeepDispatchReferences(fields, func(reference contracts.DispatchReference) bool {
		return !needsItemRead(reference) || sight.items[referencedItemOf(reference)]
	})
	if err != nil {
		return nil, err
	}
	changed = changed || hidden
	projection := contracts.ProjectableDispatchEvent(event.Type)
	if event.Type == model.PlanRecordedEventType {
		projection = ""
	}
	projected, err := projection.Apply(payload, fields, sight.sees, sight.seesUnknownReplySource, func() bool { return true })
	if err != nil || projected != nil || !changed {
		return projected, err
	}
	return contracts.EncodeInStoredOrder(payload, fields)
}

func (sight sightOfEvent) hideFollowers(event model.Event, payload json.RawMessage, fields map[string]json.RawMessage) (bool, error) {
	followers, err := eventFollowersOf(event.Type, payload)
	if err != nil {
		return false, err
	}
	changed := false
	if followers.SessionID != "" && (sight.hiddenActs[followers.SessionID] || !sight.sessions[followers.SessionID]) {
		delete(fields, "session_id")
		changed = true
	}
	shown := slices.DeleteFunc(slices.Clone(followers.Sessions), func(session string) bool {
		return !sight.findsFollower(event.ID, followers.AskID, session)
	})
	if len(shown) != len(followers.Sessions) {
		fields["ask_sessions"], err = json.Marshal(shown)
		changed = true
	}
	return changed, err
}

func (sight sightOfEvent) hideNamedSessions(event model.Event, _ json.RawMessage, fields map[string]json.RawMessage) (bool, error) {
	return hideSessions(event.Type, fields, sight.seesSession)
}

func (sight EventSight) findsFollower(event int64, ask, session string) bool {
	if !sight.sessions[session] {
		return false
	}
	if sight.seesEveryWriter || session == sight.viewer.Session {
		return true
	}
	return slices.ContainsFunc(asks.NamedAt(sight.follows[ask][session], event), func(entry asks.FollowEntry) bool {
		return !AgentsOwn(entry.By, session) || !sight.agents.hides(workflowActor(entry.By))
	})
}

func (sight EventSight) hideReplyQuote(_ model.Event, _ json.RawMessage, fields map[string]json.RawMessage) (bool, error) {
	var parent string
	if _, quotes := fields["reply_body"]; !quotes || json.Unmarshal(fields["in_reply_to"], &parent) != nil || parent == "" || sight.posts[parent].reads {
		return false, nil
	}
	delete(fields, "reply_body")
	return true, nil
}

func (sight EventSight) hidePullRequests(event model.Event, payload json.RawMessage, fields map[string]json.RawMessage) (bool, error) {
	named, err := eventPullRequests(event.Type, payload)
	if err != nil {
		return false, err
	}
	seen := make([]int, 0, len(named))
	for _, pullRequest := range named {
		if sight.pullRequests[pullRequest] {
			seen = append(seen, pullRequest.Number)
		}
	}
	if len(seen) == len(named) {
		return false, nil
	}
	if event.Type == model.StepRecordedEventType {
		fields["pull_request"] = json.RawMessage(`null`)
		return true, nil
	}
	fields["pull_requests"], err = json.Marshal(seen)
	return true, err
}

func (sight EventSight) hideCheckResults(event model.Event, _ json.RawMessage, fields map[string]json.RawMessage) (bool, error) {
	if event.Type != model.CheckStateChangedEventType {
		return false, nil
	}
	return contracts.KeepDispatchCheckResults(fields, func(_ int, id string) (string, bool) {
		if strings.HasPrefix(id, CiResultIDPrefix) {
			return ciResultRole, true
		}
		role, readable := sight.resultRoles[id]
		return role, readable
	})
}

var unreadPriorities = map[string]string{"advances": `[]`, "advances_revision": `0`}

func (sight EventSight) hidePriorities(event model.Event, _ json.RawMessage, fields map[string]json.RawMessage) (bool, error) {
	if sight.viewer.Open || !contracts.IsDispatchIssueEvent(event.Type) {
		return false, nil
	}
	changed := false
	for field, none := range unreadPriorities {
		if raw, present := fields[field]; present && string(raw) != none {
			fields[field], changed = json.RawMessage(none), true
		}
	}
	return changed, nil
}

func (sight EventSight) hidePeople(event model.Event, _ json.RawMessage, fields map[string]json.RawMessage) (bool, error) {
	if sight.viewer.Open || !onProjectAlone(event) {
		return false, nil
	}
	if event.Type == defaultAssigneeEvent {
		return sight.hideDefaultAssignee(fields)
	}
	changed, err := sight.hidePersonIn(event.Project, fields, "recorded_by")
	if err != nil {
		return false, err
	}
	for _, member := range [...]string{"source", "mapping"} {
		raw := fields[member]
		if !isJSONObject(raw) {
			continue
		}
		var setting map[string]json.RawMessage
		if err := json.Unmarshal(raw, &setting); err != nil {
			return false, err
		}
		hidden, err := sight.hidePersonIn(event.Project, setting, "created_by")
		if err != nil {
			return false, err
		}
		if !hidden {
			continue
		}
		if fields[member], err = contracts.EncodeInStoredOrder(raw, setting); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

func (sight EventSight) hidePersonIn(project string, fields map[string]json.RawMessage, member string) (bool, error) {
	if !isJSONObject(fields[member]) {
		return false, nil
	}
	var actor model.Actor
	if err := json.Unmarshal(fields[member], &actor); err != nil || !sight.hidesPerson(project, actor) {
		return false, err
	}
	hidden, err := json.Marshal(hiddenActor)
	fields[member] = hidden
	return true, err
}

func (sight EventSight) hideDefaultAssignee(fields map[string]json.RawMessage) (bool, error) {
	fields["assignee"] = json.RawMessage(`""`)
	raw, present := fields["thread_logins"]
	if !present {
		return true, nil
	}
	logins := []string{}
	if err := json.Unmarshal(raw, &logins); err != nil {
		return false, err
	}
	own, err := json.Marshal(slices.DeleteFunc(logins, func(login string) bool { return login != sight.viewer.Person }))
	fields["thread_logins"] = own
	return true, err
}
