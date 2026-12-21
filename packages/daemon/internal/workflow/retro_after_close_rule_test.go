package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Once a run starts, a Dispatch close does not retire its obligation to run a retro.
func TestACloseOfARunThatStartedOwesItsRetro(t *testing.T) {
	t.Parallel()
	closes := []struct {
		name string
		key  string
		run  uint64
		// root says whether key is the tree's root, which lingers at its close.
		root  bool
		setup func(t *testing.T, r *retroRig)
		close func(t *testing.T, r *retroRig)
	}{
		{name: "a child in implementing, Dispatch done from a session", key: "LEGION-209", run: 3,
			setup: func(t *testing.T, r *retroRig) {
				r.root(t, phase.Implementing)
				r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
				r.runTo(t, "LEGION-209", phase.Implementing)
				r.seedOwner(t)
			},
			close: func(t *testing.T, r *retroRig) { r.owner(t, "LEGION-209", "done") }},
		{name: "a child in testing, a person's done", key: "LEGION-209", run: 3,
			setup: func(t *testing.T, r *retroRig) {
				r.root(t, phase.Implementing)
				r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
				r.runTo(t, "LEGION-209", phase.Testing)
			},
			close: func(t *testing.T, r *retroRig) { r.person(t, "LEGION-209", "done") }},
		{name: "a running root after its first phase, a person's done", key: "LEGION-208", run: 1, root: true,
			setup: func(t *testing.T, r *retroRig) {
				r.root(t, phase.Admitted)
				r.runTo(t, "LEGION-208", phase.Implementing)
			},
			close: func(t *testing.T, r *retroRig) { r.person(t, "LEGION-208", "done") }},
	}
	for _, c := range closes {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			c.setup(t, r)
			mark := r.mark(t)
			c.close(t, r)
			if c.root {
				lingering(t, r.pool, c.key)
			} else {
				issueStandsIn(t, r.pool, c.key, phase.Done)
			}
			assertRetroOwed(t, r.pool, c.key, c.run, mark)
		})
	}
}
