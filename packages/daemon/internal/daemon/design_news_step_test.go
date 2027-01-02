package daemon

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestDesignNewsReachesTheRoleOfARunningPlanRoleStep(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Implementing)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	child := r.member(reconcileChild, reconcileRoot, phase.Admitted)
	r.inTx(func(tx pgx.Tx) error {
		v := record.PlanVersion{Issue: reconcileChild, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, reconcileChild, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: reconcileChild, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: reconcileChild, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"},
			{Issue: reconcileChild, Generation: 1, Task: "a", Position: 2, Role: "checker", Type: "testing"},
		}
		if err := r.records.PutPlan(r.ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		_, err := seedIssueAt(r.ctx, tx, r.records, child, phase.Step)
		return err
	})
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.holder(reconcileChild, "checker", supervise.StateIdle, 1)

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	if got, want := startsTo(r.newsStarts()), []string{reconcileChild + "/checker@step"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the news-only starts = %v, want %v: the checker holds the member's step", got, want)
	}

	r.told(reconcileRoot, record.AudienceArchitect, 4)
	r.record(record.VersionPair{ArtifactID: reconcileDoc, From: 4, To: 5}, "")
	summary := r.architectStart().task
	prefix := "- " + reconcileChild + ", in step: "
	for _, line := range strings.Split(summary, "\n") {
		if strings.HasPrefix(line, prefix) {
			if want := "; a task tells its checker now."; !strings.HasSuffix(line, want) {
				t.Fatalf("the summary's line of %s = %q, want it to end %q", reconcileChild, line, want)
			}
			return
		}
	}
	t.Fatalf("summary = %q, want a line for %s", summary, reconcileChild)
}

func (r *newsReconcileRig) architectStart() startNews {
	r.t.Helper()
	started, err := r.runner.newsForStart(r.ctx, *readIssue(r.t, r.pool, reconcileRoot), record.SuperviseRequest{Op: "start", Tree: reconcileRoot,
		Role: claim.RoleArchitect, Generation: 1, News: true}, mustClaimToken(r.t, reconcileRoot, claim.RoleArchitect))
	if err != nil {
		r.t.Fatalf("compute what the root architect's start of news says: %v", err)
	}
	return started
}
