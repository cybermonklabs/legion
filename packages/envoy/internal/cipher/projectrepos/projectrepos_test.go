package projectrepos_test

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// standIn serves PRIV, whose issues resolve to acme/pub and acme/two, and EMPTY, whose issues
// resolve to none. Each also holds another list of its own (projectaccesstest.Row.Repositories),
// which no answer carries and the repository answer must not: a client that read it would answer
// acme/member.
func standIn(t *testing.T) *projectaccesstest.Server {
	t.Helper()
	return projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV":  {Visibility: "private", Repositories: []string{"acme/member"}, Resolved: []string{"acme/pub", "acme/two"}},
		"EMPTY": {Visibility: "private", Repositories: []string{"acme/member"}},
	}, nil)
}

func clientOf(server *projectaccesstest.Server) *projectrepos.Client {
	return projectrepos.New(server.URL, server.Account, nil)
}

// TestTheReadNamesItself: every read names the repository client and the broker's build in its
// User-Agent, so Dispatch's access log tells this client's reads from other callers'; a
// broker whose build names no commit sends `(devel)`. The reads are on /api/v2, the one version
// that serves the route.
func TestTheReadNamesItself(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct{ commit, want string }{
		{commit, "envoy-broker-project-repositories/" + commit},
		{"", "envoy-broker-project-repositories/(devel)"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			var mu sync.Mutex
			var sent []string
			recorder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				sent = append(sent, r.URL.Path+" "+r.UserAgent())
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"project":"PRIV","repositories":["acme/pub"]}`))
			}))
			t.Cleanup(recorder.Close)
			client := projectrepos.New(recorder.URL, projectaccesstest.StaticAccount("token"), nil)
			client.Commit = tc.commit
			if _, err := client.Repositories(t.Context(), "PRIV"); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := []string{"/api/v2/access/projects/PRIV/repositories " + tc.want}
			if !reflect.DeepEqual(sent, want) {
				t.Fatalf("the client asked %q, want %q", sent, want)
			}
		})
	}
}

// TestProjectRepositoriesClientReadsDispatchsList: the list Dispatch answers for the project, read
// with the broker's own bearer, and an empty list, never nil, for a project none of whose issues
// resolves to a repository.
func TestProjectRepositoriesClientReadsDispatchsList(t *testing.T) {
	client := clientOf(standIn(t))
	got, err := client.Repositories(t.Context(), "PRIV")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"acme/pub", "acme/two"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Repositories(PRIV) = %q, want %q", got, want)
	}
	got, err = client.Repositories(t.Context(), "EMPTY")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("Repositories(EMPTY) = %#v, want an empty list that is not nil", got)
	}
}

// TestProjectRepositoriesClientAsksDispatchEveryTime: no answer is kept, so a list Dispatch changed
// between two reads is the second read's answer, and each read is one call.
func TestProjectRepositoriesClientAsksDispatchEveryTime(t *testing.T) {
	server := standIn(t)
	client := clientOf(server)
	if _, err := client.Repositories(t.Context(), "PRIV"); err != nil {
		t.Fatal(err)
	}
	server.SetRepositories("PRIV", []string{"acme/pub"})
	got, err := client.Repositories(t.Context(), "PRIV")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"acme/pub"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Repositories(PRIV) after Dispatch's list changed = %q, want %q: an answer is never kept", got, want)
	}
	if calls := server.Calls(); calls != 2 {
		t.Fatalf("two reads asked Dispatch %d times, want 2", calls)
	}
}

// TestProjectRepositoriesClientRefusesWhatIsNoWholeAnswer: every answer but a 200 whose body is
// the asked project's whole list is an error, and no list: Dispatch's 503, every other status (a
// project it does not hold, a Dispatch that serves no such route, one refusing the broker's
// token), a body that is no JSON, one about another project, one with no list or a list that is
// no list of owner/name strings, and one past the bound. The body is read strictly, as Dispatch
// writes it: its two keys in their own case, each once, no other key, and the list sorted
// byte-wise with each repository once, so no body is read as an answer it does not spell.
func TestProjectRepositoriesClientRefusesWhatIsNoWholeAnswer(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		body   string
	}{
		{"Dispatch's 503", http.StatusServiceUnavailable, `{"code":"REPOSITORIES_UNRESOLVED","error":"too deep"}`},
		{"a project Dispatch does not hold", http.StatusNotFound, `{"code":"PROJECT_NOT_FOUND","error":"no such project"}`},
		{"a Dispatch that serves no such route", http.StatusNotFound, "404 page not found\n"},
		{"Dispatch refusing the broker's token", http.StatusForbidden, `{"code":"FORBIDDEN","error":"not an access account"}`},
		{"a body that is no JSON", http.StatusOK, `{"project":"PRIV","repositories":["acme/pub"`},
		{"a body that is no object", http.StatusOK, `["acme/pub"]`},
		{"another project's answer", http.StatusOK, `{"project":"OTHER","repositories":["acme/pub"]}`},
		{"no project", http.StatusOK, `{"repositories":["acme/pub"]}`},
		{"no list", http.StatusOK, `{"project":"PRIV"}`},
		{"a null list", http.StatusOK, `{"project":"PRIV","repositories":null}`},
		{"a list of numbers", http.StatusOK, `{"project":"PRIV","repositories":[1]}`},
		{"a repository with no owner", http.StatusOK, `{"project":"PRIV","repositories":["pub"]}`},
		{"a repository with two slashes", http.StatusOK, `{"project":"PRIV","repositories":["acme/pub/x"]}`},
		{"a repository with an empty name", http.StatusOK, `{"project":"PRIV","repositories":["acme/"]}`},
		{"a repository with a space", http.StatusOK, `{"project":"PRIV","repositories":["acme/p ub"]}`},
		{"a second value after the answer", http.StatusOK, `{"project":"PRIV","repositories":[]} {}`},
		{"a body past the bound", http.StatusOK, `{"project":"PRIV","repositories":["` + strings.Repeat("a", projectrepos.MaxAnswerBytes) + `/b"]}`},
		{"the project written twice", http.StatusOK, `{"project":"OTHER","project":"PRIV","repositories":["acme/pub"]}`},
		{"the list written twice", http.StatusOK, `{"project":"PRIV","repositories":[],"repositories":["acme/pub"]}`},
		{"the project's key in another case", http.StatusOK, `{"PROJECT":"PRIV","repositories":["acme/pub"]}`},
		{"the list's key in another case", http.StatusOK, `{"project":"PRIV","Repositories":["acme/pub"]}`},
		{"a key Dispatch does not write", http.StatusOK, `{"project":"PRIV","repositories":["acme/pub"],"owner":"alice"}`},
		{"a list out of order", http.StatusOK, `{"project":"PRIV","repositories":["acme/two","acme/pub"]}`},
		{"a repository named twice", http.StatusOK, `{"project":"PRIV","repositories":["acme/pub","acme/pub"]}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := standIn(t)
			server.SetAnswer(row.status, row.body)
			got, err := clientOf(server).Repositories(t.Context(), "PRIV")
			if err == nil || got != nil {
				t.Fatalf("Repositories(PRIV) answered %d %q = %q, %v; want an error and no list", row.status, row.body, got, err)
			}
			if strings.Contains(err.Error(), server.Token) {
				t.Fatalf("the error %q names the broker's bearer", err)
			}
		})
	}
}

