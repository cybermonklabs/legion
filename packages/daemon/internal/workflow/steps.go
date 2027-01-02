package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/envoy/steprecord"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const defaultTask = plan.DefaultTask

type StepAgent struct {
	Session string
	Model   string
}

type stepRole string

func stepOfWalk(w Walk, place record.TaskPlace) (agent plan.AgentID, role stepRole, typ plan.Type, ok bool) {
	switch place.Kind {
	case record.PlaceRetro:
		return retroAgentID(w), "implementer", "", true
	case record.PlaceMerge:
		return "", "merger", "", true
	case record.PlaceStep:
		if named, found := record.StepAt(w.Steps, place); found {
			return stepAgentOf(w, named), stepRole(named.Role), named.Type, true
		}
	}
	return "", "", "", false
}

func stepAgentOf(w Walk, step record.PlanStep) plan.AgentID {
	if !w.Stored {
		return ""
	}
	if agent := step.PlanAgent(); !agent.Owner() {
		return agent.ID()
	}
	return ""
}

func retroAgentID(w Walk) plan.AgentID {
	for i := len(w.Steps) - 1; i >= 0; i-- {
		if w.Steps[i].Type == plan.TypeImplementation {
			return stepAgentOf(w, w.Steps[i])
		}
	}
	return ""
}

type standing struct {
	place record.StepPlace
	role  stepRole
	typ   plan.Type
	agent plan.AgentID
	at    phase.Phase
}

func standingStep(s TaskScope) (standing, bool) {
	if planHold(s) || s.walk.Wait != record.StepWaitNone {
		return standing{}, false
	}
	return stepAt(s.walk, s.issue, standingIn(s.standsAt()))
}

func standingSteps(s TaskScope) []standing {
	first, ok := standingStep(s)
	if !ok {
		return nil
	}
	w := s.walk
	steps := []standing{first}
	if places := w.joinAt(first.place.TaskPlace()); len(places) > 1 {
		for _, at := range places[1:] {
			if step, ok := stepAt(w, s.issue, placeNamed(record.TaskPlace{Kind: record.PlaceStep, Position: at}, w.steps()[at-1])); ok {
				steps = append(steps, step)
			}
		}
	}
	return steps
}

func StandingStepAgent(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) (claim.Role, plan.AgentID, bool, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return "", "", false, err
	}
	scope, err := standingScopeOn(issue, stored)
	if err != nil {
		return "", "", false, err
	}
	s, ok := standingStep(scope)
	if !ok {
		return "", "", false, nil
	}
	return claim.Role(s.role), s.agent, true, nil
}

type stepSite struct {
	at    phase.Phase
	place record.TaskPlace
	named bool
}

func standingIn(at phase.Phase) stepSite { return stepSite{at: at} }

func placeNamed(place record.TaskPlace, at phase.Phase) stepSite {
	return stepSite{at: at, place: place, named: true}
}

func (w Walk) resolveSite(site stepSite) (record.TaskPlace, bool) {
	if site == (stepSite{}) {
		return record.TaskPlace{}, false
	}
	if site.named && w.Stored {
		return site.place, true
	}
	return w.placeIn(site.at)
}

func stepAt(w Walk, issue record.Issue, site stepSite) (standing, bool) {
	s, ok := placeOnWalk(w, site)
	s.at = site.at
	return s, ok && recordsSteps(issue)
}

func placeOnWalk(w Walk, site stepSite) (standing, bool) {
	stands, ok := w.resolveSite(site)
	if !ok {
		return standing{}, false
	}
	agent, role, typ, ok := stepOfWalk(w, stands)
	if !ok {
		return standing{}, false
	}
	return standing{place: stands.StepPlace(w.Task), role: role, typ: typ, agent: agent}, true
}

func stepAgent(s TaskScope) plan.AgentID {
	step, ok := stepAt(s.walk, s.issue, standingIn(s.standsAt()))
	if !ok {
		return ""
	}
	return step.agent
}

type StepResult string

const (
	ResultPassed  StepResult = steprecord.ResultPassed
	ResultFailed  StepResult = steprecord.ResultFailed
	ResultStopped StepResult = steprecord.ResultStopped
)

