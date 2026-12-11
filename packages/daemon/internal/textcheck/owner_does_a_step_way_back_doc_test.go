package textcheck

//ci:reads docs/rollbacks/sections/rolling-back-the-release-whose-owner-does-a-step-of-any-role.md wayBackBlockOfPage reads the canonical procedure's two SQL fences through shippedText
//ci:reads packages/daemon/internal/store/owner_steps_way_back_extract.txt quotedBody reads ../store/owner_steps_way_back_extract.txt
//ci:reads packages/daemon/internal/store/owner_steps_refused_tasks_extract.txt quotedBody reads ../store/owner_steps_refused_tasks_extract.txt

import (
	"strings"
	"testing"
)

func TestTheOwnerDoesAStepWayBackExtractIsTheGuidesBlock(t *testing.T) {
	t.Parallel()
	const page = "docs/rollbacks/sections/rolling-back-the-release-whose-owner-does-a-step-of-any-role.md"
	for _, tc := range []struct{ extract, mark string }{
		{"../store/owner_steps_way_back_extract.txt", "delete from outbox where kind = 'supervise' and payload->>'op' = 'slot_credential' and split_part(issue, '-', 1) = '<PROJECT>';"},
		{"../store/owner_steps_refused_tasks_extract.txt", "-- 4. The check, on this release's database: each line that still holds the rollback, with the clauses that select it."},
	} {
		t.Run(tc.extract, func(t *testing.T) {
			t.Parallel()
			copied := quotedBody(t, tc.extract)
			if copied == "" {
				t.Fatalf("%s has no block to execute", tc.extract)
			}
			guide := wayBackBlockOfPage(t, page, "Rolling back the release whose owner does a step of any role", tc.mark)
			if copied != guide {
				t.Errorf("%s and %s's way back disagree: %s; the store test executes the extract and the operator the guide",
					tc.extract, page, kubernetesFirstDifference(strings.Split(copied, "\n"), strings.Split(guide, "\n")))
			}
		})
	}
}
