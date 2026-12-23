package daemon_test

import (
	"math"
	"math/rand/v2"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
)

// The fixed seeds of the comparison; each draws its own limits and 400 events.
var comparisonSeeds = []uint64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

// The tables each fixed sequence starts from: the empty one, and one at the edge of its counters,
// where the outage item count passes the last int64 and wraps past 0, and effect identities wrap;
// and one where the count is the last int64 itself, so the next item is the least int64.
var starts = []daemon.Table{{}, {LastOutage: -1, LastEffect: math.MaxInt64 - 3}, {LastOutage: math.MaxInt64}}

const sequenceLength = 400

var (
	genKinds    = []string{"step", "notice", "wait"}
	genSubjects = []string{"LEG-1", "LEG-2", "LEG-3"}
	genOwners   = []string{"LEG-1/architect", "LEG-2/architect", ""}
	genBounds   = []core.Bound{core.StartBound, core.DeliverBound, "", "a bound no core names"}
	genOutcomes = []core.Outcome{core.Started, core.Delivered, core.Advanced, "woken", "task", "news", "new_wait", "saved", "", "published"}
	genBys      = []core.Withdrawal{core.EntrySuperseded, core.TaskWithdrawn, core.NoLongerWanted,
		core.Backlog, core.ProjectPause, core.RunEnd, core.NothingToTell, "task_stopped", "task stopped", "the reviewer answered", ""}
	// "controller" is a point word no rule names.
	genPoints = []daemon.Point{daemon.PointWork, daemon.PointAlert, daemon.PointOutage, "a point no entry has", "controller"}
)

// sequence is the limits and the events that seed draws, each from the table the events before it
// made from start. The events of start obligations come from a stream of their own, so the draws of
// the others stay as they were.
func sequence(seed uint64, start daemon.Table) (daemon.Limits, []daemon.TableEvent) {
	r := rand.New(rand.NewPCG(seed, seed^0x6532))
	l := genLimits(r)
	return l, genEvents(r, rand.New(rand.NewPCG(seed, seed^0x6533)), l, start, sequenceLength)
}

// genLimits draws the composed step's limits: the defaults, or small values (zero and odd ones, so
// s/2 truncates), now and then a negative or a huge one, so the copy's int64 arithmetic, its
// division and its wrap-around are compared too.
func genLimits(r *rand.Rand) daemon.Limits {
	if r.IntN(3) == 0 {
		return daemon.DefaultLimits()
	}
	f := func() core.Time {
		switch r.IntN(20) {
		case 0:
			return -core.Time(r.Int64N(1_000))
		case 1:
			return core.Time(math.MaxInt64 - r.Int64N(1_000))
		default:
			return core.Time(r.Int64N(5_000))
		}
	}
	return daemon.Limits{Runner: f(), Turn: f(), Start: f(), WorkStart: f(), WorkDeliver: f()}
}

// genEvents draws n events: opens of every bound, of an Until (past ones too), of no work limit and
// of episodes at or below their Highest; closes and moots of open entries, of episodes that ended and
// of ones never opened, by withdrawing events and others; point events of each point before, at and
// after it; owner checks before and after a work point and of identities with no entry; and events
// the table does not take, the words of a carried notice and of a restart among them (some after
// downtime past many points). After some of them it draws on held an event of a start obligation
// (genStartEvent). Runner time never goes back.
func genEvents(r, held *rand.Rand, l daemon.Limits, start daemon.Table, n int) []daemon.TableEvent {
	t := start
	at := core.Time(1_700_000_000_000 + r.Int64N(1_000_000))
	evs := make([]daemon.TableEvent, 0, n)
	for range n {
		e := genEvent(r, t, &at)
		evs = append(evs, e)
		t, _ = daemon.StepTable(l, t, e)
		if e, ok := genStartEvent(held, t, &at); ok {
			evs = append(evs, e)
			t, _ = daemon.StepTable(l, t, e)
		}
	}
	return evs
}

// genStartBys are the withdrawals a held start's obligation is drawn to end by: the four the workflow
// core moots one by, and backlog and project pause, leaf words the table still takes.
var genStartBys = []core.Withdrawal{core.EntrySuperseded, core.TaskWithdrawn, core.NoLongerWanted,
	core.RunEnd, core.Backlog, core.ProjectPause}

