package supervise

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const diedWords = "the process died"

func firstJudgement(c Claim, observation runtime.Observation) string {
	e := c.EndedWork
	switch {
	case observation.Displaced:
		return endDisplaced
	case c.judgedDeath() && e.Died && e.Generation == c.Generation:
		return e.Cause
	case c.judgedDeath():
		return diedWords
	case observation.EndReading == runtime.PodEndNotOurs || c.recordedFromOutside():
		return endFromOutside
	case c.recordedDisplaced():
		return endDisplaced
	}
	return endDied(observation)
}

func storedJudgement(c Claim, generation uint64) string {
	e, ours := c.EndedWork, c.EndedWork.Generation == generation
	switch {
	case c.Generation != generation:
	case ours && e.Displaced:
		return endDisplaced
	case ours && e.FromOutside:
		return endFromOutside
	case ours && e.Died:
		return e.Cause
	case c.DeathCharged:
		return diedWords
	}
	return ""
}

func (w *outsideWalk) check() {
	w.t.Helper()
	h := w.h
	c, stored := h.claim(), h.store.load(h.token)
	budgets, storedBudgets := beyond(c.Budgets, w.base), beyond(stored.Budgets, w.base)
	if w.reads > 0 || w.sweeps > 0 {
	}
	if w.alive && !w.closing && c.Generation != w.generation {
		w.fail("a launch replaced the process a running verdict found running, want no launch to let it go for the death that verdict ended")
	}
	if c.State == StateQueued || c.Generation != w.generation || c.Locator == nil {
		w.alive = false
	}
	if w.alive || w.closing {
	}
	switch {
	case !w.lost && !w.diedFirst && (budgets != Budgets{} || storedBudgets != Budgets{}):
		w.fail("the claim carries budgets %+v (%+v stored), want nothing charged for an end from outside the pod or a displacement that no restart lost the record of",
			c.Budgets, stored.Budgets)
	case !atMostDeaths(budgets, w.judged) || !atMostDeaths(storedBudgets, w.judged):
		w.fail("the claim carries budgets %+v (%+v stored), want at most %d deaths and a launch failure for each",
			c.Budgets, stored.Budgets, w.judged)
	case c.Generation == w.generation && c.Locator != nil &&
		(w.judgedCause == endDisplaced && !c.recordedDisplaced() || w.judgedCause == endFromOutside && !c.recordedFromOutside()):
	}
	switch {
	case w.earlierCause == "":
	}
	if c.Generation == w.generation {
		w.outside = c.decidedFromOutside()
	}
	if wrong := cmp.Or(notHeld(h, w.task), w.turnEnd.see(h), outsideEndQueued(h), w.deathStands(), w.displacementStands(),
		deathUnjudged(h, w.ended)); wrong != "" {
		w.fail("%s", wrong)
	}
}

func (w *outsideWalk) toldOutlived(text string) string {
	for _, cause := range w.outlived {
		if strings.Contains(text, cause) {
			return cause
		}
	}
	return ""
}

func beyond(b, base Budgets) Budgets {
	return Budgets{LaunchFailures: b.LaunchFailures - base.LaunchFailures, Deaths: b.Deaths - base.Deaths}
}

func (w *outsideWalk) deathStands() string {
	held, lines := w.death, continuedLines(w.h)
	logged := lines > w.continued
	w.continued = lines
	switch c := w.h.claim(); {
	case c.Generation != w.generation:
		w.relaunchedDeath = w.relaunchedDeath || w.death
		w.death = false
	case c.Locator == nil:
		w.death = false
	case c.judgedDeath():
		w.death = true
	}
	switch {
	case held && logged:
		return "the claim logged a line of an end from outside its pod continued charged nothing over the death died judged first, want none"
	case !w.death:
		return ""
	}
	return deathRetyped(w.h, w.generation)
}

func (w *outsideWalk) displacementStands() string {
	switch c := w.h.claim(); {
	case c.Generation != w.generation:
		w.relaunchedDisplacement = w.relaunchedDisplacement || w.displacement
		w.displacement = false
	case c.Locator == nil:
		w.displacement = false
	case c.recordedDisplaced():
		if !w.displacement {
			w.dying = len(w.h.logs.lines(diedLine, "claim="+string(w.h.token)))
		}
		w.displacement = true
	}
	if !w.displacement {
		return ""
	}
	return displacementRejudged(w.h, w.generation, w.dying)
}

func displacementRejudged(h *harness, generation uint64, dying int) string {
	v := h.m.view.Load()
	switch c := v.Claim; {
	case c.Generation != generation || c.Locator == nil:
	case len(h.logs.lines(diedLine, "claim="+string(h.token))) > dying:
		return "a report of the displaced process reached died, want each later report taken as that displacement"
	case !c.recordedDisplaced() || c.judgedDeath():
		return fmt.Sprintf("the claim reads deathCharged=%v over the record %+v, want displaced's record of the launch it judged first, never a death",
			c.DeathCharged, c.EndedWork)
	case v.place != nil && v.place.Queue() != wakepace.Second:
		return "the claim holds the displacement displaced judged first and its paced wake waits in the pacing's first queue, want the second: a displacement charges no death"
	}
	return ""
}

func atMostDeaths(b Budgets, n int) bool {
	return b == Budgets{LaunchFailures: b.LaunchFailures, Deaths: b.Deaths} && b.LaunchFailures <= n && b.Deaths <= n
}
