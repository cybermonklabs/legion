package leancopy

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
)

// What a step answers reads back as the table and effects it was written from, a nil list and an
// empty one alike as nil.
func TestDecodeStepReadsWhatEncodeStepWrote(t *testing.T) {
	t.Parallel()
	l := daemon.DefaultLimits()
	var tab daemon.Table
	technical := daemon.ID{Kind: "technical_read", Subject: "LEG-7/default/4/technical-read", Episode: 1}
	for _, e := range []daemon.TableEvent{
		daemon.OpenEvent(1_000, core.Open{Kind: "step", Subject: "LEG-7", Episode: 3, Owner: "LEG-1/architect", WorkLimit: core.DeliverBound}),
		daemon.OpenEvent(2_000, core.Open{Kind: "wait", Subject: "w1", Episode: 1, Owner: "LEG-1/architect", Until: 60_000}),
		daemon.PointEvent(121_000, daemon.ID{Kind: "step", Subject: "LEG-7", Episode: 3}, daemon.PointWork),
		daemon.OwnerCheckEvent(121_000, daemon.ID{Kind: "step", Subject: "LEG-7", Episode: 3}),
		daemon.MootEvent(130_000, core.Moot{Kind: "wait", Subject: "w1", Episode: 1, By: core.Backlog}),
		{Kind: "restart", At: 140_000},
		daemon.OpenEvent(141_000, core.Open{Kind: technical.Kind, Subject: technical.Subject, Episode: technical.Episode, WorkLimit: core.TechnicalReadBound}),
		daemon.PointEvent(1_941_000, technical, daemon.PointWork),
		{Kind: "retry_work", At: 1_941_000, Ref: technical},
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
		tab = next
	}
	r := leancodec.NewReader(EncodeRun(l, tab))
	if gotLimits, gotTable := GetLimits(r), GetTable(r); r.Done() != nil || gotLimits != l || !reflect.DeepEqual(gotTable, tab) {
		t.Fatalf("run read back as %+v %+v (%v), want %+v %+v", gotLimits, gotTable, r.Done(), l, tab)
	}
}
