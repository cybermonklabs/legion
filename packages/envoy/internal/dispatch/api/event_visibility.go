package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

func visibleApprovalFollowers(ctx context.Context, ask model.Ask, followers []model.AskFollower) []model.AskFollower {
	if ask.Kind != "approval" || !viewerHidesRows(ctx) {
		return followers
	}
	source, sees := approvalAskSource(ask), referenceSeen(ctx)
	hidden := func(follower model.AskFollower) bool {
		return hiddenApprovalFollower(follower, source, sees)
	}
	if !slices.ContainsFunc(followers, hidden) {
		return followers
	}
	return slices.DeleteFunc(slices.Clone(followers), hidden)
}

func hiddenApprovalFollower(follower model.AskFollower, source string, sees func(string) bool) bool {
	return follower.FollowedBy.Kind == "session" && follower.FollowedBy.ID == follower.SessionID &&
		hidesDispatchActor(follower.FollowedBy, source, sees)
}

func projectApprovalThread(ctx context.Context, ask model.Ask, thread *askThread) {
	thread.Followers = visibleApprovalFollowers(ctx, ask, thread.Followers)
	if ask.Kind != "approval" || !viewerHidesRows(ctx) {
		return
	}
	source := approvalAskSource(ask)
	for i := range thread.Edits {
		thread.Edits[i].EditedBy = visibleArtifactActor(ctx, source, thread.Edits[i].EditedBy)
	}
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

// projectOwnEvents are the kinds of a project's own events. No item carries them, so nothing else
// tells a limited member who their actor is.
var projectOwnEvents = map[string]bool{
	"project.created":        true,
	"project.updated":        true,
	"project.access_changed": true,
	projectControllerChanged: true,
}

var referencesChangedMember = []byte(`"references_changed"`)

// eventReader holds every fact about its reader that projectEventRelationships asks for, read once
// for a batch of events. A fact that is absent hides what it would have shown.
type eventReader struct {
	everyRow               bool
	viewer                 model.Viewer
	seesUnknownReplySource func() bool
	readsReference         func(kind, id string) bool
	people                 map[string][]string
	sessions               map[string]bool
	titles                 map[string]string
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
	var sessions, titled []string
	for index := range count {
		event := eventAt(index)
		if projectOwnEvents[event.Type] && !viewer.Open {
			if _, err := people.names(event.Project); err != nil {
				return eventReader{}, err
			}
		}
		ofEvent, titledByEvent, err := eventSessions(event)
		if err != nil {
			return eventReader{}, fmt.Errorf("decode event %d: %w", event.ID, err)
		}
		sessions, titled = append(sessions, ofEvent...), append(titled, titledByEvent...)
	}
	reader.people = people.byScope
	if len(sessions) > 0 {
		if reader.sessions, err = s.projectVisibleSessions(ctx, sessions, viewer); err != nil {
			return eventReader{}, err
		}
	}
	slices.Sort(titled)
	titled = slices.DeleteFunc(slices.Compact(titled), func(session string) bool { return !reader.sessions[session] })
	if len(titled) > 0 {
		if reader.titles, err = s.visibleSessionTitles(ctx, s.deps.Store.Pool, titled); err != nil {
			return eventReader{}, fmt.Errorf("read the titles of the events' sessions: %w", err)
		}
	}
	return reader, nil
}

// eventSessions are the sessions that the event's payload names by id alone or as the holder of a claim, where its
// projection asks eventReader.sessions whether the reader sees them, and those of them that it also titles.
func eventSessions(event model.Event) (sessions, titled []string, err error) {
	switch event.Type {
	case projectControllerChanged:
		raw, _ := event.Payload.(json.RawMessage)
		var change projectControllerChange
		if err := json.Unmarshal(raw, &change); err != nil {
			return nil, nil, err
		}
		for _, session := range [...]*string{change.Session, change.PreviousSession} {
			if session != nil {
				sessions = append(sessions, *session)
			}
		}
		return sessions, nil, nil
	default:
		raw, _ := event.Payload.(json.RawMessage)
		recipients, err := eventRecipientsOf(event.Type, raw)
		if err != nil {
			return nil, nil, err
		}
		sessions = recipients.sessions()
		if event.Type == messageAccepted && event.Actor.Kind == "session" {
			sessions = append(sessions, event.Actor.ID)
		}
		for _, holder := range eventClaimHolders(event.Type, raw) {
			sessions = append(sessions, holder.Session)
		}
		return sessions, recipients.titled(), nil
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
	if !reader.sessions[session] {
		return ""
	}
	return titleFrom(reader.titles, session, recorded)
}

func (reader eventReader) sees(project string) bool {
	return project == "" && reader.viewer.Open || slices.Contains(reader.viewer.Sees, project)
}

func (reader eventReader) hidesActorOf(event *model.Event) bool {
	if hidesDispatchActor(event.Actor, event.Project, reader.sees) {
		return true
	}
	// Who accepts a message is the session that got it, so its name leaves with session_id.
	if event.Type == messageAccepted && event.Actor.Kind == "session" && !reader.sessions[event.Actor.ID] {
		return true
	}
	// So does the holder of a claim that writes the event, or its name would stand beside the hidden claim.
	if payload, _ := event.Payload.(json.RawMessage); event.Actor.Kind == "session" && !reader.sessions[event.Actor.ID] &&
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
	// An actor of the event's own project stays visible. The hidden parent of a child event leaves
	// the event first, or its project would keep that project's actors visible here.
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
	redacted, hidden, err := contracts.RedactDispatchActors(payload, event.Project, reader.sees)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	unclaimed, holderHidden := contracts.HideDispatchClaimHolders(redacted, eventClaimHolders(event.Type, redacted),
		func(session string) bool { return !reader.sessions[session] })
	event.Payload = json.RawMessage(unclaimed)
	return changed || hidden || holderHidden, nil
}

// projectEventFields returns a replacement only when a field of the payload names what the reader
// may not see.
func projectEventFields(event *model.Event, payload json.RawMessage, reader eventReader) (json.RawMessage, error) {
	projection := contracts.ProjectableDispatchEvent(event.Type)
	controller := event.Type == projectControllerChanged
	if !projection.NeedsPayload() && !controller && !bytes.Contains(payload, referencesChangedMember) ||
		!bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	if len(event.ApprovalFollowers) != 0 {
		fields["approval_followers"], _ = json.Marshal(event.ApprovalFollowers)
	}
	changed := false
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
	recipients, err := eventRecipientsOf(event.Type, payload)
	if err != nil {
		return nil, err
	}
	hidden, err := recipients.hideIn(fields, reader)
	if err != nil {
		return nil, err
	}
	changed = changed || hidden
	projected, err := projection.Apply(fields, event.Project, reader.sees, reader.seesUnknownReplySource, reader.readsReference)
	if err != nil || projected != nil || !changed {
		return projected, err
	}
	return json.Marshal(fields)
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
