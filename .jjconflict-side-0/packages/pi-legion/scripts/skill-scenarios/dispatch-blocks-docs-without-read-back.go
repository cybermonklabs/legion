// This file is the skill-scenario rig's, not Dispatch's: the read-back glue for
// a docs package declaring neither editBatch.readBack nor EditOutcome.Written.
// It omits the step and response member that such a commit does not provide.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// skillScenariosReadBack is outcome as batch.outcome gave it: this commit reads nothing back.
func skillScenariosReadBack(_ editBatch, outcome EditOutcome, _ pmdoc.ValidDocument) (EditOutcome, error) {
	return outcome, nil
}

// SkillScenariosWritten answers false: this commit's edit route answers no `written` member.
func SkillScenariosWritten(EditOutcome) (string, bool) {
	return "", false
}
