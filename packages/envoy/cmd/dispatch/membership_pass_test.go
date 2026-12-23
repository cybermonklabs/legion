package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The people of the first membership pass test besides ada, whom Google refuses, and bob, whom it
// confirms: Google answers eve's refresh 503; fay's row records her Google account and no refresh
// token; gus's records neither; and hal signed out holding nothing that outlives the browser.
const (
	passUnreachable = "eve@example.com"
	passNoToken     = "fay@example.com"
	passNoAccount   = "gus@example.com"
	passSignedOut   = "hal@example.com"
)

// membershipPassSigningKey is the DISPATCH_SIGNING_KEY of each process a membership pass test
// starts, so the second opens the refresh tokens the first sealed.
const membershipPassSigningKey = "membership-pass-signing-key"

// The maintenance sweep's interval in the two processes a membership pass test starts: none in the
// first, which writes the rows, since its first tick comes a day after its start, and a short one in
// the second, whose passes the test reads.
const (
	sweepAfterADay       = "24h"
	sweepEveryTwoSeconds = "2s"
)

// The compiled envoy-dispatch, on a database whose people rows look as they did before this
// change, checks every row that stores a refresh token, though nobody makes a request. Each person
// signs in through a first process, which is then stopped; SQL makes the rows look as before the
// change; a second process boots with the same signing key, logs its people census, and its first
// maintenance pass holds ada, whom Google refuses, confirms bob, could not ask about eve, for whom
// Google answers 503, and forgets the refresh token of hal, signed out holding nothing that
// outlives the browser. The rows of fay and gus, which store no refresh token, are left as they
// were, and the passes after it ask Google about none of the three rows the first one tried.
func TestMembershipPassChecksEveryStoredToken(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: the test starts Dispatch processes against Postgres", storetest.DatabaseURLEnv)
	}
	google := newProcessGoogle(t)
	broker := newBrokerStandIn(t)
	database := storetest.Open(t)
	pool := database.Pool

	first := startMembershipPassProcess(t, database, google, broker, sweepAfterADay)
	cookies := map[string]*http.Cookie{}
	for _, email := range []string{rigAda, rigBob, passUnreachable, passNoToken, passNoAccount, passSignedOut} {
		cookies[email] = processSignIn(t, first, google, email, googleSubject(email))
	}
	// hal signs out while the broker cannot be asked, as each sign-out does until the broker
	// serves its person-access route: his refresh token is kept for the pass to ask again.
	broker.stop(true)
	processSignOut(t, first, cookies[passSignedOut])
	broker.stop(false)
	stopDispatch(t, first)

	passExec(t, pool, "clear what this change records from every row, but hal's sign-out",
		`update people set hosted_domain = null, held_since = null, held_earlier_sub = null, confirm_tried_at = null, outliving_checked_at = null,
			signed_out_at = case when email = $1 then signed_out_at end`, passSignedOut)
	passExec(t, pool, "forget fay's refresh token, as an end of her sign-in before this change did",
		`update people set refresh_token = null, confirmed_at = null where email = $1`, passNoToken)
	passExec(t, pool, "make gus a row with no Google account and no refresh token",
		`update people set sub = null, refresh_token = null, confirmed_at = null where email = $1`, passNoAccount)
	// eve's confirmation is the oldest, so a pass that picked by confirmed_at alone would take her
	// row again and again and leave the others unasked.
	for email, age := range map[string]time.Duration{passUnreachable: 3 * time.Hour, rigAda: 150 * time.Minute, rigBob: 2 * time.Hour, passSignedOut: time.Minute} {
		passExec(t, pool, "date "+email+"'s confirmation "+age.String()+" back",
			`update people set confirmed_at = now() - make_interval(secs => $2) where email = $1`, email, age.Seconds())
	}
	before := map[string]passRow{}
	for _, email := range []string{passNoToken, passNoAccount} {
		before[email] = readPassRow(t, pool, email)
	}

	google.RefuseRefreshOf(rigAda)
	google.FailRefreshOf(passUnreachable, http.StatusServiceUnavailable)
	second := startMembershipPassProcess(t, database, google, broker, sweepEveryTwoSeconds)
	censuses := second.logLines(`msg="dispatch: people census"`)
	if len(censuses) != 1 || !sameFields(logAttributes(censuses[0]), map[string]string{"checkable": "4", "held": "0", "uncheckable": "2"}) {
		t.Errorf("the second process's people census: %q, want one line with 4 rows it can check, 0 with a recorded hold and 2 it cannot check", censuses)
	}
	awaitMaintenancePasses(t, second, 1)

	if ada := readPassRow(t, pool, rigAda); !ada.held() || ada.RefreshToken != nil {
		t.Errorf("ada, whom Google refuses and who made no request, after the first maintenance pass: %s; want held, with no refresh token", ada)
	}
	if bob := readPassRow(t, pool, rigBob); bob.RefreshToken == nil || bob.held() || !confirmedWithin(t, pool, rigBob, time.Minute) {
		t.Errorf("bob, whom Google confirms, after the first maintenance pass: %s; want his refresh token, not held, confirmed within the last minute", bob)
	}
	if eve := readPassRow(t, pool, passUnreachable); eve.RefreshToken == nil || eve.held() || eve.ConfirmTriedAt == nil {
		t.Errorf("eve, for whom Google answers 503, after the first maintenance pass: %s; want her refresh token, not held, with the attempt dated", eve)
	}
	if hal := readPassRow(t, pool, passSignedOut); hal.RefreshToken != nil {
		t.Errorf("hal, signed out with nothing that outlives the browser, after the first maintenance pass: %s; want no refresh token", hal)
	}
	for email, was := range before {
		if now := readPassRow(t, pool, email); !reflect.DeepEqual(now, was) {
			t.Errorf("%s's row, which stores no refresh token, after the first maintenance pass: %s; want it unchanged from %s", email, now, was)
		}
	}
	passes := second.logLines(`msg="dispatch: membership pass"`)
	if len(passes) != 1 || !sameFields(logAttributes(passes[0]), map[string]string{"confirmed": "1", "held": "1", "kept": "0", "forgot": "1", "could_not_ask": "1"}) {
		t.Fatalf("the membership pass lines of the first maintenance pass: %q, want one with 1 confirmed, 1 held, 0 kept, 1 forgotten and 1 it could not ask", passes)
	}
	t.Logf("the second process logged:\n%s\n%s", strings.Join(censuses, "\n"), passes[0])

	refreshes := google.Refreshes()
	awaitMaintenancePasses(t, second, 3)
	if got := google.Refreshes(); got != refreshes {
		t.Errorf("the two maintenance passes after the first asked Google %d more times, want none: ada is held, bob confirmed and eve's attempt is less than an hour old", got-refreshes)
	}
	if passes := second.logLines(`msg="dispatch: membership pass"`); len(passes) != 1 {
		t.Errorf("membership pass lines after three maintenance passes: %q, want only the first's: the later passes claimed no row", passes)
	}
}

