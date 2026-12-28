package bus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type pastEndSession struct {
	id, agent string
	filters   []string
	owner     *Client
	unseen    uint64
	resume    uint64
	safe      uint64
}

func leaveSessionPastTheEnd(t *testing.T, consumers *SessionConsumers, uri, session string) pastEndSession {
	t.Helper()
	s := pastEndSession{id: session, agent: contracts.LegacyAgentSubject(session), owner: streamOwner(t, uri)}
	s.filters = []string{s.agent}
	s.unseen = publishStored(t, s.owner, s.agent, "stored below the old start")
	s.resume = createAsAnEarlierBuild(t, consumers, session, s.filters, 2) + 2
	s.safe = s.unseen - 1
	return s
}

func holdStartInMemory(consumers *SessionConsumers, name string, start, streamEnd uint64) {
	consumers.pendingMu.Lock()
	defer consumers.pendingMu.Unlock()
	pending := reflect.ValueOf(&consumers.pending).Elem()
	if pending.IsNil() {
		pending.Set(reflect.MakeMap(pending.Type()))
	}
	held := reflect.New(pending.Type().Elem()).Elem()
	if held.Kind() == reflect.Struct {
		held.FieldByName("ID").SetString(name)
		held.FieldByName("Seq").SetUint(start)
		held.FieldByName("StreamEnd").SetUint(streamEnd)
	} else {
		held.SetUint(start)
	}
	pending.SetMapIndex(reflect.ValueOf(name), held)
}

func requireMark(t *testing.T, record map[string]any, want bool) {
	t.Helper()
	if !recordsRestarts() {
		return
	}
	if marked, _ := record["from_first"].(bool); marked != want {
		t.Errorf("the last record is %v; want its mark \"start at the stream's first message\" %t", record, want)
	}
}

func (s pastEndSession) requireDelivers(t *testing.T, consumers *SessionConsumers) {
	t.Helper()
	later := publishStored(t, s.owner, s.agent, "stored after the delete")
	start, err := consumers.Ensure(testwait.Context(t), s.id, s.filters, s.resume)
	if err != nil {
		t.Fatalf("the session's next registration: %v", err)
	}
	if msg := next(t, pullSessionNamed(t, consumers, s.id, start.Name)); msg.StreamSeq != s.unseen {
		t.Fatalf("the next consumer, created at %d, first delivered %d (the later message is %d); want %d, stored below the old start and never seen", start.StartSeq, msg.StreamSeq, later, s.unseen)
	}
}

func (s pastEndSession) requireSafe(t *testing.T, consumers *SessionConsumers) {
	t.Helper()
	_, record := lastRecordAt(t, s.owner, s.id)
	if floor, _ := record["floor"].(float64); uint64(floor) != s.safe {
		t.Errorf("the session's last record is %v; want the safe floor %d, the sequence before the stream's first", record, s.safe)
	}
	requireMark(t, record, true)
	s.requireDelivers(t, consumers)
}

func (s pastEndSession) refusedDelete(t *testing.T, consumers *SessionConsumers) {
	t.Helper()
	ctx := testwait.Context(t)
	refused := errors.New("the delete was refused")
	consumers.SetDeleteSendFault(func(string) error { return refused })
	if deleted, err := consumers.Delete(ctx, s.id, nil); !errors.Is(err, refused) {
		t.Fatalf("the refused delete = %+v, %v; want %v", deleted, err, refused)
	}
	consumers.SetDeleteSendFault(nil)
	if _, err := consumers.Info(ctx, s.id); err != nil {
		t.Fatalf("the consumer after the refused delete: %v, want it still standing", err)
	}
}

func loseTheRecordsAnswer(t *testing.T, consumers *SessionConsumers, hold *testnats.ReplyHold, session string) {
	t.Helper()
	ctx := testwait.Context(t)
	held := hold.Hold(SessionResumeSubject(session))
	ended := make(chan error, 1)
	go func() {
		_, err := consumers.Delete(ctx, session, nil)
		ended <- err
	}()
	testwait.Receive(t, "the hold to withhold the record's acknowledgement", held.Withheld())
	hold.Drop()
	err := testwait.Receive(t, "the end of the delete whose record's answer was lost", ended)
	if err == nil {
		t.Fatal("the delete whose record's answer was lost reported no error")
	}
	if !Reconnected(ctx, err) {
		t.Fatalf("the client did not recover its connection within the test's wait: %v", err)
	}
}

func TestADeletePastTheStreamsEndKeepsItsSafeFloorAtTheNextTry(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_next_try"
	deleteAgain := func(t *testing.T, s pastEndSession, consumers *SessionConsumers) {
		t.Helper()
		ctx := testwait.Context(t)
		listed, err := consumers.ListSessionConsumers(ctx)
		if err != nil {
			t.Fatalf("list the session consumers, as the sweep reads them: %v", err)
		}
		if deleted, err := consumers.Delete(ctx, s.id, listed[s.id]); err != nil || deleted.Floor != s.safe {
			t.Errorf("the next try of the delete = %+v, %v; want the floor %d", deleted, err, s.safe)
		}
		s.requireSafe(t, consumers)
	}
	leaveStartInMemory := func(t *testing.T, s pastEndSession, consumers *SessionConsumers, takenAt uint64) {
		t.Helper()
		name := fixedName(t, s.id)
		if err := s.owner.JS().DeleteConsumer(Stream, name); err != nil {
			t.Fatalf("remove the consumer, as a restart whose create failed does: %v", err)
		}
		holdStartInMemory(consumers, name, s.resume, takenAt)
	}
	type run func(t *testing.T, s pastEndSession, consumers *SessionConsumers, hold *testnats.ReplyHold)
	cases := map[string]run{
		"its delete is refused and the same listener tries again": func(t *testing.T, s pastEndSession, consumers *SessionConsumers, _ *testnats.ReplyHold) {
			s.refusedDelete(t, consumers)
			deleteAgain(t, s, consumers)
		},
		"its delete is refused and another listener's sweep tries again": func(t *testing.T, s pastEndSession, consumers *SessionConsumers, hold *testnats.ReplyHold) {
			s.refusedDelete(t, consumers)
			deleteAgain(t, s, sessionListener(t, hold.URL(), nil))
		},
		"its record is stored and the answer is lost": func(t *testing.T, s pastEndSession, consumers *SessionConsumers, hold *testnats.ReplyHold) {
			loseTheRecordsAnswer(t, consumers, hold, s.id)
			deleteAgain(t, s, consumers)
		},
	}
	for _, afterTheLoss := range []bool{false, true} {
		taken := "taken before the stream lost messages"
		if afterTheLoss {
			taken = "taken after the stream lost messages"
		}
		takenAt := func(s pastEndSession) uint64 {
			if afterTheLoss {
				return s.unseen
			}
			return s.resume
		}
		cases["its start is only in memory, "+taken+", and the answer is lost"] = func(t *testing.T, s pastEndSession, consumers *SessionConsumers, hold *testnats.ReplyHold) {
			leaveStartInMemory(t, s, consumers, takenAt(s))
			loseTheRecordsAnswer(t, consumers, hold, s.id)
			deleteAgain(t, s, consumers)
		}
		cases["its start is only in memory, "+taken+", the answer is lost and the session registers first"] = func(t *testing.T, s pastEndSession, consumers *SessionConsumers, hold *testnats.ReplyHold) {
			leaveStartInMemory(t, s, consumers, takenAt(s))
			loseTheRecordsAnswer(t, consumers, hold, s.id)
			s.requireSafe(t, consumers)
		}
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			hold := testnats.StartReplyHold(t, uri)
			consumers := sessionListener(t, hold.URL(), nil)
			run(t, leaveSessionPastTheEnd(t, consumers, uri, session), consumers, hold)
		})
	}
}

