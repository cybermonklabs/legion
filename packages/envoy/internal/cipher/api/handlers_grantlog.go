// handlers_grantlog.go: GET /v1/grant-log — every audit row of one closed period, oldest first,
// for the quarterly access review. Part of the routes a listed service calls with its own
// ServiceAccount token (accountAuth), and the only route the readsGrantLog power reaches: the
// review reads the broker's own record of who asked for what and who said yes, and changes
// nothing in it.
package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// grantLogPath is the grant-log route's pattern, whose GET answers handle counts in the minute
// records (GrantLogMinutes). Its row in routes() spells the pattern itself (routes_table.go),
// since the broker's generated reference reads those rows as source.
const grantLogPath = "/v1/grant-log"

const (
	// grantLogLimit is both the page a caller that names no size gets and the largest page the
	// broker answers, which is the store's own page (store.MaxGrantLogPage), so the store
	// allocates each answer once. A limit above the cap is held at it rather than refused,
	// because a review asking for more is asking for the whole period and pages through it
	// either way, and a refusal would only make it guess the number this constant already
	// fixes. A thousand decision events keep one answer under about a mebibyte, which is small
	// enough that the broker holds it, marshals it and writes it without a page of its own
	// becoming the expensive part of the read. A page of releases is larger: each grant.used
	// row may record a command of up to 32 arguments of 256 bytes and a call reason of 400
	// runes (requests.ReleasedMessage), which the row's JSON and this answer's encoder write at
	// up to six bytes for each byte they hold (a control byte as \u0001, `<` as \u003c), so a
	// row can reach about 52 KB and a page of a thousand about 52 MB.
	grantLogLimit = store.MaxGrantLogPage
	// GrantLogPageBound is how many grant-log pages one broker process builds at once
	// (grantLogPages), and GrantLogPageWait how long a page that finds every place taken waits
	// for one before it is refused. A new value of either is chosen only by measuring, on the
	// code it ships with, whether the audit exporter still delivers within its two minutes and
	// holds its source transaction under its ten seconds while readers read, page after page and
	// each at the admitted page rate, a period that holds one 8-MiB audit row. The bound is at
	// least 1 and at most store.WorkPoolSize-1, which newGrantLogPages holds it to, so pages
	// always leave the exporter at least one work connection. A page holds its place until its
	// answer is written, so the bound also bounds the memory of the pages being encoded and
	// written. Bound 1 with the two-second wait is the adopted value. In the repository's CI run
	// 48073437478, two racing exporters delivered 25,000 ordinary rows in 60.95 s and a
	// 12,290,785-byte judged row in 64.33 s, each broker with 500m CPU, 1 GiB and six reader
	// accounts offering about 30 pages a second. The audit driver's separate capacity rigs use
	// the guarded test-only override at 3, which is not a production value.
	GrantLogPageBound = 1
	GrantLogPageWait  = 2 * time.Second
)

// The grant-log page bound's two series on the broker's registry (NewGrantLogPageSeries).
const (
	grantLogPagesRefusedSeries  = "cipher_grant_log_pages_refused_total"
	grantLogPagesBuildingSeries = "cipher_grant_log_pages_building"
)

// GrantLogPageSeries are the grant-log page bound's series, which Deps.GrantLogPages carries to
// the route. The zero value counts nothing, as a nil metric of the metrics package records
// nothing, for a server whose test reads neither.
type GrantLogPageSeries struct {
	// Refused is cipher_grant_log_pages_refused_total: each page the bound refused 429 because
	// every place stayed taken through its wait.
	Refused *metrics.Counter
	// Building is cipher_grant_log_pages_building: the places pages hold now.
	Building *metrics.Gauge
}

// NewGrantLogPageSeries registers cipher_grant_log_pages_refused_total and
// cipher_grant_log_pages_building on r and answers them, for Deps.GrantLogPages.
func NewGrantLogPageSeries(r *metrics.Registry) GrantLogPageSeries {
	return GrantLogPageSeries{
		Refused: r.NewCounter(grantLogPagesRefusedSeries,
			"GET /v1/grant-log pages refused 429 RATE_LIMITED because every place of the process's page bound stayed taken through the page's wait for one."),
		Building: r.NewGauge(grantLogPagesBuildingSeries,
			"GET /v1/grant-log pages this process builds now, each holding a place of its page bound from before its read until its answer is written."),
	}
}

