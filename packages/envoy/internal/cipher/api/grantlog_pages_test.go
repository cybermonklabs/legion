// grantlog_pages_test.go pins the bound on the GET /v1/grant-log pages one broker process builds
// at once: a page takes a place before its read takes a work connection and gives it back once it
// is answered, waits for a place when every place is taken, and is refused as the ServiceAccount
// token's address bucket refuses when none frees in its wait.
//
// Every row runs the server on a clocktest.Fake (api.Deps.Clock), the clock a page's wait is armed
// on, and moves it itself: a page in its wait is a timer armed on the fake, and nothing else of the
// server arms one while a grant-log page is served, since the route carries no bound. A page held
// inside its build is a read queued behind the row's lock of the audit table (lockHeld), read off
// the database (storetest.AwaitLockWaiters): it holds its place and its work connection until the
// row releases the lock.
package api_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pagesBound and pageWait are the page bound and wait every server here runs at
// (api.Deps.GrantLogPageBound, GrantLogPageWait), so no row rests on the values a deployment
// takes, which are set from measurement and move with it.
const (
	pagesBound = 2
	pageWait   = 5 * time.Second
)

// newGrantLogPagesServer is a test server on the fake it answers beside it, with the access review
// listed for readsGrantLog and the page bound at pagesBound and pageWait, adjust applied after
// that. It answers the review's token too. A period mark is written and has passed the snapshot
// horizon before it answers (closeByMark), so the period every page here reads, which ended two
// days ago, is closed, and a row's lock of the audit table holds no page at its closure read,
// which touches no audit row: a held page holds its place behind that lock in its read.
func newGrantLogPagesServer(t *testing.T, adjust func(*api.Deps)) (ts *testServer, fake *clocktest.Fake, reviewToken string) {
	t.Helper()
	fake = clocktest.New(time.Now())
	ts = newTestServerOf(t, "", fake, func(d *api.Deps) {
		d.APIAccounts[inCluster(reviewAccount)] = ciphertest.Caller(t, reviewCaller)
		d.GrantLogPageBound, d.GrantLogPageWait = pagesBound, pageWait
		if adjust != nil {
			adjust(d)
		}
	})
	ts.closeByMark(t, time.Now())
	return ts, fake, ts.accountToken(t, reviewAccount, "", time.Hour)
}

// pageAnswer is what ts's handler wrote for one grant-log page.
type pageAnswer struct {
	status int
	header http.Header
	body   []byte
}

// servePage serves one page of a closed period as the review whose token is bearer, through ts's
// handler on ctx, and answers what it wrote once the handler has returned. Every page is served
// from httptest's one source address, so every page spends one bucket of the account limit.
func (ts *testServer) servePage(ctx context.Context, bearer string) pageAnswer {
	period := grantLogPeriod{since: time.Now().Add(-72 * time.Hour), until: time.Now().Add(-48 * time.Hour)}
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/grant-log?"+period.params().Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	w := httptest.NewRecorder()
	ts.handler.ServeHTTP(w, req)
	return pageAnswer{status: w.Code, header: w.Header(), body: w.Body.Bytes()}
}

// startPage serves one page (servePage) on a goroutine of its own, and answers its answer and the
// call that ends its request's context, as a caller that goes away does.
func (ts *testServer) startPage(t *testing.T, bearer string) (answered <-chan pageAnswer, end context.CancelFunc) {
	t.Helper()
	ctx, end := context.WithCancel(testwait.Context(t))
	t.Cleanup(end)
	pages := make(chan pageAnswer, 1)
	go func() { pages <- ts.servePage(ctx, bearer) }()
	return pages, end
}

// holdPages starts n pages and returns once each waits behind holder's lock of the audit table,
// inside its build: each then holds its place and its work connection. It answers their answers.
func (ts *testServer) holdPages(t *testing.T, holder pgx.Tx, bearer string, n int) []<-chan pageAnswer {
	t.Helper()
	held := make([]<-chan pageAnswer, n)
	for i := range held {
		held[i], _ = ts.startPage(t, bearer)
	}
	storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, n)
	return held
}

