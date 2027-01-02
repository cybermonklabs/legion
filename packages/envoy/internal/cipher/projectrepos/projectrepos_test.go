package projectrepos_test

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread/dispatchreadtest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func TestTheBrokersProjectRepositoriesClientReadsThisRoute(t *testing.T) {
	reader := projectrepos.New(dispatchreadtest.Recorded(t, "dispatch-answers.json"), projectaccesstest.StaticAccount("fixture-reader-token"), nil)

	got, err := reader.Repositories(t.Context(), "PRIV")
	if want := []string{"acme/gadgets", "acme/widgets", "other/thing"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the client read PRIV's repositories as %q, %v; want %q", got, err, want)
	}
	if got, err := reader.Repositories(t.Context(), "EMPTY"); err != nil || got == nil || len(got) != 0 {
		t.Errorf("the client read EMPTY's repositories as %#v, %v; want an empty list that is not nil", got, err)
	}
	if got, err := reader.Repositories(t.Context(), "GONE"); err == nil || got != nil || !strings.Contains(err.Error(), fmt.Sprint(http.StatusNotFound)) {
		t.Errorf("the client read a project Dispatch does not hold as %q, %v; want an error naming the 404", got, err)
	}
	unlisted := projectrepos.New(dispatchreadtest.Recorded(t, "unlisted-service-answer.json"), projectaccesstest.StaticAccount("fixture-unlisted-token"), nil)
	if got, err := unlisted.Repositories(t.Context(), "PRIV"); !errors.Is(err, dispatchread.ErrBrokerRefused) || got != nil {
		t.Errorf("an unlisted subject's client read PRIV's repositories as %q, %v; want dispatchread.ErrBrokerRefused", got, err)
	}
}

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

func TestProjectRepositoriesClientRefusesWhatIsNoWholeAnswer(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		body   string
	}{
		{"Dispatch's 503", http.StatusServiceUnavailable, `{"code":"REPOSITORIES_UNRESOLVED","error":"too deep"}`},
		{"a project Dispatch does not hold", http.StatusNotFound, `{"code":"PROJECT_NOT_FOUND","error":"no such project"}`},
		{"a Dispatch that serves no such route", http.StatusNotFound, `{"code":"NO_ROUTE","error":"no route for GET /api/internal/projects/PRIV/repositories"}`},
		{"an older Dispatch that serves no such route", http.StatusNotFound, `{"code":"NOT_FOUND","error":"no route for GET /api/internal/projects/PRIV/repositories"}`},
		{"a router's 404 with no code", http.StatusNotFound, "404 page not found\n"},
		{"a question Dispatch does not take", http.StatusBadRequest, `{"code":"INVALID_INPUT","input":"key","error":"no project key"}`},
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

// If this test fails because it is brittle, delete it.
func TestProjectRepositoriesClientGivesUpAtItsTimeout(t *testing.T) {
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

func TestAProblemsCodeIsTheRefusalsCode(t *testing.T) {
	for _, answer := range []struct {
		contentType string
		body        string
	}{
		{contentType: "application/json",
			body: `{"code":"PROJECT_NOT_FOUND","error":"project PRIV not found"}` + "\n"},
		{contentType: "application/problem+json",
			body: `{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#project_not_found",` +
				`"title":"Not Found","status":404,"detail":"project PRIV not found","code":"PROJECT_NOT_FOUND","error":"project PRIV not found"}` + "\n"},
	} {
		t.Run(answer.contentType, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", answer.contentType)
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(answer.body))
			}))
			t.Cleanup(server.Close)
			client := projectrepos.New(server.URL, projectaccesstest.StaticAccount("token"), nil)
			got, err := client.Repositories(t.Context(), "PRIV")
			if err == nil || got != nil || !strings.Contains(err.Error(), `the code "PROJECT_NOT_FOUND"`) {
				t.Fatalf("Repositories(PRIV) under %s = %q, %v; want an error naming the code PROJECT_NOT_FOUND", answer.contentType, got, err)
			}
		})
	}
}
