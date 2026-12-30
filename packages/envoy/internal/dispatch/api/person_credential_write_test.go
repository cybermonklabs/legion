package api

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBrokerCredentialMintGuardTimesOutBeforeStoring(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	rig := newApproveOnlyRig(t, testServerOptions{standing: standingAnswers{}})
	s := rig.served
	ctx := testwait.Context(t)
	pool := rig.database.Pool
	if _, err := pool.Exec(ctx, `insert into people (email) values ($1) on conflict do nothing`, brokerTestPerson); err != nil {
		t.Fatal(err)
	}
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select 1 from people where email = $1 for update`, brokerTestPerson); err != nil {
		t.Fatal(err)
	}
	request := rig.caller.presenting(t, http.MethodPost, "/api/v1/me/agent-tokens", rig.person, nil).WithContext(ctx)
	caller, human, err := s.OptionalActor(request)
	if err != nil {
		t.Fatalf("resolve the test broker token as %s while its people row is locked: %v", brokerTestPerson, err)
	}
	request = core.AdmitCaller(request, core.ResolvedCaller{Actor: caller, Human: human})
	authResult := httptest.NewRecorder()
	actor, ok := s.ActingPerson(authResult, request)
	if !ok || actor.ID != brokerTestPerson {
		t.Fatalf("authenticate the test broker token as %s: actor=%+v; answer %d %s", brokerTestPerson, actor, authResult.Code, authResult.Body)
	}
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		scopes := []string{model.ScopePerson}
		s.createAgentTokenFrom(w, request, actor, createAgentTokenInput{Name: "deadline control", Scopes: &scopes})
		answers <- w
	}()
	blocker := int32(lock.Conn().PgConn().PID())
	early := testwait.Until(t, "mint to wait behind the people row", func() (*httptest.ResponseRecorder, bool) {
		select {
		case w := <-answers:
			return w, true
		default:
		}
		var waiting bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, blocker).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return nil, waiting
	})
	if early != nil {
		t.Fatalf("direct mint returned before waiting on the people row: %d %s", early.Code, early.Body)
	}
	count := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from agent_tokens where owner = $1`, brokerTestPerson).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	select {
	case got := <-answers:
		if got.Code != http.StatusInternalServerError || gateRefusalOf(got).Code != "INTERNAL" {
			t.Fatalf("direct mint after the deadline: %d %s, want 500 INTERNAL", got.Code, got.Body)
		}
	case <-time.After(6 * time.Second):
		if err := lock.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		got := testwait.Receive(t, "direct mint after unlocking", answers)
		t.Fatalf("broker-authenticated mint outlived its budget and returned %d after unlock, local tokens=%d", got.Code, count())
	}
	if count() != 0 {
		t.Fatal("the expired direct mint stored a token")
	}
}

func TestAPausedPersonalTokenMintRechecksExpiry(t *testing.T) {
	checkPausedPersonalTokenMintExpiry(t, false)
}

func TestAPausedPersonalTokenMintAnswersExpiryBeforeAHold(t *testing.T) {
	checkPausedPersonalTokenMintExpiry(t, true)
}

func checkPausedPersonalTokenMintExpiry(t *testing.T, holdPerson bool) {
	t.Helper()
	requireHoldDatabase(t)
	handler, database, _ := newTestServer(t, testServerOptions{standing: standingAnswers{}})
	const person = "alice"
	token := personalTokenOwnedBy(t, database, person, model.ScopePerson, model.ScopeApprove)
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email) values ($1) on conflict do nothing`, person); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	lock, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select email from people where email = $1 for update`, person); err != nil {
		t.Fatal(err)
	}
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answers <- agentRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "paused mint"}, token)
	}()
	blocker := int32(lock.Conn().PgConn().PID())
	early := testwait.Until(t, "personal mint to wait behind its person's lock", func() (*httptest.ResponseRecorder, bool) {
		select {
		case w := <-answers:
			return w, true
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, blocker).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return nil, waiting
	})
	if early != nil {
		t.Fatalf("mint returned before waiting on the person row: %d %s", early.Code, early.Body)
	}
	if holdPerson {
		if _, err := lock.Exec(ctx, `update people
			set held_since = clock_timestamp(), signed_in_at = clock_timestamp() - interval '1 hour'
			where email = $1`, person); err != nil {
			t.Fatal(err)
		}
	}
	hash := sha256.Sum256([]byte(token))
	var expiry time.Time
	if err := lock.QueryRow(ctx, `update agent_tokens set expires_at = clock_timestamp() + interval '1 second'
		where token_hash = $1 returning expires_at`, hash[:]).Scan(&expiry); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "database clock to pass the credential's expiry", func() (time.Time, bool) {
		var now time.Time
		if err := lock.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now, !now.Before(expiry)
	})
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "mint after expiry", answers); got.Code != 401 || gateRefusalOf(got).Code != "TOKEN_EXPIRED" {
		t.Fatalf("mint admitted before expiry (hold set while waiting: %t): %d %s, want 401 TOKEN_EXPIRED", holdPerson, got.Code, got.Body)
	}
	var stored int
	if err := database.Pool.QueryRow(ctx, `select count(*) from agent_tokens where owner = $1 and name = 'paused mint'`, person).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("paused mint stored %d tokens (%v), want none", stored, err)
	}
}

