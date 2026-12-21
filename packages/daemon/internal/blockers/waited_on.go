package blockers

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ReadFanout is how many blocker keys one controller tick reads one at a time: up to this many are
// read singly, and above it the whole project is listed once instead (ReadPlan). The listing is a
// single unpaged request and Dispatch caps an issue at 20 blockers, so the fan-out a waiting set
// can ask for is bounded on both sides of the choice.
const ReadFanout = 25

// WaitedOn is the distinct keys of everything project's daemon holds something back for, read in
// tx, and the parents whose Dispatch children a tick reads as well. The keys are the judgement the
// deciders themselves make, read rather than remade (Blocked), over every root on the waiting line
// (record.Waiting) and every recorded child a blocker holds at phase.Admitted, judged under the
// daemon's own rule (record.ReadLineFacts) with the deployment's gated steps. A candidate the rule
// exempts is read for nothing, as promotion admits it whatever its links say and nothing consults
// the answer (Exempt), and the keys come out in that judgement's own order, by the issue waiting
// on them.
//
// parents is every root whose close close_root judges over its open Dispatch children: a root at
// admitted or awaiting_person whose tree runs (record.ClosableRoots), sorted. A child the
// architect filed and has not released has no event the daemon consumes — it reaches the mirror
// from a reading of Dispatch alone — so without the tick's read of these roots' children the
// mirror would not show it until the next boot (ReadPlan). Each child the mirror already holds
// open under one of them (record.OpenChildren) is among the keys too, after the line's, in the
// records' order and then the mirror's: a root's list of its children no longer names one moved
// under another parent, so only a read of the child itself brings its move, its close or its move
// to icebox to the close's judgement.
//
// It is the one selection of what a tick re-reads, which the daemon's tick (internal/daemon's
// waitedOn) calls. The judgement drops the held rows, so now decides nothing here; it is the
// caller's own clock.
func WaitedOn(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep,
	now time.Time,
) (keys, parents []string, err error) {
	issues, rows, facts, line, err := waitedOnJudgement(ctx, tx, store, project, steps, now)
	if err != nil {
		return nil, nil, err
	}
	seen := make(map[string]struct{})
	add := func(key string) {
		if _, repeated := seen[key]; repeated {
			return
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	for _, blocked := range Blocked(rows, issues, line) {
		for _, blocker := range blocked.BlockedBy {
			add(blocker)
		}
	}
	parents = record.ClosableRoots(issues, facts)
	for _, issue := range issues {
		if !slices.Contains(parents, issue.Key) {
			continue
		}
		open, err := record.OpenChildren(ctx, tx, store, project, issue)
		if err != nil {
			return nil, nil, fmt.Errorf("read the open children of %s: %w", issue.Key, err)
		}
		for _, child := range open {
			add(child.Key)
		}
	}
	return keys, parents, nil
}

// waitedOnJudgement is the judgement WaitedOn reads its keys from: project's live records, read in
// tx, and the mirror rows, the facts and the line JudgeLine answers over those records and the
// project's own slots (record.OwnSlots).
func waitedOnJudgement(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep,
	now time.Time,
) ([]record.Issue, map[string]Row, record.LineFacts, []record.LineEntry, error) {
	issues, err := store.LiveIssues(ctx, tx, project)
	if err != nil {
		return nil, nil, record.LineFacts{}, nil, fmt.Errorf("list the issues of %s: %w", project, err)
	}
	slots, err := store.Slots(ctx, tx)
	if err != nil {
		return nil, nil, record.LineFacts{}, nil, fmt.Errorf("list the admission slots: %w", err)
	}
	facts, err := record.ReadLineFacts(ctx, tx, store, project, issues, steps)
	if err != nil {
		return nil, nil, record.LineFacts{}, nil, err
	}
	// Judged through the one judgement admission itself promotes from (JudgeLine): the rows of
	// every issue a blocker can hold come before the line, which leaves such an issue out and
	// cannot judge that itself (record.LineFacts.Held); the issues the line names are read after
	// it, since only the line says which they are.
	rows, facts, line, _, err := JudgeLine(ctx, tx, store, project, issues, record.OwnSlots(issues, slots), facts, nil, now)
	return issues, rows, facts, line, err
}

// ReadPlan is how a tick reads keys and the children of parents, as WaitedOn names them, for
// project. Above ReadFanout keys it is one whole-project listing whose every summary is taken
// (listProject and all), and the keys of another project read one at a time (single), which the
// project's listing does not hold. At or below it, where no parent stands, every key is read one
// at a time and nothing is listed. At or below it, where some parent stands, the keys of another
// project are read one at a time, and the project is listed once and the summaries taken from it
// are the ones Taken names (listProject and not all): the listing is the one read of Dispatch that
// names an issue's children (dispatch.IssueSummary.Parent), and it already holds every key of this
// project with the fields a single read gives (Observed), so no key of this project is read singly
// as well. The daemon's tick reads by it.
func ReadPlan(project string, keys, parents []string) (listProject, all bool, single []string) {
	switch {
	case len(keys) > ReadFanout:
		return true, true, foreignKeys(project, keys)
	case len(parents) == 0:
		return false, false, keys
	default:
		return true, false, foreignKeys(project, keys)
	}
}

// Taken says whether a plan that takes the project's listing in part (ReadPlan) takes summary: the
// summary of a key of project the tick waits on (keys), or of a child of one of parents, which
// comes sorted (WaitedOn), so each summary's parent is one search.
func Taken(project string, summary dispatch.IssueSummary, keys, parents []string) bool {
	if OwnKey(project, summary.Key) && slices.Contains(keys, summary.Key) {
		return true
	}
	if summary.Parent == nil {
		return false
	}
	_, child := slices.BinarySearch(parents, *summary.Parent)
	return child
}

// OwnKey says whether key is an issue of project, by its key's prefix: the one reading of which
// keys a project's listing holds, so the keys a tick reads singly are the keys it does not.
func OwnKey(project, key string) bool {
	keyProject, _, _ := strings.Cut(key, "-")
	return keyProject == project
}

// foreignKeys is the keys of keys that are not of project (OwnKey), in their order.
func foreignKeys(project string, keys []string) []string {
	var foreign []string
	for _, key := range keys {
		if !OwnKey(project, key) {
			foreign = append(foreign, key)
		}
	}
	return foreign
}
