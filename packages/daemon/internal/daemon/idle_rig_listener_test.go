package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type idleRigListener struct {
	t      *testing.T
	url    string
	socket *os.File
	logs   string
	cmd    *exec.Cmd
	port   int
	stop   func()
}

const idleRigAgentWait = 10 * time.Second

type idleRigAckWatch struct {
	conn        *nats.Conn
	acks, naked *nats.Subscription
	ctx         context.Context
}

func idleRigWatchAcks(t *testing.T, r *idleWakeRig, consumer string) idleRigAckWatch {
	t.Helper()
	ctx := testwait.Context(t)
	conn := testnats.Connect(t, r.natsURL)
	acks, err := conn.SubscribeSync("$JS.ACK.ENVOY_NOTIFICATIONS." + consumer + ".>")
	if err != nil {
		t.Fatal(err)
	}
	naked, err := conn.SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.MSG_NAKED.ENVOY_NOTIFICATIONS." + consumer)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	return idleRigAckWatch{conn: conn, acks: acks, naked: naked, ctx: ctx}
}

func (w idleRigAckWatch) answer(t *testing.T, what string, matches func(*nats.Msg, *nats.MsgMetadata) bool) (*nats.Msg, *nats.MsgMetadata) {
	t.Helper()
	for {
		ack, err := w.acks.NextMsgWithContext(w.ctx)
		if err != nil {
			t.Fatalf("wait for %s: %v", what, err)
		}
		meta, err := (&nats.Msg{Reply: ack.Subject, Sub: ack.Sub}).Metadata()
		if err != nil {
			t.Fatalf("decode answer to %s: %v", what, err)
		}
		if matches(ack, meta) {
			return ack, meta
		}
	}
}

func (w idleRigAckWatch) redeliver(t *testing.T, ack *nats.Msg, meta *nats.MsgMetadata) {
	t.Helper()
	for {
		event, err := w.naked.NextMsgWithContext(w.ctx)
		if err != nil {
			t.Fatalf("JetStream did not accept delayed NAK %s: %v", ack.Subject, err)
		}
		var advisory struct {
			StreamSeq  uint64 `json:"stream_seq"`
			Deliveries uint64 `json:"deliveries"`
		}
		if err := json.Unmarshal(event.Data, &advisory); err != nil {
			t.Fatalf("decode JetStream's NAK advisory: %v", err)
		}
		if advisory.StreamSeq == meta.Sequence.Stream && advisory.Deliveries == meta.NumDelivered {
			break
		}
	}
	if err := w.conn.Publish(ack.Subject, []byte("-NAK")); err != nil {
		t.Fatalf("request redelivery of %s: %v", ack.Subject, err)
	}
	if err := w.conn.FlushWithContext(w.ctx); err != nil {
		t.Fatalf("flush redelivery request for %s: %v", ack.Subject, err)
	}
}

func idleRigRequireNAK(t *testing.T, ack *nats.Msg, delay time.Duration) {
	t.Helper()
	payload, ok := bytes.CutPrefix(ack.Data, []byte("-NAK "))
	var deferred struct {
		Delay time.Duration `json:"delay"`
	}
	if !ok || json.Unmarshal(payload, &deferred) != nil || deferred.Delay != delay {
		t.Fatalf("JetStream answer %s = %q, want a %s delayed NAK", ack.Subject, ack.Data, delay)
	}
}

