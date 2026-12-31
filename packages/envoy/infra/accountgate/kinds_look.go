package accountgate

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/natslayout"
)

// ClientsLook is what one reading of a hub's connections shows, one entry for each server that the
// StatefulSet declares, and the reader's own clock. It holds no name of a client and no address.
type ClientsLook struct {
	At      time.Time    `json:"at"`
	Servers []ServerLook `json:"servers"`

	reconnects time.Duration
}

// ServerLook is one server's part of a ClientsLook. A Silent server gave no whole answer, and nothing else
// of it is known. Now is its clock, and its list of ended connections is whole since EndedSince. Stores are
// the accounts that hold a stream there.
type ServerLook struct {
	Name       string        `json:"name"`
	Silent     bool          `json:"silent,omitempty"`
	Now        time.Time     `json:"now"`
	EndedSince time.Time     `json:"endedSince"`
	Copies     []LoginCopy   `json:"copies,omitempty"`
	Clients    []ClientCount `json:"clients,omitempty"`
	Stores     []string      `json:"stores,omitempty"`
}

// LoginCopy is one connection on which a copy of a login program answers the hub's sign-ins, or answered
// them until Ended. Kinds is its setting, as natslayout.ParseKinds reads it, and Native whether it offers
// native. An Unreadable one shows a setting that this release cannot read.
type LoginCopy struct {
	Program    string    `json:"program"`
	Kinds      string    `json:"kinds"`
	Native     bool      `json:"native"`
	Unreadable bool      `json:"unreadable,omitempty"`
	Started    time.Time `json:"started"`
	Ended      time.Time `json:"ended,omitzero"`
}

// ClientCount is how many open clients of one kind stand in one account. Kind is the one as which a login
// service admitted them, or one of the Client values.
type ClientCount struct {
	Kind    string `json:"kind"`
	Account string `json:"account"`
	Count   int    `json:"count"`
}

const (
	// ClientLoginService is the login service's own user of the hub's file.
	ClientLoginService = "login service"
	// ClientDaemonUser is the user of the hub's file that the daemons of the old path share.
	ClientDaemonUser = "legion-daemon"
	// ClientShared is every other user of the hub's file.
	ClientShared = "shared login"
	// ClientUnknown is a client of which the hub's servers do not say what admitted it.
	ClientUnknown = "unknown"
)

func (l ClientsLook) now() time.Time {
	now := time.Time{}
	for _, server := range l.Servers {
		if server.Now.After(now) {
			now = server.Now
		}
	}
	return cmp.Or(now, l.At)
}

func (l ClientsLook) silent() (names []string) {
	for _, server := range l.Servers {
		if server.Silent {
			names = append(names, server.Name)
		}
	}
	return names
}

func (l ClientsLook) copies() (copies []loginCopy) {
	for _, server := range l.Servers {
		for _, shown := range server.Copies {
			c := loginCopy{LoginCopy: shown, now: server.Now, reconnects: l.reconnects}
			c.setting.native = shown.Native
			var err error
			if c.setting.kinds, err = natslayout.ParseKinds(shown.Kinds); err != nil {
				c.Unreadable = true
			}
			copies = append(copies, c)
		}
	}
	return copies
}

func (l ClientsLook) running() []loginCopy {
	return slices.DeleteFunc(l.copies(), func(c loginCopy) bool { return !c.runs() })
}

func (l ClientsLook) shows(program string, s setting) bool {
	return l.showedWhere(program, s, loginCopy.runs)
}

func (l ClientsLook) showedWhere(program string, s setting, ran func(c loginCopy) bool) (showed bool) {
	for _, c := range l.copies() {
		if c.Program == program && ran(c) {
			if showed = !c.Unreadable && c.setting.shownAs(s); !showed {
				return false
			}
		}
	}
	return showed
}

func (l ClientsLook) everShowed(program string, s setting, since time.Time) bool {
	for _, server := range l.Servers {
		if whole := server.EndedSince.Add(l.reconnects); whole.After(since) {
			since = whole
		}
	}
	var moments []time.Time
	for _, c := range l.copies() {
		for _, at := range []time.Time{c.Started, c.gone()} {
			if c.Program == program && !at.Before(since) && !at.After(c.now) {
				moments = append(moments, at)
			}
		}
	}
	return l.shows(program, s) || slices.ContainsFunc(moments, func(at time.Time) bool {
		return l.showedWhere(program, s, func(c loginCopy) bool { return !c.Started.After(at) && (c.Ended.IsZero() || at.Before(c.gone())) })
	})
}

func (l ClientsLook) shortLists(since time.Time) (names []string) {
	for _, server := range l.Servers {
		if !server.Silent && server.EndedSince.After(since) {
			names = append(names, server.Name)
		}
	}
	return names
}

type loginCopy struct {
	LoginCopy
	setting    setting
	now        time.Time
	reconnects time.Duration
}

func (c loginCopy) runs() bool { return c.Ended.IsZero() || c.now.Before(c.gone()) }

func (c loginCopy) gone() time.Time {
	if c.Ended.IsZero() {
		return time.Time{}
	}
	return c.Ended.Add(c.reconnects)
}

func (c loginCopy) lastPlaced(kind string, own bool) (last time.Time, ever bool) {
	ended := cmp.Or(c.Ended, c.now)
	if c.Unreadable {
		return ended, true
	}
	return c.setting.kinds.LastPlaced(kind, own, c.Started, ended)
}

type setting struct {
	kinds          natslayout.Kinds
	native, shared bool
}

func (s setting) shownAs(other setting) bool {
	return s.native == other.native && natslayout.KindsWord(s.kinds) == natslayout.KindsWord(other.kinds)
}

func (s setting) same(other setting) bool { return s.shared == other.shared && s.shownAs(other) }

func (s setting) sameAt(other setting, at time.Time) bool {
	return s.shared == other.shared && s.native == other.native && !slices.ContainsFunc(natslayout.ChangingKinds(), func(kind string) bool {
		return s.of(kind, at).to(other.of(kind, at)) != unchanged
	})
}

func (s setting) String() string { return strings.TrimPrefix(natslayout.KindsWord(s.kinds), "kinds=") }

type standing struct {
	own   bool
	until time.Time
}

func (s setting) of(kind string, at time.Time) standing {
	placed := s.kinds.At(at)
	return standing{own: placed.Has(kind), until: placed.Until(kind)}
}

func (s standing) timed() bool { return !s.until.IsZero() }

func (s standing) settled(own bool) bool { return !s.timed() && s.own == own }

type change int

const (
	unchanged change = iota
	stays
	sooner
	forward
	back
	gone
)

func (s standing) to(next standing) change {
	switch moves := s.own != next.own; {
	case !moves && s.until.Equal(next.until):
		return unchanged
	case moves && next.timed():
		return gone
	case moves || next.timed() && !s.timed():
		if s.own {
			return back
		}
		return forward
	case next.timed() && next.until.Before(s.until):
		return sooner
	}
	return stays
}
