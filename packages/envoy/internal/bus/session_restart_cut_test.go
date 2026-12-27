package bus

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func restartClients(t *testing.T, ownerURLs, consumerURLs []string, ownerOptions ...ConnectOption) (*Client, *SessionConsumers) {
	t.Helper()
	owner, err := ConnectOwningStream(ownerURLs, answered(t, ownerOptions...)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	return owner, restartingListener(t, consumerURLs)
}

func restartingListener(t *testing.T, urls []string, options ...ConnectOption) *SessionConsumers {
	t.Helper()
	return loggingListener(t, urls, nil, options...)
}

func loggingListener(t *testing.T, urls []string, logger *slog.Logger, options ...ConnectOption) *SessionConsumers {
	t.Helper()
	held := WithClock(movedAtTheGiveUp(t, clocktest.New(time.Now())))
	consumers, err := ConnectSessionConsumers(urls, 0, logger, answered(t, append([]ConnectOption{held}, options...)...)...)
	if err != nil {
		t.Fatalf("connect a listener's session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return consumers
}

const restartTimeLimit = 5 * time.Second

func restartOnACluster(t *testing.T, consumers *SessionConsumers, sessionID string, filters []string) SessionConsumerStart {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		try, cancel := context.WithTimeout(ctx, restartTimeLimit)
		start, err := consumers.RestartAtFloor(try, sessionID, filters)
		unanswered := try.Err() != nil
		cancel()
		if err == nil {
			return start
		}
		if !unanswered || ctx.Err() != nil {
			t.Fatalf("the restart: %v", err)
		}
		t.Logf("the cluster left a call of the restart unanswered for %s, so it is made again: %v", restartTimeLimit, err)
	}
}

func pullOnACluster(t *testing.T, consumers *SessionConsumers, sessionID string) *SessionPull {
	t.Helper()
	testnats.AwaitConsumerCopies(t, consumers.client.JS(), Stream, fixedName(t, sessionID), 3)
	return pullSession(t, consumers, sessionID)
}

func heldClock(consumers *SessionConsumers) *clocktest.Fake {
	return consumers.client.ownClock().(*clocktest.Fake)
}

func limitedOnItsClock(t *testing.T, consumers *SessionConsumers, limit time.Duration) (context.Context, context.CancelFunc) {
	t.Helper()
	return clock.WithShownTimeout(heldClock(consumers), testwait.Context(t), limit)
}

type shownLimit struct {
	context.Context
	at time.Time
}

func (l shownLimit) Deadline() (time.Time, bool) { return l.at, true }

func waitForOwedAndNoRequest(t *testing.T, owner *Client, consumers *SessionConsumers, sessionID string, owed int) *jetstream.ConsumerInfo {
	t.Helper()
	var info *jetstream.ConsumerInfo
	waitUntil(t, "the server to hold the stopped pull's messages and none of its requests", func() (bool, string) {
		info = consumerInfo(t, consumers, sessionID)
		return info.NumAckPending == owed && info.NumWaiting == 0,
			fmt.Sprintf("%d messages awaiting an ack, %d requests waiting", info.NumAckPending, info.NumWaiting)
	})
	if info.Cluster == nil {
		waitForStoredState(t, owner, sessionID)
	}
	return info
}

type cutSession struct {
	id, agent, topic string
	filters          []string
	unseen, resume   uint64
}

func newCutSession(id string) cutSession {
	s := cutSession{id: id, agent: contracts.LegacyAgentSubject(id), topic: "notifications.github.o.r.push"}
	s.filters = []string{s.agent, s.topic}
	return s
}

func leaveUnseenMessage(t *testing.T, owner *Client, consumers *SessionConsumers, id string, finishes bool) cutSession {
	t.Helper()
	s := newCutSession(id)
	if _, err := consumers.Ensure(testwait.Context(t), s.id, s.filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	pull := pullSession(t, consumers, s.id)
	finish := func(body string) {
		t.Helper()
		if !finishes {
			return
		}
		seq := publishStored(t, owner, s.agent, body)
		if err := requireNext(t, pull, seq, "a message the session finishes").Ack(); err != nil {
			t.Fatalf("ack %d: %v", seq, err)
		}
		s.resume = seq + 1
	}
	finish("finished before the unseen message")
	s.unseen = publishStored(t, owner, s.topic, "unseen")
	requireNext(t, pull, s.unseen, "the message the relay holds back from the session")
	finish("finished after the unseen message")
	pull.Stop()
	waitForOwedAndNoRequest(t, owner, consumers, s.id, 1)
	return s
}

func registerCutSession(ctx context.Context, next *SessionConsumers, s cutSession) error {
	_, create, err := next.Prepare(ctx, s.id, s.filters, s.resume, 0, false)
	if err == nil && create != nil {
		_, err = create.Send(ctx)
	}
	return err
}

func repairCutSession(ctx context.Context, next *SessionConsumers, s cutSession) error {
	_, err := next.Ensure(ctx, s.id, s.filters, s.resume)
	return err
}

func requireNextListenerDelivers(t *testing.T, owner *Client, uri string, s cutSession, create func(context.Context, *SessionConsumers, cutSession) error) {
	t.Helper()
	following := restartingListener(t, []string{uri})
	if err := create(testwait.Context(t), following, s); err != nil {
		t.Fatalf("the next listener's create for the start %d: %v", s.resume, err)
	}
	requireDeliversUnseen(t, owner, following, s)
}

func requireDeliversUnseen(t *testing.T, owner *Client, serving *SessionConsumers, s cutSession) {
	t.Helper()
	later := publishStored(t, owner, s.agent, "later")
	start, err := serving.RestartAtFloor(testwait.Context(t), s.id, s.filters)
	if err != nil {
		t.Fatalf("the serving listener's relay start: %v", err)
	}
	if msg := next(t, pullSession(t, serving, s.id)); msg.StreamSeq != s.unseen {
		t.Fatalf("the next listener's consumer, at %d, first delivered %d (the later message is %d); want %d, which the session never saw", start.StartSeq, msg.StreamSeq, later, s.unseen)
	}
}

func startRestart(ctx context.Context, consumers *SessionConsumers, s cutSession) <-chan error {
	ended := make(chan error, 1)
	go func() {
		_, err := consumers.RestartAtFloor(ctx, s.id, s.filters)
		ended <- err
	}()
	return ended
}

func requireCut(t *testing.T, ended <-chan error) {
	t.Helper()
	if err := testwait.Receive(t, "the cut restart's end", ended); !errors.Is(err, errCut) {
		t.Fatalf("control: the restart ended with %v, not at its cut", err)
	}
}

var errCut = errors.New("the call failed")

func failCall(string) error { return errCut }

func TestACutRestartSkipsNoMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_cut"
	for _, cut := range []struct {
		name     string
		arm      func(ending *SessionConsumers)
		withheld string
		create   func(context.Context, *SessionConsumers, cutSession) error
	}{
		{name: "the process ends before its delete", arm: func(ending *SessionConsumers) { ending.SetDeleteSendFault(failCall) }, create: registerCutSession},
		{name: "the process ends before the delete's answer", withheld: "DELETE", create: registerCutSession},
		{name: "the process ends before the delete's answer and a repair makes the consumer", withheld: "DELETE", create: repairCutSession},
		{name: "the delete's answer is lost and the process ends once its restart failed", arm: func(ending *SessionConsumers) { ending.SetDeleteAnswerFault(failCall) }, create: registerCutSession},
		{name: "the process ends once its create failed", arm: func(ending *SessionConsumers) { ending.SetCreateFault(failCall) }, create: registerCutSession},
		{name: "the process ends before the create's answer", withheld: "CREATE", create: registerCutSession},
	} {
		for _, finishes := range []bool{true, false} {
			t.Run(cut.name+resumeSuffix(finishes), func(t *testing.T) {
				t.Parallel()
				uri := testnats.URL(t)
				link := testnats.StartReplyHold(t, uri)
				owner, ending := restartClients(t, []string{uri}, []string{link.URL()})
				s := leaveUnseenMessage(t, owner, ending, session, finishes)

				if cut.arm != nil {
					cut.arm(ending)
				}
				if cut.withheld == "" {
					requireCut(t, startRestart(testwait.Context(t), ending, s))
				} else {
					answer := link.Hold(consumerAPI(cut.withheld, fixedName(t, session)))
					ended := startRestart(testwait.Context(t), ending, s)
					testwait.Receive(t, "the server's answer to the restart's "+cut.withheld, answer.Withheld())
					link.Cut()
					if err := testwait.Receive(t, "the end of the restart whose connection was cut", ended); err == nil {
						t.Fatal("control: the restart was not cut")
					}
				}
				ending.Close()

				requireNextListenerDelivers(t, owner, uri, s, cut.create)
			})
		}
	}
}

func resumeSuffix(finishes bool) string {
	if finishes {
		return ""
	}
	return ", and the session has no resume point"
}

func TestAStopOnceTheDeleteIsSentLeavesTheSessionItsConsumer(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_stopped"
	for _, afterAnswer := range []bool{false, true} {
		name := "a stop before the delete's answer"
		if afterAnswer {
			name = "a stop just after the delete's answer"
		}
		for _, finishes := range []bool{true, false} {
			t.Run(name+resumeSuffix(finishes), func(t *testing.T) {
				t.Parallel()
				uri := testnats.URL(t)
				link := testnats.StartReplyHold(t, uri)
				owner, stopping := restartClients(t, []string{uri}, []string{link.URL()})
				s := leaveUnseenMessage(t, owner, stopping, session, finishes)

				relay, stop := context.WithCancel(testwait.Context(t))
				defer stop()
				var ended <-chan error
				if afterAnswer {
					stopping.SetDeleteAnswerFault(func(string) error {
						stop()
						return nil
					})
					ended = startRestart(relay, stopping, s)
				} else {
					answer := link.Hold(consumerAPI("DELETE", fixedName(t, session)))
					ended = startRestart(relay, stopping, s)
					testwait.Receive(t, "the server's answer to the restart's delete", answer.Withheld())
					stop()
					link.Forward(t)
				}
				err := testwait.Receive(t, "the end of the restart whose relay stopped", ended)
				if info, infoErr := stopping.Info(testwait.Context(t), session); infoErr != nil || info.Config.OptStartSeq != s.unseen {
					t.Errorf("after the restart whose relay stopped (%v) the consumer is %+v, %v; want it made again at %d", err, info, infoErr, s.unseen)
				}
				stopping.Close()

				requireNextListenerDelivers(t, owner, uri, s, registerCutSession)
			})
		}
	}
}

func TestARestartCutAfterItsDeleteSkipsNoMessageStoredSinceItsRead(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const session = "ses_restart_cut_request"
	name := fixedName(t, session)
	deletes := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("DELETE", name))
	owner, ending := restartClients(t, []string{uri}, []string{deletes.URL()})
	ctx := testwait.Context(t)
	s := newCutSession(session)
	if _, err := ending.Ensure(ctx, s.id, s.filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	inbox := owner.Conn.NewInbox()
	if _, err := owner.Conn.SubscribeSync(inbox); err != nil {
		t.Fatalf("subscribe the waiting request's inbox: %v", err)
	}
	if err := owner.Conn.PublishRequest(consumerAPI("MSG.NEXT", name), inbox, []byte(`{"batch":1000}`)); err != nil {
		t.Fatalf("send the pull request that waits: %v", err)
	}
	waitUntil(t, "the server to hold the request", func() (bool, string) {
		waiting := consumerInfo(t, ending, s.id).NumWaiting
		return waiting > 0, fmt.Sprintf("%d requests waiting", waiting)
	})

	release := make(chan struct{})
	pass := sync.OnceFunc(func() { close(release) })
	defer pass()
	deletes.HoldNext(release)
	ending.SetCreateFault(failCall)
	ended := make(chan error, 1)
	go func() {
		_, err := ending.RestartAtFloorDroppingRequests(ctx, s.id, s.filters)
		ended <- err
	}()
	testnats.AwaitSent(t, deletes, 1, "the restart whose delete is on its way", ended)
	s.unseen = publishStored(t, owner, s.topic, "stored between the restart's read and its delete")
	pass()
	requireCut(t, ended)
	ending.Close()

	requireNextListenerDelivers(t, owner, uri, s, registerCutSession)
}

func TestARestartCutBesideAnotherListenersRestartSkipsNoMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_cut_pair"
	for _, path := range []struct {
		name   string
		create func(context.Context, *SessionConsumers, cutSession) error
	}{{"a registration", registerCutSession}, {"a repair", repairCutSession}} {
		t.Run("both read, one restarts and the other deletes and ends, then "+path.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			reads := testnats.StartReplyHold(t, uri)
			owner, whole := restartClients(t, []string{uri}, []string{uri})
			ending := restartingListener(t, []string{reads.URL()})
			s := leaveUnseenMessage(t, owner, whole, session, true)

			ending.SetCreateFault(failCall)
			read := reads.Hold(consumerAPI("INFO", fixedName(t, session)))
			ended := startRestart(testwait.Context(t), ending, s)
			testwait.Receive(t, "the server's answer to the read of the restart that ends", read.Withheld())
			if err := testwait.Receive(t, "the end of the whole restart", startRestart(testwait.Context(t), whole, s)); err != nil {
				t.Fatalf("the whole restart: %v", err)
			}
			reads.Forward(t)
			requireCut(t, ended)
			ending.Close()
			whole.Close()

			requireNextListenerDelivers(t, owner, uri, s, path.create)
		})
		t.Run("one deletes the consumer the other just made and ends, then "+path.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			creates := testnats.StartReplyHold(t, uri)
			deletes := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("DELETE", fixedName(t, session)))
			owner, whole := restartClients(t, []string{uri}, []string{creates.URL()})
			ending := restartingListener(t, []string{deletes.URL()})
			s := leaveUnseenMessage(t, owner, whole, session, true)

			release := make(chan struct{})
			pass := sync.OnceFunc(func() { close(release) })
			defer pass()
			deletes.HoldNext(release)
			ending.SetCreateFault(failCall)
			ended := startRestart(testwait.Context(t), ending, s)
			testnats.AwaitSent(t, deletes, 1, "the restart that ends", ended)
			created := creates.Hold(consumerAPI("CREATE", fixedName(t, session)))
			finished := startRestart(testwait.Context(t), whole, s)
			testwait.Receive(t, "the server's answer to the whole restart's create", created.Withheld())
			pass()
			requireCut(t, ended)
			creates.Forward(t)
			if err := testwait.Receive(t, "the end of the whole restart", finished); err != nil {
				t.Fatalf("the whole restart: %v", err)
			}
			ending.Close()
			whole.Close()

			requireNextListenerDelivers(t, owner, uri, s, path.create)
		})
	}
}

