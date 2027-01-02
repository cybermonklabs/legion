package cistore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	{"Writer.recordOtherSpellings", "", func(ctx context.Context, _ *Reader, writer *Writer, h head) (string, error) {
		return "", writer.recordOtherSpellings(ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), HeadListing{})
	}},
	{"Store.recordsOnLeader", "held", func(ctx context.Context, _ *Reader, writer *Writer, h head) (string, error) {
		heads, unread, err := writer.store.recordsOnLeader(ctx, writer.store.newBucketReads(), h.owner, h.repo, h.sha)
		if err := cmp.Or(err, unread); err != nil {
			return "", err
		}
		return heldAs(len(heads) != 0), nil
	}},
}

// TestARecordTheLeaderCannotReadIsNeverMissing: the leader lists the record of another spelling, which
// holds the head's failed check, and finds no message there, as it does where it cannot open the block
// that holds the record. The control is the same record removed from the bucket after the listing. The
// repository's name holds a dot, which a key spells "=".
func TestARecordTheLeaderCannotReadIsNeverMissing(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example.repo", "74", "7777777777777777777777777777777777777774"}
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
					unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
					conn := testnats.Connect(t, unread.URL())
					t.Cleanup(conn.Close)
					reader, writer, ctx := settlerReader(t, conn), dispatchWriter(t, conn), testwait.Context(t)

					unread.Fail(bustest.LastRead, subject, -1)
					if answer, err := read.read(ctx, reader, writer, h); !errors.Is(err, bus.ErrUnreadableSubject) || answer != "" {
						t.Fatalf("over a record the leader lists and does not read = %q (%v), want bus.ErrUnreadableSubject", answer, err)
					}

					unread.Heal()
					unread.Before(func(read bustest.StoredRead) {
						if read.Subject == subject {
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

func TestARecordDamagedOnTheServersDiskIsNeverMissing(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example.repo", "93", "7777777777777777777777777777777777777793"}
	other := head{"Example-Org", h.repo, h.number, h.sha}
	server, url := testnats.Start(t)
	store, ctx := openStore(t, bustest.Connect(t, url)), testwait.Context(t)
	if err := record(store, other.check("build", 941, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", other.key(), err)
	}
	entry, err := store.kv().GetFromLeader(ctx, other.key())
	if err != nil {
		t.Fatalf("read %s: %v", other.key(), err)
	}
	server.FlipStored(t, "KV_"+bus.CIStateBucket, entry.Value())
	conn := testnats.Connect(t, url)
	reader, writer := settlerReader(t, conn), dispatchWriter(t, conn)
	for _, read := range listedRecordReads {
		if answer, err := read.read(ctx, reader, writer, h); !errors.Is(err, bus.ErrUnreadableSubject) || answer != "" {
			t.Errorf("%s over a record that is damaged on the server's disk = %q (%v), want bus.ErrUnreadableSubject", read.name, answer, err)
		}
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
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	for _, elsewhere := range []head{{h.owner, "another-repo", h.number, h.sha}, {"another-org", h.repo, h.number, h.sha}} {
		if err := record(store, elsewhere.check("build", 910, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
			t.Fatalf("record %s: %v", elsewhere.key(), err)
		}
		unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, elsewhere.key()), -1)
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
	if _, err := openStore(t, conn).NoteJobAttempt(ctx, job); err != nil {
		t.Errorf("the note of a job's second attempt = %v, want it kept", err)
	}
}

func readOnlyThroughTheLeader(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	info.Config.AllowDirect = false
	testnats.UpdateStream(t, js, info.Config)
}

// TestARecordIsReadBesideAMemberThatKnowsNoLeader: such a member answers the first asking of each question for
// the stream's state and of each read of a message. Each read of a record asks again, and the leader answers.
func TestARecordIsReadBesideAMemberThatKnowsNoLeader(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "95", fmt.Sprintf("%040x", 0x95)}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	if err := record(openStore(t, direct), h.check("lint", 951, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	conn := testnats.Connect(t, testnats.StartLeaderlessMember(t, testnats.URL(t), "KV_"+bus.CIStateBucket).URL())
	reader, writer, ctx := settlerReader(t, conn), dispatchWriter(t, conn), testwait.Context(t)
	for _, row := range listedRecordReads {
		t.Run(row.name, func(t *testing.T) {
			if got, err := row.read(ctx, reader, writer, h); err != nil || got != row.own {
				t.Errorf("the read answers %q (%v), want %q", got, err, row.own)
			}
		})
	}
}

// TestANewRecordIsMadeWhereNoLeaderAnswersTheRead: the store's client is one of a server that knows no leader,
// so no question reaches the leader. The leader still judges the create. A write onto held records alone makes
// none, so it is an error there.
func TestANewRecordIsMadeWhereNoLeaderAnswersTheRead(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name  string
		reads testnats.Answering
	}{
		{"no leader answers the read", testnats.AnswersAlone},
		{"the leader finds no message, and no leader answers the list that tells a missing record from an unread one", testnats.AnswersNever},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := head{"example-org", "example-repo", "96", fmt.Sprintf("%040x", 0x960+i)}
			direct, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			kept := openStore(t, direct)
			member := testnats.StartLeaderlessMember(t, testnats.URL(t), "KV_"+bus.CIStateBucket)
			member.Answers(testnats.AnswersNever, testnats.AnswersNever)
			store := openStore(t, testnats.Connect(t, member.URL()))
			member.Answers(testnats.AnswersAlone, row.reads)
			if _, err := store.updateHeld(t.Context(), h.owner, h.repo, h.number, h.sha, "", func(*State) bool { return true }); !errors.Is(err, bus.ErrNoLeaderAnswered) {
				t.Errorf("a write onto the held record of a head that has none answers %v, want bus.ErrNoLeaderAnswered", err)
			}
			if err := record(store, h.check("lint", 961, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
				t.Fatalf("record a new head beside a server that knows no leader: %v", err)
			}
			if stored := leaderStoredRecord(t, kept, h.key()); stored.state.Checks["lint"].CheckRunID != 961 {
				t.Errorf("the leader holds %+v, want the new head's record", stored.state)
			}
		})
	}
}

// TestARecordThatTheLeaderListedIsNotMadeAgain: a direct read and a first read from the leader find nothing, and
// the leader lists the key. Every later read is answered by a server that knows no leader. A leader that cannot
// load its subject index can take a create over a record that it lists, so a write makes none, for a listed
// record and for a listed entry of its commit's pending attempts.
func TestARecordThatTheLeaderListedIsNotMadeAgain(t *testing.T) {
	t.Parallel()
	for i, listed := range []string{"the record", "its pending entry"} {
		t.Run(listed, func(t *testing.T) {
			t.Parallel()
			h := head{"example-org", "example-repo", "99", fmt.Sprintf("%040x", 0x990+i)}
			direct, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			kept, key := openStore(t, direct), h.key()
			if i == 1 {
				key = pendingJobsKey(h.owner, h.repo, h.sha)
			}
			if _, err := kept.kv().Put(key, []byte(`{}`)); err != nil {
				t.Fatalf("put %s: %v", key, err)
			}
			unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
			reads := testnats.StartUnansweredRelayOn(t, unread.URL(), "$JS.API.STREAM.MSG.GET.KV_"+bus.CIStateBucket)
			testnats.RespondOn(t, direct, "test.no-leader-reads", testnats.Unavailable)
			store := openStore(t, testnats.Connect(t, reads.URL()))
			base := store.kv()
			copies := &readsOfCopies{KeyValue: base.Legacy(), key: key, first: []copyRead{{err: natsgo.ErrKeyNotFound}}}
			store.kv = func() bus.KeyValue { return bus.NewKeyValue(copies, base.WatchHandle(), base.Streams()) }
			missed := make(chan struct{}, 1)
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, key), 1)
			unread.Before(func(read bustest.StoredRead) {
				if read.Subject == testnats.KVSubject(bus.CIStateBucket, key) {
					select {
					case missed <- struct{}{}:
						reads.Misdirect(0, math.MaxInt, "test.no-leader-reads")
					default:
					}
				}
			})
			err := record(store, h.check("build", 991, "completed", "success", "2026-12-01T09:00:00Z"))
			if !errors.Is(err, bus.ErrUnreadableSubject) {
				t.Errorf("the write answers %v, want bus.ErrUnreadableSubject", err)
			}
			if len(missed) != 1 {
				t.Errorf("no read of %s reached the leader first", key)
			}
			if entry, err := kept.kv().GetFromLeader(testwait.Context(t), key); err != nil || entry.Revision() != 1 {
				t.Errorf("the leader holds %v (%v) under %s, want its first revision alone", entry, err, key)
			}
			if _, err := kept.kv().GetFromLeader(testwait.Context(t), h.key()); i == 1 && !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Errorf("the record of the unread pending entry answers %v, want none made", err)
			}
		})
	}
}

type readsOfCopies struct {
	natsgo.KeyValue
	key   string
	mu    sync.Mutex
	first []copyRead
}

type copyRead struct {
	entry natsgo.KeyValueEntry
	err   error
}

func (kv *readsOfCopies) Get(key string) (natsgo.KeyValueEntry, error) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	if key != kv.key || len(kv.first) == 0 {
		return kv.KeyValue.Get(key)
	}
	read := kv.first[0]
	kv.first = kv.first[1:]
	return read.entry, read.err
}

// TestTheReadsOfOneCallerShareTheSecondOfQuestions: no question reaches the leader. The tries of one job's
// records, and the reads of one pass's writer, ask again for one second in all. Each later read takes the first
// answer.
func TestTheReadsOfOneCallerShareTheSecondOfQuestions(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "97", fmt.Sprintf("%040x", 0x97)}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	openStore(t, direct)
	member := testnats.StartLeaderlessMember(t, testnats.URL(t), "KV_"+bus.CIStateBucket)
	member.Answers(testnats.AnswersNever, testnats.AnswersNever)
	conn := testnats.Connect(t, member.URL())
	store, writer, ctx := openStore(t, conn), dispatchWriter(t, conn), testwait.Context(t)
	var asked atomic.Int32
	member.Before(func() { asked.Add(1) })
	member.Answers(testnats.AnswersAlone, testnats.AnswersAlone)
	if heads, unread, err := store.recordsOnLeader(ctx, store.newBucketReads(), h.owner, h.repo, h.sha); !errors.Is(err, bus.ErrNotFromLeader) || heads != nil || unread != nil {
		t.Errorf("recordsOnLeader = %v, unread %v (%v), want bus.ErrNotFromLeader alone", heads, unread, err)
	}
	if got := asked.Swap(0); got > 100 {
		t.Errorf("the %d tries of recordsOnLeader asked %d questions, want one second of them and two for each try", pendingJobsAttempts, got)
	}
	if _, err := writer.RecordHeadRuns(ctx, contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, HeadListing{Runs: []contracts.CIObservation{h.check("build", 971, "completed", "success", "2026-12-01T09:00:00Z")}}); !errors.Is(err, bus.ErrNotFromLeader) {
		t.Errorf("RecordHeadRuns answers %v, want bus.ErrNotFromLeader from the list of the head's other records", err)
	}
	if got := asked.Swap(0); got > 25+3+pendingJobsAttempts {
		t.Errorf("a whole listing and the list of the head's other records asked %d questions, want one second of them and one for each later read", got)
	}
	delivery := bus.ShareLeaderAsks(ctx)
	for i := range 3 {
		made := head{h.owner, h.repo, fmt.Sprint(970 + i), fmt.Sprintf("%040x", 0x970+i)}
		if _, err := store.Record(delivery, made.check("build", 972, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
			t.Errorf("record %s, one of three new records of one delivery: %v", made.key(), err)
		}
	}
	if got := asked.Swap(0); got > 25+3*(3+pendingJobsAttempts) {
		t.Errorf("a delivery for three new records asked %d questions, want one second of them and one for each later read", got)
	}
	for read := range 5 {
		if _, err := writer.ReadHeadFromLeader(h.owner, h.repo, h.number, h.sha); !errors.Is(err, bus.ErrNoLeaderAnswered) {
			t.Errorf("ReadHeadFromLeader answers %v, want bus.ErrNoLeaderAnswered", err)
		}
		if got := asked.Swap(0); read > 0 && got > 2 {
			t.Errorf("read %d of the pass asked %d questions, want the first answer taken", read+1, got)
		}
	}
}

// TestAHeadsOwnRecordTheLeaderCannotReadIsNeverMissing: the reads of one key alone list nothing first,
// so the leader's answer to a listing is what tells its unread record from a missing one.
func TestAHeadsOwnRecordTheLeaderCannotReadIsNeverMissing(t *testing.T) {
	t.Parallel()
	h, missing := head{"example-org", "example-repo", "78", "7777777777777777777777777777777777777779"}, head{"example-org", "example-repo", "79", "777777777777777777777777777777777777777a"}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, direct)
	if err := record(store, h.check("build", 915, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	readOnlyThroughTheLeader(t, direct)
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	conn := testnats.Connect(t, unread.URL())
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	reader, err := OpenReader(t.Context(), conn, js)
	if err != nil {
		t.Fatalf("open the reader: %v", err)
	}
	writer, ctx := dispatchWriter(t, conn), testwait.Context(t)
	for _, row := range []struct {
		name string
		read func(h head) (bool, error)
	}{
		{"Reader.Head with no settler's lookup", func(h head) (bool, error) {
			_, present, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha)
			return present, err
		}},
		{"Writer.ReadHead", func(h head) (bool, error) {
			read, err := writer.ReadHead(h.owner, h.repo, h.number, h.sha)
			return read.Found, err
		}},
		{"Writer.ReadHeadFromLeader", func(h head) (bool, error) {
			read, err := writer.ReadHeadFromLeader(h.owner, h.repo, h.number, h.sha)
			return read.Found, err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if held, err := row.read(missing); err != nil || held {
				t.Fatalf("over a key the leader does not list = %t (%v), want none held", held, err)
			}
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, h.key()), -1)
			if held, err := row.read(h); !errors.Is(err, bus.ErrUnreadableSubject) || held {
				t.Fatalf("over a key the leader lists and does not read = %t (%v), want bus.ErrUnreadableSubject", held, err)
			}
			unread.Heal()
			if held, err := row.read(h); err != nil || !held {
				t.Fatalf("over a key the leader reads = %t (%v), want it held", held, err)
			}
		})
	}
}

