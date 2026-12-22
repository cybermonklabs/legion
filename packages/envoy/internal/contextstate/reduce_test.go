//go:build natslive

package contextstate_test

import (
	"slices"
	"strings"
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
	// A source that stores the follow's own record again lands it at another sequence under the same
	// bucket revision, its change revision still null: the same identity, so it takes no effect.
	cases = append(cases, struct {
		name     string
		records  []listenerwire.CatchupResolutionRecord
		at       uint64
		want     uint64
		accepted uint64
	}{"a physical replay of an own record, its null revision kept", append(append([]listenerwire.CatchupResolutionRecord{}, base[:3]...), listenerwire.CatchupResolutionRecord{Seq: 50, Revision: 20, Head: &follow}), 50, 20, 10})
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
	}{"a confirmation whose own record left the stream", base[1:], 12, 12, 10}, struct {
		name     string
		records  []listenerwire.CatchupResolutionRecord
		at       uint64
		want     uint64
		accepted uint64
	}{"a replay whose own record left the stream", base[3:], 40, 40, 10})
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

// A restore dropped the record at which registration B was committed, and kept the witness record
// that repeats it. B takes effect at the witness record, the pair the resolver's fourth row gives
// it, so the state in force there is B's, not that of the registration A before it, and a later
// record that repeats B changes nothing.
func TestARegistrationWhoseOwnRecordARestoreDroppedTakesEffectAtItsWitnessRecord(t *testing.T) {
	a := headValue()
	a.Registration.Identity.Revision, a.Change.Identity.Revision = nil, nil
	a.Registration.Accepted, a.Follows = []string{"alpha"}, []string{"alpha"}
	b := headValue()
	b.Registration.ID, b.Change.ID = strings.Repeat("b", 32), strings.Repeat("b", 32)
	b.Registration.Identity.Revision, b.Change.Identity.Revision = new(uint64(20)), new(uint64(20))
	b.Registration.Accepted, b.Follows = []string{"beta"}, []string{"beta"}
	dropped := native.ContextRetirementPair{Seq: 35, Stream: stream(t, "old")}
	b.Registration.ContextRetirementPair = &dropped
	b.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: b.Registration.Identity, ContextRetirementPair: dropped}
	records := []listenerwire.CatchupResolutionRecord{{Seq: 30, Revision: 10, Head: &a}, {Seq: 40, Revision: 25, Head: &b}}
	ev := evidence(b)
	ev.HeadRevision, ev.Again.HeadRevision = 25, 25
	ev.FirstSeq, ev.FirstSeqAgain, ev.Records = 30, 30, records
	if got := contextstate.ResolveRegistration(b.Registration, b.Registration.Identity, ev); got.Row != 4 || got.Pair == nil || got.Pair.Seq != 40 {
		t.Fatalf("B resolved to %+v (%s), want the fourth row's pair at 40", got.CatchupResolutionResult, got.Cause)
	}
	if contextstate.OwnRecord(&b, 25) {
		t.Fatal("B's witness record reads as B's own record")
	}
	before, ok := contextstate.InForceAt(records, 39)
	if !ok || before.Seq != 30 || before.Head.Registration.ID != a.Registration.ID || !slices.Equal(before.Head.Follows, []string{"alpha"}) {
		t.Fatalf("in force at 39 = %d, %v; want A at 30, following alpha", before.Seq, ok)
	}
	again := b
	again.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: b.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: 40, Stream: stream(t, "new")}}
	records = append(records, listenerwire.CatchupResolutionRecord{Seq: 45, Revision: 28, Head: &again})
	for _, at := range []uint64{40, 45} {
		got, ok := contextstate.InForceAt(records, at)
		if !ok || got.Seq != 40 || got.Head.Registration.ID != b.Registration.ID || !slices.Equal(got.Head.Follows, []string{"beta"}) {
			t.Fatalf("in force at %d = %d, %v; want B at 40, following beta", at, got.Seq, ok)
		}
	}
}

// A loss mark and a collection record carry no application, so neither takes effect, though it
// names a change identity other than the one in force; nor does a record that does not decode or
// that holds no head value.
func TestALossMarkACollectionRecordAndARecordWithNoHeadTakeNoEffect(t *testing.T) {
	inForce := headValue()
	inForce.Registration.Identity.Revision, inForce.Change.Identity.Revision = nil, nil
	for _, kind := range []string{"loss mark", "collection record", "undecoded record", "creation record"} {
		t.Run(kind, func(t *testing.T) {
			other := headValue()
			other.Change.ID, other.Change.Kind = strings.Repeat("c", 32), listenerwire.CatchupChangeFollow
			other.Change.Identity.Revision = new(uint64(20))
			record := listenerwire.CatchupResolutionRecord{Seq: 40, Revision: 25, Head: &other}
			switch kind {
			case "loss mark":
				other.Lost = listenerwire.CatchupLostKept
			case "collection record":
				other.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
			case "undecoded record":
				record.Corrupt = true
			case "creation record":
				record.Head = nil
			}
			records := []listenerwire.CatchupResolutionRecord{{Seq: 30, Revision: 10, Head: &inForce}, record}
			if got, ok := contextstate.InForceAt(records, 40); !ok || got.Seq != 30 {
				t.Fatalf("in force after the %s = %d, %v; want the registration at 30", kind, got.Seq, ok)
			}
		})
	}
}
