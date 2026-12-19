package claudebridge

import (
	"encoding/json"
	"io"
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

// Only the overall wait expires: an attempt timeout must not consume the report's hour.
type reportClock struct {
	release chan struct{}
	now     atomic.Int64
}

func (c *reportClock) After(d time.Duration) <-chan time.Time {
	fires := make(chan time.Time, 1)
	if d == time.Hour {
		go func() {
			<-c.release
			c.now.Store(int64(d))
			fires <- time.Unix(0, 0).Add(d)
		}()
	}
	return fires
}

func (c *reportClock) Now() time.Time { return time.Unix(0, c.now.Load()) }

// A report that never receives an answer must name the overall bound when it ends.
func TestATurnReportCutByItsBoundNamesTheBound(t *testing.T) {
	taken, hang := make(chan struct{}, 1), make(chan struct{})
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		taken <- struct{}{}
		select {
		case <-hang:
		case <-request.Context().Done():
		}
	}))
	t.Cleanup(daemon.Close)
	t.Cleanup(func() { close(hang) }) // runs before daemon.Close, which waits for the handler
	tokenFile := filepath.Join(t.TempDir(), "boot-token")
	if err := os.WriteFile(tokenFile, []byte(testBootToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock := &reportClock{release: make(chan struct{})}
	r := startRig(t, []string{"LEGION_DAEMON_URL=" + daemon.URL, "LEGION_BOOT_TOKEN_FILE=" + tokenFile, "LEGION_GENERATION=4"},
		clock, "-p", "--resume", sessionID)
	r.prompt("p1", "say hello")
	r.untilTurnEnds()
	testwait.Receive(t, "the daemon to take the turn's report", taken)
	close(clock.release)
	r.waitFor("the bridge to log the report given up at the hour", func() bool {
		logged := r.log.String()
		return strings.Contains(logged, "could not report the outcome of turn 1") && strings.Contains(logged, "60 minutes")
	})
}

// reportingRig is a rig whose pane names a daemon: every turn the bridge ends is reported to the
// stub, which answers as the daemon's route does.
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

// reported is the next turn the bridge reported, waited for until deadlineMargin before the test
// binary's deadline (deadlineWait).
func (r *reportingRig) reported() claim.TurnOutcomeRequest {
	r.t.Helper()
	select {
	case report := <-r.reports:
		return report
	case <-time.After(deadlineWait(r.t)):
		r.t.Fatalf("the bridge reported no turn, %s before the test binary's deadline; the bridge logged:\n%s", deadlineMargin, r.log)
		return claim.TurnOutcomeRequest{}
	}
}

// untilTurnEnds reads the bridge's frames up to and including the turn's end, and the
// `prompt_result` behind it. A turn the daemon's prompt started ends with two frames, not one:
// `agent_end`, which names no prompt, because a turn Claude Code started by itself when a
// background task finished ends with one just like it, and then the `prompt_result` that says
// whose turn it was. Every turn of these cases is a prompt's, so leaving the second frame unread
// would hand it to the next read of the stream.
func (r *rig) untilTurnEnds() {
	r.t.Helper()
	for r.next()["type"] != "agent_end" {
	}
	r.expect("prompt_result", nil)
}

// The bridge reports every turn it ends, clean and refused alike, with its own sequence counted
// from 1 within the launch generation and the launch's boot token as its name: the daemon's count
// of refused turns is made of these reports and of nothing else. A step Claude Code ended with an
// error is the turn's refusal, carrying what it said and the status Claude Code named in
// api_error_status. Both turns ran the daemon's prompt, so neither report is marked unprompted:
// their prompt results judge them.
func TestTheBridgeReportsEveryTurnItEndsCleanAndRefusedAlike(t *testing.T) {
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

// A rig that reports to nobody posts no turn to a daemon the test process names: in a Legion pod
// the process carries the live daemon's URL, the role's boot token file and its generation, and a
// plain bridge test must never report a turn there.
func TestAPlainRigReportsNoTurnToTheDaemonTheTestProcessNames(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		t.Errorf("a plain rig posted %s to the daemon the test process names", request.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(daemon.Close)
	tokenFile := filepath.Join(t.TempDir(), "boot-token")
	if err := os.WriteFile(tokenFile, []byte("the role's boot token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEGION_DAEMON_URL", daemon.URL)
	t.Setenv("LEGION_BOOT_TOKEN_FILE", tokenFile)
	t.Setenv("LEGION_GENERATION", "4")
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", "say hello")
	r.expect("agent_start", nil)
	r.untilTurnEnds()
	// The bridge logs this line only when it makes no reporter.
	r.logged("reporting no turn outcomes: this pane names no LEGION_DAEMON_URL, no LEGION_BOOT_TOKEN_FILE, no LEGION_GENERATION")
}

// What the daemon counts is the provider refusing a turn, keyed on the result's own terminal
// reason as the pinned Claude Code writes it (providerFailed): a step
// Claude Code ended with its own cap on the steps of one turn (error_max_turns) is the worker
// having worked, not the provider refusing, and a turn whose newest step ran is the provider
// having answered after all. These outcomes report work the agent did, not provider refusals.
func TestOnlyTheStepsTheProviderRefusedAreReportedRefused(t *testing.T) {
	r := newReportingRig(t, "-p", "--resume", sessionID)

	r.prompt("p1", "maxturns worked to the cap")
	r.expect("agent_start", nil)
	r.untilTurnEnds()

	if report := r.reported(); report.Outcome != claim.TurnClean || report.Message != "" {
		t.Fatalf("the turn Claude Code's own turn cap ended was reported %+v, want it clean", report)
	}

	// The second turn's step is refused with a delivery already queued behind it, so the bridge
	// sends that delivery as the next step of the same turn and the turn ends on a step that ran.
	// The order is the test's to fix, not a race to be hoped for: the delivery goes in first, the
	// bridge's own log says it is queued, and only then is the refusal let go.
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

// The other order, which is the rule the one above could be mistaken for: a step the provider
// refused with nothing queued behind it ends its turn, and that turn is reported refused. A
// delivery that arrives after it starts a turn of its own rather than continuing the one that
// ended, and the step that runs there is a turn of its own, reported clean — which is what clears
// the refused run the daemon counts (bridge.go's result). That turn ran no prompt of the daemon's,
// so its report is marked unprompted, which is what has the daemon judge it from the report.
func TestARefusalWithNothingQueuedEndsItsTurnAndTheNextDeliveryIsANewOne(t *testing.T) {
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

// A pane that names no daemon reports nothing and bridges as it always did: a bridge run by hand
// has no claim to report to.
func TestABridgeWithNoDaemonReportsNothingAndStillBridges(t *testing.T) {
	r := newRig(t, "-p", "--resume", sessionID)

	r.prompt("p1", "say hello")
	r.expect("agent_start", nil)
	r.untilTurnEnds()
	r.quiet()
}

func TestR1TurnReportBridgeShutdown(t *testing.T) {
	taken, cancelled := make(chan struct{}, 1), make(chan struct{})
	hang := make(chan struct{})
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		_, _ = io.Copy(io.Discard, request.Body)
		taken <- struct{}{}
		select {
		case <-request.Context().Done():
			close(cancelled)
		case <-hang:
		}
	}))
	t.Cleanup(daemon.Close)
	t.Cleanup(func() { close(hang) })
	tokenFile := filepath.Join(t.TempDir(), "boot-token")
	if err := os.WriteFile(tokenFile, []byte(testBootToken), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRigWithEnv(t, []string{"LEGION_DAEMON_URL=" + daemon.URL, "LEGION_BOOT_TOKEN_FILE=" + tokenFile, "LEGION_GENERATION=4"},
		"-p", "--resume", sessionID)
	r.prompt("p1", "say hello")
	r.untilTurnEnds()
	testwait.Receive(t, "the daemon to hold the turn report", taken)
	r.stopped()
	code := testwait.Receive(t, "the bridge to exit with its reports stopped", r.done)
	r.done <- code
	testwait.Receive(t, "the real HTTP request to be cancelled by bridge shutdown", cancelled)
	if !strings.Contains(r.log.String(), "could not report the outcome of turn 1") {
		t.Fatalf("the bridge exited before its report ended: %s", r.log.String())
	}
}
