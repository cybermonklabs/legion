package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/experimenttest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

type experimentStoreProxy struct {
	server *httptest.Server
	target string

	mu       sync.Mutex
	hold     *experimentHold
	refuse   func(statement string, params url.Values) bool
	sent     []experimentSent
	linger   time.Duration
	inFlight int
	most     int
}

type experimentSent struct {
	statement string
	params    url.Values
}

type experimentHold struct {
	want     int
	pages    map[string]bool
	change   func(context.Context) error
	err      error
	released chan struct{}
}

func newExperimentStoreProxy(t *testing.T, target string) *experimentStoreProxy {
	t.Helper()
	proxy := &experimentStoreProxy{target: strings.TrimRight(target, "/")}
	proxy.server = httptest.NewServer(http.HandlerFunc(proxy.serve))
	t.Cleanup(proxy.server.Close)
	return proxy
}

func (p *experimentStoreProxy) holdHours(want int, change func(context.Context) error) *experimentHold {
	hold := &experimentHold{want: want, pages: map[string]bool{}, change: change, released: make(chan struct{})}
	p.mu.Lock()
	p.hold = hold
	p.mu.Unlock()
	return hold
}

func (p *experimentStoreProxy) refuseWhere(refuse func(statement string, params url.Values) bool) {
	p.mu.Lock()
	p.refuse = refuse
	p.mu.Unlock()
}

func (p *experimentStoreProxy) lingerHours(linger time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.linger, p.most = linger, 0
}

func (p *experimentStoreProxy) mostAtOnce() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.most
}

func (p *experimentStoreProxy) statements() []experimentSent {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

func (p *experimentStoreProxy) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	statement, params := string(body), r.URL.Query()
	p.mu.Lock()
	p.sent = append(p.sent, experimentSent{statement: statement, params: params})
	refused := p.refuse != nil && p.refuse(statement, params)
	p.mu.Unlock()
	if refused {
		w.Header().Set("X-ClickHouse-Exception-Code", "307")
		http.Error(w, "Code: 307. DB::Exception: Limit for rows or bytes to read exceeded, max bytes: 190.73 MiB, "+
			"current bytes: 191.92 MiB. (TOO_MANY_BYTES)", http.StatusInternalServerError)
		return
	}
	p.mu.Lock()
	p.inFlight++
	p.most = max(p.most, p.inFlight)
	linger := p.linger
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.inFlight--
		p.mu.Unlock()
	}()
	if strings.Contains(statement, experimenttest.HoursView+"(") {
		page, named := params["param_first_id"]
		if !named {
			http.Error(w, "an hours statement naming no first_id parameter", http.StatusBadGateway)
			return
		}
		p.awaitHold(r.Context(), page[0])
		if linger > 0 {
			select {
			case <-time.After(linger):
			case <-r.Context().Done():
			}
		}
	}
	forward, err := http.NewRequestWithContext(r.Context(), r.Method, p.target+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	forward.Header = r.Header.Clone()
	answer, err := http.DefaultClient.Do(forward)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer answer.Body.Close()
	for name, values := range answer.Header {
		w.Header()[name] = values
	}
	w.WriteHeader(answer.StatusCode)
	_, _ = io.Copy(w, answer.Body)
}

func (p *experimentStoreProxy) awaitHold(ctx context.Context, page string) {
	p.mu.Lock()
	hold := p.hold
	if hold == nil || len(hold.pages) >= hold.want && !hold.pages[page] {
		p.mu.Unlock()
		return
	}
	first := !hold.pages[page]
	hold.pages[page] = true
	last := first && len(hold.pages) == hold.want
	p.mu.Unlock()
	if last {
		hold.err = hold.change(ctx)
		close(hold.released)
	}
	select {
	case <-hold.released:
	case <-ctx.Done():
	case <-time.After(time.Minute):
	}
}

