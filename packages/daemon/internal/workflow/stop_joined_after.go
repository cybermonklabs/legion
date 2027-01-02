package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type dispatchStopKey struct{}

type dispatchStop struct {
	source  string
	actor   string
	seq     int64
	targets []string
	members map[string]bool
}

// WithDispatchStop carries Dispatch's complete target set, including an empty set.
// Local issue rows identify the processes to stop, not which issues the stop reaches.
func WithDispatchStop(ctx context.Context, source, actor string, seq int64, targets []string) context.Context {
	members := make(map[string]bool, len(targets))
	for _, key := range targets {
		members[key] = true
	}
	return context.WithValue(ctx, dispatchStopKey{}, dispatchStop{source, actor, seq, targets, members})
}

func stopWalked(ctx context.Context, named string) bool {
	stop, ok := ctx.Value(dispatchStopKey{}).(dispatchStop)
	return ok && stop.source == named
}

type StopWalkReader interface {
	ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error)
	EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error)
}

// StopWalk walks Dispatch's subtree of source and uses Dispatch's history when the stop has an event.
func StopWalk(ctx context.Context, reader StopWalkReader, project, source string, marksSource bool, move int64) (targets, walked, joined []string, err error) {
	if marksSource {
		targets = append(targets, source)
	}
	walk := []string{source}
	places := stopPlaces{reader: reader, project: project, source: source, move: move, parents: map[string]string{source: ""},
		inside: map[string]bool{source: true}}
	open := map[string]bool{}
	// The walk grows while it is read, so its length is read on each pass.
	for i := 0; i < len(walk); i++ {
		parent := walk[i]
		children, err := reader.ListChildren(ctx, parent)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("read Dispatch children of %s for the stop or resume of %s: %w", parent, source, err)
		}
		for _, child := range children {
			if _, seen := places.parents[child.Key]; seen || !claim.KeyOfProject(project, child.Key) {
				continue
			}
			places.parents[child.Key] = parent
			walk = append(walk, child.Key)
			open[child.Key] = !record.OutOfWorkflow(child.Status)
		}
	}
	for _, key := range walk[1:] {
		inside := true
		if move > 0 {
			if inside = places.inside[places.parents[key]]; !inside {
				places.inside[key] = false
			} else if inside, err = places.insideAt(ctx, key); err != nil {
				return nil, nil, nil, err
			}
		}
		if !inside {
			joined = append(joined, key)
			continue
		}
		walked = append(walked, key)
		if open[key] {
			targets = append(targets, key)
		}
	}
	return targets, walked, joined, nil
}

type stopPlaces struct {
	reader  StopWalkReader
	project string
	source  string
	move    int64
	parents map[string]string
	inside  map[string]bool
}

func (p *stopPlaces) insideAt(ctx context.Context, key string) (bool, error) {
	if inside, found := p.inside[key]; found {
		return inside, nil
	}
	p.inside[key] = false
	if !claim.KeyOfProject(p.project, key) {
		return false, nil
	}
	log, err := p.reader.EventsAfter(ctx, key, 0)
	if err != nil {
		return false, fmt.Errorf("read the event log of %s for its place beneath %s at the stop's event %d: %w", key, p.source, p.move, err)
	}
	place, err := stopPlaceOf(key, log, p.move)
	if err != nil {
		return false, err
	}
	parent, walked := p.parents[key]
	switch {
	case place.createdAfter:
		return false, nil
	case place.movedAfter || !walked:
		if !place.known {
			return false, nil
		}
		parent = place.parent
	}
	if parent == "" {
		return false, nil
	}
	inside, err := p.insideAt(ctx, parent)
	if err != nil {
		return false, err
	}
	p.inside[key] = inside
	return inside, nil
}

type stopPlace struct {
	createdAfter, movedAfter, known bool
	at                              int64
	parent                          string
}

func stopPlaceOf(key string, log []json.RawMessage, move int64) (stopPlace, error) {
	var place stopPlace
	for i, raw := range log {
		var event dispatch.Event
		if err := json.Unmarshal(raw, &event); err != nil {
			return stopPlace{}, fmt.Errorf("read event %d of %d of %s for its place at a stop: %w", i+1, len(log), key, err)
		}
		if !intake.IsIssueEvent(event.Type) {
			continue
		}
		var issue struct {
			Changed []string        `json:"changed"`
			Parent  json.RawMessage `json:"parent"`
		}
		if err := json.Unmarshal(event.Payload, &issue); err != nil {
			return stopPlace{}, fmt.Errorf("read event %d of %d of %s for its place at a stop: %w", i+1, len(log), key, err)
		}
		switch {
		case event.ID > move:
			place.createdAfter = place.createdAfter || event.Type == "issue.created"
			place.movedAfter = place.movedAfter || slices.Contains(issue.Changed, "parent")
		case event.ID > place.at && len(issue.Parent) != 0:
			var parent *string
			if err := json.Unmarshal(issue.Parent, &parent); err != nil {
				return stopPlace{}, fmt.Errorf("read the parent in event %d of %d of %s for its place at a stop: %w", i+1, len(log), key, err)
			}
			place.known, place.at, place.parent = true, event.ID, ""
			if parent != nil {
				place.parent = *parent
			}
		}
	}
	return place, nil
}
