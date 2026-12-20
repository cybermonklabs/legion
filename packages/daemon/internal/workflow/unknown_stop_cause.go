package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// unknownStopEpisodeSource marks an unknown stop episode by issue, task and episode, whatever its
// generation, beside the generation-specific mark of record.UnknownStopSource.
const unknownStopEpisodeSource = "unknown-stop-episode"

// tellUnknownStops reports every stored unknown stop episode in the project, including old
// generations, issues outside the workflow, and a legacy row held with an unknown cause. Each
// episode, by issue, task and stop episode, is told once: the generation-independent mark guards
// the episode across a deleted source plan, the generation-specific marks are the ones a new
// CarryPlan copies, and the marks and the notice commit together. A forgotten processed_events
// mark lets its episode be told again.
func (e *Engine) tellUnknownStops(ctx context.Context, tx pgx.Tx) error {
	tasks, err := e.store.UnknownStoppedTasks(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	for first := 0; first < len(tasks); {
		last := first + 1
		for last < len(tasks) && tasks[last].Issue == tasks[first].Issue && tasks[last].Task == tasks[first].Task &&
			tasks[last].StopCauseEpisode == tasks[first].StopCauseEpisode {
			last++
		}
		for _, task := range tasks[first:last] {
			if task.State != record.TaskStopped && task.State != record.TaskHeld || task.StopCause != record.StopUnknown || task.StopCauseEpisode <= 0 {
				return fmt.Errorf("unknown stop inventory returned invalid task %s of %s generation %d: state %s, cause %q, episode %d",
					task.Task, task.Issue, task.Generation, task.State, task.StopCause, task.StopCauseEpisode)
			}
		}
		episode := tasks[first]
		episodeKey := fmt.Sprintf("%s:%s:%d", episode.Issue, episode.Task, episode.StopCauseEpisode)
		freshEpisode, err := e.store.MarkProcessed(ctx, tx, unknownStopEpisodeSource, episodeKey)
		if err != nil {
			return err
		}
		alreadyTold := !freshEpisode
		for _, task := range tasks[first:last] {
			fresh, err := e.store.MarkProcessed(ctx, tx, record.UnknownStopSource, record.UnknownStopEvent(task))
			if err != nil {
				return err
			}
			alreadyTold = alreadyTold || !fresh
		}
		task := tasks[last-1]
		first = last
		if alreadyTold {
			continue
		}
		reason := fmt.Sprintf("task %s of %s generation %d has an unknown stop cause: its cause was not recorded or is no longer trusted. Inspect its current plan and stop before restarting it.",
			task.Task, task.Issue, task.Generation)
		if err := e.enqueue(ctx, tx, task.Issue, record.ControllerNotice{Kind: "task-stopped", Reason: reason}); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a task has an unknown stop cause", "issue", task.Issue, "generation", task.Generation,
			"task", task.Task, "episode", task.StopCauseEpisode, "reason", "the cause was not recorded or is no longer trusted")
	}
	return nil
}
