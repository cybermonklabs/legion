package api

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Keep the engine fact in the durable outbox without appending to the issue's history.
func queueIssueEngineEvent(ledger *docs.Ledger, issue string, actor model.Actor, kind string, engine any) error {
	return queueExec(ledger, `insert into events (engine_issue_key, seq, type, actor, payload, notify, engine_payload)
		values ($1, 0, $2, $3, '{}'::jsonb, false, $4)`, issue, kind, actor, engine)
}

func queueIssueEngineEvents(ledger *docs.Ledger, writer issueWriter, controller bool, before, after model.Issue, changed []string, writeID string, closeFact *issueCloseCoreFact, stoppedBy *string) error {
	if before.Status != after.Status || stoppedBy != nil {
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
		case writer.credential.IsPerson() || writer.actor.Kind == "user":
			event.Payload.WriterKind = "person"
		case closeFact != nil || (before.Claim != nil && issueClaimSession(before.Claim) == writer.actor.ID):
			event.Payload.WriterKind = "architect"
		}
		event.Payload.Reason = "direct"
		switch {
		case closeFact != nil:
			event.Payload.Reason = closeFact.reason
		case stoppedBy != nil:
			event.Payload.Reason = "stop_by_parent"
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
		if err := queueIssueEngineEvent(ledger, after.Key, writer.actor, engineevent.EngineEventIssueStatusChanged, event); err != nil {
			return err
		}
	}
	if slices.Contains(changed, "labels") {
		var event engineevent.IssueLabelsChangedEngine
		event.RunEpoch, event.Mode, event.ModeEpoch = after.RunEpoch, after.Mode, after.ModeEpoch
		event.Payload.Legion = slices.ContainsFunc(after.Labels, func(label string) bool { return strings.EqualFold(label, "legion") })
		if err := queueIssueEngineEvent(ledger, after.Key, writer.actor, engineevent.EngineEventIssueLabelsChanged, event); err != nil {
			return err
		}
	}
	if !stringPointersEqual(before.Parent, after.Parent) {
		var event engineevent.IssueParentChangedEngine
		event.RunEpoch, event.Mode, event.ModeEpoch = after.RunEpoch, after.Mode, after.ModeEpoch
		if err := queueIssueEngineEvent(ledger, after.Key, writer.actor, engineevent.EngineEventIssueParentChanged, event); err != nil {
			return err
		}
	}
	return nil
}
