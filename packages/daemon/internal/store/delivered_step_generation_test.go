package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestADeliveredStepWithoutAPlanRecoversOnlyARunWithoutAGeneration(t *testing.T) {
	t.Parallel()
	const issue, commit = "LEGION-72", "1111111111111111111111111111111111111111"
	started := time.Unix(1, 0).UTC()
	ended := started.Add(time.Second)
	for _, tc := range []struct {
		name       string
		generation int64
		refused    bool
	}{
		{name: "the daemon's run has no generation"},
		{name: "the daemon's run has the generation 1", generation: 1, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := LegacyTaskRun{Generation: tc.generation, Task: "default", BlockID: "b-default", Kind: "step", Place: 1, Starts: 1,
				Claim: "legion-legion-72-implementer", Role: string(claim.RoleImplementer), State: "ended", StartedAt: &started, EndCommit: commit}
			step := report.StepRecord{ID: run.ID(issue), Issue: issue, Task: run.Task, Step: run.Place, Kind: run.Kind, Role: run.Role,
				Agent: run.Claim, StartedAt: &started, EndedAt: &ended, Result: "passed", EndCommit: new(commit)}
			got, err := LegacyTaskSource{Runs: []LegacyTaskRun{run}}.WithDeliveredWork(issue, 2,
				func(task, _ string) string { return task }, func() ([]report.StepRecord, error) { return []report.StepRecord{step}, nil }, nil, nil)
			if tc.refused {
				if !errors.Is(err, ErrRetainedTaskInput) || !strings.Contains(err.Error(), "does not match the retained run") {
					t.Fatalf("a step without a generation beside a run of generation %d gives error %v, want a refusal of the mismatch", tc.generation, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if kept := got.Runs[0].Record; kept.Result != "passed" || kept.EndCommit != commit {
				t.Fatalf("the run keeps result %q at %q, want the delivered pass at %s", kept.Result, kept.EndCommit, commit)
			}
		})
	}
}
