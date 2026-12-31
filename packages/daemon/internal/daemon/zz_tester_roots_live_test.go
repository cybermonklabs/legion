package daemon

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type writeFront struct {
	url  string
	mu   sync.Mutex
	mode string
	left int
	hits []string

	half   map[string]bool
	dice   *rand.Rand
	failed map[string]int
}

func (f *writeFront) failHalfTheReadsOf(keys ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.half, f.dice = map[string]bool{}, rand.New(rand.NewPCG(8526, uint64(len(keys))))
	for _, key := range keys {
		f.half[key] = true
	}
	if len(keys) > 0 {
		f.failed = map[string]int{}
	}
}

func (f *writeFront) failedReads(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed[key]
}

func newWriteFront(t *testing.T, upstream string) *writeFront {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	f := &writeFront{}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch f.fault(r) {
		case "refuse":
			http.Error(w, `{"error":"the test refuses this write"}`, http.StatusServiceUnavailable)
		case "lose":
			proxy.ServeHTTP(httptest.NewRecorder(), r)
			http.Error(w, `{"error":"the answer to this write was lost"}`, http.StatusBadGateway)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	f.url = server.URL
	return f
}

func (f *writeFront) fault(r *http.Request) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/issues/"); ok && r.Method == http.MethodGet {
		if key, _, _ := strings.Cut(rest, "/"); f.half[key] {
			if f.dice.IntN(2) == 0 {
				f.failed[key]++
				return "refuse"
			}
			return ""
		}
	}
	if f.mode == "" || f.left == 0 || r.Method == http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/v1/issues/") {
		return ""
	}
	f.left--
	f.hits = append(f.hits, r.Method+" "+r.URL.Path)
	return f.mode
}

func (f *writeFront) set(mode string, left int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode, f.left, f.hits = mode, left, nil
}

func (f *writeFront) hit(want string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(f.hits), func(at string) bool { return !strings.Contains(at, want) })
}

func loneTitle(t *testing.T) string {
	return "Q" + randomSuffix(t)[:8] + " J" + randomSuffix(t)[:8] + " Z" + randomSuffix(t)[:8]
}

func (r *personHandoverRig) toldLines(root, parent string) int {
	r.t.Helper()
	return len(slices.DeleteFunc(r.daemonPosts(root), func(body string) bool { return !strings.Contains(body, root+" is now a child of "+parent) }))
}

func TestT8526LiveWritesToDispatchFail(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 80)
	front := newWriteFront(t, r.baseURL)
	r.scratch.acceptProofsAt(front.url)
	r.cfg.DispatchURL = front.url
	r.tune = onARealClock
	r.boot()
	recordOutboxWrites(t, r.pool)
	parent := r.runningRoot("Quarterly billing overhaul")
	for _, fault := range []struct {
		mode string
		left int
	}{{"refuse", -1}, {"lose", 2}} {
		root := r.runningRoot(loneTitle(t))
		r.setStatus(root.Key, "backlog")
		stopped := r.stoppedByItsPark(root)
		launched := r.architectLaunches(root.Key)
		front.set(fault.mode, fault.left)
		r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
		r.patch(root.Key, asPerson, map[string]any{"status": "todo"})
		testwait.Eventually(t, "two of the daemon's writes on "+root.Key+" to fail", func() bool { return len(front.hit(root.Key)) >= 2 })
		hits := front.hit(root.Key)
		front.set("", 0)
		todo := r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool { return e.changed("status") && e.status() == "todo" })
		settled(t, r.d, "run "+root.Key+" again under "+parent.Key, func(s api.State) bool {
			return slices.Contains(s.Admission.Active, root.Key) && s.Issues[root.Key].Generation == stopped.Generation+1
		})
		awaitDispatchStatus(t, r.baseURL, root.Key, "in_progress")
		testwait.Eventually(t, "the architect of "+root.Key+" to start again", func() bool { return r.architectLaunches(root.Key) > launched })
		testwait.Eventually(t, root.Key+" to be told of its parent", func() bool { return r.toldLines(root.Key, parent.Key) > 0 })
		r.dispatchRowsDone(root.Key)
		got := r.record(root.Key)
		moves := 0
		for _, event := range r.issueEvents(root.Key) {
			if event.Seq > todo.Seq && event.Type == "issue.updated" && event.changed("status") {
				moves++
			}
		}
		t.Logf("T8526|LIVE|the daemon's writes: %s|%s|failed %q|told %d times|status moves after the todo %d|starts %d|%+v", fault.mode, root.Key, hits,
			r.toldLines(root.Key, parent.Key), moves, r.architectLaunches(root.Key)-launched, got)
		if got.StoppedBy != "" || got.ReadmittedSeq != todo.Seq || got.Parent == nil || *got.Parent != parent.Key || got.Tree != root.Key || moves != 1 {
			t.Errorf("T8526|LIVEBAD|%s|the root is not running once from its todo at %d with one move to in_progress", fault.mode, todo.Seq)
		}
		if told := r.toldLines(root.Key, parent.Key); told != 1 {
			t.Errorf("T8526|LIVEBAD|%s|the root was told %d times, want once", fault.mode, told)
		}

		root = r.runningRoot(loneTitle(t))
		r.setStatus(root.Key, "backlog")
		r.stoppedByItsPark(root)
		front.set("refuse", -1)
		r.patch(root.Key, asPerson, map[string]any{"status": "todo"})
		testwait.Eventually(t, "the daemon's move of "+root.Key+" to in_progress to fail", func() bool { return len(front.hit("PATCH /api/v1/issues/"+root.Key)) >= 1 })
		r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
		r.patch(root.Key, asPerson, map[string]any{"status": "backlog"})
		if fault.mode == "refuse" {
			front.set("", 0)
		} else {
			front.set("lose", 2)
		}
		testwait.Eventually(t, "the later park of "+root.Key+" to be taken", func() bool { return r.record(root.Key).StoppedBy == root.Key })
		r.stoppedByItsPark(root)
		front.set("", 0)
		r.dispatchRowsDone(root.Key)
		r.quiet(root.Key)
		shown, last := r.issue(root.Key), r.record(root.Key)
		t.Logf("T8526|LIVE|a park while the daemon's move to in_progress fails: %s|%s|Dispatch shows %s|%+v", fault.mode, root.Key, shown.Status, last)
		if shown.Status != "backlog" || last.StoppedBy != root.Key || last.Parent == nil || *last.Parent != parent.Key {
			t.Errorf("T8526|LIVEBAD|%s|a park did not hold after a failed write: Dispatch shows %s, record %+v", fault.mode, shown.Status, last)
		}
	}
}

