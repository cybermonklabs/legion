package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) dispatchIssue(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.retireSupersededSetBacks(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	if !signOffWriteAhead(issue, fact) {
		if err := e.readBasisOnCue(ctx, tx, fact); err != nil {
			return intake.Result{}, err
		}
	}
	if fact, err = SettleRetainedRepository(fact, issue); err != nil {
		return intake.Result{}, err
	}
	if issue == nil {
		if fact.OutdatedBy != 0 {
			return intake.Result{}, nil
		}
		return e.recordChildUnderLiveTree(ctx, tx, fact)
	}
	if !issue.Outdates(record.EventSeq, fact.Seq) {
		previousParent := ""
		if issue.Parent != nil {
			previousParent = *issue.Parent
		}
		if fact.Parent != previousParent {
			runs, err := factRunsOf(ctx)
			if err != nil {
				return intake.Result{}, err
			}
			runs.parentChanged = true
		}
		if err := e.ApplyRepositoryChange(ctx, tx, *issue, fact); err != nil {
			return intake.Result{}, err
		}
		if err := e.tellReparented(ctx, tx, issue, fact); err != nil {
			return intake.Result{}, err
		}
	}
	if consumed, err := e.ownNextChangeWrite(ctx, tx, *issue, fact); err != nil || consumed {
		return intake.Result{}, err
	}
	if consumed, err := e.rejectStaleHandover(ctx, tx, *issue, fact); err != nil || consumed {
		return intake.Result{}, err
	}
	if issue.Outdates(record.EventSeq, fact.Seq) {
		return intake.Result{}, nil
	}
	if !fact.DaemonActor && !fact.ResolvedOnly {
		if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
			return intake.Result{}, err
		}
	}
	if err := e.askAncestorsReadOnShownChange(ctx, tx, *issue, fact); err != nil {
		return intake.Result{}, err
	}
	if err := e.pendingRequestEvent(ctx, tx, *issue, fact); err != nil {
		return intake.Result{}, err
	}
	if fact.LinksKnown {
		moved, err := e.takeLinks(ctx, tx, *issue, fact.Links, true)
		if err != nil || moved {
			return intake.Result{}, err
		}
		if issue, err = e.store.Issue(ctx, tx, fact.Key); err != nil || issue == nil {
			return intake.Result{}, err
		}
	}
	closedAgain := fact.Status == issue.Status && fact.Status == record.DoneStatus && issue.Phase == phase.Done &&
		fact.Status != issue.DispatchStatus && !fact.DaemonActor
	if fact.Status == issue.Status && !closedAgain {
		return intake.Result{}, nil
	}
	if fact.Status == issue.DispatchStatus && !statusMoved(issue, fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if closeRootWriteAhead(issue, fact) && !controllerStatusWrite(fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if echoUnderClose(issue, fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if setBack, err := e.closeWaitDoor(ctx, tx, *issue, fact); err != nil || setBack {
		return intake.Result{}, err
	}
	if reasserted, err := e.sessionStatusWrite(ctx, tx, *issue, fact); err != nil || reasserted {
		return intake.Result{}, err
	}
	if taken, err := e.verificationPark(ctx, tx, *issue, fact); err != nil || taken {
		return intake.Result{}, err
	}
	if record.OutOfWorkflow(fact.Status) {
		if issue.Phase == phase.Done {
			if kept, err := e.closedHistoryMove(ctx, tx, *issue, fact); err != nil || kept {
				return intake.Result{}, err
			}
		}
		if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
			return intake.Result{}, err
		}
		if fact.Status == record.DoneStatus {
			switch {
			case issue.Phase == phase.Verifying || record.OnNextChange(*issue):
				if err := e.closedPast(ctx, tx, issue, fact.DispatchUser(), fact.ActorSession); err != nil {
					return intake.Result{}, err
				}
			case issue.Phase == phase.Done:
				if err := e.doneOnClosed(ctx, tx, *issue, fact.DispatchUser()); err != nil {
					return intake.Result{}, err
				}
			}
			if closedAgain {
				return intake.Result{}, nil
			}
		}
		return intake.Result{}, e.leave(ctx, tx, *issue, fact.Status, movedBy(fact))
	}
	if fact.Status == "todo" && (issue.Phase == phase.Verifying || issue.Phase == phase.Done) {
		if placed, err := e.requestDoor(ctx, tx, *issue, fact); err != nil || placed {
			return intake.Result{}, err
		}
	}
	if fact.Status == "todo" && claim.IsTreeRoot(issue.Key, issue.Tree) && issue.Phase == phase.Held && issue.Hold != nil && !issue.Readmittable() {
		return intake.Result{}, e.releaseHeldRoot(ctx, tx, *issue, fact)
	}
	if fact.Status == "todo" && !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return intake.Result{}, e.ReenterChild(ctx, tx, *issue, fact)
	}
	return intake.Result{}, nil
}

func runsNextChange(issue record.Issue) bool {
	return record.OnNextChange(issue) && record.InWorkflow(issue) && issue.Phase != phase.Held && issue.Phase != phase.Verifying
}

func (e *Engine) keepNextChange(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	e.logOnCommit(ctx, "workflow: a todo on a child whose next change runs keeps that change; the daemon re-asserts its status", "issue", issue.Key,
		"generation", issue.Generation, "phase", issue.Phase, "status", issue.Status, "sequence", fact.Seq)
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq))
}

