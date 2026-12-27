package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func restartClients(t *testing.T, ownerURLs, consumerURLs []string, ownerOptions, consumerOptions []ConnectOption) (*Client, *SessionConsumers) {
	t.Helper()
	owner, err := ConnectOwningStream(ownerURLs, answered(t, ownerOptions...)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	return owner, restartingListener(t, consumerURLs, consumerOptions...)
}

func restartingListener(t *testing.T, urls []string, options ...ConnectOption) *SessionConsumers {
	t.Helper()
	consumers, err := ConnectSessionConsumers(urls, 0, nil, answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect a listener's session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return consumers
}

func waitForOwedAndNoRequest(t *testing.T, consumers *SessionConsumers, sessionID string, owed int) *jetstream.ConsumerInfo {
	t.Helper()
	var info *jetstream.ConsumerInfo
	waitUntil(t, "the server to hold the stopped pull's messages and none of its requests", func() (bool, string) {
		info = consumerInfo(t, consumers, sessionID)
		return info.NumAckPending == owed && info.NumWaiting == 0,
			fmt.Sprintf("%d messages awaiting an ack, %d requests waiting", info.NumAckPending, info.NumWaiting)
	})
	return info
}

func leaveARequestWaiting(t *testing.T, conn *natsgo.Conn, consumers *SessionConsumers, sessionID string) {
	t.Helper()
	inbox := conn.NewInbox()
	sub, err := conn.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("subscribe the waiting request's inbox: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.PublishRequest(consumerAPI("MSG.NEXT", fixedName(t, sessionID)), inbox, []byte(`{"batch":1000}`)); err != nil {
		t.Fatalf("send the pull request that waits: %v", err)
	}
	waitUntil(t, "the server to hold the request", func() (bool, string) {
		waiting := consumerInfo(t, consumers, sessionID).NumWaiting
		return waiting > 0, fmt.Sprintf("%d requests waiting", waiting)
	})
}

func recordMovingCalls(t *testing.T, conn *natsgo.Conn, consumer string) func() []string {
	t.Helper()
	sub, err := conn.SubscribeSync("$JS.API.>")
	if err != nil {
		t.Fatalf("subscribe the calls of the JetStream API: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	flush := func() {
		t.Helper()
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the subscription of the API's calls: %v", err)
		}
	}
	flush()
	return func() []string {
		t.Helper()
		flush()
		var calls []string
		for {
			msg, err := sub.NextMsg(0)
			if errors.Is(err, natsgo.ErrTimeout) {
				return calls
			}
			if err != nil {
				t.Fatalf("read the recorded calls: %v", err)
			}
			tokens := strings.Split(msg.Subject, ".")
			if !slices.Contains(tokens, Stream) || tokens[2] == "CONSUMER" && consumer != "" && !slices.Contains(tokens, consumer) {
				continue
			}
			switch call := strings.Join(tokens[2:4], "."); call {
			case "CONSUMER.INFO", "CONSUMER.LIST", "CONSUMER.NAMES", "CONSUMER.MSG", "STREAM.INFO", "STREAM.MSG":
			default:
				calls = append(calls, call)
			}
		}
	}
}

func TestARestartCutAroundTheCallThatMovesItsConsumerSkipsNoMessage(t *testing.T) {
	t.Parallel()
	const session, topic = "ses_restart_cut", "notifications.github.o.r.push"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent, topic}
	for _, cut := range []struct {
		name string
		end  func(stop context.CancelFunc, link *testnats.ReplyHold)
	}{
		{"the process ends once the server applied the call", func(_ context.CancelFunc, link *testnats.ReplyHold) { link.Cut() }},
		{"an ordinary stop just after the call's answer", nil},
		{"an ordinary stop once the server applied the call and before its answer", func(stop context.CancelFunc, _ *testnats.ReplyHold) { stop() }},
	} {
		for _, finishedNothing := range []bool{false, true} {
			name := cut.name
			if finishedNothing {
				name += ", and the session has no resume point"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				uri := testnats.URL(t)
				resets := testnats.StartReplyHold(t, uri)
				deletes := testnats.StartReplyHold(t, resets.URL())
				owner, ending := restartClients(t, []string{uri}, []string{deletes.URL()}, nil, nil)
				ctx := testwait.Context(t)
				if _, err := ending.Ensure(ctx, session, filters, 0); err != nil {
					t.Fatalf("ensure: %v", err)
				}
				pull := pullSession(t, ending, session)
				var resume uint64
				finish := func(body string) {
					if finishedNothing {
						return
					}
					t.Helper()
					seq := publishStored(t, owner, agent, body)
					if err := requireNext(t, pull, seq, "a message the session finishes").Ack(); err != nil {
						t.Fatalf("ack %d: %v", seq, err)
					}
					resume = seq + 1
				}
				finish("finished before the unseen message")
				unseen := publishStored(t, owner, topic, "unseen")
				requireNext(t, pull, unseen, "the message the relay holds back from the session")
				finish("finished after the unseen message")
				pull.Stop()
				waitForOwedAndNoRequest(t, ending, session, 1)

				relay, stop := context.WithCancel(ctx)
				defer stop()
				if cut.end == nil {
					ending.SetDeleteAnswerFault(func(string) error {
						stop()
						return nil
					})
					_, err := ending.RestartAtFloor(relay, session, filters)
					t.Logf("the restart stopped at its first moving call's answer ended with %v", err)
					stop()
				} else {
					physical := fixedName(t, session)
					reset, deleted := resets.Hold(consumerAPI("RESET", physical)), deletes.Hold(consumerAPI("DELETE", physical))
					ended := make(chan error, 1)
					go func() {
						_, err := ending.RestartAtFloor(relay, session, filters)
						ended <- err
					}()
					select {
					case <-reset.Withheld():
					case <-deleted.Withheld():
					case <-ctx.Done():
						t.Fatalf("the server answered no call of the restart that moves the consumer: %v", ctx.Err())
					}
					cut.end(stop, deletes)
					if err := testwait.Receive(t, "the cut restart's end", ended); err == nil {
						t.Fatal("the restart was not cut")
					}
				}
				ending.Close()

				following := restartingListener(t, []string{uri})
				later := publishStored(t, owner, agent, "later")
				if _, err := following.Ensure(ctx, session, filters, resume); err != nil {
					t.Fatalf("the next listener's registration for the start %d: %v", resume, err)
				}
				start, err := following.RestartAtFloor(ctx, session, filters)
				if err != nil {
					t.Fatalf("the next listener's relay start: %v", err)
				}
				if msg := next(t, pullSession(t, following, session)); msg.StreamSeq != unseen {
					t.Fatalf("the next listener's consumer, at %d, first delivered %d (the later message is %d); want %d, which the session never saw", start.StartSeq, msg.StreamSeq, later, unseen)
				}
			})
		}
	}
}