// TestAStoppedRecordTheLeaderCannotReadAgainIsNeverMissing: a stopped record is read a second time, after
// the identity of its stream, and the block that holds it breaks between the two reads.
func TestAStoppedRecordTheLeaderCannotReadAgainIsNeverMissing(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "80", "777777777777777777777777777777777777777b"}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	putRecord(t, openStore(t, direct), h, func(st *State) { st.VerifyStopped, st.VerifyStops = "stopped", 1 })
	unread, subject := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket), testnats.KVSubject(bus.CIStateBucket, h.key())
	conn := testnats.Connect(t, unread.URL())
	t.Cleanup(conn.Close)
	writer := dispatchWriter(t, conn)
	unread.Before(func(read bustest.StoredRead) {
		if read.Subject == subject {
			unread.Fail(bustest.LastRead, subject, -1)
		}
	})
	if read, err := writer.ReadHeadFromLeader(h.owner, h.repo, h.number, h.sha); !errors.Is(err, bus.ErrUnreadableSubject) || read.Found {
		t.Fatalf("over a stopped record that is not read again = %+v (%v), want bus.ErrUnreadableSubject", read, err)
	}
	unread.Before(nil)
	unread.Heal()
	if read, err := writer.ReadHeadFromLeader(h.owner, h.repo, h.number, h.sha); err != nil || !read.Stopped {
		t.Fatalf("over a stopped record that the leader reads = %+v (%v), want its stop", read, err)
	}
}

