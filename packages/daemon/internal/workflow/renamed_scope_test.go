package workflow

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// A pull request of a renamed repository is recorded under the name the daemon first read it by,
// and GitHub sends its events under the new one. The fact's scope names the pull request by the
// new name, which no row records (the tree scope compares repositories without case, not under
// renames), so its take holds no tree (treelock.ForPullRequestIfRecorded); the engine's read finds
// the row under the configured rename, which ends that attempt (treelock.ErrConditionFailed), and
// the fact runs exclusive, where it applies the synchronize. The same fact of a pull request
// recorded under the name the fact carries takes its tree, shared, once: the instrument sees a
// shared take of a tree, so the renamed case's exclusive take is the scope's doing.
func TestARenamedRepositorysPullRequestFactRunsExclusive(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	for _, tc := range []struct {
		name, recorded string
		want           []string
	}{
		{"recorded under the old name", "sjawhar/legion", []string{"trees []", "exclusive []"}},
		{"recorded under the fact's name", "cybermonklabs/legion", []string{"trees [LEGION-208]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			openTree(t, pool)
			parent := "LEGION-208"
			seedIssue(t, pool, record.Issue{Key: "LEGION-209", Tree: parent, Parent: &parent, Project: "LEGION", Title: "child",
				Repo: tc.recorded, GitHubRepo: tc.recorded, DefaultBranch: "main", Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", Rank: "V"})
			seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: tc.recorded, Number: 42, Branch: "legion/LEGION-209", Base: "main",
				HeadSHA: "own-head", State: record.PullRequestOpen, Failing: []string{}, Generation: 1})
			engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), RepositoryRenames: renamedLegion}, nil)
			var kinds []string
			restore := treelock.UseHooks(treelock.Hooks{AfterTake: func(_ context.Context, scope treelock.Scope, roots []string) error {
				kinds = append(kinds, fmt.Sprintf("%s %v", map[treelock.Kind]string{treelock.KindExclusive: "exclusive", treelock.KindTrees: "trees",
					treelock.KindNone: "none"}[scope.Kind], roots))
				return nil
			}})
			defer restore()
			fact := intake.PullRequestSynchronized{Repo: "cybermonklabs/legion", Number: 42, Branch: "legion/LEGION-209", Before: "own-head",
				HeadSHA: "new-head", Base: "main", UpdatedAt: time.Now().UTC()}
			if result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", "synchronize-"+t.Name(), fact, engine, admissionStub{}); err != nil ||
				result.Refusal != nil {
				t.Fatalf("ApplyFact = %+v, %v", result.Refusal, err)
			}
			if !slices.Equal(kinds, tc.want) {
				t.Fatalf("the synchronize's takes that acquired = %v, want %v", kinds, tc.want)
			}
			var head string
			seedRecord(t, pool, func(tx pgx.Tx) error {
				pr, err := record.NewStore().PullRequestByNumber(t.Context(), tx, tc.recorded, 42)
				if err == nil && pr != nil {
					head = pr.HeadSHA
				}
				return err
			})
			if head != "new-head" {
				t.Fatalf("#42 records head %q after the synchronize, want new-head", head)
			}
		})
	}
}
