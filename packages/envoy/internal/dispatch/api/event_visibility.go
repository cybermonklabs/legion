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
	acting                 map[string]bool
	pullRequests           map[delivery.PullRequestKey]bool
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
	ctx = store.WithViewer(asof.WithoutCut(ctx), storeViewerOf(viewer))
	people := namedPeopleFilter{ctx: ctx, q: s.deps.Store.Pool, viewer: viewer}
	var sessions, acting, posts []string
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
		acting = append(acting, eventActingAgents(event)...)
		raw, _ := event.Payload.(json.RawMessage)
		for _, post := range namedPosts(raw) {
			posts = append(posts, post.id)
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
	if reader.acting, err = s.projectVisibleSessions(ctx, acting, viewer); err != nil {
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
		event.Actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		changed = true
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
	if shown, hidden := reader.hideActs(event, payload); hidden {
		payload, changed = shown, true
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