func (hold *experimentHold) requireMade(t *testing.T, what string) {
	t.Helper()
	select {
	case <-hold.released:
	default:
		t.Fatalf("%s: UNKNOWN: %d of the %d held pages reached their hours read, so the change was never made between pages", what, len(hold.pages), hold.want)
	}
	if hold.err != nil {
		t.Fatalf("%s: the change between pages failed: %v", what, hold.err)
	}
}

// A read selects the label's issue keys and resolves the caller again before each page, so a key
// that leaves the caller's reach between two pages contributes no session and no hour to the later
// page. Dispatch's access is project-level, so the reach of a key changes in two ways, and the test
// makes each between the first pages and the last: the label is removed from one of the label's
// issues, the per-key half of the re-selection, and the limited member loses the project, the
// per-viewer half. The fixture fills more sessions than the bound pages can hold side by side
// (experimentPagesAtOnce pages of telemetry.ExperimentPageRank ids each, and one more), so the last
// page starts only after one of the first ends, and the proxy holds the first pages' hours reads
// until all have arrived, makes the change, and lets them go. The late issue's one session sorts
// last, into the last page alone, with work, tool time and a cost of its own beside the bulk
// sessions' small ones, so its hours show in the total's work, the role's tools and the cost, and
// so do the bulk issue's last session's. The control is the same read by the same member before
// each change, which carries that session and its hours.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestAnExperimentReadSelectsItsKeysAgainBeforeEachPage(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	seedMember(t, rig.database, rig.deps, experimentLimited, "restricted", "SBX")
	label := "experiment:pages"
	bulk := experimentIssue(t, rig.handler, "SBX", label)
	late := experimentIssue(t, rig.handler, "SBX", label)
	held := experimentPagesAtOnce
	const bulkWork, bulkUSD, lateWork, lateUSD = 10, 0.25, 7000, 5.0
	lateTools := experimentToolRead{Class: "bash", MS: 300, Starts: 2}
	fill := experimenttest.Fill{
		Count: held*telemetry.ExperimentPageRank + 1, Digits: 6, Prefix: "s",
		Tie: experimentTie(bulk, "h1", "", "implementer"),
		Hour: experimentHour("h1", "", 1, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: bulkWork}}, usd: new(bulkUSD), calls: 1,
		}),
	}
	experimenttest.WriteSessions(t, rig.events, fill)
	experimenttest.WriteTies(t, rig.events, experimentTie(late, "h1", "t-late", "reviewer"))
	experimenttest.WriteHours(t, rig.events, experimentHour("h1", "t-late", 2, experimentHourShape{
		states: []experimenttest.StateTime{{State: "model", MS: lateWork}},
		tools:  []experimenttest.ToolTime{{Class: lateTools.Class, MS: lateTools.MS, Starts: lateTools.Starts}}, usd: new(lateUSD), calls: 1,
	}))
	bounds := []string{""}
	for page := 1; page <= held; page++ {
		bounds = append(bounds, fill.ID(page*telemetry.ExperimentPageRank))
	}
	read := func(what string) experimentActivityRead {
		t.Helper()
		answer, _ := experimentRead(t, rig.handler, experimentLimited, "SBX", label, experimentDayWindow())
		requireConfigured(t, what, answer.Telemetry)
		if answer.Pages.Read != held+1 || !slices.Equal(answer.Pages.SessionIDs, bounds) {
			t.Fatalf("%s: read %d pages from %v, want %d from %v", what, answer.Pages.Read, answer.Pages.SessionIDs, held+1, bounds)
		}
		return answer
	}
	type carried struct {
		sessions, hours, calls int64
		reviewers              int
		work                   uint64
		usd                    string
		reviewerTools          []experimentToolRead
	}
	carriedBy := func(answer experimentActivityRead) carried {
		got := carried{sessions: experimentN(answer.Total.Sessions), hours: experimentN(answer.Total.Hours), calls: experimentN(answer.Cost.ModelCalls),
			usd: usdText(answer.Cost.USD), reviewerTools: []experimentToolRead{}}
		if answer.Total.Parts.Work != nil {
			got.work = *answer.Total.Parts.Work
		}
		for _, role := range answer.Roles {
			if role.Role == "reviewer" {
				got.reviewers, got.reviewerTools = role.Sessions, role.Tools
			}
		}
		return got
	}
	want := func(bulkSessions int, withLate bool) carried {
		expected := carried{sessions: int64(bulkSessions), hours: int64(bulkSessions), calls: int64(bulkSessions),
			work: uint64(bulkSessions) * bulkWork, reviewerTools: []experimentToolRead{}}
		usd := float64(bulkSessions) * bulkUSD
		if withLate {
			expected.sessions++
			expected.hours++
			expected.calls++
			expected.reviewers, expected.work, expected.reviewerTools = 1, expected.work+lateWork, []experimentToolRead{lateTools}
			usd += lateUSD
		}
		expected.usd = usdText(&usd)
		return expected
	}
	same := func(got, want carried) bool {
		return got.sessions == want.sessions && got.reviewers == want.reviewers && got.hours == want.hours && got.calls == want.calls &&
			got.work == want.work && got.usd == want.usd && slices.Equal(got.reviewerTools, want.reviewerTools)
	}

	if got, every := carriedBy(read("control before the label leaves")), want(fill.Count, true); !same(got, every) {
		t.Fatalf("control: the member's read carries %+v, want %+v: every session with the late issue's hours", got, every)
	}
	hold := rig.proxy.holdHours(held, func(ctx context.Context) error {
		_, err := rig.database.Pool.Exec(ctx, `update issues set labels = array_remove(labels, $2) where key = $1`, late, label)
		return err
	})
	unlabelled := read("the label leaves between pages")
	hold.requireMade(t, "the label leaves")
	if !slices.Equal(unlabelled.Issues.Keys, []string{bulk, late}) {
		t.Errorf("issues = %v, want both keys the read began with", unlabelled.Issues.Keys)
	}
	if got, bulkOnly := carriedBy(unlabelled), want(fill.Count, false); !same(got, bulkOnly) {
		t.Errorf("with the label removed between pages, the read carries %+v, want %+v: the bulk issue's every session and hour, "+
			"and no session, work, tool time or cost of the late issue's", got, bulkOnly)
	}

	seedExec(t, rig.database, "label the late issue again", `update issues set labels = array_append(labels, $2) where key = $1`, late, label)
	if got, every := carriedBy(read("control before the member loses the project")), want(fill.Count, true); !same(got, every) {
		t.Fatalf("control: the member's read carries %+v, want %+v: every session with the late issue's hours", got, every)
	}
	hold = rig.proxy.holdHours(held, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(ctx, tx, rig.deps.Events, "SBX", access.PrincipalPerson, experimentLimited,
				model.Actor{Kind: "user", ID: "alice"})
			return err
		})
	})
	revoked := read("the member loses the project between pages")
	hold.requireMade(t, "the member loses the project")
	if got, firstPages := carriedBy(revoked), want(held*telemetry.ExperimentPageRank, false); !same(got, firstPages) {
		t.Errorf("with the project gone between pages, the read carries %+v, want %+v: the first pages' sessions and hours alone", got, firstPages)
	}
}

