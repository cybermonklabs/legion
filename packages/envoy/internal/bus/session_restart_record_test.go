package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	judgedAtOnce     = -time.Nanosecond
	restartTimeLimit = 5 * time.Second
	restartRecordLog = "a relay restart deletes the session's consumer without a record of its floor"
)

var errCut = errors.New("the call failed")

func failCall(string) error { return errCut }

func recordsRestarts() bool {
	_, marks := reflect.TypeFor[SessionResumeRecord]().FieldByName("FromFirst")
	return marks
}

func timeoutsAtTheGiveUp(t *testing.T) ConnectOption {
	return WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))
}

func sessionListener(t *testing.T, url string, logger *slog.Logger, options ...ConnectOption) *SessionConsumers {
	t.Helper()
	options = append([]ConnectOption{timeoutsAtTheGiveUp(t)}, options...)
	consumers, err := ConnectSessionConsumers([]string{url}, 0, logger, answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect a listener's session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return consumers
}

func streamOwner(t *testing.T, uri string) *Client {
	t.Helper()
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	return owner
}

type servedSession struct {
	id, agent, topic, dropped string
	filters                   []string
	skipped, floor, resume    uint64
	owed                      []uint64
}

func leaveOwedMessages(t *testing.T, owner *Client, consumers *SessionConsumers, id string) servedSession {
	t.Helper()
	return leaveOwedMessagesOf(t, owner, consumers, id, func(servedSession) {})
}

func leaveOwedMessagesOf(t *testing.T, owner *Client, consumers *SessionConsumers, id string, beforeItsConsumer func(servedSession)) servedSession {
	t.Helper()
	s := servedSession{id: id, agent: contracts.LegacyAgentSubject(id), topic: "notifications.github.o.r.push", dropped: "notifications.github.o.r.dropped"}
	s.filters = []string{s.agent, s.topic}
	s.skipped = publishStored(t, owner, s.agent, "skipped before")
	s.floor = publishStored(t, owner, s.agent, "finished first")
	finished := []uint64{s.floor}
	for _, body := range []string{"owed first", "owed second"} {
		s.owed = append(s.owed, publishStored(t, owner, s.topic, body))
		finished = append(finished, publishStored(t, owner, s.agent, "finished after "+body))
	}
	s.resume = finished[len(finished)-1] + 1
	beforeItsConsumer(s)
	if _, err := consumers.Ensure(testwait.Context(t), s.id, s.filters, s.skipped+1); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	pull := pullSession(t, consumers, s.id)
	for i, seq := range finished {
		if err := requireNext(t, pull, seq, "a message the session finishes").Ack(); err != nil {
			t.Fatalf("ack %d: %v", seq, err)
		}
		if i < len(s.owed) {
			requireNext(t, pull, s.owed[i], "a message the relay holds back from the session")
		}
	}
	pull.Stop()
	waitUntil(t, "the server to hold the stopped pull's messages and none of its requests", func() (bool, string) {
		info := consumerInfo(t, consumers, s.id)
		return info.NumAckPending == len(s.owed) && info.NumWaiting == 0 && info.AckFloor.Stream == s.floor,
			fmt.Sprintf("%d messages awaiting an ack above %d, %d requests waiting", info.NumAckPending, info.AckFloor.Stream, info.NumWaiting)
	})
	return s
}

func (s servedSession) storeRecord(t *testing.T, owner *Client, record any) uint64 {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	stored, err := owner.JS().Publish(SessionResumeSubject(s.id), data)
	if err != nil {
		t.Fatalf("store the record %s: %v", data, err)
	}
	return stored.Sequence
}

func lastRecordAt(t *testing.T, owner *Client, session string) (sequence uint64, record map[string]any) {
	t.Helper()
	stored, err := owner.LastStoredMessage(testwait.Context(t), SessionResumeSubject(session))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, nil
	}
	if err != nil {
		t.Fatalf("read the last resume record of %s: %v", session, err)
	}
	_ = json.Unmarshal(stored.Data, &record)
	return stored.Sequence, record
}