// grantLogPages is one broker process's bound on the grant-log pages it builds at once. A page
// takes a place (take) before its read takes a work connection (store.ReadGrantLog), and gives
// it back once its answer is written, so at most as many pages as there are places read, project,
// encode and write at once, and the work connections no place can reach stay the audit
// exporter's.
type grantLogPages struct {
	// places holds one value for each place a page holds now; its capacity is the bound.
	places chan struct{}
	wait   time.Duration
	timers clock.Clock
	series GrantLogPageSeries
	// mu orders each reading of places with the gauge's Set, so the last Set reads the last
	// change.
	mu sync.Mutex
}

// newGrantLogPages is the bound of bound places, a page waiting up to wait for one, the wait
// armed on timers. A bound of zero is GrantLogPageBound and a wait of zero GrantLogPageWait. A
// bound below 1 or above store.WorkPoolSize-1, and a wait below zero, panic: a bound of zero
// places refuses every page, and one of every work connection lets pages hold all of them.
func newGrantLogPages(bound int, wait time.Duration, series GrantLogPageSeries, timers clock.Clock) *grantLogPages {
	if bound == 0 {
		bound = GrantLogPageBound
	}
	if wait == 0 {
		wait = GrantLogPageWait
	}
	if bound < 1 || bound > store.WorkPoolSize-1 {
		panic(fmt.Sprintf("api: a grant-log page bound of %d: it is from 1 to store.WorkPoolSize-1 (%d), so that pages leave the audit exporter a work connection", bound, store.WorkPoolSize-1))
	}
	if wait < 0 {
		panic(fmt.Sprintf("api: a grant-log page wait of %s: it is zero or more", wait))
	}
	return &grantLogPages{places: make(chan struct{}, bound), wait: wait, timers: timers, series: series}
}

// errNoGrantLogPlace is take's answer for a page whose wait ended with every place still taken.
var errNoGrantLogPlace = errors.New("api: every grant-log page place stayed taken through the wait")

