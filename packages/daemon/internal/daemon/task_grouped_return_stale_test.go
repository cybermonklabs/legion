package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAStaleGroupedReturnKeepsItsSavedRefusalThroughTheDaemon(t *testing.T) {
	t.Parallel()
	for _, custody := range []bool{true, false} {
		name, reason := "superseded_input", "the failed attempt or its inputs changed"
		if custody {
			name, reason = "custody", "the failed attempt's holder changed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			front := httptest.NewServer(mux)
			t.Cleanup(front.Close)
			setup := prepareGroupedReturnWith(t, groupedReturnOptions{close: true}, "DISPATCH_PROOF_ORIGINS="+front.URL)
			r, client := setup.rig, setup.client
			a, joined, pull := setup.a, setup.join.Commit, setup.pull
			tester := takeAttestationTask(r, client, "t", claim.RoleTester, joined, 0, pull)
			reviewer := takeAttestationTask(r, client, "r", claim.RoleReviewer, joined, pull)
			recordAttestationCheck(r, joined, "fail")
			awaitAttestationCheck(r, client, joined, "no", "fail")
			r.d.stop()
			var receipts [2]report.Receipt
			for i, c := range []struct {
				task  attestationTask
				facts report.Facts
			}{
				{tester, report.Facts{Summary: "Test found that A fails the joined-input check.", Commit: joined, FailedTasks: []string{"a"}, Body: "{}"}},
				{reviewer, report.Facts{Summary: "Review found that A omits the required input validation.", Commit: joined, Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"}},
			} {
				receipt, err := c.task.send(t, client, c.facts)
				if err != nil || receipt.ID == "" || receipt.Status == report.Historical {
					t.Fatalf("record checker %s's failure of A: %+v (%v)", c.task.start.Run, receipt, err)
				}
				receipts[i] = receipt
			}

			gate := gateGroupedReturns(r, mux, front.URL)
			r.restartAttestation()
			held := gate.arrived(t, 1)[0]
			var stale report.TaskTake
			if err := json.Unmarshal([]byte(held.body), &stale); err != nil || stale.Retry == nil || stale.Retry.Attempt != a.Run {
				t.Fatalf("the daemon's first held request is not a return of A's attempt %s: %s?%s %s (%v)", a.Run, held.path, held.query, held.body, err)
			}
			slot := typedPlanSlot(t, readTypedPlan(t, client, r.key), "a")
			team := attestationAttempt(t, readTypedPlan(t, client, r.key), a.Run).TeamRun
			other := uuid.NewString()
			if custody {
				moveStaleReturnCustody(t, setup, a.Run, other)
			} else {
				bumpStaleReturnReadiness(t, setup, slot.Key)
			}
			before := readStaleReturnCustody(t, client, r.key)
			if before.attempt != a.Run || custody != (before.team == other) || custody != (before.revision == stale.ReadinessRevision) {
				t.Fatalf("the planted change did not hold: custody %+v, original team %s, held revision %d", before, team, stale.ReadinessRevision)
			}
			bus, err := nats.Connect(r.cfg.NatsURLs[0])
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(bus.Close)
			inbox, _ := findingInbox(t, setup.listener, bus, r.worker(claim.RoleArchitect))

			answered := gate.pass(t, 0)
			if answered.status != http.StatusConflict || !strings.Contains(answered.answer, `"RUN_REPORT_CONFLICT"`) ||
				!strings.Contains(answered.answer, reason) {
				t.Fatalf("the stale return %s was answered %d %s, want HTTP 409 RUN_REPORT_CONFLICT naming %q", stale.RequestID, answered.status, answered.answer, reason)
			}
			requireStaleReturnTold(t, r, inbox, stale.RequestID, slot.Key, reason)
			if after := readStaleReturnCustody(t, client, r.key); !after.same(before) {
				t.Fatalf("the refused return changed A's custody or attempts: before %+v, after %+v", before, after)
			}
			requireStaleReturnSaved(t, r, stale.RequestID, true, "")

			if custody {
				moveStaleReturnCustody(t, setup, a.Run, team)
				bumpStaleReturnReadiness(t, setup, slot.Key)
			} else {
				r.restartAttestation()
				gate.open()
				awaitStaleReturnGrant(t, setup, receipts)
			}
			changed := readStaleReturnCustody(t, client, r.key)
			status, replayed := replayStaleReturn(t, r, gate.origin, held)
			if status != answered.status || replayed != answered.answer {
				t.Fatalf("the replay of refused return %s answered %d %s, want the saved %d %s", stale.RequestID, status, replayed, answered.status, answered.answer)
			}
			if after := readStaleReturnCustody(t, client, r.key); !after.same(changed) {
				t.Fatalf("the replayed return changed A's custody or attempts: before %+v, after %+v", changed, after)
			}
			requireStaleReturnSaved(t, r, stale.RequestID, true, "")
			if custody {
				r.restartAttestation()
				gate.open()
				awaitStaleReturnGrant(t, setup, receipts)
			}
			fresh := slices.DeleteFunc(gate.all(), func(seen *staleReturnHTTP) bool { return seen.requestID() == stale.RequestID })
			view := readTypedPlan(t, client, r.key)
			repaired := typedPlanSlot(t, view, "a").Attempt
			if len(fresh) == 0 || slices.ContainsFunc(fresh, func(seen *staleReturnHTTP) bool { return seen.requestID() != fresh[0].requestID() }) {
				t.Fatalf("the daemon did not decide one new return on the current facts: %d other requests", len(fresh))
			}
			requireStaleReturnSaved(t, r, fresh[0].requestID(), false, repaired)
			t.Logf("Dispatch refused %s with %q, replayed the same answer, and granted the fresh return %s as attempt %s",
				stale.RequestID, reason, fresh[0].requestID(), repaired)
		})
	}
}

type staleReturnCustody struct {
	attempt, team string
	revision      int64
	attempts      []string
}

func (c staleReturnCustody) same(other staleReturnCustody) bool {
	return c.attempt == other.attempt && c.team == other.team && c.revision == other.revision && slices.Equal(c.attempts, other.attempts)
}

func readStaleReturnCustody(t *testing.T, client *dispatch.HTTPClient, issue string) staleReturnCustody {
	t.Helper()
	view := readTypedPlan(t, client, issue)
	slot := typedPlanSlot(t, view, "a")
	custody := staleReturnCustody{attempt: slot.Attempt, team: attestationAttempt(t, view, slot.Attempt).TeamRun, revision: slot.ReadinessRevision}
	for _, attempt := range view.Attempts {
		custody.attempts = append(custody.attempts, attempt.ID)
	}
	slices.Sort(custody.attempts)
	return custody
}

func moveStaleReturnCustody(t *testing.T, setup groupedReturnSetup, attempt, team string) {
	t.Helper()
	tag, err := setup.provider.Exec(t.Context(), `update workflow_task_attempts set team_run = $3::uuid where issue_key = $1 and id = $2::uuid`,
		setup.rig.key, attempt, team)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give A's attempt %s to team run %s: %d rows (%v)", attempt, team, tag.RowsAffected(), err)
	}
}