func freshDeletingListener(t *testing.T, uri, url string) (*SessionConsumers, *consumernames.KVStore) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	streamOwner(t, uri)
	store, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1})
	if err != nil {
		t.Fatalf("create the names' bucket: %v", err)
	}
	consumers, err := ConnectSessionConsumers([]string{url}, 0, nil, answered(t, timeoutsAtTheGiveUp(t), WithConsumerNames(consumernames.ModeFresh))...)
	if err != nil {
		t.Fatalf("connect session consumers in the fresh mode: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return consumers, store
}

func (s *pastEndSession) leaveFreshConsumerPastTheEnd(t *testing.T, consumers *SessionConsumers, store *consumernames.KVStore) {
	t.Helper()
	ctx := testwait.Context(t)
	s.resume = lastSeqOf(t, consumers) + 2
	name := consumernames.FreshName(consumernames.SessionNaming().Prefix(s.id))
	if _, err := consumers.upsert(ctx, name, consumers.freshConfig(name, s.id, s.resume, s.filters), "create"); err != nil {
		t.Fatalf("create the consumer %s past the stream's end at %d: %v", name, s.resume, err)
	}
	if _, err := store.Write(ctx, s.id, consumernames.Record{Current: name, Start: s.resume}, 0); err != nil {
		t.Fatalf("write the record that selects %s: %v", name, err)
	}
}

func TestAFreshDeletePastTheStreamsEndKeepsItsSafeFloorWhenItIsSettledAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_fresh"
	uri := testnats.URL(t)
	hold := testnats.StartReplyHold(t, uri)
	consumers, store := freshDeletingListener(t, uri, hold.URL())
	owner := streamOwner(t, uri)
	ctx := testwait.Context(t)
	s := pastEndSession{id: session, agent: contracts.LegacyAgentSubject(session), owner: owner}
	s.filters = []string{s.agent}
	s.unseen = publishStored(t, owner, s.agent, "stored below the old start")
	s.safe = s.unseen - 1
	s.leaveFreshConsumerPastTheEnd(t, consumers, store)

	loseTheRecordsAnswer(t, consumers, hold, session)
	if deleted, err := consumers.Delete(ctx, session, nil); err != nil || deleted.Floor != s.safe {
		t.Errorf("the settled delete = %+v, %v; want the floor %d", deleted, err, s.safe)
	}
	s.requireSafe(t, consumers)
}

type heldStore struct {
	reached, proceed chan struct{}
	ended            chan error
}

func deleteHeldAtItsStore(t *testing.T, consumers *SessionConsumers, session string) *heldStore {
	t.Helper()
	return deleteOfHeldAtItsStore(t, consumers, session, nil)
}

func deleteOfHeldAtItsStore(t *testing.T, consumers *SessionConsumers, session string, listed *jetstream.ConsumerInfo) *heldStore {
	t.Helper()
	h := &heldStore{reached: make(chan struct{}, 1), proceed: make(chan struct{}), ended: make(chan error, 1)}
	setRecordFault(consumers, func(string) error {
		h.reached <- struct{}{}
		<-h.proceed
		return nil
	})
	ctx := testwait.Context(t)
	go func() {
		_, err := consumers.Delete(ctx, session, listed)
		h.ended <- err
	}()
	testwait.Receive(t, "a delete to reach the store of its record", h.reached)
	setRecordFault(consumers, nil)
	return h
}

func (h *heldStore) end(t *testing.T) error {
	t.Helper()
	close(h.proceed)
	return testwait.Receive(t, "the end of the delete that was held at its store", h.ended)
}

