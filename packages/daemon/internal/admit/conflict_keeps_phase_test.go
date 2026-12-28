package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/projection"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestAConflictKeepsPhaseAndTakesNoSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	cases := []struct {
		row    rowRuleCase
		number int
	}{
		{rowRuleCase{key: "LEGION-450", stands: phase.Accepting, status: "needs_review",
			why: "a conflict does not start work during acceptance"}, 450},
		{rowRuleCase{key: "LEGION-451", stands: phase.Retro, status: "retro",
			why: "a conflict does not start work during retro"}, 451},
		{rowRuleCase{key: "LEGION-452", stands: phase.Merging, status: "retro",
			why: "the conflict belongs to the existing merge step"}, 452},
		{rowRuleCase{key: "LEGION-453", stands: phase.Testing, status: "testing", seeded: true, holds: true,
			why: "a conflict leaves the testing slot in place"}, 453},
	}
	for index, tc := range cases {
		rowRuleRoot(t, pool, tc.row, string(rune('a'+index)))
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: tc.row.key,
				Repo: "acme/widgets", Number: tc.number, Branch: "legion/" + tc.row.key, HeadSHA: "head", Base: "main", Failing: []string{}}); err != nil {
				t.Fatalf("seed the pull request of %s: %v", tc.row.key, err)
			}
		})
	}
	admission := quiet(t, len(cases)+2)

	for _, tc := range cases {
		for _, after := range []time.Duration{0, time.Minute} {
			read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: tc.number, Base: "main", HeadSHA: "head",
				Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ReadAt: fixedNow.Add(after)}
			if result, err := applyRankedFact(t, ctx, pool, "github", "conflict-"+tc.row.key+"-"+after.String(), read, engine, admission); err != nil || result.Refusal != nil {
				t.Fatalf("apply the conflicting read of %s %s after the first = %+v, %v", tc.row.key, after, result.Refusal, err)
			}
		}
	}
	tick(t, pool, admission, "the pass after the confirmed conflicts")

	var active []string
	inTx(t, pool, func(tx pgx.Tx) {
		state, err := projection.Project(ctx, projection.Inputs{Tx: tx, Store: record.NewStore(), Project: testProject, Cap: admission.cap, Now: fixedNow})
		if err != nil {
			t.Fatalf("project the state: %v", err)
		}
		active = state.Admission.Active
	})
	for _, tc := range cases {
		key := tc.row.key
		if got := issue(t, pool, key).Phase; got != tc.row.stands {
			t.Fatalf("%s is in %s after the confirmed conflict, want it still in %s", key, got, tc.row.stands)
		}
		var pr *record.PullRequest
		inTx(t, pool, func(tx pgx.Tx) {
			var err error
			if pr, err = record.NewStore().PullRequestOnBranch(ctx, tx, key, claim.IssueBranch(key)); err != nil {
				t.Fatalf("read the pull request of %s: %v", key, err)
			}
		})
		if pr == nil || pr.ConflictingHead != "head" || pr.ConflictRead != nil {
			t.Fatalf("pull request of %s = %+v, want the conflict confirmed at head", key, pr)
		}
		var starts int
		if err := pool.QueryRow(ctx, "select count(*) from outbox where kind = 'supervise' and issue = $1", key).Scan(&starts); err != nil {
			t.Fatalf("count the starts of %s: %v", key, err)
		}
		if starts != 0 {
			t.Fatalf("%s holds %d supervise rows after the confirmed conflict, want none: a conflict starts no phase", key, starts)
		}
		if tc.row.stands == phase.Merging {
			told := pwPayloads[record.RoleMessage](t, pool, key)
			want := record.ConflictDelivery{Generation: 1, Phase: phase.Merging, Repo: "acme/widgets", Number: tc.number, Head: "head"}
			if len(told) != 1 || told[0].Role != string(pwRoleToken(t, key, claim.RoleMerger)) ||
				told[0].Conflict == nil || *told[0].Conflict != want {
				t.Fatalf("role messages of %s = %+v, want one conflict notice to its merger for %+v", key, told, want)
			}
		}
		if held := holdsSlot(t, pool, key); held != tc.row.holds {
			t.Fatalf("after the pass %s in %s holds a slot = %t, want %t: %s", key, tc.row.stands, held, tc.row.holds, tc.row.why)
		}
		if shown := slices.Contains(active, key); shown != tc.row.holds {
			t.Fatalf("the state's active set %v holds %s = %t, want %t: %s", active, key, shown, tc.row.holds, tc.row.why)
		}
	}
}
