package writerhold

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// repliesWindow is the window in which a scenario reads every reply to a STREAM.INFO: each hub's
// members run in this process and reply at once, and production's window is
// TestARealRunsWaitsForAnAnswer's.
const repliesWindow = 2 * time.Second

// briefly is a connection whose requests each give up on an answer after wait, before
// streams.RequestWait.
type briefly struct {
	*nats.Conn
	wait time.Duration
}

func (b briefly) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, b.wait)
	defer cancel()
	return b.Conn.RequestWithContext(ctx, subject, data)
}

// standIn is a hub that answers each request, by its subject, with one reply, or with none for "".
// It serves a connection over a pipe: a wait for it runs on a synctest bubble's clock, which a
// socket's wait would hold still.
type standIn func(subject string) string

func (answer standIn) InProcessConn() (net.Conn, error) {
	client, hub := net.Pipe()
	go answer.serve(hub)
	return client, nil
}

func (answer standIn) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(conn, format, args...) }
	say("INFO %s\r\n", `{"server_id":"stand-in","version":"2.15.4","proto":1,"headers":true,"max_payload":1048576}`)
	inboxes := map[string]string{}
	for lines := bufio.NewScanner(conn); lines.Scan(); {
		switch words := strings.Fields(lines.Text()); {
		case len(words) == 1 && words[0] == "PING":
			say("PONG\r\n")
		case len(words) == 3 && words[0] == "SUB":
			inboxes[strings.TrimSuffix(words[1], "*")] = words[2]
		case len(words) == 4 && words[0] == "PUB":
			body := answer(words[1])
			for inbox, sid := range inboxes {
				if body != "" && strings.HasPrefix(words[2], inbox) {
					say("MSG %s %s %d\r\n%s\r\n", words[2], sid, len(body), body)
				}
			}
		}
	}
}

// A real run's waits for an answer that never comes, each measured on a synctest bubble's clock
// through the path its commands take, with the waits NewOperator gives them: the meta barrier's for
// one meta term and leader and the bucket barrier's for a stream's leader (barrierWithin, on which
// readBucketWithin rests), the window in which release and abort read every reply to an absent
// bucket's STREAM.INFO (streams.RequestWait), and the preflight's for a stream's info, each request
// of it given up on after streams.RequestWait. The scenarios give each a shorter one.
func TestARealRunsWaitsForAnAnswer(t *testing.T) {
	bucket := bus.SessionConsumersBucket
	stream := kvStreamPrefix + bucket
	info := fmt.Sprintf(natsserver.JSApiStreamInfoT, stream)
	for _, row := range []struct {
		name string
		hub  standIn
		run  func(ctx context.Context, op *Operator, nc *nats.Conn) error
		says string
		want time.Duration
	}{
		{"the declared servers' one meta term and leader", func(string) string { return "" },
			func(ctx context.Context, op *Operator, nc *nats.Conn) error {
				return op.metaBarrier(Declared{{Pod: "s0"}}, "hold1").Run(ctx, nc, nil)
			}, "within 30s", 30 * time.Second},
		{"a stream's leader", func(subject string) string {
			if subject == info {
				return `{"config":{"name":"` + stream + `"},"cluster":{"name":"hub"}}`
			}
			return ""
		}, func(ctx context.Context, _ *Operator, nc *nats.Conn) error {
			return ReadBucket(ctx, nc, bucket, "hold1", func(context.Context) error { return nil })
		}, "within 30s", 30 * time.Second},
		{"every reply to an absent bucket's STREAM.INFO", func(subject string) string {
			if subject == natsserver.JSApiStreams {
				return `{"total":0,"offset":0,"limit":1024,"streams":[]}`
			}
			return ""
		}, func(ctx context.Context, op *Operator, _ *nats.Conn) error { return removeBarriers(ctx, op) },
			"no reply within 10s", 10 * time.Second},
		{"a stream's info", func(string) string { return "" },
			func(ctx context.Context, _ *Operator, nc *nats.Conn) error {
				_, _, err := StreamInfo(ctx, nc, stream)
				return err
			}, info, 60 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(row.hub), nats.NoReconnect())
				require.NoError(t, err)
				defer nc.Close()
				op := NewOperator(HubFlags{}, factsHost{})
				op.Connect = func(context.Context) (*nats.Conn, error) { return nc, nil }
				start := time.Now()
				err = row.run(context.Background(), op, nc)
				require.Equal(t, row.want, time.Since(start), "the wait ended with %v", err)
				require.ErrorContains(t, err, row.says)
			})
		})
	}
	require.Equal(t, 6*time.Minute+3*time.Second, readBucketWithin(time.Second), "ReadBucket's whole bound, of four waits at each of three attempts")
}

// After a pod's restart the hold gives each $JS.API.INFO 2 s to be answered, then sends it again,
// and goes on at the first answer: in a cluster the meta leader alone answers it (nats-server
// jetstream_api.go's jsAccountInfoRequest), so one sent while the meta group elects is dropped, as
// the hub here drops the first. The times are a synctest bubble's. Control: an attempt bounded by
// streams.RequestWait, under which the second is asked 10.25 s after the first.
func TestTheRestartAsksJetStreamAgainAfterADroppedRequest(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		start := time.Now()
		var asked []time.Duration
		hub := standIn(func(subject string) string {
			if subject != natsserver.JSApiAccountInfo {
				return ""
			}
			asked = append(asked, time.Since(start))
			if len(asked) == 1 {
				return ""
			}
			return `{"type":"io.nats.jetstream.api.v1.account_info_response"}`
		})
		nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(hub), nats.NoReconnect())
		require.NoError(t, err)
		defer nc.Close()
		js, err := jetstream.New(nc)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), PodRestartLimit)
		defer cancel()

		require.NoError(t, awaitJetStream(ctx, js, "envoy-nats-0", PodRestartLimit))
		again := 2*time.Second + restartPoll
		require.Equal(t, []time.Duration{0, again}, asked, "when $JS.API.INFO was asked")
		require.Equal(t, again, time.Since(start), "when the wait for its answer ended")
	})
}
