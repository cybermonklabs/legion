package writerhold

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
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
// The reply noResponders is the server's own answer for a subject nothing serves, and refuses+S its
// refusal of a publish to S, which goes to the connection and to no inbox.
// It serves a connection over a pipe: a wait for it runs on a synctest bubble's clock, which a
// socket's wait would hold still.
type standIn func(subject string) string

const (
	noResponders = "NATS/1.0 503"
	refuses      = "-ERR "
)

func (answer standIn) InProcessConn() (net.Conn, error) {
	client, hub := net.Pipe()
	go answer.serve(hub)
	return client, nil
}

// serve reads the client's requests whether or not the client has read its answers, as the buffers of
// a socket let a server do. A pipe has none, so an answer and a request sent at one moment would each
// wait for the other to be read.
func (answer standIn) serve(conn net.Conn) {
	answers := make(chan string, 1024)
	go func() {
		for text := range answers {
			_, _ = io.WriteString(conn, text)
		}
	}()
	defer func() {
		_ = conn.Close()
		close(answers)
	}()
	say := func(format string, args ...any) { answers <- fmt.Sprintf(format, args...) }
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
			if denied, refused := strings.CutPrefix(body, refuses); refused {
				say("-ERR 'Permissions Violation for Publish to %q'\r\n", denied)
				continue
			}
			for inbox, sid := range inboxes {
				switch {
				case body == "" || !strings.HasPrefix(words[2], inbox):
				case body == noResponders:
					headers := len(noResponders) + len("\r\n\r\n")
					say("HMSG %s %s %d %d\r\n%s\r\n\r\n\r\n", words[2], sid, headers, headers, noResponders)
				default:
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

// Each way a read can draw no reading of the group is read again until the limit. Only the hub's
// refusal of that read ends the wait before it, since the login keeps its grant.
func TestTheRestartsReadOfAStreamEndsEarlyOnlyOnItsRefusal(t *testing.T) {
	stream := kvStreamPrefix + bus.LegionAgentBucket
	info := fmt.Sprintf(natsserver.JSApiStreamInfoT, stream)
	// Not a multiple of restartPoll, so that no read is due at the limit itself.
	const limit = 10*time.Second + 100*time.Millisecond
	for _, row := range []struct {
		name, reply, says string
		want              time.Duration
	}{
		{"no answer", "", "its last read: request " + info, limit},
		{"no responders", noResponders, nats.ErrNoResponders.Error(), limit},
		{"JetStream unavailable", `{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`, "temporarily unavailable", limit},
		{"an election", ledInfo(t, stream, ""), "no leader yet", limit},
		{"the refusal of another request", refuses + natsserver.JSApiAccountInfo, "its last read: request " + info, limit},
		{"its refusal", refuses + info, "a broker copy that does not know the hold may have decided the login", deniedPoll},
	} {
		t.Run(row.name, func(t *testing.T) {
			var err error
			var took time.Duration
			testwait.Bubble(t, func(t testing.TB) {
				nc, connectErr := nats.Connect(nats.DefaultURL, nats.InProcessServer(standIn(func(string) string { return row.reply })), nats.NoReconnect())
				require.NoError(t, connectErr)
				defer nc.Close()
				ctx, cancel := context.WithTimeout(context.Background(), limit)
				defer cancel()
				start := time.Now()
				err = awaitStreamLed(ctx, nc, "after pod envoy-nats-1's restart", stream, streamRead)
				took = time.Since(start)
			})
			require.Equal(t, row.want, took, "the wait ended with %v", err)
			requireUnknown(t, err, StepRestart, stream, "after pod envoy-nats-1's restart", "the row stays held", row.says)
			if row.want == deniedPoll {
				require.ErrorIs(t, err, nats.ErrPermissionViolation)
			} else {
				require.NotErrorIs(t, err, nats.ErrPermissionViolation)
			}
		})
	}
}

type monitoredHost struct{ factsHost }

func (monitoredHost) Reach(_ context.Context, server string, port int) (string, func(), error) {
	return fmt.Sprintf("%s:%d", server, port), func() {}, nil
}

type oneMetaTerm struct{}

func (oneMetaTerm) RoundTrip(req *http.Request) (*http.Response, error) {
	body := `{"$SYS":{"` + metaGroupName + `":{"term":1,"leader":"s0"}}}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

// Each other wait of the hold's own steps on the operator's connection ends at the hub's refusal of
// what it sends, where it would else run to its own bound, and is made no second time.
func TestEachWaitOnTheOperatorsConnectionEndsAtItsRefusal(t *testing.T) {
	bucket := bus.SessionConsumersBucket
	stream := kvStreamPrefix + bucket
	info := fmt.Sprintf(natsserver.JSApiStreamInfoT, stream)
	key := "$KV." + bucket + "." + kvrecords.HoldBarrierKey
	present := map[string]string{info: `{"config":{"name":"` + stream + `"}}`, key: `{"stream":"` + stream + `","seq":1}`}
	var others []string
	for _, other := range BarrierBuckets() {
		if other != bucket {
			others = append(others, kvStreamPrefix+other)
		}
	}
	listed, err := json.Marshal(map[string]any{"total": len(others), "offset": 0, "limit": 1024, "streams": others})
	require.NoError(t, err)

	type wait func(ctx context.Context, op *Operator, nc *nats.Conn) error
	readsBucket := wait(func(ctx context.Context, _ *Operator, nc *nats.Conn) error {
		return ReadBucket(ctx, nc, bucket, "hold1", func(context.Context) error { return nil })
	})
	removes := wait(func(ctx context.Context, op *Operator, _ *nats.Conn) error { return removeBarriers(ctx, op) })
	for _, row := range []struct {
		name, refused string
		answers       map[string]string
		run           wait
	}{
		{"JetStream after a restart", natsserver.JSApiAccountInfo, nil, func(ctx context.Context, _ *Operator, nc *nats.Conn) error {
			js, err := jetstream.New(nc)
			if err != nil {
				return err
			}
			return awaitJetStream(ctx, js, "envoy-nats-0", PodRestartLimit)
		}},
		{"a stream's info", info, nil, func(ctx context.Context, _ *Operator, nc *nats.Conn) error {
			_, _, err := StreamInfo(ctx, nc, stream)
			return err
		}},
		{"a stream's leader", info, nil, readsBucket},
		{"the bucket barrier", key, present, readsBucket},
		{"the bucket barrier read back", fmt.Sprintf(natsserver.JSApiMsgGetT, stream), present, readsBucket},
		{"the meta barrier", fmt.Sprintf(natsserver.JSApiStreamCreateT, natsgrant.HoldBarrierStream), nil, func(ctx context.Context, op *Operator, nc *nats.Conn) error {
			op.Hub = Hub{Host: monitoredHost{}, HTTP: &http.Client{Transport: oneMetaTerm{}}}
			return op.metaBarrier(Declared{{Pod: "s0"}}, "hold1").Run(ctx, nc, nil)
		}},
		{"the census", natsserver.JSApiStreamList, nil, func(ctx context.Context, _ *Operator, nc *nats.Conn) error {
			return wholeCensusIn(ctx, nc, StepCensus, repliesWindow, nil, nil, func(context.Context, time.Duration) error { return nil })
		}},
		{"the stream names before the barrier key's removal", natsserver.JSApiStreams, nil, removes},
		{"every reply to an absent bucket's STREAM.INFO", info, map[string]string{natsserver.JSApiStreams: string(listed)}, removes},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				hub := standIn(func(subject string) string {
					if subject == row.refused {
						return refuses + subject
					}
					return row.answers[subject]
				})
				nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(hub), nats.NoReconnect())
				require.NoError(t, err)
				defer nc.Close()
				op := NewOperator(HubFlags{}, factsHost{})
				op.Connect = func(context.Context) (*nats.Conn, error) { return nc, nil }
				start := time.Now()
				err = row.run(context.Background(), op, nc)
				require.Equal(t, deniedPoll, time.Since(start), "the wait ended with %v", err)
				require.ErrorIs(t, err, nats.ErrPermissionViolation)
				require.ErrorContains(t, err, row.refused)
			})
		})
	}
}

// nats.go keeps a connection's last error alone, so of two reads refused at once only one sees its
// refusal, and that one ends both.
func TestTheRefusalOfOneAbsenceReadEndsTheOthers(t *testing.T) {
	buckets := BarrierBuckets()
	var listed []string
	for _, bucket := range buckets[2:] {
		listed = append(listed, kvStreamPrefix+bucket)
	}
	names, err := json.Marshal(map[string]any{"total": len(listed), "offset": 0, "limit": 1024, "streams": listed})
	require.NoError(t, err)
	refused := map[string]bool{}
	for _, bucket := range buckets[:2] {
		refused[fmt.Sprintf(natsserver.JSApiStreamInfoT, kvStreamPrefix+bucket)] = true
	}
	testwait.Bubble(t, func(t testing.TB) {
		hub := standIn(func(subject string) string {
			switch {
			case refused[subject]:
				return refuses + subject
			case subject == natsserver.JSApiStreams:
				return string(names)
			}
			return ""
		})
		nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(hub), nats.NoReconnect())
		require.NoError(t, err)
		defer nc.Close()
		start := time.Now()
		err = purgeBarriers(context.Background(), nc, 10*time.Second)
		require.Equal(t, deniedPoll, time.Since(start), "the reads ended with %v", err)
		require.ErrorIs(t, err, nats.ErrPermissionViolation)
	})
}
