package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func (r *ownerStepsRig) checkOpened() bool {
	r.t.Helper()
	var open bool
	if err := r.st.Pool().QueryRow(context.Background(), `select exists (select 1 from production_checks where issue = $1)`, r.key).Scan(&open); err != nil {
		r.t.Fatalf("read whether %s has a production check: %v", r.key, err)
	}
	return open
}

func (r *ownerStepsRig) lookOpens(c *stepClaimant) (time.Time, string) {
	t := r.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the merge to open "+r.key+"'s production check", r.checkOpened)
	if check := readProductionCheck(t, r.st.Pool(), r.records, r.key); check.Role != claim.RoleTester || check.Looks != 1 || !check.LookOpen || !check.Open() {
		t.Fatalf("the check the merge of %s opened is %+v, want look 1 open for the tester", r.key, check)
	}
	if got := string(r.d.state().Issues[r.key].Phase); got != string(phase.Verifying) {
		t.Fatalf("%s stands in %s while its production check is open, want verifying: its close waits for the check", r.key, got)
	}
	prompt, told := c.receiveWithin(stepRecordsWait, r.reattach)
	if !told {
		held := r.d.claim(c.token)
		t.Fatalf("%s's tester was told nothing within %s: its claim is %s, and the daemon launched it %v",
			r.key, stepRecordsWait, held.State, r.launchesOfRole(claim.RoleTester))
	}
	if lead := "Production check of " + r.key + ":"; !strings.HasPrefix(prompt.Message, lead) && !strings.Contains(prompt.Message, "\n\n"+lead) {
		t.Fatalf("%s's tester was told %q, want the first look of the production check", r.key, prompt.Message)
	}
	c.answer()
	c.startTurn(prompt)
	opened, err := checkOpenedAt(prompt.Message)
	if err != nil {
		t.Fatalf("the production check task %v: %s", err, prompt.Message)
	}
	lookID, err := lookIDOf(prompt.Message)
	if err != nil {
		t.Fatalf("the production check task %v: %s", err, prompt.Message)
	}
	return opened, lookID
}

func lookIDOf(task string) (string, error) {
	_, value, found := strings.Cut(task, intake.LookIDLineOpen)
	id, _, closed := strings.Cut(value, intake.LookIDLineClose)
	if !found || !closed || id == "" {
		return "", errors.New("gives no look id")
	}
	return id, nil
}

func checkOpenedAt(task string) (time.Time, error) {
	_, value, found := strings.Cut(task, "check_opened_at `")
	value, _, closed := strings.Cut(value, "`")
	if !found || !closed {
		return time.Time{}, errors.New("names no check_opened_at")
	}
	opened, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("names a check_opened_at that is no RFC 3339 instant: %w", err)
	}
	return opened, nil
}

func (r *ownerStepsRig) reattach(c *stepClaimant) {
	t := r.t
	t.Helper()
	launch := lastLaunch(t, r.rt, c.token)
	if file := "/sessions/" + c.session + ".jsonl"; launch.ResumeSessionFile != file {
		t.Fatalf("the daemon launched %s again with the session file %q, want a resume of %s, its own session's", c.token, launch.ResumeSessionFile, file)
	}
	c.attach(launch)
}

func (r *ownerStepsRig) reportLook(c *stepClaimant, opened time.Time, lookID string) {
	t := r.t
	t.Helper()
	if status, body := r.complete(c, api.HandoffCompleteRequest{Summary: "production holds every requirement", Verdict: "pass", CheckOpenedAt: &opened, LookID: lookID}); status != http.StatusOK {
		t.Fatalf("the tester's report on %s's look = %d %s, want 200", r.key, status, body)
	}
	c.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the report to end "+r.key+"'s production check", func() bool {
		return !readProductionCheck(t, r.st.Pool(), r.records, r.key).Open()
	})
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the read after the check's close to close "+r.key, r.d.stateMeets(func(s api.State) bool {
		return string(s.Issues[r.key].Phase) == string(phase.Done)
	}))
}

const productionOutboxSweep = 100 * time.Millisecond

func productionPrefixProxy(t *testing.T, r *ownerStepsRig, watched *watchedKey, hook *atomic.Pointer[func(*http.Response) error]) {
	t.Helper()
	target, err := url.Parse(r.dispatch.base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	rowRead := func(request *http.Request) bool {
		key, ok := watched.load()
		return ok && request.Method == http.MethodGet && request.URL.Path == "/api/v2/issues/"+key &&
			request.URL.RawQuery == "exclude=artifacts"
	}
	director := proxy.Director
	proxy.Director = func(request *http.Request) {
		director(request)
		if rowRead(request) {
			request.Header.Set("Accept-Encoding", "identity")
		}
	}
	proxy.ModifyResponse = func(response *http.Response) error {
		if rowRead(response.Request) {
			if f := hook.Swap(nil); f != nil {
				return (*f)(response)
			}
		}
		return nil
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	r.cfg.DispatchURL = server.URL
	r.dispatch.acceptProofsAt(server.URL)
}

type watchedKey struct{ key atomic.Pointer[string] }

func (w *watchedKey) watch(key string) { w.key.Store(&key) }

func (w *watchedKey) load() (string, bool) {
	if key := w.key.Load(); key != nil {
		return *key, true
	}
	return "", false
}

type productionEventGate struct {
	mu             sync.Mutex
	check, verdict string
	held           map[int64]bool
	deferred       int
}

func (g *productionEventGate) arm(check, verdict string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.check, g.verdict = check, verdict
}

func (g *productionEventGate) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.deferred
}

func (g *productionEventGate) release(id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held == nil {
		g.held = map[int64]bool{}
	}
	g.held[id] = false
}

func (g *productionEventGate) deferResult(t *testing.T, checks *doneByChecksRig, check, verdict string) string {
	t.Helper()
	before := g.count()
	g.arm(check, verdict)
	result := checks.recordCheck(check, verdict, doneByChecksMergeCommit)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the first delivery of "+result+" to be deferred", func() bool {
		return g.count() == before+1
	})
	return result
}

