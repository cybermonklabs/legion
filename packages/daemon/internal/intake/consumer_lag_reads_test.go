package intake

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const anotherRepositorysSubject = "notifications.github.elsewhere.other.pr.1"

func TestTheLagSearchesTheStreamForNoSubject(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	clock := clocktest.New(time.Now())
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	github := githubConsumerName(spec.Project)
	if filters := consumerInfo(t, stream, github).Config.FilterSubjects; len(filters) < 8 {
		t.Fatalf("control: the GitHub consumer has %d filters, %q, want eight or more: one search for each", len(filters), filters)
	}
	reads := watchMessageReads(t, js.Conn())

	stored := publishStored(t, js, stream, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	for range 20 {
		publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	}
	awaitWaiting(t, stream, github, 1)
	reads.taken(t)
	if lags := consumers.Lag(ctx); len(lags) != 3 {
		t.Fatalf("Lag = %+v, want all three consumers", lags)
	}
	undelivered := reads.taken(t)
	if len(undelivered) != 1 || undelivered[0].NextFor != "" || undelivered[0].Seq == 0 {
		t.Errorf("the lag with a message no consumer delivered sent the message reads %+v, want one, by number alone", undelivered)
	}

	entered := make(chan struct{}, 1)
	stop := runConsumers(t, consumers, handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return Result{}, ctx.Err()
	}))
	defer stop()
	waitEntered(t, entered, "the pull request")
	const waited = 3 * time.Hour
	clock.Advance(waited)
	reads.taken(t)
	got := lagNamed(t, consumers.Lag(ctx), github)
	if got.Waiting != 1 || !got.OldestAt.Equal(stored) || got.OldestAge != clock.Now().Sub(stored) || got.Unavailable != "" {
		t.Errorf("GitHub consumer with one message in its handler for %s = %+v, want it waiting since %s, %s", waited, got, stored, clock.Now().Sub(stored))
	}
	if held := reads.taken(t); len(held) != 0 {
		t.Errorf("the lag with the one waiting message in its handler sent the message reads %+v, want none", held)
	}
}

type messageRead struct {
	Seq     uint64 `json:"seq"`
	NextFor string `json:"next_by_subj"`
}

type messageReads struct {
	conn     *nats.Conn
	received chan *nats.Msg
}

func watchMessageReads(t *testing.T, conn *nats.Conn) *messageReads {
	t.Helper()
	reads := &messageReads{conn: conn, received: make(chan *nats.Msg, 1<<10)}
	sub, err := conn.ChanSubscribe("$JS.API.STREAM.MSG.GET.>", reads.received)
	if err != nil {
		t.Fatalf("watch the message reads: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the watch of the message reads: %v", err)
	}
	return reads
}

func (r *messageReads) taken(t *testing.T) []messageRead {
	t.Helper()
	if err := r.conn.Flush(); err != nil {
		t.Fatalf("flush the watch of the message reads: %v", err)
	}
	var taken []messageRead
	for {
		select {
		case request := <-r.received:
			var read messageRead
			if err := json.Unmarshal(request.Data, &read); err != nil {
				t.Fatalf("decode the message read %s: %v", request.Data, err)
			}
			taken = append(taken, read)
		default:
			return taken
		}
	}
}
