package blockers

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	Cap      int
	Issues   []record.Issue
	Slots    []record.Slot
	Rows     map[string]Row
	Facts    record.LineFacts
	Line     []record.LineEntry
	Blocked  []record.BlockedIssue
	Claims   []record.HolderClaim
	Stranded []supervise.Claim
}

func SlotsReading(in SlotsInputs) (record.SlotsReading, map[string]record.SlotHolder) {
	byKey := make(map[string]record.Issue, len(in.Issues))
	for _, issue := range in.Issues {
		byKey[issue.Key] = issue
	}
	stranded := make(map[claim.Token]bool, len(in.Stranded))
	for _, stopped := range in.Stranded {
		stranded[stopped.Token] = true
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
		state, since := slotHolderState(issue, slot, claimsOf[issue.Key], stranded, in.Rows, in.Facts)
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
		decision = in.Facts.RankState.Decision
	}
	return record.SlotsReadingOf(in.Cap, holders, members, waitingParents, decision), byHolder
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

func slotHolderState(issue record.Issue, slot record.Slot, claims []record.HolderClaim, stranded map[claim.Token]bool,
	rows map[string]Row, facts record.LineFacts,
) (record.HolderState, *time.Time) {
	holder := record.HolderFacts{Issue: issue, AdmittedAt: slot.AdmittedAt, WaitSince: slot.WaitsSince}
	record.HolderClaimFacts(&holder, claims, stranded)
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
