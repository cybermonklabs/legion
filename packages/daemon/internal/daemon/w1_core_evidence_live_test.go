//go:build e2e

package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
)

const (
	w1CoreRowEnv     = "LEGION_E2E_W1_ROW"
	w1CoreModeEnv    = "LEGION_E2E_W1_MODE"
	w1CoreControlEnv = "LEGION_E2E_W1_CONTROL"
	w1CoreRegister   = "/legion/v1/claims/register"
	w1CoreReady      = "/legion/v1/claims/ready"
	w1CoreOwed       = "/legion/v1/claims/owed"
	w1CoreHour       = 60 * time.Minute
	w1CoreOutage     = 55 * time.Minute
	w1CoreMargin     = 95 * time.Second
	w1CoreTask       = "Reply with the one word READY and nothing else. Call no tool."
)

type w1CoreMode struct{ smoke bool }

func w1CoreSelect(t *testing.T, row, control string) w1CoreMode {
	t.Helper()
	if os.Getenv(w1CoreRowEnv) != row || os.Getenv(w1CoreControlEnv) != control {
		t.Skipf("explicit %s=%s and %s=%q select this root", w1CoreRowEnv, row, w1CoreControlEnv, control)
	}
	switch os.Getenv(w1CoreModeEnv) {
	case "smoke":
		t.Log("SMOKE ONLY: shortened test delays; no real-time outage or ordinary-deadline result")
		return w1CoreMode{smoke: true}
	case "full":
		return w1CoreMode{}
	default:
		t.Fatalf("%s must be smoke or full", w1CoreModeEnv)
		return w1CoreMode{}
	}
}

func (m w1CoreMode) delay(full, smoke time.Duration) time.Duration {
	if m.smoke {
		return smoke
	}
	return full
}

type w1CoreEvidence struct {
	r    *rig
	file *os.File
	seq  int
}

func w1CoreNew(t *testing.T, row string, proxy bool) (*rig, *w1CoreEvidence) {
	t.Helper()
	age, err := time.ParseDuration(os.Getenv("LEGION_E2E_R1_LISTENER_SESSION_AGE"))
	if err != nil || age <= 0 || os.Getenv("LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE") == "" {
		t.Fatal("LEGION_E2E_R1_LISTENER_SESSION_AGE and LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE must record the current production age and its pin-read provenance")
	}
	r := startRig(t, rigOptions{script: "scripts/e2e/" + row + ".sh", model: rigModelStandin,
		listenerSessionAge: age, daemonAPIProxy: proxy, sandboxLocators: proxy})
	health := r.listenerHealth()
	if health["status"] != "healthy" || fmt.Sprint(health["session_max_age"]) != age.String() {
		t.Fatalf("the pinned listener did not use the recorded current production session age: %+v", health)
	}
	if r.cfg.Runtime.Kubernetes != nil {
		r.cfg.Runtime.Kubernetes.IdleRelease.IdleMinutes = 0
	}
	file, err := os.OpenFile(filepath.Join(r.evidence, "w1-core-events.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	e := &w1CoreEvidence{r: r, file: file}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	e.event("inputs", map[string]any{"row": row, "mode": os.Getenv(w1CoreModeEnv), "control": os.Getenv(w1CoreControlEnv),
		"listener_age": age.String(), "listener_age_source": os.Getenv("LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE"),
		"listener_revision": testenvoy.PinnedRevision, "grants_revision": testenvoy.PinnedGrantsRevision,
		"boot_margin":       runtime.RegistrationDeadline(r.cfg.WorkerBootTimeout, r.cfg.WorkerBootRegistrationDeadlineIntervals, 0).String(),
		"startup_allowance": w1CoreHour.String(), "probe_interval": r.cfg.ProbeInterval.String(), "proxy": proxy, "idle_minutes": 0})
	return r, e
}

func (e *w1CoreEvidence) event(kind string, value any) {
	e.r.t.Helper()
	if err := json.NewEncoder(e.file).Encode(map[string]any{"at": time.Now().UTC(), "test": e.r.root.Name(), "kind": kind, "value": value}); err != nil {
		e.r.t.Fatal(err)
	}
	if err := e.file.Sync(); err != nil {
		e.r.t.Fatal(err)
	}
}

func (e *w1CoreEvidence) save(name, body string) {
	e.r.t.Helper()
	if err := os.WriteFile(filepath.Join(e.r.evidence, name), []byte(body), 0o600); err != nil {
		e.r.t.Fatal(err)
	}
}