func TestARestartMovesItsConsumerByOneResetAlone(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session, dropped = "ses_reset_alone", "notifications.github.o.r.push"
	agent := contracts.LegacyAgentSubject(session)
	narrowed := map[string]uint64{}
	consumers.SetNarrowed(func(_ string, passedOver map[string]uint64, _ bool) { maps.Copy(narrowed, passedOver) })
	if _, err := consumers.Ensure(ctx, session, []string{agent, dropped}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	expired := publishStored(t, owner, contracts.LegacyAgentSubject("ses_reset_alone_other"), "another session's, gone before the restart")
	passed := publishStored(t, owner, dropped, "on a topic the session no longer follows")
	unseen := []uint64{publishStored(t, owner, agent, "first unseen"), publishStored(t, owner, agent, "second unseen")}
	pull := pullSession(t, consumers, session)
	for _, seq := range append([]uint64{passed}, unseen...) {
		requireNext(t, pull, seq, "a message that awaits an ack")
	}
	pull.Stop()
	prior := waitForOwedAndNoRequest(t, consumers, session, 3)
	if err := owner.JS().DeleteMsg(Stream, expired); err != nil {
		t.Fatalf("delete the stream's first message: %v", err)
	}
	consumers.ackWait += time.Minute

	calls := recordMovingCalls(t, owner.Conn, fixedName(t, session))
	start, err := consumers.RestartAtFloor(ctx, session, []string{agent})
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if got, want := calls(), []string{"CONSUMER.CREATE", "CONSUMER.RESET"}; !slices.Equal(got, want) {
		t.Fatalf("the restart that narrows the filter sent %v, want %v: the update of the filter and the settings, then one RESET", got, want)
	}
	want := SessionConsumerStart{Name: fixedName(t, session), CreatedAt: prior.Created, StartSeq: expired, Gap: true, StreamID: streamIDOf(t, consumers), AckFloor: expired - 1, LastSeq: unseen[1], Redeliver: true}.withPrior(prior)
	if start != want {
		t.Fatalf("the restart = %+v, want %+v", start, want)
	}
	if last := lastSeqRead(t, owner); last != unseen[1] {
		t.Errorf("after the restart the stream's last sequence is %d, want %d: the restart stores no message", last, unseen[1])
	}
	after := consumerInfo(t, consumers, session)
	if !after.Created.Equal(prior.Created) {
		t.Errorf("after the restart the consumer was created at %v, want %v still", after.Created, prior.Created)
	}
	_, filters, err := sessionConsumerTarget(session, []string{agent})
	if err != nil {
		t.Fatalf("name the session's filters: %v", err)
	}
	if !slices.Equal(after.Config.FilterSubjects, filters) || after.Config.AckWait != consumers.ackWait {
		t.Errorf("after the restart the consumer filters on %q and waits %v for an ack; want %q and %v", after.Config.FilterSubjects, after.Config.AckWait, filters, consumers.ackWait)
	}
	if want := map[string]uint64{dropped: 1}; !maps.Equal(narrowed, want) {
		t.Errorf("the restart reported %v passed over, want %v: the message that awaited an ack counts", narrowed, want)
	}
	later := publishStored(t, owner, agent, "later")
	pull = pullSession(t, consumers, session)
	for _, seq := range append(unseen, later) {
		requireNext(t, pull, seq, "each unacknowledged message in store order, then the one stored after the restart")
	}
	pull.Stop()
	waitForOwedAndNoRequest(t, consumers, session, 3)

	calls()
	if start, err = consumers.RestartAtFloor(ctx, session, []string{agent}); err != nil || start.Created || start.StartSeq != expired {
		t.Fatalf("the second restart = %+v, %v; want the consumer reset to %d", start, err, expired)
	}
	if got, want := calls(), []string{"CONSUMER.RESET"}; !slices.Equal(got, want) {
		t.Errorf("the restart that changes no setting sent %v, want %v", got, want)
	}
}

func TestARestartAfterAChangeOfLeaderStartsAtItsConsumersOwnStart(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	owner, consumers := restartClients(t, cluster.URLs(), cluster.URLs(), []ConnectOption{WithReplicas(3)}, nil)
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
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, unseen, "the message the relay holds back from the session")
	pull.Stop()
	was := waitForOwedAndNoRequest(t, consumers, session, 1)
	if was.Cluster == nil || was.Cluster.Leader == "" {
		t.Fatalf("the consumer reports the cluster %+v, want one with a leader", was.Cluster)
	}

	name := fixedName(t, session)
	if _, err := owner.Conn.RequestWithContext(ctx, "$JS.API.CONSUMER.LEADER.STEPDOWN."+Stream+"."+name, nil); err != nil {
		t.Fatalf("ask the consumer's leader to step down: %v", err)
	}
	js, err := owner.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	reads := testnats.NewReadLimit()
	waitUntil(t, "another member to lead the consumer and report its owed message", func() (bool, string) {
		info, err := testnats.ReadAgain(ctx, reads, func(ctx context.Context) (*natsgo.ConsumerInfo, error) {
			return js.ConsumerInfo(Stream, name, natsgo.Context(ctx))
		})
		if err != nil || info.Cluster == nil {
			return false, fmt.Sprintf("info %+v, %v", info, err)
		}
		return info.Cluster.Leader != "" && info.Cluster.Leader != was.Cluster.Leader && info.NumAckPending == 1 && info.NumWaiting == 0,
			fmt.Sprintf("led by %q, %d messages awaiting an ack, %d requests waiting", info.Cluster.Leader, info.NumAckPending, info.NumWaiting)
	})
	if floor := consumerInfo(t, consumers, session).AckFloor.Stream; floor != 0 {
		t.Fatalf("the new leader reports the ack floor %d, want 0: the case needs a leader that does not hold the start of a consumer that never had an ack", floor)
	}

	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || start.StartSeq != unseen {
		t.Fatalf("the restart = %+v, %v; want a start at %d", start, err, unseen)
	}
	requireNext(t, pullSession(t, consumers, session), unseen, "the session's first message; a start from the server's own floor delivers the ones stored before the session's start")
}

