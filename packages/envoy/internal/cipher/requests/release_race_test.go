package requests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAReleaseWhoseGrantEndsDuringItsMintReleasesNothing: checkRelease reads the grant live before
// the release reads or mints anything, and the release writes its grant.used row last, so the
// grant can end in between. A real release of LOGIN_KEY, a google-login secret behind the proxy,
// by the session (Values), which reads the type's metadata, and by the proxy (AirlockValues),
// which mints, runs while that read or that mint ends the grant: the session revokes it
// (RevokeGrant), the enrollment is revoked, an adoption moves the grant to another enrollment,
// the grant expires, or the enrollment's lease lapses, each committed before the read or the
// minter returns. Two more hold a writer open past it, so the release's last check must wait for
// it: a revoke written and not yet committed, and a lock on the grant's row held until the grant
// has expired, which the check must compare with the clock once it holds the row, not with when
// its transaction began. The revoke in flight runs once more on a pool whose transactions begin at
// REPEATABLE READ unless they name a level, where a check that took the pool's default would fail
// its lock with 40001 once the revoke committed. Each answers ErrGrantNotLive with no value and no
// grant.used row.
//
// Control, in the test: with nothing changed during the read or the mint, the same release
// answers its one value and writes its one row.
// If this test fails because it is brittle, delete it.
func TestAReleaseWhoseGrantEndsDuringItsMintReleasesNothing(t *testing.T) {
	t.Parallel()
	for _, proxy := range []bool{false, true} {
		path := "session"
		if proxy {
			path = "proxy"
		}
		for _, change := range []string{"none", "grant revoke", "enrollment revoke", "adoption", "grant expiry", "lease expiry", "revoke in flight", "revoke in flight on a repeatable read pool", "expiry while the row is held"} {
			t.Run(path+"/"+change, func(t *testing.T) {
				t.Parallel()
				m, enr, key, _ := newPlaceholderFixture(t, bound(rule("LOGIN_KEY", "example")))
				retag(t, m, policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierAgent,
					policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
				_, grantID := grantOf(t, m, enr, key, "read the login", "LOGIN_KEY")
				other, _ := newEnrollment(t, m.Store, "session", "other-"+t.Name(), new(fixtureOperator), nil)
				if change == "revoke in flight on a repeatable read pool" {
					serverDefault := m.Store.Pool
					m.Store.Pool = storetest.RepeatableReadByDefault(t, m.Store)
					t.Cleanup(func() { m.Store.Pool = serverDefault })
				}
				held := make(chan pgx.Tx, 1)
				hold := func(ctx context.Context, statement string) error {
					tx, err := m.Store.Pool.Begin(ctx)
					if err != nil {
						return err
					}
					t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
					if _, err := tx.Exec(ctx, statement, grantID); err != nil {
						return err
					}
					held <- tx
					return nil
				}
				reached := false
				during := func(ctx context.Context) error {
					reached = true
					switch change {
					case "grant revoke":
						return m.RevokeGrant(ctx, grantID, enr, nil)
					case "enrollment revoke":
						_, err := m.Store.Pool.Exec(ctx, `update enrollments set revoked_at=now() where id=$1`, enr)
						return err
					case "adoption":
						_, err := m.Store.Pool.Exec(ctx, `update grants set enrollment_id=$2 where id=$1`, grantID, other)
						return err
					case "grant expiry":
						_, err := m.Store.Pool.Exec(ctx, `update grants set expires_at=now()-interval '1 second' where id=$1`, grantID)
						return err
					case "lease expiry":
						_, err := m.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at=now()-interval '1 hour' where id=$1`, enr)
						return err
					case "revoke in flight", "revoke in flight on a repeatable read pool":
						return hold(ctx, `update grants set revoked_at=now(), revoked_by='human:`+fixtureOperator+`' where id=$1`)
					case "expiry while the row is held":
						if _, err := m.Store.Pool.Exec(ctx, `update grants set expires_at=clock_timestamp()+interval '1 second' where id=$1`, grantID); err != nil {
							return err
						}
						return hold(ctx, `select 1 from grants where id=$1 for no key update`)
					}
					return nil
				}
				m.Minters = map[string]TypeMinter{policy.TypeGoogleLogin: {
					Mint: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
						if err := during(ctx); err != nil {
							return secrets.Minted{}, err
						}
						return secrets.Minted{Value: "minted-access-token"}, nil
					},
					Metadata: func(ctx context.Context, _ secrets.MintRequest) (secrets.Metadata, error) {
						return secrets.Metadata{}, during(ctx)
					},
				}}
				type answer struct {
					values int
					err    error
				}
				done := make(chan answer, 1)
				go func() {
					if proxy {
						values, _, err := m.AirlockValues(t.Context(), grantID)
						done <- answer{len(values), err}
						return
					}
					release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
					values := len(release.Values)
					if release.Airlock != nil {
						values += len(release.Airlock.Names)
					}
					done <- answer{values, err}
				}()
				var got *answer
				select {
				case tx := <-held:
					pid := tx.Conn().PgConn().PID()
					waited := testwait.Until(t, "the release to wait behind the open writer, or answer", func() (bool, bool) {
						select {
						case a := <-done:
							got = &a
							return false, true
						default:
						}
						return true, len(storetest.LockWaitersBehind(t, m.Store.Pool, pid)) > 0
					})
					if waited && change == "expiry while the row is held" {
						testwait.Until(t, "the grant to expire while the release waits for its row", func() (struct{}, bool) {
							var past bool
							if err := m.Store.Pool.QueryRow(t.Context(), `select clock_timestamp() > expires_at from grants where id=$1`, grantID).Scan(&past); err != nil {
								t.Fatalf("read the grant's expiry: %v", err)
							}
							return struct{}{}, past
						})
					}
					if err := tx.Commit(t.Context()); err != nil {
						t.Fatalf("commit the open writer: %v", err)
					}
				case a := <-done:
					got = &a
				}
				if got == nil {
					a := <-done
					got = &a
				}
				if !reached {
					t.Fatalf("the release never reached its metadata read or its mint: %v", got.err)
				}
				rows := len(grantUsedDetails(t, m, grantID))
				if change == "none" {
					if got.err != nil || got.values != 1 || rows != 1 {
						t.Fatalf("the release with nothing changed = %d values, %d grant.used rows, %v; want one value and one row", got.values, rows, got.err)
					}
				} else if !errors.Is(got.err, ErrGrantNotLive) || got.values != 0 || rows != 0 {
					t.Fatalf("the release after %s = %d values, %d grant.used rows, %v; want ErrGrantNotLive and neither a value nor a row", change, got.values, rows, got.err)
				}
			})
		}
	}
}

func TestLegacyPodReleaseStopsBeforeTheSecondMint(t *testing.T) {
	t.Parallel()
	t.Run("provider requests", testLegacyPodReleaseStopsBeforeANewProviderSend)
	t.Run("shared mint", testOrdinaryReleaseRetriesWhenItsLegacyScopeMintEnds)
	t.Run("Google reservation", testLegacyCutoffReleasesTheUnsentGoogleReservation)
	const (
		issuer = "https://central.issuer.example"
		roster = "engineering@example.com"
		first  = "FIRST_LOGIN"
		second = "SECOND_LOGIN"
	)
	for _, route := range []string{"direct", "session Airlock check", "proxy cache miss", "metadata reaches the hard end"} {
		t.Run(route, func(t *testing.T) {
			start := time.Now()
			hardEnd := start.Add(time.Second)
			cutoff := hardEnd.Add(-7 * 24 * time.Hour)
			fixed := clocktest.New(start)
			var rules proxyrules.Rules
			if route != "direct" {
				rules = bound(rule(first, "example"), rule(second, "example"))
			}
			m, _, _, _ := newPlaceholderFixture(t, rules)
			m.Clock = fixed
			m.Issuers = []oidc.NamedIssuer{{Name: "central", URL: issuer}}
			directory := groupstest.New()
			directory.Set(roster, fixtureOperator)
			m.Persons.Store, m.Persons.Issuers = m.Store, m.Issuers
			m.Persons.Persons = &podperson.Persons{
				Issuer: "central", Rosters: map[string]string{"engineering": roster},
				Domain: "example.com", Groups: directory, Now: fixed.Now,
				Workers: map[string]podperson.ManagedWorker{"central": {
					Settings: podperson.ManagedSettings{
						Namespaces: []string{"engineering"}, LegacyOwnerLabelCutover: &cutoff,
					},
				}},
			}
			pod := personPod{person: fixtureOperator, service: podperson.LoginService, account: "system:serviceaccount:engineering:agent-session"}
			enrollment, key := pod.enrollAs(t, m.Store, "legacy-pod", issuer)
			if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set legacy_pod_created_at=$2 where id=$1`,
				enrollment, cutoff.Add(-time.Hour)); err != nil {
				t.Fatalf("seed a verified pre-cutoff creation time: %v", err)
			}
			for _, name := range []string{first, second} {
				retag(t, m, policytest.TypeSecret(name, fixtureOperator, policy.TierAgent,
					policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
			}
			_, grant := grantOf(t, m, enrollment, key, "read two logins", first, second)
			var calls []string
			m.Minters[policy.TypeGoogleLogin] = TypeMinter{
				Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
					calls = append(calls, "mint "+req.Name)
					if req.Name == first && route != "metadata reaches the hard end" {
						fixed.Set(hardEnd)
					}
					return secrets.Minted{Value: "fixture-access-token"}, nil
				},
				Metadata: func(_ context.Context, req secrets.MintRequest) (secrets.Metadata, error) {
					calls = append(calls, "check "+req.Name)
					if route == "metadata reaches the hard end" {
						fixed.Set(hardEnd)
					}
					return secrets.Metadata{CheckMints: true}, nil
				},
			}
			var err error
			var released int
			if route == "proxy cache miss" {
				var values map[string]AirlockSecret
				values, _, err = m.AirlockValues(t.Context(), grant)
				released = len(values)
			} else {
				var release Release
				release, err = m.Values(t.Context(), grant, enrollment, ReleaseCall{})
				released = len(release.Values)
				if release.Airlock != nil {
					released += len(release.Airlock.Names)
				}
			}
			want := []string{"mint FIRST_LOGIN"}
			if route == "session Airlock check" {
				want = []string{"check FIRST_LOGIN", "mint FIRST_LOGIN"}
			}
			if route == "metadata reaches the hard end" {
				want = []string{"check FIRST_LOGIN"}
			}
			if !slices.Equal(calls, want) {
				t.Fatalf("provider calls at the hard end = %q, want %q (release error %v)", calls, want, err)
			}
			if !errors.Is(err, ErrGrantNotLive) || released != 0 || len(grantUsedDetails(t, m, grant)) != 0 {
				t.Fatalf("release at the hard end returned %d values and %v, want ErrGrantNotLive without values or a grant.used row", released, err)
			}
		})
	}
}

func testLegacyPodReleaseStopsBeforeANewProviderSend(t *testing.T) {
	t.Parallel()
	const (
		issuer  = "https://central.issuer.example"
		roster  = "engineering@example.com"
		name    = "APP_KEY"
		listing = "GET /app/installations"
		first   = "POST /app/installations/41/access_tokens"
		revoke  = "DELETE /installation/token"
	)
	for _, row := range []struct {
		name           string
		endAfter       string
		endDuringRetry bool
		want           []string
	}{
		{name: "lookup reaches the hard end", endAfter: listing, want: []string{listing}},
		{name: "retry waits through the hard end", endDuringRetry: true, want: []string{listing, first}},
		{name: "first token is revoked at the hard end", endAfter: first, want: []string{listing, first, revoke}},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := time.Now()
			hardEnd := start.Add(time.Second)
			cutoff := hardEnd.Add(-7 * 24 * time.Hour)
			fixed := clocktest.New(start)
			m, _, _, _ := newAppFixture(t, name)
			m.Clock = fixed
			m.Issuers = []oidc.NamedIssuer{{Name: "central", URL: issuer}}
			directory := groupstest.New()
			directory.Set(roster, fixtureOperator)
			m.Persons.Store, m.Persons.Issuers = m.Store, m.Issuers
			m.Persons.Persons = &podperson.Persons{
				Issuer: "central", Rosters: map[string]string{"engineering": roster},
				Domain: "example.com", Groups: directory, Now: fixed.Now,
				Workers: map[string]podperson.ManagedWorker{"central": {
					Settings: podperson.ManagedSettings{
						Namespaces: []string{"engineering"}, LegacyOwnerLabelCutover: &cutoff,
					},
				}},
			}
			pod := personPod{person: fixtureOperator, service: podperson.LoginService, account: "system:serviceaccount:engineering:agent-session"}
			enrollment, key := pod.enrollAs(t, m.Store, "legacy-pod", issuer)
			if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set legacy_pod_created_at=$2 where id=$1`,
				enrollment, cutoff.Add(-time.Hour)); err != nil {
				t.Fatalf("seed a verified pre-cutoff creation time: %v", err)
			}
			retag(t, m, requestTypeSecret(name, policy.TypeGitHubApp, policy.TierAgent, ""))
			service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
			if err != nil {
				t.Fatalf("start the GitHub stand-in: %v", err)
			}
			t.Cleanup(service.Close)
			stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
				Installations: map[string]int64{"acme": 41, "ada": 42}, DistinctTokens: true,
			})
			var releasing atomic.Bool
			service.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
				answered := stand.Answer(w, r, seen)
				if releasing.Load() && seen.Method+" "+seen.Path == row.endAfter {
					fixed.Set(hardEnd)
				}
				return answered
			})
			retry := secrets.NewRetry(metrics.New())
			retry.Sleep = func(context.Context, time.Duration) error {
				if releasing.Load() && row.endDuringRetry {
					fixed.Set(hardEnd)
				}
				return nil
			}
			app := secrets.GitHubApp{Base: service.URL(), Retry: retry}
			m.Minters = map[string]TypeMinter{policy.TypeGitHubApp: {Mint: app.Mint, Metadata: app.Metadata}}
			_, grant := grantOf(t, m, enrollment, key, "read the App's installations", name)
			before := len(stand.Calls())
			if row.endDuringRetry {
				stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensFailOnce})
			}
			releasing.Store(true)
			release, err := m.Values(t.Context(), grant, enrollment, ReleaseCall{})
			calls := stand.Calls()[before:]
			var got []string
			for _, call := range calls {
				got = append(got, call.Method+" "+call.Path)
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("provider requests = %q, want %q (release error %v)", got, row.want, err)
			}
			if !errors.Is(err, ErrGrantNotLive) || len(release.Values) != 0 || len(grantUsedDetails(t, m, grant)) != 0 {
				t.Fatalf("release returned %d values and %v, want ErrGrantNotLive without values or a grant.used row", len(release.Values), err)
			}
			if row.endDuringRetry && calls[1].Status != http.StatusServiceUnavailable {
				t.Fatalf("first token request answered %d, want a retryable outage", calls[1].Status)
			}
			if row.endAfter == first && (calls[1].Status != http.StatusCreated || calls[2].Status != http.StatusNoContent || calls[2].Installation != 41) {
				t.Fatalf("token POST answered %d, DELETE answered %d for installation %d, want 201 and 204 for installation 41", calls[1].Status, calls[2].Status, calls[2].Installation)
			}
		})
	}
}

func testOrdinaryReleaseRetriesWhenItsLegacyScopeMintEnds(t *testing.T) {
	t.Parallel()
	const name = "APP_KEY"
	start := time.Now()
	hardEnd := start.Add(time.Second)
	fixed := clocktest.New(start)
	m, _, _, _ := newAppFixture(t, name)
	m.Clock = fixed
	m.Persons.Persons = &podperson.Persons{Now: fixed.Now}
	legacy := withLegacyOwnerDeadline(t.Context(), hardEnd)
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 41}})
	service.AnswerWith(stand.Answer)
	stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensFailOnce})
	waitingToRetry, continueRetry := make(chan struct{}), make(chan struct{})
	retry := secrets.NewRetry(metrics.New())
	retry.Sleep = func(ctx context.Context, _ time.Duration) error {
		close(waitingToRetry)
		select {
		case <-continueRetry:
			return nil
		case <-t.Context().Done():
			return ctx.Err()
		}
	}
	app := secrets.GitHubApp{Base: service.URL(), Retry: retry}
	scope := &secrets.GitHubScope{Value: "token", Accounts: []string{"acme"}, Permissions: map[string]string{"metadata": "read"}}
	request := secrets.MintRequest{Type: policy.TypeGitHubApp, Name: name, Source: name, Value: policytest.TypeValue(policy.TypeGitHubApp), GitHub: scope}
	key, ok := scopeKeyOf(request.Type, request.Source, request.Value, scope)
	if !ok {
		t.Fatal("the fixture's GitHub token does not use a shared scope")
	}
	type releaseResult struct {
		value string
		err   error
	}
	mint := func(ctx context.Context, result chan<- releaseResult) {
		value, _, err := m.mintWith(ctx, app.Mint, name, request, scope, "1", true)
		result <- releaseResult{value.Value, err}
	}
	old, ordinary := make(chan releaseResult, 1), make(chan releaseResult, 1)
	go mint(legacy, old)
	testwait.Receive(t, "the legacy mint to wait after its failed send", waitingToRetry)
	go mint(t.Context(), ordinary)
	testwait.Until(t, "the ordinary release to join the legacy scope mint", func() (int, bool) {
		m.scopeTokens.mu.Lock()
		defer m.scopeTokens.mu.Unlock()
		if fill := m.scopeTokens.fills[key]; fill != nil {
			return fill.waiters, fill.waiters == 1
		}
		return 0, false
	})
	fixed.Set(hardEnd)
	close(continueRetry)
	oldResult := testwait.Receive(t, "the legacy release to return", old)
	ordinaryResult := testwait.Receive(t, "the ordinary release to return", ordinary)
	var requests []string
	for _, call := range stand.Calls() {
		requests = append(requests, call.Method+" "+call.Path)
	}
	want := []string{"GET /app/installations", "POST /app/installations/41/access_tokens", "GET /app/installations", "POST /app/installations/41/access_tokens"}
	if !slices.Equal(requests, want) || !errors.Is(oldResult.err, ErrGrantNotLive) || oldResult.value != "" || ordinaryResult.err != nil || ordinaryResult.value == "" {
		t.Fatalf("provider requests %q, legacy has value %t and error %v, ordinary has value %t and error %v; want refused legacy and a new ordinary mint", requests, oldResult.value != "", oldResult.err, ordinaryResult.value != "", ordinaryResult.err)
	}
}

// TestAReleaseInFlightLeavesItsPodToTakeItsClaimsHandOver: when a pod of a Legion claim ends while
// another pod of the claim is live, the end hands what the ended pod held to the live one (enroll's
// handOver), and passes over a live pod whose row another transaction holds. A release's last steps
// (awaitGrantWriters, auditGrantUsed) must not be such a holder, or every pod in the middle of a
// release is passed over and the ended pod's grants wait on a dead row for the carry sweep to revoke.
// Pod B's real release of its own grant is held in its wait for writers of B's grant row
// (awaitGrantWriters), behind such a writer, while the
// sweep ends pod A of the same claim, whose lease lapsed: the sweep hands A's grant to B, and B's
// release then answers its value.
//
// Control, in the test: with no release in flight, the same sweep hands A's grant to B, so the
// claim is one a hand-over reaches.
func TestAReleaseInFlightLeavesItsPodToTakeItsClaimsHandOver(t *testing.T) {
	t.Parallel()
	for _, inFlight := range []bool{false, true} {
		name := "nothing in flight"
		if inFlight {
			name = "a release in flight on pod B"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			m, b, keyB, _ := newFixture(t)
			_, bGrant := grantOf(t, m, b, keyB, "deploy the worker", "AUTO_TOKEN")
			a, keyA := newEnrollment(t, m.Store, "session", "pod-a-"+t.Name(), new(fixtureOperator), nil)
			_, aGrant := grantOf(t, m, a, keyA, "deploy the worker", "AUTO_TOKEN")
			if _, err := m.Store.Pool.Exec(ctx, `update enrollments set owner='claim:legion-acme-acme-12-planner',
				carry_principal='account:system:serviceaccount:legion:legion-worker', session_id='planner-'||id::text
				where id = any($1::uuid[])`, []string{a, b}); err != nil {
				t.Fatalf("make pods A and B two pods of one claim: %v", err)
			}
			if _, err := m.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 minute' where id=$1`, a); err != nil {
				t.Fatalf("lapse pod A's lease: %v", err)
			}
			type answer struct {
				values int
				err    error
			}
			released := make(chan answer, 1)
			var writer pgx.Tx
			if inFlight {
				var err error
				if writer, err = m.Store.Pool.Begin(ctx); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
				if _, err := writer.Exec(ctx, `select 1 from grants where id=$1 for no key update`, bGrant); err != nil {
					t.Fatalf("hold pod B's grant row as a writer of it does: %v", err)
				}
				go func() {
					release, err := m.Values(ctx, bGrant, b, ReleaseCall{})
					released <- answer{len(release.Values), err}
				}()
				pid := writer.Conn().PgConn().PID()
				var early answer
				if waiting := testwait.Until(t, "pod B's release to wait behind its grant's writer, or answer", func() (bool, bool) {
					select {
					case early = <-released:
						return false, true
					default:
					}
					return true, len(storetest.LockWaitersBehind(t, m.Store.Pool, pid)) > 0
				}); !waiting {
					t.Fatalf("pod B's release answered %d values, %v while its grant's writer held the row; want it to wait in its last check", early.values, early.err)
				}
			}
			ended, err := enrollments(t, m.Store).EndLapsed(ctx)
			if err != nil || len(ended) != 1 || ended[0].ID != a || ended[0].Dormant || ended[0].HandedTo != b {
				t.Fatalf("EndLapsed = %+v, %v; want pod A %s ended, not dormant, handed to pod B %s", ended, err, a, b)
			}
			var holder string
			if err := m.Store.Pool.QueryRow(ctx, `select enrollment_id::text from grants where id=$1`, aGrant).Scan(&holder); err != nil || holder != b {
				t.Fatalf("pod A's grant %s hangs off %q (%v), want pod B's %s", aGrant, holder, err, b)
			}
			if !inFlight {
				return
			}
			select {
			case got := <-released:
				t.Fatalf("pod B's release answered %d values, %v before its grant's writer let go; want it in flight through the sweep", got.values, got.err)
			default:
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("commit the writer of pod B's grant: %v", err)
			}
			if got := testwait.Receive(t, "pod B's release to answer", released); got.err != nil || got.values != 1 {
				t.Fatalf("pod B's release = %d values, %v; want its one value", got.values, got.err)
			}
		})
	}
}

func testLegacyCutoffReleasesTheUnsentGoogleReservation(t *testing.T) {
	const name = "AUTO_TOKEN"
	const account = "fixture@example.com"
	const grant = "280e5e05-cbec-4a6c-934e-080769b9fae1"
	for _, route := range []struct {
		name  string
		rules proxyrules.Rules
	}{
		{name: "direct"},
		{name: "initial Airlock", rules: bound(rule(name, "example"))},
	} {
		t.Run(route.name, func(t *testing.T) {
			ctx := t.Context()
			m, _, _, _ := newPlaceholderFixture(t, route.rules)
			set := *m.Policy.Get()
			secret := set.Secrets[name]
			secret.GoogleAccount, secret.OneLiveToken = account, true
			set.Secrets = map[string]policy.Secret{name: secret}
			bound := set.ProxyRules().Lookup(name) != nil
			if bound != (len(route.rules.Names) != 0) {
				t.Fatal("the fixture did not select the requested release path")
			}
			reservationPresent := func() bool {
				t.Helper()
				var present bool
				if err := m.Store.Pool.QueryRow(ctx, `select exists(select from google_account_live_tokens where account=$1 and grant_id=$2)`, account, grant).Scan(&present); err != nil {
					t.Fatalf("read the Google reservation: %v", err)
				}
				return present
			}
			start := time.Now()
			hardEnd := start.Add(time.Minute)
			var reserved bool
			m.Persons.Persons = &podperson.Persons{Now: func() time.Time {
				if reservationPresent() {
					reserved = true
					return hardEnd
				}
				return start
			}}
			checked := grantRelease{set: &set, granted: []requestedSecret{{name: name}}}
			read, err := m.readRelease(ctx, grant, checked, releaseRead{legacyUntil: hardEnd})
			if !reserved || len(read) != 0 || !errors.Is(err, ErrGrantNotLive) {
				t.Fatalf("release reserved a Google token = %t, returned %d values and %v; want a reservation followed by cutoff", reserved, len(read), err)
			}
			if reservationPresent() {
				t.Fatal("the legacy cutoff left a Google reservation for a mint that never started")
			}
		})
	}
}

type legacySpendProof func(context.Context, string) (identity.PodClaims, error)

func (verify legacySpendProof) Verify(ctx context.Context, token string) (identity.PodClaims, error) {
	return verify(ctx, token)
}

func (legacySpendProof) VerifyAccount(context.Context, string) (identity.AccountClaims, error) {
	return identity.AccountClaims{}, errors.New("account verification is outside this spend fixture")
}

func TestHeldLegacyPodProofChecksOriginalPod(t *testing.T) {
	t.Parallel()
	const (
		issuer       = "https://central.issuer.example"
		roster       = "engineering@example.com"
		account      = "system:serviceaccount:engineering:agent-session"
		podName      = "original-legacy-pod"
		podUID       = "original-pod-uid"
		podProof     = "original-pod-proof"
		audience     = "legacy-pod-audience"
		workerReader = "fixture-worker-reader"
		name         = "HELD_KEY"
		value        = "held-value"
	)
	start := time.Now()
	cutover := start.Add(-time.Hour)
	hardEnd := cutover.Add(7 * 24 * time.Hour)
	fixed := clocktest.New(start)
	var state atomic.Int32
	var reads atomic.Int32
	var atRead atomic.Pointer[func(context.Context)]
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+workerReader {
			t.Error("worker request did not use the broker's existing reader")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/apis/authentication.k8s.io/v1/tokenreviews":
			var check struct {
				Spec struct {
					Token     string   `json:"token"`
					Audiences []string `json:"audiences"`
				} `json:"spec"`
			}
			if err := json.NewDecoder(r.Body).Decode(&check); err != nil || check.Spec.Token != podProof || !slices.Equal(check.Spec.Audiences, []string{audience}) {
				t.Error("worker received the wrong TokenReview proof or audience")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "TokenReview", "status": map[string]any{
				"authenticated": true, "audiences": []string{audience}, "user": map[string]any{
					"username": account, "extra": map[string][]string{
						"authentication.kubernetes.io/pod-name": {podName}, "authentication.kubernetes.io/pod-uid": {podUID},
					},
				},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/engineering/pods/"+podName:
			reads.Add(1)
			if hook := atRead.Load(); hook != nil {
				(*hook)(r.Context())
			}
			metadata := map[string]string{"name": podName, "namespace": "engineering", "uid": podUID}
			switch state.Load() {
			case 1:
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"kind": "Status", "reason": "NotFound"})
				return
			case 2:
				metadata["uid"] = "replacement-pod-uid"
			case 3:
				metadata["deletionTimestamp"] = start.UTC().Format(time.RFC3339Nano)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Pod", "metadata": metadata, "status": map[string]string{"phase": "Running"}})
		default:
			t.Errorf("unexpected worker request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(worker.Close)
	m, _, _, _ := newPlaceholderFixture(t, bound(rule(name, "example")))
	m.Clock = fixed
	capture := captureRecords(m)
	m.Issuers = []oidc.NamedIssuer{{Name: "central", URL: issuer}}
	groups := groupstest.New()
	groups.Set(roster, fixtureOperator)
	m.Persons.Store, m.Persons.Issuers = m.Store, m.Issuers
	m.Persons.Pod = legacySpendProof(func(_ context.Context, token string) (identity.PodClaims, error) {
		if token != podProof {
			return identity.PodClaims{}, errors.New("unexpected projected token")
		}
		return identity.PodClaims{Issuer: "central", Subject: account, PodUID: podUID}, nil
	})
	m.Persons.Persons = &podperson.Persons{
		Issuer: "central", Audiences: []string{audience}, Rosters: map[string]string{"engineering": roster},
		Domain: "example.com", Groups: groups, Now: fixed.Now,
		Workers: map[string]podperson.ManagedWorker{"central": {
			Settings: podperson.ManagedSettings{Namespaces: []string{"engineering"}, LegacyOwnerLabelCutover: &cutover},
			Worker:   &podperson.APIServer{URL: worker.URL, HTTP: worker.Client(), Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: workerReader})},
		}},
	}
	pod := personPod{person: fixtureOperator, service: podperson.LoginService, account: account}
	enrollment, key := pod.enrollAs(t, m.Store, podUID, issuer)
	if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set legacy_pod_created_at=$2 where id=$1`, enrollment, cutover.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	retag(t, m, policytest.Secret(name, fixtureOperator, policy.TierAgent, value))
	_, grant := grantOf(t, m, enrollment, key, "read the held key", name)
	held, err := m.Values(t.Context(), grant, enrollment, ReleaseCall{})
	if err != nil || held.Airlock == nil || held.Airlock.ProxyPassword == "" || len(held.Values) != 0 {
		t.Fatalf("the held grant did not give the legacy client its Airlock placeholder: %v", err)
	}
	password := held.Airlock.ProxyPassword
	proved := WithAirlockPodToken(t.Context(), podProof)
	for podState, description := range []string{"original", "missing", "same name replacement", "deleting"} {
		t.Run(description, func(t *testing.T) {
			state.Store(int32(podState))
			conn, connErr := m.AirlockConnection(proved, password)
			values, _, cacheErr := m.AirlockValues(proved, grant)
			release, releaseErr := m.Values(t.Context(), grant, enrollment, ReleaseCall{PodToken: podProof})
			if podState == 0 {
				if connErr != nil || conn.GrantID != grant || !conn.LegacyOwnerUntil.Equal(hardEnd) || conn.RequirePodProof {
					t.Errorf("current Pod connection: grant %q, deadline %v, proof required %t, error %v", conn.GrantID, conn.LegacyOwnerUntil, conn.RequirePodProof, connErr)
				}
				if cacheErr != nil || values[name].Slots[SlotValue] != value {
					t.Errorf("current Pod cache fill did not obtain the value: %v", cacheErr)
				}
				if releaseErr != nil || release.Airlock == nil || len(release.Values) != 0 {
					t.Errorf("current Pod release did not hand out only placeholders: %v", releaseErr)
				}
				return
			}
			if !errors.Is(connErr, ErrGrantNotLive) || conn.GrantID != "" {
				t.Errorf("connection admitted the %s Pod: %v", description, connErr)
			}
			if !errors.Is(cacheErr, ErrGrantNotLive) || len(values) != 0 {
				t.Errorf("cache fill admitted the %s Pod: %v", description, cacheErr)
			}
			if !errors.Is(releaseErr, ErrGrantNotLive) || release.Airlock != nil || len(release.Values) != 0 {
				t.Errorf("direct release admitted the %s Pod: %v", description, releaseErr)
			}
		})
	}
	before := reads.Load()
	if conn, err := m.AirlockConnection(t.Context(), password); err != nil || conn.GrantID != grant || reads.Load() != before {
		t.Errorf("legacy connection without proof before the cutoff returned %q, %v, or performed a Pod lookup", conn.GrantID, err)
	}
	fixed.Set(hardEnd)
	if _, err := m.AirlockConnection(t.Context(), password); !errors.Is(err, ErrGrantNotLive) || reads.Load() != before {
		t.Errorf("legacy connection without proof at the cutoff returned %v or performed a Pod lookup", err)
	}

	t.Run("audit wait", func(t *testing.T) {
		const directName = "SESSION_LOGIN"
		const token = "fixture-access-token"
		fixed.Set(start)
		state.Store(0)
		retag(t, m,
			policytest.TypeSecret(name, fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret(directName, fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
		)
		_, grant := grantOf(t, m, enrollment, key, "read the session and proxy logins", name, directName)
		type answer struct {
			release Release
			cache   map[string]AirlockSecret
			version string
			err     error
		}
		for _, route := range []string{"direct", "cache"} {
			t.Run(route, func(t *testing.T) {
				for _, tc := range []struct {
					name        string
					podState    int32
					beforeAudit bool
					proofless   bool
					wantLive    bool
				}{
					{name: "original", wantLive: true},
					{name: "replacement before audit", podState: 2, beforeAudit: true},
					{name: "replacement during audit", podState: 2},
					{name: "deletion during audit", podState: 3},
					{name: "proofless cutoff during audit", proofless: true},
				} {
					t.Run(tc.name, func(t *testing.T) {
						fixed.Set(start)
						state.Store(0)
						lookups := reads.Load()
						audited := len(grantUsedDetails(t, m, grant))
						proof := podProof
						if tc.proofless {
							proof = ""
						}
						mintName := directName
						if route == "cache" {
							mintName = name
						}
						var minted, givenBack, wrongGiveBack atomic.Int32
						m.Minters[policy.TypeGoogleLogin] = TypeMinter{
							Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
								if req.Name != mintName {
									return secrets.Minted{}, errors.New("mint reached the wrong secret for this release")
								}
								minted.Add(1)
								if tc.beforeAudit {
									state.Store(tc.podState)
								}
								return secrets.Minted{Value: token}, nil
							},
							Metadata: func(context.Context, secrets.MintRequest) (secrets.Metadata, error) {
								return secrets.Metadata{}, nil
							},
						}
						m.GiveBacks = map[string]GiveBack{policy.TypeGoogleLogin: func(_ context.Context, name, value, _ string) {
							givenBack.Add(1)
							if name != mintName || value != token {
								wrongGiveBack.Add(1)
							}
						}}
						run := func(ctx context.Context) answer {
							if route == "cache" {
								values, version, err := m.AirlockValues(WithAirlockPodToken(ctx, proof), grant)
								return answer{cache: values, version: version, err: err}
							}
							release, err := m.Values(ctx, grant, enrollment, ReleaseCall{PodToken: proof})
							return answer{release: release, err: err}
						}
						var got answer
						if tc.beforeAudit {
							got = run(t.Context())
						} else {
							tx, err := m.Store.Pool.Begin(t.Context())
							if err != nil {
								t.Fatal(err)
							}
							defer tx.Rollback(context.Background())
							if _, err := tx.Exec(t.Context(), `select 1 from grants where id=$1 for no key update`, grant); err != nil {
								t.Fatalf("hold the grant row for the audit: %v", err)
							}
							pid := tx.Conn().PgConn().PID()
							ctx, cancel := context.WithCancel(t.Context())
							defer cancel()
							done := make(chan answer, 1)
							go func() { done <- run(ctx) }()
							early := testwait.Until(t, "the release to wait for its audit grant lock or return", func() (*answer, bool) {
								select {
								case result := <-done:
									return &result, true
								default:
								}
								waiters := storetest.LockWaitersBehind(t, m.Store.Pool, pid)
								if len(waiters) == 0 {
									return nil, false
								}
								var inAudit bool
								if err := m.Store.Pool.QueryRow(t.Context(), `select exists (
									select 1 from pg_stat_activity where pid=any($1) and query=$2
								)`, waiters, `select 1 from grants where id=$1 for share`).Scan(&inAudit); err != nil {
									t.Fatalf("identify the release statement waiting for the grant: %v", err)
								}
								if !inAudit {
									t.Fatal("the release waited for the grant row before reaching auditGrantUsed")
								}
								return nil, true
							})
							if early != nil {
								t.Fatalf("the release returned before waiting in auditGrantUsed: %v", early.err)
							}
							if tc.proofless {
								fixed.Set(hardEnd)
							} else {
								if reads.Load() == lookups {
									t.Fatal("auditGrantUsed began before the worker observed the original Pod")
								}
								state.Store(tc.podState)
							}
							if err := tx.Commit(t.Context()); err != nil {
								t.Fatalf("release the audit grant lock: %v", err)
							}
							got = testwait.Receive(t, "the release to return after its audit wait", done)
						}
						m.WaitGiveBacks()
						rows := len(grantUsedDetails(t, m, grant)) - audited
						if tc.wantLive {
							if got.err != nil || rows != 1 {
								t.Errorf("original Pod release returned %v and wrote %d grant.used rows; want success and one row", got.err, rows)
							}
							if route == "cache" {
								if len(got.cache) != 1 || got.cache[name].Slots[SlotValue] != token || got.version == "" {
									t.Error("original Pod did not receive the minted cache value and policy version")
								}
							} else {
								airlock := got.release.Airlock
								if len(got.release.Values) != 1 || got.release.Values[directName] != token || airlock == nil || airlock.ProxyPassword == "" || airlock.Names[name].Slots[SlotValue] == "" || airlock.Names[name].Slots[SlotValue] == token {
									t.Error("original Pod did not receive the direct value and the Airlock placeholder")
								}
							}
							if minted.Load() != 1 || givenBack.Load() != 0 {
								t.Errorf("original Pod minted %d values and gave back %d; want one mint and no give-back", minted.Load(), givenBack.Load())
							}
							return
						}
						if !errors.Is(got.err, ErrGrantNotLive) || len(got.release.Values) != 0 || got.release.Airlock != nil || len(got.cache) != 0 || got.version != "" {
							t.Errorf("release returned %v, %d direct values, placeholders=%t, %d cache values, version=%t; want ErrGrantNotLive and no release", got.err, len(got.release.Values), got.release.Airlock != nil, len(got.cache), got.version != "")
						}
						if minted.Load() != 1 || givenBack.Load() != 1 || wrongGiveBack.Load() != 0 {
							t.Errorf("refused release minted %d values and gave back %d (%d unexpected); want its one mint given back", minted.Load(), givenBack.Load(), wrongGiveBack.Load())
						}
						if tc.beforeAudit && rows != 0 {
							t.Errorf("release refused before audit wrote %d grant.used rows; want none", rows)
						}
						if tc.proofless && reads.Load() != lookups {
							t.Error("proofless legacy release performed a Pod lookup")
						}
					})
				}
			})
		}
	})
	t.Run("grant end during the final recipient read", func(t *testing.T) {
		const token = "fixture-access-token"
		type answer struct {
			release Release
			cache   map[string]AirlockSecret
			version string
			err     error
		}
		revoke := `update grants set revoked_at=now(), revoked_by='human:` + fixtureOperator + `' where id=$1`
		expire := `update grants set expires_at=now()-interval '1 second' where id=$1`
		revokeEnrollment := `update enrollments set revoked_at=now() where id=$1`
		lapseLease := `update enrollments set lease_expires_at=now()-interval '1 hour' where id=$1`
		lockForUpdate := `select 1 from grants where id=$1 for update`
		lockForNoKeyUpdate := `select 1 from grants where id=$1 for no key update`
		cases := []struct {
			name, route, companion, statement, lock string
			enrollment, rollback                    bool
		}{
			{"direct revoke", "direct", "REVOKED_DIRECT_LOGIN", revoke, "", false, false},
			{"direct expiry", "direct", "EXPIRED_DIRECT_LOGIN", expire, "", false, false},
			{"cache revoke", "cache", "REVOKED_CACHE_LOGIN", revoke, "", false, false},
			{"cache expiry", "cache", "EXPIRED_CACHE_LOGIN", expire, "", false, false},
			{"direct enrollment revoke", "direct", "REVOKED_ENROLLMENT_DIRECT_LOGIN", revokeEnrollment, "", true, false},
			{"direct lease lapse", "direct", "LAPSED_LEASE_DIRECT_LOGIN", lapseLease, "", true, false},
			{"cache enrollment revoke", "cache", "REVOKED_ENROLLMENT_CACHE_LOGIN", revokeEnrollment, "", true, false},
			{"cache lease lapse", "cache", "LAPSED_LEASE_CACHE_LOGIN", lapseLease, "", true, false},
			{"direct revoke in flight", "direct", "INFLIGHT_REVOKE_DIRECT_LOGIN", revoke, lockForUpdate, false, false},
			{"cache revoke in flight", "cache", "INFLIGHT_REVOKE_CACHE_LOGIN", revoke, lockForUpdate, false, false},
			{"direct enrollment end in flight", "direct", "INFLIGHT_ENROLLMENT_END_DIRECT_LOGIN", revokeEnrollment, lockForNoKeyUpdate, true, false},
			{"cache enrollment end in flight", "cache", "INFLIGHT_ENROLLMENT_END_CACHE_LOGIN", revokeEnrollment, lockForNoKeyUpdate, true, false},
			{"direct revoke rolled back", "direct", "ROLLBACK_REVOKE_DIRECT_LOGIN", revoke, lockForUpdate, false, true},
			{"cache revoke rolled back", "cache", "ROLLBACK_REVOKE_CACHE_LOGIN", revoke, lockForUpdate, false, true},
			{"direct enrollment end rolled back", "direct", "ROLLBACK_ENROLLMENT_END_DIRECT_LOGIN", revokeEnrollment, lockForNoKeyUpdate, true, true},
			{"cache enrollment end rolled back", "cache", "ROLLBACK_ENROLLMENT_END_CACHE_LOGIN", revokeEnrollment, lockForNoKeyUpdate, true, true},
		}
		retag(t, m,
			policytest.TypeSecret(name, fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("REVOKED_DIRECT_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("EXPIRED_DIRECT_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("REVOKED_CACHE_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("EXPIRED_CACHE_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("REVOKED_ENROLLMENT_DIRECT_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("LAPSED_LEASE_DIRECT_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("REVOKED_ENROLLMENT_CACHE_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("LAPSED_LEASE_CACHE_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("INFLIGHT_REVOKE_DIRECT_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("INFLIGHT_REVOKE_CACHE_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("INFLIGHT_ENROLLMENT_END_DIRECT_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("INFLIGHT_ENROLLMENT_END_CACHE_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("ROLLBACK_REVOKE_DIRECT_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("ROLLBACK_REVOKE_CACHE_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("ROLLBACK_ENROLLMENT_END_DIRECT_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			policytest.TypeSecret("ROLLBACK_ENROLLMENT_END_CACHE_LOGIN", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
		)
		minters, giveBacks := m.Minters[policy.TypeGoogleLogin], m.GiveBacks
		t.Cleanup(func() { m.Minters[policy.TypeGoogleLogin], m.GiveBacks = minters, giveBacks })
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fixed.Set(start)
				state.Store(0)
				_, ending := grantOf(t, m, enrollment, key, "read the session and proxy logins", name, tc.companion)
				target := ending
				if tc.enrollment {
					target = enrollment
					var revokedAt, lease *time.Time
					if err := m.Store.Pool.QueryRow(t.Context(), `select revoked_at, lease_expires_at from enrollments where id=$1`, enrollment).Scan(&revokedAt, &lease); err != nil {
						t.Fatalf("read the enrollment before it ends: %v", err)
					}
					t.Cleanup(func() {
						if _, err := m.Store.Pool.Exec(context.Background(), `update enrollments set revoked_at=$2, lease_expires_at=$3 where id=$1`, enrollment, revokedAt, lease); err != nil {
							t.Errorf("restore the enrollment: %v", err)
						}
					})
				}
				mintName := tc.companion
				if tc.route == "cache" {
					mintName = name
				}
				var minted, givenBack, wrongGiveBack atomic.Int32
				m.Minters[policy.TypeGoogleLogin] = TypeMinter{
					Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
						if req.Name != mintName {
							return secrets.Minted{}, errors.New("mint reached the wrong secret for this release")
						}
						minted.Add(1)
						return secrets.Minted{Value: token}, nil
					},
					Metadata: func(context.Context, secrets.MintRequest) (secrets.Metadata, error) {
						return secrets.Metadata{}, nil
					},
				}
				m.GiveBacks = map[string]GiveBack{policy.TypeGoogleLogin: func(_ context.Context, name, value, _ string) {
					givenBack.Add(1)
					if name != mintName || value != token {
						wrongGiveBack.Add(1)
					}
				}}
				var ended atomic.Bool
				var afterMint, finalRead atomic.Int32
				held := make(chan pgx.Tx, 1)
				endAtFinalRead := func(ctx context.Context) {
					if minted.Load() == 0 || afterMint.Add(1) != 2 {
						return
					}
					finalRead.Store(reads.Load())
					ended.Store(true)
					if tc.lock == "" {
						if _, err := m.Store.Pool.Exec(ctx, tc.statement, target); err != nil {
							t.Errorf("end the grant during the final recipient read: %v", err)
						}
						return
					}
					tx, err := m.Store.Pool.Begin(context.Background())
					if err != nil {
						t.Errorf("open the writer during the final recipient read: %v", err)
						return
					}
					t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
					if _, err := tx.Exec(ctx, tc.lock, ending); err != nil {
						t.Errorf("lock the grant during the final recipient read: %v", err)
						return
					}
					if _, err := tx.Exec(ctx, tc.statement, target); err != nil {
						t.Errorf("end the grant during the final recipient read: %v", err)
						return
					}
					held <- tx
				}
				atRead.Store(&endAtFinalRead)
				defer atRead.Store(nil)
				done := make(chan answer, 1)
				go func() {
					if tc.route == "cache" {
						values, version, err := m.AirlockValues(WithAirlockPodToken(t.Context(), podProof), ending)
						done <- answer{cache: values, version: version, err: err}
						return
					}
					release, err := m.Values(t.Context(), ending, enrollment, ReleaseCall{PodToken: podProof})
					done <- answer{release: release, err: err}
				}()
				var got answer
				waited := false
				select {
				case tx := <-held:
					pid := tx.Conn().PgConn().PID()
					var early *answer
					waited = testwait.Until(t, "the release to wait behind the open writer, or answer", func() (bool, bool) {
						select {
						case a := <-done:
							early = &a
							return false, true
						default:
						}
						return true, len(storetest.LockWaitersBehind(t, m.Store.Pool, pid)) > 0
					})
					finish := tx.Commit
					if tc.rollback {
						finish = tx.Rollback
					}
					if err := finish(t.Context()); err != nil {
						t.Fatalf("end the open writer: %v", err)
					}
					if early != nil {
						got = *early
					} else {
						got = testwait.Receive(t, "the release to answer after the open writer committed", done)
					}
				case got = <-done:
				}
				m.WaitGiveBacks()
				if !ended.Load() {
					t.Fatalf("the second recipient read after the mint never came: %v", got.err)
				}
				if tc.lock != "" && !waited {
					t.Fatalf("release after the %s answered %v before it waited behind the open writer; want it to wait until the writer ends", tc.name, got.err)
				}
				if tc.rollback {
					if reads.Load() != finalRead.Load()+2 {
						t.Errorf("the release read the Pod %d times after the writer it waited for rolled back; want two fresh recipient checks, one before its audit and one after its commit", reads.Load()-finalRead.Load())
					}
					if tc.route == "cache" {
						if got.err != nil || len(got.cache) != 1 || got.cache[name].Slots[SlotValue] != token || got.version == "" {
							t.Errorf("cache fill after the %s returned %v, %d cache values, version=%t; want the minted value and its policy version", tc.name, got.err, len(got.cache), got.version != "")
						}
					} else if got.err != nil || len(got.release.Values) != 1 || got.release.Values[tc.companion] != token || got.release.Airlock == nil {
						t.Errorf("release after the %s returned %v, %d direct values, placeholders=%t; want the minted value and the Airlock placeholder", tc.name, got.err, len(got.release.Values), got.release.Airlock != nil)
					}
					if minted.Load() != 1 || givenBack.Load() != 0 {
						t.Errorf("release after the %s minted %d values and gave back %d; want one mint and no give-back", tc.name, minted.Load(), givenBack.Load())
					}
					if rows := len(grantUsedDetails(t, m, ending)); rows != 1 {
						t.Errorf("release after the %s wrote %d grant.used rows; want one", tc.name, rows)
					}
					released := 0
					for _, record := range releasedRecords(t, capture) {
						if record["grant"] == ending {
							released++
						}
					}
					if released != 1 {
						t.Errorf("release after the %s logged %d %q lines; want one", tc.name, released, ReleasedMessage)
					}
					return
				}
				if reads.Load() != finalRead.Load() {
					t.Errorf("the release read the Pod %d more times after the read that ended the grant; want that read to be its last", reads.Load()-finalRead.Load())
				}
				if !errors.Is(got.err, ErrGrantNotLive) || len(got.release.Values) != 0 || got.release.Airlock != nil || len(got.cache) != 0 || got.version != "" {
					t.Errorf("release after the %s returned %v, %d direct values, placeholders=%t, %d cache values, version=%t; want ErrGrantNotLive and no release", tc.name, got.err, len(got.release.Values), got.release.Airlock != nil, len(got.cache), got.version != "")
				}
				if minted.Load() != 1 || givenBack.Load() != 1 || wrongGiveBack.Load() != 0 {
					t.Errorf("refused release minted %d values and gave back %d (%d unexpected); want its one mint given back", minted.Load(), givenBack.Load(), wrongGiveBack.Load())
				}
				if rows := len(grantUsedDetails(t, m, ending)); rows != 0 {
					t.Errorf("refused release wrote %d grant.used rows; want none", rows)
				}
				logged := 0
				for _, record := range releasedRecords(t, capture) {
					if record["grant"] == ending {
						logged++
					}
				}
				if logged != 0 {
					t.Errorf("refused release logged %d %q lines; want none", logged, ReleasedMessage)
				}
			})
		}
	})
}

const legacyTokenPodProof = "original-pod-proof"

type legacyTokenScene struct {
	m                        *Machine
	fixed                    *clocktest.Fake
	hardEnd                  time.Time
	replaced                 atomic.Bool
	reads                    atomic.Int32
	givenBack, wrongGiveBack atomic.Int32
	afterRead                atomic.Pointer[func()]
	hardEndPassed            atomic.Pointer[func() bool]
	slow                     atomic.Bool
	panicAt                  atomic.Pointer[string]
	panicPID                 atomic.Uint32
	capture                  *logtest.Recorder
	enrollment, grant        string
}

const legacyTokenReleaseLabel = "release"

type legacyTokenAnswer struct {
	release Release
	err     error
}

type delayedWritesConn struct {
	net.Conn
	slow *atomic.Bool
}

func (c delayedWritesConn) Write(b []byte) (int, error) {
	if c.slow.Load() {
		testwait.Pause(15 * time.Millisecond)
	}
	return c.Conn.Write(b)
}

type queryPanics struct {
	at  *atomic.Pointer[string]
	pid *atomic.Uint32
}

func (q queryPanics) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if at := q.at.Load(); at != nil && strings.Contains(data.SQL, *at) && q.at.CompareAndSwap(at, nil) {
		q.pid.Store(conn.PgConn().PID())
		panic("the query tracer panics at " + *at)
	}
	return ctx
}

func (queryPanics) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func newLegacyTokenScene(t *testing.T, beforeAnswer func(int32), params ...string) *legacyTokenScene {
	t.Helper()
	const (
		issuer       = "https://central.issuer.example"
		roster       = "engineering@example.com"
		account      = "system:serviceaccount:engineering:agent-session"
		podName      = "original-legacy-pod"
		podUID       = "original-pod-uid"
		audience     = "legacy-pod-audience"
		workerReader = "fixture-worker-reader"
	)
	start := time.Now()
	cutover := start.Add(-time.Hour)
	s := &legacyTokenScene{fixed: clocktest.New(start), hardEnd: cutover.Add(7 * 24 * time.Hour)}
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+workerReader {
			t.Error("worker request did not use the broker's existing reader")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/apis/authentication.k8s.io/v1/tokenreviews":
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "TokenReview", "status": map[string]any{
				"authenticated": true, "audiences": []string{audience}, "user": map[string]any{
					"username": account, "extra": map[string][]string{
						"authentication.kubernetes.io/pod-name": {podName}, "authentication.kubernetes.io/pod-uid": {podUID},
					},
				},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/engineering/pods/"+podName:
			s.reads.Add(1)
			if hook := s.afterRead.Load(); hook != nil {
				(*hook)()
			}
			uid := podUID
			if s.replaced.Load() {
				uid = "replacement-pod-uid"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Pod", "metadata": map[string]string{"name": podName, "namespace": "engineering", "uid": uid}, "status": map[string]string{"phase": "Running"}})
		default:
			t.Errorf("unexpected worker request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(worker.Close)
	f := newSingleTokenFixture(t, true, false, beforeAnswer)
	if len(params) > 0 {
		f.url = storetest.URL(t, params...)
	}
	f.opts = append(f.opts, func(config *pgxpool.Config) {
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return delayedWritesConn{Conn: conn, slow: &s.slow}, nil
		}
		config.ConnConfig.Tracer = queryPanics{at: &s.panicAt, pid: &s.panicPID}
	})
	m := f.broker(t)
	s.m = m
	s.capture = captureRecords(m)
	m.GiveBacks = map[string]GiveBack{policy.TypeGoogleServiceAccount: func(_ context.Context, name, value, _ string) {
		s.givenBack.Add(1)
		if name != "GCP_FIRST" || value != "minted-1" {
			s.wrongGiveBack.Add(1)
		}
	}}
	m.Issuers = []oidc.NamedIssuer{{Name: "central", URL: issuer}}
	groups := groupstest.New()
	groups.Set(roster, fixtureOperator)
	m.Persons = &enroll.Service{}
	m.Persons.Store, m.Persons.Issuers = m.Store, m.Issuers
	m.Persons.Pod = legacySpendProof(func(_ context.Context, token string) (identity.PodClaims, error) {
		if token != legacyTokenPodProof {
			return identity.PodClaims{}, errors.New("unexpected projected token")
		}
		return identity.PodClaims{Issuer: "central", Subject: account, PodUID: podUID}, nil
	})
	m.Persons.Persons = &podperson.Persons{
		Issuer: "central", Audiences: []string{audience}, Rosters: map[string]string{"engineering": roster},
		Domain: "example.com", Groups: groups, Now: s.now,
		Workers: map[string]podperson.ManagedWorker{"central": {
			Settings: podperson.ManagedSettings{Namespaces: []string{"engineering"}, LegacyOwnerLabelCutover: &cutover},
			Worker:   &podperson.APIServer{URL: worker.URL, HTTP: worker.Client(), Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: workerReader})},
		}},
	}
	pod := personPod{person: fixtureOperator, service: podperson.LoginService, account: account}
	enrollment, key := pod.enrollAs(t, m.Store, podUID, issuer)
	if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set legacy_pod_created_at=$2 where id=$1`, enrollment, cutover.Add(-time.Hour)); err != nil {
		t.Fatalf("make the enrollment a legacy Pod's: %v", err)
	}
	s.enrollment = enrollment
	s.grant = approvedSingleTokenGrant(t, m, "GCP_FIRST", enrollment, fixtureOperator, key)
	return s
}

func (s *legacyTokenScene) now() time.Time {
	if passed := s.hardEndPassed.Load(); passed != nil && (*passed)() {
		return s.hardEnd
	}
	return s.fixed.Now()
}

func (s *legacyTokenScene) release(t *testing.T) <-chan legacyTokenAnswer {
	return s.releaseWith(t, ReleaseCall{PodToken: legacyTokenPodProof})
}

func (s *legacyTokenScene) releaseWith(t *testing.T, call ReleaseCall) <-chan legacyTokenAnswer {
	done := make(chan legacyTokenAnswer, 1)
	go pprof.Do(t.Context(), pprof.Labels(legacyTokenReleaseLabel, t.Name()), func(ctx context.Context) {
		release, err := s.m.Values(ctx, s.grant, s.enrollment, call)
		done <- legacyTokenAnswer{release, err}
	})
	return done
}

func (s *legacyTokenScene) conn(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), s.m.Store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open a connection outside the broker's pool: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func (s *legacyTokenScene) waitsBehind(t *testing.T, held <-chan pgx.Tx, done <-chan legacyTokenAnswer, what string) pgx.Tx {
	t.Helper()
	var tx pgx.Tx
	select {
	case tx = <-held:
	case got := <-done:
		t.Fatalf("the release answered %v before its mint held %s", got.err, what)
	}
	pid := tx.Conn().PgConn().PID()
	var early *legacyTokenAnswer
	if waited := testwait.Until(t, "the release to wait for "+what+", or answer", func() (bool, bool) {
		select {
		case a := <-done:
			early = &a
			return false, true
		default:
		}
		return true, len(storetest.LockWaitersBehind(t, s.m.Store.Pool, pid)) > 0
	}); !waited {
		t.Fatalf("the release answered %v before it waited for %s", early.err, what)
	}
	return tx
}

