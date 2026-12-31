package claudebridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type reportClock struct {
	release chan struct{}
}

func (c reportClock) After(d time.Duration) <-chan time.Time {
	fires := make(chan time.Time, 1)
	if d == reportTimeout {
		go func() {
			<-c.release
			fires <- time.Unix(0, 0).Add(d)
		}()
	}
	return fires
}

func TestATurnReportCutByItsBoundNamesTheBound(t *testing.T) {
	t.Parallel()
	taken, hang := make(chan struct{}, 1), make(chan struct{})
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		taken <- struct{}{}
		select {
		case <-hang:
		case <-request.Context().Done():
		}
	}))
	t.Cleanup(daemon.Close)
	t.Cleanup(func() { close(hang) })
	tokenFile := filepath.Join(t.TempDir(), "boot-token")
	if err := os.WriteFile(tokenFile, []byte(testBootToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock := reportClock{release: make(chan struct{})}
	r := startRig(t, []string{"LEGION_DAEMON_URL=" + daemon.URL, "LEGION_BOOT_TOKEN_FILE=" + tokenFile, "LEGION_GENERATION=4"},
		clock, "-p", "--resume", sessionID)
	r.prompt("p1", "say hello")
	r.untilTurnEnds()
	testwait.Receive(t, "the daemon to take the turn's report", taken)
	close(clock.release)
	want := "could not report the outcome of turn 1 (clean): " + errReportTimeout.Error()
	r.waitFor("the bridge to log the report given up at its bound: "+want, func() bool { return strings.Contains(r.log.String(), want) })
}

type reportingRig struct {
	*rig
	reports chan claim.TurnOutcomeRequest
	answer  func(claim.TurnOutcomeRequest) claim.TurnOutcomeResponse
}

const testBootToken = "boot-token-of-this-launch"

func TestTheBridgeReportsEachCapacityRetryOnce(t *testing.T) {
	t.Parallel()
	for _, status := range []int{429, 529} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			fixture, err := os.ReadFile(filepath.Join("testdata", fmt.Sprintf("api-error-%d.jsonl", status)))
			if err != nil {
				t.Fatal(err)
			}
			lines := bytes.Split(bytes.TrimSpace(fixture), []byte("\n"))
			if len(lines) != 5 {
				t.Fatalf("capacity fixture has %d frames, want init, two retries, assistant error, and result", len(lines))
			}

			type reportBody struct {
				BootToken  string          `json:"bootToken"`
				Generation uint64          `json:"generation"`
				Count      uint64          `json:"capacityRefusalCount"`
				Activity   json.RawMessage `json:"activity"`
				Refusals   []struct {
					Ordinal uint64 `json:"ordinal"`
					Status  int    `json:"status"`
					AgeMS   int64  `json:"ageMs"`
				} `json:"capacityRefusals"`
			}
			reports := make(chan reportBody, 8)
			release := make(chan struct{})
			var calls atomic.Int32
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/legion/v1/claims/activity" {
					t.Errorf("bridge sent %s %s, want POST /legion/v1/claims/activity", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				var body reportBody
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode the bridge report: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reports <- body
				if calls.Add(1) == 1 {
					select {
					case <-release:
					case <-t.Context().Done():
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(daemon.Close)
			tokenFile := filepath.Join(t.TempDir(), "boot-token")
			if err := os.WriteFile(tokenFile, []byte(testBootToken), 0o600); err != nil {
				t.Fatal(err)
			}
			logger := log.New(io.Discard, "", 0)
			b := &bridge{
				ctx: t.Context(), log: logger, setModelNamed: true, initializeBound: make(chan time.Time),
				reports: startTurnReports(Config{DaemonURL: daemon.URL, BootTokenFile: tokenFile, Generation: 4}, logger),
			}
			t.Cleanup(b.reports.stopCapacityRefusals)
			b.fromClaude(lines[0])
			b.fromClaude(lines[1])
			first := testwait.Receive(t, "the first retry reported before any terminal result", reports)
			if first.Count != 1 || len(first.Refusals) != 1 {
				t.Fatalf("the first retry reported %+v, want one refusal", first)
			}
			for _, line := range lines[1:] {
				b.fromClaude(line)
				b.fromClaude(line)
			}
			close(release)

			last := testwait.Receive(t, "the bridge to retry the activity report with all three refusals", reports)
			if last.BootToken != testBootToken || last.Generation != 4 || len(last.Activity) != 0 ||
				last.Count != 3 || len(last.Refusals) != 3 {
				t.Fatalf("the activity report was %+v, want three distinct refusals and only launch credentials", last)
			}
			for i, refusal := range last.Refusals {
				if refusal.Ordinal != uint64(3-i) || refusal.Status != status || refusal.AgeMS < 0 || refusal.AgeMS > 60_000 {
					t.Fatalf("refusal %d = %+v, want ordinal %d, status %d and a recent age", i, refusal, 3-i, status)
				}
			}
		})
	}
}

func newReportingRig(t *testing.T, args ...string) *reportingRig {
	t.Helper()
	return newReportingRigOn(t, nil, args...)
}

func newReportingRigOn(t *testing.T, clock Clock, args ...string) *reportingRig {
	t.Helper()
	r := &reportingRig{
		reports: make(chan claim.TurnOutcomeRequest, 16),
		answer:  func(claim.TurnOutcomeRequest) claim.TurnOutcomeResponse { return claim.TurnOutcomeResponse{} },
	}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/legion/v1/claims/turn-outcome" {
			t.Errorf("the bridge posted to %s, want the turn-outcome route", request.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("read the bridge's report: %v", err)
			return
		}
		var report claim.TurnOutcomeRequest
		if err := json.Unmarshal(body, &report); err != nil {
			t.Errorf("decode the bridge's report %s: %v", body, err)
			return
		}
		r.reports <- report
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(r.answer(report))
	}))
	t.Cleanup(daemon.Close)
	tokenFile := filepath.Join(t.TempDir(), "boot-token")
	if err := os.WriteFile(tokenFile, []byte(testBootToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.rig = startRig(t, []string{
		"LEGION_DAEMON_URL=" + daemon.URL,
		"LEGION_BOOT_TOKEN_FILE=" + tokenFile,
		"LEGION_GENERATION=4",
	}, clock, args...)
	return r
}

func (r *reportingRig) reported() claim.TurnOutcomeRequest {
	r.t.Helper()
	select {
	case report := <-r.reports:
		return report
	case <-time.After(waitBound(r.t)):
		r.t.Fatalf("the bridge reported no turn before its testwait bound expired; the bridge logged:\n%s", r.log)
		return claim.TurnOutcomeRequest{}
	}
}

func (r *rig) untilTurnEnds() {
	r.t.Helper()
	for r.next()["type"] != "agent_end" {
	}
	r.expect("prompt_result", nil)
}

func TestTheBridgeReportsEveryTurnItEndsCleanAndRefusedAlike(t *testing.T) {
	t.Parallel()
	r := newReportingRig(t, "-p", "--resume", sessionID)

	r.prompt("p1", "say hello")
	r.expect("agent_start", nil)
	r.untilTurnEnds()

	clean := r.reported()
	want := claim.TurnOutcomeRequest{
		BootToken: testBootToken, Generation: 4, Sequence: 1, Outcome: claim.TurnClean,
	}
	if clean != want {
		t.Fatalf("the clean turn was reported %+v, want %+v", clean, want)
	}

	r.prompt("p2", "api-error-529 the provider refused")
	r.expect("agent_start", nil)
	r.untilTurnEnds()

	refused := r.reported()
	if refused.Outcome != claim.TurnRefused || refused.Sequence != 2 || refused.Generation != 4 {
		t.Fatalf("the refused turn was reported %+v, want the second turn of generation 4 refused", refused)
	}
	if refused.Message == "" || refused.BootToken != testBootToken {
		t.Fatalf("the refused turn was reported %+v, want the provider's message and the launch's boot token", refused)
	}
	if refused.HTTPStatus != 529 || refused.Unprompted {
		t.Fatalf("the refused turn was reported %+v, want the 529 Claude Code named and no unprompted mark: the daemon's prompt ran it", refused)
	}
}

func TestOnlyTheStepsTheProviderRefusedAreReportedRefused(t *testing.T) {
	t.Parallel()
	r := newReportingRig(t, "-p", "--resume", sessionID)

	r.prompt("p1", "maxturns worked to the cap")
	r.expect("agent_start", nil)
	r.untilTurnEnds()

	if report := r.reported(); report.Outcome != claim.TurnClean || report.Message != "" {
		t.Fatalf("the turn Claude Code's own turn cap ended was reported %+v, want it clean", report)
	}

	inbox := r.dialInbox()
	r.prompt("p2", "fail-when go")
	r.expect("agent_start", nil)
	inbox.deliver("ev1", "say the CI is green")
	r.logged("Envoy delivery ev1 waits for the next step")
	r.release("go")
	r.untilTurnEnds()

	if report := r.reported(); report.Outcome != claim.TurnClean || report.Message != "" {
		t.Fatalf("the turn whose last step ran was reported %+v, want it clean: the provider answered after all", report)
	}
}

func TestARefusalWithNothingQueuedEndsItsTurnAndTheNextDeliveryIsANewOne(t *testing.T) {
	t.Parallel()
	r := newReportingRig(t, "-p", "--resume", sessionID)
	inbox := r.dialInbox()

	r.prompt("p1", "fail-when now")
	r.expect("agent_start", nil)
	r.release("now")
	r.untilTurnEnds()

	refused := r.reported()
	if refused.Outcome != claim.TurnRefused || refused.Sequence != 1 || refused.Message == "" {
		t.Fatalf("the refused turn was reported %+v, want the run's first turn refused with the provider's words", refused)
	}

	inbox.deliver("ev1", "say the CI is green")
	r.expect("agent_start", nil)
	for r.next()["type"] != "agent_end" {
	}

	clean := r.reported()
	if clean.Outcome != claim.TurnClean || clean.Sequence != 2 || clean.Message != "" {
		t.Fatalf("the delivery's turn was reported %+v, want the run's second turn clean: it is a turn of its own, and it clears the refusal", clean)
	}
	if !clean.Unprompted || refused.Unprompted {
		t.Fatalf("the prompt's turn was reported %+v and the delivery's %+v, want only the delivery's marked unprompted", refused, clean)
	}
	if answer := inbox.answer(); !answer.OK || answer.ID != "ev1" {
		t.Fatalf("the inbox answered %+v, want ev1 taken", answer)
	}
}

func TestABridgeWithNoDaemonReportsNothingAndStillBridges(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)

	r.prompt("p1", "say hello")
	r.expect("agent_start", nil)
	r.untilTurnEnds()
	r.quiet()
}

