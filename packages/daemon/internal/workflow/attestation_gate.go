package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TaskAttested(stored *record.StoredPlan, task string, evidence []record.Attestation) bool {
	return taskAttested(stored, task, evidence)
}
