package store_test

import (
	"crypto/sha256"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// writeEpoch is the moment every write of these rows is first sent at, on the caller's clock: the
// store reads no clock of its own, so each row says when it is.
var writeEpoch = time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC)

// The windows the proxy keys with (github_keyed.go): an open row joins a new identical write for 15
// minutes from its last send, and a sending row held longer than two minutes is held by nobody.
const (
	writeWindow = 15 * time.Minute
	writeHold   = 2 * time.Minute
)

// writeTimes is the moment now with the proxy's windows.
func writeTimes(now time.Time) store.GitHubWriteTimes {
	return store.GitHubWriteTimes{Now: now, Window: writeWindow, Hold: writeHold}
}

// writeKey is a key as the proxy makes one, the SHA-256 of what names the write.
func writeKey(what string) []byte {
	sum := sha256.Sum256([]byte(what))
	return sum[:]
}

// keyedWrite is one attempt of the write key names, with the attempt id and the holder given.
func keyedWrite(enrollment string, key []byte, attempt, holder string) store.GitHubWrite {
	return store.GitHubWrite{
		Attempt: attempt, Key: key, EnrollmentID: enrollment, Session: "00000000-0000-4000-8000-000000000001",
		Account: "acme", Method: "POST", Target: "/repos/acme/a/issues/7/comments", Class: "marker", Holder: holder,
	}
}

// attemptID is the 16 hex digits of attempt n, as the proxy draws one at random.
func attemptID(n int) string { return fmt.Sprintf("%016x", 0xa1000+n) }

// admit admits w at now and fails the row on an error.
func admit(t *testing.T, st *store.Store, w store.GitHubWrite, now time.Time) (bool, store.GitHubWriteRow) {
	t.Helper()
	admitted, open, err := st.AdmitGitHubWrite(t.Context(), w, writeTimes(now))
	if err != nil {
		t.Fatalf("admit attempt %s at %s: %v", w.Attempt, now.Format(time.TimeOnly), err)
	}
	return admitted, open
}

// rowState is the state the table holds for attempt.
func rowState(t *testing.T, st *store.Store, attempt string) string {
	t.Helper()
	row, err := st.ReadGitHubWrite(t.Context(), attempt)
	if err != nil {
		t.Fatalf("read attempt %s: %v", attempt, err)
	}
	return row.State
}

