package oauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestANamedTradeMintsUncheckedOnlyForAnEmptyList(t *testing.T) {
	// Not parallel: logtest.SetDefault
	answering := func(status int, body string) func(*testing.T) projectaccess.Access {
		return func(t *testing.T) projectaccess.Access {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(body))
			}))
			t.Cleanup(server.Close)
			return projectaccess.New(server.URL, projectaccesstest.StaticAccount("token"), nil)
		}
	}
	cases := []struct {
		name     string
		dispatch func(*testing.T) projectaccess.Access
	}{
		{"a transport failure", func(t *testing.T) projectaccess.Access {
			return projectaccess.New("http://"+testport.Refused(t), projectaccesstest.StaticAccount("token"), nil)
		}},
		{"a 500", answering(http.StatusInternalServerError, `{"code":"INTERNAL","error":"boom"}`)},
		{"a 503", answering(http.StatusServiceUnavailable, `{"code":"UNAVAILABLE","error":"later"}`)},
		{"a 429", answering(http.StatusTooManyRequests, `{"code":"RATE_LIMITED","error":"slow down"}`)},
		{"a 404 that is not PROJECT_NOT_FOUND", answering(http.StatusNotFound, `{"code":"NOT_FOUND","error":"no route"}`)},
		{"an answer past 64 KiB", answering(http.StatusOK, `{"member_kind":"full","owner":"`+strings.Repeat("x", 70<<10)+`"}`)},
		{"an answer that does not decode", answering(http.StatusOK, `not json`)},
		{"any other failure to ask", func(*testing.T) projectaccess.Access {
			down := newFakeAccess()
			down.down = true
			return down
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			logs := capturedLog(t)
			public := newExchangeFixture(t, func(cfg *oauth.Config) {
				cfg.Exchange.Projects = c.dispatch(t)
			}, listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil))
			public.registers(t, account, "pod-uid-1", "public-session-1")
			public.introspectsProjects(t, public.exchanged(t, exchangeForm(public.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "public-session-1"), newKey(t)),
				oauthwire.ProjectScopeNamed, nil)
			if got := logs.lines("unchecked", account, "public-session-1"); len(got) != 1 {
				t.Fatalf("the entry naming no project logged %d lines of an unchecked mint, want 1:\n%s", len(got), strings.Join(logs.lines(), "\n"))
			}
		})
	}
	t.Run("an entry naming a project is refused while Dispatch cannot be asked", func(t *testing.T) {
		t.Parallel()
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				named := newExchangeFixture(t, func(cfg *oauth.Config) { cfg.Exchange.Projects = c.dispatch(t) })
				named.registers(t, account, "pod-uid-1", "implementer-g1")
				status, body := named.exchange(t, exchangeForm(named.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), newKey(t))
				refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "Dispatch could not be asked")
			})
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestAnUnreadableAccessTokenFileRefusesTheTrade(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		path func(*testing.T) string
	}{
		{"missing", func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent") }},
		{"empty", func(t *testing.T) string {
			path := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(path, []byte("\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{"failing to read", func(t *testing.T) string { return t.TempDir() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			const says = "BROKER_PROJECT_ACCESS_TOKEN_FILE"
			t.Run("an entry naming a project and a person's trade", func(t *testing.T) {
				t.Parallel()
				server := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{project: {Visibility: "private", Owner: person}},
					map[string]string{person: projectaccess.MemberRestricted})
				client := projectaccess.New(server.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", c.path(t)), nil)
				if _, err := client.Access(context.Background(), project, person); !errors.Is(err, dispatchread.ErrBrokerRefused) || !strings.Contains(err.Error(), "BROKER_PROJECT_ACCESS_TOKEN_FILE") {
					t.Fatalf("Access with an unreadable account token = %v, want ErrBrokerRefused naming BROKER_PROJECT_ACCESS_TOKEN_FILE", err)
				}
				if err := projectaccess.ListAllowed(context.Background(), client, person, nil); !errors.Is(err, dispatchread.ErrBrokerRefused) || errors.Is(err, projectaccess.ErrUnchecked) {
					t.Fatalf("ListAllowed(restricted, none) with an unreadable account token = %v, want ErrBrokerRefused and not ErrUnchecked", err)
				}

				named := newExchangeFixture(t, func(cfg *oauth.Config) { cfg.Exchange.Projects = client })
				key := newKey(t)
				named.registers(t, account, "pod-uid-1", "implementer-g1")
				status, body := named.exchange(t, exchangeForm(named.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
				refusedSaying(t, status, body, http.StatusInternalServerError, "server_error", says)
				status, body = named.exchange(t, exchangeForm(named.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
				refusedSaying(t, status, body, http.StatusInternalServerError, "server_error", says)

				if calls := server.Calls(); calls != 0 {
					t.Fatalf("Dispatch was asked %d times with no account token to present, want none", calls)
				}
			})
			t.Run("an entry naming no project", func(t *testing.T) {
				t.Parallel()
				server := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{project: {Visibility: "private", Owner: person}},
					map[string]string{person: projectaccess.MemberRestricted})
				client := projectaccess.New(server.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", c.path(t)), nil)
				public := newExchangeFixture(t, func(cfg *oauth.Config) {
					cfg.Exchange.Projects = client
				}, listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil))
				public.registers(t, account, "pod-uid-1", "public-session-1")
				status, body := public.exchange(t, exchangeForm(public.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "public-session-1"), newKey(t))
				refusedSaying(t, status, body, http.StatusInternalServerError, "server_error", says)

				if calls := server.Calls(); calls != 0 {
					t.Fatalf("Dispatch was asked %d times with no account token to present, want none", calls)
				}
			})
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUnknownMemberKindRefusesTheTrade(t *testing.T) {
	t.Parallel()
	refused := func(t *testing.T, access projectaccess.Access) {
		t.Helper()
		const says = "a member kind this broker does not know"
		public := newExchangeFixture(t, func(cfg *oauth.Config) {
			cfg.Exchange.Projects = access
		}, listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil))
		key := newKey(t)
		public.registers(t, account, "pod-uid-1", "public-session-1")
		status, body := public.exchange(t, exchangeForm(public.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "public-session-1"), key)
		refusedSaying(t, status, body, http.StatusInternalServerError, "server_error", says)
		status, body = public.exchange(t, exchangeForm(public.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
		refusedSaying(t, status, body, http.StatusInternalServerError, "server_error", says)
	}
	for _, kind := range []string{"guest", "Restricted", ""} {
		t.Run(fmt.Sprintf("the client, answered %q", kind), func(t *testing.T) {
			server := projectaccesstest.NewServer(t, nil, map[string]string{person: kind})
			client := projectaccess.New(server.URL, server.Account, nil)
			if _, err := client.MemberKind(context.Background(), person); !errors.Is(err, projectaccess.ErrUnknownMemberKind) || !strings.Contains(err.Error(), fmt.Sprintf("%q", kind)) {
				t.Fatalf("MemberKind answered %q = %v, want ErrUnknownMemberKind naming the value", kind, err)
			}
			if err := projectaccess.ListAllowed(context.Background(), client, person, nil); !errors.Is(err, projectaccess.ErrUnknownMemberKind) || errors.Is(err, projectaccess.ErrUnchecked) {
				t.Fatalf("ListAllowed(%q, none) = %v, want ErrUnknownMemberKind and not ErrUnchecked", kind, err)
			}
			refused(t, client)
		})
	}
	t.Run("another Access, answering a kind with no error", func(t *testing.T) {
		access := newFakeAccess()
		access.kinds[person] = "guest"
		refused(t, access)
	})
}

func TestATradeWithoutItsCountsIsRefusedInItsOwnWords(t *testing.T) {
	t.Parallel()
	pod := func(changes ...func(*identities)) func(*testing.T, *holdDispatch) (*pgxpool.Pool, func() (int, map[string]any)) {
		return func(t *testing.T, d *holdDispatch) (*pgxpool.Pool, func() (int, map[string]any)) {
			f := newExchangeFixture(t, d.configure, changes...)
			d.keepsIn(f.fixture)
			f.registers(t, account, "pod-uid-1", "implementer-g1")
			form := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
			return f.pool, func() (int, map[string]any) { return f.exchange(t, form, newKey(t)) }
		}
	}
	for name, prepare := range map[string]func(*testing.T, *holdDispatch) (*pgxpool.Pool, func() (int, map[string]any)){
		"an entry that names a project":  pod(),
		"an entry that names no project": pod(listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil)),
		"a machine login": func(t *testing.T, d *holdDispatch) (*pgxpool.Pool, func() (int, map[string]any)) {
			f, key := newExchangeFixture(t, d.configure), newKey(t)
			d.keepsIn(f.fixture)
			machine := f.devBoxToken(t, key, person)
			return f.pool, func() (int, map[string]any) { return f.machineTrade(t, machine, project, key) }
		},
		"a registered session": func(t *testing.T, d *holdDispatch) (*pgxpool.Pool, func() (int, map[string]any)) {
			rig := ciphertest.NewDelegationRig(t, ciphertest.WithDispatchAccess(d.standIn.URL, d.account, d.now))
			return rig.Broker.Store.Pool, func() (int, map[string]any) {
				answer := rig.Trade(t, rig.Subject.Session)
				var body map[string]any
				if err := json.Unmarshal(answer.Body, &body); err != nil {
					t.Errorf("decode the delegation's answer %s: %v", answer.Body, err)
				}
				return answer.Status, body
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			people := []string{person, ciphertest.DelegationPerson, ciphertest.DelegationDaemonPerson}
			d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(people...)}, people...)
			pool, trade := prepare(t, d)
			status, body := trade()
			expectTrade(t, "the trade while the counts are read", status, body, http.StatusOK, "", "")

			d.pastCache()
			// The counts are not read while this stands, and a trade whose transaction shares them waits for its end.
			held, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := held.Exec(t.Context(), `lock table access_counts in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			before, answered := d.standIn.Calls(), make(chan struct{})
			go func() {
				defer close(answered)
				status, body = trade()
			}()
			testwait.Receive(t, "the refusal of a trade that began no transaction", answered)
			expectTrade(t, "the trade without its counts", status, body, http.StatusServiceUnavailable, "temporarily_unavailable",
				"How often access was lost could not be read; try again.")
			if calls := d.standIn.Calls() - before; calls != 0 {
				t.Errorf("the trade without its counts asked Dispatch %d times, want none", calls)
			}
		})
	}
}

// The first policy asks Dispatch nothing, so the trade reads its counts only once the second one has overtaken it.
func TestATradeThatAPolicyOvertakesIsRefusedWithoutItsCounts(t *testing.T) {
	t.Parallel()
	d, clk := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person), &activatingClock{Clock: clock.Real()}
	f := newExchangeFixture(t, func(c *oauth.Config) {
		d.configure(c)
		c.Exchange.ProjectsUnder, c.Exchange.Clock = requests.ProjectsByPolicy, clk
	}, listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil))
	d.keepsIn(f.fixture)
	st, secrets := &store.Store{Pool: f.pool}, memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "v"))
	loader := func(generation int, checks bool) policy.Loader {
		loader := policytest.Loader(secrets)
		loader.Configuration.ProjectChecks = checks
		loader.Profiles = policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"profiles":[]}`, generation))
		return policytest.Bind(loader, st)
	}
	serving, err := policy.NewCurrentOn(t.Context(), loader(1, false), 24*time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	second := loader(2, true)
	next, err := policy.NewCandidateOn(t.Context(), second, nil)
	if err != nil {
		t.Fatal(err)
	}
	serving.HoldCandidate(t.Context(), next, nil)
	oauth.SetPolicy(f.provider, serving)
	clk.activate = func() {
		if err := policytest.ActivateGeneration(context.Background(), second, st, nil); err != nil {
			t.Errorf("activate generation 2: %v", err)
		}
	}
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	form, key := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), newKey(t)

	// The counts are not read while this stands, and a trade whose transaction shares them waits for its end.
	held, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := held.Exec(t.Context(), `lock table access_counts in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var status int
	var body map[string]any
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		status, body = f.exchange(t, form, key)
	}()
	testwait.Receive(t, "the refusal of a trade that began no second transaction", answered)
	expectTrade(t, "the overtaken trade without its counts", status, body, http.StatusServiceUnavailable, "temporarily_unavailable",
		"How often access was lost could not be read; try again.")
	if generation := serving.Get().Head.ProfileGeneration; generation != 2 {
		t.Errorf("the broker serves generation %d once the trade is refused, want 2", generation)
	}
}