func (g *productionEventGate) replay(t *testing.T, checks *doneByChecksRig, event doneByChecksEvent) time.Time {
	t.Helper()
	g.release(event.ID)
	return replayProductionEvent(t, checks, event)
}

func (g *productionEventGate) blocks(event doneByChecksEvent) bool {
	if event.Type != "result.recorded" {
		return false
	}
	var result struct {
		Check   string `json:"check_block_id"`
		Verdict string `json:"verdict"`
	}
	if json.Unmarshal(event.Payload, &result) != nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if held, known := g.held[event.ID]; known {
		return held
	}
	if g.check == "" || result.Check != g.check || result.Verdict != g.verdict {
		return false
	}
	if g.held == nil {
		g.held = map[int64]bool{}
	}
	g.held[event.ID] = true
	g.check, g.verdict = "", ""
	g.deferred++
	return true
}

func (g *productionEventGate) proxy(t *testing.T, r *ownerStepsRig, watched *watchedKey) {
	t.Helper()
	target, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	eventRead := func(request *http.Request) bool {
		key, ok := watched.load()
		return ok && request.Method == http.MethodGet && request.URL.Path == "/api/v2/issues/"+key+"/events" &&
			request.URL.Query().Get("ids") != ""
	}
	director := proxy.Director
	proxy.Director = func(request *http.Request) {
		director(request)
		if eventRead(request) {
			request.Header.Set("Accept-Encoding", "identity")
		}
	}
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.StatusCode != http.StatusOK || !eventRead(response.Request) {
			return nil
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(body))
		var page struct {
			Items []doneByChecksEvent `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, event := range page.Items {
			if g.blocks(event) {
				return fmt.Errorf("the proof defers read-back of stored Dispatch event %d", event.ID)
			}
		}
		return nil
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.check, g.verdict, g.held = "", "", nil
	})
	r.cfg.DispatchURL = server.URL
	r.dispatch.acceptProofsAt(server.URL)
}

func productionConflict(check string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		block, held := read.check(check)
		if !held || block.PassStands.Answer != dispatch.PassStandsUnknown || block.PassStands.Reason != dispatch.PassStandsReasonPassAndFail {
			return fmt.Errorf("%s answers %+v, want unknown/pass_and_fail before retraction", check, block.PassStands)
		}
		return nil
	}
}

func retractProductionResults(t *testing.T, checks *doneByChecksRig, results ...string) time.Time {
	t.Helper()
	var applied time.Time
	for _, result := range results {
		before := productionResultEvent(t, checks, result)
		checks.person(http.MethodPost, "/api/v1/results/"+result+"/retract", map[string]string{
			"reason": "Withdraw this completed ordering probe as a standing code-check failure; the production report still requires reassessment.",
		}, http.StatusCreated, nil)
		applied = checks.awaitApplied("the retraction of result "+result, checks.key, func(event doneByChecksEvent) bool {
			var payload struct {
				ResultID string `json:"result_id"`
			}
			return event.Type == "result.retracted" && json.Unmarshal(event.Payload, &payload) == nil && payload.ResultID == result
		})
		if after := productionResultEvent(t, checks, result); !reflect.DeepEqual(before, after) {
			t.Fatalf("retracting result %s changed its original event: before %+v, after %+v", result, before, after)
		}
	}
	return applied
}

func productionResultEvent(t *testing.T, checks *doneByChecksRig, result string) doneByChecksEvent {
	t.Helper()
	event, found, err := checks.eventOf(checks.key, func(event doneByChecksEvent) bool {
		var payload struct {
			ResultID string `json:"result_id"`
		}
		return event.Type == "result.recorded" && json.Unmarshal(event.Payload, &payload) == nil && payload.ResultID == result
	})
	if err != nil || !found {
		t.Fatalf("find actual Dispatch event for result %s: found %t, error %v", result, found, err)
	}
	return event
}

func replayProductionEvent(t *testing.T, checks *doneByChecksRig, event doneByChecksEvent) time.Time {
	t.Helper()
	var stored []json.RawMessage
	if err := checks.personRead(fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", checks.key, event.ID), &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 {
		t.Fatalf("read stored Dispatch event %d of %s: got %d events, want one", event.ID, checks.key, len(stored))
	}
	id := intake.DispatchEventID(event.ID)
	applied, err := intake.Applied(t.Context(), checks.st.Pool(), "dispatch", []string{id})
	if err != nil {
		t.Fatal(err)
	}
	duplicates := func() int {
		count := 0
		for _, entry := range logLines[struct {
			Source  string `json:"source"`
			EventID string `json:"event_id"`
		}](checks.stepRecordsRig, "an intake fact was delivered again and dropped as already applied") {
			if entry.Source == "dispatch" && entry.EventID == id {
				count++
			}
		}
		return count
	}
	before := duplicates()
	checks.publishEnvelope("notifications.dispatch.issue."+checks.key+"."+event.Type, "dispatch", id, string(stored[0]))
	at := checks.awaitProcessed("dispatch", id)
	if applied[id] {
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the consumer to deduplicate "+id, func() bool {
			return duplicates() > before
		})
	}
	return at
}
