package workflowcore

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (c Core) Load(ctx context.Context, tx pgx.Tx, subject string, e workflow.Event, kept corerun.Kept[workflow.Effect]) (workflow.State, error) {
	issue, err := c.store.Issue(ctx, tx, subject)
	if err != nil {
		return workflow.State{}, err
	}
	if issue == nil {
		return workflow.State{}, fmt.Errorf("load the workflow state of %s: the record holds no such issue", subject)
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return workflow.State{}, err
	}
	walk, err := record.ReadOwnerWalk(ctx, c.store, tx, project, issue.Tree)
	if err != nil {
		return workflow.State{}, err
	}
	var owner claim.Token
	if key := walk.Owner(*issue, false); claim.IsIssueKey(key) {
		if owner, err = claim.NewToken(project, key, claim.RoleArchitect); err != nil {
			return workflow.State{}, err
		}
	}
	own, err := record.OwnerClaim(*issue)
	if err != nil {
		return workflow.State{}, err
	}
	lingers, err := record.TreeLingers(ctx, c.store, tx, issue.Tree)
	if err != nil {
		return workflow.State{}, err
	}
	stored, err := c.store.Plan(ctx, tx, subject, issue.Generation)
	if err != nil {
		return workflow.State{}, err
	}
	assignments, err := c.store.AssignmentsFor(ctx, tx, []string{issue.Key})
	if err != nil {
		return workflow.State{}, err
	}
	owed, err := owedOn(ctx, tx, issue.Project, issue.Key, kept.Effects)
	if err != nil {
		return workflow.State{}, err
	}
	s := workflow.State{Issue: issue.Key, Tree: issue.Tree, Generation: int64(issue.Generation), Owner: string(owner),
		Lingers: lingers, MergerOwed: issue.MergerCompletionOwed, Attests: stored != nil && stored.TaskAttestations,
		OwnerAlone: experiment.GroupOf(assignments[issue.Key]).OwnerAlone(),
		MovedAt:    TimeOf(issue.MovedAt), Owed: owed, LastEffect: kept.Minted,
		OutOfWorkflow: !record.InWorkflow(*issue), OwnArchitect: string(own), ChildrenWait: childrenWaitOf(issue.ChildrenWait),
		AwaitingPerson: issue.Awaiting != nil, OwnState: string(issue.OwnState)}
	if issue.ChildrenWaitedAt != nil {
		s.ChildrenWaitedAt = TimeOf(*issue.ChildrenWaitedAt)
	}
	lines := linesOf(stored)
	for _, l := range lines {
		task, err := c.task(ctx, tx, *issue, l)
		if err != nil {
			return workflow.State{}, err
		}
		if task.At > 0 && task.At <= int64(len(l.phases)) {
			task.AgentHeldByChildren = record.StartHeldByChildren(*issue, stored, task.ID, l.phases[task.At-1])
		}
		s.Tasks = append(s.Tasks, task)
	}
	if err := c.unchangedWork(ctx, tx, *issue, lines, s.Tasks, e); err != nil {
		return workflow.State{}, err
	}
	projectVerifying(s.Tasks, *issue)
	verifyUnnamedSinks(*issue, lines, s.Tasks)
	if err := mergeContract(s.Tasks); err != nil {
		return workflow.State{}, fmt.Errorf("load the workflow state of %s: the contract on the tasks that merge: %w", subject, err)
	}
	running, err := c.store.RunningSteps(ctx, tx, *issue, record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold})
	if err != nil {
		return workflow.State{}, err
	}
	open, err := c.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return workflow.State{}, err
	}
	s.RunningAgentsKnown = true
	for _, step := range running {
		s.RunningAgents = append(s.RunningAgents, workflow.AgentOccupant{Task: step.Task, Place: occupantPlace(lines, step), Agent: string(step.Agent),
			ClaimAgent: string(occupantClaimAgent(open, *issue, step)), ChildrenHeld: record.StartHeldByChildren(*issue, stored, step.Task, step.Phase)})
	}
	if s.Rows, err = c.rows(ctx, tx, *issue, lines); err != nil {
		return workflow.State{}, err
	}
	if s.Runs, err = c.runs(ctx, tx, *issue, lines, s.Tasks, e.Report.Claim); err != nil {
		return workflow.State{}, err
	}
	if s.Entries, err = c.entries(ctx, tx, issue.Key); err != nil {
		return workflow.State{}, err
	}
	if s.CloseHeld, err = c.flow.CloseHeld(ctx, tx, *issue); err != nil {
		return workflow.State{}, err
	}
	attestations, err := c.store.Attestations(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return workflow.State{}, err
	}
	s.Evidence = evidenceOf(attestations)
	if s.Told, err = told(ctx, tx, *issue); err != nil {
		return workflow.State{}, err
	}
	if s.LostWorkers, err = lostWorkers(ctx, tx, *issue); err != nil {
		return workflow.State{}, err
	}
	if err := c.tree(ctx, tx, *issue, &s); err != nil {
		return workflow.State{}, err
	}
	if s.OpenRuns, err = c.openRuns(ctx, tx, *issue, open); err != nil {
		return workflow.State{}, err
	}
	occupyAsRun(&s)
	if s.MergeCannotLand, err = c.flow.MergeCannotLand(ctx, tx, *issue); err != nil {
		return workflow.State{}, err
	}
	if s.AgentWaiters, err = c.agentWaiters(ctx, tx, *issue, stored, lines, s); err != nil {
		return workflow.State{}, err
	}
	switch e.Kind {
	case workflow.EventReport:
		err = c.subjectOf(ctx, tx, *issue, stored, reportTask(s, e.Report), e.Report.Commit, &s)
		if err == nil {
			s.Receipts, err = receipts(ctx, tx, *issue, e.Report)
		}
	case workflow.EventPullRequest:
		err = c.subjectOf(ctx, tx, *issue, stored, e.PullRequest.Task, "", &s)
	case workflow.EventSettle:
		if task, ok := settleSubject(s); ok {
			err = c.subjectOf(ctx, tx, *issue, stored, task, "", &s)
		}
	case workflow.EventSignOff:
		if refusal, accepted := workflow.SignOffJudgement(s, e.SignOffTask); refusal == nil {
			err = c.subjectOf(ctx, tx, *issue, stored, accepted, "", &s)
		}
	case workflow.EventBackward:
		if e.Backward.Role == workflow.Architect {
			task := e.Backward.Run.Task
			if e.Backward.Task != "" && e.Backward.Run == (workflow.StepEntry{}) {
				task = e.Backward.Task
			}
			var open record.StepEntry
			if open, err = c.store.OpenStep(ctx, tx, issue.Key, issue.Generation, task); err == nil {
				s.OpenStep = StepEntryOf(open)
			}
		}
	}
	if err != nil {
		return workflow.State{}, err
	}
	if s.Attests {
		if err := loadMergedFailures(ctx, tx, &s); err != nil {
			return workflow.State{}, err
		}
	}
	return s, nil
}