func TestADeleteCarriedOutAfterALaterCreateSkipsNoMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_late_delete"
	uri := testnats.URL(t)
	owner, ending := restartClients(t, []string{uri}, []string{uri})
	s := leaveUnseenMessage(t, owner, ending, session, true)
	ending.SetDeleteSendFault(failCall)
	requireCut(t, startRestart(testwait.Context(t), ending, s))
	ending.SetDeleteSendFault(nil)
	if err := testwait.Receive(t, "the end of the next try", startRestart(testwait.Context(t), ending, s)); err != nil {
		t.Fatalf("the try after the delete that brought no answer: %v", err)
	}
	if err := owner.JS().DeleteConsumer(Stream, fixedName(t, session)); err != nil {
		t.Fatalf("carry out the delete that brought no answer: %v", err)
	}
	ending.Close()

	requireNextListenerDelivers(t, owner, uri, s, registerCutSession)
}

func TestARegistrationUnderWayDuringTwoRestartsSkipsNoMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_registration"
	for _, planned := range []bool{true, false} {
		name := "it plans its create after the second restart's delete"
		if planned {
			name = "it plans its create between the two restarts"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			reads := testnats.StartReplyHold(t, uri)
			owner, restarting := restartClients(t, []string{uri}, []string{uri})
			registering := restartingListener(t, []string{reads.URL()})
			s := leaveUnseenMessage(t, owner, restarting, session, true)
			ctx := testwait.Context(t)

			deleted, create := make(chan struct{}), make(chan struct{})
			restarting.SetCreateFault(func(string) error {
				close(deleted)
				<-create
				return nil
			})
			restarted := startRestart(ctx, restarting, s)
			testwait.Receive(t, "the first restart's delete", deleted)
			missing := reads.Hold(consumerAPI("INFO", fixedName(t, session)))
			var plan *SessionConsumerCreate
			prepared := make(chan error, 1)
			go func() {
				var err error
				_, plan, err = registering.Prepare(ctx, session, s.filters, s.resume, 0, false)
				prepared <- err
			}()
			testwait.Receive(t, "the answer that the registration finds no consumer", missing.Withheld())
			prepare := func() {
				t.Helper()
				reads.Forward(t)
				if err := testwait.Receive(t, "the registration's plan", prepared); err != nil || plan == nil {
					t.Fatalf("the registration planned %v, %v; want a create", plan, err)
				}
			}
			close(create)
			if err := testwait.Receive(t, "the end of the first restart", restarted); err != nil {
				t.Fatalf("the first restart: %v", err)
			}
			if planned {
				prepare()
			}
			pull := pullSession(t, restarting, session)
			requireNext(t, pull, s.unseen, "the message the relay holds back from the session")
			pull.Stop()
			waitForOwedAndNoRequest(t, owner, restarting, session, 2)
			restarting.SetCreateFault(failCall)
			requireCut(t, startRestart(ctx, restarting, s))
			if !planned {
				prepare()
			}
			restarting.Close()
			if _, err := plan.Send(ctx); err != nil {
				t.Fatalf("the registration's create: %v", err)
			}

			requireDeliversUnseen(t, owner, registering, s)
		})
	}
}

