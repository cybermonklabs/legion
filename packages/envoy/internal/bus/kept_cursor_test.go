package bus_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeptRoleCursorEncodesUnderTheTagsBothItsReadersExpect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		written bus.KeptRoleCursor
		body    string
	}{
		{bus.KeptRoleCursor{Kept: 11, Claiming: 12}, `{"kept":11,"claiming":12}`},
		{bus.KeptRoleCursor{Kept: 11, Claiming: 12, DeadLetter: "expired"}, `{"kept":11,"claiming":12,"dead_letter":"expired"}`},
		{bus.KeptRoleCursor{Kept: 11, Claiming: 12, DeadLetter: "delivery_mode"}, `{"kept":11,"claiming":12,"dead_letter":"delivery_mode"}`},
		{bus.KeptRoleCursor{Kept: 11, Claiming: 12, DeadLetter: "expired_unconfirmed"}, `{"kept":11,"claiming":12,"dead_letter":"expired_unconfirmed"}`},
		{bus.KeptRoleCursor{Kept: 11, Claiming: 12, DeadLetter: "delivery_mode_unconfirmed"}, `{"kept":11,"claiming":12,"dead_letter":"delivery_mode_unconfirmed"}`},
		{bus.KeptRoleCursor{Kept: 11, Gaps: []bus.KeptGap{{From: 3, Through: 5}, {From: 8, Through: 8}}}, `{"kept":11,"claiming":0,"gaps":[{"from":3,"through":5},{"from":8,"through":8}]}`},
		{bus.KeptRoleCursor{Kept: 11, Gaps: []bus.KeptGap{{From: 3, Through: 5, Unconfirmed: 4}}}, `{"kept":11,"claiming":0,"gaps":[{"from":3,"through":5,"unconfirmed":4}]}`},
		{bus.KeptRoleCursor{Kept: 11, Gaps: []bus.KeptGap{{Through: 9, Cursor: 7}}}, `{"kept":11,"claiming":0,"gaps":[{"through":9,"cursor":7}]}`},
	} {
		body, err := json.Marshal(tc.written)
		if err != nil {
			t.Fatalf("encode the cursor a walk writes, %+v: %v", tc.written, err)
		}
		if string(body) != tc.body {
			t.Fatalf("a walk's cursor %+v encodes as %s, want %s: the tags are what the lane's other reader decodes by", tc.written, body, tc.body)
		}
		var back bus.KeptRoleCursor
		if err := json.Unmarshal(body, &back); err != nil {
			t.Fatalf("decode the cursor a walk writes, %s: %v", body, err)
		}
		if !reflect.DeepEqual(back, tc.written) {
			t.Fatalf("the cursor decoded back as %+v, want the %+v it was written as", back, tc.written)
		}
	}

	for _, stored := range []string{`{"kept":7,"claiming":0}`, `{"kept":7}`, `{"kept":7,"claiming":0,"dead_letter":""}`} {
		var cursor bus.KeptRoleCursor
		if err := json.Unmarshal([]byte(stored), &cursor); err != nil {
			t.Fatalf("decode %s: %v", stored, err)
		}
		if want := (bus.KeptRoleCursor{Kept: 7}); !reflect.DeepEqual(cursor, want) {
			t.Fatalf("%s decoded as %+v, want %+v", stored, cursor, want)
		}
	}
	var forward bus.KeptRoleCursor
	if err := json.Unmarshal([]byte(`{"kept":7,"claiming":8}`), &forward); err != nil {
		t.Fatalf("decode a forward's claim: %v", err)
	}
	if want := (bus.KeptRoleCursor{Kept: 7, Claiming: 8}); !reflect.DeepEqual(forward, want) {
		t.Fatalf("a claim written with no dead_letter decoded as %+v, want %+v with no DeadLetter reason", forward, want)
	}
}

func TestALanesCursorSaysWhichKeptMessagesAreStillOwed(t *testing.T) {
	t.Parallel()
	const owed, done, unknown = bus.KeptOwed, bus.KeptDone, bus.KeptUnknown
	for _, row := range []struct {
		name   string
		cursor bus.KeptRoleCursor
		want   map[uint64]bus.KeptStanding
	}{
		{"a lane with no cursor", bus.KeptRoleCursor{}, map[uint64]bus.KeptStanding{1: owed, 20: owed}},
		{"no gap", bus.KeptRoleCursor{Kept: 20, Claiming: 21}, map[uint64]bus.KeptStanding{1: done, 20: done, 21: owed, 22: owed}},
		{"two gaps", bus.KeptRoleCursor{Kept: 20, Gaps: []bus.KeptGap{{From: 5, Through: 7}, {From: 12, Through: 12}}},
			map[uint64]bus.KeptStanding{1: done, 4: done, 5: owed, 6: owed, 7: owed, 8: done, 11: done, 12: owed, 13: done, 20: done, 21: owed}},
		{"a gap up to the cursor", bus.KeptRoleCursor{Kept: 20, Gaps: []bus.KeptGap{{From: 15, Through: 20}}}, map[uint64]bus.KeptStanding{14: done, 15: owed, 20: owed, 21: owed}},
		{"a gap whose start the unread record at 9 knows, and one behind it", bus.KeptRoleCursor{Kept: 30, Gaps: []bus.KeptGap{{Through: 12, Cursor: 9}, {From: 20, Through: 22}}},
			map[uint64]bus.KeptStanding{1: unknown, 9: unknown, 12: unknown, 13: done, 19: done, 20: owed, 22: owed, 23: done, 30: done, 31: owed}},
	} {
		for seq, want := range row.want {
			if got := row.cursor.Standing(seq); got != want {
				t.Errorf("%s: the message at %d stands as %d, want %d", row.name, seq, got, want)
			}
		}
	}
}

