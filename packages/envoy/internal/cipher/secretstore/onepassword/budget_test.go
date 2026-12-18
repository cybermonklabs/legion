package onepassword_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The lines the budget writes.
const (
	heldLine    = "onepassword requests held"
	resumedLine = "onepassword requests resumed"
)

// budgetRig is a vault every replica of a deployment reads, one Postgres count they share, and
// one fake clock, at a daily budget of limit.
type budgetRig struct {
	clock *clocktest.Fake
	fake  *onepasswordtest.Fake
	// db is the broker's database as cipherd hands it to a store, and pool the test's own reads
	// of the count beside it.
	db   secretstore.Database
	pool *pgxpool.Pool
	// st is the broker's store on that database, whose policy head every replica's policy binds
	// to (policy.Loader.Revisions).
	st    *store.Store
	log   *logtest.Buffer
	limit int
	// titles and ids are the vault's items under testPrefix, in one order.
	titles, ids []string
}

// measuredList and measuredGet are the requests one List and one Get spent of the account's daily
// limit, measured against the test vault with `op service-account ratelimit` before and after
// each call (budget.go). The fake spends these, written here rather than taken from budget.go's
// ListRequests and GetRequests, so a cost there that drifts from what 1Password spends makes the
// count differ from the fake's requests, which TestOneDayStaysInTheBudget checks.
const measuredList, measuredGet = 1, 1

// newBudgetRig holds ten owned items under testPrefix and one outside it, each call of the fake
// spending what was measured (measuredList, measuredGet).
func newBudgetRig(t *testing.T, limit int) *budgetRig {
	t.Helper()
	at := clocktest.New(time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC))
	st := storetest.Open(t)
	r := &budgetRig{
		clock: at,
		fake: &onepasswordtest.Fake{Now: at.Now, Cost: map[string]int{
			onepasswordtest.CallList: measuredList, onepasswordtest.CallGet: measuredGet,
		}},
		db: st.SecretStoreDatabase(), pool: st.Pool, st: st, log: &logtest.Buffer{}, limit: limit,
	}
	for _, slug := range []string{"a-key", "b-key", "c-key", "d-key", "e-key", "f-key", "g-key", "h-key", "i-key", "j-key"} {
		item := r.fake.Hold(onepassword.Item{Title: testPrefix + slug, Credential: slug + "-value", Cipher: owned()})
		r.titles, r.ids = append(r.titles, item.Title), append(r.ids, item.ID)
	}
	r.fake.Hold(onepassword.Item{Title: "someone-elses-login", Credential: "v"})
	return r
}

// replica is one broker replica's store: its own kept items, the rig's budget, vault and clock.
func (r *budgetRig) replica() *onepassword.Store {
	budget := onepassword.NewBudget(r.db, r.limit, r.clock.Now, slog.New(slog.NewTextHandler(r.log, nil)))
	return onepassword.New(r.fake, testVault, budget, r.clock.Now)
}

// count is the requests the shared count holds.
func (r *budgetRig) count(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(context.Background(), `select coalesce(sum(requests), 0)::bigint from onepassword_requests`).Scan(&n); err != nil {
		t.Fatalf("read the count: %v", err)
	}
	return n
}

// setCount makes the shared count n, all of it in the clock's hour.
func (r *budgetRig) setCount(t *testing.T, n int) {
	t.Helper()
	ctx := context.Background()
	if _, err := r.pool.Exec(ctx, `delete from onepassword_requests`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `insert into onepassword_requests (hour, requests) values ($1, $2)`, r.clock.Now().Truncate(time.Hour), n); err != nil {
		t.Fatal(err)
	}
}

// archive moves the item of id to the vault's Archive, as a person revoking it in the 1Password app
// does, through the fake's own Archive: the item stays, archived, its Version and UpdatedAt as they
// were, and the store's budget spends nothing for it.
func (r *budgetRig) archive(t *testing.T, id string) {
	t.Helper()
	if err := r.fake.Archive(context.Background(), id); err != nil {
		t.Fatalf("archive %s: %v", id, err)
	}
}

// dayStep is one call of runDay: what it was, and how it went. spent is the requests of 1Password
// the call made, which runDay counts for a session's ask alone.
type dayStep struct {
	what     string
	listings []secretstore.Listing
	value    string
	want     string
	err      error
	spent    int
}

