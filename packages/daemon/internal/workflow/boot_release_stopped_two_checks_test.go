package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheBootStartsAClaimTheProjectReleaseStoppedOnTheNewestOfTwoOpenChecks(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	rig := childCheckRig(t)
	older := productionCheck(t, rig.pool, child)
	if older == nil || !older.Open() || !older.LookOpen {
		t.Fatalf("the child’s first merge left check %+v, want an open look", older)
	}
	newer := *older
	newer.OpenedAt = older.OpenedAt.Add(time.Minute)
	newer.BoundAt = newer.OpenedAt.Add(checkBound)
	newer.Number, newer.MergeSHA = 44, "merge-44"
	newer.LookID, newer.LookIDOpenedAt = "LOOKIDOFLEGION209NEWERCHECK", newer.OpenedAt
	putProductionCheck(t, rig.pool, newer)
	if _, err := rig.pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1
		and payload->>'op' = 'start' and (payload->>'checkLook')::int > 0`, child); err != nil {
		t.Fatalf("clear the looks' queued starts: %v", err)
	}
	seedReleaseStoppedRun(t, rig.pool, child, claim.RoleTester, issueRecord(t, rig.pool, child).Generation, "ses-tester")

	mark := lastOutboxID(t, rig.pool)
	rig.apply("boot:LEGION:1", intake.DaemonBooted{Boot: 1})
	looks := ruleResumedLooks(supervisesSince(t, rig.pool, child, mark))
	if len(looks) != 1 {
		t.Fatalf("the boot's starts of the tester the project release stopped on a look = %+v, want one", looks)
	}
	start := looks[0]
	if start.Role != claim.RoleTester || start.LookID == "" || start.LookID != newer.CurrentLookID() ||
		!start.CheckOpenedAt.Equal(newer.OpenedAt) || start.CheckLook != newer.Looks {
		t.Fatalf("the boot's tester start = %+v, want look %d of check %s (look id %s); the older check is %s",
			start, newer.Looks, newer.OpenedAt, newer.CurrentLookID(), older.OpenedAt)
	}
	rig.apply("boot:LEGION:2", intake.DaemonBooted{Boot: 2})
	if again := ruleResumedLooks(supervisesSince(t, rig.pool, child, mark)); len(again) != 1 {
		t.Fatalf("the look starts after a second boot = %+v, want the first boot's one start", again)
	}
}

func ruleResumedLooks(requests []record.SuperviseRequest) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range checkStartsOf(requests) {
		if request.RuleResume {
			got = append(got, request)
		}
	}
	return got
}