func endOf(trigger TriggerKind) (result StepResult, returns bool) {
	switch trigger {
	case TriggerTesterFailed, TriggerReviewRejected, TriggerStepFailed, TriggerBackward:
		return ResultFailed, true
	}
	return ResultPassed, false
}

var stepRecordNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))

func StepID(issue string, generation uint64, place record.StepPlace, starts int64) string {
	name := fmt.Sprintf("%s/%d/%s/%s/%d/%d", issue, generation, place.Task, place.Kind, place.Place, starts)
	return uuid.NewSHA1(stepRecordNamespace, []byte(name)).String()
}

type StepEnd struct {
	Result      StepResult
	ReturnedTo  *int
	Report      string
	before      uint64
	Commit      string
	PullRequest *record.StepPullRequest
}

var stepStopped = StepEnd{Result: ResultStopped}

func (e *Engine) startStep(ctx context.Context, tx pgx.Tx, s *TaskScope, step standing, agent claim.Token, entry record.RunEntry, pull taskPull) error {
	issue := s.issue
	if err := e.settleStart(ctx, tx, issue.Key, s.taskID.String(), step.place.TaskPlace(), entry.Entry, string(step.role)); err != nil {
		return err
	}
	var err error
	if pull, err = e.resolvedFirst(ctx, tx, *s, pull); err != nil {
		return err
	}
	if pull, err = e.startPull(ctx, tx, *s, pull); err != nil {
		return err
	}
	head := headOf(pull.row)
	if pull.legacy {
		if head, err = e.taskHead(ctx, tx, s.taskID); err != nil {
			return err
		}
	}
	now := e.now().Truncate(time.Microsecond)
	drawn, err := e.variantOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	var write record.StepRecord
	place := step.place.TaskPlace()
	run, err := e.store.StartRun(ctx, tx, s.taskID, place, record.RunStart{Claim: agent, StartedAt: now,
		PullRequestRead: !pull.legacy, PullRequest: pull.row, Entry: entry, Record: func(ref record.StepRef) record.StepRecord {
			write = stepWrite(issue, drawn, step.place, step.role, step.typ, string(agent), ref.Starts())
			write.Reportable = step.place.Kind == record.PlaceStep && agent != "" && step.role != "acceptance"
			write.StartedAt = new(now)
			if head != "" {
				write.StartCommit = new(head)
			}
			return write
		}})
	if err != nil {
		return err
	}
	s.run = run.Ref
	if step.place.Kind == record.PlaceRetro {
		if err := e.markRunStartedAtRetro(ctx, tx, issue, now); err != nil {
			return err
		}
		if err := e.store.MarkRetroStarted(ctx, tx, issue.Key, issue.Generation, now); err != nil {
			return err
		}
	}
	if err := e.keepStartTotals(ctx, tx, run.Ref, &write); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, write)
}

func (e *Engine) endStep(ctx context.Context, tx pgx.Tx, run record.Run, before record.Issue, w Walk, site stepSite, end StepEnd) error {
	step, ok := stepAt(w, before, site)
	if !ok {
		return nil
	}
	drawn, err := e.variantOf(ctx, tx, before.Key)
	if err != nil {
		return err
	}
	_, err = e.endRun(ctx, tx, run, end, func(ended record.Run) record.StepRecord {
		return stepWrite(before, drawn, step.place, step.role, step.typ, string(ended.Claim), ended.Ref.Starts())
	})
	return err
}