// The names sessions ask for all day without being served (runDay's enrollments): one no item
// holds, one an item holds with no value yet, and one an item takes at noon (noonAt).
const (
	absentTitle  = testPrefix + "absent-key"
	pendingTitle = testPrefix + "pending-key"
	noonTitle    = testPrefix + "noon-key"
)

// noonAt is when in runDay's day an item takes noonTitle, off the 30-second steps of the day's
// other events: 12:00:10.
const noonAt = 12*60*60 + 10

// runDay runs one day from the rig's clock, in 10-second steps, on two replicas: each reloads (a
// List under testPrefix) every 5 minutes, the two 150 s apart, 288 times each; an item changes
// every 2 hours, 12 times; every hour each replica rereads a name (a Describe), as every replica
// does for one accepted reread, 24 rereads; and every 30 minutes one of them reads a value, 48
// reads. With enrollments above zero, the vault also holds pendingTitle with no value, an item
// takes noonTitle at noonAt, and each of enrollments sessions asks every 10 seconds, all day,
// for absentTitle, pendingTitle and noonTitle, enrollment e on replica e%2 once that replica has
// made its first load, as a broker serves no session before it: each ask is the miss path's
// reread, a Describe with FromLastList (policy.Current.RefreshUnserved), and its step counts
// the requests it made. check sees each call.
func (r *budgetRig) runDay(t *testing.T, replicas [2]*onepassword.Store, enrollments int, check func(dayStep)) {
	t.Helper()
	ctx := context.Background()
	sources := map[string]string{}
	var loaded [2]bool
	if enrollments > 0 {
		r.fake.Hold(onepassword.Item{Title: pendingTitle, Cipher: owned()})
	}
	for at := 0; at < 24*60*60; at += 10 {
		switch {
		case at%30 != 0:
		case at%300 == 0 || at%300 == 150:
			listings, err := replicas[at%300/150].List(ctx, testPrefix, secretstore.ReadOptions{})
			for _, ls := range listings {
				sources[ls.ID] = ls.Source
			}
			loaded[at%300/150] = true
			check(dayStep{what: "list", listings: listings, err: err})
		case (at-1020)%7200 == 0:
			i := (at - 1020) / 7200 % len(r.ids)
			r.fake.Hold(onepassword.Item{ID: r.ids[i], Title: r.titles[i], Credential: r.titles[i] + "-changed-at-" + r.clock.Now().Format(time.Kitchen), Cipher: owned()})
		case (at-2010)%3600 == 0:
			title := r.titles[(at-2010)/3600%len(r.titles)]
			for _, replica := range replicas {
				ls, err := replica.Describe(ctx, title, secretstore.ReadOptions{})
				check(dayStep{what: "describe " + title, listings: []secretstore.Listing{ls}, err: err})
			}
		case (at-420)%1800 == 0:
			k := (at - 420) / 1800
			i := k % len(r.ids)
			item, _ := r.fake.Item(r.ids[i])
			value, err := replicas[k%2].Read(ctx, sources[r.titles[i]], secretstore.ReadOptions{})
			check(dayStep{what: "read " + r.titles[i], value: value.Text, want: item.Credential, err: err})
		}
		if enrollments > 0 && at == noonAt {
			r.fake.Hold(onepassword.Item{Title: noonTitle, Credential: "noon-value", Cipher: owned()})
		}
		for e := range enrollments {
			if !loaded[e%2] {
				continue
			}
			for _, title := range []string{absentTitle, pendingTitle, noonTitle} {
				before := r.fake.Requests()
				ls, err := replicas[e%2].Describe(ctx, title, secretstore.ReadOptions{FromLastList: true})
				check(dayStep{what: "ask " + title, listings: []secretstore.Listing{ls}, err: err, spent: r.fake.Requests() - before})
			}
		}
		r.clock.Advance(10 * time.Second)
	}
}

