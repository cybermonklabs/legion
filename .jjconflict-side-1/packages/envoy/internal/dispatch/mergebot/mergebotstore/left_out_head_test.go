package mergebotstore_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A left-out row's head is part of the group: a pass that leaves the same pull request out at a
// new head records a new row, and LastGroup answers that head, so a member of a split's half is
// told about the head the group read (mergebot.StagingDrop). A row stored before heads were kept
// reads back with no head.
func TestRecordGroupKeepsEachLeftOutHead(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	first := group(t, pool, "acme/widgets", day.Add(time.Hour))
	for i := range first.LeftOut {
		first.LeftOut[i].Head = "head-" + string(rune('a'+i))
	}
	record(t, s, first)
	got, found, err := s.LastGroup(t.Context(), first.Repo)
	if err != nil || !found || !sameGroup(got, first) {
		t.Fatalf("stored group = %+v, %t, %v; want %+v", got, found, err, first)
	}
	next := first
	next.ID = newID(t)
	next.Judgement = storetest.Judgement(t, pool, day.Add(2*time.Hour))
	next.PassAt = day.Add(2 * time.Hour)
	next.LeftOut = append(next.LeftOut[:0:0], next.LeftOut...)
	next.LeftOut[0].Head = "different-head"
	if inserted, err := s.RecordGroup(t.Context(), next); err != nil || !inserted {
		t.Fatalf("group with a new omitted head = %t, %v; want a new row", inserted, err)
	}
	got, found, err = s.LastGroup(t.Context(), first.Repo)
	if err != nil || !found || got.ID != next.ID || len(got.LeftOut) == 0 || got.LeftOut[0].Head != "different-head" {
		t.Fatalf("last group = %+v, %t, %v; want %s leaving #%d out at different-head", got, found, err, next.ID, next.LeftOut[0].Number)
	}
	if _, err := pool.Exec(t.Context(), `update merge_bot_groups set left_out = (select jsonb_agg(value - 'head') from jsonb_array_elements(left_out)) where repo = $1`, first.Repo); err != nil {
		t.Fatal(err)
	}
	got, found, err = s.LastGroup(t.Context(), first.Repo)
	if err != nil || !found || len(got.LeftOut) != len(first.LeftOut) {
		t.Fatalf("legacy group = %+v, %t, %v", got, found, err)
	}
	for _, left := range got.LeftOut {
		if left.Head != "" {
			t.Fatalf("legacy omitted head = %q, want empty", left.Head)
		}
	}
}