func (s *legacyTokenScene) left(t *testing.T) (rows, logged, tokens int, confirmed bool) {
	s.m.WaitGiveBacks()
	rows = len(grantUsedDetails(t, s.m, s.grant))
	for _, record := range releasedRecords(t, s.capture) {
		if record["grant"] == s.grant {
			logged++
		}
	}
	if err := s.m.Store.Pool.QueryRow(t.Context(), `select count(*), coalesce(bool_and(released), false) from google_account_live_tokens where account=$1`, singleTokenAccount).Scan(&tokens, &confirmed); err != nil {
		t.Fatalf("read the account's token records: %v", err)
	}
	return rows, logged, tokens, confirmed
}

func (s *legacyTokenScene) check(t *testing.T, got legacyTokenAnswer, refused bool, what string) {
	rows, logged, tokens, confirmed := s.left(t)
	if !refused {
		if got.err != nil || got.release.Values["GCP_FIRST"] != "minted-1" {
			t.Errorf("the original Pod's release after %s = %v, %v; want minted-1", what, got.release.Values, got.err)
		}
		if rows != 1 || logged != 1 || s.givenBack.Load() != 0 || tokens != 1 || !confirmed {
			t.Errorf("the original Pod's release after %s wrote %d grant.used rows, logged %d %q lines, gave back %d tokens and left %d token records (released %t); want one row, one line, no give-back and one released record", what, rows, logged, ReleasedMessage, s.givenBack.Load(), tokens, confirmed)
		}
		return
	}
	if !errors.Is(got.err, ErrGrantNotLive) || len(got.release.Values) != 0 {
		t.Errorf("release after %s = %v, %v; want ErrGrantNotLive and no value", what, got.release.Values, got.err)
	}
	if rows != 0 {
		t.Errorf("release refused after %s wrote %d grant.used rows; want none", what, rows)
	}
	if logged != 0 {
		t.Errorf("release refused after %s logged %d %q lines; want none", what, logged, ReleasedMessage)
	}
	if s.givenBack.Load() != 1 || s.wrongGiveBack.Load() != 0 || tokens != 0 {
		t.Errorf("release refused after %s gave back %d tokens (%d unexpected) and left %d token records; want its one token given back and none left", what, s.givenBack.Load(), s.wrongGiveBack.Load(), tokens)
	}
}

