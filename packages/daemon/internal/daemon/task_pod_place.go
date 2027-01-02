package daemon

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const freePodPlaces = 16

var (
	errPodPlacesBusy  = errors.New("each free place of the issue's pod has an agent whose task is not over")
	errIssuePodStarts = errors.New("a launch builds the issue's pod, and the slots of that pod are not known yet")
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
	slot := uses.taken(snapshot).slotOf(agent)
	pods, ok := w.outbox.supervisor.deps.Runtime.(runtime.IssuePodSlots)
	if !ok {
		return slot, nil
	}
	built, building := pods.IssuePodSlots(snapshot.Issue)
	if building && !claim.IsPodPlace(slot) && !slices.Contains(claim.Roles, claim.Role(slot)) {
		return "", errIssuePodStarts
	}
	places := slices.DeleteFunc(slices.Clone(built), func(name claim.Agent) bool { return !claim.IsPodPlace(name) })
	if len(places) == 0 || slices.Contains(built, slot) {
		return slot, nil
	}
	if unused := slices.IndexFunc(places, func(place claim.Agent) bool { return len(uses[place]) == 0 }); unused >= 0 {
		return places[unused], nil
	}
	return w.leftPodPlace(ctx, snapshot, places, uses)
}

func (w *workflowRuntime) leftPodPlace(ctx context.Context, snapshot dispatch.WorkflowSnapshot, places []claim.Agent, uses podPlaceUses) (claim.Agent, error) {
	claims, err := w.bootStore.IssueClaims(ctx, w.projectID, snapshot.Issue)
	if err != nil {
		return "", err
	}
	planned := plannedTaskAgents(snapshot)
	var left claim.Agent
	for _, c := range claims {
		place, _ := c.Token.Slot()
		if !slices.Contains(places, place) || !mayLeavePodPlace(c) ||
			slices.ContainsFunc(uses[place], func(l store.SavedTaskLaunch) bool { return !launchedTaskReported(snapshot, l) }) {
			continue
		}
		had := launchedTaskAgent(snapshot, uses[place][0])
		if had == "" {
			continue
		}
		if _, returns := planned[had]; !returns {
			return place, nil
		}
		left = cmp.Or(left, place)
	}
	if left == "" {
		return "", errPodPlacesBusy
	}
	return left, nil
}

func mayLeavePodPlace(c supervise.Claim) bool {
	if c.Pending != nil || c.StopHolds() || supervise.ClaimOver(&c) {
		return false
	}
	return c.State == supervise.StateReady || c.State == supervise.StateIdle || c.State == supervise.StateQueued && !c.ProcessEndedAt().IsZero()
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