// TestOneDayStaysInTheBudget: two replicas over one vault and one count, at a budget of 900, run
// a day of reloads every 5 minutes each, with item changes, rereads and value reads, and with
// sessions of no enrollment, of 1 and of 20 asking every 10 seconds, all day, for names the
// broker does not serve (runDay): every call answers, every value read answers the item's
// current credential, no call holds (the test fails at the first that does), the day ends with
// the count under 900, and the count is every request the replicas made of 1Password. Each ask
// answers absentTitle as absent and pendingTitle with no value, makes no request, and from
// ReadLag after noonAt on answers noonTitle with its value: the miss path spends nothing past the
// reloads, however many enrollments ask, and a name created mid-day is served within the
// store's read lag.
func TestOneDayStaysInTheBudget(t *testing.T) {
	for _, enrollments := range []int{0, 1, 20} {
		t.Run(fmt.Sprintf("%d enrollments asking", enrollments), func(t *testing.T) {
			r := newBudgetRig(t, 900)
			start, asks, askSpent := r.clock.Now(), 0, 0
			served := start.Add(noonAt*time.Second + onepassword.ReadLag)
			r.runDay(t, [2]*onepassword.Store{r.replica(), r.replica()}, enrollments, func(step dayStep) {
				if held := r.log.Lines(heldLine); held != "" {
					t.Fatalf("%s held, with the count at %d: %s", step.what, r.count(t), held)
				}
				title, ask := strings.CutPrefix(step.what, "ask ")
				if !ask {
					if step.err != nil {
						t.Fatalf("%s: %v", step.what, step.err)
					}
					if step.value != step.want {
						t.Fatalf("%s answered %q, want %q", step.what, step.value, step.want)
					}
					return
				}
				asks, askSpent = asks+1, askSpent+step.spent
				ls := step.listings[0]
				switch now := r.clock.Now(); {
				case title == pendingTitle:
					if step.err != nil || ls.ID != pendingTitle || ls.HasCurrentValue {
						t.Fatalf("at %s the ask for %s = %+v, %v; want it with no value", now.Format(time.TimeOnly), title, ls, step.err)
					}
				case title == absentTitle || now.Before(start.Add(noonAt*time.Second)):
					if !errors.Is(step.err, secretstore.ErrNotFound) {
						t.Fatalf("at %s the ask for %s = %+v, %v; want ErrNotFound, since no item holds it", now.Format(time.TimeOnly), title, ls, step.err)
					}
				case !now.Before(served):
					if step.err != nil || ls.ID != noonTitle || !ls.HasCurrentValue {
						t.Fatalf("at %s, %s after an item took %s at noon, the ask = %+v, %v; want it served within the store's read lag", now.Format(time.TimeOnly), now.Sub(start.Add(noonAt*time.Second)), title, ls, step.err)
					}
				}
			})
			count := r.count(t)
			t.Logf("the day spent %d of the budget's 900 requests (the hold starts past 720), %d of them on %d asks: calls %v", count, askSpent, asks, r.fake.Calls())
			if count >= 900 {
				t.Errorf("the day spent %d requests, want fewer than 900", count)
			}
			if spent := r.fake.Requests(); count != spent {
				t.Errorf("the count holds %d requests, and the replicas made %d of 1Password", count, spent)
			}
			if want := enrollments * 3 * (24*60*60/10 - 15); asks < want {
				t.Errorf("%d asks reached the replicas, want at least %d", asks, want)
			}
			if askSpent != 0 {
				t.Errorf("the asks for names the broker does not serve made %d requests of 1Password, want none past the reloads", askSpent)
			}
		})
	}
}

// TestOneDayStaysInTheBudgetWithALowLimit: at a budget of 300 the same day holds: the hold is
// logged once per kind on each replica; List and Describe answer their last results all the same,
// never empty; every value read gets the item's current credential; the count never passes 300.
// Once the window has room again, a List calls 1Password and logs the end of its hold.
func TestOneDayStaysInTheBudgetWithALowLimit(t *testing.T) {
	r := newBudgetRig(t, 300)
	replicas := [2]*onepassword.Store{r.replica(), r.replica()}
	r.runDay(t, replicas, 0, func(step dayStep) {
		if step.err != nil {
			t.Fatalf("%s: %v", step.what, step.err)
		}
		if strings.HasPrefix(step.what, "list") && len(step.listings) != len(r.titles) {
			t.Fatalf("a held List answered %d secrets, want its last result's %d", len(step.listings), len(r.titles))
		}
		if strings.HasPrefix(step.what, "describe") && (len(step.listings) != 1 || !strings.HasSuffix(step.what, step.listings[0].ID)) {
			t.Fatalf("%s answered %+v, want its last result", step.what, step.listings)
		}
		if step.value != step.want {
			t.Fatalf("%s answered %q, want %q", step.what, step.value, step.want)
		}
		if count := r.count(t); count > 300 {
			t.Fatalf("after %s the count is %d, past the budget of 300", step.what, count)
		}
	})
	for _, call := range []string{"list", "describe"} {
		if held := strings.Count(r.log.Lines(heldLine), "call="+call+" "); held != 2 {
			t.Errorf("%s hold was logged %d times, want once on each replica:\n%s", call, held, r.log.String())
		}
	}
	if !strings.Contains(r.log.Lines(heldLine), "reserve=60") {
		t.Errorf("the hold's line names no reserve of 60: %s", r.log.Lines(heldLine))
	}
	r.clock.Advance(24 * time.Hour)
	before := r.fake.Calls()[onepasswordtest.CallList]
	if _, err := replicas[0].List(context.Background(), testPrefix, secretstore.ReadOptions{}); err != nil {
		t.Fatalf("List a day later: %v", err)
	}
	if after := r.fake.Calls()[onepasswordtest.CallList]; after != before+1 {
		t.Errorf("a List a day later made %d Lists of 1Password, want 1", after-before)
	}
	if resumed := r.log.Lines(resumedLine); resumed == "" {
		t.Errorf("no %q line once the window had room:\n%s", resumedLine, r.log.String())
	}
}

