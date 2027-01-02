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

type idleRigListener struct {
	t      *testing.T
	url    string
	socket *os.File
	logs   string
	cmd    *exec.Cmd
	port   int
	bearer string
	stop   func()
}

const idleRigAgentWait = 10 * time.Second

func startIdleRigListener(t *testing.T, natsURL, machine, privateProjects string, env ...string) *idleRigListener {
	t.Helper()
	socket, port := heldSocket(t)
	return startIdleRigListenerOn(t, natsURL, machine, privateProjects, socket, port, env...)
}

func startIdleRigListenerOn(t *testing.T, natsURL, machine, privateProjects string, socket *os.File, port int, env ...string) *idleRigListener {
	t.Helper()
	var seedFile string
	for _, entry := range env {
		if file, ok := strings.CutPrefix(entry, "NATS_NKEY_SEED_FILE="); ok {
			seedFile = file
		}
	}
	testbuild.ProvisionFixtureBucketsAs(t, natsURL, seedFile, privateProjects)
	return startProvisionedListener(t, natsURL, machine, socket, port, env...)
}

func startProvisionedListener(t *testing.T, natsURL, machine string, socket *os.File, port int, env ...string) *idleRigListener {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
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
	cmd.Env = append(append(os.Environ(),
		"HOME="+home, "PORT="+fmt.Sprint(port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_LISTEN_FD=3",
		"ENVOY_MACHINE_ID="+machine, "NATS_URLS="+natsURL,
		"ENVOY_UNPLACEABLE_RETRY_WINDOW="+idleRigAgentWait.String()), env...)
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
	l := &idleRigListener{t: t, url: "http://127.0.0.1:" + fmt.Sprint(port), socket: socket, logs: logs, cmd: cmd, port: port}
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

func (l *idleRigListener) privateProjectsUnknown() string {
	l.t.Helper()
	replies, cancelReplies := replyContext(l.t)
	defer cancelReplies()
	request, err := http.NewRequestWithContext(replies, http.MethodGet, l.url+"/metrics", nil)
	if err != nil {
		l.t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "unread (" + err.Error() + ")"
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		return fmt.Sprintf("unread (GET /metrics = %d, %v)", response.StatusCode, err)
	}
	for line := range strings.SplitSeq(string(read), "\n") {
		if value, ok := strings.CutPrefix(line, "envoy_private_projects_unknown "); ok {
			return value
		}
	}
	return "unread (no envoy_private_projects_unknown series in /metrics)"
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
	if l.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+l.bearer)
	}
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
