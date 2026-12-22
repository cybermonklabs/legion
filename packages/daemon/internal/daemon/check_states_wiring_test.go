package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// openAt records key's pull request number, open at head, the head its checks settled on.
func openAt(ctx context.Context, tx pgx.Tx, records *record.Postgres, key string, number int, head string) error {
	return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: number,
		Branch: "legion/" + key, HeadSHA: head, CheckedHead: head, Failing: []string{}, Generation: 1})
}

// testerCompletes applies the tester's report of key's testing at head, its test record naming
// serial, as the completion route applies it (applyCompletion), under the claim the seeded run of
// the tester's step names (seedCheckStateIssue). It carries the verdict pass, as the route requires
// of every tester's report; the check states decide.
func testerCompletes(t *testing.T, w *workflowRuntime, key, head string, serial int64) {
	t.Helper()
	applyCompletion(t, w.pool, "test-complete:"+key, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester,
		Claim: projectTokens(t, "acme")(key, claim.RoleTester), Summary: "tested", Verdict: "pass", Commit: head, HandoffRecord: "test-" + key,
		HandoffVersion: 1, StatesSerial: new(serial)},
		w.handlers...)
}

// The production engine judges manual checks at testing. Failed and pending CI
// must not send the tester back or hold the tester's completion.
func TestTheDaemonLeavesCIToTheRepairAndDoneRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		k3   intake.DispatchCheckState
	}{
		{"failed", intake.DispatchCheckState{Check: "k3", State: "no", Reason: "fail", CICase: "failure"}},
		{"pending", intake.DispatchCheckState{Check: "k3", State: "no", Reason: "no_result", CICase: "not_completed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, w := checkStatesRig(t, &stateLogs{})
			cfg := engineConfig(config.Config{Project: "ACME"}, "", nil)
			cfg.Repositories, cfg.Clock, cfg.Steps = testRepositories, catchUpClock, nil
			engine := workflow.New(record.NewStore(), cfg, quietLogger(), workflowtest.Core)
			w.engine, w.handlers = engine, []intake.Handler{engine}
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if err := seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Testing, "in_progress")); err != nil {
					return err
				}
				return openAt(ctx, tx, records, "ACME-1", 70, statesHeadOne)
			})
			checkstatetest.Apply(t, pool, "ACME-1", "acme/widgets", statesHeadOne, 1, []intake.DispatchCheckState{
				{Check: "k1", State: "yes", Roles: []string{"tester"}}, {Check: "k2", State: "yes", Roles: []string{"tester"}}, tc.k3,
			}, w.handlers...)
			testerCompletes(t, w, "ACME-1", statesHeadOne, 3)
			if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Reviewing {
				t.Fatalf("ACME-1 stands at %s after testing, want reviewing independently of %s CI", got, tc.name)
			}
			for _, notice := range noticesOfKind(t, pool, "ACME-1", "phase-finished") {
				if notice.Role == claim.RoleTester && (len(notice.Failing) > 0 || len(notice.Waiting) > 0) {
					t.Fatalf("testing judged the CI job: %+v", notice)
				}
			}
		})
	}
}
