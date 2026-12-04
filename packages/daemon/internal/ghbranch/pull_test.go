package ghbranch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// commenting is a fake GitHub over g's real repository that also takes a comment on a pull request,
// the one call g leaves to its caller: it keeps each comment's body, in order, and each request's
// method and path.
func commenting(t *testing.T, g *githubtest.GitRepo) (api string, comments, requests func() []string) {
	t.Helper()
	var mu sync.Mutex
	var bodies, seen []string
	api = githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			seen = append(seen, r.Method+" "+r.URL.Path)
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/issues/1/comments" {
				var comment struct {
					Body string `json:"body"`
				}
				if err := json.NewDecoder(r.Body).Decode(&comment); err != nil {
					t.Errorf("decode the comment: %v", err)
				}
				mu.Lock()
				bodies = append(bodies, comment.Body)
				mu.Unlock()
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{}`))
				return
			}
			if !g.Handler(w, r) {
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	read := func(of *[]string) func() []string {
		return func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(*of)
		}
	}
	return api, read(&bodies), read(&seen)
}

// ClosePullRequest writes its comment on an open pull request and then closes it, and answers that
// it closed it; a pull request GitHub shows closed already is left as it is, with no comment, so a
// close made again writes nothing, and a pull request GitHub lacks is an error naming it, wrapping
// GitHub's answer.
func TestClosePullRequestCommentsThenClosesAndLeavesAClosedOneAlone(t *testing.T) {
	g := githubtest.GitRepository(t, "acme", "widgets", "main")
	api, comments, requests := commenting(t, g)
	repo := ghrepo.MustParse("acme/widgets")
	g.Commit(t, "legion/ACME-1.e", map[string]string{"e.txt": "e\n"}, "e")
	ctx := context.Background()
	if err := widgets(api).Post(ctx, "/pulls", map[string]string{"title": "ACME-1: e", "head": "legion/ACME-1.e", "base": "main"}, nil); err != nil {
		t.Fatalf("open the pull request of legion/ACME-1.e: %v", err)
	}

	closed, err := ClosePullRequest(ctx, widgets(api), repo, 1, "Merged in #2.", nil)
	if err != nil || !closed {
		t.Fatalf("ClosePullRequest of an open pull request = %v, %v; want it closed", closed, err)
	}
	if got, want := comments(), []string{"Merged in #2."}; !slices.Equal(got, want) {
		t.Fatalf("the comments GitHub received = %q, want %q", got, want)
	}
	if pulls := g.PullRequests(); len(pulls) != 1 || pulls[0].State != "closed" {
		t.Fatalf("the pull requests GitHub holds = %+v, want #1 closed", pulls)
	}
	wantCalls := []string{"POST /repos/acme/widgets/pulls", "GET /repos/acme/widgets/pulls/1", "POST /repos/acme/widgets/issues/1/comments", "PATCH /repos/acme/widgets/pulls/1"}
	if got := requests(); !slices.Equal(got, wantCalls) {
		t.Fatalf("the requests GitHub received = %q, want the test's open, then the read, the comment and the close, in that order: %q", got, wantCalls)
	}

	closed, err = ClosePullRequest(ctx, widgets(api), repo, 1, "Merged in #2.", nil)
	if err != nil || closed {
		t.Fatalf("ClosePullRequest of a closed pull request = %v, %v; want it left as it is", closed, err)
	}
	if got := comments(); len(got) != 1 {
		t.Fatalf("the comments GitHub received after a close made again = %q, want the one", got)
	}

	_, err = ClosePullRequest(ctx, widgets(api), repo, 9, "Merged in #2.", nil)
	var answer *githubrest.Answer
	if !errors.As(err, &answer) || answer.Status != http.StatusNotFound {
		t.Fatalf("ClosePullRequest of a pull request GitHub lacks = %v, want an error wrapping GitHub's 404", err)
	}
}

// A comment is published on GitHub as a pull request's body is, so a comment the rules the caller
// hands ClosePullRequest match is refused before anything is sent: with the fixture's rules
// (leakguardtest), a comment naming the fixture's invented host asks GitHub for nothing, and the
// refusal shows the comment the rule matched.
func TestClosePullRequestRefusesACommentTheRulesMatch(t *testing.T) {
	rules, err := leakguard.LoadRules([]byte(leakguardtest.Rules))
	if err != nil {
		t.Fatalf("compile the fixture rules: %v", err)
	}
	g := githubtest.GitRepository(t, "acme", "widgets", "main")
	api, _, requests := commenting(t, g)
	comment := "Merged in " + leakguardtest.RulesHost

	_, err = ClosePullRequest(context.Background(), widgets(api), ghrepo.MustParse("acme/widgets"), 1, comment, rules)

	var refused *leakguard.Refusal
	if !errors.As(err, &refused) {
		t.Fatalf("ClosePullRequest with a comment naming the fixture's host = %v, want a leak guard refusal", err)
	}
	if want := []string{leakguardtest.ReportLine("the pull request's comment", leakguardtest.RulesHostClass, leakguardtest.RulesHost, 1, comment)}; !slices.Equal(refused.Lines, want) {
		t.Errorf("the report is %q, want %q", refused.Lines, want)
	}
	if sent := requests(); len(sent) != 0 {
		t.Errorf("GitHub was asked for %v, want nothing", sent)
	}
}
