package projectrepos_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// admittedStandIn serves PRIV, which has admitted acme/pub alone while an open join names
// acme/joining, so the repository answer (R7) lists both and the admitted answer (R13) lists
// acme/pub; and EMPTY, which has admitted none.
func admittedStandIn(t *testing.T) *projectaccesstest.Server {
	t.Helper()
	return projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV":  {Visibility: "private", Resolved: []string{"acme/joining", "acme/pub"}, Admitted: []string{"acme/pub"}},
		"EMPTY": {Visibility: "private", Resolved: []string{"acme/joining"}},
	}, nil)
}

// TestTheAdmittedRepositoriesClientReadsTheAdmittedRoute: the named admitted method asks
// GET /api/v1/access/projects/{key}/admitted-repositories, naming itself and the broker's build in
// its User-Agent, with the broker's own bearer, and answers the admitted list: acme/pub alone,
// never the repository answer's acme/joining, which an open join names, and [] (never nil) for a
// project that admitted none. New's client on the same Dispatch and account still asks the
// repository route and answers both repositories, so neither client reads the other's route. A
// relay in front of the stand-in records each path and User-Agent the clients sent.
func TestTheAdmittedRepositoriesClientReadsTheAdmittedRoute(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	var mu sync.Mutex
	var sent []string
	server := admittedStandIn(t)
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	relay := httputil.NewSingleHostReverseProxy(target)
	recorder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, r.URL.Path+" "+r.UserAgent())
		mu.Unlock()
		relay.ServeHTTP(w, r)
	}))
	t.Cleanup(recorder.Close)

	admitted := projectrepos.New(recorder.URL, server.Account, nil)
	admitted.Commit = commit
	got, err := admitted.AdmittedRepositories(t.Context(), "PRIV")
	if err != nil || !reflect.DeepEqual(got, []string{"acme/pub"}) {
		t.Fatalf("the admitted client's Repositories(PRIV) = %q, %v; want [acme/pub], never the open join's acme/joining", got, err)
	}
	if got, err := admitted.AdmittedRepositories(t.Context(), "EMPTY"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("the admitted client's Repositories(EMPTY) = %#v, %v; want [], not nil", got, err)
	}
	resolved := projectrepos.New(recorder.URL, server.Account, nil)
	if got, err := resolved.Repositories(t.Context(), "PRIV"); err != nil || !reflect.DeepEqual(got, []string{"acme/joining", "acme/pub"}) {
		t.Fatalf("the repository client's Repositories(PRIV) = %q, %v; want both repositories, as R7 lists them", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"/api/v1/access/projects/PRIV/admitted-repositories envoy-broker-project-repositories/" + commit,
		"/api/v1/access/projects/EMPTY/admitted-repositories envoy-broker-project-repositories/" + commit,
		"/api/v1/access/projects/PRIV/repositories envoy-broker-project-repositories/(devel)",
	}
	if !reflect.DeepEqual(sent, want) {
		t.Fatalf("the clients asked %q, want %q", sent, want)
	}
}

// TestTheAdmittedRepositoriesClientAsksDispatchEveryTime: no admitted answer is kept, so a list
// Dispatch changed between two reads (a ready join a write made a member, then a repository that
// left at a return to public) is each read's own answer, and each read is one call of the route.
func TestTheAdmittedRepositoriesClientAsksDispatchEveryTime(t *testing.T) {
	server := admittedStandIn(t)
	client := projectrepos.New(server.URL, server.Account, nil)
	for i, list := range [][]string{{"acme/pub"}, {"acme/joining", "acme/pub"}, {"acme/joining"}} {
		server.SetAdmitted("PRIV", list)
		got, err := client.AdmittedRepositories(t.Context(), "PRIV")
		if err != nil || !reflect.DeepEqual(got, list) {
			t.Fatalf("read %d: Repositories(PRIV) = %q, %v; want %q, the list Dispatch holds now", i+1, got, err, list)
		}
		if calls := server.AdmittedCalls(); calls != i+1 {
			t.Fatalf("after read %d the admitted route was asked %d times; want %d, one per read", i+1, calls, i+1)
		}
	}
}

