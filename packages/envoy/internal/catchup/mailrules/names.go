package mailrules

import (
	"cmp"
	"math"
	"slices"
)

// NamesMax is how many replaced sessions a session names. The newest count.
const NamesMax = 1000

// Name is one session that was replaced, and when. BackBy is the change that led it back to the old path, and 0 without one.
// Led says that a call has followed its handovers to the session that names it. Without it a name is only what a host stated.
type Name struct {
	Session string
	Since   int64
	BackBy  uint64
	Led     bool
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

// TakeNames adds the sessions of taken, and leaves out own and the oldest beyond NamesMax.
// taken stands in the host's order, the newest first, so none of them counts as newer than one before it.
// Of a session that is named twice the newer name counts, and it keeps Led of the name that stood. Led of taken itself counts for nothing.
// A session of taken is never left out, whatever its age: the host's repeat would add it again and count somebody twice.
// A session of unfinished that n lacks comes back as the oldest, since a handover gives away the names alone.
// Full names take none of these: they have counted in LeftOut each one that they lack.
// Closed names take none at all. write is false where each name stood there already.
func TakeNames(own string, n Names, taken []Name, unfinished []string) (next Names, write bool) {
	if n.ClosedAt != 0 {
		return n, false
	}
	next = n
	next.Sessions = make([]Name, 0, len(n.Sessions)+len(taken))
	at := make(map[string]int, len(n.Sessions)+len(taken))
	add := func(name Name) {
		i, named := at[name.Session]
		switch {
		case name.Session == own:
		case !named:
			at[name.Session] = len(next.Sessions)
			next.Sessions = append(next.Sessions, name)
		case name.Since > next.Sessions[i].Since:
			name.Led = next.Sessions[i].Led
			next.Sessions[i] = name
		}
	}
	for _, name := range n.Sessions {
		add(name)
	}
	stated, newest := make(map[string]bool, len(taken)), int64(math.MaxInt64)
	for _, name := range taken {
		newest = min(newest, name.Since)
		name.Since, name.Led = newest, false
		add(name)
		stated[name.Session] = true
	}
	delete(stated, own)
	if len(n.Sessions) < NamesMax {
		for _, name := range n.Sessions {
			newest = min(newest, name.Since)
		}
		for _, session := range unfinished {
			add(Name{Session: session, Since: newest})
		}
	}
	slices.SortStableFunc(next.Sessions, func(a, b Name) int { return cmp.Compare(b.Since, a.Since) })
	room := NamesMax - len(stated)
	kept := next.Sessions[:0]
	for _, name := range next.Sessions {
		if !stated[name.Session] {
			if room <= 0 {
				next.LeftOut++
				next.LeftOutSince = max(next.LeftOutSince, name.Since)
				continue
			}
			room--
		}
		kept = append(kept, name)
	}
	next.Sessions = kept
	return next, !slices.Equal(next.Sessions, n.Sessions)
}

// NoteLed notes that the handovers of each session of led lead to own. One that n lacks comes back as the oldest, and at
// now where n has no name at all. Full names stay without it, since LeftOut counts it already. Closed names stay without
// it too, but nobody has counted it there: waits holds these, and they have to stay in unfinished until the names open.
func NoteLed(own string, n Names, led []string, now int64) (next Names, waits []string, write bool) {
	here := make(map[string]bool, len(led))
	for _, session := range led {
		here[session] = true
	}
	stands := make(map[string]bool, len(led))
	for _, name := range n.Sessions {
		if here[name.Session] {
			stands[name.Session] = true
			write = write || !name.Led
		}
	}
	lacks := slices.DeleteFunc(slices.Clone(led), func(session string) bool { return stands[session] })
	switch {
	case n.ClosedAt != 0:
		waits = lacks
	case len(lacks) != 0 && len(n.Sessions) < NamesMax:
		var first []Name
		if len(n.Sessions) == 0 {
			first = []Name{{Session: lacks[0], Since: now}}
		}
		n, _ = TakeNames(own, n, first, lacks)
		write = true
	}
	if !write {
		return n, waits, false
	}
	n.Sessions = slices.Clone(n.Sessions)
	for i := range n.Sessions {
		n.Sessions[i].Led = n.Sessions[i].Led || here[n.Sessions[i].Session]
	}
	return n, waits, true
}
