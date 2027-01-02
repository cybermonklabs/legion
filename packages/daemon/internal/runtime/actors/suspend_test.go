package actors

import (
	"slices"
	"testing"
)

// An issue actor is held from a suspend while an agent in it has an open declared wait for its own
// job, and only then: a wait whose own_job is false or not known, or one that ended, lets the actor
// suspend. The read of the waits is the daemon's (Options.OwnJobWaits); the waits below stand in for
// what that read reads, so the test holds the runtime to the seam, not to the read.
//
// Control: make SuspendHold ignore OwnJobWaits, and the actor whose agent waits for its own job is
// not held.
func TestAnIssueActorIsHeldFromASuspendWhileAnAgentWaitsForItsOwnJob(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	type wait struct {
		issue   string
		ownJob  *bool
		current bool
	}
	waits := []wait{
		{issue: "LEGION-301", ownJob: &yes, current: true},
		{issue: "LEGION-302", ownJob: &no, current: true},
		{issue: "LEGION-303", ownJob: nil, current: true},
		{issue: "LEGION-304", ownJob: &yes, current: false},
	}
	read := func(issue string) bool {
		return slices.ContainsFunc(waits, func(w wait) bool {
			return w.issue == issue && w.current && w.ownJob != nil && *w.ownJob
		})
	}
	g := newRig(t, func(o *Options) { o.OwnJobWaits = read })
	for issue, want := range map[string]string{
		"LEGION-301": HoldOwnJob, // an open wait for the agent's own job
		"LEGION-302": "",         // an open wait on something else, such as CI
		"LEGION-303": "",         // an open wait that does not say whether the job is the agent's own
		"LEGION-304": "",         // a wait for the agent's own job that ended
		"LEGION-305": "",         // no wait
	} {
		if got := g.r.SuspendHold(issue); got != want {
			t.Errorf("SuspendHold(%s) = %q, want %q", issue, got, want)
		}
	}

	waits[0].current = false
	if got := g.r.SuspendHold("LEGION-301"); got != "" {
		t.Errorf("SuspendHold(LEGION-301) once the daemon ended its wait = %q, want none: the actor may suspend", got)
	}

	if got := newRig(t, func(o *Options) { o.OwnJobWaits = nil }).r.SuspendHold("LEGION-301"); got != HoldNoOwnJobRead {
		t.Errorf("SuspendHold of a runtime with no read of own-job waits = %q, want %q: no actor suspends before the daemon can tell",
			got, HoldNoOwnJobRead)
	}
}