func occupantClaimAgent(open []record.Run, issue record.Issue, step record.RunningStep) claim.Agent {
	current := slices.DeleteFunc(slices.Clone(open), func(run record.Run) bool { return run.Ref.Generation() != issue.Generation })
	if run, ok := record.RunOfStep(current, issue.Key, step); ok {
		if _, agent, ok := run.Claim.Cut(); ok {
			return agent
		}
	}
	return step.RunsAsAgent
}

func loadMergedFailures(ctx context.Context, tx pgx.Tx, s *workflow.State) error {
	for i := range s.Rows {
		row := &s.Rows[i]
		if row.Completed == 0 || !slices.ContainsFunc(s.Tasks, func(t workflow.Task) bool {
			return t.ID == row.Task && t.At == row.Place &&
				(t.Wait == workflow.WaitAttestation || t.Wait == workflow.WaitVerifying)
		}) {
			continue
		}
		findings, err := completionFindings(ctx, tx, s.Issue, *row)
		if err != nil {
			return fmt.Errorf("load merged failure for %s task %s step %d: %w", s.Issue, row.Task, row.Place, err)
		}
		if len(findings) != 0 {
			workflow.RestoreMergedFailure(s, row, findings)
		}
	}
	return nil
}

func completionFindings(ctx context.Context, tx pgx.Tx, issue string, row workflow.Row) (map[int64][]string, error) {
	rows, err := tx.Query(ctx, `select (ended.effect #>> '{Workflow,Step,Entry}')::bigint,
			finding.effect #>> '{Workflow,Defect,Task}'
		from core_events e
		cross join lateral jsonb_array_elements(nullif(e.effects, 'null'::jsonb)) ended(effect)
		cross join lateral jsonb_array_elements(nullif(e.effects, 'null'::jsonb)) finding(effect)
		where e.core = $1 and e.subject = $2 and e.at = $8::bigint
		and ended.effect->'Workflow' @> jsonb_build_object('Kind', 'end_step', 'Step', jsonb_build_object(
			'Task', $3::text, 'Place', $4::bigint, 'Role', $5::text, 'Claim', $6::text,
			'Record', $7::text, 'Result', 'failed', 'ReturnedTo', 0))
		and finding.effect #>> '{Workflow,Kind}' = 'record_defect'
		and finding.effect #>> '{Workflow,Defect,Role}' = $5::text`,
		Name, issue, row.Task, row.Place, row.Role, row.Claim, row.Record, int64(row.Completed))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var findings map[int64][]string
	for rows.Next() {
		var entry int64
		var task string
		if err := rows.Scan(&entry, &task); err != nil {
			return nil, err
		}
		if findings == nil {
			findings = make(map[int64][]string)
		}
		findings[entry] = append(findings[entry], task)
	}
	return findings, rows.Err()
}

