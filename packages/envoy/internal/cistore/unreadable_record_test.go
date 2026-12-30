package cistore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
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
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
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
		if err != nil {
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

// TestAWriteReadsAnotherCopyAgainWhereNoLeaderAnswers: the store's client is one of a server that knows no
// leader, so no question reaches the leader. A direct read is answered by a copy at random. The first ones come
// from copies that are behind, or are lost. The write lands within its budget, and keeps what the record holds.
func TestAWriteReadsAnotherCopyAgainWhereNoLeaderAnswers(t *testing.T) {
	t.Parallel()
	lost := errors.New("the direct read got no answer")
	for i, row := range []struct {
		name     string
		existing bool
		heldOnly bool
		writes   int32
		first    func(older natsgo.KeyValueEntry) []copyRead
	}{
		{name: "the first copy holds an older revision", existing: true, writes: 2, first: func(older natsgo.KeyValueEntry) []copyRead { return []copyRead{{entry: older}} }},
		{name: "the first copy holds no record", existing: true, writes: 2, first: func(natsgo.KeyValueEntry) []copyRead { return []copyRead{{err: natsgo.ErrKeyNotFound}} }},
		{name: "the first copy holds an older revision, the next one no record", existing: true, writes: 2, first: func(older natsgo.KeyValueEntry) []copyRead {
			return []copyRead{{entry: older}, {err: natsgo.ErrKeyNotFound}}
		}},
		{name: "a write onto held records alone, and the first copy holds none", existing: true, heldOnly: true, writes: 1, first: func(natsgo.KeyValueEntry) []copyRead { return []copyRead{{err: natsgo.ErrKeyNotFound}} }},
		{name: "a new record after a lost read", writes: 1, first: func(natsgo.KeyValueEntry) []copyRead { return []copyRead{{err: lost}} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := head{"example-org", "example-repo", "98", fmt.Sprintf("%040x", 0x980+i)}
			direct, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			kept := openStore(t, direct)
			var older natsgo.KeyValueEntry
			if row.existing {
				if err := record(kept, h.check("build", 981, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
					t.Fatalf("record %s: %v", h.key(), err)
				}
				var err error
				if older, err = kept.kv().GetFromLeader(testwait.Context(t), h.key()); err != nil {
					t.Fatalf("read the first revision: %v", err)
				}
				if err := record(kept, h.check("lint", 982, "completed", "success", "2026-12-01T09:01:00Z")); err != nil {
					t.Fatalf("record %s again: %v", h.key(), err)
				}
			}
			member := testnats.StartLeaderlessMember(t, testnats.URL(t), "KV_"+bus.CIStateBucket)
			member.Answers(testnats.AnswersNever, testnats.AnswersNever)
			store := openStore(t, testnats.Connect(t, member.URL()))
			base := store.kv()
			copies := &readsOfCopies{KeyValue: base.Legacy(), key: h.key(), first: row.first(older)}
			store.kv = func() bus.KeyValue { return bus.NewKeyValue(copies, base.WatchHandle(), base.Streams()) }
			member.Answers(testnats.AnswersAlone, testnats.AnswersAlone)
			var writes atomic.Int32
			store.casHook = func(string) { writes.Add(1) }
			var err error
			if row.heldOnly {
				_, err = store.updateHeld(testwait.Context(t), h.owner, h.repo, h.number, h.sha, "", func(st *State) bool {
					st.JobAttempts = map[checkRunID]int{984: 2}
					return true
				})
			} else {
				err = record(store, h.check("test", 983, "completed", "failure", "2026-12-01T09:02:00Z"))
			}
			if err != nil {
				t.Fatalf("the write beside a server that knows no leader: %v", err)
			}
			if got := writes.Load(); got != row.writes {
				t.Errorf("the leader was sent %d writes, want %d: none that makes a record after it refused one", got, row.writes)
			}
			stored := leaderStoredRecord(t, kept, h.key()).state
			if row.heldOnly && stored.JobAttempts[984] != 2 || !row.heldOnly && stored.Checks["test"].CheckRunID != 983 {
				t.Errorf("the leader holds %+v, want the write in it", stored)
			}
			if row.existing && (stored.Checks["build"].CheckRunID != 981 || stored.Checks["lint"].CheckRunID != 982) {
				t.Errorf("the leader holds the checks %+v, want the two older ones kept", stored.Checks)
			}
		})
	}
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
	if heads, err := store.recordsOnLeader(ctx, h.owner, h.repo, h.sha); !errors.Is(err, bus.ErrNotFromLeader) || heads != nil {
		t.Errorf("recordsOnLeader = %v (%v), want bus.ErrNotFromLeader", heads, err)
	}
	if got := asked.Swap(0); got > 100 {
		t.Errorf("the %d tries of recordsOnLeader asked %d questions, want one second of them and two for each try", pendingJobsAttempts, got)
	}
	if _, err := writer.RecordHeadRuns(ctx, contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, []contracts.CIObservation{h.check("build", 971, "completed", "success", "2026-12-01T09:00:00Z")}); !errors.Is(err, bus.ErrNotFromLeader) {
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
		if _, err := writer.CarriesHead(h.owner, h.repo, h.number, h.sha); !errors.Is(err, bus.ErrNotFromLeader) {
			t.Errorf("CarriesHead answers %v, want bus.ErrNotFromLeader", err)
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
	reader, err := OpenReader(conn, js)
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

// TestTheMarksOfTheRecordsTheLeaderReadsStand: the leader cannot open the block of one record, and the
// marks it does read are answered beside the error, by a read past a cursor and by a whole one alike.
// The next read goes on from the last record whose mark was read, and one that found none from its own
// cursor. A whole read names the repository of every record, the one that it did not read among them.
// The block breaks as the watch of that number, breaksAt, is made.
func TestTheMarksOfTheRecordsTheLeaderReadsStand(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	repos := []string{"first-repo", "middle-repo", "last-repo"}
	revisions := make([]uint64, len(repos))
	for i := range revisions {
		h := head{"example-org", repos[i], strconv.Itoa(81 + i), fmt.Sprintf("%040x", 0x81+i)}
		if err := record(store, h.check("build", uint64(918+i), "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
			t.Fatalf("record %s: %v", h.key(), err)
		}
		entry, err := store.kv().GetFromLeader(testwait.Context(t), h.key())
		if err != nil {
			t.Fatalf("read %s: %v", h.key(), err)
		}
		revisions[i] = entry.Revision()
	}
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	writer := dispatchWriter(t, testnats.Connect(t, unread.URL()))
	base := writer.store.kv()
	watches := &kvwatchtest.EarlyWatches{KeyValue: base.WatchHandle()}
	writer.store.kv = func() bus.KeyValue { return bus.NewKeyValue(base.Legacy(), watches, base.Streams()) }
	ctx, now := testwait.Context(t), time.Now()
	from := MarksCursor{Revision: revisions[0] - 1, At: now.Add(-time.Minute)}
	var broken atomic.Bool
	for _, row := range []struct {
		name            string
		from            MarksCursor
		first, through  int
		delivered       []int
		marked          bool
		cursor          MarksCursor
		wantUnreadAgain bool
		breaksAt        int
	}{
		{"the record in the middle", from, 1, 1, []int{1, 0}, true, MarksCursor{revisions[2], now}, false, 0},
		{"the newest record", from, 2, 2, []int{2, 0}, true, MarksCursor{revisions[1], now}, true, 0},
		{"each record", from, 0, 2, []int{0, 0}, false, from, true, 0},
		{"the record in the middle, read whole", MarksCursor{}, 1, 1, []int{1, 0}, true, MarksCursor{revisions[2], now}, false, 0},
		{"the newest record, read whole", MarksCursor{}, 2, 2, []int{2, 2}, true, MarksCursor{revisions[1], now}, true, 0},
		{"each record, read whole", MarksCursor{}, 0, 2, []int{0, 0}, false, MarksCursor{}, true, 0},
		{"the record in the middle, read whole by watches that end early", MarksCursor{}, 1, 1, []int{1, 0, 1, 0}, true, MarksCursor{revisions[2], now}, false, 0},
		{"the newest record, whose key was read before its block broke", MarksCursor{}, 2, 2, []int{3, 2}, true, MarksCursor{revisions[1], now}, true, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			broken.Store(row.breaksAt == 0)
			watches.Before = func(watch int) {
				if watch == row.breaksAt {
					broken.Store(true)
				}
			}
			unread.FailWhere(func(read bustest.StoredRead) bool {
				if !broken.Load() {
					return false
				}
				if read.Kind == bustest.LastRead {
					return row.through == len(revisions)-1
				}
				return revisions[row.first] <= read.Seq && read.Seq <= revisions[row.through]
			})
			watches.End(row.delivered...)
			marks, err := writer.ReadMarks(ctx, now, now.Add(-time.Hour), row.from)
			if !errors.Is(err, bus.ErrUnreadableSubject) || marks.Newest.IsZero() == row.marked || marks.Cursor != row.cursor {
				t.Fatalf("ReadMarks = %+v (%v), want a mark %t, the cursor %+v and bus.ErrUnreadableSubject", marks, err, row.marked, row.cursor)
			}
			if whole := row.from.At.IsZero(); marks.Whole != whole {
				t.Fatalf("the read says whole %t, want %t", marks.Whole, whole)
			} else if whole {
				requireNames(t, marks, repos...)
			}
			watches.End(0, 0)
			if _, err := writer.ReadMarks(ctx, now, now.Add(-time.Hour), marks.Cursor); errors.Is(err, bus.ErrUnreadableSubject) != row.wantUnreadAgain {
				t.Fatalf("the read past that cursor = %v, want the record unread again: %t", err, row.wantUnreadAgain)
			}
		})
	}
}

// TestAReadOfTheMarksBesideWritesThatNeverPauseMissesNoName: a record is written again as each watch of
// the read is made, behind another write, and the watch ends between the two. No watch delivers the
// record, and the read holds its repository's name all the same.
func TestAReadOfTheMarksBesideWritesThatNeverPauseMissesNoName(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store, writer, ctx := openStore(t, conn), dispatchWriter(t, conn), testwait.Context(t)
	rewritten, other := head{"example-org", "rewritten", "91", fmt.Sprintf("%040x", 0x91)}, head{"example-org", "other", "92", fmt.Sprintf("%040x", 0x92)}
	values := map[string][]byte{}
	for i, h := range []head{rewritten, other} {
		if err := record(store, h.check("build", uint64(931+i), "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
			t.Fatalf("record %s: %v", h.key(), err)
		}
		entry, err := store.kv().GetFromLeader(ctx, h.key())
		if err != nil {
			t.Fatalf("read %s: %v", h.key(), err)
		}
		values[h.key()] = entry.Value()
	}
	base := writer.store.kv()
	const early = 4
	watches := &kvwatchtest.EarlyWatches{KeyValue: base.WatchHandle(), Before: func(watch int) {
		for _, h := range []head{other, rewritten} {
			if watch >= early {
				return
			}
			if _, err := base.WatchHandle().Put(ctx, h.key(), values[h.key()]); err != nil {
				t.Errorf("write %s again: %v", h.key(), err)
			}
		}
	}}
	watches.End(1, 1, 1, 1)
	writer.store.kv = func() bus.KeyValue { return bus.NewKeyValue(base.Legacy(), watches, base.Streams()) }
	now := time.Now()
	marks, err := writer.ReadMarks(ctx, now, now.Add(-time.Hour), MarksCursor{})
	if err != nil || !marks.Whole || marks.Newest.IsZero() {
		t.Fatalf("ReadMarks = %+v (%v), want a whole read with a mark", marks, err)
	}
	if made := watches.Made(); made <= early {
		t.Fatalf("the read made %d watches, want more than the %d that end early", made, early)
	}
	requireNames(t, marks, rewritten.repo, other.repo)
}

// TestAReadOfTheMarksGoesOnBesideAMemberThatKnowsNoLeader: such a member answers the first question for the
// stream's state, and the leader the second. The marks are read in the same pass.
func TestAReadOfTheMarksGoesOnBesideAMemberThatKnowsNoLeader(t *testing.T) {
	t.Parallel()
	now, h := time.Now(), head{"example-org", "example-repo", "95", fmt.Sprintf("%040x", 0x95)}
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	if err := record(openStore(t, direct), h.check("build", 951, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	member := testnats.StartLeaderlessMember(t, testnats.URL(t), "KV_"+bus.CIStateBucket)
	member.Answers(testnats.AnswersNever, testnats.AnswersNever)
	writer := dispatchWriter(t, testnats.Connect(t, member.URL()))
	member.Answers(testnats.AnswersFirst, testnats.AnswersNever)
	marks, err := writer.ReadMarks(testwait.Context(t), now, now.Add(-time.Hour), MarksCursor{})
	if err != nil || !marks.Whole || marks.Cursor.Revision != 1 || marks.Newest.IsZero() {
		t.Errorf("ReadMarks = %+v (%v), want the mark of the one record", marks, err)
	}
}

// TestAReadOfTheMarksTakesNoAnswerOfAMemberThatIsStillStarting: the leader cannot open the block of the
// newest record, and one answer about the stream is of a member of its copies that has no Raft node yet and
// holds nothing. The read is an error, so its caller keeps its cursor, and the next read asks for the newest
// record again. A whole read says no Whole beside that error, so no head is judged by the names it lacks.
func TestAReadOfTheMarksTakesNoAnswerOfAMemberThatIsStillStarting(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, row := range []struct {
		name       string
		ofSubjects bool
		nth        int32
		from       MarksCursor
	}{
		{"where the stream ends, as the read starts", false, 1, MarksCursor{At: now.Add(-time.Minute)}},
		{"where the stream ends, as a whole read starts", false, 1, MarksCursor{}},
		{"whether the newest record is listed", true, 1, MarksCursor{At: now.Add(-time.Minute)}},
		{"where the stream ends, beside the unread record", false, 2, MarksCursor{At: now.Add(-time.Minute)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			direct, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			h := head{"example-org", "example-repo", "93", fmt.Sprintf("%040x", 0x93)}
			if err := record(openStore(t, direct), h.check("build", 941, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
				t.Fatalf("record %s: %v", h.key(), err)
			}
			unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
			member := testnats.StartStartingMember(t, unread.URL(), "KV_"+bus.CIStateBucket)
			relayed := testnats.Connect(t, member.URL())
			t.Cleanup(relayed.Close)
			writer, ctx := dispatchWriter(t, relayed), testwait.Context(t)
			base := writer.store.kv()
			watches := &kvwatchtest.EarlyWatches{KeyValue: base.WatchHandle()}
			writer.store.kv = func() bus.KeyValue { return bus.NewKeyValue(base.Legacy(), watches, base.Streams()) }
			watches.End(0, 0)
			unread.FailWhere(func(bustest.StoredRead) bool { return true })
			var asked atomic.Int32
			member.Answers(func(ofSubjects bool) bool {
				return ofSubjects == row.ofSubjects && (ofSubjects || asked.Add(1) >= row.nth)
			})
			marks, err := writer.ReadMarks(ctx, now, now.Add(-time.Hour), row.from)
			if notLeader := errors.Is(err, bus.ErrNotFromLeader) || errors.Is(err, kvwatch.ErrNotFromLeader); !notLeader || marks.Whole || marks.Cursor != (MarksCursor{}) {
				t.Fatalf("ReadMarks = %+v (%v), want no marks, and an error that says that the leader did not answer", marks, err)
			}
			member.Answers(nil)
			watches.End(0, 0)
			if marks, err := writer.ReadMarks(ctx, now, now.Add(-time.Hour), row.from); !errors.Is(err, bus.ErrUnreadableSubject) || marks.Cursor != row.from {
				t.Fatalf("the next read, which the leader answers = %+v (%v), want the cursor %+v and bus.ErrUnreadableSubject", marks, err, row.from)
			}
		})
	}
}

func requireNames(t *testing.T, marks Marks, repos ...string) {
	t.Helper()
	for _, repo := range repos {
		held := 0
		for range marks.Spellings.Of("example-org", repo) {
			held++
		}
		if held != 1 {
			t.Errorf("the read holds %d names of example-org/%s, want 1", held, repo)
		}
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
	if heads, err := store.recordsOnLeader(ctx, h.owner, h.repo, h.sha); err != nil || len(heads) != 1 || heads[0].Owner != h.owner {
		t.Fatalf("the records of the commit = %+v (%v), want %s alone", heads, err, h.key())
	}
	lines := logtest.JSONLines(t, logged.String())
	if got := slices.DeleteFunc(lines, func(line map[string]any) bool {
		return line["key"] != broken.key() || line["msg"] != "ci record of a job's commit does not decode, so the job's attempt is not noted on it"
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

func TestAHeldWebhookWritesTheHealthyRecordPastAnUnreadableOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		kind                string
		anotherCopy, behind bool
	}{
		{"check run", false, false}, {"check suite", false, false}, {"suite facts", false, false},
		{"status", false, false}, {"job attempt", false, false}, {"dropped run", false, false},
		{"check run", true, false}, {"check suite", true, false}, {"suite facts", true, false},
		{"status", true, false}, {"job attempt", true, false}, {"dropped run", true, false},
		{"check run", false, true}, {"check suite", false, true}, {"suite facts", false, true},
		{"status", false, true}, {"job attempt", false, true}, {"dropped run", false, true},
	} {
		kind, name := row.kind, row.kind
		if row.anotherCopy {
			name += " where another copy answers the first read"
		}
		if row.behind {
			name += " before the first read of the listener's copy"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			direct, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			kept := openStore(t, direct)
			first := head{"example-org", "example-repo", "101", heldCommit}
			second := head{first.owner, first.repo, "102", first.sha}
			for _, h := range []head{first, second} {
				putRecord(t, kept, h, func(*State) {})
			}
			if !row.anotherCopy {
				readOnlyThroughTheLeader(t, direct)
			}
			unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
			store := openStore(t, testnats.Connect(t, unread.URL()))
			ctx := testwait.Context(t)
			if err := store.watcher.WaitReady(ctx); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "both records in the commit index", func() bool {
				return len(store.heldHeads(first.owner, first.repo, first.sha)) == 2
			})
			if row.behind {
				beforeItsFirstRead(t, store)
			}
			write := func() error {
				var records []HeldRecord
				var err error
				var decision Decision
				switch kind {
				case "check run":
					records, err = store.RecordHeld(ctx, heldRun(first.owner, first.repo, first.sha))
				case "check suite":
					observation := first.suite("9021", "completed", "success", "2026-12-17T03:10:00Z")
					observation.Number = ""
					records, err = store.RecordHeld(ctx, observation)
				case "suite facts":
					records, err = store.RecordSuiteEventHeld(ctx, contracts.SuiteEventObservation{
						Owner: first.owner, Repo: first.repo, SHA: first.sha, SuiteID: "9021", Event: "pull_request", Attempt: 2,
					})
				case "status":
					records, err = store.RecordStatusHeld(ctx, heldStatus(first.owner, first.repo, first.sha, "success", "2026-12-17T03:10:00Z"))
				case "job attempt":
					decision, err = store.NoteJobAttempt(ctx, contracts.JobAttempt{Owner: first.owner, Repo: first.repo, SHA: first.sha, JobID: 913, Attempt: 2})
				case "dropped run":
					decision, err = store.NoteDroppedRun(ctx, droppedRun(first, "", 917))
				}
				if kind == "job attempt" || kind == "dropped run" {
					if decision != DecisionTransition && decision != DecisionRepeat {
						t.Errorf("the healthy record contributed decision %q, want its transition or repeat", decision)
					}
				} else if len(records) == 0 || records[len(records)-1].Number != second.number {
					t.Errorf("the completed records %+v omit the healthy second pull request", records)
				}
				return err
			}
			before := leaderStoredRecord(t, kept, first.key())
			store.casHook = func(key string) {
				if key != first.key() {
					return
				}
				if !row.anotherCopy {
					t.Error("the unread record reached a create or update")
					return
				}
				entry, err := kept.kv().GetFromLeader(ctx, key)
				if err != nil {
					t.Errorf("read the record before the refused update: %v", err)
					return
				}
				if before.revision, err = kept.kv().PutWithin(ctx, key, entry.Value()); err != nil {
					t.Errorf("have the server refuse the update: %v", err)
				}
			}
			healthy := leaderStoredRecord(t, kept, second.key())
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, first.key()), -1)
			if err := write(); !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, bus.ErrTooLarge) {
				t.Fatalf("the webhook beside the unread first record = %v, want ErrUnreadableSubject for retry", err)
			}
			store.casHook = nil
			if got := leaderStoredRecord(t, kept, first.key()); got.revision != before.revision {
				t.Fatalf("the unread record changed from revision %d to %d", before.revision, got.revision)
			}
			got := leaderStoredRecord(t, kept, second.key())
			if got.revision <= healthy.revision {
				t.Fatalf("the healthy second record stayed at revision %d", healthy.revision)
			}
			switch kind {
			case "check run":
				if got.state.Checks["lint"].CheckRunID != 500 {
					t.Fatal("the healthy record has no delivered check run")
				}
			case "check suite":
				if got.state.Suites["9021"].Conclusion != "success" {
					t.Fatal("the healthy record has no delivered suite")
				}
			case "suite facts":
				if facts := got.state.SuiteFacts["9021"]; facts.Event != "pull_request" || !slices.Equal(facts.Attempts, []Attempt{{Number: 2}}) {
					t.Fatal("the healthy record has no delivered suite facts")
				}
			case "status":
				if got.state.Statuses["ci/preview"].State != "success" {
					t.Fatal("the healthy record has no delivered status")
				}
			case "job attempt":
				if got.state.JobAttempts[913] != 2 {
					t.Fatal("the healthy record has no delivered job attempt")
				}
			case "dropped run":
				if !slices.Equal(got.state.DroppedRuns["9000"], []checkRunID{917}) {
					t.Fatal("the healthy record has no delivered dropped run")
				}
			}
			if !row.anotherCopy {
				if err := write(); !errors.Is(err, bus.ErrUnreadableSubject) {
					t.Fatalf("the redelivery beside the record that is still unread = %v, want ErrUnreadableSubject", err)
				}
				if again := leaderStoredRecord(t, kept, second.key()); again.revision != got.revision {
					t.Fatalf("the redelivery wrote the healthy record again, at revision %d after %d", again.revision, got.revision)
				}
			}
			unread.Heal()
			if err := write(); err != nil {
				t.Fatalf("the redelivery once the leader reads both records: %v", err)
			}
			if got := leaderStoredRecord(t, kept, first.key()); got.revision <= before.revision {
				t.Fatal("the healed first record did not take the redelivery")
			}
			if again := leaderStoredRecord(t, kept, second.key()); again.revision != got.revision {
				t.Fatalf("the healthy record's repeated delivery changed revision %d to %d", got.revision, again.revision)
			}
		})
	}
}

func TestANamedRecordNeverCreatesOverAnUnreadKey(t *testing.T) {
	t.Parallel()
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	kept := openStore(t, direct)
	h := head{"example-org", "example-repo", "107", heldCommit}
	original := h.check("original", 920, "completed", "failure", "2026-12-17T02:00:00Z")
	if _, err := kept.Record(testwait.Context(t), original); err != nil {
		t.Fatal(err)
	}
	before := leaderStoredRecord(t, kept, h.key())
	readOnlyThroughTheLeader(t, direct)
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
	store := openStore(t, testnats.Connect(t, unread.URL()))
	var mutations atomic.Int64
	store.casHook = func(string) { mutations.Add(1) }
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, h.key()), -1)
	update := h.check("lint", 921, "completed", "success", "2026-12-17T03:00:00Z")
	if _, err := store.Record(testwait.Context(t), update); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("the unread named record = %v, want ErrUnreadableSubject", err)
	}
	if got := mutations.Load(); got != 0 {
		t.Errorf("the unread named record attempted %d mutations", got)
	}
	if got := leaderStoredRecord(t, kept, h.key()); got.revision != before.revision {
		t.Fatal("the unread named record changed")
	}
	unread.Heal()
	if _, err := store.Record(testwait.Context(t), update); err != nil {
		t.Fatal(err)
	}
	if got := leaderStoredRecord(t, kept, h.key()); got.state.Checks["lint"].CheckRunID != 921 || got.state.Checks["original"].Conclusion != "failure" {
		t.Fatal("the healed named record lost the update or original check")
	}
	absent := head{h.owner, h.repo, "108", h.sha}
	if _, err := store.Record(testwait.Context(t), absent.check("new", 922, "completed", "success", "2026-12-17T03:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if got := leaderStoredRecord(t, kept, absent.key()); got.state.Checks["new"].CheckRunID != 922 {
		t.Fatal("the truly absent named record was not created")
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

func TestCASAndClearVerifyStopRefuseAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"casRecord", "ClearVerifyStop"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			direct, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			kept := openStore(t, direct)
			h := head{"example-org", "example-repo", "104", heldCommit}
			putRecord(t, kept, h, func(st *State) { st.VerifyStopped, st.VerifyStops = "stopped", 1 })
			before := getRecord(t, kept, h.key())
			readOnlyThroughTheLeader(t, direct)
			unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
			conn := testnats.Connect(t, unread.URL())
			writer, ctx := dispatchWriter(t, conn), testwait.Context(t)
			stream := streamOf(t, writer)
			apply := func() (bool, error) {
				if kind == "ClearVerifyStop" {
					return writer.ClearVerifyStop(ctx, before.state.head(), stopOf(before.state, before.revision), stream)
				}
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
			changed, err := apply()
			if kind == "casRecord" && !errors.Is(err, natsgo.ErrKeyNotFound) || kind == "ClearVerifyStop" && err != nil || changed {
				t.Fatalf("the deleted record = changed %t (%v)", changed, err)
			}
		})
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
