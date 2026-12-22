package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRefusedTakeInStillLetsIndependentAdmissionPromote(t *testing.T) {
	t.Parallel()
	r := newTakeInRig(t, 2, nil)
	root, other := r.key, r.issues[1].key
	child := newTakeInChild(r)
	architect := r.workerOf(other, claim.RoleArchitect)
	grant := architect.grant()
	before := readTakeoverSnapshot(r, child)
	status, body := r.d.request(http.MethodPost, takeInPath, takeInBody(grant, root, child), false)
	requireTakeoverRefusal(t, "take_in by the architect of another tree", status, body, http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
	before.unchanged(r, child)
	queueTakeInRoot(r, child)
	awaitTakeInSlot(r, child)
	r.awaitLaunch(r.tokenOf(child, claim.RoleArchitect))
}

func TestTakeInKeepsAPlanFromAnotherTree(t *testing.T) {
	t.Parallel()
	var takeIns, takeovers atomic.Int32
	r := newTakeInRig(t, 2, func(board *scratchDispatch) string {
		return takeInProxy(t, board, func(proxy *httputil.ReverseProxy) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch {
				case takeInPOST(req):
					takeIns.Add(1)
				case takeoverPOST(req):
					takeovers.Add(1)
				}
				proxy.ServeHTTP(w, req)
			})
		})
	})
	root, other := r.key, r.issues[1].key
	child := newTakeInChild(r)
	path := "/api/v1/issues/" + child
	r.person(http.MethodPatch, path, map[string]any{"parent": other, "status": "backlog"}, http.StatusOK, nil)
	r.on(other)
	artifact := r.documentOf(child, "plan.md", planOf("implementer", "tester"))
	if status, body := r.registerPlanOf(child, artifact, 1); status != http.StatusOK {
		t.Fatalf("register plan in %s = %d %s, want 200", other, status, body)
	}
	r.person(http.MethodPatch, path, map[string]any{"parent": nil}, http.StatusOK, nil)
	before := r.storedPlan(child, 0)
	owner := r.workerOf(root, claim.RoleArchitect)
	takeOver(r, takeoverTerms{Issue: child, Tree: root, Parent: root, Operation: uuid.NewString()}, owner, &root)
	if takeovers.Load() == 0 || takeIns.Load() != 0 {
		t.Fatalf("taking over a selected plan called Dispatch's takeover route %d times and its take-in route %d times; want only the takeover route",
			takeovers.Load(), takeIns.Load())
	}
	assertTakeoverJoined(r, child, root, 1)
	assertTakeoverPlanKept(r, child, before)
	if got := r.storedPlan(child, 0); !slices.Contains(got.Version.Givers(), owner.token) {
		t.Fatalf("the receiving architect %s was not added to the givers of the waiting plan: %v", owner.token, got.Version.Givers())
	}
	r.on(root)
	r.openGate(phase.Planning)
	r.person(http.MethodPatch, path, map[string]string{"status": "todo"}, http.StatusOK, nil)
	r.key = child
	worker, step := r.stepWhere("the taken-over plan's first step", func(s taskStep) bool {
		return s.task == "a" && s.phase == string(phase.Implementing) && s.place == 1
	})
	generation := r.d.state().Issues[child].Generation
	if got := r.storedPlan(child, generation); worker.issue != child || worker.tree != root ||
		got == nil || got.Version.ArtifactID != artifact || got.Version.Version != 1 || !slices.Contains(got.Version.Givers(), owner.token) {
		t.Fatalf("%s's first worker ran in %s on %s with plan %+v, want the taken-over plan v1 in %s on %s", step.task, worker.tree, worker.issue, got, root, child)
	}
	r.editPlan(artifact, map[string]any{"op": "replace", "find": "Make the change the issue asks for.", "with": "Keep the diagnostic on its original line."}, 2)
	r.on(root)
	if status, body := r.registerPlanOf(child, artifact, 2); status != http.StatusOK {
		t.Fatalf("register version 2 by the taking architect = %d %s, want 200", status, body)
	}
	if got := r.storedPlan(child, generation); got == nil || got.Version.ArtifactID != artifact || got.Version.Version != 2 {
		t.Fatalf("the taking architect's version did not replace version 1 at generation %d: %+v", generation, got)
	}
	r.key = child
	r.workStep(worker, step)
}

