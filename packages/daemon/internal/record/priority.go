package record

import "encoding/json"

type Priority uint8

const (
	NoPriority Priority = iota
	P0
	P1
	P2
	P3
)

func DispatchPriority(level *int) (Priority, bool) {
	if level == nil {
		return NoPriority, true
	}
	if *level < 0 || *level > 3 {
		return NoPriority, false
	}
	return P0 + Priority(*level), true
}

func (p Priority) Level() *int {
	if p < P0 || p > P3 {
		return nil
	}
	level := int(p - P0)
	return &level
}

func DecodePriority(raw []byte) (Priority, bool, error) {
	var level *int
	if err := json.Unmarshal(raw, &level); err != nil {
		return NoPriority, false, err
	}
	priority, read := DispatchPriority(level)
	return priority, read, nil
}

func (p Priority) String() string {
	switch p {
	case P0:
		return "P0"
	case P1:
		return "P1"
	case P2:
		return "P2"
	case P3:
		return "P3"
	}
	return ""
}

type Resolved struct {
	Priority Priority
	From     string
	Known    bool
}

// ShowPriority takes the priorities that Dispatch shows at revision seq of the issue, and says whether that changed the
// issue. The priorities of a newer revision stand.
func (i *Issue) ShowPriority(own Priority, resolved Resolved, seq int64) bool {
	if seq < i.PrioritySeq || i.Priority == own && i.Resolved == resolved && i.PrioritySeq == seq {
		return false
	}
	i.Priority, i.Resolved, i.PrioritySeq = own, resolved, seq
	return true
}

func (i *Issue) keepNewerPriority(recorded Issue) {
	if i.PrioritySeq < recorded.PrioritySeq {
		i.Priority, i.Resolved, i.PrioritySeq = recorded.Priority, recorded.Resolved, recorded.PrioritySeq
	}
}

func (i Issue) AdmissionPriority() Priority {
	if i.Resolved.Known {
		return i.Resolved.Priority
	}
	return i.Priority
}

func (i Issue) StartsNow() bool { return i.AdmissionPriority() == P0 }

type SlotHolders struct {
	Capped int
	P0     int
}

func HoldersOf(issues []Issue, slots []Slot) SlotHolders {
	startsNow := make(map[string]bool, len(issues))
	for i := range issues {
		startsNow[issues[i].Key] = issues[i].StartsNow()
	}
	var held SlotHolders
	for _, slot := range slots {
		if p0, known := startsNow[slot.Issue]; known {
			if p0 {
				held.P0++
			} else {
				held.Capped++
			}
		}
	}
	return held
}

func (h *SlotHolders) Add(issue Issue) {
	if issue.StartsNow() {
		h.P0++
		return
	}
	h.Capped++
}

func (h SlotHolders) Total() int { return h.Capped + h.P0 }