func (s servedSession) register(t *testing.T, consumers *SessionConsumers) {
	t.Helper()
	if _, err := consumers.Ensure(testwait.Context(t), s.id, s.filters, s.resume); err != nil {
		t.Fatalf("the session's registration at its resume point %d: %v", s.resume, err)
	}
}

func (s servedSession) delivered(t *testing.T, owner *Client, consumers *SessionConsumers) []uint64 {
	t.Helper()
	last := publishStored(t, owner, s.agent, "stored last")
	pull := pullSession(t, consumers, s.id)
	var got []uint64
	for {
		msg := next(t, pull)
		if msg.StreamSeq == last {
			return got
		}
		got = append(got, msg.StreamSeq)
	}
}

func (s servedSession) requireOwed(t *testing.T, owner *Client, consumers *SessionConsumers) {
	t.Helper()
	got := s.delivered(t, owner, consumers)
	for _, seq := range s.owed {
		if !slices.Contains(got, seq) {
			t.Errorf("the session was handed %v before the message stored last; it never got %d, which it had not confirmed (floor %d, resume point %d)", got, seq, s.floor, s.resume)
		}
	}
}

type deletingRestart struct {
	name, cause string
	stage       func(t *testing.T, uri string, consumers *SessionConsumers, s servedSession)
}

func awaitWaitingRequest(t *testing.T, consumers *SessionConsumers, session string) {
	t.Helper()
	waitUntil(t, "another pull's request to wait at the consumer", func() (bool, string) {
		info := consumerInfo(t, consumers, session)
		return info.NumWaiting > 0, fmt.Sprintf("%d requests waiting", info.NumWaiting)
	})
}

var deletingRestarts = []deletingRestart{
	{"a pull request waits", "waiting_request", func(t *testing.T, uri string, consumers *SessionConsumers, s servedSession) {
		t.Helper()
		pullSession(t, sessionListener(t, uri, nil), s.id)
		awaitWaitingRequest(t, consumers, s.id)
	}},
	{"the topics changed", "filter_changed", func(t *testing.T, _ string, consumers *SessionConsumers, s servedSession) {
		t.Helper()
		if _, err := consumers.Ensure(testwait.Context(t), s.id, append(slices.Clone(s.filters), s.dropped), 0); err != nil {
			t.Fatalf("add a topic: %v", err)
		}
	}},
}

func killAfterTheDelete(t *testing.T, uri string, ending *SessionConsumers, s servedSession) *SessionConsumers {
	t.Helper()
	ending.SetCreateFault(failCall)
	if _, err := ending.RestartAtFloor(testwait.Context(t), s.id, s.filters); !errors.Is(err, errCut) {
		t.Fatalf("control: the restart ended with %v, not between its delete and its create", err)
	}
	ending.Close()
	following := sessionListener(t, uri, nil)
	if info, err := following.Info(testwait.Context(t), s.id); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("control: the consumer after the kill: %+v, %v; want it deleted", info, err)
	}
	return following
}

func TestAKillAfterARestartsDeleteSkipsNoMessage(t *testing.T) {
	t.Parallel()
	records := []struct {
		name  string
		store func(t *testing.T, owner *Client, streamID string, s servedSession)
	}{
		{"it has no record", func(*testing.T, *Client, string, servedSession) {}},
		{"its record holds a floor above the messages", func(t *testing.T, owner *Client, streamID string, s servedSession) {
			s.storeRecord(t, owner, SessionResumeRecord{Floor: s.resume - 1, StreamID: streamID})
		}},
		{"its record, of another stream, holds a lower floor", func(t *testing.T, owner *Client, _ string, s servedSession) {
			s.storeRecord(t, owner, SessionResumeRecord{Floor: 0, StreamID: "another"})
		}},
	}
	for _, path := range deletingRestarts {
		for _, record := range records {
			t.Run(path.name+", "+record.name, func(t *testing.T) {
				t.Parallel()
				uri := testnats.URL(t)
				owner, ending := streamOwner(t, uri), sessionListener(t, uri, nil)
				s := leaveOwedMessages(t, owner, ending, "ses_restart_killed")
				record.store(t, owner, streamIDOf(t, ending), s)
				path.stage(t, uri, ending, s)
				following := killAfterTheDelete(t, uri, ending, s)
				s.register(t, following)
				if got := s.delivered(t, owner, following); !slices.Equal(got, []uint64{s.owed[0], s.owed[0] + 1, s.owed[1], s.owed[1] + 1}) {
					t.Fatalf("the session was handed %v before the message stored last, want each message above its floor %d, the unconfirmed %v among them (resume point %d)", got, s.floor, s.owed, s.resume)
				}
			})
		}
	}
}

