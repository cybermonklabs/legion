//go:build natslive

package contextstate_test

import (
	"bytes"
	"testing"

	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func encodeHead(t testing.TB, h listenerwire.CatchupContextHead) []byte {
	t.Helper()
	b, err := listenerwire.EncodeCatchup(h)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHeadUnchangedComparesARestoredHeadWithItsNewestRecord(t *testing.T) {
	cases := []struct {
		name string
		edit func(*listenerwire.CatchupContextHead, *listenerwire.CatchupContextHead)
		sync bool
		want bool
	}{
		// The first physical record, restored at 12, names the creation record's revision 11 as
		// the one its write expected; its collection record names 12.
		{"(24i) null first record and normalized collection", func(a, b *listenerwire.CatchupContextHead) {
			a.Registration.Identity.Revision, a.Change.Identity.Revision = nil, nil
			a.ExpectedRevision = 11
			b.Collect = &listenerwire.CatchupHeadCollect{Keys: 2}
			b.ExpectedRevision = 12
		}, true, true},
		{"sync not completed", func(_, _ *listenerwire.CatchupContextHead) {}, false, false},
		{"(24e3) earlier snapshot", func(_, b *listenerwire.CatchupContextHead) {
			b.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: b.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: 30, Stream: stream(t, "old")}}
		}, true, false},
		{"(24e3) later snapshot", func(a, b *listenerwire.CatchupContextHead) {
			a.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: a.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: 30, Stream: stream(t, "old")}}
			b.Registration.Witness = a.Registration.Witness
		}, true, true},
		{"confirmation position differs", func(a, b *listenerwire.CatchupContextHead) {
			a.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: 30, Stream: stream(t, "old")}
			b.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: 31, Stream: stream(t, "old")}
		}, true, false},
		{"a followed digest differs", func(_, b *listenerwire.CatchupContextHead) { b.Follows = []string{stream(t, "topic")} }, true, false},
		{"null revisions name different source revisions", func(a, b *listenerwire.CatchupContextHead) {
			a.Registration.Identity.Revision, a.Change.Identity.Revision = nil, nil
			b.Registration.Identity.Revision, b.Change.Identity.Revision = new(uint64(13)), new(uint64(13))
		}, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, b := headValue(), headValue()
			c.edit(&a, &b)
			before, record := encodeHead(t, a), encodeHead(t, b)
			savedBefore, savedRecord := bytes.Clone(before), bytes.Clone(record)
			got, err := contextstate.HeadUnchanged(before, 12, record, 14, c.sync)
			if err != nil || got != c.want {
				t.Fatalf("HeadUnchanged = %v, %v; want %v", got, err, c.want)
			}
			if !bytes.Equal(before, savedBefore) || !bytes.Equal(record, savedRecord) {
				t.Fatal("comparison changed its input bytes")
			}
		})
	}
	for _, side := range []string{"restored", "record"} {
		t.Run("invalid "+side, func(t *testing.T) {
			a, b := encodeHead(t, headValue()), encodeHead(t, headValue())
			if side == "restored" {
				a = []byte(`{"v":1}`)
			} else {
				b = []byte(`{"v":1}`)
			}
			if got, err := contextstate.HeadUnchanged(a, 12, b, 12, true); got || err == nil {
				t.Fatalf("invalid head proved unchanged: %v, %v", got, err)
			}
		})
	}
}