func TestARestartThatMayNotResetSendsItsUsualCalls(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_unreset"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent}
	recreates := []string{"CONSUMER.DELETE", "CONSUMER.CREATE"}
	for _, tc := range []struct {
		name          string
		announced     string
		owes, waits   bool
		dropsRequests bool
		calls         []string
	}{
		{name: "nothing awaits an ack"},
		{name: "a request waits", owes: true, waits: true, calls: recreates},
		{name: "a request waits after a lost connection", owes: true, waits: true, dropsRequests: true, calls: recreates},
		{name: "a request waits after a lost connection and nothing awaits an ack", waits: true, dropsRequests: true, calls: recreates},
		{name: "the server reports a release before 2.14.0", announced: "2.13.0", owes: true, calls: recreates},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri := ""
			if tc.announced == "" {
				uri = testnats.URL(t)
			} else {
				_, uri = testnats.StartAnnouncing(t, tc.announced)
			}
			owner, consumers := restartClients(t, []string{uri}, []string{uri}, nil, nil)
			ctx := testwait.Context(t)
			if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			first := publishStored(t, owner, agent, "first")
			pull := pullSession(t, consumers, session)
			msg := requireNext(t, pull, first, "the session's first message")
			owed := 1
			if !tc.owes {
				if err := msg.Ack(); err != nil {
					t.Fatalf("ack %d: %v", first, err)
				}
				waitForAckFloor(t, consumers, session, first)
				owed = 0
			}
			pull.Stop()
			waitForOwedAndNoRequest(t, consumers, session, owed)
			if tc.waits {
				leaveARequestWaiting(t, owner.Conn, consumers, session)
			}

			restart := consumers.RestartAtFloor
			if tc.dropsRequests {
				restart = consumers.RestartAtFloorDroppingRequests
			}
			calls := recordMovingCalls(t, owner.Conn, fixedName(t, session))
			start, err := restart(ctx, session, filters)
			if err != nil || start.Created != (tc.calls != nil) {
				t.Fatalf("the restart = %+v, %v; want the consumer created again: %t", start, err, tc.calls != nil)
			}
			if got := calls(); !slices.Equal(got, tc.calls) {
				t.Errorf("the restart sent %v, want %v", got, tc.calls)
			}
			later := publishStored(t, owner, agent, "later")
			again := pullSession(t, consumers, session)
			if tc.owes {
				requireNext(t, again, first, "the message that awaited an ack")
			}
			requireNext(t, again, later, "the message stored after the restart")
		})
	}
}