func (e *Engine) retireSupersededSetBacks(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) error {
	if !fact.StatusChanged || fact.DaemonActor {
		return nil
	}
	superseded, err := record.SupersededSetBacks(ctx, e.store, tx, fact.Key, fact.Seq)
	if err != nil || len(superseded) == 0 {
		return err
	}
	if err := e.store.DropOutboxRows(ctx, tx, superseded); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a status change retired the set-backs of writes before it, which it supersedes",
		"issue", fact.Key, "seq", fact.Seq, "status", fact.Status, "rows", superseded)
	return nil
}

func (e *Engine) closeWaitDoor(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	controller := controllerStatusWrite(fact)
	if !record.OutOfWorkflow(fact.Status) || fact.ActorSession == "" && (!controller || fact.Status != record.DoneStatus) {
		return false, nil
	}
	waits := issue.Phase == phase.Verifying || record.OnNextChange(issue)
	held := ""
	if waits && fact.Status == record.DoneStatus && fact.ActorSession != "" {
		closes, holds, err := e.owningArchitectsClose(ctx, tx, issue, fact)
		if err != nil || closes {
			return false, err
		}
		held = holds
	}
	if !waits && fact.Status == record.DoneStatus {
		var err error
		if controller {
			waits, err = e.mergedThisGeneration(ctx, tx, issue)
		} else {
			waits, err = e.closesByChecks(ctx, tx, issue)
		}
		if err != nil {
			return false, err
		}
	}
	if !waits {
		return false, nil
	}
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return false, err
	}
	return true, e.setBackAndJudge(ctx, tx, issue.Key, fact, held)
}

// owningArchitectsClose says whether a done on a child whose close waits closes it: the done of the architect that
// owns the child, by a session Dispatch proved, whose claim holds its role, and that owns the child both under its
// recorded parent and under the parent this event gives it. A boot listing's done also needs that ownership under the
// parent the done's own event gave the child, since the listing shows the newest parent. A child held with its task
// stopped keeps the set-back, where stoppedMergeVerifies takes its merge. A linked pull request that holds the close
// holds this done too: holds names them for the set-back. A boot listing's done is judged on the links its own event
// shows, as intake judges them once it has taken them (listedLinkHolds).
func (e *Engine) owningArchitectsClose(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, string, error) {
	if !fact.SessionProven || record.HeldFor(issue, record.HoldTaskStopped) {
		return false, "", nil
	}
	architect, owns, err := e.sessionsArchitectOwns(ctx, tx, issue, fact.ActorSession)
	if err != nil || !owns || !architect.HoldsRole {
		return false, "", err
	}
	if owns, err = e.ownsUnderParent(ctx, tx, issue, architect.Issue, fact.Parent); err != nil || !owns {
		return false, "", err
	}
	if fact.ListedWrite != nil {
		if !fact.ListedWrite.ParentKnown {
			return false, "", nil
		}
		if owns, err = e.ownsUnderParent(ctx, tx, issue, architect.Issue, fact.ListedWrite.Parent); err != nil || !owns {
			return false, "", err
		}
	}
	var holds []heldLink
	if fact.ListedWrite != nil && fact.ListedWrite.LinksKnown {
		holds, err = e.listedLinkHolds(ctx, tx, issue, fact.ListedWrite.Links)
	} else {
		holds, err = setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	}
	if err != nil || len(holds) == 0 {
		return err == nil, "", err
	}
	named := make([]string, 0, len(holds))
	for _, held := range holds {
		named = append(named, held.named())
	}
	e.logOnCommit(ctx, "workflow: linked pull requests hold the close of the owning architect's done", "issue", issue.Key,
		"session", fact.ActorSession, "holds", len(holds), "listed", fact.ListedWrite != nil)
	return false, fmt.Sprintf(" Linked pull requests hold its close: %s. Close or withdraw each pull request, or remove its link, then write done on it again, or a person closes it.",
		strings.Join(named, "; ")), nil
}