// TestATokenConfirmWaitChecksTheLegacyPodAgain: a legacy Pod's release of a one-live-token name
// mints its token while another transaction holds the account's reservation row, so the release's
// confirmation of that token waits for the row. While the release waits, its original Pod is
// replaced by one of the same name, or the legacy owner's hard deadline passes, and the grant and
// its lease stay live. Once the row is free, the release answers ErrGrantNotLive, writes no
// grant.used row, logs no released line, gives the token back and clears the reservation. The
// control's Pod stays the original, and its release hands the token over once the row is free.
func TestATokenConfirmWaitChecksTheLegacyPodAgain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name              string
		replace, deadline bool
	}{
		{name: "original pod"},
		{name: "same name replacement", replace: true},
		{name: "legacy hard deadline", deadline: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var s *legacyTokenScene
			held := make(chan pgx.Tx, 1)
			s = newLegacyTokenScene(t, func(n int32) {
				if n != 1 {
					return
				}
				ctx := context.Background()
				tx, err := s.m.Store.Pool.Begin(ctx)
				if err != nil {
					t.Errorf("open the reservation's holder: %v", err)
					return
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				if _, err := tx.Exec(ctx, `select 1 from google_account_live_tokens where account=$1 for update`, singleTokenAccount); err != nil {
					t.Errorf("hold the reservation: %v", err)
					return
				}
				held <- tx
			})
			done := s.release(t)
			tx := s.waitsBehind(t, held, done, "the held reservation")
			lookups := s.reads.Load()
			switch {
			case c.replace:
				s.replaced.Store(true)
			case c.deadline:
				s.fixed.Set(s.hardEnd)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatalf("free the reservation: %v", err)
			}
			got := testwait.Receive(t, "the release to answer once the reservation is free", done)
			s.check(t, got, c.replace || c.deadline, "the "+c.name+" during its token confirmation")
			if c.replace && s.reads.Load() == lookups {
				t.Error("the release refused the replacement Pod without reading the Pod after its wait")
			}
		})
	}
}