func mergeContract(tasks []workflow.Task) error {
	for _, t := range tasks {
		if t.State == workflow.TaskPassed && workflow.Merges(t) {
			return fmt.Errorf("task %s merges and is stored passed", t.ID)
		}
		if t.At < 1 || t.At > int64(len(t.Line)) || t.Line[t.At-1].Phase != workflow.Merging {
			continue
		}
		switch t.Wait {
		case workflow.WaitAttestation:
			return fmt.Errorf("task %s is stored waiting for attestation at its merge", t.ID)
		case workflow.WaitVerifying:
			return fmt.Errorf("task %s is stored waiting for a verifying at its merge", t.ID)
		}
	}
	return nil
}

func settleSubject(s workflow.State) (string, bool) {
	if i := slices.IndexFunc(s.Tasks, workflow.WaitsAtMergeGate); i >= 0 {
		return s.Tasks[i].ID, true
	}
	if i := slices.IndexFunc(s.Tasks, func(t workflow.Task) bool { return workflow.SignedOff(s, t) }); i >= 0 {
		return s.Tasks[i].ID, true
	}
	return "", false
}

func occupantPlace(lines []line, step record.RunningStep) int64 {
	l, ok := lineOfRun(lines, step.Task)
	if !ok {
		return 0
	}
	place := step.Place
	if step.At != (record.TaskPlace{}) {
		place = step.At
	}
	return l.place(place)
}

func occupyAsRun(s *workflow.State) {
	for i, o := range s.RunningAgents {
		at := slices.IndexFunc(s.OpenRuns, func(r workflow.OpenRun) bool {
			return r.Generation == s.Generation && r.Task == o.Task && r.Place > 0 && r.Place == o.Place
		})
		if at < 0 {
			continue
		}
		if _, agent, ok := claim.Token(s.OpenRuns[at].Claim).Cut(); ok {
			s.RunningAgents[i].ClaimAgent = string(agent)
		}
	}
}

func reportTask(s workflow.State, r workflow.Report) string {
	if r.Task != "" {
		return r.Task
	}
	var found *workflow.Run
	for i, run := range s.Runs {
		if r.Role == workflow.Merger && r.Claim != "" && run.Claim == r.Claim && run.Role == r.Role && r.Entry > 0 && run.Entry == r.Entry {
			return run.Task
		}
		if r.Claim != "" && run.Claim == r.Claim && (found == nil || run.Entry > found.Entry) {
			found = &s.Runs[i]
		}
	}
	if found != nil {
		return found.Task
	}
	if r.OwnClaim {
		for _, t := range s.Tasks {
			if slices.ContainsFunc(t.Line, func(step workflow.LineStep) bool { return step.Phase == workflow.Merging }) {
				return t.ID
			}
		}
	}
	if len(s.Tasks) == 1 {
		return s.Tasks[0].ID
	}
	return ""
}

