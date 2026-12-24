package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type engineSnapshotProof struct {
	closes      []*engineevent.IssueStatusChangedEngine
	sessionEnds []intake.EngineEvent
}

func (w *workflowRuntime) readEngineSnapshotProof(ctx context.Context, snapshot engineevent.EngineSnapshot) (engineSnapshotProof, error) {
	var proof engineSnapshotProof
	after, err := record.EngineFeedCursor(ctx, w.pool, w.dispatchProject)
	if err != nil {
		return proof, err
	}
	if after >= snapshot.Watermark {
		return proof, nil
	}
	unstarted, err := record.HasUnstartedEngineRequests(ctx, w.pool, w.dispatchProject)
	if err != nil {
		return proof, err
	}
	candidates, err := record.UnobservedA1Closes(ctx, w.pool, w.dispatchProject)
	if err != nil {
		return proof, err
	}
	closed := make(map[string]int64)
	for _, issue := range snapshot.Issues {
		if issue.Mode == "a1" && issue.Status == record.DoneStatus {
			closed[issue.IssueKey] = issue.RunEpoch
		}
	}
	wanted := make(map[string]record.A1CloseCandidate)
	for _, candidate := range candidates {
		if closed[candidate.Issue] == candidate.FromEpoch+1 {
			wanted[candidate.WriteID] = candidate
		}
	}
	if len(wanted) == 0 && !unstarted {
		return proof, nil
	}
	if w.engineEvents == nil {
		return proof, errors.New("Dispatch client does not read engine events for snapshot recovery")
	}
	for after < snapshot.Watermark && (len(wanted) > 0 || unstarted) {
		page, err := w.engineEvents.EngineEventsAfter(ctx, w.dispatchProject, after)
		if err != nil {
			return proof, err
		}
		if page.NextAfter <= after {
			return proof, fmt.Errorf("read engine facts after %d: no page progress through snapshot %d", after, snapshot.Watermark)
		}
		for _, raw := range page.Events {
			var header struct {
				Type string `json:"type"`
				Seq  int64  `json:"event_seq"`
			}
			if err := json.Unmarshal(raw, &header); err != nil {
				return proof, err
			}
			if header.Seq > snapshot.Watermark {
				break
			}
			close := len(wanted) > 0 && header.Type == engineevent.EngineEventIssueStatusChanged
			end := unstarted && (header.Type == engineevent.EngineEventWorkReportRecorded || header.Type == engineevent.EngineEventWorkSessionCancelled)
			if !close && !end {
				continue
			}
			decoded, err := intake.DecodeEngineEvent(raw)
			if err != nil {
				if errors.Is(err, intake.ErrUnknownEngineEvent) {
					continue
				}
				return proof, err
			}
			if decoded.Project != w.dispatchProject {
				continue
			}
			if end {
				proof.sessionEnds = append(proof.sessionEnds, decoded)
				continue
			}
			fact, ok := decoded.Value.(*engineevent.IssueStatusChangedEngine)
			if !ok || fact.Payload.RequestID == nil || fact.Mode != "a1" || fact.Payload.NewStatus != record.DoneStatus ||
				fact.Payload.WriterKind != "daemon" || fact.Payload.Reason != "close" {
				continue
			}
			id := *fact.Payload.RequestID
			if candidate, ok := wanted[id]; ok && fact.IssueKey == candidate.Issue &&
				fact.Payload.PreviousRunEpoch == candidate.FromEpoch && fact.RunEpoch == closed[candidate.Issue] {
				proof.closes = append(proof.closes, fact)
				delete(wanted, id)
			}
		}
		after = page.NextAfter
	}
	return proof, nil
}
