package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	moveReason             = "acp_roles moves "
	moveReadTimeout        = 30 * time.Second
	moveAskAfterFailedRead = time.Minute

	moveOpensLine     = "supervise: an update round opens over this issue's pod, whose agents run another way than acp_roles says"
	moveNotNeededLine = "supervise: no agent of this issue's pod runs another way than acp_roles says now; its update round ends with no replacement"
	moveHeldLine      = "supervise: this issue's agents do not move yet: its pod may hold work that origin does not have"
	moveAskedLine     = "supervise: these roles are asked once to push, before their pod is replaced to move them"

	moveAsk = "The daemon must replace the pod that runs this issue's agents, so that they run the way this project's `acp_roles` setting now says. " +
		"The pod holds work that origin may not have, so the daemon waits. " +
		"Push deliverable work to your assigned branch if safe and permitted. If you cannot push work you want to keep there, save it on a new recovery branch from a separate checkout. " +
		"Record the repository, full branch ref and exact commit on the Dispatch task. Then end your turn. The daemon starts you again in this same session."
)

func (s *supervision) movingRoles(ctx context.Context, issue string, group []supervise.Claim, drift runtime.DriftReasons, clock roundClock) ([]claim.Role, bool) {
	if s.plan.agentProgramOf == nil {
		return nil, true
	}
	pods, _ := s.runtime.(runtime.IssuePodPrograms)
	var moving []claim.Role
	known := true
	for _, c := range group {
		if !runsInItsPod(c) {
			continue
		}
		if !supervise.SaidReady(c.State) {
			known = false
			continue
		}
		serves := c.ServedRole()
		if serves == "" && s.planRole != nil {
			row, found, err := s.planRole.of(ctx, issue, c.Role)
			if err != nil {
				s.log.Warn("supervise: read the plan's role of a claim, so whether its agent runs as acp_roles says is unknown",
					"issue", issue, "claim", c.Token, "error", err)
				known = false
				continue
			}
			if found {
				serves = row.PlanRole().Type.ServesAs()
			}
		}
		program := s.plan.agentProgramOf(serves)
		if (program != "") == s.plan.agentRuns.ordered(c.Token, c.Generation) {
			continue
		}
		p := c.Pending
		if s.changedSince(c) || program != "" && p != nil && p.TaskLaunch == nil && !p.Relaunch() {
			known = false
			continue
		}
		if program != "" && c.ServedRole() == "" && !unfinishedTask(c, clock.runs, clock.tasks) {
			continue
		}
		if program != "" && pods != nil && !slices.Contains(drift.Kinds(), runtime.DriftImage) {
			if _, lacks := pods.PodLacksProgram(c.Token, program); lacks {
				continue
			}
		}
		moving = append(moving, c.Role)
	}
	return moving, known
}

func (s *supervision) changedSince(c supervise.Claim) bool {
	m, supervised := s.supervisor.Machine(c.Token)
	if !supervised {
		return false
	}
	deciding, now := m.Deciding() != nil, m.Published()
	return deciding || now.Generation != c.Generation || !supervise.SaidReady(now.State) || !runsInItsPod(now)
}

func (s *supervision) controllerMoves(ctx context.Context, c supervise.Claim) (bool, error) {
	if s.plan.agentProgramOf == nil || !runsInItsPod(c) {
		return false, nil
	}
	runs := s.plan.agentRuns
	ordered := runs.ordered(c.Token, c.Generation)
	if (s.plan.agentProgramOf(claim.RoleController) != "") == ordered ||
		ordered && (!runs.stateTold(c.Token, c.Generation) || runs.owesTurnEnd(c.Token, c.Generation)) {
		return false, nil
	}
	activity, _, err := s.supervisor.store.ClaimActivity(ctx, c.Token, c.Generation)
	return err == nil && !activity.Background, err
}

func moveDrift(moving []claim.Role) runtime.DriftReason {
	names := make([]string, len(moving))
	for i, role := range moving {
		names[i] = string(role)
	}
	return runtime.DriftReason{Kind: runtime.DriftWay, Text: moveReason + strings.Join(names, " and ")}
}

func movesAgents(reasons string) bool {
	return strings.Contains(reasons, runtime.BreakingDrift+moveReason)
}

func movedRoles(reasons string) string {
	_, after, found := strings.Cut(reasons, moveReason)
	if !found {
		return ""
	}
	roles, _, _ := strings.Cut(after, ", ")
	return roles
}

func onlyMoves(reasons string) bool {
	return strings.HasPrefix(reasons, runtime.BreakingDrift+moveReason) && !strings.Contains(reasons, ", ")
}

func (s *supervision) unpushed(ctx context.Context, issue, pod string) (why string, failed bool) {
	reader, ok := s.runtime.(runtime.PodWorkspaceReader)
	if !ok {
		return "this runtime cannot read a pod's workspace", true
	}
	heads, err := s.supervisor.store.MergedHeads(ctx, s.plan.project, issue)
	if err != nil {
		return err.Error(), true
	}
	limited, done := context.WithTimeout(ctx, moveReadTimeout)
	defer done()
	work, err := reader.PodWorkspaceWork(limited, issue, heads)
	switch {
	case err != nil:
		return err.Error(), true
	case work.PodUID != pod:
		return fmt.Sprintf("the workspace read answered for pod %q", work.PodUID), true
	case work.HoldsWork():
		return fmt.Sprintf("origin lacks %d commits of the workspace, and changes not committed: %t", work.Count, work.Changed), false
	}
	return "", false
}

func (s *supervision) holdMove(ctx context.Context, issue string, group []supervise.Claim, round, pod, why string, failed bool, clock roundClock) {
	var members, asking []supervise.Claim
	for _, c := range group {
		if !inRoundPod(c, round) {
			continue
		}
		members = append(members, c)
		if _, asked := s.podUpdateAsked.Load(moveAskKey(round, c.Token)); !asked &&
			memberOf(c, round) && c.UpdateTaskedAt == nil && supervise.SaidReady(c.State) && runsInItsPod(c) {
			asking = append(asking, c)
		}
	}
	s.log.Info(moveHeldLine, "issue", issue, "round", round, "pod", pod, "roles", namesOf(members), "reason", why)
	opened := roundOpenedAt(group, round)
	if len(asking) == 0 || s.plan.enqueue == nil || failed && (opened == nil || clock.now.Sub(*opened) < moveAskAfterFailedRead) {
		return
	}
	rows := make([]record.OutboxPayload, len(asking))
	for i, c := range asking {
		rows[i] = record.UpdateAsk{Role: c.Role, Claim: intake.NamedClaim(c), Round: round, Pod: pod, Text: moveAsk}
	}
	written, err := s.plan.enqueue(ctx, issue, rows...)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: enqueue the ask to push before a pod's agents move; asking again at the next sweep",
				"issue", issue, "round", round, "roles", namesOf(asking), "error", err)
		}
		return
	}
	for _, c := range asking {
		s.podUpdateAsked.Store(moveAskKey(round, c.Token), true)
	}
	if written {
		s.log.Info(moveAskedLine, "issue", issue, "round", round, "pod", pod, "roles", namesOf(asking))
	}
}

func moveAskKey(round string, token claim.Token) string { return round + " " + string(token) }
