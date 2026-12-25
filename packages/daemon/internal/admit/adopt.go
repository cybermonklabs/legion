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
	child         intake.AdoptedChild
	member        bool
}

func (a *operation) adoptChildren(ctx context.Context, tx pgx.Tx, fact intake.ChildAdoption) ([]string, *intake.Refusal, error) {
	var outside []adoption
	seen := make(map[string]bool, len(fact.Children))
	for _, child := range fact.Children {
		if seen[child.Issue] {
			continue
		}
		seen[child.Issue] = true
		stored, err := a.store.Issue(ctx, tx, child.Issue)
		if err != nil {
			return nil, nil, fmt.Errorf("read released child %s: %w", child.Issue, err)
		}
		if stored != nil && stored.Tree != fact.Tree {
			outside = append(outside, adoption{issue: *stored, child: child,
				member: !claim.IsTreeRoot(stored.Key, stored.Tree)})
		}
	}
	var root *record.Issue
	live := false
	if len(outside) > 0 {
		var err error
		if root, err = a.store.Issue(ctx, tx, fact.Tree); err != nil {
			return nil, nil, fmt.Errorf("read the root of %s: %w", fact.Tree, err)
		}
		if root != nil {
			if live, err = record.TreeLive(ctx, a.store, tx, *root, a.engine.GatedSteps()); err != nil {
				return nil, nil, fmt.Errorf("read whether the tree of %s is live: %w", fact.Tree, err)
			}
		}
	}
	queued := make(map[string]bool, len(outside))
	for _, child := range outside {
		if !child.member {
			queued[child.issue.Key] = true
		}
	}
	carried := make(map[string]bool)
	var joining []adoption
	for _, child := range outside {
		if child.member && queued[child.issue.Tree] {
			continue
		}
		locked, err := lockIssueForAdmission(ctx, tx, child.issue)
		if err != nil {
			return nil, nil, err
		}
		if !locked {
			return nil, nil, fmt.Errorf("the child %s changed while its release was prepared", child.issue.Key)
		}
		refusal, err := a.engine.AdoptionRefusal(ctx, tx, child.issue, fact.Tree)
		if err != nil {
			return nil, nil, fmt.Errorf("read whether %s joins the tree of %s: %w", child.issue.Key, fact.Tree, err)
		}
		if refusal != nil {
			return nil, refusal, nil
		}
		if !live {
			return nil, intake.ChildNotAdoptable(child.issue.Key, fact.Tree, fmt.Sprintf("the tree of %s is not live", fact.Tree)), nil
		}
		if child.member {
			moving, _, err := a.engine.Moving(ctx, tx, child.issue)
			if err != nil {
				return nil, nil, fmt.Errorf("read what the release of %s moves into the tree of %s: %w", child.issue.Key, fact.Tree, err)
			}
			for _, moved := range moving {
				locked, err := lockIssueForAdmission(ctx, tx, moved)
				if err != nil {
					return nil, nil, err
				}
				if !locked {
					return nil, nil, fmt.Errorf("the member %s changed while %s's release was prepared", moved.Key, child.issue.Key)
				}
				var slot *int
				if err := tx.QueryRow(ctx, "select (select index from slots where issue = $1)", moved.Key).Scan(&slot); err != nil {
					return nil, nil, fmt.Errorf("read the admission slot of %s: %w", moved.Key, err)
				}
				if slot == nil {
					continue
				}
				why := fmt.Sprintf("it holds admission slot %d in the tree of %s", *slot, child.issue.Tree)
				if moved.Key != child.issue.Key {
					why = fmt.Sprintf("%s, beneath it, holds admission slot %d in the tree of %s", moved.Key, *slot, child.issue.Tree)
				}
				return nil, intake.ChildNotAdoptable(child.issue.Key, fact.Tree, why), nil
			}
			for _, moved := range moving[1:] {
				carried[moved.Key] = true
			}
		}
		child.target = *root
		joining = append(joining, child)
	}
	for _, child := range joining {
		if carried[child.issue.Key] {
			continue
		}
		join := a.engine.Adopt
		if child.member {
			join = a.engine.AdoptMember
		}
		if err := join(ctx, tx, child.issue, child.target, child.child); err != nil {
			return nil, nil, fmt.Errorf("adopt %s into the tree of %s: %w", child.issue.Key, fact.Tree, err)
		}
	}
	a.oweWritten(ctx)
	return nil, nil, nil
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
			locked, err := lockIssueForAdmission(ctx, tx, issue)
			if err != nil {
				return passRead{}, err
			}
			if !locked {
				continue
			}
			refusal, err := a.engine.AdoptionRefusal(ctx, tx, issue, target.Key)
			if err != nil {
				return passRead{}, fmt.Errorf("read whether %s joins the tree of %s: %w", issue.Key, target.Key, err)
			}
			if refusal == nil {
				candidates = append(candidates, adoption{issue: issue, target: target, child: intake.AdoptedChild{Issue: issue.Key, Parent: *issue.Parent}})
			}
		}
		adopted := false
		for _, candidate := range candidates {
			if slices.ContainsFunc(candidates, func(other adoption) bool { return other.issue.Key == candidate.target.Key }) {
				continue
			}
			if err := a.engine.Adopt(ctx, tx, candidate.issue, candidate.target, candidate.child); err != nil {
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