func TestAKillAfterARestartsDeleteSkipsNoUndeliveredMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_undelivered"
	uri := testnats.URL(t)
	deletes := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("DELETE", fixedName(t, session)))
	owner, ending := streamOwner(t, uri), sessionListener(t, deletes.URL(), nil)
	ctx := testwait.Context(t)
	s := servedSession{id: session, agent: contracts.LegacyAgentSubject(session)}
	s.filters = []string{s.agent}
	if _, err := ending.Ensure(ctx, session, s.filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	inbox := owner.Conn.NewInbox()
	if _, err := owner.Conn.SubscribeSync(inbox); err != nil {
		t.Fatalf("subscribe the waiting request's inbox: %v", err)
	}
	if err := owner.Conn.PublishRequest(consumerAPI("MSG.NEXT", fixedName(t, session)), inbox, []byte(`{"batch":1000}`)); err != nil {
		t.Fatalf("send the pull request that waits: %v", err)
	}
	awaitWaitingRequest(t, ending, session)
	release := make(chan struct{})
	deletes.HoldNext(release)
	ending.SetCreateFault(failCall)
	ended := make(chan error, 1)
	go func() {
		_, err := ending.RestartAtFloorDroppingRequests(ctx, session, s.filters)
		ended <- err
	}()
	testnats.AwaitSent(t, deletes, 1, "the restart's delete", ended)
	undelivered := publishStored(t, owner, s.agent, "stored after the restart read the consumer")
	s.resume = publishStored(t, owner, s.agent, "stored after it") + 1
	close(release)
	if err := testwait.Receive(t, "the end of the restart that is killed", ended); !errors.Is(err, errCut) {
		t.Fatalf("control: the restart ended with %v, not between its delete and its create", err)
	}
	ending.Close()
	following := sessionListener(t, uri, nil)
	s.register(t, following)
	if got := s.delivered(t, owner, following); !slices.Contains(got, undelivered) {
		t.Fatalf("the session was handed %v before the message stored last; it never got %d (resume point %d)", got, undelivered, s.resume)
	}
}

func TestARestartLeavesALowerRecordStanding(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_lower_record"
	for _, path := range deletingRestarts {
		for _, record := range []struct {
			name  string
			mark  bool
			floor func(servedSession) uint64
		}{
			{"a lower floor", false, func(s servedSession) uint64 { return s.skipped - 1 }},
			{"the mark and a number below the consumer's floor", true, func(s servedSession) uint64 { return s.skipped - 1 }},
			{"the mark and a number above the consumer's floor", true, func(s servedSession) uint64 { return s.owed[0] }},
		} {
			leave := func(t *testing.T) (uri string, owner *Client, ending *SessionConsumers, s servedSession, requireStands func()) {
				t.Helper()
				uri = testnats.URL(t)
				owner, ending = streamOwner(t, uri), sessionListener(t, uri, nil)
				s = leaveOwedMessages(t, owner, ending, session)
				body := map[string]any{"floor": record.floor(s), "stream_id": streamIDOf(t, ending)}
				if record.mark {
					body["from_first"] = true
				}
				before := s.storeRecord(t, owner, body)
				path.stage(t, uri, ending, s)
				return uri, owner, ending, s, func() {
					t.Helper()
					if last, stored := lastRecordAt(t, owner, session); last != before {
						t.Errorf("the session's last record is %v, stored at %d; want the one from before the restart, at %d", stored, last, before)
					}
				}
			}
			t.Run(path.name+", "+record.name, func(t *testing.T) {
				t.Parallel()
				uri, owner, ending, s, requireStands := leave(t)
				following := killAfterTheDelete(t, uri, ending, s)
				requireStands()
				s.register(t, following)
				if got := s.delivered(t, owner, following); !slices.Contains(got, s.skipped) || !slices.Contains(got, s.owed[0]) {
					t.Fatalf("the session was handed %v before the message stored last; want the message %d that was skipped before, and the unconfirmed %d", got, s.skipped, s.owed[0])
				}
			})
			t.Run(path.name+", "+record.name+", and the same listener tries again", func(t *testing.T) {
				t.Parallel()
				_, _, consumers, s, requireStands := leave(t)
				consumers.SetCreateFault(failCall)
				if _, err := consumers.RestartAtFloor(testwait.Context(t), session, s.filters); !errors.Is(err, errCut) {
					t.Fatalf("control: the restart ended with %v, not at its create", err)
				}
				consumers.SetCreateFault(nil)
				requireStands()
				if start, err := consumers.RestartAtFloor(testwait.Context(t), session, s.filters); err != nil || start.StartSeq != s.floor+1 {
					t.Fatalf("the next try = %+v, %v; want the consumer to start at %d, right after the old one's floor", start, err, s.floor+1)
				}
			})
		}
	}
}

