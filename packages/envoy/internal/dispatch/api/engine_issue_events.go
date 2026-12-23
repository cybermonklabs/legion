package api

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) queueIssueEngineEvent(ledger *docs.Ledger, owner string, actor model.Actor, kind string, ordinary, engine any) (*model.Event, error) {
	row := issueOwner(owner).event(kind, actor, ordinary)
	row.Engine = engine
	return s.queueEvent(ledger, row)
}

func (s *server) queueIssueEngineEvents(ledger *docs.Ledger, writer issueWriter, controller bool, before, after model.Issue, changed []string, writeID string, closeFact *issueCloseCoreFact) ([]*model.Event, error) {
	actor := writer.actor
	var appended []*model.Event
	if before.Status != after.Status {
		var event engineevent.IssueStatusChangedEngine
		event.RunEpoch, event.Mode, event.ModeEpoch = after.RunEpoch, after.Mode, after.ModeEpoch
		event.Payload.OldStatus, event.Payload.NewStatus = before.Status, after.Status
		event.Payload.PreviousRunEpoch = before.RunEpoch
		event.Payload.WriterKind = "dispatch"
		switch {
		case controller:
			event.Payload.WriterKind = "controller"
		case writer.provesProjectDaemon(after.Project):
			event.Payload.WriterKind = "daemon"
		case writer.credential.IsPerson() || actor.Kind == "user":
			event.Payload.WriterKind = "person"
		case closeFact != nil || (before.Claim != nil && issueClaimSession(before.Claim) == actor.ID):
			event.Payload.WriterKind = "architect"
		}
		event.Payload.Reason = "direct"
		switch {
		case closeFact != nil:
			event.Payload.Reason = closeFact.reason
		case after.Status == "done":
			event.Payload.Reason = "close"
		case before.Status == "done":
			event.Payload.Reason = "reopen"
		case after.Status == "backlog" || after.Status == "icebox" || after.Status == "triage":
			event.Payload.Reason = "stop"
		}
		if closeFact != nil {
			event.Payload.RequestID = &closeFact.requestID
		} else if writeID != "" {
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
		queued, err := s.queueIssueEngineEvent(ledger, after.Key, actor, engineevent.EngineEventIssueStatusChanged, ordinary.Payload, event)
		if err != nil {
			return nil, err
		}
		appended = append(appended, queued)
	}
	if slices.Contains(changed, "labels") {
		var event engineevent.IssueLabelsChangedEngine
		event.RunEpoch, event.Mode, event.ModeEpoch = after.RunEpoch, after.Mode, after.ModeEpoch
		event.Payload.Legion = slices.ContainsFunc(after.Labels, func(label string) bool { return strings.EqualFold(label, "legion") })
		var ordinary engineevent.IssueLabelsChangedArchitect
		ordinary.Payload.Legion, ordinary.Payload.Labels = event.Payload.Legion, after.Labels
		queued, err := s.queueIssueEngineEvent(ledger, after.Key, actor, engineevent.EngineEventIssueLabelsChanged, ordinary.Payload, event)
		if err != nil {
			return nil, err
		}
		appended = append(appended, queued)
	}
	if !stringPointersEqual(before.Parent, after.Parent) {
		var event engineevent.IssueParentChangedEngine
		event.RunEpoch, event.Mode, event.ModeEpoch = after.RunEpoch, after.Mode, after.ModeEpoch
		var ordinary engineevent.IssueParentChangedArchitect
		ordinary.Payload.OldParent, ordinary.Payload.NewParent = before.Parent, after.Parent
		queued, err := s.queueIssueEngineEvent(ledger, after.Key, actor, engineevent.EngineEventIssueParentChanged, ordinary.Payload, event)
		if err != nil {
			return nil, err
		}
		appended = append(appended, queued)
	}
	return appended, nil
}