// listedLinkHolds are the linked pull requests that hold the close of a boot listing's done, judged on the links the
// done's own event shows, as intake judges them once takeLinks has taken that event's links. Boot takes an issue's
// links only after the listing. A link the event keeps holds as setHolds judges it now, and one it removes holds
// nothing. One it adds holds while Legion has not read it, and while its pull request is this issue's and either open
// or ended while the issue worked on another repository, since taking the link opens that one again (linkAdded).
func (e *Engine) listedLinkHolds(ctx context.Context, tx pgx.Tx, issue record.Issue, links []intake.PullRequestLink) ([]heldLink, error) {
	taken, err := e.store.PullRequestLinksOf(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	current, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	var given []record.PullRequestLink
	var holds []heldLink
	for _, link := range links {
		written := record.PullRequestLink{Issue: issue.Key, Repo: link.Repo, Number: link.Number}
		if own := e.issueNameOf(issue, link.Repo); own != "" {
			written.Repo = own
		}
		if slices.ContainsFunc(given, sameLink(written)) {
			continue
		}
		given = append(given, written)
		if slices.ContainsFunc(taken, sameLink(written)) {
			if i := slices.IndexFunc(current, func(held heldLink) bool { return sameLink(written)(held.link) }); i >= 0 {
				holds = append(holds, current[i])
			}
			continue
		}
		row, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, written.Repo, written.Number)
		if err != nil {
			return nil, err
		}
		if row == nil {
			holds = append(holds, heldLink{link: written})
			continue
		}
		if row.Issue != issue.Key {
			continue
		}
		left, err := e.store.PullRequestEndedWhileLeft(ctx, tx, row.Repo, row.Number)
		if err != nil {
			return nil, err
		}
		if row.State == record.PullRequestOpen || left {
			holds = append(holds, heldLink{link: written, row: row})
		}
	}
	return holds, nil
}

func (e *Engine) ownsUnderParent(ctx context.Context, tx pgx.Tx, issue record.Issue, architect, parent string) (bool, error) {
	if parent == "" {
		return false, nil
	}
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	if parent != issue.Tree && !slices.ContainsFunc(members, func(member record.Issue) bool { return member.Key == parent }) {
		return false, nil
	}
	moved := issue
	moved.Parent = &parent
	for i := range members {
		if members[i].Key == issue.Key {
			members[i] = moved
		}
	}
	return record.OwnsUnder(members, issue.Tree, architect, moved), nil
}

func controllerStatusWrite(fact intake.DispatchIssue) bool {
	return fact.DaemonActor && fact.Requester == claim.RoleController
}

func (e *Engine) verificationPark(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if issue.Phase != phase.Verifying {
		return false, nil
	}
	switch {
	case controllerStatusWrite(fact) && (fact.Status == "backlog" || fact.Status == "icebox"):
		if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
			return false, err
		}
		if err := e.store.EndFlowRun(ctx, tx, issue, e.now(), fact.Status); err != nil {
			return false, err
		}
		issue.Status = fact.Status
		return true, e.keepStatus(ctx, tx, issue, fact)
	case record.VerificationParked(issue) && fact.Status == "todo" && fact.ActorSession == "":
		issue.Status = PhaseStatus(phase.Verifying)
		if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
			return false, err
		}
		if err := e.store.OpenFlowRun(ctx, tx, issue, e.now(), "resume", false); err != nil {
			return false, err
		}
		if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq)); err != nil {
			return false, err
		}
		return true, e.askCloseRead(ctx, tx, issue)
	}
	return false, nil
}

func (e *Engine) sessionStatusWrite(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if fact.ActorSession == "" {
		return false, nil
	}
	agent, err := e.store.SessionClaimsTree(ctx, tx, issue.Tree, fact.ActorSession)
	if err != nil {
		return false, err
	}
	if agent {
		if stands, err := e.owningArchitectsMove(ctx, tx, issue, fact); err != nil || stands {
			return false, err
		}
	} else {
		waiting := claim.IsTreeRoot(issue.Key, issue.Tree) && issue.AwaitingPerson() && !issue.Lingers()
		if admitted, err := record.TreeRunning(ctx, e.store, tx, issue, e.cfg.Steps); err != nil || !admitted && !waiting {
			return false, err
		}
	}
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: a session wrote a lifecycle status; the daemon re-asserts its own", "issue", issue.Key,
		"session", fact.ActorSession, "claims_tree", agent, "wrote", fact.Status, "status", issue.Status)
	if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq)); err != nil {
		return false, err
	}
	if agent {
		return true, nil
	}
	return true, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "status-reasserted", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("session %s set %s to %s, and the daemon set it back to %s", fact.ActorSession, issue.Key, fact.Status, issue.Status)})
}

