package supervise

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestTheTextOfAStartIsTheTextOfItsTaskNow(t *testing.T) {
	t.Parallel()
	const ordered, now = "implement the plan as it was ordered", "implement the plan as it is now"
	step := StartTask{Task: ordered, Phase: phase.Implementing, Generation: 1, PlanTask: "a"}
	with := func(change func(*StartTask)) StartTask {
		task := step
		change(&task)
		return task
	}
	for name, tc := range map[string]struct {
		task    StartTask
		left    bool
		check   bool
		fails   bool
		asked   int
		want    string
		refused bool
	}{
		"the task of a step": {task: step, asked: 1, want: now},
		"the retro of a run that is closed, which names no phase": {
			task: with(func(s *StartTask) { s.Phase, s.RetroRun = "", 1 }), asked: 1, want: now},
		"a start of no phase":                  {task: with(func(s *StartTask) { s.Phase = "" }), want: ordered},
		"a start of no run":                    {task: with(func(s *StartTask) { s.Generation = 0 }), want: ordered},
		"a check alone composes no text":       {task: step, check: true, want: ordered},
		"a text that cannot be read":           {task: step, fails: true, asked: 1, refused: true},
		"a step that its issue has left since": {task: step, left: true, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			var asked []StartTask
			h.deps.StepStands = func(context.Context, Claim, StartTask) (bool, error) { return !tc.left, nil }
			h.deps.TaskText = func(_ context.Context, _ Claim, task StartTask) (string, error) {
				asked = append(asked, task)
				if tc.fails {
					return "", errBoom
				}
				return now, nil
			}
			c := queuedClaim()
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)

			task, why, err := h.m.StartTaskHolds(h.ctx, tc.task, !tc.check)

			if len(asked) != tc.asked {
				t.Fatalf("the text was asked for %d times, want %d", len(asked), tc.asked)
			}
			if tc.refused {
				if (err != nil) != tc.fails || (why != "") != tc.left || task.Task != "" {
					t.Fatalf("the start answered %q, %q, %v; want no text, and why there is none", task.Task, why, err)
				}
				return
			}
			if err != nil || why != "" || task.Task != tc.want {
				t.Fatalf("the start answered %q, %q, %v; want %q", task.Task, why, err, tc.want)
			}
		})
	}
}