func bumpStaleReturnReadiness(t *testing.T, setup groupedReturnSetup, task string) {
	t.Helper()
	tag, err := setup.provider.Exec(t.Context(), `update workflow_task_slots set readiness_revision = readiness_revision + 1
		where issue_key = $1 and task_key = $2`, setup.rig.key, task)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("supersede the inputs of task %s: %d rows (%v)", task, tag.RowsAffected(), err)
	}
}

func requireStaleReturnTold(t *testing.T, r *tasksRig, inbox <-chan idleRigEnvelope, request, task, reason string) {
	t.Helper()
	architect, err := claim.NewToken(string(r.project), r.key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	prefix := fmt.Sprintf("Dispatch refused the return of task %s in %s. ", task, r.key)
	timer := time.NewTimer(stepRecordsWait)
	defer timer.Stop()
	for {
		select {
		case envelope := <-inbox:
			if text := envelope.text(); strings.Contains(text, prefix) && strings.Contains(text, reason) {
				var told bool
				if err := r.st.Pool().QueryRow(t.Context(), `select exists (select from processed_events where source = 'task-return-refused' and event_id = $1)`,
					request).Scan(&told); err != nil || !told {
					t.Fatalf("the daemon did not record that it told the architect of refused request %s: %v", request, err)
				}
				t.Logf("The architect %s received %q", architect, text)
				return
			}
		case <-timer.C:
			t.Fatalf("the architect %s received no relay of the refused return of %s naming %q", architect, task, reason)
		}
	}
}

func requireStaleReturnSaved(t *testing.T, r *tasksRig, request string, refused bool, attempt string) {
	t.Helper()
	var saved string
	var gotRefused bool
	var err error
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		err = r.st.Pool().QueryRow(t.Context(), `select coalesce(attempt::text, ''), refused from task_take_requests where request_id = $1::uuid`,
			request).Scan(&saved, &gotRefused)
		return err == nil && gotRefused == refused && saved == attempt
	}) {
		t.Fatalf("the daemon saved request %s with attempt %q, refused %v, want attempt %q, refused %v (%v)", request, saved, gotRefused, attempt, refused, err)
	}
}

