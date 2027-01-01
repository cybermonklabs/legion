package core

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func IssueDaemonText(record, key string) string {
	return fmt.Sprintf(
		"a Legion daemon writes %s of %s: the session %s, on a credential that acts for no person or on the daemon's own broker token, which holds %s and proves that session, or the session legion-daemon:<P> of another project's daemon whose broker token holds %s, names P and proves that session",
		record, key, LegionDaemonSessionOf(key), model.ScopeLegionStatus, model.ScopeLegionStatus)
}

// RecordStepRating is the Record of the rating routes. A credential that proves no session and acts
// for no person, such as the shared token, still writes a step's rating and reason, so its refusal
// names that path (IssueDaemonText). Every other daemon record needs a credential that proves the
// daemon session (the record handlers' requireDaemonRecordProof), and its refusal says so
// (ProvenDaemonRecordText).
const RecordStepRating = "a step rating"

// RecordStep is the Record of the step, commit-set and experiment routes.
const RecordStep = "a step record"

func ProvenDaemonRecordText(record, key string) string {
	switch record {
	case RecordStepRating:
		return "only " + IssueDaemonText(record, key)
	case RecordStep:
		return ProvenStepWriterText(key)
	}
	return fmt.Sprintf(
		"to write %s of %s, use a broker token with the %s scope that proves %s, or proves legion-daemon:<P> and names project P.",
		record, key, model.ScopeLegionStatus, LegionDaemonSessionOf(key))
}

func ProvenStepWriterText(key string) string {
	return fmt.Sprintf(
		"to write a daemon step record of %s, the credential must prove the daemon session and hold the %s scope. "+
			"Use a credential that proves %s, or a broker token that proves legion-daemon:<P> and names project P.",
		key, model.ScopeLegionStatus, LegionDaemonSessionOf(key))
}
