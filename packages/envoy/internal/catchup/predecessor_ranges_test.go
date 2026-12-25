package catchup

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

const rangeHistories = 20000

// randomProgress is a progress of up to room unsent ranges over the sequences up to about 80, each
// apart from the next.
func randomProgress(r *rand.Rand, room int) listenerwire.CatchupPredecessorProgress {
	value := listenerwire.CatchupPredecessorProgress{MailboxStreamID: "m", Progress: r.Uint64N(4)}
	at := value.Progress
	for range r.IntN(room + 1) {
		first := at + 1 + r.Uint64N(3)
		last := first + r.Uint64N(3)
		value.Unsent = append(value.Unsent, listenerwire.CatchupUnsentRange{First: first, Last: last})
		at = last + 1
	}
	value.SentThrough = at + r.Uint64N(3)
	return value
}

func inRanges(ranges []listenerwire.CatchupUnsentRange, seq uint64) bool {
	return slices.ContainsFunc(ranges, func(r listenerwire.CatchupUnsentRange) bool { return r.First <= seq && seq <= r.Last })
}

// requireSends fails unless after is value with sends applied: no range holds a copy the read sent, a
// range holds each unsent copy it passed on the way to a frame above the old sent_through, from right
// after the last copy sent before it or that sent_through, and each sequence a stored range held, no
// copy counted as sent before enters a range but between the ranges of a merge, and the value
// encodes, which holds its ranges to their order and their bound.
func requireSends(t *testing.T, value, after listenerwire.CatchupPredecessorProgress, sends *predecessorSends, merges []rangeMerge) {
	t.Helper()
	if _, err := listenerwire.EncodeCatchup(after); err != nil {
		t.Fatalf("%+v after %+v: %+v does not encode: %v", value, sends, after, err)
	}
	if want := max(value.SentThrough, sends.through); after.SentThrough != want {
		t.Fatalf("%+v after %+v is sent through %d, want %d", value, sends, after.SentThrough, want)
	}
	owed := false
	for seq := after.SentThrough; seq > value.Progress; seq-- {
		in := inRanges(after.Unsent, seq)
		_, sent := slices.BinarySearch(sends.sent, seq)
		_, unsent := slices.BinarySearch(sends.unsent, seq)
		owed = (owed || unsent) && !sent && seq > value.SentThrough
		merged := slices.ContainsFunc(merges, func(m rangeMerge) bool { return m.low.Last < seq && seq < m.high.First })
		switch {
		case sent && in:
			t.Fatalf("%+v after %+v holds the sent copy %d in a range: %+v", value, sends, seq, after)
		case sent:
		case owed && !in, seq <= value.SentThrough && inRanges(value.Unsent, seq) && !in:
			t.Fatalf("%+v after %+v holds %d, unsent or below an unsent copy with none sent between, in no range: %+v", value, sends, seq, after)
		case seq <= value.SentThrough && in && !inRanges(value.Unsent, seq) && !merged:
			t.Fatalf("%+v after %+v took %d, sent before, into a range: %+v", value, sends, seq, after)
		}
	}
}

// The raise of a read's sends leaves in the unsent ranges what the service did not send and nothing
// the read sent, whatever the stored progress held; it merges stored ranges only where the sends do
// not fit, never over a copy the read sent, and no more than it needs; and the first frame of a page
// always fits.
func TestTheRaiseKeepsEachUnsentCopyInARangeAndNoSentOne(t *testing.T) {
	r := rand.New(rand.NewPCG(8632, 16))
	merged, refused := 0, 0
	for range rangeHistories {
		value := randomProgress(r, listenerwire.CatchupPredecessorProgressUnsentMax)
		sends := &predecessorSends{merges: true}
		first := r.IntN(4) == 0
		for seq := value.Progress + 1; seq < value.SentThrough+12; seq++ {
			switch r.IntN(5) {
			case 0:
				sends.framed(seq, false)
			case 1:
				sends.decided(seq, true)
				if r.IntN(4) == 0 {
					sends.framed(seq, true)
				}
			case 2:
				sends.decided(seq, true)
			}
			if first && sends.through != 0 {
				break
			}
		}
		if sends.through == 0 {
			continue
		}
		after, merges, changed := sends.raised(value)
		if !sends.fit(value) {
			if first {
				t.Fatalf("%+v has no room for its page's first frame %+v", value, sends)
			}
			if len(merges) != 0 {
				t.Fatalf("%+v merged %+v for %+v, which still does not fit", value, merges, sends)
			}
			refused++
			continue
		}
		requireSends(t, value, after, sends, merges)
		plain, _ := sends.applied(value)
		if want := max(0, len(plain.Unsent)-listenerwire.CatchupPredecessorProgressUnsentMax); len(merges) != want {
			t.Fatalf("%+v after %+v took %d merges, want %d", value, sends, len(merges), want)
		}
		if same := after.SentThrough == value.SentThrough && slices.Equal(after.Unsent, value.Unsent); changed == same {
			t.Fatalf("%+v after %+v reports changed %t as %+v", value, sends, changed, after)
		}
		if len(merges) != 0 {
			merged++
		}
	}
	if merged == 0 || refused == 0 {
		t.Fatalf("the histories met %d merges and %d sends past the bound, want both", merged, refused)
	}
}

