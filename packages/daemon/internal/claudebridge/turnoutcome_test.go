package claudebridge

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type reportClock struct {
	release chan struct{}
}

func (reportClock) Now() time.Time { return time.Unix(0, 0) }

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
	wait := rigWait(r.t)
	select {
	case report := <-r.reports:
		return report
	case <-time.After(wait):
		r.t.Fatalf("the bridge reported no turn within %s; the bridge logged:\n%s", wait, r.log)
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
	r.queued("ev1")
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

func TestASendQueuedBeforeTheFirstReadLoadsRunsOnceAsATurnOfItsOwn(t *testing.T) {
	r := newReportingRig(t, "-p", "--resume", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()

	r.prompt("p1", "fail-when go")
	r.expect("agent_start", nil)
	inbox.deliver("ev1", "say the CI is green")
	r.logged("Envoy delivery ev1 waits for the next step")
	read := r.transcriptRead(held)
	r.release("go")
	r.untilTurnEnds()

	refused := r.reported()
	if refused.Outcome != claim.TurnRefused || refused.Sequence != 1 || refused.Unprompted {
		t.Fatalf("the prompt's turn was reported %+v, want the run's first turn refused: the Send waiting for the read was no step behind it", refused)
	}
	if strings.Contains(r.recorded(), "the CI is green") {
		t.Fatalf("Claude Code read the Send before the transcript's first read loaded:\n%s", r.recorded())
	}

	finishTranscript(t, read, "")
	r.expect("agent_start", nil)
	for r.next()["type"] != "agent_end" {
	}
	clean := r.reported()
	if clean.Outcome != claim.TurnClean || clean.Sequence != 2 || !clean.Unprompted {
		t.Fatalf("the Send's turn was reported %+v, want the run's second turn clean and unprompted", clean)
	}
	if answer := inbox.answer(); !answer.OK || answer.ID != "ev1" {
		t.Fatalf("the inbox answered %+v, want ev1 taken", answer)
	}
	r.quiet()
	if n := strings.Count(r.recorded(), `"text":"say the CI is green"`); n != 1 {
		t.Fatalf("Claude Code read the Send %d times, want once:\n%s", n, r.recorded())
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
