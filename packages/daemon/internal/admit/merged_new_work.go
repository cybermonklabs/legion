package admit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// readmitRequest is admission's door of a request for new work (D17) on an issue a re-admission
// would take: a root at done, and a child at done or in verifying that a person unlinks and hands
// to Legion as a root of its own (an orphan, readmitOrphan). The record decides (workflow's
// RouteRequest). Where the work merged, the issue's next change starts in readmit's continuation
// mode (continueChange). Where the request waits for its merge read, the observation is recorded
// with the status todo and nothing else moves. Otherwise the re-admission runs as today, its whole
// clear included (readmit).
func (a *Admission) readmitRequest(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed, request workflow.Request) error {
	route, err := a.engine.RouteRequest(ctx, tx, stored, request)
	if err != nil {
		return fmt.Errorf("route the request on %s: %w", stored.Key, err)
	}
	switch route {
	case workflow.RequestStartsChange:
		return a.continueChange(ctx, tx, stored, o, request)
	case workflow.RequestWaits:
		o.Status = "todo"
		return a.recordObservation(ctx, tx, stored, o)
	}
	return a.readmit(ctx, tx, stored, o, false)
}

// readmitOrphan re-admits stored, a child Dispatch shows unlinked and handed to Legion (orphan), as
// a root of its own. In verifying its work merged, and at done it has no run to carry, so in either
// its accepted todo is request, a request for new work (D17) that the record decides
// (readmitRequest): where the work merged, its next change starts as a root of its own
// (continueChange). Every other orphan is re-admitted carrying its own run
// (record.Issue.CarriesRun).
func (a *Admission) readmitOrphan(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed, request workflow.Request) error {
	if stored.Phase == phase.Verifying || stored.Phase == phase.Done {
		return a.readmitRequest(ctx, tx, stored, o, request)
	}
	return a.readmit(ctx, tx, stored, o, stored.CarriesRun())
}

// requestOn is the request observation brings to stored at admission's orphan door
// (workflow.RequestOf). Where the record already took stored's todo, its door may have kept the
// request then (strandedRequest, workflow's KeepRequest), or queued a merge read that holds it, so
// this request reaches a todo the record took (workflow.Request.Recorded), and the change carries
// the kept row, or the read's request, with who asked rather than a second request beside it.
func requestOn(stored record.Issue, observation intake.DispatchIssue) workflow.Request {
	request := workflow.RequestOf(observation)
	request.Recorded = stored.Status == "todo"
	return request
}

// continueChange is readmit's continuation mode (D17, "The path of a request"): the issue stays the
// root of its tree, or becomes a root of its own where it is a child that leaves its tree, and its
// next change starts there (workflow's StartRequestedChange), which raises its own generation once
// and keeps its design gate.
//
// A root frees the slots of the generation that ended, as readmit does (releaseTreeSlots). A
// child already handed stays its own root. The members are owed their return (OweMembers), which
// the promotion or the pass that finds the tree running makes. It writes no generation of its own
// and keeps no stale approval, since the gate stays, and it calls no StartHandout, no
// RestartCaughtUp and no ClearTreeGeneration. The change waits in the admission line at admitted,
// and its promotion starts the root's architect (workflow's startArchitect): it resumes a standing
// run whose task the architect has not taken, and otherwise starts it with the request's task. The
// next-change notice tells a live one.
//
// A child that leaves its tree keeps its Dispatch parent and leaves its tree through the steps an
// orphan's re-admission takes: leaveTree, carryLeftTree and carryGateTo. Its new tree takes the old
// root's design gate by the carry's copy (carriedGate), its tree's run starts at the change's
// generation, and its carried-root row (record.HandedOverRoot) names that generation. The old tree,
// its root and its other members are untouched. Where the change's one guard starts nothing
// (workflow's StartNextChange), no generation stands to take the gate, so nothing is carried.
func (a *Admission) continueChange(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed, request workflow.Request) error {
	oldTree := stored.Tree
	orphan := !claim.IsTreeRoot(stored.Key, oldTree)
	var gates map[record.DesignStep]record.DesignGate
	if orphan {
		var err error
		if gates, err = a.leaveTree(ctx, tx, &stored, true); err != nil {
			return err
		}
		stored.TakenBack = false
	}
	stored.Project, stored.Title, stored.HandedOver = a.project, o.Title, true
	stored.Parent = record.ParentOf(o.Parent)
	stored.Rank, stored.Priority, stored.Resolved = o.Rank, o.Priority, o.Resolved
	stored.Status, stored.DispatchStatus = "todo", "todo"
	stored.LastDispatchSeq = o.Seq
	stored.Ancestry = nil
	// The tree does not move here: the change's own write moves it (ChangePlace.Tree), so an
	// orphan's tree run starts at the change's generation (record.Postgres.PutIssue).
	if err := a.engine.WriteIssue(ctx, tx, stored); err != nil {
		return fmt.Errorf("record the request on %s: %w", stored.Key, err)
	}
	if err := a.store.OweMembers(ctx, tx, stored.Key); err != nil {
		return fmt.Errorf("record the request on %s: %w", stored.Key, err)
	}
	if orphan {
		if err := a.carryLeftTree(ctx, tx, stored.Key, oldTree); err != nil {
			return err
		}
	} else if err := a.releaseTreeSlots(ctx, tx, oldTree); err != nil {
		return fmt.Errorf("record the request on %s: %w", stored.Key, err)
	}
	started, err := a.engine.StartRequestedChange(ctx, tx, stored.Key, request, workflow.ChangePlace{Tree: stored.Key, Parent: stored.Parent})
	if err != nil {
		return fmt.Errorf("start the next change of %s: %w", stored.Key, err)
	}
	if started == nil {
		return nil
	}
	pg.OnCommit(ctx, func() {
		a.log.Info("admission: a request on a merged issue starts its next change", "issue", started.Key, "tree", started.Tree,
			"generation", started.Generation, "from_tree", oldTree)
	})
	if orphan {
		return a.carryGateTo(ctx, tx, *started, gates)
	}
	return nil
}

