package bus

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Run go test -count=1 -run '^TestRoomReplyShapes$' ./internal/bus/ -args -capture-room-replies
// from packages/envoy to capture the messages the server delivers to the reply subscription.
var captureRoomReplies = flag.Bool("capture-room-replies", false, "write live NATS room reply fixtures")

type roomReplyFixture struct {
	Subject string      `json:"subject"`
	Header  nats.Header `json:"header"`
	Data    []byte      `json:"data"`
}

func TestRoomReplyShapes(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	requester, err := nats.Connect(url)
	require.NoError(t, err)
	t.Cleanup(requester.Close)
	responder, err := nats.Connect(url)
	require.NoError(t, err)
	t.Cleanup(responder.Close)

	const subject = "dispatch.rooms.doc-1.query"
	const reply = subject + ".CrTrSCWZi3mOIiR4gTSzNz"
	for _, row := range []struct {
		name string
		body []byte // nil means no subscription; []byte{} means an empty reply.
	}{
		{"reply", []byte("ok")},
		{"empty-reply", []byte{}},
		{"no-responders", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			answers := make(chan *nats.Msg, 1)
			sub, err := requester.ChanSubscribe(reply, answers)
			require.NoError(t, err)
			defer func() { require.NoError(t, sub.Unsubscribe()) }()
			if row.body != nil {
				queries, err := responder.SubscribeSync(subject)
				require.NoError(t, err)
				t.Cleanup(func() {
					require.NoError(t, queries.Unsubscribe())
					require.NoError(t, responder.Flush())
				})
				require.NoError(t, responder.Flush())
				require.NoError(t, requester.PublishRequest(subject, reply, []byte("query")))
				query, err := queries.NextMsg(2 * time.Second)
				require.NoError(t, err)
				require.NoError(t, query.Respond(row.body))
			} else {
				require.NoError(t, requester.PublishRequest(subject, reply, []byte("query")))
			}
			// NextMsg would translate status 503 to an error; the channel gives us the frame.
			answer := testwait.Receive(t, "the raw room reply", answers)
			got := roomReplyFixture{answer.Subject, answer.Header, append([]byte{}, answer.Data...)}
			if *captureRoomReplies {
				dir := filepath.Join("testdata", "room-replies")
				require.NoError(t, os.MkdirAll(dir, 0o755))
				raw, err := json.MarshalIndent(got, "", "  ")
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(dir, row.name+".json"), append(raw, '\n'), 0o644))
				return
			}
			raw, err := os.ReadFile(filepath.Join("testdata", "room-replies", row.name+".json"))
			require.NoError(t, err)
			var want roomReplyFixture
			require.NoError(t, json.Unmarshal(raw, &want))
			require.Equal(t, want, got)

			read := 0
			done, err := readRoomReply(&nats.Msg{Subject: want.Subject, Header: want.Header, Data: want.Data}, func(message RoomMessage) bool {
				read++
				require.Equal(t, want.Subject, message.Subject)
				require.Equal(t, row.body, message.Data)
				return true
			})
			if row.body == nil {
				require.ErrorIs(t, err, ErrNoResponders)
				require.Zero(t, read)
			} else {
				require.NoError(t, err)
				require.True(t, done)
				require.Equal(t, 1, read)
			}
		})
	}
}

func TestRoomSubjectGrammar(t *testing.T) {
	t.Parallel()
	const subject = "dispatch.rooms.a.b"
	for _, row := range []struct {
		input                   string
		subject, pattern, reply bool
	}{
		{subject, true, true, false},
		{"dispatch.rooms.doc-1.q%é", true, true, false},
		{"dispatch.rooms.a.*", false, true, false},
		{"dispatch.rooms.*.b", false, true, false},
		{"dispatch.rooms.*.*", false, true, false},
		{subject + ".CrTrSCWZi3mOIiR4gTSzNz", false, false, true},
		{"dispatch.rooms..b", false, false, false},
		{"dispatch.rooms.a.", false, false, false},
		{"dispatch.rooms.a..b", false, false, false},
		{"dispatch.rooms.a.b ", false, false, false},
		{"dispatch.rooms.a\u00a0.b", false, false, false},
		{"dispatch.rooms.a.\x00", false, false, false},
		{"dispatch.rooms.a.\u0085", false, false, false},
		{"dispatch.rooms.a\xff.b", false, false, false},
		{"dispatch.rooms.a.b\xff", false, false, false},
		{"dispatch.rooms.a.>", false, false, false},
		{"dispatch.rooms.a>.b", false, false, false},
		{"dispatch.rooms.a*.b", false, false, false},
		{"dispatch.rooms.a", false, false, false},
		{subject + ".c.d", false, false, false},
		{subject + ".*", false, false, false},
		{subject + ".>", false, false, false},
		{subject + ".", false, false, false},
		{subject + ".x ", false, false, false},
		{subject + ".\x7f", false, false, false},
		{subject + ".r\xff", false, false, false},
		{"dispatch.roomsx.a.b", false, false, false},
		{"dispatch.room.a.b", false, false, false},
		{"notifications.a.b", false, false, false},
		{"", false, false, false},
	} {
		t.Run(row.input, func(t *testing.T) {
			require.Equal(t, row.subject, validRoomSubject(row.input, false), "subject")
			require.Equal(t, row.pattern, validRoomSubject(row.input, true), "pattern")
			require.Equal(t, row.reply, validRoomReply(subject, row.input), "reply")
		})
	}
	require.False(t, validRoomReply(subject, "dispatch.rooms.a.c.r1"))
	built, err := RoomSubject("doc-1", "q%é")
	require.NoError(t, err)
	require.Equal(t, "dispatch.rooms.doc-1.q%é", built)
	built, err = RoomPattern("*", "*")
	require.NoError(t, err)
	require.Equal(t, "dispatch.rooms.*.*", built)
	_, err = RoomSubject("*", "query")
	require.ErrorIs(t, err, ErrNotRoomSubject)
	_, err = RoomSubject("doc\xff", "query")
	require.ErrorIs(t, err, ErrNotRoomSubject)
	_, err = RoomPattern("doc-1", ">")
	require.ErrorIs(t, err, ErrNotRoomSubject)
}

