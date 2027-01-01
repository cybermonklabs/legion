package daemon

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// trace notes what the architect's claim holds and which of its starts wait.
func (r *judgeRig) trace(what string) {
	r.t.Helper()
	held := r.machine.Claim()
	pending := "none"
	if p := held.Pending; p != nil {
		pending = fmt.Sprintf("%s entry %d task %.40q delivered %t taken %t", p.ID, p.Entry, p.Task, !p.DeliveredAt.IsZero(), !p.ConfirmedAt.IsZero())
	}
	r.note("TRACE %s: state %s, generation %d, stop holds %t, given entry %d, pending %s, starts %v",
		what, held.State, held.Generation, held.StopHolds(), held.GivenEntryOf(claim.RoleArchitect), pending, r.architectStarts())
}

// TestJudgeSeed067 plays the order of random seed 067 and orders made of its parts, with a trace after each event, to
// find the shortest order that loses the step of now and what loses it.
func TestJudgeSeed067(t *testing.T) {
	t.Parallel()
	for _, order := range []string{
		"stop, retry, unheard, step, takes, step, ends-retry, end",
		"stop, retry, step, step, ends-retry, end",
		"stop, retry, step, step, end",
		"stop, retry, step, ends-retry, end",
		"stop, retry, ends-retry, end",
		"stop, retry, step, end",
		"stop, retry, end",
		"stop, retry, step, step, ends-retry",
		"step, step, ends-retry, end",
		"step, ends-retry, end",
		"ends-retry, end",
		"step, end",
		"outbox, end",
		"end",
		"step, step, outbox, end",
		"work, step, end",
	} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			r := newJudgeRig(t)
			r.trace("the start")
			for _, ev := range strings.Split(order, ", ") {
				r.play([]string{ev})
				r.trace(r.events[len(r.events)-1])
			}
			r.rest()
			r.trace("at rest")
			r.judge(order)
		})
	}
}