func TestTwoListenersDeletingOneSessionPastTheEndKeepItsSafeFloor(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_two_listeners"
	rig := func(t *testing.T) (first, second *SessionConsumers, s pastEndSession, uri string) {
		t.Helper()
		uri = testnats.URL(t)
		first, second = sessionListener(t, uri, nil), sessionListener(t, uri, nil)
		return first, second, leaveSessionPastTheEnd(t, first, uri, session), uri
	}

	t.Run("the second has read the consumer when the first stores its record", func(t *testing.T) {
		t.Parallel()
		first, second, s, _ := rig(t)
		ctx := testwait.Context(t)
		listed, err := second.ListSessionConsumers(ctx)
		if err != nil || listed[session] == nil {
			t.Fatalf("the second listener's list: %v, %d listed", err, len(listed))
		}
		first.SetDeleteSendFault(func(string) error {
			if _, err := second.Delete(ctx, session, listed[session]); err != nil {
				t.Errorf("the second listener's delete: %v", err)
			}
			return nil
		})
		if _, err := first.Delete(ctx, session, nil); err != nil {
			t.Fatalf("the first listener's delete: %v", err)
		}
		s.requireDelivers(t, first)
	})

	for _, refused := range []bool{false, true} {
		name := "another publisher moves the end between their judgements, and the second stores last"
		if refused {
			name += " and is refused its delete"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, second, s, _ := rig(t)
			ctx := testwait.Context(t)
			one := deleteHeldAtItsStore(t, first, session)
			publishStored(t, s.owner, contracts.LegacyAgentSubject("ses_delete_two_other"), "another publisher's, which moves the end")
			two := deleteHeldAtItsStore(t, second, session)
			stored, mayDelete := make(chan struct{}, 1), make(chan struct{})
			first.SetDeleteSendFault(func(string) error {
				stored <- struct{}{}
				<-mayDelete
				return nil
			})
			close(one.proceed)
			testwait.Receive(t, "the first listener to store its record", stored)
			if refused {
				second.SetDeleteSendFault(failCall)
			}
			if err := two.end(t); (err != nil) != refused {
				t.Fatalf("the second listener's delete = %v, want it refused: %t", err, refused)
			}
			if refused {
				second.SetDeleteSendFault(nil)
				if _, err := second.Delete(ctx, session, nil); err != nil {
					t.Fatalf("the second listener's next try: %v", err)
				}
			}
			close(mayDelete)
			if err := testwait.Receive(t, "the first listener's delete", one.ended); err != nil {
				t.Fatalf("the first listener's delete: %v", err)
			}
			first.SetDeleteSendFault(nil)
			s.requireDelivers(t, first)
		})
	}

	t.Run("the first stores while the second waits for the end, and the second's read of the last record gets no answer", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		ends := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
		records := testnats.StartUnansweredRelayOn(t, ends.URL(), storedMessageAPI)
		first, second := sessionListener(t, uri, nil), sessionListener(t, records.URL(), nil, WithClock(clock.Real()))
		second.pastEndWait = pastTheDeadline(t)
		s := leaveSessionPastTheEnd(t, first, uri, session)
		ctx := testwait.Context(t)
		listed, err := second.ListSessionConsumers(ctx)
		if err != nil || listed[session] == nil {
			t.Fatalf("the second listener's list: %v, %d listed", err, len(listed))
		}
		ends.PassThenDrop(1000, 0)
		records.Arm(1)
		ended := make(chan error, 1)
		go func() {
			_, err := second.Delete(ctx, session, listed[session])
			ended <- err
		}()
		testnats.AwaitSent(t, ends, 2, "the second listener's delete to wait for the stream's end", ended)
		if _, err := first.Delete(ctx, session, nil); err != nil {
			t.Fatalf("the first listener's delete: %v", err)
		}
		if err := testwait.Receive(t, "the second listener's delete", ended); err != nil {
			t.Fatalf("the second listener's delete: %v", err)
		}
		s.requireDelivers(t, first)
	})
}

type twoFloors struct {
	pastEndSession
	first, second *SessionConsumers
	hold          *testnats.ReplyHold
	uri           string
	name          string
	low, high     uint64
}

func leaveOlderStartInMemory(t *testing.T, session string) *twoFloors {
	t.Helper()
	f := &twoFloors{uri: testnats.URL(t), name: fixedName(t, session)}
	f.hold = testnats.StartReplyHold(t, f.uri)
	f.first, f.second = sessionListener(t, f.uri, nil), sessionListener(t, f.hold.URL(), nil)
	f.pastEndSession = pastEndSession{id: session, agent: contracts.LegacyAgentSubject(session), owner: streamOwner(t, f.uri)}
	f.filters = []string{f.agent}
	for range 2 {
		f.low = publishStored(t, f.owner, f.agent, "finished")
	}
	f.unseen = publishStored(t, f.owner, f.agent, "waiting between the two floors")
	f.high = publishStored(t, f.owner, f.agent, "finished after it")
	f.resume = f.high + 1
	holdStartInMemory(f.second, f.name, f.high+1, f.high)
	return f
}

func (f *twoFloors) endAt(t *testing.T, floor uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	config := jetstream.ConsumerConfig{Durable: f.name, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: floor + 1}
	f.first.applySettings(&config, f.filters)
	if _, err := f.first.upsert(ctx, f.name, config, "create"); err != nil {
		t.Fatalf("the first listener's create at %d: %v", floor+1, err)
	}
	if deleted, err := f.first.Delete(ctx, f.id, nil); err != nil || deleted.Floor != floor {
		t.Fatalf("the first listener's delete = %+v, %v; want the floor %d", deleted, err, floor)
	}
}

func TestADeregistrationWithAnOlderStartInMemoryHidesNoLowerFloor(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_older_start"
	t.Run("it stores last", func(t *testing.T) {
		t.Parallel()
		f := leaveOlderStartInMemory(t, session)
		held := deleteHeldAtItsStore(t, f.second, session)
		f.endAt(t, f.low)
		if err := held.end(t); err != nil {
			t.Fatalf("the second listener's deregistration: %v", err)
		}
		f.requireDelivers(t, f.first)
	})
	t.Run("it begins after the other has ended the session", func(t *testing.T) {
		t.Parallel()
		f := leaveOlderStartInMemory(t, session)
		f.endAt(t, f.low)
		if _, err := f.second.Delete(testwait.Context(t), session, nil); err != nil {
			t.Fatalf("the second listener's deregistration: %v", err)
		}
		if _, record := lastRecordAt(t, f.owner, session); record["floor"] != float64(f.low) {
			t.Errorf("the last record is %v, want the lower floor %d", record, f.low)
		}
		f.requireDelivers(t, f.first)
	})
	t.Run("it begins after the other has ended the session, and its read of the last record gets no answer", func(t *testing.T) {
		t.Parallel()
		f := leaveOlderStartInMemory(t, session)
		hub := startPacedHub(t, f.uri)
		second := pacedListener(t, hub, nil)
		holdStartInMemory(second, f.name, f.high+1, f.high)
		f.endAt(t, f.low)
		end := onPacedHub(t, hub, second, pacedCall{limit: restartTimeLimit, silent: onSubject(storedMessageAPI)}, func(ctx context.Context) (SessionConsumerDelete, error) {
			return second.Delete(ctx, session, nil)
		})
		if end.err != nil {
			t.Fatalf("the second listener's deregistration: %v after the requests %q", end.err, end.asked)
		}
		if recordsRestarts() && !slices.ContainsFunc(end.asked, onSubject(storedMessageAPI)) {
			t.Errorf("control: the second listener's requests are %q, want its read of the last record among them", end.asked)
		}
		f.requireDelivers(t, f.first)
	})
	for _, registers := range []bool{false, true} {
		name := "it stores last without an answer, and tries again"
		if registers {
			name = "it stores last without an answer, and the session registers there before it tries again"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := leaveOlderStartInMemory(t, session)
			ctx := testwait.Context(t)
			held := deleteHeldAtItsStore(t, f.second, session)
			f.endAt(t, f.low)
			answer := f.hold.Hold(SessionResumeSubject(session))
			close(held.proceed)
			testwait.Receive(t, "the store's answer to be withheld", answer.Withheld())
			f.hold.Drop()
			if err := testwait.Receive(t, "the end of the deregistration whose store got no answer", held.ended); err == nil || !Reconnected(ctx, err) {
				t.Fatalf("control: the deregistration whose store got no answer = %v, want the loss of its connection, and a new one", err)
			}
			if !registers {
				if _, err := f.second.Delete(ctx, session, nil); err != nil {
					t.Fatalf("the second listener's next try: %v", err)
				}
			}
			f.requireDelivers(t, f.second)
		})
	}
	t.Run("it stores last, after the other has ended the session twice", func(t *testing.T) {
		t.Parallel()
		f := leaveOlderStartInMemory(t, session)
		held := deleteHeldAtItsStore(t, f.second, session)
		f.endAt(t, f.unseen)
		f.endAt(t, f.low)
		if err := held.end(t); err != nil {
			t.Fatalf("the second listener's deregistration: %v", err)
		}
		f.requireDelivers(t, f.first)
	})
}