func (e *w1CoreEvidence) snapshot(label string) map[claim.Token]api.OperatorClaim {
	e.r.t.Helper()
	e.seq++
	prefix := fmt.Sprintf("%s-%03d-%s", strings.ReplaceAll(e.r.root.Name(), "/", "-"), e.seq, label)
	listing := e.r.legionClaims("list", "--json")
	e.save(prefix+"-claims.json", listing)
	var view api.OperatorClaims
	if err := json.Unmarshal([]byte(listing), &view); err != nil {
		e.r.t.Fatalf("decode real claims CLI: %v", err)
	}
	status, state := e.r.d.request(http.MethodGet, "/legion/v1/state", nil, false)
	if status != http.StatusOK {
		e.r.t.Fatalf("read workflow state: %d %s", status, state)
	}
	e.save(prefix+"-state.json", string(state))
	out := make(map[claim.Token]api.OperatorClaim, len(view.Claims))
	for _, held := range view.Claims {
		out[held.Token] = held
	}
	e.event("snapshot", map[string]any{"label": label, "claims": prefix + "-claims.json", "state": prefix + "-state.json", "boot": e.r.boots})
	return out
}

func (e *w1CoreEvidence) logs() {
	for _, record := range e.r.daemon.matching(func(loggedRecord) bool { return true }) {
		e.event("daemon-record", map[string]any{"at": record.at, "message": record.Message, "attributes": record.Attrs})
	}
}

type w1CoreProcess struct {
	pane                *localPane
	omp                 int
	shimTicks, ompTicks uint64
}

func w1CoreIdentity(t *testing.T, r *rig, token claim.Token, child bool) w1CoreProcess {
	t.Helper()
	pane := r.rt.current(token)
	if pane == nil || !pane.running() {
		t.Fatalf("%s has no original live shim", token)
	}
	shim, live, err := startTicks(pane.pid)
	if err != nil || !live {
		t.Fatalf("read %s shim identity: live=%v err=%v", token, live, err)
	}
	identity := w1CoreProcess{pane: pane, shimTicks: shim}
	if child {
		identity.omp = rigChildRunning(pane.pid, r.omp)
		identity.ompTicks, live, err = startTicks(identity.omp)
		if identity.omp == 0 || !live || err != nil {
			t.Fatalf("%s shim has no live OMP child: %v", token, err)
		}
	}
	return identity
}

func (p w1CoreProcess) same(t *testing.T, r *rig, token claim.Token) {
	t.Helper()
	if current := w1CoreIdentity(t, r, token, p.omp != 0); current != p {
		t.Fatalf("%s changed its original shim/OMP/PID/start ticks: before=%+v after=%+v", token, p, current)
	}
}

func (e *w1CoreEvidence) process(token claim.Token, identity w1CoreProcess, session string) {
	e.event("process", map[string]any{"claim": token, "session": session, "generation": identity.pane.spec.Generation,
		"shim_pid": identity.pane.pid, "shim_ticks": identity.shimTicks, "omp_pid": identity.omp, "omp_ticks": identity.ompTicks,
		"started": identity.pane.started, "locator": identity.pane.locator})
}

func w1CoreUntil(t *testing.T, until time.Time, check func()) {
	t.Helper()
	for {
		if check != nil {
			check()
		}
		left := time.Until(until)
		if left <= 0 {
			return
		}
		time.Sleep(min(time.Second, left))
	}
}

func w1CoreStore(t *testing.T, r *rig, token claim.Token) supervise.Claim {
	t.Helper()
	held, found, err := r.st.ReadClaim(context.Background(), token)
	if err != nil || !found {
		t.Fatalf("read stored %s: found=%v err=%v", token, found, err)
	}
	return held
}

func w1CoreIdle(r *rig, token claim.Token) {
	r.await(string(token)+" to be idle", paneReady, func() bool {
		held := r.claim(token)
		return held.State == string(supervise.StateIdle) && held.Pending == nil
	})
}

func w1CoreNumber(value any) float64 { n, _ := value.(float64); return n }

func w1CoreCharge(record loggedRecord) bool {
	switch record.Message {
	case "supervise: launch failed", "supervise: waiting before the next launch", "supervise: process died",
		"supervise: the agent died with work outstanding", "supervise: claim failed", "supervise: retired after prompt failures", "daemon contact lapse":
		return true
	}
	return strings.HasSuffix(record.Message, "; retired its process")
}

