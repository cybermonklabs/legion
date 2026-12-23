package ghbranch

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os/exec"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// Holds answers whether tip holds head as git's own ancestry answers it, over random histories of a
// real repository: commits on four branches and merges of one into another, GitHub's compare of
// each pair answered from that repository (githubtest.GitRepo). The close reads Holds for an
// after_merge check's basis (the daemon's close read), so a wrong direction or a misread status
// would count a basis that does not hold the merge. Every status GitHub answers (ahead, behind,
// identical, diverged) must occur, or the property is reported as unread. The control asks Holds
// with tip and head swapped, which disagrees with git on some pair, so the comparison can fail.
func TestHoldsAgreesWithGitsAncestryOverRandomHistories(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 4; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			g := githubtest.GitRepository(t, "acme", "widgets", "main")
			api := serveRepo(t, g)
			client, repo, ctx := widgets(api), ghrepo.MustParse("acme/widgets"), context.Background()
			r := rand.New(rand.NewPCG(seed, 3570))
			branches := []string{"main", "b1", "b2", "b3"}
			commits := []string{g.Head(t, "main")}
			for step := range 24 {
				if r.IntN(3) == 0 && step > 2 {
					base, head := branches[r.IntN(len(branches))], branches[r.IntN(len(branches))]
					if base == head || g.Head(t, base) == "" || g.Head(t, head) == "" {
						continue
					}
					status, err := client.PostStatus(ctx, "/merges", map[string]string{
						"base": base, "head": head, "commit_message": fmt.Sprintf("join %s into %s", head, base),
					}, nil)
					if err != nil || status != http.StatusCreated && status != http.StatusNoContent {
						t.Fatalf("seed a merge of %s into %s: HTTP %d, %v", head, base, status, err)
					}
					commits = append(commits, g.Head(t, base))
					continue
				}
				branch := branches[r.IntN(len(branches))]
				commits = append(commits, g.Commit(t, branch, map[string]string{fmt.Sprintf("%s-%d.txt", branch, step): fmt.Sprintf("step %d\n", step)},
					fmt.Sprintf("step %d on %s", step, branch)))
			}
			env := fixtureenv.Isolated(t.TempDir())
			ancestor := func(older, newer string) bool {
				command := exec.Command("git", "--git-dir", g.Dir(), "merge-base", "--is-ancestor", older, newer)
				command.Env = env
				err := command.Run()
				var exit *exec.ExitError
				if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
					t.Fatalf("git merge-base --is-ancestor %s %s: %v", older, newer, err)
				}
				return err == nil
			}
			statuses := map[string]int{}
			swappedDisagrees := 0
			for range 60 {
				tip, head := commits[r.IntN(len(commits))], commits[r.IntN(len(commits))]
				want := ancestor(head, tip)
				switch held, heldBy := want, ancestor(tip, head); {
				case tip == head:
					statuses["identical"]++
				case held:
					statuses["ahead"]++
				case heldBy:
					statuses["behind"]++
				default:
					statuses["diverged"]++
				}
				got, err := Holds(ctx, client, repo, tip, head)
				if err != nil {
					t.Fatalf("Holds(%s, %s): %v", tip, head, err)
				}
				if got != want {
					t.Fatalf("Holds(tip %s, head %s) = %t, want git's ancestry %t", tip, head, got, want)
				}
				if swapped, err := Holds(ctx, client, repo, head, tip); err == nil && swapped != want {
					swappedDisagrees++
				}
			}
			for _, status := range []string{"identical", "ahead", "behind", "diverged"} {
				if statuses[status] == 0 {
					t.Fatalf("UNKNOWN: no pair of this history compared %s (%v), so the property did not read that answer", status, statuses)
				}
			}
			if swappedDisagrees == 0 {
				t.Fatalf("control: Holds with tip and head swapped agreed with git on every pair (%v), so the comparison cannot fail", statuses)
			}
			t.Logf("pairs by GitHub's status %v; the swapped control disagreed on %d", statuses, swappedDisagrees)
		})
	}
}