func loseBackTo(t *testing.T, uri string) (lose func()) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	ctx := testwait.Context(t)
	snapshot, err := testnats.SnapshotStream(ctx, conn, Stream)
	if err != nil {
		t.Fatalf("snapshot the stream: %v", err)
	}
	return func() {
		js, err := conn.JetStream()
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		if err := js.DeleteStream(Stream); err != nil {
			t.Fatalf("delete the stream: %v", err)
		}
		if err := testnats.RestoreStream(ctx, conn, Stream, snapshot); err != nil {
			t.Fatalf("restore the stream as it was: %v", err)
		}
	}
}

func dropMessagesBelow(t *testing.T, owner *Client, subject string, first uint64) {
	t.Helper()
	if err := owner.JS().PurgeStream(Stream, &natsgo.StreamPurgeRequest{Subject: subject, Sequence: first}); err != nil {
		t.Fatalf("drop the messages below %d: %v", first, err)
	}
}

func TestTheMarkOfASafeFloorMeansTheStreamsFirstMessageAsItIsAtTheStart(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_mark"
	for _, tc := range []struct {
		name                string
		inMemory, registers bool
	}{
		{name: "a second listener's delete has read the first's record when the stream loses messages again"},
		{name: "a second listener with only an older start in memory has read it", inMemory: true},
		{name: "the session registers at a listener with an older start in memory", registers: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, first, second := streamOwner(t, uri), sessionListener(t, uri, nil), sessionListener(t, uri, nil)
			s := pastEndSession{id: session, agent: contracts.LegacyAgentSubject(session), owner: owner}
			s.filters = []string{s.agent}
			s.unseen = publishStored(t, owner, s.agent, "lost, and back after the second loss")
			for range 2 {
				publishStored(t, owner, contracts.LegacyAgentSubject("ses_delete_mark_other"), "another session's")
			}
			lose := loseBackTo(t, uri)
			dropMessagesBelow(t, owner, "", s.unseen+2)
			for range 2 {
				publishStored(t, owner, contracts.LegacyAgentSubject("ses_delete_mark_other"), "another session's, lost for good")
			}
			end := createAsAnEarlierBuild(t, first, session, s.filters, 2)
			s.resume = end + 2
			ctx := testwait.Context(t)
			listed, err := second.ListSessionConsumers(ctx)
			if err != nil || listed[session] == nil {
				t.Fatalf("the second listener's list: %v, %d listed", err, len(listed))
			}
			if _, err := first.Delete(ctx, session, nil); err != nil {
				t.Fatalf("the first listener's delete: %v", err)
			}
			held := listed[session]
			if tc.inMemory {
				holdStartInMemory(second, fixedName(t, session), s.resume, end)
				held = nil
			}
			if tc.registers {
				holdStartInMemory(first, fixedName(t, session), s.resume, end)
			}
			one := deleteOfHeldAtItsStore(t, second, session, held)
			lose()
			if err := one.end(t); err != nil {
				t.Fatalf("the second listener's delete: %v", err)
			}
			s.requireDelivers(t, first)
		})
	}

	t.Run("the delete of a fresh name is settled again when the stream loses messages", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		hold := testnats.StartReplyHold(t, uri)
		consumers, store := freshDeletingListener(t, uri, hold.URL())
		s := pastEndSession{id: session, agent: contracts.LegacyAgentSubject(session), owner: streamOwner(t, uri)}
		s.filters = []string{s.agent}
		s.unseen = publishStored(t, s.owner, s.agent, "lost, and back after the second loss")
		for range 2 {
			publishStored(t, s.owner, contracts.LegacyAgentSubject("ses_delete_mark_other"), "another session's")
		}
		lose := loseBackTo(t, uri)
		dropMessagesBelow(t, s.owner, "", s.unseen+2)
		for range 2 {
			publishStored(t, s.owner, contracts.LegacyAgentSubject("ses_delete_mark_other"), "another session's, lost for good")
		}
		s.leaveFreshConsumerPastTheEnd(t, consumers, store)
		loseTheRecordsAnswer(t, consumers, hold, session)
		settled := deleteHeldAtItsStore(t, consumers, session)
		lose()
		if err := settled.end(t); err != nil {
			t.Fatalf("the settled delete: %v", err)
		}
		s.requireDelivers(t, consumers)
	})

	t.Run("the first message has moved up since", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		owner, consumers := streamOwner(t, uri), sessionListener(t, uri, nil)
		s := leaveSessionPastTheEnd(t, consumers, uri, session)
		if _, err := consumers.Delete(testwait.Context(t), session, nil); err != nil {
			t.Fatalf("the delete: %v", err)
		}
		waiting := publishStored(t, owner, s.agent, "stored since")
		dropMessagesBelow(t, owner, s.agent, waiting)
		publishStored(t, owner, s.agent, "stored last")
		start, err := consumers.Ensure(testwait.Context(t), session, s.filters, waiting+2)
		if err != nil || !start.Gap || start.StartSeq != s.safe+1 {
			t.Fatalf("the session's next registration = %+v, %v; want it to start at the safe floor's %d, with a gap", start, err, s.safe+1)
		}
	})
}