func TestAFreshRestartCreatesItsNextNameAndDeletesItsLast(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := freshSessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_restart_fresh"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent}
	first, err := consumers.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	unseen := publishStored(t, owner, agent, "unseen")
	pull := pullSessionNamed(t, consumers, session, first.Name)
	requireNext(t, pull, unseen, "the message the relay holds back from the session")
	pull.Stop()
	waitForOwedAndNoRequest(t, consumers, session, 1)

	calls := recordMovingCalls(t, owner.Conn, "")
	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || start.Name == first.Name {
		t.Fatalf("the restart = %+v, %v; want a consumer of another name than %s", start, err, first.Name)
	}
	if got, want := calls(), []string{"CONSUMER.CREATE", "CONSUMER.DELETE"}; !slices.Equal(got, want) {
		t.Errorf("the restart sent %v, want %v", got, want)
	}
	requireNext(t, pullSessionNamed(t, consumers, session, start.Name), unseen, "the message that awaited an ack")
}

func answerInfoPastTheEnd(t *testing.T, owner *Client, infos *testnats.UnansweredRelay, lastSeq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	reply, err := owner.Conn.RequestWithContext(ctx, infos.Subject(), nil)
	if err != nil {
		t.Fatalf("read the consumer's info: %v", err)
	}
	var answer map[string]any
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		t.Fatalf("decode the consumer's info: %v", err)
	}
	answer["ack_floor"] = map[string]any{"consumer_seq": 1, "stream_seq": lastSeq + 2}
	answer["delivered"] = map[string]any{"consumer_seq": 2, "stream_seq": lastSeq + 3}
	answer["num_ack_pending"] = 1
	data, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode the consumer's info: %v", err)
	}
	const subject = "test.consumer.info"
	sub, err := owner.Conn.Subscribe(subject, func(msg *natsgo.Msg) { _ = msg.Respond(data) })
	if err != nil {
		t.Fatalf("subscribe the info requests: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := owner.Conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the subscription of the info requests: %v", err)
	}
	infos.Misdirect(0, 1, subject)
}