// TestANoteOntoAHeldRecordTheLeaderCannotReadIsAnError: the store's copy holds the record of the job's
// commit, and the leader lists it and finds no message there. The note is refused at once, not dropped,
// and the same note is on the record once the leader reads it.
func TestANoteOntoAHeldRecordTheLeaderCannotReadIsAnError(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "76", "7777777777777777777777777777777777777776"}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	kept := openStore(t, direct)
	if err := record(kept, h.check("build", 912, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	readOnlyThroughTheLeader(t, direct)
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	store, ctx := openStore(t, testnats.Connect(t, unread.URL())), testwait.Context(t)
	if err := store.watcher.WaitReady(ctx); err != nil {
		t.Fatalf("wait for the store's copy: %v", err)
	}
	job := contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 913, Attempt: 2}
	attempt := func() int {
		entry, err := kept.kv().GetFromLeader(ctx, h.key())
		if err != nil {
			t.Fatalf("read %s: %v", h.key(), err)
		}
		st, _, err := DecodeState(kvwatch.Entry{Key: h.key(), Value: entry.Value()})
		if err != nil {
			t.Fatalf("decode %s: %v", h.key(), err)
		}
		return st.JobAttempts[checkRunID(job.JobID)]
	}

	var reads atomic.Int64
	unread.Before(func(bustest.StoredRead) { reads.Add(1) })
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, h.key()), -1)
	if _, err := store.NoteJobAttempt(ctx, job); !errors.Is(err, bus.ErrUnreadableSubject) || reads.Load() > 3 {
		t.Errorf("the note of a job onto a record the leader lists and does not read = %v, want bus.ErrUnreadableSubject at the write's own read and two of a listed key, not %d reads", err, reads.Load())
	}
	unread.Heal()
	if got := attempt(); got != 0 {
		t.Fatalf("after the refused note %s names attempt %d of the job, want none", h.key(), got)
	}
	if _, err := store.NoteJobAttempt(ctx, job); err != nil {
		t.Fatalf("the note of a job onto a record the leader reads again: %v", err)
	}
	if got := attempt(); got != job.Attempt {
		t.Errorf("%s names attempt %d of the job, want %d", h.key(), got, job.Attempt)
	}
}

