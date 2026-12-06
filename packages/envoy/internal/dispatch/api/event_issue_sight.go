package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/eventmask"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// maskIssueEvents applies eventmask's issue mask to the request's event feeds and live frames.
// It leaves out a child or result event whose issue the reader cannot see.
// It reads reference sight once through q under the request's viewer (hiddenReferences).
// changed records which payloads an earlier mask rewrote, or nil when none did.
// The returned flags also include changes from this mask.
// With no viewer, or a viewer that sees every project, it returns events and changed without reads.
// It also returns them unchanged when no references are hidden and no advances entry needs removal.
// A stored event is never rewritten.
func (s *server) maskIssueEvents(ctx context.Context, q queryer, events []model.Event, changed []bool) ([]model.Event, []bool, error) {
	viewer, ok := store.ViewerFrom(ctx)
	if !ok || viewer.SeesEveryProject() {
		return events, changed, nil
	}
	reads := make([]eventmask.IssuePayload, len(events))
	var issues, asks, artifacts []string
	advances := false
	for index, event := range events {
		read, err := eventmask.ReadIssues(event.Type, eventPayloadJSON(event))
		if err != nil {
			return nil, nil, fmt.Errorf("read the issues %s %d names: %w", event.Type, event.ID, err)
		}
		reads[index] = read
		issues = append(issues, read.Issues...)
		asks = append(asks, read.Asks...)
		artifacts = append(artifacts, read.Artifacts...)
		advances = advances || read.HasAdvances
	}
	sight, err := hiddenReferences(ctx, q, issues, asks, artifacts)
	if err != nil {
		return nil, nil, err
	}
	if sight.hidesNothing() && (viewer.Open || !advances) {
		return events, changed, nil
	}
	hidden := eventmask.Hidden{Issues: sight.issues, Asks: sight.asks, Artifacts: sight.artifacts, Priorities: !viewer.Open}
	masked := make([]model.Event, 0, len(events))
	maskedChanged := make([]bool, 0, len(events))
	for index, event := range events {
		payload, rewritten, drop, err := reads[index].Mask(event.Type, hidden, false)
		if err != nil {
			return nil, nil, fmt.Errorf("mask %s %d: %w", event.Type, event.ID, err)
		}
		if drop {
			continue
		}
		if rewritten {
			event.Payload = payload
		}
		masked = append(masked, event)
		maskedChanged = append(maskedChanged, rewritten || (changed != nil && changed[index]))
	}
	return masked, maskedChanged, nil
}