func TestACutRestartBelowAnOlderResumeRecordSkipsNoMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_older_record"
	for _, asks := range []bool{false, true} {
		name := "the session names no resume point"
		if asks {
			name = "the session asks for a start above the message"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, ending := restartClients(t, []string{uri}, []string{uri})
			ctx := testwait.Context(t)
			s := newCutSession(session)
			s.unseen = publishStored(t, owner, s.topic, "finished once, and unseen after the session comes back")
			finished := publishStored(t, owner, s.agent, "finished both times")
			serve := func(first uint64) {
				t.Helper()
				start, err := ending.Ensure(ctx, session, s.filters, s.unseen)
				if err != nil {
					t.Fatalf("ensure: %v", err)
				}
				pull := pullSession(t, ending, session)
				defer pull.Stop()
				for seq := s.unseen; seq <= finished; seq++ {
					msg := requireNext(t, pull, seq, fmt.Sprintf("a message from the start %d on", start.StartSeq))
					if seq < first {
						continue
					}
					if err := msg.Ack(); err != nil {
						t.Fatalf("ack %d: %v", seq, err)
					}
				}
			}
			serve(s.unseen)
			waitForOwedAndNoRequest(t, owner, ending, session, 0)
			if gone, err := ending.Delete(ctx, session, nil); err != nil || !gone.Deleted || gone.Floor != finished {
				t.Fatalf("the deregistration = %+v, %v; want the consumer deleted at the floor %d", gone, err, finished)
			}

			serve(s.unseen + 1)
			waitForOwedAndNoRequest(t, owner, ending, session, 1)
			ending.SetCreateFault(failCall)
			requireCut(t, startRestart(ctx, ending, s))
			ending.Close()

			if asks {
				s.resume = finished + 1
			}
			requireNextListenerDelivers(t, owner, uri, s, registerCutSession)
		})
	}
}