// TestANoteGoesPastARecordThatDoesNotDecode: the value of a record of the job's commit, under another
// spelling of its repository, is no record. A WARN names its key, the note is kept, and the commit's
// next record takes it.
func TestANoteGoesPastARecordThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "77", "7777777777777777777777777777777777777778"}
	broken := head{"Example-Org", h.repo, h.number, h.sha}
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	var logged logtest.Buffer
	store, ctx := openStoreLogging(t, conn, logging.NewWithWriter("test", &logged)), testwait.Context(t)
	if _, err := store.kv().PutWithin(ctx, broken.key(), []byte(`{"owner":`)); err != nil {
		t.Fatalf("put %s: %v", broken.key(), err)
	}
	job := contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 917, Attempt: 2}
	if _, err := store.NoteJobAttempt(ctx, job); err != nil {
		t.Fatalf("the note of a job beside a record that does not decode: %v", err)
	}
	if err := record(store, h.check("build", 914, "completed", "failure", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	entry, err := store.kv().GetFromLeader(ctx, h.key())
	if err != nil {
		t.Fatalf("read %s: %v", h.key(), err)
	}
	if st, _, err := DecodeState(kvwatch.Entry{Key: h.key(), Value: entry.Value()}); err != nil || st.JobAttempts[checkRunID(job.JobID)] != job.Attempt {
		t.Fatalf("%s names attempt %d of the job (%v), want %d", h.key(), st.JobAttempts[checkRunID(job.JobID)], err, job.Attempt)
	}
	if heads, unread, err := store.recordsOnLeader(ctx, store.newBucketReads(), h.owner, h.repo, h.sha); err != nil || unread != nil || len(heads) != 1 || heads[0].Owner != h.owner {
		t.Fatalf("the records of the commit = %+v, unread %v (%v), want %s alone", heads, unread, err, h.key())
	}
	lines := logtest.JSONLines(t, logged.String())
	if got := slices.DeleteFunc(lines, func(line map[string]any) bool {
		return line["key"] != broken.key() || line["msg"] != "ci record of the event's commit does not decode, so this event is not written onto it"
	}); len(got) != 2 {
		t.Fatalf("%d lines name %s, want one for each of the two readings: %q", len(got), broken.key(), logged.String())
	}
}

func leaderStoredRecord(t *testing.T, store *Store, key string) storedRecord {
	t.Helper()
	entry, err := store.kv().GetFromLeader(testwait.Context(t), key)
	if err != nil {
		t.Fatal(err)
	}
	state, _, err := DecodeState(kvwatch.Entry{Key: key, Value: entry.Value()})
	if err != nil {
		t.Fatal(err)
	}
	return storedRecord{state: state, revision: entry.Revision()}
}

func beforeItsFirstRead(t *testing.T, store *Store) {
	t.Helper()
	unread(t, store)
	if store.watcher.Following() {
		t.Fatal("the listener's copy follows its bucket before its first read")
	}
}

func TestAnUnreadableHeldRecordTakesPrecedenceOverASizeRefusal(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"check run", "job attempt", "dropped run"} {
		for _, row := range []struct {
			unreadNumber string
			behind       bool
		}{{"101", false}, {"102", false}, {"101", true}, {"102", true}} {
			unreadNumber := row.unreadNumber
			t.Run(fmt.Sprintf("%s/%s/behind=%t", kind, unreadNumber, row.behind), func(t *testing.T) {
				t.Parallel()
				direct, cleanup := connectNATS(t)
				t.Cleanup(cleanup)
				kept := openStore(t, direct)
				for _, number := range []string{"101", "102", "103"} {
					h := head{"example-org", "example-repo", number, heldCommit}
					putRecord(t, kept, h, func(st *State) {
						if number != unreadNumber && number != "103" {
							if kind == "check run" {
								st.RepositoryNodeID = strings.Repeat("<", maxRecordBytes/6)
							} else {
								st.Overflowed = true
							}
						}
					})
				}
				readOnlyThroughTheLeader(t, direct)
				unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
				store := openStore(t, testnats.Connect(t, unread.URL()))
				ctx := testwait.Context(t)
				if err := store.watcher.WaitReady(ctx); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "three held records", func() bool {
					return len(store.heldHeads("example-org", "example-repo", heldCommit)) == 3
				})
				if row.behind {
					beforeItsFirstRead(t, store)
				}
				h := head{"example-org", "example-repo", "103", heldCommit}
				before := leaderStoredRecord(t, kept, h.key())
				write := func() error {
					var decision Decision
					var err error
					switch kind {
					case "check run":
						var records []HeldRecord
						records, err = store.RecordHeld(ctx, heldRun(h.owner, h.repo, h.sha))
						if len(records) == 0 || records[len(records)-1].Number != h.number {
							t.Errorf("the delivery = %+v, want the healthy third record", records)
						}
					case "job attempt":
						decision, err = store.NoteJobAttempt(ctx, contracts.JobAttempt{
							Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 913, Attempt: 2,
						})
					case "dropped run":
						decision, err = store.NoteDroppedRun(ctx, droppedRun(h, "", 917))
					}
					if kind != "check run" && decision != DecisionTransition && decision != DecisionRepeat {
						t.Errorf("the healthy head contributed %q, want its transition or repeat", decision)
					}
					return err
				}
				unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, Key(h.owner, h.repo, unreadNumber, h.sha)), -1)
				err := write()
				if !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, bus.ErrTooLarge) || errors.Is(err, contracts.ErrCIRecordBound) {
					t.Fatalf("the delivery = %v, want only the retry-worthy unread error", err)
				}
				if beside, ok := errors.AsType[*UnreadBesideRefusal](err); !ok || !errors.Is(beside.Refused, contracts.ErrCIRecordBound) {
					t.Errorf("the unread error %#v carries no refusal of the other record, want the one past its bound", err)
				}
				healthy := leaderStoredRecord(t, kept, h.key())
				if healthy.revision <= before.revision {
					t.Fatal("the healthy third record did not take the delivery")
				}
				switch kind {
				case "check run":
					if healthy.state.Checks["lint"].CheckRunID != 500 {
						t.Fatal("the healthy record has no delivered check run")
					}
				case "job attempt":
					if healthy.state.JobAttempts[913] != 2 {
						t.Fatal("the healthy record has no delivered job attempt")
					}
				case "dropped run":
					if !slices.Equal(healthy.state.DroppedRuns["9000"], []checkRunID{917}) {
						t.Fatal("the healthy record has no delivered dropped run")
					}
				}
				unread.Heal()
				if err := write(); !errors.Is(err, contracts.ErrCIRecordBound) || errors.Is(err, bus.ErrUnreadableSubject) {
					t.Fatalf("the delivery after healing = %v, want the typed record-bound refusal", err)
				}
				if again := leaderStoredRecord(t, kept, h.key()); again.revision != healthy.revision {
					t.Fatal("the healthy record was written again on redelivery")
				}
			})
		}
	}
}

func TestACASRefusesAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	kept := openStore(t, direct)
	h := head{"example-org", "example-repo", "104", heldCommit}
	putRecord(t, kept, h, func(st *State) { st.VerifyStopped, st.VerifyStops = "stopped", 1 })
	before := getRecord(t, kept, h.key())
	readOnlyThroughTheLeader(t, direct)
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	writer, ctx := dispatchWriter(t, testnats.Connect(t, unread.URL())), testwait.Context(t)
	apply := func() (bool, error) {
		kv := writer.store.kv()
		_, _, changed, err := writer.store.casRecord(ctx, kv, h.key(), kv.Update, func(st *State) (bool, error) {
			st.VerifyStopped, st.VerifyStops = "", 0
			return true, nil
		})
		return changed, err
	}
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, h.key()), -1)
	if changed, err := apply(); changed || !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the unread record = changed %t (%v), want ErrUnreadableSubject", changed, err)
	}
	if got := leaderStoredRecord(t, kept, h.key()); got.revision != before.revision || got.state.VerifyStopped != "stopped" {
		t.Fatal("the refused operation changed the unread record")
	}
	unread.Heal()
	if changed, err := apply(); err != nil || !changed {
		t.Fatalf("the readable record = changed %t (%v), want the stop cleared", changed, err)
	}
	if err := kept.kv().Delete(h.key()); err != nil {
		t.Fatal(err)
	}
	if changed, err := apply(); changed || !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the deleted record = changed %t (%v), want natsgo.ErrKeyNotFound", changed, err)
	}
}