func TestARestartPastTheStreamsEndCreatesItsConsumerAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_past_end"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent}
	for _, owes := range []bool{false, true} {
		name := "and nothing awaits an ack"
		if owes {
			name = "and a message awaits an ack, as a replicated consumer's info reads after its stream lost messages"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			infos := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("INFO", fixedName(t, session)))
			owner, consumers := restartClients(t, []string{uri}, []string{infos.URL()}, nil, nil)
			ctx := testwait.Context(t)
			unseen := publishStored(t, owner, agent, "stored below the old position")
			if owes {
				if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
					t.Fatalf("ensure: %v", err)
				}
				answerInfoPastTheEnd(t, owner, infos, unseen)
			} else {
				createAsAnEarlierBuild(t, consumers, session, filters, 2)
			}

			calls := recordMovingCalls(t, owner.Conn, fixedName(t, session))
			start, err := consumers.RestartAtFloor(ctx, session, filters)
			if err != nil || !start.Created || !start.Clamped || start.StartSeq != unseen {
				t.Fatalf("the restart = %+v, %v; want the consumer created at the stream's first sequence %d", start, err, unseen)
			}
			if got, want := calls(), []string{"CONSUMER.DELETE", "CONSUMER.CREATE"}; !slices.Equal(got, want) {
				t.Errorf("the restart sent %v, want %v", got, want)
			}
			requireNext(t, pullSession(t, consumers, session), unseen, "the message stored below the old position, which the session never saw")
		})
	}
}

func TestARestartWhoseResetsAnswerIsLostDeletesNothing(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	hold := testnats.StartReplyHold(t, uri)
	owner, consumers := restartClients(t, []string{uri}, []string{hold.URL()}, nil, nil)
	ctx := testwait.Context(t)
	const session = "ses_reset_lost"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	unseen := publishStored(t, owner, agent, "unseen")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, unseen, "the message the relay holds back from the session")
	pull.Stop()
	waitForOwedAndNoRequest(t, consumers, session, 1)

	calls := recordMovingCalls(t, owner.Conn, fixedName(t, session))
	held := hold.Hold(consumerAPI("RESET", fixedName(t, session)))
	restarted := make(chan error, 1)
	go func() {
		_, err := consumers.RestartAtFloor(ctx, session, filters)
		restarted <- err
	}()
	testwait.Receive(t, "the hold to withhold the RESET's answer", held.Withheld())
	hold.Drop()
	err := testwait.Receive(t, "the end of the restart whose answer the drop lost", restarted)
	if !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the restart whose RESET's answer was lost = %v, want ErrRequestLostWithConnection", err)
	}
	if !Reconnected(ctx, err) {
		t.Fatalf("the client did not recover its connection within the test's wait: %v", err)
	}
	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || start.Created || start.StartSeq != unseen {
		t.Fatalf("the next restart = %+v, %v; want the consumer kept at %d, where the RESET whose answer was lost put it", start, err, unseen)
	}
	if got, want := calls(), []string{"CONSUMER.RESET"}; !slices.Equal(got, want) {
		t.Errorf("the two restarts sent %v, want %v: nothing awaits an ack once the server has applied it", got, want)
	}
	requireNext(t, pullSession(t, consumers, session), unseen, "the message the session still has not seen")
}

