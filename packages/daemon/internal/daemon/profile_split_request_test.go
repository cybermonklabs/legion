package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A relaunch on another role profile, from a legacy transcript to a rebuilt one, ends the
// planner's run and opens another attempt of its step, a record of its own (workflow's
// splitAtProfile). The planner's task its claim held and the relaunch sends again names that new
// record as its request, not the ended one (the daemon's taskText, withOpenRunRequest), and the
// planner then completes its step. Its control is b8b6392b, where the task sent again names the
// ended record.
func TestATaskResentAfterAProfileSplitNamesTheNewRun(t *testing.T) {
	t.Parallel()
	r := newProfileRig(t, map[claim.Role]runtime.Backend{claim.RolePlanner: runtime.BackendClaude})
	planner := r.worker(claim.RolePlanner)
	first := lastLaunch(t, r.rt, planner.token).Generation
	planner.take()
	r.restartWith(func() { r.asLegacyTranscript(planner.token, first) })
	planner.exit(true)
	planner.relaunched()
	resent := planner.take()
	var ended, opened string
	r.waitSteps("both records of the split planner's step", func(read stepRecordsRead) error {
		ended, opened = read.find("step", 1, 1).ID, read.find("step", 1, 2).ID
		if ended == "" || opened == "" {
			return errors.New("the split's records are not written yet")
		}
		return nil
	})
	if strings.Count(resent.Message, "request id is") != 1 || !strings.Contains(resent.Message, "Your request id is `step/"+opened+"`") {
		t.Fatalf("the planner's task sent again after the split = %q, want it to name once the new record, step/%s, not the ended one, step/%s",
			resent.Message, opened, ended)
	}
	r.finish(planner, "plan", plannedRound, phase.Implementing)
}