func (e *Engine) endRun(ctx context.Context, tx pgx.Tx, run record.Run, end StepEnd, identity func(ended record.Run) record.StepRecord) (bool, error) {
	endCommit := end.Commit
	if endCommit == "" {
		head, err := e.runHead(ctx, tx, run.Ref)
		if err != nil {
			return false, err
		}
		endCommit = head
	}
	ended, ok, err := e.store.EndRun(ctx, tx, run.Ref, endCommit)
	if err != nil || !ok {
		return false, err
	}
	endedAt := e.now()
	if err := e.store.MarkRunEnded(ctx, tx, ended.Ref, endedAt); err != nil {
		return false, err
	}
	write := identity(ended)
	write.StepPullRequest = end.PullRequest
	if write.StepPullRequest == nil {
		write.StepPullRequest = record.RunPullRequestOf(ended)
	}
	if !ended.StartedAt.IsZero() {
		write.StartedAt = new(ended.StartedAt)
	}
	write.EndedAt, write.Result, write.ReturnedTo = new(endedAt), new(string(end.Result)), end.ReturnedTo
	if end.Report != "" {
		write.Report = new(end.Report)
	}
	if endCommit != "" {
		write.EndCommit = new(endCommit)
	}
	read := e.readAgent(ctx, tx, ended.Claim)
	if read.Session != "" {
		write.Session = new(read.Session)
	}
	if read.Model != "" {
		write.Model = new(read.Model)
	}
	if err := e.writeCounts(ctx, tx, ended, end.before, &write); err != nil {
		return false, err
	}
	return true, e.enqueue(ctx, tx, ended.Ref.Issue(), write)
}

func (e *Engine) reportEndedStep(ctx context.Context, tx pgx.Tx, s TaskScope, ref record.StepRef, report string) error {
	if report == "" || ref.Kind() == "" || !recordsSteps(s.issue) {
		return nil
	}
	run, ran, err := e.store.Run(ctx, tx, ref)
	if err != nil || !ran || run.Mark != record.RunEnded {
		return err
	}
	issue := s.issue
	issue.Generation = run.Ref.Generation()
	role, typ := stepRole(run.Kept.Role), plan.Type(run.Kept.Type)
	if role == "" {
		role = stepRole(run.Role)
		step, _ := record.StepAt(s.walk.Steps, ref.Place().TaskPlace())
		typ = step.Type
	}
	drawn, err := e.variantOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	write := stepWrite(issue, drawn, run.Ref.Place(), role, typ, string(run.Claim), run.Ref.Starts())
	write.Report = new(report)
	return e.enqueue(ctx, tx, issue.Key, write)
}

func recordsSteps(issue record.Issue) bool { return claim.IsIssueKey(issue.Key) }

func (e *Engine) upgradedStart(ctx context.Context, tx pgx.Tx, s TaskScope, step standing) (claim.Token, time.Time, error) {
	issue, w, at := s.issue, s.walk, step.at
	worker := w.endingRole(at)
	if worker == claim.RoleArchitect {
		agent, err := e.startAgent(ctx, tx, s, at)
		return agent, time.Time{}, err
	}
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return "", time.Time{}, err
	}
	raised := phaseRowIn(rows, issue, w, worker).EntryRaisedAt
	if at == phase.Merging {
		retro := phaseRowIn(rows, issue, w, record.PlaceRole(record.PlaceRetro, record.PlanStep{}))
		if raised.IsZero() || raised.Before(retro.CompletedAt) {
			agent, err := e.startAgent(ctx, tx, s, at)
			return agent, time.Time{}, err
		}
	}
	agent, err := placeClaim(s, at)
	return agent, raised.UTC(), err
}

func (e *Engine) startAgent(ctx context.Context, tx pgx.Tx, s TaskScope, at phase.Phase) (claim.Token, error) {
	issue := s.issue
	switch at {
	case phase.Accepting:
		return record.OwnerClaim(issue)
	case phase.Merging:
		merged, err := phaseFinishedBy(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key, s.Task(), at)
		if err != nil || merged != nil {
			return "", err
		}
	}
	return placeClaim(s, at)
}

func placeClaim(s TaskScope, at phase.Phase) (claim.Token, error) {
	w := s.walk
	worker := w.endingRole(at)
	if at == phase.Retro && ownersRetro(w) {
		return record.OwnerClaim(s.issue)
	}
	if place, ok := w.placeIn(at); ok {
		step, planned := w.stepAt(place)
		return record.StepRunClaim(s.issue.Project, s.issue.Key, worker, step, planned)
	}
	return stepClaim(s.issue, s.issue.Key, worker)
}