func (e *Engine) owningArchitectsMove(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !record.OutOfWorkflow(fact.Status) {
		return false, nil
	}
	architect, owns, err := e.sessionsArchitectOwns(ctx, tx, issue, fact.ActorSession)
	if err != nil || !owns {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: the owning architect's status on its child stands", "issue", issue.Key,
		"session", fact.ActorSession, "architect", architect.Issue, "status", fact.Status)
	return true, nil
}

func (e *Engine) sessionsArchitectOwns(ctx context.Context, tx pgx.Tx, issue record.Issue, session string) (record.SessionArchitect, bool, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return record.SessionArchitect{}, false, nil
	}
	architect, held, err := e.store.ArchitectIssueOfSession(ctx, tx, issue.Tree, session)
	if err != nil || !held {
		return record.SessionArchitect{}, false, err
	}
	owns, err := e.architectOwns(ctx, tx, issue, architect.Issue)
	if err != nil || !owns {
		return record.SessionArchitect{}, false, err
	}
	return architect, true, nil
}

func (e *Engine) architectOwns(ctx context.Context, tx pgx.Tx, issue record.Issue, architect string) (bool, error) {
	if claim.IsTreeRoot(architect, issue.Tree) {
		return true, nil
	}
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	return record.OwnsUnder(members, issue.Tree, architect, issue), nil
}

func (e *Engine) observedIssue(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (record.Issue, error) {
	ancestry, err := e.Ancestry(ctx, tx, issue, fact.Ancestry)
	if err != nil {
		return issue, err
	}
	issue.Title, issue.Rank, issue.Priority, issue.Resolved, issue.Parent, issue.LastDispatchSeq = fact.Title, fact.Rank, fact.Priority, fact.Resolved, record.ParentOf(fact.Parent), fact.Seq
	issue.HandedOver, issue.DispatchStatus, issue.Ancestry = fact.HandedOver, fact.Status, ancestry
	return issue, nil
}

func (e *Engine) keepStatus(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	observed, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return err
	}
	return e.WriteIssue(ctx, tx, observed)
}

func statusMoved(recorded *record.Issue, fact intake.DispatchIssue) bool {
	return fact.StatusMoveSeq > 0 && fact.StatusMoveSeq <= fact.Seq && !recorded.Outdates(record.EventSeq, fact.StatusMoveSeq)
}

func echoUnderClose(recorded *record.Issue, fact intake.DispatchIssue) bool {
	if !fact.DaemonActor || fact.StatusMoveSeq != 0 || recorded == nil || recorded.Phase != phase.Done || recorded.Status != record.DoneStatus || fact.Status == record.DoneStatus {
		return false
	}
	for _, status := range phaseStatus {
		if status != "" && status == fact.Status {
			return true
		}
	}
	return false
}

func (e *Engine) askAncestorsReadOnShownChange(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	recordedParent := ""
	if issue.Parent != nil {
		recordedParent = *issue.Parent
	}
	if fact.Status != issue.DispatchStatus || fact.Parent != recordedParent {
		return e.askAncestorsRead(ctx, tx, issue)
	}
	return nil
}

func (e *Engine) rejectStaleHandover(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !fact.DaemonActor || !fact.HandedOver || fact.Status != "todo" {
		return false, nil
	}
	handover, err := e.store.Handover(ctx, tx, issue.Key)
	if err != nil || handover == nil {
		return false, err
	}
	root, err := e.store.Issue(ctx, tx, handover.Tree)
	if err != nil {
		return false, err
	}
	if !handover.Cancelled && issue.Tree == handover.Tree && root != nil && root.LingersAt(handover.Generation) {
		return false, nil
	}
	if err := e.store.DeleteHandover(ctx, tx, issue.Key); err != nil {
		return false, err
	}
	if !issue.Outdates(record.EventSeq, fact.Seq) {
		if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
			return false, err
		}
	}
	if issue.Status != fact.Status {
		if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq)); err != nil {
			return false, err
		}
	}
	e.logOnCommit(ctx, "workflow: rejected stale hand-over event", "issue", issue.Key, "tree", handover.Tree, "linger", handover.Generation)
	return true, nil
}
