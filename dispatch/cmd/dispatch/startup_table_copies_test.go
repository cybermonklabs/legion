package main

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/roles"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// The rows borrow two declared jobs of the worker, since the gate asks only whether the process may
// run the job that it is given.
//
// Control: a gate that does not read TableCopiesOff starts both jobs in the second row.
func TestTheTableCopiesSettingTurnsEveryCopysJobOff(t *testing.T) {
	t.Parallel()
	copies := []jobID{jobRefsFormsReconciliation, jobIssueAskRepair}
	names := []string{jobs[jobRefsFormsReconciliation].name, jobs[jobIssueAskRepair].name}
	for _, tc := range []struct {
		name string
		set  roles.Set
		off  bool
		want []string
	}{
		{name: "a worker with the copies on", set: workerRole, want: names},
		{name: "a worker with the copies off", set: workerRole, off: true},
		{name: "an API process with the copies on", set: apiRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := &startupState{ctx: t.Context(), runner: jobRunner{roles: tc.set}, boot: bootConfig{}}
			state.boot.TableCopiesOff = tc.off
			ran := make(chan string, len(copies))
			for _, id := range copies {
				state.startTableCopy(id, func() { ran <- jobs[id].name })
			}
			if !slices.Equal(state.runner.started, tc.want) {
				t.Errorf("the process started %q, want %q", state.runner.started, tc.want)
			}
			for range state.runner.started {
				testwait.Receive(t, "the started job to run", ran)
			}
		})
	}
}
