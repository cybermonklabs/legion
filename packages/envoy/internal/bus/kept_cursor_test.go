package bus_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The drain cursor's body is read by both writers of a role's kept lane - the listener's walk,
// which is its only writer, and the handover Dispatch's outbox makes behind a keep of its own -
// so the numbers, the dead letter's reason and the tags they are written under are this
// package's, not either caller's. A tag that drifted would decode as zero, which reads as a lane
// drained to its start and leads every handover astray, so the encoding is pinned here: what a
// walk writes decodes back to itself, and a body written exactly as a walk writes it decodes to
// the numbers in it. A dead letter's claim carries each of the four values a walk writes, the two
// of a copy whose forward may have reached the holder among them; a forward's claim and a cursor
// with nothing claimed carry no dead_letter key at all, and a body with no dead_letter key decodes
// with no reason.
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

	// A walk that passed a copy over, or confirmed the one it forwarded, writes the cursor with
	// nothing claimed; a body with no claiming at all is the same cursor, and one with no
	// dead_letter, or an empty one, is a cursor whose claim is no dead letter's.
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

// A claim is one walk's hold on a role's lane, and both readers of the cursor judge it by the one
// rule: it is outstanding while it names a copy and is younger than KeptRoleClaimWindow. A claim
// at the window exactly belongs to a walk whose own context has ended, so the copy it named is
// free for the next walk; a cursor claiming nothing is never outstanding, whatever the clock
// says, and its clock is not even read, since the listener's walk counts the reads it makes of
// its own clock (cmd/listener/role_keep.go, walkKeptRole).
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

// A role's drain cursor is read back as the stream holds it: the body the listener's walk wrote,
// the sequence its next compare-and-swap must name, and the time the stream stored it, which is
// how old the claim it carries is. A lane no walk has written a cursor for is no error but the
// zero cursor, since every copy on such a lane is past it. A cursor is read in both forms, the
// public one and a private project's (private.<P>.<cursor subject>, D13), and the newer of the two
// is the cursor.
func TestReadKeptRoleCursorAnswersTheCursorTheStreamHolds(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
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

	private := contracts.PrivateSubject("PRIV", bus.KeptRoleCursorSubject(role))
	moved, err := json.Marshal(bus.KeptRoleCursor{Kept: 19})
	if err != nil {
		t.Fatalf("encode the cursor a walk of the private form writes: %v", err)
	}
	privateSeq, err := client.PublishCursorAt(ctx, private, moved, 0)
	if err != nil {
		t.Fatalf("write the cursor in the private form: %v", err)
	}
	read, err = client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read the cursor written in the private form: %v", err)
	}
	if want := (bus.KeptRoleCursor{Kept: 19}); read.Cursor != want || read.Sequence != privateSeq {
		t.Fatalf("the cursor read back as %+v at %d, want %+v at %d: the newer form's write is what counts", read.Cursor, read.Sequence, want, privateSeq)
	}
	back, err := client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), confirmed, next)
	if err != nil {
		t.Fatalf("write the cursor in the public form again: %v", err)
	}
	if read, err = client.ReadKeptRoleCursor(ctx, role); err != nil || read.Sequence != back {
		t.Fatalf("the cursor read back as %+v (%v), want the public form's newer write at %d", read, err, back)
	}
}
