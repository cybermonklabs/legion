package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func projectionViewer(ctx context.Context) model.Viewer {
	if viewer, held := viewerFrom(ctx); held {
		return viewer
	}
	return *model.ServerViewer
}

func approvalAskSource(ask model.Ask) string {
	if ask.IssueKey != nil {
		project, _ := contracts.IssueProject(*ask.IssueKey)
		return project
	}
	if ask.ApprovalArtifact != nil {
		return ask.ApprovalArtifact.Project
	}
	return ""
}

func visibleApprovalAsk(ctx context.Context, ask model.Ask) model.Ask {
	if ask.Kind != "approval" || !viewerHidesRows(ctx) {
		return ask
	}
	source := approvalAskSource(ask)
	ask.Author = visibleArtifactActor(ctx, source, ask.Author)
	if ask.Approval != nil && ask.Approval.Approved != nil {
		approved := *ask.Approval.Approved
		if by := visibleArtifactActor(ctx, source, approved.By); by != approved.By {
			approval := *ask.Approval
			approved.By = by
			approval.Approved = &approved
			ask.Approval = &approval
		}
	}
	if ask.Resolution != nil {
		if actor := visibleArtifactActor(ctx, source, ask.Resolution.Actor); actor != ask.Resolution.Actor {
			resolution := *ask.Resolution
			resolution.Actor = actor
			ask.Resolution = &resolution
		}
	}
	return ask
}

func hiddenApprovalFollower(follower model.AskFollower, source string, sees func(string) bool) bool {
	return follower.FollowedBy.Kind == "session" && follower.FollowedBy.ID == follower.SessionID &&
		hidesDispatchActor(follower.FollowedBy, source, sees)
}

