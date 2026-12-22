package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	core "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func (e *Engine) AcknowledgeTakeover(ctx context.Context, tx pgx.Tx, f intake.TakeoverAcknowledged) (*intake.Refusal, error) {
	if refusal, err := intake.ArchitectSessionRefusal(ctx, e.store, tx, f.Architect, f.Session); err != nil || refusal != nil {
		return refusal, err
	}
	r, census, err := e.takeInRequest(ctx, tx, f.TakeIn)
	if err != nil {
		return nil, err
	}
	if _, err := e.readTakeInCensus(ctx, tx, f.TakeIn, census, &r, true); err != nil {
		return nil, err
	}
	decision := core.AcknowledgeTakeover(r, f.Session, f.Revision)
	if decision == core.AcknowledgeStale {
		return intake.TakeInRefused(r.Issue, r.Tree, "ISSUE_CHANGED",
			fmt.Sprintf("the management revision is %d, not %d; use a new operation", r.Revision, f.Revision)), nil
	}
	reused := func() *intake.Refusal {
		return intake.TakeInRefused(r.Issue, r.Tree, "OPERATION_REUSED", "the operation belongs to different takeover terms")
	}
	take, err := e.store.TakeIn(ctx, tx, f.Operation)
	if err != nil {
		return nil, err
	}
	if take != nil && (take.Kind != record.TakeInKindTakeover || !take.MatchesTarget(r.Issue, r.Tree, r.Parent) || take.Revision != r.Revision) {
		return reused(), nil
	}
	acks, err := record.TakeoverAcknowledgements(ctx, tx, f.Operation)
	if err != nil {
		return nil, err
	}
	for _, a := range acks {
		if !a.MatchesTarget(r.Issue, r.Tree, r.Parent) || a.Revision != r.Revision {
			return reused(), nil
		}
	}
	if decision != core.AcknowledgeRecord {
		return &intake.Refusal{Status: 403, Code: "TAKEOVER_NOT_MANAGER", Message: "the session does not hold a live managing claim for " + r.Issue}, nil
	}
	if take != nil || slices.ContainsFunc(acks, func(a record.TakeoverAcknowledgement) bool { return a.Session == f.Session }) {
		return nil, nil
	}
	if err := record.PutTakeoverAcknowledgement(ctx, tx, record.TakeoverAcknowledgement{
		Operation: r.Operation, Issue: r.Issue, Tree: r.Tree, Parent: r.Parent, Revision: r.Revision, Session: f.Session,
	}); err != nil {
		return nil, err
	}
	recipient := f.Tree
	if !keepsTakeInParent(f.TakeIn) {
		recipient = f.Parent
	}
	issue, err := e.store.Issue(ctx, tx, recipient)
	if err != nil || issue == nil {
		return nil, err
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	walk, err := record.ReadOwnerWalk(ctx, e.store, tx, project, *issue)
	if err != nil {
		return nil, err
	}
	key := walk.Owner(*issue, false)
	if key == "" {
		return nil, nil
	}
	owner, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		return nil, err
	}
	return nil, e.notice(ctx, tx, recipient, record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Claim: owner,
		Reason: fmt.Sprintf("%s acknowledged takeover of %s into the tree of %s (parent %s, revision %d). Use operation %s to take it in. %s",
			f.Session, r.Issue, f.Tree, takeoverParent(f.Parent), f.Revision, f.Operation, takeoverReservationRule)})
}

func endsTakeoverAuthorityChain(managed, destination, current string, revision uint64) bool {
	return managed == destination || revision > 0 && managed != current
}