// TestTheOldestPartlyOverlappingHourStaysInTheWindow: the count is by the hour, so the oldest
// hourly row is partly outside the day. It stays in the sum, because dropping it at the top of
// the hour would drop the requests spent late in it before they are a day old: at a budget of
// 900, 720 spent late in one hour and 720 spent at the start of that hour the next day are
// 1,440 in a rolling day, which 1Password's hard account limit does not forgive. The clock here
// starts mid-hour, which the day-long cases do not do, so the partly overlapping row is real.
//
// Against a window that counts only the 24 newer rows (`hour > $1`) this case fails, the List
// spending past the 720 because the window dropped them early.
func TestTheOldestPartlyOverlappingHourStaysInTheWindow(t *testing.T) {
	r := newBudgetRig(t, 900)
	// Mid-hour, so the oldest row of the window is the one the day's edge falls inside.
	r.clock.Set(time.Date(2026, 11, 23, 9, 50, 0, 0, time.UTC))
	store := r.replica()
	ctx := context.Background()

	// The replica reads the vault once while there is room, so it holds an earlier result and the
	// calls below take the ordinary metadata path rather than the cold start's reserve.
	if _, err := store.List(ctx, testPrefix, secretstore.ReadOptions{}); err != nil {
		t.Fatalf("the first List: %v", err)
	}

	// 720 requests late in this hour, the budget's four fifths of metadata.
	r.setCount(t, 720)

	// The next day, at 09:00, those 720 were spent at 09:50 the day before, 23 hours 10 minutes
	// ago: not yet a day, so they must still count, and a metadata call must hold.
	r.clock.Set(time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC))
	if _, err := store.List(ctx, testPrefix, secretstore.ReadOptions{}); err != nil {
		t.Fatalf("the List an hour-boundary later: %v", err)
	}
	if spent := r.count(t); spent != 720 {
		t.Fatalf("the shared count is %d, want the 720 still inside the day: the List spent %d more, so the window dropped them", spent, spent-720)
	}
	if held := r.log.Lines(heldLine); held == "" {
		t.Fatalf("no %q line: with 720 of a 900 budget spent 23h10m ago, a metadata call is past four fifths and must hold:\n%s", heldLine, r.log.String())
	}

	// Once they are a full day old, the window lets them go and the call runs.
	r.clock.Set(time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC))
	before := r.fake.Calls()[onepasswordtest.CallList]
	if _, err := store.List(ctx, testPrefix, secretstore.ReadOptions{}); err != nil {
		t.Fatalf("the List once the hour had passed: %v", err)
	}
	if after := r.fake.Calls()[onepasswordtest.CallList]; after == before {
		t.Fatalf("the List a full day after the 720 were spent made no call of 1Password; the window must let a day-old hour go")
	}
}

