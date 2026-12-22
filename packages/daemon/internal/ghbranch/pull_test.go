package ghbranch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// commenting is a fake GitHub over g's real repository that also takes a comment on a pull request,
// the one call g leaves to its caller: it keeps each comment's body, in order, answers each its id,
// 7 for the first and one more for each after it, and keeps each request's method and path.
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
				id := 6 + len(bodies)
				mu.Unlock()
				w.WriteHeader(http.StatusCreated)
				_, _ = fmt.Fprintf(w, `{"id":%d}`, id)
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

// openPull opens the pull request #1 of legion/ACME-1.e against main on the fake at api.
func openPull(t *testing.T, g *githubtest.GitRepo, api string) {
	t.Helper()
	g.Commit(t, "legion/ACME-1.e", map[string]string{"e.txt": "e\n"}, "e")
	if err := widgets(api).Post(context.Background(), "/pulls", map[string]string{"title": "ACME-1: e", "head": "legion/ACME-1.e", "base": "main"}, nil); err != nil {
		t.Fatalf("open the pull request of legion/ACME-1.e: %v", err)
	}
}

// PullRequestOpen answers whether GitHub shows a pull request open: true for an open one, false
// once it is closed, and a pull request GitHub lacks is an error naming it, wrapping GitHub's 404.
func TestPullRequestOpenReadsWhetherGitHubShowsItOpen(t *testing.T) {
	g := githubtest.GitRepository(t, "acme", "widgets", "main")
	api, _, _ := commenting(t, g)
	repo := ghrepo.MustParse("acme/widgets")
	openPull(t, g, api)
	ctx := context.Background()

	if open, err := PullRequestOpen(ctx, widgets(api), repo, 1); err != nil || !open {
		t.Fatalf("PullRequestOpen of an open pull request = %t, %v; want true", open, err)
	}
	if err := ClosePullRequest(ctx, widgets(api), repo, 1); err != nil {
		t.Fatalf("close #1: %v", err)
	}
	if open, err := PullRequestOpen(ctx, widgets(api), repo, 1); err != nil || open {
		t.Fatalf("PullRequestOpen of a closed pull request = %t, %v; want false", open, err)
	}
	_, err := PullRequestOpen(ctx, widgets(api), repo, 9)
	var answer *githubrest.Answer
	if !errors.As(err, &answer) || answer.Status != http.StatusNotFound || !strings.Contains(err.Error(), "#9") {
		t.Fatalf("PullRequestOpen of a pull request GitHub lacks = %v, want an error naming #9 and wrapping GitHub's 404", err)
	}
}

// PostComment writes the comment with its hidden marker at its end, the form `legion gh` gives an
// agent's comment, so a read of the pull request's comments finds it by its key, and answers the id
// GitHub gave it. Only the comment is sent.
func TestPostCommentSendsTheCommentWithItsMarkerAndAnswersItsID(t *testing.T) {
	g := githubtest.GitRepository(t, "acme", "widgets", "main")
	api, comments, requests := commenting(t, g)
	openPull(t, g, api)

	id, err := PostComment(context.Background(), widgets(api), ghrepo.MustParse("acme/widgets"), 1, "Merged in #2.", "0123456789abcdef", nil)

	if err != nil || id != 7 {
		t.Fatalf("PostComment = %d, %v; want GitHub's id 7", id, err)
	}
	if got, want := comments(), []string{"Merged in #2.\n\n<!-- legion-key: 0123456789abcdef -->"}; !slices.Equal(got, want) {
		t.Fatalf("the comments GitHub received = %q, want %q", got, want)
	}
	if got, want := CommentMarker("0123456789abcdef"), "\n\n<!-- legion-key: 0123456789abcdef -->"; got != want {
		t.Fatalf("CommentMarker = %q, want %q", got, want)
	}
	if got, want := requests(), []string{"POST /repos/acme/widgets/pulls", "POST /repos/acme/widgets/issues/1/comments"}; !slices.Equal(got, want) {
		t.Fatalf("the requests GitHub received = %q, want the test's open and the comment: %q", got, want)
	}
}

