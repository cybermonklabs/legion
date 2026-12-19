package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// linkWindow is the merge window of S (#401, crediting high, the highest of three issues on the
// board, by its title) and T (#402, crediting other, the middle one), whose changes conflict, both
// approved and settled, judged once (S free, T held by S), with a third issue low, the lowest, of
// the same project, and the server whose PATCH links them, which runs its merge window for the
// harness's repository.
type linkWindow struct {
	h                *mergewindowtest.Harness
	handler          http.Handler
	low, high, other string
	s, tt            string
	w                *windowWrites
}

// newLinkWindow builds a linkWindow, its server's statements traced by tracer where one is given.
func newLinkWindow(t *testing.T, tracer pgx.QueryTracer) *linkWindow {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.GitHub.ServePullReads()
	handler, _, _ := newTestServer(t, testServerOptions{store: h.Store, mergeWindowRepos: []string{mergewindowtest.Repo}, tracer: tracer})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "WIN", "name": "Window"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project WIN: status=%d body=%s", response.Code, response.Body.String())
	}
	setDefaultRepository(t, handler, "WIN", mergewindowtest.Repo)
	// A new issue takes the last place of its project's board, so the board order is the order
	// of these creates.
	issue := func(title string) string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "WIN", "title": title, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response).Key
	}
	x := &linkWindow{h: h, handler: handler, w: &windowWrites{h: h}}
	x.high, x.other, x.low = issue("S's second issue"), issue("T's work"), issue("S's first issue")
	base := h.Origin.SHA("main")
	x.s = h.Commit(base, "s edits s", map[string]string{"s.txt": "s\n"})
	x.tt = h.Commit(base, "t edits s", map[string]string{"s.txt": "t\n"})
	h.Open(401, x.high, x.s, "s-work", "main")
	h.GitHub.Edit(401, func(p *mergewindowtest.Pull) { p.Title = "feat: " + x.high + " the second work" })
	h.Open(402, x.other, x.tt, "t-work", "main")
	h.Approve(401, x.s)
	h.Settle(401, x.s)
	h.Approve(402, x.tt)
	h.Settle(402, x.tt)
	h.Pass()
	x.w.require(t, "S and T before the link", windowCreate(x.s, "success", windowFree(401)), windowCreate(x.tt, "failure", "Held by #401"))
	return x
}

// linkURL is the URL of pull request n of the harness's repository.
func linkURL(n int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", mergewindowtest.Repo, n)
}

// linkRequest is the PATCH that makes issue link pull request n, and nothing else.
func linkRequest(t *testing.T, issue string, n int) *http.Request {
	t.Helper()
	return newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"external_links": []map[string]string{{"url": linkURL(n)}}}, "alice")
}

// linkedFrom is the issue that links url, "" for none, as another connection reads it.
func linkedFrom(t *testing.T, h *mergewindowtest.Harness, url string) string {
	t.Helper()
	var issue string
	err := h.Store.Pool.QueryRow(t.Context(), `select issue_key from issue_external_links where url = $1`, url).Scan(&issue)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the issue that links %s: %v", url, err)
	}
	return issue
}

// windowLinkReadOwed is whether the window, as it reads Repo (delivery.ReadWindow), takes pull
// request n's issue as one a link change has made unread.
func windowLinkReadOwed(t *testing.T, h *mergewindowtest.Harness, n int) bool {
	t.Helper()
	read, err := delivery.ReadWindow(t.Context(), h.Store.Pool, mergewindowtest.Repo)
	if err != nil {
		t.Fatalf("read the window: %v", err)
	}
	for _, p := range read.PullRequests {
		if p.Head.Number == n {
			return p.LinkReadOwed
		}
	}
	t.Fatalf("the window reads no #%d", n)
	return false
}

// headIssueOf is pull request n's head row as "<issue>, read" or "<issue>, unread".
func headIssueOf(t *testing.T, h *mergewindowtest.Harness, n int) string {
	t.Helper()
	var issue *string
	var checked *time.Time
	if err := h.Store.Pool.QueryRow(t.Context(), `select issue_key, checked_at from pull_request_heads where repo = $1 and number = $2`,
		mergewindowtest.Repo, n).Scan(&issue, &checked); err != nil {
		t.Fatalf("read #%d's head row: %v", n, err)
	}
	issued, read := "no issue", "unread"
	if issue != nil {
		issued = *issue
	}
	if checked != nil {
		read = "read"
	}
	return issued + ", " + read
}

// failingStatement is a pgx tracer (storetest.Traced) that runs each statement whose text holds
// marker on a context already cancelled, so the statement does not run, as one the process did
// not live to send does not, and counts them. A statement sent in a batch, as a try is
// (store.Pool.TryExec), reaches the tracer only at the batch's start, so the whole batch is
// stopped there.
type failingStatement struct {
	marker string
	failed atomic.Int32
}

func (f *failingStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, f.marker) {
		return ctx
	}
	return f.fail(ctx)
}

func (*failingStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (f *failingStatement) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		if strings.Contains(queued.SQL, f.marker) {
			return f.fail(ctx)
		}
	}
	return ctx
}

func (*failingStatement) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*failingStatement) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (f *failingStatement) fail(ctx context.Context) context.Context {
	f.failed.Add(1)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	return cancelled
}

// postCommitHeadMark is the text of the statement an issue write sends after its commit to leave
// the head rows of the pull requests whose links it changed unread
// (delivery.Attributor.LeaveLinkedHeadsUnread).
const postCommitHeadMark = "update pull_request_heads h set checked_at = null"