// pageCase is one predecessor's page as the selection adds its records, with bodies of size 1 but a
// few of size 4.
type pageCase struct {
	entry inheritedEntry
	bytes int64
	taken int
	added map[uint64]uint64
	gone  []uint64
}

func (c *pageCase) record(r *rand.Rand, seq uint64, kind int) {
	switch kind {
	case 0:
		c.entry.passOver(seq)
	case 1, 2:
		item := kind == 2
		missing := uint64(0)
		if item || r.IntN(4) == 0 {
			if len(c.gone) > 0 {
				missing = c.gone[r.IntN(len(c.gone))]
			}
			if missing == 0 || missing > seq {
				missing, item = 0, false
			}
		}
		if item && r.IntN(3) > 0 {
			c.entry.passOver(seq)
		}
		size := int64(1)
		if r.IntN(8) == 0 {
			size = 4
		}
		c.entry.add(bus.SubjectMessage{Sequence: seq}, size, item, missing != 0 && !item, missing)
		c.bytes += size
		c.taken++
		c.added[seq] = missing
	}
}

// A page the selection ends goes out whole: with nothing changed since, the sends place each frame of
// it, the raise of them fits, and no page drops a copy that tells a gap whose missing sequence it
// passes, but where the unsent ranges have no room for that copy, which the entry then records as
// untold. Records come one to a batch, or, as a re-read recovers them, with a few below copies
// already selected. What is past the page's bytes is at most the copies of the last batch.
func TestASelectedPageGoesOutWholeAndPassesNoGapUntold(t *testing.T) {
	const pageBytes = 40
	r := rand.New(rand.NewPCG(8632, 6))
	ended, untold, past, merged := 0, 0, 0, 0
	for range rangeHistories {
		progress := randomProgress(r, listenerwire.CatchupPredecessorProgressUnsentMax)
		c := &pageCase{entry: inheritedEntry{progress: progress}, added: map[uint64]uint64{}}
		kinds := [][]int{{0, 1}, {0, 1, 1, 3}, {0, 1, 2, 3}, {1, 1, 1, 0, 3}}[r.IntN(4)]
		recovers := r.IntN(3) == 0
		full, batch := false, int64(0)
		var hidden []uint64
		for seq := progress.Progress + 1; seq < progress.Progress+110 && !full; seq++ {
			switch {
			case r.IntN(6) == 0:
				c.gone = append(c.gone, seq)
				continue
			case recovers && r.IntN(6) == 0:
				hidden = append(hidden, seq)
				continue
			}
			before := c.bytes
			if len(hidden) > 0 && r.IntN(4) == 0 {
				for _, seq := range hidden {
					c.record(r, seq, kinds[r.IntN(len(kinds))])
				}
				hidden = nil
			}
			c.record(r, seq, kinds[r.IntN(len(kinds))])
			batch = c.bytes - before
			c.bytes, c.taken, full = c.entry.trim(c.bytes, pageBytes, c.taken, math.MaxUint64)
		}
		e := &c.entry
		if len(e.copies) == 0 {
			continue
		}
		size := int64(0)
		for _, s := range e.sizes {
			size += s
		}
		if size != c.bytes || len(e.copies) != c.taken {
			t.Fatalf("the page counts %d bytes and %d copies, want %d and %d", c.bytes, c.taken, size, len(e.copies))
		}
		if full {
			ended++
		}
		if size > pageBytes {
			past++
			if size-batch > pageBytes {
				t.Fatalf("a page holds %v of %d bytes: more than its last batch, of %d, is past them", e.sizes, pageBytes, batch)
			}
		}
		lost := map[uint64]uint64{}
		for seq, missing := range c.added {
			if missing != 0 && seq > e.last && missing <= e.last {
				lost[seq] = missing
			}
		}
		if len(lost) != len(e.untold) {
			t.Fatalf("the page to %d of %+v passes the gaps %v and records %+v untold", e.last, progress, lost, e.untold)
		}
		for _, gap := range e.untold {
			untold++
			if lost[gap.seq] != gap.missing {
				t.Fatalf("the page to %d passes the gaps %v and records %+v untold", e.last, lost, e.untold)
			}
		}
		e.walk = newUnsentWalk(progress)
		for _, msg := range e.copies {
			item := e.items[msg.Sequence]
			walk, merges, ok := e.place(msg.Sequence, item)
			if !ok {
				t.Fatalf("the page %v of %+v, unsent %v, ends before %d at its sends", c.added, progress, e.sends.unsent, msg.Sequence)
			}
			e.walk, e.sends.merges = walk, merges
			e.sends.framed(msg.Sequence, item)
		}
		plain, _ := e.sends.applied(progress)
		if !slices.Equal(plain.Unsent, e.walk.value.Unsent) || plain.SentThrough != e.walk.value.SentThrough {
			t.Fatalf("the sends' walk ends at %+v, want %+v", e.walk.value, plain)
		}
		after, merges, _ := e.sends.raised(progress)
		requireSends(t, progress, after, &e.sends, merges)
		if len(merges) != 0 {
			merged++
		}
	}
	if ended == 0 || untold == 0 || past == 0 || merged == 0 {
		t.Fatalf("the pages met %d ends, %d untold gaps, %d pages past their bytes and %d merges, want each", ended, untold, past, merged)
	}
}
