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

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// idleRigListener is the real Envoy listener of packages/envoy/cmd/listener, supplied by
// testbuild.EnvoyBinary and run as its own process for the rig: the one component that
// sees a message published to a role topic no live session holds and a message sent to the agent
// subject of a session that is gone, and reports both to the daemon on notifications.legion.wake.
//
// It is started the way scripts/e2e/envoy-session-delivery.sh starts one — a build of this
// checkout's cmd/listener, on a server fixturebuckets gave the buckets a listener copies, then
// PORT, ENVOY_LISTEN_HOST, ENVOY_MACHINE_ID, NATS_URLS and a HOME of its own, waited on until
// /healthz says healthy — but on a listening socket the test holds from the listener's first start
// until the test ends, handed to each start as ENVOY_LISTEN_FD, so no other program can take the
// port before the first start or between a stop and the next. The rig adds two other settings of
// its own: its agent wait (idleRigAgentWait), and the package broker's settings at the socket's
// origin (scratchBroker.listenerEnv), so the listener checks a broker token where a caller presents
// one, as a daemon on useScratchBrokerListener does, and serves a request that presents none,
// since no ENVOY_API_TOKEN asks for one.
type idleRigListener struct {
	t   *testing.T
	url string
	// ctx bounds every request the rig makes of the listener (replyContext, cancelled when the
	// test ends).
	ctx context.Context
	// socket is the test's descriptor of the listening socket on port, which each start inherits
	// as ENVOY_LISTEN_FD.
	socket *os.File
	logs   string
	cmd    *exec.Cmd
	port   int
	stop   func()
}

// idleRigAgentWait is the rig listener's ENVOY_UNPLACEABLE_RETRY_WINDOW: how long the listener
// waits before it reports the wake of a message stored for a session with no record
// (cmd/listener's noRecordAgentDelivery). The listener's default is 60 seconds. At ten seconds,
// the wake report of a pod woken only by that report, as a message routed straight onto the
// stream wakes one, comes ten seconds after the message rather than a minute after it, and the
// pod comes back after its launch on top of that. The held-stop pod's stop lasts longer than this
// wait (idleRigStopDelay), so the listener's report of its stored copy comes during the release,
// as the send route's report does.
const idleRigAgentWait = 10 * time.Second

// startIdleRigListener runs a listener of machine id against natsURL until t ends, and returns it
// once /healthz answers healthy. env is each NAME=VALUE the listener is started with beside the
// rig's own, such as the session windows a test shortens.
func startIdleRigListener(t *testing.T, natsURL, machine string, env ...string) *idleRigListener {
	t.Helper()
	socket, port := heldSocket(t)
	return startIdleRigListenerOn(t, natsURL, machine, socket, port, env...)
}

// idleRigListenerOrigin is the origin a listener on the socket the test holds at port answers at:
// the URL every caller of the rig reaches it by, and the ENVOY_PUBLIC_URL a broker token's DPoP
// proof names (scratchBroker.listenerEnv). The listener checks each proof's URL against that
// setting alone, so the two must be one string, and a start on the same socket keeps both.
func idleRigListenerOrigin(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}

