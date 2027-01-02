package daemon

import (
	"errors"
	"fmt"
	"net/http"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type repositoryRequests struct{ total, charged int }

var mainRepositoryRequests = map[string]repositoryRequests{
	"steady hour":                                            {total: 6, charged: 2},
	"GitHub fails 2 h":                                       {total: 70, charged: 2},
	"GitHub fails 25 h, then a new issue":                    {total: 622, charged: 2},
	"GitHub fails 49 h, then answers":                        {total: 1198, charged: 2},
	"a name read fails 2 h":                                  {total: 54, charged: 18},
	"an unread repository fails 2 h":                         {total: 43, charged: 3},
	"an unread repository fails 25 h, then a new issue":      {total: 319, charged: 3},
	"an App is not installed 2 h":                            {total: 38, charged: 2},
	"a start while GitHub fails, 1 h":                        {total: 40, charged: 0},
	"the issue reconcile retries an unread repository 2 h":   {total: 73, charged: 3},
	"a repository fails 30 min while another has failed 1 h": {total: 14, charged: 0},
	"a dropped retained listing is relisted 2 h while its unread repository is parked": {total: 75, charged: 1},
	"an App is not installed 2 h, then an installation event names it":                 {total: 38, charged: 2},
	"a start while an App is not installed, 2 h":                                       {total: 36, charged: 2},
	"an App is not installed 2 h, then a truncated installation event":                 {total: 38, charged: 2},
	"an App is not installed 2 h, suspended, then unsuspended":                         {total: 38, charged: 2},
	"a new installation, its event 1 s before GitHub shows it":                         {total: 38, charged: 2},
	"a missed installation event, then a new issue":                                    {total: 38, charged: 2},
	"an installation event for another account while an App is not installed 2 h":      {total: 36, charged: 2},
	"an App is not installed 2 h, with a NATS reconnect each 10 min":                   {total: 38, charged: 2},
	"installation events refused, an App is not installed 2 h":                         {total: 38, charged: 2},
}

type requestHarness struct {
	w         *workflowRuntime
	client    *repositoryDispatch
	installs  *installations
	refresher *refresherFake
	event     func(kind, action, account string, added []string, every bool)

	mu      sync.Mutex
	named   int
	failing map[string]bool
	down    bool
	from    repositoryRequests
}

func (h *requestHarness) serveName(w http.ResponseWriter, r *http.Request) {
	repo := strings.ToLower(strings.TrimPrefix(r.URL.Path, "/repos/"))
	h.mu.Lock()
	h.named++
	fail := h.down || h.failing[repo]
	h.mu.Unlock()
	if fail || r.Method != http.MethodGet {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"message":"Server Error"}`))
		return
	}
	_, _ = w.Write([]byte(`{"full_name":"` + repo + `","default_branch":"main"}`))
}

func (h *requestHarness) gitHubDown(down bool) {
	h.mu.Lock()
	h.down = down
	h.mu.Unlock()
	h.installs.mu.Lock()
	h.installs.fail = nil
	if down {
		h.installs.fail = errors.New("GitHub answered 502")
	}
	h.installs.mu.Unlock()
}

func (h *requestHarness) nameFails(repo string, fail bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failing == nil {
		h.failing = map[string]bool{}
	}
	h.failing[repo] = fail
}

func (h *requestHarness) count() repositoryRequests {
	h.mu.Lock()
	named, from := h.named, h.from
	h.mu.Unlock()
	return repositoryRequests{total: len(h.installs.asks()) + named - from.total, charged: named - from.charged}
}

func (h *requestHarness) countFromNow() {
	from := h.count()
	h.mu.Lock()
	h.from.total += from.total
	h.from.charged += from.charged
	h.mu.Unlock()
}

func newRequestHarness(t *testing.T, before func(h *requestHarness), native, events bool) *requestHarness {
	t.Helper()
	h := &requestHarness{installs: &installations{}, refresher: newRefresherFake()}
	url := githubtest.Server(t, githubtest.Spec{Handle: h.serveName})
	if before != nil {
		before(h)
	}
	h.w, h.client, h.installs, _ = repositoryRigWith(t, h.installs, h.refresher.install, func(w *workflowRuntime) {
		w.defaultBranches = newDefaultBranches(roleTokens{}, nil, url, defaultBranchTTL, h.refresher.Now)
		if native {
			w.taskIssues, w.issueReconcileWake = &taskIssueQueue{work: w}, make(chan struct{}, 1)
		}
		if events {
			h.event = liveInstallationEvents(t, w)
		}
	})
	rigHandlers(h.w)
	return h
}

var (
	runIssueReconciliationFrame = frameOf((*workflowRuntime).runIssueReconciliation)
	relistDroppedListingsFrame  = frameOf((*workflowRuntime).relistDroppedListings)
)

func (h *requestHarness) waitingIn(method string) bool {
	frame := method + fmt.Sprintf("%p", h.w)
	buf := make([]byte, 1<<20)
	n := goruntime.Stack(buf, true)
	for n == len(buf) {
		buf = make([]byte, 2*len(buf))
		n = goruntime.Stack(buf, true)
	}
	for dump := range strings.SplitSeq(string(buf[:n]), "\n\n") {
		header, frames, _ := strings.Cut(dump, "\n")
		for strings.HasPrefix(frames, "runtime.") {
			_, frames, _ = strings.Cut(frames, "\n")
			_, frames, _ = strings.Cut(frames, "\n")
		}
		if strings.HasPrefix(frames, frame) {
			return strings.Contains(header, " [select")
		}
	}
	return false
}

func (h *requestHarness) reconcileIdle() bool {
	if relist := h.w.retainedRelist; relist != nil && (len(relist.moved) != 0 || !h.waitingIn(relistDroppedListingsFrame)) {
		return false
	}
	return len(h.w.issueReconcileWake) == 0 && h.waitingIn(runIssueReconciliationFrame)
}

func (h *requestHarness) runReconciling(t *testing.T, span time.Duration) {
	t.Helper()
	end := h.refresher.Now().Add(span)
	for {
		h.refresher.settle(t)
		testwait.Eventually(t, "the issue reconcile waiting on its wake and its clock with no pass running", h.reconcileIdle)
		armed := h.refresher.settle(t)
		if len(armed) == 0 || armed[0].After(end) {
			break
		}
		h.refresher.Set(armed[0])
	}
	h.refresher.Set(end)
}

type requestPath struct {
	name     string
	before   func(h *requestHarness)
	run      func(t *testing.T, h *requestHarness)
	native   bool
	events   bool
	served   []string
	recorded map[string]string
}

func (path requestPath) check(t *testing.T) {
	t.Parallel()
	h := newRequestHarness(t, path.before, path.native, path.events)
	path.run(t, h)
	got := h.count()
	t.Logf("GitHub requests on %q: total=%d charged=%d", path.name, got.total, got.charged)
	for _, repo := range path.served {
		if entry := h.w.repositories.entryOf(repo); !entry.served() || entry.readError != "" {
			t.Errorf("%s at the end of %q = %+v, want it served", repo, path.name, entry)
		}
	}
	for key, repo := range path.recorded {
		testwait.Eventually(t, key+" recorded on "+repo+" at the end of "+path.name, func() bool {
			issue := recordedIssue(t, h.w, key)
			return issue != nil && issue.Repo == repo
		})
	}
	bound, measured := mainRepositoryRequests[path.name]
	if !measured {
		t.Fatalf("%q has no count measured on main to bound it", path.name)
	}
	if got.total > bound.total || got.charged > bound.charged {
		t.Fatalf("%q sent %d requests, %d charged, want at most main's %d, %d charged", path.name, got.total, got.charged, bound.total, bound.charged)
	}
}

func TestTheRepositoryReadsSendNoMoreGitHubRequestsThanMainOnEachPath(t *testing.T) {
	t.Parallel()
	down := func(h *requestHarness) { h.gitHubDown(true) }
	for _, path := range []requestPath{
		{name: "steady hour", run: func(t *testing.T, h *requestHarness) { h.refresher.run(t, time.Hour) }, served: []string{"acme/widgets", "zeta/tools"}},
		{name: "GitHub fails 2 h", before: down, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, 2*time.Hour)
			h.gitHubDown(false)
			h.refresher.run(t, 3*time.Hour)
		}, served: []string{"acme/widgets", "zeta/tools"}},
		{name: "GitHub fails 25 h, then a new issue", before: down, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, 25*time.Hour)
			h.gitHubDown(false)
			deliver(t, h.w, h.client, issue("LEGION-3670", "zeta/tools", "todo", true, "", 1))
			h.refresher.run(t, time.Hour)
		}, served: []string{"zeta/tools"}, recorded: map[string]string{"LEGION-3670": "zeta/tools"}},
		{name: "a name read fails 2 h", before: func(h *requestHarness) { h.nameFails("zeta/tools", true) }, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, 2*time.Hour)
			h.nameFails("zeta/tools", false)
			h.refresher.run(t, 3*time.Hour)
		}, served: []string{"acme/widgets", "zeta/tools"}},
		{name: "an unread repository fails 2 h", run: func(t *testing.T, h *requestHarness) {
			h.installs.setFailing(errors.New("GitHub answered 502"), "implement orbit/gadgets")
			deliver(t, h.w, h.client, issue("LEGION-3671", "orbit/gadgets", "todo", true, "", 1))
			h.refresher.run(t, 2*time.Hour)
			h.installs.setFailing(nil, "implement orbit/gadgets")
			h.refresher.run(t, 3*time.Hour)
		}, recorded: map[string]string{"LEGION-3671": "orbit/gadgets"}},
		{name: "an unread repository fails 25 h, then a new issue", run: func(t *testing.T, h *requestHarness) {
			h.installs.setFailing(errors.New("GitHub answered 502"), "implement orbit/gadgets")
			deliver(t, h.w, h.client, issue("LEGION-3672", "orbit/gadgets", "todo", true, "", 1))
			h.refresher.run(t, 25*time.Hour)
			h.installs.setFailing(nil, "implement orbit/gadgets")
			deliver(t, h.w, h.client, issue("LEGION-3673", "orbit/gadgets", "todo", true, "", 1))
			h.refresher.run(t, time.Hour)
		}, recorded: map[string]string{"LEGION-3672": "orbit/gadgets", "LEGION-3673": "orbit/gadgets"}},
		{name: "an App is not installed 2 h", before: func(h *requestHarness) { h.installs.setMissing(true, "review zeta/tools") }, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, 2*time.Hour)
			h.installs.setMissing(false, "review zeta/tools")
			h.refresher.run(t, time.Hour)
		}, served: []string{"acme/widgets", "zeta/tools"}},
		{name: "a repository fails 30 min while another has failed 1 h", before: func(h *requestHarness) {
			h.installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
		}, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, time.Hour)
			h.countFromNow()
			before := h.installs.reads("implement acme/widgets")
			h.installs.setFailing(errors.New("GitHub answered 502"), "implement acme/widgets")
			h.client.show(issue("LEGION-3674", "acme/widgets", "todo", true, "", 1))
			_, _ = h.w.issueLaunchRepository(t.Context(), "LEGION-3674")
			h.refresher.run(t, 30*time.Minute)
			if got := h.installs.reads("implement acme/widgets") - before; got < 2 {
				t.Fatalf("%d reads of acme/widgets in the 30 min it failed, want the spawn's read and the re-reads of its failure", got)
			}
		}},
		{name: "the issue reconcile retries an unread repository 2 h", native: true, run: func(t *testing.T, h *requestHarness) {
			ancestorFails := func(failing map[string]error) {
				h.client.mu.Lock()
				h.client.failing = failing
				h.client.mu.Unlock()
			}
			h.installs.setFailing(errors.New("GitHub answered 502"), "implement orbit/gadgets")
			ancestorFails(map[string]error{"LEGION-3690": &dispatch.TransientError{Err: errors.New("Dispatch answered 502")}})
			h.client.show(issue("LEGION-3691", "orbit/gadgets", "todo", true, "LEGION-3690", 1))
			h.w.wakeIssueReconcile("LEGION-3691")
			h.runReconciling(t, 2*time.Hour)
			h.installs.setFailing(nil, "implement orbit/gadgets")
			ancestorFails(nil)
			h.runReconciling(t, 3*time.Hour)
		}, served: []string{"orbit/gadgets"}, recorded: map[string]string{"LEGION-3691": "orbit/gadgets"}},
		{name: "a dropped retained listing is relisted 2 h while its unread repository is parked", native: true, run: func(t *testing.T, h *requestHarness) {
			relist := newRetainedRelist()
			relist.clock = h.refresher
			h.w.retainedRelist = relist
			stopped := make(chan struct{})
			go func() { h.w.relistDroppedListings(t.Context()); close(stopped) }()
			t.Cleanup(func() { testwait.Receive(t, "the relist loop to return once the test ended", stopped) })
			h.installs.setFailing(errors.New("GitHub answered 502"), "implement orbit/gadgets")
			h.client.show(issue("LEGION-3695", "orbit/gadgets", "todo", true, "", 1))
			h.w.wakeIssueReconcile("LEGION-3695")
			h.runReconciling(t, time.Hour)
			h.refresher.settle(t)
			testwait.Eventually(t, "the issue reconcile and the relist idle after the first hour", h.reconcileIdle)
			h.countFromNow()
			before := h.installs.reads("implement orbit/gadgets")
			for drop := range 24 {
				relist.dropped([]string{"LEGION-3695"})
				h.runReconciling(t, relist.after+12*time.Second)
				if due := relist.next(); !due.IsZero() {
					t.Fatalf("the relist of drop %d is still due at %s, want it asked of the issue reconcile %s after the drop", drop+1, due, relist.after)
				}
			}
			t.Logf("reads of orbit/gadgets in the 24 relists: %d", h.installs.reads("implement orbit/gadgets")-before)
			h.installs.setFailing(nil, "implement orbit/gadgets")
			h.runReconciling(t, 3*time.Hour)
		}, served: []string{"orbit/gadgets"}, recorded: map[string]string{"LEGION-3695": "orbit/gadgets"}},
		{name: "a start while GitHub fails, 1 h", before: down, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, time.Hour)
		}},
	} {
		t.Run(path.name, path.check)
	}
}

func TestTheInstallationEventPathsSendNoMoreGitHubRequestsThanMain(t *testing.T) {
	t.Parallel()
	missing := func(h *requestHarness) { h.installs.setMissing(true, "review zeta/tools") }
	installed := func(h *requestHarness) { h.installs.setMissing(false, "review zeta/tools") }
	both := []string{"acme/widgets", "zeta/tools"}
	for _, path := range []requestPath{
		{name: "an App is not installed 2 h, then an installation event names it", events: true, before: missing, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, 2*time.Hour)
			installed(h)
			h.event("installation_repositories", "added", "zeta", []string{"zeta/tools"}, false)
			h.refresher.run(t, time.Hour)
		}, served: both},
		{name: "a start while an App is not installed, 2 h", events: true, before: missing, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, 2*time.Hour)
		}},
		{name: "an App is not installed 2 h, then a truncated installation event", events: true, before: missing, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, 2*time.Hour)
			installed(h)
			h.event("installation_repositories", "added", "zeta", []string{"zeta/elsewhere"}, true)
			h.refresher.run(t, time.Hour)
		}, served: both},
		{name: "an App is not installed 2 h, suspended, then unsuspended", events: true, before: missing, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, time.Hour)
			h.event("installation", "suspend", "zeta", nil, false)
			h.refresher.run(t, time.Hour)
			installed(h)
			h.event("installation", "unsuspend", "zeta", nil, false)
			h.refresher.run(t, time.Hour)
		}, served: both},
		{name: "a new installation, its event 1 s before GitHub shows it", events: true, before: missing, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, 2*time.Hour)
			h.event("installation", "created", "zeta", nil, false)
			h.refresher.Set(h.refresher.Now().Add(time.Second))
			installed(h)
			h.refresher.run(t, time.Hour)
		}, served: both},
		{name: "a missed installation event, then a new issue", events: true, before: missing, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, 2*time.Hour)
			installed(h)
			h.refresher.run(t, time.Hour)
			deliver(t, h.w, h.client, issue("LEGION-3681", "zeta/tools", "todo", true, "", 1))
			h.refresher.run(t, time.Hour)
		}, served: both, recorded: map[string]string{"LEGION-3681": "zeta/tools"}},
		{name: "an installation event for another account while an App is not installed 2 h", events: true, before: missing, run: func(t *testing.T, h *requestHarness) {
			h.refresher.run(t, time.Hour)
			h.event("installation", "created", "acme", nil, false)
			h.refresher.run(t, time.Hour)
		}},
		{name: "an App is not installed 2 h, with a NATS reconnect each 10 min", events: true, before: missing, run: func(t *testing.T, h *requestHarness) {
			for range 12 {
				h.refresher.run(t, 10*time.Minute)
				reconnectInstallationEvents(h.w)
			}
			installed(h)
			h.event("installation_repositories", "added", "zeta", []string{"zeta/tools"}, false)
			h.refresher.run(t, time.Hour)
		}, served: both},
		{name: "installation events refused, an App is not installed 2 h", events: true, before: missing, run: func(t *testing.T, h *requestHarness) {
			refuseInstallationEvents(h.w)
			h.refresher.run(t, 2*time.Hour)
			installed(h)
			h.refresher.run(t, time.Hour)
		}, served: both},
	} {
		t.Run(path.name, path.check)
	}
}

func TestTheBackstopReadsOfRepositoriesParkedPastTheirTriesSendNoMoreGitHubRequestsThanMain(t *testing.T) {
	t.Parallel()
	path := requestPath{name: "GitHub fails 49 h, then answers", before: func(h *requestHarness) { h.gitHubDown(true) }, run: func(t *testing.T, h *requestHarness) {
		h.refresher.run(t, 49*time.Hour)
		h.gitHubDown(false)
		h.refresher.run(t, 24*time.Hour)
	}, served: []string{"acme/widgets", "zeta/tools"}}
	t.Run(path.name, path.check)
}
