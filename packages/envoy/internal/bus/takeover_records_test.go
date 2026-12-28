package bus

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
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
	if record := got[plain]; record.Role != role || record.Previous != previous {
		t.Errorf("the takeover record reads back as %+v; want role %s, previous %s", record, role, previous)
	}
	if named, ok := TakeoverSuccessor(plain); ok {
		t.Errorf("TakeoverSuccessor(%s) = %q; want none", plain, named)
	}
}

// TestAStandingHandoverRecordReplacesAMarkedOne: a claim whose handover stands writes its record over one
// marked NotShown, whatever a pass writes in between, or fails. Any other record stays.
func TestAStandingHandoverRecordReplacesAMarkedOne(t *testing.T) {
	t.Parallel()
	const role, previous, successor = "ACME.reviewer", "ses_replaced", "ses_successor"
	subject := HandoverSubject(role, previous, successor)
	record := func(claimedAt int64) TakeoverRecord {
		return TakeoverRecord{Role: role, Previous: previous, ClaimedAt: claimedAt}
	}
	marked, ended := record(1), record(1)
	marked.NotShown, ended.NotShown, ended.Finished = true, true, true
	for _, row := range []struct {
		name      string
		held      TakeoverRecord
		moves     int
		lost      bool
		err       error
		claimedAt int64
	}{
		{"a marked record", marked, 0, false, nil, 2},
		{"a marked record that ended", ended, 0, false, nil, 2},
		{"a marked record, the first write without an answer", marked, 0, true, nil, 2},
		{"a marked record that a pass writes again in between", marked, 1, false, nil, 2},
		{"a marked record that passes write again each time", marked, standingRecordAttempts, false, ErrTakeoverRecordMoved, 1},
		{"another claim's record", record(1), 0, false, nil, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, uri := testwait.Context(t), testnats.URL(t)
			direct, err := ConnectOwningStream([]string{uri}, WithReplicas(1))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(direct.Close)
			if err := direct.WriteHandoverRecord(ctx, subject, row.held); err != nil {
				t.Fatalf("write the held record: %v", err)
			}
			writes := 0
			relay := testnats.StartPublishRewriteRelayOn(t, uri, subject, func(data []byte) ([]byte, error) {
				if writes++; writes == 1 || writes > row.moves+1 {
					return data, nil
				}
				held, err := direct.LastStoredMessage(ctx, subject)
				if err != nil {
					return nil, err
				}
				_, err = direct.WriteTakeoverRecordAt(ctx, StoredTakeoverRecord{Subject: subject, Sequence: held.Sequence}, row.held)
				return data, err
			})
			if row.lost {
				relay = testnats.StartUnansweredRelayOn(t, uri, subject)
				relay.Arm(1)
			}
			acks := clocktest.New(time.Now())
			client, err := ConnectOwningStream([]string{relay.URL()}, WithReplicas(1), WithPublishAcknowledgementClock(acks))
			if err != nil {
				t.Fatalf("connect through the relay: %v", err)
			}
			t.Cleanup(client.Close)
			answered := make(chan error, 1)
			go func() { answered <- client.WriteStandingHandoverRecord(ctx, subject, record(2)) }()
			if row.lost {
				acks.AwaitArmed(t, "the wait for the first write's answer", 1)
				testwait.Eventually(t, "the relay to drop the first write", func() bool { return relay.Sent() == 1 })
				acks.Advance(publishAcknowledgementTimeout)
			}
			if err := testwait.Receive(t, "the standing claim's write to return", answered); !errors.Is(err, row.err) || (err == nil) != (row.err == nil) {
				t.Fatalf("write the standing claim's record: %v, want %v", err, row.err)
			}
			records, err := direct.TakeoverRecords(ctx, role)
			if err != nil || len(records) != 1 {
				t.Fatalf("the role's records are %+v (%v), want one", records, err)
			}
			if got := records[0].Record; got.ClaimedAt != row.claimedAt || got.NotShown != (row.err != nil) || got.Finished {
				t.Errorf("the record is %+v, want the one claimed at %d", got, row.claimedAt)
			}
		})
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
		TakeoverSubject("plain-role", "ses_a", "attempt1"),
		HandoverSubject("plain-role", "ses_other", "ses_d"),
	} {
		if err := client.WriteTakeoverRecord(ctx, subject, TakeoverRecord{ClaimedAt: 1}); err != nil {
			t.Fatalf("write the record %s: %v", subject, err)
		}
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