//nolint:paralleltest // The event store fixture resets its database.
func TestTheExperimentCollectionUsesTheLabelsOfEachPage(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	seedMember(t, rig.database, rig.deps, experimentLimited, "restricted", "SBX")
	const alpha, beta = "experiment:alpha", "experiment:beta"
	bulk := experimentIssue(t, rig.handler, "SBX", alpha)
	shared := experimentIssue(t, rig.handler, "SBX", alpha, beta)
	count := experimentPagesAtOnce*telemetry.ExperimentPageRank - 1
	experimenttest.WriteSessions(t, rig.events, experimenttest.Fill{
		Count: count, Digits: 6, Prefix: "s", Tie: experimentTie(bulk, "h1", "", "worker"),
	})
	experimenttest.WriteTies(t, rig.events,
		experimentTie(shared, "h1", "a-early", "worker"),
		experimentTie(shared, "h1", "t-first", "worker"),
		experimentTie(shared, "h1", "t-second", "worker"),
	)

	check := func(what string, sessions [2]int64, alphaIssues int, finalPages ...string) {
		t.Helper()
		answer := experimentList(t, rig.handler, experimentLimited, "SBX", experimentDayWindow())
		requireConfigured(t, what, answer.Telemetry)
		if len(answer.Items) != 2 || answer.Items[0].Label != alpha || answer.Items[1].Label != beta {
			t.Fatalf("%s: got labels %s, want alpha and beta", what, experimentJSON(t, answer.Items))
		}
		if len(answer.Pages.SessionIDs) != experimentPagesAtOnce+len(finalPages) ||
			!slices.Equal(answer.Pages.SessionIDs[experimentPagesAtOnce:], finalPages) {
			t.Fatalf("%s: got page starts %v, want %d initial pages followed by %v",
				what, answer.Pages.SessionIDs, experimentPagesAtOnce, finalPages)
		}
		a, b := answer.Items[0], answer.Items[1]
		got := [2]int64{experimentN(a.Sessions), experimentN(b.Sessions)}
		t.Logf("%s: page starts %v, sessions %v, issues [%d %d]", what, answer.Pages.SessionIDs, got, a.Issues, b.Issues)
		if got != sessions || a.Issues != alphaIssues || b.Issues != 1 {
			t.Errorf("%s: sessions %v and issues [%d %d], want sessions %v and issues [%d 1]",
				what, got, a.Issues, b.Issues, sessions, alphaIssues)
		}
	}
	check("before relabelling", [2]int64{int64(count + 3), 3}, 2, "t-first")

	hold := rig.proxy.holdHours(experimentPagesAtOnce, func(ctx context.Context) error {
		tag, err := rig.database.Pool.Exec(ctx, `UPDATE issues SET labels = array_remove(labels, $2) WHERE key = $1`, shared, alpha)
		if err == nil && tag.RowsAffected() != 1 {
			return fmt.Errorf("relabelled %d issues, want one", tag.RowsAffected())
		}
		return err
	})
	rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
		return experimentHoursStatement(statement) && params.Get("param_first_id") == "t-first" && params.Get("param_end_id") == ""
	})
	check("relabelled before the final page splits", [2]int64{int64(count + 1), 3}, 2, "t-first", "t-second")
	hold.requireMade(t, "alpha removed while beta stays")

	rig.proxy.refuseWhere(nil)
	check("new request after relabelling", [2]int64{int64(count), 3}, 1, "t-first")
}

