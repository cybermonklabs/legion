package writerhold

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const measureSubjects = "notifications.team.measure."

// notificationsConfig is ENVOY_NOTIFICATIONS as the topology table declares it, at replicas copies
// and with no byte limit, which a test hub has no room to reserve.
func notificationsConfig(t *testing.T, replicas int) nats.StreamConfig {
	t.Helper()
	rows := topology.Declared()
	i := slices.IndexFunc(rows, func(row topology.Store) bool { return row.Name() == bus.Stream })
	require.NotEqual(t, -1, i, "the table declares no %s", bus.Stream)
	config := rows[i].Config()
	config.Replicas, config.MaxBytes = replicas, -1
	return config
}

// newMeasureStack is a stack whose hub holds ENVOY_NOTIFICATIONS, empty, and the connection of a
// listener that writes it.
func newMeasureStack(t *testing.T) (*heldStack, *nats.Conn) {
	t.Helper()
	h := newHeldStack(t)
	h.changeNotifications(func(js nats.JetStreamContext) error {
		config := notificationsConfig(t, 3)
		_, err := js.AddStream(&config)
		return err
	})
	listener, _ := h.listener(holdtest.ListenerMachines[0])
	return h, listener
}

// changeNotifications runs change as the operator under a hold of no steps, which it then releases.
func (h *heldStack) changeNotifications(change func(js nats.JetStreamContext) error) {
	h.t.Helper()
	id, js := h.updateHold()
	require.NoError(h.t, change(js))
	h.s.Release(h.t, id)
}

// limitMessages sets ENVOY_NOTIFICATIONS' max_msg_size.
func (h *heldStack) limitMessages(size int) {
	h.t.Helper()
	h.changeNotifications(func(js nats.JetStreamContext) error {
		info, err := js.StreamInfo(bus.Stream)
		if err != nil {
			return err
		}
		info.Config.MaxMsgSize = int32(size)
		_, err = js.UpdateStream(&info.Config)
		return err
	})
}

// sizedMessage is a message on measureSubjects+name with one header of header bytes, or none, and a
// body of body bytes.
func sizedMessage(name string, header, body int) *nats.Msg {
	msg := &nats.Msg{Subject: measureSubjects + name, Data: bytes.Repeat([]byte("b"), body)}
	if header > 0 {
		msg.Header = nats.Header{"Measure-Test": {strings.Repeat("h", header)}}
	}
	return msg
}

// publish stores msgs in ENVOY_NOTIFICATIONS on conn and returns the last one's refusal.
func publish(t *testing.T, conn *nats.Conn, msgs ...*nats.Msg) (err error) {
	t.Helper()
	js, jsErr := conn.JetStream(nats.MaxWait(10 * time.Second))
	require.NoError(t, jsErr)
	for _, msg := range msgs {
		_, err = js.PublishMsg(msg, nats.RetryAttempts(40))
	}
	return err
}

func fourSmallMessages() []*nats.Msg {
	return []*nats.Msg{sizedMessage("a", 0, 10), sizedMessage("b", 0, 20), sizedMessage("c", 0, 40), sizedMessage("d", 0, 30)}
}

type measureResult struct {
	code           int
	stdout, stderr string
}

// measure runs `envoy-infra hold measure` in the stack under ctx.
func (h *heldStack) measure(ctx context.Context) measureResult {
	args := append([]string{actionMeasure, "--reason", "size the message limit", "--nats", h.s.Cluster.URL()}, commonArgs...)
	var stdout, stderr bytes.Buffer
	code := Command(ctx, args, &stdout, &stderr, h.d)
	h.t.Logf("envoy-infra hold measure: exit %d\nstdout: %sstderr: %s", code, stdout.String(), stderr.String())
	return measureResult{code, stdout.String(), stderr.String()}
}

