package mailrules

import (
	"cmp"
	"slices"
)

// NamesMax is how many replaced sessions a session names. The newest count.
const NamesMax = 1000

// Name is one session that was replaced, and when. BackBy is the change that led it back to the old path, and 0 without one.
type Name struct {
	Session string
	Since   int64
	BackBy  uint64
}

// Names holds the sessions that one session replaced, the newest first.
// LeftOut counts those beyond NamesMax, and LeftOutSince is when the newest of these was replaced.
// ClosedAt is the number of the entry that a handover covers, and 0 while the names are open.
type Names struct {
	Sessions     []Name
	LeftOut      uint64
	LeftOutSince int64
	ClosedAt     uint64
}

// TakenNames is a session that is taken over, and the names that it had itself.
type TakenNames struct {
	Session string
	Since   int64
	Behind  Names
}

// OpenNames lets a session that has signed in again take names.
func OpenNames(n Names) (next Names, write bool) {
	next = n
	next.ClosedAt = 0
	return next, n.ClosedAt != 0
}

// CloseNames keeps further names out, since the handover that follows gives away those that stand here now.
func CloseNames(n Names, entry uint64) Names {
	n.ClosedAt = entry
	return n
}

// NamesTaken is what became of the names. Open is false where they were closed: then nothing was taken.
// A handover to the taker of each session in Out has to end. Write is false where each name stood there already.
type NamesTaken struct {
	Names Names
	Out   []string
	Open  bool
	Write bool
}

// TakeNames adds the sessions of taken with all names behind them, and leaves out own and the oldest beyond NamesMax.
// Of a session that is named twice the newer name counts. What a taken session had left out itself counts once, with its name.
// Closed names mean that own was replaced itself, so the caller judges anew who reads.
func TakeNames(own string, n Names, taken []TakenNames) NamesTaken {
	if n.ClosedAt != 0 {
		return NamesTaken{Names: n}
	}
	next := n
	next.Sessions = make([]Name, 0, len(n.Sessions)+len(taken))
	at := make(map[string]int, len(n.Sessions)+len(taken))
	add := func(name Name) (newer bool) {
		if name.Session == own {
			return false
		}
		i, named := at[name.Session]
		if !named {
			at[name.Session] = len(next.Sessions)
			next.Sessions = append(next.Sessions, name)
			return true
		}
		held := &next.Sessions[i]
		if name.Since == held.Since {
			held.BackBy = max(held.BackBy, name.BackBy)
		}
		if name.Since <= held.Since {
			return false
		}
		*held = name
		return true
	}
	for _, name := range n.Sessions {
		add(name)
	}
	for _, each := range taken {
		if add(Name{Session: each.Session, Since: each.Since}) && each.Behind.LeftOut != 0 {
			next.LeftOut += each.Behind.LeftOut
			next.LeftOutSince = max(next.LeftOutSince, each.Behind.LeftOutSince)
		}
		for _, name := range each.Behind.Sessions {
			add(name)
		}
	}
	slices.SortStableFunc(next.Sessions, func(a, b Name) int { return cmp.Compare(b.Since, a.Since) })
	var out []string
	if len(next.Sessions) > NamesMax {
		for _, name := range next.Sessions[NamesMax:] {
			out = append(out, name.Session)
		}
		next.LeftOut += uint64(len(out))
		next.LeftOutSince = max(next.LeftOutSince, next.Sessions[NamesMax].Since)
		next.Sessions = next.Sessions[:NamesMax]
	}
	return NamesTaken{Names: next, Out: out, Open: true, Write: next.LeftOut != n.LeftOut || !slices.Equal(next.Sessions, n.Sessions)}
}

// NamesWentBack notes the change that led sessions back to the old path, so that nobody looks for their mail again.
func NamesWentBack(n Names, change uint64, sessions []string) (next Names, write bool) {
	next = n
	next.Sessions = slices.Clone(n.Sessions)
	for i := range next.Sessions {
		name := &next.Sessions[i]
		if name.BackBy < change && slices.Contains(sessions, name.Session) {
			name.BackBy = change
			write = true
		}
	}
	return next, write
}

// KeepsNames says that a look of this session judges no name for LeaveUnfinished.
// While the session's own last entry gives its mail away, each name leads past it, and its next list brings them all back.
func KeepsNames(last *ListEntry) bool {
	return last != nil && (last.Kind == "handover" || last.Kind == "move_end")
}
