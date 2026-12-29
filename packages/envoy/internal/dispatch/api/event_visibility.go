package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func projectionViewer(ctx context.Context) model.Viewer {
	return viewerFrom(ctx)
}

func hiddenApprovalFollower(sessionID string, by model.Actor, hides func(model.Actor) bool) bool {
	return by.Kind == "session" && by.ID == sessionID && hides(by)
}

func (s *server) projectAskThreads(ctx context.Context, viewer model.Viewer, threaded []model.Ask, threads []*askThread) error {
	if access.SeesEveryRow(viewer) {
		return nil
	}
	lists := make([]askFollowerList, len(threads))
	for index, thread := range threads {
		lists[index] = askFollowerList{ask: threaded[index], followers: &thread.Followers}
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

const eventPullRequestReadStatement = `
	select p.repo, p.number
	from public.pull_request_items_admission($1::text[], $2::integer[]) as p
	where p.admitted
	  and (exists (select from public.pull_request_heads h where lower(h.repo) = p.repo and h.number = p.number)
	    or exists (select from public.delivery_pull_requests d where lower(d.repo) = p.repo and d.number = p.number))`

type eventReader struct {
	everyRow               bool
	viewer                 model.Viewer
	seesUnknownReplySource func() bool
	readsReference         func(kind, id string) bool
	people                 map[string][]string
	sessions               map[string]bool
	pullRequests           map[delivery.PullRequestKey]bool
	posts                  map[string]bool
	resultRoles            map[string]string
	agents                 agentJudge
	askCounts              map[string]int
}

func (s *server) newEventReader(ctx context.Context, viewer model.Viewer, count int, eventAt func(int) model.Event) (eventReader, error) {
	if access.SeesEveryRow(viewer) {
		return eventReader{everyRow: true, viewer: viewer}, nil
	}
	readsReference, err := s.eventReferenceReader(ctx, viewer, count, eventAt)
	if err != nil {
		return eventReader{}, fmt.Errorf("read the references of the events: %w", err)
	}
	reader := eventReader{
		viewer: viewer, seesUnknownReplySource: s.eventSeesUnknownReplySource(ctx, viewer), readsReference: readsReference,
	}
	ctx = store.WithViewer(asof.WithoutCut(ctx), storeViewerOf(viewer))
	people := namedPeopleFilter{ctx: ctx, q: s.deps.Store.Pool, viewer: viewer}
	var sessions, posts, results []string
	var agents []contracts.DispatchWorkflowActor
	pullRequests := map[delivery.PullRequestKey]bool{}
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
		sessions = append(sessions, named...)
		raw, _ := event.Payload.(json.RawMessage)
		if agents, err = appendEventAgents(agents, event, raw, named); err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
		for _, post := range namedPosts(raw) {
			posts = append(posts, post.id)
		}
		deciding, err := storedResultsOfState(event)
		if err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
		results = append(results, deciding...)
		pulls, err := eventPullRequests(event)
		if err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
		for _, pull := range pulls {
			if pull.Repo != "" && pull.Number > 0 && pull.Number <= math.MaxInt32 {
				pullRequests[pull] = true
			}
		}
	}
	reader.people = people.byScope
	if reader.agents, err = judgeAgents(ctx, s.deps.Store.Pool, viewer, agents); err != nil {
		return eventReader{}, err
	}
	if len(pullRequests) > 0 {
		if reader.pullRequests, err = s.visiblePullRequests(ctx, pullRequests); err != nil {
			return eventReader{}, err
		}
	}
	if len(results) > 0 {
		if reader.resultRoles, err = s.readableResultRoles(ctx, results); err != nil {
			return eventReader{}, err
		}
	}
	if len(posts) > 0 {
		if reader.posts, err = s.readablePosts(ctx, viewer, posts); err != nil {
			return eventReader{}, err
		}
	}
	if len(sessions) == 0 {
		return reader, nil
	}
	if reader.sessions, err = s.sessionsInList(ctx, sessions, viewer); err != nil {
		return eventReader{}, err
	}
	return reader, nil
}

func appendEventAgents(agents []contracts.DispatchWorkflowActor, event model.Event, payload json.RawMessage, sessions []string) ([]contracts.DispatchWorkflowActor, error) {
	agents = append(agents, workflowActor(event.Actor), agentOfAct(event.Actor))
	for _, session := range sessions {
		agents = append(agents, contracts.DispatchWorkflowActor{Kind: "session", ID: session})
	}
	for _, follower := range event.ApprovalFollowers {
		agents = append(agents, workflowActor(follower))
	}
	named, err := contracts.FindDispatchAgents(payload)
	return append(agents, named.Named()...), err
}

func storedResultsOfState(event model.Event) ([]string, error) {
	raw, ok := event.Payload.(json.RawMessage)
	if event.Type != model.CheckStateChangedEventType || !ok || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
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

// eventPayloadFor returns the payload of event as receiver reads it, and whether that differs from the stored one. It
// reads what the payload names as receiver, whoever ctx belongs to, and answers an error where it cannot decide. It
// does not say whether receiver may read the event at all.
func (s *server) eventPayloadFor(ctx context.Context, receiver model.Viewer, event model.Event) (json.RawMessage, bool, error) {
	stored, ok := event.Payload.(json.RawMessage)
	if !ok {
		return nil, false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	ctx = store.WithViewer(ctx, storeViewerOf(receiver))
	reader, err := s.newEventReader(ctx, receiver, 1, func(int) model.Event { return event })
	if err != nil {
		return nil, false, err
	}
	if _, err := projectEventRelationships(&event, reader); err != nil {
		return nil, false, err
	}
	projected, _ := event.Payload.(json.RawMessage)
	return projected, !bytes.Equal(projected, stored), nil
}

// pullRequestEvents are about one pull request, and their whole payload describes it.
var pullRequestEvents = []string{"pull_request.finalized", "workflow.task.github_readiness.changed"}

// eventPullRequests are the pull requests that the event's payload names by number, where its projection asks
// eventReader.pullRequests whether the reader sees them.
func eventPullRequests(event model.Event) ([]delivery.PullRequestKey, error) {
	aboutOne := slices.Contains(pullRequestEvents, event.Type)
	if event.Type != model.CheckStateChangedEventType && event.Type != model.StepRecordedEventType && !aboutOne {
		return nil, nil
	}
	raw, _ := event.Payload.(json.RawMessage)
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return nil, nil
	}
	var named struct {
		Repo         string `json:"repo"`
		Repository   string `json:"repository"`
		Number       int    `json:"number"`
		PullRequest  int    `json:"pull_request"`
		PullRequests []int  `json:"pull_requests"`
	}
	if err := json.Unmarshal(raw, &named); err != nil {
		return nil, err
	}
	repo, numbers := named.Repo, named.PullRequests
	switch {
	case event.Type == model.StepRecordedEventType:
		numbers = []int{named.PullRequest}
	case aboutOne:
		repo, numbers = named.Repository, []int{named.Number}
	}
	repo = strings.ToLower(repo)
	pulls := make([]delivery.PullRequestKey, len(numbers))
	for index, number := range numbers {
		pulls[index] = delivery.PullRequestKey{Repo: repo, Number: number}
	}
	return pulls, nil
}

func (s *server) visiblePullRequests(ctx context.Context, named map[delivery.PullRequestKey]bool) (map[delivery.PullRequestKey]bool, error) {
	repos, numbers := make([]string, 0, len(named)), make([]int, 0, len(named))
	for pull := range named {
		repos, numbers = append(repos, pull.Repo), append(numbers, pull.Number)
	}
	rows, err := s.deps.Store.Pool.Query(ctx, eventPullRequestReadStatement, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the pull requests events name: %w", err)
	}
	admitted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[delivery.PullRequestKey])
	if err != nil {
		return nil, fmt.Errorf("read the pull requests events name: %w", err)
	}
	visible := make(map[delivery.PullRequestKey]bool, len(admitted))
	for _, pull := range admitted {
		visible[pull] = true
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
		raw, _ := event.Payload.(json.RawMessage)
		files, err := changedFilesOfAgents(raw)
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			sessions = append(sessions, file.id)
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
	if shown, blanked := blankPosts(payload, namedPosts(payload), reader.posts); blanked {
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
	if slices.Contains(pullRequestEvents, event.Type) {
		pulls, err := eventPullRequests(*event)
		if err != nil || len(pulls) == 1 && reader.pullRequests[pulls[0]] {
			return nil, err
		}
		// The event itself stays: it tells the daemon of the issue's project to read the workflow again.
		return json.RawMessage(`{}`), nil
	}
	projection := contracts.ProjectableDispatchEvent(event.Type)
	controller := event.Type == projectControllerChanged
	checkState := event.Type == model.CheckStateChangedEventType
	if !projection.NeedsPayload() && !controller && !checkState && !followerEvents[event.Type] && !slices.Contains(model.RecordEventTypes, event.Type) && !bytes.Contains(payload, askSessionsMember) && !bytes.Contains(payload, referencesChangedPrefix) ||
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
	if json.Unmarshal(fields["in_reply_to"], &parent) == nil && parent != "" && !reader.posts[parent] {
		delete(fields, "reply_body")
		changed = true
	}
	if !reader.viewer.Open && contracts.IsDispatchIssueEvent(event.Type) {
		for field, none := range unreadPriorities {
			if raw, present := fields[field]; present && string(raw) != none {
				fields[field], changed = json.RawMessage(none), true
			}
		}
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
			if json.Unmarshal(fields["session"], &session) == nil && session != "" && !reader.sessions[session] {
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
					if repo == "" || !reader.pullRequests[delivery.PullRequestKey{Repo: strings.ToLower(repo), Number: *number}] {
						fields["pull_request"] = json.RawMessage("null")
						changed = true
					}
				}
			}
		}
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
			if session != nil && !reader.sessions[*session] {
				fields[field] = json.RawMessage("null")
				changed = true
			}
		}
	}
	if checkState {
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
		pulls, err := eventPullRequests(*event)
		if err != nil {
			return nil, err
		}
		visible := make([]int, 0, len(pulls))
		for _, pull := range pulls {
			if reader.pullRequests[pull] {
				visible = append(visible, pull.Number)
			}
		}
		if len(visible) != len(pulls) {
			fields["pull_requests"], _ = json.Marshal(visible)
			changed = true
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
			if seen := seenRoleHolders(holders, reader.sessions); len(seen) != len(holders) {
				fields[field], _ = json.Marshal(seen)
				changed = true
			}
		}
	}
	blanked, err := reader.hideChangedFiles(event, fields)
	if err != nil {
		return nil, err
	}
	changed = changed || blanked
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
		return !reader.sessions[session]
	})
	if len(sessions) != len(followers.Sessions) {
		fields["ask_sessions"], _ = json.Marshal(sessions)
		changed = true
	}
	if len(event.ApprovalFollowers) != 0 {
		fields["approval_followers"], _ = json.Marshal(event.ApprovalFollowers)
	}
	return changed, nil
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
