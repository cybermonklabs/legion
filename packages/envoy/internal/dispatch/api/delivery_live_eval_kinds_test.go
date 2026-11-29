package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// TestAnEvalChangeRecomputesNoView: a change of an eval's readings, of its definition's versions
// or of its day rows touches no view of any kind, though it names a project and an eval of it and
// its days lie inside every view's window. No live view reads the eval registry's rows: the Legion
// board reads the stored facts and its daemon, a legion_issue view its project's daemon and its
// runs, and the delivery views read the delivery rows alone. So a change of one must wake none.
// Each statement that writes or deletes eval_days rows logs an eval_days change (migration
// 20261117100014). On touchedBy's default arm, each such change would wake every timeline,
// measures and pipeline view.
func TestAnEvalChangeRecomputesNoView(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	first, last := now.AddDate(0, 0, -2).Truncate(24*time.Hour), now.AddDate(0, 0, -1).Truncate(24*time.Hour)
	for _, kind := range []string{delivery.ChangeKindEvalReadings, delivery.ChangeKindEvalVersions, delivery.ChangeKindEvalDays} {
		change := delivery.Change{Seq: 1, Kind: kind, Repo: "INFRA", Ref: "INFRA/deploy-lead-time", TOld: &first, TNew: &last}
		for viewKind := range deliveryLiveKinds {
			view := viewShowingIssues(deliveryLiveSpec{kind: viewKind, project: change.Repo, issue: "INFRA-7", preset: 7}, []string{"INFRA-7"})
			if view.touchedBy(change, now) {
				t.Errorf("an %s change of %s touched the %s view", kind, change.Ref, viewKind)
			}
		}
	}
}
