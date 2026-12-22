package workflowcore_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestAcceptanceAtMergeRequiresAFreshSignOffAfterNewWork(t *testing.T) {
	t.Parallel()
	r := seedAcceptanceFirst(t, phase.Merging)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "old-head", Base: "main"})
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		id, err := recordtest.TaskOf(ctx, tx, record.NewStore(), issueKey, 7, plan.DefaultTask)
		if err != nil {
			return err
		}
		return record.NewStore().MarkSignedOff(ctx, tx, id, place, epoch.Add(-time.Hour), "old-head")
	})
	before := r.load(workflow.NewSignOff(0, plan.DefaultTask))
	if len(before.Tasks) != 1 || len(before.Tasks[0].Line) == 0 || before.Tasks[0].At < 1 ||
		before.Tasks[0].At > int64(len(before.Tasks[0].Line)) || before.Tasks[0].Line[0].Phase != workflow.Accepting ||
		before.Tasks[0].Line[before.Tasks[0].At-1].Phase != workflow.Merging || before.Tasks[0].PullHead != "old-head" {
		t.Fatalf("fixture is not an acceptance-first task standing at the merge of old-head: %+v", before.Tasks)
	}
	const signOffCount = `select count(*) from step_sign_offs where issue = $1 and task = $2 and kind = 'step' and place = 1`
	if n := r.count(signOffCount, issueKey, plan.DefaultTask); n != 1 {
		t.Fatalf("fixture holds %d sign-offs; want one previous owner acceptance", n)
	}
	applyRoundLoadFact(r, "synchronize", intake.PullRequestSynchronized{
		Repo: "sjawhar/legion", Number: 42, Before: "old-head", HeadSHA: "new-head", Base: "main", UpdatedAt: r.clock.Now(),
		Commits: &intake.HeadCommits{From: "old-head", To: "new-head", NewWork: true},
	})
	holding := r.load(workflow.NewSignOff(0, plan.DefaultTask))
	if got := holding.Tasks[0]; got.At != before.Tasks[0].At || !slices.Equal(got.Reruns, []int64{1}) {
		t.Fatalf("after loading the push: place %d, reruns %v; want merge at %d with fresh acceptance pending", got.At, got.Reruns, before.Tasks[0].At)
	}
	if n := r.count(signOffCount, issueKey, plan.DefaultTask); n != 0 {
		t.Fatalf("old owner acceptance remains in the store after the push: %d sign-offs", n)
	}
	result := r.apply("fresh-sign-off", workflow.NewSignOff(0, plan.DefaultTask))
	for _, e := range workflowEffects(result.Effects) {
		if e.Kind == workflow.EffectRefuse || e.Kind == workflow.EffectOweTask {
			t.Errorf("in-place owner acceptance emitted %+v; want no refusal or worker start", e)
		}
	}
	accepted := r.load(workflow.NewSignOff(0, plan.DefaultTask))
	if got := accepted.Tasks[0]; got.At != before.Tasks[0].At || got.Pass != before.Tasks[0].Pass || len(got.Reruns) != 0 {
		t.Errorf("owner accepted at place %d with return count %d and reruns %v; want merge unchanged and no reruns", got.At, got.Pass, got.Reruns)
	}
}
