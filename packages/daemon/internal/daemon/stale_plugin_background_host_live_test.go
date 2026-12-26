//go:build e2e

package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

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

type staleHost struct {
	cmd               *exec.Cmd
	stdin             io.WriteCloser
	lines             chan map[string]any
	exited            chan struct{}
	err               error
	next              int
	requestLog        string
	refusedTask       string
	refusedTaskMarker string
	h2                *staleChild
}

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
		"STALE_PLUGIN_OLD_READER="+os.Getenv("STALE_PLUGIN_OLD_READER"),
		staleOldContractEnv+"="+strconv.Itoa(r.oldContract),
		staleFixedContractEnv+"="+strconv.Itoa(r.fixedContract),
		"STALE_PLUGIN_HOST_REQUEST_LOG="+host.requestLog,
		"STALE_PLUGIN_HOST_SESSION_ID="+h.Session,
		"STALE_PLUGIN_HOST_SESSION_FILE="+h.SessionFile)
	host.cmd.Stderr = evidenceFile(t, filepath.Join(r.evidence, "host.log"))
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
			r.appendEvidence("host-results.jsonl", map[string]any{"at": time.Now(), "op": request["op"], "result": answer})
			return answer
		case <-h.exited:
			r.fail("the host exited during %v: %v; see host.log in %s", request["op"], h.err, r.evidence)
		case <-deadline:
			r.t.Fatalf("the host did not answer %v within %s", request["op"], staleHostWithin)
		}
	}
}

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

func (r *staleBackgroundLive) requireNormalReader(value any, accepted bool) {
	result, ok := value.(map[string]any)
	if !ok || result["completed"] != true || result["accepted"] != accepted {
		r.fail("normal-old-reader-result: got %+v, want completed decode accepted=%t", value, accepted)
	}
}

func staleClaimRefusalObserved(answer map[string]any, expected string) bool {
	return answer["status"] == float64(http.StatusConflict) && answer["error"] == expected
}

func staleTaskReaderRefusalObserved(value any, expected string) bool {
	result, ok := value.(map[string]any)
	return ok && result["completed"] == true && result["accepted"] == false &&
		result["apiError"] == true && result["name"] == "LegionDaemonApiError" &&
		result["status"] == float64(http.StatusConflict) && result["refusalShape"] == true && result["detail"] == expected
}

func staleOwedPrerequisiteObserved(answer map[string]any, expected string) bool {
	provenance, ok := answer["prerequisiteInjection"].(map[string]any)
	if !ok || answer["status"] != float64(http.StatusOK) ||
		provenance["originalStatus"] != float64(http.StatusConflict) || provenance["originalError"] != expected {
		return false
	}
	body, ok := provenance["body"].(map[string]any)
	return ok && body["owes"] == false && body["work"] == ""
}

func (r *staleBackgroundLive) hostReaderControls() {
	answer := r.host.call(r, map[string]any{"op": "reader-controls"})
	for _, route := range []string{"register", "ready", "activity"} {
		r.requireNormalReader(answer[route], false)
		result := answer[route].(map[string]any)
		if result["name"] != "LegionDaemonContractError" {
			r.fail("normal-old-reader-control: %s rejected at %v, not its normal contract decoder", route, result["name"])
		}
	}
	r.pass("unchanged source-bound old normal registration/ready/activity readers rejected protocol-valid HTTP 200 body {}; actual positive replay results are in host-results.jsonl")
}

