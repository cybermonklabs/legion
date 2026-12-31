package writerhold

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	repliesFor    = 10 * time.Second
	lateAnswer    = 8 * time.Second
	leftOutStream = kvStreamPrefix + bus.SessionConsumersBucket
)

// twoMembers is a hub that answers its first connection's STREAM.INFO at once from a member that
// does not know the stream, and after lateAnswer from one that has it. It ends that connection
// breaks after the request, and takes no other before revives has passed; zero is never.
type twoMembers struct {
	breaks, revives time.Duration
	started         time.Time
	dials           atomic.Int64
}

func (h *twoMembers) InProcessConn() (net.Conn, error) {
	first := h.dials.Add(1) == 1
	if !first && (h.revives == 0 || time.Since(h.started) < h.revives) {
		return nil, errors.New("the hub is down")
	}
	client, hub := net.Pipe()
	go h.serve(hub, first)
	return client, nil
}

func (h *twoMembers) serve(conn net.Conn, answers bool) {
	defer func() { _ = conn.Close() }()
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(conn, format, args...) }
	say("INFO %s\r\n", `{"server_id":"two-members","version":"2.15.4","proto":1,"max_payload":1048576}`)
	sids := map[string]string{}
	for lines := bufio.NewScanner(conn); lines.Scan(); {
		switch words := strings.Fields(lines.Text()); {
		case len(words) == 1 && words[0] == "PING":
			say("PONG\r\n")
		case len(words) == 3 && words[0] == "SUB":
			sids[words[1]] = words[2]
		case len(words) == 4 && words[0] == "PUB" && answers:
			inbox, sid := words[2], sids[words[2]]
			reply := func(body string) { say("MSG %s %s %d\r\n%s\r\n", inbox, sid, len(body), body) }
			reply(streamNotFound)
			time.AfterFunc(lateAnswer, func() { reply(`{"config":{"name":"` + leftOutStream + `"}}`) })
			if h.breaks != 0 {
				time.AfterFunc(h.breaks, func() { _ = conn.Close() })
			}
		}
	}
}

func TestAnAbsenceIsReadOnOneUnbrokenConnection(t *testing.T) {
	for _, row := range []struct {
		name            string
		breaks, revives time.Duration
		down, unknown   bool
	}{
		{"control: a connection that holds reads the late answer", 0, 0, false, false},
		{"asked while the connection is made again", 0, 0, true, true},
		{"the connection breaks between the two answers and is made again", time.Second, 2 * time.Second, false, true},
		{"the connection is still down at the window's end", time.Second, 0, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var replies streamReplies
			var readErr, absence error
			testwait.Bubble(t, func(t testing.TB) {
				hub := &twoMembers{breaks: row.breaks, revives: row.revives, started: time.Now()}
				nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(hub), nats.MaxReconnects(-1),
					nats.ReconnectWait(time.Second), nats.ReconnectJitter(0, 0))
				require.NoError(t, err)
				defer nc.Close()
				if row.down {
					require.NoError(t, nc.ForceReconnect())
					synctest.Wait()
					require.Equal(t, nats.RECONNECTING, nc.Status())
				}
				if row.unknown {
					absence = absentOnEveryMember(context.Background(), nc, StepCensus, repliesFor, leftOutStream, "the list leaves it out")
					return
				}
				replies, readErr = streamInfoReplies(context.Background(), nc, leftOutStream, repliesFor)
			})
			if row.unknown {
				requireUnknown(t, absence, StepCensus, leftOutStream, "the connection to the hub")
				return
			}
			require.NoError(t, readErr)
			require.Equal(t, 1, replies.Found, "the late answer of the member that has the stream")
			require.Equal(t, 1, replies.NotFound)
		})
	}
}

// slowToSend is a connection whose calls before the request wait, as they do for its lock while a
// dial is in progress. A wait for the lock itself would hold a synctest bubble's clock still.
type slowToSend struct {
	*nats.Conn
	lastError, publish time.Duration
	asked              atomic.Bool
}

func (c *slowToSend) LastError() error {
	if !c.asked.Swap(true) {
		time.Sleep(c.lastError)
	}
	return c.Conn.LastError()
}

func (c *slowToSend) PublishRequest(subject, reply string, data []byte) error {
	time.Sleep(c.publish)
	return c.Conn.PublishRequest(subject, reply, data)
}

func TestTheRepliesWindowStartsAfterTheRequest(t *testing.T) {
	for _, row := range []struct {
		name               string
		lastError, publish time.Duration
	}{
		{"a wait before the request", lateAnswer, 0},
		{"a wait in the request", 0, lateAnswer},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(&twoMembers{}), nats.NoReconnect())
				require.NoError(t, err)
				defer nc.Close()
				conn := &slowToSend{Conn: nc, lastError: row.lastError, publish: row.publish}
				replies, err := streamInfoReplies(context.Background(), conn, leftOutStream, repliesFor)
				require.NoError(t, err)
				require.Equal(t, 1, replies.Found, "the late answer, after a wait that is no part of the window")
				require.Equal(t, 1, replies.NotFound)
			})
		})
	}
}