// TestAnArchiveUnderAHeldBudgetIsStillServed pins the split between an old
// listing and an expired value. Reloads keep the last listing during a metadata
// hold. A cached value expires at ReadLag even when the full budget is spent:
// the read then returns ErrBudgetSpent rather than extend the old value's life.
func TestAnArchiveUnderAHeldBudgetIsStillServed(t *testing.T) {
	r := newBudgetRig(t, 900)
	store := r.replica()
	ctx := context.Background()
	id := r.titles[0]

	// The replica has read the vault, so it holds a list and the item's value.
	first, err := store.List(ctx, testPrefix, secretstore.ReadOptions{})
	if err != nil || len(first) != len(r.titles) {
		t.Fatalf("the first List = %d secrets, %v; want %d", len(first), err, len(r.titles))
	}
	source := ""
	for _, ls := range first {
		if ls.ID == id {
			source = ls.Source
		}
	}
	value, err := store.Read(ctx, source, secretstore.ReadOptions{})
	if err != nil || value.Text != "a-key-value" {
		t.Fatalf("the first Read = %q, %v; want a-key-value", value, err)
	}

	// Outside a hold, the first reload after an archive stops serving it: that is the one an
	// operator counts on, and the control for the held case below.
	r.archive(t, r.ids[0])
	r.clock.Advance(onepassword.ReadLag + time.Minute)
	after, err := store.List(ctx, testPrefix, secretstore.ReadOptions{})
	if err != nil {
		t.Fatalf("the reload after the archive: %v", err)
	}
	for _, ls := range after {
		if ls.ID == id {
			t.Fatalf("outside a hold the reload still serves the archived %s; revocation must take one reload", id)
		}
	}

	// Under a metadata hold it does not. The item is back, read once so the replica
	// holds it, then archived with the count at the List threshold, below the ceiling.
	held := r.fake.Hold(onepassword.Item{Title: id, Credential: "a-key-value", Cipher: owned()})
	r.clock.Advance(onepassword.ReadLag + time.Minute)
	heldList, err := store.List(ctx, testPrefix, secretstore.ReadOptions{})
	if err != nil {
		t.Fatalf("the List that holds the item again: %v", err)
	}
	for _, ls := range heldList {
		if ls.ID == id {
			source = ls.Source
		}
	}
	r.archive(t, held.ID)
	r.setCount(t, r.limit-r.limit/5)

	// Inside the read lag, with the budget held, the value read answers what the store kept: the
	// archived secret is still released.
	if got, err := store.Read(ctx, source, secretstore.ReadOptions{}); err != nil || got.Text != "a-key-value" {
		t.Fatalf("inside the read lag the Read = %q, %v; want the kept a-key-value", got, err)
	}
	r.clock.Advance(onepassword.ReadLag + time.Minute)

	stillServed, err := store.List(ctx, testPrefix, secretstore.ReadOptions{})
	if err != nil {
		t.Fatalf("the held reload: %v", err)
	}
	served := false
	for _, ls := range stillServed {
		if ls.ID == id {
			served = true
		}
	}
	if !served {
		t.Fatalf("under a held budget the reload dropped the archived %s; the store must answer its last list, which the revocation text says", id)
	}
	// A metadata hold can answer that kept listing, but the hard ceiling is an
	// error, not a successful held reload. The policy retains its last good set.
	r.setCount(t, r.limit)
	beforeRequests := r.fake.Requests()
	if listings, err := store.List(ctx, testPrefix, secretstore.ReadOptions{}); !errors.Is(err, onepassword.ErrBudgetSpent) || listings != nil {
		t.Fatalf("reload at the ceiling = %v, %v; want ErrBudgetSpent and no listing", listings, err)
	}
	if r.fake.Requests() != beforeRequests || r.count(t) != r.limit {
		t.Fatal("a refused reload called 1Password or changed the count")
	}
	// At the whole-budget ceiling, an expired value is refused without asking the
	// vault. The listing can persist, but the old value must stop flowing.
	if got, err := store.Read(ctx, source, secretstore.ReadOptions{}); got.Text != "" || !errors.Is(err, onepassword.ErrBudgetSpent) {
		t.Fatalf("past the read lag at the ceiling the Read = %q, %v; want ErrBudgetSpent and no value", got, err)
	}

	// The hold lifts only once the window's requests age out. The count was set
	// in this hour, so it stays counted for the current hour and the 24 after it.
	// A real List call and its resumed line prove that the hold lifted.
	r.clock.Advance(25 * time.Hour)
	before := r.fake.Calls()[onepasswordtest.CallList]
	resumed, err := store.List(ctx, testPrefix, secretstore.ReadOptions{})
	if err != nil {
		t.Fatalf("the List once the window had room: %v", err)
	}
	if after := r.fake.Calls()[onepasswordtest.CallList]; after != before+1 {
		t.Fatalf("the List once the window had room made %d Lists of 1Password, want 1: a List that makes none is still held, answering its last result", after-before)
	}
	if r.log.Lines(resumedLine) == "" {
		t.Fatalf("no %q line once the window had room, so the replica never resumed:\n%s", resumedLine, r.log.String())
	}
	for _, ls := range resumed {
		if ls.ID == id {
			t.Fatalf("once the hold lifted the reload still serves the archived %s", id)
		}
	}
}

