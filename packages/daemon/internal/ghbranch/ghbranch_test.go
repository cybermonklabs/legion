package ghbranch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

const baseCommit = "c0ffee0123456789abcdef0123456789abcdef01"

// github serves repository and ref reads. Any other request fails the test.
type github struct {
	refs          map[string]string
	defaultBranch string
	fullName      string
	mu            sync.Mutex
	read          []string
	authorized    []string
}

func (g *github) serve(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Record: func(r *http.Request) {
		g.mu.Lock()
		g.authorized = append(g.authorized, r.Header.Get("Authorization"))
		g.mu.Unlock()
	}, Handle: func(w http.ResponseWriter, r *http.Request) {
		branch, isRef := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/git/ref/heads/")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets":
			g.reading(r.URL.Path)
			fullName := g.fullName
			if fullName == "" {
				fullName = "acme/widgets"
			}
			_, _ = io.WriteString(w, `{"full_name":"`+fullName+`","default_branch":"`+g.defaultBranch+`"}`)
		case r.Method == http.MethodGet && isRef:
			g.reading(r.URL.Path)
			g.mu.Lock()
			commit, found := g.refs[branch]
			g.mu.Unlock()
			if !found {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found","status":"404"}`)
				return
			}
			_, _ = io.WriteString(w, `{"ref":"refs/heads/`+branch+`","object":{"sha":"`+commit+`","type":"commit"}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}})
}

func (g *github) reading(path string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.read = append(g.read, path)
}

// reads is every path the fake answered a GET for, in order.
func (g *github) reads() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.read)
}

const decoyCommit = "dec0de0123456789abcdef0123456789abcdef02"

// A branch name can contain URL syntax. The read must not resolve another ref.
func TestHeadReadsARefWhoseNameContainsURLSyntax(t *testing.T) {
	for _, tc := range []struct{ base, decoy string }{
		{"release#stable", "release"},
		{"release%2Fstable", "release/stable"},
		{"release%stable", "release"},
		{"hotfix/#12", "hotfix/"},
	} {
		t.Run(tc.base, func(t *testing.T) {
			g := &github{refs: map[string]string{tc.base: baseCommit, tc.decoy: decoyCommit}}
			got, err := Head(context.Background(), widgets(g.serve(t)), ghrepo.MustParse("acme/widgets"), tc.base)
			if err != nil || got != baseCommit {
				t.Fatalf("Head(%q) = %q, %v; want %s, not %q's %s", tc.base, got, err, baseCommit, tc.decoy, decoyCommit)
			}
			if got := g.reads(); !slices.Equal(got, []string{"/repos/acme/widgets/git/ref/heads/" + tc.base}) {
				t.Fatalf("read %q, want the ref %q alone", got, tc.base)
			}
			if want := []string{"Bearer installation-token"}; !slices.Equal(g.authorized, want) {
				t.Fatalf("read with authorization %q, want the installation token", g.authorized)
			}
		})
	}
}

// DefaultBranch is GitHub's default_branch for the repository, and an answer naming none is refused.
func TestDefaultBranchReadsTheRepository(t *testing.T) {
	g := &github{defaultBranch: "release/v7.1"}
	got, err := DefaultBranch(context.Background(), widgets(g.serve(t)), ghrepo.MustParse("acme/widgets"))
	if err != nil || got != "release/v7.1" {
		t.Fatalf("DefaultBranch = %q, %v", got, err)
	}
	g.defaultBranch = ""
	if _, err := DefaultBranch(context.Background(), widgets(g.serve(t)), ghrepo.MustParse("acme/widgets")); err == nil || !strings.Contains(err.Error(), "named no default branch") {
		t.Fatalf("empty default_branch: %v, want a refusal", err)
	}
}

// Read is the repository as GitHub names it, its own spelling of owner and name (`full_name`) and
// its default branch: Dispatch may hand a name lowercased, and GitHub's events, and the subjects
// Envoy publishes them on, carry GitHub's spelling.
func TestReadIsTheRepositoryAsGitHubNamesIt(t *testing.T) {
	g := &github{defaultBranch: "release/v7.1", fullName: "Acme/Widgets"}
	got, err := Read(context.Background(), widgets(g.serve(t)), ghrepo.MustParse("acme/widgets"))
	if err != nil || got.Name != ghrepo.MustParse("Acme/Widgets") || got.DefaultBranch != "release/v7.1" {
		t.Fatalf("Read = %+v, %v; want Acme/Widgets at release/v7.1", got, err)
	}
	g.fullName = "acme"
	if _, err := Read(context.Background(), widgets(g.serve(t)), ghrepo.MustParse("acme/widgets")); err == nil || !strings.Contains(err.Error(), "full_name") {
		t.Fatalf("a full_name that is no owner/name: %v, want a refusal naming it", err)
	}
}

// A repository GitHub does not show is refused naming it and GitHub's answer.
func TestDefaultBranchRefusesARepositoryItCannotRead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found","status":"404"}`+"\n")
	}))
	t.Cleanup(server.Close)
	_, err := DefaultBranch(context.Background(), widgets(server.URL), ghrepo.MustParse("acme/widgets"))
	if want := `read the default branch of acme/widgets: GitHub answered GET /repos/acme/widgets with 404: {"message":"Not Found","status":"404"}`; errorText(err) != want {
		t.Fatalf("DefaultBranch error = %q, want %q", errorText(err), want)
	}
}

// A default-branch read GitHub refuses for its rate limit carries GitHub's answer through Read's
// wrap: a caller tells the limit, and how long GitHub asks it to wait, from a refusal of the
// repository such as the 404 above, and reads the limit's headers as GitHub sent them.
func TestADefaultBranchReadGitHubRateLimitsCarriesTheLimit(t *testing.T) {
	// Ten minutes out, so no scheduling delay can carry the clock past it before the answer is read.
	reset := strconv.FormatInt(time.Now().Add(10*time.Minute).Unix(), 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", reset)
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for installation ID 7.","status":"403"}`)
	}))
	t.Cleanup(server.Close)
	_, err := Read(context.Background(), widgets(server.URL), ghrepo.MustParse("acme/widgets"))
	var answer *githubrest.Answer
	if !errors.As(err, &answer) || !answer.RateLimited {
		t.Fatalf("Read = %v, want GitHub's rate-limited *githubrest.Answer", err)
	}
	if answer.RetryAfter < 9*time.Minute || answer.RetryAfter > 10*time.Minute {
		t.Errorf("the limit's wait = %s, want until the reset ten minutes away", answer.RetryAfter)
	}
	if want := (githubrest.LimitHeaders{Limit: "15000", Remaining: "0", Reset: reset}); answer.Limit != want {
		t.Errorf("the limit's headers = %+v, want %+v", answer.Limit, want)
	}
	if want := `read the default branch of acme/widgets: GitHub answered GET /repos/acme/widgets with 403: {"message":"API rate limit exceeded for installation ID 7.","status":"403"}`; errorText(err) != want {
		t.Errorf("Read error = %q, want %q", errorText(err), want)
	}
}

// widgets is acme/widgets's REST API under api, called with the installation token.
func widgets(api string) githubrest.Client {
	return githubrest.Client{Token: "installation-token", API: githubrest.RepositoryAPI(api, ghrepo.MustParse("acme/widgets"))}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
