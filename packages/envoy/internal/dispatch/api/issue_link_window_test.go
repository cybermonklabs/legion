package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A link an issue write adds to a pull request's URL is the first source of that pull request's
// issue, and the merge window ranks a pull request by its issue, so a change of an issue link is
// an event the window judges again on. The pull request's head row stores none of the other facts
// its attribution reads (its body, its commit messages, its
// head repository), so the link reaches the row through one read of the pull request through the
// App (delivery.Attributor.RefreshPullRequestHead), and until that read the row keeps the issue its
// last read gave it.
//
// Through the issue PATCH route, with the window's reconcile running as the server runs it (a
// complete pass at its start, then a refresh on each wake of delivery.MergeWindowRefreshChannel)
// and no GitHub event after the link: S (#401) names a P1 issue in its title and holds T (#402,
// P2), whose change conflicts with S's. A P3 issue then links S. The link wakes the refresh of
// the repository, which reads S, and S alone, once, with an installation token. While that read
// is held, S's row keeps its P1 issue, which the results and the timeline read, and the window,
// which the read is owed to, takes S's rank as not read: it posts no new success on the issue the
// row held before the link, and each head S's rank decides is Not judged. Once the read
// answers, S's row names the P3 issue and the evaluator posts S held by T and T free. The
// repository's last complete read stays the one the loop made at its start, so no periodic pass
// made the read.
//
// Negative control: a link that only leaves the row unread
// wakes nothing and is read by nothing until the delivery reconcile's next pass, which this test
// does not run: no read of #401 begins, the row still names the P1 issue, unread, and the wait
// fails naming both. A window that takes the row's issue as read while its link's read is owed
// posts nothing while the read is held, and the step that wants the two Not judged heads fails.
func TestAnIssueLinkReadsItsPullRequestOnceAndMovesTheMergeWindow(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.GitHub.ServePullReads()
	handler, _, _ := newTestServer(t, testServerOptions{store: h.Store, mergeWindowRepos: []string{mergewindowtest.Repo}})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "WIN", "name": "Window"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project WIN: status=%d body=%s", response.Code, response.Body.String())
	}
	setDefaultRepository(t, handler, "WIN", mergewindowtest.Repo)
	issue := func(title string, priority int) string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "WIN", "title": title, "priority": priority, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response).Key
	}
	low, high, other := issue("S's first issue", 3), issue("S's second issue", 1), issue("T's work", 2)

	base := h.Origin.SHA("main")
	s := h.Commit(base, "s edits s", map[string]string{"s.txt": "s\n"})
	tt := h.Commit(base, "t edits s", map[string]string{"s.txt": "t\n"})
	h.Open(401, high, s, "s-work", "main")
	h.GitHub.Edit(401, func(p *mergewindowtest.Pull) { p.Title = "feat: " + high + " the second work" })
	h.Open(402, other, tt, "t-work", "main")
	h.Approve(401, s)
	h.Settle(401, s)
	h.Approve(402, tt)
	h.Settle(402, tt)
	w := &windowWrites{h: h}
	h.Pass()
	w.require(t, "S and T before the link", windowCreate(s, "success", windowFree(401)), windowCreate(tt, "failure", "Held by #401"))

	ctx, cancel := context.WithCancel(t.Context())
	readAt := func() time.Time {
		t.Helper()
		var at time.Time
		if err := h.Store.Pool.QueryRow(ctx, `select read_at from merge_window_repositories where repo = $1`, mergewindowtest.Repo).Scan(&at); err != nil {
			t.Fatalf("read the repository's last complete read: %v", err)
		}
		return at
	}
	seeded := readAt()
	leases, err := h.Store.Pool.Leases()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	lease, err := leases.For("merge window reconcile")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	hub := &pglisten.Hub{Owner: "issue-link-window-test", Dial: h.Store.Pool.Listener}
	wake := hub.Wake(delivery.MergeWindowRefreshChannel)
	reconcile := delivery.NewWindowReconcile(h.Store.Pool, h.GitHubClient(), h.CI, []string{mergewindowtest.Repo}, nil)
	listenerDone, runnerDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(listenerDone); hub.Run(ctx) }()
	go func() { defer close(runnerDone); reconcile.Run(ctx, lease, wake) }()
	testcleanup.Add(t, func() { cancel(); <-runnerDone; <-listenerDone })
	boot := testwait.Until(t, "the window reconcile's complete pass at its start", func() (time.Time, bool) {
		at := readAt()
		return at, !at.Equal(seeded)
	})
	h.Pass()
	w.require(t, "the complete pass at the loop's start")

	wakes := listenRefreshWakes(t, ctx, h)
	release := h.GitHub.HoldPullReads(401)
	testcleanup.Add(t, release)
	head := func() string {
		t.Helper()
		var issueKey *string
		var checkedAt *time.Time
		if err := h.Store.Pool.QueryRow(ctx, `select issue_key, checked_at from pull_request_heads where repo = $1 and number = 401`,
			mergewindowtest.Repo).Scan(&issueKey, &checkedAt); err != nil {
			t.Fatalf("read #401's head row: %v", err)
		}
		issued, read := "no issue", "unread"
		if issueKey != nil {
			issued = *issueKey
		}
		if checkedAt != nil {
			read = "read"
		}
		return issued + ", " + read
	}

	link := fmt.Sprintf("https://github.com/%s/pull/401", mergewindowtest.Repo)
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+low,
		map[string]any{"external_links": []map[string]string{{"url": link}}}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("link #401 from %s: status=%d body=%s", low, response.Code, response.Body.String())
	}
	testwait.Until(t, "a read of #401 through the App after "+low+" linked it", func() (string, bool) {
		reads := h.GitHub.PullReads()
		return fmt.Sprintf("REST reads %+v; #401's row: %s; refresh wakes %q", reads, head(), wakes()), len(reads) > 0
	})
	if got, want := head(), high+", unread"; got != want {
		t.Fatalf("#401's row while its read is held = %s, want %s: the link leaves the issue of the last read until the next", got, want)
	}
	got := testwait.Until(t, "the link's wake of the window's refresh", func() ([]string, bool) {
		got := wakes()
		return got, len(got) > 0
	})
	if !slices.Equal(got, []string{mergewindowtest.Repo}) {
		t.Fatalf("the link woke the window's refresh %q, want once for %s", got, mergewindowtest.Repo)
	}
	// The contract while the read is held is no new success on a rank the read has not given; a
	// Not judged failure of each head that rank decides is the window saying so. S's conclusion
	// moves from success, so S gets a new run; T's stays a failure, so the window patches the
	// title of T's run (mergewindow's planPosts).
	h.Pass()
	for _, posted := range h.Posted()[w.seen:] {
		if posted.Conclusion == "success" {
			t.Fatalf("the window posted a success on %s (%s) while the read #401's link owes was held: a rank no read gave", posted.Head, posted.Title)
		}
	}
	w.require(t, "the link, before the read that applies it",
		windowCreate(s, "failure", "Not judged: the Dispatch issue of #401"), windowPatch(tt, "Not judged: the Dispatch issue of #401"))

	release()
	testwait.Until(t, "#401's row naming "+low+" and its owed read ending", func() (string, bool) {
		got := head()
		var owed bool
		if err := h.Store.Pool.QueryRow(ctx, `select exists (
			select from pull_request_link_reads where repo = $1 and number = 401
		)`, mergewindowtest.Repo).Scan(&owed); err != nil {
			t.Fatalf("read #401's owed link read: %v", err)
		}
		return fmt.Sprintf("%s; link read owed: %t", got, owed), got == low+", read" && !owed
	})
	h.Pass()
	w.require(t, "the read that applies the link", windowPatch(s, "Held by #402"), windowCreate(tt, "success", windowFree(402)))

	reads := h.GitHub.PullReads()
	if len(reads) != 1 || reads[0].Path != "/repos/"+mergewindowtest.Repo+"/pulls/401" || !h.GitHub.Minted(reads[0].Token) {
		t.Fatalf("REST reads of pull requests = %+v, want one of #401 with an installation token the App minted, and none of #402", reads)
	}
	if at := readAt(); !at.Equal(boot) {
		t.Fatalf("the repository's last complete read moved from %s to %s: a periodic pass, not the link, read #401", boot, at)
	}
}

