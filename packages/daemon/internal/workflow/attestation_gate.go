package workflow

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TaskAttested(stored *record.StoredPlan, task string, evidence []record.Attestation, onMain map[string]bool) bool {
	return taskAttested(stored, task, evidence, onMain)
}