func TestT8526LiveTwoPeopleChangeOneRootAtOnce(t *testing.T) {
	t.Parallel()
	r := newPendingBasisRig(t, onARealClock)
	parent, other := r.runningRoot("Quarterly billing overhaul"), r.runningRoot("Ledger export rewrite")
	people := []string{"smoke", "second", "third"}
	for _, tc := range []struct {
		name   string
		parked bool
		linked bool
		edits  []map[string]any
	}{
		{"a parked root: a rename and a todo", true, false, []map[string]any{{"title": "Quarterly ledger rewrite"}, {"status": "todo"}}},
		{"a running root: a park and a todo and a rename", false, false, []map[string]any{{"status": "backlog"}, {"status": "todo"}, {"title": "Quarterly ledger rewrite"}}},
		{"a parked root: a link and a todo", true, false, []map[string]any{{"parent": parent.Key}, {"status": "todo"}}},
		{"a parked linked root: an unlink and a todo", true, true, []map[string]any{{"parent": nil}, {"status": "todo"}}},
		{"a parked root: two links and a todo", true, false, []map[string]any{{"parent": parent.Key}, {"parent": other.Key}, {"status": "todo"}}},
		{"a running root: a link and a park", false, false, []map[string]any{{"parent": parent.Key}, {"status": "backlog"}}},
		{"a running linked root: an unlink and a park", false, true, []map[string]any{{"parent": nil}, {"status": "backlog"}}},
		{"a running root: a park and a todo and a link", false, false, []map[string]any{{"status": "backlog"}, {"status": "todo"}, {"parent": parent.Key}}},
	} {
		for n := range 10 {
			root := r.runningRoot(loneTitle(t))
			if tc.linked {
				r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
			}
			if tc.parked {
				r.setStatus(root.Key, "backlog")
				r.stoppedByItsPark(root)
			}
			before := r.record(root.Key)
			from := r.issue(root.Key).LastSeq
			gate := make(chan struct{})
			answers := make([]int, len(tc.edits))
			var all sync.WaitGroup
			for i, edit := range tc.edits {
				all.Go(func() {
					<-gate
					for range 5 {
						answers[i], _ = dispatchAnswerWith(t, r.baseURL, http.MethodPatch, "/api/v1/issues/"+root.Key, edit,
							func(request *http.Request) { request.Header.Set("X-Dispatch-User", people[i]) })
						if answers[i] == http.StatusOK {
							return
						}
					}
				})
			}
			close(gate)
			all.Wait()
			var order []string
			var last scratchEvent
			for _, event := range r.issueEvents(root.Key) {
				if event.Seq <= from || event.Type != "issue.updated" || strings.HasPrefix(event.Actor.ID, dispatch.DaemonSessionPrefix) {
					continue
				}
				if event.changed("status") {
					last = event
					order = append(order, fmt.Sprintf("%s %s", event.Actor.ID, event.status()))
				}
				if event.changed("parent") {
					order = append(order, event.Actor.ID+" parent")
				}
				if event.changed("title") {
					order = append(order, event.Actor.ID+" title")
				}
			}
			line := fmt.Sprintf("%s|%d|%s|answers %v|order %q", tc.name, n, root.Key, answers, order)
			if last.Seq == 0 {
				t.Errorf("T8526|LIVEBAD|%s|no person's status change is in the log", line)
				continue
			}
			runs := last.status() == "todo"
			holds := testwait.Holds(45*time.Second, testwait.Poll, func() bool {
				got := r.record(root.Key)
				shown := r.issue(root.Key)
				same := (got.Parent == nil) == (shown.Parent == nil) && (got.Parent == nil || *got.Parent == *shown.Parent)
				if runs {
					return same && got.StoppedBy == "" && record.InWorkflow(got) && shown.Status == "in_progress" && got.Tree == root.Key
				}
				return same && got.StoppedBy == root.Key && !record.InWorkflow(got) && shown.Status == "backlog" && got.Tree == root.Key
			})
			r.dispatchRowsDone(root.Key)
			got, shown := r.record(root.Key), r.issue(root.Key)
			t.Logf("T8526|LIVE|%s|Dispatch %s|generation %d to %d readmitted %d (todo %d) stopped %q parent %v", line, shown.Status, before.Generation, got.Generation,
				got.ReadmittedSeq, last.Seq, got.StoppedBy, got.Parent)
			if !holds || runs && tc.parked && (got.ReadmittedSeq != last.Seq || got.Generation != before.Generation+1) {
				t.Errorf("T8526|LIVEBAD|%s|want runs %t; Dispatch shows %s under %v; the record is %+v", line, runs, shown.Status, shown.Parent, got)
			}
		}
	}
}

