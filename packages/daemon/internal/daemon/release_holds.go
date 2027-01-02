package daemon

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// runsInItsPod says that the process of a claim lives in the pod its claim records.
func runsInItsPod(c supervise.Claim) bool {
	return c.Locator != nil && !c.RunsNothing() && c.ProcessEndedAt().IsZero()
}

// unfinishedTask says that the started agent of a claim, alive in the place its claim records, has begun a
// task that has not ended. It holds a project release's stop of the claim, and no time bound ends that
// hold: the claim is free when the task ends (Dispatch took its report, another attempt replaced it, or
// it left the plan), when the agent's process exits, or when a stop ends the claim. An agent idle between
// turns or in a declared wait keeps its task; an agent whose report Dispatch took holds nothing, though
// its process stays.
//
// The agent of a role that uses the plugin has begun the task its pending delivery carries: that delivery
// stays from turn to turn until Dispatch takes the report (supervise's settle keeps a task launch's
// delivery). The agent the launcher runs holds no such delivery, since its task comes by command;
// taskwayRuns.unfinishedTask says what it has begun. For both, whether the task ended is what the task
// reconcile last read of Dispatch's attempt (taskEnds).
func unfinishedTask(c supervise.Claim, runs *taskwayRuns, ends *taskEnds) bool {
	if !runsInItsPod(c) {
		return false
	}
	if runs.ordered(c.Token, c.Generation) {
		return runs.unfinishedTask(c, ends)
	}
	p := c.Pending
	return p != nil && p.TaskLaunch != nil && p.Begun() && !ends.ended(*p.TaskLaunch)
}

// backgroundHold is the background work that the last activity report of a role that uses the plugin
// names. A report that has not come holds nothing: only work that a report names holds the pod, so a
// role whose plugin never reports after a turn keeps no pod without limit.
type backgroundHold struct {
	running map[string][]string
}

func (h backgroundHold) holds() bool {
	return len(h.running) > 0
}

func (h backgroundHold) attributes() []any {
	if len(h.running) == 0 {
		return nil
	}
	return []any{"background", h.running}
}

func (h backgroundHold) refusal() string {
	named := make([]string, 0, len(h.running))
	for _, label := range slices.Sorted(maps.Keys(h.running)) {
		named = append(named, fmt.Sprintf("%s reports background work (%s)", label, strings.Join(h.running[label], ", ")))
	}
	return strings.Join(named, "; ")
}

// weigh holds the pod for the background work that the claim's last report names, also where a turn
// started after that report: a turn ends no job that the report named.
func (h *backgroundHold) weigh(c supervise.Claim) {
	if c.RunsNothing() || c.ActivityAt.IsZero() || !c.ActivityBackground {
		return
	}
	if h.running == nil {
		h.running = map[string][]string{}
	}
	h.running[roundClaimName(c.Role, c.Token)] = c.ActivityKinds
}

func roundClaimName(role claim.Role, token claim.Token) string {
	return string(role) + " " + string(token)
}

func readError(failed error) string {
	return farSideQuoted(failed.Error())
}

func recordedRepositoryOf(read func(ctx context.Context, key string) (*record.Issue, error)) func(context.Context, string) (string, error) {
	return func(ctx context.Context, issue string) (string, error) {
		recorded, err := read(ctx, issue)
		if err != nil || recorded == nil {
			return "", err
		}
		return recorded.Repo, nil
	}
}
