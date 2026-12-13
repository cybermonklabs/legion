package oauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
)

const projectReadUnavailable = "The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server. Dispatch could not be asked whether the token's person sees the projects it names; try again."

func TestADeveloperBoxTradeIsAnsweredAsOnMainWhileNoProjectIsClosed(t *testing.T) {
	t.Parallel()
	t.Run("earlier Dispatch", testEarlierDispatchTrades)
	t.Run("no project answer", testTradesWithoutProjectAnswers)
	t.Run("aged answers", testTradesWithAgedProjectAnswers)
}

func testEarlierDispatchTrades(t *testing.T) {
	client := compatibilityAccess(t, func(w http.ResponseWriter, r *http.Request) {
		who := r.URL.Query().Get("person")
		kind := "full"
		if who == otherPerson {
			kind = "restricted"
		}
		switch r.URL.Path {
		case "/api/v1/access/person":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"person":%q,"member_kind":%q,"held":false,"as_of":%q}`, who, kind, time.Now().UTC().Format(time.RFC3339Nano))
		case "/api/v1/access/projects/" + project:
			answerPublicProject(w, project, who, kind)
		default:
			http.NotFound(w, r)
		}
	})
	f := newSignInFixtureWith(t, func(c *oauth.Config) {
		c.Exchange.Projects = client
		c.DispatchSignIn = true
	})
	machineKey := newKey(t)
	machine := f.devBoxToken(t, machineKey, person)
	renewal := withProjects(exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), project)
	projects := []string{project}
	t.Run("full member machine login", func(t *testing.T) {
		f.introspectsProjects(t, f.exchanged(t, renewal, machineKey), oauthwire.ProjectScopePerson, projects)
	})
	t.Run("limited member machine login", func(t *testing.T) {
		key := newKey(t)
		login := f.devBoxToken(t, key, otherPerson)
		form := withProjects(exchangeForm(login, oauthwire.SubjectTokenTypeAccessToken, "limited-box"), project)
		f.introspectsProjects(t, f.exchanged(t, form, key), oauthwire.ProjectScopePerson, projects)
	})
	t.Run("sign-in on a machine", func(t *testing.T) {
		form := withProjects(f.personTrade(t, "ada-machine-signin"), project)
		f.introspectsProjects(t, f.exchanged(t, form, newKey(t)), oauthwire.ProjectScopePerson, projects)
	})
	t.Run("Dispatch sign-in", func(t *testing.T) {
		key := newKey(t)
		login := f.signInToken(t, key, person, []string{oauthwire.ScopePerson})
		form := withProjects(exchangeForm(login, oauthwire.SubjectTokenTypeAccessToken, "ada-dispatch-signin"), project)
		f.introspectsProjects(t, f.exchanged(t, form, key), oauthwire.ProjectScopeConsented, projects)
	})
	t.Run("machine login renewal", func(t *testing.T) {
		f.introspectsProjects(t, f.exchanged(t, renewal, machineKey), oauthwire.ProjectScopePerson, projects)
	})
}

// answerPublicProject uses main's project answer shape, with no closed_to_developer_boxes key.
func answerPublicProject(w http.ResponseWriter, key, who, kind string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"project": key, "visibility": "public", "owner": person, "person": who,
		"member_kind": kind, "visible": true, "slack_channels": []string{},
	})
}

func compatibilityAccess(t *testing.T, handler http.HandlerFunc) *projectaccess.Client {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	return projectaccess.New(s.URL, projectaccesstest.StaticAccount("broker-account"), s.Client())
}

func testTradesWithoutProjectAnswers(t *testing.T) {
	for _, row := range []struct {
		name           string
		dispatchStatus int // zero leaves Exchange.Projects nil
		wantStatus     int
		wantError      string
		wantText       string
	}{
		{"no access route", http.StatusNotFound, 503, "temporarily_unavailable", projectReadUnavailable},
		{"broker account refused", http.StatusForbidden, 500, "server_error", "The authorization server encountered an unexpected condition that prevented it from fulfilling the request. Dispatch refused the broker's own account token (BROKER_PROJECT_ACCESS_TOKEN_FILE), or the broker could not read that file, so this broker cannot check the token's projects: its operator mounts the file and lists the broker's account as one Dispatch answers."},
		{"no project check configured", 0, 400, "invalid_request", "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. The token names projects, and this broker checks no project against Dispatch: its operator sets BROKER_PROJECT_ACCESS_URL and BROKER_PROJECT_ACCESS_TOKEN_FILE to take a list of projects."},
	} {
		t.Run(row.name, func(t *testing.T) {
			var reads atomic.Int32
			f := newSignInFixtureWith(t, func(c *oauth.Config) {
				if row.dispatchStatus != 0 {
					c.Exchange.Projects = compatibilityAccess(t, func(w http.ResponseWriter, _ *http.Request) {
						reads.Add(1)
						http.Error(w, http.StatusText(row.dispatchStatus), row.dispatchStatus)
					})
				}
			})
			key := newKey(t)
			// Main verifies a machine sign-in's person against the sign-in domain. Unlike a
			// machine login, this trade does not need Dispatch for the person's member kind.
			f.introspectsProjects(t, f.exchanged(t, f.personTrade(t, "ada-without-project"), key), oauthwire.ProjectScopePerson, nil)
			if got := reads.Load(); got != 0 {
				t.Fatalf("a trade without a project made %d reads, want none", got)
			}
			status, body := f.exchange(t, withProjects(f.personTrade(t, "ada-with-project"), project), key)
			refusedExactly(t, status, body, row.wantStatus, row.wantError, row.wantText)
		})
	}
}

func refusedExactly(t *testing.T, status int, body map[string]any, wantStatus int, code, text string) {
	t.Helper()
	if status != wantStatus || body["error"] != code || body["access_token"] != nil || body["error_description"] != text {
		t.Fatalf("exchange = %d %v %q, want %d %s with no access token and description %q", status, body["error"], body["error_description"], wantStatus, code, text)
	}
}

// testTradesWithAgedProjectAnswers holds the age check of the answers a trade rests on: each pass
// reads the person's sight of each project and then each project's state (naming no person), and
// an answer Dispatch gave that ages past projectaccess.CacheTTL by the pre-commit check rolls the
// first transaction back and reads every answer afresh. A reread Dispatch does not answer is
// decided by the answer this process read last, which is not aged, so that trade mints as well;
// a second attempt whose fresh answers age too is refused.
func testTradesWithAgedProjectAnswers(t *testing.T) {
	for _, row := range []struct {
		name         string
		failReread   bool
		ageBoth      bool
		wantToken    bool
		wantAttempts int
	}{
		{name: "fresh answers mint a token", wantToken: true, wantAttempts: 2},
		{name: "failed reread", failReread: true, wantToken: true, wantAttempts: 2},
		{name: "second attempt is also late", ageBoth: true, wantAttempts: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			const secondProject = "PRIV" // sorts after project
			const session = "ada-rechecked-signin"
			var (
				now      = time.Now()
				elapsed  atomic.Int64
				mu       sync.Mutex
				reads    = map[string]int{} // each project's reads of its person's sight
				states   = map[string]int{} // each project's reads of its state
				attempts []int64
				f        *signInFixture
				before   exchangeRowCounts
			)
			client := compatibilityAccess(t, func(w http.ResponseWriter, r *http.Request) {
				var key string
				switch r.URL.Path {
				case "/api/v1/access/projects/" + project:
					key = project
				case "/api/v1/access/projects/" + secondProject:
					key = secondProject
				default:
					t.Errorf("unexpected access route: %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				who := r.URL.Query().Get("person")
				mu.Lock()
				count := reads
				if who == "" {
					count = states
				}
				count[key]++
				read := count[key]
				if who != "" && key == project && read == 2 {
					if len(attempts) != 1 {
						t.Errorf("Dispatch reread after %d transaction attempts, want 1", len(attempts))
					} else {
						var state string
						err := f.pool.QueryRow(r.Context(), `select pg_xact_status($1::bigint::text::xid8)`, attempts[0]).Scan(&state)
						if err != nil || state != "aborted" {
							t.Errorf("first transaction during Dispatch reread = %q, %v, want aborted", state, err)
						}
					}
					if got, err := readExchangeRowCounts(r.Context(), f); err != nil || got != before {
						t.Errorf("rows during Dispatch reread = %+v, %v, want %+v", got, err, before)
					}
				}
				mu.Unlock()
				if who != "" && key == project && read == 1 {
					// Keep the second project's cached answer young at the first age fence. A
					// retry that forgets Fresh would read this project only once.
					elapsed.Add(int64(projectaccess.CacheTTL / 2))
				}
				if row.failReread && key == secondProject && read == 2 {
					http.Error(w, "Dispatch unavailable", http.StatusServiceUnavailable)
					return
				}
				answerPublicProject(w, key, who, "full")
			})
			client.UseClock(func() time.Time { return now.Add(time.Duration(elapsed.Load())) })
			f = newSignInFixtureWith(t, func(c *oauth.Config) {
				c.Exchange.Projects = client
				c.Exchange.PersonSignIns = realSignIns
				c.Exchange.MachineCredentials = func(ctx context.Context, cred oauth.MachineCredential) (string, error) {
					id, err := recordCredential(ctx, cred)
					if err != nil {
						return "", err
					}
					tx, ok := oauthstore.TxFrom(ctx)
					if !ok {
						return "", errors.New("no exchange transaction")
					}
					var xid int64
					if err := tx.QueryRow(ctx, `select txid_current()`).Scan(&xid); err != nil {
						return "", err
					}
					mu.Lock()
					attempts = append(attempts, xid)
					attempt := len(attempts)
					mu.Unlock()
					// This hook runs after the project checks and inside the write transaction.
					if attempt == 1 {
						elapsed.Add(int64(projectaccess.CacheTTL / 2))
					} else if row.ageBoth {
						elapsed.Add(int64(projectaccess.CacheTTL))
					}
					return id, nil
				}
			})
			var err error
			before, err = readExchangeRowCounts(t.Context(), f)
			if err != nil {
				t.Fatal(err)
			}
			form := withProjects(f.personTrade(t, session), project+" "+secondProject)
			status, body := f.exchange(t, form, newKey(t))
			want := before
			if row.wantToken {
				f.introspectsProjects(t, accessTokenOf(t, status, body), oauthwire.ProjectScopePerson, []string{project, secondProject})
				want = exchangeRowCounts{before.tokens + 1, before.bindings + 1, before.credentials + 1, before.signIns + 1}
			} else {
				refusedExactly(t, status, body, 503, "temporarily_unavailable", projectReadUnavailable)
			}
			if got, err := readExchangeRowCounts(t.Context(), f); err != nil || got != want {
				t.Fatalf("rows after exchange = %+v, %v, want %+v", got, err, want)
			}
			mu.Lock()
			defer mu.Unlock()
			for _, key := range []string{project, secondProject} {
				if got := reads[key]; got != 2 {
					t.Errorf("Dispatch reads of %s's sight = %d, want 2", key, got)
				}
				if got := states[key]; got != 2 {
					t.Errorf("Dispatch reads of %s's state = %d, want 2", key, got)
				}
			}
			if len(attempts) != row.wantAttempts || (len(attempts) == 2 && attempts[0] == attempts[1]) {
				t.Fatalf("exchange transactions = %v, want %d distinct transactions", attempts, row.wantAttempts)
			}
		})
	}
}

type exchangeRowCounts struct{ tokens, bindings, credentials, signIns int }

func readExchangeRowCounts(ctx context.Context, f *signInFixture) (counts exchangeRowCounts, err error) {
	err = f.pool.QueryRow(ctx, `select
		(select count(*) from oauth_access_tokens) + (select count(*) from oauth_narrowed_access_tokens),
		(select count(*) from oauth_session_bindings),
		(select count(*) from launcher_credentials),
		(select count(*) from person_signins)`).Scan(&counts.tokens, &counts.bindings, &counts.credentials, &counts.signIns)
	return counts, err
}
