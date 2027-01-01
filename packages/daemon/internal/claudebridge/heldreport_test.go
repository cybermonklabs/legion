package claudebridge

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type heldClock struct {
	mu      sync.Mutex
	waiting map[time.Duration][]chan time.Time
	asked   chan struct{}
}

func (c *heldClock) After(d time.Duration) <-chan time.Time {
	fires := make(chan time.Time, 1)
	c.mu.Lock()
	c.waiting[d] = append(c.waiting[d], fires)
	c.mu.Unlock()
	select {
	case c.asked <- struct{}{}:
	default:
	}
	return fires
}

func (c *heldClock) pass(t *testing.T, d time.Duration) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the bridge to set a timer of %s", d), func() bool {
		c.mu.Lock()
		timers := c.waiting[d]
		delete(c.waiting, d)
		c.mu.Unlock()
		for _, fires := range timers {
			fires <- time.Unix(0, 0).Add(d)
		}
		return len(timers) > 0
	})
}

func (c *heldClock) set(d time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiting[d]) > 0
}

type heldReport struct {
	Method       string
	Path         string
	Bearer       string
	Actor        struct{ Kind, ID string }
	HeldMessages struct {
		Count  int
		Reason string
	}
}

type heldDispatch struct {
	t       *testing.T
	url     string
	clock   *heldClock
	reports chan heldReport
	mu      sync.Mutex
	answer  func(heldReport) (int, string)
}

const heldToken = "token-of-this-pane"

