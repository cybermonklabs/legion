package record

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/texts"
)

// StateCount is how many slot holders, or members of the waiting line, one count of the slots
// reading names, and the oldest time among them: the time each entered the state the count is of.
// Oldest is nil where the record holds a time for none of them (HolderStateOf's time, a returned
// member's place in the line). It is the shape the tick's record declares (texts.StateCount), named
// here as BlockedIssue is, so the tick notice and the state carry one shape rather than two that
// could drift.
type StateCount = texts.StateCount

// BelowFirstWaiting is how many slot holders rank below the first issue that waits for a slot,
// and which issue that is, from the current delivery rank decision. With no current decision,
// SlotsReading.BelowFirstWaiting is nil.
type BelowFirstWaiting = texts.BelowFirstWaiting

// SlotsReading is what the slots in use are spent on, as `legion state`, its JSON body
// (api.Admission.Slots) and the controller's tick notice (Notice.Slots) all give it: the slots in
// use and the cap, how many of those holders are P0, the holders counted by state (HolderState),
// the two readings of started work that waits without a slot, and the holders that rank below the
// first issue that waits for a slot. Those counts are the tick's record's (texts.SlotsReading),
// embedded, so the state and the tick notice carry one shape of them, and a count added to it
// reaches both. Line is the same reading as one sentence (SlotsLine), so `legion state` and its
// JSON body print one text; the tick notice states the counts as its record's fields and carries
// no Line (texts.SlotsReading).
//
// Every holder is a slot in use and in one of the five states, a P0 holder too, so InUse can be
// more than Cap and the five states add up to InUse. P0 is how many of the holders are P0: the
// holders admission treats as P0, which start and hold their slot outside the cap
// (Issue.StartsNow). It is counted by SlotHolders.Add, which counts HoldersOf's P0 into
// `admission.p0Holders`, so the two numbers are one count of one record, and it is never a count
// of the holders that the priority placing them in the line (PriorityOf) puts in the P0 band,
// which reads a tree root's too.
//
// WaitOnlyForSlot is reading (a): the members of the line's returned part that hold no slot and
// stand in no row of admission.blocked, a member released for a wait whose wait has ended among
// them although its kind stays waiting_on_issue until its promotion. StartedWithoutSlot is
// reading (b): every started issue before its review that holds no slot, its waits on other
// issues included: each member of the line's returned part that holds no slot, and each started
// parent that waits in awaiting_children holding none, which stands in no line.
type SlotsReading struct {
	texts.SlotsReading
	// Line is the reading as the one sentence SlotsLine writes, and nothing else writes.
	Line string `json:"line"`
}

// SlotsLineMember is a waiting line entry and whether it waits for a slot alone (blockers.SlotWaiters).
type SlotsLineMember struct {
	Entry      LineEntry
	WaitsAlone bool
}

// SlotHolder is an issue holding a slot, with its state and the time it entered it.
type SlotHolder struct {
	Issue Issue
	State HolderState
	Since *time.Time
}

// SlotsReadingOf is the slots reading of a project whose admission cap is cap, whose slot holders
// are holders, whose waiting line is line, in the line's own order, whose started parents that
// wait in awaiting_children holding no slot are waitingParents, and whose current delivery rank
// decision is decision, nil where the line has none. Every reader of the reading builds
// it here, the state projection and the admission pass's tick alike, so the text, the JSON and the
// tick notice give the same numbers. Every holder counts in InUse and in one of the five states,
// and P0 counts the holders that start outside the cap by the one rule that counts
// `admission.p0Holders` (SlotHolders.Add). The first issue that waits for a slot and the holders
// below it are the decision's (BelowFirstWaiting).
//
// Each count's oldest time is the oldest of its members' known times: a holder's is the time it
// entered its state (SlotHolder.Since), a member of the line's is the moment its work came back
// (LineEntry.Since), and a waiting parent's is the moment its wait on its children began
// (ChildrenWait.Since). Reading (a) counts returned members without slots whose WaitsAlone is
// true, regardless of kind: a member released for a wait whose wait has ended keeps the kind
// waiting_on_issue until its promotion. Reading (a) does not count waiting parents: their next
// start waits on their open children.
func SlotsReadingOf(cap int, holders []SlotHolder, line []SlotsLineMember, waitingParents []Issue, decision *RankDecision) SlotsReading {
	reading := SlotsReading{SlotsReading: texts.SlotsReading{InUse: len(holders), Cap: cap}}
	counts := map[HolderState]*StateCount{
		HolderWorking: &reading.Working, HolderStopped: &reading.Stopped, HolderPerson: &reading.Person,
		HolderIssue: &reading.Issue, HolderIdle: &reading.Idle,
	}
	var held SlotHolders
	for _, holder := range holders {
		held.Add(holder.Issue)
		if count, known := counts[holder.State]; known {
			countOne(count, holder.Since)
		}
	}
	reading.P0 = held.P0
	for _, member := range line {
		if member.Entry.Holds || member.Entry.Part != PartReturned {
			continue
		}
		since := KnownTime(member.Entry.Since)
		countOne(&reading.StartedWithoutSlot, since)
		if member.WaitsAlone {
			countOne(&reading.WaitOnlyForSlot, since)
		}
	}
	for _, parent := range waitingParents {
		var since *time.Time
		if parent.ChildrenWait != nil {
			since = KnownTime(parent.ChildrenWait.Since)
		}
		countOne(&reading.StartedWithoutSlot, since)
	}
	if decision != nil {
		reading.BelowFirstWaiting = &BelowFirstWaiting{First: decision.First}
		if decision.First != "" {
			below := make(map[string]bool, len(decision.Holders))
			for _, holder := range decision.Holders {
				below[holder.Issue] = holder.BelowFirst
			}
			for _, holder := range holders {
				if below[holder.Issue.Key] {
					reading.BelowFirstWaiting.Count++
				}
			}
		}
	}
	reading.Line = SlotsLine(reading)
	return reading
}