func takeoverPOST(req *http.Request) bool {
	return req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/api/v2/issues/") && strings.HasSuffix(req.URL.Path, "/takeover")
}

func reservePlannedTakeover(r *tasksRig, terms takeoverTerms, taker *stepClaimant) {
	r.t.Helper()
	status, body := terms.takeIn(r, taker.grant())
	var answer api.TakeInResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Operation != terms.Operation || answer.Kind != "takeover" {
		r.t.Fatalf("take_in = %d %s, want a takeover reservation for %s", status, body, terms.Operation)
	}
}

func TestTakeoverDoesNotFallBackToTakeInOnAnOlderDispatch(t *testing.T) {
	var takeIns, takeovers atomic.Int32
	r := newTakeInRig(t, 2, func(board *scratchDispatch) string {
		return takeInProxy(t, board, func(proxy *httputil.ReverseProxy) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch {
				case takeoverPOST(req):
					takeovers.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"code":"NO_ROUTE","error":"no route for POST `+req.URL.Path+`"}`)
					return
				case takeInPOST(req):
					takeIns.Add(1)
				}
				proxy.ServeHTTP(w, req)
			})
		})
	})
	root, source := r.key, r.issues[1].key
	taker, manager := r.workerOf(root, claim.RoleArchitect), r.workerOf(source, claim.RoleArchitect)
	terms := takeoverTerms{Issue: source, Tree: root, Parent: root, Operation: uuid.NewString()}
	status, body := terms.acknowledge(r, manager.grant())
	acceptTakeoverAcknowledgement(t, terms.Operation, status, body)
	before := readTakeoverSnapshot(r, source)
	if before.shown["parent"] != nil || before.reservations != "[]" {
		t.Fatalf("the source already has a parent or reservation: %v, %s", before.shown["parent"], before.reservations)
	}
	reservePlannedTakeover(r, terms, taker)
	awaitTakeInOutcome(r, terms.Operation, "refused")
	var code string
	if err := r.st.Pool().QueryRow(t.Context(), `select refusal_code from take_ins where operation = $1`, terms.Operation).Scan(&code); err != nil ||
		code != "NO_ROUTE" || takeovers.Load() != 1 || takeIns.Load() != 0 {
		t.Fatalf("refused takeover = %s (err %v), %d takeover calls and %d take-in calls; want NO_ROUTE, one takeover and no fallback",
			code, err, takeovers.Load(), takeIns.Load())
	}
	after := readTakeoverSnapshot(r, source)
	if !reflect.DeepEqual(before.shown, after.shown) || !reflect.DeepEqual(before.events, after.events) ||
		before.issue != after.issue || before.management != after.management {
		t.Fatalf("an older Dispatch changed %s's issue or management: before %+v, after %+v", source, before, after)
	}
}

func TestTakeoverSettlesAStoredReceiptAfterTheIssueMovesAgain(t *testing.T) {
	committed := make(chan error, 1)
	moved := make(chan json.RawMessage)
	var writes atomic.Int32
	r := newTakeInRig(t, 3, func(board *scratchDispatch) string {
		return takeInProxy(t, board, func(proxy *httputil.ReverseProxy) http.Handler {
			forward := proxy.Director
			proxy.Director = func(req *http.Request) {
				forward(req)
				if takeoverPOST(req) {
					req.Header.Set("Accept-Encoding", "identity")
				}
			}
			proxy.ModifyResponse = func(response *http.Response) error {
				if !takeoverPOST(response.Request) {
					return nil
				}
				if writes.Add(1) != 1 {
					return fmt.Errorf("the stored takeover receipt was not accepted on its first delivery")
				}
				var reply struct {
					Issue     json.RawMessage `json:"issue"`
					TakenOver json.RawMessage `json:"taken_over"`
					Changed   bool            `json:"changed"`
				}
				defer response.Body.Close()
				if err := json.NewDecoder(response.Body).Decode(&reply); err != nil {
					committed <- err
					return err
				}
				if response.StatusCode != http.StatusOK || !reply.Changed || len(reply.TakenOver) == 0 {
					err := fmt.Errorf("Dispatch did not commit the parent-changing takeover: HTTP %d, %+v", response.StatusCode, reply)
					committed <- err
					return err
				}
				committed <- nil
				select {
				case reply.Issue = <-moved:
				case <-response.Request.Context().Done():
					return response.Request.Context().Err()
				}
				reply.Changed = false
				encoded, err := json.Marshal(reply)
				if err != nil {
					return err
				}
				response.Body = io.NopCloser(bytes.NewReader(encoded))
				response.ContentLength = int64(len(encoded))
				response.Header.Del("Content-Length")
				return nil
			}
			return proxy
		})
	})

	root, source, later := r.key, r.issues[1].key, r.issues[2].key
	taker, manager := r.workerOf(root, claim.RoleArchitect), r.workerOf(source, claim.RoleArchitect)
	terms := takeoverTerms{Issue: source, Tree: root, Parent: root, Operation: uuid.NewString()}
	status, body := terms.acknowledge(r, manager.grant())
	acceptTakeoverAcknowledgement(t, terms.Operation, status, body)
	reservePlannedTakeover(r, terms, taker)
	if err := testwait.Receive(t, "the takeover write to commit before its reply is read", committed); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/issues/" + source
	var first scratchIssue
	r.person(http.MethodGet, path, nil, http.StatusOK, &first)
	if first.Parent == nil || *first.Parent != root {
		t.Fatalf("Dispatch did not commit parent %s before the move: %+v", root, first)
	}
	r.person(http.MethodPatch, path, map[string]string{"parent": later}, http.StatusOK, nil)
	var latest json.RawMessage
	r.person(http.MethodGet, path, nil, http.StatusOK, &latest)
	var shown scratchIssue
	if err := json.Unmarshal(latest, &shown); err != nil || shown.Parent == nil || *shown.Parent != later {
		t.Fatalf("the replay fixture has no later parent %s: %s (%v)", later, latest, err)
	}
	select {
	case moved <- latest:
	case <-time.After(stepRecordsWait):
		t.Fatal("the daemon did not read the replay answer")
	}
	awaitTakeInOutcome(r, terms.Operation, "taken")
	if writes.Load() != 1 {
		t.Fatalf("the daemon called the takeover route %d times; want one replay answer", writes.Load())
	}
	var key string
	if err := r.st.Pool().QueryRow(t.Context(), `select parent from issues where key = $1`, source).Scan(&key); err != nil || key != later {
		t.Fatalf("settling the stored receipt left parent %q (err %v), want the current Dispatch parent %s", key, err, later)
	}
}

func TestPendingTakeInSettlesWhenDispatchRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code                string
		closeSource, closeTarget  bool
		movedTarget, wrongReceipt bool
	}{
		{name: "older Dispatch", code: "NO_ROUTE"},
		{name: "issue closes", code: "ISSUE_CLOSED", closeSource: true},
		{name: "taking tree closes", code: "ISSUE_CLOSED", closeTarget: true},
		{name: "taking root is under another Legion root", code: "TAKE_IN_NOT_PERMITTED", movedTarget: true},
		{name: "receipt names a different tree", code: "TAKE_IN_RECEIPT_MISMATCH", wrongReceipt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arrived, release := make(chan struct{}), make(chan struct{})
			var attempts atomic.Int32
			var released sync.Once
			continueWrite := func() { released.Do(func() { close(release) }) }
			roots := 1
			if tc.movedTarget {
				roots++
			}
			r := newTakeInRig(t, roots, func(board *scratchDispatch) string {
				origin, err := url.Parse(board.base)
				if err != nil {
					t.Fatal(err)
				}
				proxy := httputil.NewSingleHostReverseProxy(origin)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/take-in") {
						if attempts.Add(1) == 1 {
							close(arrived)
						}
						select {
						case <-release:
						case <-req.Context().Done():
							return
						}
						if tc.wrongReceipt {
							var request struct {
								Operation string `json:"operation"`
								Session   string `json:"session"`
								BlockID   string `json:"block_id"`
								Parent    string `json:"parent"`
							}
							if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
								http.Error(w, err.Error(), http.StatusBadRequest)
								return
							}
							key := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/api/v2/issues/"), "/take-in")
							w.Header().Set(dispatch.IdempotencyKeyHeader, req.Header.Get(dispatch.IdempotencyKeyHeader))
							w.Header().Set("Content-Type", "application/json")
							_ = json.NewEncoder(w).Encode(map[string]any{
								"issue": map[string]string{"key": key, "parent": request.Parent},
								"taken_in": map[string]string{"operation": request.Operation, "session": request.Session,
									"block_id": request.BlockID, "tree": "MISMATCH-1"},
								"changed": true,
							})
							return
						}
						if !tc.closeSource && !tc.closeTarget && !tc.movedTarget {
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusNotFound)
							fmt.Fprint(w, `{"code":"NO_ROUTE","error":"no route"}`)
							return
						}
					}
					proxy.ServeHTTP(w, req)
				}))
				t.Cleanup(server.Close)
				t.Cleanup(continueWrite)
				return server.URL
			})
			root, child := r.key, newTakeInChild(r)
			owner := r.workerOf(root, claim.RoleArchitect)
			var outer string
			if tc.movedTarget {
				outer = r.issues[1].key
				r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]string{"parent": outer}, http.StatusOK, nil)
				if got := r.d.state().Issues[root].Tree; got != root {
					t.Fatalf("the daemon's running root %s changed trees to %s", root, got)
				}
			}
			request := takeInBody(owner.grant(), root, child)
			status, body := r.d.request(http.MethodPost, takeInPath, request, false)
			var accepted struct {
				Operation string `json:"operation"`
				State     string `json:"state"`
			}
			if status != http.StatusOK || json.Unmarshal(body, &accepted) != nil || accepted.State != "pending" || accepted.Operation == "" {
				t.Fatalf("take_in = %d %s, want a pending operation", status, body)
			}
			select {
			case <-arrived:
			case <-time.After(stepRecordsWait):
				t.Fatal("the reserved operation did not reach Dispatch")
			}
			queueTakeInRoot(r, child)
			testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, child+" to wait in taking_in", func() bool {
				return slices.ContainsFunc(r.d.state().Admission.Held, func(hold api.HeldIssue) bool {
					return hold.Issue == child && hold.Reason == "taking_in"
				})
			})
			noRootLaunch(r, child)
			if tc.closeSource {
				r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "done"}, http.StatusOK, nil)
			}
			if tc.closeTarget {
				r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]string{"status": "done"}, http.StatusOK, nil)
			}
			continueWrite()
			var state, code, message string
			testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the Dispatch answer to settle the reservation", func() bool {
				return r.st.Pool().QueryRow(t.Context(), `select state, refusal_code, refusal_message from take_ins where operation = $1`, accepted.Operation).Scan(&state, &code, &message) == nil && state != "pending"
			})
			if state != "refused" || code != tc.code || attempts.Load() != 1 {
				t.Fatalf("take-in settled as %s %s after %d calls; want refused %s after one", state, code, attempts.Load(), tc.code)
			}
			if tc.movedTarget && (!strings.Contains(message, root) || !strings.Contains(message, outer)) {
				t.Fatalf("the destination refusal does not name both trees %s and %s: %s", root, outer, message)
			}
			if tc.wrongReceipt && (!strings.Contains(message, root) || !strings.Contains(message, "MISMATCH-1")) {
				t.Fatalf("the mismatched receipt refusal does not name both trees: %s", message)
			}
			var shown struct {
				Parent *string `json:"parent"`
			}
			r.person(http.MethodGet, "/api/v1/issues/"+child, nil, http.StatusOK, &shown)
			if shown.Parent != nil {
				t.Fatalf("refused take-in wrote a Dispatch parent: %s", *shown.Parent)
			}
			if tc.closeSource {
				r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "backlog"}, http.StatusOK, nil)
				testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the person's confirmation that the issue never merged", func() bool {
					var confirmed bool
					return r.st.Pool().QueryRow(t.Context(), `select never_merged_confirmed from issues where key = $1`, child).Scan(&confirmed) == nil && confirmed
				})
				r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "todo"}, http.StatusOK, nil)
			}
			awaitTakeInSlot(r, child)
			r.awaitLaunch(r.tokenOf(child, claim.RoleArchitect))
		})
	}
}