func (c Core) task(ctx context.Context, tx pgx.Tx, issue record.Issue, l line) (workflow.Task, error) {
	steps, err := l.lineSteps(issue.Project, issue.Key)
	if err != nil {
		return workflow.Task{}, err
	}
	var pr *record.PullRequest
	if l.planned {
		var selected bool
		if l.task.Place.Kind == record.PlaceMerge {
			pr, selected, err = c.store.PullRequestRowOfLatestRun(ctx, tx, l.task.ID, l.task.Place)
		}
		if err == nil && !selected {
			pr, err = c.store.PullRequestRowOfTask(ctx, tx, l.task.ID)
		}
		if err != nil {
			return workflow.Task{}, err
		}
		if pr != nil && c.flow.LeftBehind(&issue, pr) {
			pr = nil
		}
		if pr == nil || pr.DispatchProtected != nil {
			heads := []string{l.task.PassedHead, l.task.JoinedHead}
			if pr != nil && !holdsHead(heads, pr.HeadSHA) {
				pr = nil
			}
			if pr == nil && slices.Contains(l.phases, phase.Merging) {
				if pr, err = c.dispatchPullRequest(ctx, tx, issue, heads); err != nil {
					return workflow.Task{}, err
				}
			}
		}
	}
	merged := pr != nil && coreState(*pr) == string(record.PullRequestMerged)
	t := l.inputTask(issue, merged)
	t.Line = steps
	if !l.planned {
		return t, nil
	}
	t.OwnersRetro = record.OwnersRetro(l.steps)
	t.JoinAttempt, t.Wait = int64(l.task.JoinAttempt), string(l.task.StepWait)
	if pr != nil {
		t.PullState, t.PullHead = coreState(*pr), pr.HeadSHA
		t.PullRepo, t.PullNumber = pr.Repo, int64(pr.Number)
	}
	return t, nil
}

func (c Core) unchangedWork(ctx context.Context, tx pgx.Tx, issue record.Issue, lines []line, tasks []workflow.Task, e workflow.Event) error {
	if !slices.ContainsFunc(lines, func(l line) bool { return l.planned }) {
		return nil
	}
	runs, err := record.StepRuns(ctx, tx, issue.Key, issue.Generation)
	if err != nil || len(runs) == 0 {
		return err
	}
	for i := range runs {
		if e.Kind == workflow.EventReport && e.Report.Claim != "" && runs[i].Mark == record.RunOpen && string(runs[i].Claim) == e.Report.Claim {
			runs[i].EndCommit = e.Report.Commit
		}
	}
	attributed, err := record.DispatchPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	var counted []record.Run
	for i, l := range lines {
		counted = counted[:0]
		for _, run := range runs {
			if l.counts(run) {
				counted = append(counted, run)
			}
		}
		if l.planned && unchangedHistory(counted) {
			tasks[i].UnchangedWork, tasks[i].WorkOutstanding = true, workOutstanding(counted, attributed)
		}
	}
	return nil
}

func (l line) counts(run record.Run) bool {
	at := run.Ref.Position()
	return run.Ref.Task().String() == l.task.Task && at >= 1 && at <= len(l.steps) && run.Role == l.role(int64(at))
}

func unchangedHistory(runs []record.Run) bool {
	return len(runs) > 0 && !slices.ContainsFunc(runs, func(run record.Run) bool {
		return !knownCommit(run.ObservedStartCommit) || !knownCommit(run.EndCommit) || !strings.EqualFold(run.ObservedStartCommit, run.EndCommit)
	})
}

func knownCommit(id string) bool {
	return commitid.Valid(id) && !commitid.Zero(id)
}

func workOutstanding(runs []record.Run, attributed []record.PullRequest) bool {
	return slices.ContainsFunc(runs, func(run record.Run) bool {
		if named := record.RunPullRequestOf(run); named != nil && !slices.ContainsFunc(attributed, func(pr record.PullRequest) bool {
			return coreState(pr) == string(record.PullRequestMerged) && pr.Number == named.Number && strings.EqualFold(pr.Repo, named.Repo)
		}) {
			return true
		}
		return slices.ContainsFunc(attributed, func(pr record.PullRequest) bool {
			return coreState(pr) != string(record.PullRequestMerged) && holdsHead([]string{run.ObservedStartCommit, run.EndCommit}, pr.HeadSHA)
		})
	})
}

func projectVerifying(tasks []workflow.Task, issue record.Issue) {
	if issue.OwnState != record.IssueVerifying {
		return
	}
	chosen := -1
	for i, t := range tasks {
		if t.State != workflow.TaskVerifying {
			continue
		}
		if chosen < 0 || t.PullRepo == issue.Merge.Repo && t.PullNumber == int64(issue.Merge.Number) {
			chosen = i
		}
	}
	for i := range tasks {
		if i != chosen && tasks[i].State == workflow.TaskVerifying {
			tasks[i].State = workflow.TaskDone
		}
	}
}

