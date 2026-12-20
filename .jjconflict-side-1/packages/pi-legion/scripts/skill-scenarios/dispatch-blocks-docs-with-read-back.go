// This file is the skill-scenario rig's, not Dispatch's: the read-back glue for
// (b editBatch) readBack(written pmdoc.ValidDocument) (string, error) and
// EditOutcome.Written string. dispatch-blocks-glue.ts selects this historical API.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// skillScenariosReadBack is outcome with what finishBatch reads back of a batch that changed the
// document: Written, the markdown the batch wrote, read back off written (editBatch.readBack).
func skillScenariosReadBack(batch editBatch, outcome EditOutcome, written pmdoc.ValidDocument) (EditOutcome, error) {
	read, err := batch.readBack(written)
	outcome.Written = read
	return outcome, err
}

// SkillScenariosWritten is what the edit route answers as `written` for outcome, its Written, and
// true: this commit's route answers that member.
func SkillScenariosWritten(outcome EditOutcome) (string, bool) {
	return outcome.Written, true
}
