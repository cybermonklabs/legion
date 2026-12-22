package daemon_test

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/daemon/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

type stepFunc func(daemon.Limits, daemon.Table, daemon.TableEvent) (daemon.Table, []daemon.TableEffect)

// The Go table and its Lean copy (Cores/Daemon/Table.lean) agree on the whole next table and every
// effect after each event of the fixed sequences, from each start; each planted fault in the Go step
// makes them differ first at the first event where the fault answers otherwise than the step, and a
// change to the step that alters no behaviour makes them differ nowhere.
func TestStepAgreesWithLean(t *testing.T) {
	if !leanlink.Available {
		t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
	}
	for _, start := range starts {
		for _, seed := range comparisonSeeds {
			l, evs := sequence(seed, start)
			if i, diff := firstDifference(t, l, start, evs, daemon.StepTable); i >= 0 {
				t.Fatalf("seed %d from %+v: the Go step and its Lean copy differ first at %s", seed, start, diff)
			}
		}
	}
	for _, f := range plantedFaults() {
		t.Run(f.name, func(t *testing.T) {
			start, seed, want := firstChange(t, f.step)
			l, evs := sequence(seed, start)
			got, diff := firstDifference(t, l, start, evs, f.step)
			if got != want {
				t.Fatalf("seed %d from %+v: the faulted step first differs from the copy at event %d, want event %d, the first it changes\n%s",
					seed, start, got, want, diff)
			}
			t.Logf("the comparison failed as planted: %s", diff)
		})
	}
	t.Run("a change of no behaviour", func(t *testing.T) {
		for _, start := range starts {
			for _, seed := range comparisonSeeds {
				l, evs := sequence(seed, start)
				if i, diff := firstDifference(t, l, start, evs, inFreshLists); i >= 0 {
					t.Fatalf("seed %d from %+v: a step that answers in lists of its own differs from the copy at %s", seed, start, diff)
				}
			}
		}
	})
}

func TestTechnicalReadRetryAgreesWithLean(t *testing.T) {
	if !leanlink.Available {
		t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
	}
	const opened, due, retry = 200, 1_800_200, 1_860_200
	id := daemon.ID{Kind: string(core.TechnicalReadBound), Subject: "LEG-7/a/2/technical-read", Episode: 1}
	events := []daemon.TableEvent{
		daemon.OpenEvent(opened, core.Open{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
			WorkLimit: core.TechnicalReadBound}),
		daemon.PointEvent(due, id, daemon.PointWork),
		{Kind: "retry_work", At: due, Ref: id},
		daemon.PointEvent(retry-1, id, daemon.PointWork),
		daemon.PointEvent(retry, id, daemon.PointWork),
	}
	l := daemon.DefaultLimits()
	var start daemon.Table
	withoutRetry := func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
		if e.Kind == "retry_work" {
			return tab, nil
		}
		return daemon.StepTable(l, tab, e)
	}
	if i, diff := firstDifference(t, l, start, events, withoutRetry); i != 2 {
		t.Fatalf("comparison with retry disabled first differed at %d, want 2 (retry_work): %s", i, diff)
	}
	if i, diff := firstDifference(t, l, start, events, daemon.StepTable); i >= 0 {
		t.Fatalf("technical read retry differs at %s", diff)
	}
}

// The deep run's target: the comparison over sequences that new seeds draw.
func FuzzStepAgreesWithLean(f *testing.F) {
	f.Add(uint64(0x6532))
	f.Fuzz(func(t *testing.T, seed uint64) {
		if !leanlink.Available {
			t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
		}
		for _, start := range starts {
			l, evs := sequence(seed, start)
			if i, diff := firstDifference(t, l, start, evs, daemon.StepTable); i >= 0 {
				t.Fatalf("seed %d from %+v: the Go step and its Lean copy differ first at %s", seed, start, diff)
			}
		}
	})
}

