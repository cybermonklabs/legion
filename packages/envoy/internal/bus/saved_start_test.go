package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	thisListener          = "this-listener"
	registrationReadLimit = 3500 * time.Millisecond
)

func savingListener(t *testing.T, urls []string, options ...ConnectOption) *SessionConsumers {
	t.Helper()
	consumers := restartingListener(t, urls, options...)
	consumers.starts.listener = thisListener
	return consumers
}

func startStoreKV(t *testing.T, owner *Client, consumers *SessionConsumers) natsgo.KeyValue {
	t.Helper()
	if err := consumers.starts.find(testwait.Context(t), true); err != nil {
		t.Fatalf("make the store of saved starts: %v", err)
	}
	kv, err := owner.JS().KeyValue(ConsumerRepairsBucket)
	if err != nil {
		t.Fatalf("open the store of saved starts: %v", err)
	}
	return kv
}

func startKey(sessionID, listener string) string {
	return strings.TrimPrefix(savedStartKeys(sessionID)+listener, "$KV."+ConsumerRepairsBucket+".")
}

func putStart(t *testing.T, kv natsgo.KeyValue, sessionID, listener string, start savedStart) {
	t.Helper()
	data, err := json.Marshal(start)
	if err != nil {
		t.Fatalf("marshal a saved start: %v", err)
	}
	if _, err := kv.Put(startKey(sessionID, listener), data); err != nil {
		t.Fatalf("store the start of %s: %v", listener, err)
	}
}

func savedBy(t *testing.T, kv natsgo.KeyValue, sessionID, listener string) (uint64, bool) {
	t.Helper()
	entry, err := kv.Get(startKey(sessionID, listener))
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read the start that %s saved: %v", listener, err)
	}
	var start savedStart
	if err := json.Unmarshal(entry.Value(), &start); err != nil {
		t.Fatalf("decode the start that %s saved: %v", listener, err)
	}
	return start.Start, true
}

func requireSaved(t *testing.T, kv natsgo.KeyValue, sessionID, listener string, want uint64) {
	t.Helper()
	if got, ok := savedBy(t, kv, sessionID, listener); !ok || got != want {
		t.Fatalf("%s's record holds the start %d (stands: %t), want %d", listener, got, ok, want)
	}
}

func TestTheLowestSavedStartDecidesTheNextCreate(t *testing.T) {
	t.Parallel()
	const session, other = "ses_saved_lowest", "another-listener"
	type record struct {
		listener string
		start    uint64
		stream   string
		cleared  bool
	}
	for _, tc := range []struct {
		name          string
		records       []record
		floor         uint64
		read, older   bool
		memory, asked uint64
		want          uint64
	}{
		{name: "the lower of two, stored first", records: []record{{listener: other, start: 3}, {listener: "third", start: 5}}, asked: 7, want: 3},
		{name: "the lower of two beside one that is cleared", records: []record{{listener: "zeroth", start: 1, cleared: true}, {listener: other, start: 3}, {listener: "third", start: 5}}, asked: 7, want: 3},
		{name: "none above the start asked", records: []record{{listener: other, start: 5}}, asked: 2, want: 2},
		{name: "none of another stream", records: []record{{listener: other, start: 2, stream: "another-stream"}}, asked: 6, want: 6},
		{name: "none that a later delete judged", records: []record{{listener: other, start: 2}}, floor: 4, read: true, want: 5},
		{name: "one beside a later floor of another kind", records: []record{{listener: other, start: 2}}, floor: 4, want: 2},
		{name: "one stored after a delete's floor", records: []record{{listener: other, start: 2}}, floor: 4, read: true, older: true, want: 2},
		{name: "one below the start in memory", records: []record{{listener: other, start: 2}}, memory: 5, asked: 7, want: 2},
		{name: "not one above the first message where the start asked is past the end", records: []record{{listener: other, start: 3}}, asked: 99, want: 1},
	} {
		for _, path := range []string{"a registration", "a repair"} {
			t.Run(tc.name+", for "+path, func(t *testing.T) {
				t.Parallel()
				uri := testnats.URL(t)
				owner, consumers := restartClients(t, []string{uri}, []string{uri})
				consumers.pastEndWait = judgedAtOnce
				kv := startStoreKV(t, owner, consumers)
				s := newCutSession(session)
				for i := range 6 {
					publishStored(t, owner, s.topic, fmt.Sprintf("message %d", i+1))
				}
				state := streamStateOf(t, consumers)
				floor := func() {
					data, err := json.Marshal(SessionResumeRecord{Floor: tc.floor, StreamID: state.id, ConsumerRead: tc.read})
					if err != nil {
						t.Fatalf("marshal the resume record: %v", err)
					}
					publishStored(t, owner, SessionResumeSubject(session), string(data))
				}
				if tc.floor > 0 && tc.older {
					floor()
				}
				for _, record := range tc.records {
					stream := record.stream
					if stream == "" {
						stream = state.id
					}
					putStart(t, kv, session, record.listener, savedStart{Start: record.start, StreamID: stream, LastSeq: lastSeqOf(t, consumers)})
					if record.cleared {
						if err := kv.Delete(startKey(session, record.listener)); err != nil {
							t.Fatalf("clear the record of %s: %v", record.listener, err)
						}
					}
				}
				if tc.floor > 0 && !tc.older {
					floor()
				}
				if tc.memory > 0 {
					consumers.setPendingStart(fixedName(t, session), tc.memory)
				}
				s.resume = tc.asked
				create := registerCutSession
				if path == "a repair" {
					create = repairCutSession
				}
				if err := create(testwait.Context(t), consumers, s); err != nil {
					t.Fatalf("%s: %v", path, err)
				}
				if got := consumerInfo(t, consumers, session).Config.OptStartSeq; got != tc.want {
					t.Fatalf("%s made the consumer at %d, want %d", path, got, tc.want)
				}
			})
		}
	}
}