func (e *Engine) TakeOver(ctx context.Context, tx pgx.Tx, take record.TakeIn, architect claim.Token, readings []intake.DispatchIssue) (map[string]uint64, error) {
	root, err := e.store.Issue(ctx, tx, take.Tree)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, fmt.Errorf("takeover %s has no record of destination tree %s", take.Operation, take.Tree)
	}
	issues, err := e.store.IssuesByKey(ctx, tx, take.Issues)
	if err != nil {
		return nil, err
	}
	current, err := e.store.ManagementRevision(ctx, tx, take.Issue)
	if err != nil {
		return nil, err
	}
	if current != take.Revision {
		return nil, fmt.Errorf("settle takeover %s: %s has management revision %d, expected %d", take.Operation, take.Issue, current, take.Revision)
	}
	tokens, err := takeoverArchitects(issues)
	if err != nil {
		return nil, err
	}
	claims, err := e.store.RoleClaims(ctx, tx, tokens)
	if err != nil {
		return nil, err
	}
	managedAway := take.Parent != "" && take.Parent != intake.ParentKey(take.ExpectedParent)
	moved := make(map[string]uint64, len(take.Issues))
	recordedKeys := make([]string, 0, len(issues))
	for i, issue := range issues {
		recordedKeys = append(recordedKeys, issue.Key)
		moved[issue.Key] = issue.Generation
		m := record.Manager{Tree: take.Tree, ManagedAway: managedAway, Operation: take.Operation}
		if c := claims[tokens[i]]; c != nil {
			m.EndingSession = c.Session
		}
		if err := e.store.PutIssueManager(ctx, tx, issue.Key, m); err != nil {
			return nil, err
		}
		// The manager write changes the governing gate before any physical move.
		priorTree := issue.LifecycleTree()
		issue.Managing, issue.ManagedAway = m.Tree, issue.ManagedAway || m.ManagedAway
		if issue.LifecycleTree() != priorTree {
			noteTakeoverJoin(ctx, priorTree)
		}
		if issue.LifecycleTree() != priorTree && issue.DispatchStatus != record.DoneStatus {
			if err := record.QueueGatePublication(ctx, e.store, tx, e.cfg.Steps, issue, e.now()); err != nil {
				return nil, err
			}
		}
	}
	for _, key := range take.Issues {
		generation := moved[key]
		version, found, err := record.TakeoverPlanVersion(ctx, tx, key, generation)
		if err != nil {
			return nil, err
		}
		if found {
			if _, err := e.store.AddPlanGiver(ctx, tx, key, generation, version, architect, e.now()); err != nil {
				return nil, err
			}
		}
	}
	for _, reading := range readings {
		if reading.Status == "" {
			continue
		}
		if _, recorded := moved[reading.Key]; !recorded {
			refused, err := e.enterTakenChild(ctx, tx, root, reading.Key, &reading)
			if err != nil {
				return nil, err
			}
			if refused {
				continue
			}
			moved[reading.Key] = root.TreeRun()
		}
		if err := e.store.PutTakeoverReading(ctx, tx, reading.Key, reading.Parent, reading.Status, reading.Seq); err != nil {
			return nil, err
		}
	}
	issues, err = e.store.IssuesByKey(ctx, tx, recordedKeys)
	if err != nil {
		return nil, err
	}
	for _, issue := range issues {
		if err := e.tellTakenOverAcceptance(ctx, tx, issue); err != nil {
			return nil, err
		}
	}
	reason := fmt.Sprintf("%s is now managed by the tree of %s, at its generation %d; its workers keep their steps.", take.Issue, take.Tree, moved[take.Issue])
	if err := e.notice(ctx, tx, take.Tree, record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Claim: architect, Reason: reason}); err != nil {
		return nil, err
	}
	if err := e.JoinManagingTree(ctx, tx, take, nil); err != nil {
		return nil, err
	}
	return moved, nil
}

func takeoverArchitects(issues []record.Issue) ([]claim.Token, error) {
	tokens := make([]claim.Token, len(issues))
	for i, issue := range issues {
		token, err := record.OwnerClaim(issue)
		if err != nil {
			return nil, err
		}
		tokens[i] = token
	}
	return tokens, nil
}