// firstDifference runs evs through step and through the Lean copy, both from start, and compares the
// bytes of the whole next table and of the effects after each event. The bytes cannot tell a nil list
// from an empty one, so a Go list that is empty and not nil counts as a difference too. It answers the
// index of the first event at which they differ, -1 where none does, and there the first field of the
// table, or else of an effect, where they differ.
func firstDifference(t *testing.T, l daemon.Limits, start daemon.Table, evs []daemon.TableEvent, step stepFunc) (int, string) {
	t.Helper()
	h, err := leancopy.Table.Load(leancopy.EncodeRun(l, start))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	tab := start
	for i, e := range evs {
		next, effects := step(l, tab, e)
		got, err := h.Step(leancopy.EncodeEvent(e))
		if err != nil {
			t.Fatalf("event %d, %+v: %v", i, e, err)
		}
		if list := emptyNotNil(next, effects); list != "" {
			return i, fmt.Sprintf("event %d, %+v: the Go step answered %s as an empty list that is not nil", i, e, list)
		}
		if want := leancopy.EncodeStep(next, effects); !bytes.Equal(got, want) {
			d, err := stepDiffer(leancopy.DecodeStep, "Table", want, got)
			if err != nil {
				t.Fatalf("event %d, %+v: %v", i, e, err)
			}
			return i, fmt.Sprintf("event %d (%s): %s is %s in Go and %s in the copy, after %+v under %+v",
				i, e.Kind, d.field, d.goValue, d.leanValue, e, l)
		}
		tab = next
	}
	return -1, ""
}

// emptyNotNil names a list of the step's answer that is empty and not nil, "" where none is.
func emptyNotNil(t daemon.Table, effects []daemon.TableEffect) string {
	switch {
	case t.Entries != nil && len(t.Entries) == 0:
		return "the entries"
	case t.Highest != nil && len(t.Highest) == 0:
		return "the Highest list"
	case effects != nil && len(effects) == 0:
		return "the effects"
	}
	return ""
}

// firstChange is the first start, seed and event of the fixed sequences at which step answers
// otherwise than StepTable, given the same table.
func firstChange(t *testing.T, step stepFunc) (daemon.Table, uint64, int) {
	t.Helper()
	for _, start := range starts {
		for _, seed := range comparisonSeeds {
			l, evs := sequence(seed, start)
			tab := start
			for i, e := range evs {
				want, wantEffects := daemon.StepTable(l, tab, e)
				got, gotEffects := step(l, tab, e)
				if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotEffects, wantEffects) {
					return start, seed, i
				}
				tab = want
			}
		}
	}
	t.Fatal("no fixed sequence has an event this fault changes")
	return daemon.Table{}, 0, 0
}

// plantedFault is a faulted Go step.
type plantedFault struct {
	name string
	step stepFunc
}

func plantedFaults() []plantedFault {
	return []plantedFault{
		{"a restart drops an entry", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			if e.Kind == "restart" && len(tab.Entries) > 0 {
				tab.Entries = slices.Clone(tab.Entries[:len(tab.Entries)-1])
				if len(tab.Entries) == 0 {
					tab.Entries = nil
				}
				return tab, nil
			}
			return daemon.StepTable(l, tab, e)
		}},
		{"a work point moves the deadline of its entry", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			next, effects := daemon.StepTable(l, tab, e)
			for _, eff := range effects {
				if eff.Kind == daemon.AtWorkPoint {
					next.Entries = slices.Clone(next.Entries)
					for i := range next.Entries {
						if next.Entries[i].ID == eff.Ref {
							next.Entries[i].Deadline++
						}
					}
				}
			}
			return next, effects
		}},
		{"a moot by no withdrawing event ends its entry", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			if e.Kind == daemon.TableMoot && !withdrawingBy(e.Moot.By) {
				e.Moot.By = core.Backlog
			}
			return daemon.StepTable(l, tab, e)
		}},
		{"an open of no work limit makes an entry", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			if _, named := l.Work(e.Open.WorkLimit); e.Kind == daemon.TableOpen && e.Open.Until == 0 && !named {
				e.Open.WorkLimit = core.DeliverBound
			}
			return daemon.StepTable(l, tab, e)
		}},
		{"a moot by no withdrawing event is ignored in silence", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			if e.Kind == daemon.TableMoot && !withdrawingBy(e.Moot.By) {
				return tab, nil
			}
			return daemon.StepTable(l, tab, e)
		}},
		{"a close of an episode never opened is ignored", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			if _, held := find(tab, refOf(e)); e.Kind == daemon.TableClose && !held {
				return tab, nil
			}
			return daemon.StepTable(l, tab, e)
		}},
		{"the work point tells the owner before the step of its core", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			next, effects := daemon.StepTable(l, tab, e)
			for i, eff := range effects {
				if eff.Kind == daemon.AtWorkPoint {
					next.Entries = slices.Clone(next.Entries)
					for j := range next.Entries {
						if next.Entries[j].ID == eff.Ref {
							next.Entries[j].OwnerTold = true
							effects = slices.Clone(effects)
							effects[i] = daemon.TableEffect{ID: eff.ID, Kind: daemon.OwnerNotice, Ref: eff.Ref,
								To: next.Entries[j].Owner}
						}
					}
				}
			}
			return next, effects
		}},
		{"the outage item count wraps to 0", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			next, effects := daemon.StepTable(l, tab, e)
			if tab.LastOutage == -1 && next.LastOutage == 1 {
				next.Outage, next.LastOutage = 0, 0
				next.Entries = slices.Clone(next.Entries)
				for i := range next.Entries {
					if next.Entries[i].Outage == 1 {
						next.Entries[i].Outage = 0
					}
				}
				effects = slices.Clone(effects)
				for i := range effects {
					if effects[i].Kind == daemon.OutageJoin {
						effects[i].Item = 0
					}
				}
			}
			return next, effects
		}},
		{"the outage item count stops at the last int64", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			const maxInt64, minInt64 = 1<<63 - 1, -1 << 63
			next, effects := daemon.StepTable(l, tab, e)
			if tab.LastOutage == maxInt64 && next.LastOutage == minInt64 {
				next.Outage, next.LastOutage = maxInt64, maxInt64
				next.Entries = slices.Clone(next.Entries)
				for i := range next.Entries {
					if next.Entries[i].Outage == minInt64 {
						next.Entries[i].Outage = maxInt64
					}
				}
				effects = slices.Clone(effects)
				for i := range effects {
					if effects[i].Kind == daemon.OutageJoin {
						effects[i].Item = maxInt64
					}
				}
			}
			return next, effects
		}},
		{"the step answers no effects as an empty list that is not nil", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			next, effects := daemon.StepTable(l, tab, e)
			if effects == nil {
				effects = []daemon.TableEffect{}
			}
			return next, effects
		}},
	}
}