// TestProjectRepositoriesClientGivesUpAfterTwoSeconds: a Dispatch that never answers is given
// Timeout, 2 s from the read's start, and then the read is dispatchread.ErrNoAnswer, never a list.
// The read arms its timeout on the client's clock, a fake here, at exactly Timeout on from the
// fake's start; it has not returned while the fake stands at its start, and it returns once the
// fake has moved Timeout on. The stand-in holds each request until the request's own context ends
// and keeps no timer, so nothing but the read's timeout ends the read.
func TestProjectRepositoriesClientGivesUpAfterTwoSeconds(t *testing.T) {
	if projectrepos.Timeout != 2*time.Second {
		t.Fatalf("Timeout = %s, want 2s", projectrepos.Timeout)
	}
	arrived := make(chan struct{}, 1)
	stalled := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case arrived <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		<-r.Context().Done()
	}))
	// Close alone stops it (docs/testing/a-fake-http-server-whose-client-gives-up-on-requests.md, "A fake HTTP server whose client gives up on
	// requests"): its handler reads no body and fails the test on nothing. Close waits for the
	// handler, which returns once the read hangs up; the read runs under t.Context(), which ends
	// before the cleanups run, so a test that failed before the read ended does not hold Close.
	t.Cleanup(stalled.Close)
	start := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	client := projectrepos.NewOn(fake, stalled.URL, projectaccesstest.StaticAccount("token"), nil)
	type read struct {
		got []string
		err error
	}
	done := make(chan read, 1)
	go func() {
		got, err := client.Repositories(t.Context(), "PRIV")
		done <- read{got, err}
	}()
	testwait.Receive(t, "the read's request at the Dispatch that never answers", arrived)
	fake.AwaitArmedAt(t, "the read's timeout", start.Add(projectrepos.Timeout))
	select {
	case r := <-done:
		t.Fatalf("Repositories(PRIV) returned %q, %v before the fake clock reached the read's timeout", r.got, r.err)
	default:
	}
	fake.Advance(projectrepos.Timeout)
	r := testwait.Receive(t, "the read, once the fake clock reached its timeout", done)
	if r.got != nil || !errors.Is(r.err, dispatchread.ErrNoAnswer) {
		t.Fatalf("Repositories(PRIV) from a Dispatch that never answers = %q, %v; want dispatchread.ErrNoAnswer and no list", r.got, r.err)
	}
}

