package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func (e *Engine) AcknowledgeTakeover(ctx context.Context, tx pgx.Tx, f intake.TakeoverAcknowledged) (*intake.Refusal, error) {
	take, err := e.store.TakeIn(ctx, tx, f.Operation)
	if err != nil {
		return nil, err
	}
	if take != nil && (take.Kind != record.TakeInKindTakeover || !take.MatchesTarget(f.Issue, f.Tree, f.Parent) || take.Revision != f.Revision) {
		return intake.TakeInRefused(f.Issue, f.Tree, "OPERATION_REUSED", "the operation belongs to different takeover terms"), nil
	}
	claimed, err := e.store.TaskClaim(ctx, tx, f.Operation)
	if err != nil {
		return nil, err
	}
	if claimed != nil {
		return intake.TakeInRefused(f.Issue, f.Tree, "OPERATION_REUSED", "the operation belongs to a subset claim"), nil
	}
	manages, err := e.canAcknowledgeTakeover(ctx, tx, f)
	if err != nil {
		return nil, err
	}
	if !manages {
		return &intake.Refusal{Status: 403, Code: "TAKEOVER_NOT_MANAGER", Message: "the session does not hold a started managing claim for " + f.Issue}, nil
	}
	if take == nil {
		take = &record.TakeIn{Operation: f.Operation, Issue: f.Issue, Tree: f.Tree, Parent: f.Parent, Revision: f.Revision,
			Kind: record.TakeInKindTakeover, State: record.TakeInAcknowledged, Issues: []string{f.Issue}}
	} else if take.State != record.TakeInAcknowledged || slices.Contains(take.Acknowledged, f.Session) {
		return nil, nil
	}
	take.Acknowledged = append(take.Acknowledged, f.Session)
	if err := e.store.PutTakeIn(ctx, tx, *take); err != nil {
		return nil, err
	}
	return nil, e.notice(ctx, tx, f.Tree, record.Notice{Kind: "child-status", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s acknowledged takeover of %s into the tree of %s (parent %s, revision %d); send take_in again with operation %s.",
			f.Session, f.Issue, f.Tree, takeoverParent(f.Parent), f.Revision, f.Operation)})
}

func (e *Engine) canAcknowledgeTakeover(ctx context.Context, tx pgx.Tx, f intake.TakeoverAcknowledged) (bool, error) {
	key, valid := f.Architect.IssueKey()
	if !valid || f.Session == "" {
		return false, nil
	}
	claims, err := e.store.RoleClaims(ctx, tx, []claim.Token{f.Architect})
	if err != nil {
		return false, err
	}
	architect := claims[f.Architect]
	if architect == nil || architect.Session != f.Session || architect.State == supervise.StateRetired ||
		acquireClaim(key, claim.RoleArchitect, f.Architect, architect).Unstarted {
		return false, nil
	}

	keys := make([]string, 0, 1+len(f.Descendants)+len(f.Chain))
	keys = append(keys, f.Issue)
	keys = append(keys, f.Descendants...)
	keys = append(keys, f.Chain...)
	issues, err := e.store.IssuesByKey(ctx, tx, keys)
	if err != nil {
		return false, err
	}
	managers, err := e.store.IssueManagers(ctx, tx, keys)
	if err != nil {
		return false, err
	}
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	source := byKey[f.Issue]
	source.Key = f.Issue
	within := record.ManagingTree(source, managers)
	revision, err := e.store.ManagementRevision(ctx, tx, f.Issue)
	if err != nil {
		return false, err
	}
	var owners takeoverCensusOwners
	for i, issueKey := range keys {
		issue, ok := byKey[issueKey]
		if !ok {
			issue = record.Issue{Key: issueKey, Project: claim.ProjectOfKey(issueKey)}
		}
		managed := record.ManagingTree(issue, managers)
		if i > len(f.Descendants) && endsTakeoverAuthorityChain(managed, f.Tree, within, revision) {
			break
		}
		if managed == "" || managed == f.Tree {
			continue
		}
		if key == issue.Key && managed == issue.Tree && architect.Tree == managed {
			return true, nil
		}
		owner, err := owners.owningArchitect(ctx, e.store, tx, issue)
		if err != nil || owner == key && architect.Tree == managed {
			return owner == key && architect.Tree == managed, err
		}
	}
	return false, nil
}

func endsTakeoverAuthorityChain(managed, destination, current string, revision uint64) bool {
	return managed == destination || revision > 0 && managed != current
}

type takeoverManagement struct {
	tree     map[string]record.Issue
	managers map[string]record.Manager
}

type takeoverCensusOwners struct {
	management map[string]takeoverManagement
}