// countOne counts one more member of c whose time is at, nil where the record holds none, keeping
// the oldest known time.
func countOne(c *StateCount, at *time.Time) {
	c.Count++
	if at != nil && (c.Oldest == nil || at.Before(*c.Oldest)) {
		utc := at.UTC()
		c.Oldest = &utc
	}
}

// slotsLineMinute is how the slots line prints a time: UTC, to the minute.
const slotsLineMinute = "2006-01-02T15:04Z"

// SlotsLine is the slots reading as one sentence, the line `legion state` prints after its
// admission count line and the reading carries as Line:
//
//	slots: <inUse> of <cap> in use (<p0> P0): <n> working (oldest <t>), <n> stopped (oldest <t>), <n> person (oldest <t>), <n> issue (oldest <t>), <n> idle (oldest <t>). Started work without a slot: <n> wait only for a slot (oldest <t>), <n> in all (oldest <t>). <n> holders rank below <KEY>, which waits for a slot.
//
// The number of P0 holders follows the slots in use and is always printed, `(0 P0)` among them,
// as each of the five states prints its number when it is 0. Each of the five states prints its
// number and the oldest time in it. A count with no known time prints no oldest, a time prints as
// 2006-01-02T15:04Z, one holder reads "1 holder ranks below", where no current delivery rank
// decision orders the line the last sentence reads "The count of holders below the first waiting
// issue waits for Dispatch's delivery rank decision.", and where no issue waits for a slot it
// reads "No issue waits for a slot."
func SlotsLine(r SlotsReading) string {
	var line strings.Builder
	fmt.Fprintf(&line, "slots: %d of %d in use (%d P0): %s, %s, %s, %s, %s. ", r.InUse, r.Cap, r.P0,
		countSaid(r.Working, "working"), countSaid(r.Stopped, "stopped"), countSaid(r.Person, "person"),
		countSaid(r.Issue, "issue"), countSaid(r.Idle, "idle"))
	fmt.Fprintf(&line, "Started work without a slot: %s, %s. ", countSaid(r.WaitOnlyForSlot, "wait only for a slot"),
		countSaid(r.StartedWithoutSlot, "in all"))
	switch below := r.BelowFirstWaiting; {
	case below == nil:
		line.WriteString("The count of holders below the first waiting issue waits for Dispatch's delivery rank decision.")
	case below.First == "":
		line.WriteString("No issue waits for a slot.")
	case below.Count == 1:
		fmt.Fprintf(&line, "1 holder ranks below %s, which waits for a slot.", below.First)
	default:
		fmt.Fprintf(&line, "%d holders rank below %s, which waits for a slot.", below.Count, below.First)
	}
	return line.String()
}

// countSaid is one count as the slots line prints it: the number, what it counts, and the oldest
// time where the count has members and a time is known for one of them.
func countSaid(c StateCount, what string) string {
	if c.Count == 0 || c.Oldest == nil {
		return fmt.Sprintf("%d %s", c.Count, what)
	}
	return fmt.Sprintf("%d %s (oldest %s)", c.Count, what, c.Oldest.UTC().Format(slotsLineMinute))
}