// measurePaused starts measure under ctx and returns once its read is paused. resume lets it go on,
// and the test does so at its end and waits for the run to return.
func (h *heldStack) measurePaused(ctx context.Context, t *testing.T, paused <-chan struct{}, resume func()) <-chan measureResult {
	t.Helper()
	result, returned := make(chan measureResult, 1), make(chan struct{})
	go func() {
		defer close(returned)
		result <- h.measure(ctx)
	}()
	h.t.Cleanup(func() {
		resume()
		<-returned
	})
	testwait.UntilBeforeAnswer(t, "the read's paused delivery", "hold measure", result, func() (bool, bool) {
		select {
		case <-paused:
			return true, true
		default:
			return false, false
		}
	})
	return result
}

// requireMeasureEnded requires that the hold measure prepared has ended, never held, with measure's
// last entry in state, and returns that entry.
func (h *heldStack) requireMeasureEnded(state string) holdrecord.Operation {
	h.t.Helper()
	id := h.requireOnlyPrepared()
	require.Equal(h.t, holdrecord.WorkflowMeasure, h.journal(id).Workflow)
	require.Equal(h.t, []string{holdrecord.CommandMeasure + " " + holdrecord.StateIntent, holdrecord.CommandMeasure + " " + state}, h.journalCommands(id))
	return h.lastEntry(id)
}

// requireOnlyPrepared requires the row released and its hold's log to hold prepare and released alone.
func (h *heldStack) requireOnlyPrepared() string {
	h.t.Helper()
	row := h.row()
	require.Equal(h.t, natsgrant.OperatorPhaseReleased, row.Phase, "the measurement left its hold open")
	var phases string
	require.NoError(h.t, h.s.Broker.Pool.QueryRow(context.Background(),
		`select string_agg(phase, ' ' order by gen) from nats_hold_log where hold_id = $1`, row.HoldID).Scan(&phases))
	require.Equal(h.t, "prepare released", phases, "the phases of the measurement's hold")
	return row.HoldID
}

// relayOperator puts a relay between the operator and one server of the hub. take is handed each
// message the server sends, with its delivery sequence (0 for one no consumer delivers) and its
// header and body, which it may change in place, and answers how many times the operator gets it.
// cut closes the relay's connections.
func (h *heldStack) relayOperator(take func(delivery uint64, message []byte) int) (cut func()) {
	h.t.Helper()
	target, err := url.Parse(h.s.Cluster.Servers[0].URL())
	require.NoError(h.t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(h.t, err)
	var mu sync.Mutex
	var conns []net.Conn
	cut = func() {
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	}
	h.t.Cleanup(func() {
		_ = listener.Close()
		cut()
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target.Host)
			if err != nil {
				_ = client.Close()
				return
			}
			mu.Lock()
			conns = append(conns, client, server)
			mu.Unlock()
			go func() {
				_, _ = io.Copy(server, client)
				_ = server.Close()
			}()
			go relayDeliveries(client, server, take)
		}
	}()
	h.op.Connect = func(context.Context) (*nats.Conn, error) {
		nc, err := nats.Connect("nats://"+listener.Addr().String(), append(h.s.OperatorCredential(), nats.MaxReconnects(-1),
			nats.ReconnectWait(100*time.Millisecond), nats.Timeout(10*time.Second))...)
		if err == nil {
			h.t.Cleanup(nc.Close)
		}
		return nc, err
	}
	return cut
}

// relayDeliveries relays what server sends to client through take, each delivery only after the
// answer to its consumer's create, which the server can send later than the first of them.
func relayDeliveries(client, server net.Conn, take func(delivery uint64, message []byte) int) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	type sent struct {
		delivery      uint64
		line, message []byte
	}
	pass := func(s sent) error {
		copies := 1
		if len(s.message) > 0 {
			copies = take(s.delivery, s.message)
		}
		for range copies {
			if _, err := client.Write(slices.Concat(s.line, s.message)); err != nil {
				return err
			}
		}
		return nil
	}
	var early []sent
	answered := false
	lines := bufio.NewReader(server)
	for {
		line, message, fields, err := testnats.ReadMessage(lines, "MSG", "HMSG")
		if err != nil {
			return
		}
		next := []sent{{line: line, message: message}}
		if len(message) > 0 {
			if meta, err := (&nats.Msg{Reply: fields[3], Sub: &nats.Subscription{}}).Metadata(); err == nil {
				next[0].delivery = meta.Sequence.Consumer
			}
		}
		switch {
		case next[0].delivery > 0 && !answered:
			early = append(early, next[0])
			continue
		case bytes.Contains(message, []byte("consumer_create_response")):
			answered, next, early = true, append(next, early...), nil
		}
		for _, s := range next {
			if err := pass(s); err != nil {
				return
			}
		}
	}
}

