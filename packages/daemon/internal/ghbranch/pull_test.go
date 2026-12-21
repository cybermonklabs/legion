package ghbranch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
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

// OpenPullRequest opens a pull request of a branch against a base and answers it as GitHub answered
// the open, opened. A second open of the same branch, which GitHub refuses with 422 because a pull
// request of it is open ("A pull request already exists for acme:legion/ACME-1.e."), answers the one
// that is open, not opened, and opens none. The open of a branch that holds no commit its base lacks,
// which GitHub refuses with 422 too ("No commits between main and legion/ACME-1.d"), is an error
// that says so, wrapping GitHub's 422, and opens none: the two refusals are told apart by
// errors[].message.
//
// The fault it catches is an open made again that fails its row, or that GitHub's refusal of a
// branch with no work turns into the number of some other pull request (its control:
// OpenPullRequest answering every 422 as an error, under which the second open answers no number).
func TestOpenPullRequestAnswersTheOneThatIsOpen(t *testing.T) {
	g := githubtest.GitRepository(t, "acme", "widgets", "main")
	api, _ := serveRepo(t, g)
	repo := ghrepo.MustParse("acme/widgets")
	g.Commit(t, "legion/ACME-1.e", map[string]string{"e.txt": "e\n"}, "e")
	ctx := context.Background()

	first, opened, err := OpenPullRequest(ctx, widgets(api), repo, "legion/ACME-1.e", "main", "ACME-1: e", "Dispatch: ACME-1", nil)
	if err != nil || first.Number != 1 || !opened || first.Head.Ref != "legion/ACME-1.e" || first.Base.Ref != "main" {
		t.Fatalf("OpenPullRequest = %+v, opened %t, %v; want pull request 1 of legion/ACME-1.e onto main, opened", first, opened, err)
	}
	second, opened, err := OpenPullRequest(ctx, widgets(api), repo, "legion/ACME-1.e", "main", "ACME-1: e", "Dispatch: ACME-1", nil)
	if err != nil || second.Number != first.Number || opened || second.Head.SHA != first.Head.SHA {
		t.Fatalf("OpenPullRequest again = %+v, opened %t, %v; want the open one, %d at %s, not opened", second, opened, err, first.Number, first.Head.SHA)
	}
	if pulls := g.PullRequests(); len(pulls) != 1 || pulls[0].Head != "legion/ACME-1.e" || pulls[0].Base != "main" ||
		pulls[0].Title != "ACME-1: e" || pulls[0].Body != "Dispatch: ACME-1" {
		t.Fatalf("the pull requests GitHub holds = %+v, want the one of legion/ACME-1.e against main", pulls)
	}

	if err := widgets(api).Post(ctx, "/git/refs", map[string]string{"ref": "refs/heads/legion/ACME-1.d", "sha": g.Head(t, "main")}, nil); err != nil {
		t.Fatalf("make legion/ACME-1.d at main: %v", err)
	}
	none, _, err := OpenPullRequest(ctx, widgets(api), repo, "legion/ACME-1.d", "main", "ACME-1: d", "Dispatch: ACME-1", nil)
	var answer *githubrest.Answer
	if !errors.As(err, &answer) || answer.Status != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "no commit of legion/ACME-1.d that main lacks") {
		t.Fatalf("OpenPullRequest of a branch at its base = %+v, %v; want an error saying it holds no commit main lacks, wrapping GitHub's 422", none, err)
	}
	if pulls := g.PullRequests(); len(pulls) != 1 {
		t.Fatalf("the pull requests GitHub holds after the open of a branch at its base = %+v, want the one of legion/ACME-1.e", pulls)
	}
}

// A pull request's title and body are published on GitHub as a comment is, so a text the rules the
// caller hands OpenPullRequest match is refused before anything is sent: with the fixture's rules
// (leakguardtest), a body naming the fixture's invented host asks GitHub for nothing, and the
// refusal shows the body the rule matched.
func TestOpenPullRequestRefusesATextTheRulesMatch(t *testing.T) {
	rules, err := leakguard.LoadRules([]byte(leakguardtest.Rules))
	if err != nil {
		t.Fatalf("compile the fixture rules: %v", err)
	}
	g := githubtest.GitRepository(t, "acme", "widgets", "main")
	api, paths := serveRepo(t, g)
	g.Commit(t, "legion/ACME-1.e", map[string]string{"e.txt": "e\n"}, "e")
	body := "Built on " + leakguardtest.RulesHost

	_, _, err = OpenPullRequest(context.Background(), widgets(api), ghrepo.MustParse("acme/widgets"), "legion/ACME-1.e", "main", "ACME-1: e", body, rules)

	var refused *leakguard.Refusal
	if !errors.As(err, &refused) {
		t.Fatalf("OpenPullRequest with a body naming the fixture's host = %v, want a leak guard refusal", err)
	}
	if want := []string{leakguardtest.ReportLine("the pull request's body", leakguardtest.RulesHostClass, leakguardtest.RulesHost, 1, body)}; !slices.Equal(refused.Lines, want) {
		t.Errorf("the report is %q, want %q", refused.Lines, want)
	}
	if sent := paths(); len(sent) != 0 {
		t.Errorf("GitHub was asked for %v, want nothing", sent)
	}
	if pulls := g.PullRequests(); len(pulls) != 0 {
		t.Errorf("the pull requests GitHub holds = %+v, want none", pulls)
	}
}