// TestAdmittedRepositoriesReadsOnlyAWholeMatchingAnswer: the admitted reader answers a list only
// for a 200 whose body is the asked project's whole two-key answer, [] (never nil) for an empty
// one, and every other outcome is an error and no list, read by the admitted answer's own strict
// reader and not the repository answer's: another project's answer, a third key, a key twice, no
// project, no list or a null one, a repository that is no owner/name or no string, a list out of
// order or naming a repository twice, a partial body, a second value and a body past the bound;
// Dispatch's 401 and 403 to the broker's own token (dispatchread.ErrBrokerRefused), its 404 for a
// project it does not hold or a route it does not serve, and its 503 of a read that failed. A
// transfer cut short of its Content-Length, a connection closed with no answer and the read's
// Timeout passing are dispatchread.ErrNoAnswer. The repository route goes on answering while the
// admitted route fails, so each error is the admitted route's own, and none names the bearer.
func TestAdmittedRepositoriesReadsOnlyAWholeMatchingAnswer(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		body   string
		// want is the list read, and nil for an error and no list.
		want []string
		// is is the error a refused read wraps, nil for none in particular.
		is error
	}{
		{"a valid empty answer", http.StatusOK, `{"project":"PRIV","repositories":[]}`, []string{}, nil},
		{"a valid full answer", http.StatusOK, `{"repositories":["acme/pub","acme/two"],"project":"PRIV"}`, []string{"acme/pub", "acme/two"}, nil},
		{"another project's answer", http.StatusOK, `{"project":"OTHER","repositories":["acme/pub"]}`, nil, nil},
		{"the project in lower case", http.StatusOK, `{"project":"priv","repositories":["acme/pub"]}`, nil, nil},
		{"a third key", http.StatusOK, `{"project":"PRIV","repositories":["acme/pub"],"repository_ids":[1]}`, nil, nil},
		{"a key twice", http.StatusOK, `{"project":"PRIV","repositories":[],"repositories":["acme/pub"]}`, nil, nil},
		{"no project", http.StatusOK, `{"repositories":["acme/pub"]}`, nil, nil},
		{"no list", http.StatusOK, `{"project":"PRIV"}`, nil, nil},
		{"a null list", http.StatusOK, `{"project":"PRIV","repositories":null}`, nil, nil},
		{"a repository that is no owner/name", http.StatusOK, `{"project":"PRIV","repositories":["acme"]}`, nil, nil},
		{"an invalid owner", http.StatusOK, `{"project":"PRIV","repositories":["-acme/pub"]}`, nil, nil},
		{"a Unicode owner", http.StatusOK, `{"project":"PRIV","repositories":["acm\u212a/pub"]}`, nil, nil},
		{"an invalid repository name", http.StatusOK, `{"project":"PRIV","repositories":["acme/a?b"]}`, nil, nil},
		{"a path dot", http.StatusOK, `{"project":"PRIV","repositories":["acme/.."]}`, nil, nil},
		{"a repository that is no string", http.StatusOK, `{"project":"PRIV","repositories":[1]}`, nil, nil},
		{"a list out of order", http.StatusOK, `{"project":"PRIV","repositories":["acme/two","acme/pub"]}`, nil, nil},
		{"a repository named twice", http.StatusOK, `{"project":"PRIV","repositories":["acme/pub","acme/pub"]}`, nil, nil},
		{"a partial list", http.StatusOK, `{"project":"PRIV","repositories":["acme/pub"`, nil, nil},
		{"a second value", http.StatusOK, `{"project":"PRIV","repositories":["acme/pub"]}{}`, nil, nil},
		{"a body past the bound", http.StatusOK, `{"project":"PRIV","repositories":["` + strings.Repeat("a", projectrepos.MaxAnswerBytes) + `/b"]}`, nil, nil},
		{"Dispatch's 401", http.StatusUnauthorized, `{"code":"ACCESS_ACCOUNT_REQUIRED","error":"not an access account"}`, nil, dispatchread.ErrBrokerRefused},
		{"Dispatch's 403", http.StatusForbidden, `{"code":"ACCESS_ACCOUNT_REQUIRED","error":"not an access account"}`, nil, dispatchread.ErrBrokerRefused},
		{"a project Dispatch does not hold", http.StatusNotFound, `{"code":"PROJECT_NOT_FOUND","error":"no such project"}`, nil, nil},
		{"a Dispatch that serves no such route", http.StatusNotFound, "404 page not found\n", nil, nil},
		{"Dispatch's 503", http.StatusServiceUnavailable, `{"code":"ADMITTED_REPOSITORIES_UNREAD","error":"the read failed"}`, nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := admittedStandIn(t)
			server.SetAdmittedAnswer(row.status, row.body)
			got, err := projectrepos.New(server.URL, server.Account, nil).AdmittedRepositories(t.Context(), "PRIV")
			switch {
			case row.want != nil && (err != nil || !reflect.DeepEqual(got, row.want)):
				t.Fatalf("AdmittedRepositories(PRIV) answered %d %q = %#v, %v; want %#v", row.status, row.body, got, err, row.want)
			case row.want == nil && (err == nil || got != nil):
				t.Fatalf("AdmittedRepositories(PRIV) answered %d %q = %q, %v; want an error and no list", row.status, row.body, got, err)
			case row.is != nil && !errors.Is(err, row.is):
				t.Fatalf("AdmittedRepositories(PRIV) answered %d = %v; want %v", row.status, err, row.is)
			case err != nil && (!strings.Contains(err.Error(), "PRIV") || strings.Contains(err.Error(), server.Token)):
				t.Fatalf("the error %q does not name PRIV, or names the broker's bearer", err)
			}
			if calls := server.AdmittedCalls(); calls != 1 {
				t.Fatalf("the admitted route was asked %d times; want 1", calls)
			}
			if resolved, err := projectrepos.New(server.URL, server.Account, nil).Repositories(t.Context(), "PRIV"); err != nil || len(resolved) != 2 {
				t.Fatalf("the repository route answered %q, %v while the admitted route was answered %d; want its two repositories", resolved, err, row.status)
			}
		})
	}
	for _, row := range []struct {
		name  string
		serve http.HandlerFunc
	}{
		{"a transfer cut short of its Content-Length", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"project":"PRIV","repositories":[`))
		}},
		{"a connection closed with no answer", func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack the admitted read's connection: %v", err)
				return
			}
			_ = conn.Close()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := httptest.NewServer(row.serve)
			t.Cleanup(server.Close)
			got, err := projectrepos.New(server.URL, projectaccesstest.StaticAccount("token"), nil).AdmittedRepositories(t.Context(), "PRIV")
			if got != nil || !errors.Is(err, dispatchread.ErrNoAnswer) {
				t.Fatalf("AdmittedRepositories(PRIV) over %s = %q, %v; want dispatchread.ErrNoAnswer and no list", row.name, got, err)
			}
		})
	}
	t.Run("the read's Timeout passing", func(t *testing.T) {
		arrived := make(chan struct{}, 1)
		stalled := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case arrived <- struct{}{}:
			case <-r.Context().Done():
				return
			}
			<-r.Context().Done()
		}))
		// Close alone stops it (docs/testing.md, "A fake HTTP server whose client gives up on
		// requests"), as in TestProjectRepositoriesClientGivesUpAfterTwoSeconds.
		t.Cleanup(stalled.Close)
		start := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
		fake := clocktest.New(start)
		client := projectrepos.NewOn(fake, stalled.URL, projectaccesstest.StaticAccount("token"), nil)
		type read struct {
			got []string
			err error
		}
		done := make(chan read, 1)
		go func() {
			got, err := client.AdmittedRepositories(t.Context(), "PRIV")
			done <- read{got, err}
		}()
		testwait.Receive(t, "the read's request at the Dispatch that never answers", arrived)
		fake.AwaitArmedAt(t, "the read's timeout", start.Add(projectrepos.Timeout))
		select {
		case r := <-done:
			t.Fatalf("AdmittedRepositories(PRIV) returned %q, %v before the fake clock reached the read's timeout", r.got, r.err)
		default:
		}
		fake.Advance(projectrepos.Timeout)
		r := testwait.Receive(t, "the read, once the fake clock reached its timeout", done)
		if r.got != nil || !errors.Is(r.err, dispatchread.ErrNoAnswer) {
			t.Fatalf("AdmittedRepositories(PRIV) from a Dispatch that never answers = %q, %v; want dispatchread.ErrNoAnswer and no list", r.got, r.err)
		}
	})
	t.Run("no project key", func(t *testing.T) {
		server := admittedStandIn(t)
		got, err := projectrepos.New(server.URL, server.Account, nil).AdmittedRepositories(t.Context(), "priv")
		if err == nil || got != nil || server.AdmittedCalls() != 0 {
			t.Fatalf("AdmittedRepositories(priv) = %q, %v after %d calls; want an error, no list and no call", got, err, server.AdmittedCalls())
		}
	})
}
