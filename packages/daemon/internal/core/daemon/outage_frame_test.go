package daemon_test

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/daemon"
)

// frameRows are outage rows the other issues of a project may leave before a step of one issue: no
// item open, an open item of their members, and one at the edge of its counters.
var frameRows = []daemon.OutageRow{
	{},
	{Item: 12, LastItem: 12, Members: foreignMembers, LastEffect: 90},
	{Item: math.MaxInt64, LastItem: math.MaxInt64, Members: foreignMembers[:1], LastEffect: math.MaxInt64},
}

const (
	breakFrame  = "the step from another outage row"
	breakChange = "the step changed the outage row"
)

// frameBreaks is how step breaks the outage row's frame (OutageFrame, Cores/Daemon/TableSpec.lean)
// over the fixed sequences' issue runs, where needs is the copy of NeedsOutage it is held to. Where
// needs does not hold, a step from each of frameRows must write the table it writes from the run's
// row, but for the row, answer the same effects, and leave that row as it was; and any step that
// changes the row must answer outage_join or end an entry that had joined an item. checked counts
// the events of each kind where needs does not hold.
func frameBreaks(step stepFunc, needs func(daemon.Table, daemon.TableEvent) bool) (breaks []string, checked map[daemon.TableEventKind]int) {
	checked = map[daemon.TableEventKind]int{}
	for _, start := range starts {
		for _, seed := range comparisonSeeds {
			l, ins := sequence(seed, start)
			tab := start
			for i, in := range ins {
				tab.Outage = in.Row
				e := in.Event
				next, effects := step(l, tab, e)
				where := fmt.Sprintf("seed %d from %+v, event %d (%s)", seed, start, i, e.Kind)
				if !needs(tab, e) {
					checked[e.Kind]++
					for _, o := range frameRows {
						from := tab
						from.Outage = o
						got, gotEffects := step(l, from, e)
						want := next
						want.Outage = o
						if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotEffects, effects) {
							breaks = append(breaks, fmt.Sprintf("%s: %s %+v answers %+v %+v, want %+v %+v",
								where, breakFrame, o, got, gotEffects, want, effects))
						}
					}
				}
				if !reflect.DeepEqual(next.Outage, tab.Outage) && !joins(effects) && !endsJoined(tab, next) {
					breaks = append(breaks, fmt.Sprintf("%s: %s from %+v to %+v with no outage_join and no end of a joined entry",
						where, breakChange, tab.Outage, next.Outage))
				}
				tab = next
			}
		}
	}
	return breaks, checked
}

func joins(effects []daemon.TableEffect) bool {
	for _, f := range effects {
		if f.Kind == daemon.OutageJoin {
			return true
		}
	}
	return false
}

// endsJoined says whether an entry of tab that joined an item is gone from next.
func endsJoined(tab, next daemon.Table) bool {
	for _, x := range tab.Entries {
		if _, held := find(next, x.ID); x.Outage != 0 && !held {
			return true
		}
	}
	return false
}

// outageEventOnly is a planted fault of NeedsOutage: it reads only the event, so it misses the end of
// an entry that joined an item, which leaves the item's members.
func outageEventOnly(_ daemon.Table, e daemon.TableEvent) bool {
	return e.Kind == daemon.TablePoint && e.Point == daemon.PointOutage
}

// Go's OutageFrame: a step where NeedsOutage does not hold neither reads nor writes the outage row,
// so the runner takes no lock on the row for it, and a step changes the row only where it answers
// outage_join or ends an entry that joined an item. The planted controls break each half and
// NeedsOutage itself, and the check reports each.
func TestNeedsOutageIsTheStepsFrame(t *testing.T) {
	t.Parallel()
	breaks, checked := frameBreaks(daemon.StepTable, daemon.Table.NeedsOutage)
	if len(breaks) > 0 {
		t.Fatalf("%d breaks of the outage row's frame, the first: %s", len(breaks), breaks[0])
	}
	for _, kind := range []daemon.TableEventKind{daemon.TableOpen, daemon.TableClose, daemon.TableMoot, daemon.TablePoint,
		daemon.TableOwnerCheck, "restart"} {
		if checked[kind] == 0 {
			t.Errorf("no fixed sequence has a %s event where NeedsOutage does not hold, so the frame is not checked there", kind)
		}
	}
	for _, c := range []struct {
		name  string
		step  stepFunc
		needs func(daemon.Table, daemon.TableEvent) bool
		want  string
	}{
		{"a step that writes the row on an open", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			next, effects := daemon.StepTable(l, tab, e)
			if e.Kind == daemon.TableOpen {
				next.Outage.LastEffect++
			}
			return next, effects
		}, daemon.Table.NeedsOutage, breakFrame},
		{"a step that opens an item at an outage point that joins nothing", func(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
			next, effects := daemon.StepTable(l, tab, e)
			if e.Kind == daemon.TablePoint && e.Point == daemon.PointOutage && !joins(effects) {
				next.Outage.LastItem++
			}
			return next, effects
		}, daemon.Table.NeedsOutage, breakChange},
		{"a NeedsOutage that reads only the event", daemon.StepTable, outageEventOnly, breakFrame},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			breaks, _ := frameBreaks(c.step, c.needs)
			for _, b := range breaks {
				if strings.Contains(b, c.want) {
					t.Logf("caught as planted: %s", b)
					return
				}
			}
			t.Fatalf("the frame check passed the planted fault, want a break %q; it reported %d others", c.want, len(breaks))
		})
	}
}

