package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	core "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func (e *Engine) TakeIn(ctx context.Context, tx pgx.Tx, f intake.TakeIn, earlier *record.TakeIn) (record.TakeIn, *intake.Refusal, error) {
	if f.Kind == intake.SubWorkflowTakeIn {
		return e.subWorkflowTakeIn(ctx, tx, f)
	}
	refuse := func(code, reason string) (record.TakeIn, *intake.Refusal, error) {
		return record.TakeIn{}, intake.TakeInRefused(f.Issue.Key, f.Tree, code, reason), nil
	}
	if earlier != nil && !earlier.MatchesTarget(f.Issue.Key, f.Tree, f.Parent) {
		return refuse("OPERATION_REUSED", "the operation belongs to a different takeover request")
	}
	architects, err := e.store.RoleClaims(ctx, tx, []claim.Token{f.Architect})
	if err != nil {
		return record.TakeIn{}, nil, err
	}
	architect := architects[f.Architect]
	if architect == nil || architect.Session != f.Session || architect.Tree != f.Tree || architect.State == supervise.StateRetired {
		return record.TakeIn{}, &intake.Refusal{Status: 403, Code: "ARCHITECT_REQUIRED", Message: "the session no longer holds the architect claim"}, nil
	}
	root, err := e.store.Issue(ctx, tx, f.Tree)
	if err != nil {
		return record.TakeIn{}, nil, err
	}
	if root == nil {
		return refuse("TAKE_IN_HELD", "the taking tree is not recorded")
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil {
		return record.TakeIn{}, nil, err
	}
	if !live || root.Lingers() {
		return refuse("TAKE_IN_HELD", "the taking tree is not live")
	}
	issuer, err := e.store.Issue(ctx, tx, f.Issue.Key)
	if err != nil {
		return record.TakeIn{}, nil, err
	}
	keys := make([]string, 0, len(f.Descendants)+len(f.Chain)+2)
	keys = append(keys, f.Issue.Key)
	keys = append(keys, f.Chain...)
	if f.Parent != "" {
		keys = append(keys, f.Parent)
	}
	for _, child := range f.Descendants {
		keys = append(keys, child.Key)
	}
	managers, err := e.store.IssueManagers(ctx, tx, keys)
	if err != nil {
		return record.TakeIn{}, nil, err
	}
	parent := root
	if f.Parent != "" {
		parent, err = e.store.Issue(ctx, tx, f.Parent)
		if err != nil {
			return record.TakeIn{}, nil, err
		}
		if parent == nil || record.ManagingTree(*parent, managers) != f.Tree || f.Parent == f.Issue.Key {
			return refuse("ISSUE_OUTSIDE_TREE", f.Parent+" is not an eligible parent in that tree")
		}
		owned, err := record.ArchitectAbove(ctx, e.store, tx, f.Architect, *parent)
		if err != nil {
			return record.TakeIn{}, nil, err
		}
		if !owned {
			return record.TakeIn{}, &intake.Refusal{Status: 403, Code: "ISSUE_OUTSIDE_TREE", Message: "the architect does not own " + f.Parent}, nil
		}
	}
	manager := managers[f.Issue.Key]
	revision, err := e.store.ManagementRevision(ctx, tx, f.Issue.Key)
	if err != nil {
		return record.TakeIn{}, nil, err
	}
	r := core.AcquireRequest{Issue: f.Issue.Key, Tree: f.Tree, Within: manager.Tree, Done: f.Issue.Status == record.DoneStatus,
		IncludeChildren: f.IncludeChildren, Operation: f.Operation, Parent: f.Parent, Revision: revision}
	if issuer != nil {
		r.Within = record.ManagingTree(*issuer, managers)
		r.Done = r.Done || issuer.Status == record.DoneStatus
	}
	t := record.TakeIn{Operation: f.Operation, Issue: f.Issue.Key, Tree: f.Tree, Parent: f.Parent, Kind: record.TakeInKindTakeIn,
		ExpectedParent: f.Issue.Parent, Session: f.Session, Task: f.Task, IncludeChildren: f.IncludeChildren}
	if earlier != nil && earlier.Revision == r.Revision {
		for _, session := range earlier.Acknowledged {
			r.Acknowledgements = append(r.Acknowledgements, core.AcquireAcknowledgement{
				Operation: earlier.Operation, Issue: earlier.Issue, Tree: earlier.Tree, Parent: earlier.Parent,
				Revision: earlier.Revision, Session: session,
			})
		}
	}
	census := newTakeInCensus(f.Issue, issuer)
	census.managers = managers
	if census.managers == nil {
		census.managers = make(map[string]record.Manager, len(keys))
	}
	for _, key := range keys {
		census.managers[key] = managers[key]
	}
	for _, child := range f.Descendants {
		r.Children = append(r.Children, child.Key)
		if claim.KeyOfProject(parent.Project, child.Key) {
			census.reserve(child.Key)
			census.shown[child.Key] = child
		}
	}
	takeoverIssues := len(census.reserved)
	slices.Sort(r.Children)
	if !r.Done && r.Within != r.Tree {
		held, err := e.readTakeInCensus(ctx, tx, f, *root, census, &r)
		if err != nil {
			return record.TakeIn{}, nil, err
		}
		if held != "" {
			return refuse("TAKE_IN_HELD", held)
		}
	}
	d := core.Acquire(r)
	switch d.Outcome {
	case core.AcquireTaken:
		t.State = record.TakeInTaken
		if r.Revision != 0 {
			t.Kind = record.TakeInKindTakeover
		}
		return t, nil, nil
	case core.AcquireClosed:
		return refuse("ISSUE_DONE", d.Holder)
	case core.AcquirePending:
		return refuse("TAKE_IN_PENDING", d.Holder+" is pending")
	case core.AcquireHeld:
		return refuse("TAKE_IN_HELD", d.Holder+" holds the work")
	case core.AcquireUnacknowledged:
		return refuse("TAKE_IN_HELD", fmt.Sprintf("%s holds the work until it acknowledges this takeover with acknowledge_takeover: operation %s, issue %s, tree %s, parent %s, revision %d",
			d.Holder, f.Operation, f.Issue.Key, f.Tree, takeoverParent(f.Parent), r.Revision))
	case core.AcquireChildren:
		return refuse("TAKE_IN_CHILDREN", "open descendants require includeChildren: "+d.Holder)
	case core.AcquireTake, core.AcquireTakeOver:
		if earlier != nil && earlier.Revision != r.Revision {
			return refuse("ISSUE_CHANGED", fmt.Sprintf("the management revision is %d, not %d; use a new operation", r.Revision, earlier.Revision))
		}
		if d.Outcome == core.AcquireTake && f.Parent == "" {
			return refuse("TAKE_IN_PARENT_REQUIRED", "an unplanned issue joins a tree as a child of a parent you name")
		}
		block, found, err := e.takeInBlock(ctx, tx, *parent, f.Task)
		if err != nil {
			return record.TakeIn{}, nil, err
		}
		if !found {
			return refuse("TAKE_IN_TASK_NOT_FOUND", fmt.Sprintf("the plan in force for %s has no task %q", parent.Key, f.Task))
		}
		t.State, t.Issues, t.BlockID, t.Revision = record.TakeInPending, census.reserved, block, r.Revision
		if d.Outcome == core.AcquireTakeOver {
			t.Kind, t.Issues = record.TakeInKindTakeover, t.Issues[:takeoverIssues]
			if earlier != nil {
				t.Acknowledged = earlier.Acknowledged
			}
		}
		return t, nil, nil
	default:
		return record.TakeIn{}, nil, fmt.Errorf("unexpected take-in decision %q", d.Outcome)
	}
}

