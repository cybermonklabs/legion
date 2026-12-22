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

const takeoverReservationRule = "The first eligible architect to send a matching take_in reserves the operation."

func (e *Engine) TakeIn(ctx context.Context, tx pgx.Tx, f intake.TakeIn) (record.TakeIn, *intake.Refusal, error) {
	refuse := func(code, reason string) (record.TakeIn, *intake.Refusal, error) {
		return record.TakeIn{}, intake.TakeInRefused(f.Issue.Key, f.Tree, code, reason), nil
	}
	acks, err := record.TakeoverAcknowledgements(ctx, tx, f.Operation)
	if err != nil {
		return record.TakeIn{}, nil, err
	}
	for _, a := range acks {
		if !a.MatchesTarget(f.Issue.Key, f.Tree, f.Parent) {
			return refuse("OPERATION_REUSED", "the operation belongs to a different takeover request")
		}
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
	keepsParent := keepsTakeInParent(f)
	parent := root
	if f.Parent != "" && !keepsParent {
		var refusal *intake.Refusal
		parent, refusal, err = e.takeInParent(ctx, tx, f)
		if refusal != nil || err != nil {
			return record.TakeIn{}, refusal, err
		}
	}
	r, census, err := e.takeInRequest(ctx, tx, f)
	if err != nil {
		return record.TakeIn{}, nil, err
	}
	for _, a := range acks {
		r.Acknowledgements = append(r.Acknowledgements, core.AcquireAcknowledgement(a))
	}
	held, err := e.readTakeInCensus(ctx, tx, f, census, &r, false)
	if err != nil {
		return record.TakeIn{}, nil, err
	}
	var d core.AcquireDecision
	if held == "" {
		d = core.Acquire(r)
	}
	// A kept-parent takeover needs the receiving root's architect before reporting a stale
	// acknowledgement, held work or open children. An ordinary take-in uses parent authority.
	if keepsParent && (held != "" || d.Outcome == core.AcquireHeld || d.Outcome == core.AcquireUnacknowledged ||
		d.Outcome == core.AcquireTakeOver || d.Outcome == core.AcquireStale || d.ExistingWork) {
		rootClaim, err := record.OwnerClaim(*root)
		if err != nil {
			return record.TakeIn{}, nil, err
		}
		if f.Architect != rootClaim || !root.IsManagingRoot() || !supervise.HoldsRole(architect.State, architect.SuspendedBy) {
			return record.TakeIn{}, &intake.Refusal{Status: 403, Code: "TAKE_IN_NOT_PERMITTED", Message: "only the receiving root's architect can take over an issue that keeps its parent"}, nil
		}
	}
	if held != "" {
		return refuse("TAKE_IN_HELD", held)
	}
	switch d.Outcome {
	case core.AcquireTaken:
		return record.TakeIn{State: record.TakeInTaken}, nil, nil
	case core.AcquireClosed:
		return refuse("ISSUE_DONE", d.Holder)
	case core.AcquirePending:
		return refuse("TAKE_IN_PENDING", d.Holder+" is pending")
	case core.AcquireStale:
		return refuse("ISSUE_CHANGED", d.Holder)
	case core.AcquireParentRequired:
		return refuse("TAKE_IN_PARENT_REQUIRED", d.Holder)
	case core.AcquireHeld:
		return refuse("TAKE_IN_HELD", d.Holder+" holds the work")
	case core.AcquireUnacknowledged:
		return refuse("TAKE_IN_HELD", fmt.Sprintf("%s holds the work until it acknowledges this takeover with acknowledge_takeover: operation %s, issue %s, tree %s, parent %s, revision %d. %s",
			d.Holder, f.Operation, f.Issue.Key, f.Tree, takeoverParent(f.Parent), r.Revision, takeoverReservationRule))
	case core.AcquireChildren:
		return refuse("TAKE_IN_CHILDREN", "open descendants require includeChildren: "+d.Holder)
	case core.AcquireTake, core.AcquireTakeOver:
		t := record.TakeIn{Operation: f.Operation, Issue: f.Issue.Key, Tree: f.Tree, Parent: f.Parent,
			ExpectedParent: f.Issue.Parent, Session: f.Session, Task: f.Task, IncludeChildren: f.IncludeChildren,
			Kind: record.TakeInKindTakeIn, State: record.TakeInPending, Issues: census.reserved, Revision: r.Revision}
		if d.Outcome == core.AcquireTakeOver {
			if !keepsParent {
				oldRoot, omitted, err := e.omittedTakeoverMember(ctx, tx, census)
				if err != nil {
					return record.TakeIn{}, nil, err
				}
				if omitted != "" {
					return refuse("TAKE_IN_CHILDREN", fmt.Sprintf(
						"changing %s's parent would leave %s without its workflow root. Arrange its handover first, or retry with includeChildren once it is an open Dispatch descendant",
						oldRoot, omitted))
				}
			}
			if keepsParent && f.Parent != "" {
				given, err := e.store.Issue(ctx, tx, f.Parent)
				if err != nil {
					return record.TakeIn{}, nil, err
				}
				if given != nil && given.ManagingTree() == f.Tree {
					parent = given
				}
			}
			t.Kind, t.Issues = record.TakeInKindTakeover, census.requested
			// An operation's acknowledgement rows all share one revision, which Acquire checked.
			if len(acks) > 0 {
				t.Acknowledged = make([]string, len(acks))
				for i, a := range acks {
					t.Acknowledged[i] = a.Session
				}
			}
		} else if keepsParent {
			var refusal *intake.Refusal
			parent, refusal, err = e.takeInParent(ctx, tx, f)
			if refusal != nil || err != nil {
				return record.TakeIn{}, refusal, err
			}
		}
		block, found, err := e.takeInBlock(ctx, tx, *parent, f.Task)
		if err != nil {
			return record.TakeIn{}, nil, err
		}
		if !found {
			return refuse("TAKE_IN_TASK_NOT_FOUND", fmt.Sprintf("the plan in force for %s has no task %q", parent.Key, f.Task))
		}
		t.BlockID = block
		return t, nil, nil
	default:
		return record.TakeIn{}, nil, fmt.Errorf("unexpected take-in decision %q", d.Outcome)
	}
}

func keepsTakeInParent(f intake.TakeIn) bool {
	return f.Parent == "" || f.Parent == intake.ParentKey(f.Issue.Parent)
}

func (e *Engine) takeInParent(ctx context.Context, tx pgx.Tx, f intake.TakeIn) (*record.Issue, *intake.Refusal, error) {
	parent, err := e.store.Issue(ctx, tx, f.Parent)
	if err != nil {
		return nil, nil, err
	}
	if parent == nil || parent.ManagingTree() != f.Tree || f.Parent == f.Issue.Key {
		return nil, intake.TakeInRefused(f.Issue.Key, f.Tree, "ISSUE_OUTSIDE_TREE", f.Parent+" is not an eligible parent in that tree"), nil
	}
	owned, err := record.ArchitectAbove(ctx, e.store, tx, f.Architect, *parent)
	if err != nil {
		return nil, nil, err
	}
	if !owned {
		return nil, &intake.Refusal{Status: 403, Code: "ISSUE_OUTSIDE_TREE", Message: "the architect does not own " + f.Parent}, nil
	}
	return parent, nil, nil
}

func (e *Engine) takeInRequest(ctx context.Context, tx pgx.Tx, f intake.TakeIn) (core.AcquireRequest, *takeInCensus, error) {
	revision, err := e.store.ManagementRevision(ctx, tx, f.Issue.Key)
	if err != nil {
		return core.AcquireRequest{}, nil, err
	}
	issuer, err := e.store.Issue(ctx, tx, f.Issue.Key)
	if err != nil {
		return core.AcquireRequest{}, nil, err
	}
	r := core.AcquireRequest{Issue: f.Issue.Key, Tree: f.Tree, Done: f.Issue.Status == record.DoneStatus, IncludeChildren: f.IncludeChildren,
		Operation: f.Operation, Parent: f.Parent, Revision: revision}
	if issuer != nil {
		r.Within = issuer.ManagingTree()
		r.Done = r.Done || issuer.Status == record.DoneStatus
	}
	census := newTakeInCensus(f.Issue, issuer)
	for _, child := range f.Descendants {
		r.Children = append(r.Children, child.Key)
		if claim.KeyOfProject(claim.ProjectOfKey(f.Issue.Key), child.Key) {
			census.requested = append(census.requested, child.Key)
			census.reserve(child.Key)
			census.shown[child.Key] = child
		}
	}
	slices.Sort(r.Children)
	return r, census, nil
}

// takeInCensus visits the Dispatch issues first and appends recorded members whose environment
// would move with a take-in. A takeover reserves only the Dispatch set that the receipt may move.
// The census writes nothing, so it can reuse the recorded issues, member walks and cleanup
// readings it has already collected for this request.
type takeInCensus struct {
	requested      []string
	reserved       []string
	seen           map[string]bool
	shown          map[string]dispatch.Issue
	records        map[string]*record.Issue
	subtreeCovered map[string]bool
	cleaning       map[string]bool
	owners         *record.NewsClaims
}

func newTakeInCensus(issue dispatch.Issue, recorded *record.Issue) *takeInCensus {
	c := &takeInCensus{seen: map[string]bool{}, shown: map[string]dispatch.Issue{issue.Key: issue},
		records: map[string]*record.Issue{issue.Key: recorded}, subtreeCovered: map[string]bool{},
		cleaning: map[string]bool{}, requested: []string{issue.Key}}
	c.reserve(issue.Key)
	return c
}

func (c *takeInCensus) reserve(key string) {
	if !c.seen[key] {
		c.seen[key] = true
		c.reserved = append(c.reserved, key)
	}
}

// omittedTakeoverMember finds work that would still depend on a root whose own lifecycle moves.
// Only an eligible Dispatch descendant can take the receiving lifecycle with that root.
func (e *Engine) omittedTakeoverMember(ctx context.Context, tx pgx.Tx, c *takeInCensus) (string, string, error) {
	for _, key := range c.requested {
		issue := c.records[key]
		if issue == nil || c.shown[key].Status == record.DoneStatus || !claim.IsTreeRoot(key, issue.LifecycleTree()) {
			continue
		}
		members, err := e.treeMembers(ctx, tx, *issue)
		if err != nil {
			return "", "", err
		}
		for i := range members {
			member := &members[i]
			if !record.InWorkflow(*member) {
				continue
			}
			shown, selected := c.shown[member.Key]
			if !selected || shown.Status == record.DoneStatus {
				return key, member.Key, nil
			}
		}
	}
	return "", "", nil
}

// readTakeInCensus reads the holders of work that may move or change managers and, for a
// take-in, reports a member already managed by the taking tree. It does not walk a member's
// own members again if they were part of the set where it found that member.
func (e *Engine) readTakeInCensus(ctx context.Context, tx pgx.Tx, f intake.TakeIn, c *takeInCensus, r *core.AcquireRequest, acknowledging bool) (string, error) {
	if r.Done || r.Within == r.Tree {
		return "", nil
	}
	projectName := claim.ProjectOfKey(f.Tree)
	project, err := claim.ProjectToken(projectName)
	if err != nil {
		return "", err
	}
	if !acknowledging {
		if r.Pending, err = treelifecycle.TakingIn(ctx, tx, c.requested); err != nil || r.Pending != "" {
			return "", err
		}
	}
	for i := 0; i < len(c.reserved); i++ {
		key := c.reserved[i]
		stored, read := c.records[key]
		if !read {
			if stored, err = e.store.Issue(ctx, tx, key); err != nil {
				return "", err
			}
			c.records[key] = stored
		}
		issue := record.Issue{Key: key, Project: projectName, Parent: c.shown[key].Parent}
		if stored != nil {
			issue = *stored
			if issue.ManagingTree() == f.Tree {
				if !acknowledging {
					return key + " is already managed in the taking tree", nil
				}
				continue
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
	if !acknowledging && len(c.reserved) > len(c.requested) {
		if r.Pending, err = treelifecycle.TakingIn(ctx, tx, c.reserved); err != nil {
			return "", err
		}
	}
	for _, key := range f.Chain {
		ancestor, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return "", err
		}
		if ancestor != nil && !c.seen[ancestor.Key] {
			if endsTakeoverAuthorityChain(ancestor.ManagingTree(), r.Tree, r.Within, r.Revision) {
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
	managed := issue.ManagingTree()
	if shown.Claim != nil {
		r.Claims = append(r.Claims, core.AcquireClaim{Issue: issue.Key, Role: "Dispatch holder", Token: shown.Claim.Holder(), State: "claimed", Kind: core.AcquireHolds})
	}
	starts, err := e.store.TakeInStarts(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, start := range starts {
		if start.Role == claim.RoleArchitect && managed != issue.Tree {
			continue
		}
		if issue.Tree == "" || start.Generation == issue.GenerationOf("start", start.Role) {
			r.Starts = append(r.Starts, core.AcquireStart{Issue: issue.Key, Role: string(start.Role), Acting: start.Acting, Kind: acquireKind(start.Role)})
		}
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil {
		return err
	}
	for _, candidate := range claims {
		if candidate.Role == claim.RoleArchitect &&
			(managed != issue.Tree || censusHasClaim(r, candidate.Token)) {
			continue
		}
		run, err := e.store.RoleRun(ctx, tx, candidate.Token, issue, candidate.Role)
		if err != nil {
			return err
		}
		if run.Claim != nil && run.Claim.State != supervise.StateRetired {
			r.Claims = append(r.Claims, acquireClaim(issue.Key, candidate.Role, candidate.Token, run.Claim))
		}
	}
	if managed != "" && (managed != issue.Key || issue.Tree != managed) {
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
				key = owner.ManagingTree()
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
	live := c.Session != "" && supervise.HoldsRole(c.State, c.SuspendedBy)
	return core.AcquireClaim{Token: string(token), Issue: issue, Role: string(role), Session: c.Session, State: string(c.State),
		Unstarted: held.Unstarted(),
		Live:      live, Kind: acquireKind(role)}
}

func acquireKind(role claim.Role) core.AcquireKind {
	if role == claim.RoleArchitect {
		return core.AcquireManages
	}
	return core.AcquireWorks
}

func (e *Engine) takeInManager(ctx context.Context, tx pgx.Tx, project string, issue record.Issue, c *takeInCensus, r *core.AcquireRequest) error {
	if managing := issue.ManagingTree(); managing == "" || managing == r.Tree {
		return nil
	}
	if c.owners == nil {
		c.owners = record.NewNewsClaims(issue, nil)
	}
	key, err := c.owners.OwningIssue(ctx, tx, e.store, issue)
	if err != nil || key == "" {
		return err
	}
	token, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		return err
	}
	if censusHasClaim(r, token) {
		return nil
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

func censusHasClaim(r *core.AcquireRequest, token claim.Token) bool {
	return slices.ContainsFunc(r.Claims, func(c core.AcquireClaim) bool { return c.Kind == core.AcquireManages && c.Token == string(token) })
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
	movedKeys := make([]string, 0, len(moved))
	for key := range moved {
		movedKeys = append(movedKeys, key)
	}
	if err := e.store.DeleteIssueManagers(ctx, tx, movedKeys); err != nil {
		return nil, nil, err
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