func TestARestartWhoseResetTheGrantRefusesDeletesNothing(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, public, "$JS.API.CONSUMER.RESET.>")
	owner, consumers := restartClients(t, []string{uri}, []string{uri}, []ConnectOption{WithEnvironment(testnats.SeedOnly(""))}, []ConnectOption{WithEnvironment(testnats.SeedOnly(seed))})
	ctx := testwait.Context(t)
	const session = "ses_reset_refused"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, publishStored(t, owner, agent, "unseen"), "the message the relay holds back from the session")
	pull.Stop()
	created := waitForOwedAndNoRequest(t, consumers, session, 1).Created

	calls := recordMovingCalls(t, owner.Conn, fixedName(t, session))
	if start, err := consumers.RestartAtFloor(ctx, session, filters); !errors.Is(err, ErrConsumerNotGranted) {
		t.Fatalf("the restart whose RESET the grant refuses = %+v, %v; want ErrConsumerNotGranted", start, err)
	}
	if got := calls(); len(got) != 0 {
		t.Errorf("the refused restart had the server take %v, want nothing", got)
	}
	if info := waitForOwedAndNoRequest(t, consumers, session, 1); !info.Created.Equal(created) {
		t.Errorf("after the refused restart the consumer was created at %v, want %v still", info.Created, created)
	}
}

func TestARestartWhoseConsumerWasRemovedSinceItsReadLosesNoMessage(t *testing.T) {
	t.Parallel()
	const session, dropped = "ses_restart_removed", "notifications.github.o.r.push"
	agent := contracts.LegacyAgentSubject(session)
	for _, tc := range []struct {
		name    string
		filters []string
	}{
		{"and the filter stands", []string{agent, dropped}},
		{"and the filter changes", []string{agent}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			name := fixedName(t, session)
			var removed sync.Once
			var remove func()
			beforeCall := func(data []byte) ([]byte, error) {
				removed.Do(remove)
				return data, nil
			}
			deletes := testnats.StartPublishRewriteRelayOn(t, uri, consumerAPI("DELETE", name), beforeCall)
			resets := testnats.StartPublishRewriteRelayOn(t, deletes.URL(), consumerAPI("RESET", name), beforeCall)
			owner, consumers := restartClients(t, []string{uri}, []string{resets.URL()}, nil, nil)
			ctx := testwait.Context(t)
			remove = func() {
				if err := owner.JS().DeleteConsumer(Stream, name); err != nil {
					t.Errorf("remove the consumer as the server does: %v", err)
				}
			}
			consumers.SetUpdateFault(func(string) error {
				removed.Do(remove)
				return nil
			})
			if _, err := consumers.Ensure(ctx, session, []string{agent, dropped}, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			unseen := publishStored(t, owner, agent, "unseen")
			pull := pullSession(t, consumers, session)
			requireNext(t, pull, unseen, "the message the relay holds back from the session")
			finished := publishStored(t, owner, agent, "finished")
			if err := requireNext(t, pull, finished, "a message the session finishes").Ack(); err != nil {
				t.Fatalf("ack %d: %v", finished, err)
			}
			pull.Stop()
			waitForOwedAndNoRequest(t, consumers, session, 1)

			resetSent := make(chan *natsgo.Msg, 1)
			sub, err := owner.Conn.ChanSubscribe(consumerAPI("RESET", name), resetSent)
			if err != nil {
				t.Fatalf("subscribe the RESETs of %s: %v", name, err)
			}
			defer func() { _ = sub.Unsubscribe() }()
			first, stop := context.WithCancel(ctx)
			defer stop()
			restarted := make(chan error, 1)
			go func() {
				_, err := consumers.RestartAtFloor(first, session, tc.filters)
				restarted <- err
			}()
			select {
			case err = <-restarted:
			case <-resetSent:
				stop()
				err = testwait.Receive(t, "the end of the restart whose RESET found no consumer", restarted)
			case <-ctx.Done():
				t.Fatalf("the restart sent no RESET and did not end: %v", ctx.Err())
			}
			t.Logf("the restart whose consumer was removed ended with %v", err)
			if err != nil {
				if _, err = consumers.RestartAtFloor(ctx, session, tc.filters); err != nil {
					t.Fatalf("the restart after the one that found no consumer: %v", err)
				}
			}
			requireNext(t, pullSession(t, consumers, session), unseen, "the message the session still has not seen")
		})
	}
}