func TestARoomSubscriptionIsBoundAgainOnAReplacedConnection(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	publisher := testnats.Connect(t, url)
	t.Cleanup(publisher.Close)
	closed, replace := make(chan struct{}), make(chan struct{})
	client, err := ConnectOwningStream([]string{url}, answered(t, WithClosedHook(func() {
		select {
		case <-closed: // Later closes, including cleanup, need no hold.
		default:
			close(closed)
			select {
			case <-replace:
			case <-t.Context().Done():
			}
		}
	}))...)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	rooms := NewRooms(client)
	t.Cleanup(func() { _ = rooms.Close() })

	const subject, stoppedSubject = "dispatch.rooms.doc-1.relay", "dispatch.rooms.doc-2.relay"
	var published, last atomic.Uint64
	started, publisherDone := make(chan error, 1), make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		data := make([]byte, 1024)
		for number := uint64(1); ; number++ {
			binary.BigEndian.PutUint64(data, number)
			if err := publisher.Publish(subject, data); err != nil {
				if number == 1 {
					started <- err
				}
				publisherDone <- err
				return
			}
			published.Store(number)
			if number == 1 {
				started <- publisher.Flush()
			}
			select {
			case <-ctx.Done():
				publisherDone <- nil
				return
			case <-ticker.C:
			}
		}
	}()
	require.NoError(t, testwait.Receive(t, "a message published before the bind", started))

	bound := RoomQueueBound{Messages: 8, Bytes: 1 << 20}
	sub, err := rooms.Subscribe(subject, bound, func(message RoomMessage) {
		number := binary.BigEndian.Uint64(message.Data)
		if previous := last.Swap(number); previous >= number {
			t.Errorf("message %d followed %d; want strictly increasing numbers", number, previous)
		}
		time.Sleep(5 * time.Millisecond) // Work on each delivery long enough to fill the queue.
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, sub.Close())
		testwait.Receive(t, "the room handler to stop", sub.Done())
	})
	stopped, err := rooms.Subscribe(stoppedSubject, bound, func(RoomMessage) {}, nil)
	require.NoError(t, err)
	checkBound := func() {
		t.Helper()
		require.LessOrEqual(t, sub.PeakRetained().QueueMessages, bound.Messages)
		require.LessOrEqual(t, sub.PeakRetained().QueueBytes, bound.Bytes)
		require.LessOrEqual(t, sub.Retained().ChannelMessages, bound.Messages)
	}
	testwait.Eventually(t, "room deliveries on the original connection", func() bool {
		checkBound()
		return last.Load() >= 20
	})
	old := client.Connection()
	old.Close()
	testwait.Receive(t, "the closed connection before recovery", closed)
	require.NoError(t, stopped.Close())
	checkBound()
	close(replace)
	next := testwait.Until(t, "a replacement room connection", func() (*nats.Conn, bool) {
		checkBound()
		conn := client.Connection()
		return conn, conn != nil && conn != old
	})
	require.NoError(t, next.Flush())
	after := published.Load()
	testwait.Eventually(t, "room deliveries published after replacement", func() bool {
		checkBound()
		return last.Load() > after
	})
	cancel()
	require.NoError(t, testwait.Receive(t, "the publisher to stop", publisherDone))
	_, err = publisher.Request(stoppedSubject, nil, 2*time.Second)
	require.ErrorIs(t, err, nats.ErrNoResponders)
}