func (e *Engine) endTakenOverArchitects(ctx context.Context, tx pgx.Tx, issues []record.Issue, managers map[string]record.Manager, keys []string, open []record.Run) (map[string]bool, error) {
	tokens, err := takeoverArchitects(issues)
	if err != nil {
		return nil, err
	}
	claims, err := e.store.RoleClaims(ctx, tx, tokens)
	if err != nil {
		return nil, err
	}
	queued, err := e.store.TakeoverClaimsEnding(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	var ending map[string]bool
	for i, token := range tokens {
		c, issue := claims[token], issues[i]
		if c == nil || c.Session == "" || c.Session != managers[issue.Key].EndingSession {
			continue
		}
		if ending == nil {
			ending = make(map[string]bool)
		}
		ending[issue.Tree] = true
		if slices.Contains(queued, issue.Key) || slices.ContainsFunc(open, func(run record.Run) bool { return run.Claim == token }) {
			continue
		}
		if err := e.queueTakeoverSessionEnd(ctx, tx, issue, token, c); err != nil {
			return nil, err
		}
	}
	return ending, nil
}

func (e *Engine) queueTakeoverSessionEnd(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token, c *record.RoleClaim) error {
	req := record.SuperviseRequest{Op: "suspend_session", Tree: c.Tree, Role: claim.RoleArchitect, Claim: token,
		Session: c.Session, Generation: issue.Generation, Reason: "another team took over the workflow"}
	if err := e.enqueue(ctx, tx, issue.Key, req); err != nil {
		return err
	}
	req.Op = "forget_session"
	return e.enqueue(ctx, tx, issue.Key, req)
}

func (e *Engine) endTakenOverRun(ctx context.Context, tx pgx.Tx, run record.Run) error {
	if run.Role != claim.RoleArchitect {
		return nil
	}
	key, ok := run.Claim.IssueKey()
	if !ok {
		return nil
	}
	issues, err := e.store.IssueManagers(ctx, tx, []string{key})
	if err != nil || issues[key].EndingSession == "" {
		return err
	}
	take, err := e.store.TakeIn(ctx, tx, issues[key].Operation)
	if err != nil || take == nil {
		return err
	}
	open, err := e.store.OpenRuns(ctx, tx, take.Issues)
	if err != nil || slices.ContainsFunc(open, func(other record.Run) bool { return other.Claim == run.Claim }) {
		return err
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	claims, err := e.store.RoleClaims(ctx, tx, []claim.Token{run.Claim})
	if err != nil {
		return err
	}
	c := claims[run.Claim]
	if c == nil || c.Session != issues[key].EndingSession {
		return nil
	}
	queued, err := e.store.TakeoverClaimsEnding(ctx, tx, []string{key})
	if err != nil || len(queued) != 0 {
		return err
	}
	return e.queueTakeoverSessionEnd(ctx, tx, *issue, run.Claim, c)
}

func (e *Engine) JoinAfterTakeover(ctx context.Context, tx pgx.Tx, closed []string, freshRuns []record.StepRef) error {
	if len(closed) == 0 {
		return nil
	}
	operations, err := e.store.TakeoversWaitingFor(ctx, tx, closed)
	if err != nil {
		return err
	}
	for _, op := range operations {
		take, err := e.store.TakeIn(ctx, tx, op)
		if err != nil {
			return err
		}
		if take != nil && take.Kind == record.TakeInKindTakeover && take.State == record.TakeInTaken {
			if err := e.JoinManagingTree(ctx, tx, *take, freshRuns); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) JoinManagingTree(ctx context.Context, tx pgx.Tx, take record.TakeIn, freshRuns []record.StepRef) error {
	managers, err := e.store.IssueManagers(ctx, tx, take.Issues)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(take.Issues))
	for _, key := range take.Issues {
		if manager := managers[key]; manager.Operation == take.Operation && manager.Tree == take.Tree {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	selected, err := e.store.IssuesByKey(ctx, tx, keys)
	if err != nil {
		return err
	}
	type retirement struct {
		epoch   uint64
		omitted []record.Issue
	}
	var retiredRoots map[string]retirement
	var retainedRoots []string
	issues := selected
	for _, issue := range selected {
		if issue.Tree == take.Tree || !claim.IsTreeRoot(issue.Key, issue.Tree) {
			continue
		}
		members, err := e.store.ReadManagement(ctx, tx, issue.Tree)
		if err != nil {
			return err
		}
		var omitted []record.Issue
		for _, member := range members {
			if !slices.Contains(keys, member.Key) && (member.Tree == issue.Tree || member.LifecycleTree() == issue.Tree) {
				issues = append(issues, member)
				omitted = append(omitted, member)
			}
		}
		// Both rosters can retain the old root, but only the receipt authorizes a move.
		epoch, retain, err := e.formerTakeoverRootEpoch(ctx, tx, issue, omitted)
		if err != nil {
			return err
		}
		if retain {
			retainedRoots = append(retainedRoots, issue.Tree)
			continue
		}
		if retiredRoots == nil {
			retiredRoots = make(map[string]retirement)
		}
		retiredRoots[issue.Tree] = retirement{epoch: epoch, omitted: omitted}
	}
	runKeys := make([]string, 0, len(issues))
	for _, issue := range issues {
		runKeys = append(runKeys, issue.Key)
	}
	runs, err := e.store.OpenRuns(ctx, tx, runKeys)
	if err != nil {
		return err
	}
	blocked, err := e.endTakenOverArchitects(ctx, tx, selected, managers, keys, runs)
	if err != nil {
		return err
	}
	for _, tree := range retainedRoots {
		if blocked == nil {
			blocked = make(map[string]bool)
		}
		blocked[tree] = true
	}
	var runTrees map[string]string
	for _, run := range runs {
		if slices.Contains(freshRuns, run.Ref) {
			continue
		}
		if runTrees == nil {
			runTrees = make(map[string]string, len(issues))
			for _, issue := range issues {
				runTrees[issue.Key] = issue.Tree
			}
		}
		tree, found := runTrees[run.Ref.Issue()]
		if !found {
			return fmt.Errorf("join managing tree: open run of %s is outside takeover %s's census", run.Ref.Issue(), take.Operation)
		}
		if blocked == nil {
			blocked = make(map[string]bool)
		}
		blocked[tree] = true
	}
	retroTrees, err := store.TakeoverRetroEnvironments(ctx, tx, runKeys)
	if err != nil {
		return fmt.Errorf("read open retros of takeover %s: %w", take.Operation, err)
	}
	for _, tree := range retroTrees {
		if tree == take.Tree {
			continue
		}
		// The saved retro owns its physical environment, even if its step is fresh
		// in this fact or only the start is queued.
		if blocked == nil {
			blocked = make(map[string]bool)
		}
		blocked[tree] = true
	}
	root, err := e.store.Issue(ctx, tx, take.Tree)
	if err != nil {
		return err
	}
	if root == nil {
		return fmt.Errorf("join managing tree for takeover %s: tree %s is not recorded", take.Operation, take.Tree)
	}
	// Linger applies to lifecycle members before they join. Its close must not gain a physical
	// member after it has already ordered the tree's stops and cleanup.
	if record.Stopped(*root) && (len(blocked) > 0 || slices.ContainsFunc(selected, func(issue record.Issue) bool { return issue.Tree != root.Key })) {
		return nil
	}
	if len(blocked) > 0 {
		// Keep ordinary joins together. An idle group whose old epoch closed can leave on its
		// own when the receiver runs again: it cannot resume in that epoch while another
		// environment continues its old work.
		var ready []string
		for _, issue := range selected {
			if issue.Tree != take.Tree && !blocked[issue.Tree] && !slices.Contains(ready, issue.Tree) {
				ready = append(ready, issue.Tree)
			}
		}
		if len(ready) == 0 {
			return nil
		}
		project, err := claim.ProjectToken(root.Project)
		if err != nil {
			return err
		}
		lifecycles, err := e.store.TreeLifecycles(ctx, tx, project, ready)
		if err != nil {
			return err
		}
		selected = slices.DeleteFunc(selected, func(issue record.Issue) bool { return !lifecycles[issue.Tree].CleanupStarted })
	}
	keys = keys[:0]
	for _, issue := range selected {
		keys = append(keys, issue.Key)
		if issue.Tree == take.Tree {
			continue
		}
		if retired, retiresRoot := retiredRoots[issue.Key]; retiresRoot {
			project, err := claim.ProjectToken(issue.Project)
			if err != nil {
				return err
			}
			if err := treelifecycle.SupersedeUnstarted(ctx, tx, project, issue.Tree); err != nil {
				return err
			}
			for _, member := range retired.omitted {
				if retired.epoch == 0 || member.LifecycleTree() != issue.Key {
					continue
				}
				remove := record.WorkspaceRemove{
					Linger: issue.Generation, Tree: member.Tree, LifecycleTree: lifecycleTreeFence(member), RetiredEpoch: retired.epoch,
				}
				if err := e.enqueue(ctx, tx, member.Key, remove); err != nil {
					return err
				}
			}
		}
		if err := e.StopLeftTree(ctx, tx, issue); err != nil {
			return err
		}
		if err := e.store.MoveTakeoverEnvironment(ctx, tx, issue, take.Tree, root.Project); err != nil {
			return err
		}
		if old := issue.LifecycleTree(); old != take.Tree {
			noteTakeoverJoin(ctx, old)
		}
	}
	return e.store.DeleteIssueManagers(ctx, tx, keys)
}

// formerTakeoverRootEpoch reads the old lifetime and whether it must stay open.
// An omitted member's work and an unfinished cleanup reservation both retain the root.
func (e *Engine) formerTakeoverRootEpoch(ctx context.Context, tx pgx.Tx, root record.Issue, omitted []record.Issue) (uint64, bool, error) {
	var byProject map[string][]string
	for _, member := range omitted {
		if member.Phase != phase.Done || member.Status != record.DoneStatus {
			return 0, true, nil
		}
		if byProject == nil {
			byProject = make(map[string][]string)
		}
		byProject[member.Project] = append(byProject[member.Project], member.Key)
	}
	for name, keys := range byProject {
		project, err := claim.ProjectToken(name)
		if err != nil {
			return 0, false, err
		}
		if used, err := store.TakeoverMembersUseEnvironment(ctx, tx, project, keys); err != nil || used {
			return 0, used, err
		}
	}
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return 0, false, err
	}
	lifecycle, found, err := e.store.TreeLifecycle(ctx, tx, project, root.Key)
	return lifecycle.Epoch, found && lifecycle.CleanupStarted && lifecycle.CleanupConfirmedAt.IsZero(), err
}

func takeoverParent(parent string) string {
	if parent == "" {
		return "none"
	}
	return parent
}

func (e *Engine) startTakenOverArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if issue.Key == issue.Tree || issue.ManagingTree() != issue.Tree || !record.InWorkflow(issue) {
		return false, nil
	}
	revision, err := e.store.ManagementRevision(ctx, tx, issue.Key)
	if err != nil || revision == 0 {
		return false, err
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return false, err
	}
	run, err := e.store.RoleRun(ctx, tx, owner, issue, claim.RoleArchitect)
	if err != nil {
		return false, err
	}
	c := run.Claim
	if c == nil || c.Session != "" {
		return false, nil
	}
	if c.State != supervise.StateRetired && c.State != supervise.StateFailed &&
		(c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByDaemon) {
		return false, nil
	}
	if architectStartQueued(run, issue.Phase) {
		return true, nil
	}
	start, err := e.childArchitectStart(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	return true, e.enqueue(ctx, tx, issue.Key, start)
}
