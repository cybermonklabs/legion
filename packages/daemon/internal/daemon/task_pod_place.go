package daemon

import (
	"context"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type takenPodPlaces map[string]claim.Agent

func (p takenPodPlaces) slotOf(agent string) claim.Agent {
	if place, taken := p[agent]; taken {
		return place
	}
	return claim.Agent(taskSlotName(agent))
}

type podPlaceUses map[claim.Agent][]store.SavedTaskLaunch

func (w *workflowRuntime) podPlaceUses(ctx context.Context, issue string) (podPlaceUses, error) {
	launches, err := w.bootStore.PodPlaceLaunches(ctx, issue)
	if err != nil {
		return nil, err
	}
	uses := podPlaceUses{}
	for _, launch := range launches {
		place, _ := launch.Claim.Slot()
		uses[place] = append(uses[place], launch)
	}
	return uses, nil
}

func (u podPlaceUses) taken(snapshot dispatch.WorkflowSnapshot) takenPodPlaces {
	taken := takenPodPlaces{}
	for place, launches := range u {
		if agent := launchedTaskAgent(snapshot, launches[0]); agent != "" {
			taken[agent] = place
		}
	}
	return taken
}

func (w *workflowRuntime) readTakenPodPlaces(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (takenPodPlaces, error) {
	uses, err := w.podPlaceUses(ctx, snapshot.Issue)
	return uses.taken(snapshot), err
}

func launchedTaskAgent(snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch) string {
	attempt, found := taskAttemptOf(snapshot, launch.Attempt)
	if !found {
		return ""
	}
	for _, sent := range attempt.Launches {
		if sent.Number == launch.Launch && sent.Agent != "" {
			return taskAgentIdentity(sent.Agent)
		}
	}
	return taskAgentKey(snapshot, attempt)
}

func (w *workflowRuntime) slotForTaskAgent(ctx context.Context, snapshot dispatch.WorkflowSnapshot, agent string) (claim.Agent, error) {
	uses, err := w.podPlaceUses(ctx, snapshot.Issue)
	if err != nil {
		return "", err
	}
	return uses.taken(snapshot).slotOf(agent), nil
}

func launchedTaskReported(snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch) bool {
	attempt, found := taskAttemptOf(snapshot, launch.Attempt)
	return taskLeftPlan(snapshot, launch) || found && (!attempt.Current || attempt.Report != nil && attempt.Report.Status != report.Returned)
}

func (w *workflowRuntime) podPlaceSessionMismatch(ctx context.Context, snapshot dispatch.WorkflowSnapshot, next store.SavedTaskLaunch, agent string) (string, error) {
	place, _ := next.Claim.Slot()
	if !claim.IsPodPlace(place) {
		return "", nil
	}
	uses, err := w.podPlaceUses(ctx, snapshot.Issue)
	if err != nil {
		return "", err
	}
	for _, earlier := range uses[place] {
		if earlier.TaskLaunch == next.TaskLaunch {
			continue
		}
		if had := launchedTaskAgent(snapshot, earlier); had != "" && had != agent {
			return "the session in this place of the pod is the one of another agent, " + had, nil
		}
		break
	}
	return "", nil
}
