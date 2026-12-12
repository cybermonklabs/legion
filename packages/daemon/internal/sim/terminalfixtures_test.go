package sim_test

import (
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim"
)

// The recorded gap from the last segment to ACME-2's close is its queue wait. A changed queue
// moves that close. Counting the same gap again would keep the close at 11:05 after an earlier
// merge.
func TestAQueueMergeMovesTheWorkedStagesClose(t *testing.T) {
	t.Parallel()
	w := readFixture(t, filepath.Join(windowsDir, "merge-queue.json"))
	got, err := sim.Run(w, sim.Options{Admission: "main", Merge: "github-queue", Priority: "priority-first", Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if done := got.Issues["ACME-2"].Done.Format("15:04:05.999"); done != "11:00:43.5" {
		t.Errorf("ACME-2 closes at %s; want its modelled queue merge at 11:00:43.5", done)
	}
}