func agentOf(w Walk, place record.TaskPlace) claim.Agent {
	if place.Kind == record.PlaceRetro && ownersRetro(w) {
		return ""
	}
	step, planned := w.stepAt(place)
	_, claimAgent := record.PlaceAgents(step, planned, record.PlaceRoleAt(w.Steps, place))
	return claimAgent
}

func implementationAgent(w Walk, at phase.Phase) (claim.Role, bool) {
	place, _ := w.placeIn(at)
	reached := len(w.Steps)
	if _, ok := record.StepAt(w.Steps, place); ok {
		reached = place.Position
	}
	var fallback claim.Role
	var found bool
	for i, step := range slices.Backward(w.Steps) {
		if step.Type != plan.TypeImplementation {
			continue
		}
		role := claim.Role(step.Role)
		if i < reached {
			return role, true
		}
		if !found {
			fallback, found = role, true
		}
	}
	return fallback, found
}

func ownersRetro(w Walk) bool {
	return w.Stored && record.OwnersRetro(w.Steps)
}

func (e *Engine) baselineTold(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, agent claim.Agent, id plan.AgentID, token claim.Token) error {
	told := record.ToldAgent{Name: agent}
	if token != "" && told.Name != "" {
		session, held, err := e.store.ClaimSession(ctx, tx, token)
		if err != nil {
			return err
		}
		if !(supervise.Claim{SessionAgent: held}).SessionOfAnotherAgent(id) {
			told.Session = session
		}
	}
	told.BeforeOf = func() (claim.Agent, error) {
		runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
		if err != nil {
			return "", err
		}
		var before claim.Agent
		var last time.Time
		for _, run := range runs {
			place := run.Ref.Place()
			if place.Task != w.Task || run.Ref.Generation() != issue.Generation || run.StartedAt.IsZero() || !run.StartedAt.After(last) {
				continue
			}
			ran := agentOf(w, place.TaskPlace())
			if ran != "" {
				ran = tokenAgent(run.Claim)
			}
			if ran != told.Name {
				before, last = ran, run.StartedAt
			}
		}
		return before, nil
	}
	return e.store.BaselineAgentTold(ctx, tx, issue.Key, told, issue.Tree, e.now())
}

func (e *Engine) startNamedStep(ctx context.Context, tx pgx.Tx, s TaskScope, step standing, pull taskPull) error {
	agent, err := e.startAgent(ctx, tx, s, step.at)
	if err != nil {
		return err
	}
	if agent == "" {
		return e.startMadeMerge(ctx, tx, s, step, pull)
	}
	if step.at == phase.Accepting {
		place := step.place.TaskPlace()
		if err := e.baselineTold(ctx, tx, s.issue, s.walk, agentOf(s.walk, place), step.agent, agent); err != nil {
			return err
		}
	}
	return e.startStep(ctx, tx, &s, step, agent, record.RunEntry{}, pull)
}

func (e *Engine) startMadeMerge(ctx context.Context, tx pgx.Tx, s TaskScope, step standing, pull taskPull) error {
	if err := e.settleStart(ctx, tx, s.issue.Key, s.taskID.String(), step.place.TaskPlace(), 0, ""); err != nil {
		return err
	}
	latest, ran, err := e.store.LatestRun(ctx, tx, s.issue.Key, step.place)
	if err != nil {
		return err
	}
	row := pull.row
	if !pull.decided || pull.first {
		if row, err = e.store.PullRequestRowOfTask(ctx, tx, s.taskID); err != nil {
			return err
		}
	}
	return e.recordMadeMerge(ctx, tx, s.issue, step, latest, ran, headOf(row), row)
}

func (e *Engine) recordMadeMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, latest record.Run, ran bool,
	startCommit string, merged *record.PullRequest,
) error {
	starts := int64(1)
	if ran {
		starts = latest.Ref.Starts() + 1
	}
	drawn, err := e.variantOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	start := stepWrite(issue, drawn, step.place, step.role, step.typ, "", starts)
	start.StartedAt = new(e.now().Truncate(time.Microsecond))
	end := start
	end.EndedAt, end.Result = new(e.now()), new(string(ResultPassed))
	if merged != nil {
		end.StepPullRequest = &record.StepPullRequest{Repo: merged.Repo, Number: merged.Number}
	}
	if startCommit != "" {
		start.StartCommit = new(startCommit)
	}
	if endCommit := headOf(merged); endCommit != "" {
		end.EndCommit = new(endCommit)
	}
	if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, end)
}