// genStartEvent draws, after one in twelve events, an event of the kind the workflow core opens for a
// busy agent's held start, as that core sends it: a fresh open under the start bound, or, of a start
// entry t holds, its close as started or its withdrawal.
func genStartEvent(r *rand.Rand, t daemon.Table, at *core.Time) (daemon.TableEvent, bool) {
	if r.IntN(12) != 0 {
		return daemon.TableEvent{}, false
	}
	*at += core.Time(r.Int64N(2_000))
	var held []daemon.ID
	for _, e := range t.Entries {
		if e.ID.Kind == "start" {
			held = append(held, e.ID)
		}
	}
	if len(held) == 0 || r.IntN(3) == 0 {
		id := daemon.ID{Kind: "start", Subject: pick(r, genSubjects), Episode: 1}
		for _, h := range t.Highest {
			if h.Kind == id.Kind && h.Subject == id.Subject {
				id.Episode = h.Episode + 1
			}
		}
		return daemon.OpenEvent(*at, core.Open{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
			Owner: pick(r, genOwners[:2]), WorkLimit: core.StartBound}), true
	}
	id := pick(r, held)
	if r.IntN(2) == 0 {
		return daemon.CloseEvent(*at, core.Close{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
			Outcome: core.Started}), true
	}
	return daemon.MootEvent(*at, core.Moot{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
		By: pick(r, genStartBys)}), true
}

func genEvent(r *rand.Rand, t daemon.Table, at *core.Time) daemon.TableEvent {
	*at += core.Time(r.Int64N(2_000))
	switch r.IntN(20) {
	case 0, 1, 2, 3:
		id := genID(r)
		o := core.Open{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, Owner: pick(r, genOwners),
			WorkLimit: pick(r, genBounds)}
		if r.IntN(4) == 0 {
			o.Until = *at + core.Time(r.Int64N(10_000_000)) - 1_000_000
		}
		return daemon.OpenEvent(*at, o)
	case 4, 5:
		id, _ := genRef(r, t)
		return daemon.CloseEvent(*at, core.Close{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
			Outcome: pick(r, genOutcomes)})
	case 6, 7:
		id, _ := genRef(r, t)
		return daemon.MootEvent(*at, core.Moot{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, By: pick(r, genBys)})
	case 8, 9, 10, 11, 12:
		id, e := genRef(r, t)
		p := pick(r, genPoints)
		if e != nil {
			if when := pointTime(r, *e, p); when > *at && when-*at < 100_000_000 {
				*at = when
			}
		}
		return daemon.PointEvent(*at, id, p)
	case 13, 14, 15:
		id, _ := genRef(r, t)
		return daemon.OwnerCheckEvent(*at, id)
	case 16, 17:
		id, _ := genRef(r, t)
		return daemon.TableEvent{Kind: "notice_carried", At: *at, Ref: id}
	case 18:
		if r.IntN(3) == 0 {
			*at += core.Time(r.Int64N(10_000_000))
		}
		return daemon.TableEvent{Kind: "restart", At: *at}
	default:
		id, _ := genRef(r, t)
		return daemon.TableEvent{Kind: "an event no rule names", At: *at, Ref: id}
	}
}

func genID(r *rand.Rand) daemon.ID {
	return daemon.ID{Kind: pick(r, genKinds), Subject: pick(r, genSubjects), Episode: r.Int64N(6) - 1}
}

// genRef is an entry of t, or now and then an identity t may hold no entry of.
func genRef(r *rand.Rand, t daemon.Table) (daemon.ID, *daemon.Entry) {
	if len(t.Entries) == 0 || r.IntN(5) == 0 {
		return genID(r), nil
	}
	e := t.Entries[r.IntN(len(t.Entries))]
	return e.ID, &e
}

// pointTime is a runner time near e's point p: just before it, at it, soon after or long after.
func pointTime(r *rand.Rand, e daemon.Entry, p daemon.Point) core.Time {
	when := e.OutagePoint
	switch p {
	case daemon.PointWork:
		when = e.WorkPoint
	case daemon.PointAlert:
		when = e.AlertPoint
	}
	switch r.IntN(4) {
	case 0:
		return when - 1
	case 1:
		return when
	case 2:
		return when + core.Time(r.Int64N(10_000))
	}
	return when + core.Time(r.Int64N(10_000_000))
}

func pick[T any](r *rand.Rand, xs []T) T {
	return xs[r.IntN(len(xs))]
}

func refOf(e daemon.TableEvent) daemon.ID {
	switch e.Kind {
	case daemon.TableOpen:
		return daemon.ID{Kind: e.Open.Kind, Subject: e.Open.Subject, Episode: e.Open.Episode}
	case daemon.TableClose:
		return daemon.ID{Kind: e.Close.Kind, Subject: e.Close.Subject, Episode: e.Close.Episode}
	case daemon.TableMoot:
		return daemon.ID{Kind: e.Moot.Kind, Subject: e.Moot.Subject, Episode: e.Moot.Episode}
	}
	return e.Ref
}

func find(t daemon.Table, id daemon.ID) (daemon.Entry, bool) {
	for _, e := range t.Entries {
		if e.ID == id {
			return e, true
		}
	}
	return daemon.Entry{}, false
}

func withdrawingBy(by core.Withdrawal) bool {
	return slices.Contains([]core.Withdrawal{core.EntrySuperseded, core.TaskWithdrawn,
		core.NoLongerWanted, core.Backlog, core.ProjectPause, core.RunEnd, core.NothingToTell}, by)
}