// pauseAt relays the operator's connection and stops it at delivery, closing paused, until resume.
func (h *heldStack) pauseAt(delivery uint64) (paused <-chan struct{}, resume func()) {
	h.t.Helper()
	at, resumed := make(chan struct{}), make(chan struct{})
	resume = sync.OnceFunc(func() { close(resumed) })
	h.t.Cleanup(resume)
	h.relayOperator(func(d uint64, _ []byte) int {
		if d == delivery {
			close(at)
			<-resumed
		}
		return 1
	})
	return at, resume
}

var measuredLine = regexp.MustCompile(`^stream=ENVOY_NOTIFICATIONS messages=(\d+) first_seq=(\d+) last_seq=(\d+) largest_bytes=(\d+) largest_seq=(\d+)\n$`)

// The size printed is the one the stream's own limit counts: with max_msg_size at it the hub takes
// the largest message again, and at one less it refuses it. The first round's largest is a header
// block over a body of 10 bytes, beside a larger body; the second's a body stored with no header.
func TestHoldMeasurePrintsTheLargestMessageAsTheStreamsLimitCountsIt(t *testing.T) {
	h, listener := newMeasureStack(t)
	for _, round := range []struct {
		stored        []*nats.Msg
		largest       *nats.Msg
		messages, seq string
	}{
		{[]*nats.Msg{sizedMessage("small", 0, 20), sizedMessage("body", 0, 5000), sizedMessage("header", 6000, 10), sizedMessage("both", 100, 5200)},
			sizedMessage("header", 6000, 10), "4", "3"},
		{[]*nats.Msg{sizedMessage("bare", 0, 9000)}, sizedMessage("bare", 0, 9000), "6", "6"},
	} {
		h.limitMessages(-1)
		require.NoError(t, publish(t, listener, round.stored...))

		got := h.measure(context.Background())
		require.Zero(t, got.code)
		line := measuredLine.FindStringSubmatch(got.stdout)
		require.NotNil(t, line, "stdout is not the one measured line: %q", got.stdout)
		require.Equal(t, []string{round.messages, "1", round.messages, round.seq}, []string{line[1], line[2], line[3], line[5]})
		for _, secret := range []string{"hhhh", "bbbb", measureSubjects} {
			require.NotContains(t, got.stdout+got.stderr, secret, "the measurement printed a header value, a body or a subject")
		}
		require.Equal(t, map[string]string{"messages": round.messages, "first_seq": "1", "last_seq": round.messages, "largest_bytes": line[4], "largest_seq": round.seq},
			h.requireMeasureEnded(holdrecord.StateDone).Outputs)

		size, err := strconv.Atoi(line[4])
		require.NoError(t, err)
		h.limitMessages(size)
		require.NoError(t, publish(t, listener, round.largest), "max_msg_size %d refused the message measured at it", size)
		h.limitMessages(size - 1)
		var refused *nats.APIError
		require.ErrorAs(t, publish(t, listener, round.largest), &refused, "max_msg_size %d took the message measured at %d", size-1, size)
		require.Equal(t, nats.ErrorCode(10054), refused.ErrorCode)
	}
}

func TestHoldMeasureOfAnEmptyStreamNamesNoLargestMessage(t *testing.T) {
	h, _ := newMeasureStack(t)
	got := h.measure(context.Background())
	require.Zero(t, got.code)
	require.Equal(t, "stream=ENVOY_NOTIFICATIONS messages=0 first_seq=none last_seq=none largest_bytes=none largest_seq=none\n", got.stdout)
	require.Equal(t, map[string]string{"messages": "0"}, h.requireMeasureEnded(holdrecord.StateDone).Outputs)
}

