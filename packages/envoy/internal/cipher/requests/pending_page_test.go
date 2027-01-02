package requests

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pendingPage is one page of login's list.
func pendingPage(t *testing.T, m *Machine, login string, states PendingStates, page PendingPage) ([]PendingSummary, *PendingCursor) {
	t.Helper()
	rows, next, err := m.PendingPageForApprover(context.Background(), login, states, page)
	if err != nil {
		t.Fatalf("PendingPageForApprover(%s, %+v, %+v): %v", login, states, page, err)
	}
	if len(rows) > page.Limit {
		t.Fatalf("a page of %d holds %d rows", page.Limit, len(rows))
	}
	if len(rows) == 0 && next != nil {
		t.Fatalf("PendingPageForApprover(%s, %+v, %+v) holds no row and names a next page", login, states, page)
	}
	if next != nil {
		if end := rows[len(rows)-1]; next.RecordID != end.RecordID || !next.RequestedAt.Equal(end.RequestedAt) {
			t.Errorf("PendingPageForApprover(%s, %+v, %+v) names %+v to go on from, want the last row that it shows, %s", login, states, page, *next, end.RecordID)
		}
	}
	return rows, next
}

// walkPending is page and every page of login's list behind it, one after another.
func walkPending(t *testing.T, m *Machine, login string, states PendingStates, page PendingPage) []string {
	t.Helper()
	var all []string
	for range 100 {
		rows, next := pendingPage(t, m, login, states, page)
		all = append(all, listings(rows)...)
		if next == nil {
			return all
		}
		page.After = next
	}
	t.Fatalf("the pages of %d never end", page.Limit)
	return nil
}

// inOneOrder is login's whole list by creation time and then id, as its pages hold it.
func inOneOrder(t *testing.T, m *Machine, login string, states PendingStates, oldestFirst bool) []string {
	t.Helper()
	rows, err := m.PendingForApprover(context.Background(), login, states)
	if err != nil {
		t.Fatalf("PendingForApprover(%s, %+v): %v", login, states, err)
	}
	slices.SortFunc(rows, func(a, b PendingSummary) int {
		return cmp.Or(b.RequestedAt.Compare(a.RequestedAt), strings.Compare(b.RecordID, a.RecordID))
	})
	if oldestFirst {
		slices.Reverse(rows)
	}
	return listings(rows)
}

// lateSecretRequest is newSecretRequest with a deadline that has passed on its record as on its
// request, where pastDeadline moves the request's alone.
func lateSecretRequest(t *testing.T, m *Machine, box string) Request {
	t.Helper()
	ttl := m.PendingTTL
	m.PendingTTL = -time.Hour
	defer func() { m.PendingTTL = ttl }()
	return newSecretRequest(t, m, box)
}

func TestThePagesOfAPendingListHoldEachRecordOnceInOneOrder(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	for i := range 3 {
		newSecretRequest(t, m, fmt.Sprintf("waiting-%d", i))
		lateSecretRequest(t, m, fmt.Sprintf("late-%d", i))
		insertMachineLogin(t, m, fixtureOperator, fmt.Sprintf("laptop-%d", i), fmt.Sprintf("AAAA-000%d", i), time.Now().Add(time.Hour))
		insertLoginRecord(t, m, record.AnyoneApprover, fixtureOperator, record.AuthorizationDetail{Type: record.KindLauncherCredential, Identifier: "fleet"},
			fmt.Sprintf("DDDD-000%d", i), time.Now().Add(time.Hour))
	}
	insertMachineLogin(t, m, "someone.else@example.com", "theirs", "BBBB-0000", time.Now().Add(time.Hour))
	dismissed := lateSecretRequest(t, m, "dismissed")
	if _, err := m.Dismiss(t.Context(), *dismissed.RecordID, fixtureOperator); err != nil {
		t.Fatal(err)
	}
	if slices.Equal(inOneOrder(t, m, fixtureOperator, bothStates, false), listedStates(t, m, fixtureOperator, bothStates)) {
		t.Fatal("the pending records are all newer than the expired ones, so two groups read as one order")
	}
	for _, states := range []PendingStates{bothStates, {Pending: true}, {Expired: true}} {
		for _, oldestFirst := range []bool{false, true} {
			want := inOneOrder(t, m, fixtureOperator, states, oldestFirst)
			if len(want) < 3 {
				t.Fatalf("%+v lists %v", states, want)
			}
			for _, limit := range []int{1, 2, 4, len(want), len(want) + 1} {
				page := PendingPage{Limit: limit, OldestFirst: oldestFirst}
				if got := walkPending(t, m, fixtureOperator, states, page); !slices.Equal(got, want) {
					t.Errorf("%+v, pages of %+v: %v, want %v", states, page, got, want)
				}
			}
		}
	}
}