func newHeldDispatch(t *testing.T) *heldDispatch {
	t.Helper()
	d := &heldDispatch{
		t:       t,
		clock:   &heldClock{waiting: map[time.Duration][]chan time.Time{}, asked: make(chan struct{}, 1)},
		reports: make(chan heldReport, 64),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		var report heldReport
		if err := json.Unmarshal(body, &report); err != nil {
			t.Errorf("decode the bridge's report %s: %v", body, err)
		}
		report.Method, report.Path = request.Method, request.URL.Path
		report.Bearer = strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer ")
		d.mu.Lock()
		given := d.answer
		d.mu.Unlock()
		d.reports <- report
		status, answer := http.StatusOK, `{"outcome":"set"}`
		if given != nil {
			status, answer = given(report)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	d.url = server.URL
	return d
}

func (d *heldDispatch) answers(answer func(heldReport) (int, string)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answer = answer
}

func (d *heldDispatch) rig(env []string, args ...string) *rig {
	d.t.Helper()
	tokenFile := filepath.Join(d.t.TempDir(), "dispatch-token")
	if err := os.WriteFile(tokenFile, []byte(heldToken+"\n"), 0o600); err != nil {
		d.t.Fatal(err)
	}
	if env == nil {
		env = []string{"DISPATCH_URL=" + d.url, "DISPATCH_TOKEN_FILE=" + tokenFile}
	}
	return startRigWith(d.t, env, d.clock, func(cfg *Config) {
		cfg.Dispatch = func() (*dispatch.HTTPClient, error) {
			token, err := os.ReadFile(tokenFile)
			if err != nil {
				return nil, err
			}
			return dispatch.New(d.url, 1, dispatch.BearerTransport(strings.TrimSpace(string(token)), nil)), nil
		}
	}, args...)
}

func (d *heldDispatch) expect(count int) {
	d.t.Helper()
	d.check(testwait.Receive(d.t, fmt.Sprintf("a report of %d held messages", count), d.reports), count)
}

func (d *heldDispatch) until(count int) {
	d.t.Helper()
	for {
		report := testwait.Receive(d.t, fmt.Sprintf("a report of %d held messages", count), d.reports)
		if report.HeldMessages.Count > 0 && report.HeldMessages.Count < count {
			d.check(report, report.HeldMessages.Count)
			continue
		}
		d.check(report, count)
		return
	}
}

func (d *heldDispatch) check(report heldReport, count int) {
	d.t.Helper()
	if report.Method != http.MethodPatch || report.Path != "/api/v2/agents/"+sessionID || report.Bearer != heldToken ||
		report.Actor.Kind != "session" || report.Actor.ID != sessionID ||
		report.HeldMessages.Count != count || report.HeldMessages.Reason != dispatch.HeldTurnRunning {
		d.t.Fatalf("the bridge reported %+v, want PATCH /api/v2/agents/%s as the session itself, with %d messages held in a turn",
			report, sessionID, count)
	}
}

func (d *heldDispatch) none() {
	d.t.Helper()
	select {
	case report := <-d.reports:
		d.t.Fatalf("the bridge reported %+v, want no report yet", report)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestABusyTurnReportsItsHeldMessagesOnlyAfterTheWaitAndClearsThemAtTheEnd(t *testing.T) {
	t.Parallel()
	d := newHeldDispatch(t)
	r := d.rig(nil, "-p", "--resume", sessionID)
	d.expect(0)
	r.prompt("p1", "wait r1")
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "wait d1")
	inbox.deliver("ev2", "wait d2")
	r.logged("Envoy delivery ev2 waits for the next step")
	d.none()
	d.clock.pass(t, heldReportAfter)
	d.until(2)
	r.stopped()
	d.expect(0)
}

func TestSixteenHeldAreReportedAsSixteenAndTheOneBehindThemOnlyOnceItArrives(t *testing.T) {
	t.Parallel()
	d := newHeldDispatch(t)
	r := d.rig(nil, "-p", "--resume", sessionID)
	d.expect(0)
	r.prompt("p1", "wait r1")
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	for i := 1; i <= 16; i++ {
		inbox.deliver(fmt.Sprintf("f%02d", i), fmt.Sprintf("say f%02d", i))
	}
	r.logged("Envoy delivery f16 waits for the next step")
	d.clock.pass(t, heldReportAfter)
	d.until(16)
	d.none()
	inbox.deliver("send", "say the send")
	r.logged("Envoy delivery send waits for the next step")
	d.expect(17)
	r.release("r1")
	for i := 1; i <= 17; i++ {
		if answer := inbox.answer(); !answer.OK {
			t.Fatalf("the inbox answered %+v, want each held message taken", answer)
		}
	}
	for {
		report := testwait.Receive(t, "the reports as the held messages are taken", d.reports)
		if report.HeldMessages.Count == 0 {
			break
		}
	}
}

func TestAHeldCountClearsOnlyOnceClaudeCodeTakesTheMessage(t *testing.T) {
	t.Parallel()
	d := newHeldDispatch(t)
	r := d.rig(nil, "-p", "--resume", sessionID)
	d.expect(0)
	r.prompt("p1", "wait r1")
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "held e1")
	r.logged("Envoy delivery ev1 waits for the next step")
	d.clock.pass(t, heldReportAfter)
	d.expect(1)
	r.release("r1")
	r.waitFor("the held message to reach Claude Code", func() bool { return strings.Contains(r.recorded(), "held e1") })
	d.none()
	inbox.noAnswer()
	r.release("e1")
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
		t.Fatalf("the inbox answered %+v, want ev1 taken", answer)
	}
	d.expect(0)
}

func TestAFailedReportIsRetriedWithTheNewestCountAndChangesNoDelivery(t *testing.T) {
	t.Parallel()
	d := newHeldDispatch(t)
	r := d.rig(nil, "-p", "--resume", sessionID)
	d.expect(0)
	d.answers(func(heldReport) (int, string) {
		return http.StatusServiceUnavailable, `{"code":"UNAVAILABLE","error":"Dispatch is down"}`
	})
	r.prompt("p1", "wait r1")
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "wait d1")
	r.logged("Envoy delivery ev1 waits for the next step")
	d.clock.pass(t, heldReportAfter)
	d.expect(1)
	r.logged("could not report the 1 messages this session holds")
	d.answers(nil)
	inbox.deliver("ev2", "wait d2")
	r.logged("Envoy delivery ev2 waits for the next step")
	d.none()
	d.clock.pass(t, heldRetryPause)
	d.expect(2)
	inbox.noAnswer()
	r.release("r1")
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
		t.Fatalf("the inbox answered %+v, want ev1 taken", answer)
	}
}