func TestVerifyPlacesGoesPastARecordTheLeaderCannotRead(t *testing.T) {
	t.Parallel()
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	kept := openStore(t, direct)
	holder := dispatchWriter(t, direct, WithWriterClock(stampsOn(t, fake)))
	stream, ctx := streamOf(t, holder), testwait.Context(t)
	var requests []contracts.CIVerifyRequest
	for i, number := range []string{"131", "132"} {
		h := head{"example-org", "example-repo", number, heldCommit}
		putRecord(t, kept, h, func(*State) {})
		request := contracts.CIVerifyRequest{Head: contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, Revision: uint64(i + 1), Stream: stream}
		requests = append(requests, request)
	}
	hold := func(request contracts.CIVerifyRequest) time.Time {
		t.Helper()
		fake.Advance(time.Minute)
		held := time.UnixMilli(fake.Now().UnixMilli())
		if marked, err := holder.MarkHeld(ctx, request.Head, request.Revision, stream); err != nil || !marked {
			t.Fatalf("a hold of request %d: marked %v, %v", request.Revision, marked, err)
		}
		return held
	}
	known := []time.Time{hold(requests[0]), hold(requests[1])}
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	reader := dispatchWriter(t, testnats.Connect(t, unread.URL()), WithWriterClock(stampsOn(t, fake)))
	require := func(what string, unreadable bool, want ...time.Time) {
		t.Helper()
		places, err := reader.VerifyPlaces(ctx, requests)
		if errors.Is(err, bus.ErrUnreadableSubject) != unreadable || !unreadable && err != nil {
			t.Fatalf("%s: error %v, want an unreadable record named: %v", what, err, unreadable)
		}
		for i, place := range places {
			if !place.Held.Equal(want[i]) {
				t.Errorf("%s: request %d stands at %v, want %v", what, i+1, place.Held, want[i])
			}
		}
	}
	require("both records read", false, known...)
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, Key(requests[0].Head.Owner, requests[0].Head.Repo, requests[0].Head.Number, requests[0].Head.SHA)), -1)
	for range 2 {
		hold(requests[0])
		require("the first record unread", true, known[0], hold(requests[1]))
	}
	unread.Heal()
	healed := []time.Time{hold(requests[0]), hold(requests[1])}
	require("both records read again", false, healed...)
}