// PATCH owns the destination issue, and the moving head holds its head row while it waits for
// that owner. PATCH still needs the parked debt row. If the head takes the debt first, both wait.
// The PATCH and the move each run on a connection of their own, so the wait watches the move's
// backend queue behind the PATCH's (storetest.WaitForQueuedBehindBackend), and no other backend
// waiting on an owner lock is taken for the move.
func TestALinkPatchAndAnAttributionMoveDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const repo = mergewindowtest.Repo
	ctx := t.Context()
	held, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	handler, database, deps := newTestServer(t, testServerOptions{mergeWindowRepos: []string{repo}})
	from := createTestIssue(t, handler, "FROM", "Old attribution")
	to := createTestIssue(t, handler, "MOVE", "New attribution")
	pool := database.Pool
	broker := events.NewBroker()
	head := delivery.PullRequestHead{
		Repo: repo, Number: 401, HeadSHA: "head-401", HeadRef: "work", BaseRef: "main", State: "open",
		IssueKey: &from, AttributionComplete: true, AttributionReason: "the head branch work",
	}
	if err := delivery.UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_link_reads (repo, number, generation, due_at)
		values ($1, 401, nextval('pull_request_link_read_generations'), 'infinity')`, repo); err != nil {
		t.Fatal(err)
	}

	// The PATCH's server holds it once it has read the destination issue under its owner lock
	// (server.afterIssueLoad), until the test resumes it.
	patchHandler, patching, patchPID := oneConnectionServer(t, deps)
	patching.afterIssueLoad = func(context.Context, string) {
		close(held)
		<-release
	}
	patched := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		patched <- dispatchRequest(t, patchHandler, http.MethodPatch, "/api/v1/issues/"+to, map[string]any{
			"external_links": []map[string]string{{"url": "https://github.com/" + repo + "/pull/401"}},
		}, "alice")
	}()
	testwait.Receive(t, "PATCH to take the destination issue's owner lock", held)
	moving, movePID := oneConnectionOf(t, database)
	moved := make(chan error, 1)
	head.IssueKey = &to
	go func() { moved <- delivery.UpsertPullRequestHead(ctx, moving.Pool, broker, head) }()
	if err, early := storetest.WaitForQueuedBehindBackend(t, database, patchPID, movePID, moved); early {
		t.Fatalf("head write answered before waiting on PATCH: %v", err)
	}
	resume()
	if err := testwait.Receive(t, "the head write", moved); err != nil {
		t.Errorf("move head attribution: %v", err)
	}
	if response := testwait.Receive(t, "the issue PATCH", patched); response.Code != http.StatusOK {
		t.Fatalf("PATCH status=%d body=%s", response.Code, response.Body.String())
	}
	var issue string
	if err := pool.QueryRow(ctx, `select issue_key from pull_request_heads where repo = $1 and number = 401`, repo).Scan(&issue); err != nil || issue != to {
		t.Fatalf("head credits %q, error %v; want %q", issue, err, to)
	}
}

// listenRefreshWakes listens on delivery.MergeWindowRefreshChannel on a connection of its own until
// the test ends, and answers a reader of the payloads it has received, in order.
func listenRefreshWakes(t *testing.T, ctx context.Context, h *mergewindowtest.Harness) func() []string {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, h.Store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect a listener: %v", err)
	}
	if _, err := conn.Exec(ctx, "listen "+delivery.MergeWindowRefreshChannel); err != nil {
		t.Fatalf("listen %s: %v", delivery.MergeWindowRefreshChannel, err)
	}
	var mu sync.Mutex
	var payloads []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				return
			}
			mu.Lock()
			payloads = append(payloads, notification.Payload)
			mu.Unlock()
		}
	}()
	testcleanup.Add(t, func() {
		<-done
		_ = conn.Close(context.Background())
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(payloads)
	}
}

// windowWrites reads the check runs the harness's GitHub took since its last read.
type windowWrites struct {
	h    *mergewindowtest.Harness
	seen int
}

// require fails the test unless the creates and patches since the last read are exactly want, in
// any order, each as windowCreate or windowPatch renders it.
func (w *windowWrites) require(t *testing.T, step string, want ...string) {
	t.Helper()
	posted := w.h.Posted()
	got := make([]string, 0, len(posted)-w.seen)
	for _, p := range posted[w.seen:] {
		got = append(got, strings.Join([]string{p.Method, p.Head, p.Conclusion, p.Title}, " "))
	}
	w.seen = len(posted)
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Fatalf("%s: wrote\n  %s\nwant\n  %s", step, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// windowCreate is a check run's create as windowWrites.require renders it.
func windowCreate(head, conclusion, title string) string {
	return strings.Join([]string{http.MethodPost, head, conclusion, title}, " ")
}

// windowPatch is a patch of the run at head that gives it title, as windowWrites.require renders
// it: a patch sends the run's output alone, so it names no conclusion, and the run keeps its own.
func windowPatch(head, title string) string {
	return strings.Join([]string{http.MethodPatch, head, "", title}, " ")
}

// windowFree is the title of a merge-window pass of pull request n.
func windowFree(n int) string {
	return fmt.Sprintf("No ready pull request of higher delivery rank conflicts with #%d", n)
}