func (s *server) projectAskThreads(ctx context.Context, viewer model.Viewer, threaded []model.Ask, threads []*askThread) error {
	if viewerSeesEveryRow(viewer) {
		return nil
	}
	projection := withHeldViewer(ctx, viewer)
	lists := make([]askFollowerList, len(threads))
	for index, thread := range threads {
		ask := threaded[index]
		lists[index] = askFollowerList{ask: ask, followers: &thread.Followers}
		if ask.Kind != "approval" {
			continue
		}
		source := approvalAskSource(ask)
		for i := range thread.Edits {
			thread.Edits[i].EditedBy = visibleArtifactActor(projection, source, thread.Edits[i].EditedBy)
		}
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

<<<<<<< 05a4f6ee
var projectOwnEvents = map[string]bool{
	"project.created":        true,
	"project.updated":        true,
	"project.access_changed": true,
	projectControllerChanged: true,
}

var referencesChangedMember = []byte(`"references_changed"`)

type eventReader struct {
	everyRow               bool
	viewer                 model.Viewer
	seesUnknownReplySource func() bool
	readsReference         func(kind, id string) bool
	people                 map[string][]string
	sessions               map[string]bool
}

func (s *server) newEventReader(ctx context.Context, viewer model.Viewer, count int, eventAt func(int) model.Event) (eventReader, error) {
	if viewerSeesEveryRow(viewer) {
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
	var sessions []string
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
	}
	reader.people = people.byScope
	if len(sessions) > 0 {
		if reader.sessions, err = s.projectVisibleSessions(ctx, sessions, viewer); err != nil {
			return eventReader{}, err
		}
	}
	return reader, nil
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
	default:
		return nil, nil
	}
}

func (reader eventReader) sees(project string) bool {
	return project == "" && reader.viewer.Open || slices.Contains(reader.viewer.Sees, project)
}

func (reader eventReader) hidesActorOf(event *model.Event) bool {
	if hidesDispatchActor(event.Actor, event.Project, reader.sees) {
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
||||||| d853902591c6066fe414bd7f2036c97f2a665487
func projectEventRelationships(event *model.Event, viewer model.Viewer, seesUnknownReplySource func() bool) (bool, error) {
	record := slices.Contains(model.RecordEventTypes, event.Type)
	sees := func(project string) bool { return slices.Contains(viewer.Sees, project) }
	actorHidden := contracts.DispatchWorkflowActorScoped(event.Type) && hidesDispatchActor(event.Actor, event.Project, sees)
	if actorHidden {
=======
// projectOwnEvents are the kinds of a project's own events. No item carries them, so nothing else
// tells a limited member who their actor is.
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
	referencesChangedMember = []byte(`"references_changed"`)
	askSessionsMember       = []byte(`"ask_sessions"`)
	suppressedRouteMember   = []byte(`"suppressed_route_session_id"`)
)

// eventFollowers are the followers that an event's payload names, and the session that a comment's route reached, which
// the payload keeps for the outbox.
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

type stepPullRequestKey struct {
	repo   string
	number int
}

// eventReader holds every fact about its reader that projectEventRelationships asks for, read once
// for a batch of events. A fact that is absent hides what it would have shown.
type eventReader struct {
	everyRow               bool
	viewer                 model.Viewer
	seesUnknownReplySource func() bool
	readsReference         func(kind, id string) bool
	people                 map[string][]string
	sessions               map[string]bool
	pullRequests           map[stepPullRequestKey]bool
	posts                  map[string]bool
}

func (s *server) newEventReader(ctx context.Context, viewer model.Viewer, count int, eventAt func(int) model.Event) (eventReader, error) {
	if viewerSeesEveryRow(viewer) {
		return eventReader{everyRow: true, viewer: viewer}, nil
	}
	readsReference, err := s.eventReferenceReader(ctx, viewer, count, eventAt)
	if err != nil {
		return eventReader{}, fmt.Errorf("read the references of the events: %w", err)
	}
	reader := eventReader{
		viewer: viewer, seesUnknownReplySource: s.eventSeesUnknownReplySource(ctx, viewer), readsReference: readsReference,
	}
	ctx = store.WithViewer(asof.WithoutCut(ctx), store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
	people := namedPeopleFilter{ctx: ctx, q: s.deps.Store.Pool, viewer: viewer}
	var sessions, posts []string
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
		sessions = append(sessions, named...)
		raw, _ := event.Payload.(json.RawMessage)
		for _, post := range namedPosts(raw) {
			posts = append(posts, post.id)
		}
		if pr, ok, err := stepRecordedPullRequest(event); err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		} else if ok && !seenStepPRs[pr] {
			seenStepPRs[pr] = true
			stepPullRequests = append(stepPullRequests, pr)
		}
	}
	reader.people = people.byScope
	if len(stepPullRequests) > 0 {
		if reader.pullRequests, err = s.visibleStepPullRequests(ctx, stepPullRequests); err != nil {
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

// eventSessions are the sessions that the event's payload names by id alone, where its projection
// asks eventReader.sessions whether the reader sees them.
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
	if hidesDispatchActor(event.Actor, event.Project, reader.sees) {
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
	// An actor of the event's own project stays visible. The hidden parent of a child event leaves
	// the event first, or its project would keep that project's actors visible here.
	changed := contracts.IsDispatchChildEvent(event.Type) && projectChildEventParent(event, reader.viewer)
	if reader.hidesActorOf(event) {
>>>>>>> origin/legion/i19-e812
		event.Actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		changed = true
	}
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
<<<<<<< 05a4f6ee
	projected, err := projectEventFields(event, payload, reader)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	if projected != nil {
		payload, changed = projected, true
	}
	redacted, hidden, err := contracts.RedactDispatchActors(payload, event.Project, reader.sees)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	event.Payload = json.RawMessage(redacted)
	return changed || hidden, nil
}

func projectEventFields(event *model.Event, payload json.RawMessage, reader eventReader) (json.RawMessage, error) {
	projection := contracts.ProjectableDispatchEvent(event.Type)
	controller := event.Type == projectControllerChanged
	if !projection.Needed() && !controller && !bytes.Contains(payload, referencesChangedMember) ||
		!bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return nil, nil
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	if !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return actorHidden, nil
=======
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
	redacted, hidden, err := contracts.RedactDispatchActors(payload, event.Project, reader.sees)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	event.Payload = json.RawMessage(redacted)
	return changed || hidden, nil
}

// projectEventFields returns a replacement only when a field of the payload names what the reader
// may not see.
func projectEventFields(event *model.Event, payload json.RawMessage, reader eventReader) (json.RawMessage, error) {
	projection := contracts.ProjectableDispatchEvent(event.Type)
	controller := event.Type == projectControllerChanged
	if !projection.NeedsPayload() && !controller && !followerEvents[event.Type] && !slices.Contains(model.RecordEventTypes, event.Type) && !bytes.Contains(payload, askSessionsMember) && !bytes.Contains(payload, referencesChangedMember) ||
		!bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return nil, nil
>>>>>>> origin/legion/i19-e812
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	changed, err := reader.projectFollowers(event, fields)
	if err != nil {
		return nil, err
	}
<<<<<<< 05a4f6ee
	changed := false
	if slices.Contains(model.RecordEventTypes, event.Type) {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	if !actorHidden && projection.ActorScoped(fields) && hidesDispatchActor(event.Actor, event.Project, sees) {
		event.Actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		actorHidden = true
	}
	changed := false
	if record {
=======
	// reply_body holds the first words of the message that in_reply_to names.
	var parent string
	if json.Unmarshal(fields["in_reply_to"], &parent) == nil && parent != "" && !reader.posts[parent] {
		delete(fields, "reply_body")
		changed = true
	}
	if slices.Contains(model.RecordEventTypes, event.Type) {
>>>>>>> origin/legion/i19-e812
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
					if repo == "" || !reader.pullRequests[stepPullRequestKey{repo: strings.ToLower(repo), number: *number}] {
						fields["pull_request"] = json.RawMessage("null")
						changed = true
					}
				}
			}
		}
	}
<<<<<<< 05a4f6ee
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
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	projected, err := projection.Apply(fields, event.Project, sees, seesUnknownReplySource)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	if projected == nil {
		if !changed {
			return actorHidden, nil
		}
		projected, err = json.Marshal(fields)
		if err != nil {
			return false, fmt.Errorf("project event %d: %w", event.ID, err)
		}
=======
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
	projected, err := projection.Apply(payload, fields, event.Project, reader.sees, reader.seesUnknownReplySource, reader.readsReference)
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
>>>>>>> origin/legion/i19-e812
	}
<<<<<<< 05a4f6ee
	projected, err := projection.Apply(fields, event.Project, reader.sees, reader.seesUnknownReplySource, reader.readsReference)
	if err != nil || projected != nil || !changed {
		return projected, err
	}
	return json.Marshal(fields)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	event.Payload = projected
	return true, nil
=======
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
>>>>>>> origin/legion/i19-e812
}

func hidesDispatchActor(actor model.Actor, source string, sees func(string) bool) bool {
	attribution := contracts.DispatchWorkflowActor{Kind: actor.Kind, ID: actor.ID}
	if actor.Project != nil {
		attribution.Project = *actor.Project
	}
	if actor.Act != nil {
		attribution.ActingSession = actor.Act.Session
	}
	return attribution.HiddenFrom(source, sees)
}

func visibleArtifactActor(ctx context.Context, source string, actor model.Actor) model.Actor {
	if viewerHidesRows(ctx) && hidesDispatchActor(actor, source, referenceSeen(ctx)) {
		return model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	}
	return actor
}

func visibleVersionAuthors(ctx context.Context, source string, authors []model.Actor) []model.Actor {
	if !viewerHidesRows(ctx) {
		return authors
	}
	sees := referenceSeen(ctx)
	hidden := func(actor model.Actor) bool { return hidesDispatchActor(actor, source, sees) }
	if !slices.ContainsFunc(authors, hidden) {
		return authors
	}
	return slices.DeleteFunc(slices.Clone(authors), hidden)
}

func visibleArtifactAttribution(ctx context.Context, artifact model.Artifact) model.Artifact {
	if !viewerHidesRows(ctx) {
		return artifact
	}
	artifact.CreatedBy = visibleArtifactActor(ctx, artifact.Project, artifact.CreatedBy)
	if artifact.DeletedBy != nil {
		if deletedBy := visibleArtifactActor(ctx, artifact.Project, *artifact.DeletedBy); deletedBy != *artifact.DeletedBy {
			artifact.DeletedBy = &deletedBy
		}
	}
	artifact.Approval = visibleArtifactApproval(ctx, artifact.Project, artifact.Approval)
	var copied bool
	for i, version := range artifact.Versions {
		authors := visibleVersionAuthors(ctx, artifact.Project, version.Authors)
		if len(authors) == len(version.Authors) {
			continue
		}
		if !copied {
			artifact.Versions = slices.Clone(artifact.Versions)
			copied = true
		}
		artifact.Versions[i].Authors = authors
	}
	return artifact
}

func visibleArtifactApproval(ctx context.Context, source string, stored *model.ArtifactApproval) *model.ArtifactApproval {
	if stored == nil || !viewerHidesRows(ctx) {
		return stored
	}
	approval := *stored
	changed := false
	if approval.By != nil {
		if by := visibleArtifactActor(ctx, source, *approval.By); by != *approval.By {
			approval.By = &by
			changed = true
		}
	}
	if approval.RequestedBy != nil {
		if by := visibleArtifactActor(ctx, source, *approval.RequestedBy); by != *approval.RequestedBy {
			approval.RequestedBy = &by
			changed = true
		}
	}
	if !changed {
		return stored
	}
	return &approval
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
