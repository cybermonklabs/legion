package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestR57TodoReopensTaskClosedByThePredecessorDaemon(t *testing.T) {
	t.Parallel()
	var oldAttempt atomic.Pointer[string]
	var rewritten atomic.Int32
	r, worker := r57RunningRoot(t, func(r *ownerStepsRig) {
		upstream, err := url.Parse(r.cfg.DispatchURL)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(upstream)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/release/close") {
				body, err := io.ReadAll(req.Body)
				req.Body.Close()
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				var close dispatch.TaskReleaseClose
				if err := json.Unmarshal(body, &close); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				if attempt := oldAttempt.Load(); attempt != nil && close.Attempt == *attempt && close.ReleaseID != "" {
					close.ReleaseID = ""
					body, err = json.Marshal(close)
					if err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					rewritten.Add(1)
				}
				req.Body = io.NopCloser(bytes.NewReader(body))
				req.ContentLength = int64(len(body))
				req.Header.Del("Content-Length")
			}
			proxy.ServeHTTP(w, req)
		}))
		t.Cleanup(server.Close)
		r.cfg.DispatchURL = server.URL
	})
	original := r57Task(r, r.key, "working before stop")
	oldAttempt.Store(&original.Attempt)
	mark := len(r.rt.Calls())
	r57Move(r, r.key, "backlog")
	closed := r57WaitClosed(r, worker, original, mark)
	oldAttempt.Store(nil)
	if got := rewritten.Load(); got != 1 {
		t.Fatalf("forwarded %d predecessor close inputs to real Dispatch, want one", got)
	}
	t.Logf("Dispatch allocated release=%s when the old close sent no release ID", closed.ReleaseID)
	r.restart()
	r57SameClose(t, closed, r57Task(r, r.key, "after restart"))
	r57ResumeRoot(r, 0)
	t.Cleanup(func() {
		r57Task(r, r.key, "after Todo and architect gate registration")
		r57CountLaunches(r, r.key, 0, 1)
	})
	r.taskLaunchOf(r.key, worker.role, 0)
	r57NewAttempt(t, closed, r57Task(r, r.key, "after implementer launch"))
}