// TestAdmitIsAtomicForOneKey: twenty admissions of one key at the same moment, each on a
// connection of its own, admit exactly one attempt, and each of the other nineteen is answered that
// attempt's open row, sending. The table holds one row of the key. An insert that did not wait on
// the open index, or a read of the open row from a snapshot older than the winner's commit, admits
// two, or answers a loser with no row.
func TestAdmitIsAtomicForOneKey(t *testing.T) {
	st := storetest.Open(t)
	enrollment, key := uuid.NewString(), writeKey("twenty at once")
	type outcome struct {
		attempt  string
		admitted bool
		open     store.GitHubWriteRow
		err      error
	}
	outcomes := make([]outcome, 20)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range outcomes {
		wg.Go(func() {
			<-start
			w := keyedWrite(enrollment, key, attemptID(i), attemptID(100+i))
			admitted, open, err := st.AdmitGitHubWrite(t.Context(), w, writeTimes(writeEpoch))
			outcomes[i] = outcome{w.Attempt, admitted, open, err}
		})
	}
	close(start)
	wg.Wait()
	winner := ""
	for _, o := range outcomes {
		if o.err != nil {
			t.Fatalf("admit attempt %s: %v", o.attempt, o.err)
		}
		if o.admitted {
			if winner != "" {
				t.Fatalf("attempts %s and %s of one key were both admitted", winner, o.attempt)
			}
			winner = o.attempt
		}
	}
	if winner == "" {
		t.Fatal("no attempt of the key was admitted")
	}
	for _, o := range outcomes {
		if o.admitted {
			continue
		}
		if o.open.Attempt != winner || o.open.State != store.GitHubWriteSending {
			t.Errorf("attempt %s was answered the open row %q in state %q, want %s sending", o.attempt, o.open.Attempt, o.open.State, winner)
		}
	}
	var rows int
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from github_write_keys where key = $1`, key).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Errorf("the table holds %d rows of the key, want 1", rows)
	}
}

// TestSettledRowNoLongerBlocksTheKey: while an attempt is sending, an identical write is answered
// that attempt; once its holder settles it done, the same write is admitted as a new attempt, a
// deliberate repeat, and the first row keeps its answer. A unique index on the key that took no
// account of the state would hold the second admission off for good.
func TestSettledRowNoLongerBlocksTheKey(t *testing.T) {
	st := storetest.Open(t)
	enrollment, key := uuid.NewString(), writeKey("a comment, then the same comment again")
	first, second := keyedWrite(enrollment, key, attemptID(1), attemptID(11)), keyedWrite(enrollment, key, attemptID(2), attemptID(12))
	if admitted, _ := admit(t, st, first, writeEpoch); !admitted {
		t.Fatal("the first attempt was not admitted")
	}
	if admitted, open := admit(t, st, second, writeEpoch.Add(time.Second)); admitted || open.Attempt != first.Attempt {
		t.Fatalf("while the first attempt is sending, the second was admitted %t and answered %q; want it answered %s", admitted, open.Attempt, first.Attempt)
	}
	settled, err := st.SettleGitHubWrite(t.Context(), first.Attempt, first.Holder, store.GitHubWriteOutcome{
		State: store.GitHubWriteDone, Status: 201, Body: []byte(`{"id":1}`), ObjectURL: "https://api.github.com/repos/acme/a/issues/comments/1",
	})
	if err != nil || !settled {
		t.Fatalf("settle the first attempt done = %t, %v", settled, err)
	}
	if admitted, open := admit(t, st, second, writeEpoch.Add(2*time.Second)); !admitted {
		t.Fatalf("after the first attempt was settled done, the same write was answered %q in state %q, want it admitted", open.Attempt, open.State)
	}
	row, err := st.ReadGitHubWrite(t.Context(), first.Attempt)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != store.GitHubWriteDone || row.AnswerStatus != 201 || string(row.AnswerBody) != `{"id":1}` || row.ObjectURL == "" {
		t.Errorf("the first attempt's row reads %q %d %q %q, want done 201 with its answer", row.State, row.AnswerStatus, row.AnswerBody, row.ObjectURL)
	}
	if state := rowState(t, st, second.Attempt); state != store.GitHubWriteSending {
		t.Errorf("the second attempt is %q, want sending", state)
	}
}

// TestABodylessDoneRowAnswersAnIdenticalWrite: an attempt GitHub answered 2xx with no body (a
// dispatch's 204), settled done with a kept body of no bytes, answers an identical write inside
// the window with that row rather than admitting a new attempt, since an answer of no body may
// never have reached gh; past the window the write is a new attempt. A done row whose answer had a
// body, and one whose body was too large to keep (none kept), close their key as before.
func TestABodylessDoneRowAnswersAnIdenticalWrite(t *testing.T) {
	st := storetest.Open(t)
	enrollment := uuid.NewString()
	for i, row := range []struct {
		name     string
		status   int
		body     []byte
		answered bool
	}{
		{"a 204 of no body", 204, []byte{}, true},
		{"a 201 with its body", 201, []byte(`{"id":1}`), false},
		{"a 201 whose body was too large to keep", 201, nil, false},
	} {
		key := writeKey(row.name)
		first := keyedWrite(enrollment, key, attemptID(10*i+1), attemptID(10*i+2))
		if admitted, _ := admit(t, st, first, writeEpoch); !admitted {
			t.Fatalf("%s: the first attempt was not admitted", row.name)
		}
		if settled, err := st.SettleGitHubWrite(t.Context(), first.Attempt, first.Holder, store.GitHubWriteOutcome{State: store.GitHubWriteDone, Status: row.status, Body: row.body}); err != nil || !settled {
			t.Fatalf("%s: settle done = %t, %v", row.name, settled, err)
		}
		again := keyedWrite(enrollment, key, attemptID(10*i+3), attemptID(10*i+4))
		admitted, open := admit(t, st, again, writeEpoch.Add(writeWindow-time.Second))
		if admitted == row.answered {
			t.Errorf("%s: inside the window the identical write was admitted %t, want %t", row.name, admitted, !row.answered)
		}
		if row.answered && (open.Attempt != first.Attempt || open.State != store.GitHubWriteDone || open.AnswerStatus != row.status || open.AnswerBody == nil || len(open.AnswerBody) != 0) {
			t.Errorf("%s: the identical write was answered %q %q %d %q, want %s done %d with a body of no bytes",
				row.name, open.Attempt, open.State, open.AnswerStatus, open.AnswerBody, first.Attempt, row.status)
		}
		if !row.answered {
			continue
		}
		later := keyedWrite(enrollment, key, attemptID(10*i+5), attemptID(10*i+6))
		if admitted, open := admit(t, st, later, writeEpoch.Add(writeWindow+time.Second)); !admitted {
			t.Errorf("%s: past the window the identical write was answered %q %q, want it admitted", row.name, open.Attempt, open.State)
		}
	}
}

// TestAdmitPrunesRowsOverADay: an admission deletes at most 100 rows first sent over a day before
// its moment, the oldest first, and none younger: of 150 rows sent 25 hours before and 5 sent 23
// hours before, one admission leaves 50 and 5, and a second leaves none and 5.
func TestAdmitPrunesRowsOverADay(t *testing.T) {
	st := storetest.Open(t)
	enrollment := uuid.NewString()
	for i := range 155 {
		age := 25 * time.Hour
		if i >= 150 {
			age = 23 * time.Hour
		}
		w := keyedWrite(enrollment, writeKey(fmt.Sprint("old write ", i)), attemptID(i), attemptID(1000+i))
		if admitted, _ := admit(t, st, w, writeEpoch.Add(-age)); !admitted {
			t.Fatalf("old write %d was not admitted", i)
		}
	}
	count := func(age time.Duration) int {
		var n int
		if err := st.Pool.QueryRow(t.Context(), `select count(*) from github_write_keys where first_sent = $1`, writeEpoch.Add(-age)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, step := range []struct {
		name               string
		over, under, fresh int
	}{
		{"the first admission", 50, 5, 1},
		{"the second admission", 0, 5, 2},
	} {
		w := keyedWrite(enrollment, writeKey(step.name), attemptID(5000+step.fresh), attemptID(6000+step.fresh))
		if admitted, _ := admit(t, st, w, writeEpoch); !admitted {
			t.Fatalf("%s was not admitted", step.name)
		}
		if over, under, fresh := count(25*time.Hour), count(23*time.Hour), count(0); over != step.over || under != step.under || fresh != step.fresh {
			t.Errorf("after %s the table holds %d rows over a day old, %d under a day and %d new, want %d, %d and %d",
				step.name, over, under, fresh, step.over, step.under, step.fresh)
		}
	}
}

// TestAwaitReturnsWhenTheRowSettles: Await reads the row once a second on the clock it is given and
// returns as soon as the row leaves sending, with the answer its holder settled; it does not return
// while the row is sending and held. A row still sending at its bound is answered as it stands, and
// a row whose holder has held it past the hold is answered at once, held by nobody.
func TestAwaitReturnsWhenTheRowSettles(t *testing.T) {
	t.Run("settled while awaited", func(t *testing.T) {
		st := storetest.Open(t)
		fake := clocktest.New(writeEpoch)
		w := keyedWrite(uuid.NewString(), writeKey("awaited"), attemptID(1), attemptID(2))
		admit(t, st, w, writeEpoch)
		type awaited struct {
			row store.GitHubWriteRow
			err error
		}
		got := make(chan awaited, 1)
		go func() {
			row, err := st.AwaitGitHubWrite(testwait.Context(t), w.Attempt, fake, 2*time.Minute, writeHold)
			got <- awaited{row, err}
		}()
		fake.AwaitArmedAt(t, "Await's first wait for the row", writeEpoch.Add(time.Second))
		fake.Advance(time.Second)
		fake.AwaitArmedAt(t, "Await's second wait for the row", writeEpoch.Add(2*time.Second))
		select {
		case early := <-got:
			t.Fatalf("Await returned while the row was sending and held: %q, %v", early.row.State, early.err)
		default:
		}
		if settled, err := st.SettleGitHubWrite(t.Context(), w.Attempt, w.Holder, store.GitHubWriteOutcome{State: store.GitHubWriteDone, Status: 201, Body: []byte(`{"id":7}`)}); err != nil || !settled {
			t.Fatalf("settle = %t, %v", settled, err)
		}
		fake.Advance(time.Second)
		result := testwait.Receive(t, "Await to return once the row settled", got)
		if result.err != nil || result.row.State != store.GitHubWriteDone || result.row.AnswerStatus != 201 || string(result.row.AnswerBody) != `{"id":7}` {
			t.Errorf("Await = %q %d %q, %v; want done 201 with the settled answer", result.row.State, result.row.AnswerStatus, result.row.AnswerBody, result.err)
		}
	})
	t.Run("still sending at the bound", func(t *testing.T) {
		st := storetest.Open(t)
		fake := clocktest.New(writeEpoch)
		fake.MoveAtEachArm(t)
		w := keyedWrite(uuid.NewString(), writeKey("never settled"), attemptID(1), attemptID(2))
		admit(t, st, w, writeEpoch)
		row, err := st.AwaitGitHubWrite(testwait.Context(t), w.Attempt, fake, 30*time.Second, writeHold)
		if err != nil || row.State != store.GitHubWriteSending {
			t.Fatalf("Await = %q, %v; want the row as it stands, sending", row.State, err)
		}
		if waited := fake.Now().Sub(writeEpoch); waited != 30*time.Second {
			t.Errorf("Await returned %s after it began, want at its bound, 30s", waited)
		}
	})
	t.Run("held past the hold", func(t *testing.T) {
		st := storetest.Open(t)
		fake := clocktest.New(writeEpoch.Add(writeHold + time.Second))
		w := keyedWrite(uuid.NewString(), writeKey("its holder went"), attemptID(1), attemptID(2))
		admit(t, st, w, writeEpoch)
		row, err := st.AwaitGitHubWrite(testwait.Context(t), w.Attempt, fake, 2*time.Minute, writeHold)
		if err != nil || row.State != store.GitHubWriteSending || !row.HeldAt.Equal(writeEpoch) {
			t.Fatalf("Await = %q held at %s, %v; want the sending row held at %s, at once", row.State, row.HeldAt, err, writeEpoch)
		}
		if waited := fake.Now().Sub(writeEpoch.Add(writeHold + time.Second)); waited != 0 {
			t.Errorf("Await waited %s on a row held by nobody, want none", waited)
		}
	})
}

// TestAnOpenRowPastItsWindowLapses: an unresolved row joins identical writes until its last send is
// the window old; the first admission after that lapses it and admits a new attempt. A sending row
// past the window lapses only where its holder has also held it past the hold, so a call working on
// it is never cut off.
func TestAnOpenRowPastItsWindowLapses(t *testing.T) {
	st := storetest.Open(t)
	enrollment := uuid.NewString()
	key := writeKey("a dispatch whose answer was lost")
	lost := keyedWrite(enrollment, key, attemptID(1), attemptID(11))
	admit(t, st, lost, writeEpoch)
	if settled, err := st.SettleGitHubWrite(t.Context(), lost.Attempt, lost.Holder, store.GitHubWriteOutcome{State: store.GitHubWriteUnresolved}); err != nil || !settled {
		t.Fatalf("settle unresolved = %t, %v", settled, err)
	}
	inside := keyedWrite(enrollment, key, attemptID(2), attemptID(12))
	if admitted, open := admit(t, st, inside, writeEpoch.Add(writeWindow-time.Second)); admitted || open.Attempt != lost.Attempt || open.State != store.GitHubWriteUnresolved {
		t.Fatalf("inside the window the write was admitted %t and answered %q %q; want the unresolved row", admitted, open.Attempt, open.State)
	}
	after := keyedWrite(enrollment, key, attemptID(3), attemptID(13))
	if admitted, open := admit(t, st, after, writeEpoch.Add(writeWindow+time.Second)); !admitted {
		t.Fatalf("past the window the write was answered %q %q, want it admitted", open.Attempt, open.State)
	}
	if state := rowState(t, st, lost.Attempt); state != store.GitHubWriteLapsed {
		t.Errorf("the unresolved row past its window is %q, want lapsed", state)
	}

	held := keyedWrite(enrollment, writeKey("a claim working past the window"), attemptID(4), attemptID(14))
	admit(t, st, held, writeEpoch)
	claimAt := writeEpoch.Add(writeWindow - time.Second)
	if _, err := st.Pool.Exec(t.Context(), `update github_write_keys set held_at = $2 where attempt = $1`, held.Attempt, claimAt); err != nil {
		t.Fatal(err)
	}
	again := keyedWrite(enrollment, held.Key, attemptID(5), attemptID(15))
	if admitted, open := admit(t, st, again, writeEpoch.Add(writeWindow+time.Second)); admitted || open.Attempt != held.Attempt {
		t.Fatalf("a sending row past the window, held a second before it, was lapsed: admitted %t, answered %q", admitted, open.Attempt)
	}
	if admitted, _ := admit(t, st, again, claimAt.Add(writeHold+time.Second)); !admitted {
		t.Fatal("a sending row past the window and held past the hold was not lapsed")
	}
}

// TestAClaimTakesAnOpenRowOnce: an unresolved row inside its window, and a sending row held past
// the hold, are each taken by one claim, which makes its holder the row's; a second claim takes
// nothing, a settle by any other holder changes nothing, and a resend by the holder moves the last
// send. A sending row still held, and an unresolved row past its window, are taken by none.
func TestAClaimTakesAnOpenRowOnce(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	enrollment := uuid.NewString()
	lost := keyedWrite(enrollment, writeKey("lost"), attemptID(1), attemptID(11))
	admit(t, st, lost, writeEpoch)
	if settled, err := st.SettleGitHubWrite(ctx, lost.Attempt, lost.Holder, store.GitHubWriteOutcome{State: store.GitHubWriteUnresolved}); err != nil || !settled {
		t.Fatalf("settle unresolved = %t, %v", settled, err)
	}
	claimAt := writeEpoch.Add(time.Minute)
	if row, took, err := st.ClaimGitHubWrite(ctx, lost.Attempt, "b000000000000001", writeTimes(claimAt)); err != nil || !took || row.State != store.GitHubWriteSending || row.Holder != "b000000000000001" {
		t.Fatalf("the first claim = %t %q %q, %v; want it taken, sending, held by b000000000000001", took, row.State, row.Holder, err)
	}
	if _, took, err := st.ClaimGitHubWrite(ctx, lost.Attempt, "b000000000000002", writeTimes(claimAt)); err != nil || took {
		t.Fatalf("a second claim of the row = %t, %v; want nothing taken", took, err)
	}
	if settled, err := st.SettleGitHubWrite(ctx, lost.Attempt, lost.Holder, store.GitHubWriteOutcome{State: store.GitHubWriteDone, Status: 201}); err != nil || settled {
		t.Fatalf("a settle by the row's earlier holder = %t, %v; want nothing changed", settled, err)
	}
	resendAt := claimAt.Add(15 * time.Second)
	if resent, err := st.ResendGitHubWrite(ctx, lost.Attempt, "b000000000000001", resendAt); err != nil || !resent {
		t.Fatalf("a resend by the holder = %t, %v", resent, err)
	}
	row, err := st.ReadGitHubWrite(ctx, lost.Attempt)
	if err != nil {
		t.Fatal(err)
	}
	if !row.FirstSent.Equal(writeEpoch) || !row.LastSent.Equal(resendAt) || !row.HeldAt.Equal(resendAt) {
		t.Errorf("after the resend the row was first sent %s, last sent %s and held at %s; want %s, %s and %s", row.FirstSent, row.LastSent, row.HeldAt, writeEpoch, resendAt, resendAt)
	}

	sending := keyedWrite(enrollment, writeKey("sending"), attemptID(2), attemptID(12))
	admit(t, st, sending, writeEpoch)
	if _, took, err := st.ClaimGitHubWrite(ctx, sending.Attempt, "b000000000000003", writeTimes(writeEpoch.Add(writeHold-time.Second))); err != nil || took {
		t.Fatalf("a claim of a row its holder still holds = %t, %v; want nothing taken", took, err)
	}
	if _, took, err := st.ClaimGitHubWrite(ctx, sending.Attempt, "b000000000000003", writeTimes(writeEpoch.Add(writeHold+time.Second))); err != nil || !took {
		t.Fatalf("a claim of a row held past the hold = %t, %v; want it taken", took, err)
	}

	old := keyedWrite(enrollment, writeKey("old"), attemptID(3), attemptID(13))
	admit(t, st, old, writeEpoch)
	if settled, err := st.SettleGitHubWrite(ctx, old.Attempt, old.Holder, store.GitHubWriteOutcome{State: store.GitHubWriteUnresolved}); err != nil || !settled {
		t.Fatalf("settle unresolved = %t, %v", settled, err)
	}
	if _, took, err := st.ClaimGitHubWrite(ctx, old.Attempt, "b000000000000004", writeTimes(writeEpoch.Add(writeWindow+time.Second))); err != nil || took {
		t.Fatalf("a claim of an unresolved row past its window = %t, %v; want nothing taken", took, err)
	}
}

// TestAnUndeliveredRowClosesOnce: the answer of a row GitHub answered and gh never got is given to
// the next identical write, which closes the row in the state that answer says, once.
func TestAnUndeliveredRowClosesOnce(t *testing.T) {
	st := storetest.Open(t)
	w := keyedWrite(uuid.NewString(), writeKey("undelivered"), attemptID(1), attemptID(11))
	admit(t, st, w, writeEpoch)
	if settled, err := st.SettleGitHubWrite(t.Context(), w.Attempt, w.Holder, store.GitHubWriteOutcome{State: store.GitHubWriteUndelivered, Status: 201, Body: []byte(`{"id":3}`)}); err != nil || !settled {
		t.Fatalf("settle undelivered = %t, %v", settled, err)
	}
	for _, want := range []bool{true, false} {
		closed, err := st.CloseGitHubWrite(t.Context(), w.Attempt, store.GitHubWriteDone)
		if err != nil || closed != want {
			t.Fatalf("close = %t, %v; want %t", closed, err, want)
		}
	}
	if state := rowState(t, st, w.Attempt); state != store.GitHubWriteDone {
		t.Errorf("the delivered row is %q, want done", state)
	}
}