func TestStoredAtDistinguishesAnUnreadableKeyFromAnOldRevision(t *testing.T) {
	t.Parallel()
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	kept := openStore(t, direct)
	h := head{"example-org", "example-repo", "105", heldCommit}
	putRecord(t, kept, h, func(*State) {})
	first := getRecord(t, kept, h.key())
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	store := openStore(t, testnats.Connect(t, unread.URL()))
	unread.FailWhere(func(read bustest.StoredRead) bool {
		return read.Kind == bustest.SequenceRead && read.Seq == first.revision
	})
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, h.key()), -1)
	if _, err := store.storedAt(h.key(), first.revision); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("storedAt over an unreadable listed key = %v, want ErrUnreadableSubject", err)
	}
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, h.key()), 0)
	if got, err := store.storedAt(h.key(), first.revision); err != nil || got.Number != h.number {
		t.Fatalf("storedAt when the newest read recovers the asked revision = %+v (%v)", got, err)
	}
	unread.Heal()
	if got, err := store.storedAt(h.key(), first.revision); err != nil || got.Number != h.number {
		t.Fatalf("storedAt once readable = %+v (%v)", got, err)
	}
	putRecord(t, kept, h, func(st *State) { st.Generation++ })
	if _, err := store.storedAt(h.key(), first.revision); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("storedAt of an old revision beside a readable key = %v, want ErrKeyNotFound", err)
	}
	if err := kept.kv().Delete(h.key()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.storedAt(h.key(), first.revision); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("storedAt of a deleted key = %v, want ErrKeyNotFound", err)
	}
}