func TestALateAnswerToAnOlderReportIsAwaitedBeforeTheNewestCountIsSent(t *testing.T) {
	t.Parallel()
	d := newHeldDispatch(t)
	r := d.rig(nil, "-p", "--resume", sessionID)
	d.expect(0)
	late := make(chan struct{})
	d.answers(func(heldReport) (int, string) {
		<-late
		return http.StatusOK, `{"outcome":"set"}`
	})
	r.prompt("p1", "wait r1")
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "wait d1")
	r.logged("Envoy delivery ev1 waits for the next step")
	d.clock.pass(t, heldReportAfter)
	d.expect(1)
	inbox.deliver("ev2", "wait d2")
	inbox.deliver("ev3", "wait d3")
	r.logged("Envoy delivery ev3 waits for the next step")
	d.none()
	d.answers(nil)
	close(late)
	d.expect(3)
	d.none()
}

func TestAResumedBridgeClearsTheCountAnEarlierBridgeLeftBeforeItHoldsAnything(t *testing.T) {
	t.Parallel()
	d := newHeldDispatch(t)
	r := d.rig(nil, "-p", "--resume", sessionID)
	d.expect(0)
	r.prompt("p1", "wait r1")
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "say d1")
	r.logged("Envoy delivery ev1 waits for the next step")
	d.none()
	r.release("r1")
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
		t.Fatalf("the inbox answered %+v, want ev1 taken", answer)
	}
	d.none()
}

func TestWithoutItsDispatchCredentialTheBridgeReportsNothingAndSaysSoOnce(t *testing.T) {
	t.Parallel()
	d := newHeldDispatch(t)
	r := d.rig([]string{"DISPATCH_URL=" + d.url}, "-p", "--resume", sessionID)
	r.prompt("p1", "wait r1")
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "wait d1")
	r.logged("reporting no held messages: this pane names no DISPATCH_TOKEN_FILE")
	d.none()
	if n := strings.Count(r.log.String(), "reporting no held messages"); n != 1 {
		t.Fatalf("the bridge said %d times that it reports no held messages, want once:\n%s", n, r.log)
	}
}

func TestADispatchThatDoesNotTakeTheReasonEndsTheReportsQuietly(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		status int
		answer string
	}{
		{http.StatusBadRequest, `{"code":"INVALID_BODY","error":"held_messages.reason is one of [record_unsaved]."}`},
		{http.StatusNotFound, `{"code":"NO_ROUTE","error":"no route"}`},
		{http.StatusMethodNotAllowed, `{"code":"METHOD_NOT_ALLOWED","error":"no PATCH"}`},
		{http.StatusGone, `{"code":"API_ROUTE_ENDED","error":"ended"}`},
	} {
		t.Run(fmt.Sprint(refusal.status), func(t *testing.T) {
			t.Parallel()
			d := newHeldDispatch(t)
			d.answers(func(heldReport) (int, string) { return refusal.status, refusal.answer })
			r := d.rig(nil, "-p", "--resume", sessionID)
			d.expect(0)
			r.prompt("p1", "wait r1")
			r.expect("agent_start", nil)
			inbox := r.dialInbox()
			inbox.deliver("ev1", "wait d1")
			r.logged("Envoy delivery ev1 waits for the next step")
			d.none()
			if d.clock.set(heldReportAfter) || d.clock.set(heldRetryPause) {
				t.Fatal("the bridge still waits to report after an older Dispatch refused the reason")
			}
			if strings.Contains(r.log.String(), "could not report") {
				t.Fatalf("the bridge logged a refusal of an older Dispatch:\n%s", r.log)
			}
			r.release("r1")
			if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
				t.Fatalf("the inbox answered %+v, want ev1 taken", answer)
			}
		})
	}
}
