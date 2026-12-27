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
	if err := watcher.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}

	ctx := testwait.Context(t)
	finished := TakeoverSubject("cache", "ses_finished", "attempt1")
	unfinished := TakeoverSubject("cache", "ses_unfinished", "attempt2")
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

	read := func() (map[string]TakeoverRecord, map[string]int) {
		t.Helper()
		records, err := client.TakeoverRecords(ctx, "")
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
				return bySubject, reads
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

	records, reads := read()
	if len(records) != 2 || !records[finished].Finished || records[unfinished].Finished || reads[finished] != 1 || reads[unfinished] != 1 {
		t.Fatalf("the first read answered %+v with reads %v, want both records, each read once", records, reads)
	}
	again, reads := read()
	if reads[finished] != 0 {
		t.Fatalf("the second read read the finished record %d times, want none: its subject holds what it held", reads[finished])
	}
	if reads[unfinished] != 1 || again[finished] != records[finished] || again[unfinished] != records[unfinished] {
		t.Fatalf("the second read answered %+v with reads %v, want the same records and the unfinished one read again", again, reads)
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
	after, reads := read()
	if reads[finished] != 1 || after[finished] != raced {
		t.Fatalf("after a write to the finished record's subject the read answered %+v with %d reads of it, want the write, read once", after[finished], reads[finished])
	}
}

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
	plain := NewTakeoverAttempt(role, previous, "attempt1")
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

	records, err := client.TakeoverRecords(ctx, role)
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
	if record := got[plain.Subject()]; record.Role != role || record.Previous != previous {
		t.Errorf("the takeover record reads back as %+v; want role %s, previous %s", record, role, previous)
	}
	if named, ok := TakeoverSuccessor(plain.Subject()); ok {
		t.Errorf("TakeoverSuccessor(%s) = %q; want none", plain.Subject(), named)
	}
}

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
		HandoverSubject("plain-role", "ses_other", "ses_d"),
	} {
		if err := client.WriteHandoverRecord(ctx, subject, TakeoverRecord{ClaimedAt: 1}); err != nil {
			t.Fatalf("write the record %s: %v", subject, err)
		}
	}
	if err := client.WriteTakeoverRecord(ctx, NewTakeoverAttempt("plain-role", "ses_a", "attempt1"), TakeoverRecord{ClaimedAt: 1}); err != nil {
		t.Fatalf("write plain-role's takeover record from ses_a: %v", err)
	}

	successors, err := client.HandoverSuccessors(ctx, "ses_a")
	if err != nil {
		t.Fatalf("read the successors of ses_a: %v", err)
	}
	if want := []string{"ses_b", "ses_c"}; !slices.Equal(successors, want) {
		t.Errorf("the successors of ses_a = %v, want %v", successors, want)
	}
	if successors, err := client.HandoverSuccessors(ctx, "ses_other"); err != nil || !slices.Equal(successors, []string{"ses_d"}) {
		t.Errorf("the successors of ses_other = %v, %v; want [ses_d]", successors, err)
	}
	for _, previous := range []string{"ses_none", "ses.a", ""} {
		if successors, err := client.HandoverSuccessors(ctx, previous); err != nil || len(successors) != 0 {
			t.Errorf("the successors of %q = %v, %v; want none", previous, successors, err)
		}
	}
}

func TestFrameTakeoverRecordUsesSequenceAttemptAndIsIdempotent(t *testing.T) {
	t.Parallel()
	subject := FrameTakeoverSubject("ACME.reviewer", "ses_prev", 41)
	if got, ok := TakeoverFrameSequence(subject); !ok || got != 41 {
		t.Fatalf("TakeoverFrameSequence(%q) = (%d, %t), want (41, true)", subject, got, ok)
	}
	if succ, ok := TakeoverSuccessor(subject); ok || succ != "" {
		t.Fatalf("TakeoverSuccessor(%q) = (%q, %t), want none", subject, succ, ok)
	}
	for _, bad := range []string{
		TakeoverSubject("ACME.reviewer", "ses_prev", "attempt1"),
		HandoverSubject("ACME.reviewer", "ses_prev", "ses_next"),
		TakeoverSubject("ACME.reviewer", "ses_prev", "frame-0"),
		TakeoverSubject("ACME.reviewer", "ses_prev", "frame-abc"),
		TakeoverSubject("ACME.reviewer", "ses_prev", "frame-"),
		TakeoverSubjectPrefix + "frame-41",
	} {
		if got, ok := TakeoverFrameSequence(bad); ok || got != 0 {
			t.Errorf("TakeoverFrameSequence(%q) = (%d, %t), want (0, false)", bad, got, ok)
		}
	}

	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)

	rec41 := TakeoverRecord{Role: "ACME.reviewer", Previous: "ses_prev", ClaimedAt: 1000, Next: 41}
	if err := client.EnsureFrameTakeoverRecord(ctx, subject, rec41); err != nil {
		t.Fatalf("first EnsureFrameTakeoverRecord(41): %v", err)
	}
	if err := client.EnsureFrameTakeoverRecord(ctx, subject, TakeoverRecord{Role: "ACME.reviewer", Previous: "ses_prev", ClaimedAt: 9999, Next: 41}); err != nil {
		t.Fatalf("second EnsureFrameTakeoverRecord(41): %v", err)
	}
	subject42 := FrameTakeoverSubject("ACME.reviewer", "ses_prev", 42)
	rec42 := TakeoverRecord{Role: "ACME.reviewer", Previous: "ses_prev", ClaimedAt: 2000, Next: 42}
	if err := client.EnsureFrameTakeoverRecord(ctx, subject42, rec42); err != nil {
		t.Fatalf("EnsureFrameTakeoverRecord(42): %v", err)
	}
	records, err := client.TakeoverRecords(ctx, "ACME.reviewer")
	if err != nil {
		t.Fatalf("TakeoverRecords: %v", err)
	}
	bySubject := map[string]TakeoverRecord{}
	for _, stored := range records {
		bySubject[stored.Subject] = stored.Record
	}
	if len(bySubject) != 2 || bySubject[subject] != rec41 || bySubject[subject42] != rec42 {
		t.Fatalf("stored frame takeover records = %+v, want %q=%+v and %q=%+v", bySubject, subject, rec41, subject42, rec42)
	}
}
