package textcheck

// This test reads the three committed copies of the guide's blocks of the owner's steps in
// internal/store, whose tests run those copies and read no text outside their package, so the
// guide is this one's one row of docs/kubernetes.md.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheOwnerDoesAStepWayBackExtractIsTheGuidesBlock (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads packages/daemon/internal/store/owner_does_a_step_way_back_extract.txt quotedBody reads it as ../store/owner_does_a_step_way_back_extract.txt for TestTheOwnerDoesAStepWayBackExtractIsTheGuidesBlock, the committed copy it holds the guide's block to
//ci:reads packages/daemon/internal/store/owner_steps_way_back_extract.txt quotedBody reads it as ../store/owner_steps_way_back_extract.txt for TestTheOwnerDoesAStepWayBackExtractIsTheGuidesBlock, the committed copy it holds the guide's block to
//ci:reads packages/daemon/internal/store/owner_steps_refused_tasks_extract.txt quotedBody reads it as ../store/owner_steps_refused_tasks_extract.txt for TestTheOwnerDoesAStepWayBackExtractIsTheGuidesBlock, the committed copy it holds the guide's block to

import "testing"

// The ways back of the owner's steps stand apart, one for each of the two releases that add them,
// since the two go back to releases that read the owner's acceptance differently: the release
// whose owner does a step, which goes back to the release before the owner's acceptance and
// deletes its owner-step rows, and the release whose owner does a step of any role, which goes
// back to the release that holds the owner's acceptance and keeps them, since that release reads
// and delivers them. The second has a block of its own beside its queued rows: the four
// statements that park each issue whose plan the release before refuses (the list, the acts, the
// unpublished count and the check), which its section gives before those rows are cleared. No
// migration header carries any of these blocks, so each stands in two files: a fenced block of
// docs/kubernetes.md, in its section, which is where an operator reads it, and a copy in
// internal/store beside the test that runs it. That test reads the copy and not the guide, so an
// edit of the guide alone starts this run and not the daemon's Go lane, and this test holds each
// copy to its section's block, line for line. A copy with nothing under its header fails too,
// since a check of it would compare nothing.
func TestTheOwnerDoesAStepWayBackExtractIsTheGuidesBlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		// extract is the committed copy, read from the package whose test runs it; section the
		// heading of the guide's section that gives the block; and mark a line of the block no
		// other block of the guide carries.
		extract, section, mark string
	}{
		{
			extract: "../store/owner_does_a_step_way_back_extract.txt",
			section: "Rolling back below the release whose owner does a step",
			mark:    "delete from outbox where kind = 'notice' and payload->>'kind' = 'owner-step' and split_part(issue, '-', 1) = '<PROJECT>';",
		},
		{
			extract: "../store/owner_steps_way_back_extract.txt",
			section: "Rolling back the release whose owner does a step of any role",
			mark:    "delete from outbox where kind = 'supervise' and payload->>'op' = 'slot_credential' and split_part(issue, '-', 1) = '<PROJECT>';",
		},
		{
			extract: "../store/owner_steps_refused_tasks_extract.txt",
			section: "Rolling back the release whose owner does a step of any role",
			mark:    "-- 4. The check, on this release's database: each line that still holds the rollback, with the clauses that select it.",
		},
	} {
		t.Run(tc.extract, func(t *testing.T) {
			t.Parallel()
			copied := quotedBody(t, tc.extract)
			if copied == "" {
				t.Fatalf("%s carries nothing under its `#` header: internal/store's test has no copy of the guide's block to run", tc.extract)
			}
			assertIsTheGuidesBlock(t, heldBlock{Text: copied, Name: tc.extract, Label: "the extract",
				Why: "internal/store's test runs the extract's block and an operator the guide's"},
				tc.section, tc.mark)
		})
	}
}
