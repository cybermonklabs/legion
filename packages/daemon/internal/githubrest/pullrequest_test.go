package githubrest

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// OpenPullRequestsOn lists GET /pulls?head=<owner>:<branch>&state=open, whose filter names an
// owner, not a repository. GitHub lets an organization fork its own repository, and a fork's
// branch named as the issue's carries the same head label, so the list holds the fork's pull
// request too, newest first. A listed pull request counts only when its head is the branch in its
// own base repository: a fork's, a fork made at the name a rename moved the repository from, and a
// deleted fork's (GitHub names its head repository null) count for nothing, listed alone or ahead
// of the repository's own, and so does one on another branch, which the filter's answer is not
// trusted to leave out. The repository's own counts in other capitals, and after GitHub renamed it
// with no rename configured: the list asked of the old name is redirected, and GitHub names the
// new name for both the base and the head. A branch can hold several open pull requests of the
// repository's own, each onto a base of its own (D1 of dispatch://INFRA-5910), and each counts, in
// GitHub's order.
//
// The faults: a read that takes the first pull request that counts, under which the second of two
// on one branch is never read; one that keeps a fork's, or another branch's.
func TestOpenPullRequestsOnTakesEachHeadInItsOwnBaseRepository(t *testing.T) {
	t.Parallel()
	// pull is pull request number as GitHub lists it: open onto onto of base, from ref of head, a
	// repository named null where its name is "".
	pull := func(number int, onto, ref, base, head string) string {
		repo := func(name string) string {
			if name == "" {
				return "null"
			}
			return fmt.Sprintf(`{"full_name":%q}`, name)
		}
		return fmt.Sprintf(`{"number":%d,"state":"open","base":{"ref":%q,"repo":%s},"head":{"ref":%q,"sha":"head-%d","repo":%s}}`,
			number, onto, repo(base), ref, number, repo(head))
	}
	// listed is pull request number onto main from legion/LEGION-208, the branch the list asks for.
	listed := func(number int, base, head string) string {
		return pull(number, "main", "legion/LEGION-208", base, head)
	}
	own := listed(42, "acme/widgets", "acme/widgets")
	for _, tc := range []struct {
		name string
		// moved is the name GitHub renamed acme/widgets to, which answers every request to the old
		// name with a 301 to it; "" for none.
		moved string
		pulls []string
		want  []int
	}{
		{name: "the repository's own", pulls: []string{own}, want: []int{42}},
		{name: "the repository's own in other capitals", pulls: []string{listed(42, "acme/widgets", "ACME/Widgets")}, want: []int{42}},
		{name: "a fork alone", pulls: []string{listed(43, "acme/widgets", "acme/widgets-fork")}},
		{name: "a fork ahead of the repository's own", pulls: []string{listed(43, "acme/widgets", "acme/widgets-fork"), own}, want: []int{42}},
		{name: "a fork at the name a rename moved the repository from, alone", pulls: []string{listed(43, "acme/widgets", "acme/widgets-legacy")}},
		{name: "a fork at the name a rename moved the repository from, ahead of the repository's own",
			pulls: []string{listed(43, "acme/widgets", "acme/widgets-legacy"), own}, want: []int{42}},
		{name: "a deleted fork alone", pulls: []string{listed(43, "acme/widgets", "")}},
		{name: "a deleted fork ahead of the repository's own", pulls: []string{listed(43, "acme/widgets", ""), own}, want: []int{42}},
		{name: "the repository's own after GitHub renamed it", moved: "acme/widgets-v2",
			pulls: []string{listed(42, "acme/widgets-v2", "acme/widgets-v2")}, want: []int{42}},
		{name: "two of the repository's own onto two bases, with a fork's between them",
			pulls: []string{pull(44, "legion/LEGION-208-base", "legion/LEGION-208", "acme/widgets", "acme/widgets"), listed(43, "acme/widgets", "acme/widgets-fork"), own},
			want:  []int{44, 42}},
		{name: "one of another branch ahead of the repository's own",
			pulls: []string{pull(45, "main", "legion/LEGION-208-other", "acme/widgets", "acme/widgets"), own}, want: []int{42}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("head") != "acme:legion/LEGION-208" || r.URL.Query().Get("state") != "open" {
					t.Errorf("listed pull requests by %q, want the open ones on acme:legion/LEGION-208", r.URL.RawQuery)
				}
				served := "/repos/" + cmp.Or(tc.moved, "acme/widgets") + "/pulls"
				switch {
				case tc.moved != "" && r.URL.Path == "/repos/acme/widgets/pulls":
					http.Redirect(w, r, served+"?"+r.URL.RawQuery, http.StatusMovedPermanently)
				case r.URL.Path == served:
					_, _ = fmt.Fprintf(w, "[%s]", strings.Join(tc.pulls, ","))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			github := Client{Token: "token", API: RepositoryAPI(server.URL, ghrepo.MustParse("acme/widgets"))}
			pulls, err := github.OpenPullRequestsOn(context.Background(), "acme", "legion/LEGION-208")
			if err != nil {
				t.Fatal(err)
			}
			var numbers []int
			for _, got := range pulls {
				numbers = append(numbers, got.Number)
			}
			if !slices.Equal(numbers, tc.want) {
				t.Fatalf("the list answered %v, want %v: each listed pull request whose head is legion/LEGION-208 in its own base repository, in GitHub's order",
					numbers, tc.want)
			}
		})
	}
}

