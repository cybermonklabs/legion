package bus

import (
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type slowHub struct {
	url            string
	conn           *nats.Conn
	js             nats.JetStreamContext
	reads, creates slowRequest
}

type slowRequest struct {
	relay   *testnats.UnansweredRelay
	subject string
	asked   atomic.Int32
}

func startSlowHub(t *testing.T, durable string) *slowHub {
	t.Helper()
	_, uri := testnats.Start(t)
	hub := &slowHub{}
	hub.conn, hub.js = setUpJetStream(t, uri)
	hub.creates.subject = jsAPI("CONSUMER.CREATE", Stream, durable)
	hub.creates.relay = testnats.StartUnansweredRelayOn(t, uri, hub.creates.subject)
	hub.reads.subject = jsAPI("CONSUMER.INFO", Stream, durable)
	hub.reads.relay = testnats.StartUnansweredRelayOn(t, hub.creates.relay.URL(), hub.reads.subject)
	hub.url = hub.reads.relay.URL()
	return hub
}

func (hub *slowHub) slowDown(t *testing.T, fake *clocktest.Fake, delay time.Duration, requests ...*slowRequest) {
	t.Helper()
	for _, request := range requests {
		slow := "slow." + request.subject
		if _, err := hub.conn.Subscribe(slow, func(asked *nats.Msg) {
			answered := fake.NewTimer(delay)
			request.asked.Add(1)
			go func() {
				defer answered.Stop()
				select {
				case <-answered.C():
				case <-t.Context().Done():
					return
				}
				answer, err := hub.conn.RequestWithContext(t.Context(), request.subject, asked.Data)
				if err == nil {
					_ = asked.Respond(answer.Data)
				}
			}()
		}); err != nil {
			t.Fatalf("answer %s slowly: %v", request.subject, err)
		}
		request.relay.Misdirect(0, 1<<20, slow)
	}
	if err := hub.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func (request *slowRequest) drive(t *testing.T, fake *clocktest.Fake, start time.Time, limit, delay time.Duration, ended func() bool) (answered time.Time, sends int) {
	t.Helper()
	return driveOpenReads(t, fake, start, limit, delay, func(send int, at time.Time, limit time.Duration) {
		testwait.Until(t, request.subject+" to reach the slow hub", func() (int, bool) {
			asked := int(request.asked.Load())
			return asked, asked >= send || ended()
		})
		requireArmed(t, fake, start.Add(delay), "the hub's answer to the first send")
		requireArmed(t, fake, at.Add(limit), "the time to send again")
	})
}

var slowHubDelays = []struct {
	delay                  time.Duration
	sends, sendsAfterARead int
}{{time.Second, 2, 1}, {4 * time.Second, 3, 1}, {8 * time.Second, 4, 2}}

func TestAStartOnASlowHubKeepsAndMakesClickHousesDurable(t *testing.T) {
	t.Parallel()
	for _, row := range slowHubDelays {
		for _, stands := range []bool{true, false} {
			name := row.delay.String() + ", the durable is missing"
			if stands {
				name = row.delay.String() + ", the durable stands"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				start := time.Now()
				fake := clocktest.New(start)
				hub := startSlowHub(t, ClickHouseDurable)
				client, logs := ownerBeforeItsRetention(t, hub.url, fake)
				if stands {
					durable := ClickHouseDurableConfig()
					if _, err := hub.js.AddConsumer(Stream, &durable); err != nil {
						t.Fatalf("make the durable that stands: %v", err)
					}
				}
				hub.slowDown(t, fake, row.delay, &hub.reads, &hub.creates)

				ensured := runCall(func() (struct{}, error) { return struct{}{}, client.EnsureClickHouseDurable(t.Context()) })
				answered, sends := hub.reads.drive(t, fake, start, firstReadLimit, row.delay, ensured.ended)
				if sends != row.sends {
					t.Fatalf("the read was sent %d times before its answer, want %d", sends, row.sends)
				}
				creates, makes := 0, 0
				if !stands {
					creates, makes = row.sendsAfterARead, 1
					hub.creates.drive(t, fake, answered, min(3*row.delay, RequestTimeout/2), row.delay, ensured.ended)
				}
				if _, err := ensured.await(t, "the start to go on with the slow hub's first answers"); err != nil {
					t.Fatalf("a start on a hub that answers after %s = %v, want the durable", row.delay, err)
				}
				if asked := int(hub.creates.asked.Load()); asked != creates {
					t.Fatalf("creates sent = %d, want %d", asked, creates)
				}
				if _, err := hub.js.ConsumerInfo(Stream, ClickHouseDurable); err != nil {
					t.Fatalf("read the durable after the start: %v", err)
				}
				if made := logs.recordsWithMsg(t, "created ClickHouse's durable"); len(made) != makes {
					t.Fatalf("the start logged %d durables made, want %d", len(made), makes)
				}
			})
		}
	}
}

func TestAStartTakesALateAnswerToItsCreateOfClickHousesDurable(t *testing.T) {
	t.Parallel()
	for _, row := range slowHubDelays {
		t.Run(row.delay.String(), func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			hub := startSlowHub(t, ClickHouseDurable)
			client, logs := ownerBeforeItsRetention(t, hub.url, fake)
			hub.slowDown(t, fake, row.delay, &hub.creates)

			ensured := runCall(func() (struct{}, error) { return struct{}{}, client.EnsureClickHouseDurable(t.Context()) })
			hub.creates.drive(t, fake, start, firstReadLimit, row.delay, ensured.ended)
			if _, err := ensured.await(t, "the start to go on with the first answer to its create"); err != nil {
				t.Fatalf("a start whose create is answered after %s = %v, want the durable", row.delay, err)
			}
			if asked := int(hub.creates.asked.Load()); asked != row.sends {
				t.Fatalf("the create was sent %d times before its answer, want %d", asked, row.sends)
			}
			if made := logs.recordsWithMsg(t, "created ClickHouse's durable"); len(made) != 1 {
				t.Fatalf("the start logged %d durables made, want 1", len(made))
			}
		})
	}
}