func TestALastRecordPastTheEndStartsTheSessionAtTheStreamsFirstMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_last_past"
	uri := testnats.URL(t)
	owner, consumers := streamOwner(t, uri), sessionListener(t, uri, nil)
	s := servedSession{id: session, agent: contracts.LegacyAgentSubject(session)}
	s.filters = []string{s.agent}
	unseen := publishStored(t, owner, s.agent, "never seen")
	named := publishStored(t, owner, s.agent, "finished")
	streamID := streamIDOf(t, consumers)
	s.storeRecord(t, owner, map[string]any{"floor": named, "stream_id": streamID, "ends": "earlier", "ends_at": named})
	s.storeRecord(t, owner, map[string]any{"floor": named + 100, "stream_id": streamID, "ends": "last", "ends_at": named})
	start, err := consumers.Ensure(testwait.Context(t), session, s.filters, named+200)
	if err != nil || start.StartSeq != unseen || !start.Clamped {
		t.Fatalf("the registration = %+v, %v; want it to start at the stream's first message %d", start, err, unseen)
	}
}

func registeredCreate[K any](prepare func(context.Context, string, []string, uint64, K, bool) (SessionConsumerStart, *SessionConsumerCreate, error), keptSeq uint64) func(context.Context, string, []string, uint64) (SessionConsumerStart, error) {
	return func(ctx context.Context, sessionID string, filters []string, startSeq uint64) (SessionConsumerStart, error) {
		var kept K
		if fields := reflect.ValueOf(&kept).Elem(); fields.Kind() == reflect.Struct {
			fields.FieldByName("Seq").SetUint(keptSeq)
			fields.FieldByName("StreamEnd").SetUint(keptSeq)
		} else {
			fields.SetUint(keptSeq)
		}
		start, create, err := prepare(ctx, sessionID, filters, startSeq, kept, false)
		if err != nil || create == nil {
			return start, err
		}
		return create.Send(ctx)
	}
}

func TestTheWalkOfASessionsRecordsIsBounded(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_walk"
	const registrationLimit = 3500 * time.Millisecond
	for _, tc := range []struct {
		name     string
		each     time.Duration
		inMemory bool
		repair   bool
		silent   func(subject string) bool
		within   time.Duration
		leaves   int
		reads    float64
	}{
		{name: "a registration", each: 200 * time.Millisecond},
		{name: "a repair", each: 300 * time.Millisecond, repair: true, reads: 3},
		{name: "a restart from a start in memory", each: 300 * time.Millisecond, inMemory: true},
		{name: "a restart from a start in memory whose walk gets no answer", inMemory: true, silent: onSubjectAfter(storedMessageAPI, 1), within: time.Second},
		{name: "a registration whose walk gets no answer", each: 200 * time.Millisecond, silent: onceOnSubject(storedMessageAPI, 1), within: 4*200*time.Millisecond + time.Second},
		{name: "a registration that still has its row and its entry to read and write", each: 250 * time.Millisecond, leaves: 7},
		{name: "a registration that the walk would leave no time", each: 700 * time.Millisecond},
		{name: "a registration on a hub that answers at once", reads: 16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri, logs := testnats.URL(t), captureLogs()
			hub := startPacedHub(t, uri)
			owner, consumers := streamOwner(t, uri), pacedListener(t, hub, logs.logger)
			s := servedSession{id: session, agent: contracts.LegacyAgentSubject(session)}
			s.filters = []string{s.agent}
			named := publishStored(t, owner, s.agent, "finished")
			streamID := streamIDOf(t, consumers)
			var floor uint64
			for i := range uint64(40) {
				floor = named + 40 - i/2
				s.storeRecord(t, owner, map[string]any{"floor": floor, "stream_id": streamID, "ends": fmt.Sprintf("position %d", i), "ends_at": named})
			}
			how, most := pacedCall{limit: registrationLimit, each: tc.each, silent: tc.silent}, floor+1
			call := func(ctx context.Context) (SessionConsumerStart, error) {
				return registeredCreate(consumers.Prepare, 0)(ctx, session, s.filters, named+100)
			}
			if tc.repair {
				call = func(ctx context.Context) (SessionConsumerStart, error) {
					return consumers.Ensure(ctx, session, s.filters, named+100)
				}
			}
			if tc.inMemory {
				how.limit, how.atOnce, most = restartTimeLimit, 2, named+40
				holdStartInMemory(consumers, fixedName(t, session), most, named)
				call = func(ctx context.Context) (SessionConsumerStart, error) {
					return consumers.RestartAtFloor(ctx, session, s.filters)
				}
			}
			create := onPacedHub(t, hub, consumers, how, call)
			if create.err != nil || !create.value.Created || create.value.StartSeq > most {
				t.Fatalf("the create = %+v, %v after %s and the requests %q; want it inside %s, at or below %d", create.value, create.err, create.took, create.asked, how.limit, most)
			}
			if tc.within > 0 && create.took > tc.within {
				t.Errorf("the create took %s with the requests %q, want at most %s: its other answers and one second for the walk", create.took, create.asked, tc.within)
			}
			if left := how.limit - create.took; tc.leaves > 0 && left < time.Duration(tc.leaves)*tc.each {
				t.Errorf("the create left the registration %s of its %s, want the time of %d answers of %s", left, how.limit, tc.leaves, tc.each)
			}
			if lines := logs.recordsWithMsg(t, recordWalkEndedTestLog); recordsRestarts() && (len(lines) != 1 || lines[0]["session_id"] != session || lines[0]["records_read"] == nil || lines[0]["reason"] == nil) {
				t.Errorf("the walk logged %v, want one line with the session, the records read and the reason", lines)
			} else if recordsRestarts() && tc.reads > 0 && lines[0]["records_read"] != tc.reads {
				t.Errorf("the walk logged %v, want %v records read", lines, tc.reads)
			}
		})
	}
}