// One membership pass is bounded. Of 25 rows due for confirmation, on a database seeded as one made
// before this change, it asks Google about 20, the row due longest first, and the next pass asks
// about the other 5 and none whose refresh failed in the pass before. With Google answering
// nothing, it starts no refresh 20 seconds or more after its refresh step began and ends within 50
// seconds: each refresh runs to its own 15-second bound on the fake clock the test moves.
func TestMembershipPassBoundsEachRun(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: the pass claims its rows from Postgres", storetest.DatabaseURLEnv)
	}
	database := storetest.Open(t)
	pool := database.Pool
	ctx := testwait.Context(t)
	people := peoplestore.NewPgPeopleStore(pool, auth.SingleSigningKey(membershipPassSigningKey), nil)
	// row01 was confirmed 2 h 1 min ago and row25 2 h 25 min ago, so the row due longest is the
	// last by address, and a pass that took the rows by address would ask the wrong ones.
	rows := make([]string, 25)
	for i := range rows {
		rows[i] = fmt.Sprintf("row%02d@example.com", i+1)
		if _, err := people.SignInSubject(ctx, rows[i], googleSubject(rows[i]), passRefreshToken(rows[i]), "", "example.com", nil); err != nil {
			t.Fatalf("sign %s in: %v", rows[i], err)
		}
		passExec(t, pool, "date "+rows[i]+"'s confirmation back, with nothing this change records",
			`update people set hosted_domain = null, confirmed_at = now() - interval '2 hours' - make_interval(mins => $2) where email = $1`, rows[i], i+1)
	}
	dueLongestFirst := slices.Clone(rows)
	slices.Reverse(dueLongestFirst)

	start := time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	google := &passRefresher{clock: fake, calls: make(chan passRefresh, len(rows))}
	membership := &identity.Membership{People: people, Sessions: peoplestore.NewPgSessionStore(pool), SignIn: google, Rule: identity.DomainRule{Domain: "example.com"}, Clock: fake}
	pass := identity.MembershipPass{People: people, Membership: membership, Clock: fake}

	if counts := pass.Run(ctx); counts != (identity.PassCounts{CouldNotAsk: 20}) {
		t.Errorf("the first pass over 25 due rows, Google not reached: %+v, want 20 it could not ask", counts)
	}
	firstAsked := google.takeAsked()
	if !slices.Equal(firstAsked, dueLongestFirst[:20]) {
		t.Errorf("the first pass asked Google about %q, want the 20 rows due longest, longest first: %q", firstAsked, dueLongestFirst[:20])
	}
	if counts := pass.Run(ctx); counts != (identity.PassCounts{CouldNotAsk: 5}) {
		t.Errorf("the next pass: %+v, want the 5 rows left, which it could not ask", counts)
	}
	nextAsked := google.takeAsked()
	for _, email := range slices.Compact(slices.Sorted(slices.Values(nextAsked))) {
		if slices.Contains(firstAsked, email) {
			t.Errorf("the next pass asked Google about %s again, whose refresh failed in the pass before", email)
		}
	}
	if !slices.Equal(nextAsked, dueLongestFirst[20:]) {
		t.Errorf("the next pass asked Google about %q, want the 5 rows left, longest due first: %q", nextAsked, dueLongestFirst[20:])
	}

	passExec(t, pool, "make every row due again", `update people set confirm_tried_at = null`)
	google.silent.Store(true)
	ended := make(chan identity.PassCounts, 1)
	go func() { ended <- pass.Run(ctx) }()
	for i, at := range []time.Duration{0, 15 * time.Second} {
		call := testwait.Receive(t, fmt.Sprintf("refresh %d of the pass while Google answers nothing", i+1), google.calls)
		if began := call.at.Sub(start); began != at || began >= 20*time.Second {
			t.Fatalf("refresh %d of the pass, of %s, began %s after the refresh step, want %s: no refresh starts 20 s or more after it", i+1, call.email, began, at)
		}
		bound := start.Add(at + 15*time.Second)
		fake.AwaitArmedAt(t, fmt.Sprintf("the 15 s bound of refresh %d", i+1), bound)
		fake.Set(bound)
	}
	end := testwait.Until(t, "the pass to end, or to start a third refresh", func() (passEnd, bool) {
		select {
		case counts := <-ended:
			return passEnd{counts: &counts}, true
		case call := <-google.calls:
			return passEnd{third: &call}, true
		default:
			return passEnd{}, false
		}
	})
	if end.third != nil {
		t.Fatalf("the pass started a refresh of %s %s after its refresh step began, want none 20 s or more after", end.third.email, end.third.at.Sub(start))
	}
	if took := fake.Now().Sub(start); *end.counts != (identity.PassCounts{CouldNotAsk: 2}) || took > 50*time.Second {
		t.Errorf("the pass while Google answers nothing: %+v after %s, want 2 it could not ask, within 50 s", *end.counts, took)
	}
}

