package catchup

import (
	"fmt"
	"slices"
	"testing"
)

// A subject's index drops each record below the stream's first sequence, and drops everything when
// the stream's last sequence is below the last record it read, as a restore to an earlier sequence
// under the same identity leaves it.
func TestTheRecordIndexDropsWhatTheStreamNoLongerHolds(t *testing.T) {
	t.Parallel()
	records := &subjectRecords{scanned: 9, changes: map[string][]uint64{"old": {2}, "kept": {3, 7}}}
	records.prepare(4, 9)
	if _, held := records.changes["old"]; held || !slices.Equal(records.changes["kept"], []uint64{7}) || records.scanned != 9 {
		t.Fatalf("after the first sequence moved to 4 the index holds %v, scanned %d; want kept at 7 alone, scanned 9", records.changes, records.scanned)
	}
	records.prepare(4, 8)
	if len(records.changes) != 0 || records.scanned != 0 {
		t.Fatalf("after the last sequence fell to 8 the index holds %v, scanned %d; want nothing, scanned 0", records.changes, records.scanned)
	}
}

// The index holds at most recordIndexSubjects subjects and recordIndexEntries sequences, evicting
// the least recently searched subject other than the one being searched, and starts empty under
// another stream identity.
func TestTheRecordIndexBoundsItsSubjectsAndEntries(t *testing.T) {
	t.Parallel()
	x := newRecordIndex()
	for i := range recordIndexSubjects {
		x.subject("a", fmt.Sprintf("s%d", i))
	}
	x.subject("a", "s0")
	x.subject("a", "new")
	if _, held := x.subjects["s1"]; held || len(x.subjects) != recordIndexSubjects || x.subjects["s0"] == nil {
		t.Fatalf("the index holds %d subjects, s1 held %v, s0 held %v; want %d, s1 evicted and s0 kept", len(x.subjects), held, x.subjects["s0"] != nil, recordIndexSubjects)
	}

	x = newRecordIndex()
	small := x.subject("a", "small")
	x.resize("small", small, 1)
	large := x.subject("a", "large")
	x.resize("large", large, recordIndexEntries)
	if x.subjects["small"] != nil || x.subjects["large"] != large || x.entries != recordIndexEntries {
		t.Fatalf("after a subject filled the entries the index holds %d entries, small held %v; want %d, small evicted", x.entries, x.subjects["small"] != nil, recordIndexEntries)
	}

	if x.subject("b", "large") == large || len(x.subjects) != 1 || x.entries != 0 {
		t.Fatalf("another identity kept %d subjects and %d entries; want one new subject and no entries", len(x.subjects), x.entries)
	}
}