func TestASignOffBetweenARestartsReadAndItsStoreCounts(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_signed_off"
	type record = map[string]any
	higher := func(s servedSession, id string) record { return record{"floor": s.resume - 1, "stream_id": id} }
	for _, tc := range []struct {
		name    string
		before  func(s servedSession, streamID string) record
		between []func(s servedSession, streamID string) record
		sent    bool
		stores  bool
		lines   int
	}{
		{name: "it read no record, and the consumer's own floor is stored", between: []func(servedSession, string) record{nil}},
		{name: "it read a higher record, and the consumer's own floor is stored", before: higher, between: []func(servedSession, string) record{nil}},
		{name: "it has sent its store, and the consumer's own floor is stored first", between: []func(servedSession, string) record{nil}, sent: true},
		{name: "a lower floor is stored", between: []func(servedSession, string) record{
			func(_ servedSession, id string) record { return record{"floor": 0, "stream_id": id} },
		}},
		{name: "a record with the mark is stored", between: []func(servedSession, string) record{
			func(s servedSession, id string) record {
				return record{"floor": s.resume - 1, "stream_id": id, "from_first": true}
			},
		}},
		{name: "a higher floor is stored", between: []func(servedSession, string) record{higher}, stores: true},
		{name: "a second higher floor is stored as well", between: []func(servedSession, string) record{higher, higher}, lines: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri, logs := testnats.URL(t), captureLogs()
			owner, other := streamOwner(t, uri), sessionListener(t, uri, nil)
			var between func()
			sends := testnats.StartPublishRewriteRelayOn(t, uri, SessionResumeSubject(session), func(data []byte) ([]byte, error) {
				if tc.sent {
					between()
				}
				return data, nil
			})
			consumers := sessionListener(t, sends.URL(), logs.logger)
			s := leaveOwedMessages(t, owner, consumers, session)
			streamID := streamIDOf(t, consumers)
			if tc.before != nil {
				s.storeRecord(t, owner, tc.before(s, streamID))
			}
			deletingRestarts[1].stage(t, uri, consumers, s)
			came, lastOther := 0, uint64(0)
			between = func() {
				if came == len(tc.between) {
					return
				}
				body := tc.between[came]
				came++
				if body != nil {
					lastOther = s.storeRecord(t, owner, body(s, streamID))
				} else if _, err := other.Delete(testwait.Context(t), session, nil); err != nil {
					t.Errorf("the other listener's deregistration: %v", err)
				} else {
					lastOther, _ = lastRecordAt(t, owner, session)
				}
			}
			if !tc.sent {
				setRecordFault(consumers, func(string) error { between(); return nil })
			}
			if start, err := consumers.RestartAtFloor(testwait.Context(t), session, s.filters); err != nil || !start.Created {
				t.Fatalf("the restart = %+v, %v; want the consumer made again", start, err)
			}
			if came != len(tc.between) {
				t.Fatalf("control: %d records came in between, want %d", came, len(tc.between))
			}
			at, last := lastRecordAt(t, owner, session)
			if (at != lastOther) != tc.stores || tc.stores && last["floor"] != float64(s.floor) {
				t.Errorf("the session's last record is %v, stored at %d, and the other listener's is at %d; want the restart to store its floor %d over it: %t", last, at, lastOther, s.floor, tc.stores)
			}
			if lines := logs.recordsWithMsg(t, restartRecordLog); len(lines) != tc.lines {
				t.Errorf("the restart logged %v, want %d lines about its record", lines, tc.lines)
			}
		})
	}
}