type firstPassConfirmationRead struct {
	*peoplestore.PgPeopleStore
	once  sync.Once
	after func()
}

func (p *firstPassConfirmationRead) Membership(ctx context.Context, email string) (auth.PersonMembership, bool, error) {
	membership, found, err := p.PgPeopleStore.Membership(ctx, email)
	p.once.Do(p.after)
	return membership, found, err
}

func TestMembershipPassRetriesAClaimWhoseRefreshDidNotStart(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset")
	}
	database := storetest.Open(t)
	pool := database.Pool
	ctx := t.Context()
	const person = "late-claim@example.com"
	people := peoplestore.NewPgPeopleStore(pool, auth.SingleSigningKey(membershipPassSigningKey), nil)
	if _, err := people.SignInSubject(ctx, person, googleSubject(person), passRefreshToken(person), "", "example.com", nil); err != nil {
		t.Fatal(err)
	}
	passExec(t, pool, "make the confirmation due with a previous attempt", `
		update people set confirmed_at = clock_timestamp() - interval '1 hour 1 second',
		                  confirm_tried_at = clock_timestamp() - interval '2 hours'
		where email = $1`, person)
	previous := readPassRow(t, pool, person).ConfirmTriedAt
	start := time.Now()
	fake := clocktest.New(start)
	read := &firstPassConfirmationRead{PgPeopleStore: people, after: func() {
		got := readPassRow(t, pool, person).ConfirmTriedAt
		if got == nil || previous == nil || !got.After(*previous) {
			t.Errorf("the first read's real claim did not date the attempt: previous %v, actual %v", previous, got)
		}
		fake.Advance(20 * time.Second)
	}}
	google := &passRefresher{clock: fake, reply: oidc.ErrGrantRefused}
	pass := identity.MembershipPass{People: people, Clock: fake, Membership: &identity.Membership{
		People: read, Sessions: peoplestore.NewPgSessionStore(pool), SignIn: google,
		Rule: identity.DomainRule{Domain: "example.com"}, Clock: fake,
	}}
	pass.Run(ctx)
	if asked := google.takeAsked(); len(asked) != 0 || fake.Now().Sub(start) != 20*time.Second {
		t.Fatalf("the first pass took %s and asked Google about %v, want its read to use the 20s window and no refresh", fake.Now().Sub(start), asked)
	}
	first := readPassRow(t, pool, person)
	fake.Set(start.Add(time.Minute))
	next := pass.Run(ctx)
	if asked := google.takeAsked(); !slices.Equal(asked, []string{person}) || next.Held != 1 || !readPassRow(t, pool, person).held() {
		t.Fatalf("the next pass at +%s asked Google about %v, reported %+v; want %s held after a refresh",
			fake.Now().Sub(start), asked, next, person)
	}
	if !reflect.DeepEqual(first.ConfirmTriedAt, previous) {
		t.Fatalf("the pass that did not start a refresh dated the attempt at %v; want the previous %v restored", first.ConfirmTriedAt, previous)
	}
	t.Logf("the next pass refreshed and held %s at +%s, after the first pass released its unused claim", person, fake.Now().Sub(start))
}

type passTokenReadAtCutoff struct {
	store.Queryer
	clock         *clocktest.Fake
	started       bool
	bounded       bool
	returnsAnswer bool
}

type passTokenReadRow func(...any) error

func (r passTokenReadRow) Scan(dest ...any) error { return r(dest...) }

func (q *passTokenReadAtCutoff) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	return passTokenReadRow(func(dest ...any) error {
		q.started = true
		q.clock.Advance(10 * time.Second)
		q.bounded = errors.Is(ctx.Err(), context.DeadlineExceeded)
		if !q.returnsAnswer && ctx.Err() != nil {
			return ctx.Err()
		}
		// The other row gets a database answer just as its context ends.
		*dest[0].(*bool) = false
		return nil
	})
}