func TestARepeatedCreateLeavesItsRegistrationTheTimeOfItsLaterCalls(t *testing.T) {
	t.Parallel()
	const (
		session   = "ses_delete_repeated"
		slow      = 280 * time.Millisecond
		slowLimit = 3500*time.Millisecond - 3*slow
	)
	for _, tc := range []struct {
		name        string
		how         pacedCall
		past, reads bool
		within      time.Duration
	}{
		{name: "too little time for the read of the last record", how: pacedCall{limit: slowLimit, each: slow}, within: slowLimit - 6*slow},
		{name: "no answer to the read of the last record", how: pacedCall{limit: 3500 * time.Millisecond, silent: onSubject(storedMessageAPI)}, reads: true, within: 400 * time.Millisecond},
		{name: "a start past the stream's end", how: pacedCall{limit: 3500 * time.Millisecond, each: 180 * time.Millisecond, pause: pastEndRereadMost}, past: true, within: (3500 - 9*180) * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			hub := startPacedHub(t, uri)
			owner, consumers := streamOwner(t, uri), pacedListener(t, hub, nil)
			agent := contracts.LegacyAgentSubject(session)
			unseen := publishStored(t, owner, agent, "unseen")
			finished := publishStored(t, owner, agent, "finished")
			fixed := unseen
			if tc.past {
				fixed = finished + 100
			}
			create := onPacedHub(t, hub, consumers, tc.how, func(ctx context.Context) (SessionConsumerStart, error) {
				return registeredCreate(consumers.Prepare, fixed)(ctx, session, []string{agent}, finished+1)
			})
			if create.err != nil || !create.value.Created || create.value.StartSeq != unseen {
				t.Fatalf("the repeated create = %+v, %v after %s and the requests %q; want it at %d", create.value, create.err, create.took, create.asked, unseen)
			}
			if read := slices.ContainsFunc(create.asked, onSubject(storedMessageAPI)); recordsRestarts() && read != tc.reads {
				t.Errorf("the repeated create sent the requests %q, want the read of the last record among them: %t", create.asked, tc.reads)
			}
			if create.took > tc.within {
				t.Errorf("the repeated create took %s of its registration's %s with the requests %q, want at most %s", create.took, tc.how.limit, create.asked, tc.within)
			}
		})
	}
}

func TestAStartInMemoryPastTheEndIsNotLoweredToARecordInsideTheStream(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_judged_first"
	for name, again := range map[string]func(t *testing.T, s pastEndSession, consumers *SessionConsumers){
		"its listener creates again": func(*testing.T, pastEndSession, *SessionConsumers) {},
		"its listener signs the session off": func(t *testing.T, s pastEndSession, consumers *SessionConsumers) {
			if deleted, err := consumers.Delete(testwait.Context(t), s.id, nil); err != nil || deleted.Floor != s.safe {
				t.Errorf("the sign-off = %+v, %v; want the floor %d", deleted, err, s.safe)
			}
			_, record := lastRecordAt(t, s.owner, s.id)
			requireMark(t, record, true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, consumers := streamOwner(t, uri), sessionListener(t, uri, nil)
			served := servedSession{id: session, agent: contracts.LegacyAgentSubject(session)}
			s := pastEndSession{id: session, agent: served.agent, filters: []string{served.agent}, owner: owner}
			s.unseen = publishStored(t, owner, s.agent, "stored after the loss, and never seen")
			s.safe = s.unseen - 1
			var end uint64
			for range 3 {
				end = publishStored(t, owner, contracts.LegacyAgentSubject("ses_delete_judged_first_other"), "another session's")
			}
			s.resume = end + 100
			holdStartInMemory(consumers, fixedName(t, session), s.resume, end)
			served.storeRecord(t, owner, map[string]any{"floor": end - 1, "stream_id": streamIDOf(t, consumers), "ends": "another listener's older start", "ends_at": end})
			again(t, s, consumers)
			s.requireDelivers(t, consumers)
		})
	}
}

func TestAStreamThatIsMadeAgainBetweenTwoReadsIsNamedByItsNewIdentity(t *testing.T) {
	t.Parallel()
	const session, kept = "ses_delete_made_again", 5
	for _, tc := range []struct {
		name               string
		signsOff, standing bool
		messages           int
	}{
		{name: "a sign-off ends a start in memory", signsOff: true, messages: 1},
		{name: "a sign-off ends a consumer", signsOff: true, standing: true, messages: 1},
		{name: "a create reads the last record for a start in memory", messages: kept + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			hub := startPacedHub(t, uri)
			owner, other, consumers := streamOwner(t, uri), sessionListener(t, uri, nil), pacedListener(t, hub, nil)
			s := servedSession{id: session, agent: contracts.LegacyAgentSubject(session)}
			s.filters = []string{s.agent}
			publishStored(t, owner, s.agent, "lost with the first stream")
			if tc.standing {
				createAsAnEarlierBuild(t, other, session, s.filters, kept-1)
			} else {
				holdStartInMemory(consumers, fixedName(t, session), kept, 1)
			}
			deployed, err := owner.JS().StreamInfo(Stream)
			if err != nil {
				t.Fatalf("read the stream's configuration: %v", err)
			}
			const identity = "the stream made again"
			again := deployed.Config
			again.Metadata = maps.Clone(again.Metadata)
			again.Metadata[StreamIDMetadataKey] = identity
			makeAgain := func() error {
				js := owner.JS()
				if err := js.DeleteStream(Stream); err != nil {
					return err
				}
				if _, err := js.AddStream(&again); err != nil {
					return err
				}
				for range tc.messages {
					if _, err := js.Publish(s.agent, []byte("stored since")); err != nil {
						return err
					}
				}
				if tc.signsOff {
					return nil
				}
				_, err := js.Publish(SessionResumeSubject(session), fmt.Appendf(nil, `{"floor":1,"stream_id":%q,"ends":"another listener's position","ends_at":%d}`, identity, tc.messages))
				return err
			}
			var made error
			reads := 0
			how := pacedCall{limit: restartTimeLimit, each: 10 * time.Millisecond, pause: pastEndRereadMost, silent: func(subject string) bool {
				if subject == streamInfoSubject {
					if reads++; reads == 2 {
						made = makeAgain()
					}
				}
				return false
			}}
			called := onPacedHub(t, hub, consumers, how, func(ctx context.Context) (uint64, error) {
				if tc.signsOff {
					deleted, err := consumers.Delete(ctx, session, nil)
					return deleted.Floor, err
				}
				start, err := consumers.Ensure(ctx, session, s.filters, kept)
				return start.StartSeq, err
			})
			if made != nil {
				t.Fatalf("make the stream again: %v", made)
			}
			if called.err != nil || reads < 2 {
				t.Fatalf("the call = %d, %v after the requests %q; want the stream read again", called.value, called.err, called.asked)
			}
			if !tc.signsOff {
				want := uint64(kept)
				if recordsRestarts() {
					want = 2
				}
				if called.value != want {
					t.Errorf("the create starts at %d, want %d, after the floor of the new stream's record", called.value, want)
				}
				return
			}
			_, record := lastRecordAt(t, owner, session)
			if record["stream_id"] != identity || record["floor"] != float64(0) {
				t.Errorf("the last record is %v, want the floor 0 of %q", record, identity)
			}
			requireMark(t, record, true)
		})
	}
}