func TestAStartOnASlowHubMakesItsRetentionDurable(t *testing.T) {
	t.Parallel()
	for _, row := range slowHubDelays {
		t.Run(row.delay.String(), func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			hub := startSlowHub(t, RetentionDurable)
			client, logs := ownerBeforeItsRetention(t, hub.url, fake)
			hub.slowDown(t, fake, row.delay, &hub.reads, &hub.creates)

			held := holdRetention(client)
			answered, creates := hub.creates.drive(t, fake, start, firstReadLimit, row.delay, held.ended)
			_, reads := hub.reads.drive(t, fake, answered, firstReadLimit, row.delay, held.ended)
			requireRetentionHeld(t, held, logs)
			if creates != row.sends || reads != row.sends {
				t.Fatalf("the create was sent %d times and the read %d times before their answers, want %d each", creates, reads, row.sends)
			}
		})
	}
}

func (request *slowRequest) answerPass(t *testing.T, fake *clocktest.Fake, send int, at time.Time, delay time.Duration, ended func() bool) (answered time.Time) {
	t.Helper()
	testwait.Until(t, request.subject+" of the pass to reach the slow hub", func() (int, bool) {
		asked := int(request.asked.Load())
		return asked, asked >= send || ended()
	})
	requireArmed(t, fake, at.Add(RequestTimeout), "the time for the pass to ask again")
	if slices.ContainsFunc(fake.Armed(), at.Add(firstReadLimit).Equal) {
		t.Fatalf("request %d of the pass is sent again after %s, as a start does", send, firstReadLimit)
	}
	answered = at.Add(delay)
	moveToUnlessEnded(t, fake, answered, "the hub's answer", ended)
	return answered
}

