package blockers

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// KeptWaits is what a slot holder waits on and keeps its slot through, under the slot rule the
// facts carry (record.LineFacts.Rule): the Dispatch issues it is blocked by that are not done
// (Unfinished) and the open children its first phase waits for (record.LineFacts.ChildWaits),
// less the waits the rule gives the slot back for (waitsOf), each named once. It is what the
// holder state `issue` reads (record.HolderFacts.WaitsOnIssue), and what the admission pass marks
// the start of on the slot (admit's markSlotWaits).
//
// It is not LineFacts.Waits, which holds the waits that give the slot back. An issue whose
// phase needs no slot can still appear here as a holder until the pass releases its row.
// A rule whose link wait keeps the slot counts an unfinished link as a kept wait.
func KeptWaits(rows map[string]Row, issue record.Issue, facts record.LineFacts) []string {
	given := waitsOf(rows, issue, facts)
	var kept []string
	keep := func(key string) {
		if !slices.Contains(given, key) && !slices.Contains(kept, key) {
			kept = append(kept, key)
		}
	}
	for _, key := range Unfinished(rows, issue.Key) {
		keep(key)
	}
	for _, child := range facts.ChildWaits[issue.Key].Open {
		keep(child.Key)
	}
	return kept
}

// SlotsInputs is everything one project's slots reading is read from, every part of it a read
// or a judgement the caller has already made for its line, so the reading costs no query of its
// own: the admission pass's tick (admit's tickRead) and the state's projection (projection.Project)
// each hand in what they hold.
type SlotsInputs struct {
	// Cap is the project's admission cap.
	Cap int
	// Issues are the project's live records the line was judged from. Facts.Chains
	// supplies the top issue's rank and fallback priority.
	Issues []record.Issue
	// Slots are the slots of the line's judgement; a slot whose issue Issues does not hold is no
	// holder of this project's.
	Slots []record.Slot
	// Rows, Facts and Line are what JudgeLine answered: the mirror rows, the facts with the held
	// set, the child waits and the started issues' waits filled, and the line.
	Rows  map[string]Row
	Facts record.LineFacts
	Line  []record.LineEntry
	// Blocked and Held are the state's `admission.blocked` and `admission.held` over that same
	// judgement (Blocked, record.HeldList).
	Blocked []record.BlockedIssue
	Held    []record.HeldIssue
	// Claims are the roles of the moment as a holder's state reads them (record.HolderClaim),
	// each with what of it is on its way, and Stranded the claims among them nothing will wake
	// (workflow.Stranded).
	Claims   []record.HolderClaim
	Stranded []supervise.Claim
}

// SlotsReading is the project's slots reading (record.SlotsReadingOf) over what in holds, and
// each holder by its key, with the state it is in and the time it entered it: the reading the
// state serves as `admission.slots` and the tick notice carries as `slots`, and the state and time
// each holder's `slot` carries. Each holder is read by slotHolderState, so the two callers read
// one holder alike, and is placed against the first issue that waits for a slot in the line's own
// order by its resolved priority and the rank of the top issue on its Dispatch chain.
// An issue in Legion's work in awaiting_children with no slot also counts as started
// work without a slot.
func SlotsReading(in SlotsInputs) (record.SlotsReading, map[string]record.SlotHolder) {
	byKey := make(map[string]record.Issue, len(in.Issues))
	for _, issue := range in.Issues {
		byKey[issue.Key] = issue
	}
	stranded := make(map[claim.Token]bool, len(in.Stranded))
	for _, stopped := range in.Stranded {
		stranded[stopped.Token] = true
	}
	// Each holder's claims are its issue's, gathered once here rather than walked for every
	// holder; the order within an issue is the order the claims were read in.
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
		root := in.Facts.Chains.TopRecord(issue)
		holder := record.SlotHolder{Issue: issue, Priority: record.PriorityOf(issue, root),
			RootKey: root.Key, RootRank: root.Rank, State: state, Since: since}
		holders = append(holders, holder)
		byHolder[issue.Key] = holder
	}

	blocked := make(map[string]bool, len(in.Blocked))
	for _, row := range in.Blocked {
		blocked[row.Issue] = true
	}
	held := make(map[string]bool, len(in.Held))
	for _, row := range in.Held {
		held[row.Issue] = true
	}
	members := make([]record.SlotsLineMember, len(in.Line))
	for i, entry := range in.Line {
		root := in.Facts.Chains.TopRecord(entry.Issue)
		members[i] = record.SlotsLineMember{Entry: entry, RootKey: root.Key, RootRank: root.Rank,
			HeldBack: len(LineWaitsOn(in.Rows, in.Facts.Chains, entry)) > 0, Blocked: blocked[entry.Issue.Key], Held: held[entry.Issue.Key]}
	}
	var waitingParents []record.Issue
	for _, issue := range in.Issues {
		if _, holds := byHolder[issue.Key]; !holds && record.InLegionsWork(issue) && issue.Phase == phase.AwaitingChildren {
			waitingParents = append(waitingParents, issue)
		}
	}
	return record.SlotsReadingOf(in.Cap, holders, members, waitingParents), byHolder
}

// slotHolderState is the state issue, holding slot, stands in as the slots reading reads a holder,
// and the time it entered it (record.HolderStateOf), from the facts gathered here: its roles
// (claims, its issue's own, record.HolderClaimFacts, with the tokens nothing will wake in
// stranded), which carry each start of them on its way, its hold, its root's wait on a person
// that nobody has answered, and the waits it keeps its slot through (KeptWaits, over rows and
// facts). The slots reading reads each holder by it.
//
// A start the issue owes (record.LineFacts.Owed) is a start row its roles' read already holds
// (record.HolderClaim.StartQueuedAt), and is not read a second time here: that read knows the
// role the row starts, so a start of a claim nothing will wake is none on its way.
func slotHolderState(issue record.Issue, slot record.Slot, claims []record.HolderClaim, stranded map[claim.Token]bool,
	rows map[string]Row, facts record.LineFacts,
) (record.HolderState, *time.Time) {
	holder := record.HolderFacts{Issue: issue, AdmittedAt: slot.AdmittedAt, WaitSince: slot.WaitsSince}
	record.HolderClaimFacts(&holder, claims, stranded)
	if issue.Hold != nil {
		holder.HeldSince = issue.Hold.Since
	}
	if issue.AwaitingPerson() && !issue.Answered() {
		holder.Person = true
		holder.PersonSince = record.KnownTime(issue.Awaiting.Since.At)
	}
	holder.WaitsOnIssue = len(KeptWaits(rows, issue, facts)) > 0
	return record.HolderStateOf(holder)
}