func TestASignOffWithAnOlderStartStoresNoFloorOverARestarts(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_older_sign_off"
	uri := testnats.URL(t)
	owner, consumers, other := streamOwner(t, uri), sessionListener(t, uri, nil), sessionListener(t, uri, nil)
	var signOff *heldStore
	s := leaveOwedMessagesOf(t, owner, consumers, session, func(s servedSession) {
		holdStartInMemory(other, fixedName(t, session), s.resume, s.resume-1)
		signOff = deleteHeldAtItsStore(t, other, session)
	})
	deletingRestarts[1].stage(t, uri, consumers, s)
	ends := sync.OnceFunc(func() {
		if err := signOff.end(t); err != nil {
			t.Errorf("the other listener's deregistration: %v", err)
		}
	})
	setRecordFault(consumers, func(string) error { ends(); return nil })
	consumers.SetDeleteSendFault(func(string) error { ends(); return nil })
	following := sessionListener(t, uri, nil)
	consumers.SetCreateFault(func(string) error {
		s.register(t, following)
		return errCut
	})
	if _, err := consumers.RestartAtFloor(testwait.Context(t), session, s.filters); !errors.Is(err, errCut) {
		t.Fatalf("control: the restart ended with %v, not at its create", err)
	}
	s.requireOwed(t, owner, following)
}

func TestARestartPastTheStreamsEndStoresNoRecord(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_past_no_record"
	for _, floorPast := range []bool{false, true} {
		where := "its last delivery past the end"
		if floorPast {
			where = "its floor past the end"
		}
		for _, also := range []string{"", "a pull request waits", "the topics changed"} {
			t.Run(where+", "+also, func(t *testing.T) {
				t.Parallel()
				uri, logs := testnats.URL(t), captureLogs()
				owner, consumers := streamOwner(t, uri), sessionListener(t, uri, logs.logger)
				var s servedSession
				if floorPast {
					s = servedSession{id: session, agent: contracts.LegacyAgentSubject(session), topic: "notifications.github.o.r.push", dropped: "notifications.github.o.r.dropped"}
					s.filters = []string{s.agent, s.topic}
					s.owed = []uint64{publishStored(t, owner, s.agent, "stored below the old start")}
					createAsAnEarlierBuild(t, consumers, session, s.filters, 2)
				} else {
					s = leaveOwedMessages(t, owner, consumers, session)
				}
				for _, path := range deletingRestarts {
					if path.name == also {
						path.stage(t, uri, consumers, s)
					}
				}
				consumers.pastEndWait = judgedAtOnce
				if !floorPast {
					consumers.streamMu.Lock()
					consumers.trailUntil, consumers.trailBy = time.Now().Add(time.Hour), 1
					consumers.streamMu.Unlock()
				}
				if _, err := consumers.RestartAtFloorDroppingRequests(testwait.Context(t), session, s.filters); err != nil {
					t.Fatalf("the restart: %v", err)
				}
				if last, record := lastRecordAt(t, owner, session); last != 0 {
					t.Errorf("the restart stored the record %v at %d, want none", record, last)
				}
				if lines := logs.recordsWithMsg(t, restartRecordLog); len(lines) != 0 {
					t.Errorf("the restart logged %v, want no line about a record", lines)
				}
				if got := s.delivered(t, owner, consumers); len(got) == 0 || got[0] != s.owed[0] || !slices.Contains(got, s.owed[len(s.owed)-1]) {
					t.Fatalf("the session was handed %v before the message stored last, want %v among them and %d first", got, s.owed, s.owed[0])
				}
			})
		}
	}
}

