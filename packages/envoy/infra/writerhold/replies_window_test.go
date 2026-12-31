package writerhold

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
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

// line is a hub's end of a connection. While it is held it passes nothing on and stays open, as a
// line that loses every packet does; let go, it passes on what it kept, in order.
type line struct {
	net.Conn
	mu   sync.Mutex
	held bool
	kept []byte
}

func (l *line) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held {
		l.kept = append(l.kept, p...)
		return len(p), nil
	}
	return l.Conn.Write(p)
}

func (l *line) hold() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held = true
}

func (l *line) letGo() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held = false
	_, _ = l.Conn.Write(l.kept)
}

// leftOutHub answers its first connection's STREAM.INFO at once from a member that does not know
// the stream, and, unless alone, after lateAnswer from one that has it. Each time counts from that
// first answer, and zero is never: the connection breaks, the hub takes the next one, and its line
// is held, until it is let go.
type leftOutHub struct {
	alone                         bool
	breaks, revives, holds, letGo time.Duration
	dials                         atomic.Int64
	up                            atomic.Bool
}

func (h *leftOutHub) InProcessConn() (net.Conn, error) {
	first := h.dials.Add(1) == 1
	if !first && !h.up.Load() {
		return nil, errors.New("the hub is down")
	}
	client, hub := net.Pipe()
	go h.serve(&line{Conn: hub}, first)
	return client, nil
}

func (h *leftOutHub) serve(conn *line, answers bool) {
	defer func() { _ = conn.Close() }()
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(conn, format, args...) }
	after := func(wait time.Duration, do func()) {
		if wait != 0 {
			time.AfterFunc(wait, do)
		}
	}
	say("INFO %s\r\n", `{"server_id":"left-out","version":"2.15.4","proto":1,"max_payload":1048576}`)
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
			if !h.alone {
				after(lateAnswer, func() { reply(`{"config":{"name":"` + leftOutStream + `"}}`) })
			}
			after(h.breaks, func() { _ = conn.Close() })
			after(h.revives, func() { h.up.Store(true) })
			after(h.holds, conn.hold)
			after(h.letGo, conn.letGo)
		}
	}
}

func TestAnAbsenceIsReadOnOneUnbrokenConnection(t *testing.T) {
	const present, silent = "1 of the 2 replies to its STREAM.INFO answer it present", "the connection to the hub gave no answer at its end"
	for _, row := range []struct {
		name string
		hub  *leftOutHub
		down bool
		says string
		took time.Duration
	}{
		{"control: no member has the stream", &leftOutHub{alone: true}, false, "", repliesFor},
		{"control: the late answer is read", &leftOutHub{}, false, present, repliesFor},
		{"control: a line held for less than the window", &leftOutHub{holds: time.Second, letGo: 9 * time.Second}, false, present, repliesFor},
		{"asked while the connection is made again", &leftOutHub{}, true, "the connection to the hub is down", 0},
		{"the connection breaks between the two answers and is made again", &leftOutHub{breaks: time.Second, revives: 2 * time.Second}, false,
			"the connection to the hub was lost in it", repliesFor},
		{"the connection is still down at the window's end", &leftOutHub{breaks: time.Second}, false, silent, repliesFor + hubRoundTrip},
		{"the line goes dead after the first answer and stays open", &leftOutHub{holds: time.Second}, false, silent, repliesFor + hubRoundTrip},
		{"the line brings the late answer only after the window's end", &leftOutHub{holds: time.Second, letGo: 12 * time.Second}, false,
			"the connection to the hub brought 1 more after its end", 12 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			var err error
			var took time.Duration
			testwait.Bubble(t, func(t testing.TB) {
				nc, connectErr := nats.Connect(nats.DefaultURL, nats.InProcessServer(row.hub), nats.MaxReconnects(-1),
					nats.ReconnectWait(time.Second), nats.ReconnectJitter(0, 0))
				require.NoError(t, connectErr)
				defer nc.Close()
				if row.down {
					require.NoError(t, nc.ForceReconnect())
					synctest.Wait()
					require.Equal(t, nats.RECONNECTING, nc.Status())
				}
				start := time.Now()
				err = absentOnEveryMember(context.Background(), nc, StepCensus, repliesFor, leftOutStream, "the list leaves out "+leftOutStream)
				took = time.Since(start)
			})
			if row.says == "" {
				require.NoError(t, err)
			} else {
				requireUnknown(t, err, StepCensus, leftOutStream, row.says)
			}
			require.Equal(t, row.took, took, "the read ended with %v", err)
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
				nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(&leftOutHub{}), nats.NoReconnect())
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
