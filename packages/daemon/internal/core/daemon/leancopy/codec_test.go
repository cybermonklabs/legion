package leancopy

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
)

// What a step answers reads back as the table and effects it was written from, a nil list and an
// empty one alike as nil, the outage item's members among them as they fill and empty.
func TestDecodeStepReadsWhatEncodeStepWrote(t *testing.T) {
	t.Parallel()
	l := daemon.DefaultLimits()
	step := daemon.ID{Kind: "step", Subject: "LEG-7", Episode: 3}
	wait := daemon.ID{Kind: "wait", Subject: "w1", Episode: 1}
	var tab daemon.Table
	members := 0
	for _, e := range []daemon.TableEvent{
		daemon.OpenEvent(1_000, core.Open{Kind: "step", Subject: "LEG-7", Episode: 3, Owner: "LEG-1/architect", WorkLimit: core.DeliverBound}),
		daemon.OpenEvent(2_000, core.Open{Kind: "wait", Subject: "w1", Episode: 1, Owner: "LEG-1/architect", Until: 60_000}),
		daemon.PointEvent(121_000, step, daemon.PointWork),
		daemon.OwnerCheckEvent(121_000, step),
		daemon.PointEvent(1_950_000, wait, daemon.PointOutage),
		daemon.PointEvent(2_011_000, step, daemon.PointOutage),
		daemon.MootEvent(2_012_000, core.Moot{Kind: "wait", Subject: "w1", Episode: 1, By: core.Backlog}),
		daemon.CloseEvent(2_013_000, core.Close{Kind: "step", Subject: "LEG-7", Episode: 3, Outcome: core.Delivered}),
		{Kind: "restart", At: 2_014_000},
	} {
		next, effects := daemon.StepTable(l, tab, e)
		gotTable, gotEffects, err := DecodeStep(EncodeStep(next, effects))
		if err != nil {
			t.Fatalf("%s: %v", e.Kind, err)
		}
		if !reflect.DeepEqual(gotTable, next) || !reflect.DeepEqual(gotEffects, effects) {
			t.Fatalf("%s: read back %+v %+v, want %+v %+v", e.Kind, gotTable, gotEffects, next, effects)
		}
		r := leancodec.NewReader(EncodeEvent(e))
		if got := GetTableEvent(r); r.Done() != nil || !reflect.DeepEqual(got, e) {
			t.Fatalf("event read back as %+v (%v), want %+v", got, r.Done(), e)
		}
		members = max(members, len(next.Outage.Members))
		tab = next
	}
	if members != 2 || tab.Outage.Members != nil || tab.Outage.Item != 0 {
		t.Fatalf("the outage item held at most %d members and ends as %+v; want 2, then none and no item open", members, tab.Outage)
	}
	r := leancodec.NewReader(EncodeRun(l, tab))
	if gotLimits, gotTable := GetLimits(r), GetTable(r); r.Done() != nil || gotLimits != l || !reflect.DeepEqual(gotTable, tab) {
		t.Fatalf("run read back as %+v %+v (%v), want %+v %+v", gotLimits, gotTable, r.Done(), l, tab)
	}
}