// leaveTree takes stored, a member leaving its tree to become a root of its own, out of that tree
// before its new generation is written: the old tree's suspend of each of its roles is queued
// (workflow's StopLeftTree), and the outbox decides whether each claim still stands there. The
// record names the tree it left (record.Issue.HandedOverFrom), so it stays a tree of its own and
// nothing adopts it back (workflow's RanAsRoot). With carryGate it answers the design gate of the
// root it leaves, which its new tree takes (carryGateTo). It moves no tree and writes no record:
// the caller's write does both. readmit and continueChange both leave a tree through it.
func (a *Admission) leaveTree(ctx context.Context, tx pgx.Tx, stored *record.Issue, carryGate bool) (map[record.DesignStep]record.DesignGate, error) {
	if err := a.engine.StopLeftTree(ctx, tx, *stored); err != nil {
		return nil, err
	}
	stored.HandedOverFrom = stored.Tree
	if !carryGate {
		return nil, nil
	}
	gates, err := a.store.GatesOf(ctx, tx, stored.Tree)
	if err != nil {
		return nil, fmt.Errorf("read the gate %s leaves: %w", stored.Key, err)
	}
	return gates, nil
}

// carryLeftTree moves what key, a member that left oldTree, takes into the root of its own it
// becomes, once its record is written there: the experiment answers of the tree it leaves come
// with it (record.Store.CarryAssignments). readmit and continueChange both call it.
func (a *Admission) carryLeftTree(ctx context.Context, tx pgx.Tx, key, oldTree string) error {
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return fmt.Errorf("carry the experiments of %s: %w", key, err)
	}
	if _, err := a.store.CarryAssignments(ctx, tx, project, key, oldTree, a.declaredAssignments()); err != nil {
		return err
	}
	return nil
}