func (r *staleBackgroundLive) hostTaskRefused() {
	h := r.byName["H"]
	before := r.row(h.token)
	ompPID, ompTicks := ompUnder(r.omp, before.panePID)
	hostChild, err := captureChildIdentity(r.host.h2.pidFile, r.host.h2.markerFile, os.ReadFile)
	if err != nil || ompPID == 0 || ompTicks == 0 {
		r.fail("pin H's protected process identities before task refusal: child=%+v error=%v omp=%d/%d", hostChild, err, ompPID, ompTicks)
	}
	marker := "STALE-H-REFUSED-TASK-" + randomSuffix(r.t)
	r.deliver(h.token, "Keep this task owed while the old plugin drains. "+marker)
	pending := r.claim(h.token).Pending
	if pending == nil || pending.ConfirmedAt != nil || !strings.Contains(pending.Task, marker) {
		r.fail("H has no unconfirmed waiting task: %+v", pending)
	}
	expected := claim.StalePluginContract(r.oldContract, r.fixedContract).Message
	direct := r.host.call(r, map[string]any{"op": "task-read"})
	r.requireNormalReader(direct["normalReader"], false)
	if !staleTaskReaderRefusalObserved(direct["normalReader"], expected) {
		r.fail("old normal claims/task reader got %v, want completed API-error rejection with native stale detail %q", direct["normalReader"], expected)
	}
	for _, answer := range []map[string]any{direct, r.host.call(r, map[string]any{"op": "reminder-task"})} {
		requests, ok := answer["requests"].([]any)
		if !ok {
			r.fail("old task reader made no observable requests: %v", answer)
		}
		refused := false
		for _, request := range requests {
			wire, ok := request.(map[string]any)
			if ok && wire["route"] == "/legion/v1/claims/task" {
				if !staleClaimRefusalObserved(wire, expected) {
					r.fail("old claims/task reader got %v, want 409 error %q", wire, expected)
				}
				refused = true
			}
		}
		if !refused {
			r.fail("old task reader never reached claims/task: %v", answer)
		}
		if uninjected, ok := answer["uninjectedOwed"].(map[string]any); ok {
			uninjectedReqs, ok := uninjected["requests"].([]any)
			if !ok {
				r.fail("uninjected reminder made no owed request: %v", uninjected)
			}
			owedRefused := false
			for _, request := range uninjectedReqs {
				wire, ok := request.(map[string]any)
				if ok && wire["route"] == "/legion/v1/claims/owed" && staleClaimRefusalObserved(wire, expected) {
					owedRefused = true
				}
				if ok && wire["route"] == "/legion/v1/claims/task" {
					r.fail("uninjected reminder reached claims/task after stale owed refusal: %v", uninjectedReqs)
				}
			}
			if !owedRefused {
				r.fail("uninjected reminder did not observe real stale owed 409: %v", uninjectedReqs)
			}
			messages, ok := uninjected["sentMessages"].([]any)
			if !ok || len(messages) != 0 {
				r.fail("uninjected stale owed refusal produced unobserved or unexpected messages: %v", uninjected)
			}
		}
		if answer["taskRead"] == true {
			if answer["completed"] != true {
				r.fail("the old bundle's task-refusal consumer did not complete: %v", answer)
			}
			injected := false
			for _, request := range requests {
				wire, ok := request.(map[string]any)
				if !ok || wire["route"] != "/legion/v1/claims/owed" {
					continue
				}
				if staleOwedPrerequisiteObserved(wire, expected) {
					injected = true
				}
			}
			if !injected {
				r.fail("the running bundle did not consume the scoped owed prerequisite response: %v", requests)
			}
			messages, ok := answer["sentMessages"].([]any)
			if !ok {
				r.fail("old reminder provided no sendMessage/sendUserMessage capture: %v", answer)
			}
			if len(messages) != 0 {
				r.fail("owes:false task prerequisite produced an unexpected reminder: %v", messages)
			}
		}
	}
	select {
	case <-r.host.exited:
		r.fail("the old host exited after its stale task refusal: %v", r.host.err)
	case <-time.After(staleHostAliveFor):
	}
	if alive := r.host.call(r, map[string]any{"op": "alive"}); alive["alive"] != true {
		r.fail("the old host is not alive after task refusal: %v", alive)
	}
	after := r.claim(h.token)
	afterRow := r.row(h.token)
	if afterRow.Generation != before.Generation || afterRow.Session != before.Session || afterRow.PluginContract != before.PluginContract ||
		afterRow.panePID != before.panePID || afterRow.paneTicks != before.paneTicks || !procRunning(ompPID, ompTicks) {
		r.fail("stale task refusal changed H's generation/session/launch identity: before=%s after=%s", before.describe(), afterRow.describe())
	}
	for _, child := range []struct {
		identity staleChildIdentity
		marker   string
	}{{h.original, h.child.markerFile}, {hostChild, r.host.h2.markerFile}} {
		if observed := observeChildEnd(child.identity, child.marker, os.ReadFile); observed.ReadError != "" || observed.ChildEnded || !observed.MarkerAbsent {
			r.fail("stale task refusal ended original protected child: %+v", observed)
		}
	}
	if after.Pending == nil || after.Pending.ID != pending.ID || after.Pending.ConfirmedAt != nil || after.Pending.DeliveredAt != nil ||
		len(r.workers.promptsCarrying(marker)) != 0 || !r.childRunning(h.child) || !r.childRunning(r.host.h2) {
		r.fail("stale task refusal lost custody or executed/ended protected work: pending=%+v", after.Pending)
	}
	r.host.refusedTask = pending.ID
	r.host.refusedTaskMarker = marker
	r.pass("old normal task reader and running bundle reminder got real stale409; only owed prerequisite response injected; no task-bearing reminder/execution, task %s remains unconfirmed, old host and children alive %s later",
		pending.ID, staleHostAliveFor)
}
