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

// WaitReads names what the controller re-reads: issue summaries, parents' children, and merge
// evidence by blocker, with each blocker's dependent keys sorted.
type WaitReads struct {
	IssueKeys, ParentKeys []string
	MergeReads            map[string][]string
}

// WaitedOn returns the blockers and children whose Dispatch records a tick must
// refresh. It adds the keys from Blocked in judgment order, then the open
// children of started parents in parent-key order. A key keeps its first place.
// A saved terminal child wait is included as a started parent even when the
// parent's displayed phase belongs to another task.
//
// An open child is in the set because the tick's re-read is what writes its row of the copy
// again: a reading of all five values, each of which replaces the one an older reading wrote. A
// child the architect filed and has not released has no event the daemon consumes — it reaches
// the copy from a reading of Dispatch alone — so without this its row would stand until the next
// boot, and its move to icebox, to another parent or out from under its parent would not end the
// wait it holds.
//
// ParentKeys lists started parents and candidates for a first start.
// Reading those parents' children finds newly filed children that have not yet
// reached the mirror. With readMerges, MergeReads names each blocker whose merge
// evidence a dependent's provisional acceptance needs read.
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
	if readMerges {
		// A provisional acceptance needs a read even while Dispatch still shows the blocker done.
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
			takeLinks(issue.Key, Holdable(issue) || facts.KeepsSlot(issue))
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