// GitHub answers GET /pulls a page at a time, thirty pull requests to a page unless the request asks
// for more, and names the next page in its Link header (rel="next"), under /repositories/<id>/.
// OpenPullRequestsOn reads every page and filters them all as one list. Here the branch's newest
// open pull request, #44 onto a base of the task's own, is the first page; the second holds a
// fork's #43 and the oldest, #42 onto main. #44 and #42 count, in GitHub's order.
//
// The fault: a read of the first page alone, under which #42, the pull request onto the default
// branch, is never read, and the boot's read, the read of the branches after a close and the
// implementer's completion see only the pull request onto the other base.
func TestOpenPullRequestsOnReadsEveryPageGitHubAnswers(t *testing.T) {
	t.Parallel()
	pull := func(number int, onto, ref, head string) string {
		return fmt.Sprintf(`{"number":%d,"state":"open","created_at":"2026-01-02T03:04:05Z","base":{"ref":%q,"repo":{"full_name":"acme/widgets"}},"head":{"ref":%q,"sha":"head-%d","repo":{"full_name":%q}}}`,
			number, onto, ref, number, head)
	}
	const merged = `{"number":40,"state":"closed","created_at":"2026-01-01T03:04:05Z","closed_at":"2026-01-02T03:04:07Z","merged_at":"2026-01-02T03:04:07Z","base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"head":{"ref":"legion/LEGION-208","repo":{"full_name":"acme/widgets"}}}`
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := r.URL.Query().Get("state")
		if r.URL.Query().Get("head") != "acme:legion/LEGION-208" || (state != "open" && state != "all") {
			t.Errorf("listed pull requests by %q, want open or all on acme:legion/LEGION-208", r.URL.RawQuery)
		}
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls":
			w.Header().Set("Link", "<"+server.URL+"/repositories/42/pulls?"+r.URL.RawQuery+`&page=2>; rel="next"`)
			_, _ = fmt.Fprintf(w, "[%s]", pull(44, "legion/LEGION-208-base", "legion/LEGION-208", "acme/widgets"))
		case "/repositories/42/pulls":
			pulls := []string{pull(43, "main", "legion/LEGION-208", "acme/widgets-fork"),
				pull(42, "main", "legion/LEGION-208", "acme/widgets"), pull(41, "main", "", "")}
			if state == "all" {
				pulls = append(pulls, merged)
			}
			_, _ = fmt.Fprintf(w, "[%s]", strings.Join(pulls, ","))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	github := Client{Token: "token", API: RepositoryAPI(server.URL, ghrepo.MustParse("acme/widgets"))}
	pulls, err := github.OpenPullRequestsOn(context.Background(), "acme", "legion/LEGION-208")
	if err != nil {
		t.Fatal(err)
	}
	var numbers []int
	for _, got := range pulls {
		numbers = append(numbers, got.Number)
	}
	if want := []int{44, 42}; !slices.Equal(numbers, want) {
		t.Fatalf("the list answered %v, want %v: each pull request of both pages whose head is legion/LEGION-208 in its own base repository, in GitHub's order",
			numbers, want)
	}
	for _, tc := range []struct {
		state string
		want  []int
	}{
		{"open", []int{44, 43, 42, 41}},
		{"all", []int{44, 43, 42, 41, 40}},
	} {
		t.Run(tc.state, func(t *testing.T) {
			candidates, err := github.PullRequestCandidatesOn(t.Context(), "acme", "legion/LEGION-208", tc.state)
			if err != nil {
				t.Fatal(err)
			}
			numbers := make([]int, len(candidates))
			for i, candidate := range candidates {
				numbers[i] = candidate.Number
			}
			if !slices.Equal(numbers, tc.want) || candidates[3].HeadRepository() != "" || candidates[3].Head.Ref != "" {
				t.Fatalf("raw candidates = %+v, want %v in order with no head repository or branch for #41", candidates, tc.want)
			}
			if got := candidates[3].CreatedAt; !got.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
				t.Fatalf("candidate #41 was created at %s, want the timestamp GitHub answered", got)
			}
			if tc.state == "all" {
				pull := candidates[4]
				closed := time.Date(2026, 1, 2, 3, 4, 7, 0, time.UTC)
				if pull.State != "closed" || pull.ClosedAt == nil || !pull.ClosedAt.Equal(closed) ||
					pull.MergedAt == nil || !pull.MergedAt.Equal(closed) {
					t.Fatalf("raw candidate #40 = %+v; want closed and merged at %s", pull, closed)
				}
			}
		})
	}
}