// answeredAll fails t unless every page of held answers 200.
func answeredAll(t *testing.T, held []<-chan pageAnswer, what string) {
	t.Helper()
	for i, page := range held {
		if got := testwait.Receive(t, what, page); got.status != http.StatusOK {
			t.Fatalf("%s: page %d = %d %s, want 200", what, i, got.status, got.body)
		}
	}
}

// pageSeries is ts's cipher_grant_log_pages_refused_total and cipher_grant_log_pages_building,
// each 0 when it has no sample.
func (ts *testServer) pageSeries(t *testing.T) (refused, building int) {
	t.Helper()
	w := httptest.NewRecorder()
	ts.registry.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(w.Body.String()) {
		name, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		var into *int
		switch name {
		case "cipher_grant_log_pages_refused_total":
			into = &refused
		case "cipher_grant_log_pages_building":
			into = &building
		default:
			continue
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			t.Fatalf("%s is no count: %q", name, value)
		}
		*into = n
	}
	return refused, building
}

// requireBuilding fails t unless cipher_grant_log_pages_building reads want.
func (ts *testServer) requireBuilding(t *testing.T, want int, when string) {
	t.Helper()
	if _, building := ts.pageSeries(t); building != want {
		t.Fatalf("cipher_grant_log_pages_building %s = %d, want %d", when, building, want)
	}
}

// refusalBody is a's body with its answer id, which the answer recorder adds to every refusal and
// which no two answers share, written as one fixed word: what is left is the body the refusal's
// writer wrote, byte for byte.
func refusalBody(t *testing.T, a pageAnswer, what string) []byte {
	t.Helper()
	id := a.header.Get(answer.Header)
	if id == "" || bytes.Count(a.body, []byte(id)) != 1 {
		t.Fatalf("%s carried answer id %q and the body %s, want the id once in the body", what, id, a.body)
	}
	return bytes.Replace(a.body, []byte(id), []byte("ANSWER-ID"), 1)
}

// TestAGrantLogPageThatFindsEveryPlaceTakenIsRefusedAsTheAccountBucketRefuses: with every place of
// the bound held, a page waits, and once its wait ends with none freed it is refused exactly as a
// ServiceAccount token whose address bucket is spent is refused on the same server: the same
// status, code, body and Retry-After. Only that refusal adds one to
// cipher_grant_log_pages_refused_total; the bucket's adds none.
//
// The account limit refills once an hour, so its Retry-After is 3600 and a refusal that named
// its own wait (5 s) instead would differ from it.
func TestAGrantLogPageThatFindsEveryPlaceTakenIsRefusedAsTheAccountBucketRefuses(t *testing.T) {
	t.Parallel()
	// Four pages pass the bucket: the two held, the refused one and one more, so the fifth is
	// the bucket's refusal.
	ts, fake, bearer := newGrantLogPagesServer(t, func(d *api.Deps) {
		d.AccountLimit = &ratelimit.Limit{Every: time.Hour, Burst: 4}
	})
	holder, release := ts.lockHeld(t, "audit")
	held := ts.holdPages(t, holder, bearer, pagesBound)
	ts.requireBuilding(t, pagesBound, "with every place held")

	waiting, _ := ts.startPage(t, bearer)
	fake.AwaitArmedAt(t, "the page's wait for a place", fake.Now().Add(pageWait))
	select {
	case got := <-waiting:
		t.Fatalf("the page answered %d %s while it waited for a place", got.status, got.body)
	default:
	}
	fake.Advance(pageWait)
	page := testwait.Receive(t, "the page whose wait ended", waiting)
	if page.status != http.StatusTooManyRequests || decode[wireError](t, page.body).Code != "RATE_LIMITED" {
		t.Fatalf("the page whose wait ended with every place held = %d %s, want 429 RATE_LIMITED", page.status, page.body)
	}
	if refused, _ := ts.pageSeries(t); refused != 1 {
		t.Fatalf("cipher_grant_log_pages_refused_total after one refused page = %d, want 1", refused)
	}
	release()
	answeredAll(t, held, "the held pages once the lock is released")

	var bucket pageAnswer
	for range 3 {
		if bucket = ts.servePage(t.Context(), bearer); bucket.status != http.StatusOK {
			break
		}
	}
	if bucket.status != http.StatusTooManyRequests {
		t.Fatalf("the page past the account limit's burst = %d %s, want the bucket's 429", bucket.status, bucket.body)
	}
	if got, want := page.header.Get("Retry-After"), bucket.header.Get("Retry-After"); got != want || want != "3600" {
		t.Fatalf("the bound's refusal named Retry-After %q, the account bucket's %q; want both 3600", got, want)
	}
	if got, want := refusalBody(t, page, "the bound's refusal"), refusalBody(t, bucket, "the bucket's refusal"); !bytes.Equal(got, want) {
		t.Fatalf("the bound's refusal wrote %s, the account bucket's %s; want the same bytes", got, want)
	}
	if refused, _ := ts.pageSeries(t); refused != 1 {
		t.Fatalf("cipher_grant_log_pages_refused_total after the account bucket's refusal = %d, want still 1", refused)
	}
}

