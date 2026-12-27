//go:build catchupload

package loadrun

import (
	"bytes"
	"reflect"
	"testing"
)

func TestListRecordEncoding(t *testing.T) {
	id := [16]byte{1, 2, 3}
	want := listRecord{Identity: id, Looked: 4000, Expired: 8, Entries: []listItem{{Seq: 10, Direct: true, Project: 2}, {Seq: 4000, Project: 4}}}
	body, err := encodeList(want, 65536)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeList(body)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	for n := 0; n < len(body); n++ {
		if _, err := decodeList(body[:n]); err == nil {
			t.Fatalf("accepted truncation at %d", n)
		}
	}
	if _, err := encodeList(want, len(body)-1); err == nil {
		t.Fatal("accepted overfull list")
	}
	bad := want
	bad.Entries = []listItem{{Seq: 10}, {Seq: 9}}
	if _, err := encodeList(bad, 65536); err == nil {
		t.Fatal("accepted decreasing sequences")
	}
	if _, err := decodeList(append(bytes.Clone(body), 0)); err == nil {
		t.Fatal("accepted trailing bytes")
	}
}

func TestListPlaceNeverForgetsAConfirmation(t *testing.T) {
	old := listPlace{Floor: 5, Confirmed: []uint64{8, 12}}
	for _, row := range []struct {
		next  listPlace
		holds bool
	}{
		{listPlace{Floor: 8, Confirmed: []uint64{12}}, true},
		{listPlace{Floor: 12}, true},
		{listPlace{Floor: 4, Confirmed: []uint64{8, 12}}, false},
		{listPlace{Floor: 5, Confirmed: []uint64{12}}, false},
	} {
		if got := placeAdvances(old, row.next); got != row.holds {
			t.Fatalf("%+v -> %+v: %t", old, row.next, got)
		}
	}
	rec := listRecord{Looked: 20, Entries: []listItem{{Seq: 6}, {Seq: 8}, {Seq: 12}, {Seq: 18}}}
	got := advanceListPlace(old, rec, []uint64{6, 18})
	if got.Floor != 20 || len(got.Confirmed) != 0 {
		t.Fatalf("all handled: %+v", got)
	}
	got = advanceListPlace(listPlace{Floor: 5}, rec, []uint64{8, 18})
	if got.Floor != 5 || !reflect.DeepEqual(got.Confirmed, []uint64{8, 18}) {
		t.Fatalf("skipped unread entry: %+v", got)
	}
	body := encodeListPlace(listPlace{Identity: [16]byte{1}, Floor: 5, Confirmed: []uint64{8, 18}})
	p, err := decodeListPlace(body)
	if err != nil || p.Floor != 5 || !reflect.DeepEqual(p.Confirmed, []uint64{8, 18}) {
		t.Fatalf("place round trip: %+v %v", p, err)
	}
}