func (c Core) subjectOf(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task, reported string, s *workflow.State) error {
	pr, err := c.pullRequestRow(ctx, tx, issue.Key, stored, task)
	if err != nil {
		return err
	}
	if _, ok := stored.TaskOf(task); stored == nil || ok {
		implementer, err := c.flow.TaskWorker(ctx, tx, issue, task, claim.RoleImplementer)
		if err != nil {
			return err
		}
		s.Implementer = string(implementer)
	}
	if pr != nil && c.flow.LeftBehind(&issue, pr) {
		pr = nil
	}
	if pr == nil || pr.DispatchProtected != nil {
		heads := subjectHeads(*s, task, reported)
		if pr != nil && !holdsHead(heads, pr.HeadSHA) {
			pr = nil
		}
		if pr == nil {
			if pr, err = c.dispatchPullRequest(ctx, tx, issue, heads); err != nil {
				return err
			}
		}
	}
	if pr != nil {
		s.PullRequest = c.pullRequestOf(issue, *pr)
	}
	linked, err := c.flow.LinkedPullRequests(ctx, tx, issue, pr)
	if err != nil {
		return err
	}
	for _, other := range linked {
		s.Linked = append(s.Linked, c.pullRequestOf(issue, other))
	}
	return nil
}

func subjectHeads(s workflow.State, task, reported string) []string {
	heads := []string{reported}
	at := slices.IndexFunc(s.Tasks, func(t workflow.Task) bool { return t.ID == task })
	if at < 0 {
		return heads
	}
	t := s.Tasks[at]
	var standing workflow.Phase
	if t.At > 0 && t.At <= int64(len(t.Line)) {
		standing = t.Line[t.At-1].Phase
	}
	for _, row := range s.Rows {
		if row.Task == t.ID && (row.Place == t.At || t.ID == "" && standing == workflow.Merging) {
			heads = append(heads, row.Commit)
		}
	}
	if standing != workflow.Implementing {
		heads = append(heads, t.PassedHead, t.JoinedHead)
	}
	return heads
}

func holdsHead(heads []string, head string) bool {
	return head != "" && slices.ContainsFunc(heads, func(h string) bool { return h != "" && strings.EqualFold(h, head) })
}

func (c Core) dispatchPullRequest(ctx context.Context, tx pgx.Tx, issue record.Issue, heads []string) (*record.PullRequest, error) {
	if !slices.ContainsFunc(heads, func(h string) bool { return h != "" }) {
		return nil, nil
	}
	rows, err := record.DispatchPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	rank := func(pr record.PullRequest) int {
		switch coreState(pr) {
		case string(record.PullRequestMerged):
			return 0
		case string(record.PullRequestOpen):
			return 1
		}
		return 2
	}
	var bound *record.PullRequest
	for i := range rows {
		pr := &rows[i]
		if !holdsHead(heads, pr.HeadSHA) || c.flow.LeftBehind(&issue, pr) {
			continue
		}
		if bound == nil || rank(*pr) < rank(*bound) {
			bound = pr
		}
	}
	return bound, nil
}

func coreState(pr record.PullRequest) string {
	if unprotectedMerge(pr) {
		return string(record.PullRequestOpen)
	}
	return string(pr.State)
}

func unprotectedMerge(pr record.PullRequest) bool {
	return pr.State == record.PullRequestMerged && pr.DispatchProtected != nil && !*pr.DispatchProtected
}

func (c Core) tree(ctx context.Context, tx pgx.Tx, issue record.Issue, s *workflow.State) error {
	open, err := c.flow.ChildrenOpen(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, child := range open {
		s.OpenChildren = append(s.OpenChildren, workflow.OpenChild{Key: child.Key, Status: child.Status, Cycle: child.Cycle})
	}
	slices.SortFunc(s.OpenChildren, func(x, y workflow.OpenChild) int { return cmp.Compare(x.Key, y.Key) })
	members, err := c.store.TreeIssues(ctx, tx, issue.Tree)
	if err != nil {
		return err
	}
	if beneath := record.WorkBeneath(issue, members); len(beneath) > 0 {
		s.Beneath = slices.Sorted(slices.Values(beneath))
	}
	return nil
}

func evidenceOf(stored []record.Attestation) []workflow.Attestation {
	var evidence []workflow.Attestation
	for _, a := range stored {
		evidence = append(evidence, workflow.Attestation{Task: a.Task, Attester: a.Attester, Position: int64(a.Position), Entry: a.Entry,
			Attempt: int64(a.Attempt), SourceHead: a.SourceHead, ReadHead: a.ReadHead, Verdict: a.Verdict, Report: a.Report})
	}
	slices.SortFunc(evidence, func(x, y workflow.Attestation) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Attester, y.Attester), cmp.Compare(x.Position, y.Position))
	})
	return evidence
}

var toldKinds = []string{workflow.ToldInputHead, workflow.ToldFailureOnMain, workflow.ToldLinkedUndecided}