func experimentHoursStatement(statement string) bool {
	return strings.Contains(statement, experimenttest.HoursView+"(")
}

func experimentNamesKey(params url.Values, key string) bool {
	return strings.Contains(params.Get("param_issues"), "'"+key+"'")
}

// A page the store refuses past the reader's read limit (ClickHouse's code 307) splits at the
// session id at half its rank into two halves, each read again, and the answer equals one read of
// the page by Dispatch's own reader. The page is 1,024 sessions of eight hours, read by a login of
// the same role whose own read limit is three quarters of the bytes the whole page reads, so the
// store refuses the page and takes each half; the control is the read by the role's own login,
// made first, which reads the page in one. A page's halves are read one after the other, so a read
// holds no more statements at the store at once than the pages it reads side by side, however deep
// a page splits: the store's refusal of every hours read of more than 128 of the sessions splits the
// one page into eight, each held at the store a quarter of a second, and the read holds one
// statement there at a time. The control is two such reads made at once, which the store holds two
// statements of together, so the check can see statements at the store together. A page of one
// session the store still refuses is a failed read: telemetry.state failed beside the refusal, the
// issues and the merges still served, after a few statements and not a loop.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestAnExperimentPageTheStoreRefusesSplitsInTwo(t *testing.T) {
	rig := newExperimentRig(t, "SBX", "BLK")
	query := experimentDayWindow()
	query.Set("include", experimentIncludeSessions)
	numbers := func(answer experimentActivityRead) string {
		return experimentJSON(t, []any{answer.Total, answer.Roles, answer.Cost, answer.Others, answer.Sessions, answer.Delivered, answer.Notes})
	}
	bulk := "experiment:bulk"
	bulkKey := experimentIssue(t, rig.handler, "BLK", bulk)
	fill := experimenttest.Fill{Count: 1024, Digits: 4, Prefix: "b-", Hours: 8,
		Tie: experimentTie(bulkKey, "h7", "", "implementer"),
		Hour: experimentHour("h7", "", 1, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 600}}, tools: []experimenttest.ToolTime{{Class: "bash", MS: 200, Starts: 1}},
			usd: new(0.25), calls: 2,
		}),
	}
	experimenttest.WriteSessions(t, rig.events, fill)
	control, _ := experimentRead(t, rig.handler, "alice", "BLK", bulk, query)
	requireConfigured(t, "control", control.Telemetry)
	if experimentN(control.Total.Sessions) != int64(fill.Count) || experimentN(control.Total.Hours) != int64(fill.Count*fill.Hours) || control.Pages.Read != 1 {
		t.Fatalf("UNKNOWN: control reads %d sessions and %d hours over %d pages, want the fixture's %d and %d over one",
			experimentN(control.Total.Sessions), experimentN(control.Total.Hours), control.Pages.Read, fill.Count, fill.Count*fill.Hours)
	}
	bytes := experimenttest.LastReadBytes(t, rig.events, telemetrytest.DispatchReader, experimenttest.HoursView)
	limited := telemetry.NewReader(telemetry.Config{URL: rig.proxy.server.URL, Read: experimenttest.LimitedReader(t, rig.events, bytes*3/4)})
	within, _, _ := newTestServer(t, testServerOptions{store: rig.database, telemetry: limited})
	split, _ := experimentRead(t, within, "alice", "BLK", bulk, query)
	requireConfigured(t, "the read within three quarters of the page's bytes", split.Telemetry)
	if split.Pages.Read < 2 {
		t.Errorf("pages = %+v, want the page the store refused split, as a reader within %d of its %d bytes must", split.Pages, bytes*3/4, bytes)
	}
	if got, want := numbers(split), numbers(control); got != want {
		t.Errorf("the split read answers\n%s\nwant one read of the page by the role's own login\n%s", got, want)
	}

	const pieces = 8
	span := func(params url.Values) int {
		first, end := 0, fill.Count
		if id := params.Get("param_first_id"); id != "" {
			first, _ = strconv.Atoi(strings.TrimPrefix(id, fill.Prefix))
		}
		if id := params.Get("param_end_id"); id != "" {
			end, _ = strconv.Atoi(strings.TrimPrefix(id, fill.Prefix))
		}
		return end - first
	}
	rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
		return experimentHoursStatement(statement) && experimentNamesKey(params, bulkKey) && span(params) > fill.Count/pieces
	})
	rig.proxy.lingerHours(250 * time.Millisecond)
	target := experimentTarget("BLK", bulk, query)
	pair := []*http.Request{newDispatchRequest(t, http.MethodGet, target, nil, "alice"), newDispatchRequest(t, http.MethodGet, target, nil, "alice")}
	var together sync.WaitGroup
	for _, request := range pair {
		together.Go(func() { rig.handler.ServeHTTP(httptest.NewRecorder(), request) })
	}
	together.Wait()
	if most := rig.proxy.mostAtOnce(); most < 2 {
		t.Fatalf("UNKNOWN: control: two reads at once held at most %d statements at the store together, so the check below cannot see a read's halves there together", most)
	}
	rig.proxy.lingerHours(250 * time.Millisecond)
	fanned, _ := experimentRead(t, rig.handler, "alice", "BLK", bulk, query)
	most := rig.proxy.mostAtOnce()
	rig.proxy.lingerHours(0)
	requireConfigured(t, "the read split into eight", fanned.Telemetry)
	firstIDs := []string{""}
	for piece := 1; piece < pieces; piece++ {
		firstIDs = append(firstIDs, fill.ID(piece*fill.Count/pieces))
	}
	if !slices.Equal(fanned.Pages.SessionIDs, firstIDs) {
		t.Fatalf("UNKNOWN: the read split into pages from %v, want %v: the check of the statements at once needs the eight", fanned.Pages.SessionIDs, firstIDs)
	}
	if got, want := numbers(fanned), numbers(control); got != want {
		t.Errorf("the read split into eight answers\n%s\nwant one read of the page\n%s", got, want)
	}
	if most != 1 {
		t.Errorf("the read of one page split into eight held %d statements at the store at once, want 1: a page's halves are read one after the other", most)
	}

	label, keys := storeSplitFixture(t, rig)

	rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
		return experimentHoursStatement(statement) && experimentNamesKey(params, keys[0])
	})
	before := len(rig.proxy.statements())
	failed, _ := experimentRead(t, rig.handler, "alice", "SBX", label, query)
	sent := len(rig.proxy.statements()) - before
	if failed.Telemetry.State != telemetryFailed || failed.Telemetry.Note == nil || !strings.Contains(*failed.Telemetry.Note, "one session") {
		t.Errorf("a read whose every hours read the store refuses answers telemetry %s, want %s beside the refusal of a page of one session",
			experimentJSON(t, failed.Telemetry), telemetryFailed)
	}
	if !slices.Equal(failed.Issues.Keys, keys) || failed.Delivered.Merges == nil || *failed.Delivered.Merges != 2 || failed.Cost.USD != nil || failed.Total.Parts.Work != nil {
		t.Errorf("the failed read answers issues %v, delivered %s, cost %s and work %v; want the issues and the merge served and the store's numbers null",
			failed.Issues.Keys, experimentJSON(t, failed.Delivered), usdText(failed.Cost.USD), failed.Total.Parts.Work)
	}
	if sent == 0 || sent > 16 {
		t.Errorf("the failed read sent %d statements, want the bounds and at most three for each of the five pages a split of three sessions reads", sent)
	}
}