func TestARestartGoesOnWithoutItsRecord(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_no_record"

	for _, tc := range []struct {
		name   string
		silent func(subject string) bool
		stage  func(t *testing.T, owner *Client, s servedSession)
	}{
		{name: "the stream is full", stage: func(t *testing.T, owner *Client, _ servedSession) {
			info, err := owner.JS().StreamInfo(Stream)
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			full := info.Config
			full.MaxMsgs, full.Discard = int64(info.State.Msgs), nats.DiscardNew
			if _, err := owner.JS().UpdateStream(&full); err != nil {
				t.Fatalf("fill the stream: %v", err)
			}
		}},
		{name: "the store gets no answer", silent: onSubject(SessionResumeSubject(session))},
		{name: "the read of the last record gets no answer", silent: onSubject(storedMessageAPI)},
		{name: "the read of the stream's end gets no answer", silent: onceOnSubject(jsAPI("STREAM.INFO", Stream), 0)},
		{name: "the last record cannot be read", stage: func(t *testing.T, owner *Client, s servedSession) {
			if _, err := owner.JS().Publish(SessionResumeSubject(s.id), []byte("no record")); err != nil {
				t.Fatalf("store a record that is none: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri, logs := testnats.URL(t), captureLogs()
			hub := startPacedHub(t, uri)
			owner, serving, restarting := streamOwner(t, uri), sessionListener(t, uri, nil), pacedListener(t, hub, logs.logger)
			s := leaveOwedMessages(t, owner, serving, session)
			if tc.stage != nil {
				tc.stage(t, owner, s)
			}
			before, _ := lastRecordAt(t, owner, session)
			deletingRestarts[1].stage(t, uri, serving, s)
			restart := onPacedHub(t, hub, restarting, pacedCall{limit: restartTimeLimit, atOnce: 2, silent: tc.silent}, func(ctx context.Context) (SessionConsumerStart, error) {
				return restarting.RestartAtFloor(ctx, session, s.filters)
			})
			if start := restart.value; restart.err != nil || !start.Created || start.StartSeq != s.floor+1 {
				t.Fatalf("the restart = %+v, %v after %s and the requests %q; want the consumer made again at %d", start, restart.err, restart.took, restart.asked, s.floor+1)
			}
			if last, record := lastRecordAt(t, owner, session); last != before {
				t.Errorf("the restart stored the record %v at %d, want none", record, last)
			}
			if lines := logs.recordsWithMsg(t, restartRecordLog); recordsRestarts() && (len(lines) != 1 || lines[0]["session_id"] != session || lines[0]["cause"] != "filter_changed" || lines[0]["level"] != "WARN") {
				t.Errorf("the restart logged %v, want one WARN line with the session and the cause filter_changed", lines)
			}
			pull := pullSession(t, serving, session)
			for _, seq := range []uint64{s.owed[0], s.owed[0] + 1, s.owed[1]} {
				requireNext(t, pull, seq, "each message above the floor, the unconfirmed ones among them")
			}
		})
	}
}

func TestARestartOnASlowHubStillCreates(t *testing.T) {
	t.Parallel()
	const (
		session   = "ses_restart_slow_hub"
		each      = 450 * time.Millisecond
		slowLimit = 3300 * time.Millisecond
	)
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("another record refuses its first store: %t", refused), func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			hub := startPacedHub(t, uri)
			owner, serving, restarting := streamOwner(t, uri), sessionListener(t, uri, nil), pacedListener(t, hub, nil)
			s := leaveOwedMessages(t, owner, serving, session)
			deletingRestarts[1].stage(t, uri, serving, s)
			if refused {
				higher := SessionResumeRecord{Floor: s.floor + 1, StreamID: streamIDOf(t, serving)}
				s.storeRecord(t, owner, higher)
				setRecordFault(restarting, func(string) error {
					s.storeRecord(t, owner, higher)
					return nil
				})
			}
			restart := onPacedHub(t, hub, restarting, pacedCall{limit: slowLimit, each: each, atOnce: 2}, func(ctx context.Context) (SessionConsumerStart, error) {
				return restarting.RestartAtFloor(ctx, session, s.filters)
			})
			if restart.err != nil || !restart.value.Created {
				t.Fatalf("the restart on a hub that answers each call after %s = %+v, %v after %s of its %s and the requests %q; want the consumer made again", each, restart.value, restart.err, restart.took, slowLimit, restart.asked)
			}
			reads, lastRecord := 0, readOfRecords("last_by_subj", session)
			for _, request := range restart.asked {
				if lastRecord(request) {
					reads++
				}
			}
			switch {
			case !recordsRestarts() && slowLimit-restart.took != 1500*time.Millisecond:
				t.Errorf("control: the restart that stores nothing took %s of its %s, want 1.5s left", restart.took, slowLimit)
			case recordsRestarts() && refused && reads != 2:
				t.Errorf("control: the restart read the last record %d times, want 2: once more after its first store was refused; its requests: %q", reads, restart.asked)
			}
			s.requireOwed(t, owner, serving)
		})
	}
}