func TestMembershipPassBoundsThePersonalTokenReadBeforeAskingTheBroker(t *testing.T) {
	t.Run("the read context ends at ten seconds", func(t *testing.T) { checkPassTokenReadAtCutoff(t, false) })
	t.Run("an answer at the cutoff starts no broker ask", func(t *testing.T) { checkPassTokenReadAtCutoff(t, true) })
}

func checkPassTokenReadAtCutoff(t *testing.T, returnsAnswer bool) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset")
	}
	database := storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey(membershipPassSigningKey), nil)
	ctx := t.Context()
	const person = "ask-cutoff@example.com"
	if _, err := people.SignInSubject(ctx, person, "account-at-cutoff", "refresh-token", "", "example.com", nil); err != nil {
		t.Fatal(err)
	}
	passExec(t, database.Pool, "make the fresh confirmation signed out", `update people set signed_out_at = clock_timestamp() where email = $1`, person)
	start := time.Now()
	fake := clocktest.New(start)
	var calls atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer broker.Close()
	read := &passTokenReadAtCutoff{Queryer: database.Pool, clock: fake, returnsAnswer: returnsAnswer}
	client := dispatchcipher.New(broker.URL, writeFile(t, "pass-account-token", "account-token\n"))
	pass := identity.MembershipPass{
		Clock: fake, People: people, Membership: &identity.Membership{People: people},
		Outliving: dispatchcipher.PassOutlivingAsk(read, client),
	}
	pass.Run(ctx)
	if !read.started {
		t.Fatal("the pass did not read the person's tokens")
	}
	if !returnsAnswer && !read.bounded {
		t.Error("the token read's context was still live at the 10s cutoff")
	}
	if returnsAnswer && calls.Load() != 0 {
		t.Errorf("the token answer at the cutoff started %d broker asks, want none", calls.Load())
	}
	if took := fake.Now().Sub(start); took != 10*time.Second {
		t.Errorf("the pass took %s, want 10s", took)
	}
}

type signedOutClaimAtCutoff struct {
	*peoplestore.PgPeopleStore
	after func()
}

func (p *signedOutClaimAtCutoff) ClaimSignedOutHolder(ctx context.Context, age time.Duration) (auth.SignedOutClaim, bool, error) {
	claim, ok, err := p.PgPeopleStore.ClaimSignedOutHolder(ctx, age)
	if ok && p.after != nil {
		p.after()
		p.after = nil
	}
	return claim, ok, err
}

type signedOutReadAtCutoff struct {
	store.Queryer
	after func(context.Context) error
}

func (p *signedOutReadAtCutoff) QueryRow(ctx context.Context, q string, args ...any) pgx.Row {
	row := p.Queryer.QueryRow(ctx, q, args...)
	return passTokenReadRow(func(dest ...any) error {
		if err := row.Scan(dest...); err != nil {
			return err
		}
		if p.after != nil {
			after := p.after
			p.after = nil
			return after(ctx)
		}
		return nil
	})
}

func TestMembershipPassRetriesAnUnstartedSignedOutCheck(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset")
	}
	for _, row := range []string{"claim returns at the cutoff", "token answer returns at the cutoff", "token read deadline ends"} {
		t.Run(row, func(t *testing.T) {
			database := storetest.Open(t)
			pool := database.Pool
			ctx := t.Context()
			const person = "late-signed-out@example.com"
			people := peoplestore.NewPgPeopleStore(pool, auth.SingleSigningKey(membershipPassSigningKey), nil)
			if _, err := people.SignInSubject(ctx, person, googleSubject(person), passRefreshToken(person), "", "example.com", nil); err != nil {
				t.Fatal(err)
			}
			passExec(t, pool, "sign out while keeping the token, with a previous check", `update people
				set signed_out_at = clock_timestamp(), outliving_checked_at = clock_timestamp() - interval '2 hours'
				where email = $1`, person)
			previous := readPassRow(t, pool, person).OutlivingCheckedAt
			start := time.Now()
			clock := clocktest.New(start)
			crossCutoff := func() {
				attempt := readPassRow(t, pool, person).OutlivingCheckedAt
				if attempt == nil || previous == nil || !attempt.After(*previous) {
					t.Errorf("the first pass did not claim the signed-out row: previous %v, now %v", previous, attempt)
				}
				clock.Advance(10 * time.Second)
			}
			var calls atomic.Int32
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/person-access" || r.URL.Query().Get("person") != person {
					t.Errorf("broker got %s for %q, want the person-access check for %s", r.URL.Path, r.URL.Query().Get("person"), person)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				calls.Add(1)
				if err := json.NewEncoder(w).Encode(wire.PersonAccessResponse{Person: person}); err != nil {
					t.Errorf("write broker person-access answer: %v", err)
				}
			}))
			defer broker.Close()
			client := dispatchcipher.New(broker.URL, writeFile(t, "pass-account-token", "account-token\n"))
			claims := &signedOutClaimAtCutoff{PgPeopleStore: people}
			read := &signedOutReadAtCutoff{Queryer: pool}
			if row == "claim returns at the cutoff" {
				claims.after = crossCutoff
			} else {
				read.after = func(ctx context.Context) error {
					crossCutoff()
					if row == "token read deadline ends" {
						return ctx.Err()
					}
					return nil
				}
			}
			pass := identity.MembershipPass{People: claims, Clock: clock, Membership: &identity.Membership{People: people},
				Outliving: dispatchcipher.PassOutlivingAsk(read, client)}
			if first := pass.Run(ctx); first.Forgot != 0 || calls.Load() != 0 || clock.Now().Sub(start) != 10*time.Second {
				t.Fatalf("the first pass ended at +%s with %+v, %d broker asks; want +10s, no ask and no forget", clock.Now().Sub(start), first, calls.Load())
			}
			firstRow := readPassRow(t, pool, person)
			clock.Set(start.Add(time.Minute))
			if next := pass.Run(ctx); next.Forgot != 1 || calls.Load() != 1 || readPassRow(t, pool, person).RefreshToken != nil {
				t.Fatalf("the next pass at +%s made %d broker asks and forgot %d tokens, want one ask and the token forgotten",
					clock.Now().Sub(start), calls.Load(), next.Forgot)
			}
			if !reflect.DeepEqual(firstRow.OutlivingCheckedAt, previous) || firstRow.RefreshToken == nil {
				t.Fatalf("the first pass kept the token with check date %v; want the token kept and the previous date %v restored",
					firstRow.OutlivingCheckedAt, previous)
			}
			t.Logf("the next pass asked and forgot the token at +%s", clock.Now().Sub(start))
		})
	}
}

