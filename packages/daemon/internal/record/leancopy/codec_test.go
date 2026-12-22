package leancopy

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const codecSeed = 6532

// codecFacts is the facts of 200 seeds of the generator, as the copy reads them, after the zero
// value; codecWaits is Go's wait of each.
func codecFacts() ([]Facts, []record.CloseWait) {
	facts, waits := []Facts{{}}, []record.CloseWait{{}}
	for _, c := range closeCases() {
		if c.facts.Carried.Merged() {
			facts = append(facts, FactsOf(c.facts))
			waits = append(waits, record.CloseWaitOf(c.facts))
		}
	}
	for seed := uint64(codecSeed); seed < codecSeed+200; seed++ {
		f := newFactsGen(seed).facts()
		facts = append(facts, FactsOf(f))
		waits = append(waits, record.CloseWaitOf(f))
	}
	return facts, waits
}

func TestCodecAgreesWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	facts, waits := codecFacts()
	if err := leancodec.RoundTrip(Copy, KindFacts, facts, PutFacts, GetFacts, MarkFacts); err != nil {
		t.Errorf("Facts: %v", err)
	}
	if err := leancodec.RoundTrip(Copy, KindWait, waits, PutWait, GetWait, MarkWait); err != nil {
		t.Errorf("CloseWait: %v", err)
	}
}

// A Go writer and reader of the facts that agree with each other and swap Beneath and
// OpenChildren, which the copy passes to the wait alike: only the marks tell them from the copy,
// and the round trip names the first value.
func TestCodecAgreesWithLean_PlantedFault(t *testing.T) {
	t.Parallel()
	requireLean(t)
	t.Run("swapped_fields", func(t *testing.T) {
		put := func(w *leancodec.Writer, f Facts) {
			f.Beneath, f.OpenChildren = f.OpenChildren, f.Beneath
			PutFacts(w, f)
		}
		get := func(r *leancodec.Reader) Facts {
			f := GetFacts(r)
			f.Beneath, f.OpenChildren = f.OpenChildren, f.Beneath
			return f
		}
		facts := []Facts{{Beneath: []string{"LEG-2"}}}
		err := leancodec.RoundTrip(Copy, KindFacts, facts, put, get, MarkFacts)
		if err == nil {
			t.Fatal("the round trip passed a writer and reader of the facts that swap Beneath and OpenChildren")
		}
		if want := "value 0 of type 0"; !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "LEG-2#") {
			t.Fatalf("the round trip failed as %q, want it to name %q and the swapped field", err, want)
		}
	})
}

// TestCodecReadsWhatItWrites holds each reader to its writer in Go alone: what a reader reads
// writes the same bytes again, as nil and an empty list encode the same.
func TestCodecReadsWhatItWrites(t *testing.T) {
	t.Parallel()
	facts, waits := codecFacts()
	for i, f := range facts {
		var w, again leancodec.Writer
		PutFacts(&w, f)
		r := leancodec.NewReader(w.Bytes())
		got := GetFacts(r)
		PutFacts(&again, got)
		if err := r.Done(); err != nil || !bytes.Equal(again.Bytes(), w.Bytes()) {
			t.Fatalf("facts %d read back as %+v (%v), want %+v", i, got, err, f)
		}
	}
	for i, wait := range waits {
		var w, again leancodec.Writer
		PutWait(&w, wait)
		got, err := DecodeWait(w.Bytes())
		PutWait(&again, got)
		if err != nil || !bytes.Equal(again.Bytes(), w.Bytes()) {
			t.Fatalf("wait %d read back as %+v (%v), want %+v", i, got, err, wait)
		}
	}
}