func onARealClock(o *overrides) { o.clock = supervise.RealClock{} }

func TestT8526LiveHalfTheReadsOfARootFail(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 80)
	front := newWriteFront(t, r.baseURL)
	r.scratch.acceptProofsAt(front.url)
	r.cfg.DispatchURL = front.url
	r.tune = onARealClock
	r.boot()
	parent := r.runningRoot("Quarterly billing overhaul")
	type turn struct {
		kind     string
		root     scratchIssue
		stopped  record.Issue
		launched int
		edits    []map[string]any
	}
	var turns []*turn
	var keys []string
	for n := range 15 {
		at := &turn{kind: []string{"a link, then a todo", "a todo, then a link", "no parent"}[n%3], root: r.runningRoot(loneTitle(t))}
		r.setStatus(at.root.Key, "backlog")
		at.stopped = r.stoppedByItsPark(at.root)
		at.launched = r.architectLaunches(at.root.Key)
		at.edits = []map[string]any{{"parent": parent.Key}, {"status": "todo"}}
		switch n % 3 {
		case 1:
			slices.Reverse(at.edits)
		case 2:
			at.edits = []map[string]any{{"title": loneTitle(t)}, {"status": "todo"}}
		}
		turns, keys = append(turns, at), append(keys, at.root.Key)
	}
	front.failHalfTheReadsOf(keys...)
	for _, at := range turns {
		for _, edit := range at.edits {
			r.patch(at.root.Key, asPerson, edit)
		}
	}
	testwait.Holds(8*time.Minute, testwait.Poll, func() bool {
		return !slices.ContainsFunc(turns, func(at *turn) bool { return r.architectLaunches(at.root.Key) == at.launched })
	})
	front.failHalfTheReadsOf()
	time.Sleep(45 * time.Second)
	for _, at := range turns {
		key := at.root.Key
		todo := r.newestEvent(key, "issue.updated", func(e scratchEvent) bool { return e.changed("status") && e.status() == "todo" })
		got, starts, failed, shown := r.record(key), r.architectLaunches(key)-at.launched, front.failedReads(key), r.issue(key)
		line := fmt.Sprintf("half the reads fail|%s|%s|%d reads failed|starts %d|Dispatch %s|%+v", at.kind, key, failed, starts, shown.Status, got)
		t.Logf("T8526|LIVE|%s", line)
		linked := got.Parent != nil && *got.Parent == parent.Key
		if starts != 1 || got.StoppedBy != "" || got.ReadmittedSeq != todo.Seq || got.Generation != at.stopped.Generation+1 || linked == (at.kind == "no parent") || failed == 0 ||
			shown.Status != "in_progress" {
			t.Errorf("T8526|LIVEBAD|%s|want one start from the todo at %d", line, todo.Seq)
		}
	}
}