func TestTheWalkOfASessionsRecordsDoesNotStartWhereTheLastRecordIsDistant(t *testing.T) {
	t.Parallel()
	const session, far = "ses_delete_walk_far", 10_000
	for _, tc := range []struct {
		name            string
		distance        int
		marked          bool
		searches, warns bool
		starts          func(first, low, high uint64) uint64
	}{
		{name: "it lies at the bound", distance: far, searches: true, starts: func(_, low, _ uint64) uint64 { return low + 1 }},
		{name: "it lies beyond the bound", distance: far + 1, warns: true, starts: func(_, _, high uint64) uint64 { return high + 1 }},
		{name: "it lies beyond the bound and carries the mark", distance: far + 1, marked: true, starts: func(first, _, _ uint64) uint64 { return first }},
		{name: "it lies before the end that it names", distance: -5, searches: true, starts: func(_, _, high uint64) uint64 { return high + 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri, logs := testnats.URL(t), captureLogs()
			owner, consumers := streamOwner(t, uri), sessionListener(t, uri, logs.logger)
			s := servedSession{id: session, agent: contracts.LegacyAgentSubject(session)}
			s.filters = []string{s.agent}
			dropMessagesBelow(t, owner, "", 2*far)
			first := publishStored(t, owner, s.agent, "never seen")
			low := publishStored(t, owner, s.agent, "finished")
			high := publishStored(t, owner, s.agent, "finished after it")
			record := func(ends string, floor uint64) map[string]any {
				return map[string]any{"floor": floor, "stream_id": streamIDOf(t, consumers), "ends": ends, "ends_at": int(high) + 2 - tc.distance}
			}
			s.storeRecord(t, owner, record("earlier", low))
			last := record("last", high)
			if tc.marked {
				last["from_first"] = true
			}
			if stored := s.storeRecord(t, owner, last); int(stored) != int(high)+2 {
				t.Fatalf("control: the last record is message %d, want %d", stored, high+2)
			}
			conn := testnats.Connect(t, uri)
			t.Cleanup(conn.Close)
			requests, err := conn.SubscribeSync(storedMessageAPI)
			if err != nil {
				t.Fatalf("subscribe to the server's reads of stored messages: %v", err)
			}
			flush := func() {
				t.Helper()
				if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
					t.Fatalf("flush the connection that sees the server's reads: %v", err)
				}
			}
			flush()
			start, err := consumers.Ensure(testwait.Context(t), session, s.filters, high+3)
			if err != nil {
				t.Fatalf("the registration: %v", err)
			}
			flush()
			queued, _, err := requests.Pending()
			if err != nil {
				t.Fatalf("count the server's reads: %v", err)
			}
			var asked []string
			for range queued {
				request, err := requests.NextMsgWithContext(testwait.Context(t))
				if err != nil {
					t.Fatalf("take a read that the server got: %v", err)
				}
				asked = append(asked, string(request.Data))
			}
			searches := slices.ContainsFunc(asked, func(request string) bool { return strings.Contains(request, `"next_by_subj"`) })
			if len(asked) == 0 || searches != tc.searches {
				t.Errorf("the server got the reads %q, want a search by subject among them: %t", asked, tc.searches)
			}
			if want := tc.starts(first, low, high); start.StartSeq != want {
				t.Errorf("the registration starts at %d, want %d", start.StartSeq, want)
			}
			lines := logs.recordsWithMsg(t, recordWalkEndedTestLog)
			if len(lines) > 0 != tc.warns {
				t.Fatalf("the walk logged %v, want a line: %t", lines, tc.warns)
			}
			if tc.warns {
				if reason, _ := lines[0]["reason"].(string); lines[0]["session_id"] != session || lines[0]["records_read"] != float64(0) || !strings.Contains(reason, strconv.Itoa(tc.distance)) {
					t.Errorf("the walk logged %v, want the session, no record read, and the distance %d", lines[0], tc.distance)
				}
			}
		})
	}
}

const recordWalkEndedTestLog = "a session consumer's create read only some of the session's resume records: the lowest floor among them counts"

func TestADeleteJudgesAnotherPositionAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_judged_again"
	for _, moved := range []bool{false, true} {
		name := "the consumer was made again at the same floor"
		if moved {
			name = "its floor has moved"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			consumers := sessionListener(t, uri, nil)
			s := leaveSessionPastTheEnd(t, consumers, uri, session)
			ctx := testwait.Context(t)
			s.refusedDelete(t, consumers)
			want := s.resume - 1
			if moved {
				want = publishStored(t, s.owner, s.agent, "finished")
				for want < s.resume {
					want = publishStored(t, s.owner, s.agent, "finished")
				}
				pull := pullSession(t, consumers, session)
				for seq := uint64(0); seq != want; {
					msg := next(t, pull)
					if seq = msg.StreamSeq; msg.Ack() != nil {
						t.Fatalf("ack %d", seq)
					}
				}
				pull.Stop()
				waitUntil(t, "the consumer's floor to move", func() (bool, string) {
					info := consumerInfo(t, consumers, session)
					return ackFloor(info) == want, fmt.Sprintf("the floor %d", ackFloor(info))
				})
			} else {
				for publishStored(t, s.owner, contracts.LegacyAgentSubject("ses_delete_judged_other"), "another session's") < s.resume {
				}
				if err := s.owner.JS().DeleteConsumer(Stream, fixedName(t, session)); err != nil {
					t.Fatalf("remove the consumer: %v", err)
				}
				config := jetstream.ConsumerConfig{Durable: fixedName(t, session), DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: s.resume}
				consumers.applySettings(&config, s.filters)
				if _, err := consumers.upsert(ctx, config.Durable, config, "create"); err != nil {
					t.Fatalf("make the consumer again at %d: %v", s.resume, err)
				}
			}
			if deleted, err := consumers.Delete(ctx, session, nil); err != nil || deleted.Floor != want {
				t.Fatalf("the delete of the other position = %+v, %v; want the floor %d", deleted, err, want)
			}
			_, record := lastRecordAt(t, s.owner, session)
			if record["floor"] != float64(want) {
				t.Errorf("the last record is %v, want the floor %d", record, want)
			}
			requireMark(t, record, false)
		})
	}
}

func recordsOf(t *testing.T, owner *Client, session string) int {
	t.Helper()
	info, err := owner.JS().StreamInfo(Stream, &natsgo.StreamInfoRequest{SubjectsFilter: SessionResumeSubject(session)})
	if err != nil {
		t.Fatalf("count the resume records of %s: %v", session, err)
	}
	return int(info.State.Subjects[SessionResumeSubject(session)])
}

