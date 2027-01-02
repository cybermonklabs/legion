package projection

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// IssueClaims reads the claims of the named issues, and those of the named workers whichever issue they are of.
type IssueClaims func(issues []string, workers []claim.Token) ([]supervise.Claim, error)

type stateRows struct {
	issues        []record.Issue
	assignments   map[string][]record.Assignment
	goals         map[string]record.GoalCheck
	tasks         map[string][]record.PlanTask
	acts          map[string]map[string]record.RunningStep
	slots         []record.Slot
	waitingForPod map[string][]record.WaitingStart
	checks        []record.ProductionCheck
	phases        map[string][]record.PhaseRow
	runs          []record.Run
	entryRuns     []record.ProjectedRun
	plans         map[string]record.PlanVersion
	movements     map[string]map[string]time.Time
	imported      map[string]bool
	retainedWaits []record.Run
	gates         map[string]map[record.DesignStep]record.DesignGate
	judged        blockers.AdmissionJudgement
	claims        []supervise.Claim
}

func projectRows(ctx context.Context, in Inputs) (stateRows, error) {
	rows := stateRows{claims: in.Claims}
	var err error
	if rows.issues, err = in.Store.Issues(ctx, in.Tx); err != nil {
		return stateRows{}, err
	}
	keys := make([]string, len(rows.issues))
	for i, issue := range rows.issues {
		keys[i] = issue.Key
	}
	if rows.assignments, err = in.Store.Assignments(ctx, in.Tx, in.Project); err != nil {
		return stateRows{}, err
	}
	if !in.Paused {
		if rows.goals, err = in.Store.GoalChecks(ctx, in.Tx, in.Project); err != nil {
			return stateRows{}, err
		}
	}
	tasks, err := in.Store.PlanTasksOf(ctx, in.Tx, in.Project)
	if err != nil {
		return stateRows{}, err
	}
	rows.tasks = tasksByIssue(tasks)
	if len(tasks) != 0 {
		if rows.acts, err = in.Store.TaskActsOf(ctx, in.Tx, in.Project); err != nil {
			return stateRows{}, err
		}
	}
	if rows.waitingForPod, err = in.Store.StartsWaitingForPodSince(ctx, in.Tx, in.Project); err != nil {
		return stateRows{}, err
	}
	if rows.checks, err = in.Store.OpenProductionChecks(ctx, in.Tx); err != nil {
		return stateRows{}, err
	}
	if rows.phases, err = in.Store.AllPhases(ctx, in.Tx, in.Project); err != nil {
		return stateRows{}, err
	}
	if err := rows.readRuns(ctx, in, keys); err != nil {
		return stateRows{}, err
	}
	if err := rows.judge(ctx, in); err != nil {
		return stateRows{}, err
	}
	return rows, nil
}

func issueRows(ctx context.Context, in Inputs, key string, claimsOf IssueClaims) (stateRows, error) {
	found, err := in.Store.IssuesOf(ctx, in.Tx, in.Project, []string{key})
	if err != nil {
		return stateRows{}, err
	}
	keys := []string{key}
	if len(found) == 0 {
		claims, err := claimsOf(keys, nil)
		return stateRows{claims: claims}, err
	}
	issue := found[0]
	var rows stateRows
	if err := rows.judge(ctx, in); err != nil {
		return stateRows{}, err
	}
	if rows.issues, err = treeOf(ctx, in, issue, rows.judged.Issues); err != nil {
		return stateRows{}, err
	}
	if rows.assignments, err = in.Store.AssignmentsOfIssues(ctx, in.Tx, in.Project, []string{key, issue.Tree}); err != nil {
		return stateRows{}, err
	}
	if !in.Paused {
		if rows.goals, err = in.Store.GoalChecksOfIssue(ctx, in.Tx, in.Project, key); err != nil {
			return stateRows{}, err
		}
	}
	tasks, err := in.Store.PlanTasksOfIssue(ctx, in.Tx, key)
	if err != nil {
		return stateRows{}, err
	}
	if len(tasks) != 0 {
		rows.tasks = map[string][]record.PlanTask{key: tasks}
		if rows.acts, err = in.Store.TaskActsOfIssue(ctx, in.Tx, key); err != nil {
			return stateRows{}, err
		}
	}
	if rows.waitingForPod, err = in.Store.StartsOfIssueWaitingForPod(ctx, in.Tx, in.Project, key); err != nil {
		return stateRows{}, err
	}
	if rows.checks, err = in.Store.OpenProductionChecksOfIssue(ctx, in.Tx, key); err != nil {
		return stateRows{}, err
	}
	if rows.phases, err = in.Store.ListedPhasesOfIssue(ctx, in.Tx, key); err != nil {
		return stateRows{}, err
	}
	if err := rows.readRuns(ctx, in, keys); err != nil {
		return stateRows{}, err
	}
	project, err := claim.ProjectToken(in.Project)
	if err != nil {
		return stateRows{}, err
	}
	var workers []claim.Token
	for _, run := range rows.runs {
		if token, ours := run.ClaimOf(project); ours {
			workers = append(workers, token)
		}
	}
	if _, live := rows.judged.Live[issue.Tree]; live {
		for _, member := range rows.issues {
			if member.Key != key && record.TreeMember(member) {
				keys = append(keys, member.Key)
			}
		}
	}
	rows.claims, err = claimsOf(keys, workers)
	return rows, err
}

func (r *stateRows) readRuns(ctx context.Context, in Inputs, keys []string) (err error) {
	if r.runs, err = in.Store.OpenRuns(ctx, in.Tx, keys); err != nil {
		return err
	}
	if r.entryRuns, err = in.Store.ProjectionEntryRuns(ctx, in.Tx, keys); err != nil {
		return err
	}
	if r.plans, err = in.Store.PlanVersionsInUse(ctx, in.Tx, keys); err != nil {
		return err
	}
	if r.movements, err = in.Store.TaskRunMovements(ctx, in.Tx, keys); err != nil {
		return err
	}
	if r.imported, err = in.Store.ImportedTaskWorkflows(ctx, in.Tx, keys); err != nil {
		return err
	}
	var imported []string
	for _, key := range keys {
		if r.imported[key] {
			imported = append(imported, key)
		}
	}
	if r.retainedWaits, err = record.RetainedTaskWaitRuns(ctx, in.Tx, imported); err != nil {
		return err
	}
	r.gates, err = in.Store.Gates(ctx, in.Tx, keys)
	return err
}

func (r *stateRows) judge(ctx context.Context, in Inputs) (err error) {
	if r.slots, err = in.Store.Slots(ctx, in.Tx); err != nil {
		return err
	}
	r.judged, err = blockers.JudgeAdmissionUnder(ctx, in.Tx, in.Store, in.Project, in.Steps, in.SlotRule, r.slots, in.Cap, in.Now, in.ChildWaits)
	return err
}

func treeOf(ctx context.Context, in Inputs, issue record.Issue, live []record.Issue) ([]record.Issue, error) {
	tree, rootRead := []record.Issue{issue}, claim.IsTreeRoot(issue.Key, issue.Tree)
	for _, other := range live {
		if other.Tree == issue.Tree && other.Key != issue.Key {
			tree = append(tree, other)
			rootRead = rootRead || other.Key == issue.Tree
		}
	}
	if rootRead {
		return tree, nil
	}
	root, err := in.Store.IssuesOf(ctx, in.Tx, in.Project, []string{issue.Tree})
	return append(tree, root...), err
}