func TestMembershipPassDoesNotStampAClaimCanceledDuringItsUpdate(t *testing.T) {
	checkMembershipPassCanceledClaim(t, false)
}

func TestMembershipPassReleasesAClaimWithCommitStillInProgress(t *testing.T) {
	checkMembershipPassCanceledClaim(t, true)
}

func checkMembershipPassCanceledClaim(t *testing.T, atCommit bool) {
	t.Helper()
	for _, row := range []struct {
		stamp  string
		window time.Duration
	}{
		{"outliving_checked_at", 10 * time.Second},
		{"confirm_tried_at", 20 * time.Second},
	} {
		t.Run(row.stamp, func(t *testing.T) {
			database := storetest.Open(t)
			pool := database.Pool
			ctx := testwait.Context(t)
			const person = "claim-blocked@example.com"
			people := peoplestore.NewPgPeopleStore(pool, auth.SingleSigningKey(membershipPassSigningKey), nil)
			if _, err := people.SignInSubject(ctx, person, googleSubject(person), passRefreshToken(person), "", "example.com", nil); err != nil {
				t.Fatal(err)
			}
			if row.stamp == "outliving_checked_at" {
				passExec(t, pool, "sign out without forgetting", `update people set signed_out_at = clock_timestamp() where email = $1`, person)
			} else {
				passExec(t, pool, "make confirmation due", `update people set confirmed_at = clock_timestamp() - interval '2 hours' where email = $1`, person)
			}
			passExec(t, pool, "make the claim wait on an advisory lock", `create function test_wait_for_claim() returns trigger language plpgsql
				as $$ begin perform pg_advisory_xact_lock(4143); return new; end $$`)
			waitQuery := "%set " + row.stamp + " = now()%"
			if atCommit {
				passExec(t, pool, "attach the wait to the claim's COMMIT", `create constraint trigger test_wait_for_claim
					after update of `+row.stamp+` on people deferrable initially deferred for each row
					when (new.`+row.stamp+` > coalesce(old.`+row.stamp+`, '-infinity')) execute function test_wait_for_claim()`)
				waitQuery = "commit"
			} else {
				passExec(t, pool, "attach the wait to the claim's UPDATE", `create trigger test_wait_for_claim
					before update of `+row.stamp+` on people for each row execute function test_wait_for_claim()`)
			}
			lock, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback(context.Background())
			if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(4143)`); err != nil {
				t.Fatal(err)
			}
			fake := clocktest.New(time.Now())
			google := &passRefresher{clock: fake, reply: oidc.ErrGrantRefused}
			pass := identity.MembershipPass{People: people, Clock: fake, Membership: &identity.Membership{
				People: people, Sessions: peoplestore.NewPgSessionStore(pool), SignIn: google,
				Rule: identity.DomainRule{Domain: "example.com"}, Clock: fake,
			}}
			done := make(chan identity.PassCounts, 1)
			go func() { done <- pass.Run(ctx) }()
			testwait.Until(t, "the claimed row to wait on the advisory lock", func() (struct{}, bool) {
				var waiting bool
				err := pool.QueryRow(ctx, `select exists(select from pg_stat_activity where datname = current_database()
					and wait_event = 'advisory' and query like $1)`, waitQuery).Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				return struct{}{}, waiting
			})
			fake.Advance(row.window)
			if atCommit {
				// A correct release waits on the claim's row lock. The old release
				// instead skips the uncommitted stamp and lets the pass finish.
				testwait.Until(t, "the release to wait for COMMIT or incorrectly skip the row", func() (struct{}, bool) {
					select {
					case counts := <-done:
						done <- counts
						return struct{}{}, true
					default:
					}
					var waiting bool
					err := pool.QueryRow(ctx, `select exists(select from pg_stat_activity where datname = current_database()
						and wait_event_type = 'Lock' and query like $1)`, "%set "+row.stamp+" = case when%").Scan(&waiting)
					if err != nil {
						t.Fatal(err)
					}
					return struct{}{}, waiting
				})
				if err := lock.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			first := testwait.Receive(t, "the pass to stop waiting for the claim", (<-chan identity.PassCounts)(done))
			if first.Forgot != 0 || len(google.takeAsked()) != 0 {
				t.Fatalf("the canceled claim started work: %+v", first)
			}
			if !atCommit {
				if err := lock.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			// This DDL waits for the claim's server transaction to finish.
			passExec(t, pool, "drop the trigger after the claim transaction ends", `drop trigger test_wait_for_claim on people`)
			var stamp *time.Time
			if err := pool.QueryRow(ctx, `select `+row.stamp+` from people where email = $1`, person).Scan(&stamp); err != nil {
				t.Fatal(err)
			}
			if stamp != nil {
				t.Errorf("the database committed %s at %v after the pass stopped waiting", row.stamp, stamp)
			}
			fake.Advance(time.Minute)
			next := pass.Run(ctx)
			if row.stamp == "outliving_checked_at" && next.Forgot != 1 || row.stamp == "confirm_tried_at" && next.Held != 1 {
				t.Fatalf("the next pass did not process the row: %+v", next)
			}
		})
	}
}

type claimWithLostCommitReply struct {
	*peoplestore.PgPeopleStore
	lost func()
}

func (p claimWithLostCommitReply) ClaimSignedOutHolder(ctx context.Context, age time.Duration) (auth.SignedOutClaim, bool, error) {
	claim, ok, err := p.PgPeopleStore.ClaimSignedOutHolder(ctx, age)
	if ok {
		p.lost()
		return claim, false, io.ErrUnexpectedEOF
	}
	return claim, false, err
}

func (p claimWithLostCommitReply) ClaimOverdueConfirmation(ctx context.Context, age time.Duration) (auth.ConfirmationClaim, bool, error) {
	claim, ok, err := p.PgPeopleStore.ClaimOverdueConfirmation(ctx, age)
	if ok {
		p.lost()
		return claim, false, io.ErrUnexpectedEOF
	}
	return claim, false, err
}

func TestMembershipPassReleasesAClaimAfterLosingTheCommitReply(t *testing.T) {
	for _, stamp := range []string{"outliving_checked_at", "confirm_tried_at"} {
		t.Run(stamp, func(t *testing.T) {
			pool := storetest.Open(t).Pool
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			const person = "lost-claim-reply@example.com"
			people := peoplestore.NewPgPeopleStore(pool, auth.SingleSigningKey(membershipPassSigningKey), nil)
			if _, err := people.SignInSubject(ctx, person, googleSubject(person), passRefreshToken(person), "", "example.com", nil); err != nil {
				t.Fatal(err)
			}
			if stamp == "outliving_checked_at" {
				passExec(t, pool, "sign out without forgetting", `update people set signed_out_at = clock_timestamp() where email = $1`, person)
			} else {
				passExec(t, pool, "make confirmation due", `update people set confirmed_at = clock_timestamp() - interval '2 hours' where email = $1`, person)
			}
			readStamp := func() *time.Time {
				t.Helper()
				var at *time.Time
				if err := pool.QueryRow(t.Context(), `select `+stamp+` from people where email = $1`, person).Scan(&at); err != nil {
					t.Fatal(err)
				}
				return at
			}
			sawCommit := false
			pass := identity.MembershipPass{
				People: claimWithLostCommitReply{people, func() {
					sawCommit = readStamp() != nil
					cancel()
				}},
				Membership: &identity.Membership{},
			}
			pass.Run(ctx)
			if !sawCommit {
				t.Fatal("the test did not lose the reply to a committed claim")
			}
			if at := readStamp(); at != nil {
				t.Fatalf("the stamp remained after the commit reply was lost and the pass canceled: %v", at)
			}
		})
	}
}

// After ada's last dsp_ token is revoked, a membership pass forgets the refresh token her sign-out
// kept, also when 20 other signed-out rows that keep their access come before hers: each signed out
// holding a machine login, and none has been checked, while ada's row was last checked two hours
// ago. The first pass takes those 20 and keeps their tokens; a later one takes ada's row and
// forgets her token.
func TestMembershipPassForgetsASignedOutToken(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: the test starts Dispatch processes against Postgres", storetest.DatabaseURLEnv)
	}
	google := newProcessGoogle(t)
	broker := newBrokerStandIn(t)
	database := storetest.Open(t)
	pool := database.Pool

	first := startMembershipPassProcess(t, database, google, broker, sweepAfterADay)
	keepers := make([]string, 20)
	for i := range keepers {
		keepers[i] = fmt.Sprintf("keeper%02d@example.com", i+1)
		broker.setAccess(keepers[i], dispatchcipher.PersonAccess{MachineLogins: 1})
		processSignOut(t, first, processSignIn(t, first, google, keepers[i], googleSubject(keepers[i])))
	}
	cookie := processSignIn(t, first, google, rigAda, googleSubject(rigAda))
	token, tokenID := processMintPersonalTokenWithID(t, first, cookie)
	processSignOut(t, first, cookie)
	for _, email := range append(slices.Clone(keepers), rigAda) {
		if row := readPassRow(t, pool, email); row.RefreshToken == nil || !row.signedOut() {
			t.Fatalf("%s signed out holding access that outlives the browser: %s, want the refresh token kept and the row signed out", email, row)
		}
	}
	if answer := processBearerSend(t, first, token, http.MethodDelete, "/api/v1/me/agent-tokens/"+tokenID); answer.status != http.StatusNoContent {
		t.Fatalf("ada revokes her last dsp_ token with itself: %s, want 204", answer)
	}
	stopDispatch(t, first)
	passExec(t, pool, "date ada's last check two hours back, from when her dsp_ token still answered",
		`update people set outliving_checked_at = now() - interval '2 hours' where email = $1`, rigAda)

	askedBefore := len(broker.asks())
	second := startMembershipPassProcess(t, database, google, broker, sweepEveryTwoSeconds)
	askedAda := func() bool {
		return slices.ContainsFunc(broker.asks()[askedBefore:], func(ask standInAsk) bool { return ask.person == rigAda })
	}
	testwait.Until(t, "a membership pass to ask whether ada has access that outlives the browser, or five maintenance passes", func() (int, bool) {
		ran := maintenancePassesRan(t, second)
		return ran, askedAda() || ran >= 5
	})
	if !askedAda() {
		t.Fatalf("five maintenance passes ran and none asked whether ada, signed out with her last dsp_ token revoked, has access that outlives the browser; asks: %+v", broker.asks()[askedBefore:])
	}
	awaitMaintenancePasses(t, second, maintenancePassesRan(t, second)+1)

	if ada := readPassRow(t, pool, rigAda); ada.RefreshToken != nil {
		t.Errorf("ada's row once a membership pass asked about her, signed out with her last dsp_ token revoked: %s; want her refresh token forgotten", ada)
	}
	for _, keeper := range keepers {
		if row := readPassRow(t, pool, keeper); row.RefreshToken == nil {
			t.Errorf("%s, signed out holding a machine login: %s, want the refresh token kept", keeper, row)
		}
	}
	asks := broker.asks()[askedBefore:]
	adaAt := slices.IndexFunc(asks, func(ask standInAsk) bool { return ask.person == rigAda })
	for _, keeper := range keepers {
		if at := slices.IndexFunc(asks, func(ask standInAsk) bool { return ask.person == keeper }); at < 0 || at > adaAt {
			t.Errorf("the second process asked about %s at %d and about ada at %d, want every signed-out row never checked asked before ada's, checked two hours ago", keeper, at, adaAt)
		}
	}
	lines := second.logLines(`msg="dispatch: membership pass"`)
	if !slices.ContainsFunc(lines, func(line string) bool { return logAttributes(line)["forgot"] == "1" }) {
		t.Errorf("no membership pass line counts one forgotten token:\n%s", strings.Join(lines, "\n"))
	}
	t.Logf("the second process's membership pass lines:\n%s", strings.Join(lines, "\n"))
}

// startMembershipPassProcess starts the compiled envoy-dispatch on database under the Google domain
// rule with google in Google's place and broker as its secrets broker, its maintenance sweep every
// sweep, and waits for it to serve.
func startMembershipPassProcess(t *testing.T, database *store.Store, google *oidctest.Issuer, broker *brokerStandIn, sweep string) *dispatchProcess {
	t.Helper()
	env := broker.env(t)
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = sweep
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), domainSignInOptions(google, dispatchOptions{SigningKey: membershipPassSigningKey, Env: env}))
	process.waitHealthy(t)
	return process
}

// stopDispatch stops p in order (SIGTERM) and waits for it to exit.
func stopDispatch(t *testing.T, p *dispatchProcess) {
	t.Helper()
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
}

// maintenancePassesRan counts the maintenance passes p has run to their end: the lines the lease
// they run under logs once each pass returns (duty.Exclusive).
func maintenancePassesRan(t *testing.T, p *dispatchProcess) int {
	t.Helper()
	select {
	case <-p.Exited:
		t.Fatalf("Dispatch exited (%s) while the test waited on its maintenance passes:\n%s", p.Cmd.ProcessState, p.Output.String())
	default:
	}
	return len(p.logLines(`msg="dispatch duty: leased pass ran"`, "lease=suggestion-outcomes"))
}

// awaitMaintenancePasses waits until p has run at least n maintenance passes to their end.
func awaitMaintenancePasses(t *testing.T, p *dispatchProcess, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("Dispatch to run %d maintenance passes", n), func() (int, bool) {
		ran := maintenancePassesRan(t, p)
		return ran, ran >= n
	})
}

// processSignOut signs the person of cookie out at p, as Dispatch's Sign out does, and fails the
// test unless the sign-out answers 200.
func processSignOut(t *testing.T, p *dispatchProcess, cookie *http.Cookie) {
	t.Helper()
	if answer := processCookieSend(t, p, cookie, http.MethodPost, "/auth/logout", ""); answer.status != http.StatusOK {
		t.Fatalf("POST /auth/logout at the process: %s, want 200", answer)
	}
}

// processMintPersonalTokenWithID mints a personal token at p with cookie, and answers it and its id.
func processMintPersonalTokenWithID(t *testing.T, p *dispatchProcess, cookie *http.Cookie) (token, id string) {
	t.Helper()
	answer := processCookieSend(t, p, cookie, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"membership pass"}`)
	var minted struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(answer.body), &minted); err != nil || minted.Token == "" || minted.ID == "" {
		t.Fatalf("mint a personal token at the process: %s", answer)
	}
	return minted.Token, minted.ID
}

// processBearerSend is a request of method to path at p with bearer and no body.
func processBearerSend(t *testing.T, p *dispatchProcess, bearer, method, path string) credentialAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, p.url(path), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	return processAnswer(t, request)
}