func awaitStaleReturnGrant(t *testing.T, setup groupedReturnSetup, receipts [2]report.Receipt) {
	t.Helper()
	r, client := setup.rig, setup.client
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the fresh return of A on the current facts", func() bool {
		attempt := typedPlanSlot(t, readTypedPlan(t, client, r.key), "a").Attempt
		return attempt != "" && attempt != setup.a.Run
	})
	view := readTypedPlan(t, client, r.key)
	repair := attestationAttempt(t, view, typedPlanSlot(t, view, "a").Attempt)
	if groupedReturnAttempts(view) != 2 || repair.Previous != setup.a.Run || len(repair.Findings) != 2 ||
		!slices.Contains(repair.Findings, receipts[0].ID) || !slices.Contains(repair.Findings, receipts[1].ID) {
		t.Fatalf("the fresh decision did not return A once with both findings %s and %s: %+v", receipts[0].ID, receipts[1].ID, repair)
	}
}

func replayStaleReturn(t *testing.T, r *tasksRig, origin string, held *staleReturnHTTP) (int, string) {
	t.Helper()
	cfg := r.cfg
	cfg.DispatchURL, cfg.DispatchTokenBroker = origin, true
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(t.Context(), cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, origin+held.raw+"?"+held.query, strings.NewReader(held.body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header = held.header.Clone()
	request.Header.Del("Authorization")
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatalf("replay the refused return %s: %v", held.path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(answer)
}

type staleReturnHTTP struct {
	path, raw, query, body string
	header                 http.Header
	pass, done             chan struct{}
	status                 int
	answer                 string
}

func (h *staleReturnHTTP) requestID() string {
	var take report.TaskTake
	_ = json.Unmarshal([]byte(h.body), &take)
	return take.RequestID
}

type staleReturnGate struct {
	origin string
	mu     sync.Mutex
	seen   []*staleReturnHTTP
	opened chan struct{}
	once   sync.Once
}

func gateGroupedReturns(r *tasksRig, mux *http.ServeMux, front string) *staleReturnGate {
	r.t.Helper()
	origin, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		r.t.Fatal(err)
	}
	type requestKey struct{}
	g := &staleReturnGate{origin: strings.TrimSuffix(origin.String(), "/"), opened: make(chan struct{})}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.ModifyResponse = func(response *http.Response) error {
		seen, monitored := response.Request.Context().Value(requestKey{}).(*staleReturnHTTP)
		if !monitored {
			return nil
		}
		answer, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(answer))
		g.mu.Lock()
		seen.status, seen.answer = response.StatusCode, string(answer)
		g.mu.Unlock()
		close(seen.done)
		return nil
	}
	prefix := "/api/v2/issues/" + r.key + "/tasks/"
	mux.HandleFunc("/", func(w http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost && strings.HasPrefix(request.URL.Path, prefix) && strings.HasSuffix(request.URL.Path, "/take") &&
			request.URL.Query().Has("return") {
			payload, err := io.ReadAll(request.Body)
			_ = request.Body.Close()
			if err != nil {
				http.Error(w, "test gate could not read the task return", http.StatusBadRequest)
				return
			}
			request.Body = io.NopCloser(bytes.NewReader(payload))
			seen := &staleReturnHTTP{path: request.URL.Path, raw: request.URL.EscapedPath(), query: request.URL.RawQuery, body: string(payload),
				header: request.Header.Clone(), pass: make(chan struct{}), done: make(chan struct{})}
			g.mu.Lock()
			g.seen = append(g.seen, seen)
			g.mu.Unlock()
			select {
			case <-seen.pass:
			case <-g.opened:
			case <-request.Context().Done():
				return
			}
			request = request.WithContext(context.WithValue(request.Context(), requestKey{}, seen))
		}
		proxy.ServeHTTP(w, request)
	})
	r.cfg.DispatchURL = front
	return g
}

func (g *staleReturnGate) all() []*staleReturnHTTP {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.seen)
}

func (g *staleReturnGate) arrived(t *testing.T, count int) []*staleReturnHTTP {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d held task returns", count), func() ([]*staleReturnHTTP, bool) {
		seen := g.all()
		return seen, len(seen) >= count
	})
}

func (g *staleReturnGate) pass(t *testing.T, i int) *staleReturnHTTP {
	t.Helper()
	seen := g.all()[i]
	close(seen.pass)
	testwait.Until(t, "Dispatch's answer to the held return "+seen.requestID(), func() (struct{}, bool) {
		select {
		case <-seen.done:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	g.mu.Lock()
	defer g.mu.Unlock()
	return seen
}

func (g *staleReturnGate) open() {
	g.once.Do(func() { close(g.opened) })
}