// startIdleRigListenerOn is startIdleRigListener on the socket the test holds, listening on port,
// so a listener restarted mid-test comes back where every URL already handed out reaches it.
func startIdleRigListenerOn(t *testing.T, natsURL, machine string, socket *os.File, port int, env ...string) *idleRigListener {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	testbuild.ProvisionFixtureBuckets(t, natsURL)
	// The listener's HOME is also where it runs, and the only path the test writes under it is
	// the log below.
	home := testtmp.Dir(t, "listener.log")
	logs := filepath.Join(home, "listener.log")
	file, err := os.Create(logs)
	if err != nil {
		t.Fatal(err)
	}
	// A test that fails prints the end of this listener's log, as it prints the daemon's
	// (idleWakeRig.logFile), so a failure the listener caused shows its cause. The cleanup is
	// registered before the two that close the file and stop the process, so it runs after them
	// and the log holds the listener's shutdown too. It runs before the removal of the directory
	// that holds the log, which testtmp.Dir registered first.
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
	// What the caller names comes after the rig's own, so it takes the place of any of them it
	// names again. The broker's settings name the socket's own origin, so the URL a proof names is
	// the URL every caller reaches this listener at, at this start and every start after it.
	cmd.Env = append(append(append(os.Environ(),
		"HOME="+home, "PORT="+fmt.Sprint(port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_LISTEN_FD=3",
		"ENVOY_MACHINE_ID="+machine, "NATS_URLS="+natsURL,
		"ENVOY_UNPLACEABLE_RETRY_WINDOW="+idleRigAgentWait.String()), sharedScratchBroker().listenerEnv(idleRigListenerOrigin(port))...), env...)
	// ExtraFiles' first entry is the listener's descriptor 3. The test keeps its own descriptor of
	// the socket open, so the port stays held while no listener runs.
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
	// Every request the rig makes of the listener carries replyContext's context and no timeout of
	// the rig's own, so a listener a loaded machine answers late is answered, and a poll that asks
	// the listener as it gives up, no later than 30 s before the test binary's deadline, still has
	// its answer.
	replies, cancelReplies := replyContext(t)
	t.Cleanup(cancelReplies)
	l := &idleRigListener{t: t, url: idleRigListenerOrigin(port), ctx: replies, socket: socket, logs: logs, cmd: cmd, port: port}
	// The stop kills the process (exec's default Cancel, SIGKILL) and returns only once it has
	// ended, so its NATS clients are gone before the test's server checks that it holds none
	// (testnats' leak check). It waited a fixed 15 s before, and on a loaded machine (load5 1,100
	// to 2,000) a killed listener had not ended when that span did: the stop returned, the leak
	// check found the listener's clients still on the server, and the next test to take the server
	// failed for them. A SIGKILL cannot be caught, so only the kernel can make a killed process end
	// late, and the wait is the shared one: its failure names the process's state.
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
		request, err := http.NewRequestWithContext(l.ctx, http.MethodGet, l.url+"/healthz", nil)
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

// publishesTo returns the caller records for publishes to any of topics.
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

// publishEvents is the event id of each message the listener logged answering a publish to topic
// with status under credential, oldest first: the listener's own record of what it answered each
// request, which a row the daemon still holds does not say.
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

// idleRigReceiptLine is the line the listener logs once the stream has stored the take receipt of
// a role message whose holder's session answered the frame done (cmd/listener's
// roleReceiptStoredLine). A listener built before take receipts logs none.
const idleRigReceiptLine = "listener sent the receipt of a role message its holder's session took"

// receiptsSent is the id of each take receipt the listener logged storing for a role message that
// holder's session took: the receipt's dedupe key on the daemon's report subject.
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

// log is the listener's own output so far, which a test reads its request lines from
// (publishesTo, publishEvents, receiptsSent).
func (l *idleRigListener) log() string {
	read, err := os.ReadFile(l.logs)
	if err != nil {
		return "(the listener's log could not be read: " + err.Error() + ")"
	}
	return string(read)
}

// idleRigProcessState is what /proc says of a process that has not ended: its State line (`D` is
// a wait in the kernel that a kill does not interrupt) and the kernel function it waits in.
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

// publish publishes one message to a topic, as a sender's envoy_publish does. It answers the
// listener's status and body, since a publish to a role topic no live session holds is answered
// 202 kept or 404, and either answer says what the listener found of the role's holder.
func (l *idleRigListener) publish(body map[string]any) (int, string) {
	l.t.Helper()
	return l.stored("/v1/messages/publish", body)
}

// send sends one message to a session's agent subject, as a sender's envoy_send does.
func (l *idleRigListener) send(body map[string]any) (int, string) {
	l.t.Helper()
	return l.stored("/v1/messages/send", body)
}

// stored makes a send or publish of the listener, and makes it again under the same body while
// the listener answers 503 maybe_stored, until the end of testwait.Remaining: the stream did not
// acknowledge the publish in time, so it may hold the message. The daemon sends such a message
// again too (its publisher reads that answer as one to retry, notify.HTTPPublisher), and the stream
// drops the repeat of a copy it stored as a duplicate of its idempotency key. Every other answer is
// the caller's to read, and so is a maybe_stored one still standing at that end.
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

// freeClaims removes a session's interest record and frees every role claim the session holds,
// as an operator's DELETE /v1/interests/<session> does (the listener's forced release). It is
// how the rig frees the claim a released session left standing at once: the listener's role
// claim reaper frees it only past the live window and at its own interval, neither of which the
// rig's listener shortens. It answers the listener's status and body.
func (l *idleRigListener) freeClaims(session string) (int, string) {
	l.t.Helper()
	request, err := http.NewRequestWithContext(l.ctx, http.MethodDelete, l.url+"/v1/interests/"+session, nil)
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
	request, err := http.NewRequestWithContext(l.ctx, http.MethodPost, l.url+path, bytes.NewReader(encoded))
	if err != nil {
		l.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	return l.answer(request)
}

// answer makes one request of the listener and answers its status and body.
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