// TestTheReleaseAuditWaitsForNoLockAfterItsLastCheck: a legacy Pod's release of a one-live-token
// name mints its token, and its audit transaction then meets a table lock that another transaction
// holds:
//   - a SHARE lock of the account token table, which the release's lock of the token's row
//     passes and its confirmation's update does not, while the grant ends;
//   - a SHARE lock of the audit table, which its grant.used insert does not pass, while the Pod
//     stays the original, is replaced by one of the same name, or the legacy owner's hard deadline
//     passes.
//
// The release waits for that lock holding no lock of the grants table or the policy head, so
// outside its audit transaction, and then reads the grant, the Pod and the deadline again: the
// original Pod's release hands the token over once the lock is free, and every other one answers
// ErrGrantNotLive, writes no grant.used row, logs no released line, gives the token back and
// clears the reservation. In the fifth row no lock is held: the token's confirmation runs on until
// the grant has ended, and the release refuses the same way, since grant.used is written only while
// the grant is live. In the two pool rows the broker's pool has no free connection once the release
// has read the Pod for the last time, while the legacy owner's hard deadline passes or the Pod is
// replaced by one of the same name: the release waits for a connection outside its audit
// transaction, checks the recipient again once it has one, and refuses the same way. In the short
// lock row a SHARE lock of the audit table holds the grant.used insert for less than the audit
// transaction's lock_timeout, and the legacy owner's hard deadline passes while it waits: the
// release refuses the same way, since it reads the deadline again after that insert. In the audit
// id sequence row an open ALTER SEQUENCE of the audit ids holds the insert's id: the release tries
// its audit no more while it waits for the ids, holding no lock of the grants table or the policy
// head, and hands the token over once they are free.
//
// In the slow database row each write to the database takes 15 milliseconds from the release's
// last read of the Pod before its audit, and the pool's connections are closed then: the audit
// finds no connection within 10 milliseconds, the release waits for one outside its audit
// transaction, and its next audit runs BEGIN and its statements on that connection however long
// each round trip takes, so the original Pod's release hands the token over after at most four
// recipient checks, the last one after its commit. In the idle connection row each write takes
// 15 milliseconds from that read on, and every read of the Pod from it on takes 1.1 seconds, so
// each connection of the pool has been idle for more than a second when the audit takes one: the
// audit takes it without a ping, and the original Pod's release hands the token over after at
// most three recipient checks. In the unfreed lock row a trigger makes the grant.used insert take an
// advisory lock that another transaction holds, which no wait of the release takes: the release
// tries its audit at most five times, then refuses with SQLSTATE 55P03, writes no grant.used row,
// logs no released line, gives the token back and clears the reservation. In the stalled commit
// rows a deferred trigger holds the release's commit until the legacy owner's hard deadline has
// passed, the Pod is replaced by one of the same name, the grant of a session's release, which
// has no legacy deadline, has expired, or the enrollment's lease has lapsed: the release answers
// ErrGrantNotLive, logs no released line, gives the token back, clears the reservation, and writes
// a grant.withdrawn row that names the grant.used row its commit wrote.
func TestTheReleaseAuditWaitsForNoLockAfterItsLastCheck(t *testing.T) {
	t.Parallel()
	const (
		tokenTable = `lock table google_account_live_tokens in share mode`
		auditTable = `lock table audit in share mode`
		auditIDs   = `alter sequence audit_id_seq increment by 1`
		auditGate  = `select pg_advisory_xact_lock(4518)`
	)
	for _, c := range []struct {
		name, hold                                          string
		end, replace, deadline, slow, pool, short, sequence bool
		lag, aged, unfreed, stall, plain, lease             bool
	}{
		{name: "token update, grant end", hold: tokenTable, end: true},
		{name: "audit insert, original pod", hold: auditTable},
		{name: "audit insert, same name replacement", hold: auditTable, replace: true},
		{name: "audit insert, legacy hard deadline", hold: auditTable, deadline: true},
		{name: "slow token update, grant end", end: true, slow: true},
		{name: "pool checkout, legacy hard deadline", deadline: true, pool: true},
		{name: "pool checkout, same name replacement", replace: true, pool: true},
		{name: "short audit lock, legacy hard deadline", deadline: true, short: true},
		{name: "audit id sequence, original pod", hold: auditIDs, sequence: true},
		{name: "slow database, original pod", lag: true},
		{name: "idle connection on a slow database, original pod", aged: true},
		{name: "unfreed lock, original pod", hold: auditGate, unfreed: true},
		{name: "stalled commit, legacy hard deadline", stall: true, deadline: true},
		{name: "stalled commit, same name replacement", stall: true, replace: true},
		{name: "stalled commit, grant end, no legacy deadline", stall: true, end: true, plain: true},
		{name: "stalled commit, lease lapse", stall: true, lease: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var s *legacyTokenScene
			var minted atomic.Bool
			var readsAtMint atomic.Int32
			var shortHolder *pgx.Conn
			shortHeld := make(chan error, 1)
			held := make(chan pgx.Tx, 1)
			var params []string
			if c.pool {
				params = []string{"pool_max_conns=3"}
			}
			s = newLegacyTokenScene(t, func(n int32) {
				if n != 1 {
					return
				}
				minted.Store(true)
				readsAtMint.Store(s.reads.Load())
				ctx := context.Background()
				if c.short {
					for _, statement := range []string{`begin`, auditTable} {
						if _, err := shortHolder.Exec(ctx, statement); err != nil {
							t.Errorf("hold the audit table for the release's insert: %v", err)
							return
						}
					}
					go func() {
						_, err := shortHolder.Exec(context.Background(), passTheHardEndInTheWait, pgx.QueryExecModeSimpleProtocol)
						shortHeld <- err
					}()
					return
				}
				if c.end {
					if _, err := s.m.Store.Pool.Exec(ctx, `update grants set expires_at=clock_timestamp()+interval '3 seconds' where id=$1`, s.grant); err != nil {
						t.Errorf("shorten the grant: %v", err)
						return
					}
				}
				if c.hold == "" {
					return
				}
				tx, err := s.m.Store.Pool.Begin(ctx)
				if err != nil {
					t.Errorf("open the lock's holder: %v", err)
					return
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				if _, err := tx.Exec(ctx, c.hold); err != nil {
					t.Errorf("take the lock: %v", err)
					return
				}
				held <- tx
			}, params...)
			var mu sync.Mutex
			var releases []func()
			letGo := func() {
				mu.Lock()
				defer mu.Unlock()
				for _, release := range releases {
					release()
				}
				releases = nil
			}
			t.Cleanup(letGo)
			took := make(chan error, 1)
			if c.pool {
				var afterMint atomic.Int32
				takeThePool := func() {
					if !minted.Load() || afterMint.Add(1) != 2 {
						return
					}
					pool := s.m.Store.Pool
					for pool.Stat().AcquiredConns() < pool.Stat().MaxConns() {
						conn, err := pool.Acquire(t.Context())
						if err != nil {
							took <- err
							return
						}
						mu.Lock()
						releases = append(releases, conn.Release)
						mu.Unlock()
					}
					took <- nil
				}
				s.afterRead.Store(&takeThePool)
			}
			if c.short {
				if _, err := s.m.Store.Pool.Exec(t.Context(), `create sequence hard_end_passed`); err != nil {
					t.Fatalf("make the mark of the legacy owner's hard end: %v", err)
				}
				gate := s.conn(t)
				var gateMu sync.Mutex
				passed := func() bool {
					gateMu.Lock()
					defer gateMu.Unlock()
					var called bool
					if err := gate.QueryRow(context.Background(), `select is_called from hard_end_passed`).Scan(&called); err != nil {
						t.Errorf("read whether the legacy owner's hard end has passed: %v", err)
					}
					return called
				}
				s.hardEndPassed.Store(&passed)
				shortHolder = s.conn(t)
			}
			if c.slow {
				for _, statement := range []string{
					`create sequence slow_confirm_done`,
					`create function slow_confirm() returns trigger language plpgsql as $$
					begin
						while clock_timestamp() <= (select expires_at from grants where id = new.grant_id) loop
							perform pg_sleep(0.02);
						end loop;
						perform nextval('slow_confirm_done');
						return new;
					end $$`,
					`create trigger slow_confirm before update on google_account_live_tokens for each row
						when (new.released and not old.released) execute function slow_confirm()`,
				} {
					if _, err := s.m.Store.Pool.Exec(t.Context(), statement); err != nil {
						t.Fatalf("slow the token's confirmation down: %v", err)
					}
				}
			}
			if c.lag {
				var afterMint atomic.Int32
				slowDown := func() {
					if !minted.Load() || afterMint.Add(1) != 2 {
						return
					}
					s.slow.Store(true)
					s.m.Store.Pool.Reset()
				}
				s.afterRead.Store(&slowDown)
			}
			if c.aged {
				var afterMint atomic.Int32
				ageTheConnections := func() {
					if !minted.Load() || afterMint.Add(1) < 2 {
						return
					}
					s.slow.Store(true)
					testwait.Pause(1100 * time.Millisecond)
				}
				s.afterRead.Store(&ageTheConnections)
			}
			if c.unfreed {
				for _, statement := range []string{
					`create function gate_audit() returns trigger language plpgsql as $$
					begin
						perform pg_advisory_xact_lock(4518);
						return new;
					end $$`,
					`create trigger gate_audit before insert on audit for each row
						when (new.kind = 'grant.used') execute function gate_audit()`,
				} {
					if _, err := s.m.Store.Pool.Exec(t.Context(), statement); err != nil {
						t.Fatalf("make the grant.used insert take a lock no wait of the release takes: %v", err)
					}
				}
			}
			if c.stall {
				for _, statement := range []string{
					`create sequence commit_entered`,
					`create sequence commit_go`,
					`create function stall_commit() returns trigger language plpgsql as $$
					begin
						perform nextval('commit_entered');
						while not (select is_called from commit_go) loop
							exit when clock_timestamp() > statement_timestamp() + interval '1 minute';
							perform pg_sleep(0.005);
						end loop;
						return null;
					end $$`,
					`create constraint trigger stall_commit after insert on audit deferrable initially deferred
						for each row when (new.kind = 'grant.used') execute function stall_commit()`,
				} {
					if _, err := s.m.Store.Pool.Exec(t.Context(), statement); err != nil {
						t.Fatalf("stall the release's commit: %v", err)
					}
				}
			}
			if c.plain {
				plain, key := newEnrollment(t, s.m.Store, "session", "plain-"+t.Name(), new(fixtureOperator), nil)
				s.enrollment, s.grant = plain, approvedSingleTokenGrant(t, s.m, "GCP_FIRST", plain, fixtureOperator, key)
			}
			var done <-chan legacyTokenAnswer
			if c.plain {
				done = s.releaseWith(t, ReleaseCall{})
			} else {
				done = s.release(t)
			}
			waitForTheGrantEnd := func() {
				testwait.Until(t, "the grant to end while the release waits", func() (struct{}, bool) {
					var ended bool
					if err := s.m.Store.Pool.QueryRow(t.Context(), `select clock_timestamp() > expires_at from grants where id=$1`, s.grant).Scan(&ended); err != nil {
						t.Fatalf("read the grant's end: %v", err)
					}
					return struct{}{}, ended
				})
			}
			if c.lag {
				answer := testwait.Until(t, "the release to answer over the slow database, or check its recipient more than 6 times after its mint", func() (*legacyTokenAnswer, bool) {
					select {
					case a := <-done:
						return &a, true
					default:
					}
					return nil, s.reads.Load()-readsAtMint.Load() > 6
				})
				s.slow.Store(false)
				checks := s.reads.Load() - readsAtMint.Load()
				if answer == nil {
					t.Fatalf("the release checked its recipient %d times after its mint over a database slower than 10 milliseconds a round trip and has not answered; want it to answer after at most 4", checks)
				}
				if checks > 4 {
					t.Errorf("the release checked its recipient %d times after its mint over a database slower than 10 milliseconds a round trip; want at most 4: before its audit, before the try that found no connection, once it had waited for one, and after its commit", checks)
				}
				s.check(t, *answer, false, "the "+c.name)
				return
			}
			if c.aged {
				var answer *legacyTokenAnswer
				for until := testwait.Now().Add(20 * time.Second); answer == nil && s.reads.Load()-readsAtMint.Load() <= 4 && testwait.Now().Before(until); {
					select {
					case a := <-done:
						answer = &a
					default:
						testwait.Pause(10 * time.Millisecond)
					}
				}
				s.afterRead.Store(nil)
				s.slow.Store(false)
				checks := s.reads.Load() - readsAtMint.Load()
				if answer == nil {
					t.Fatalf("the release checked its recipient %d times after its mint, each read over a second long, on a database slower than 10 milliseconds a round trip, and has not answered; want it to answer after at most 3", checks)
				}
				if checks > 3 {
					t.Errorf("the release checked its recipient %d times after its mint, each read over a second long, on a database slower than 10 milliseconds a round trip; want at most 3: before its audit, before its one try, and after its commit", checks)
				}
				s.check(t, *answer, false, "the "+c.name)
				return
			}
			if c.unfreed {
				tx := testwait.Receive(t, "the lock no wait of the release takes to be held", held)
				var answer *legacyTokenAnswer
				for until := testwait.Now().Add(10 * time.Second); answer == nil && testwait.Now().Before(until); {
					select {
					case a := <-done:
						answer = &a
					default:
						testwait.Pause(10 * time.Millisecond)
					}
				}
				checks := s.reads.Load() - readsAtMint.Load()
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatalf("free the lock: %v", err)
				}
				if answer == nil {
					t.Fatalf("the release has not answered in 10 seconds while a lock no wait of it takes held its grant.used insert, after %d recipient checks; want a refusal after at most 5 tries", checks)
				}
				rows, logged, tokens, _ := s.left(t)
				if !lockTimedOut(answer.err) || len(answer.release.Values) != 0 {
					t.Errorf("release behind a lock no wait of it takes = %v, %v; want SQLSTATE 55P03 and no value", answer.release.Values, answer.err)
				}
				if checks < 2 || checks > 6 {
					t.Errorf("the release checked its recipient %d times after its mint behind a lock no wait of it takes; want 2 to 6, one before its audit and one before each of its at most 5 tries", checks)
				}
				if rows != 0 || logged != 0 || s.givenBack.Load() != 1 || s.wrongGiveBack.Load() != 0 || tokens != 0 {
					t.Errorf("release refused behind a lock no wait of it takes wrote %d grant.used rows, logged %d %q lines, gave back %d tokens (%d unexpected) and left %d token records; want no row, no line, its one token given back and none left", rows, logged, ReleasedMessage, s.givenBack.Load(), s.wrongGiveBack.Load(), tokens)
				}
				return
			}
			if c.stall {
				var early *legacyTokenAnswer
				if entered := testwait.Until(t, "the release to reach its commit, or answer", func() (bool, bool) {
					select {
					case a := <-done:
						early = &a
						return false, true
					default:
					}
					var called bool
					if err := s.m.Store.Pool.QueryRow(t.Context(), `select is_called from commit_entered`).Scan(&called); err != nil {
						t.Fatalf("read whether the release reached its commit: %v", err)
					}
					return true, called
				}); !entered {
					t.Fatalf("the release answered %v before its commit", early.err)
				}
				lookups := s.reads.Load()
				switch {
				case c.replace:
					s.replaced.Store(true)
				case c.deadline:
					s.fixed.Set(s.hardEnd)
				case c.end:
					waitForTheGrantEnd()
				case c.lease:
					if _, err := s.m.Store.Pool.Exec(t.Context(), `update enrollments set lease_expires_at=now()-interval '1 hour' where id=$1`, s.enrollment); err != nil {
						t.Fatalf("lapse the enrollment's lease: %v", err)
					}
				}
				if _, err := s.m.Store.Pool.Exec(t.Context(), `select nextval('commit_go')`); err != nil {
					t.Fatalf("let the release's commit go on: %v", err)
				}
				got := testwait.Receive(t, "the release to answer once its commit has returned", done)
				rows, logged, tokens, _ := s.left(t)
				var withdrawn int
				if err := s.m.Store.Pool.QueryRow(t.Context(), `select count(*) from audit where kind = 'grant.withdrawn' and grant_id = $1`, s.grant).Scan(&withdrawn); err != nil {
					t.Fatalf("read the grant's withdrawal rows: %v", err)
				}
				if !errors.Is(got.err, ErrGrantNotLive) || len(got.release.Values) != 0 {
					t.Errorf("release after the %s = %v, %v; want ErrGrantNotLive and no value", c.name, got.release.Values, got.err)
				}
				if rows != 1 || withdrawn != 1 || logged != 0 {
					t.Errorf("release after the %s left %d grant.used rows and %d grant.withdrawn rows and logged %d %q lines; want its committed row, one row that withdraws it and no line", c.name, rows, withdrawn, logged, ReleasedMessage)
				}
				if s.givenBack.Load() != 1 || s.wrongGiveBack.Load() != 0 || tokens != 0 {
					t.Errorf("release after the %s gave back %d tokens (%d unexpected) and left %d token records; want its one token given back and none left", c.name, s.givenBack.Load(), s.wrongGiveBack.Load(), tokens)
				}
				var withdraws, used int64
				if err := s.m.Store.Pool.QueryRow(t.Context(), `select
					coalesce((select (detail->>'withdraws')::bigint from audit where kind = 'grant.withdrawn' and grant_id = $1 limit 1), 0),
					coalesce((select id from audit where kind = 'grant.used' and grant_id = $1 limit 1), 0)`, s.grant).Scan(&withdraws, &used); err != nil {
					t.Fatalf("read the audit ids of the grant's rows: %v", err)
				}
				if withdraws != used || used == 0 {
					t.Errorf("the grant.withdrawn row after the %s withdraws audit row %d; want the grant.used row %d", c.name, withdraws, used)
				}
				if c.replace && s.reads.Load() == lookups {
					t.Error("the release kept its value for the replacement Pod without reading the Pod after its commit")
				}
				return
			}
			var lookups int32
			if c.pool {
				var early *legacyTokenAnswer
				var err error
				if read := testwait.Until(t, "the release to read the Pod for its last check, or answer", func() (bool, bool) {
					select {
					case err = <-took:
						return true, true
					case a := <-done:
						early = &a
						return false, true
					default:
						return false, false
					}
				}); !read {
					t.Fatalf("the release answered %v before its last read of the Pod", early.err)
				}
				if err != nil {
					t.Fatalf("take every connection of the broker's pool: %v", err)
				}
				if waiting := testwait.Until(t, "the release to wait for a connection of the pool, or answer", func() (bool, bool) {
					select {
					case a := <-done:
						early = &a
						return false, true
					default:
					}
					return true, releaseWaitsForThePool(t, false)
				}); !waiting {
					t.Fatalf("the release answered %v while the pool had no connection for it; want it to wait for one", early.err)
				}
				outside := false
				for until := testwait.Now().Add(5 * time.Second); !outside && testwait.Now().Before(until); {
					if outside = releaseWaitsForThePool(t, true); !outside {
						testwait.Pause(10 * time.Millisecond)
					}
				}
				if !outside {
					t.Errorf("the release waited for a connection of the pool inside its audit transaction")
				}
				lookups = s.reads.Load()
				if c.replace {
					s.replaced.Store(true)
				} else {
					s.fixed.Set(s.hardEnd)
				}
				letGo()
			}
			if c.hold != "" {
				what := "the held table lock"
				if c.sequence {
					what = "the held audit ids"
				}
				tx := s.waitsBehind(t, held, done, what)
				pid := tx.Conn().PgConn().PID()
				outside := false
				for until := testwait.Now().Add(5 * time.Second); !outside && testwait.Now().Before(until); {
					waiters := storetest.LockWaitersBehind(t, s.m.Store.Pool, pid)
					var inside bool
					if err := s.m.Store.Pool.QueryRow(t.Context(), `select exists (select 1 from pg_locks where pid = any($1) and granted
						and relation in ('grants'::regclass, 'policy_head'::regclass))`, waiters).Scan(&inside); err != nil {
						t.Fatalf("read the locks the waiting release holds: %v", err)
					}
					if outside = len(waiters) > 0 && !inside; !outside {
						testwait.Pause(10 * time.Millisecond)
					}
				}
				if !outside {
					t.Errorf("the release waited behind %q inside its audit transaction, holding a lock of the grants table or the policy head", c.hold)
				}
				if c.sequence {
					tries := s.reads.Load()
					testwait.Span(t, time.Second, "no event marks a release's next try of its audit, so the row counts the recipient checks each try begins with over a span")
					if more := s.reads.Load() - tries; more != 0 {
						t.Errorf("the release checked its recipient %d more times while ALTER SEQUENCE held the audit ids; want it to wait for them once, outside its audit transaction", more)
					}
				}
				lookups = s.reads.Load()
				switch {
				case c.replace:
					s.replaced.Store(true)
				case c.deadline:
					s.fixed.Set(s.hardEnd)
				case c.end:
					waitForTheGrantEnd()
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatalf("free %s: %v", what, err)
				}
			}
			got := testwait.Receive(t, "the release to answer", done)
			if c.short {
				if err := testwait.Receive(t, "the short hold of the audit table to end", shortHeld); err != nil {
					t.Fatalf("hold the audit table until the release's insert waits for it: %v", err)
				}
				if checks := s.reads.Load() - readsAtMint.Load(); checks != 2 {
					t.Fatalf("the release checked its recipient %d times after its mint; want 2, so its grant.used insert waited for the short hold of the audit table for less than its lock_timeout and was tried once", checks)
				}
			}
			if c.slow {
				var ran bool
				if err := s.m.Store.Pool.QueryRow(t.Context(), `select is_called from slow_confirm_done`).Scan(&ran); err != nil {
					t.Fatalf("read whether the token's confirmation ran past the grant's end: %v", err)
				}
				if !ran {
					t.Fatalf("the release answered %v before its token's confirmation ran past the grant's end", got.err)
				}
			}
			s.check(t, got, c.end || c.replace || c.deadline, "the "+c.name)
			if c.replace && s.reads.Load() == lookups {
				t.Error("the release refused the replacement Pod without reading the Pod after its wait")
			}
		})
	}
}