// While the read waits for its last delivery, a listener connected before the hold writes a larger
// message and another connects. The read ends at the messages its consumer's creation counted, and
// the server then removes the consumer.
func TestHoldMeasureReadsWhileWritersWriteAndLeavesNoConsumer(t *testing.T) {
	h, listener := newMeasureStack(t)
	require.NoError(t, publish(t, listener, fourSmallMessages()...))
	paused, resume := h.pauseAt(4)
	done := h.measurePaused(context.Background(), t, paused, resume)

	row := h.row()
	require.Equal(t, natsgrant.OperatorPhasePrepare, row.Phase)
	require.True(t, h.listenerAdmitted(), "a listener was refused while the hold was prepared")
	require.NoError(t, publish(t, listener, sizedMessage("later", 0, 500)))
	js, err := listener.JetStream(nats.MaxWait(10 * time.Second))
	require.NoError(t, err)
	consumers := func() (infos []*nats.ConsumerInfo) {
		for info := range js.Consumers(bus.Stream) {
			infos = append(infos, info)
		}
		return infos
	}
	made := consumers()
	require.Len(t, made, 1)
	config := made[0].Config
	require.Equal(t, "hold-measure-"+row.HoldID, made[0].Name)
	require.Empty(t, config.Durable)
	require.Empty(t, config.FilterSubject)
	require.True(t, config.HeadersOnly)
	require.Equal(t, nats.AckNonePolicy, config.AckPolicy)

	resume()
	got := testwait.Receive(t, "the measurement", done)
	read := time.Now()
	require.Zero(t, got.code)
	require.Equal(t, "stream=ENVOY_NOTIFICATIONS messages=4 first_seq=1 last_seq=4 largest_bytes=40 largest_seq=3\n", got.stdout)
	h.requireMeasureEnded(holdrecord.StateDone)
	require.Zero(t, listener.Stats().Reconnects, "the hold disconnected a listener")
	testwait.Eventually(t, "the server removes the measurement's consumer", func() bool { return len(consumers()) == 0 })
	gone := time.Since(read)
	t.Logf("the consumer was gone %s after the read", gone)
	require.Less(t, gone, 15*time.Second)
}

// A read that is not whole prints no measurement, is UNKNOWN naming what was read, and ends its hold.
func TestHoldMeasureRefusesAReadThatIsNotWhole(t *testing.T) {
	h, listener := newMeasureStack(t)
	require.NoError(t, publish(t, listener, fourSmallMessages()...))
	var take atomic.Pointer[func(delivery uint64, message []byte) int]
	cut := h.relayOperator(func(delivery uint64, message []byte) int { return (*take.Load())(delivery, message) })
	for _, row := range []struct {
		name string
		take func(delivery uint64, message []byte) int
		says []string
	}{
		{"a delivery is lost", func(delivery uint64, _ []byte) int {
			if delivery == 2 {
				return 0
			}
			return 1
		}, []string{"read 1 of 4 messages", "missing 3", "delivery 3 came where delivery 2 was due"}},
		{"a delivery is repeated", func(delivery uint64, _ []byte) int {
			if delivery == 2 {
				return 2
			}
			return 1
		}, []string{"read 2 of 4 messages", "missing 2", "delivery 2 came where delivery 3 was due"}},
		{"a delivery has no size", func(delivery uint64, message []byte) int {
			if delivery == 3 {
				copy(message[bytes.Index(message, []byte(nats.MsgSize)):], "Nats-Msg-None")
			}
			return 1
		}, []string{"read 2 of 4 messages", "missing 2", "delivery 3 (sequence 3) has no Nats-Msg-Size"}},
		{"the connection is lost", func(delivery uint64, _ []byte) int {
			if delivery == 4 {
				cut()
			}
			return 1
		}, []string{"of 4 messages", "the connection to the hub was lost"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			take.Store(&row.take)
			got := h.measure(context.Background())
			require.Equal(t, 2, got.code)
			require.Empty(t, got.stdout, "a read that is not whole printed a measurement")
			require.Contains(t, got.stderr, "UNKNOWN measure: ")
			for _, says := range row.says {
				require.Contains(t, got.stderr, says)
			}
			require.Contains(t, h.requireMeasureEnded(holdrecord.StateStop).Outputs["reason"], row.says[0])
		})
	}

	t.Run("the last delivery never comes", func(t *testing.T) {
		lost := func(delivery uint64, _ []byte) int {
			if delivery == 4 {
				return 0
			}
			return 1
		}
		take.Store(&lost)
		id := h.s.Prepare(t, holdrecord.WorkflowMeasure)
		_, err := readLargest(context.Background(), h.op, id, 2*time.Second)
		require.ErrorContains(t, err, "read 3 of 4 messages")
		require.ErrorContains(t, err, "the read's 2s limit passed")
		whole := func(uint64, []byte) int { return 1 }
		take.Store(&whole)
		read, err := readLargest(context.Background(), h.op, id+"-whole", testMeasureWithin)
		require.NoError(t, err, "control: the same read with every delivery")
		require.Equal(t, 40, read.LargestBytes)
	})
}

