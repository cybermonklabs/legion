//go:build e2e

package daemon

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const statesListenerBinEnv = "CHECK_STATES_LISTENER_BIN"

const statesWebhookSecret = "check-states-webhook-secret"

type statesListener struct {
	t          *testing.T
	binary     string
	natsURL    string
	home       string
	socket     *os.File
	base       string
	log        io.Writer
	command    *exec.Cmd
	env        []string
	exited     chan error
	deliveries atomic.Int64
}

func startStatesListener(t *testing.T, natsURL, evidence string) *statesListener {
	t.Helper()
	binary := os.Getenv(statesListenerBinEnv)
	if binary == "" {
		binary = testbuild.EnvoyBinary(t, "./cmd/listener")
	}
	testbuild.ProvisionFixtureBuckets(t, natsURL, "-ci-evidence")
	socket, port := heldSocket(t)
	l := &statesListener{t: t, binary: binary, natsURL: natsURL, home: t.TempDir(), socket: socket,
		base: fmt.Sprintf("http://127.0.0.1:%d", port), log: io.Discard}
	if evidence != "" {
		l.log = evidenceFile(t, filepath.Join(evidence, "listener.log"))
	}
	t.Cleanup(l.stop)
	l.start()
	return l
}

func (l *statesListener) start() {
	t := l.t
	t.Helper()
	address, err := url.Parse(l.base)
	if err != nil || address.Hostname() == "" {
		t.Fatalf("the listener needs the inherited socket's host: %q (%v)", l.base, err)
	}
	command := exec.Command(l.binary)
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + l.home, "TMPDIR=" + l.home,
		"ENVOY_LISTEN_FD=3", "ENVOY_LISTEN_HOST=" + address.Hostname(), "ENVOY_MACHINE_ID=check-states-proof",
		"NATS_URLS=" + l.natsURL,
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + statesWebhookSecret, "ENVOY_REVIEWER_APP_ID=1",
		"ENVOY_GITHUB_CI_COPIES=on",
		"ENVOY_MERGE_WINDOW_APP_ID=" + strconv.Itoa(statesWindowAppID),
	}
	command.Env = append(command.Env, l.env...)
	command.ExtraFiles = []*os.File{l.socket}
	command.Stdout, command.Stderr = l.log, l.log
	if err := command.Start(); err != nil {
		t.Fatalf("start the Envoy listener: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	l.command, l.exited = command, exited
	if !testwait.Holds(2*time.Minute, 250*time.Millisecond, func() bool {
		select {
		case err := <-exited:
			l.command = nil
			t.Fatalf("the Envoy listener exited before it was healthy: %v", err)
		default:
		}
		return l.healthy()
	}) {
		t.Fatalf("the Envoy listener's /healthz did not answer healthy within 2m")
	}
}

func (l *statesListener) healthy() bool {
	response, err := pollClient.Get(l.base + "/healthz")
	if err != nil {
		return false
	}
	defer response.Body.Close()
	var health struct {
		Status string `json:"status"`
	}
	return json.NewDecoder(response.Body).Decode(&health) == nil && health.Status == "healthy"
}

func (l *statesListener) stop() {
	l.end(syscall.SIGTERM)
}

func (l *statesListener) kill() {
	l.end(syscall.SIGKILL)
}

func (l *statesListener) end(signal syscall.Signal) {
	if l.command == nil {
		return
	}
	command := l.command
	l.command = nil
	_ = command.Process.Signal(signal)
	select {
	case <-l.exited:
	case <-time.After(10 * time.Second):
		_ = command.Process.Kill()
		<-l.exited
	}
}

func (l *statesListener) post(event string, body map[string]any) {
	l.t.Helper()
	l.postAs(event, "check-states-"+strconv.FormatInt(time.Now().UnixNano(), 36)+"-"+strconv.FormatInt(l.deliveries.Add(1), 10), body)
}

type statesHookTarget struct {
	kind string
	id   int
}

func (l *statesListener) postAs(event, delivery string, body map[string]any, target ...statesHookTarget) {
	t := l.t
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s delivery: %v", event, err)
	}
	mac := hmac.New(sha256.New, []byte(statesWebhookSecret))
	mac.Write(encoded)
	request, err := http.NewRequest(http.MethodPost, l.base+"/webhook/github", bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	sent := delivery
	for _, hook := range target {
		request.Header.Set("X-GitHub-Hook-Installation-Target-Type", hook.kind)
		request.Header.Set("X-GitHub-Hook-Installation-Target-ID", strconv.Itoa(hook.id))
		sent += fmt.Sprintf(" of hook target %s %d", hook.kind, hook.id)
	}
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("post the %s delivery %s to the Envoy listener: %v", event, sent, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the Envoy listener answered the %s delivery %s %d %s, want 200", event, sent, response.StatusCode, answer)
	}
}

func statesRepositoryHook() map[string]any {
	return statesRepository(liveRepo)
}

func pullRequestHook(action string, pull statesPull, before string) map[string]any {
	body := map[string]any{
		"action": action, "number": pull.number,
		"pull_request": statesPullObject(pull),
		"repository":   statesRepositoryHook(),
		"sender":       map[string]any{"login": "check-states-author", "type": "User"},
	}
	if before != "" {
		body["before"], body["after"] = before, pull.head
	}
	return body
}

func checkRunHook(action string, pull statesPull, head string, run statesRun) map[string]any {
	object := statesRunObject(head, run)
	object["check_suite"].(map[string]any)["created_at"] = run.startedAt.UTC().Format(time.RFC3339)
	object["pull_requests"] = []any{map[string]any{
		"number": pull.number,
		"head":   map[string]any{"ref": pull.branch, "sha": head},
		"base":   map[string]any{"ref": "main"},
	}}
	return map[string]any{
		"action":     action,
		"check_run":  object,
		"repository": statesRepositoryHook(),
		"sender":     map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}