// TestAGrantLogPageWaitingForAPlaceHoldsNoWorkConnection: a page that waits for a place holds no
// connection of the work pool while it waits. The held pages hold one each and the pool counts no
// other acquire, so a page that took its connection before its place would count a third while it
// waited.
func TestAGrantLogPageWaitingForAPlaceHoldsNoWorkConnection(t *testing.T) {
	t.Parallel()
	ts, fake, bearer := newGrantLogPagesServer(t, nil)
	holder, release := ts.lockHeld(t, "audit")
	held := ts.holdPages(t, holder, bearer, pagesBound)
	work, err := ts.Store.WorkPool(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	before := work.Stat()
	if before.AcquiredConns() != pagesBound {
		t.Fatalf("the work pool holds %d acquired connections with %d pages held, want %d", before.AcquiredConns(), pagesBound, pagesBound)
	}

	waiting, _ := ts.startPage(t, bearer)
	fake.AwaitArmedAt(t, "the page's wait for a place", fake.Now().Add(pageWait))
	if during := work.Stat(); during.AcquiredConns() != pagesBound || during.AcquireCount() != before.AcquireCount() {
		t.Fatalf("while a page waits for a place the work pool holds %d acquired connections after %d acquires, want %d after %d: the waiting page took a connection",
			during.AcquiredConns(), during.AcquireCount(), pagesBound, before.AcquireCount())
	}
	fake.Advance(pageWait)
	if got := testwait.Receive(t, "the page whose wait ended", waiting); got.status != http.StatusTooManyRequests {
		t.Fatalf("the page whose wait ended with every place held = %d %s, want 429", got.status, got.body)
	}
	release()
	answeredAll(t, held, "the held pages once the lock is released")
}

// TestAGrantLogPageWhosePlaceFreesInItsWaitIsAnswered: a page waiting for a place takes the first
// one that frees and is answered 200. The fake never reaches the end of its wait, so only a freed
// place can end it; a bound that refused at once, or that looked again only at the wait's end,
// answers no 200 here.
func TestAGrantLogPageWhosePlaceFreesInItsWaitIsAnswered(t *testing.T) {
	t.Parallel()
	ts, fake, bearer := newGrantLogPagesServer(t, nil)
	holder, release := ts.lockHeld(t, "audit")
	held := ts.holdPages(t, holder, bearer, pagesBound)

	waiting, _ := ts.startPage(t, bearer)
	fake.AwaitArmedAt(t, "the page's wait for a place", fake.Now().Add(pageWait))
	release()
	answeredAll(t, held, "the held pages once the lock is released")
	if got := testwait.Receive(t, "the page that waited for a place", waiting); got.status != http.StatusOK {
		t.Fatalf("the page whose place freed in its wait = %d %s, want 200", got.status, got.body)
	}
	if refused, building := ts.pageSeries(t); refused != 0 || building != 0 {
		t.Fatalf("after every page answered, refused %d and building %d, want 0 and 0", refused, building)
	}
}

// pageCancelled is the series of a page's 503 REQUEST_ENDED, whose caller went away while it
// waited for a place.
const pageCancelled = `outcome="cancelled",code="HTTP_503",caller_class="account"`

// TestAGrantLogPageGivesItsPlaceBack: a page gives its place back once it is answered, once its
// read fails, and once its request ends while it reads, so cipher_grant_log_pages_building returns
// to zero after each. A page whose request ends while it waits for a place takes none: it is
// answered 503 REQUEST_ENDED and counted cancelled, as an answer to a caller that went away is,
// and is no refusal of the bound.
//
// The page whose request ends while it reads comes last: its read's backend goes on waiting on
// the lock once pgx has dropped its connection, and would count as a waiter of a later step.
func TestAGrantLogPageGivesItsPlaceBack(t *testing.T) {
	t.Parallel()
	ts, fake, bearer := newGrantLogPagesServer(t, nil)

	if got := ts.servePage(t.Context(), bearer); got.status != http.StatusOK {
		t.Fatalf("a page with every place free = %d %s, want 200", got.status, got.body)
	}
	ts.requireBuilding(t, 0, "after a page was answered")

	holder, release := ts.lockHeld(t, "audit")
	held := ts.holdPages(t, holder, bearer, pagesBound)
	waiting, gone := ts.startPage(t, bearer)
	fake.AwaitArmedAt(t, "the page's wait for a place", fake.Now().Add(pageWait))
	gone()
	got := testwait.Receive(t, "the page whose request ended while it waited", waiting)
	if got.status != http.StatusServiceUnavailable || decode[wireError](t, got.body).Code != "REQUEST_ENDED" {
		t.Fatalf("the page whose request ended while it waited for a place = %d %s, want 503 REQUEST_ENDED", got.status, got.body)
	}
	if n := ts.answersCounted(t, pageCancelled); n != 1 {
		t.Fatalf("broker_answers_total{%s} = %d, want 1: the page whose request ended while it waited", pageCancelled, n)
	}
	if refused, building := ts.pageSeries(t); refused != 0 || building != pagesBound {
		t.Fatalf("after a page's request ended while it waited, refused %d and building %d, want 0 and %d", refused, building, pagesBound)
	}
	release()
	answeredAll(t, held, "the held pages once the lock is released")
	ts.requireBuilding(t, 0, "after the held pages were answered")

	holder, _ = ts.lockHeld(t, "audit")
	failing, _ := ts.startPage(t, bearer)
	read := storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1)
	ts.requireBuilding(t, 1, "while one page reads")
	// The page's read is cancelled on the server while its request still waits: a store error.
	if _, err := ts.Store.Pool.Exec(t.Context(), "select pg_cancel_backend($1)", int32(read[0])); err != nil {
		t.Fatalf("cancel the page's read: %v", err)
	}
	if got := testwait.Receive(t, "the page whose read failed", failing); got.status != http.StatusInternalServerError {
		t.Fatalf("the page whose read the store failed = %d %s, want 500", got.status, got.body)
	}
	ts.requireBuilding(t, 0, "after a page's read failed")

	ending, end := ts.startPage(t, bearer)
	storetest.AwaitLockWaiters(t, ts.Store.Pool, holder, 1)
	ts.requireBuilding(t, 1, "while one page reads")
	end()
	testwait.Receive(t, "the page whose request ended while it read", ending)
	ts.requireBuilding(t, 0, "after a page's request ended while it read")
}
