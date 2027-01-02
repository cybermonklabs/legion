package daemon

import (
	"time"
)

func (r *ownerStepsRig) reattach(c *stepClaimant) {
	t := r.t
	t.Helper()
	launch := lastLaunch(t, r.rt, c.token)
	if file := "/sessions/" + c.session + ".jsonl"; launch.ResumeSessionFile != file {
		t.Fatalf("the daemon launched %s again with the session file %q, want a resume of %s, its own session's", c.token, launch.ResumeSessionFile, file)
	}
	c.attach(launch)
}

const productionOutboxSweep = 100 * time.Millisecond