func TestAListenerOfTheReleaseBeforeGapsReadsACursorThatNamesThem(t *testing.T) {
	t.Parallel()
	body, err := json.Marshal(bus.KeptRoleCursor{Kept: 20, Claiming: 21, Gaps: []bus.KeptGap{{From: 5, Through: 8, Unconfirmed: 5}, {Through: 15, Cursor: 12}}})
	if err != nil {
		t.Fatal(err)
	}
	type formerCursor struct {
		Kept               uint64             `json:"kept"`
		Claiming           uint64             `json:"claiming"`
		DeadLetter         string             `json:"dead_letter,omitempty"`
		ForwardUnconfirmed uint64             `json:"forward_unconfirmed,omitempty"`
		EndID              string             `json:"end_id,omitempty"`
		Notice             bus.NoticeIdentity `json:"notice,omitzero"`
	}
	var former formerCursor
	if err := json.Unmarshal(body, &former); err != nil || former != (formerCursor{Kept: 20, Claiming: 21}) {
		t.Errorf("a listener that knows no gaps reads %s as %+v (%v), want its kept and claiming and nothing else", body, former, err)
	}
	var cursor bus.KeptRoleCursor
	if err := json.Unmarshal([]byte(`{"kept":20,"claiming":0,"gaps":[{"from":5,"through":8}]}`), &cursor); err != nil || cursor.Gaps[0].Unconfirmed != 0 {
		t.Errorf("a gap that names no forward decoded as %+v (%v), want none known", cursor, err)
	}
}

