package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRefusedTakeInStillLetsIndependentAdmissionPromote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code string
		status     int
	}{
		{"architect of another tree", "ISSUE_OUTSIDE_TREE", http.StatusForbidden},
		{"plan from another tree", "TAKE_IN_PLANNED", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTakeInRig(t, 2, nil)
			root, other := r.key, r.issues[1].key
			child := newTakeInChild(r)
			path := "/api/v1/issues/" + child
			architect := r.workerOf(other, claim.RoleArchitect)
			if tc.status == http.StatusConflict {
				r.person(http.MethodPatch, path, map[string]any{"parent": other, "status": "backlog"}, http.StatusOK, nil)
				r.on(other)
				artifact := r.documentOf(child, "plan.md", planOf("implementer", "tester"))
				if status, body := r.registerPlanOf(child, artifact, 1); status != http.StatusOK {
					t.Fatalf("register plan in %s = %d %s", other, status, body)
				}
				r.person(http.MethodPatch, path, map[string]any{"parent": nil}, http.StatusOK, nil)
				architect = r.workerOf(root, claim.RoleArchitect)
			}
			var before, after createdIssue
			r.person(http.MethodGet, path, nil, http.StatusOK, &before)
			status, body := r.d.request(http.MethodPost, takeInPath, takeInBody(architect.grant(), root, child), false)
			if status != tc.status || !strings.Contains(string(body), tc.code) {
				t.Fatalf("take-in = %d %s, want %d %s", status, body, tc.status, tc.code)
			}
			r.person(http.MethodGet, path, nil, http.StatusOK, &after)
			if before.LastSeq != after.LastSeq {
				t.Fatalf("refused take-in moved %s from Dispatch sequence %d to %d", child, before.LastSeq, after.LastSeq)
			}
			queueTakeInRoot(r, child)
			awaitTakeInSlot(r, child)
			r.awaitLaunch(r.tokenOf(child, claim.RoleArchitect))
		})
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
