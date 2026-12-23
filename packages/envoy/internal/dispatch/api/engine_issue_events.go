package api

import (
	"slices"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) queueIssueEngineEvents(ledger *docs.Ledger, writer issueWriter, before, after model.Issue, changed []string, writeID string, stoppedBy *string) ([]*model.Event, error) {
	actor := writer.actor
	owner := issueOwner(after.Key)
	var appended []*model.Event
	appendEvent := func(kind string, ordinary, engine any) error {
		row := owner.event(kind, actor, ordinary)
		row.Engine = engine
		event, err := s.queueEvent(ledger, row)
		if err != nil {
			return err
		}
		appended = append(appended, event)
		return nil
	}
	if before.Status != after.Status || stoppedBy != nil {
		var event engineevent.IssueStatusChangedEngine
		event.RunEpoch, event.Mode, event.ModeEpoch = after.RunEpoch, after.Mode, after.ModeEpoch
		event.Payload.OldStatus, event.Payload.NewStatus = before.Status, after.Status
		event.Payload.PreviousRunEpoch = before.RunEpoch
		event.Payload.WriterKind = "dispatch"
		switch {
		case writer.provesProjectDaemon(after.Project):
			event.Payload.WriterKind = "daemon"
		case writer.credential.IsPerson() || actor.Kind == "user":
			event.Payload.WriterKind = "person"
		case before.Claim != nil && issueClaimSession(before.Claim) == actor.ID:
			event.Payload.WriterKind = "architect"
		}
		event.Payload.Reason = "direct"
		switch {
		case stoppedBy != nil:
			event.Payload.Reason = "stop_by_parent"
		case after.Status == "done":
			event.Payload.Reason = "close"
		case before.Status == "done":
			event.Payload.Reason = "reopen"
		case after.Status == "backlog" || after.Status == "icebox" || after.Status == "triage":
			event.Payload.Reason = "stop"
		}
		if writeID != "" {
			event.Payload.RequestID = &writeID
		}
		var ordinary engineevent.IssueStatusChangedArchitect
		ordinary.Payload.OldStatus = event.Payload.OldStatus
		ordinary.Payload.NewStatus = event.Payload.NewStatus
		ordinary.Payload.WriterKind = event.Payload.WriterKind
		ordinary.Payload.Reason = event.Payload.Reason
		ordinary.Payload.RequestID = event.Payload.RequestID
		ordinary.Payload.PreviousRunEpoch = event.Payload.PreviousRunEpoch
		ordinary.Payload.Writer = actor.ID
		ordinary.Payload.StoppedByIssue = stoppedBy
		if err := appendEvent("issue.status_changed", ordinary.Payload, event); err != nil {
			return nil, err
		}
	}
	if slices.Contains(changed, "labels") {
		var event engineevent.IssueLabelsChangedEngine
		event.RunEpoch, event.Mode, event.ModeEpoch = after.RunEpoch, after.Mode, after.ModeEpoch
		event.Payload.Legion = slices.Contains(after.Labels, "legion")
		var ordinary engineevent.IssueLabelsChangedArchitect
		ordinary.Payload.Legion, ordinary.Payload.Labels = event.Payload.Legion, after.Labels
		if err := appendEvent("issue.labels_changed", ordinary.Payload, event); err != nil {
			return nil, err
		}
	}
	if !stringPointersEqual(before.Parent, after.Parent) {
		var event engineevent.IssueParentChangedEngine
		event.RunEpoch, event.Mode, event.ModeEpoch = after.RunEpoch, after.Mode, after.ModeEpoch
		var ordinary engineevent.IssueParentChangedArchitect
		ordinary.Payload.OldParent, ordinary.Payload.NewParent = before.Parent, after.Parent
		if err := appendEvent("issue.parent_changed", ordinary.Payload, event); err != nil {
			return nil, err
		}
	}
	return appended, nil
}
