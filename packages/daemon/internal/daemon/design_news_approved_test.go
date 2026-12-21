package daemon

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestApprovedDesignNewsIgnoresDraftAndRoutesByRunningTask(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRigAt(t, 4)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, "", 0)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	for _, scope := range []struct{ issue, block string }{
		{reconcileChild, "r2"}, {reconcileGrandchild, "unrelated"},
	} {
		r.member(scope.issue, reconcileRoot, phase.Implementing)
		r.inTx(func(tx pgx.Tx) error {
			stored, err := r.records.Plan(r.ctx, tx, scope.issue, 1)
			if err != nil {
				return err
			}
			task := stored.Tasks[0]
			task.PlanVersion = 2
			task.Requirements = []stepplan.RequirementRef{{Issue: reconcileRoot, Block: scope.block, Version: 4}}
			steps := stored.Steps[task.Task]
			version := record.PlanVersion{Issue: scope.issue, Generation: 1, Version: 2, ArtifactID: "plan-" + scope.issue,
				Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, reconcileRoot, claim.RoleArchitect), GivenAt: time.Now()}
			return r.records.PutPlan(r.ctx, tx, version, []record.PlanTask{task}, steps)
		})
		r.holder(scope.issue, claim.RoleImplementer, supervise.StateIdle, "", 1)
		r.told(scope.issue, record.AudienceHolder, 4)
	}
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: reconcileRoot, Step: record.DesignStepSpec, ArtifactID: reconcileDoc,
			LatestVersion: 6, ApprovedVersion: new(4), ApprovedMark: record.EventMark{Seq: 31}, EverOpened: true})
	})
	if err := r.reconcile(0); err != nil {
		t.Fatal(err)
	}
	if got := r.newsStarts(); len(got) != 0 || len(r.client.changes) != 0 {
		t.Fatalf("draft v6 alone queued %v or read %v", startsTo(got), r.client.changes)
	}

	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `insert into design_approvals (issue, document, step, version) values ($1,$2,'spec',5)`,
			reconcileRoot, reconcileDoc)
		return err
	})
	if err := r.reconcile(0); err != nil {
		t.Fatal(err)
	}
	if got := r.client.changes; !reflect.DeepEqual(got, []record.VersionPair{reconcilePair}) {
		t.Fatalf("Dispatch change reads = %v, want only approved v4 to v5", got)
	}
	want := []string{reconcileChild + "/implementer@implementing", reconcileRoot + "/architect@"}
	if got := startsTo(r.newsStarts()); !reflect.DeepEqual(got, want) {
		t.Fatalf("news starts = %v, want the affected implementer and owner only: %v", got, want)
	}
	worker := readIssue(t, r.pool, reconcileChild)
	start := r.newsStarts()[0].request
	got, err := r.runner.newsForStart(r.ctx, *worker, start, mustClaimToken(t, reconcileChild, claim.RoleImplementer))
	if err != nil {
		t.Fatal(err)
	}
	if !got.says || !strings.Contains(got.task, `"r2" changed`) || strings.Contains(got.task, "version 6") {
		t.Fatalf("worker's task = %q, want the approved change and no draft", got.task)
	}
}

