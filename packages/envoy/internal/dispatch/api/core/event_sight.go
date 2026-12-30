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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

var projectOwnEvents = map[string]bool{
	"project.created":             true,
	"project.updated":             true,
	"project.access_changed":      true,
	ProjectControllerChangedEvent: true,
}

var followerEvents = map[string]bool{
	"ask.follower_added":            true,
	"ask.follower_removed":          true,
	"thread.follower_added":         true,
	"thread.follower_removed":       true,
	"subscription.remove_requested": true,
	"subscription.removed":          true,
}

const approvalFollowersKey = "approval_followers"

var (
	approvalFollowersMember = []byte(`"` + approvalFollowersKey + `"`)
	askSessionsMember       = []byte(`"ask_sessions"`)
	suppressedRouteMember   = []byte(`"suppressed_route_session_id"`)
)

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

type eventNames struct {
	projects, followers, holders, asks, results []string
	agents                                      []contracts.DispatchWorkflowActor
	posts                                       []namedPost
	items                                       []referencedItem
	pullRequests                                []delivery.PullRequestKey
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
	if sight.seesAgent, err = ShownSessionsTo(ctx, pool, viewer, names.holders); err != nil {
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
	if projectOwnEvents[event.Type] {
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
	holders, err := eventHolders(event.Type, payload)
	if err != nil {
		return err
	}
	reached, err := deliverySessions(event.Type, payload)
	if err != nil {
		return err
	}
	names.holders = append(append(names.holders, holders...), reached...)
	followers, err := eventFollowersOf(event.Type, payload)
	if err != nil {
		return err
	}
	for _, session := range followers.named() {
		names.followers = append(names.followers, session)
		names.agents = append(names.agents, contracts.DispatchWorkflowActor{Kind: "session", ID: session})
	}
	if len(followers.Sessions) != 0 && isCanonicalUUID(followers.AskID) {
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
	AskID           string   `json:"ask_id"`
	SessionID       string   `json:"session_id"`
	Sessions        []string `json:"ask_sessions"`
	SuppressedRoute string   `json:"suppressed_route_session_id"`
}

func (followers eventFollowers) named() []string {
	return slices.DeleteFunc(append([]string{followers.SessionID, followers.SuppressedRoute}, followers.Sessions...), func(session string) bool { return session == "" })
}

func eventFollowersOf(kind string, payload json.RawMessage) (eventFollowers, error) {
	var followers eventFollowers
	if !followerEvents[kind] && !bytes.Contains(payload, askSessionsMember) && !bytes.Contains(payload, suppressedRouteMember) {
		return followers, nil
	}
	err := json.Unmarshal(payload, &followers)
	if !followerEvents[kind] {
		followers.SessionID = ""
	}
	return followers, err
}

func eventHolders(kind string, payload json.RawMessage) ([]string, error) {
	var named struct {
		Session         *string                 `json:"session"`
		PreviousSession *string                 `json:"previous_session"`
		Holders         []IssueRoleHolderRecord `json:"holders"`
		PreviousHolders []IssueRoleHolderRecord `json:"previous_holders"`
	}
	switch kind {
	case ProjectControllerChangedEvent, RoleHoldersChangedEvent, model.StepRecordedEventType:
	default:
		return nil, nil
	}
	if err := json.Unmarshal(payload, &named); err != nil {
		return nil, err
	}
	sessions := []string{Deref(named.Session), Deref(named.PreviousSession)}
	for _, holder := range slices.Concat(named.Holders, named.PreviousHolders) {
		sessions = append(sessions, holder.Session)
	}
	return slices.DeleteFunc(sessions, func(session string) bool { return session == "" }), nil
}

var postEvents = []string{"comment.", "suggestion.", "message."}

func deliverySessions(kind string, payload json.RawMessage) ([]string, error) {
	ofPost := slices.ContainsFunc(postEvents, func(prefix string) bool { return strings.HasPrefix(kind, prefix) })
	if !ofPost && !bytes.Contains(payload, approvalFollowersMember) {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	var sessions []string
	_, err := hideDeliverySessions(kind, fields, func(session string) bool {
		sessions = append(sessions, session)
		return true
	})
	return sessions, err
}

func hideDeliverySessions(kind string, fields map[string]json.RawMessage, sees func(session string) bool) (bool, error) {
	changed, err := frameprojects.HideDeliveries(kind, fields, func(session, target string) bool {
		if addressed, named := strings.CutPrefix(target, "session:"); named && session == "" {
			session = addressed
		}
		return session == "" || sees(session)
	})
	if err != nil {
		return false, err
	}
	raw, present := fields[approvalFollowersKey]
	if !present {
		return changed, nil
	}
	var followers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &followers); err != nil {
		return false, err
	}
	count := len(followers)
	maps.DeleteFunc(followers, func(session string, _ json.RawMessage) bool { return !sees(session) })
	if len(followers) == count {
		return changed, nil
	}
	fields[approvalFollowersKey], err = json.Marshal(followers)
	return true, err
}

func eventResults(kind string, payload json.RawMessage) ([]string, error) {
	if kind != model.CheckStateChangedEventType {
		return nil, nil
	}
	var named struct {
		Results []string `json:"results"`
	}
	err := json.Unmarshal(payload, &named)
	return slices.DeleteFunc(named.Results, func(id string) bool { return !isCanonicalUUID(id) }), err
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
	if sight.hidesPersonOf(event) {
		return model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}, true
	}
	return sight.agents.shown(event.Actor)
}

func (sight EventSight) hidesPersonOf(event model.Event) bool {
	if sight.viewer.Open || !projectOwnEvents[event.Type] {
		return false
	}
	person := Deref(event.Actor.Owner)
	if event.Actor.Kind == "user" {
		person = event.Actor.ID
	}
	_, known := slices.BinarySearch(sight.people[event.Project], person)
	return person != "" && !known
}

func (sight EventSight) projectPayload(event model.Event, payload json.RawMessage) (json.RawMessage, bool, error) {
	changed := false
	if isJSONObject(payload) {
		projected, err := sight.projectFields(event, payload)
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

func (sight EventSight) projectFields(event model.Event, payload json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	changed := false
	for _, hide := range [...]func(model.Event, json.RawMessage, map[string]json.RawMessage) (bool, error){
		sight.hideFollowers, sight.hideDeliveries, sight.hideReplyQuote, sight.hideRecordedIssue, sight.hideHolders, sight.hidePullRequests,
		sight.hideCheckResults, sight.hidePriorities,
	} {
		hidden, err := hide(event, payload, fields)
		if err != nil {
			return nil, err
		}
		changed = changed || hidden
	}
	hidden, err := keepReadableReferences(fields, sight.items)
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

func (sight EventSight) hideFollowers(event model.Event, payload json.RawMessage, fields map[string]json.RawMessage) (bool, error) {
	followers, err := eventFollowersOf(event.Type, payload)
	if err != nil {
		return false, err
	}
	changed := false
	if followers.SessionID != "" && !sight.sessions[followers.SessionID] {
		delete(fields, "session_id")
		changed = true
	}
	if followers.SuppressedRoute != "" && !sight.sessions[followers.SuppressedRoute] {
		delete(fields, "suppressed_route_session_id")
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

func (sight EventSight) hideDeliveries(event model.Event, _ json.RawMessage, fields map[string]json.RawMessage) (bool, error) {
	return hideDeliverySessions(event.Type, fields, sight.seesAgent)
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

func (sight EventSight) hideRecordedIssue(event model.Event, _ json.RawMessage, fields map[string]json.RawMessage) (bool, error) {
	if !slices.Contains(model.RecordEventTypes, event.Type) {
		return false, nil
	}
	var issue string
	if json.Unmarshal(fields["issue"], &issue) != nil {
		return false, nil
	}
	if project, valid := contracts.IssueProject(issue); !valid || sight.sees(project) {
		return false, nil
	}
	delete(fields, "issue")
	for field, none := range map[string]string{"artifact_id": `null`, "session": `""`} {
		if _, present := fields[field]; present {
			fields[field] = json.RawMessage(none)
		}
	}
	return true, nil
}

func (sight EventSight) hideHolders(event model.Event, _ json.RawMessage, fields map[string]json.RawMessage) (bool, error) {
	switch event.Type {
	case model.StepRecordedEventType:
		return sight.hideHolder(fields, "session", `""`)
	case ProjectControllerChangedEvent:
		present, err := sight.hideHolder(fields, "session", `null`)
		if err != nil {
			return false, err
		}
		previous, err := sight.hideHolder(fields, "previous_session", `null`)
		return present || previous, err
	case RoleHoldersChangedEvent:
		present, err := sight.hideRoleHolders(fields, "holders")
		if err != nil {
			return false, err
		}
		previous, err := sight.hideRoleHolders(fields, "previous_holders")
		return present || previous, err
	}
	return false, nil
}

func (sight EventSight) hideHolder(fields map[string]json.RawMessage, field, none string) (bool, error) {
	raw, present := fields[field]
	if !present {
		return false, nil
	}
	var session *string
	if err := json.Unmarshal(raw, &session); err != nil {
		return false, err
	}
	if Deref(session) == "" || sight.seesAgent(*session) {
		return false, nil
	}
	fields[field] = json.RawMessage(none)
	return true, nil
}

func (sight EventSight) hideRoleHolders(fields map[string]json.RawMessage, field string) (bool, error) {
	raw, present := fields[field]
	if !present {
		return false, nil
	}
	var holders []IssueRoleHolderRecord
	if err := json.Unmarshal(raw, &holders); err != nil {
		return false, err
	}
	seen := SeenRoleHolders(holders, sight.seesAgent)
	if len(seen) == len(holders) {
		return false, nil
	}
	var err error
	fields[field], err = json.Marshal(seen)
	return true, err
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