func told(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]workflow.Told, error) {
	var marks []workflow.Told
	for _, kind := range toldKinds {
		keys, err := record.ProcessedUnder(ctx, tx, kind, fmt.Sprintf("%s:%d:", issue.Key, issue.Generation))
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			marks = append(marks, workflow.Told{Kind: kind, Key: key})
		}
	}
	slices.SortFunc(marks, func(x, y workflow.Told) int { return cmp.Or(cmp.Compare(x.Kind, y.Kind), cmp.Compare(x.Key, y.Key)) })
	return marks, nil
}

const lostWorkerKind = "worker-lost"

func lostWorkerKey(issue record.Issue, p workflow.LostWorker) string {
	return fmt.Sprintf("%s:%d:%s:%d:%d:%d:%d:%s", issue.Key, issue.Generation, p.Claim, p.Place, p.Entry, p.N, p.At, p.Task)
}

func parseLostWorkerKey(key string) (string, uint64, workflow.LostWorker, error) {
	parts := strings.SplitN(key, ":", 8)
	if len(parts) != 8 {
		return "", 0, workflow.LostWorker{}, fmt.Errorf(
			"read the lost worker mark %q: want issue, generation, claim, place, entry, number, time and task", key)
	}
	generation, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return "", 0, workflow.LostWorker{}, fmt.Errorf("read the lost worker mark %q: %w", key, err)
	}
	var numbers [4]int64
	for i, part := range parts[3:7] {
		if numbers[i], err = strconv.ParseInt(part, 10, 64); err != nil {
			return "", 0, workflow.LostWorker{}, fmt.Errorf("read the lost worker mark %q: %w", key, err)
		}
	}
	return parts[0], generation, workflow.LostWorker{Claim: parts[2], Place: numbers[0], Entry: numbers[1], N: numbers[2],
		At: core.Time(numbers[3]), Task: parts[7]}, nil
}

func lostWorkers(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]workflow.LostWorker, error) {
	keys, err := record.ProcessedUnder(ctx, tx, lostWorkerKind, fmt.Sprintf("%s:%d:", issue.Key, issue.Generation))
	if err != nil {
		return nil, err
	}
	points := make([]workflow.LostWorker, 0, len(keys))
	for _, key := range keys {
		_, _, p, err := parseLostWorkerKey(key)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", issue.Key, err)
		}
		points = append(points, p)
	}
	slices.SortFunc(points, func(x, y workflow.LostWorker) int {
		return cmp.Or(cmp.Compare(x.Claim, y.Claim), cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Entry, y.Entry),
			cmp.Compare(x.N, y.N))
	})
	return points, nil
}

func receipts(ctx context.Context, tx pgx.Tx, issue record.Issue, r workflow.Report) ([]workflow.MergerReceipt, error) {
	if r.Role != workflow.Merger {
		return nil, nil
	}
	generation, entry, err := record.ReadMergerCompletion(ctx, tx, issue.Key, claim.Token(r.Claim), r.Commit)
	if err != nil || generation == 0 {
		return nil, err
	}
	return []workflow.MergerReceipt{{Claim: r.Claim, Commit: r.Commit, Generation: int64(generation), Entry: entry}}, nil
}

func (c Core) rows(ctx context.Context, tx pgx.Tx, issue record.Issue, lines []line) ([]workflow.Row, error) {
	phases, err := c.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	if q, ok := ctx.Value(startsKey{}).(*starts); ok {
		q.phaseRows = phases
	}
	signOffs, err := record.SignOffsOf(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	rows := signOffRows(issue, lines, signOffs)
	var noStep []record.PhaseRow
	type key struct {
		task  string
		place int64
		role  claim.Role
	}
	own := map[key]bool{}
	for _, row := range phases {
		if row.Role == claim.RoleArchitect {
			continue
		}
		l, ok := lineOf(lines, row.StepTask)
		if !ok {
			if row.StepTask == "" && row.StepPlace == 0 {
				noStep = append(noStep, row)
			}
			continue
		}
		place := l.rowPlace(row)
		own[key{l.task.Task, place, row.Role}] = true
		if read, ok := rowAt(l, place, row); ok {
			rows = append(rows, read)
		}
	}
	for _, row := range noStep {
		for _, l := range lines {
			for p := int64(1); l.planned && p <= int64(len(l.phases)); p++ {
				if l.role(p) != row.Role || own[key{l.task.Task, p, row.Role}] {
					continue
				}
				if read, ok := rowAt(l, p, row); ok {
					rows = append(rows, read)
				}
			}
		}
	}
	slices.SortFunc(rows, func(x, y workflow.Row) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role))
	})
	return rows, nil
}