type takeInCensus struct {
	reserved       []string
	seen           map[string]bool
	shown          map[string]dispatch.Issue
	records        map[string]*record.Issue
	subtreeCovered map[string]bool
	cleaning       map[string]bool
	managers       map[string]record.Manager
	owners         takeoverCensusOwners
	binding        bool
	ignoreLeases   bool
}

func newTakeInCensus(issue dispatch.Issue, recorded *record.Issue) *takeInCensus {
	c := &takeInCensus{seen: map[string]bool{}, shown: map[string]dispatch.Issue{issue.Key: issue},
		records: map[string]*record.Issue{issue.Key: recorded}, subtreeCovered: map[string]bool{},
		cleaning: map[string]bool{}}
	c.reserve(issue.Key)
	return c
}

func (c *takeInCensus) reserve(key string) {
	if !c.seen[key] {
		c.seen[key] = true
		c.reserved = append(c.reserved, key)
	}
}

func (e *Engine) readTakeInCensus(ctx context.Context, tx pgx.Tx, f intake.TakeIn, root record.Issue, c *takeInCensus, r *core.AcquireRequest) (string, error) {
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return "", err
	}
	if r.Pending, err = treelifecycle.TakingIn(ctx, tx, c.reserved); err != nil || r.Pending != "" {
		return "", err
	}
	found := len(c.reserved)
	for i := 0; i < len(c.reserved); i++ {
		key := c.reserved[i]
		stored, read := c.records[key]
		if !read {
			if stored, err = e.store.Issue(ctx, tx, key); err != nil {
				return "", err
			}
		}
		issue := record.Issue{Key: key, Project: root.Project, Parent: c.shown[key].Parent}
		if stored != nil {
			issue = *stored
			managed, err := e.takeInManagingTree(ctx, tx, issue, c)
			if err != nil {
				return "", err
			}
			if managed == root.Tree {
				return key + " is already managed in the taking tree", nil
			}
			if !c.subtreeCovered[key] {
				members, _, err := e.takeInMembers(ctx, tx, issue)
				if err != nil {
					return "", err
				}
				for j := range members {
					member := &members[j]
					c.reserve(member.Key)
					c.subtreeCovered[member.Key] = true
					if _, read := c.records[member.Key]; !read {
						c.records[member.Key] = member
					}
				}
			}
		}
		if err := e.takeInHolders(ctx, tx, project, issue, c.shown[key], c, r); err != nil {
			return "", err
		}
	}
	if r.Pending, err = treelifecycle.TakingIn(ctx, tx, c.reserved[found:]); err != nil {
		return "", err
	}
	for _, key := range f.Chain {
		ancestor, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return "", err
		}
		if ancestor != nil && !c.seen[ancestor.Key] {
			managed, err := e.takeInManagingTree(ctx, tx, *ancestor, c)
			if err != nil {
				return "", err
			}
			if endsTakeoverAuthorityChain(managed, r.Tree, r.Within, r.Revision) {
				break
			}
			if err := e.takeInManager(ctx, tx, project, *ancestor, c, r); err != nil {
				return "", err
			}
		}
	}
	return "", nil
}

