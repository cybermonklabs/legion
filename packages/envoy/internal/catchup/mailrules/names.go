package mailrules

import (
	"cmp"
	"slices"
)

// NamesMax is how many replaced sessions a session names. The newest count.
const NamesMax = 1000

const takeoverOverMS = 60000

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

// TakenNames is a session that is taken over, and the names that it had itself. Stands says that its handover to the
// taker stands already, so what is behind it was counted before.
type TakenNames struct {
	Session string
	Since   int64
	Behind  Names
	Stands  bool
}

// OpenNames lets a session take names again once its own list stands after a handover, or where the handover never
// came, as LeftClosed says. Nobody has counted a name of unfinished that n lacks, since it came while
// n was closed: it goes in as the oldest, or counts in LeftOut and stands in out where there is no room. Without room one
// of stated is passed over, since TakeNames takes it. now is the time of the first name.
func OpenNames(own string, n Names, unfinished, stated []string, now int64) (next Names, out []string, write bool) {
	if n.ClosedAt == 0 {
		return n, nil, false
	}
	next = n
	next.ClosedAt, next.Sessions = 0, slices.Clone(n.Sessions)
	oldest := now
	if len(n.Sessions) != 0 {
		oldest = n.Sessions[len(n.Sessions)-1].Since
	}
	named := map[string]bool{own: true}
	for _, name := range n.Sessions {
		named[name.Session] = true
	}
	for _, session := range unfinished {
		if named[session] {
			continue
		}
		named[session] = true
		switch {
		case len(next.Sessions) < NamesMax:
			next.Sessions = append(next.Sessions, Name{Session: session, Since: oldest})
		case !slices.Contains(stated, session):
			out = append(out, session)
			next.LeftOut++
			next.LeftOutSince = max(next.LeftOutSince, oldest)
		}
	}
	return next, out, true
}

// CloseNames keeps further names out, since the handover that follows gives away those that stand here now. The caller
// writes names that are closed already once more, since LeftClosed goes by the time of the last write.
func CloseNames(n Names, entry uint64) Names {
	n.ClosedAt = entry
	return n
}

// LeftClosed says that the handover for which n was closed never came: the session's last entry is another one, its
// list or an end, or it has none, and n was written more than a minute before now, while no takeover runs that long.
// now is a time before n was read, and last was read after n, so that a handover that came late would stand there.
func LeftClosed(n Names, last *ListEntry, writtenAt, now int64) bool {
	return n.ClosedAt != 0 && (last == nil || last.Kind != "handover") && now-writtenAt > takeoverOverMS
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
// taken stands in the host's order, the newest first, so none of them counts as newer than one before it.
// Of a session that is named twice the newer name counts, and it keeps Led of the name that stood. Led of what is behind
// a taken session counts for nothing: its way was followed to that one.
// What a taken session had left out itself counts once: neither where its handover stands already, nor where the newest
// name behind it stands here, since a takeover that did not come to its handover has counted it then.
// A session of taken is never left out, whatever its age: the host's repeat would add it again and count somebody twice.
// A session of unfinished that n lacks comes back as the oldest, since a handover gives away the names alone.
// Full names take none of these: they have counted in LeftOut each one that they lack.
// Closed names mean that own was replaced itself, so the caller judges anew who reads.
func TakeNames(own string, n Names, taken []TakenNames, unfinished []string) NamesTaken {
	if n.ClosedAt != 0 {
		return NamesTaken{Names: n}
	}
	next := n
	next.Sessions = make([]Name, 0, len(n.Sessions)+len(taken))
	at := make(map[string]int, len(n.Sessions)+len(taken))
	add := func(name Name) {
		if name.Session == own {
			return
		}
		i, named := at[name.Session]
		if !named {
			at[name.Session] = len(next.Sessions)
			next.Sessions = append(next.Sessions, name)
			return
		}
		held := &next.Sessions[i]
		if name.Since == held.Since {
			held.BackBy = max(held.BackBy, name.BackBy)
		}
		if name.Since > held.Since {
			name.Led = held.Led
			*held = name
		}
	}
	for _, name := range n.Sessions {
		add(name)
	}
	stated, countedBefore, newest := make(map[string]bool, len(taken)), make(map[string]bool), int64(1<<63-1)
	for _, each := range taken {
		newest = min(newest, each.Since)
		stated[each.Session] = true
		counted := each.Stands || len(each.Behind.Sessions) != 0 && slices.ContainsFunc(n.Sessions, func(name Name) bool {
			return name.Session == each.Behind.Sessions[0].Session && name.Since == each.Behind.Sessions[0].Since
		})
		add(Name{Session: each.Session, Since: newest})
		if !counted && each.Behind.LeftOut != 0 {
			next.LeftOut += each.Behind.LeftOut
			next.LeftOutSince = max(next.LeftOutSince, each.Behind.LeftOutSince)
		}
		for _, name := range each.Behind.Sessions {
			if _, named := at[name.Session]; !named && counted {
				countedBefore[name.Session] = true
			}
			name.Led = false
			add(name)
		}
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
	var out []string
	room := NamesMax - len(stated)
	kept := next.Sessions[:0]
	for _, name := range next.Sessions {
		if !stated[name.Session] {
			if room <= 0 {
				out = append(out, name.Session)
				if !countedBefore[name.Session] {
					next.LeftOut++
					next.LeftOutSince = max(next.LeftOutSince, name.Since)
				}
				continue
			}
			room--
		}
		kept = append(kept, name)
	}
	next.Sessions = kept
	return NamesTaken{Names: next, Out: out, Open: true, Write: next.LeftOut != n.LeftOut || !slices.Equal(next.Sessions, n.Sessions)}
}

// StatedNames is how a request states sessions, the newest first. One that n has already keeps its time, so that a repeat
// changes nothing.
func StatedNames(n Names, sessions []string, now int64) []TakenNames {
	since := make(map[string]int64, len(n.Sessions))
	for _, name := range n.Sessions {
		since[name.Session] = name.Since
	}
	stated := make([]TakenNames, len(sessions))
	for i, session := range sessions {
		stated[i] = TakenNames{Session: session, Since: now}
		if stood, named := since[session]; named {
			stated[i].Since = stood
		}
	}
	return stated
}

// LeftOutOf is which of sessions a full n lacks. It has counted each of them in LeftOut, so a handover of theirs to the
// session that n belongs to has to end. While n is closed or has room, a session that it lacks was not left out.
func LeftOutOf(n Names, sessions []string) (out []string) {
	if n.ClosedAt != 0 || len(n.Sessions) < NamesMax {
		return nil
	}
	named := make(map[string]bool, len(n.Sessions))
	for _, name := range n.Sessions {
		named[name.Session] = true
	}
	for _, session := range sessions {
		if !named[session] {
			named[session] = true
			out = append(out, session)
		}
	}
	return out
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
		var first []TakenNames
		if len(n.Sessions) == 0 {
			first = []TakenNames{{Session: lacks[0], Since: now}}
		}
		n = TakeNames(own, n, first, lacks).Names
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
