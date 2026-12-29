package cistore

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type listedRecordRead struct {
	name string
	own  string
	read func(ctx context.Context, reader *Reader, writer *Writer, h head) (string, error)
}

func heldAs(held bool) string {
	if held {
		return "held"
	}
	return ""
}

var listedRecordReads = []listedRecordRead{
	{"Reader.Head", "lint", func(ctx context.Context, reader *Reader, _ *Writer, h head) (string, error) {
		state, _, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha)
		return strings.Join(slices.Sorted(maps.Keys(state.Checks)), ","), err
	}},
	{"Writer.HasRecord", "held", func(ctx context.Context, _ *Reader, writer *Writer, h head) (string, error) {
		exists, _, err := writer.HasRecord(ctx, h.owner, h.repo, h.number, h.sha)
		return heldAs(exists), err
	}},
	{"Writer.CarriesHead", "held", func(_ context.Context, _ *Reader, writer *Writer, h head) (string, error) {
		carriage, err := writer.CarriesHead(h.owner, h.repo, h.number, h.sha)
		return heldAs(carriage.Carried), err
	}},
	{"Writer.recordOtherSpellings", "", func(ctx context.Context, _ *Reader, writer *Writer, h head) (string, error) {
		return "", writer.recordOtherSpellings(ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), nil)
	}},
	{"Store.recordsOnLeader", "held", func(ctx context.Context, _ *Reader, writer *Writer, h head) (string, error) {
		heads, err := writer.store.recordsOnLeader(ctx, h.owner, h.repo, h.sha)
		return heldAs(len(heads) != 0), err
	}},
}

// TestARecordTheLeaderCannotReadIsNeverMissing: the leader lists the record of another spelling, which
// holds the head's failed check, and finds no message there, as it does where it cannot open the block
// that holds the record. The control is the same record removed from the bucket after the listing.
func TestARecordTheLeaderCannotReadIsNeverMissing(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "74", "7777777777777777777777777777777777777774"}
	other := head{"Example-Org", h.repo, h.number, h.sha}
	subject := testnats.KVSubject(bus.CIStateBucket, other.key())
	for _, row := range []struct {
		name string
		two  bool
	}{
		{name: "one record"},
		{name: "two spellings", two: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, read := range listedRecordReads {
				t.Run(read.name, func(t *testing.T) {
					t.Parallel()
					direct, cleanup := connectNATS(t)
					t.Cleanup(cleanup)
					store := openStore(t, direct)
					if err := record(store, other.check("build", 908, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
						t.Fatalf("record %s: %v", other.key(), err)
					}
					if row.two {
						if err := record(store, h.check("lint", 909, "completed", "success", "2026-12-01T09:01:00Z")); err != nil {
							t.Fatalf("record %s: %v", h.key(), err)
						}
					}
					js, err := direct.JetStream(testnats.MaxWait(t))
					if err != nil {
						t.Fatalf("jetstream: %v", err)
					}
					unread := kvwatchtest.StartUnreadKeys(t, testnats.URL(t), bus.CIStateBucket)
					conn := testnats.Connect(t, unread.URL())
					t.Cleanup(conn.Close)
					reader, writer, ctx := settlerReader(t, conn), dispatchWriter(t, conn), testwait.Context(t)

					unread.Miss(other.key(), -1)
					if answer, err := read.read(ctx, reader, writer, h); !errors.Is(err, bus.ErrUnreadableSubject) || answer != "" {
						t.Fatalf("over a record the leader lists and does not read = %q (%v), want bus.ErrUnreadableSubject", answer, err)
					}

					unread.Miss(other.key(), 0)
					unread.Before(func(key string, _ int) {
						if key == other.key() {
							if err := js.PurgeStream("KV_"+bus.CIStateBucket, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
								t.Errorf("remove %s before its read: %v", other.key(), err)
							}
						}
					})
					want := ""
					if row.two {
						want = read.own
					}
					if answer, err := read.read(ctx, reader, writer, h); err != nil || answer != want {
						t.Fatalf("over a record gone between the listing and its read = %q (%v), want %q", answer, err, want)
					}
				})
			}
		})
	}
}

// TestAnUnreadableRecordOfAnotherRepositoryFailsNoRead: a repository of the same owner and a fork hold
// a pull request at the asked commit, and the leader lists the record of each and finds no message
// there. No read of the asked repository's records depends on them, nor does the note of one of its
// jobs.
func TestAnUnreadableRecordOfAnotherRepositoryFailsNoRead(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "75", "7777777777777777777777777777777777777775"}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, direct)
	unread := kvwatchtest.StartUnreadKeys(t, testnats.URL(t), bus.CIStateBucket)
	for _, elsewhere := range []head{{h.owner, "another-repo", h.number, h.sha}, {"another-org", h.repo, h.number, h.sha}} {
		if err := record(store, elsewhere.check("build", 910, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
			t.Fatalf("record %s: %v", elsewhere.key(), err)
		}
		unread.Miss(elsewhere.key(), -1)
	}
	conn := testnats.Connect(t, unread.URL())
	t.Cleanup(conn.Close)
	reader, writer, ctx := settlerReader(t, conn), dispatchWriter(t, conn), testwait.Context(t)
	for _, read := range listedRecordReads {
		if answer, err := read.read(ctx, reader, writer, h); err != nil || answer != "" {
			t.Errorf("%s = %q (%v), want no record", read.name, answer, err)
		}
	}
	job := contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 911, Attempt: 2}
	if err := openStore(t, conn).NoteJobAttempt(ctx, job); err != nil {
		t.Errorf("the note of a job's second attempt = %v, want it kept", err)
	}
}

// TestTheMarksOfAnUnreadableRecordAreAnError: the watch of the first scan ends before the one record,
// and the leader lists that record and finds no message there.
func TestTheMarksOfAnUnreadableRecordAreAnError(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "76", "7777777777777777777777777777777777777776"}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	if err := record(openStore(t, direct), h.check("build", 912, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	unread := kvwatchtest.StartUnreadKeys(t, kvwatchtest.StartEndedWatches(t, testnats.URL(t), bus.CIStateBucket), bus.CIStateBucket)
	unread.Miss(h.key(), -1)
	conn := testnats.Connect(t, unread.URL())
	t.Cleanup(conn.Close)
	now := time.Now()
	marks, err := dispatchWriter(t, conn).ReadMarks(testwait.Context(t), now, now.Add(-time.Hour), MarksCursor{})
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("ReadMarks = %+v (%v), want bus.ErrUnreadableSubject", marks, err)
	}
}