// The merge window's read of a pull request whose issue link changed is owed by the issue write's
// own commit, not by anything the server does after it: a process that commits the link and dies
// before its next statement leaves that read owed all the same. The control stops every statement
// the write sends after its commit to mark the pull request's head row, as a process that died
// there would not send it. The link is stored; the window, with no notification and no event
// after the commit, judges S's rank as not read (each head that rank decides is Not judged, and
// nothing new succeeds); and the window's scheduled complete pass, woken by nothing, reads S once,
// applies the link, and the verdicts follow it: S held by T, T free.
//
// Negative control: a write that owes the read only from its post-commit statement leaves the
// window owing nothing once that statement is lost, so the window keeps S's highest issue as read
// and the step that wants the two Not judged heads fails.
func TestAnIssueLinkWhosePostCommitStepNeverRanIsStillReadByTheWindow(t *testing.T) {
	t.Parallel()
	lost := &failingStatement{marker: postCommitHeadMark}
	x := newLinkWindow(t, lost)
	response := httptest.NewRecorder()
	x.handler.ServeHTTP(response, linkRequest(t, x.low, 401))
	if response.Code != http.StatusOK {
		t.Fatalf("link #401 from %s: status=%d body=%s", x.low, response.Code, response.Body.String())
	}
	if lost.failed.Load() == 0 {
		t.Fatal("setup: the post-commit mark ran: the control stopped nothing")
	}
	if got := linkedFrom(t, x.h, linkURL(401)); got != x.low {
		t.Fatalf("#401's link after the write = %q, want %s: the write did not commit", got, x.low)
	}
	if !windowLinkReadOwed(t, x.h, 401) {
		t.Fatalf("after %s's link of #401 committed and no post-commit statement ran, the window owes no read of #401", x.low)
	}
	x.h.Pass()
	for _, posted := range x.h.Posted()[x.w.seen:] {
		if posted.Conclusion == "success" {
			t.Fatalf("the window posted a success on %s (%s) while the read #401's link owes was not made", posted.Head, posted.Title)
		}
	}
	// S's conclusion moves from success, so S gets a new run; T's stays a failure, so the window
	// patches the title of T's run (mergewindow's planPosts).
	x.w.require(t, "the committed link, before any read",
		windowCreate(x.s, "failure", "Not judged: the Dispatch issue of #401"), windowPatch(x.tt, "Not judged: the Dispatch issue of #401"))
	if reads := x.h.GitHub.PullReads(); len(reads) != 0 {
		t.Fatalf("REST reads before the window's pass = %+v, want none", reads)
	}

	x.h.Reconcile()
	if got, want := headIssueOf(t, x.h, 401), x.low+", read"; got != want {
		t.Fatalf("#401 after the window's scheduled pass = %s, want %s", got, want)
	}
	if windowLinkReadOwed(t, x.h, 401) {
		t.Fatal("#401 still owes the window a read after the window's scheduled pass read it")
	}
	x.h.Pass()
	x.w.require(t, "the scheduled pass that applies the link", windowPatch(x.s, "Held by #402"), windowCreate(x.tt, "success", windowFree(402)))
	reads := x.h.GitHub.PullReads()
	if len(reads) != 1 || reads[0].Path != "/repos/"+mergewindowtest.Repo+"/pulls/401" || !x.h.GitHub.Minted(reads[0].Token) {
		t.Fatalf("REST reads of pull requests = %+v, want one of #401 with an installation token the App minted, and none of #402", reads)
	}
}

// An issue write takes no lock on a pull request's head row in its transaction, so a head write
// that holds the row (as UpsertPullRequestHead's read of the row's issue does, `for no key update`)
// cannot hold the issue write's transaction, or its owner lock, behind it: the link commits, and
// the window owes its read of the pull request, while the head write still holds the row. The
// write answers once the head write lets the row go, and the window's next complete pass reads the
// pull request once.
//
// Negative control: a write that owes the read only in a statement on the head row after its
// commit commits the link but owes the window nothing until the head write ends, and the bounded
// wait fails naming both.
func TestAnIssueLinkCommitsWhileAHeadWriteHoldsThePullRequestsRow(t *testing.T) {
	t.Parallel()
	x := newLinkWindow(t, nil)
	ctx := t.Context()
	headWrite, err := x.h.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = headWrite.Rollback(context.Background())
		}
	}
	testcleanup.Add(t, release)
	if _, err := headWrite.Exec(ctx, `select from pull_request_heads where repo = $1 and number = 401 for no key update`, mergewindowtest.Repo); err != nil {
		t.Fatalf("hold #401's head row as a head write does: %v", err)
	}
	request := linkRequest(t, x.low, 401)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		x.handler.ServeHTTP(response, request)
		answered <- response
	}()
	committed := func() bool { return linkedFrom(t, x.h, linkURL(401)) == x.low && windowLinkReadOwed(t, x.h, 401) }
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, committed) {
		t.Fatalf("while a head write holds #401's row: the link is from %q (want %s) and the window owes a read of #401: %t (want true)",
			linkedFrom(t, x.h, linkURL(401)), x.low, windowLinkReadOwed(t, x.h, 401))
	}
	release()
	if response := testwait.Receive(t, "the PATCH once the head write let the row go", answered); response.Code != http.StatusOK {
		t.Fatalf("link #401 from %s: status=%d body=%s", x.low, response.Code, response.Body.String())
	}
	x.h.Reconcile()
	if got, want := headIssueOf(t, x.h, 401), x.low+", read"; got != want {
		t.Fatalf("#401 after the window's pass = %s, want %s", got, want)
	}
	if reads := x.h.GitHub.PullReads(); len(reads) != 1 || reads[0].Path != "/repos/"+mergewindowtest.Repo+"/pulls/401" {
		t.Fatalf("REST reads of pull requests = %+v, want one of #401", reads)
	}
}