// inFreshLists answers StepTable's answer in lists of its own, each nil where StepTable's is: unlike
// the planted empty list that is not nil, it alters no behaviour.
func inFreshLists(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
	next, effects := daemon.StepTable(l, tab, e)
	next.Entries, next.Highest = slices.Clone(next.Entries), slices.Clone(next.Highest)
	return next, slices.Clone(effects)
}

// Each value of the table's types that the fixed sequences reach crosses to the copy and back marked
// as Cores/Codec.lean marks it, so the Go encoding and the copy's agree field by field.
func TestTableCodecRoundTrip(t *testing.T) {
	if !leanlink.Available {
		t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
	}
	var (
		limits   []daemon.Limits
		ids      []daemon.ID
		entries  []daemon.Entry
		highests []daemon.Highest
		tables   []daemon.Table
		events   []daemon.TableEvent
		effects  []daemon.TableEffect
	)
	for _, seed := range comparisonSeeds[:4] {
		l, evs := sequence(seed, starts[1])
		limits = append(limits, l)
		tab := starts[1]
		for i, e := range evs {
			next, effs := daemon.StepTable(l, tab, e)
			events = append(events, e)
			effects = append(effects, effs...)
			if i%50 == 0 {
				tables = append(tables, next)
				entries = append(entries, next.Entries...)
				for _, entry := range next.Entries {
					ids = append(ids, entry.ID)
				}
			}
			tab = next
		}
		highests = append(highests, tab.Highest...)
	}
	for _, err := range []error{
		leancodec.RoundTrip(leancopy.Table, leancopy.KindLimits, limits, leancopy.PutLimits, leancopy.GetLimits, leancopy.MarkLimits),
		leancodec.RoundTrip(leancopy.Table, leancopy.KindID, ids, leancopy.PutID, leancopy.GetID, leancopy.MarkID),
		leancodec.RoundTrip(leancopy.Table, leancopy.KindEntry, entries, leancopy.PutEntry, leancopy.GetEntry, leancopy.MarkEntry),
		leancodec.RoundTrip(leancopy.Table, leancopy.KindHighest, highests, leancopy.PutHighest, leancopy.GetHighest, leancopy.MarkHighest),
		leancodec.RoundTrip(leancopy.Table, leancopy.KindTable, tables, leancopy.PutTable, leancopy.GetTable, leancopy.MarkTable),
		leancodec.RoundTrip(leancopy.Table, leancopy.KindTableEvent, events, leancopy.PutTableEvent, leancopy.GetTableEvent, leancopy.MarkTableEvent),
		leancodec.RoundTrip(leancopy.Table, leancopy.KindTableEffect, effects, leancopy.PutTableEffect, leancopy.GetTableEffect, leancopy.MarkTableEffect),
	} {
		if err != nil {
			t.Error(err)
		}
	}
}