func storeResumeRecord(t *testing.T, owner *Client, consumers *SessionConsumers, sessionID string, floor uint64) {
	t.Helper()
	record, err := json.Marshal(SessionResumeRecord{Floor: floor, StreamID: streamStateOf(t, consumers).id})
	if err != nil {
		t.Fatalf("marshal the resume record of %s: %v", sessionID, err)
	}
	publishStored(t, owner, SessionResumeSubject(sessionID), string(record))
}

func TestOnlyAResumeRecordStoredAfterAStartInMemoryLowersIt(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_memory"
	for _, tc := range []struct {
		name              string
		newer, deregister bool
	}{
		{"a newer record and a create", true, false},
		{"a newer record and a deregistration that finds no consumer", true, true},
		{"an older record and a create", false, false},
		{"an older record and a deregistration that finds no consumer", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, consumers := restartClients(t, []string{uri}, []string{uri})
			ctx := testwait.Context(t)
			publishStored(t, owner, contracts.LegacyAgentSubject(session+"_other"), "another session's, so that no floor is 0")
			s := leaveUnseenMessage(t, owner, consumers, session, true)
			below := s.unseen - 1
			if !tc.newer {
				storeResumeRecord(t, owner, consumers, session, below-1)
			}
			consumers.SetCreateFault(failCall)
			requireCut(t, startRestart(ctx, consumers, s))
			consumers.SetCreateFault(nil)
			want := s.unseen
			if tc.newer {
				storeResumeRecord(t, owner, consumers, session, below-1)
				want = below
			}

			if tc.deregister {
				gone, err := consumers.Delete(ctx, session, nil)
				if err != nil || gone.Deleted || gone.Floor != want-1 {
					t.Fatalf("the deregistration that finds no consumer = %+v, %v; want the floor %d", gone, err, want-1)
				}
				stored, err := owner.LastStoredMessage(ctx, SessionResumeSubject(session))
				if err != nil {
					t.Fatalf("read the resume record back: %v", err)
				}
				var record SessionResumeRecord
				if err := json.Unmarshal(stored.Data, &record); err != nil || record.Floor != want-1 {
					t.Fatalf("the resume record is %s (%v), want the floor %d stored", stored.Data, err, want-1)
				}
				return
			}
			start, err := consumers.Ensure(ctx, session, s.filters, s.resume)
			if err != nil || !start.Created || start.StartSeq != want {
				t.Fatalf("the create from the start in memory = %+v, %v; want a start at %d", start, err, want)
			}
			requireNext(t, pullSession(t, consumers, session), want, "the lowest message that the session is still owed")
		})
	}
}

