package waysback

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const (
	doneByChecks = 20261201223437
	treeRun      = 20261204000400
)

type recordedVersion struct {
	Version   int
	AppliedAt time.Time
}

// step is one migration the runner takes back, in the order it runs.
type step struct {
	Migration migrations.Migration
	// WayBack is the SQL the step runs, its begin and commit taken off; "" for a migration that
	// carries no way back.
	WayBack string
	// Refusal says why the step cannot run; "" where it can.
	Refusal string
}

func selectSteps(recorded []recordedVersion, target []int, newer []migrations.Migration) ([]step, []string) {
	return nil, nil
}
