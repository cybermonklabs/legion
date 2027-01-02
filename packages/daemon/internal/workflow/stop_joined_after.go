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

type stopJoinedAfterKey struct{}

type stopJoinedAfter struct {
	issue string
	keys  map[string]bool
}

// WithStopJoinedAfter carries the descendants of issue that the stop this fact applies to issue
// leaves as they stand, however this daemon's records place them now. Those that took their place
// beneath issue after the move that stops it: Dispatch's log of each shows its creation after that
// move, or a later change of its parent, or of a parent above it, that brought it in from outside
// issue's subtree. Dispatch's stop reached the tree as it stood when the move committed, so none of
// them is a recipient. And those the records still place beneath issue that Dispatch no longer shows
// there: one that left before the move is no recipient, and one that left after it takes the stop
// from its own notice.
func WithStopJoinedAfter(ctx context.Context, issue string, keys []string) context.Context {
	joined := make(map[string]bool, len(keys))
	for _, key := range keys {
		joined[key] = true
	}
	return context.WithValue(ctx, stopJoinedAfterKey{}, stopJoinedAfter{issue: issue, keys: joined})
}

type stopPassedKey struct{}

// StopPassed is the first todo after a stop above a descendant that clears that stop, by its sequence in the
// descendant's own log: Child for a child of a tree, Root for the root of one, which the controller's todo
// does not clear (TodoMoveClearsStop). It is 0 where there is none. Unreached says the descendant was done
// at the stop and has moved to todo since: Dispatch tells a done issue of no stop.
type StopPassed struct {
	Child, Root int64
	Unreached   bool
}

// WithStopPassed carries StopPassed for the descendants of the issue this fact stops.
func WithStopPassed(ctx context.Context, passed map[string]StopPassed) context.Context {
	return context.WithValue(ctx, stopPassedKey{}, passed)
}

// RunsPastStop says whether the stop above issue that this fact applies leaves it: it was readmitted into
// its present run, the stop never reached it, or its record has read its own later todo (StopPassed). A
// record still behind that todo takes the stop, and the todo then clears it.
func RunsPastStop(ctx context.Context, issue record.Issue) bool {
	all, _ := ctx.Value(stopPassedKey{}).(map[string]StopPassed)
	passed := all[issue.Key]
	todo := passed.Child
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		todo = passed.Root
	}
	return issue.Readmitted() != nil || passed.Unreached || todo > 0 && issue.LastDispatchSeq >= todo
}

func stopLeavesJoined(ctx context.Context, named string, issues []record.Issue) []record.Issue {
	joined, ok := ctx.Value(stopJoinedAfterKey{}).(stopJoinedAfter)
	if !ok || joined.issue != named || len(joined.keys) == 0 {
		return issues
	}
	return slices.DeleteFunc(slices.Clone(issues), func(issue record.Issue) bool { return joined.keys[issue.Key] })
}

// stopWalked says whether the issue worker walked Dispatch's subtree of named for the stop this fact
// applies to it (WithStopJoinedAfter), so that the stop knows what joined after it.
func stopWalked(ctx context.Context, named string) bool {
	joined, ok := ctx.Value(stopJoinedAfterKey{}).(stopJoinedAfter)
	return ok && joined.issue == named
}

func stopJoinedKeys(ctx context.Context, named string) map[string]bool {
	keys := map[string]bool{}
	if joined, ok := ctx.Value(stopJoinedAfterKey{}).(stopJoinedAfter); ok && joined.issue == named {
		for key := range joined.keys {
			keys[key] = true
		}
	}
	return keys
}

// AfterStop is what a descendant's own log shows of it around a stop above it: whether it was done at the
// stop, and its moves to todo since.
type AfterStop struct {
	Done  bool
	Todos []intake.TaskStopEvent
}

type StopWalkReader interface {
	ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error)
	EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error)
}

// StopWalk walks Dispatch's subtree of source. recorded names the issues this daemon's records place
// beneath source. after answers each issue whose log it read for its place at the event move.
func StopWalk(ctx context.Context, reader StopWalkReader, project, source string, marksSource bool, move int64, recorded ...string) (targets, walked, joined []string, after map[string]AfterStop, err error) {
	if marksSource {
		targets = append(targets, source)
	}
	walk := []string{source}
	places := stopPlaces{reader: reader, project: project, source: source, move: move, parents: map[string]string{source: ""},
		inside: map[string]bool{source: true}, after: map[string]AfterStop{}}
	open := map[string]bool{}
	// The walk grows while it is read, so its length is read on each pass.
	for i := 0; i < len(walk); i++ {
		parent := walk[i]
		children, err := reader.ListChildren(ctx, parent)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("read Dispatch children of %s for the stop or resume of %s: %w", parent, source, err)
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
				return nil, nil, nil, nil, err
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
	for _, key := range recorded {
		if _, seen := places.parents[key]; !seen {
			joined = append(joined, key)
		}
	}
	return targets, walked, joined, places.after, nil
}

type stopPlaces struct {
	reader  StopWalkReader
	project string
	source  string
	move    int64
	parents map[string]string
	inside  map[string]bool
	after   map[string]AfterStop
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
	if p.after[key], err = AfterStopOf(ctx, key, log, p.move); err != nil {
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

// AfterStopOf reads AfterStop of key from its log, where the event stop is the move that stopped an issue
// above it, or its own notice of that stop.
func AfterStopOf(ctx context.Context, key string, log []json.RawMessage, stop int64) (AfterStop, error) {
	var after AfterStop
	for i, raw := range log {
		var event struct {
			dispatch.Event
			Payload struct {
				Status string `json:"status"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return AfterStop{}, fmt.Errorf("read event %d of %d of %s around a stop: %w", i+1, len(log), key, err)
		}
		if event.ID <= stop {
			if intake.IsIssueEvent(event.Type) && event.Payload.Status != "" {
				after.Done = event.Payload.Status == record.DoneStatus
			}
			continue
		}
		if event.Type != "issue.updated" || event.Payload.Status != "todo" {
			continue
		}
		stored := func(context.Context, string, int64) (json.RawMessage, bool, error) { return raw, true, nil }
		todo := intake.TaskStopEvent{Hint: intake.IssueHint{Issue: key, Kind: event.Type, Event: event.ID, Revision: event.Seq, Lifecycle: true}}
		var err error
		if todo.Change, todo.Issue, err = intake.ReadTaskIssueLifecycle(ctx, stored, todo.Hint); err != nil {
			return AfterStop{}, fmt.Errorf("read event %d of %d of %s around a stop: %w", i+1, len(log), key, err)
		}
		if todo.Change.Resumed || todo.Change.OwnTodo || todo.Change.SessionResume {
			after.Todos = append(after.Todos, todo)
		}
	}
	return after, nil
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
