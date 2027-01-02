package mailrules

import "slices"

const leavingAfterMS = 60000

// Leaving is the one group of names that a first look has found finished. Since is when it looked.
// At are their places in unfinished, rising from 0. So whoever changes unfinished other than by LeaveUnfinished and PutUnfinished drops the group.
type Leaving struct {
	Since int64
	At    []int
}

func (g *Leaving) has(place int) bool {
	if g == nil {
		return false
	}
	_, found := slices.BinarySearch(g.At, place)
	return found
}

// UnfinishedNames is unfinished after a look, with the group that then waits for its second look.
type UnfinishedNames struct {
	Names   []string
	Leaving *Leaving
	Write   bool
}

// LeaveUnfinished takes a name out only at the second of two looks that both find it finished, 60 seconds apart.
// A server that led a store before can still answer for some seconds, so one look can rest on values from before the name was put in.
// In look a finished name is true, and one that isn't finished is false and leaves the group. A name that the look hasn't judged is missing and stays in it.
// A name that is found finished while a group waits for its second look comes into the next one.
func LeaveUnfinished(unfinished []string, group *Leaving, look map[string]bool, now int64) UnfinishedNames {
	due := group != nil && now-group.Since >= leavingAfterMS
	names := make([]string, 0, len(unfinished))
	var held, found []int
	for place, name := range unfinished {
		finished, judged := look[name]
		noted := group.has(place)
		if noted && finished && due {
			continue
		}
		switch {
		case noted && (finished || !judged):
			held = append(held, len(names))
		case finished:
			found = append(found, len(names))
		}
		names = append(names, name)
	}
	var next *Leaving
	switch {
	case len(found) != 0 && (due || len(held) == 0):
		at := append(held, found...)
		slices.Sort(at)
		next = &Leaving{Since: now, At: at}
	case len(held) != 0:
		next = &Leaving{Since: group.Since, At: held}
	}
	same := (next == nil) == (group == nil) && (next == nil || next.Since == group.Since && slices.Equal(next.At, group.At))
	return UnfinishedNames{Names: names, Leaving: next, Write: !same || len(names) != len(unfinished)}
}

// PutUnfinished adds the names that are missing, at the end, and takes each of names out of the group.
// Its caller writes the record also where nothing changes, so that a look at the record from before is refused.
func PutUnfinished(unfinished []string, group *Leaving, names []string) ([]string, *Leaving) {
	next := slices.Clone(unfinished)
	at := make(map[string]int, len(unfinished)+len(names))
	for place, name := range unfinished {
		at[name] = place
	}
	again := make(map[int]bool, len(names))
	for _, name := range names {
		place, stands := at[name]
		if !stands {
			place = len(next)
			at[name], next = place, append(next, name)
		}
		again[place] = true
	}
	if group == nil {
		return next, nil
	}
	left := Leaving{Since: group.Since}
	for _, place := range group.At {
		if place < len(unfinished) && !again[place] {
			left.At = append(left.At, place)
		}
	}
	if len(left.At) == 0 {
		return next, nil
	}
	return next, &left
}
