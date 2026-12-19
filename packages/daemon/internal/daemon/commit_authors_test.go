package daemon

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// The authors of a forward-merge read are who wrote each commit the pull request's head holds that
// both its approved head and its base lack (INFRA-3570 S3; LEGION's Q1 and N7): an agent's claim from
// its Omp-Session trailer, else the commit's author. GitHub's compare lists them over the fake: the
// approved head h, then on the branch an agent's commit and a person's commit, then main's own commit
// merged forward into the branch. Main's commit is not counted: the base holds it. The agent's second
// session of the same claim is the same author, and a commit before h is no author of the change.
func TestTheAuthorsOfAForwardMergeReadAreTheCommitsTheBaseAndTheApprovedHeadLack(t *testing.T) {
	t.Parallel()
	github := githubtest.GitRepository(t, "acme", "widgets", "main")
	github.Commit(t, "legion/K-1", map[string]string{"before.txt": "before\n"}, "an earlier commit\n\nOmp-Session: s-old")
	approved := github.Commit(t, "legion/K-1", map[string]string{"a.txt": "a\n"}, "approved work")
	github.Commit(t, "legion/K-1", map[string]string{"b.txt": "b\n"}, "the agent's fix\n\nOmp-Session: s-1\nLegion-Role: implementer")
	github.Commit(t, "legion/K-1", map[string]string{"c.txt": "c\n"}, "a person's commit")
	github.Commit(t, "legion/K-1", map[string]string{"d.txt": "d\n"}, "the agent again\n\nOmp-Session: s-2\nLegion-Role: implementer")
	github.Commit(t, "main", map[string]string{"m.txt": "m\n"}, "main moves\n\nOmp-Session: s-main\nLegion-Role: merger")

	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(api, ghrepo.MustParse("acme/widgets"))}
	ctx := context.Background()
	var merged struct {
		SHA string `json:"sha"`
	}
	if err := client.Post(ctx, "/merges", map[string]string{"base": "legion/K-1", "head": "main", "commit_message": "Merge main into legion/K-1"}, &merged); err != nil || merged.SHA == "" {
		t.Fatalf("merge main forward into the branch: %+v, %v", merged, err)
	}
	head := merged.SHA
	since, err := compareCommits(ctx, client, approved, head)
	if err != nil {
		t.Fatalf("compare the head with the approved head: %v", err)
	}
	lacking, err := compareCommits(ctx, client, "main", head)
	if err != nil {
		t.Fatalf("compare the head with main: %v", err)
	}
	// Main's commit carries another agent's session: a base filter that let main's commits through
	// would name that agent among the authors.
	claims := map[string]string{"s-1": "acme--K-1--implementer", "s-2": "acme--K-1--implementer", "s-main": "acme--K-9--merger"}
	authors, err := authorsOf(since, lacking, func(session string) (string, bool, error) {
		claimed, ok := claims[session]
		return claimed, ok, nil
	})
	if err != nil {
		t.Fatalf("authorsOf: %v", err)
	}
	// The fake links no GitHub account, so a person's commit reads as its author's name: the fake's
	// committer, the same for every commit; the merge is a commit of that author too.
	person := since[1].Commit.Author.Name
	if want := []string{"acme--K-1--implementer", person}; !slices.Equal(authors, want) {
		t.Fatalf("the authors = %q, want %q: the agent once by its claim, the person by name, nothing of main's", authors, want)
	}
	// The control: main's own commit is among the commits since h, and only the base filter drops it.
	if !slices.ContainsFunc(since, func(c compareCommit) bool { return sessionOf(c.Commit.Message) == "s-main" }) {
		t.Fatalf("the commits since the approved head = %+v, want main's own commit among them", since)
	}
}

// sessionOf reads the last Omp-Session trailer of a message, "" for a message with none.
func TestSessionOfReadsTheLastOmpSessionTrailer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ message, want string }{
		{"work\n\nOmp-Session: s-1\nLegion-Role: tester", "s-1"},
		{"amended\n\nOmp-Session: s-1\nLegion-Role: tester\nOmp-Session: s-2", "s-2"},
		{"a person's commit", ""},
	} {
		if got := sessionOf(tc.message); got != tc.want {
			t.Errorf("sessionOf(%q) = %q, want %q", tc.message, got, tc.want)
		}
	}
}
