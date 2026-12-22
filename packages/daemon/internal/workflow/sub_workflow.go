package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// queueSubWorkflowInclusionReads records the containing merge before deciding
// whether the parent can close. View checks instead need the new task standing.
func (e *Engine) queueSubWorkflowInclusionReads(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) error {
	if s.plan != nil && pr.MergeSHA != "" && pr.HeadSHA != "" {
		bindings, err := record.TaskBindings(ctx, tx, e.store, s.plan)
		if err != nil {
			return err
		}
		var children []string
		for _, task := range s.plan.Tasks {
			b, found := bindings[task.Task]
			if !found || b.View || s.plan.TaskMerges(task) {
				continue
			}
			child, err := e.store.Issue(ctx, tx, b.Child)
			if err != nil {
				return err
			}
			var generation uint64
			if child != nil {
				generation = child.Generation
			}
			if err := e.store.PutSubWorkflowMerge(ctx, tx, record.SubWorkflowMerge{Child: b.Child, Generation: generation,
				Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA, MergeCommit: pr.MergeSHA}); err != nil {
				return err
			}
			children = append(children, b.Child)
		}
		if len(children) != 0 {
			if err := e.enqueue(ctx, tx, s.issue.Key, record.SubWorkflowInclusionRequest{
				Issue: s.issue.Key, Generation: s.issue.Generation, Repo: pr.Repo, Number: pr.Number,
				Head: pr.HeadSHA, MergeCommit: pr.MergeSHA, Children: children,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) subWorkflowCloseFacts(ctx context.Context, tx pgx.Tx, issue record.Issue, view *closeView) error {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	bindings, err := record.TaskBindings(ctx, tx, e.store, stored)
	if err != nil {
		return err
	}
	for _, task := range stored.Tasks {
		b, found := bindings[task.Task]
		if !found || b.View || task.State == record.TaskStopped || task.State == record.TaskLeft {
			continue
		}
		child, err := e.store.Issue(ctx, tx, b.Child)
		if err != nil {
			return err
		}
		if child != nil && child.Phase == phase.Done && record.TaskWorkReady(stored, task.Task, bindings) {
			defects, err := e.store.OpenDefects(ctx, tx, b.Child)
			if err != nil {
				return err
			}
			if len(defects) == 0 {
				continue
			}
		}
		if !slices.Contains(view.facts.Beneath, b.Child) {
			view.facts.OpenChildren = slices.DeleteFunc(view.facts.OpenChildren, func(key string) bool { return key == b.Child })
			view.facts.Beneath = append(view.facts.Beneath, b.Child)
			if child != nil && !slices.ContainsFunc(view.members, func(m record.Issue) bool { return m.Key == b.Child }) {
				view.members = append(view.members, *child)
			}
		}
	}
	slices.Sort(view.facts.Beneath)
	if issue.Merge.Merged() {
		return e.readSubWorkflowMergeEvidence(ctx, tx, issue, &view.facts)
	}
	return nil
}

func (e *Engine) readSubWorkflowMergeEvidence(ctx context.Context, tx pgx.Tx, issue record.Issue, facts *record.CloseFacts) error {
	b, found, err := e.store.SubWorkflowOf(ctx, tx, issue.Key)
	if err != nil || !found || b.View {
		return err
	}
	merges, err := e.store.SubWorkflowMerges(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, merge := range merges {
		if merge.Generation != issue.Generation || len(merge.RequiredHeads) == 0 {
			continue
		}
		pr, err := e.pullRequest(ctx, tx, merge.Repo, merge.Number)
		if err != nil {
			return err
		}
		if pr != nil && record.IssueMerged(pr) && pr.MergeSHA == merge.MergeCommit {
			facts.Merges = append(facts.Merges, pr.MergeSnapshot())
		}
	}
	return nil
}

// The receipt activates the decisions already taken at staging, not a second registration.
type stagedSubWorkflowVersion struct {
	Fact         intake.PlanGiven
	Version      record.PlanVersion
	Tasks        []record.PlanTask
	Steps        []record.PlanStep
	Removals     []string
	Replacements []string
	Changed      []string
	TextOnly     []string
	PassedOver   bool
	Bindings     []record.SubWorkflow
	Children     []intake.SubWorkflowChild
}

func StagedSubWorkflowChildren(staged record.StagedPlanVersion) ([]intake.SubWorkflowChild, error) {
	var version struct{ Children []intake.SubWorkflowChild }
	if err := json.Unmarshal(staged.Fact, &version); err != nil {
		return nil, fmt.Errorf("read children of staged operation %s: %w", staged.Operation, err)
	}
	return version.Children, nil
}

func (e *Engine) stageSubWorkflow(ctx context.Context, tx pgx.Tx, f intake.PlanGiven, g givenVersion) (intake.Result, error) {
	var bindings []record.SubWorkflow
	var children []intake.SubWorkflowChild
	for _, task := range f.Plan.Tasks {
		child := task.SubWorkflowChild()
		if child == "" {
			continue
		}
		b, found, err := e.store.SubWorkflowOf(ctx, tx, child)
		if err != nil {
			return intake.Result{}, err
		}
		bindings = append(bindings, record.SubWorkflow{Child: child, Issue: f.Issue, Generation: f.Generation,
			Task: task.ID, BlockID: task.BlockID, Owner: task.SubOwnerRole(), Revision: b.Revision})
		if !found || b.Owner != task.SubOwnerRole() {
			children = append(children, intake.SubWorkflowChild{Child: child, Task: task.ID, BlockID: task.BlockID, ManagerRole: task.SubOwnerRole()})
		}
	}
	if len(children) == 0 {
		return intake.Result{}, nil
	}
	operation := intake.StagedPlanOperation(f.Issue, f.Plan.ArtifactID, f.Plan.Version)
	claims, err := e.store.RoleClaims(ctx, tx, []claim.Token{f.GivenBy})
	if err != nil {
		return intake.Result{}, err
	}
	owner := claims[f.GivenBy]
	if owner == nil || owner.Session == "" {
		return intake.Result{Unspent: true, Refusal: &intake.Refusal{Status: 403, Code: "ARCHITECT_REQUIRED",
			Message: "the session no longer holds the plan's registering claim"}}, nil
	}
	tree := owner.Tree
	if f.Generation != 0 && g.issue != nil {
		tree = g.issue.Tree
	}
	take, refused, err := e.TakeIn(ctx, tx, intake.TakeIn{Kind: intake.SubWorkflowTakeIn, Operation: operation,
		Tree: tree, Parent: f.Issue, Session: owner.Session,
		Architect: f.GivenBy, SubWorkflowChildren: children}, nil)
	if err != nil || refused != nil {
		return intake.Result{Refusal: refused, Unspent: refused != nil}, err
	}
	v := stagedSubWorkflowVersion{Fact: f, Version: g.version, Tasks: g.tasks, Steps: g.steps,
		Changed: g.changed, TextOnly: g.textOnly, PassedOver: g.passedOver != nil,
		Bindings: bindings, Children: children}
	if g.stored != nil {
		for _, task := range g.stored.Tasks {
			if g.taskDiff.Removes(task.Task) {
				v.Removals = append(v.Removals, task.Task)
			}
			if g.taskDiff.Replaces(task.Task) {
				v.Replacements = append(v.Replacements, task.Task)
			}
		}
	}
	payload, err := json.Marshal(v)
	if err != nil {
		return intake.Result{}, err
	}
	expected := 0
	if g.stored != nil {
		expected = g.stored.Version.Version
	}
	if g.passedOver != nil {
		expected = g.passedOver.Version
	}
	staged := record.StagedPlanVersion{Issue: f.Issue, Generation: f.Generation, ArtifactID: f.Plan.ArtifactID,
		Version: f.Plan.Version, ExpectedVersion: expected, Fact: payload, Operation: operation, CreatedAt: e.now(), State: "pending"}
	written, err := e.store.PutStagedPlanVersion(ctx, tx, staged)
	if err != nil {
		return intake.Result{}, err
	}
	if !written {
		existing, err := e.store.StagedPlanVersion(ctx, tx, operation)
		return intake.Result{StagedPlan: existing, Unspent: true}, err
	}
	if err := e.store.PutTakeIn(ctx, tx, take); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{StagedPlan: &staged}, e.enqueue(ctx, tx, f.Issue, record.TakeInWrite{Operation: operation, Architect: f.GivenBy})
}

func (e *Engine) subWorkflowTakeIn(ctx context.Context, tx pgx.Tx, f intake.TakeIn) (record.TakeIn, *intake.Refusal, error) {
	children := f.SubWorkflowChildren
	if len(children) == 0 {
		return record.TakeIn{}, nil, fmt.Errorf("reserve sub-workflow operation %s: no children", f.Operation)
	}
	keys := make([]string, len(children))
	for i, child := range children {
		keys[i] = child.Child
	}
	if pending, err := treelifecycle.TakingIn(ctx, tx, keys); err != nil || pending != "" {
		return record.TakeIn{}, refusalUnless(err, intake.TakeInRefused(children[0].Child, f.Tree, "TAKE_IN_PENDING", pending+" is pending")), err
	}
	return record.TakeIn{Operation: f.Operation, Parent: f.Parent, Tree: f.Tree, Session: f.Session,
		Kind: intake.SubWorkflowTakeIn, State: record.TakeInPending, Issue: children[0].Child,
		Task: children[0].Task, BlockID: children[0].BlockID, Issues: keys}, nil, nil
}

func (e *Engine) SettleSubWorkflow(ctx context.Context, tx pgx.Tx, take record.TakeIn, receipt intake.TakeInSettled) error {
	staged, err := e.store.StagedPlanVersion(ctx, tx, take.Operation)
	if err != nil {
		return err
	}
	if staged == nil || receipt.Taken && staged.State == "refused" {
		return fmt.Errorf("settle sub-workflow operation %s: no matching staged reservation", take.Operation)
	}
	if staged.State != "pending" {
		return nil
	}
	if !receipt.Taken {
		if receipt.Refusal == nil || receipt.Refusal.Code == "" {
			return fmt.Errorf("refused sub-workflow operation %s has no refusal", take.Operation)
		}
		refused := receipt.Refusal
		take.State, take.RefusalCode, take.RefusalMessage = record.TakeInRefused, refused.Code, refused.Message
		if err := e.store.SettleTakeIn(ctx, tx, take, nil); err != nil {
			return err
		}
		if err := e.store.SettleStagedPlanVersion(ctx, tx, take.Operation, string(take.State), refused.Code, refused.Message); err != nil {
			return err
		}
		return e.notice(ctx, tx, staged.Issue, record.Notice{Kind: record.TakeInRefusedNotice, Claim: receipt.Architect,
			Reason: fmt.Sprintf("Version %d of the plan was not selected: %s. %s", staged.Version, refused.Code, refused.Message)})
	}
	var v stagedSubWorkflowVersion
	if err := json.Unmarshal(staged.Fact, &v); err != nil {
		return fmt.Errorf("read the staged version of %s: %w", staged.Issue, err)
	}
	parent, err := e.store.Issue(ctx, tx, staged.Issue)
	if err != nil {
		return err
	}
	if parent == nil && staged.Generation != 0 {
		return fmt.Errorf("apply committed sub-workflow receipt %s: no issue record for %s", take.Operation, staged.Issue)
	}
	prior, err := e.store.Plan(ctx, tx, staged.Issue, staged.Generation)
	if err != nil {
		return err
	}
	v.Fact.Generation, v.Version.Generation = staged.Generation, staged.Generation
	for i := range v.Tasks {
		v.Tasks[i].Generation = staged.Generation
	}
	for i := range v.Steps {
		v.Steps[i].Generation = staged.Generation
	}
	if err := applySubWorkflowRevisions(v.Bindings, receipt, take.Issues, staged.Generation); err != nil {
		return err
	}
	given := givenVersion{issue: parent, recorded: staged.Generation != 0, stored: prior, changed: v.Changed,
		textOnly: v.TextOnly, stagedRemovals: v.Removals, stagedReplacements: v.Replacements,
		source: v.Version.Source, version: v.Version, tasks: v.Tasks,
		steps: v.Steps, partsOnly: v.Version.PartsOnly}
	if v.PassedOver && prior != nil && prior.Version.Version == staged.ExpectedVersion {
		given.passedOver, given.stored = &prior.Version, nil
	}
	// Keep the staged registration's fixed-ref observations when its receipt
	// activates a version that also restores a previously removed task.
	if err := e.readReaddedTasks(ctx, tx, v.Fact, &given); err != nil {
		return err
	}
	// Only the children in the receipt change environment. A pending root start
	// keeps its old tree so that it cannot become a task of the child architect.
	children, err := e.store.IssuesByKey(ctx, tx, take.Issues)
	if err != nil {
		return err
	}
	for _, child := range children {
		if child.Tree != take.Tree {
			if err := e.store.MoveIssueEnvironment(ctx, tx, child, take.Tree, child.Project); err != nil {
				return err
			}
		}
	}
	take.State = record.TakeInTaken
	if err := e.store.SettleTakeIn(ctx, tx, take, nil); err != nil {
		return err
	}
	if err := e.store.SettleStagedPlanVersion(ctx, tx, take.Operation, string(take.State), "", ""); err != nil {
		return err
	}
	_, err = e.applyGivenVersion(ctx, tx, v.Fact, given, v.Bindings)
	return err
}

func applySubWorkflowRevisions(bindings []record.SubWorkflow, receipt intake.TakeInSettled, children []string, generation uint64) error {
	for i := range bindings {
		b := &bindings[i]
		b.Generation = generation
		if !slices.Contains(children, b.Child) {
			continue
		}
		found := slices.IndexFunc(receipt.SubWorkflowChildren, func(c intake.SubWorkflowChildReceipt) bool { return c.Child == b.Child })
		if found < 0 || receipt.SubWorkflowChildren[found].ManagementRevision <= 0 {
			return fmt.Errorf("committed sub-workflow receipt %s has no revision for %s", receipt.Operation, b.Child)
		}
		b.Revision = receipt.SubWorkflowChildren[found].ManagementRevision
	}
	return nil
}

func (e *Engine) writeSubWorkflowDefinitions(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, bindings []record.SubWorkflow) error {
	if bindings == nil {
		for _, task := range fact.Plan.Tasks {
			if child := task.SubWorkflowChild(); child != "" {
				bindings = append(bindings, record.SubWorkflow{Child: child, Issue: fact.Issue, Generation: fact.Generation,
					Task: task.ID, BlockID: task.BlockID, Owner: task.SubOwnerRole()})
			}
		}
	}
	if err := e.store.PutSubWorkflows(ctx, tx, fact.Issue, fact.Generation, bindings); err != nil {
		return err
	}
	if len(bindings) != 0 {
		parent, err := e.store.Plan(ctx, tx, fact.Issue, fact.Generation)
		if err != nil {
			return err
		}
		for _, b := range bindings {
			changed, err := record.SetSubWorkflowPartsOnly(ctx, tx, b.Child, !parent.MergesTask(b.Task))
			if err != nil {
				return err
			}
			if changed {
				if _, err := e.store.InvalidateSubWorkflowReport(ctx, tx, b.Child); err != nil {
					return err
				}
			}
		}
	}
	if fact.Generation != 0 {
		version := record.PlanVersion{Issue: fact.Issue, Generation: fact.Generation, ArtifactID: fact.Plan.ArtifactID, Version: fact.Plan.Version}
		for _, task := range fact.Plan.Tasks {
			if task.Owner != "" && task.IssueRef == "" {
				if err := e.queueSubWorkflowView(ctx, tx, version, task.ID, task.BlockID); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (e *Engine) queueSubWorkflowView(ctx context.Context, tx pgx.Tx, version record.PlanVersion, task, block string) error {
	_, found, err := e.store.SubWorkflowForTask(ctx, tx, version.Issue, version.Generation, task)
	if err != nil || found {
		return err
	}
	queued, err := record.SubWorkflowBindQueued(ctx, tx, version.Issue, block)
	if err != nil || queued {
		return err
	}
	return e.enqueue(ctx, tx, version.Issue, record.SubWorkflowBindRequest{
		Issue: version.Issue, Generation: version.Generation, Task: task, BlockID: block,
		ArtifactID: version.ArtifactID, Version: version.Version,
	})
}

// SubWorkflowMilestone snapshots only planned steps, so a merge or retro start does not
// replace the work attempt that the owner reported.
func SubWorkflowMilestone(ctx context.Context, tx pgx.Tx, store record.Store, child string) (record.SubWorkflowMilestone, error) {
	var m record.SubWorkflowMilestone
	b, found, err := store.SubWorkflowOf(ctx, tx, child)
	if err != nil || !found || b.View {
		return m, err
	}
	m.Binding = b
	issue, err := store.Issue(ctx, tx, child)
	if err != nil || issue == nil {
		return m, err
	}
	m.Generation = issue.Generation
	stored, err := store.Plan(ctx, tx, child, issue.Generation)
	if err != nil || stored == nil {
		return m, err
	}
	m.Version = stored.Version.Version
	bindings, err := record.TaskBindings(ctx, tx, store, stored)
	if err != nil {
		return m, err
	}
	runs, err := store.Runs(ctx, tx, []string{child})
	if err != nil {
		return m, err
	}
	attempts := make(map[record.StepPlace]record.Run, len(runs))
	for _, run := range runs {
		if run.Ref.Generation() == issue.Generation {
			attempts[run.Ref.Place()] = run
		}
	}
	pulls, err := store.TaskPullRequestRows(ctx, tx, child)
	if err != nil {
		return m, err
	}
	var evidence []record.Attestation
	if stored.TaskAttestations {
		evidence, err = store.Attestations(ctx, tx, child, issue.Generation)
		if err != nil {
			return m, err
		}
	}
	for _, task := range stored.Tasks {
		steps := stored.Steps[task.Task]
		if nested, bound := bindings[task.Task]; bound && !nested.View {
			if !record.TaskWorkReady(stored, task.Task, bindings) {
				m.Pending = append(m.Pending, task.Task)
				continue
			}
			if m.Nested == nil {
				m.Nested = map[string]record.SubWorkflowNestedFence{}
			}
			m.Nested[task.Task] = record.SubWorkflowNestedFence{Child: nested.Child, ReportRevision: nested.ReportRevision}
			for repo, head := range nested.ReportedHeads {
				m.Inputs = append(m.Inputs, record.SubWorkflowInput{Task: task.Task, Repo: repo, Head: head})
			}
		}
		if len(steps) == 0 {
			if _, bound := m.Nested[task.Task]; !bound {
				m.Pending = append(m.Pending, task.Task)
			}
			continue
		}
		last := record.StepPlace{Task: task.Task, Kind: record.PlaceStep, Place: len(steps)}
		run, found := attempts[last]
		ready := task.State == record.TaskDone
		if !ready && !task.Merges && stored.TaskMerges(task) {
			ready = task.Place.Kind == record.PlaceRetro || task.Place.Kind == record.PlaceMerge ||
				task.Place.Kind == record.PlaceStep && task.Place.Position == last.Place && task.StepWait == record.StepWaitAttestation
			if ready && stored.TaskAttestations {
				ready = currentSubWorkflowAttestations(stored, task, evidence, attempts)
			}
		}
		if !ready || !found || run.Mark == record.RunOpen {
			m.Pending = append(m.Pending, task.Task)
			continue
		}
		if m.Tasks == nil {
			m.Tasks = make(map[string]record.SubWorkflowTaskFence, len(stored.Tasks))
		}
		m.Tasks[task.Task] = record.SubWorkflowTaskFence{Place: last, Starts: run.Ref.Starts(), PassedHead: task.PassedHead}
		repo, head := issue.Repo, task.PassedHead
		for _, pr := range pulls {
			if pr.Task == task.Task && (pr.HeadSHA == task.PassedHead || pr.MergedAsOwn) {
				repo = pr.Repo
				if task.Merges && record.IssueMerged(&pr) {
					head = pr.MergeSHA
				}
				break
			}
		}
		if head != "" {
			m.Inputs = append(m.Inputs, record.SubWorkflowInput{Task: task.Task, Repo: strings.ToLower(repo), Head: head})
		}
	}
	slices.SortFunc(m.Inputs, func(a, b record.SubWorkflowInput) int {
		return cmp.Or(cmp.Compare(a.Task, b.Task), cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Head, b.Head))
	})
	return m, nil
}

func currentSubWorkflowAttestations(stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation, attempts map[record.StepPlace]record.Run) bool {
	for _, attester := range stored.Tasks {
		for _, step := range stored.Steps[attester.Task] {
			if !slices.Contains(stored.AttestedInputs(attester.Task, step.Position), task.Task) {
				continue
			}
			run, found := attempts[record.StepPlace{Task: attester.Task, Kind: record.PlaceStep, Place: step.Position}]
			if !found || !slices.ContainsFunc(evidence, func(a record.Attestation) bool {
				return a.Task == task.Task && a.Attester == attester.Task && a.Position == step.Position &&
					a.Entry == run.Entry.Entry && a.Attempt == attester.JoinAttempt && a.SourceHead == task.PassedHead && a.Verdict == "pass"
			}) {
				return false
			}
		}
	}
	return true
}

func subWorkflowReportCurrent(m record.SubWorkflowMilestone) bool {
	b := m.Binding
	return b.ReportCurrent && b.Started && len(m.Pending) == 0 && b.ReportedGeneration == m.Generation &&
		b.ReportedVersion == m.Version && maps.Equal(b.ReportedTasks, m.Tasks) && maps.Equal(b.ReportedNested, m.Nested)
}

func (e *Engine) subWorkflowReported(ctx context.Context, tx pgx.Tx, f intake.SubWorkflowReported) (intake.Result, error) {
	owner, err := record.OwnerClaim(record.Issue{Key: f.Issue, Project: claim.ProjectOfKey(f.Issue)})
	if err != nil {
		return intake.Result{}, err
	}
	if f.By != owner {
		return intake.Result{Unspent: true, Refusal: intake.IssueOutsideTree(f.Issue, f.By, "report_sub_workflow")}, nil
	}
	if refusal, err := intake.ArchitectSessionRefusal(ctx, e.store, tx, owner); err != nil || refusal != nil {
		return intake.Result{Unspent: refusal != nil, Refusal: refusal}, err
	}
	m, err := SubWorkflowMilestone(ctx, tx, e.store, f.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	refuse := func(code, message string) (intake.Result, error) {
		return intake.Result{Unspent: true, Refusal: &intake.Refusal{Status: 409, Code: code, Message: message}}, nil
	}
	if m.Binding.Child == "" || m.Version < 1 || m.Generation != f.Generation || m.Version != f.Version {
		return refuse("REPORT_STALE", fmt.Sprintf("read the current sub-workflow generation and plan of %s and report again", f.Issue))
	}
	if basis := f.Basis; basis != nil && (basis.BindingRevision != m.Binding.Revision || basis.ReportRevision != m.Binding.ReportRevision) {
		return refuse("REPORT_STALE", fmt.Sprintf("the binding or report of %s changed; read the child and report again", f.Issue))
	}
	if !m.Binding.Started || len(m.Pending) != 0 {
		return refuse("PARTS_NOT_DONE", fmt.Sprintf("finish the pending work of %s before reporting: %s", f.Issue, strings.Join(m.Pending, ", ")))
	}
	if !maps.Equal(f.Tasks, m.Tasks) || !maps.Equal(f.Nested, m.Nested) {
		return refuse("REPORT_STALE", fmt.Sprintf("a step or nested report of %s changed; read the new attempts and report again", f.Issue))
	}
	noWork := len(m.Inputs) == 0
	if noWork != (len(f.Heads) == 0) || !slices.Equal(f.Inputs, m.Inputs) || slices.ContainsFunc(m.Inputs, func(input record.SubWorkflowInput) bool {
		return f.Heads[input.Repo] == ""
	}) {
		return refuse("PARTS_NOT_JOINED", fmt.Sprintf("report a joined head that contains the passed parts of %s in each repository", f.Issue))
	}
	changed, err := e.store.PutSubWorkflowReport(ctx, tx, f.Issue, f.Generation, f.Version, f.Heads, f.Tasks, f.Nested)
	if err != nil || !changed {
		return intake.Result{Duplicate: err == nil}, err
	}
	if noWork {
		issue, err := e.store.Issue(ctx, tx, f.Issue)
		if err != nil {
			return intake.Result{}, err
		}
		if issue != nil && record.InWorkflow(*issue) && issue.OwnState != record.IssueVerifying {
			if err := e.enterBoundChildVerification(ctx, tx, *issue); err != nil {
				return intake.Result{}, err
			}
		}
		return intake.Result{}, e.subWorkflowChanged(ctx, tx, f.Issue)
	}
	merges, err := e.store.SubWorkflowMerges(ctx, tx, f.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if !slices.ContainsFunc(merges, func(m record.SubWorkflowMerge) bool { return m.Generation == f.Generation && len(m.RequiredHeads) > 0 }) {
		for _, merge := range merges {
			if len(merge.RequiredHeads) == 0 {
				if err := e.enqueue(ctx, tx, m.Binding.Issue, record.SubWorkflowInclusionRequest{
					Issue: m.Binding.Issue, Generation: m.Binding.Generation, Repo: merge.Repo, Number: merge.Number,
					Head: merge.Head, MergeCommit: merge.MergeCommit, Children: []string{f.Issue},
				}); err != nil {
					return intake.Result{}, err
				}
			}
		}
	}
	if err := pastTheSinksHold(e.coreEvents.Settle(ctx, tx, f.Issue, "sub-workflow-reported:"+f.Issue)); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.subWorkflowChanged(ctx, tx, f.Issue)
}

func (e *Engine) subWorkflowChanged(ctx context.Context, tx pgx.Tx, issue string) error {
	if err := e.publishSubWorkflowProgress(ctx, tx, issue); err != nil {
		return err
	}
	for child := issue; child != ""; {
		b, found, err := e.store.SubWorkflowOf(ctx, tx, child)
		if err != nil || !found || b.View {
			return err
		}
		if b.ReportCurrent {
			m, err := SubWorkflowMilestone(ctx, tx, e.store, child)
			if err != nil {
				return err
			}
			if !subWorkflowReportCurrent(m) {
				if _, err := e.store.InvalidateSubWorkflowReport(ctx, tx, child); err != nil {
					return err
				}
			}
		}
		parent, err := e.store.Issue(ctx, tx, b.Issue)
		if err != nil || parent == nil {
			return err
		}
		switch {
		case parent.Phase == phase.Verifying:
			if err := e.askCloseRead(ctx, tx, *parent); err != nil {
				return err
			}
		case b.Started && record.InWorkflow(*parent):
			if err := e.WriteIssue(ctx, tx, *parent); err != nil {
				return err
			}
			if err := e.StartReady(ctx, tx, *parent, b.Task, claim.RoleSubOwner); err != nil {
				return err
			}
		}
		if err := e.store.QueueSubWorkflowState(ctx, tx, *parent, e.now()); err != nil {
			return err
		}
		child = b.Issue
	}
	return nil
}

// queueBoundParentsProgress retracts an earlier generation's inclusion from Dispatch when
// the child starts a new change, before it has another plan or report to publish.
func (e *Engine) queueBoundParentsProgress(ctx context.Context, tx pgx.Tx, child string, due time.Time) error {
	binding, found, err := e.store.SubWorkflowOf(ctx, tx, child)
	if err != nil || !found || binding.View {
		return err
	}
	parent, err := e.store.Issue(ctx, tx, binding.Issue)
	if err != nil || parent == nil {
		return err
	}
	return e.store.QueueSubWorkflowState(ctx, tx, *parent, due)
}

func (e *Engine) subWorkflowBound(ctx context.Context, tx pgx.Tx, f intake.SubWorkflowBound) error {
	if !f.View {
		return nil
	}
	stored, err := e.store.Plan(ctx, tx, f.Issue, f.Generation)
	if err != nil || stored == nil {
		return err
	}
	task, ok := stored.TaskOf(f.Task)
	if !ok || task.BlockID != f.BlockID || task.Owner == "" {
		return nil
	}
	if _, bound := stored.SubWorkflowInputs[f.Task]; bound {
		return nil
	}
	if err := e.store.PutSubWorkflowBinding(ctx, tx, f.Issue, f.Generation, f.Task, f.Child, f.Revision); err != nil {
		return err
	}
	return e.publishSubWorkflowProgress(ctx, tx, f.Issue)
}

func (e *Engine) publishSubWorkflowProgress(ctx context.Context, tx pgx.Tx, key string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	bindings, err := record.TaskBindings(ctx, tx, e.store, stored)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(stored.Tasks, func(task record.PlanTask) bool { return task.Owner != "" }) {
		if err := e.store.QueueSubWorkflowState(ctx, tx, *issue, e.now()); err != nil {
			return err
		}
	}
	for _, task := range stored.Tasks {
		b, found := bindings[task.Task]
		if found && b.View && task.State == record.TaskDone {
			if err := e.askCloseRead(ctx, tx, record.Issue{Key: b.Child, Generation: b.Generation}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) subWorkflowViewChecksRead(ctx context.Context, tx pgx.Tx, f intake.CloseChecksRead) error {
	if f.Failure != "" || f.Answer == nil || f.ViewStatus == record.DoneStatus || f.ViewStatus == "backlog" || f.ViewStatus == "icebox" {
		return nil
	}
	b, found, err := e.store.SubWorkflowOf(ctx, tx, f.Issue)
	if err != nil || !found || !b.View || b.Generation != f.Generation {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, b.Issue, b.Generation)
	if err != nil || stored == nil {
		return err
	}
	task, ok := stored.TaskOf(b.Task)
	if !ok || task.State != record.TaskDone {
		return nil
	}
	if len(record.UnapprovedChecks(f.Answer.Approval)) != 0 || slices.ContainsFunc(f.Answer.Results.Checks, func(c dispatch.CheckBlock) bool {
		return record.CloseCheckOf(c).State != record.CheckStatePass
	}) {
		return e.askCloseReadAt(ctx, tx, record.Issue{Key: b.Child, Generation: b.Generation}, e.now().Add(time.Minute))
	}
	queued, err := e.store.OutboxQueued(ctx, tx, b.Child, record.OutboxKindDispatchStatus)
	if err != nil || queued {
		return err
	}
	return e.enqueue(ctx, tx, b.Child, record.OrdinaryStatusWrite("done", f.ViewStatus, ""))
}

func (e *Engine) subWorkflowIncluded(ctx context.Context, tx pgx.Tx, f intake.SubWorkflowIncluded) error {
	r := f.Request
	pr, err := e.pullRequest(ctx, tx, r.Repo, r.Number)
	if err != nil || pr == nil || !record.IssueMerged(pr) || pr.HeadSHA != r.Head || pr.MergeSHA != r.MergeCommit {
		return err
	}
	if pr.Issue != r.Issue {
		parent, err := e.store.Issue(ctx, tx, r.Issue)
		if err != nil || parent == nil || parent.Generation != r.Generation || parent.Merge.Number != r.Number ||
			parent.Merge.SHA != r.MergeCommit || !e.sameRepository(parent.Merge.Repo, r.Repo) {
			return err
		}
	}
	for _, key := range r.Children {
		revision, included := f.Children[key]
		if !included {
			continue
		}
		m, err := SubWorkflowMilestone(ctx, tx, e.store, key)
		if err != nil {
			return err
		}
		b := m.Binding
		if b.Issue != r.Issue || b.Generation != r.Generation || b.ReportRevision != revision || !subWorkflowReportCurrent(m) {
			continue
		}
		merges, err := e.store.SubWorkflowMerges(ctx, tx, key)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(merges, func(mrg record.SubWorkflowMerge) bool {
			return mrg.Generation == m.Generation && len(mrg.RequiredHeads) > 0
		}) {
			continue
		}
		i := slices.IndexFunc(merges, func(mrg record.SubWorkflowMerge) bool {
			return mrg.Repo == r.Repo && mrg.Number == r.Number && mrg.Head == r.Head && mrg.MergeCommit == r.MergeCommit &&
				len(mrg.RequiredHeads) == 0
		})
		if i == -1 {
			continue
		}
		child, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if child == nil || !record.InWorkflow(*child) {
			continue
		}
		merge := merges[i]
		merge.Generation, merge.RequiredHeads = m.Generation, b.ReportedHeads
		if err := e.store.PutSubWorkflowMerge(ctx, tx, merge); err != nil {
			return err
		}
		if err := e.enterSubWorkflowVerifying(ctx, tx, *child, *pr); err != nil {
			return err
		}
		stored, err := e.store.Plan(ctx, tx, child.Key, child.Generation)
		if err != nil {
			return err
		}
		if err := e.queueSubWorkflowInclusionReads(ctx, tx, TaskScope{issue: *child, plan: stored}, *pr); err != nil {
			return err
		}
		if err := e.subWorkflowChanged(ctx, tx, child.Key); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) enterSubWorkflowVerifying(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) error {
	if _, err := e.keepMergeOfRun(ctx, tx, &issue, pr); err != nil {
		return err
	}
	return e.enterBoundChildVerification(ctx, tx, issue)
}

func (e *Engine) enterBoundChildVerification(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if err := e.endSlotBinding(ctx, tx, &issue); err != nil {
		return err
	}
	if err := e.status(ctx, tx, issue, PhaseStatus(phase.Verifying), ""); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return err
	}
	// No child merger ran for this verification or owes a report.
	issue.Phase, issue.OwnState, issue.Status, issue.MergerCompletionOwed = phase.Verifying, record.IssueVerifying, PhaseStatus(phase.Verifying), false
	return e.EnterVerifyingUnmerged(ctx, tx, issue)
}

func (e *Engine) takeSubWorkflowTaskMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) (bool, error) {
	if s.plan == nil || !s.plan.PartsOnly || !s.plan.MergesTask(s.Task()) {
		return false, nil
	}
	place := record.TaskPlace{Kind: record.PlaceMerge}
	if err := e.nameMoveEnd(ctx, s, TriggerPullRequestMerged, placeNamed(place, phase.Done), record.PhaseRow{HandoffCommit: pr.HeadSHA}); err != nil {
		return false, err
	}
	if err := e.store.MoveTask(ctx, tx, s.walk.ID, place, record.TaskDone); err != nil {
		return false, err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, s.issue.Key, e.now()); err != nil {
		return false, err
	}
	written, err := e.writeIssue(ctx, tx, s.issue)
	if err != nil {
		return false, err
	}
	if err := e.StartReady(ctx, tx, written, s.Task(), claim.RoleMerger); err != nil {
		return false, err
	}
	if err := e.queueSubWorkflowInclusionReads(ctx, tx, s, pr); err != nil {
		return true, err
	}
	return true, e.subWorkflowChanged(ctx, tx, s.issue.Key)
}
