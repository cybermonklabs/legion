package daemon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestR57DoneWinsBeforeAnInFlightReopenCommits(t *testing.T) {
	t.Parallel()
	arrived := make(chan struct{})
	sent := make(chan struct{})
	answered := make(chan int, 1)
	allow := sync.OnceFunc(func() { close(sent) })
	r, worker := r57RunningRoot(t, func(r *ownerStepsRig) {
		proxy := reportReverseProxy(t, r.cfg.DispatchURL)
		isOpen := func(req *http.Request) bool {
			return req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/release/open")
		}
		proxy.ModifyResponse = func(response *http.Response) error {
			if isOpen(response.Request) {
				select {
				case answered <- response.StatusCode:
				default:
				}
			}
			return nil
		}
		first := sync.OnceFunc(func() { close(arrived) })
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if isOpen(req) {
				first()
				select {
				case <-sent:
				case <-req.Context().Done():
					return
				}
			}
			proxy.ServeHTTP(w, req)
		}))
		t.Cleanup(front.Close)
		r.cfg.DispatchURL = front.URL
	})
	t.Cleanup(allow)
	original := r57Task(r, r.key, "working")
	mark := len(r.rt.Calls())
	r57Move(r, r.key, "backlog")
	closed := r57WaitClosed(r, worker, original, mark)
	r57Move(r, r.key, "todo")
	testwait.Receive(t, "the real daemon's Open request before it reaches Dispatch", arrived)

	r57Move(r, r.key, "done")
	var snapshot dispatch.WorkflowSnapshot
	if err := r.personRead("/api/v2/issues/"+r.key+"/workflow", &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Open || snapshot.Status != "done" {
		t.Fatalf("Dispatch shows open=%t status=%s before Open reached it, want closed Done", snapshot.Open, snapshot.Status)
	}
	r57SameClose(t, closed, r57Task(r, r.key, "after Done, before forwarding Open"))
	allow()
	answer := testwait.Receive(t, "Dispatch's actual response to the delayed Open", answered)
	t.Logf("Dispatch status=%s issueRevision=%d answered delayed Open with HTTP %d", snapshot.Status, snapshot.Revision, answer)
	r57CountLaunches(r, r.key, mark, 0)
	r57SameClose(t, closed, r57Task(r, r.key, "after Dispatch answered Open"))
}
