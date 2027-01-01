package workflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func putProductionCheck(t *testing.T, pool *pgxpool.Pool, check record.ProductionCheck) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutProductionCheck(t.Context(), tx, check) })
}

// bootAfterTheUpdate applies the boot of the daemon this release installs: DaemonBooted, at which
// the daemon closes as not run each production check an earlier release left open.
func bootAfterTheUpdate(t *testing.T, rig checkRig) {
	t.Helper()
	if result := rig.apply("boot", intake.DaemonBooted{Boot: 1}); result.Refusal != nil {
		t.Fatalf("the boot = %+v, want it applied", result.Refusal)
	}
}

func putLookBootCheckRead(t *testing.T, pool *pgxpool.Pool, issue record.Issue, failure string, checks []dispatch.CheckBlock) {
	t.Helper()
	putLookBootCheckAnswer(t, pool, issue, failure, answerOf(issue.Key, nil, checks...))
}

func putLookBootCheckAnswer(t *testing.T, pool *pgxpool.Pool, issue record.Issue, failure string, answer record.CheckReadAnswer) {
	t.Helper()
	read := record.CheckRead{Issue: issue.Key, Generation: issue.Generation, ReadAt: lookBootWoken, Failure: failure, RecordedAt: lookBootWoken}
	if failure == "" {
		encoded, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		read.Answer = encoded
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutCheckRead(t.Context(), tx, read)
		return err
	})
}

var (
	lookBootOpened = checkOpened
	lookBootWoken  = checkOpened.Add(26 * time.Hour)
)

func lookBootRoot() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
		Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
}

func lookBootChild() record.Issue {
	parent := "LEGION-208"
	return record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
		Title: "child", Parent: &parent, Phase: phase.Done, Generation: 3, Status: "done", DispatchStatus: "done", Rank: "V", LastDispatchSeq: 2}
}

func lookBootCheck() record.ProductionCheck {
	opened, woken := lookBootOpened, lookBootWoken
	return record.ProductionCheck{Issue: "LEGION-209", Project: "LEGION", Tree: "LEGION-208", Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
		Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened, Looks: 2, LookOpen: true, LookWakeAt: &woken,
		LastWakeKind: wakeNamed, LastWakeDetail: "production does not carry merge-43 yet", LastWakeAt: &woken, OpenedGeneration: 3}
}
