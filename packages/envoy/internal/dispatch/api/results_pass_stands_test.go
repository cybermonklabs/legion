package api

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A result whose placement a fact the close's snapshot lacks left not known answers its check
// not known where placing it could change the answer: beside the newest result at its commit
// with the other verdict, or at the live deploy ahead of the newest result placed there with the
// other verdict. Anywhere else it changes nothing, and a result not known for any other reason is
// skipped there as before.
func TestAResultTheSnapshotCannotPlaceLeavesItsCheckNotKnownWhereItCouldChangeTheAnswer(t *testing.T) {
	t.Parallel()
	const (
		shared = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		older  = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	)
	moved := false
	recorded := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	result := func(id, verdict, commit, standing string) displaymodel.CheckResult {
		recorded = recorded.Add(-time.Minute)
		return displaymodel.CheckResult{ID: id, Verdict: verdict, CommitSHA: commit, CheckWordsMoved: &moved, CreatedAt: recorded,
			CommitStands: &model.ResultCommitStands{Answer: standing}}
	}
	newest := comparison{}
	live := comparison{live: true, deploy: &displaymodel.CheckDeploy{Program: "renderer", Commit: shared},
		deployHolds: model.ResultCommitStands{Answer: model.CommitAtBasis}}
	for _, row := range []struct {
		name     string
		compared comparison
		results  []displaymodel.CheckResult
		unplaced []string
		answer   string
		named    []string
	}{
		{"a fail beside the newest pass at its commit", newest, []displaymodel.CheckResult{
			result("pass", "pass", shared, model.CommitAtBasis), result("fail", "fail", shared, model.CommitUnknown),
		}, []string{"fail"}, model.PassStandsUnknown, []string{"fail"}},
		{"a fail not known for another reason beside the newest pass", newest, []displaymodel.CheckResult{
			result("pass", "pass", shared, model.CommitAtBasis), result("fail", "fail", shared, model.CommitUnknown),
		}, nil, model.PassStandsYes, []string{"pass"}},
		{"a pass beside the newest fail at its commit", newest, []displaymodel.CheckResult{
			result("fail", "fail", shared, model.CommitAtBasis), result("pass", "pass", shared, model.CommitUnknown),
		}, []string{"pass"}, model.PassStandsUnknown, []string{"pass"}},
		{"a pass beside the newest pass at its commit", newest, []displaymodel.CheckResult{
			result("pass", "pass", shared, model.CommitAtBasis), result("old", "pass", shared, model.CommitUnknown),
		}, []string{"old"}, model.PassStandsYes, []string{"pass"}},
		{"a fail at another commit", newest, []displaymodel.CheckResult{
			result("pass", "pass", shared, model.CommitAtBasis), result("fail", "fail", older, model.CommitUnknown),
		}, []string{"fail"}, model.PassStandsYes, []string{"pass"}},
		{"a fail at the deploy ahead of the newest pass placed there", live, []displaymodel.CheckResult{
			result("fail", "fail", shared, model.CommitUnknown), result("pass", "pass", shared, model.CommitAtBasis),
		}, []string{"fail"}, model.PassStandsUnknown, []string{"fail"}},
		{"a fail at the deploy behind the newest pass placed there", live, []displaymodel.CheckResult{
			result("pass", "pass", shared, model.CommitAtBasis), result("fail", "fail", shared, model.CommitUnknown),
		}, []string{"fail"}, model.PassStandsYes, []string{"pass"}},
		{"a pass at the deploy ahead of the newest pass placed there", live, []displaymodel.CheckResult{
			result("new", "pass", shared, model.CommitUnknown), result("pass", "pass", shared, model.CommitAtBasis),
		}, []string{"new"}, model.PassStandsYes, []string{"pass"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			compared := row.compared
			for _, id := range row.unplaced {
				addKey(&compared.unplaced, id)
			}
			check := displaymodel.CheckBlock{BlockID: "k1", When: checkWhenAfterMerge, Results: row.results}
			stands := passStandsOf(check, compared)
			if stands.Answer != row.answer || !slices.Equal(stands.Results, row.named) {
				t.Errorf("the check stands %+v, want %s naming %v", stands, row.answer, row.named)
			}
		})
	}
}
