package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) resumeReleaseStoppedRetros(ctx context.Context, tx pgx.Tx, issues []record.Issue) error {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return err
	}
	stopped, err := e.store.ProjectReleasedClaims(ctx, tx, project)
	if err != nil || len(stopped) == 0 {
		return err
	}
	closed := make(map[string]record.Issue)
	for _, issue := range issues {
		if issue.Project == e.cfg.Project && !record.InWorkflow(issue) {
			closed[issue.Key] = issue
		}
	}
	for _, held := range stopped {
		issue, ok := closed[held.Issue]
		if !ok {
			continue
		}
		if err := e.resumeReleaseStoppedRetro(ctx, tx, project, issue, held); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) resumeReleaseStoppedRetro(ctx context.Context, tx pgx.Tx, project string, issue record.Issue, held record.SuspendedClaim) error {
	claims, err := e.store.RoleClaims(ctx, tx, []claim.Token{held.Token})
	if err != nil {
		return err
	}
	c := claims[held.Token]
	if !c.ProjectReleased() || c.Tree != issue.Tree {
		return nil
	}
	retro, err := ReleaseStoppedRetro(ctx, tx, e.store, issue, held.Token, c.Pending)
	if err != nil || retro == nil {
		return err
	}
	queued, err := releaseRetroStartQueued(ctx, tx, e.store, project, issue, held.Token, *retro, c.StoppedStartRow)
	if err != nil || queued {
		return err
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, held.Role, held.Token)
	if err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: held.Role, Claim: named,
		Generation: issue.GenerationOf("start", held.Role), RetroRun: retro.Generation, PlanTask: retro.Task, RuleResume: true,
	})
}

// ReleaseStoppedRetro reads the open retrospective of the exact delivery kept by a released claim.
func ReleaseStoppedRetro(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, agent claim.Token, pending *supervise.Delivery) (*record.RunRetro, error) {
	if record.InWorkflow(issue) || pending == nil || pending.ID == "" || pending.RetroRun == 0 {
		return nil, nil
	}
	native, err := store.TaskClaimHeldIn(ctx, tx, agent)
	if err != nil || native {
		return nil, err
	}
	retro, err := ReadTaskRetro(ctx, tx, records, record.TaskRetroKey{Issue: issue.Key, Generation: uint64(pending.RetroRun), Task: pending.PlanTask}, agent)
	if err != nil || retro == nil || !retro.Open() || retro.Agent != agent {
		return nil, err
	}
	return retro, nil
}

func releaseRetroStartQueued(ctx context.Context, tx pgx.Tx, records record.Store, project string, issue record.Issue, agent claim.Token,
	retro record.RunRetro, stoppedStartRow int64) (bool, error) {
	rows, err := tx.Query(ctx, `select id, payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'retroRun' = $2 and payload->>'tree' = $3 and id > $4`,
		issue.Key, fmt.Sprint(retro.Generation), issue.Tree, stoppedStartRow)
	if err != nil {
		return false, err
	}
	starts, err := pgx.CollectRows(rows, func(src pgx.CollectableRow) (record.SuperviseRequest, error) {
		row := record.OutboxRow{Issue: issue.Key, Kind: record.OutboxKindSupervise}
		if err := src.Scan(&row.ID, &row.Payload); err != nil {
			return record.SuperviseRequest{}, err
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return record.SuperviseRequest{}, err
		}
		return payload.(record.SuperviseRequest), nil
	})
	if err != nil {
		return false, err
	}
	for _, start := range starts {
		token, err := start.ClaimOf(project, issue.Key)
		if err != nil {
			return false, err
		}
		if token != agent {
			continue
		}
		queued, err := ReadTaskRetro(ctx, tx, records, record.TaskRetroKey{Issue: issue.Key, Generation: start.RetroRun, Task: start.PlanTask}, agent)
		if err != nil {
			return false, err
		}
		if queued != nil && queued.Key() == retro.Key() {
			return true, nil
		}
	}
	return false, nil
}

// ReadTaskRetro resolves task-keyed and legacy retrospective records as starts and deliveries read them.
func ReadTaskRetro(ctx context.Context, tx pgx.Tx, records record.Store, key record.TaskRetroKey, agent claim.Token) (*record.RunRetro, error) {
	if key.Task == "" {
		retro, err := records.RetroOfAgent(ctx, tx, key.Issue, key.Generation, agent)
		if err != nil || retro != nil {
			return retro, err
		}
		retros, err := records.RetrosOfRun(ctx, tx, key.Issue, key.Generation)
		if err != nil || len(retros) != 1 || !retros[0].Legacy {
			return nil, err
		}
		return &retros[0], nil
	}
	retro, err := records.RetroOfTask(ctx, tx, key)
	if err != nil || retro != nil {
		return retro, err
	}
	key.Task = ""
	return records.RetroOfTask(ctx, tx, key)
}

type OutOfWorkflowStart struct {
	Look      *record.ProductionCheck
	RetroRun  uint64
	RetroWake bool
}

func (s OutOfWorkflowStart) Starts() bool { return s.Look != nil || s.RetroRun != 0 || s.RetroWake }

func OutOfWorkflowStartOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token, role claim.Role,
	now time.Time) (OutOfWorkflowStart, error) {
	open, err := records.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return OutOfWorkflowStart{}, err
	}
	for i := len(open) - 1; i >= 0; i-- {
		check := open[i]
		if !check.Open() || !check.LookOpen || check.Role != role || !check.CanRunIn(issue) {
			continue
		}
		worker, err := checkWorker(ctx, records, tx, issue, check)
		if err != nil {
			return OutOfWorkflowStart{}, err
		}
		if worker == token {
			return OutOfWorkflowStart{Look: &check}, nil
		}
	}
	claims, err := records.RoleClaims(ctx, tx, []claim.Token{token})
	if err != nil {
		return OutOfWorkflowStart{}, err
	}
	if held := claims[token]; held != nil && held.Tree == issue.Tree {
		retro, err := ReleaseStoppedRetro(ctx, tx, records, issue, token, held.Pending)
		if err != nil {
			return OutOfWorkflowStart{}, err
		}
		if retro != nil {
			return OutOfWorkflowStart{RetroRun: retro.Generation}, nil
		}
	}
	if role != claim.RoleArchitect || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return OutOfWorkflowStart{}, nil
	}
	run, err := records.RoleRun(ctx, tx, token, issue, role)
	if err != nil || run.Claim == nil || run.Claim.Tree != issue.Tree {
		return OutOfWorkflowStart{}, err
	}
	if !slices.ContainsFunc(run.Queued, func(queued record.QueuedSupervise) bool {
		return retroWakeStart(queued) && queued.Request.Tree == issue.Tree && queued.ID > run.Claim.StoppedStartRow
	}) {
		return OutOfWorkflowStart{}, nil
	}
	why, err := RetroWakeStands(ctx, records, tx, issue, now)
	return OutOfWorkflowStart{RetroWake: err == nil && why == ""}, err
}

func LeftToTaskRestart(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, role claim.Role) (bool, error) {
	stopped, err := StoppedStepRole(ctx, records, tx, issue, "")
	return err == nil && stopped == role, err
}

// AcceptingReleaseOf finds an unsigned held acceptance of the exact tree architect.
// The boolean also reports an accepting hold whose sign-off is already recorded.
func AcceptingReleaseOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token,
	want supervise.AcceptingResume) (supervise.AcceptingResume, bool, error) {
	var none supervise.AcceptingResume
	if issue.Phase != phase.Held || !record.InWorkflow(issue) || !claim.IsTreeRoot(issue.Key, issue.Tree) ||
		want.PlanGeneration != 0 && want.PlanGeneration != issue.Generation {
		return none, false, nil
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return none, false, err
	}
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return none, false, err
	}
	var held bool
	var signOffs []record.SignOff
	for _, task := range stored.Tasks {
		if want.Task != "" && (want.Task != task.Task || want.Position != task.Place.Position) {
			continue
		}
		scope := scopeOfTask(issue, stored, task)
		if !planHold(scope) || !stoppedAtAcceptance(scope) {
			continue
		}
		if issue.StoppedBy != "" || owner != token {
			return none, true, nil
		}
		if !held {
			signOffs, err = record.SignOffsOf(ctx, tx, issue.Key)
			if err != nil {
				return none, true, err
			}
			held = true
		}
		if !slices.ContainsFunc(signOffs, func(signed record.SignOff) bool {
			return signed.Generation == issue.Generation && signed.Task == task.Task && signed.Place == task.Place
		}) {
			return supervise.AcceptingResume{Session: want.Session, PlanGeneration: issue.Generation, Task: task.Task, Position: task.Place.Position}, true, nil
		}
	}
	return none, held, nil
}

func (e *Engine) resumeReleaseStoppedAcceptingOwners(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
	issues := make(map[string]record.Issue)
	for _, issue := range owners.issues {
		if _, runs := owners.running[issue.Tree]; runs && issue.Project == e.cfg.Project && issue.Phase == phase.Held {
			issues[issue.Key] = issue
		}
	}
	if len(issues) == 0 {
		return nil
	}
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return err
	}
	stopped, err := e.store.ProjectReleasedClaims(ctx, tx, project)
	if err != nil {
		return err
	}
	for _, held := range stopped {
		issue, ok := issues[held.Issue]
		if !ok || held.Role != claim.RoleArchitect || e.cfg.BootRelaunches != nil && e.cfg.BootRelaunches(held.Token) {
			continue
		}
		acceptance, _, err := AcceptingReleaseOf(ctx, e.store, tx, issue, held.Token, supervise.AcceptingResume{})
		if err != nil {
			return err
		}
		if acceptance.Task == "" {
			continue
		}
		run, err := e.store.RoleRun(ctx, tx, held.Token, issue, held.Role)
		if err != nil {
			return err
		}
		if run.Claim == nil || !run.Claim.HoldsReleaseStoppedArchitect(issue.Tree, run.Claim.Session) || ActingStop(run, issue) != 0 {
			continue
		}
		acceptance.Session = run.Claim.Session
		if slices.ContainsFunc(run.Queued, func(queued record.QueuedSupervise) bool {
			start := queued.Request
			return start.StartsWork() && (start.AcceptingResume.Session == "" || start.AcceptingResume == acceptance)
		}) {
			continue
		}
		start := record.ReleaseStoppedStart(issue.Tree, held.Role, "", issue.GenerationOf("start", held.Role))
		start.AcceptingResume = acceptance
		if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
			return err
		}
	}
	return nil
}