func (e *Engine) recordUpgradedMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.TaskID, step standing) error {
	pr, err := phaseFinishedBy(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key, task.String(), phase.Merging)
	if err != nil || !record.MergedInMerging(pr, phase.Merging) {
		return err
	}
	latest, ran, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
	if err != nil || ran && latest.Ref.Generation() == issue.Generation {
		return err
	}
	row, err := e.store.PullRequestRowOfTask(ctx, tx, task)
	if err != nil {
		return err
	}
	return e.recordMadeMerge(ctx, tx, issue, step, latest, ran, "", row)
}

func stepClaim(issue record.Issue, key string, role claim.Role) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return claim.NewToken(project, key, role)
}

func stepWrite(issue record.Issue, drawn *record.StepExperiment, place record.StepPlace, role stepRole, typ plan.Type, agent string, starts int64) record.StepRecord {
	return record.StepRecord{ID: StepID(issue.Key, issue.Generation, place, starts), Task: place.Task,
		Step: place.Place, Kind: place.Kind, Role: string(role), Type: string(typ), Agent: agent, Generation: issue.Generation,
		StepExperiment: drawn}
}

func (e *Engine) variantOf(ctx context.Context, tx pgx.Tx, issue string) (*record.StepExperiment, error) {
	group, err := e.groupOf(ctx, tx, issue)
	if err != nil || group.Experiment == "" || group.Variant == "" {
		return nil, err
	}
	return &record.StepExperiment{Experiment: group.Experiment, Variant: group.Variant}, nil
}

func (e *Engine) readAgent(ctx context.Context, tx pgx.Tx, agent claim.Token) StepAgent {
	if agent == "" || e.cfg.StepAgent == nil {
		return StepAgent{}
	}
	return e.cfg.StepAgent(ctx, tx, agent)
}

func endOfTransition(w Walk, trigger TriggerKind, from phase.Phase, to stepSite, handoff record.PhaseRow) StepEnd {
	result, returns := endOf(trigger)
	end := StepEnd{Result: result}
	if into, ok := placeOnWalk(w, to); returns && ok {
		end.ReturnedTo = new(into.place.Place)
	}
	if handoff.Role == w.endingRole(from) {
		end.Report, end.Commit = handoff.HandoffRecord, handoff.HandoffCommit
	}
	if reviewed := reviewedCommitOf(trigger, handoff); reviewed != "" {
		end.Commit = reviewed
		end.PullRequest = handoff.Decision.PullRequestAt(reviewed)
	}
	return end
}

func reviewedCommitOf(trigger TriggerKind, handoff record.PhaseRow) string {
	if (trigger != TriggerReviewApproved && trigger != TriggerReviewRejected) || handoff.Decision == nil {
		return ""
	}
	return handoff.Decision.Head
}

func headOf(pr *record.PullRequest) string {
	if pr == nil || (pr.State != record.PullRequestOpen && !record.IssueMerged(pr)) {
		return ""
	}
	return pr.HeadSHA
}

func (e *Engine) taskHead(ctx context.Context, tx pgx.Tx, task record.TaskID) (string, error) {
	pr, err := e.store.PullRequestRowOfTask(ctx, tx, task)
	if err != nil {
		return "", err
	}
	return headOf(pr), nil
}

func (e *Engine) runHead(ctx context.Context, tx pgx.Tx, ref record.StepRef) (string, error) {
	run, found, err := e.store.Run(ctx, tx, ref)
	if err != nil || !found || run.PullRequest == nil {
		return "", err
	}
	pr, err := e.store.PullRequestRowByNumber(ctx, tx, run.PullRequest.Repo, run.PullRequest.Number)
	if err != nil {
		return "", err
	}
	return headOf(pr), nil
}