// The routed step's OutageFrame (WorkflowOutageFrame, Cores/Daemon/WorkflowProofs.lean): where
// NeedsOutage does not hold, StepWorkflow from each of frameRows writes the state it writes from the
// run's row, but for the row, answers the same effects and leaves that row, over the routed
// comparison's fixed cases and seeds. The planted controls, a route that writes the row at a core
// event and a NeedsOutage that reads only the event, are caught.
func TestWorkflowNeedsOutageIsTheStepsFrame(t *testing.T) {
	t.Parallel()
	breaks, checked := wfFrameBreaks(daemon.StepWorkflow, daemon.NeedsOutage)
	if len(breaks) > 0 {
		t.Fatalf("%d breaks of the routed step's outage frame, the first: %s", len(breaks), breaks[0])
	}
	for _, part := range []daemon.Part{daemon.PartWorkflow, daemon.PartTable} {
		if checked[string(part)] == 0 {
			t.Errorf("no fixed case or seed has a %s event where NeedsOutage does not hold", part)
		}
	}
	if checked[inAnItem] == 0 {
		t.Error("no fixed case or seed has an event where the issue's table holds an entry in an item, so NeedsOutage is never true but at an outage point")
	}
	for _, c := range []struct {
		name  string
		step  wfStepFunc
		needs func(daemon.WorkflowState, daemon.WorkflowEvent) bool
	}{
		{"a route that writes the row at a core event", func(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect) {
			next, effects := daemon.StepWorkflow(l, s, e)
			if e.Part == daemon.PartWorkflow {
				next.Table.Outage.LastItem++
			}
			return next, effects
		}, daemon.NeedsOutage},
		{"a NeedsOutage that reads only the event", daemon.StepWorkflow, func(_ daemon.WorkflowState, e daemon.WorkflowEvent) bool {
			return e.Part == daemon.PartTable && outageEventOnly(daemon.Table{}, e.Table)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			breaks, _ := wfFrameBreaks(c.step, c.needs)
			if len(breaks) == 0 {
				t.Fatal("the routed frame check passed the planted fault")
			}
			t.Logf("caught as planted: %s", breaks[0])
		})
	}
}

// inAnItem counts the routed events where NeedsOutage holds because the issue's table holds an entry
// in an item, not because the event is an outage point's.
const inAnItem = "in an item"

// wfFrameBreaks is how step breaks the routed step's outage frame over the routed comparison's fixed
// cases and seeds, where needs is the copy of NeedsOutage it is held to. checked counts the events of
// each part where needs does not hold, and under inAnItem those where it holds but at an outage
// point's event.
func wfFrameBreaks(step wfStepFunc, needs func(daemon.WorkflowState, daemon.WorkflowEvent) bool) (breaks []string, checked map[string]int) {
	checked = map[string]int{}
	walk := func(name string, l daemon.Limits, start daemon.WorkflowState, evs []daemon.WorkflowEvent) {
		s := start
		for i, e := range evs {
			next, effects := step(l, s, e)
			if needs(s, e) {
				if e.Part != daemon.PartTable || e.Table.Kind != daemon.TablePoint || e.Table.Point != daemon.PointOutage {
					checked[inAnItem]++
				}
			} else {
				checked[string(e.Part)]++
				for _, o := range frameRows {
					from := s
					from.Table.Outage = o
					got, gotEffects := step(l, from, e)
					want := next
					want.Table.Outage = o
					if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotEffects, effects) {
						breaks = append(breaks, fmt.Sprintf("%s, event %d (%s): the step from outage row %+v answers another state or effects",
							name, i, wfEventKind(e), o))
					}
				}
			}
			s = next
		}
	}
	for _, run := range []struct {
		name string
		run  func() (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent)
	}{
		{"wfFaultRun", wfFaultRun},
		{"wfRunAgainRun", wfRunAgainRun},
		{"wfStartPointRun(false)", func() (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent) { return wfStartPointRun(false) }},
		{"wfStartPointRun(true)", func() (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent) { return wfStartPointRun(true) }},
	} {
		l, start, evs := run.run()
		walk(run.name, l, start, evs)
	}
	for i := range uint64(wfSeedCount) {
		l, start, evs := generateWorkflow(wfSeedBase + i)
		walk(fmt.Sprintf("seed %d", wfSeedBase+i), l, start, evs)
	}
	return breaks, checked
}
