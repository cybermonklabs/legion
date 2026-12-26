package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		var all bool
		err := s.deps.System.Pool.QueryRow(asof.WithoutCut(ctx), `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(viewer)).Scan(&all)
		return err == nil && all
	})
}

func projectEventRelationships(event *model.Event, viewer model.Viewer, seesUnknownReplySource func() bool) (bool, error) {
	record := slices.Contains(model.RecordEventTypes, event.Type)
	sees := func(project string) bool { return slices.Contains(viewer.Sees, project) }
	actorHidden := contracts.DispatchWorkflowActorScoped(event.Type) && hidesDispatchActor(event.Actor, event.Project, sees)
	if actorHidden {
		event.Actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	}
	if contracts.IsDispatchChildEvent(event.Type) {
		return projectChildEventParent(event, viewer), nil
	}
	projection := contracts.ProjectableDispatchEvent(event.Type)
	if !projection.NeedsPayload() && !record {
		return actorHidden, nil
	}
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return actorHidden, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return false, fmt.Errorf("decode event %d: %w", event.ID, err)
	}
	if len(event.ApprovalFollowers) != 0 {
		fields["approval_followers"], _ = json.Marshal(event.ApprovalFollowers)
	}
	if !actorHidden && projection.ActorScoped(fields) && hidesDispatchActor(event.Actor, event.Project, sees) {
		event.Actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		actorHidden = true
	}
	changed := false
	if record {
		var issue string
		if json.Unmarshal(fields["issue"], &issue) == nil {
			if project, valid := contracts.IssueProject(issue); valid && !sees(project) {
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
	}
	event.Payload = projected
	return true, nil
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
	// The decoder shares author backing arrays between versions.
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