// TestAHeldListWithNoEarlierResultSpendsFromTheReserve: a replica that starts during a hold, and
// so holds no earlier result, spends its first List and its read of the items from the reserve and
// answers the vault's secrets. With the whole budget spent, a new replica's List and Describe
// answer ErrBudgetSpent, never an empty successful answer, as does a warm replica's List.
// A miss-path Describe still answers the warm replica's kept listing without a request.
func TestAHeldListWithNoEarlierResultSpendsFromTheReserve(t *testing.T) {
	r := newBudgetRig(t, 300)
	ctx := context.Background()
	r.setCount(t, 250)
	started := r.replica()
	listings, err := started.List(ctx, testPrefix, secretstore.ReadOptions{})
	if err != nil || len(listings) != len(r.titles) {
		t.Fatalf("a first List during a hold = %d secrets, %v; want the vault's %d", len(listings), err, len(r.titles))
	}
	if got := r.count(t); got != 252 {
		t.Errorf("the first List counted %d requests, want 2 (its List and its Get) from the reserve", got-250)
	}
	r.setCount(t, 300)
	before := r.fake.Requests()
	fresh := r.replica()
	if listings, err := fresh.List(ctx, testPrefix, secretstore.ReadOptions{}); !errors.Is(err, onepassword.ErrBudgetSpent) || listings != nil {
		t.Errorf("a first List with the budget spent = %v, %v; want ErrBudgetSpent and no listing", listings, err)
	}
	if ls, err := r.replica().Describe(ctx, r.titles[0], secretstore.ReadOptions{}); !errors.Is(err, onepassword.ErrBudgetSpent) {
		t.Errorf("a first Describe with the budget spent = %+v, %v; want ErrBudgetSpent", ls, err)
	}
	if listings, err := started.List(ctx, testPrefix, secretstore.ReadOptions{}); !errors.Is(err, onepassword.ErrBudgetSpent) || listings != nil {
		t.Errorf("a warm List with the budget spent = %v, %v; want ErrBudgetSpent and no listing", listings, err)
	}
	if ls, err := started.Describe(ctx, r.titles[0], secretstore.ReadOptions{FromLastList: true}); err != nil || ls.ID != r.titles[0] {
		t.Errorf("miss-path Describe at the ceiling = %+v, %v; want the kept listing", ls, err)
	}
	if r.fake.Requests() != before {
		t.Fatal("a refused call or cached Describe called 1Password")
	}
	if got := r.count(t); got != 300 {
		t.Errorf("the count is %d after the refused calls, want 300: a call the budget refuses counts nothing", got)
	}
}

// Value reads can spend the reserve, but never pass the deployment's ceiling.
func TestValueReadsAtTheCeilingAreRefusedAndNotCounted(t *testing.T) {
	r := newBudgetRig(t, 300)
	ctx := context.Background()
	replica := r.replica()
	listings := list(t, replica, secretstore.ReadOptions{})
	r.setCount(t, 300)
	calls := r.fake.Requests()
	for i := range 3 {
		r.clock.Advance(onepassword.ReadLag)
		if value, err := replica.Read(ctx, listings[r.titles[i]].Source, secretstore.ReadOptions{}); value.Text != "" || !errors.Is(err, onepassword.ErrBudgetSpent) {
			t.Fatalf("a value read at the ceiling = %q, %v; want ErrBudgetSpent", value, err)
		}
	}
	if r.count(t) != 300 || r.fake.Requests() != calls {
		t.Fatalf("refused reads spent requests: count=%d calls=%d, want 300 and %d", r.count(t), r.fake.Requests(), calls)
	}
	r.clock.Advance(25 * time.Hour)
	if value, err := replica.Read(ctx, listings[r.titles[0]].Source, secretstore.ReadOptions{}); err != nil || value.Text == "" {
		t.Fatalf("a read after the window has room = %q, %v", value, err)
	}
	var moving int
	oldest := r.clock.Now().UTC().Truncate(time.Hour).Add(-24 * time.Hour)
	if err := r.pool.QueryRow(ctx, `select coalesce(sum(requests), 0)::bigint from onepassword_requests where hour >= $1`, oldest).Scan(&moving); err != nil {
		t.Fatal(err)
	}
	if moving != 1 || r.fake.Requests() != calls+1 {
		t.Fatalf("resumed read: moving count=%d calls=%d, want 1 and %d", moving, r.fake.Requests(), calls+1)
	}
}