func TestAKeeperPassAsksASlowHubOnceForEachRead(t *testing.T) {
	t.Parallel()
	const delay = 8 * time.Second
	start := time.Now()
	fake := clocktest.New(start)
	hub := startSlowHub(t, RetentionDurable)
	client, logs := ownerBeforeItsRetentionWith(t, hub.url, answered(t, WithClock(fake), WithKeepInterval(time.Hour))...)
	requireRetentionHeld(t, holdRetention(client), logs)
	hub.slowDown(t, fake, delay, &hub.reads)
	made := hub.creates.relay.Sent()

	cfg := *client.streamConfig
	passed := runCall(func() (struct{}, error) { client.keepPass(&cfg, nil); return struct{}{}, nil })
	at := start
	for read := 1; read <= 2; read++ {
		at = hub.reads.answerPass(t, fake, read, at, delay, passed.ended)
	}
	if _, err := passed.await(t, "the pass to end with the slow hub's answers"); err != nil {
		t.Fatal(err)
	}
	if asked := hub.reads.asked.Load(); asked != 2 {
		t.Fatalf("the pass asked for the retention durable %d times, want 2: once in each of its two steps", asked)
	}
	if creates := hub.creates.relay.Sent() - made; creates != 0 {
		t.Fatalf("the pass sent %d creates for a durable that stands, want none", creates)
	}
}

func TestAKeeperPassMakesItsDurableOnASlowHubWithOneCreate(t *testing.T) {
	t.Parallel()
	const delay = 8 * time.Second
	start := time.Now()
	fake := clocktest.New(start)
	hub := startSlowHub(t, RetentionDurable)
	client, logs := ownerBeforeItsRetentionWith(t, hub.url, answered(t, WithClock(fake), WithKeepInterval(time.Hour))...)
	requireRetentionHeld(t, holdRetention(client), logs)
	if err := hub.js.DeleteConsumer(Stream, RetentionDurable); err != nil {
		t.Fatalf("delete the durable that the pass makes again: %v", err)
	}
	hub.slowDown(t, fake, delay, &hub.creates)

	cfg := *client.streamConfig
	passed := runCall(func() (struct{}, error) { client.keepPass(&cfg, nil); return struct{}{}, nil })
	hub.creates.answerPass(t, fake, 1, start, delay, passed.ended)
	if _, err := passed.await(t, "the pass to end with the slow hub's answer"); err != nil {
		t.Fatal(err)
	}
	if asked := hub.creates.asked.Load(); asked != 1 {
		t.Fatalf("the pass sent its create %d times, want once", asked)
	}
	if _, err := hub.js.ConsumerInfo(Stream, RetentionDurable); err != nil {
		t.Fatalf("read the durable after the pass: %v", err)
	}
}

func TestALostCreateOfClickHousesDurableAfterASlowReadIsSentAgain(t *testing.T) {
	t.Parallel()
	const delay = 4 * time.Second
	start := time.Now()
	fake := clocktest.New(start)
	hub := startSlowHub(t, ClickHouseDurable)
	client, logs := ownerBeforeItsRetention(t, hub.url, fake)
	hub.slowDown(t, fake, delay, &hub.reads)
	hub.creates.relay.Arm(1)

	ensured := runCall(func() (struct{}, error) { return struct{}{}, client.EnsureClickHouseDurable(t.Context()) })
	answered, _ := hub.reads.drive(t, fake, start, firstReadLimit, delay, ensured.ended)
	awaitSent(t, hub.creates.relay, 1, "the create, which the relay drops")
	moveToUnlessEnded(t, fake, answered.Add(RequestTimeout/2), "the time to send the create again", ensured.ended)
	if _, err := ensured.await(t, "the start to go on with the second create"); err != nil {
		t.Fatalf("a start whose first create was lost after a read of %s = %v, want the durable", delay, err)
	}
	if sends := hub.creates.relay.Sent(); sends != 2 {
		t.Fatalf("creates sent = %d, want 2: the lost one and the one that answered", sends)
	}
	if made := logs.recordsWithMsg(t, "created ClickHouse's durable"); len(made) != 1 {
		t.Fatalf("the start logged %d durables made, want 1", len(made))
	}
}