// Every statement the two routes send the store is one of a few constant texts, with each value of
// the request bound as a parameter (ClickHouse's {name:Type}, sent as param_<name>): reads that
// differ in every value (two labels and their sessions, two windows and the hour before one of
// them, a page the store refuses and splits, and the collection) send six distinct texts, one for
// each kind of read (the merge facts and the grade reads among them), none of which holds a value any read bound
// or asks for a plan. The control is
// that the reads bound the values the check looks for, the label's issue keys, the window and the
// split's first id among them, so a text that held one would be found.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestEveryExperimentReadIsAFixedStatementWithBoundValues(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	storeUnknownsFixture(t, rig)
	label, keys := storeSplitFixture(t, rig)
	var refused atomic.Int32
	rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
		return experimentHoursStatement(statement) && experimentNamesKey(params, keys[0]) && refused.Add(1) == 1
	})
	query := experimentDayWindow()
	query.Set("include", experimentIncludeSessions)
	experimentRead(t, rig.handler, "alice", "SBX", label, query)
	experimentRead(t, rig.handler, "alice", "SBX", "experiment:unknowns", experimentWindow(experimentDay.Add(2*time.Hour), experimentDay.Add(30*time.Hour)))
	experimentList(t, rig.handler, "alice", "SBX", experimentWindow(experimentDay.Add(-time.Hour), experimentDay.Add(5*24*time.Hour)))
	if refused.Load() == 0 {
		t.Fatal("UNKNOWN: the proxy refused no read, so no page split and the midpoint's read went unchecked")
	}
	sent := rig.proxy.statements()
	texts := map[string]int{}
	bound := map[string]bool{label: true, "experiment:unknowns": true}
	for _, one := range sent {
		texts[one.statement]++
		named := 0
		for name, values := range one.params {
			if !strings.HasPrefix(name, "param_") {
				continue
			}
			named++
			value := strings.TrimSuffix(strings.TrimPrefix(values[0], "["), "]")
			for item := range strings.SplitSeq(value, ",") {
				if item = strings.Trim(item, "'"); item != "" {
					bound[item] = true
				}
			}
		}
		if named == 0 {
			t.Errorf("a statement binds no parameter: %s", one.statement)
		}
	}
	for _, want := range []string{keys[0], keys[2], "2026-12-26 00:00:00.000", "2026-12-26 01:00:00.000", "2026-12-25 23:00:00.000", "i1"} {
		if !bound[want] {
			t.Fatalf("control: no read bound %q, so the check below cannot find it in a statement's text; bound %v", want, slices.Sorted(maps.Keys(bound)))
		}
	}
	if len(texts) != 6 {
		t.Errorf("%d statements sent %d distinct texts, want 6, one for each kind of read (the bounds, the midpoint, the ties, the sums, "+
			"the merge facts and the grades): %q",
			len(sent), len(texts), slices.Sorted(maps.Keys(texts)))
	}
	for text := range texts {
		if strings.Contains(strings.ToUpper(text), "EXPLAIN") {
			t.Errorf("a statement asks for a plan: %s", text)
		}
		for value := range bound {
			if strings.Contains(text, value) {
				t.Errorf("a statement's text holds the bound value %q: %s", value, text)
			}
		}
	}
}

