package admit

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type adoption struct {
	issue, target record.Issue
}

func (a *operation) adoptQueuedRoots(ctx context.Context, tx pgx.Tx, respectHolds bool) (passRead, error) {
	take := a.standingRead
	for {
		read, err := take(ctx, tx)
		if err != nil {
			return passRead{}, err
		}
		issues, facts := read.issues, read.facts
		live := record.LiveRoots(issues, facts)
		recorded := make(map[string]record.Issue, len(issues))
		for _, issue := range issues {
			recorded[issue.Key] = issue
		}
		var queued []record.Issue
		var unread []string
		for _, issue := range issues {
			if !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.Status != "todo" || issue.Parent == nil {
				continue
			}
			queued = append(queued, issue)
			if _, ok := recorded[*issue.Parent]; !ok && !slices.Contains(unread, *issue.Parent) {
				unread = append(unread, *issue.Parent)
			}
		}
		parents, err := a.store.IssuesOf(ctx, tx, a.project, unread)
		if err != nil {
			return passRead{}, fmt.Errorf("read the parents of the queued roots: %w", err)
		}
		for _, parent := range parents {
			recorded[parent.Key] = parent
		}
		var candidates []adoption
		for _, issue := range queued {
			parent, ok := recorded[*issue.Parent]
			if !ok {
				continue
			}
			target, ok := recorded[parent.Tree]
			if !ok || target.Key == issue.Key || respectHolds && (a.held(issue.Key) || a.held(target.Key)) {
				continue
			}
			if _, ok := live[target.Key]; !ok {
				continue
			}
			canAdopt, err := a.engine.CanAdoptQueuedRoot(ctx, tx, issue)
			if err != nil {
				return passRead{}, fmt.Errorf("read whether %s joins the tree of %s: %w", issue.Key, target.Key, err)
			}
			if canAdopt {
				candidates = append(candidates, adoption{issue: issue, target: target})
			}
		}
		adopted := false
		for _, candidate := range candidates {
			if slices.ContainsFunc(candidates, func(other adoption) bool { return other.issue.Key == candidate.target.Key }) {
				continue
			}
			if err := a.engine.Adopt(ctx, tx, candidate.issue, candidate.target); err != nil {
				return passRead{}, fmt.Errorf("adopt %s into the tree of %s: %w", candidate.issue.Key, candidate.target.Key, err)
			}
			adopted = true
		}
		if !adopted {
			return read, nil
		}
		take = a.readPass
	}
}

func (a *Admission) admitReparentedMember(ctx context.Context, tx pgx.Tx, member record.Issue, todo intake.DispatchIssue) (bool, error) {
	if todo.Status != "todo" || todo.DaemonActor || todo.ResolvedOnly || todo.OutdatedBy != 0 ||
		claim.IsTreeRoot(member.Key, member.Tree) || todo.Parent == member.Key || !claim.KeyOfProject(claim.ProjectOfKey(member.Key), todo.Parent) {
		return false, nil
	}
	parent, err := a.store.Issue(ctx, tx, todo.Parent)
	if err != nil || parent == nil || parent.Project != member.Project || parent.Tree == member.Tree || parent.Tree == member.Key {
		return false, err
	}
	pending, err := a.store.Plan(ctx, tx, member.Key, 0)
	if err != nil || pending == nil || pending.Version.Source != record.PlanSourceOwner {
		return false, err
	}
	runs, err := record.ReparentedMemberRunsFirstStep(ctx, a.store, tx, member, a.now())
	if err != nil || !runs {
		return false, err
	}
	root := parent
	if parent.Key != parent.Tree {
		root, err = a.store.Issue(ctx, tx, parent.Tree)
		if err != nil || root == nil || root.Project != member.Project || !claim.IsTreeRoot(root.Key, root.Tree) {
			return false, err
		}
	}
	live, err := record.TreeLive(ctx, a.store, tx, *root, a.engine.GatedSteps())
	if err != nil || !live {
		return false, err
	}
	// The Dispatch parent chain decides where a pending plan can run.
	future := member
	future.Tree = root.Tree
	owns, err := record.ArchitectOfTree(ctx, a.store, tx, pending.Version.GivenBy, future)
	if err != nil || !owns {
		return false, err
	}
	if parent.Key != root.Key {
		reaches, err := a.dispatchChainReaches(ctx, tx, member, todo.Parent, root.Key)
		if err != nil || !reaches {
			return false, err
		}
	}
	return true, a.engine.EnterReparentedMember(ctx, tx, member, *root, todo)
}

func (a *Admission) dispatchChainReaches(ctx context.Context, tx pgx.Tx, member record.Issue, parent, root string) (bool, error) {
	project := claim.ProjectOfKey(member.Key)
	seen := map[string]bool{member.Key: true}
	for !seen[parent] && claim.KeyOfProject(project, parent) {
		if parent == root {
			return true, nil
		}
		seen[parent] = true
		rows, err := a.store.DispatchIssuesOf(ctx, tx, []string{parent})
		if err != nil {
			return false, err
		}
		i := slices.IndexFunc(rows, func(row record.DispatchIssueRow) bool { return row.Key == parent && row.Project == member.Project })
		if i < 0 {
			return false, nil
		}
		parent = rows[i].Parent
	}
	return false, nil
}
