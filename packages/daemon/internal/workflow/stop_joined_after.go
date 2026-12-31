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

type stopWalkMembershipKey struct{}

type stopWalkMembership struct {
	issue string
	keys  map[string]bool
}

// WithStopWalkMembership carries the descendants found by the stop walk at a
// known move. A walk with no descendants still supplies a membership set.
func WithStopWalkMembership(ctx context.Context, issue string, keys []string) context.Context {
	members := make(map[string]bool, len(keys))
	for _, key := range keys {
		members[key] = true
	}
	return context.WithValue(ctx, stopWalkMembershipKey{}, stopWalkMembership{issue: issue, keys: members})
}

func stopWalkMembers(ctx context.Context, named string) map[string]bool {
	if walk, ok := ctx.Value(stopWalkMembershipKey{}).(stopWalkMembership); ok && walk.issue == named {
		return walk.keys
	}
	return nil
}

type stopWalkClosedKey struct{}

type stopWalkClosed struct {
	issue string
	keys  map[string]bool
}

// WithStopWalkClosed carries the descendants of issue that Dispatch's walk for the stop this fact
// applies to issue shows closed when that stop committed. A stop covers the open descendants of its
// issue (R36), and Dispatch's fan-out notifies none of the closed ones, so the stop leaves each as it
// stands, however this daemon's record and mirror of it still read: its close is a committed fact the
// daemon has yet to read, and that close ends its work. The walk still passes through each one to
// the open issues beneath it.
func WithStopWalkClosed(ctx context.Context, issue string, keys []string) context.Context {
	closed := make(map[string]bool, len(keys))
	for _, key := range keys {
		closed[key] = true
	}
	return context.WithValue(ctx, stopWalkClosedKey{}, stopWalkClosed{issue: issue, keys: closed})
}

func stopWalkClosedKeys(ctx context.Context, named string) map[string]bool {
	if closed, ok := ctx.Value(stopWalkClosedKey{}).(stopWalkClosed); ok && closed.issue == named {
		return closed.keys
	}
	return nil
}

type StopWalkReader interface {
	ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error)
	EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error)
}

// StopWalk walks Dispatch's subtree of source. recorded names the issues this daemon's records place
// beneath source. closed names the walked descendants Dispatch shows closed (WithStopWalkClosed).
// Where the stop's move is known, each walked descendant counts by the status Dispatch's log of it
// shows at that move, which Dispatch's fan-out read when the stop committed: a later close or reopen
// changes neither what the stop reached nor what it passed through. A descendant whose log shows no
// status by then, or a walk without a move, counts by the status Dispatch shows now.
func StopWalk(ctx context.Context, reader StopWalkReader, project, source string, marksSource bool, move int64, recorded ...string) (targets, walked, joined, closed []string, err error) {
	if marksSource {
		targets = append(targets, source)
	}
	walk := []string{source}
	places := stopPlaces{reader: reader, project: project, source: source, move: move, parents: map[string]string{source: ""},
		inside: map[string]bool{source: true}, status: map[string]string{}}
	status := map[string]string{}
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
			status[child.Key] = child.Status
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
		at := status[key]
		if logged, found := places.status[key]; found {
			at = logged
		}
		if !record.OutOfWorkflow(at) {
			targets = append(targets, key)
		} else if at == record.DoneStatus {
			closed = append(closed, key)
		}
	}
	if move > 0 {
		for _, key := range recorded {
			if _, seen := places.parents[key]; !seen {
				joined = append(joined, key)
			}
		}
	}
	return targets, walked, joined, closed, nil
}

type stopPlaces struct {
	reader  StopWalkReader
	project string
	source  string
	move    int64
	parents map[string]string
	inside  map[string]bool
	status  map[string]string // the status each issue's log shows at move, where it shows one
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
	if place.statusAt > 0 {
		p.status[key] = place.status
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
	at, statusAt                    int64
	parent, status                  string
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
			Status  string          `json:"status"`
		}
		if err := json.Unmarshal(event.Payload, &issue); err != nil {
			return stopPlace{}, fmt.Errorf("read event %d of %d of %s for its place at a stop: %w", i+1, len(log), key, err)
		}
		if event.ID <= move && event.ID > place.statusAt && issue.Status != "" {
			place.statusAt, place.status = event.ID, issue.Status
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