type repoRoundTripper func(*http.Request) (*http.Response, error)

func (f repoRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestTheRepositoryReaderBoundsItsReadOnTheDefaultClock(t *testing.T) {
	t.Parallel()
	server := standIn(t)
	var calls int
	transport := repoRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		deadline, ok := req.Context().Deadline()
		if !ok {
			t.Fatalf("outbound request carried no context deadline, want one within %s", projectrepos.Timeout)
		}
		if left := time.Until(deadline); left <= 0 || left > projectrepos.Timeout {
			t.Fatalf("outbound request had deadline in %s, want (0, %s]", left, projectrepos.Timeout)
		}
		return http.DefaultTransport.RoundTrip(req)
	})
	client := projectrepos.New(server.URL, server.Account, &http.Client{Transport: transport})
	got, err := client.Repositories(t.Context(), "PRIV")
	if err != nil || !reflect.DeepEqual(got, []string{"acme/pub", "acme/two"}) {
		t.Fatalf("Repositories(PRIV) = %q, %v; want [acme/pub acme/two], nil", got, err)
	}
	if calls != 1 {
		t.Fatalf("saw %d outbound requests to Dispatch, want 1", calls)
	}
}

// TestProjectRepositoriesClientAsksNothingWithoutItsToken: an account token the broker cannot read
// is dispatchread.ErrBrokerRefused naming the setting that holds this client's token file,
// BROKER_PROJECT_REPOSITORIES_TOKEN_FILE, and not the membership client's, and Dispatch is asked
// nothing.
func TestProjectRepositoriesClientAsksNothingWithoutItsToken(t *testing.T) {
	server := standIn(t)
	missing := filepath.Join(t.TempDir(), "token")
	client := projectrepos.New(server.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_REPOSITORIES_TOKEN_FILE", missing), nil)
	got, err := client.Repositories(t.Context(), "PRIV")
	if !errors.Is(err, fs.ErrNotExist) || !errors.Is(err, dispatchread.ErrBrokerRefused) || got != nil ||
		!strings.Contains(err.Error(), "BROKER_PROJECT_REPOSITORIES_TOKEN_FILE") || strings.Contains(err.Error(), "BROKER_PROJECT_ACCESS_TOKEN_FILE") {
		t.Fatalf("Repositories with an unreadable token = %q, %v; want ErrBrokerRefused naming BROKER_PROJECT_REPOSITORIES_TOKEN_FILE alone and wrapping the read's", got, err)
	}
	if calls := server.Calls(); calls != 0 {
		t.Fatalf("Dispatch was asked %d times, want none", calls)
	}
}

// TestProjectRepositoriesClientCallsARefusedTokenTheBrokersOwn: Dispatch answering 401 or 403 to
// the broker's own account token is dispatchread.ErrBrokerRefused naming the code, as it is to the
// membership client: the broker's own credential is broken, a misconfiguration and not Dispatch
// out of reach. A 503 is not.
func TestProjectRepositoriesClientCallsARefusedTokenTheBrokersOwn(t *testing.T) {
	server := standIn(t)
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		server.SetAnswer(status, `{"code":"ACCESS_ACCOUNT_REQUIRED","error":"not an access account"}`)
		got, err := clientOf(server).Repositories(t.Context(), "PRIV")
		if !errors.Is(err, dispatchread.ErrBrokerRefused) || !strings.Contains(err.Error(), "ACCESS_ACCOUNT_REQUIRED") || got != nil {
			t.Fatalf("Repositories answered %d = %q, %v; want ErrBrokerRefused naming the code, and no list", status, got, err)
		}
	}
	server.SetAnswer(http.StatusServiceUnavailable, `{"code":"REPOSITORIES_UNRESOLVED","error":"too deep"}`)
	if _, err := clientOf(server).Repositories(t.Context(), "PRIV"); err == nil || errors.Is(err, dispatchread.ErrBrokerRefused) {
		t.Fatalf("Repositories answered 503 = %v; want an error that is not ErrBrokerRefused", err)
	}
}

