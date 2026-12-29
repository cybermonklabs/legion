package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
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
		every, err := seesEveryProject(ctx, s.deps.System.Pool, viewer)
		return err == nil && every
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
	receivers              map[string]bool
	titles                 map[string]string
	pullRequests           map[delivery.PullRequestKey]bool
	posts                  map[string]bool
	threadStarters         map[string][]string
	hides                  func(contracts.DispatchWorkflowActor) bool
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
	var listed, receivers, titled, posts, answered []string
	var agents []contracts.DispatchWorkflowActor
	pullRequests := map[delivery.PullRequestKey]bool{}
	for index := range count {
		event := eventAt(index)
		if projectOwnEvents[event.Type] && !viewer.Open {
			if _, err := people.names(event.Project); err != nil {
				return eventReader{}, err
			}
		}
		named, err := eventSessionsOf(event)
		if err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
		listed, receivers, titled = append(listed, named.listed...), append(receivers, named.receivers...), append(titled, named.titled...)
		raw, _ := event.Payload.(json.RawMessage)
		if agents, err = appendEventAgents(agents, event, raw, slices.Concat(named.listed, named.receivers)); err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
		for _, post := range namedPosts(raw) {
			posts = append(posts, post.id)
		}
		if parent := directReplyParent(event); parent != "" {
			answered = append(answered, parent)
		}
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
	if reader.hides, err = hiddenAgents(ctx, s.deps.Store.Pool, viewer, agents); err != nil {
		return eventReader{}, err
	}
	if len(pullRequests) > 0 {
		if reader.pullRequests, err = s.visiblePullRequests(ctx, pullRequests); err != nil {
			return eventReader{}, err
		}
	}
	if len(posts) > 0 {
		if reader.posts, err = s.readablePosts(ctx, viewer, posts); err != nil {
			return eventReader{}, err
		}
	}
	if len(answered) > 0 {
		if reader.threadStarters, err = s.seenThreadStarters(ctx, answered); err != nil {
			return eventReader{}, err
		}
	}
	if len(listed) > 0 {
		if reader.sessions, err = s.sessionsInList(ctx, listed, viewer); err != nil {
			return eventReader{}, err
		}
	}
	if len(receivers) > 0 {
		if reader.receivers, err = s.projectVisibleSessions(ctx, receivers, viewer); err != nil {
			return eventReader{}, err
		}
	}
	slices.Sort(titled)
	titled = slices.DeleteFunc(slices.Compact(titled), func(session string) bool { return !reader.receivers[session] })
	if len(titled) > 0 {
		if reader.titles, err = s.visibleSessionTitles(ctx, titled); err != nil {
			return eventReader{}, fmt.Errorf("read the titles of the events' sessions: %w", err)
		}
	}
	return reader, nil
}

// directReplyParent is the message that a direct message's event answers, where the event names the people of the thread:
// whoever wrote the thread's first message.
func directReplyParent(event model.Event) string {
	raw, _ := event.Payload.(json.RawMessage)
	if event.IssueKey != nil || !strings.HasPrefix(event.Type, "message.") || !bytes.Contains(raw, []byte(`"thread_logins"`)) {
		return ""
	}
	var reply struct {
		InReplyTo string `json:"in_reply_to"`
	}
	if json.Unmarshal(raw, &reply) != nil {
		return ""
	}
	return reply.InReplyTo
}

const seenThreadStartersStatement = `
	with recursive thread (answered, id, in_reply_to, author, above) as (
		select m.id, m.id, m.in_reply_to, m.author, 0 from messages m where m.id = any($1::uuid[])
		union all
		select thread.answered, m.id, m.in_reply_to, m.author, thread.above + 1
		from thread join messages m on m.id = thread.in_reply_to
	)
	select distinct on (answered) answered::text, coalesce(author->>'kind', ''), coalesce(author->>'id', '')
	from thread order by answered, above desc`

// seenThreadStarters reads who started the thread of each of the messages, as the reader whom the row policies of ctx hold
// sees it: a hidden message ends the thread below it. A message that the reader does not see has no entry.
func (s *server) seenThreadStarters(ctx context.Context, messages []string) (map[string][]string, error) {
	slices.Sort(messages)
	rows, err := s.deps.Store.Pool.Query(ctx, seenThreadStartersStatement, slices.Compact(messages))
	if err != nil {
		return nil, fmt.Errorf("read who started the threads that events answer: %w", err)
	}
	type starter struct{ Answered, Kind, ID string }
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[starter])
	if err != nil {
		return nil, fmt.Errorf("read who started the threads that events answer: %w", err)
	}
	starters := make(map[string][]string, len(read))
	for _, first := range read {
		starters[first.Answered] = starterLogins(first.Kind, first.ID)
	}
	return starters, nil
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

// eventPullRequests are the pull requests that the event's payload names by number, where its projection asks
// eventReader.pullRequests whether the reader sees them.
func eventPullRequests(event model.Event) ([]delivery.PullRequestKey, error) {
	if event.Type != model.CheckStateChangedEventType && event.Type != model.StepRecordedEventType {
		return nil, nil
	}
	raw, _ := event.Payload.(json.RawMessage)
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return nil, nil
	}
	var named struct {
		Repo         string `json:"repo"`
		PullRequest  int    `json:"pull_request"`
		PullRequests []int  `json:"pull_requests"`
	}
	if err := json.Unmarshal(raw, &named); err != nil {
		return nil, err
	}
	numbers := named.PullRequests
	if event.Type == model.StepRecordedEventType {
		numbers = []int{named.PullRequest}
	}
	repo := strings.ToLower(named.Repo)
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

