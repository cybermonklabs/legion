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
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

// The real Envoy listener of the check states proof (packages/envoy/cmd/listener), as a process
// of its own over the run's broker, with its GitHub webhook route on: each check_run delivery a
// case posts there is recorded in the CI record (the bucket envoy_ci_state) by the route itself,
// and the listener's CI summary loop publishes the settlement of each head whose runs have all
// ended (`notifications.github.<owner>.<name>.pr.<n>.checks`), which Dispatch's delivery intake
// reads. Each pull_request delivery is published as the `pr` envelope that intake records the
// pull request's head from. It serves on a loopback socket the driver holds for the whole run, so
// a restart serves on the same port.

// statesListenerBinEnv names a prebuilt envoy-listener of this checkout for the run to start; unset,
// the driver builds ./cmd/listener itself (testbuild.EnvoyBinary).
const statesListenerBinEnv = "CHECK_STATES_LISTENER_BIN"

// statesWebhookSecret is the secret the listener checks each delivery's signature with.
const statesWebhookSecret = "check-states-webhook-secret"

// statesVerifyDebounce is the listener's CI debounce (ENVOY_CI_DEBOUNCE) while verify is on, a
// fifth of its five-second default: older-delivery holds one of the CI reconcile pass's GitHub reads
// open while the listener claims the head and Dispatch's verify loop reads it, and the held read
// must be answered within Dispatch's bound on one GitHub request (githubapp.RequestTimeout, twenty
// seconds) or the pass writes nothing of it.
const statesVerifyDebounce = time.Second

// statesListener is the run's listener: its binary, its broker, the socket it serves on, its log,
// whether it starts with verify-before-announce on (ENVOY_CI_VERIFY), and the running process.
type statesListener struct {
	t       *testing.T
	binary  string
	natsURL string
	home    string
	socket  *os.File
	base    string
	log     io.Writer
	verify  bool
	command *exec.Cmd
	exited  chan error
	// deliveries numbers the deliveries the run posts, so each carries an id of its own.
	deliveries atomic.Int64
}

// startStatesListener starts the listener over natsURL, its output appended to listener.log in
// evidence when evidence names a directory, and stops it when the test ends. The buckets a
// listener copies are made first, as a test fixture makes them (testbuild.ProvisionFixtureBuckets):
// a listener creates none of them, and answers each write that needs one 503 without it.
func startStatesListener(t *testing.T, natsURL, evidence string) *statesListener {
	t.Helper()
	binary := os.Getenv(statesListenerBinEnv)
	if binary == "" {
		binary = testbuild.EnvoyBinary(t, "./cmd/listener")
	}
	testbuild.ProvisionFixtureBuckets(t, natsURL)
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

// start runs the listener and returns once its /healthz answers healthy.
func (l *statesListener) start() {
	t := l.t
	t.Helper()
	command := exec.Command(l.binary)
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + l.home, "TMPDIR=" + l.home,
		"ENVOY_LISTEN_FD=3", "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=check-states-proof",
		"NATS_URLS=" + l.natsURL,
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + statesWebhookSecret, "ENVOY_REVIEWER_APP_ID=1",
	}
	if l.verify {
		command.Env = append(command.Env, "ENVOY_CI_VERIFY=on", "ENVOY_CI_DEBOUNCE="+statesVerifyDebounce.String())
	}
	command.ExtraFiles = []*os.File{l.socket}
	command.Stdout, command.Stderr = l.log, l.log
	if err := command.Start(); err != nil {
		t.Fatalf("start the Envoy listener: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	l.command, l.exited = command, exited
	deadline := time.Now().Add(2 * time.Minute)
	for {
		select {
		case err := <-exited:
			l.command = nil
			t.Fatalf("the Envoy listener exited before it was healthy: %v", err)
		default:
		}
		if l.healthy() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the Envoy listener's /healthz did not answer healthy within 2m")
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// healthy is whether the listener's /healthz answers healthy.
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

// stop ends the listener as a deployment stops it, SIGTERM, and kills it ten seconds on; it does
// nothing when no listener runs.
func (l *statesListener) stop() {
	l.end(syscall.SIGTERM)
}

// kill ends the listener at once, SIGKILL, as a crash or the loss of its node ends it: its summary
// loop publishes nothing more.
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

// post sends one GitHub webhook delivery of event to the listener's /webhook/github (send) and
// requires its 200: the route answers once it has recorded a CI delivery in the CI record, or
// published every other delivery's envelope.
func (l *statesListener) post(event string, body map[string]any) {
	l.t.Helper()
	if err := l.send(event, body); err != nil {
		l.t.Fatal(err)
	}
}

// send sends one GitHub webhook delivery of event to the listener's /webhook/github, signed with
// the run's secret as GitHub signs it, and answers an error naming the listener's answer where it
// is not 200.
func (l *statesListener) send(event string, body map[string]any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode the %s delivery: %w", event, err)
	}
	mac := hmac.New(sha256.New, []byte(statesWebhookSecret))
	mac.Write(encoded)
	request, err := http.NewRequest(http.MethodPost, l.base+"/webhook/github", bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Delivery", "check-states-"+strconv.FormatInt(time.Now().UnixNano(), 36)+"-"+strconv.FormatInt(l.deliveries.Add(1), 10))
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		return fmt.Errorf("post the %s delivery to the Envoy listener: %w", event, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the Envoy listener answered the %s delivery %d %s, want 200", event, response.StatusCode, answer)
	}
	return nil
}

// statesRepositoryHook is the repository object of each delivery.
func statesRepositoryHook() map[string]any {
	return statesRepository(liveRepo)
}

// pullRequestHook is the pull_request delivery of action for pull, as GitHub sends it: before names
// the head a synchronize moved the branch from, "" for any other action.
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

// checkRunHook is the check_run delivery of action for run at pull's head, as GitHub Actions'
// check run of a pull request's job is sent: it lists the pull request, which keys the record.
func checkRunHook(action string, pull statesPull, head string, run statesRun) map[string]any {
	object := statesRunObject(head, run)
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

// workflowRunHook is the workflow_run delivery of action for run at pull's head, as GitHub sends
// one of a pull request's workflow: it lists the pull request, and names the check suite the run
// runs as and the event that started it.
func workflowRunHook(action string, pull statesPull, head string, run statesWorkflowRun) map[string]any {
	object := statesWorkflowRunObject(head, run)
	object["head_branch"] = pull.branch
	object["pull_requests"] = []any{map[string]any{
		"number": pull.number,
		"head":   map[string]any{"ref": pull.branch, "sha": head},
		"base":   map[string]any{"ref": "main"},
	}}
	return map[string]any{
		"action":       action,
		"workflow_run": object,
		"workflow":     map[string]any{"name": "CI", "path": ".github/workflows/ci.yaml"},
		"repository":   statesRepositoryHook(),
		"sender":       map[string]any{"login": "check-states-author", "type": "User"},
	}
}