func TestAStartThatARestartLeftIsLoweredByALaterEndOfTheSession(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_left_start"
	for name, silent := range map[string]func(string) bool{
		"the restart read the stream's end":                    nil,
		"the restart's read of the stream's end got no answer": onceOnSubject(jsAPI("STREAM.INFO", Stream), 0),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			hub := startPacedHub(t, uri)
			owner, serving, restarting := streamOwner(t, uri), sessionListener(t, uri, nil), pacedListener(t, hub, nil)
			s := leaveOwedMessages(t, owner, serving, session)
			deletingRestarts[1].stage(t, uri, serving, s)
			restarting.SetCreateFault(failCall)
			restart := onPacedHub(t, hub, restarting, pacedCall{limit: restartTimeLimit, atOnce: 2, silent: silent}, func(ctx context.Context) (SessionConsumerStart, error) {
				return restarting.RestartAtFloor(ctx, session, s.filters)
			})
			if !errors.Is(restart.err, errCut) {
				t.Fatalf("control: the restart ended with %v after the requests %q, not between its delete and its create", restart.err, restart.asked)
			}
			restarting.SetCreateFault(nil)
			s.storeRecord(t, owner, map[string]any{"floor": s.skipped - 1, "stream_id": streamIDOf(t, serving), "ends": "another listener's position", "ends_at": lastSeqOf(t, serving)})
			again := onPacedHub(t, hub, restarting, pacedCall{limit: restartTimeLimit}, func(ctx context.Context) (SessionConsumerStart, error) {
				return restarting.Ensure(ctx, session, s.filters, s.resume)
			})
			if again.err != nil {
				t.Fatalf("the session's registration at its resume point %d: %v after the requests %q", s.resume, again.err, again.asked)
			}
			if got := s.delivered(t, owner, serving); !slices.Contains(got, s.skipped) {
				t.Errorf("the session was handed %v before the message stored last; it never got %d, above the lower floor that its later end at another listener left", got, s.skipped)
			}
		})
	}
}

