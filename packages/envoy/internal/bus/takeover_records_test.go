package bus

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Every sweep pass read the newest message of every takeover record subject, finished or not, and a
// finished record, which no pass runs again, cost one stored-message read a pass for as long as the
// stream held it. A client reads a finished record once now, and again only once the count of its
// subject's messages moves: a message stored on that subject after it is read, and so is every
// unfinished record, every time. A pass cannot write over a finished record
// (ErrTakeoverRecordFinished), so the row stores that later message with a plain publish. The
// reads are read off the wire from a second connection, up to a mark the client publishes after
// each read of the records. Each read answers both records as read, the one its hold answered
// among them, since the listener counts every record a read of the lane reached.
func TestAFinishedTakeoverRecordIsReadOnceUntilItsSubjectChanges(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	watcher, err := Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect the second connection: %v", err)
	}
	t.Cleanup(watcher.Close)
	const mark = "takeoverrecords.test.mark"
	wire := make(chan *nats.Msg, 64)
	for _, subject := range []string{"$JS.API.STREAM.MSG.GET." + Stream, mark} {
		if _, err := watcher.Conn.ChanSubscribe(subject, wire); err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
	}
	if err := watcher.Conn.Flush(); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}

	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	finished := TakeoverSubject("cache", "ses_finished", "attempt1")
	unfinished := TakeoverSubject("cache", "ses_unfinished", "attempt2")
	// Each write names the subject's newest message as a pass does (WriteTakeoverRecordAt); a
	// subject's first write names none.
	at := map[string]uint64{}
	write := func(subject string, record TakeoverRecord) {
		t.Helper()
		sequence, err := client.WriteTakeoverRecordAt(ctx, StoredTakeoverRecord{Subject: subject, Sequence: at[subject]}, record)
		if err != nil {
			t.Fatalf("write %s: %v", subject, err)
		}
		at[subject] = sequence
	}
	write(finished, TakeoverRecord{Role: "cache", Previous: "ses_finished", ClaimedAt: 1, Next: 7, Finished: true})
	write(unfinished, TakeoverRecord{Role: "cache", Previous: "ses_unfinished", ClaimedAt: 1, Next: 9})

	// read reads the records and returns them by subject, with how many reads of each subject's
	// newest message the wire carried and how many records the read answered it read.
	read := func() (map[string]TakeoverRecord, map[string]int, int) {
		t.Helper()
		records, messages, err := client.TakeoverRecords(ctx, "")
		if err != nil {
			t.Fatalf("read the takeover records: %v", err)
		}
		bySubject := map[string]TakeoverRecord{}
		for _, stored := range records {
			bySubject[stored.Subject] = stored.Record
		}
		if err := client.Conn.Publish(mark, nil); err != nil {
			t.Fatalf("publish the mark: %v", err)
		}
		reads := map[string]int{}
		for {
			msg := testwait.Receive(t, "the mark to come back", wire)
			if msg.Subject == mark {
				return bySubject, reads, messages
			}
			var request struct {
				Last string `json:"last_by_subj"`
			}
			if err := json.Unmarshal(msg.Data, &request); err != nil {
				t.Fatalf("decode %q: %v", msg.Data, err)
			}
			reads[request.Last]++
		}
	}

	records, reads, messages := read()
	if len(records) != 2 || !records[finished].Finished || records[unfinished].Finished || reads[finished] != 1 || reads[unfinished] != 1 || messages != 2 {
		t.Fatalf("the first read answered %+v with reads %v, %d messages read, want both records, each read once", records, reads, messages)
	}
	again, reads, messages := read()
	if reads[finished] != 0 {
		t.Fatalf("the second read read the finished record %d times, want none: its subject holds what it held", reads[finished])
	}
	if reads[unfinished] != 1 || again[finished] != records[finished] || again[unfinished] != records[unfinished] || messages != 2 {
		t.Fatalf("the second read answered %+v with reads %v, %d messages read, want the same records, the unfinished one read again and both answered as read", again, reads, messages)
	}

	raced := TakeoverRecord{Role: "cache", Previous: "ses_finished", ClaimedAt: 1, Next: 8}
	if _, err := client.WriteTakeoverRecordAt(ctx, StoredTakeoverRecord{Subject: finished, Sequence: at[finished], Record: records[finished]}, raced); !errors.Is(err, ErrTakeoverRecordFinished) {
		t.Fatalf("a write over the finished record answered %v; want ErrTakeoverRecordFinished", err)
	}
	data, err := json.Marshal(raced)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.JS().Publish(finished, data); err != nil {
		t.Fatalf("store a later message on %s: %v", finished, err)
	}
	after, reads, messages := read()
	if reads[finished] != 1 || after[finished] != raced || messages != 2 {
		t.Fatalf("after a write to the finished record's subject the read answered %+v with %d reads of it and %d messages read, want the write, read once, and both records read", after[finished], reads[finished], messages)
	}
}