func rowAt(l line, place int64, row record.PhaseRow) (workflow.Row, bool) {
	if place == 0 {
		return workflow.Row{}, false
	}
	read := workflow.Row{Task: l.task.Task, Place: place, Role: string(row.Role), Claim: string(row.Claim),
		Commit: row.HandoffCommit, Verdict: row.Verdict, Summary: row.Summary, Record: row.HandoffRecord,
		Version: int64(row.HandoffVersion), Report: row.HandoffReport, Session: row.HandoffSession, Completed: TimeOf(row.CompletedAt),
		Decision: decisionOf(row.Decision), ReviewedHead: row.ReviewedHead, Reviews: reviewsOf(row.Reviews)}
	return read, !reflect.DeepEqual(read, workflow.Row{Task: read.Task, Place: read.Place, Role: read.Role})
}

func signOffRows(issue record.Issue, lines []line, signOffs []record.SignOff) []workflow.Row {
	var rows []workflow.Row
	for _, signOff := range signOffs {
		l, ok := lineOfRun(lines, signOff.Task)
		place := l.place(signOff.Place)
		if !ok || signOff.Generation != issue.Generation || place == 0 || l.phases[place-1] != phase.Accepting {
			continue
		}
		rows = append(rows, workflow.Row{Task: l.task.Task, Place: place, Role: string(l.role(place)), Completed: TimeOf(signOff.SignedAt)})
	}
	return rows
}

func (c Core) runs(ctx context.Context, tx pgx.Tx, issue record.Issue, lines []line, tasks []workflow.Task, token string) ([]workflow.Run, error) {
	entries, err := c.store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	var runs []workflow.Run
	for _, run := range entries {
		if read, ok := c.runOf(issue, lines, run); ok {
			runs = append(runs, read)
		}
	}
	latest, err := c.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	for _, run := range latest {
		read, ok := c.runOf(issue, lines, run)
		if !ok || run.Entry.Entry != 0 || !slices.ContainsFunc(tasks, func(t workflow.Task) bool { return t.ID == read.Task && t.At == read.Place }) {
			continue
		}
		runs = slices.DeleteFunc(runs, func(held workflow.Run) bool {
			return held.Task == read.Task && held.Place == read.Place && held.Role == read.Role
		})
		runs = append(runs, read)
	}
	if token != "" {
		run, ran, err := c.store.RunOfClaim(ctx, tx, issue.Key, issue.Generation, claim.Token(token))
		if err != nil {
			return nil, err
		}
		if read, ok := c.runOf(issue, lines, run); ran && ok && !slices.ContainsFunc(runs, func(held workflow.Run) bool {
			return held.Task == read.Task && held.Place == read.Place && held.Role == read.Role &&
				(held.Entry == read.Entry || held.Entry == 0 || read.Entry == 0)
		}) {
			runs = append(runs, read)
		}
	}
	slices.SortFunc(runs, func(x, y workflow.Run) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role), cmp.Compare(x.Entry, y.Entry))
	})
	return runs, nil
}

func (c Core) entries(ctx context.Context, tx pgx.Tx, issue string) ([]workflow.RoleEntry, error) {
	runs, err := c.store.EntryRuns(ctx, tx, []string{issue})
	if err != nil {
		return nil, err
	}
	rows, err := c.store.Phases(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	roles := map[claim.Role]bool{}
	for _, run := range runs {
		roles[run.Role] = true
	}
	for _, row := range rows {
		roles[row.Role] = true
	}
	delete(roles, claim.RoleArchitect)
	var entries []workflow.RoleEntry
	for _, role := range slices.Sorted(maps.Keys(roles)) {
		held, _ := record.RoleEntryRun(runs, issue, role)
		if entry := max(held.Entry.Entry, record.PhaseRowsEntry(rows, role)); entry > 0 {
			entries = append(entries, workflow.RoleEntry{Role: string(role), Entry: entry})
		}
	}
	return entries, nil
}

func (c Core) runOf(issue record.Issue, lines []line, run record.Run) (workflow.Run, bool) {
	if run.Ref.Generation() != issue.Generation {
		return workflow.Run{}, false
	}
	l, ok := lineOfRun(lines, run.Ref.Task().String())
	if !ok {
		return workflow.Run{}, false
	}
	ran, _ := run.Phase()
	return workflow.Run{Task: l.task.Task, Place: l.place(record.TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()}),
		Role: string(run.Role), Claim: string(run.Claim), Entry: run.Entry.Entry, MovedBack: run.Entry.MovedBack, Given: run.Entry.Task != "",
		Reviewed: c.flow.ProvenReview(run), Phase: workflow.Phase(ran), ReviewType: plan.Type(run.Kept.Type) == plan.TypeReview,
		Ended: run.Mark == record.RunEnded, BeforeWait: issue.ChildrenWaitedAt != nil && TimeOf(run.StartedAt) < TimeOf(*issue.ChildrenWaitedAt),
		StartCommit: run.ObservedStartCommit}, true
}