func TestACursorWithProgressFromAnOlderListenerStillOwesEachCopyItOwed(t *testing.T) {
	t.Parallel()
	notice := bus.KeptCopyExpiry{EventID: "dispatch-7", Role: "reviewer", Attempt: 1, DedupeKey: "dispatch-7", Sequence: 7, KeptAt: 1500, DroppedAt: 1700}
	body, err := json.Marshal(map[string]any{
		"kept": 4, "claiming": 0, "forward_unconfirmed": 12,
		"progress": map[string]any{"through": 9, "owed": []map[string]any{
			{"sequence": 5, "forward_unconfirmed": true},
			{"sequence": 7, "expiry_claim": "expired", "dropped_at": 1700, "dropped_with_holder": true,
				"expiry_notice": notice, "expiry_unconfirmed": true, "notice": bus.NoticeIdentity{Nonce: "nonce-7"}},
			{"sequence": 8},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var cursor bus.KeptRoleCursor
	if err := json.Unmarshal(body, &cursor); err != nil {
		t.Fatalf("decode the cursor an older listener wrote, %s: %v", body, err)
	}
	want := bus.KeptRoleCursor{Kept: 9, ForwardUnconfirmed: 12, Gaps: []bus.KeptGap{
		{From: 5, Through: 5, Deferred: true, Unconfirmed: 5},
		{From: 7, Through: 7, Deferred: true, Unconfirmed: 7, DeadLetter: "expired", Notice: bus.NoticeIdentity{Nonce: "nonce-7"},
			DroppedAt: 1700, DroppedWithHolder: true, Expiry: notice, ExpiryUnconfirmed: true},
		{From: 8, Through: 8, Deferred: true},
	}}
	if !reflect.DeepEqual(cursor, want) {
		t.Fatalf("%s decoded as %+v, want %+v: each copy it owed is a deferred gap and the cursor is past what it read", body, cursor, want)
	}
	const owed, done = bus.KeptOwed, bus.KeptDone
	for seq, standing := range map[uint64]bus.KeptStanding{4: done, 5: owed, 6: done, 7: owed, 8: owed, 9: done, 10: owed} {
		if got := cursor.Standing(seq); got != standing {
			t.Errorf("the message at %d stands as %d, want %d", seq, got, standing)
		}
	}
	if deferred := cursor.Deferred(); len(deferred) != 3 || deferred[0].Through != 5 || deferred[2].Through != 8 || !cursor.Defers(7) || cursor.Defers(6) {
		t.Errorf("the cursor defers %+v, want the copies at 5, 7 and 8 and not the one at 6", deferred)
	}
	again, err := json.Marshal(cursor)
	if err != nil {
		t.Fatal(err)
	}
	var back bus.KeptRoleCursor
	if err := json.Unmarshal(again, &back); err != nil || !reflect.DeepEqual(back, want) {
		t.Errorf("the cursor written again as %s decoded as %+v (%v), want %+v", again, back, err, want)
	}
	for _, broken := range []string{
		`{"kept":4,"progress":{"through":9,"owed":[]}}`,
		`{"kept":4,"progress":{"through":9,"owed":[{"sequence":8},{"sequence":5}]}}`,
		`{"kept":4,"progress":{"through":9,"owed":[{"sequence":4}]}}`,
		`{"kept":4,"progress":{"through":9,"owed":[{"sequence":10}]}}`,
	} {
		var read bus.KeptRoleCursor
		if err := json.Unmarshal([]byte(broken), &read); err == nil {
			t.Errorf("%s decoded as %+v, want an error: its owed copies are not in order within what it read", broken, read)
		}
	}
}

func TestAKeptRoleCursorsClaimIsOutstandingOnlyWhileItIsYoungerThanTheWindow(t *testing.T) {
	t.Parallel()
	stored := time.Now()
	claimed := bus.KeptRoleCursor{Kept: 4, Claiming: 5}
	for _, age := range []time.Duration{0, bus.KeptRoleClaimWindow - time.Millisecond} {
		if !claimed.ClaimOutstanding(stored, func() time.Time { return stored.Add(age) }) {
			t.Fatalf("a claim %s old is not outstanding, want it held: the walk that wrote it may be forwarding that copy now", age)
		}
	}
	for _, age := range []time.Duration{bus.KeptRoleClaimWindow, bus.KeptRoleClaimWindow + time.Minute} {
		if claimed.ClaimOutstanding(stored, func() time.Time { return stored.Add(age) }) {
			t.Fatalf("a claim %s old is outstanding, want it free: a walk cannot outlive %s, so the copy it claimed is the next walk's",
				age, bus.KeptRoleClaimWindow)
		}
	}

	unclaimed := bus.KeptRoleCursor{Kept: 4}
	reads := 0
	clock := func() time.Time {
		reads++
		return stored
	}
	if unclaimed.ClaimOutstanding(stored, clock) {
		t.Fatal("a cursor that claims nothing is outstanding, want a lane nothing holds")
	}
	if reads != 0 {
		t.Fatalf("a cursor that claims nothing read its caller's clock %d times, want none: a walk counts the reads of its own clock", reads)
	}
}

func TestReadKeptRoleCursorAnswersTheCursorTheStreamHolds(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	ctx := testwait.Context(t)
	const role = "cursor-reader"

	unwritten, err := client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read the cursor of a lane no walk has drained: %v", err)
	}
	if !reflect.DeepEqual(unwritten, bus.StoredKeptRoleCursor{}) {
		t.Fatalf("the cursor of a lane no walk has drained is %+v, want the zero cursor", unwritten)
	}

	before := time.Now()
	claimed, err := json.Marshal(bus.KeptRoleCursor{Kept: 17, Claiming: 18})
	if err != nil {
		t.Fatalf("encode the claim a walk writes: %v", err)
	}
	seq, err := client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), claimed, 0)
	if err != nil {
		t.Fatalf("write the cursor a walk claims with: %v", err)
	}

	read, err := client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read the cursor the walk wrote: %v", err)
	}
	if want := (bus.KeptRoleCursor{Kept: 17, Claiming: 18}); !reflect.DeepEqual(read.Cursor, want) {
		t.Fatalf("the cursor read back as %+v, want the %+v the walk wrote", read.Cursor, want)
	}
	if read.Sequence != seq {
		t.Fatalf("the cursor is at sequence %d, want the %d the write answered: the next compare-and-swap names it", read.Sequence, seq)
	}
	if read.Written.Before(before) || read.Written.After(time.Now()) {
		t.Fatalf("the stream stored the cursor at %s, want a time within the write: the claim's age is measured from it", read.Written)
	}
	if !read.Cursor.ClaimOutstanding(read.Written, time.Now) {
		t.Fatal("the claim just written is not outstanding, want the lane held by the walk that wrote it")
	}

	confirmed, err := json.Marshal(bus.KeptRoleCursor{Kept: 18})
	if err != nil {
		t.Fatalf("encode the cursor the walk confirms with: %v", err)
	}
	next, err := client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), confirmed, seq)
	if err != nil {
		t.Fatalf("confirm the copy the walk forwarded: %v", err)
	}
	read, err = client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read the cursor the walk confirmed with: %v", err)
	}
	if want := (bus.KeptRoleCursor{Kept: 18}); !reflect.DeepEqual(read.Cursor, want) || read.Sequence != next {
		t.Fatalf("the cursor read back as %+v at %d, want %+v at %d: the newest write is what counts", read.Cursor, read.Sequence, want, next)
	}
	if read.Cursor.ClaimOutstanding(read.Written, time.Now) {
		t.Fatal("the confirmed cursor claims a copy, want a lane nothing holds")
	}
}