func TestAStopAfterARestartsDeleteWaitsForItsCreate(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_stopped"
	past := deletingRestart{"the consumer delivered past the stream's end", "past_stream_end", func(_ *testing.T, _ string, consumers *SessionConsumers, _ servedSession) {
		consumers.pastEndWait = judgedAtOnce
		consumers.streamMu.Lock()
		consumers.trailUntil, consumers.trailBy = time.Now().Add(time.Hour), 1
		consumers.streamMu.Unlock()
	}}
	for _, path := range append(slices.Clone(deletingRestarts), past) {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, consumers := streamOwner(t, uri), sessionListener(t, uri, nil)
			s := leaveOwedMessages(t, owner, consumers, session)
			path.stage(t, uri, consumers, s)
			ctx, stop := context.WithCancel(testwait.Context(t))
			defer stop()
			consumers.SetDeleteAnswerFault(func(string) error { stop(); return nil })
			_, err := consumers.RestartAtFloor(ctx, session, s.filters)
			info, readErr := sessionListener(t, uri, nil).Info(testwait.Context(t), session)
			if readErr != nil || info.Config.OptStartSeq != s.floor+1 {
				t.Fatalf("the consumer once the stopped restart ended with %v: %+v, %v; want it made again at %d", err, info, readErr, s.floor+1)
			}
		})
	}
	t.Run("the stop comes while its record is stored", func(t *testing.T) {
		t.Parallel()
		uri, logs := testnats.URL(t), captureLogs()
		owner, restarting := streamOwner(t, uri), sessionListener(t, uri, logs.logger)
		s := leaveOwedMessages(t, owner, restarting, session)
		deletingRestarts[1].stage(t, uri, restarting, s)
		ctx, stop := context.WithCancel(testwait.Context(t))
		defer stop()
		setRecordFault(restarting, func(string) error { stop(); return nil })
		if start, err := restarting.RestartAtFloor(ctx, session, s.filters); recordsRestarts() && !errors.Is(err, context.Canceled) {
			t.Fatalf("control: the restart that was stopped before its delete = %+v, %v; want it canceled", start, err)
		}
		if _, err := sessionListener(t, uri, nil).Info(testwait.Context(t), session); err != nil {
			t.Fatalf("the consumer after the stopped restart: %v, want it standing", err)
		}
		if lines := logs.recordsWithMsg(t, restartRecordLog); len(lines) != 0 {
			t.Errorf("the restart that deleted nothing logged %v, want no line about a delete", lines)
		}
	})
	t.Run("its create gets no answer", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		hub := startPacedHub(t, uri)
		owner, serving, restarting := streamOwner(t, uri), sessionListener(t, uri, nil), pacedListener(t, hub, nil)
		s := leaveOwedMessages(t, owner, serving, session)
		deletingRestarts[1].stage(t, uri, serving, s)
		const limit = 900 * time.Millisecond
		restart := onPacedHub(t, hub, restarting, pacedCall{limit: limit, atOnce: 2, silent: onSubject(consumerAPI("CREATE", fixedName(t, session)))}, func(limited context.Context) (SessionConsumerStart, error) {
			ctx, stop := context.WithCancel(limited)
			defer stop()
			restarting.SetDeleteAnswerFault(func(string) error { stop(); return nil })
			return restarting.RestartAtFloor(ctx, session, s.filters)
		})
		if restart.err == nil || recordsRestarts() && restart.took != limit {
			t.Fatalf("the stopped restart whose create got no answer ended with %v after %s and the requests %q, want an error at its own limit of %s", restart.err, restart.took, restart.asked, limit)
		}
	})
}

func TestARestartWithoutAStoreStoresNoRecord(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_stores_none"
	requireNone := func(t *testing.T, owner *Client) {
		t.Helper()
		if last, record := lastRecordAt(t, owner, session); last != 0 {
			t.Errorf("the restart stored the record %v at %d, want none", record, last)
		}
	}
	t.Run("it keeps the consumer", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		owner, consumers := streamOwner(t, uri), sessionListener(t, uri, nil)
		s := leaveOwedMessages(t, owner, consumers, session)
		if start, err := consumers.RestartAtFloor(testwait.Context(t), session, s.filters); err != nil || start.Created {
			t.Fatalf("control: the restart = %+v, %v; want the consumer kept", start, err)
		}
		requireNone(t, owner)
	})
	t.Run("the consumer has a fresh name", func(t *testing.T) {
		t.Parallel()
		owner, consumers, _ := freshSessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		agent := contracts.LegacyAgentSubject(session)
		made, err := consumers.Ensure(ctx, session, []string{agent, "notifications.github.o.r.dropped"}, 0)
		if err != nil {
			t.Fatalf("ensure: %v", err)
		}
		owed := publishStored(t, owner, agent, "owed")
		pull := pullSessionNamed(t, consumers, session, made.Name)
		requireNext(t, pull, owed, "a message the relay holds back from the session")
		pull.Stop()
		waitForAckPending(t, consumers, session, 1)
		start, err := consumers.RestartAtFloor(ctx, session, []string{agent})
		if err != nil || start.Name == made.Name {
			t.Fatalf("control: the restart = %+v, %v; want the consumer %s replaced", start, err, made.Name)
		}
		requireNone(t, owner)
	})
}