func TestApprovedDesignNewsReachesACitingTaskInAnotherTree(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	const source, artifact = "LEGION-705", "artifact-705"
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: source, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: source, Title: source, Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: source})
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.told(reconcileChild, record.AudienceHolder, 5)
	r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, "", 1)
	r.inTx(func(tx pgx.Tx) error {
		if err := seedNewsApproval(r.ctx, tx, source, artifact, record.DesignStepSpec, 5); err != nil {
			return err
		}
		if _, err := tx.Exec(r.ctx, `update plan_tasks set requirements = null where issue = $1`, reconcileChild); err != nil {
			return err
		}
		if err := citeNewsFixture(r.ctx, tx, reconcileChild, source); err != nil {
			return err
		}
		trees, err := record.TreesCitingDesign(r.ctx, tx, "LEGION", source)
		if err != nil {
			return err
		}
		if !slices.Equal(trees, []string{reconcileRoot}) {
			t.Fatalf("trees citing %s = %v, want only %s", source, trees, reconcileRoot)
		}
		return nil
	})
	r.client.before = func(doc string, to int) (int, error) {
		if doc != artifact || to != 5 {
			t.Fatalf("history read = %s at %d, want external source version 5", doc, to)
		}
		return 4, nil
	}
	if err := r.reconcile(0); err != nil {
		t.Fatal(err)
	}
	starts := r.newsStarts()
	if got := startsTo(starts); !slices.Equal(got, []string{reconcileChild + "/implementer@implementing"}) {
		t.Fatalf("news starts = %v, want only the citing worker", got)
	}
	worker := readIssue(t, r.pool, reconcileChild)
	got, err := r.runner.newsForStart(r.ctx, *worker, starts[0].request, mustClaimToken(t, reconcileChild, claim.RoleImplementer))
	if err != nil {
		t.Fatal(err)
	}
	carried := decodedItems(t, got.news)
	if len(carried) != 1 || carried[0].Step != "spec:artifact-705" || carried[0].From == nil ||
		*carried[0].From != 4 || carried[0].To != 5 || !strings.Contains(got.task, source) {
		t.Fatalf("worker's news = %q, items %+v; want the external spec, not the root's version 5 credit", got.task, carried)
	}
}

type verificationNewsDispatch struct {
	*changeSetDispatch
	documents []int
}

func (d *verificationNewsDispatch) PlanDocument(_ context.Context, artifact string, version int) (dispatch.DocumentVersion, error) {
	d.documents = append(d.documents, version)
	block := "r2"
	if version == 5 {
		block = "rr"
	}
	return dispatch.DocumentVersion{ArtifactID: artifact, IssueKey: reconcileRoot, Version: version,
		Blocks: []dispatch.DocumentBlock{{ID: "c1", Type: "check", Attributes: map[string]string{
			"serves": "dispatch://" + reconcileRoot + "/spec#b-" + block,
		}}}}, nil
}

func TestApprovedVerificationNewsFollowsChangedChecksRequirementLinks(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	const artifact = "verification-600"
	r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.told(reconcileChild, record.AudienceHolder, 5)
	r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, "", 1)
	r.inTx(func(tx pgx.Tx) error {
		if err := seedNewsApproval(r.ctx, tx, reconcileRoot, artifact, record.DesignStepCriteria, 5); err != nil {
			return err
		}
		for _, issue := range []string{reconcileRoot, reconcileChild} {
			if err := r.records.RaiseTold(r.ctx, tx, issue, record.AudienceHolder, "",
				[]record.NewsItem{{Step: record.DesignStepCriteria, To: 4}}, time.Now()); err != nil {
				return err
			}
		}
		return r.records.RaiseTold(r.ctx, tx, reconcileRoot, record.AudienceArchitect, "",
			[]record.NewsItem{{Step: record.DesignStepCriteria, To: 5}}, time.Now())
	})
	client := &verificationNewsDispatch{changeSetDispatch: r.client}
	r.runner.dispatch = client
	r.client.answer = func(pair record.VersionPair) (dispatch.ArtifactChanges, error) {
		return dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
			Blocks: []dispatch.BlockChange{{ID: "c1", Type: "check", Change: dispatch.ChangeChanged}}}, nil
	}
	if err := r.reconcile(0); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(client.documents, []int{4, 5}) {
		t.Fatalf("verification documents read = %v, want only the two approved versions", client.documents)
	}
	if got := startsTo(r.newsStarts()); !slices.Equal(got, []string{reconcileChild + "/implementer@implementing"}) {
		t.Fatalf("verification news starts = %v, want the worker whose old requirement link was removed", got)
	}
}
