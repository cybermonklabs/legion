package ghbranch

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// OpenPullRequest opens a pull request of a branch against a base and answers its number. A second
// open of the same branch, which GitHub refuses with 422 because a pull request of it is open ("A
// pull request already exists for acme:legion/ACME-1.e."), answers the number of the one that is
// open, and opens none. The open of a branch that holds no commit its base lacks, which GitHub
// refuses with 422 too ("No commits between main and legion/ACME-1.d"), is an error that says so,
// wrapping GitHub's 422, and opens none: the two refusals are told apart by errors[].message.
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

	first, err := OpenPullRequest(ctx, widgets(api), repo, "legion/ACME-1.e", "main", "ACME-1: e", "Dispatch: ACME-1", nil)
	if err != nil || first != 1 {
		t.Fatalf("OpenPullRequest = %d, %v; want pull request 1", first, err)
	}
	second, err := OpenPullRequest(ctx, widgets(api), repo, "legion/ACME-1.e", "main", "ACME-1: e", "Dispatch: ACME-1", nil)
	if err != nil || second != first {
		t.Fatalf("OpenPullRequest again = %d, %v; want the open one, %d", second, err, first)
	}
	if pulls := g.PullRequests(); len(pulls) != 1 || pulls[0].Head != "legion/ACME-1.e" || pulls[0].Base != "main" ||
		pulls[0].Title != "ACME-1: e" || pulls[0].Body != "Dispatch: ACME-1" {
		t.Fatalf("the pull requests GitHub holds = %+v, want the one of legion/ACME-1.e against main", pulls)
	}

	if err := widgets(api).Post(ctx, "/git/refs", map[string]string{"ref": "refs/heads/legion/ACME-1.d", "sha": g.Head(t, "main")}, nil); err != nil {
		t.Fatalf("make legion/ACME-1.d at main: %v", err)
	}
	none, err := OpenPullRequest(ctx, widgets(api), repo, "legion/ACME-1.d", "main", "ACME-1: d", "Dispatch: ACME-1", nil)
	var answer *githubrest.Answer
	if !errors.As(err, &answer) || answer.Status != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "no commit of legion/ACME-1.d that main lacks") {
		t.Fatalf("OpenPullRequest of a branch at its base = %d, %v; want an error saying it holds no commit main lacks, wrapping GitHub's 422", none, err)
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

	_, err = OpenPullRequest(context.Background(), widgets(api), ghrepo.MustParse("acme/widgets"), "legion/ACME-1.e", "main", "ACME-1: e", body, rules)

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