// carryGateTo copies gates, the design gate of the tree root a child leaves (leaveTree), onto
// root, the child as the root of its own it becomes, and records the root that carry made at that
// generation (record.HandedOverRoot): its architect then reads that it was carried in, with the
// gate where one came. An orphan's re-admission with carry (readmit) and a child's next change as
// a root of its own (continueChange) both call it.
func (a *Admission) carryGateTo(ctx context.Context, tx pgx.Tx, root record.Issue, gates map[record.DesignStep]record.DesignGate) error {
	if len(gates) > 0 {
		// The pairs root itself holds before the carry: a member of a gated tree can hold a copy of
		// its tree's gate, and the carry writes the old root's rows over that.
		held, err := a.store.GatesOf(ctx, tx, root.Key)
		if err != nil {
			return fmt.Errorf("read the gates of %s: %w", root.Key, err)
		}
		for _, gate := range gates {
			carried, err := a.carriedGate(ctx, tx, root.Key, gate)
			if err != nil {
				return fmt.Errorf("carry gate to %s: %w", root.Key, err)
			}
			if carried == nil {
				continue
			}
			if err := a.store.PutGate(ctx, tx, *carried); err != nil {
				return fmt.Errorf("carry gate to %s: %w", root.Key, err)
			}
		}
		if err := a.store.BaselineTold(ctx, tx, root.Key, root.Key, a.now()); err != nil {
			return fmt.Errorf("take the baseline of %s's architect: %w", root.Key, err)
		}
		// The carry binds root's steps to the old root's documents, so it moves the pairs of a root
		// that held none and leaves those of one re-admitted onto the same documents
		// (record.PublishChangedGates); a carry is the one path that gives an issue a gate without
		// its architect registering anything, so Dispatch hears of it here or nowhere.
		if err := record.PublishChangedGates(ctx, a.store, tx, a.engine.GatedSteps(), root.Key, held, a.now()); err != nil {
			return fmt.Errorf("publish the gates carried to %s: %w", root.Key, err)
		}
	}
	return a.store.PutHandedOverRoot(ctx, tx, record.HandedOverRoot{Issue: root.Key, Generation: root.Generation, GateCarried: len(gates) > 0})
}

// strandedRequest is a todo observation of a child at done or in verifying whose tree cannot place
// its request (workflow's RequestInPlace) and that is not admitted as a root of its own (D17, "A
// stranded child at done with todo"): the request is accepted, and the record decides it now
// (workflow's RouteRequest), so a merge it knows is saved, a request on a closed issue with no proof
// of its merge queues its merge read, and a person's confirmation is taken. Where the work merged,
// the request is kept with who asked (workflow's KeepRequest) until the child's change starts: at
// done its tree's run starts it (reenterStrandedChildren), and in verifying the judge of the close
// does once its tree runs. Where the request waits, the merge read's row holds who asked, and its
// answer keeps the request (applyMergeRead). The child stays where it stands, recorded todo. An
// edit of a child already todo is no request.
func (a *Admission) strandedRequest(ctx context.Context, tx pgx.Tx, stored record.Issue, status string, request workflow.Request) error {
	if status != "todo" || stored.Status == "todo" || claim.IsTreeRoot(stored.Key, stored.Tree) {
		return nil
	}
	if stored.Phase != phase.Done && stored.Phase != phase.Verifying {
		return nil
	}
	inPlace, err := a.engine.RequestInPlace(ctx, tx, stored)
	if err != nil || inPlace {
		return err
	}
	route, err := a.engine.RouteRequest(ctx, tx, stored, request)
	if err != nil || route != workflow.RequestStartsChange {
		return err
	}
	return a.engine.KeepRequest(ctx, tx, stored, request)
}

// applyMergeRead is admission's half of the merge read's answer (intake.MergeRead), after the
// workflow's, which saved the merge and placed an issue whose change starts in place (workflow's
// RequestInPlace): where the request still stands (workflow's MergeReadRequest), a root at done,
// and a child of a tree that does not run that Dispatch showed labelled with no parent
// (treerule.ObserveChild), start their next change in readmit's continuation mode with the request
// as the row stands now. Any other child of such a tree, unlabelled or still under its parent,
// stays where it stands and keeps that request with who asked (workflow's KeepRequest), and its
// tree's run starts its change carrying it (reenterStrandedChildren). The row ends either way: the
// record now holds the merge.
func (a *Admission) applyMergeRead(ctx context.Context, tx pgx.Tx, fact intake.MergeRead) error {
	stored, request, standing, err := a.engine.MergeReadRequest(ctx, tx, fact)
	if err != nil || !standing {
		return err
	}
	inPlace, err := a.engine.RequestInPlace(ctx, tx, stored)
	if err != nil || inPlace {
		return err
	}
	if err := a.store.CancelMergeRead(ctx, tx, stored.Key); err != nil {
		return err
	}
	if !claim.IsTreeRoot(stored.Key, stored.Tree) && (!stored.HandedOver || stored.Parent != nil) {
		return a.engine.KeepRequest(ctx, tx, stored, request)
	}
	o := observed{Title: stored.Title, Parent: deref(stored.Parent), Rank: stored.Rank, Priority: stored.Priority, Resolved: stored.Resolved,
		Status: "todo", Shown: stored.DispatchStatus, Ancestry: stored.Ancestry, HandedOver: stored.HandedOver, Seq: stored.LastDispatchSeq}
	return a.continueChange(ctx, tx, stored, o, request)
}