// TestTheRepositoryAnswerIsTheListTheIssuesResolveTo: one Dispatch, read by both of the broker's
// clients with one account as cmd/cipherd wires them, keeps two lists of a project's repositories
// apart. The repository client answers the list the project's issues resolve to, and never the
// other list the stand-in holds for the project; the membership client is answered on the same
// Dispatch with the same account, and its answer names no repositories at all; a project none of
// whose issues resolves to a repository is [], whatever other list it holds.
func TestTheRepositoryAnswerIsTheListTheIssuesResolveTo(t *testing.T) {
	server := standIn(t)
	for project, want := range map[string][]string{"PRIV": {"acme/pub", "acme/two"}, "EMPTY": {}} {
		got, err := clientOf(server).Repositories(t.Context(), project)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("Repositories(%s) = %q, %v; want the issues' list %q, not the membership answer's own list", project, got, err, want)
		}
		answer, err := projectaccess.New(server.URL, server.Account, nil).Access(t.Context(), project, "")
		if err != nil || answer.Project != project {
			t.Fatalf("Access(%s) from the same Dispatch with the same account = %+v, %v; want that project's answer", project, answer, err)
		}
	}
}

// TestARefusedAnswerIsQuotedAtMostSixtyFourBytes: a key or a value of Dispatch's answer that an
// error quotes is cut to its first 64 bytes, so a key as long as the answer is never logged whole.
func TestARefusedAnswerIsQuotedAtMostSixtyFourBytes(t *testing.T) {
	long := strings.Repeat("k", 1000)
	for name, body := range map[string]string{
		"a long key":               `{"project":"PRIV","repositories":[],"` + long + `":1}`,
		"a long project":           `{"project":"` + long + `","repositories":[]}`,
		"a long repository":        `{"project":"PRIV","repositories":["` + long + `"]}`,
		"a long repository, twice": `{"project":"PRIV","repositories":["a/` + long + `","a/` + long + `"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := standIn(t)
			server.SetAnswer(http.StatusOK, body)
			_, err := clientOf(server).Repositories(t.Context(), "PRIV")
			if err == nil || !strings.Contains(err.Error(), strings.Repeat("k", 60)) || strings.Contains(err.Error(), strings.Repeat("k", 65)) {
				t.Fatalf("the refusal = %v; want it to quote the first 64 bytes and no more", err)
			}
		})
	}
}
