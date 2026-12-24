package record

import (
	"fmt"
	"strings"
	"time"
)

type StateCount struct {
	Count  int        `json:"count"`
	Oldest *time.Time `json:"oldest,omitempty"`
}

type BelowFirstWaiting struct {
	Count int    `json:"count"`
	First string `json:"first,omitempty"`
}

type SlotsReading struct {
	InUse              int                `json:"inUse"`
	Cap                int                `json:"cap"`
	P0                 int                `json:"p0"`
	Working            StateCount         `json:"working"`
	Stopped            StateCount         `json:"stopped"`
	Person             StateCount         `json:"person"`
	Issue              StateCount         `json:"issue"`
	Idle               StateCount         `json:"idle"`
	WaitOnlyForSlot    StateCount         `json:"waitOnlyForSlot"`
	StartedWithoutSlot StateCount         `json:"startedWithoutSlot"`
	BelowFirstWaiting  *BelowFirstWaiting `json:"belowFirstWaiting,omitempty"`
	Line               string             `json:"line"`
}

type SlotsLineMember struct {
	Entry      LineEntry
	WaitsAlone bool
}

type SlotHolder struct {
	Issue Issue
	State HolderState
	Since *time.Time
}

func SlotsReadingOf(cap int, holders []SlotHolder, line []SlotsLineMember, waitingParents []Issue, decision *RankDecision) SlotsReading {
	reading := SlotsReading{InUse: len(holders), Cap: cap}
	counts := map[HolderState]*StateCount{
		HolderWorking: &reading.Working, HolderStopped: &reading.Stopped, HolderPerson: &reading.Person,
		HolderIssue: &reading.Issue, HolderIdle: &reading.Idle,
	}
	var held SlotHolders
	for _, holder := range holders {
		held.Add(holder.Issue)
		if count, known := counts[holder.State]; known {
			count.add(holder.Since)
		}
	}
	reading.P0 = held.P0
	for _, member := range line {
		if member.Entry.Holds || member.Entry.Part != PartReturned {
			continue
		}
		since := KnownTime(member.Entry.Since)
		reading.StartedWithoutSlot.add(since)
		if member.WaitsAlone {
			reading.WaitOnlyForSlot.add(since)
		}
	}
	for _, parent := range waitingParents {
		var since *time.Time
		if parent.ChildrenWait != nil {
			since = KnownTime(parent.ChildrenWait.Since)
		}
		reading.StartedWithoutSlot.add(since)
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

func (c *StateCount) add(at *time.Time) {
	c.Count++
	if at != nil && (c.Oldest == nil || at.Before(*c.Oldest)) {
		utc := at.UTC()
		c.Oldest = &utc
	}
}

const slotsLineMinute = "2006-01-02T15:04Z"

func SlotsLine(r SlotsReading) string {
	var line strings.Builder
	fmt.Fprintf(&line, "slots: %d of %d in use (%d P0): %s, %s, %s, %s, %s. ", r.InUse, r.Cap, r.P0,
		r.Working.said("working"), r.Stopped.said("stopped"), r.Person.said("person"), r.Issue.said("issue"),
		r.Idle.said("idle"))
	fmt.Fprintf(&line, "Started work without a slot: %s, %s. ", r.WaitOnlyForSlot.said("wait only for a slot"),
		r.StartedWithoutSlot.said("in all"))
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

func (c StateCount) said(what string) string {
	if c.Count == 0 || c.Oldest == nil {
		return fmt.Sprintf("%d %s", c.Count, what)
	}
	return fmt.Sprintf("%d %s (oldest %s)", c.Count, what, c.Oldest.UTC().Format(slotsLineMinute))
}
