package blockers

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const ReadFanout = 25

type WaitReads struct {
	IssueKeys, ParentKeys []string
	MergeReads            map[string][]string
}

func WaitedOn(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep,
	now time.Time, readMerges bool,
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
	if !readMerges {
		for _, key := range declared {
			for _, blocker := range UnfinishedStarted(rows, key) {
				add(blocker)
			}
		}
	} else {
		takeLinks := func(key string, ordinary bool) {
			row := rows[key]
			for _, link := range row.Blockers {
				kind := row.Accepted[link]
				if kind == "merge" || kind != "done" && (!ordinary || rows[link].Status == record.DoneStatus) {
					continue
				}
				if reads.MergeReads == nil {
					reads.MergeReads = make(map[string][]string)
				}
				add(link)
				reads.MergeReads[link] = append(reads.MergeReads[link], key)
			}
		}
		for _, issue := range issues {
			if _, waits := slices.BinarySearch(declared, issue.Key); !waits {
				takeLinks(issue.Key, Holdable(issue) || facts.KeepsSlot(issue))
			}
		}
		for _, key := range declared {
			takeLinks(key, true)
		}
		for _, entry := range line {
			if !Exempt(entry.Issue) {
				takeLinks(entry.Issue.Key, true)
			}
		}
		for key, dependents := range reads.MergeReads {
			slices.Sort(dependents)
			reads.MergeReads[key] = slices.Compact(dependents)
		}
	}
	parents := record.StartedParents(issues, facts.Owed)
	for _, parent := range parents {
		for _, child := range facts.StartedParentWaits[parent].Open {
			add(child.Key)
		}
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
		return true, true, foreignKeys(project, keys)
	case len(parents) == 0:
		return false, false, keys
	default:
		return true, false, foreignKeys(project, keys)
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

func foreignKeys(project string, keys []string) []string {
	var foreign []string
	for _, key := range keys {
		if !OwnKey(project, key) {
			foreign = append(foreign, key)
		}
	}
	return foreign
}