const testMeasureWithin = 30 * time.Second

// The hub closes a client it owes more than max_pending, here a fifth of the stream's headers, which
// a consumer with no rate limit is sent far ahead of its reader.
func TestHoldMeasureReadsMoreThanTheHubMayOweIt(t *testing.T) {
	const messages, header = 28000, 1500
	_, hub := testnats.StartConfig(t, "jetstream {}\nmax_pending: 8388608\n", nil, true)
	conn := testnats.Connect(t, hub)
	js, err := conn.JetStream(nats.PublishAsyncMaxPending(4096), nats.MaxWait(10*time.Second))
	require.NoError(t, err)
	config := notificationsConfig(t, 1)
	_, err = js.AddStream(&config)
	require.NoError(t, err)
	for range messages {
		_, err := js.PublishMsgAsync(sizedMessage("load", header, 1), nats.StallWait(testMeasureWithin))
		require.NoError(t, err)
	}
	testwait.Receive(t, "the stored messages", js.PublishAsyncComplete())

	read, err := readLargest(context.Background(), &Operator{Connect: func(context.Context) (*nats.Conn, error) {
		return nats.Connect(hub, nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	}}, "load", testMeasureWithin)
	require.NoError(t, err)
	require.Equal(t, uint64(messages), read.Messages)
}

// Every way the run ends early ends its hold too: a signal during the read, a signal while the
// broker moves the row to prepare, and that move's answer lost.
func TestHoldMeasureEndsItsHoldWhenItIsInterrupted(t *testing.T) {
	h, listener := newMeasureStack(t)
	require.NoError(t, publish(t, listener, fourSmallMessages()...))
	connect := h.op.Connect

	t.Run("SIGTERM during the read", func(t *testing.T) {
		paused, resume := h.pauseAt(4)
		defer func() { h.op.Connect = connect }()
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer stop()
		done := h.measurePaused(ctx, t, paused, resume)
		require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))
		got := testwait.Receive(t, "the interrupted measurement", done)
		resume()
		require.Equal(t, 2, got.code)
		require.Empty(t, got.stdout)
		require.Contains(t, got.stderr, "of 4 messages")
		h.requireMeasureEnded(holdrecord.StateStop)
	})

	// prepared answers the first move to prepare with answer, once the broker has made it.
	prepared := func(answer func(w http.ResponseWriter, moved *httptest.ResponseRecorder)) {
		var once sync.Once
		h.s.Broker.Intercept(func(w http.ResponseWriter, req *http.Request) bool {
			if req.Method != http.MethodPut || req.URL.Path != "/v1/nats-hold" {
				return false
			}
			moved := false
			once.Do(func() {
				body, err := io.ReadAll(req.Body)
				var move struct {
					Phase natsgrant.OperatorPhase `json:"phase"`
				}
				if err != nil || json.Unmarshal(body, &move) != nil || move.Phase != natsgrant.OperatorPhasePrepare {
					panic(fmt.Sprintf("the measurement's first move is no prepare: %s (%v)", body, err))
				}
				settled := req.WithContext(context.WithoutCancel(req.Context()))
				settled.Body = io.NopCloser(bytes.NewReader(body))
				recorder := httptest.NewRecorder()
				h.s.Broker.Routes().ServeHTTP(recorder, settled)
				answer(w, recorder)
				moved = true
			})
			return moved
		})
	}
	defer h.s.Broker.Intercept(nil)

	t.Run("a signal while the broker moves the row to prepare", func(t *testing.T) {
		ctx, interrupt := context.WithCancel(context.Background())
		defer interrupt()
		prepared(func(w http.ResponseWriter, moved *httptest.ResponseRecorder) {
			interrupt()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(moved.Code)
			_, _ = w.Write(moved.Body.Bytes())
		})
		got := h.measure(ctx)
		require.NotZero(t, got.code)
		require.Empty(t, got.stdout)
		h.requireOnlyPrepared()
	})

	t.Run("the move's answer is lost", func(t *testing.T) {
		before := h.row().HoldID
		prepared(func(w http.ResponseWriter, _ *httptest.ResponseRecorder) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		})
		got := h.measure(context.Background())
		require.NotZero(t, got.code)
		require.Empty(t, got.stdout)
		require.NotEqual(t, before, h.requireOnlyPrepared(), "the broker made no hold, so the row proves nothing")
	})
}