func w1CoreNoCharge(t *testing.T, r *rig, from int, before map[claim.Token]api.OperatorClaim) {
	t.Helper()
	all := r.daemon.matching(func(loggedRecord) bool { return true })
	for _, record := range all[min(from, len(all)):] {
		token := claim.Token(fmt.Sprint(record.Attrs["claim"]))
		if baseline, watched := before[token]; watched {
			if w1CoreNumber(record.Attrs["rig_boot"]) == 0 {
				t.Fatalf("claim record has no boot identity: %+v", record)
			}
			if w1CoreCharge(record) || record.Message == "supervise: launched" && w1CoreNumber(record.Attrs["generation"]) > float64(baseline.Generation) {
				t.Fatalf("whole-run log charges/replaces %s: %s %+v", token, record.Message, record.Attrs)
			}
		}
	}
	for token, baseline := range before {
		after := r.claim(token)
		if after.Budgets != baseline.Budgets || after.Generation != baseline.Generation || baseline.Session != "" && after.Session != baseline.Session {
			t.Fatalf("%s changed counts/session/generation: before=%+v after=%+v", token, baseline, after)
		}
	}
}

func w1CoreWatchRecords(t *testing.T, paths ...string) (watch, restart []string) {
	t.Helper()
	seen := map[string]bool{}
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		file, err := os.Open(path)
		if err != nil {
			t.Fatalf("read required session %s: %v", path, err)
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 64<<10), 64<<20)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.Contains(line, "legion-stall-watch") {
				watch = append(watch, line)
			}
			if strings.Contains(line, "legion-stall-restart") {
				restart = append(restart, line)
			}
		}
		err = scanner.Err()
		_ = file.Close()
		if err != nil {
			t.Fatalf("read complete session %s: %v", path, err)
		}
	}
	return watch, restart
}

func w1CoreNoWatch(t *testing.T, r *rig, tokens ...claim.Token) {
	t.Helper()
	for _, token := range tokens {
		held := r.claim(token)
		if watch, restart := w1CoreWatchRecords(t, held.SessionFile); len(watch) != 0 || len(restart) != 0 {
			t.Fatalf("%s watchdog acted: evidence=%v restart=%v", token, watch, restart)
		}
	}
}

func w1CoreParseTime(t *testing.T, value any) time.Time {
	t.Helper()
	text := fmt.Sprint(value)
	text, _, _ = strings.Cut(text, " m=")
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999 -0700 MST"} {
		if at, err := time.Parse(layout, text); err == nil {
			return at
		}
	}
	t.Fatalf("daemon log has no readable logical time: %q", text)
	return time.Time{}
}

func w1CoreAwaitAck(t *testing.T, gate *rigHelloAckGate, token claim.Token) relayConn {
	t.Helper()
	select {
	case connection := <-gate.reached:
		if connection.claim != token || !connection.ackAt.IsZero() {
			t.Fatalf("wrong hello boundary: %+v", connection)
		}
		return connection
	case <-time.After(paneReady):
		t.Fatalf("%s never reached hello_ack", token)
		return relayConn{}
	}
}

func w1CoreBootAllowance(r *rig) time.Duration {
	return runtime.RegistrationDeadline(r.cfg.WorkerBootTimeout, r.cfg.WorkerBootRegistrationDeadlineIntervals, 0) + w1CoreHour
}

func w1CoreOnly(view map[claim.Token]api.OperatorClaim, tokens ...claim.Token) map[claim.Token]api.OperatorClaim {
	out := make(map[claim.Token]api.OperatorClaim, len(tokens))
	for token, held := range view {
		if slices.Contains(tokens, token) {
			out[token] = held
		}
	}
	return out
}

func w1CoreLogSince(r *rig, from int, want func(loggedRecord) bool) []loggedRecord {
	r.daemon.mu.Lock()
	defer r.daemon.mu.Unlock()
	var found []loggedRecord
	for _, line := range r.daemon.records[min(from, len(r.daemon.records)):] {
		if want(line) {
			found = append(found, line)
		}
	}
	return found
}

func w1CoreEventually(t *testing.T, what string, within time.Duration, want func() bool) {
	t.Helper()
	until := time.Now().Add(within)
	for {
		if want() {
			return
		}
		if !time.Now().Before(until) {
			t.Fatalf("timed out after %s waiting for %s", within, what)
		}
		time.Sleep(min(time.Second, time.Until(until)))
	}
}