func TestADeleteWithinTheStreamsEndStoresOneRecordAtTheConsumersFloor(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_within"
	for _, fresh := range []bool{false, true} {
		for _, before := range []string{"no record", "a record of another stream"} {
			t.Run(fmt.Sprintf("fresh names %t, %s", fresh, before), func(t *testing.T) {
				t.Parallel()
				var owner *Client
				var consumers *SessionConsumers
				if fresh {
					owner, consumers, _ = freshSessionConsumersOnStream(t)
				} else {
					uri := testnats.URL(t)
					owner, consumers = streamOwner(t, uri), sessionListener(t, uri, nil)
				}
				ctx := testwait.Context(t)
				s := servedSession{id: session, agent: contracts.LegacyAgentSubject(session)}
				s.filters = []string{s.agent}
				made, err := consumers.Ensure(ctx, session, s.filters, 0)
				if err != nil {
					t.Fatalf("ensure: %v", err)
				}
				finished := publishStored(t, owner, s.agent, "finished")
				pull := pullSessionNamed(t, consumers, session, made.Name)
				if err := requireNext(t, pull, finished, "a message the session finishes").Ack(); err != nil {
					t.Fatalf("ack %d: %v", finished, err)
				}
				pull.Stop()
				waitForAckFloor(t, consumers, session, finished)
				had := 0
				if before != "no record" {
					had = 1
					s.storeRecord(t, owner, map[string]any{"floor": 0, "stream_id": "another", "from_first": true})
				}
				if deleted, err := consumers.Delete(ctx, session, nil); err != nil || !deleted.Deleted || deleted.Floor != finished {
					t.Fatalf("the delete = %+v, %v; want the consumer deleted at the floor %d", deleted, err, finished)
				}
				if stored := recordsOf(t, owner, session) - had; stored != 1 {
					t.Errorf("the delete stored %d records, want one", stored)
				}
				_, record := lastRecordAt(t, owner, session)
				if record["floor"] != float64(finished) || record["stream_id"] != streamIDOf(t, consumers) {
					t.Errorf("the last record is %v, want the floor %d of this stream", record, finished)
				}
				requireMark(t, record, false)
			})
		}
	}
}

func TestARecordWithoutThePositionsFieldsIsReadAlone(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_plain_record"
	uri := testnats.URL(t)
	owner, consumers := streamOwner(t, uri), sessionListener(t, uri, nil)
	s := servedSession{id: session, agent: contracts.LegacyAgentSubject(session)}
	s.filters = []string{s.agent}
	low := publishStored(t, owner, s.agent, "finished")
	high := publishStored(t, owner, s.agent, "finished after it")
	streamID := streamIDOf(t, consumers)
	s.storeRecord(t, owner, map[string]any{"floor": low, "stream_id": streamID, "ends": "earlier", "ends_at": 0})
	s.storeRecord(t, owner, map[string]any{"floor": high, "stream_id": streamID})
	start, err := consumers.Ensure(testwait.Context(t), session, s.filters, high+3)
	if err != nil || start.StartSeq != high+1 {
		t.Fatalf("the registration = %+v, %v; want it to start at the last record's %d", start, err, high+1)
	}
}

func TestARecordWithAFieldOfANewerListenerIsReadAsOneWithoutIt(t *testing.T) {
	t.Parallel()
	const session = "ses_delete_newer_record"
	uri := testnats.URL(t)
	owner, consumers := streamOwner(t, uri), sessionListener(t, uri, nil)
	s := servedSession{id: session, agent: contracts.LegacyAgentSubject(session)}
	s.filters = []string{s.agent}
	low := publishStored(t, owner, s.agent, "finished")
	high := publishStored(t, owner, s.agent, "finished after it")
	for i, floor := range []uint64{low, high} {
		s.storeRecord(t, owner, map[string]any{
			"floor": floor, "stream_id": streamIDOf(t, consumers), "ends": fmt.Sprintf("position %d", i), "ends_at": high,
			"a_field_of_a_newer_listener": []string{"2026-12-27T21:41:53.5Z"},
		})
	}
	want := high + 1
	if recordsRestarts() {
		want = low + 1
	}
	start, err := consumers.Ensure(testwait.Context(t), session, s.filters, high+3)
	if err != nil || start.StartSeq != want {
		t.Fatalf("the registration = %+v, %v; want it to start at %d, as with records without that field", start, err, want)
	}
}

func TestADeleteOnASlowHubEndsInsideItsLimit(t *testing.T) {
	t.Parallel()
	const session, limit = "ses_delete_slow", 5 * time.Second
	for _, tc := range []struct {
		name           string
		each           time.Duration
		past, inMemory bool
	}{
		{name: "the consumer is within the end, and the read of the last record gets no answer"},
		{name: "the start is in memory, and the read of the last record gets no answer", inMemory: true},
		{name: "the consumer is within the end, each answer takes 850 ms, and that read gets none", each: 850 * time.Millisecond},
		{name: "the consumer is past the end, and each answer takes 780 ms", each: 780 * time.Millisecond, past: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			hub := startPacedHub(t, uri)
			serving, ending := sessionListener(t, uri, nil), pacedListener(t, hub, nil)
			how := pacedCall{limit: limit, each: tc.each, silent: onSubject(storedMessageAPI)}
			var owner *Client
			var want uint64
			var s pastEndSession
			if tc.past {
				s = leaveSessionPastTheEnd(t, serving, uri, session)
				owner, want, how.silent = s.owner, s.safe, nil
			} else {
				owner = streamOwner(t, uri)
				served := leaveOwedMessages(t, owner, serving, session)
				want = served.floor
				if tc.inMemory {
					if err := owner.JS().DeleteConsumer(Stream, fixedName(t, session)); err != nil {
						t.Fatalf("remove the consumer: %v", err)
					}
					holdStartInMemory(ending, fixedName(t, session), served.floor+1, served.resume)
				}
			}
			end := onPacedHub(t, hub, ending, how, func(ctx context.Context) (SessionConsumerDelete, error) {
				return ending.Delete(ctx, session, nil)
			})
			if end.err != nil || end.value.Floor != want || end.value.Deleted == tc.inMemory {
				t.Fatalf("the delete = %+v, %v after %s of its %s and the requests %q; want the floor %d", end.value, end.err, end.took, limit, end.asked, want)
			}
			if _, record := lastRecordAt(t, owner, session); record["floor"] != float64(want) {
				t.Errorf("the last record is %v, want the floor %d", record, want)
			}
			if tc.past {
				s.requireDelivers(t, serving)
			}
		})
	}
}