func (c Core) pullRequestRow(ctx context.Context, tx pgx.Tx, issue string, stored *record.StoredPlan, task string) (*record.PullRequest, error) {
	row, ok := stored.TaskOf(task)
	switch {
	case stored == nil:
		return c.store.MergePullRequestRow(ctx, tx, issue)
	case !ok:
		return nil, nil
	}
	pr, ran, err := c.store.PullRequestRowOfLatestRun(ctx, tx, row.ID, row.Place)
	if err == nil && !ran {
		pr, err = c.store.PullRequestRowOfTask(ctx, tx, row.ID)
	}
	return pr, err
}

func (c Core) pullRequestOf(issue record.Issue, pr record.PullRequest) workflow.PullRequest {
	read := workflow.PullRequest{State: string(pr.State), Head: pr.HeadSHA, Draft: pr.Draft, Repo: pr.Repo, Number: int64(pr.Number),
		Unprotected: unprotectedMerge(pr), Task: pr.Task, Branch: pr.Branch, WorkingCopy: c.flow.WorkingCopyArg(issue, pr.Branch),
		MergeState: string(pr.MergeState), Mergeability: string(pr.Mergeability),
		HeadChecks: string(pr.HeadChecks), Checks: c.flow.HeadChecks(pr), NullMergeableReads: int64(pr.NullMergeableReads),
		NullMergeableSince: TimeOf(pr.NullMergeableSince), StateReadAt: TimeOf(pr.StateReadAt), EvidenceReadAt: TimeOf(pr.EvidenceReadAt),
		ConflictingHead: pr.ConflictingHead, Decision: decisionOf(pr.ReviewDecision), CommentReviews: c.flow.CommentReviews()}
	for _, push := range pr.Pushes {
		read.Pushes = append(read.Pushes, workflow.Push{Before: push.Before, SHA: push.SHA})
	}
	if pr.ReviewsRequested != nil {
		read.ReviewRequests, read.ReviewRequestsRead = int64(*pr.ReviewsRequested), true
	}
	if pr.ConflictRead != nil {
		read.ConflictRead = pr.ConflictRead.Head
	}
	return read
}

func decisionOf(d *record.ReviewDecision) workflow.ReviewDecision {
	if d == nil {
		return workflow.ReviewDecision{}
	}
	read := workflow.ReviewDecision{State: d.State, Head: d.Head, Body: d.Body, Person: d.Person, Refused: d.Refused,
		ToldHead: d.ToldStuckHead, ToldState: string(d.ToldStuckState)}
	for _, told := range d.ToldStuck {
		read.Told = append(read.Told, workflow.StuckTold{State: string(told.State), Hold: string(told.Hold)})
	}
	return read
}

func reviewsOf(reviews map[claim.Token]record.ReviewRead) []workflow.ReviewRead {
	var read []workflow.ReviewRead
	for token, review := range reviews {
		read = append(read, workflow.ReviewRead{Claim: string(token), Head: review.Head, Entry: review.Entry})
	}
	slices.SortFunc(read, func(x, y workflow.ReviewRead) int { return cmp.Compare(x.Claim, y.Claim) })
	return read
}

func childrenWaitOf(w *record.ChildrenWait) workflow.ChildrenWait {
	if w == nil {
		return workflow.ChildrenWait{}
	}
	return workflow.ChildrenWait{Owner: w.Owner.String(), Start: workflow.Phase(w.Start), Reason: w.Reason, Since: TimeOf(w.Since),
		Children: slices.Clone(w.Children)}
}

func headsOf(inputs []workflow.Input) map[string]string {
	heads := make(map[string]string, len(inputs))
	for _, input := range inputs {
		heads[input.Key] = input.Head
	}
	return heads
}

func TimeOf(t time.Time) core.Time {
	if t.IsZero() {
		return 0
	}
	return core.Time(t.UnixMilli())
}

func clockOf(t core.Time) time.Time {
	if t == 0 {
		return time.Time{}
	}
	return time.UnixMilli(int64(t)).UTC()
}