func TestARestartDeletesAndCreatesAndStoresNoMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_calls"
	uri := testnats.URL(t)
	owner, consumers := restartClients(t, []string{uri}, []string{uri})
	s := leaveUnseenMessage(t, owner, consumers, session, true)
	calls, err := owner.Conn.SubscribeSync("$JS.API.CONSUMER.>")
	if err != nil {
		t.Fatalf("subscribe the consumer calls: %v", err)
	}
	flush := func() {
		t.Helper()
		if err := owner.Conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the subscription of the consumer calls: %v", err)
		}
	}
	flush()
	lastSeq := lastSeqOf(t, consumers)
	if err := testwait.Receive(t, "the restart's end", startRestart(testwait.Context(t), consumers, s)); err != nil {
		t.Fatalf("the restart: %v", err)
	}
	if got := lastSeqOf(t, consumers); got != lastSeq {
		t.Errorf("the stream's last sequence after the restart is %d, want %d still", got, lastSeq)
	}
	flush()
	var changes []string
	for msg, err := calls.NextMsg(0); err == nil; msg, err = calls.NextMsg(0) {
		if call := strings.Split(msg.Subject, ".")[3]; call != "INFO" {
			changes = append(changes, call)
		}
	}
	if want := []string{"DELETE", "CREATE"}; !slices.Equal(changes, want) {
		t.Errorf("the restart sent %v, want %v", changes, want)
	}
}

func changeConsumerLeader(t *testing.T, owner *Client, consumer string) *natsgo.ConsumerInfo {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := owner.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	reads := testnats.NewReadLimit()
	awaitLeader := func(what, not string) *natsgo.ConsumerInfo {
		t.Helper()
		var led *natsgo.ConsumerInfo
		waitUntil(t, what, func() (bool, string) {
			info, err := testnats.ReadAgain(ctx, reads, func(ctx context.Context) (*natsgo.ConsumerInfo, error) {
				return js.ConsumerInfo(Stream, consumer, natsgo.Context(ctx))
			})
			if err != nil || info.Cluster == nil {
				return false, fmt.Sprintf("info %+v, %v", info, err)
			}
			led = info
			return info.Cluster.Leader != "" && info.Cluster.Leader != not, fmt.Sprintf("led by %q", info.Cluster.Leader)
		})
		return led
	}
	was := awaitLeader("the consumer to have a leader", "").Cluster.Leader
	if _, err := owner.Conn.RequestWithContext(ctx, "$JS.API.CONSUMER.LEADER.STEPDOWN."+Stream+"."+consumer, nil); err != nil {
		t.Fatalf("ask the consumer's leader to step down: %v", err)
	}
	return awaitLeader("another member to lead the consumer", was)
}

