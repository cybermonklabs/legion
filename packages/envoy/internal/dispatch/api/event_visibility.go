package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func projectionViewer(ctx context.Context) model.Viewer {
	return viewerFrom(ctx)
}

func (s *server) projectAskThreads(ctx context.Context, viewer model.Viewer, threaded []model.Ask, threads []*askThread) error {
	if access.SeesEveryRow(viewer) {
		return nil
	}
	lists := make([]askFollowerList, len(threads))
	for index, thread := range threads {
		lists[index] = askFollowerList{ask: threaded[index].ID, followers: &thread.Followers}
	}
	return s.projectAskFollowers(ctx, viewer, lists)
}

func (s *server) eventSeesUnknownReplySource(ctx context.Context, viewer model.Viewer) func() bool {
	return sync.OnceValue(func() bool {
		if !viewer.Open {
			return false
		}
		var all bool
		err := s.deps.System.Pool.QueryRow(asof.WithoutCut(ctx), `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(viewer)).Scan(&all)
		return err == nil && all
	})
}

var projectOwnEvents = map[string]bool{
	"project.created":        true,
	"project.updated":        true,
	"project.access_changed": true,
	projectControllerChanged: true,
}

var followerEvents = map[string]bool{
	"ask.follower_added":      true,
	"ask.follower_removed":    true,
	"thread.follower_added":   true,
	"thread.follower_removed": true,
}

var (
	referencesChangedPrefix = []byte(`"references_changed`)
	askSessionsMember       = []byte(`"ask_sessions"`)
	suppressedRouteMember   = []byte(`"suppressed_route_session_id"`)
)

type eventFollowers struct {
	AskID           string   `json:"ask_id"`
	SessionID       string   `json:"session_id"`
	Sessions        []string `json:"ask_sessions"`
	SuppressedRoute string   `json:"suppressed_route_session_id"`
}

func eventFollowersOf(event model.Event) (eventFollowers, error) {
	raw, _ := event.Payload.(json.RawMessage)
	var followers eventFollowers
	if !followerEvents[event.Type] && !bytes.Contains(raw, askSessionsMember) && !bytes.Contains(raw, suppressedRouteMember) {
		return followers, nil
	}
	err := json.Unmarshal(raw, &followers)
	if !followerEvents[event.Type] {
		followers.SessionID = ""
	}
	return followers, err
}

type stepPullRequestKey struct {
	repo   string
	number int
}

type eventReader struct {
	everyRow               bool
	viewer                 model.Viewer
	seesUnknownReplySource func() bool
	readsReference         func(kind, id string) bool
	people                 map[string][]string
	sessions               map[string]bool
	follows                map[string]map[string][]asks.FollowEntry
	seesEveryWriter        bool
	seesAgent              func(session string) bool
	pullRequests           map[stepPullRequestKey]bool
	posts                  map[string]postSight
	resultRoles            map[string]string
	agents                 agentJudge
	askCounts              map[string]int
	pinner                 string
	pins                   map[string]bool
}

func (s *server) newEventReader(ctx context.Context, who model.Actor, viewer model.Viewer, count int, eventAt func(int) model.Event) (eventReader, error) {
	if access.SeesEveryRow(viewer) {
		return eventReader{everyRow: true, viewer: viewer}, nil
	}
	readsReference, err := s.eventReferenceReader(ctx, viewer, count, eventAt)
	if err != nil {
		return eventReader{}, fmt.Errorf("read the references of the events: %w", err)
	}
	reader := eventReader{
		viewer: viewer, seesUnknownReplySource: s.eventSeesUnknownReplySource(ctx, viewer), readsReference: readsReference,
		pinner: pinnerOf(who, viewer),
	}
	ctx = store.WithViewer(asof.WithoutCut(ctx), store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
	people := namedPeopleFilter{ctx: ctx, q: s.deps.Store.Pool, viewer: viewer}
	var sessions, holders, results, askIDs, pins []string
	var posts []namedPost
	var agents []contracts.DispatchWorkflowActor
	var stepPullRequests []stepPullRequestKey
	seenStepPRs := map[stepPullRequestKey]bool{}
	for index := range count {
		event := eventAt(index)
		if projectOwnEvents[event.Type] && !viewer.Open {
			if _, err := people.names(event.Project); err != nil {
				return eventReader{}, err
			}
		}
		named, err := eventSessions(event)
		if err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
		if agentFieldEvents[event.Type] {
			holders, named = append(holders, named...), nil
		}
		sessions = append(sessions, named...)
		followers, err := eventFollowersOf(event)
		if err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
		if len(followers.Sessions) != 0 && uuid.Validate(followers.AskID) == nil && !slices.Contains(askIDs, followers.AskID) {
			askIDs = append(askIDs, followers.AskID)
		}
		raw, _ := event.Payload.(json.RawMessage)
		if agents, err = appendEventAgents(agents, event, raw, named); err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
		posts = append(posts, namedPosts(raw)...)
		deciding, err := storedResultsOfState(event)
		if err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
		results = append(results, deciding...)
		mark, err := pinsOfMark(event)
		if err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
		pins = append(pins, mark.State.Dismissed...)
		if pr, ok, err := stepRecordedPullRequest(event); err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		} else if ok && !seenStepPRs[pr] {
			seenStepPRs[pr] = true
			stepPullRequests = append(stepPullRequests, pr)
		}
	}
	reader.people = people.byScope
	if len(askIDs) != 0 {
		if reader.seesEveryWriter, err = seesEveryWriter(withHeldViewer(ctx, viewer), s.deps.Store.Pool); err != nil {
			return eventReader{}, err
		}
	}
	if len(askIDs) != 0 && !reader.seesEveryWriter {
		if reader.follows, err = asks.FollowEntries(ctx, s.deps.Store.Pool, askIDs); err != nil {
			return eventReader{}, err
		}
		for _, bySession := range reader.follows {
			for session, entries := range bySession {
				for _, entry := range entries {
					if agentsOwn(entry.By, session) {
						agents = append(agents, workflowActor(entry.By))
					}
				}
			}
		}
	}
	if len(posts) > 0 {
		if reader.posts, err = readablePosts(ctx, s.deps.Store.Pool, viewer, posts); err != nil {
			return eventReader{}, err
		}
		agents = append(agents, replyWriters(posts, reader.posts)...)
	}
	if reader.agents, err = judgeAgents(ctx, s.deps.Store.Pool, viewer, agents); err != nil {
		return eventReader{}, err
	}
	if len(stepPullRequests) > 0 {
		if reader.pullRequests, err = s.visibleStepPullRequests(ctx, stepPullRequests); err != nil {
			return eventReader{}, err
		}
	}
	if len(results) > 0 {
		if reader.resultRoles, err = s.readableResultRoles(ctx, results); err != nil {
			return eventReader{}, err
		}
	}
	if len(pins) > 0 {
		if reader.pins, err = s.findablePins(ctx, pins); err != nil {
			return eventReader{}, err
		}
	}
	if reader.seesAgent, err = shownSessionsTo(ctx, s.deps.Store.Pool, viewer, holders); err != nil {
		return eventReader{}, err
	}
	if len(sessions) == 0 {
		return reader, nil
	}
	if reader.sessions, err = s.sessionsInList(ctx, sessions, viewer); err != nil {
		return eventReader{}, err
	}
	return reader, nil
}

// agentFieldEvents are the events that name an agent by its id alone, in a field that is no list of followers.
var agentFieldEvents = map[string]bool{projectControllerChanged: true, roleHoldersChangedEvent: true, model.StepRecordedEventType: true}

func appendEventAgents(agents []contracts.DispatchWorkflowActor, event model.Event, payload json.RawMessage, sessions []string) ([]contracts.DispatchWorkflowActor, error) {
	agents = append(agents, workflowActor(event.Actor), agentOfAct(event.Actor))
	for _, session := range sessions {
		agents = append(agents, contracts.DispatchWorkflowActor{Kind: "session", ID: session})
	}
	named, err := contracts.FindDispatchAgents(payload)
	return append(agents, named.Named()...), err
}

func storedResultsOfState(event model.Event) ([]string, error) {
	raw, ok := event.Payload.(json.RawMessage)
	if event.Type != model.CheckStateChangedEventType || !ok {
		return nil, nil
	}
	var fields struct {
		Results []string `json:"results"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(fields.Results, func(id string) bool { return strings.HasPrefix(id, ciResultIDPrefix) }), nil
}

func (s *server) readableResultRoles(ctx context.Context, ids []string) (map[string]string, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `select id::text, role from check_results where id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the results that decide a check's state: %w", err)
	}
	defer rows.Close()
	roles := make(map[string]string, len(ids))
	for rows.Next() {
		var id, role string
		if err := rows.Scan(&id, &role); err != nil {
			return nil, fmt.Errorf("scan a result that decides a check's state: %w", err)
		}
		roles[id] = role
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the results that decide a check's state: %w", err)
	}
	return roles, nil
}

func stepRecordedPullRequest(event model.Event) (stepPullRequestKey, bool, error) {
	if event.Type != model.StepRecordedEventType {
		return stepPullRequestKey{}, false, nil
	}
	raw, ok := event.Payload.(json.RawMessage)
	if !ok || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return stepPullRequestKey{}, false, nil
	}
	var fields struct {
		Repo        *string `json:"repo"`
		PullRequest *int    `json:"pull_request"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return stepPullRequestKey{}, false, err
	}
	if fields.Repo == nil || *fields.Repo == "" || fields.PullRequest == nil || *fields.PullRequest <= 0 {
		return stepPullRequestKey{}, false, nil
	}
	return stepPullRequestKey{repo: strings.ToLower(*fields.Repo), number: *fields.PullRequest}, true, nil
}

func (s *server) visibleStepPullRequests(ctx context.Context, wanted []stepPullRequestKey) (map[stepPullRequestKey]bool, error) {
	repos := make([]string, len(wanted))
	numbers := make([]int32, len(wanted))
	for index, pr := range wanted {
		repos[index] = pr.repo
		numbers[index] = int32(pr.number)
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select distinct lower(d.repo), d.number
		from public.delivery_pull_requests d
		join unnest($1::text[], $2::int[]) u(repo, number)
			on d.number = u.number and lower(d.repo) = u.repo
	`, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("read visible step pull requests: %w", err)
	}
	defer rows.Close()
	visible := make(map[stepPullRequestKey]bool, len(wanted))
	for rows.Next() {
		var repo string
		var number int
		if err := rows.Scan(&repo, &number); err != nil {
			return nil, fmt.Errorf("scan visible step pull request: %w", err)
		}
		visible[stepPullRequestKey{repo: repo, number: number}] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read visible step pull requests: %w", err)
	}
	return visible, nil
}

func eventSessions(event model.Event) ([]string, error) {
	switch event.Type {
	case projectControllerChanged:
		raw, _ := event.Payload.(json.RawMessage)
		var change projectControllerChange
		if err := json.Unmarshal(raw, &change); err != nil {
			return nil, err
		}
		var sessions []string
		for _, session := range [...]*string{change.Session, change.PreviousSession} {
			if session != nil {
				sessions = append(sessions, *session)
			}
		}
		return sessions, nil
	case roleHoldersChangedEvent:
		raw, _ := event.Payload.(json.RawMessage)
		var change issueRoleHoldersChange
		if err := json.Unmarshal(raw, &change); err != nil {
			return nil, err
		}
		var sessions []string
		for _, holders := range [...][]issueRoleHolderRecord{change.Holders, change.PreviousHolders} {
			for _, holder := range holders {
				if !slices.Contains(sessions, holder.Session) {
					sessions = append(sessions, holder.Session)
				}
			}
		}
		return sessions, nil
	case model.StepRecordedEventType:
		raw, _ := event.Payload.(json.RawMessage)
		var step struct {
			Session string `json:"session"`
		}
		if err := json.Unmarshal(raw, &step); err != nil {
			return nil, err
		}
		if step.Session == "" {
			return nil, nil
		}
		return []string{step.Session}, nil
	default:
		followers, err := eventFollowersOf(event)
		if err != nil {
			return nil, err
		}
		sessions := followers.Sessions
		for _, session := range [...]string{followers.SessionID, followers.SuppressedRoute} {
			if session != "" {
				sessions = append(sessions, session)
			}
		}
		return sessions, nil
	}
}

func (reader eventReader) sees(project string) bool {
	return project == "" && reader.viewer.Open || slices.Contains(reader.viewer.Sees, project)
}

func (reader eventReader) hidesActorOf(event *model.Event) bool {
	if reader.agents.hides(workflowActor(event.Actor)) {
		return true
	}
	if reader.viewer.Open || !projectOwnEvents[event.Type] {
		return false
	}
	person := deref(event.Actor.Owner)
	if event.Actor.Kind == "user" {
		person = event.Actor.ID
	}
	_, known := slices.BinarySearch(reader.people[event.Project], person)
	return person != "" && !known
}

func projectEventRelationships(event *model.Event, reader eventReader) (bool, error) {
	if reader.everyRow {
		return false, nil
	}
	changed := contracts.IsDispatchChildEvent(event.Type) && projectChildEventParent(event, reader.viewer)
	if reader.hidesActorOf(event) {
		event.Actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		changed = true
	} else if shown, changedActor := reader.agents.shown(event.Actor); changedActor {
		event.Actor, changed = shown, true
	}
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	projected, err := projectEventFields(event, payload, reader)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	if projected != nil {
		payload, changed = projected, true
	}
	if shown, blanked := blankPosts(payload, namedPosts(payload), reader.posts, reader.agents.hides); blanked {
		payload, changed = shown, true
	}
	if reader.askCounts != nil && askEventKinds[event.Type] {
		id, err := askOfEvent(*event)
		if err != nil {
			return false, err
		}
		if start, end, counted := topLevelMember(payload, model.ReferencedByCountKey); counted {
			payload = json.RawMessage(string(payload[:start]) + strconv.Itoa(reader.askCounts[id]) + string(payload[end:]))
			changed = true
		}
	}
	agents, err := contracts.FindDispatchAgents(payload)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	redacted, hidden := agents.HideAndUntitle(reader.agents.hides, reader.agents.untitled)
	event.Payload = json.RawMessage(redacted)
	return changed || hidden, nil
}

func askOfEvent(event model.Event) (string, error) {
	raw, _ := event.Payload.(json.RawMessage)
	var ask struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &ask); err != nil {
		return "", fmt.Errorf("decode the ask of event %d: %w", event.ID, err)
	}
	return ask.ID, nil
}

func projectEventFields(event *model.Event, payload json.RawMessage, reader eventReader) (json.RawMessage, error) {
	projection := contracts.ProjectableDispatchEvent(event.Type)
	controller := event.Type == projectControllerChanged
	stateChanged := event.Type == model.CheckStateChangedEventType
	if !projection.NeedsPayload() && !controller && !stateChanged && event.Type != issueMarkEvent && !followerEvents[event.Type] && !slices.Contains(model.RecordEventTypes, event.Type) && !bytes.Contains(payload, askSessionsMember) && !bytes.Contains(payload, referencesChangedPrefix) ||
		!bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	changed, err := reader.projectFollowers(event, fields)
	if err != nil {
		return nil, err
	}
	var parent string
	if json.Unmarshal(fields["in_reply_to"], &parent) == nil && parent != "" && !reader.posts[parent].reads {
		delete(fields, "reply_body")
		changed = true
	}
	if slices.Contains(model.RecordEventTypes, event.Type) {
		var issue string
		if json.Unmarshal(fields["issue"], &issue) == nil {
			if project, valid := contracts.IssueProject(issue); valid && !reader.sees(project) {
				delete(fields, "issue")
				if _, present := fields["artifact_id"]; present {
					fields["artifact_id"] = json.RawMessage("null")
				}
				if _, present := fields["session"]; present {
					fields["session"] = json.RawMessage(`""`)
				}
				changed = true
			}
		}
		if event.Type == model.StepRecordedEventType {
			var session string
			if json.Unmarshal(fields["session"], &session) == nil && session != "" && !reader.seesAgent(session) {
				fields["session"] = json.RawMessage(`""`)
				changed = true
			}
			if rawPR, present := fields["pull_request"]; present && !bytes.Equal(bytes.TrimSpace(rawPR), []byte("null")) {
				var number *int
				if err := json.Unmarshal(rawPR, &number); err != nil {
					return nil, err
				}
				if number != nil {
					var repo string
					if rawRepo, ok := fields["repo"]; ok && !bytes.Equal(bytes.TrimSpace(rawRepo), []byte("null")) {
						if err := json.Unmarshal(rawRepo, &repo); err != nil {
							return nil, err
						}
					}
					if repo == "" || !reader.pullRequests[stepPullRequestKey{repo: strings.ToLower(repo), number: *number}] {
						fields["pull_request"] = json.RawMessage("null")
						changed = true
					}
				}
			}
		}
	}
	if event.Type == issueMarkEvent {
		left, err := reader.projectPins(*event, fields)
		if err != nil {
			return nil, err
		}
		changed = changed || left
	}
	if stateChanged {
		left, err := contracts.KeepDispatchCheckResults(fields, func(_ int, id string) (string, bool) {
			if strings.HasPrefix(id, ciResultIDPrefix) {
				return ciResultRole, true
			}
			role, readable := reader.resultRoles[id]
			return role, readable
		})
		if err != nil {
			return nil, err
		}
		changed = changed || left
	}
	if controller {
		for _, field := range [...]string{"session", "previous_session"} {
			raw, present := fields[field]
			if !present {
				continue
			}
			var session *string
			if err := json.Unmarshal(raw, &session); err != nil {
				return nil, err
			}
			if session != nil && !reader.seesAgent(*session) {
				fields[field] = json.RawMessage("null")
				changed = true
			}
		}
	}
	if event.Type == roleHoldersChangedEvent {
		for _, field := range [...]string{"holders", "previous_holders"} {
			raw, present := fields[field]
			if !present {
				continue
			}
			var holders []issueRoleHolderRecord
			if err := json.Unmarshal(raw, &holders); err != nil {
				return nil, err
			}
			if seen := seenRoleHolders(holders, reader.seesAgent); len(seen) != len(holders) {
				fields[field], _ = json.Marshal(seen)
				changed = true
			}
		}
	}
	projected, err := projection.Judged(payload, fields, reader.agents.hides, reader.sees, reader.seesUnknownReplySource, reader.readsReference)
	if err != nil || projected != nil || !changed {
		return projected, err
	}
	return contracts.EncodeInStoredOrder(payload, fields)
}

func (reader eventReader) projectFollowers(event *model.Event, fields map[string]json.RawMessage) (bool, error) {
	followers, err := eventFollowersOf(*event)
	if err != nil {
		return false, err
	}
	changed := false
	if followers.SessionID != "" && !reader.sessions[followers.SessionID] {
		delete(fields, "session_id")
		changed = true
	}
	if followers.SuppressedRoute != "" && !reader.sessions[followers.SuppressedRoute] {
		delete(fields, "suppressed_route_session_id")
		changed = true
	}
	sessions := slices.DeleteFunc(slices.Clone(followers.Sessions), func(session string) bool {
		return !reader.findsFollower(event.ID, followers.AskID, session)
	})
	if len(sessions) != len(followers.Sessions) {
		fields["ask_sessions"], _ = json.Marshal(sessions)
		changed = true
	}
	return changed, nil
}

// findsFollower is whether the reader finds the session in the event's copy of who follows the ask, by the entries that
// the copy rests on (shownReasons holds the rule).
func (reader eventReader) findsFollower(event int64, ask, session string) bool {
	if !reader.sessions[session] {
		return false
	}
	return reader.seesEveryWriter || session == reader.viewer.Session || slices.ContainsFunc(asks.NamedAt(reader.follows[ask][session], event), func(entry asks.FollowEntry) bool {
		return !agentsOwn(entry.By, session) || !reader.agents.hides(workflowActor(entry.By))
	})
}

func projectChildEventParent(event *model.Event, viewer model.Viewer) bool {
	project := event.Project
	if project == "" {
		if event.IssueKey == nil {
			return false
		}
		project, _ = contracts.IssueProject(*event.IssueKey)
	}
	if slices.Contains(viewer.Sees, project) {
		return false
	}
	event.IssueKey, event.Project = nil, ""
	return true
}
