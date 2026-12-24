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

func (w *workflowRuntime) readSnapshotSessionEnds(ctx context.Context, snapshot engineevent.EngineSnapshot) ([]intake.EngineEvent, error) {
	var ended []intake.EngineEvent
	after, err := record.EngineFeedCursor(ctx, w.pool, w.dispatchProject)
	if err != nil {
		return nil, err
	}
	if after >= snapshot.Watermark {
		return nil, nil
	}
	unstarted, err := record.HasUnstartedEngineRequests(ctx, w.pool, w.dispatchProject)
	if err != nil || !unstarted {
		return nil, err
	}
	if w.engineEvents == nil {
		return nil, errors.New("Dispatch client does not read engine events for snapshot recovery")
	}
	for after < snapshot.Watermark {
		page, err := w.engineEvents.EngineEventsAfter(ctx, w.dispatchProject, after)
		if err != nil {
			return nil, err
		}
		if page.NextAfter <= after {
			return nil, fmt.Errorf("read engine facts after %d: no page progress through snapshot %d", after, snapshot.Watermark)
		}
		for _, raw := range page.Events {
			var header struct {
				Type string `json:"type"`
				Seq  int64  `json:"event_seq"`
			}
			if err := json.Unmarshal(raw, &header); err != nil {
				return nil, err
			}
			if header.Seq > snapshot.Watermark {
				break
			}
			if header.Type != engineevent.EngineEventWorkReportRecorded && header.Type != engineevent.EngineEventWorkSessionCancelled {
				continue
			}
			decoded, err := intake.DecodeEngineEvent(raw)
			if err != nil {
				if errors.Is(err, intake.ErrUnknownEngineEvent) {
					continue
				}
				return nil, err
			}
			if decoded.Project == w.dispatchProject {
				ended = append(ended, decoded)
			}
		}
		after = page.NextAfter
	}
	return ended, nil
}
