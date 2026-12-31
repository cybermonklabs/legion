package daemon

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type chanceFront struct {
	url    string
	mu     sync.Mutex
	key    string
	draw   *rand.Rand
	failed []string
}

func (f *chanceFront) set(key string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	failed := f.failed
	f.key, f.failed = key, nil
	return failed
}

func newChanceFront(t *testing.T, upstream string, seed uint64) *chanceFront {
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	f := &chanceFront{draw: rand.New(rand.NewPCG(seed, 526))}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		fails := f.key != "" && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/issues/"+f.key) && f.draw.IntN(2) == 0
		if fails {
			f.failed = append(f.failed, r.URL.Path)
		}
		f.mu.Unlock()
		if fails {
			http.Error(w, `{"error":"the test refuses this read"}`, http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.url = server.URL
	return f
}

func TestMeasureLiveHalfTheReadsFail(t *testing.T) {
	t.Parallel()
	for seed := range uint64(5) {
		for _, linked := range []bool{false, true} {
			name := fmt.Sprintf("linked %t, seed %d", linked, seed+1)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newPersonHandoverRig(t, 80)
				chance := newChanceFront(t, r.baseURL, seed+1)
				r.scratch.acceptProofsAt(chance.url)
				r.cfg.DispatchURL = chance.url
				r.boot()
				parent := r.runningRoot("Quarterly billing overhaul")
				root := r.runningRoot(loneTitle(t))
				r.setStatus(root.Key, "backlog")
				stopped := r.stoppedByItsPark(root)
				launched := r.architectLaunches(root.Key)
				before := len(r.logs.String())
				chance.set(root.Key)
				if linked {
					r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
				} else {
					r.patch(root.Key, asPerson, map[string]any{"title": "renamed " + loneTitle(t)})
				}
				r.patch(root.Key, asPerson, map[string]any{"status": "todo"})
				began := time.Now()
				started := testwait.Holds(4*time.Minute, testwait.Poll, func() bool { return r.architectLaunches(root.Key) > launched })
				took := time.Since(began).Round(time.Second)
				failed := chance.set("")
				later := started || testwait.Holds(90*time.Second, testwait.Poll, func() bool { return r.architectLaunches(root.Key) > launched })
				got := r.record(root.Key)
				t.Logf("HALF|%s|%s|started %t after %s|started once reads answer %t|%d reads failed|generation %d to %d|readmitted %d|stopped by %q|phase %s|status %s shown %s|cursor %d|launches %d", name, root.Key, started,
					took, later, len(failed), stopped.Generation, got.Generation, got.ReadmittedSeq, got.StoppedBy, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, r.architectLaunches(root.Key)-launched)
				for _, table := range []string{"claims", "outbox", "slots"} {
					rows, err := r.pool.Query(t.Context(), "select to_jsonb(x)::text from "+table+" x where issue = $1", root.Key)
					if err != nil {
						t.Logf("STATE|%s|%s|%v", name, table, err)
						continue
					}
					for rows.Next() {
						var row string
						if err := rows.Scan(&row); err == nil {
							t.Logf("STATE|%s|%s|%s", name, table, row[:min(len(row), 1500)])
						}
					}
					rows.Close()
				}
				lines := 0
				for line := range strings.SplitSeq(r.logs.String()[before:], "\n") {
					if strings.Contains(strings.ToLower(line), strings.ToLower(root.Key)) && !strings.Contains(line, "could not settle the notification") && lines < 90 {
						lines++
						t.Logf("LINE|%s|%s", name, line[:min(len(line), 620)])
					}
				}
				if !later {
					t.Errorf("HALFBAD|%s|no start", name)
				}
			})
		}
	}
}