func TestASavedStartBelowTheStreamsFirstMessageIsAGap(t *testing.T) {
	t.Parallel()
	const session = "ses_saved_gap"
	uri := testnats.URL(t)
	owner, consumers := restartClients(t, []string{uri}, []string{uri})
	kv := startStoreKV(t, owner, consumers)
	s := newCutSession(session)
	for i := range 6 {
		publishStored(t, owner, s.topic, fmt.Sprintf("message %d", i+1))
	}
	state := streamStateOf(t, consumers)
	putStart(t, kv, session, "another-listener", savedStart{Start: 2, StreamID: state.id, LastSeq: state.lastSeq})
	if err := owner.JS().PurgeStream(Stream, &natsgo.StreamPurgeRequest{Sequence: 5}); err != nil {
		t.Fatalf("purge the first messages: %v", err)
	}
	start, err := consumers.Ensure(testwait.Context(t), session, s.filters, 6)
	if err != nil || start.StartSeq != 2 || !start.Gap {
		t.Fatalf("the create below the stream's first message = %+v, %v; want a start at 2 with a gap", start, err)
	}
}

func TestARestartNeverRaisesItsOwnSavedStart(t *testing.T) {
	t.Parallel()
	const session = "ses_saved_never_raised"
	for _, deregisters := range []bool{false, true} {
		t.Run(fmt.Sprintf("a deregistration after the second try's delete: %t", deregisters), func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, _ := restartClients(t, []string{uri}, []string{uri})
			consumers := savingListener(t, []string{uri})
			kv := startStoreKV(t, owner, consumers)
			ctx := testwait.Context(t)
			s := newCutSession(session)
			publishStored(t, owner, s.topic, "before the session")
			if _, err := consumers.Ensure(ctx, session, s.filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			pull := pullSession(t, consumers, session)
			first, second := publishStored(t, owner, s.topic, "first"), publishStored(t, owner, s.topic, "second")
			held := requireNext(t, pull, first, "the first message")
			requireNext(t, pull, second, "the second message")
			pull.Stop()
			waitForOwedAndNoRequest(t, owner, consumers, session, 2)
			consumers.SetDeleteSendFault(failCall)
			requireCut(t, startRestart(ctx, consumers, s))
			consumers.SetDeleteSendFault(nil)
			requireSaved(t, kv, session, thisListener, first)

			if err := held.Ack(); err != nil {
				t.Fatalf("ack the first message: %v", err)
			}
			waitForOwedAndNoRequest(t, owner, consumers, session, 1)
			if deregisters {
				consumers.SetCreateFault(failCall)
				requireCut(t, startRestart(ctx, consumers, s))
				if gone, err := consumers.Delete(ctx, session, nil); err != nil || gone.Deleted || gone.Floor != first-1 {
					t.Fatalf("the deregistration that finds no consumer = %+v, %v; want the floor %d, below the first try's start", gone, err, first-1)
				}
				if record := storedResumeRecordOf(t, owner, session); record.Floor != first-1 {
					t.Fatalf("the resume record is %+v, want the floor %d", record, first-1)
				}
				return
			}
			start, err := consumers.RestartAtFloor(ctx, session, s.filters)
			if err != nil || start.StartSeq != first {
				t.Fatalf("the second try for the same consumer = %+v, %v; want a start at %d, which its first try saved", start, err, first)
			}
			requireSaved(t, kv, session, thisListener, first)
		})
	}
}

