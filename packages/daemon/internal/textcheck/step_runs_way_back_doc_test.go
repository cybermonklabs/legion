package textcheck

// This test reads the embedded migration header and the canonical procedure's actual SQL fence.
//ci:reads docs/rollbacks/20261207052831_step_runs.md wayBackBlockOfPage reads the canonical procedure through shippedText for TestTheStepRunsWayBackIsOneTextInTheHeaderAndTheRollbackFile
//ci:reads packages/daemon/internal/store/migrations/20261207052831_step_runs.up.sql migrations.WayBack reads its embedded header for TestTheStepRunsWayBackIsOneTextInTheHeaderAndTheRollbackFile

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The way back of the release that stores one row for each run of a step stands in two files: the
// header of store migration 20261207052831_step_runs, which ships the block with the migration,
// and a fenced block of the migration's rollback file, docs/rollbacks/20261207052831_step_runs.md,
// under "Rolling back the release that stores one row for each run of a step", which is where an
// operator reads it at a rollback. This test holds the rollback file's block to the header's.
const (
	// stepRunsVersion is the migration whose header carries the block.
	stepRunsVersion = 20261207052831
	// stepRunsWayBackSection is the heading of the rollback file's section that gives the way back.
	stepRunsWayBackSection = "Rolling back the release that stores one row for each run of a step"
	// stepRunsWayBackMark is the line that deletes the migration's version row, which no other
	// rollback's block carries.
	stepRunsWayBackMark = "delete from schema_version where version = 20261207052831;"
)

// The rollback file's way back of the release that stores one row for each run of a step is the
// block the migration's header carries, line for line. An edit to either side alone fails here: a
// line changed in the rollback file and not in the header would otherwise never reach the test
// that runs the header's block.
func TestTheStepRunsWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	const page = "docs/rollbacks/20261207052831_step_runs.md"
	const name = "the header of 20261207052831_step_runs.up.sql"
	header, err := migrations.WayBack(stepRunsVersion)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	guide := wayBackBlockOfPage(t, page, stepRunsWayBackSection, stepRunsWayBackMark)
	if header != guide {
		t.Errorf("%s and %s's way back disagree: %s; the store tests run the header and the operator the rollback file",
			name, page, kubernetesFirstDifference(strings.Split(header, "\n"), strings.Split(guide, "\n")))
	}
}