// A handover record names its role, its previous session and its successor in its subject alone:
// its stored body holds neither the role nor the previous session, so a listener from before
// handover records, which leaves out a body naming no role, never runs its passes as a takeover
// record's, and this client reads both back from the subject. A role under a project, two tokens,
// reads back whole; a second write of the handover record, a claim made again, lands nothing over
// the first; a takeover record of a claim that named no session it replaces names no successor.
func TestAHandoverRecordNamesItsRoleAndSessionsInItsSubjectAlone(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)

	const role, previous, successor = "ACME.reviewer", "ses_replaced", "ses_successor"
	subject := HandoverSubject(role, previous, successor)
	if err := client.WriteHandoverRecord(ctx, subject, TakeoverRecord{Role: role, Previous: previous, ClaimedAt: 1, Next: 4}); err != nil {
		t.Fatalf("write the handover record: %v", err)
	}
	if err := client.WriteHandoverRecord(ctx, subject, TakeoverRecord{Role: role, Previous: previous, ClaimedAt: 2}); err != nil {
		t.Fatalf("write the handover record again: %v", err)
	}
	plain := TakeoverSubject(role, previous, "attempt1")
	if err := client.WriteTakeoverRecord(ctx, plain, TakeoverRecord{Role: role, Previous: previous, ClaimedAt: 1}); err != nil {
		t.Fatalf("write the takeover record: %v", err)
	}

	stored, err := client.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatalf("read the handover record's body: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(stored.Data, &body); err != nil {
		t.Fatalf("decode the handover record's body %s: %v", stored.Data, err)
	}
	if body["role"] != "" || body["previous"] != "" {
		t.Errorf("the handover record's body is %s; want its role and previous session empty", stored.Data)
	}

	records, _, err := client.TakeoverRecords(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's takeover records: %v", role, err)
	}
	got := map[string]TakeoverRecord{}
	for _, record := range records {
		got[record.Subject] = record.Record
	}
	if record := got[subject]; record.Role != role || record.Previous != previous || record.Next != 4 || record.ClaimedAt != 1 {
		t.Errorf("the handover record reads back as %+v; want role %s, previous %s, next 4, claimed at 1 (the first write's)", record, role, previous)
	}
	if named, ok := TakeoverSuccessor(subject); !ok || named != successor {
		t.Errorf("TakeoverSuccessor(%s) = %q, %v; want %s", subject, named, ok, successor)
	}
	if record := got[plain]; record.Role != role || record.Previous != previous {
		t.Errorf("the takeover record reads back as %+v; want role %s, previous %s", record, role, previous)
	}
	if named, ok := TakeoverSuccessor(plain); ok {
		t.Errorf("TakeoverSuccessor(%s) = %q; want none", plain, named)
	}
}

// The sessions that replaced a session are read from the subjects of its handover records alone:
// a record of a role under a project (two tokens) and one of a bare role (one token) each name
// their successor, a second record of a role under a project naming a successor already named
// adds nothing, and a plain takeover record of the same session, and a handover record of another
// session, name none. Each successor is named by records of one form alone, so a read that misses
// either form misses a successor. A session id no record can be written under answers none. The
// read answers how many records it listed, the plain takeover record among them.
func TestHandoverSuccessorsAreTheSessionsTheHandoverRecordsOfASessionName(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)

	for _, subject := range []string{
		HandoverSubject("ACME.reviewer", "ses_a", "ses_b"),
		HandoverSubject("plain-role", "ses_a", "ses_c"),
		HandoverSubject("ACME.tester", "ses_a", "ses_b"),
		TakeoverSubject("plain-role", "ses_a", "attempt1"),
		HandoverSubject("plain-role", "ses_other", "ses_d"),
	} {
		if err := client.WriteTakeoverRecord(ctx, subject, TakeoverRecord{ClaimedAt: 1}); err != nil {
			t.Fatalf("write the record %s: %v", subject, err)
		}
	}

	successors, listed, err := client.HandoverSuccessors(ctx, "ses_a")
	if err != nil {
		t.Fatalf("read the successors of ses_a: %v", err)
	}
	if want := []string{"ses_b", "ses_c"}; !slices.Equal(successors, want) || listed != 4 {
		t.Errorf("the successors of ses_a = %v from %d records listed, want %v from 4", successors, listed, want)
	}
	if successors, listed, err := client.HandoverSuccessors(ctx, "ses_other"); err != nil || !slices.Equal(successors, []string{"ses_d"}) || listed != 1 {
		t.Errorf("the successors of ses_other = %v from %d records listed, %v; want [ses_d] from 1", successors, listed, err)
	}
	for _, previous := range []string{"ses_none", "ses.a", ""} {
		if successors, listed, err := client.HandoverSuccessors(ctx, previous); err != nil || len(successors) != 0 || listed != 0 {
			t.Errorf("the successors of %q = %v from %d records listed, %v; want none from none", previous, successors, listed, err)
		}
	}
}
