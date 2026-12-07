package cistore_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// aheadClock is the wall clock, but for the time it tells, which is by ahead of it.
type aheadClock struct {
	clock.Clock
	by time.Duration
}

func (c aheadClock) Now() time.Time { return c.Clock.Now().Add(c.by) }

// A mark's time is the time a listener's webhook wrote it, and no read or write of Dispatch's makes
// it newer. The listener's webhook route records a run of one head, and a read of the bucket's
// marks past the cursor before it (ReadMarks) finds the mark at that write. Dispatch's read then
// writes the run's end into the record on a clock two hours ahead, which moves the record's last
// event, and the mark stays at the webhook's write. A record in the form a listener that marks
// records but predates the mark's time writes -- marked, with no webhook_at -- reads as marked at
// its last event, and Dispatch's read written into it keeps that time in the record. A read since
// a time takes only the records written since then: since a moment after every write it finds no
// mark, and since a moment before them it finds the newest. The controls are a read written into a
// marked record that stamps the mark's time, and a mark's time taken from the record's last event,
// each of which reads the mark two hours on after Dispatch's write; and a read that keeps no time
// for a mark that has none, under which the second record reads two hours on.
func TestAMarksTimeIsItsWebhooksWriteAndNoWriteOfDispatchsMovesIt(t *testing.T) {
	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	store := openListener(t, client.Conn)
	// Dispatch's writer stamps two hours ahead (aheadClock), and its record wait ends where t's
	// waits give up (cistore.UntilGiveUp): the row times the marks, not the writer's records.
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")),
		cistore.WithWriterClock(cistore.UntilGiveUp(t, aheadClock{Clock: clock.Real(), by: 2 * time.Hour})))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}
	const owner, repo = "example-org", "example-repo"
	run := func(number, sha, status, conclusion, observedAt string) contracts.CIObservation {
		return contracts.CIObservation{Owner: owner, Repo: repo, Number: number, SHA: sha, CheckName: "build",
			CheckRunID: 7, Status: status, Conclusion: conclusion, ObservedAt: observedAt}
	}
	marksPast := func(why string, cursor cistore.MarksCursor) cistore.Marks {
		t.Helper()
		marks, err := writer.ReadMarks(ctx, time.Now(), time.Time{}, cursor)
		if err != nil {
			t.Fatalf("%s: read the marks past revision %d: %v", why, cursor.Revision, err)
		}
		return marks
	}
	start := time.Now().Add(-time.Second)
	first := marksPast("before any write", cistore.MarksCursor{})

	shaA := "5e1d000000000000000000000000000000000061"
	written := time.Now().Truncate(time.Millisecond)
	if err := store.Record(ctx, run("61", shaA, "in_progress", "", "2026-12-01T03:01:00Z")); err != nil {
		t.Fatalf("the webhook's record of the run: %v", err)
	}
	webhook := marksPast("after the webhook's write", first.Cursor)
	if webhook.Newest.Before(written) || webhook.Newest.After(time.Now()) {
		t.Fatalf("the webhook's mark is at %s, want it at the write, from %s on", webhook.Newest, written)
	}
	if _, err := writer.RecordRuns(ctx, []contracts.CIObservation{run("61", shaA, "completed", "success", "2026-12-01T03:30:00Z")}); err != nil {
		t.Fatalf("Dispatch's read of the run's end: %v", err)
	}
	read := marksPast("after Dispatch's read", webhook.Cursor)
	if !read.Newest.Equal(webhook.Newest) {
		t.Fatalf("after Dispatch's read the mark is at %s, want the webhook's write at %s: a write of Dispatch's made the mark newer", read.Newest, webhook.Newest)
	}

	shaB := "5e1d000000000000000000000000000000000062"
	lastEvent := time.Now().Add(-30 * time.Minute).UnixMilli()
	predated, err := json.Marshal(cistore.State{Owner: owner, Repo: repo, Number: "62", SHA: shaB,
		Checks:      map[string]cistore.Check{"build": {Name: "build", CheckRunID: 8, Status: "in_progress", ObservedAt: "2026-12-01T03:01:00Z"}},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: lastEvent, Generation: 1, Schema: 1, Webhook: true})
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	if _, err := ciBucket(t, client.Conn).Put(testnats.Context(t), cistore.Key(owner, repo, "62", shaB), predated); err != nil {
		t.Fatalf("store the record a listener that predates the mark's time writes: %v", err)
	}
	old := marksPast("after the predated record", read.Cursor)
	if old.Newest.UnixMilli() != lastEvent {
		t.Fatalf("the record marked with no time reads as marked at %s, want its last event at %s", old.Newest, time.UnixMilli(lastEvent))
	}
	if _, err := writer.RecordRuns(ctx, []contracts.CIObservation{{Owner: owner, Repo: repo, Number: "62", SHA: shaB, CheckName: "build",
		CheckRunID: 8, Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T03:30:00Z"}}); err != nil {
		t.Fatalf("Dispatch's read of the predated record's run: %v", err)
	}
	kept := marksPast("after Dispatch's read of the predated record", old.Cursor)
	if kept.Newest.UnixMilli() != lastEvent {
		t.Fatalf("after Dispatch's read the predated record's mark is at %s, want its last event from before the read, %s", kept.Newest, time.UnixMilli(lastEvent))
	}
	entry, err := ciBucket(t, client.Conn).Get(testnats.Context(t), cistore.Key(owner, repo, "62", shaB))
	if err != nil {
		t.Fatalf("read the predated record: %v", err)
	}
	var st cistore.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil || st.WebhookAt != lastEvent || st.LastEventAt == lastEvent {
		t.Fatalf("the predated record after Dispatch's read is %+v (%v), want webhook_at %d and its last event moved", st, err, lastEvent)
	}

	if after, err := writer.ReadMarks(ctx, time.Now(), time.Now().Add(time.Minute), cistore.MarksCursor{}); err != nil || !after.Newest.IsZero() || after.Cursor.Revision != kept.Cursor.Revision || !after.Whole {
		t.Fatalf("the read since a moment after every write is %+v (%v), want no mark, read whole, at revision %d", after, err, kept.Cursor.Revision)
	}
	if since, err := writer.ReadMarks(ctx, time.Now(), start, cistore.MarksCursor{}); err != nil || !since.Newest.Equal(webhook.Newest) || since.Cursor.Revision != kept.Cursor.Revision {
		t.Fatalf("the read since before every write is %+v (%v), want the webhook's mark at %s, at revision %d", since, err, webhook.Newest, kept.Cursor.Revision)
	}
}

// A read past a cursor that began before since reads only the records written since since, as a
// reader's first read does, so a read after a gap costs no more than the first. A read of the
// bucket ends at a cursor; then the listener's webhook marks a record. A read past that cursor
// finds the mark and is no whole read. A read past the same cursor, with since a moment after the
// mark's write and so after the cursor began, reads the bucket whole since then: it finds no mark,
// since the marked record was written before since, and it ends at the bucket's newest revision.
// The control is a read that goes on from any cursor however old, under which the read past the
// same cursor since after the mark's write finds the mark.
func TestAReadPastACursorThatBeganBeforeSinceReadsOnlyTheRecordsWrittenSince(t *testing.T) {
	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	store := openListener(t, client.Conn)
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}
	if err := store.Record(ctx, contracts.CIObservation{Owner: "example-org", Repo: "example-repo", Number: "63", SHA: "5e1d000000000000000000000000000000000063",
		CheckName: "build", CheckRunID: 9, Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T03:01:00Z"}); err != nil {
		t.Fatalf("the webhook's record of a first head: %v", err)
	}
	first, err := writer.ReadMarks(ctx, time.Now(), time.Time{}, cistore.MarksCursor{})
	if err != nil || first.Cursor.Revision == 0 {
		t.Fatalf("the first read is %+v (%v), want a cursor at a revision", first, err)
	}
	written := time.Now().Truncate(time.Millisecond)
	if err := store.Record(ctx, contracts.CIObservation{Owner: "example-org", Repo: "example-repo", Number: "64", SHA: "5e1d000000000000000000000000000000000064",
		CheckName: "build", CheckRunID: 10, Status: "in_progress", ObservedAt: "2026-12-01T03:02:00Z"}); err != nil {
		t.Fatalf("the webhook's record of a second head: %v", err)
	}
	past, err := writer.ReadMarks(ctx, time.Now(), time.Time{}, first.Cursor)
	if err != nil || past.Whole || past.Newest.Before(written) {
		t.Fatalf("the read past the cursor is %+v (%v), want the second head's mark, from %s on, and no whole read", past, err, written)
	}
	since := time.Now().Add(time.Minute)
	gap, err := writer.ReadMarks(ctx, since.Add(time.Second), since, first.Cursor)
	if err != nil || !gap.Whole || !gap.Newest.IsZero() || gap.Cursor.Revision != past.Cursor.Revision {
		t.Fatalf("the read past a cursor that began before since is %+v (%v), want a whole read since %s that finds no mark, at revision %d", gap, err, since, past.Cursor.Revision)
	}
}
