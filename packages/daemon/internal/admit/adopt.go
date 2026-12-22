package admit

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type adoption struct {
	issue, target record.Issue
}

// adoptQueuedRoots follows the recorded parent of a queued todo root. A root that ran
// or was handed over stays independent even if it never took a slot of its own.
// Reconciliation defers either end of a move that still has Dispatch events outstanding;
// the pass must not join a root based on a link the consumer may correct.
// Only queued roots are candidates here. A member of another tree, live, parked or closed, moves
// with the records beneath it at its own committed parent link: one out of the workflow at the link,
// and one at work once no run of the move is open in its old tree and no issue of it holds a slot.
// A move held back is owed and decided again at a later boundary (workflow.Engine.AdoptMember).
//
// It loops until a pass adopts nothing, and returns the read that pass took (readPass, with the
// transaction's count of the rows a judgement reads): it wrote nothing, so the issues, slots and
// line facts are the record as it stands, and promotion reuses them rather than reading the tree
// lifecycles, the gates and the owed starts a second time. Each adoption makes a root a member,
// never a root again, so the roots bound the passes. A candidate whose target root is itself a
// candidate waits for the next pass, so nested queued roots join the live tree at the top once
// each, rather than passing through the queued tree between; candidates whose parents form a
// cycle are each other's targets and stay roots of their own.
//
// It reads the project's live records (record.Store.LiveIssues), or takes the pass's last read
// where it still stands (standingRead): the rank read's check of its answer judged the records
// in this transaction just before its pass (applyRankRead), so that pass reads them no second
// time. Each pass after an adoption reads them again (readPass) without asking whether that read
// stands: the adoption wrote the issues row of each member it moved (workflow's moveIntoTree), a
// table a judgement reads, so it stands no longer (lastStands). A candidate's parent may be a
// finished child of a live tree, which that read leaves out, so the parents it does not hold are
// read by key (record.Store.IssuesOf); a target is a live tree's root, which it always holds.
func (a *operation) adoptQueuedRoots(ctx context.Context, tx pgx.Tx, respectHolds bool) (passRead, error) {
	take := a.standingRead
	for {
		read, err := take(ctx, tx)
		if err != nil {
			return passRead{}, err
		}
		issues, facts := read.issues, read.facts
		// A target whose tree is not live is skipped here, so every target asked about is live.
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
			ran, err := a.engine.RanAsRoot(ctx, tx, issue)
			if err != nil {
				return passRead{}, fmt.Errorf("read whether %s joins the tree of %s: %w", issue.Key, target.Key, err)
			}
			if ran == "" {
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
