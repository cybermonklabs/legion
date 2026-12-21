//go:build natslive

package contextstate_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestInForceTakesEachChangeOnceByItsIdentity(t *testing.T) {
	registration := headValue()
	registration.Registration.Identity.Revision, registration.Change.Identity.Revision = nil, nil
	confirmation := headValue()
	confirmation.Registration.Identity.Revision, confirmation.Change.Identity.Revision = new(uint64(10)), new(uint64(10))
	confirmation.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: 10, Stream: stream(t, "old")}
	follow := confirmation
	follow.Change.Kind = listenerwire.CatchupChangeFollow
	follow.Change.Identity.Revision = nil
	follow.Change.ID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	replay := follow
	replay.Change.Identity.Revision = new(uint64(20))
	base := []listenerwire.CatchupResolutionRecord{{Seq: 10, Revision: 10, Head: &registration}, {Seq: 12, Revision: 12, Head: &confirmation}, {Seq: 20, Revision: 20, Head: &follow}, {Seq: 40, Revision: 40, Head: &replay}}
	cases := []struct {
		name     string
		records  []listenerwire.CatchupResolutionRecord
		at       uint64
		want     uint64
		accepted uint64
	}{
		{"(24b) at 30", base, 30, 20, 10},
		{"(24b) replay at 40", base, 40, 20, 10},
		{"creation record", []listenerwire.CatchupResolutionRecord{{Seq: 1, Revision: 1}}, 40, 0, 0},
	}
	witness := replay
	witness.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: witness.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: 10, Stream: stream(t, "old")}}
	cases = append(cases, struct {
		name     string
		records  []listenerwire.CatchupResolutionRecord
		at       uint64
		want     uint64
		accepted uint64
	}{"(24f) witness record with the revision written", append(append([]listenerwire.CatchupResolutionRecord{}, base...), listenerwire.CatchupResolutionRecord{Seq: 45, Revision: 45, Head: &witness}), 45, 20, 10})
	for _, name := range []string{"a null change revision at another source revision", "an aged-out request committed again under its change id"} {
		newer := follow
		cases = append(cases, struct {
			name     string
			records  []listenerwire.CatchupResolutionRecord
			at       uint64
			want     uint64
			accepted uint64
		}{name, append(append([]listenerwire.CatchupResolutionRecord{}, base...), listenerwire.CatchupResolutionRecord{Seq: 50, Revision: 50, Head: &newer}), 50, 50, 10})
	}
	loss, collect := replay, replay
	loss.Lost = "kept"
	collect.Collect = &listenerwire.CatchupHeadCollect{Keys: 2}
	markers := append(append([]listenerwire.CatchupResolutionRecord{}, base...), listenerwire.CatchupResolutionRecord{Seq: 41, Revision: 41, Head: &loss}, listenerwire.CatchupResolutionRecord{Seq: 42, Revision: 42, Head: &replay}, listenerwire.CatchupResolutionRecord{Seq: 43, Revision: 43, Head: &collect}, listenerwire.CatchupResolutionRecord{Seq: 44, Revision: 44})
	cases = append(cases, struct {
		name     string
		records  []listenerwire.CatchupResolutionRecord
		at       uint64
		want     uint64
		accepted uint64
	}{"loss mark, confirmation and collection record", markers, 44, 20, 10})
	cases = append(cases, struct {
		name     string
		records  []listenerwire.CatchupResolutionRecord
		at       uint64
		want     uint64
		accepted uint64
	}{"a confirmation whose own record left the stream", base[1:], 12, 0, 0}, struct {
		name     string
		records  []listenerwire.CatchupResolutionRecord
		at       uint64
		want     uint64
		accepted uint64
	}{"a replay whose own record left the stream", base[3:], 40, 0, 0})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := contextstate.InForceAt(c.records, c.at)
			if ok != (c.want != 0) || got.Seq != c.want {
				t.Fatalf("in force = %d, %v; want %d", got.Seq, ok, c.want)
			}
			if ok && (got.Head.Registration.Identity.Revision == nil || *got.Head.Registration.Identity.Revision != c.accepted) {
				t.Fatalf("registration identity = %+v, want revision %d", got.Head.Registration.Identity, c.accepted)
			}
			var reducer contextstate.Reducer
			for _, r := range c.records {
				if r.Seq <= c.at {
					reducer.Apply(r)
				}
			}
			forward, found := reducer.InForce()
			if found != ok || forward.Seq != got.Seq {
				t.Fatalf("forward = %d, %v; historical = %d, %v", forward.Seq, found, got.Seq, ok)
			}
		})
	}
}
