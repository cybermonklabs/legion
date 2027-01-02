package blockers

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const ReadFanout = 25

type WaitReads struct {
	IssueKeys, ParentKeys []string
}

// WaitedOn says which issues the waits of project's issues are on, and which of its issues can have children. Of another
// project's issues it takes each one that a standing wait names, a finished one included, since Dispatch can stop showing
// that one too. An issue whose declared wait names such a blocker comes before every blocker, since HoldDeclaredWait takes
// a missing link as proof only where the blocker was read after that issue.
func WaitedOn(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep,
	now time.Time,
) (WaitReads, error) {
	issues, rows, facts, line, err := waitedOnJudgement(ctx, tx, store, project, steps, now)
	if err != nil {
		return WaitReads{}, err
	}
	var reads WaitReads
	seen := make(map[string]struct{})
	add := func(key string) {
		if _, repeated := seen[key]; repeated {
			return
		}
		seen[key] = struct{}{}
		reads.IssueKeys = append(reads.IssueKeys, key)
	}
	var named []string
	for _, waiter := range slices.Sorted(maps.Keys(facts.WaitBlockers)) {
		if foreign := ForeignKeys(project, facts.WaitBlockers[waiter]); len(foreign) != 0 {
			add(waiter)
			named = append(named, foreign...)
		}
	}
	for _, blocked := range Blocked(rows, issues, line, facts) {
		for _, blocker := range blocked.BlockedBy {
			add(blocker)
		}
	}
	declared := facts.BlockerWaiters
	slices.Sort(declared)
	if rows, err = loadMissing(ctx, tx, store, project, declared, rows); err != nil {
		return WaitReads{}, err
	}
	for _, key := range declared {
		for _, blocker := range Unfinished(rows, key) {
			add(blocker)
		}
	}
	parents := record.StartedParents(issues, facts.Owed)
	for _, parent := range parents {
		for _, child := range facts.StartedParentWaits[parent].Open {
			add(child.Key)
		}
	}
	for _, issue := range issues {
		if issue.ChildrenWait != nil {
			named = append(named, issue.ChildrenWait.Children...)
		}
	}
	for _, key := range ForeignKeys(project, named) {
		add(key)
	}
	parents = append(parents, record.ChildrenFirstCandidates(issues, facts.Gates)...)
	slices.Sort(parents)
	parents = slices.Compact(parents)
	reads.ParentKeys = parents
	return reads, nil
}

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
	rows, facts, line, _, err := JudgeLine(ctx, tx, store, project, issues, record.OwnSlots(issues, slots), facts, nil, now)
	return issues, rows, facts, line, err
}

func ReadPlan(project string, keys, parents []string) (listProject, all bool, single []string) {
	switch {
	case len(keys) > ReadFanout:
		return true, true, ForeignKeys(project, keys)
	case len(parents) == 0:
		return false, false, keys
	default:
		return true, false, ForeignKeys(project, keys)
	}
}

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

func OwnKey(project, key string) bool {
	keyProject, _, _ := strings.Cut(key, "-")
	return keyProject == project
}

// ForeignKeys gives those of keys that name issues of other projects.
func ForeignKeys(project string, keys []string) []string {
	var foreign []string
	for _, key := range keys {
		if !OwnKey(project, key) {
			foreign = append(foreign, key)
		}
	}
	return foreign
}