func TestRecordsMadeInOneInstantAreEachOnOnePage(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	for i := range 5 {
		insertMachineLogin(t, m, fixtureOperator, fmt.Sprintf("laptop-%d", i), fmt.Sprintf("AAAA-000%d", i), time.Now().Add(time.Hour))
	}
	ctx := t.Context()
	tx, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		"alter table credential_requests disable trigger credential_requests_no_update",
		"update credential_requests set created_at = date_trunc('second', now())",
		"alter table credential_requests enable trigger credential_requests_no_update",
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, oldestFirst := range []bool{false, true} {
		want := inOneOrder(t, m, fixtureOperator, bothStates, oldestFirst)
		if got := walkPending(t, m, fixtureOperator, bothStates, PendingPage{Limit: 2, OldestFirst: oldestFirst}); len(want) != 5 || !slices.Equal(got, want) {
			t.Errorf("oldest first %v: the pages hold %v, want %v", oldestFirst, got, want)
		}
	}
}

func TestARecordThatChangesBetweenTwoPagesIsListedAtMostOnce(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	var made []Request
	for i := range 6 {
		made = append(made, newSecretRequest(t, m, fmt.Sprintf("box-%d", i)))
	}
	// Newest first: the first page holds 5 and 4.
	first, next := pendingPage(t, m, fixtureOperator, bothStates, PendingPage{Limit: 2})
	if next == nil {
		t.Fatal("the first page of three names no next one")
	}
	expireNow := func(r Request) {
		if _, err := m.Store.Pool.Exec(t.Context(), `update requests set pending_expires_at = now() where id = $1`, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	expireNow(made[5])
	expireNow(made[2])
	newSecretRequest(t, m, "box-later")
	want := []string{
		listing(*made[5].RecordID, "pending"), listing(*made[4].RecordID, "pending"),
		listing(*made[3].RecordID, "pending"), listing(*made[2].RecordID, "expired"),
		listing(*made[1].RecordID, "pending"), listing(*made[0].RecordID, "pending"),
	}
	if got := append(listings(first), walkPending(t, m, fixtureOperator, bothStates, PendingPage{Limit: 2, After: next})...); !slices.Equal(got, want) {
		t.Errorf("the pages hold %v, want %v", got, want)
	}
}

func TestAPageReadsOnOverHiddenRecords(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	for i := range 3 {
		newSecretRequest(t, m, fmt.Sprintf("older-%d", i))
	}
	here := m.Audience
	m.Audience = "https://another-broker.example"
	for i := range readOnRecords + 1 {
		insertMachineLogin(t, m, fixtureOperator, "laptop", fmt.Sprintf("CCCC-%04d", i), time.Now().Add(time.Hour))
	}
	m.Audience = here
	for i := range 3 {
		theirs, key := newEnrollment(t, m.Store, "session", fmt.Sprintf("theirs-%d", i), new("someone.else@example.com"), nil)
		askShared(t, m, theirs, key)
	}
	for i := range 3 {
		newSecretRequest(t, m, fmt.Sprintf("newer-%d", i))
	}
	for _, oldestFirst := range []bool{false, true} {
		want := inOneOrder(t, m, fixtureOperator, bothStates, oldestFirst)
		if len(want) != 6 {
			t.Fatalf("the list shows %v, want the 6 records that are %s's", want, fixtureOperator)
		}
		for _, limit := range []int{1, 2, 3, 6} {
			page := PendingPage{Limit: limit, OldestFirst: oldestFirst}
			if got := walkPending(t, m, fixtureOperator, bothStates, page); !slices.Equal(got, want) {
				t.Errorf("pages of %+v hold %v, want %v", page, got, want)
			}
		}
	}
	const nobodys = "nobody@example.com"
	if rows, next := pendingPage(t, m, nobodys, bothStates, PendingPage{Limit: 2}); len(rows) != 0 || next != nil {
		t.Errorf("a list of hidden records answers %v and a next page %v, want neither", listings(rows), next)
	}
}

func TestAPageThatReadsOnWaitsForDispatchOnOneClock(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	own := insertMachineLogin(t, m, outsider, "laptop", "AAAA-0000", time.Now().Add(time.Hour))
	stall, _, _ := stalledRowsFirst(t, m, pendingList, 3)
	fake := clocktest.New(time.Now())
	m.Clock = fake
	ctx := t.Context()
	answered := onItsOwn(func() ([]PendingSummary, error) {
		rows, _, err := m.PendingPageForApprover(ctx, outsider, bothStates, PendingPage{Limit: 1})
		return rows, err
	})
	testwait.Receive(t, "the first record's question about SLOW to reach Dispatch", stall.arrived)
	fake.Advance(listOwnRowsBound)
	select {
	case <-stall.arrived:
		t.Fatal("the page asks about SLOW again and waits once more, though its clock has run out")
	case got := <-answered:
		if want := []string{listing(own, "pending")}; got.err != nil || !slices.Equal(listings(got.value), want) {
			t.Errorf("the page holds %v, %v; want %v, which asks Dispatch nothing", listings(got.value), got.err, want)
		}
	}
}

// silentAboutProjects is the way to a Dispatch that answers no question about a project: each ends with its own
// time. It answers a person's kind, since a list leaves off every row it cannot ask the reader's kind for.
type silentAboutProjects struct{ asked chan struct{} }

func (s silentAboutProjects) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasPrefix(r.URL.Path, "/api/internal/projects/") {
		return http.DefaultTransport.RoundTrip(r)
	}
	select {
	case s.asked <- struct{}{}:
	default:
	}
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestAPageHasTimeForAKeptAnswerOnceItsTimeForDispatchIsOver(t *testing.T) {
	t.Parallel()
	m, _, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	ids := pendingList.seedRows(t, m, []string{teamProject + "-1: rotate the deploy key"})
	m.Projects = newKeptProcess(dispatch, m.Store).client
	if listed := pendingList.listed(t, m); !slices.Equal(listed, ids) {
		t.Fatalf("while Dispatch answers the list holds %v, want %v", listed, ids)
	}
	awaitKept(t, m)
	silent := silentAboutProjects{asked: make(chan struct{}, 1)}
	m.Projects = newKeptProcessOver(&http.Client{Transport: silent}, dispatch, m.Store).client
	fake := clocktest.New(time.Now())
	m.Clock = fake
	ctx := t.Context()
	answered := onItsOwn(func() ([]PendingSummary, error) {
		rows, _, err := m.PendingPageForApprover(ctx, outsider, bothStates, PendingPage{Limit: 1})
		return rows, err
	})
	testwait.Receive(t, "the page's question to reach Dispatch", silent.asked)
	fake.Advance(listOwnRowsBound)
	got := testwait.Receive(t, "the page", answered)
	if want := []string{listing(ids[0], "pending")}; got.err != nil || !slices.Equal(listings(got.value), want) {
		t.Errorf("the page holds %v, %v; want %v by the kept answer that its project is public", listings(got.value), got.err, want)
	}
}

func TestAPageOfAThousandWaitingRecordsCostsWhatOneOfTwentyDoes(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	ctx := t.Context()
	const few, many = "few@example.com", "many@example.com"
	for login, waiting := range map[string]int{few: 20, many: 1000} {
		for i := range waiting {
			insertMachineLogin(t, m, login, "laptop", fmt.Sprintf("%s-%d", login[:4], i), time.Now().Add(time.Hour))
		}
	}
	if _, err := m.Store.Pool.Exec(ctx, "analyze credential_requests"); err != nil {
		t.Fatal(err)
	}
	for oldestFirst, query := range map[bool]string{false: newestPendingPageQuery, true: oldestPendingPageQuery} {
		want := inOneOrder(t, m, many, bothStates, oldestFirst)
		if got := walkPending(t, m, many, bothStates, PendingPage{Limit: 50, OldestFirst: oldestFirst}); len(want) != 1000 || !slices.Equal(got, want) {
			t.Errorf("oldest first %v: the pages of 50 hold %d records and not the list's %d in its order", oldestFirst, len(got), len(want))
		}
		if stored, anew := plansOf(t, m, query); stored < 20 || anew != 0 {
			t.Errorf("oldest first %v: PostgreSQL read %d pages by the stored plan and planned %d anew, want at least 20 and 0", oldestFirst, stored, anew)
		}
		recordsRead := func(login string) float64 {
			read := 0.0
			plan := explaintest.AnalyzedPlanUnder(t, ctx, m.Store.Pool, query, nil, []string{login}, true, true, 10, nil, nil)
			for _, scan := range explaintest.ScanReads(t, plan) {
				if scan.Relation == "credential_requests" {
					read += scan.RowsRead
				}
			}
			return read
		}
		if ofFew, ofMany := recordsRead(few), recordsRead(many); ofFew == 0 || ofMany != ofFew {
			t.Errorf("oldest first %v: a page of 10 reads %.0f records where 20 wait and %.0f where 1,000 do, want the same", oldestFirst, ofFew, ofMany)
		}
	}
}

// plansOf is how often the pool's connections ran query by its stored plan, and how often by a new one.
func plansOf(t *testing.T, m *Machine, query string) (stored, anew int) {
	t.Helper()
	for _, conn := range m.Store.Pool.AcquireAllIdle(t.Context()) {
		var generic, custom int
		err := conn.QueryRow(t.Context(), `select coalesce(sum(generic_plans), 0), coalesce(sum(custom_plans), 0) from pg_prepared_statements where statement = $1`, query).Scan(&generic, &custom)
		conn.Release()
		if err != nil {
			t.Fatal(err)
		}
		stored, anew = stored+generic, anew+custom
	}
	return stored, anew
}

func TestAPageOfOneStateReadsNoEventOfARecordItsDeadlineRulesOut(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	for i := range 20 {
		insertMachineLogin(t, m, fixtureOperator, "waiting", fmt.Sprintf("AAAA-%04d", i), time.Now().Add(time.Hour))
		insertMachineLogin(t, m, fixtureOperator, "late", fmt.Sprintf("BBBB-%04d", i), time.Now().Add(-time.Hour))
	}
	for _, states := range []PendingStates{{Pending: true}, {Expired: true}} {
		plan := explaintest.AnalyzedPlanUnder(t, t.Context(), m.Store.Pool, newestPendingPageQuery, nil,
			[]string{fixtureOperator}, states.Pending, states.Expired, 10, nil, nil)
		recordsJudged := 0.0
		for _, scan := range explaintest.ScanReads(t, plan) {
			if scan.Relation == "credential_request_events" {
				recordsJudged += scan.Node.Loops
			}
		}
		if recordsJudged != 11 {
			t.Errorf("a page of 10 of %+v reads the events of %.0f records, want the page's own and the one behind it", states, recordsJudged)
		}
	}
}
