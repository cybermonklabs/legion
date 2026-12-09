package textcheck

//ci:reads docs/kubernetes.md shippedPages follows its rollback section link for TestTheOwnerDoesAStepWayBackExtractIsTheGuidesBlock
//ci:reads docs/rollbacks/sections/rolling-back-the-release-whose-owner-does-a-step-of-any-role.md shippedPages reads the operator's two fenced blocks
//ci:reads packages/daemon/internal/store/owner_steps_way_back_extract.txt quotedBody reads ../store/owner_steps_way_back_extract.txt
//ci:reads packages/daemon/internal/store/owner_steps_refused_tasks_extract.txt quotedBody reads ../store/owner_steps_refused_tasks_extract.txt

import "testing"

func TestTheOwnerDoesAStepWayBackExtractIsTheGuidesBlock(t *testing.T) {
	t.Parallel()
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
			assertIsTheGuidesBlock(t, heldBlock{Text: copied, Name: tc.extract, Label: "the extract", Why: "the store test executes this copy and the operator executes the guide"},
				"Rolling back the release whose owner does a step of any role", tc.mark)
		})
	}
}