func TestAQueuedTaskPromptCannotReachClaudeAfterTheProjectPauses(t *testing.T) {
	t.Parallel()
	const message = "say queued workflow task"
	var paused, checked atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/legion/v1/claims/task":
			checked.Store(true)
			if paused.Load() {
				http.Error(w, "the project is paused", http.StatusConflict)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"task":"say queued workflow task","deliveryId":"d-held"}`))
		case "/legion/v1/claims/turn-outcome":
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected daemon request %s %s", req.Method, req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "boot-token")
	if err := os.WriteFile(tokenFile, []byte(testBootToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := startRig(t, []string{
		"FAKE_CLAUDE_INITIALIZE=hold", "LEGION_DAEMON_URL=" + server.URL,
		"LEGION_BOOT_TOKEN_FILE=" + tokenFile, "LEGION_GENERATION=4",
	}, &stopClock{}, "--resume", sessionID)
	r.sawInput(`"subtype":"initialize"`)
	if _, err := io.WriteString(r.daemon, `{"type":"prompt","id":"held","deliveryId":"d-held","message":"`+message+`","taskLaunch":{"issue":"ACME-7","task":"work","attempt":"69326bfc-0e78-4c5e-9422-f5b742272dff","launch":1}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(r.daemon, `{"type":"get_state","id":"after-held"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	r.expect("response", map[string]any{"id": "after-held", "success": true})
	if strings.Contains(r.recorded(), message) || checked.Load() {
		t.Fatal("the task escaped the startup hold")
	}
	paused.Store(true)
	r.release("initialize")
	answer := r.expect("response", map[string]any{"id": "held", "command": "prompt"})
	if answer["success"] == true {
		r.sawInput(message)
		t.Fatal("the previously queued task reached Claude after the daemon entered pause")
	}
	if !checked.Load() {
		t.Fatal("the bridge refused the task without reading the current daemon authority")
	}
	r.quiet()
	if strings.Contains(r.recorded(), message) {
		t.Fatal("the refused task was forwarded to Claude")
	}
}