func storedResumeRecordOf(t *testing.T, owner *Client, sessionID string) SessionResumeRecord {
	t.Helper()
	stored, err := owner.LastStoredMessage(testwait.Context(t), SessionResumeSubject(sessionID))
	if err != nil {
		t.Fatalf("read the resume record: %v", err)
	}
	var record SessionResumeRecord
	if err := json.Unmarshal(stored.Data, &record); err != nil {
		t.Fatalf("decode the resume record %s: %v", stored.Data, err)
	}
	return record
}

func TestADeregistrationsRecordSaysWhetherItReadTheConsumer(t *testing.T) {
	t.Parallel()
	const session = "ses_saved_listed"
	for _, listed := range []bool{false, true} {
		t.Run(fmt.Sprintf("the consumer came from a listing: %t", listed), func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, consumers := restartClients(t, []string{uri}, []string{uri})
			ctx := testwait.Context(t)
			leaveUnseenMessage(t, owner, consumers, session, true)
			info := consumerInfo(t, consumers, session)
			if !listed {
				info = nil
			}
			if gone, err := consumers.Delete(ctx, session, info); err != nil || !gone.Deleted {
				t.Fatalf("the deregistration = %+v, %v; want the consumer deleted", gone, err)
			}
			if record := storedResumeRecordOf(t, owner, session); record.ConsumerRead == listed {
				t.Fatalf("the resume record is %+v, want consumer_read %t", record, !listed)
			}
		})
	}
}

func TestARegistrationPassesThreeHundredClearedStarts(t *testing.T) {
	t.Parallel()
	const session, cleared, each = "ses_saved_cleared", 300, 10 * time.Millisecond
	uri := testnats.URL(t)
	owner, consumers := restartClients(t, []string{uri}, []string{uri})
	kv := startStoreKV(t, owner, consumers)
	s := newCutSession(session)
	for i := range 6 {
		publishStored(t, owner, s.topic, fmt.Sprintf("message %d", i+1))
	}
	state := streamStateOf(t, consumers)
	for i := range cleared {
		if err := kv.Delete(startKey(session, fmt.Sprintf("ended-%03d", i))); err != nil {
			t.Fatalf("leave the marker of a cleared start: %v", err)
		}
	}
	putStart(t, kv, session, "zz-last", savedStart{Start: 3, StreamID: state.id, LastSeq: state.lastSeq})
	registering := listenerOnASlowHub(t, uri, session, each)
	ctx, cancel := limitedAsShown(t, heldClock(registering), registrationReadLimit)
	defer cancel()
	s.resume = 6
	if err := registerCutSession(ctx, registering, s); err != nil {
		t.Fatalf("the registration of a session with %d cleared starts, on a hub that answers in %s: %v", cleared, each, err)
	}
	if got := consumerInfo(t, consumers, session).Config.OptStartSeq; got != 3 {
		t.Fatalf("the consumer starts at %d, want 3, the start behind the cleared ones", got)
	}
}
