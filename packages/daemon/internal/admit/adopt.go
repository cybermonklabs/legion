package admit

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type adoption struct {
	issue, target record.Issue
	child         intake.AdoptedChild
}

type queuedRootReadsKey struct{}

// WithQueuedRootReads carries Dispatch's current queued-root ancestry into the admission transaction.
func WithQueuedRootReads(ctx context.Context, reads map[string]intake.AncestryRead) context.Context {
	previous, _ := ctx.Value(queuedRootReadsKey{}).(map[string]intake.AncestryRead)
	if len(previous) != 0 {
		if len(reads) == 0 {
			return ctx
		}
		merged := make(map[string]intake.AncestryRead, len(previous)+len(reads))
		maps.Copy(merged, previous)
		maps.Copy(merged, reads)
		reads = merged
	}
	return context.WithValue(ctx, queuedRootReadsKey{}, reads)
}

// QueuedParentReadsOwed returns the roots whose ancestry still needs an admission pass.
func (a *Admission) QueuedParentReadsOwed() []string {
	return a.leftUnadopted()
}

type queuedParentRead struct {
	revision int64
	parent   string
	chain    []string
}

type parentageStatus uint8

const (
	parentageCurrent parentageStatus = iota
	parentageUnread
	parentageUnavailable
)

func (a *operation) rootParentage(ctx context.Context, issue record.Issue) parentageStatus {
	parents, tried := a.parentsRead[issue.Key]
	if !tried {
		if a.UsesTypedAdmission(ctx, issue.Key) {
			return parentageUnread
		}
		return parentageCurrent
	}
	read, _ := taskAdmissionReadOf(ctx, issue.Key)
	if parents.revision == 0 || parents.revision < max(issue.LastDispatchSeq, read.revision) ||
		parents.parent != intake.ParentKey(issue.Parent) || !slices.Equal(parents.chain, issue.Ancestry) {
		return parentageUnavailable
	}
	return parentageCurrent
}

func (a *operation) placementParentage(ctx context.Context, tx pgx.Tx, candidate record.LineEntry) (parentageStatus, error) {
	issue := candidate.Issue
	if candidate.Kind == record.LineQueuedRoot {
		return a.rootParentage(ctx, issue), nil
	}
	if candidate.Kind != record.LineFirstPhase || issue.Key == issue.Tree || issue.Phase != phase.Admitted ||
		!a.UsesTypedAdmission(ctx, issue.Key) {
		return parentageCurrent, nil
	}
	if parents, found := a.parentsRead[issue.Key]; found {
		read, _ := taskAdmissionReadOf(ctx, issue.Key)
		if parents.revision > 0 && parents.revision >= max(issue.LastDispatchSeq, read.revision) &&
			parents.parent == intake.ParentKey(issue.Parent) && slices.Contains(parents.chain, issue.Tree) {
			return parentageCurrent, nil
		}
		return parentageUnavailable, nil
	}
	prepared, _ := ctx.Value(queuedRootReadsKey{}).(map[string]intake.AncestryRead)
	parents, found := prepared[issue.Key]
	if !found {
		return parentageUnread, nil
	}
	read, _ := taskAdmissionReadOf(ctx, issue.Key)
	if !parents.Complete || parents.Seq < max(issue.LastDispatchSeq, read.revision) ||
		parents.Parent != intake.ParentKey(issue.Parent) || !slices.Contains(parents.Chain, issue.Tree) {
		return parentageUnavailable, nil
	}
	current, err := a.store.CheckDispatchParentReads(ctx, tx, parents.Parents)
	if err != nil || !current {
		return parentageUnavailable, err
	}
	return parentageCurrent, nil
}

func (a *operation) adoptQueuedRoots(ctx context.Context, tx pgx.Tx, respectHolds bool) (passRead, error) {
	prepared, readPass := ctx.Value(queuedRootReadsKey{}).(map[string]intake.AncestryRead)
	requiresRead := readPass || a.taskAdmission != nil
	if err := a.applyReread(ctx, tx, prepared); err != nil {
		return passRead{}, err
	}
	retrying := a.leftUnadopted()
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
		a.unadopted = nil
		var queued []record.Issue
		var unread []string
		for _, issue := range issues {
			if !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.Status != "todo" || !issue.HandedOver || issue.StoppedBy != "" {
				continue
			}
			if a.rootParentage(ctx, issue) != parentageCurrent ||
				a.parentsRead[issue.Key].revision == 0 && (issue.Parent != nil && requiresRead || slices.Contains(retrying, issue.Key)) {
				a.unadopted = append(a.unadopted, issue.Key)
				continue
			}
			if issue.Parent == nil {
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
			if a.parentsRead[issue.Key].revision > 0 && !slices.Contains(issue.Ancestry, target.Key) {
				continue
			}
			locked, err := a.store.LockCurrentIssue(ctx, tx, issue)
			if err != nil {
				return passRead{}, err
			}
			if !locked {
				a.unadopted = append(a.unadopted, issue.Key)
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
			a.keepUnadopted(ctx, a.unadopted)
			return read, nil
		}
		take = a.readPass
	}
}
