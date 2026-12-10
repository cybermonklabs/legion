//go:build e2e

// The host part's driver side of stale_plugin_background_live_test.go:
// scripts/e2e/stale-plugin-background-host.ts started with H's launch environment, and the JSON
// lines the driver speaks with it.
package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
)

// paneEnvironment is the environment H's Oh My Pi was launched with, read from that process under
// its pane (/proc/<pid>/environ of ompUnder), with this process's PATH, so the host finds bun; and
// the workspace it works in.
func (r *staleBackgroundLive) paneEnvironment(h *staleWorker, row staleRow) ([]string, string) {
	t := r.t
	pid, _ := ompUnder(r.omp, row.panePID)
	if pid == 0 {
		t.Fatalf("no process under %s's pane %d runs %s", h.token, row.panePID, r.omp)
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		t.Fatalf("read the environment of %s's Oh My Pi %d: %v", h.token, pid, err)
	}
	var env []string
	workspace := ""
	for _, entry := range strings.Split(string(data), "\x00") {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "PATH" {
			continue
		}
		if name == "LEGION_WORKSPACE" {
			workspace = value
		}
		env = append(env, entry)
	}
	if workspace == "" {
		t.Fatalf("%s's Oh My Pi %d was launched with no LEGION_WORKSPACE", h.token, pid)
	}
	r.note("the host takes the launch environment of %s's Oh My Pi %d, %d variables", h.token, pid, len(env))
	return append(env, "PATH="+os.Getenv("PATH")), workspace
}

// ---- the host -------------------------------------------------------------------------------------------

// staleHost is scripts/e2e/stale-plugin-background-host.ts, the old side's packed pi-envoy and
// pi-legion under the stand-in host, driven over its JSON lines: one request a line on stdin, one
// answer a line on stdout, matched by id.
type staleHost struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan map[string]any
	exited chan struct{}
	err    error
	next   int
	// requestLog is the host's log of every request the bundles made of the daemon, one JSON line
	// each (method, route, status, code), and h2 the child its job snapshot names.
	requestLog string
	h2         *staleChild
}

// startHost starts the host with H's launch environment and the four variables of its own, in H's
// workspace, and waits for its first line, `{"ready":true}`.
func (r *staleBackgroundLive) startHost(env []string, workspace string, h api.OperatorClaim) *staleHost {
	t := r.t
	bundles := os.Getenv(staleHostBundlesEnv)
	if bundles == "" {
		t.Fatalf("%s is unset; scripts/e2e/stale-plugin-background.sh sets it", staleHostBundlesEnv)
	}
	host := &staleHost{lines: make(chan map[string]any, 16), exited: make(chan struct{}),
		requestLog: filepath.Join(r.evidence, "host-requests.jsonl")}
	host.cmd = exec.Command("bun", "--preload", filepath.Join(r.root, "scripts", "e2e", "lib", "stale-plugin-background-host-stub.ts"),
		filepath.Join(r.root, "scripts", "e2e", "stale-plugin-background-host.ts"))
	host.cmd.Dir = workspace
	host.cmd.Env = append(env,
		staleHostBundlesEnv+"="+bundles,
		"STALE_PLUGIN_HOST_REQUEST_LOG="+host.requestLog,
		"STALE_PLUGIN_HOST_SESSION_ID="+h.Session,
		"STALE_PLUGIN_HOST_SESSION_FILE="+h.SessionFile)
	stderr, err := os.OpenFile(filepath.Join(r.evidence, "host.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stderr.Close() })
	host.cmd.Stderr = stderr
	stdout, err := host.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if host.stdin, err = host.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := host.cmd.Start(); err != nil {
		t.Fatalf("start the host: %v", err)
	}
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		for scanner.Scan() {
			var answer map[string]any
			if json.Unmarshal(scanner.Bytes(), &answer) == nil {
				host.lines <- answer
			}
		}
		host.err = host.cmd.Wait()
		close(host.exited)
	}()
	t.Cleanup(func() {
		_ = host.stdin.Close()
		select {
		case <-host.exited:
		case <-time.After(20 * time.Second):
			_ = host.cmd.Process.Kill()
		}
	})
	select {
	case first := <-host.lines:
		if first["ready"] != true {
			t.Fatalf("the host's first line is %v, not its ready", first)
		}
		r.note("the host runs as process %v in %s, session %s", first["pid"], workspace, h.Session)
	case <-host.exited:
		r.fail("the host exited before its first line: %v; see host.log in %s", host.err, r.evidence)
	case <-time.After(staleHostWithin):
		t.Fatalf("the host printed no ready line within %s", staleHostWithin)
	}
	return host
}

// call sends one request and answers the host's answer to it. A host that exits first fails the
// check in progress with its exit: the old bundle's stop callback ends it with status 1.
func (h *staleHost) call(r *staleBackgroundLive, request map[string]any) map[string]any {
	r.t.Helper()
	h.next++
	id := strconv.Itoa(h.next)
	request["id"] = id
	line, err := json.Marshal(request)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := h.stdin.Write(append(line, '\n')); err != nil {
		r.fail("write %v to the host: %v", request["op"], err)
	}
	deadline := time.After(staleHostWithin)
	for {
		select {
		case answer := <-h.lines:
			if answer["id"] != id {
				continue
			}
			if answer["ok"] != true {
				r.fail("the host failed %v: %v", request["op"], answer["error"])
			}
			r.note("host %v: %v", request["op"], answer)
			return answer
		case <-h.exited:
			r.fail("the host exited during %v: %v; see host.log in %s", request["op"], h.err, r.evidence)
		case <-deadline:
			r.t.Fatalf("the host did not answer %v within %s", request["op"], staleHostWithin)
		}
	}
}

// close closes the host's stdin, which runs its session_shutdown, and waits for it to exit.
func (h *staleHost) close(r *staleBackgroundLive) {
	if h == nil {
		return
	}
	_ = h.stdin.Close()
	select {
	case <-h.exited:
		r.note("the host exited: %v", h.err)
	case <-time.After(20 * time.Second):
		r.note("the host did not exit within 20 s of its stdin closing")
	}
}

// hostRequests is every line of the host's request log so far.
func (r *staleBackgroundLive) hostRequests() []map[string]any {
	data, err := os.ReadFile(r.host.requestLog)
	if err != nil && !os.IsNotExist(err) {
		r.t.Fatalf("read the host's request log: %v", err)
	}
	var requests []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var request map[string]any
		if line != "" && json.Unmarshal([]byte(line), &request) == nil {
			requests = append(requests, request)
		}
	}
	return requests
}

// statusOf is the HTTP status an answer names: the answer's own `status`, or, given key, the
// status of its member key.
func statusOf(answer map[string]any, key string) int {
	from := answer
	if key != "" {
		member, ok := answer[key].(map[string]any)
		if !ok {
			return 0
		}
		from = member
	}
	status, _ := from["status"].(float64)
	return int(status)
}