func TestALostReadOfClickHousesDurableThatAnotherStartMadeIsSentAgain(t *testing.T) {
	t.Parallel()
	const delay = 4 * time.Second
	start := time.Now()
	fake := clocktest.New(start)
	hub := startSlowHub(t, ClickHouseDurable)
	client, logs := ownerBeforeItsRetention(t, hub.url, fake)
	hub.slowDown(t, fake, delay, &hub.reads)
	made := make(chan struct{})
	hub.creates.relay.HoldNext(made)

	ensured := runCall(func() (struct{}, error) { return struct{}{}, client.EnsureClickHouseDurable(t.Context()) })
	answered, _ := hub.reads.drive(t, fake, start, firstReadLimit, delay, ensured.ended)
	awaitSent(t, hub.creates.relay, 1, "the create, which the relay holds")
	other := ClickHouseDurableConfig()
	other.MaxAckPending++
	if _, err := hub.js.AddConsumer(Stream, &other); err != nil {
		t.Fatalf("make the durable as another start would: %v", err)
	}
	hub.reads.relay.Arm(1)
	close(made)
	awaitSent(t, hub.reads.relay, 1, "the read after the refused create, which the relay drops")
	moveToUnlessEnded(t, fake, answered.Add(firstReadLimit), "the pace of the create's quick refusal", ensured.ended)
	if _, err := ensured.await(t, "the start to go on with the second read"); err != nil {
		t.Fatalf("a start whose read of another start's durable was lost = %v, want it to read again and go on", err)
	}
	if sends := hub.reads.relay.Sent(); sends != 2 {
		t.Fatalf("reads sent after the create = %d, want 2: the lost one and the one that answered", sends)
	}
	if differs := logs.recordsWithMsg(t, "ClickHouse's durable differs from this build's declaration and is left as it is"); len(differs) != 1 {
		t.Fatalf("the start logged the other settings %d times, want once", len(differs))
	}
}

func TestALostReadAfterASlowlyRefusedCreateOfClickHousesDurableIsSentAgain(t *testing.T) {
	t.Parallel()
	const delay = 4 * time.Second
	start := time.Now()
	fake := clocktest.New(start)
	hub := startSlowHub(t, ClickHouseDurable)
	client, _ := ownerBeforeItsRetention(t, hub.url, fake)
	hub.slowDown(t, fake, delay, &hub.reads, &hub.creates)

	ensured := runCall(func() (struct{}, error) { return struct{}{}, client.EnsureClickHouseDurable(t.Context()) })
	answered, _ := hub.reads.drive(t, fake, start, firstReadLimit, delay, ensured.ended)
	testwait.Until(t, "the create to reach the slow hub", func() (int, bool) {
		asked := int(hub.creates.asked.Load())
		return asked, asked >= 1 || ensured.ended()
	})
	other := ClickHouseDurableConfig()
	other.MaxAckPending++
	if _, err := hub.js.AddConsumer(Stream, &other); err != nil {
		t.Fatalf("make the durable as another start would: %v", err)
	}
	hub.reads.relay.Arm(1)
	refused := answered.Add(delay)
	moveToUnlessEnded(t, fake, refused, "the hub's refusal of the create", ensured.ended)
	awaitSent(t, hub.reads.relay, 1, "the read after the refused create, which the relay drops")
	moveToUnlessEnded(t, fake, refused.Add((RequestTimeout-delay)/2), "the time to read the durable again", ensured.ended)
	if _, err := ensured.await(t, "the start to go on with the second read"); err != nil {
		t.Fatalf("a start whose read after a create refused in %s was lost = %v, want it to read again and go on", delay, err)
	}
	if sends := hub.reads.relay.Sent(); sends != 2 {
		t.Fatalf("reads sent after the create = %d, want 2: the lost one and the one that answered", sends)
	}
}

type consumerInfoFunc struct {
	nats.JetStreamContext
	info func() (*nats.ConsumerInfo, error)
}

func (f consumerInfoFunc) ConsumerInfo(string, string, ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return f.info()
}

func TestAKeeperStepOnTheClientsDefaultsAsksASlowHubOnce(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const delay = 8 * time.Second
		var asked atomic.Int32
		hub := consumerInfoFunc{info: func() (*nats.ConsumerInfo, error) {
			asked.Add(1)
			time.Sleep(delay)
			return &nats.ConsumerInfo{}, nil
		}}
		began := time.Now()
		err := (&Client{}).keeperStep(context.Background(), func(ctx context.Context) error {
			_, err := readDurable(ctx, slog.New(slog.DiscardHandler), hub, RetentionDurable)
			return err
		})
		if took := time.Since(began); err != nil || took != delay {
			t.Errorf("the step ended after %s with %v, want the answer after %s", took, err, delay)
		}
		if asks := asked.Load(); asks != 1 {
			t.Errorf("the step asked the hub %d times, want once within %s", asks, RequestTimeout)
		}
	})
}
