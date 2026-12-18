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

// ReadFanout bounds individual status reads before ReadPlan selects a project listing. Merge
// facts absent from the listing can still require individual reads.
const ReadFanout = 25

// WaitedOn is the distinct keys of everything project's daemon holds something back for, read in
// tx, and the parents whose Dispatch children a tick reads as well. The keys are the judgement the
// deciders themselves make, read rather than remade (Blocked), over every root on the waiting line
// (record.Waiting), every recorded child a blocker holds at phase.Admitted, every open Dispatch
// child holding a parent's own first phase (record.ChildWaitsOf), and every open child a parent
// waiting in awaiting_children waits on (ChildRows), judged under the daemon's own rule
// (record.ReadLineFacts) with the deployment's gated steps. A candidate the rule exempts is read
// for nothing, as promotion admits it whatever its links say and nothing consults the answer
// (Exempt), and the keys come out in that judgement's own order, by the issue waiting on them.
// Then come the open children of every other started parent (record.LineFacts.StartedParentWaits),
// which the admission pass moves into awaiting_children or leaves where it stands from the same
// judgement, and of every parent held before its retro (record.RetroHolds.Open, in
// record.LineFacts.RetroHolds), whose retro the admission pass starts once none of them is open
// (admit's childrenWaits). Both kinds of parent are sorted together by key, and each parent's open
// children are added in that order, a key already added keeping the place it took first.
//
// An open child is in the set because the tick's re-read is what writes its row of the copy
// again: a reading of all five values, each of which replaces the one an older reading wrote. A
// child the architect filed and has not released has no event the daemon consumes — it reaches
// the copy from a reading of Dispatch alone — so without this its row would stand until the next
// boot, and its move to icebox, to another parent or out from under its parent would not end the
// wait it holds.
//
// A done blocker of another project that an issue the daemon has started waits on, with no merge a
// start of that issue's generation accepted, is in the set too (reopenUnseen): no event of another
// project writes the copy (intake.ForeignIssue), so only the tick's read shows its reopen from
// done, which holds the issue again within one turn. One whose merge the issue accepted is read for
// nothing, since its reopen takes no slot from that generation. Each such key costs one read of the
// issue on each turn, however many started issues wait on it, and the read of its merge, where the
// turn makes one, reuses it.
//
// parents is every issue whose phases have started (record.StartedParents): one in planning
// through accepting, held from one of them, owing its worker a start, or waiting in
// awaiting_children, and every parent held before its retro, which an open Dispatch child holds
// as well: the keys of record.LineFacts.RetroHolds, which holds an entry for each such parent
// (record.RetroHeldParents) whatever holds it. A child filed under such an issue is in no mirror
// row until a read of Dispatch shows it, and the admission pass holds the issue's next start,
// stops the phase under way, or holds its retro, the moment the mirror does, so the tick reads the
// children of each of them whatever the number of keys (ReadPlan). parents also holds every issue
// whose own first phase the children-first rule can hold (record.ChildrenFirstCandidates), whose
// children that rule reads too, and comes out sorted.
//
// merges is each blocker the tick reads, with its stored read or its key alone where none is
// stored. It includes a done blocker whose pull requests or merge history are unread, and a
// blocker an already-started issue waits on. A blocker the daemon records is
// judged from its records, which GitHub's and Dispatch's events keep current
// (record.BlockerMerge.Recorded), so the tick reads it while its history or the pull requests
// Dispatch attributes to it are unknown, or while one of those pull requests is outside the record
// and no event of the daemon's keeps it current (record.BlockerMerge.ReadsAgain), and then reads
// those alone (record.BlockerTrack). Another blocker sends the daemon no
// event of its pull requests, so a blocker whose work has merged, which holds no issue and which
// Blocked therefore leaves out, stays among keys and merges until every issue it held has started:
// until then each judgement applies the rule afresh, and a blocker that opens a new pull request or
// is reopened from done holds the issue again, which only a read of the blocker can show.
//
// windows is each blocker with cuts, by key, with the status the mirror shows of it. With the
// merge rule off (Row.MergeRuleOff) a turn plans no merge, window or reopen read at all: the rule
// it would feed decides nothing, and a wait ends only when its blocker is done.
//
// It is the one selection of what a tick re-reads, which the daemon's tick (internal/daemon's
// waitedOn) calls. The judgement drops the held rows, so now decides nothing here; it is the
// caller's own clock.
func WaitedOn(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep,
	now time.Time,
) (keys, parents []string, merges []record.BlockerMerge, windows map[string]string, err error) {
	issues, rows, facts, line, started, err := waitedOnJudgement(ctx, tx, store, project, steps, now)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	seen := make(map[string]struct{})
	add := func(key string) {
		if _, repeated := seen[key]; repeated {
			return
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	for _, blocked := range Blocked(rows, issues, line, facts) {
		for _, blocker := range blocked.BlockedBy {
			add(blocker)
		}
	}
	merged := make(map[string]int)
	read := func(blocker string, row Row) {
		if row.MergeRuleOff {
			add(blocker)
			return
		}
		merged[blocker] = len(merges)
		add(blocker)
		held := record.BlockerMerge{Issue: blocker}
		if row.Merge != nil {
			held = *row.Merge
		}
		held.Done = row.Status == doneStatus
		merges = append(merges, held)
	}
	for _, dependent := range linksJudged(issues, line) {
		for _, blocker := range rows[dependent].Blockers {
			row, mirrored := rows[blocker]
			if _, repeated := merged[blocker]; repeated || mirrored && row.Status == doneStatus {
				continue
			}
			if mirrored && row.Merge != nil && row.Merge.Recorded && row.Merge.Known && row.Merge.HistoryKnown && !row.Merge.ReadsAgain() {
				merged[blocker] = len(merges)
				held := *row.Merge
				held.TrackOnly = true
				merges = append(merges, held)
				continue
			}
			read(blocker, row)
		}
	}
	var cutOn []string
	for _, issue := range issues {
		if _, begun := started[issue.Key]; !begun {
			continue
		}
		for _, blocker := range rows[issue.Key].Blockers {
			cutOn = append(cutOn, blocker)
			if _, repeated := merged[blocker]; !repeated && doneUnread(rows, issue, blocker) {
				read(blocker, rows[blocker])
			} else if reopenUnseen(project, rows, issue, blocker) {
				add(blocker)
			}
		}
	}
	slices.Sort(cutOn)
	cuts, err := store.BlockerCutsOn(ctx, tx, slices.Compact(cutOn))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	windows = make(map[string]string, len(cuts))
	for _, cut := range cuts {
		if rows[cut.Blocker].MergeRuleOff {
			continue
		}
		windows[cut.Blocker] = rows[cut.Blocker].Status
	}
	parents = slices.AppendSeq(record.StartedParents(issues, facts.Owed), maps.Keys(facts.RetroHolds))
	slices.Sort(parents)
	parents = slices.Compact(parents)
	for _, parent := range parents {
		for _, child := range facts.StartedParentWaits[parent].Open {
			add(child.Key)
		}
		for _, child := range facts.RetroHolds[parent].Open {
			add(child)
		}
	}
	parents = append(parents, record.ChildrenFirstCandidates(issues, facts.Gates)...)
	slices.Sort(parents)
	parents = slices.Compact(parents)
	return keys, parents, merges, windows, nil
}

// linksJudged is the keys of the issues whose blocked_by links a decider judges over line: each
// root of the line the rule does not exempt and each issue a blocker can hold where it stands
// (Judged), and each started issue standing in the line for its wait (record.LineWaitingOnIssue,
// whose wait waitsOf judged).
func linksJudged(issues []record.Issue, line []record.LineEntry) []string {
	keys := Judged(issues, record.WaitingIssues(line))
	for _, entry := range line {
		if entry.Kind == record.LineWaitingOnIssue {
			keys = append(keys, entry.Issue.Key)
		}
	}
	return keys
}

// doneUnread includes a done blocker when a started dependent lacks an acceptance and the
// available observation cannot establish whether its work merged. Admission records acceptance
// only for a merge it can prove.
func doneUnread(rows map[string]Row, issue record.Issue, blocker string) bool {
	row, mirrored := rows[blocker]
	if !mirrored || row.Status != doneStatus || row.MergeRuleOff {
		return false
	}
	if row.Merge != nil {
		if row.Merge.Recorded && row.Merge.Known && row.Merge.HistoryKnown && !row.Merge.ReadsAgain() {
			return false
		}
		if !row.Merge.Recorded && row.Merge.Seq >= row.Seq {
			return false
		}
	}
	generation, accepted := rows[issue.Key].Accepted[blocker]
	return !accepted || generation != issue.Generation
}

// reopenUnseen says whether blocker, which issue, an issue the daemon has started, waits on, is a
// done issue of another project whose merge no start of issue's generation accepted. Only the
// tick's read of such a blocker shows its reopen from done (WaitedOn). With the merge rule off no
// start accepts a merge, and the tick reads no such blocker, as before the rule.
func reopenUnseen(project string, rows map[string]Row, issue record.Issue, blocker string) bool {
	if OwnKey(project, blocker) {
		return false
	}
	if row, mirrored := rows[blocker]; !mirrored || row.Status != doneStatus || row.MergeRuleOff {
		return false
	}
	generation, accepted := rows[issue.Key].Accepted[blocker]
	return !accepted || generation != issue.Generation
}

// waitedOnJudgement is the judgement WaitedOn reads its keys from: project's live records, read in
// tx, the mirror rows, the facts and the line JudgeLine answers over those records and the
// project's own slots (record.OwnSlots), and the issues the daemon has started (startedIssues).
func waitedOnJudgement(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep,
	now time.Time,
) ([]record.Issue, map[string]Row, record.LineFacts, []record.LineEntry, map[string]struct{}, error) {
	issues, err := store.LiveIssues(ctx, tx, project)
	if err != nil {
		return nil, nil, record.LineFacts{}, nil, nil, fmt.Errorf("list the issues of %s: %w", project, err)
	}
	slots, err := store.Slots(ctx, tx)
	if err != nil {
		return nil, nil, record.LineFacts{}, nil, nil, fmt.Errorf("list the admission slots: %w", err)
	}
	facts, err := record.ReadLineFacts(ctx, tx, store, project, issues, steps)
	if err != nil {
		return nil, nil, record.LineFacts{}, nil, nil, err
	}
	// Judged through the one judgement admission itself promotes from (JudgeLine): the rows of
	// every issue a blocker can hold come before the line, which leaves such an issue out and
	// cannot judge that itself (record.LineFacts.Held); the issues the line names are read after
	// it, since only the line says which they are.
	own := record.OwnSlots(issues, slots)
	rows, facts, line, _, err := JudgeLine(ctx, tx, store, project, issues, own, facts, nil, now)
	return issues, rows, facts, line, startedIssues(issues, own, facts), err
}

// ReadPlan is how a tick reads keys and the children of parents, as WaitedOn names them, for
// project. Above ReadFanout keys it is one whole-project listing whose every summary is taken
// (listProject and all), and the keys of another project read one at a time (single), which the
// project's listing does not hold. At or below it, where no parent stands, every key is read one
// at a time and nothing is listed. At or below it, where some parent stands, the keys of another
// project are read one at a time, and the project is listed once and the summaries taken from it
// are the ones Taken names (listProject and not all). A separate merge read may still read an
// issue singly because the listing does not include its pull requests.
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
