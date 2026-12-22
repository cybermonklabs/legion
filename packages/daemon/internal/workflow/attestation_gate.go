package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TaskAttested is taskAttested itself, this package's attestation-validity predicate: task of
// stored's run is attested where each attester that reads it, and each input such an attester reads
// beside it, holds a passing certificate of every attesting step at that input's passed head
// (attesterCovered). The daemon decides with the workflow core's own predicate. It is exported for
// tasks.sh's live proof, which asks it of a's commit directly (joined-merge-gated) and of one
// certificate in a fixture of its own (joined-post-fix-unattested).
func TaskAttested(stored *record.StoredPlan, task string, evidence []record.Attestation) bool {
	return taskAttested(stored, task, evidence)
}
