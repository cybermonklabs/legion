package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// Refusing a version that drops worked task a leaves its fix and primary review running.
func TestVFixRefusesDroppingTaskWithImplementationWork(t *testing.T) {
	r := newCIFixFixture(t, ciFixSteps())
	r.toReview()
	r.failCI(ciFixHead, ciFixCheck)
	fix := r.takeFix()
	before := tasksOf(t, r.pool, r.engine, r.issue.Key)
	writes := stepWrites(t, r.pool, r.issue.Key)

	replacement := keyed(t, "replacement", "", []string{"implementer", "tester"})
	result := applyFactsRaw(t, r.pool, r.engine)("drop-work-during-fix", laterVersion(t, r.issue.Key, r.issue.Generation, 2, replacement))
	if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || !slices.ContainsFunc(result.Refusal.Reasons, func(reason plan.Refusal) bool {
		return reason.Task == ciFixTask
	}) {
		t.Fatalf("dropping task %s returned %+v, want PLAN_REFUSED naming that task", ciFixTask, result.Refusal)
	}
	if after := tasksOf(t, r.pool, r.engine, r.issue.Key); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused plan changed the task records: before %+v, after %+v", before, after)
	}
	if after := stepWrites(t, r.pool, r.issue.Key); !reflect.DeepEqual(after, writes) {
		t.Fatalf("the refused plan ended or started a step: before %+v, after %+v", writes, after)
	}
	r.assertReviewOpen()
	r.endFix(fix, ciFixHead, "pass", "fix-still-able-to-complete")
	r.assertReviewOpen()
}