// TestAPanicInTheReleaseAuditReturnsItsConnection: the first statement of a release's audit
// transaction, which sets its lock_timeout, panics. Once the panic has left Values, the
// transaction is rolled back and its connection is back in the broker's pool.
func TestAPanicInTheReleaseAuditReturnsItsConnection(t *testing.T) {
	t.Parallel()
	s := newLegacyTokenScene(t, nil)
	at := `select set_config('lock_timeout', '10ms', true)`
	s.panicAt.Store(&at)
	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_, _ = s.m.Values(t.Context(), s.grant, s.enrollment, ReleaseCall{PodToken: legacyTokenPodProof})
	}()
	if got := testwait.Receive(t, "the release to panic", panicked); got == nil {
		t.Fatal("the release returned; want the panic of its audit's lock_timeout statement")
	}
	held := s.m.Store.Pool.Stat().AcquiredConns()
	for until := testwait.Now().Add(5 * time.Second); held != 0 && testwait.Now().Before(until); held = s.m.Store.Pool.Stat().AcquiredConns() {
		testwait.Pause(10 * time.Millisecond)
	}
	if held == 0 {
		return
	}
	t.Errorf("the broker's pool lends %d connections after the release's audit panicked; want none, its transaction rolled back and its connection returned", held)
	fresh, err := pgxpool.NewWithConfig(context.Background(), s.m.Store.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool that the store's cleanup can close: %v", err)
	}
	s.m.Store.Pool = fresh
	if _, err := fresh.Exec(t.Context(), `select pg_terminate_backend($1)`, int32(s.panicPID.Load())); err != nil {
		t.Errorf("end the transaction the panic left open: %v", err)
	}
}

const passTheHardEndInTheWait = `do $$
begin
	loop
		if exists (select 1 from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid))) then
			perform nextval('hard_end_passed');
			return;
		end if;
		exit when clock_timestamp() > statement_timestamp() + interval '1 minute';
		perform pg_sleep(0.0005);
	end loop;
end $$; commit`

func releaseWaitsForThePool(t *testing.T, outside bool) bool {
	t.Helper()
	var profile strings.Builder
	if err := pprof.Lookup("goroutine").WriteTo(&profile, 1); err != nil {
		t.Fatalf("read the goroutines' stacks: %v", err)
	}
	label := fmt.Sprintf("%q:%q", legacyTokenReleaseLabel, t.Name())
	for _, goroutines := range strings.Split(profile.String(), "\n\n") {
		if strings.Contains(goroutines, label) && strings.Contains(goroutines, "requests.(*Machine).auditRelease+") &&
			strings.Contains(goroutines, "pgxpool.(*Pool).Acquire+") && !(outside && strings.Contains(goroutines, "requests.(*Machine).auditGrantUsed+")) {
			return true
		}
	}
	return false
}