const experimentTimesEnv = "DISPATCH_EXPERIMENT_TIMES"

// The item route's time over a day and over a week, on two fixtures. The realistic one is a week of
// 36,001 sessions, 5,143 a day, each with one tie and one hour, which a day's window reads as one
// page and a week's as four. The worst case is one page of telemetry.ExperimentPageRank sessions,
// each tied for the whole week with a row for every one of its 168 hours; it is written after the
// realistic windows are timed, so their reads do not pass over its two million rows. It reports
// the median of three warm reads of each window, with at most experimentPagesAtOnce store reads
// at once, and the pages each read took, more than the bounds where the store refused a page past
// the read limit and the page split; it checks only that each read enumerated the sessions it
// should, and fails loudly where it read none. It is a measurement of more than two million rows,
// so it runs where experimentTimesEnv is 1 alone.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestTheExperimentRouteTimesADayAndAWeek(t *testing.T) {
	if os.Getenv(experimentTimesEnv) != "1" {
		t.Skipf("set %s=1 to time the experiment route on its fixtures, a minute of wall clock over two million rows", experimentTimesEnv)
	}
	rig := newExperimentRig(t, "SBX", "WST")
	const days, perDay = 7, 5143
	weekStart := experimentDay.Add(-(days - 1) * 24 * time.Hour)
	weekEnd := weekStart.Add(days * 24 * time.Hour)
	week := experimenttest.Hour{
		OpenMS:    3_600_000,
		States:    []experimenttest.StateTime{{State: "model", MS: 1_200_000}, {State: "tool_work", MS: 900_000}, {State: "message_wait", MS: 600_000}},
		Tools:     []experimenttest.ToolTime{{Class: "bash", MS: 700_000, Starts: 12}, {Class: "edit", MS: 200_000, Starts: 4}},
		PricedUSD: new(0.75), ModelCalls: 40, SessionBatch: 1, SetVersion: 1, ToolVersion: 1, UsageBatch: 1,
	}
	type window struct {
		fixture, project, label, name string
		from, to                      time.Time
		sessions, hours               int64
		read                          int
	}
	measure := func(window window) {
		t.Run(window.fixture+" "+window.name, func(t *testing.T) {
			target := experimentTarget(window.project, window.label, experimentWindow(window.from, window.to))
			var times []time.Duration
			pages := 0
			for run := range 4 {
				started := time.Now()
				response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
				took := time.Since(started)
				wantStatus(t, window.name, response, http.StatusOK)
				answer := decodeBody[experimentActivityRead](t, response)
				requireConfigured(t, window.name, answer.Telemetry)
				if experimentN(answer.Total.Sessions) != window.sessions || experimentN(answer.Total.Hours) != window.hours || answer.Pages.Read < window.read {
					t.Fatalf("read %d sessions and %d hours over %d pages, want %d and %d over %d or more", experimentN(answer.Total.Sessions), experimentN(answer.Total.Hours),
						answer.Pages.Read, window.sessions, window.hours, window.read)
				}
				pages = answer.Pages.Read
				if run > 0 {
					times = append(times, took)
				}
			}
			sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
			t.Logf("%s, %s: %d sessions, %d hours, over %d bound pages read as %d, %d store reads at once: median %s of %v", window.fixture, window.name,
				window.sessions, window.hours, window.read, pages, experimentPagesAtOnce, times[len(times)/2].Round(time.Millisecond), times)
		})
	}
	realistic := experimentIssue(t, rig.handler, "SBX", "experiment:realistic")
	for day := range days {
		start := weekStart.Add(time.Duration(day)*24*time.Hour + time.Hour)
		ended := start.Add(2 * time.Hour)
		hour := week
		hour.Host, hour.HourUTC, hour.PublishedAt = fmt.Sprintf("h%d", day%3), start, ended
		experimenttest.WriteSessions(t, rig.events, experimenttest.Fill{
			Count: perDay, Digits: 5, Prefix: fmt.Sprintf("d%d-", day),
			Tie: experimenttest.Tie{
				IssueKey: realistic, Host: hour.Host, WorkerRole: []string{"architect", "implementer", "reviewer"}[day%3],
				FoundBy: "cwd", StartedAt: start, EndedAt: &ended, Version: 1,
				Periods: []experimenttest.Period{{FromMS: start.UnixMilli(), ToMS: ended.UnixMilli()}},
			},
			Hour: hour,
		})
	}
	measure(window{"realistic", "SBX", "experiment:realistic", "24 hours", experimentDay, experimentDay.Add(24 * time.Hour), perDay, perDay, 1})
	measure(window{"realistic", "SBX", "experiment:realistic", "7 days", weekStart, weekEnd, days * perDay, days * perDay, 4})
	worst := experimentIssue(t, rig.handler, "WST", "experiment:worst")
	hour := week
	hour.Host, hour.HourUTC, hour.PublishedAt = "hw", weekStart, weekEnd
	experimenttest.WriteSessions(t, rig.events, experimenttest.Fill{
		Count: telemetry.ExperimentPageRank, Digits: 5, Prefix: "w-", Hours: days * 24,
		Tie: experimenttest.Tie{
			IssueKey: worst, Host: "hw", WorkerRole: "implementer", FoundBy: "cwd", StartedAt: weekStart, EndedAt: &weekEnd, Version: 1,
			Periods: []experimenttest.Period{{FromMS: weekStart.UnixMilli(), ToMS: weekEnd.UnixMilli()}},
		},
		Hour: hour,
	})
	measure(window{"worst case", "WST", "experiment:worst", "24 hours", experimentDay, experimentDay.Add(24 * time.Hour),
		telemetry.ExperimentPageRank, telemetry.ExperimentPageRank * 24, 1})
	measure(window{"worst case", "WST", "experiment:worst", "7 days", weekStart, weekEnd,
		telemetry.ExperimentPageRank, telemetry.ExperimentPageRank * days * 24, 1})
}
