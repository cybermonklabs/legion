package projectrepos_test

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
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
// If this test fails because it is brittle, delete it.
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

// TestAProblemsCodeIsTheRefusalsCode: Dispatch answers a /api/v2 refusal as an RFC 9457 problem,
// whose code stands after the problem's own members, and the error names that code as it names
// the code of a {code, error} body.
func TestAProblemsCodeIsTheRefusalsCode(t *testing.T) {
	server := standIn(t)
	server.SetAnswer(http.StatusNotFound, `{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#project_not_found",`+
		`"title":"Not Found","status":404,"detail":"project PRIV not found","code":"PROJECT_NOT_FOUND","error":"project PRIV not found"}`+"\n")
	got, err := clientOf(server).Repositories(t.Context(), "PRIV")
	if err == nil || got != nil || !strings.Contains(err.Error(), `the code "PROJECT_NOT_FOUND"`) {
		t.Fatalf("Repositories(PRIV) of a problem = %q, %v; want an error naming the code PROJECT_NOT_FOUND", got, err)
	}
}