func TestLockedPersonalMintRechecksMembershipGrace(t *testing.T) {
	t.Parallel()
	checkLockedCredentialWriteGrace(t, "personal mint")
}

func TestLockedPersonalScopeWideningRechecksMembershipGrace(t *testing.T) {
	t.Parallel()
	checkLockedCredentialWriteGrace(t, "scope widening")
}

func TestLockedBrokerDecisionRechecksMembershipGrace(t *testing.T) {
	t.Parallel()
	checkLockedCredentialWriteGrace(t, "broker approve", "broker deny")
}

func TestBrokerApprovalKeepsTheAdmittedKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		changeKey  bool
		wantStatus int
		wantRelays int
	}{
		{name: "same key", wantStatus: http.StatusOK, wantRelays: 1},
		{name: "changed key", changeKey: true, wantStatus: http.StatusUnauthorized},
	} {
		t.Run(row.name, func(t *testing.T) {
			hold := newGoogleHold(t)
			const person = "ada@" + holdDomainOfTheseTests
			hold.signIn(person, "g-ada")
			broker := newFakeBrokerRig(t)
			stub := ciphertokentest.NewStubBroker(t)
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
				store: hold.database, standing: hold.membership, agentSecretsURL: broker.server.URL,
				brokerTokens: stubBrokerTokens(t, stub),
			})
			caller := newBrokerCaller(t)
			const token = "the-broker-token-for-the-decision"
			answer := approveOnlyAnswer(caller.jkt)
			answer.Person = person
			stub.Says(token, answer)
			if row.changeKey {
				fresh := answer
				fresh.Thumbprint = newBrokerCaller(t).jkt
				served.Deps.BrokerTokenAdmitted = func(context.Context) { stub.Says(token, fresh) }
			}
			const decision = "/v1/credential-requests/rec1/approve"
			got := httpServe(handler, caller.presenting(t, http.MethodPost, "/api"+decision, token, map[string]string{"code": "ABCD-1234"}))
			if got.Code != row.wantStatus {
				t.Fatalf("broker approval = HTTP %d %s, want %d", got.Code, got.Body, row.wantStatus)
			}
			if row.changeKey && gateRefusalOf(got).Code != "BROKER_TOKEN_KEY_MISMATCH" {
				t.Fatalf("broker approval = HTTP %d %s, want BROKER_TOKEN_KEY_MISMATCH", got.Code, got.Body)
			}
			if asked := stub.Count(); asked != 2 {
				t.Fatalf("broker answered %d introspections, want admission and credential-write checks", asked)
			}
			relays := 0
			for _, call := range broker.relaysSince(0) {
				if call.route == "POST "+decision {
					relays++
				}
			}
			if relays != row.wantRelays {
				t.Fatalf("broker received %d approvals, want %d", relays, row.wantRelays)
			}
		})
	}
}