// passExec runs statement on pool with args, and fails the test naming what it was for when it
// fails.
func passExec(t *testing.T, pool *store.Pool, what, statement string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(testwait.Context(t), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// confirmedWithin reports whether email's row records a confirmation younger than age by the
// database's clock.
func confirmedWithin(t *testing.T, pool *store.Pool, email string, age time.Duration) bool {
	t.Helper()
	var within bool
	if err := pool.QueryRow(testwait.Context(t), `select coalesce(confirmed_at > now() - make_interval(secs => $2), false) from people where email = $1`, email, age.Seconds()).Scan(&within); err != nil {
		t.Fatalf("read %s's confirmation: %v", email, err)
	}
	return within
}

// sameFields reports whether got holds each of want's fields with want's value.
func sameFields(got, want map[string]string) bool {
	for name, value := range want {
		if got[name] != value {
			return false
		}
	}
	return true
}

// passRow is the columns of one people row the membership pass reads and writes.
type passRow struct {
	Sub, RefreshToken, HostedDomain, HeldEarlierSub                         *string
	SignedInAt                                                              time.Time
	ConfirmedAt, HeldSince, SignedOutAt, ConfirmTriedAt, OutlivingCheckedAt *time.Time
}

// readPassRow reads email's people row, failing the test when there is none.
func readPassRow(t *testing.T, pool *store.Pool, email string) passRow {
	t.Helper()
	var row passRow
	if err := pool.QueryRow(testwait.Context(t), `
		select sub, refresh_token, hosted_domain, held_earlier_sub, signed_in_at, confirmed_at, held_since, signed_out_at, confirm_tried_at, outliving_checked_at
		from people where email = $1
	`, email).Scan(&row.Sub, &row.RefreshToken, &row.HostedDomain, &row.HeldEarlierSub, &row.SignedInAt, &row.ConfirmedAt, &row.HeldSince, &row.SignedOutAt, &row.ConfirmTriedAt, &row.OutlivingCheckedAt); err != nil {
		t.Fatalf("read the people row of %s: %v", email, err)
	}
	return row
}

// held is a recorded hold: held_since later than signed_in_at.
func (r passRow) held() bool { return r.HeldSince != nil && r.HeldSince.After(r.SignedInAt) }

// signedOut is a sign-out that kept the refresh token: signed_out_at later than signed_in_at.
func (r passRow) signedOut() bool { return r.SignedOutAt != nil && r.SignedOutAt.After(r.SignedInAt) }

func (r passRow) String() string {
	text := func(value *string) string {
		if value == nil {
			return "null"
		}
		return fmt.Sprintf("%q", *value)
	}
	at := func(value *time.Time) string {
		if value == nil {
			return "null"
		}
		return value.UTC().Format(time.RFC3339Nano)
	}
	stored := "null"
	if r.RefreshToken != nil {
		stored = "stored"
	}
	return fmt.Sprintf("{sub %s, refresh token %s, hosted domain %s, signed in %s, confirmed %s, held since %s (earlier account %s), signed out %s, attempt %s, last check %s}",
		text(r.Sub), stored, text(r.HostedDomain), r.SignedInAt.UTC().Format(time.RFC3339Nano), at(r.ConfirmedAt), at(r.HeldSince), text(r.HeldEarlierSub),
		at(r.SignedOutAt), at(r.ConfirmTriedAt), at(r.OutlivingCheckedAt))
}

// passRefreshToken is the refresh token the bound test stores for email, which its Google reads
// the person back from.
func passRefreshToken(email string) string { return "refresh-" + email }

// passRefresher is Google as the bound test drives it: it records whose refresh each call was,
// and fails it at once as Google not reached, or, while silent, sends the call with the fake
// clock's time on calls and answers nothing until the refresh's own bound ends it.
type passRefresher struct {
	clock  *clocktest.Fake
	reply  error
	silent atomic.Bool
	calls  chan passRefresh

	mu    sync.Mutex
	asked []string
}

// passRefresh is one refresh passRefresher was asked while silent: whose, and when on the fake
// clock.
type passRefresh struct {
	email string
	at    time.Time
}

// passEnd is how the silent pass ended: its counts, or a third refresh it should not have
// started.
type passEnd struct {
	counts *identity.PassCounts
	third  *passRefresh
}

func (r *passRefresher) Refresh(ctx context.Context, refreshToken string) (oidc.Session, error) {
	email := strings.TrimPrefix(refreshToken, "refresh-")
	r.mu.Lock()
	r.asked = append(r.asked, email)
	r.mu.Unlock()
	if !r.silent.Load() {
		if r.reply != nil {
			return oidc.Session{}, r.reply
		}
		return oidc.Session{}, errors.New("Google answered 503")
	}
	r.calls <- passRefresh{email: email, at: r.clock.Now()}
	<-ctx.Done()
	return oidc.Session{}, context.Cause(ctx)
}

// takeAsked is whose refreshes r was asked since the last take, in order.
func (r *passRefresher) takeAsked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	asked := r.asked
	r.asked = nil
	return asked
}
