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

func (w *workflowRuntime) readA1CloseProof(ctx context.Context, snapshot engineevent.EngineSnapshot) ([]*engineevent.IssueStatusChangedEngine, error) {
	candidates, err := record.UnobservedA1Closes(ctx, w.pool, w.dispatchProject)
	if err != nil || len(candidates) == 0 {
		return nil, err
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
	if len(wanted) == 0 {
		return nil, nil
	}
	reader, ok := w.dispatch.(interface {
		EngineEventsAfter(context.Context, string, int64) (engineevent.EngineEventsPage, error)
	})
	if !ok {
		return nil, errors.New("Dispatch client does not read engine events for A1 close recovery")
	}
	after, err := record.EngineWatermark(ctx, w.pool, w.dispatchProject)
	if err != nil {
		return nil, err
	}
	var proof []*engineevent.IssueStatusChangedEngine
	for after < snapshot.Watermark && len(wanted) > 0 {
		page, err := reader.EngineEventsAfter(ctx, w.dispatchProject, after)
		if err != nil {
			return nil, err
		}
		if page.NextAfter <= after {
			return nil, fmt.Errorf("read A1 close facts after %d: no page progress through snapshot %d", after, snapshot.Watermark)
		}
		for _, raw := range page.Events {
			var header struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &header); err != nil {
				return nil, err
			}
			if header.Type != engineevent.EngineEventIssueStatusChanged {
				continue
			}
			decoded, err := intake.DecodeEngineEvent(raw)
			if err != nil {
				if errors.Is(err, intake.ErrUnknownEngineEvent) {
					continue
				}
				return nil, err
			}
			fact, ok := decoded.Value.(*engineevent.IssueStatusChangedEngine)
			if !ok || fact.EventSeq > snapshot.Watermark || fact.Payload.RequestID == nil ||
				fact.Project != w.dispatchProject || fact.Mode != "a1" || fact.Payload.NewStatus != record.DoneStatus ||
				fact.Payload.WriterKind != "daemon" || fact.Payload.Reason != "close" {
				continue
			}
			id := *fact.Payload.RequestID
			if candidate, ok := wanted[id]; ok && fact.IssueKey == candidate.Issue &&
				fact.Payload.PreviousRunEpoch == candidate.FromEpoch && fact.RunEpoch == closed[candidate.Issue] {
				proof = append(proof, fact)
				delete(wanted, id)
			}
		}
		after = page.NextAfter
	}
	return proof, nil
}