func checkLockedCredentialWriteGrace(t *testing.T, operations ...string) {
	t.Helper()
	for _, operation := range operations {
		t.Run(operation, func(t *testing.T) {
			for _, window := range []struct {
				name string
				age  time.Duration
				held bool
			}{
				{name: "before grace ends", age: 24*time.Hour - time.Minute},
				{name: "after grace ends", age: 24*time.Hour + time.Second, held: true},
			} {
				t.Run(window.name, func(t *testing.T) {
					ctx := testwait.Context(t)
					hold := newGoogleHold(t)
					const person = "ada@" + holdDomainOfTheseTests
					hold.signIn(person, "g-ada")
					hold.google.FailToken(http.StatusServiceUnavailable, "")
					hold.confirmedAgo(person, 24*time.Hour-time.Minute)
					broker := newFakeBrokerRig(t)
					broker.bodyByRoute["POST /v1/machine-logins/lookup"] = `{"record_id":"rec1","kind":"launcher_credential","state":"pending"}`
					stub := ciphertokentest.NewStubBroker(t)
					handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{
						store: hold.database, standing: hold.membership, agentSecretsURL: broker.server.URL,
						brokerTokens: stubBrokerTokens(t, stub),
					})
					var request func() *httptest.ResponseRecorder
					var relay, scopeTarget string
					control := http.StatusCreated
					switch operation {
					case "personal mint":
						token := personalTokenOwnedBy(t, database, person, model.ScopePerson, model.ScopeApprove)
						request = func() *httptest.ResponseRecorder {
							return agentRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "grace probe"}, token)
						}
					case "scope widening":
						control = http.StatusOK
						presenting := personalTokenOwnedBy(t, database, person, model.ScopePerson, model.ScopeApprove)
						target := personalTokenOwnedBy(t, database, person, model.ScopePerson)
						hash := sha256.Sum256([]byte(target))
						var alreadyWidened bool
						if err := database.Pool.QueryRow(ctx, `select id, 'approve' = any(scopes)
							from agent_tokens where token_hash = $1`, hash[:]).Scan(&scopeTarget, &alreadyWidened); err != nil {
							t.Fatal(err)
						}
						if alreadyWidened {
							t.Fatal("the target token already has the approve scope")
						}
						request = func() *httptest.ResponseRecorder {
							body := map[string][]string{"scopes": {model.ScopePerson, model.ScopeApprove}}
							return agentRequest(t, handler, http.MethodPatch, "/api/v1/me/agent-tokens/"+scopeTarget, body, presenting)
						}
					default:
						control = http.StatusOK
						action := operation[len("broker "):]
						path := "/v1/credential-requests/rec1/" + action
						relay = "POST " + path
						caller := newBrokerCaller(t)
						const token = "a-live-approve-only-token"
						answer := approveOnlyAnswer(caller.jkt)
						answer.Person = person
						stub.Says(token, answer)
						if got := httpServe(handler, caller.presenting(t, http.MethodPost, "/api/v1/credential-requests/machine-lookup", token, map[string]string{"code": "ABCD-1234"})); got.Code != http.StatusOK {
							t.Fatalf("warm the broker's not-held answer: HTTP %d", got.Code)
						}
						request = func() *httptest.ResponseRecorder {
							return httpServe(handler, caller.presenting(t, http.MethodPost, "/api"+path, token, map[string]string{"code": "ABCD-1234"}))
						}
					}
					asks := stub.Count()
					lock, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer lock.Rollback(ctx)
					if _, err := lock.Exec(ctx, `select email from people where email = $1 for update`, person); err != nil {
						t.Fatal(err)
					}
					answers := make(chan *httptest.ResponseRecorder, 1)
					go func() { answers <- request() }()
					waitForDatabaseLocks(t, lock, 1)
					if relay != "" && stub.Count() <= asks {
						t.Fatal("broker decision did not refresh its live answer before the row lock")
					}
					refreshes, asks := hold.google.Refreshes(), stub.Count()
					tag, err := lock.Exec(ctx, `update people set confirmed_at = clock_timestamp() - make_interval(secs => $2) where email = $1`, person, window.age.Seconds())
					if err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("set the row's confirmation age to %s: %v (%v)", window.age, err, tag)
					}
					if err := lock.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					got := testwait.Receive(t, "credential write after the people row unlocks", answers)
					if window.held {
						if got.Code != http.StatusUnauthorized || gateRefusalOf(got).Code != "MEMBERSHIP_HELD" {
							t.Errorf("admitted credential write after grace: HTTP %d (%s); want 401 MEMBERSHIP_HELD", got.Code, gateRefusalOf(got).Code)
						}
					} else if got.Code != control {
						t.Errorf("refused credential write before grace: HTTP %d (%s); want %d", got.Code, gateRefusalOf(got).Code, control)
					}
					if hold.google.Refreshes() != refreshes || stub.Count() != asks {
						t.Error("the locked write fence called the issuer or re-introspected the broker token")
					}
					var writes int
					switch {
					case scopeTarget != "":
						if err := database.Pool.QueryRow(ctx, `select count(*) from agent_tokens
							where id = $1 and 'approve' = any(scopes)`, scopeTarget).Scan(&writes); err != nil {
							t.Fatal(err)
						}
					case relay == "":
						if err := database.Pool.QueryRow(ctx, `select count(*) from agent_tokens where owner = $1 and name = 'grace probe'`, person).Scan(&writes); err != nil {
							t.Fatal(err)
						}
					default:
						for _, call := range broker.relaysSince(0) {
							if call.route == relay {
								writes++
							}
						}
					}
					want := 1
					if window.held {
						want = 0
					}
					if writes != want || hold.recordsAHold(person) {
						t.Errorf("credential writes or relays = %d; want %d and no recorded hold", writes, want)
					}
				})
			}
		})
	}
}