// A comment is published on GitHub as a pull request's body is, so a comment the rules the caller
// hands CheckComment or PostComment match is refused before anything is sent: with the fixture's
// rules (leakguardtest), a comment naming the fixture's invented host asks GitHub for nothing, and
// the refusal shows the comment the rule matched. Nil rules check nothing.
func TestACommentTheRulesMatchIsRefusedBeforeAnythingIsSent(t *testing.T) {
	rules, err := leakguard.LoadRules([]byte(leakguardtest.Rules))
	if err != nil {
		t.Fatalf("compile the fixture rules: %v", err)
	}
	g := githubtest.GitRepository(t, "acme", "widgets", "main")
	api, _, requests := commenting(t, g)
	comment := "Merged in " + leakguardtest.RulesHost
	want := []string{leakguardtest.ReportLine("the pull request's comment", leakguardtest.RulesHostClass, leakguardtest.RulesHost, 1, comment)}
	ctx := context.Background()

	checked := CheckComment(ctx, comment, rules)
	_, posted := PostComment(ctx, widgets(api), ghrepo.MustParse("acme/widgets"), 1, comment, "0123456789abcdef", rules)

	for name, err := range map[string]error{"CheckComment": checked, "PostComment": posted} {
		var refused *leakguard.Refusal
		if !errors.As(err, &refused) {
			t.Fatalf("%s with a comment naming the fixture's host = %v, want a leak guard refusal", name, err)
		}
		if !slices.Equal(refused.Lines, want) {
			t.Errorf("%s's report is %q, want %q", name, refused.Lines, want)
		}
	}
	if sent := requests(); len(sent) != 0 {
		t.Errorf("GitHub was asked for %v, want nothing", sent)
	}
	if err := CheckComment(ctx, comment, nil); err != nil {
		t.Errorf("CheckComment with no rules = %v, want nil", err)
	}
}

// FindComment reads every page of a pull request's comments updated since a moment, the moment sent
// in UTC, and answers the id of the comment that ends with the key's marker. A comment that only
// holds the marker before its end, and one of another key, are not it. The fault it catches is a
// read of the first page alone, which misses the marked comment on the second.
func TestFindCommentReadsEveryPageForTheMarkedComment(t *testing.T) {
	marker := CommentMarker("0123456789abcdef")
	pages := map[string]string{
		"": `[{"id":1,"body":"LGTM"},{"id":2,"body":"Merged in #2.` + strings.ReplaceAll(CommentMarker("fedcba9876543210"), "\n", `\n`) + `"},` +
			`{"id":3,"body":"` + strings.ReplaceAll(marker, "\n", `\n`) + ` and then more"}]`,
		"2": `[{"id":4,"body":"Merged in #2.` + strings.ReplaceAll(marker, "\n", `\n`) + `"}]`,
	}
	var mu sync.Mutex
	var sinces []string
	var api string
	api = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/issues/1/comments" {
			githubtest.Unexpected(t, w, r)
			return
		}
		page := r.URL.Query().Get("page")
		mu.Lock()
		sinces = append(sinces, r.URL.Query().Get("since"))
		mu.Unlock()
		if page == "" {
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widgets/issues/1/comments?since=%s&page=2>; rel="next"`, api, r.URL.Query().Get("since")))
		}
		_, _ = w.Write([]byte(pages[page]))
	}})
	since := time.Date(2026, 12, 20, 6, 59, 0, 0, time.FixedZone("UTC+1", 3600))

	id, found, err := FindComment(context.Background(), widgets(api), ghrepo.MustParse("acme/widgets"), 1, "0123456789abcdef", since)

	if err != nil || !found || id != 4 {
		t.Fatalf("FindComment = %d, %t, %v; want the marked comment 4, on the second page", id, found, err)
	}
	if want := []string{"2026-12-20T05:59:00Z", "2026-12-20T05:59:00Z"}; !slices.Equal(sinces, want) {
		t.Errorf("the since of each page read = %q, want %q", sinces, want)
	}
	if _, found, err := FindComment(context.Background(), widgets(api), ghrepo.MustParse("acme/widgets"), 1, "00000000000000ff", since); err != nil || found {
		t.Errorf("FindComment of a key no comment holds = %t, %v; want none", found, err)
	}
}

// ClosePullRequest closes a pull request (PATCH state closed) and sends nothing else.
func TestClosePullRequestClosesIt(t *testing.T) {
	g := githubtest.GitRepository(t, "acme", "widgets", "main")
	api, comments, requests := commenting(t, g)
	openPull(t, g, api)

	if err := ClosePullRequest(context.Background(), widgets(api), ghrepo.MustParse("acme/widgets"), 1); err != nil {
		t.Fatalf("ClosePullRequest of an open pull request: %v", err)
	}
	if pulls := g.PullRequests(); len(pulls) != 1 || pulls[0].State != "closed" {
		t.Fatalf("the pull requests GitHub holds = %+v, want #1 closed", pulls)
	}
	if got := comments(); len(got) != 0 {
		t.Errorf("the comments GitHub received = %q, want none", got)
	}
	if got, want := requests(), []string{"POST /repos/acme/widgets/pulls", "PATCH /repos/acme/widgets/pulls/1"}; !slices.Equal(got, want) {
		t.Errorf("the requests GitHub received = %q, want the test's open and the close: %q", got, want)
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