// take takes a place for one page, waiting up to the bound's wait for one when every place is
// taken, and answers the call that gives it back. It answers errNoGrantLogPlace when no place
// freed in the wait, and ctx's error when ctx ended first; either takes no place.
func (p *grantLogPages) take(ctx context.Context) (giveBack func(), err error) {
	select {
	case p.places <- struct{}{}:
	default:
		timer := p.timers.NewTimer(p.wait)
		defer timer.Stop()
		select {
		case p.places <- struct{}{}:
		case <-timer.C():
			return nil, errNoGrantLogPlace
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	p.noteBuilding()
	return func() {
		<-p.places
		p.noteBuilding()
	}, nil
}

// noteBuilding sets cipher_grant_log_pages_building to the places held now. Every change of
// places is followed by one, each under mu, so the gauge ends at the count the last change left.
func (p *grantLogPages) noteBuilding() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.series.Building.Set(int64(len(p.places)))
}

// takeGrantLogPage takes r's page a place of the grant-log page bound (grantLogPages.take) and
// answers the call that gives it back, or writes why it took none and reports false. A page whose
// wait ended with every place still taken is refused as a ServiceAccount token whose address
// bucket is spent is refused (writeAccountRefusal): one status, code, body and Retry-After, which a
// caller retries alike. That refusal alone counts in cipher_grant_log_pages_refused_total. A page
// whose caller went away while it waited (context.Canceled) is 503 REQUEST_ENDED, writes no line
// and is counted cancelled, as listPending, readRequest, grantValues, rereadSecret and
// writeRevokeRefusal answer a caller that went away; one whose request deadline passed while it
// waited is 500 INTERNAL with its line, as their reads that outlast the deadline are.
func (s *server) takeGrantLogPage(w http.ResponseWriter, r *http.Request) (giveBack func(), ok bool) {
	giveBack, err := s.grantLogPages.take(r.Context())
	switch {
	case err == nil:
		return giveBack, true
	case errors.Is(err, errNoGrantLogPlace):
		s.grantLogPages.series.Refused.Inc()
		s.writeAccountRefusal(w)
	case errors.Is(err, context.Canceled):
		answer.FromWriter(w).NoteCallerEnded()
		writeError(w, http.StatusServiceUnavailable, "REQUEST_ENDED", "the request ended before its grant-log page was built; send it again")
	default:
		writeInternal(w, "wait for a grant-log page's place", err)
	}
	return nil, false
}

// grantLogResponse is GET /v1/grant-log's answer: one page of the period's audit rows, and the
// cursor the next page resumes after.
type grantLogResponse struct {
	// The period's audit rows this page holds, oldest first (audit id order, which is write
	// order), each as store.GrantLogEvent's own JSON tags name it; an empty array when the page
	// holds none.
	Events []store.GrantLogEvent `json:"events"`
	// The id to send as ?after= for the next page: the last event's id, or the request's own
	// ?after= when this page is empty, so a caller that has reached the end of the period and
	// asks again reads the same empty page rather than starting the period over.
	NextAfter int64 `json:"next_after"`
}

// listGrantLog answers one page of the broker's grant log: ?since and ?until bound the period
// (RFC 3339, half-open), ?after resumes after an audit id and ?limit bounds the page. The caller
// has read the period whole when a page comes back shorter than its limit.
//
// It answers only a closed period, and refuses any other 400 PERIOD_NOT_CLOSED. An audit id comes
// from a bigserial, which hands it out when the row is inserted and not when its transaction
// commits, so a row with a lower id can become visible after one with a higher id: a reader paging
// by id could pass that row's id before the row was there, and never answer it at all. A period is
// closed once a committed mark of the active audit generation later than its end has a transaction
// id no greater than the snapshot horizon (store.AuditPeriodClosed): every transaction that could
// still write a row of the period has then ended. Every broker process writes such a mark every 10
// seconds (store.AuditMarker), so a period closes within about 30 seconds of its end. The closure
// is read once every argument has been read and the page holds its place, in one short autocommit
// statement of its own on the store's work pool, which has completed, holding no transaction or
// lock open, before the page's own read (store.ReadGrantLog) starts. The place bounds every work
// connection a page takes, the closure read's included. An error of that read is 500 INTERNAL,
// never a closed period.
//
// It logs nothing per row. Nothing per row, because the broker already wrote one
// store.GrantLogMessage line for each decision as it made it, so a line here would say the same
// thing a second time, once per row of a whole quarter, and drown the log the review's own
// pipeline keeps. It answers each row as store.ReadGrantLog projects it: the reason a session
// signed and a decision's detail redacted of every credential of a known shape, and each row's
// detail by its kind (audit.ProjectDetail), so a grant.used row's command and call reason, and any
// session's or model's text in a row written before the broker redacted it, reach no account this
// route admits with such a credential in them. A release's own values are redacted from its row as
// the release writes it (audit.NewRedactor); a row from before that holds what its release did not
// redact, apart from the known shapes. A secret of no such kind that a session typed is answered as
// typed.
//
// One broker process builds at most GrantLogPageBound pages at once (grantLogPages), so pages
// never hold every connection of the store's work pool, which the audit exporter's fills and runs
// share. A page takes its place once its query is read, before its closure read and its read take
// a work connection, and keeps it until its answer is written. One that finds every place taken
// waits up to GrantLogPageWait for one, and if none frees it is refused 429 RATE_LIMITED as a
// ServiceAccount token whose address bucket is spent is refused, Retry-After included
// (takeGrantLogPage), and counted in cipher_grant_log_pages_refused_total;
// cipher_grant_log_pages_building reads the places taken now. A page of a period that has not
// closed is refused once it holds a place, so it may first wait for one and be refused 429.
//
// Each GET answer is counted when its status is written, without a database call, in this
// process's grant-log minute record (GrantLogMinutes); a HEAD answer, which the mux serves through
// the same row, is not (handle). Configured verified principals have independent counts even when
// they share a policy name; an answer with no configured verified principal adds only to
// total_answers. The per-principal page bucket is five pages a second, burst twenty
// (grantLogAccountPages), but is not yet consulted by this route while its canonical refusal
// is unavailable. The address bucket and the page-build bound keep their existing refusals.
func (s *server) listGrantLog(w http.ResponseWriter, r *http.Request, _ string) {
	query := r.URL.Query()
	since, ok := grantLogBound(w, query.Get("since"), "since")
	if !ok {
		return
	}
	until, ok := grantLogBound(w, query.Get("until"), "until")
	if !ok {
		return
	}
	after, ok := grantLogNumber(w, query.Get("after"), "after", 0)
	if !ok {
		return
	}
	limit, ok := grantLogNumber(w, query.Get("limit"), "limit", grantLogLimit)
	if !ok {
		return
	}
	// A caller naming zero names no page at all, which store.ReadGrantLog refuses
	// (store.ErrGrantLogLimit). The route reads it as it reads a caller that named no limit,
	// and holds it at the cap, where it holds anything above the cap too: the review is
	// answered a page either way rather than told the number it should have sent.
	if limit == 0 || limit > grantLogLimit {
		limit = grantLogLimit
	}
	giveBack, ok := s.takeGrantLogPage(w, r)
	if !ok {
		return
	}
	defer giveBack()
	// The audit table is the request machine's own store, and this route only reads it, so it
	// reaches it through the machine the broker already wires rather than through a dependency
	// of its own.
	//
	// The closure read is a statement of its own inside the page's place, completed before the
	// page's read starts, so the bound covers its work connection too.
	closed, err := store.AuditPeriodClosed(r.Context(), s.deps.Machine.Store, until)
	if err != nil {
		writeInternal(w, "read whether the grant-log period has closed", err)
		return
	}
	if !closed {
		writeError(w, http.StatusBadRequest, "PERIOD_NOT_CLOSED",
			"until has not closed yet: no committed mark of the active audit generation yet proves that every transaction that could write a row of the period has ended; each broker marks every 10 seconds, so ask again shortly")
		return
	}
	events, err := store.ReadGrantLog(r.Context(), s.deps.Machine.Store, store.GrantLogQuery{
		Since: since, Until: until, After: after, Limit: int(limit),
	})
	if err != nil {
		writeInternal(w, "read the grant log", err)
		return
	}
	resp := grantLogResponse{Events: events, NextAfter: after}
	if len(events) > 0 {
		resp.NextAfter = events[len(events)-1].ID
	}
	if resp.Events == nil {
		resp.Events = []store.GrantLogEvent{}
	}
	writeJSON(w, http.StatusOK, resp)
}

// grantLogBound reads one end of the period. A bound that is missing, or that is not an RFC 3339
// time, is refused naming which one it was and the format it takes: the review asks for a period,
// and a broker that filled in a bound of its own would answer the rows of a period nobody asked
// for, which a reader of the answer could not tell from the one they wanted.
func grantLogBound(w http.ResponseWriter, raw, name string) (time.Time, bool) {
	if raw == "" {
		writeError(w, http.StatusBadRequest, "PERIOD_REQUIRED",
			name+" is required: an RFC 3339 time, such as 2026-01-01T00:00:00Z")
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "PERIOD_INVALID",
			name+" is not an RFC 3339 time, such as 2026-01-01T00:00:00Z")
		return time.Time{}, false
	}
	return at, true
}

// grantLogNumber reads ?after or ?limit, fallback when the caller sends neither. A value that is
// not a whole number, or is negative, is refused rather than quietly taken as the fallback: a
// caller that mistyped its cursor would otherwise be answered the period's first page again and
// read the same rows forever without being told.
func grantLogNumber(w http.ResponseWriter, raw, name string, fallback int64) (int64, bool) {
	if raw == "" {
		return fallback, true
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		writeError(w, http.StatusBadRequest, "PAGE_INVALID", name+" is not a whole number of zero or more")
		return 0, false
	}
	return value, true
}