func idleRigAdvanceListenerWait(t *testing.T, watch idleRigAckWatch, rig *idleWakeRig, session, event string, delays ...time.Duration) {
	t.Helper()
	stream, err := rig.js.Stream(watch.ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	ack, meta := watch.answer(t, "the listener's first answer to "+event, func(ack *nats.Msg, meta *nats.MsgMetadata) bool {
		if meta.NumDelivered != 1 || bytes.Equal(ack.Data, []byte("+WPI")) {
			return false
		}
		message, err := stream.GetMsg(watch.ctx, meta.Sequence.Stream)
		if err != nil {
			t.Fatalf("read the listener's answered stream message %d: %v", meta.Sequence.Stream, err)
		}
		if message.Subject != idleRigAgentSubjectPrefix+session {
			return false
		}
		var item listenerwire.Envelope
		return json.Unmarshal(message.Data, &item) == nil && item.EventID == event
	})
	if bytes.Equal(bytes.TrimSpace(ack.Data), []byte("+ACK")) && idleRigCapRefused(t, rig, session, event) {
		return
	}
	for _, delay := range delays {
		if payload, ok := bytes.CutPrefix(ack.Data, []byte("-NAK ")); ok {
			var requested struct {
				Delay time.Duration `json:"delay"`
			}
			if json.Unmarshal(payload, &requested) == nil && requested.Delay == delay {
				watch.redeliver(t, ack, meta)
				return
			}
		}
	}
	t.Fatalf("listener answer for %s of %s = %q, want a delayed NAK for one of %v", event, session, ack.Data, delays)
}

func startIdleRigListener(t *testing.T, natsURL, machine string, env ...string) *idleRigListener {
	t.Helper()
	socket, port := heldSocket(t)
	return startIdleRigListenerOn(t, natsURL, machine, socket, port, env...)
}

func idleRigListenerOrigin(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}

func startIdleRigListenerOn(t *testing.T, natsURL, machine string, socket *os.File, port int, env ...string) *idleRigListener {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	testbuild.ProvisionFixtureBuckets(t, natsURL)
	home := testtmp.Dir(t, "listener.log")
	logs := filepath.Join(home, "listener.log")
	file, err := os.Create(logs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		tail, omitted, err := idleRigLogTail(logs)
		switch {
		case err != nil:
			t.Logf("the Envoy listener's log %s could not be read back: %v", logs, err)
		case tail == "":
			t.Logf("the Envoy listener's log %s is empty: the listener wrote nothing to it", logs)
		case omitted > 0:
			t.Logf("the Envoy listener's log %s, its last %d bytes, %d earlier bytes left out:\n%s", logs, len(tail), omitted, tail)
		default:
			t.Logf("the Envoy listener's log %s, whole, %d bytes:\n%s", logs, len(tail), tail)
		}
	})
	t.Cleanup(func() { _ = file.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary)
	cmd.Dir = home

	cmd.Env = append(append(append(os.Environ(),
		"HOME="+home, "PORT="+fmt.Sprint(port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_LISTEN_FD=3",
		"ENVOY_MACHINE_ID="+machine, "NATS_URLS="+natsURL,
		"ENVOY_UNPLACEABLE_RETRY_WINDOW="+idleRigAgentWait.String()), sharedScratchBroker().listenerEnv(idleRigListenerOrigin(port))...), env...)

	cmd.ExtraFiles = []*os.File{socket}
	cmd.Stdout, cmd.Stderr = file, file
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start the Envoy listener: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cmd.Wait()
	}()
	l := &idleRigListener{t: t, url: idleRigListenerOrigin(port), socket: socket, logs: logs, cmd: cmd, port: port}

	var once sync.Once
	l.stop = func() {
		once.Do(func() {
			cancel()
			pid := cmd.Process.Pid
			testwait.Until(t, fmt.Sprintf("the Envoy listener (pid %d) to end after its kill (the reading is its state in /proc)", pid), func() (string, bool) {
				select {
				case <-done:
					return "ended", true
				default:
					return idleRigProcessState(pid), false
				}
			})
		})
	}
	t.Cleanup(l.stop)
	idleRigEventually(t, "the Envoy listener answering /healthz healthy", func() bool {
		replies, cancelReplies := replyContext(t)
		defer cancelReplies()
		request, err := http.NewRequestWithContext(replies, http.MethodGet, l.url+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var body struct {
			Status string `json:"status"`
		}
		if json.NewDecoder(response.Body).Decode(&body) != nil {
			return false
		}
		return body.Status == "healthy"
	})
	return l
}

func (l *idleRigListener) publishesTo(topics ...string) []string {
	var lines []string
	for line := range strings.SplitSeq(l.log(), "\n") {
		var entry struct {
			Msg   string `json:"msg"`
			Topic string `json:"topic"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == "listener publish" && slices.Contains(topics, entry.Topic) {
			lines = append(lines, line)
		}
	}
	return lines
}

func (l *idleRigListener) publishEvents(topic string, status int, credential string) []string {
	var events []string
	for line := range strings.SplitSeq(l.log(), "\n") {
		var entry struct {
			Msg        string `json:"msg"`
			Topic      string `json:"topic"`
			EventID    string `json:"event_id"`
			Status     int    `json:"status"`
			Credential string `json:"credential"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == "listener publish" && entry.Topic == topic &&
			entry.Status == status && entry.Credential == credential && entry.EventID != "" && !slices.Contains(events, entry.EventID) {
			events = append(events, entry.EventID)
		}
	}
	return events
}

const idleRigReceiptLine = "listener sent the receipt of a role message its holder's session took"

func (l *idleRigListener) receiptsSent(holder string) []string {
	var sent []string
	for line := range strings.SplitSeq(l.log(), "\n") {
		var entry struct {
			Msg     string `json:"msg"`
			Holder  string `json:"holder"`
			Receipt string `json:"receipt"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == idleRigReceiptLine && entry.Holder == holder {
			sent = append(sent, entry.Receipt)
		}
	}
	return sent
}

func (l *idleRigListener) log() string {
	read, err := os.ReadFile(l.logs)
	if err != nil {
		return "(the listener's log could not be read: " + err.Error() + ")"
	}
	return string(read)
}

func idleRigProcessState(pid int) string {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return fmt.Sprintf("/proc/%d/status: %v", pid, err)
	}
	state := "no State line"
	for line := range strings.SplitSeq(string(status), "\n") {
		if strings.HasPrefix(line, "State:") {
			state = strings.TrimSpace(line)
		}
	}
	wchan, err := os.ReadFile(fmt.Sprintf("/proc/%d/wchan", pid))
	if err != nil {
		return state
	}
	return state + ", wchan " + string(wchan)
}

func (l *idleRigListener) publish(body map[string]any) (int, string) {
	l.t.Helper()
	return l.stored("/v1/messages/publish", body)
}

func (l *idleRigListener) send(body map[string]any) (int, string) {
	l.t.Helper()
	return l.stored("/v1/messages/send", body)
}

func (l *idleRigListener) stored(path string, body map[string]any) (int, string) {
	l.t.Helper()
	var status int
	var answer string
	testwait.Holds(testwait.Remaining(l.t), testwait.Poll, func() bool {
		status, answer = l.call(path, body)
		return status != http.StatusServiceUnavailable || !strings.Contains(answer, `"code":"maybe_stored"`)
	})
	return status, answer
}

func (l *idleRigListener) freeClaims(session string) (int, string) {
	l.t.Helper()
	replies, cancelReplies := replyContext(l.t)
	defer cancelReplies()
	request, err := http.NewRequestWithContext(replies, http.MethodDelete, l.url+"/v1/interests/"+session, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	return l.answer(request)
}

func (l *idleRigListener) call(path string, body map[string]any) (int, string) {
	l.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		l.t.Fatal(err)
	}
	replies, cancelReplies := replyContext(l.t)
	defer cancelReplies()
	request, err := http.NewRequestWithContext(replies, http.MethodPost, l.url+path, bytes.NewReader(encoded))
	if err != nil {
		l.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	return l.answer(request)
}

func (l *idleRigListener) answer(request *http.Request) (int, string) {
	l.t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		l.t.Fatalf("%s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		l.t.Fatal(err)
	}
	return response.StatusCode, string(read)
}
