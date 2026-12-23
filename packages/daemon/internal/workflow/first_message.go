package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) FirstMessageWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token) (claim.Role, plan.AgentID, bool, error) {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return "", "", false, err
	}
	tokenProject, projectNamed := token.Project()
	tokenIssue, issueNamed := token.Issue()
	if !projectNamed || !issueNamed || tokenProject != project || tokenIssue != issue.Key || !claim.KeyOfProject(e.cfg.Project, issue.Key) {
		return "", "", false, nil
	}
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil {
		return "", "", false, err
	}
	if !pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow) {
		return "", "", false, nil
	}
	walks, err := readWalks(ctx, e.store, tx, issue)
	if err != nil {
		return "", "", false, err
	}
	var role claim.Role
	var agent plan.AgentID
	found := false
	for _, walk := range walks {
		if walk.Stored && (walk.State == record.TaskStopped || walk.State == record.TaskLeft || walk.State == record.TaskDone) {
			continue
		}
		for _, step := range walk.Steps {
			candidate := claim.Role(step.Role)
			worker, err := record.StepRunClaim(issue.Project, issue.Key, candidate, step, walk.Stored)
			if err != nil {
				return "", "", false, err
			}
			if worker != token {
				continue
			}
			identity := stepAgentOf(walk, step)
			if found && (role != candidate || agent != identity) {
				return "", "", false, nil
			}
			role, agent, found = candidate, identity, true
		}
	}
	return role, agent, found, nil
}

func (e *Engine) firstMessageWake(ctx context.Context, tx pgx.Tx, token claim.Token) error {
	key, ok := token.Issue()
	if !ok || !claim.KeyOfProject(e.cfg.Project, key) {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	role, agent, valid, err := e.FirstMessageWorker(ctx, tx, *issue, token)
	if err != nil || !valid {
		return err
	}
	run, err := e.store.RoleRun(ctx, tx, token, *issue, role)
	if err != nil {
		return fmt.Errorf("read the queued starts of %s: %w", token, err)
	}
	if run.Claim != nil {
		return nil
	}
	for _, queued := range run.Queued {
		if queued.Request.Op == "start" {
			return nil
		}
	}
	pause, _, err := e.cfg.Pods.PauseOfWake(ctx, tx, issue.Key, token, 0)
	if err != nil {
		return err
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, role, token)
	if err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: role, Claim: named, Agent: agent,
		Generation: issue.GenerationOf("start", role), WakeKind: pods.WakeRoleMessage, WakeDetail: string(token), Pause: pause,
		FirstMessage: true,
	})
}
