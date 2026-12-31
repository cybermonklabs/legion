package blockers

import (
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func KeptWaits(rows map[string]Row, issue record.Issue, facts record.LineFacts) []string {
	given := waitsOf(rows, issue, facts).Issues
	var kept []string
	keep := func(key string) {
		if !slices.Contains(given, key) && !slices.Contains(kept, key) {
			kept = append(kept, key)
		}
	}
	for _, key := range startedIssueLinks(rows, issue.Key, facts) {
		keep(key)
	}
	for _, child := range facts.ChildWaits[issue.Key].Open {
		keep(child.Key)
	}
	return kept
}

type SlotsInputs struct {
	Cap     int
	Issues  []record.Issue
	Slots   []record.Slot
	Rows    map[string]Row
	Facts   record.LineFacts
	Line    []record.LineEntry
	Blocked []record.BlockedIssue
	Claims  []record.HolderClaim
}

// SlotsReading counts what the slots in use are spent on, for the state and the controller's tick
// notice. Dispatch compares each holder with one issue alone, the first of those the daemon asked it
// about. Where the state's own blocked list makes another issue the first, Dispatch has compared no
// holder with it, and the daemon knows no holder's rank, so the reading gives no count.
func SlotsReading(in SlotsInputs) (record.SlotsReading, map[string]record.SlotHolder) {
	byKey := make(map[string]record.Issue, len(in.Issues))
	for _, issue := range in.Issues {
		byKey[issue.Key] = issue
	}
	claimsOf := make(map[string][]record.HolderClaim)
	for _, c := range in.Claims {
		claimsOf[c.Issue] = append(claimsOf[c.Issue], c)
	}

	holders := make([]record.SlotHolder, 0, len(in.Slots))
	byHolder := make(map[string]record.SlotHolder, len(in.Slots))
	for _, slot := range in.Slots {
		issue, own := byKey[slot.Issue]
		if !own {
			continue
		}
		state, since := slotHolderState(issue, slot, claimsOf[issue.Key], in.Rows, in.Facts)
		holder := record.SlotHolder{Issue: issue, State: state, Since: since}
		holders = append(holders, holder)
		byHolder[issue.Key] = holder
	}

	waiters := SlotWaiters(in.Line, in.Blocked)
	waits := make(map[string]bool, len(waiters))
	for _, key := range waiters {
		waits[key] = true
	}
	members := make([]record.SlotsLineMember, len(in.Line))
	for i, entry := range in.Line {
		members[i] = record.SlotsLineMember{Entry: entry, WaitsAlone: waits[entry.Issue.Key]}
	}
	var waitingParents []record.Issue
	for _, issue := range in.Issues {
		if _, holds := byHolder[issue.Key]; !holds && issue.Phase == phase.AwaitingChildren {
			waitingParents = append(waitingParents, issue)
		}
	}
	var decision *record.RankDecision
	if in.Facts.RankCurrent && !in.Facts.RankRefresh {
		decision = shownDecision(in, waiters)
	}
	return record.SlotsReadingOf(in.Cap, holders, members, waitingParents, decision), byHolder
}

func shownDecision(in SlotsInputs, waiters []string) *record.RankDecision {
	decision := in.Facts.RankState.Decision
	var first string
	for _, entry := range in.Line {
		if _, waits := slices.BinarySearch(waiters, entry.Issue.Key); waits {
			first = entry.Issue.Key
			break
		}
	}
	switch {
	case first == decision.First, slices.Equal(waiters, SlotWaiters(in.Line, Blocked(in.Rows, in.Issues, in.Line, in.Facts))):
		return decision
	case first == "":
		return &record.RankDecision{}
	default:
		return nil
	}
}

func SlotWaiters(line []record.LineEntry, blocked []record.BlockedIssue) []string {
	stands := make(map[string]struct{}, len(blocked))
	for _, row := range blocked {
		stands[row.Issue] = struct{}{}
	}
	var waiting []string
	for _, entry := range line {
		if _, named := stands[entry.Issue.Key]; named || entry.Holds || entry.WaitingOn != "" {
			continue
		}
		waiting = append(waiting, entry.Issue.Key)
	}
	slices.Sort(waiting)
	return waiting
}

func slotHolderState(issue record.Issue, slot record.Slot, claims []record.HolderClaim,
	rows map[string]Row, facts record.LineFacts,
) (record.HolderState, *time.Time) {
	holder := record.HolderFacts{Issue: issue, AdmittedAt: slot.AdmittedAt, WaitSince: slot.WaitsSince}
	record.HolderClaimFacts(&holder, claims)
	if issue.Hold != nil {
		holder.HeldSince = issue.Hold.Since
	}
	if issue.AwaitingPerson() && !issue.Answered() && claim.IsTreeRoot(issue.Key, issue.Tree) {
		holder.Person = true
		holder.PersonSince = record.KnownTime(issue.Awaiting.Since.At)
	}
	holder.WaitsOnIssue = len(KeptWaits(rows, issue, facts)) > 0
	return record.HolderStateOf(holder)
}