func TestStoredAtReturnsARefusedListingAfterARevisionMiss(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	granted := testnats.StartNkeyGranted(t, public, ">")
	unread := bustest.StartUnreadableKeys(t, granted.URL, bus.CIStateBucket)
	client, err := bus.Connect([]string{unread.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	store := openStore(t, bustest.Fixture(client.Connection()))
	h := head{"example-org", "example-repo", "106", heldCommit}
	putRecord(t, store, h, func(*State) {})
	before := getRecord(t, store, h.key())
	store.watcher.Stop()
	unread.FailWhere(func(read bustest.StoredRead) bool {
		return read.Kind == bustest.SequenceRead && read.Seq == before.revision
	})
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, h.key()), -1)
	granted.Grant(t, "_INBOX.>", "$JS.API.INFO", "$JS.API.STREAM.MSG.GET.KV_"+bus.CIStateBucket)
	if _, err := store.storedAt(h.key(), before.revision); !errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("storedAt after its listing was refused = %v, want the refusal, not a missing revision", err)
	}
	granted.Grant(t, ">")
	unread.Heal()
	if state, err := store.storedAt(h.key(), before.revision); err != nil || state.Number != h.number {
		t.Fatalf("storedAt after the read grant returns = %+v (%v)", state, err)
	}
}