// eventSessions are the sessions that an event's payload names by id alone or as the holder of a claim. listed are judged
// as a list of agents is, which leaves out one that Dispatch has no record of. A read of a post names such a receiver, and
// so does the event. titled are the receivers whose title the payload tells too.
type eventSessions struct{ listed, receivers, titled []string }

func eventSessionsOf(event model.Event) (eventSessions, error) {
	switch event.Type {
	case projectControllerChanged:
		raw, _ := event.Payload.(json.RawMessage)
		var change projectControllerChange
		if err := json.Unmarshal(raw, &change); err != nil {
			return eventSessions{}, err
		}
		var sessions []string
		for _, session := range [...]*string{change.Session, change.PreviousSession} {
			if session != nil {
				sessions = append(sessions, *session)
			}
		}
		return eventSessions{listed: sessions}, nil
	case roleHoldersChangedEvent:
		raw, _ := event.Payload.(json.RawMessage)
		var change issueRoleHoldersChange
		if err := json.Unmarshal(raw, &change); err != nil {
			return eventSessions{}, err
		}
		var sessions []string
		for _, holders := range [...][]issueRoleHolderRecord{change.Holders, change.PreviousHolders} {
			for _, holder := range holders {
				if !slices.Contains(sessions, holder.Session) {
					sessions = append(sessions, holder.Session)
				}
			}
		}
		return eventSessions{listed: sessions}, nil
	case model.StepRecordedEventType:
		raw, _ := event.Payload.(json.RawMessage)
		var step struct {
			Session string `json:"session"`
		}
		if err := json.Unmarshal(raw, &step); err != nil {
			return eventSessions{}, err
		}
		if step.Session == "" {
			return eventSessions{}, nil
		}
		return eventSessions{listed: []string{step.Session}}, nil
	default:
		followers, err := eventFollowersOf(event)
		if err != nil {
			return eventSessions{}, err
		}
		named := eventSessions{listed: followers.Sessions}
		for _, session := range [...]string{followers.SessionID, followers.SuppressedRoute} {
			if session != "" {
				named.listed = append(named.listed, session)
			}
		}
		raw, _ := event.Payload.(json.RawMessage)
		recipients, err := eventRecipientsOf(event.Type, raw)
		if err != nil {
			return eventSessions{}, err
		}
		files, err := changedFilesOfAgents(raw)
		if err != nil {
			return eventSessions{}, err
		}
		for _, file := range files {
			named.listed = append(named.listed, file.id)
		}
		named.receivers, named.titled = recipients.sessions(), recipients.titled()
		if event.Type == messageAccepted && event.Actor.Kind == "session" {
			named.receivers = append(named.receivers, event.Actor.ID)
		}
		for _, holder := range eventClaimHolders(event.Type, raw) {
			named.receivers = append(named.receivers, holder.Session)
		}
		return named, nil
	}
}

func eventClaimHolders(kind string, payload []byte) []contracts.DispatchClaimHolder {
	if !contracts.IsDispatchIssueEvent(kind) {
		return nil
	}
	return contracts.DispatchClaimHolders(payload)
}

// titleOf is the title that the reader gets of a session, where an event recorded one.
func (reader eventReader) titleOf(session, recorded string) string {
	if !reader.receivers[session] {
		return ""
	}
	return titleFrom(reader.titles, session, recorded)
}

func (reader eventReader) sees(project string) bool {
	return project == "" && reader.viewer.Open || slices.Contains(reader.viewer.Sees, project)
}

func (reader eventReader) hidesActorOf(event *model.Event) bool {
	if reader.hides(workflowActor(event.Actor)) {
		return true
	}
	// Who accepts a message is the session that got it, so its name leaves with session_id.
	if event.Type == messageAccepted && event.Actor.Kind == "session" && !reader.receivers[event.Actor.ID] {
		return true
	}
	// So does the holder of a claim that writes the event, or its name would stand beside the hidden claim.
	if payload, _ := event.Payload.(json.RawMessage); event.Actor.Kind == "session" && !reader.receivers[event.Actor.ID] &&
		slices.ContainsFunc(eventClaimHolders(event.Type, payload), func(holder contracts.DispatchClaimHolder) bool {
			return holder.Session == event.Actor.ID
		}) {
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
	} else if shown, hidden := withoutHiddenAct(event.Actor, reader.hides); hidden {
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
	agents, err := contracts.FindDispatchAgents(payload)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	redacted, hidden := agents.Hide(reader.hides)
	unclaimed, holderHidden := contracts.HideDispatchClaimHolders(redacted, eventClaimHolders(event.Type, redacted),
		func(session string) bool { return !reader.receivers[session] })
	event.Payload = json.RawMessage(unclaimed)
	return changed || hidden || holderHidden, nil
}

func projectEventFields(event *model.Event, payload json.RawMessage, reader eventReader) (json.RawMessage, error) {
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
	if parent := directReplyParent(*event); parent != "" {
		starters, seen := reader.threadStarters[parent]
		if !seen {
			var author struct{ Kind, ID string }
			_ = json.Unmarshal(fields["author"], &author)
			starters = starterLogins(author.Kind, author.ID)
		}
		if logins, err := json.Marshal(starters); err == nil && !bytes.Equal(logins, bytes.TrimSpace(fields["thread_logins"])) {
			fields["thread_logins"], changed = logins, true
		}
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
	recipients, err := eventRecipientsOf(event.Type, payload)
	if err != nil {
		return nil, err
	}
	hidden, err := recipients.hideIn(fields, reader)
	if err != nil {
		return nil, err
	}
	changed = changed || hidden
	blanked, err := reader.hideChangedFiles(event, fields)
	if err != nil {
		return nil, err
	}
	changed = changed || blanked
	projected, err := projection.Judged(payload, fields, reader.hides, reader.sees, reader.seesUnknownReplySource, reader.readsReference)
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
