package bus_test

import (
	"encoding/json"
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
		{bus.KeptRoleCursor{Kept: 11, DeadLetter: "lost_unconfirmed", Released: 12}, `{"kept":11,"claiming":0,"dead_letter":"lost_unconfirmed","released":12}`},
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
		if back != tc.written {
			t.Fatalf("the cursor decoded back as %+v, want the %+v it was written as", back, tc.written)
		}
	}

	for _, stored := range []string{`{"kept":7,"claiming":0}`, `{"kept":7}`, `{"kept":7,"claiming":0,"dead_letter":""}`} {
		var cursor bus.KeptRoleCursor
		if err := json.Unmarshal([]byte(stored), &cursor); err != nil {
			t.Fatalf("decode %s: %v", stored, err)
		}
		if want := (bus.KeptRoleCursor{Kept: 7}); cursor != want {
			t.Fatalf("%s decoded as %+v, want %+v", stored, cursor, want)
		}
	}
	var forward bus.KeptRoleCursor
	if err := json.Unmarshal([]byte(`{"kept":7,"claiming":8}`), &forward); err != nil {
		t.Fatalf("decode a forward's claim: %v", err)
	}
	if want := (bus.KeptRoleCursor{Kept: 7, Claiming: 8}); forward != want {
		t.Fatalf("a claim written with no dead_letter decoded as %+v, want %+v with no DeadLetter reason", forward, want)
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

func TestAKeptRoleCursorReadsBackTheClaimAWalkWrites(t *testing.T) {
	t.Parallel()
	const lost, refused = bus.KeptExpiryFinalReasonLost, bus.KeptExpiryFinalReasonRecipientRefused
	for _, tc := range []struct {
		name        string
		cursor      bus.KeptRoleCursor
		claimed     uint64
		reason      string
		unconfirmed bool
		terminal    uint64
	}{
		{"a loss's claim", bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: "lost"}, 7, lost, false, 7},
		{"a loss's claim of a forwarded copy", bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: "lost_unconfirmed"}, 7, lost, true, 7},
		{"a refusal's claim", bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: "recipient_refused"}, 7, refused, false, 7},
		{"a refusal's claim of a forwarded copy", bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: "recipient_refused_unconfirmed"}, 7, refused, true, 7},
		{"a loss's claim released", bus.KeptRoleCursor{Kept: 6, Released: 7, DeadLetter: "lost"}, 7, lost, false, 7},
		{"a loss's claim of a forwarded copy released", bus.KeptRoleCursor{Kept: 6, Released: 7, DeadLetter: "lost_unconfirmed"}, 7, lost, true, 7},
		{"a refusal's claim released", bus.KeptRoleCursor{Kept: 6, Released: 7, DeadLetter: "recipient_refused"}, 7, refused, false, 7},
		{"a refusal's claim of a forwarded copy released", bus.KeptRoleCursor{Kept: 6, Released: 7, DeadLetter: "recipient_refused_unconfirmed"}, 7, refused, true, 7},
		{"a claim on a cursor that also names a released copy", bus.KeptRoleCursor{Kept: 7, Claiming: 8, Released: 7, DeadLetter: "lost"}, 8, lost, false, 8},
		{"an expiry's claim", bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: "expired"}, 7, bus.KeptExpiryFinalReasonExpired, false, 0},
		{"an expiry's claim of a forwarded copy", bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: "expired_unconfirmed"}, 7, bus.KeptExpiryFinalReasonExpired, true, 0},
		{"a delivery mode's claim of a forwarded copy", bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: "delivery_mode_unconfirmed"}, 7, "delivery_mode", true, 0},
		{"a key conflict's claim released", bus.KeptRoleCursor{Kept: 6, Released: 7, DeadLetter: "key_conflict"}, 7, "key_conflict", false, 0},
		{"a claim for a reason no walk writes", bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: "retired"}, 7, "retired", false, 0},
		{"a claim for a reason no walk writes, of a forwarded copy", bus.KeptRoleCursor{Kept: 6, Released: 7, DeadLetter: "retired_unconfirmed"}, 7, "retired", true, 0},
		{"a forward's claim", bus.KeptRoleCursor{Kept: 6, Claiming: 7}, 7, "", false, 0},
		{"a forward given up unconfirmed", bus.KeptRoleCursor{Kept: 6, ForwardUnconfirmed: 7}, 0, "", false, 0},
		{"a loss's reason with no copy claimed", bus.KeptRoleCursor{Kept: 6, DeadLetter: "lost"}, 0, lost, false, 0},
		{"no claim", bus.KeptRoleCursor{Kept: 6}, 0, "", false, 0},
	} {
		if claimed := tc.cursor.ClaimedCopy(); claimed != tc.claimed {
			t.Errorf("%s: %+v claims the copy at %d, want %d", tc.name, tc.cursor, claimed, tc.claimed)
		}
		reason, unconfirmed := tc.cursor.DeadLetterReason()
		if reason != tc.reason || unconfirmed != tc.unconfirmed {
			t.Errorf("%s: %+v names the reason %q unconfirmed %t, want %q unconfirmed %t", tc.name, tc.cursor, reason, unconfirmed, tc.reason, tc.unconfirmed)
		}
		if written := bus.KeptRoleDeadLetterClaim(tc.reason, tc.unconfirmed); written != tc.cursor.DeadLetter {
			t.Errorf("%s: the claim for %q unconfirmed %t is written as %q, want %q", tc.name, tc.reason, tc.unconfirmed, written, tc.cursor.DeadLetter)
		}
		if terminal := tc.cursor.TerminalClaim(); terminal != tc.terminal {
			t.Errorf("%s: %+v claims the copy at %d for a loss or a refusal, want %d", tc.name, tc.cursor, terminal, tc.terminal)
		}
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
	if unwritten != (bus.StoredKeptRoleCursor{}) {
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
	if want := (bus.KeptRoleCursor{Kept: 17, Claiming: 18}); read.Cursor != want {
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
	if want := (bus.KeptRoleCursor{Kept: 18}); read.Cursor != want || read.Sequence != next {
		t.Fatalf("the cursor read back as %+v at %d, want %+v at %d: the newest write is what counts", read.Cursor, read.Sequence, want, next)
	}
	if read.Cursor.ClaimOutstanding(read.Written, time.Now) {
		t.Fatal("the confirmed cursor claims a copy, want a lane nothing holds")
	}
}