func (e *Engine) StartStepRecord(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	scopes, err := e.scopes(ctx, tx, issue)
	if err != nil {
		return err
	}
	handed, _ := ctx.Value(factRunsKey{}).(*factRuns)
	var runs []record.Run
	read := false
	for _, s := range scopes {
		for _, step := range standingSteps(s) {
			view := s.of(claim.Role(step.role))
			if handed != nil && handed.handsOffAt(issue.Key, s.walk.Task, view.walk.Place) {
				continue
			}
			if view.walk.Place != s.walk.Place {
				if !read {
					if runs, err = e.store.OpenRuns(ctx, tx, []string{issue.Key}); err != nil {
						return err
					}
					read = true
				}
				view.attachRun(runs)
			}
			if view.run.Kind() != "" {
				continue
			}
			if err := e.startNamedStep(ctx, tx, view, step, taskPull{}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) splitAtProfile(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token, launch uint64) error {
	if token == "" || launch <= 1 || !recordsSteps(issue) {
		return nil
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(runs, func(run record.Run) bool {
		return run.Claim == token && run.Ref.Generation() == issue.Generation
	}) {
		return nil
	}
	owned, err := record.HasTaskWorkflowImport(ctx, tx, e.store, issue.Project, issue.Key)
	if err != nil || owned {
		return err
	}
	launches, err := e.store.AgentLaunches(ctx, tx, token, 0)
	if err != nil {
		return err
	}
	actual := launches.At(launch)
	if actual == nil {
		return nil
	}
	for _, run := range runs {
		if run.Claim != token || run.Ref.Generation() != issue.Generation {
			continue
		}
		var switched uint64
		var previous string
		if run.StartTotals != nil {
			if run.StartTotals.Generation >= launch {
				continue
			}
			now := launches
			now.Generation, now.Live = launch, true
			switched = switchedAt(*run.StartTotals, now)
			previous = runProfile(*run.StartTotals, now)
		} else {
			if launches.Generation != launch {
				continue
			}
			for _, row := range launches.Launches {
				if row.Generation < launch {
					previous = row.Profile
				}
			}
			if profileRoles(previous) != profileRoles(actual.Profile) {
				switched = launch
			}
		}
		if switched == 0 {
			continue
		}
		if run.Kept.ID == "" {
			return fmt.Errorf("split the run of %s at %s/%s/%d: no kept start", issue.Key, run.Ref.Task(), run.Ref.Kind(), run.Ref.Position())
		}
		ref, err := e.startAgainAt(ctx, tx, issue, run, StepEnd{Result: ResultStopped, before: switched})
		if err != nil {
			return err
		}
		if err := e.store.KeepStartTotals(ctx, tx, ref,
			record.StartTotals{Generation: launch, FromZero: launch}); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a relaunch on another role profile ends its agent's run and starts the step again",
			"issue", issue.Key, "task", run.Ref.Task().String(), "kind", run.Ref.Kind(), "place", run.Ref.Position(), "agent", token,
			"launch", launch, "switchedAt", switched, "runProfile", previous, "launchProfile", actual.Profile)
	}
	return nil
}

func (e *Engine) startAgainAt(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.Run, end StepEnd) (record.StepRef, error) {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return record.StepRef{}, err
	}
	pull, err := e.store.PullRequestRowOfRun(ctx, tx, run.Ref)
	if err != nil {
		return record.StepRef{}, err
	}
	at := runAt{issue: run.Ref.Issue(), generation: run.Ref.Generation(), place: run.Ref.Place()}
	runs.ends[at] = end
	defer delete(runs.ends, at)
	s := TaskScope{issue: issue, taskID: run.Ref.Task(), run: run.Ref}
	step := runStanding(run)
	if err := e.startStep(ctx, tx, &s, step, run.Claim, run.Entry, decidedPull(pull)); err != nil {
		return record.StepRef{}, err
	}
	return s.run, nil
}

func runStanding(run record.Run) standing {
	return standing{place: run.Ref.Place(), role: stepRole(run.Kept.Role), typ: plan.Type(run.Kept.Type)}
}

func profileRoles(profile string) string {
	return cmp.Or(profile, runtime.LegacyRoleProfile)
}
