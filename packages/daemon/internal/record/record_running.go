package record

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

type RunningStep struct {
	Task            string
	Place           TaskPlace
	At              TaskPlace
	Role            claim.Role
	Phase           phase.Phase
	Agent           claim.Agent
	RunsAsAgent     claim.Agent
	Held            bool
	AgentWaitEffect int64
}

func RunningOf(stands PhaseCopy, planned bool, rows []pods.RunningRow) []RunningStep {
	if !standsAtStep(PlacedAtOf(stands.Phase, stands.Hold)) {
		return nil
	}
	if !planned {
		at := StandsAtOf(stands.Phase, stands.Hold)
		place, _ := PlaceOn(phase.Order, at)
		role := PlaceRoleAt(TodaysSteps, place)
		if role == "" {
			return nil
		}
		agent, claimAgent := PlaceAgents(PlanStep{}, false, role)
		return []RunningStep{{Task: plan.DefaultTask, Place: place, At: place, Role: role, Phase: at, Agent: agent, RunsAsAgent: claimAgent}}
	}
	beforeRetro := HeldForOf(stands.Phase, stands.Hold, HoldForChildren)
	var steps []RunningStep
	for _, row := range rows {
		if beforeRetro && row.Kind == PlaceMerge {
			row.Kind = PlaceRetro
		}
		step := stepOfRow(row)
		step.Held = row.Held
		steps = append(steps, step)
	}
	return steps
}

func standsAtStep(p phase.Phase) bool {
	return slices.Contains(stepPhases, p)
}

func stepOfRow(row pods.RunningRow) RunningStep {
	place := TaskPlace{Kind: row.Kind, Position: row.Position}
	step := RunningStep{Task: row.Task, Place: place, At: place, AgentWaitEffect: row.AgentWaitEffect}
	switch row.Kind {
	case PlaceRetro:
		step.Phase = phase.Retro
	case PlaceMerge:
		step.Phase = phase.Merging
	default:
		step.At.Position = row.At
		step.Phase = plan.RunsAs(cmp.Or(row.Lead, row.Role))
	}
	step.Role = PlaceRole(row.Kind, PlanStep{Role: row.Role, AgentKey: row.Key})
	if row.Kind == PlaceRetro && row.Role == "" {
		return step
	}
	step.Agent, step.RunsAsAgent = PlaceAgents(PlanStep{Task: row.Task, Position: row.At, Role: row.Role, AgentKey: row.Key, Agent: claim.Agent(row.Agent),
		OfAnotherRole: row.OfAnotherRole}, row.Role != "" && row.Kind != PlaceMerge, step.Role)
	return step
}

func PlaceAgent(step PlanStep, planned bool, role claim.Role) claim.Agent {
	if planned {
		return step.AgentName()
	}
	return claim.Agent(role)
}

func PlaceAgents(step PlanStep, planned bool, role claim.Role) (agent, claimAgent claim.Agent) {
	agent = PlaceAgent(step, planned, role)
	if !planned || agent == "" || !step.OfAnotherRole {
		return agent, agent
	}
	return agent, claim.RoleAgentName(claim.Role(step.Role))
}

func StepRunClaim(project, issue string, role claim.Role, step PlanStep, planned bool) (claim.Token, error) {
	project, err := claim.ProjectToken(project)
	if err != nil {
		return "", err
	}
	if _, agent := PlaceAgents(step, planned, role); planned && agent != "" {
		return claim.AgentToken(project, issue, agent)
	}
	return claim.NewToken(project, issue, role)
}

func EntryWorker(project, issue string, generation uint64, role claim.Role, entry Run, placeStep func() (PlanStep, bool)) (claim.Token, error) {
	if entry.Ref.Generation() == generation {
		if worker, ours := entry.ClaimOf(project); ours {
			return worker, nil
		}
	}
	step, planned := placeStep()
	return StepRunClaim(project, issue, role, step, planned)
}

func IssueStanding(key string, s pods.StepStanding) Issue {
	stands := PhaseCopy{Phase: s.Phase}
	if s.HeldFrom != "" {
		stands.Hold = &Hold{From: s.HeldFrom}
	}
	return Issue{Key: key, Running: RunningOf(stands, s.Planned, s.Running)}
}

func (i Issue) RunningAt(p phase.Phase) []RunningStep {
	var at []RunningStep
	for _, step := range i.Running {
		if step.Phase == p {
			at = append(at, step)
		}
	}
	return at
}

func (i Issue) RunsAt(p phase.Phase, role claim.Role) bool {
	for _, step := range i.Running {
		if step.Phase == p && step.Role == role {
			return true
		}
	}
	return false
}

func (i Issue) RolesAt(p phase.Phase) []claim.Role {
	var roles []claim.Role
	for _, step := range i.Running {
		if step.Phase == p && !slices.Contains(roles, step.Role) {
			roles = append(roles, step.Role)
		}
	}
	return roles
}

func PlaceRole(kind string, step PlanStep) claim.Role {
	switch kind {
	case PlaceMerge:
		return claim.RoleMerger
	case PlaceRetro:
		return claim.RoleImplementer
	case PlaceStep:
		if step.PlanAgent().Owner() {
			return claim.RoleArchitect
		}
		return claim.Role(step.Role)
	}
	return ""
}

func (i Issue) TakesWork(step RunningStep) bool {
	return StepTakesWork(i.Hold, step)
}

func StepTakesWork(hold *Hold, step RunningStep) bool {
	return hold == nil && !step.Held && step.Role != claim.RoleArchitect
}

func (i Issue) FirstOpenStep() (RunningStep, bool) {
	for _, step := range i.Running {
		if i.TakesWork(step) {
			return step, true
		}
	}
	return RunningStep{}, false
}

func (i Issue) ReviewOpen() bool {
	return i.Phase == phase.Reviewing || i.RunsAt(i.Phase, claim.RoleReviewer)
}

func (i Issue) ReviewRoundOpen() bool {
	return i.ReviewOpen() || i.Hold == nil && standsAtStep(i.Phase) && i.joinsReview()
}

func (i Issue) ReviewRoundStands() bool {
	return i.ReviewStands() || standsAtStep(StandsAt(i)) && i.joinsReview()
}

func (i Issue) joinsReview() bool {
	return len(i.JoinedReviewTasks) > 0
}

func (i Issue) ReviewStands() bool {
	return StandsIn(i, phase.Reviewing) || i.RunsAt(StandsAt(i), claim.RoleReviewer)
}