func (e *Engine) takeInMembers(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.Issue, bool, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		members, err := e.store.TreeIssues(ctx, tx, issue.Key)
		return members, false, err
	}
	return e.Moving(ctx, tx, issue)
}

func (e *Engine) takeInHolders(ctx context.Context, tx pgx.Tx, project string, issue record.Issue, shown dispatch.Issue, c *takeInCensus, r *core.AcquireRequest) error {
	managed, err := e.takeInManagingTree(ctx, tx, issue, c)
	if err != nil {
		return err
	}
	if shown.Claim != nil {
		r.Claims = append(r.Claims, core.AcquireClaim{Issue: issue.Key, Role: "Dispatch holder", Token: shown.Claim.Holder(), State: "claimed", Kind: core.AcquireHolds})
	}
	if !c.ignoreLeases {
		starts, err := e.store.TakeInStarts(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		for _, start := range starts {
			if !c.binding && start.Role == claim.RoleArchitect && managed != issue.Tree {
				continue
			}
			if issue.Tree == "" || start.Generation == issue.GenerationOf("start", start.Role) {
				r.Starts = append(r.Starts, core.AcquireStart{Issue: issue.Key, Role: string(start.Role), Acting: start.Acting, Kind: acquireKind(start.Role)})
			}
		}
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil {
		return err
	}
	for _, candidate := range claims {
		if !c.binding && candidate.Role == claim.RoleArchitect && managed != issue.Tree {
			continue
		}
		run, err := e.store.RoleRun(ctx, tx, candidate.Token, issue, candidate.Role)
		if err != nil {
			return err
		}
		if run.Claim != nil && run.Claim.State != supervise.StateRetired {
			holder := acquireClaim(issue.Key, candidate.Role, candidate.Token, run.Claim)
			if c.binding && run.Claim.LastStartRow != 0 {
				holder.Unstarted = false
			}
			r.Claims = append(r.Claims, holder)
		}
	}
	if !c.binding && managed != "" && (managed != issue.Key || issue.Tree != managed) {
		if err := e.takeInManager(ctx, tx, project, issue, c, r); err != nil {
			return err
		}
	}
	if issue.Tree != "" {
		cleaning, read := c.cleaning[issue.Tree]
		if !read {
			lifecycle, _, err := e.store.TreeLifecycle(ctx, tx, project, issue.Tree)
			if err != nil {
				return err
			}
			cleaning = lifecycle.CleanupStarted && lifecycle.CleanupConfirmedAt.IsZero()
			c.cleaning[issue.Tree] = cleaning
		}
		if cleaning {
			r.Claims = append(r.Claims, core.AcquireClaim{Issue: issue.Key, Role: "cleanup", Token: issue.Tree, State: "running", Kind: core.AcquireHolds})
		}
	}
	if c.binding {
		return nil
	}
	plans, err := e.store.PlansInForce(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, version := range plans {
		for _, giver := range version.Givers() {
			key, ok := giver.IssueKey()
			if !ok {
				return fmt.Errorf("plan giver %s of %s has no issue", giver, issue.Key)
			}
			owner, err := e.store.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			if owner != nil {
				key, err = e.takeInManagingTree(ctx, tx, *owner, c)
				if err != nil {
					return err
				}
			}
			if !slices.Contains(r.PlannedBy, key) {
				r.PlannedBy = append(r.PlannedBy, key)
			}
		}
	}
	return nil
}

func acquireClaim(issue string, role claim.Role, token claim.Token, c *record.RoleClaim) core.AcquireClaim {
	held := supervise.Claim{State: c.State, Generation: c.Launch, LastStartRow: c.LastStartRow}
	return core.AcquireClaim{Token: string(token), Issue: issue, Role: string(role), Session: c.Session, State: string(c.State),
		Unstarted: held.Unstarted() || role == claim.RoleArchitect && c.Session == "" && !supervise.HoldsRole(c.State, c.SuspendedBy),
		Kind:      acquireKind(role)}
}

func acquireKind(role claim.Role) core.AcquireKind {
	if role == claim.RoleArchitect {
		return core.AcquireManages
	}
	return core.AcquireWorks
}

func (e *Engine) takeInManager(ctx context.Context, tx pgx.Tx, project string, issue record.Issue, c *takeInCensus, r *core.AcquireRequest) error {
	managed, err := e.takeInManagingTree(ctx, tx, issue, c)
	if err != nil || managed == "" || managed == r.Tree {
		return err
	}
	key, err := c.owners.owningArchitect(ctx, e.store, tx, issue)
	if err != nil {
		return err
	}
	token, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		return err
	}
	claims, err := e.store.RoleClaims(ctx, tx, []claim.Token{token})
	if err != nil {
		return err
	}
	if c := claims[token]; c != nil && c.State != supervise.StateRetired {
		r.Claims = append(r.Claims, acquireClaim(key, claim.RoleArchitect, token, c))
	}
	return nil
}

func (e *Engine) takeInManagingTree(ctx context.Context, tx pgx.Tx, issue record.Issue, census *takeInCensus) (string, error) {
	if _, found := census.managers[issue.Key]; !found {
		managers, err := e.store.IssueManagers(ctx, tx, []string{issue.Key})
		if err != nil {
			return "", err
		}
		if census.managers == nil {
			census.managers = make(map[string]record.Manager, 1)
		}
		census.managers[issue.Key] = managers[issue.Key]
	}
	if census.managers[issue.Key].Tree == "" {
		return issue.Tree, nil
	}
	return record.ManagingTree(issue, census.managers), nil
}

func (e *Engine) takeInBlock(ctx context.Context, tx pgx.Tx, parent record.Issue, name string) (string, bool, error) {
	given, err := e.store.Plan(ctx, tx, parent.Key, parent.Generation)
	if err != nil {
		return "", false, err
	}
	if name == "" {
		task, _ := given.TaskOf(plan.DefaultTask)
		return task.BlockID, true, nil
	}
	task, found := given.TaskOf(name)
	return task.BlockID, found, nil
}

func (e *Engine) AdoptTakenIn(ctx context.Context, tx pgx.Tx, root record.Issue, take record.TakeIn, readings map[string]intake.DispatchIssue) (map[string]uint64, []string, error) {
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return nil, nil, err
	}
	slots, err := e.store.Slots(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	slotted := make(map[string]bool, len(slots))
	for _, slot := range slots {
		slotted[slot.Issue] = true
	}
	var released []string
	moved := make(map[string]uint64, len(take.Issues))
	notified := false
	for _, key := range take.Issues {
		if moved[key] != 0 {
			continue
		}
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return nil, nil, err
		}
		reading, read := readings[key]
		if issue == nil {
			if !read {
				continue
			}
			refused, err := e.enterTakenChild(ctx, tx, &root, key, &reading)
			if err != nil {
				return nil, nil, err
			}
			notified = notified || refused && key == take.Issue
			// Dispatch already moved the issue. A later entry after repository repair still needs a plan.
			moved[key] = root.TreeRun()
			continue
		}
		if issue.Tree == root.Tree {
			moved[key] = issue.Generation
			continue
		}
		members, parked, err := e.takeInMembers(ctx, tx, *issue)
		if err != nil {
			return nil, nil, err
		}
		// A member can join the reserved tree before Dispatch answers; it leaves with that tree.
		for i := range members {
			member := members[i].Key
			if slotted[member] {
				if err := e.store.ReleaseSlot(ctx, tx, member); err != nil {
					return nil, nil, err
				}
				released = append(released, member)
			}
			if err := e.store.DropStatusWrites(ctx, tx, member); err != nil {
				return nil, nil, err
			}
		}
		child := intake.AdoptedChild{Issue: key, Parent: intake.ParentKey(issue.Parent), TakenIn: true}
		if read && reading.Seq >= issue.LastDispatchSeq {
			child.Parent, child.Status, child.BlockedBy, child.Seq = reading.Parent, reading.Status, reading.Blockers, reading.Seq
		}
		if key == take.Issue {
			child.Parent = take.Parent
		}
		if claim.IsTreeRoot(issue.Key, issue.Tree) {
			if err := treelifecycle.SupersedeUnstarted(ctx, tx, project, issue.Tree); err != nil {
				return nil, nil, err
			}
			if err := e.adoptRoot(ctx, tx, *issue, root, child, members, moved); err != nil {
				return nil, nil, err
			}
		} else if err := e.adoptMember(ctx, tx, *issue, root, child, members, parked, moved); err != nil {
			return nil, nil, err
		}
		notified = notified || key == take.Issue
	}
	if !notified {
		if err := e.catchUpOnWhatTheTreeIsOwed(ctx, tx, root); err != nil {
			return nil, nil, err
		}
		if err := e.notice(ctx, tx, take.Issue, joinedTheTree(take.Issue, root.Key, "take_in")); err != nil {
			return nil, nil, err
		}
	}
	return moved, released, nil
}

func (e *Engine) enterTakenChild(ctx context.Context, tx pgx.Tx, root *record.Issue, key string, reading *intake.DispatchIssue) (bool, error) {
	resolution, err := e.enterUnrecordedChild(ctx, tx, *root, *reading)
	if err != nil || resolution.Refusal == "" {
		return false, err
	}
	return true, e.refuseChild(ctx, tx, *root, key, reading.Parent, reading.ResolvedRepo, resolution)
}