func (c *takeoverCensusOwners) owningArchitect(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) (string, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	root, err := record.ReadManagingTree(ctx, store, tx, issue)
	if err != nil {
		return "", err
	}
	management, found := c.management[root]
	if !found {
		members, managers, err := record.ReadManagement(ctx, store, tx, root)
		if err != nil {
			return "", err
		}
		management = takeoverManagement{tree: record.TreeByKey(members), managers: managers}
		if c.management == nil {
			c.management = make(map[string]takeoverManagement)
		}
		c.management[root] = management
	}
	// Supervision may change claim liveness without the fact lock.
	runs, err := record.ArchitectRuns(ctx, store, tx, project, management.tree)
	if err != nil {
		return "", err
	}
	return record.OwningIssue(project, management.tree, issue, false, runs, management.managers), nil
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
	moved := make(map[string]uint64, len(take.Issues))
	for _, issue := range issues {
		moved[issue.Key] = issue.Generation
	}
	for _, key := range take.Issues {
		generation, recorded := moved[key]
		if recorded {
			if err := e.store.PutIssueManager(ctx, tx, key, record.Manager{Tree: take.Tree, Operation: take.Operation}); err != nil {
				return nil, err
			}
		}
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

func (e *Engine) endTakenOverArchitects(ctx context.Context, tx pgx.Tx, project string, issues []record.Issue, keys []string, open []record.Run) (bool, error) {
	queued, err := e.store.TakeoverClaimsEnding(ctx, tx, keys)
	if err != nil {
		return false, err
	}
	tokens := make([]claim.Token, len(issues))
	for i, issue := range issues {
		token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
		if err != nil {
			return false, err
		}
		tokens[i] = token
	}
	claims, err := e.store.RoleClaims(ctx, tx, tokens)
	if err != nil {
		return false, err
	}
	ending := false
	for i, token := range tokens {
		c := claims[token]
		if c == nil || c.Session == "" {
			continue
		}
		issue := issues[i]
		ending = true
		if slices.Contains(queued, issue.Key) || slices.ContainsFunc(open, func(run record.Run) bool { return run.Claim == token }) {
			continue
		}
		req := record.SuperviseRequest{Op: "suspend", Tree: c.Tree, Role: claim.RoleArchitect, Claim: token,
			Session: c.Session, Generation: issue.Generation, Reason: "another team took over the workflow"}
		if err := e.enqueue(ctx, tx, issue.Key, req); err != nil {
			return false, err
		}
		req.Op = "forget_session"
		if err := e.enqueue(ctx, tx, issue.Key, req); err != nil {
			return false, err
		}
	}
	return ending, nil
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
		if managers[key].Operation == take.Operation {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	issues, err := e.store.IssuesByKey(ctx, tx, keys)
	if err != nil {
		return err
	}
	selected := len(issues)
	var roots []record.Issue
	for _, issue := range issues {
		if issue.Tree == take.Tree || !claim.IsTreeRoot(issue.Key, issue.Tree) {
			continue
		}
		roots = append(roots, issue)
		members, err := e.store.TreeIssues(ctx, tx, issue.Tree)
		if err != nil {
			return err
		}
		for _, member := range members {
			if !slices.Contains(keys, member.Key) {
				issues = append(issues, member)
			}
		}
	}
	runKeys := make([]string, 0, len(issues))
	for _, issue := range issues {
		runKeys = append(runKeys, issue.Key)
	}
	runs, err := e.store.OpenRuns(ctx, tx, runKeys)
	if err != nil {
		return err
	}
	project, err := claim.ProjectToken(claim.ProjectOfKey(take.Issue))
	if err != nil {
		return err
	}
	ending, err := e.endTakenOverArchitects(ctx, tx, project, issues[:selected], keys, runs)
	if err != nil || ending {
		return err
	}
	for _, run := range runs {
		if !slices.Contains(freshRuns, run.Ref) {
			return nil
		}
	}
	root, err := e.store.Issue(ctx, tx, take.Tree)
	if err != nil {
		return err
	}
	if root == nil {
		return fmt.Errorf("join managing tree for takeover %s: tree %s is not recorded", take.Operation, take.Tree)
	}
	for _, left := range roots {
		project, err := claim.ProjectToken(left.Project)
		if err != nil {
			return err
		}
		if err := treelifecycle.SupersedeUnstarted(ctx, tx, project, left.Tree); err != nil {
			return err
		}
	}
	for _, issue := range issues {
		if issue.Tree == take.Tree {
			continue
		}
		if err := e.StopLeftTree(ctx, tx, issue); err != nil {
			return err
		}
		if err := e.store.MoveTakeoverEnvironment(ctx, tx, issue, take.Tree, root.Project); err != nil {
			return err
		}
	}
	return e.store.DeleteIssueManagers(ctx, tx, keys)
}

func takeoverParent(parent string) string {
	if parent == "" {
		return "none"
	}
	return parent
}

func (e *Engine) startTakenOverArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if issue.Key == issue.Tree || !record.InWorkflow(issue) {
		return false, nil
	}
	revision, err := e.store.ManagementRevision(ctx, tx, issue.Key)
	if err != nil || revision == 0 {
		return false, err
	}
	managers, err := e.store.IssueManagers(ctx, tx, []string{issue.Key})
	if err != nil || managers[issue.Key].Tree != "" {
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