func TestRepliesAroundARestartsCallsLoseNoMessageAfterAChangeOfLeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	for _, tc := range []struct{ name, session, reply string }{
		{"progresses", "ses_stray_progress", "+WPI"},
		{"naks with a delay", "ses_stray_nak", `-NAK {"delay": 3600000000000}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := restartClients(t, cluster.URLs(), cluster.URLs(), WithReplicas(3))
			ctx := testwait.Context(t)
			agent := contracts.LegacyAgentSubject(tc.session)
			filters := []string{agent}
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.Ensure(ctx, tc.session, filters, 0)
				return err
			}); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			lower, higher := publishStored(t, owner, agent, "lower"), publishStored(t, owner, agent, "higher")
			pull := pullOnACluster(t, consumers, tc.session)
			requireNext(t, pull, lower, "the message the session never sees")
			held := requireNext(t, pull, higher, "the message another listener still answers for")
			pull.Stop()
			waitForOwedAndNoRequest(t, owner, consumers, tc.session, 2)

			reply := func() error {
				return errors.Join(
					owner.Conn.Publish(held.SessionAcker.(sessionAck).msg.Reply, []byte(tc.reply)),
					owner.Conn.FlushWithContext(ctx))
			}
			if err := reply(); err != nil {
				t.Fatalf("reply before the restart: %v", err)
			}
			restarting, end := context.WithCancel(ctx)
			defer end()
			replied := make(chan error, 1)
			go func() {
				var err error
				for err == nil && restarting.Err() == nil {
					err = reply()
				}
				replied <- errors.Join(err, reply())
			}()
			restartOnACluster(t, consumers, tc.session, filters)
			end()
			if err := testwait.Receive(t, "the last reply after the restart", replied); err != nil {
				t.Fatalf("the replies during and after the restart: %v", err)
			}
			changeConsumerLeader(t, owner, fixedName(t, tc.session))

			later := publishStored(t, owner, agent, "later")
			again := pullOnACluster(t, consumers, tc.session)
			for _, seq := range []uint64{lower, higher, later} {
				requireNext(t, again, seq, "the session gets each message that it has not finished")
			}
		})
	}
}

func TestARestartAfterAChangeOfLeaderStartsAtItsConsumersOwnStart(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	owner, consumers := restartClients(t, cluster.URLs(), cluster.URLs(), WithReplicas(3))
	ctx := testwait.Context(t)
	const session, topic = "ses_restart_leader", "notifications.github.o.r.push"
	filters := []string{contracts.LegacyAgentSubject(session), topic}
	var before uint64
	for i := range 3 {
		before = publishStored(t, owner, topic, fmt.Sprintf("before the session's start %d", i))
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, filters, before+1)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	unseen := publishStored(t, owner, topic, "unseen")
	pull := pullOnACluster(t, consumers, session)
	requireNext(t, pull, unseen, "the message the relay holds back from the session")
	pull.Stop()
	waitForOwedAndNoRequest(t, owner, consumers, session, 1)

	if floor := changeConsumerLeader(t, owner, fixedName(t, session)).AckFloor.Stream; floor != 0 {
		t.Fatalf("control: the new leader reports the ack floor %d, want 0, as a leader does that does not hold the start of a consumer that never had an ack", floor)
	}
	waitForOwedAndNoRequest(t, owner, consumers, session, 1)

	if start := restartOnACluster(t, consumers, session, filters); start.StartSeq != unseen {
		t.Fatalf("the restart = %+v; want a start at %d", start, unseen)
	}
	requireNext(t, pullOnACluster(t, consumers, session), unseen, "the session's first message; a start from the server's own floor delivers the ones stored before the session's start")
}

func TestARestartWhoseConsumerWasRemovedSinceItsReadLosesNoMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_removed"
	uri := testnats.URL(t)
	name := fixedName(t, session)
	remove := func() {}
	deletes := testnats.StartPublishRewriteRelayOn(t, uri, consumerAPI("DELETE", name), func(data []byte) ([]byte, error) {
		remove()
		return data, nil
	})
	owner, consumers := restartClients(t, []string{uri}, []string{deletes.URL()})
	s := leaveUnseenMessage(t, owner, consumers, session, true)

	removed := make(chan error, 1)
	remove = sync.OnceFunc(func() { removed <- owner.JS().DeleteConsumer(Stream, name) })
	start, err := consumers.RestartAtFloor(testwait.Context(t), session, s.filters)
	if err != nil || start.StartSeq != s.unseen {
		t.Fatalf("the restart whose consumer was removed = %+v, %v; want a start at %d", start, err, s.unseen)
	}
	if err := testwait.Receive(t, "the consumer's removal", removed); err != nil {
		t.Fatalf("remove the consumer as the server does: %v", err)
	}
	requireNext(t, pullSession(t, consumers, session), s.unseen, "the message the session still has not seen")
}

const judgedAtOnce = -time.Nanosecond

func TestARestartOnePastTheStreamsEndStartsAtTheStreamsFirstSequence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		deleteFails  bool
		createFails  bool
		nextListener bool
	}{
		{name: "an old pull request alone"},
		{name: "its delete is refused and the same process restarts it again", deleteFails: true},
		{name: "its create fails and the same process restarts it again", createFails: true},
		{name: "its create fails and the next listener creates it", createFails: true, nextListener: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, consumers := restartClients(t, []string{uri}, []string{uri})
			consumers.pullExpires, consumers.pastEndWait = pastTheDeadline(t), judgedAtOnce
			ctx := testwait.Context(t)
			const session = "ses_restart_one_past_end"
			agent := contracts.LegacyAgentSubject(session)
			filters := []string{agent}
			unseen := publishStored(t, owner, agent, "stored below the old start")
			lastSeq := createAsAnEarlierBuild(t, consumers, session, filters, 2)
			first := streamStateOf(t, consumers).firstSeq
			pull := pullSession(t, consumers, session)
			waitUntil(t, "the server to hold the session's pull request", func() (bool, string) {
				info := consumerInfo(t, consumers, session)
				return info.NumWaiting > 0, fmt.Sprintf("%d requests waiting", info.NumWaiting)
			})

			if tc.deleteFails || tc.createFails {
				if tc.deleteFails {
					consumers.SetDeleteSendFault(failCall)
				} else {
					consumers.SetCreateFault(failCall)
				}
				if start, err := consumers.RestartAtFloorDroppingRequests(ctx, session, filters); !errors.Is(err, errCut) {
					t.Fatalf("the restart whose call failed = %+v, %v; want %v", start, err, errCut)
				}
				consumers.SetDeleteSendFault(nil)
				consumers.SetCreateFault(nil)
			}
			var start SessionConsumerStart
			var err error
			if tc.nextListener {
				consumers = restartingListener(t, []string{uri})
				consumers.pastEndWait = judgedAtOnce
				start, err = consumers.Ensure(ctx, session, filters, lastSeq+2)
			} else {
				start, err = consumers.RestartAtFloorDroppingRequests(ctx, session, filters)
			}
			pull.Stop()
			if err != nil || !start.Created || start.StartSeq != first {
				t.Fatalf("the restart of a consumer whose next sequence was %d, the stream's last being %d = %+v, %v; want it created at the stream's first sequence %d", lastSeq+2, lastSeq, start, err, first)
			}
			if got := lastSeqOf(t, consumers); got != lastSeq {
				t.Errorf("the stream's last sequence after the restart is %d, want %d still: a stored record moves the end for every session", got, lastSeq)
			}
			requireNext(t, pullSession(t, consumers, session), unseen, "a message stored below the old start, which the session never saw")
		})
	}
}

func TestARestartPastTheStreamsEndHidesNoOtherSessionsPosition(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, consumers := restartClients(t, []string{uri}, []string{uri})
	consumers.pastEndWait = judgedAtOnce
	ctx := testwait.Context(t)
	sessions := []string{"ses_restart_past_end_first", "ses_restart_past_end_second"}
	unseen := map[string]uint64{}
	for _, session := range sessions {
		unseen[session] = publishStored(t, owner, contracts.LegacyAgentSubject(session), "stored below the old start")
	}
	lastSeq := lastSeqOf(t, consumers)
	for _, session := range sessions {
		createAsAnEarlierBuild(t, consumers, session, []string{contracts.LegacyAgentSubject(session)}, 2)
	}
	for _, session := range sessions {
		start, err := consumers.RestartAtFloor(ctx, session, []string{contracts.LegacyAgentSubject(session)})
		if err != nil || !start.Clamped {
			t.Fatalf("the restart of %s, one past the stream's end = %+v, %v; want it clamped to the stream's first sequence", session, start, err)
		}
		requireNext(t, pullSession(t, consumers, session), unseen[session], "a message stored below the old start, which the session never saw")
	}
	if got := lastSeqOf(t, consumers); got != lastSeq {
		t.Errorf("the stream's last sequence after both restarts is %d, want %d still: a stored record moves the end for every session", got, lastSeq)
	}
}

func requireNoConsumer(t *testing.T, consumers *SessionConsumers, sessionID string) {
	t.Helper()
	if info, err := consumers.Info(testwait.Context(t), sessionID); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer of %s: %+v, %v; want none", sessionID, info, err)
	}
}

func TestAStoppedRestartEndsAtItsOwnTimeLimit(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_time_limit"
	uri := testnats.URL(t)
	link := testnats.StartReplyHold(t, uri)
	owner, stopping := restartClients(t, []string{uri}, []string{link.URL()})
	s := leaveUnseenMessage(t, owner, stopping, session, true)
	const limit = 24 * time.Hour
	held := heldClock(stopping)
	limited, cancel := held.WithTimeout(testwait.Context(t), limit)
	defer cancel()
	relay, stop := context.WithCancel(shownLimit{limited, held.Now().Add(limit)})
	defer stop()
	answer := link.Hold(consumerAPI("CREATE", fixedName(t, session)))
	ended := startRestart(relay, stopping, s)
	testwait.Receive(t, "the server's answer to the restart's create", answer.Withheld())
	stop()
	held.Advance(limit)
	if err := testwait.Receive(t, "the end of the stopped restart", ended); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the restart whose create got no answer ended with %v, want the end of its own time limit", err)
	}
}

func TestAStartPastTheEndAfterTheSaveIsJudgedAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_loss"
	uri := testnats.URL(t)
	owner, consumers := restartClients(t, []string{uri}, []string{uri})
	s := leaveUnseenMessage(t, owner, consumers, session, true)
	first := streamStateOf(t, consumers).firstSeq
	consumers.pastEndWait = judgedAtOnce
	consumers.SetDeleteAnswerFault(func(string) error {
		consumers.streamMu.Lock()
		defer consumers.streamMu.Unlock()
		consumers.trailUntil, consumers.trailBy = heldClock(consumers).Now().Add(time.Hour), s.unseen+1
		return nil
	})
	start, err := consumers.RestartAtFloor(testwait.Context(t), session, s.filters)
	if err != nil || !start.Clamped || start.StartSeq != first {
		t.Fatalf("the restart whose stream lost its end after the save = %+v, %v; want a start at the first message %d", start, err, first)
	}
}

func leaveEndedListenersStart(t *testing.T, owner *Client, sessionID, listener string, start uint64, state sessionStreamState) {
	t.Helper()
	kv, err := owner.JS().KeyValue(ConsumerRepairsBucket)
	if err != nil {
		t.Fatalf("open the store of saved starts: %v", err)
	}
	key := "restart." + base64.RawURLEncoding.EncodeToString([]byte(sessionID)) + "." + listener
	if _, err := kv.PutString(key, fmt.Sprintf(`{"start":%d,"stream_id":%q,"last_seq":%d}`, start, state.id, state.lastSeq)); err != nil {
		t.Fatalf("store the start of %s: %v", listener, err)
	}
}

func restartClientsWithAStore(t *testing.T, uri string) (*Client, *SessionConsumers) {
	t.Helper()
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	if _, err := owner.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: ConsumerRepairsBucket, TTL: 72 * time.Hour}); err != nil {
		t.Fatalf("make the store of saved starts: %v", err)
	}
	return owner, restartingListener(t, []string{uri})
}

func TestARestartAfterADeregistrationCreatesNothing(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_deleted"
	owner, consumers := restartClientsWithAStore(t, testnats.URL(t))
	s := leaveUnseenMessage(t, owner, consumers, session, true)
	leaveEndedListenersStart(t, owner, session, "ended", s.unseen, streamStateOf(t, consumers))
	if gone, err := consumers.Delete(testwait.Context(t), session, nil); err != nil || !gone.Deleted {
		t.Fatalf("the deregistration = %+v, %v; want the consumer deleted", gone, err)
	}
	if start, err := consumers.RestartAtFloor(testwait.Context(t), session, s.filters); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the restart after the deregistration = %+v, %v; want ErrSessionConsumerNotFound", start, err)
	}
	requireNoConsumer(t, consumers, session)
}

func TestADeregistrationAfterACutRestartKeepsTheUnseenMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_dropped"
	for _, lower := range []bool{false, true} {
		t.Run(fmt.Sprintf("an ended listener saved a lower start: %t", lower), func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, ending := restartClientsWithAStore(t, uri)
			ctx := testwait.Context(t)
			s := leaveUnseenMessage(t, owner, ending, session, true)
			want := s.unseen
			if lower {
				want--
				leaveEndedListenersStart(t, owner, session, "ended", want, streamStateOf(t, ending))
			}
			ending.SetCreateFault(failCall)
			requireCut(t, startRestart(ctx, ending, s))
			if gone, err := ending.Delete(ctx, session, nil); err != nil || gone.Deleted || gone.Floor != s.unseen-1 {
				t.Fatalf("the deregistration that finds no consumer = %+v, %v; want the floor %d", gone, err, s.unseen-1)
			}
			ending.Close()
			following := restartingListener(t, []string{uri})
			if err := registerCutSession(ctx, following, s); err != nil {
				t.Fatalf("the next listener's registration: %v", err)
			}
			if got := consumerInfo(t, following, session).Config.OptStartSeq; got != want {
				t.Fatalf("the next listener's consumer starts at %d, want %d", got, want)
			}
			requireNext(t, pullSession(t, following, session), want, "the lowest message that the session is still owed")
		})
	}
}

func TestAResumeRecordOfADeleteThatReadTheConsumerIsReadAsAnyOther(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_record"
	uri := testnats.URL(t)
	owner, consumers := restartClients(t, []string{uri}, []string{uri})
	s := newCutSession(session)
	for i := range 6 {
		publishStored(t, owner, s.topic, fmt.Sprintf("message %d", i+1))
	}
	publishStored(t, owner, SessionResumeSubject(session), fmt.Sprintf(`{"floor":3,"stream_id":%q,"consumer_read":true}`, streamStateOf(t, consumers).id))
	s.resume = 6
	if err := registerCutSession(testwait.Context(t), consumers, s); err != nil {
		t.Fatalf("the registration: %v", err)
	}
	if got := consumerInfo(t, consumers, session).Config.OptStartSeq; got != 4 {
		t.Fatalf("the consumer starts at %d, want 4, after the record's floor", got)
	}
}
