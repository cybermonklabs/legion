package daemon

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The executor takes the GitHub head, not the head stored when the queue was written.
func TestTheCloseExecutorRequiresTheCurrentHeadToBeInTheCarrier(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"}, plannedTask{id: "c"})
	a, b, c := rig.branch(t, "a"), rig.branch(t, "b"), rig.branch(t, "c")
	rig.pullRequestsOnGitHub(t, &closingGitHub{}, a, b, c)
	client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(rig.runner.githubAPI, ghrepo.MustParse("acme/widgets"))}
	mergeOn := func(base, head string) string {
		t.Helper()
		var result struct{ SHA string }
		if err := client.Post(t.Context(), "/merges", map[string]string{"base": base, "head": head}, &result); err != nil || result.SHA == "" {
			t.Fatalf("merge %s into %s: %q, %v", head, base, result.SHA, err)
		}
		return result.SHA
	}
	mergeOn(b, a)
	mergeOn(b, c)
	carrier := mergeOn("main", b)
	// C was absorbed when the merge landed, but a later commit changed its pull request.
	rig.github.Commit(t, c, map[string]string{"later.txt": "new work\n"}, "unabsorbed work")
	payload := record.TaskPullRequestsClose{Generation: taskBranchIssue.Generation, Candidates: []int{1, 3},
		Comment: "Merged in #2.", AbsorbedBy: &record.TaskMergeSource{Repo: "acme/widgets", MergeNumber: 2, CarrierNumber: 2, CarrierSHA: carrier}}
	row := mustOutboxRow(t, taskBranchIssue.Key, payload, time.Now())
	if err := rig.runner.execute(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	want := map[int]string{1: "closed", 2: "open", 3: "open"}
	if got := rig.pullRequestStates(); !reflect.DeepEqual(got, want) {
		t.Fatalf("pull requests = %v, want %v: only the head of #1 is in the carrier now", got, want)
	}
	err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		look := func(number int, branch string) (*record.TaskPullRequestAbsorption, error) {
			return rig.records.TaskPullRequestAbsorption(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation, "Acme/Widgets", number, rig.github.Head(t, branch))
		}
		receipt, err := look(1, a)
		if err != nil || receipt == nil || receipt.CarrierSHA != carrier || receipt.MergeNumber != 2 {
			return fmt.Errorf("absorbed #1's receipt = %+v, %v", receipt, err)
		}
		if receipt, err = look(3, c); err != nil || receipt != nil {
			return fmt.Errorf("unabsorbed #3's receipt = %+v, %v; want none", receipt, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