// The read is prepare's alone: under the released grant the hub refuses its consumer's create, and
// under prepare the same call reads the stream.
func TestHoldMeasureIsRefusedUnderTheReleasedGrant(t *testing.T) {
	h, listener := newMeasureStack(t)
	require.NoError(t, publish(t, listener, fourSmallMessages()...))
	_, err := readLargest(context.Background(), h.op, "released", testMeasureWithin)
	require.ErrorContains(t, err, `Permissions Violation for Publish to "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.hold-measure-released"`)
	js, err := listener.JetStream(nats.MaxWait(10 * time.Second))
	require.NoError(t, err)
	for name := range js.ConsumerNames(bus.Stream) {
		t.Errorf("the refused read made consumer %s", name)
	}

	id := h.s.Prepare(t, holdrecord.WorkflowMeasure)
	read, err := readLargest(context.Background(), h.op, id, testMeasureWithin)
	require.NoError(t, err, "control: the read under prepare")
	require.Equal(t, uint64(4), read.Messages)
}

// The row of a measure hold never reaches held, where every writer is refused.
func TestHoldAMeasureHoldIsNeverSet(t *testing.T) {
	h := newHeldStack(t)
	id := h.s.Prepare(t, holdrecord.WorkflowMeasure)
	_, err := h.s.Records.Admit(context.Background(), id, holdrecord.Request{Command: holdrecord.CommandSet}, nil)
	require.ErrorIs(t, err, holdrecord.ErrNotAdmitted)
	for _, args := range [][]string{{actionPrepare, "--workflow", "measure"}, {actionSet, "--workflow", "measure"}} {
		code, _, stderr := h.run(append(args, "--reason", "a measure hold by hand")...)
		require.Equal(t, 2, code)
		require.Contains(t, stderr, `--workflow "measure" is not one of`)
	}
	code, _, _ := h.run(actionAbort, "--hold", id, "--reason", "end the measure hold")
	require.Zero(t, code)
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
}

func TestHoldMeasureTakesOnlyItsOwnFlags(t *testing.T) {
	for _, row := range []struct {
		args []string
		says string
	}{
		{[]string{"--nats", "nats://hub.holdtest:4222"}, "--reason is required"},
		{[]string{"--reason", "r"}, "--nats is required"},
		{[]string{"--reason", "r", "--nats", "nats://hub.holdtest:4222", "--hold", "h"}, "--hold is not taken"},
		{[]string{"--reason", "r", "--nats", "nats://hub.holdtest:4222", "--workflow", "cutover"}, "--workflow is not taken"},
	} {
		var stdout, stderr bytes.Buffer
		deps := Deps{Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
			return nil, errors.New("the broker's routes, which a usage error never opens")
		}}
		code := Command(context.Background(), append(append([]string{actionMeasure}, row.args...), commonArgs...), &stdout, &stderr, deps)
		require.Equal(t, 2, code, "%v: %s", row.args, stderr.String())
		require.Contains(t, stderr.String(), "envoy-infra hold measure: ")
		require.Contains(t, stderr.String(), row.says)
	}
}
