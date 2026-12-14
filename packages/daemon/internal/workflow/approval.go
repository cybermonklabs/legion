package workflow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// approvalHolds says whether the start of the step at the place of w's task waits for a person's
// approval of the tree root's design: the project requires approval (`gates.design` names a step)
// and w stands at a step of the type implementation. Every other step, the planner's among them,
// starts before approval, and so do the merge and the retro, which are no steps of the plan: the
// retro's place answers the task's last implementation step (Walk.stepAt), the work it reports on,
// which the approval let start long before.
func (e *Engine) approvalHolds(w Walk) bool {
	if len(e.cfg.Steps) == 0 || w.Place.Kind != record.PlaceStep {
		return false
	}
	if !w.Stored {
		// A run with no plan rows began its work before plan rows existed, so the design gate of
		// its day already let it into implementation, and it has no task row to keep a wait on.
		return false
	}
	step, ok := w.stepAt(w.Place)
	return ok && step.Type == plan.TypeImplementation
}

// waitForApproval keeps the start of s's step, an implementation step (approvalHolds), waiting for
// a person's approval of the tree root's design: the task's row records the wait
// (record.StepWaitApproval) and keeps begun whole (record.Store.KeepWaitedStart), as a wait for the
// step's agent does, and the approval seed of the tree's root is queued. Nothing of the step
// starts. The record's cache of Dispatch's approval (record.DesignApproval) decides nothing here:
// it can lag any review or version Dispatch recorded since its row was written, so only the seed's
// own read of Dispatch starts the step (approvalRead).
func (e *Engine) waitForApproval(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart) error {
	issue, w := s.issue, s.walk
	if w.Wait != record.StepWaitApproval || w.WaitSince == nil {
		since := e.now()
		if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, w.Task, record.StepWaitApproval, &since); err != nil {
			return err
		}
	}
	if err := e.store.KeepWaitedStart(ctx, tx, issue.Key, issue.Generation, w.Task, begun); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: an implementation step waits for a person's approval of the design", "issue", issue.Key, "tree", issue.Tree,
		"task", w.Task, "place", placeWords(w.Place), "role", role)
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil {
		return err
	}
	return e.queueApprovalSeed(ctx, tx, *root)
}

// queueApprovalSeed queues the approval seed of root at its generation (record.ApprovalSeed),
// whose read of Dispatch must succeed within record.ApprovalReadBound. A seed of that generation
// still pending is that read, and its deadline stands (record.EnqueueApprovalSeed).
func (e *Engine) queueApprovalSeed(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	now := e.now()
	queued, err := record.EnqueueApprovalSeed(ctx, tx, e.store, root.Key,
		record.ApprovalSeed{Generation: root.Generation, Deadline: now.Add(record.ApprovalReadBound)}, now)
	if err != nil || !queued {
		return err
	}
	e.logOnCommit(ctx, "workflow: the approval seed reads Dispatch's approval of the root's design", "issue", root.Key,
		"generation", root.Generation)
	return nil
}

// approvalWaiter is a running task of a tree whose step waits for approval (record.StepWaitApproval).
type approvalWaiter struct {
	issue string
	task  string
}

// approvalWaiters is every running task of tree whose step waits for approval, by issue key and
// then in its plan's task order.
func (e *Engine) approvalWaiters(ctx context.Context, tx pgx.Tx, tree string) ([]approvalWaiter, error) {
	members, err := e.store.TreeIssues(ctx, tx, tree)
	if err != nil || len(members) == 0 {
		return nil, err
	}
	keys := make([]string, len(members))
	for i, member := range members {
		keys[i] = member.Key
	}
	plans, err := e.store.PlansOf(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	var waiters []approvalWaiter
	for _, key := range keys {
		stored := plans[key]
		if stored == nil {
			continue
		}
		for _, task := range stored.Tasks {
			if task.State == record.TaskRunning && task.StepWait == record.StepWaitApproval {
				waiters = append(waiters, approvalWaiter{issue: key, task: task.Task})
			}
		}
	}
	return waiters, nil
}

// dispatchArtifact applies a review or a version of a Dispatch document (intake.DispatchArtifact).
//
// An approval that Dispatch does not record as a person's (intake.DispatchArtifact.ApprovedByPerson:
// a session's, an App's, Dispatch's own, one naming nobody, a plan review) changes nothing; the
// engine logs it once the fact commits (intake.NotAPersonsApprovalLine).
//
// The Verification document of an issue that waits in verifying is read again on a version or an
// approval (verificationChanged). A person's approval of the primary document of a parked labelled
// root whose tree is not live is that person's handover of the root (personHandover): it queues the
// root's todo, or, where the root's status changed after the approval, it queues nothing and the
// controller is told (refuseHandover). Such an approval raises the root's cached approval quietly,
// since the tree has no architect to tell.
//
// Every other event of a document the record caches for a tree root (record.DesignApproval) is the
// root's (rootDocument). An event of a document the cache does not hold, on a tree root in the
// workflow of a project that requires approval, queues the root's approval seed, whose read of
// Dispatch says which documents are the root's design and what a person approved of each, and
// carries the document's latest review, which the read applies in this event's place
// (readDocument).
func (e *Engine) dispatchArtifact(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) (intake.Result, error) {
	if fact.Kind == intake.DispatchArtifactApproved && !fact.ApprovedByPerson() {
		e.logOnCommit(ctx, intake.NotAPersonsApprovalLine, fact.NotAPersonsAttrs()...)
		return intake.Result{}, nil
	}
	if err := e.verificationChanged(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	handover, err := e.personHandover(ctx, tx, fact)
	if err != nil {
		return intake.Result{}, err
	}
	cached, err := e.store.ApprovalOfDocument(ctx, tx, fact.ArtifactID)
	if err != nil {
		return intake.Result{}, err
	}
	switch handover.kind {
	case handoverRefused:
		if err := e.raiseQuietly(ctx, tx, cached, handover.root, fact); err != nil {
			return intake.Result{}, err
		}
		step := record.DesignStepSpec
		if cached != nil {
			step = cached.Step
		}
		return intake.Result{}, e.refuseHandover(ctx, tx, fact, handover, step)
	case handoverQueued:
		if err := e.raiseQuietly(ctx, tx, cached, handover.root, fact); err != nil {
			return intake.Result{}, err
		}
		pending, err := e.store.PersonHandoverPending(ctx, tx, fact.Key)
		if err != nil || pending {
			return intake.Result{}, err
		}
		if err := e.enqueue(ctx, tx, fact.Key, record.PersonHandoverStatusWrite("todo", fact.Issue.Status)); err != nil {
			return intake.Result{}, err
		}
		e.logOnCommit(ctx, "admission: queued a person's handover", "issue", fact.Key, "source", "approval")
		return intake.Result{}, nil
	}
	if cached != nil {
		return intake.Result{}, e.rootDocument(ctx, tx, *cached, fact)
	}
	return intake.Result{}, e.seedUncachedDocument(ctx, tx, fact)
}

// seedUncachedDocument queues the approval seed of fact's issue for an event of a document the
// record caches for no root, where that issue is a tree root in the workflow of a project that
// requires approval: the document may be one of the root's design documents that no read has
// recorded yet, and only a read can say so, and of which step. The event applies nothing else.
func (e *Engine) seedUncachedDocument(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) error {
	if len(e.cfg.Steps) == 0 {
		return nil
	}
	root, err := e.recordedRoot(ctx, tx, fact.Key)
	if err != nil || root == nil || !record.InWorkflow(*root) || root.Lingers() {
		return err
	}
	return e.queueApprovalSeed(ctx, tx, *root)
}

// raiseQuietly raises cached, the cached approval of fact's document, to the version a person's
// approval in fact approves, telling nobody: a parked root's handover has no architect to tell.
// The document is root's primary document (intake.DispatchArtifact.MayQueueHandover), so where no
// row holds it and the daemon records root, the approval is written as root's spec row: a root
// parked before any read of its documents has no other record of the approval, and a changes
// request kept before it would otherwise outlive it (SupersedingApproval).
func (e *Engine) raiseQuietly(ctx context.Context, tx pgx.Tx, cached *record.DesignApproval, root *record.Issue, fact intake.DispatchArtifact) error {
	if cached == nil {
		if root == nil {
			return nil
		}
		cached = &record.DesignApproval{Issue: root.Key, Step: record.DesignStepSpec}
	}
	if !raises(*cached, fact.ArtifactID, fact.Version) {
		return nil
	}
	return e.store.PutApproval(ctx, tx, approvedRow(*cached, fact.ArtifactID, fact.Version, fact.Mark))
}

// raises says whether a person's approval of version of document raises cached, the record's
// approval of that step: cached holds another document, or no version approved, or an older one.
func raises(cached record.DesignApproval, document string, version int) bool {
	return version > 0 && (cached.ArtifactID != document || cached.ApprovedVersion == nil || *cached.ApprovedVersion < version)
}

// firstApproval says whether a person's approval of document is the first the record holds of
// cached's step: cached holds another document, or no version approved.
func firstApproval(cached record.DesignApproval, document string) bool {
	return cached.ArtifactID != document || cached.ApprovedVersion == nil
}

// approvedRow is cached as a person's approval of version of document, recorded at mark, leaves it.
func approvedRow(cached record.DesignApproval, document string, version int, mark record.EventMark) record.DesignApproval {
	approved := version
	return record.DesignApproval{Issue: cached.Issue, Step: cached.Step, ArtifactID: document, ApprovedVersion: &approved, ApprovedMark: mark}
}

// rootDocument applies fact, a review or a version of cached's document, a design document of the
// tree root cached.Issue, to that root. Nothing of the tree moves: no task stops or starts, no
// merge is held and no worker is told.
//
// A person's approval that raises the approved version (raises) writes the cache, queues the news
// of the approved design (record.QueueDesignNews) and tells the root's architect design-approved,
// whose reason ends with ownsTheWork on the first approval of the document; a changes request is
// told to the architect as design-changes-requested, once for each review (tellChangesOnce); a
// version writes nothing. A person's review placed after the start of the root's wait on a person
// answers that wait, and the resume that answer queues names the review in place of a notice
// (reviewRoot). Where a task of the tree waits for approval, the approval seed is queued, since the
// event can change what Dispatch shows: the cache starts no task (approvalRead).
func (e *Engine) rootDocument(ctx context.Context, tx pgx.Tx, cached record.DesignApproval, fact intake.DispatchArtifact) error {
	root, err := e.store.Issue(ctx, tx, cached.Issue)
	if err != nil || root == nil {
		return err
	}
	answered, err := e.reviewRoot(ctx, tx, *root, cached.Step, fact)
	if err != nil {
		return err
	}
	if fact.Kind == intake.DispatchArtifactApproved && raises(cached, fact.ArtifactID, fact.Version) {
		first := firstApproval(cached, fact.ArtifactID)
		if err := e.store.PutApproval(ctx, tx, approvedRow(cached, fact.ArtifactID, fact.Version, fact.Mark)); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a person approved a version of a root's design document", "issue", root.Key, "step", cached.Step,
			"artifact", fact.ArtifactID, "version", fact.Version, "seq", fact.Mark.Seq)
		if err := e.architectTookFirst(ctx, tx, root.Key, cached.Step, fact.Version, first); err != nil {
			return err
		}
		if err := record.QueueDesignNews(ctx, e.store, tx, root.Tree, e.now()); err != nil {
			return err
		}
		if !answered {
			if err := e.tellDesignApproved(ctx, tx, root.Key, cached.Step, fact.ArtifactID, fact.Version, fact.Mark, fact.Actor.Name(), first); err != nil {
				return err
			}
		}
	}
	waiters, err := e.approvalWaiters(ctx, tx, root.Tree)
	if err != nil || len(waiters) == 0 {
		return err
	}
	return e.queueApprovalSeed(ctx, tx, *root)
}

// reviewRoot applies fact, a review or a version of root's design document of step, to the root's
// wait on a person and to its architect, and reports whether it answered the wait: a person's
// review placed after the start of the wait answers it (answerAskWait), and a changes request that
// can be placed against the wait (placeable) is told once (tellChangesOnce). Both are once for each
// review, so its live event (rootDocument) and the approval seed's read of it (readReview) apply
// them once between them. Telling an approval is its caller's, since only the caller knows whether
// it raises the record's approval.
func (e *Engine) reviewRoot(ctx context.Context, tx pgx.Tx, root record.Issue, step record.DesignStep, fact intake.DispatchArtifact) (bool, error) {
	answered, err := e.answerAskWait(ctx, tx, root, step, fact)
	if err != nil || fact.Kind != intake.DispatchArtifactChangesRequested {
		return answered, err
	}
	placeable, err := e.placeable(ctx, tx, root.Key, fact)
	if err != nil || !placeable {
		return answered, err
	}
	return answered, e.tellChangesOnce(ctx, tx, step, fact, answered)
}

// tellDesignApproved queues the design-approved notice to the architect of root: a person, actor,
// approved version of document, step's document, at mark. The first approval of the document tells
// the architect it now owns the work (designApproved).
func (e *Engine) tellDesignApproved(ctx context.Context, tx pgx.Tx, root string, step record.DesignStep, document string, version int,
	mark record.EventMark, actor string, first bool) error {
	notice := record.Notice{Kind: "design-approved", Role: claim.RoleArchitect, Version: version, Actor: actor, Ref: stepRef(root, step),
		Review: mark, Artifact: document}
	if first {
		notice = designApproved(notice)
	}
	return e.notice(ctx, tx, root, notice)
}

// ownsTheWork is what a root's architect reads at the first approval of a design document: on the
// design-approved notice (designApproved) and on the resume task an approval answers
// (resumeTaskFor). The approval is its switch from writing the spec to owning the work. A child's
// switch is its parent's approving review, which the child architect's own text names, so no
// daemon text carries it.
const ownsTheWork = "You now own this work: your goal is to deliver it as fast as you can without compromising the spec's goals."

// designApproved adds the root architect's ownership message to the design-approved notice.
func designApproved(notice record.Notice) record.Notice {
	notice.Reason = strings.TrimSpace(notice.Reason + " " + ownsTheWork)
	return notice
}

// answerAskWait answers root, waiting on a person, with fact, a person's review of the root's
// design document of step, and reports whether it answered: an approval or a changes request,
// Dispatch recorded after the wait began (placedAfter), answers a wait on any question, since the
// person has decided what the root's work depends on. A new version is the architect's own act and
// answers nothing, and so does a review the person gave before the work was handed back to them.
func (e *Engine) answerAskWait(ctx context.Context, tx pgx.Tx, root record.Issue, step record.DesignStep, fact intake.DispatchArtifact) (bool, error) {
	if !root.AwaitingPerson() || root.Awaiting.AnsweredAt != nil || fact.Kind == intake.DispatchArtifactVersion {
		return false, nil
	}
	if !placedAfter(root, fact.Mark) {
		e.logOnCommit(ctx, "workflow: a review given before the wait began answers no wait", "issue", root.Key,
			"version", fact.Version, "review_seq", fact.Mark.Seq, "since_seq", root.Awaiting.Since.Seq)
		return false, nil
	}
	by, detail := record.AnsweredByApproval, fmt.Sprintf("version %d", fact.Version)
	if fact.Kind == intake.DispatchArtifactChangesRequested {
		by, detail = record.AnsweredByChanges, changesDetail(fact.Version, fact.Reason)
	}
	e.logOnCommit(ctx, "workflow: a person's review answered a root's wait", "issue", root.Key, "version", fact.Version, "event", fact.Kind,
		"ask", root.Awaiting.Ask)
	return true, e.answerWait(ctx, tx, root, waitAnswer{by: by, detail: detail,
		document: record.AnsweredDocument{Artifact: fact.ArtifactID, Step: step, Version: fact.Version}})
}

// changesDetail is how a changes request is named to the architect it resumes: its version and the
// reason the person gave. It is display text only: the version is recorded beside it
// (record.AnsweredDocument.Version), and nothing reads it back out of the text.
func changesDetail(version int, reason string) string {
	return fmt.Sprintf("version %d: %q", version, reason)
}

// unplaceable says whether an act or review at mark cannot be placed against root's wait: the root
// waits from a sequenced start and the mark has no sequence (a read of a Dispatch that predates
// it). Such a review answers no wait and is neither told nor recorded as told, since its own
// sequenced event, still to come, decides whether it answers the wait or reaches the architect.
func unplaceable(root record.Issue, mark record.EventMark) bool {
	return root.AwaitingPerson() && root.Awaiting.Since.Seq > 0 && mark.Seq == 0
}

// placedAfter says whether mark is placed after the start of root's wait (record.EventMark.After),
// by the one placement rule (unplaceable): an unsequenced mark against a sequenced start never is.
func placedAfter(root record.Issue, mark record.EventMark) bool {
	return !unplaceable(root, mark) && mark.After(root.Awaiting.Since)
}

// placeable says whether a changes request can be placed against key's wait, and so may be told
// and recorded as told (unplaceable). Every other event is placeable.
func (e *Engine) placeable(ctx context.Context, tx pgx.Tx, key string, fact intake.DispatchArtifact) (bool, error) {
	if fact.Kind != intake.DispatchArtifactChangesRequested {
		return true, nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return true, err
	}
	if unplaceable(*issue, fact.Mark) {
		e.logOnCommit(ctx, "workflow: a changes request with no sequence cannot be placed against a root's wait, and is neither told nor recorded",
			"issue", key, "version", fact.Version, "since_seq", issue.Awaiting.Since.Seq)
		return false, nil
	}
	return true, nil
}

// tellChangesOnce tells fact's changes request, on the document of step, to its issue's architect
// once, by a notice or by the task that resumes it, never both: a request that answered the root's
// wait (answered) is named by that task, so it is only recorded as told.
func (e *Engine) tellChangesOnce(ctx context.Context, tx pgx.Tx, step record.DesignStep, fact intake.DispatchArtifact, answered bool) error {
	if answered {
		e.logOnCommit(ctx, "workflow: a changes request on a root waiting on a person is named by its resume, not by a notice",
			"issue", fact.Key, "version", fact.Version)
	}
	return e.tellChanges(ctx, tx, fact.Key, step, fact.ArtifactID, fact.Version, fact.Reason, fact.Actor.Name(), fact.Mark, !answered)
}

// tellChanges tells key's architect that a person asked for changes to version of artifact, the
// document of step, at mark: a design-changes-requested notice with the reason and the person who
// asked (reviewer), which the outbox relays to the controller where nobody in a parked tree hears
// it. Each review is told once in each generation, keyed by its document, version and place in
// Dispatch's log (reviewPlace), whatever carries it. A review a person's approval followed
// (SupersedingApproval, asked of the record's cached approval) is no longer their word, and is
// neither told nor marked. With notify false the review is marked and nothing is sent.
//
// The notice is work the daemon hands a root's architect while it writes its spec at admitted, so
// it is a handout: what the architect handed back at or before the review is part of the spec it
// is now asked to revise (record.Store.TakeInThrough), and a review with no sequence takes in
// everything the record holds (record.Store.StartHandout).
func (e *Engine) tellChanges(ctx context.Context, tx pgx.Tx, key string, step record.DesignStep, artifact string, version int, reason, reviewer string,
	mark record.EventMark, notify bool) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	approvals, err := e.store.ApprovalsOf(ctx, tx, key)
	if err != nil {
		return err
	}
	if superseded := SupersedingApproval(approvalOfStep(approvals, step), Decision{Kind: record.DecisionDesignChangesRequested, Step: step,
		Artifact: artifact, Version: version, Mark: mark}); superseded != nil {
		e.logOnCommit(ctx, "workflow: a changes request an approval followed is not told", "issue", key, "version", version,
			"approved", superseded.By.Version)
		return nil
	}
	fresh, err := e.store.MarkProcessed(ctx, tx, "design-changes-told", fmt.Sprintf("%s:%d:%s:%d:%s", key, issue.Generation, artifact, version, reviewPlace(mark)))
	if err != nil || !fresh {
		if err == nil {
			e.logOnCommit(ctx, "workflow: a changes request the architect was already told of is not told again", "issue", key, "version", version)
		}
		return err
	}
	if !notify {
		return nil
	}
	if err := e.notice(ctx, tx, key, record.Notice{Kind: "design-changes-requested", Role: claim.RoleArchitect, Version: version, Reason: reason,
		Actor: reviewer, Ref: stepRef(key, step), Review: mark, Artifact: artifact}); err != nil {
		return err
	}
	if issue.Phase != phase.Admitted || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	if mark.Seq > 0 {
		return e.store.TakeInThrough(ctx, tx, issue.Key, mark.Seq)
	}
	return e.store.StartHandout(ctx, tx, issue.Key)
}

// reviewPlace is where a review stands in its issue's Dispatch event log, as a told-once mark keys
// it (tellChanges): Dispatch's time of the review, else its sequence, else none. The time comes
// first because a read that gives no sequence must key a review as its live event does.
func reviewPlace(mark record.EventMark) string {
	switch {
	case !mark.At.IsZero():
		return fmt.Sprint(mark.At.UnixNano())
	case mark.Seq > 0:
		return fmt.Sprintf("s%d", mark.Seq)
	}
	return "none"
}

// personHandover says which of three outcomes fact comes to as a person's handover of its root
// (handoverDecision). A person's handover is a person's own approval that is no carry of the
// primary document of a root with no parent in its project, which Dispatch's view shows labelled
// and parked (intake.DispatchArtifact.MayQueueHandover), whose tree is not live. It queues the
// root (handoverQueued) unless the root's status changed after the approval, which the issue's
// Dispatch event log showed when the fact was prepared (intake.DispatchArtifact.StatusChangedSeq):
// that refuses it (handoverRefused), since a person who approved and then parked the root again
// keeps it parked. Every other fact is no handover (the zero handoverDecision). A root whose tree
// is live is no handover, whatever Dispatch shows: the park's own event, when the daemon applies
// it, takes the tree out (leave).
//
// The controller prompt's tick procedure skips the approvals this queues. A change to which
// approvals queue needs the same change in that procedure.
func (e *Engine) personHandover(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) (handoverDecision, error) {
	if !fact.MayQueueHandover() {
		return handoverDecision{}, nil
	}
	stored, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return handoverDecision{}, err
	}
	if stored != nil {
		if live, err := record.TreeLive(ctx, e.store, tx, *stored); err != nil || live {
			return handoverDecision{}, err
		}
	}
	if fact.StatusChangedSeq > 0 {
		return handoverDecision{kind: handoverRefused, root: stored}, nil
	}
	return handoverDecision{kind: handoverQueued, root: stored}, nil
}

// handoverDecision is personHandover's decision: its outcome (kind) and the root's record. The
// zero value is no handover.
type handoverDecision struct {
	kind handoverKind
	// root is the root's record, nil for a root the daemon does not record and for no handover.
	root *record.Issue
}

// handoverKind is which of three outcomes an artifact event comes to as a person's handover of
// its parked root (personHandover): the zero kind is no handover.
type handoverKind int

const (
	// handoverQueued is a person's handover with no change of the root's status after it:
	// dispatchArtifact queues the root's todo.
	handoverQueued handoverKind = iota + 1
	// handoverRefused is such an approval after which the root's status changed: the root is not
	// queued, and the controller is told (refuseHandover).
	handoverRefused
)

// refuseHandover tells of a refused handover (handoverRefused): it logs a warning once the fact
// commits, naming the approval's sequence and the sequence of the Dispatch event that changed the
// root's status after it, and hands the approval to the one rule for a decision nobody in its tree
// hears (record.RelayParkedDecision), under the reference of the document's step (stepRef), with a
// reason that says todo on the root brings it back. It is relayed only while it is still the
// person's word (RefSuperseded, asked of the record's cached approvals). A root the daemon does not
// record has no tree to relay for, so it is told by the warning alone.
func (e *Engine) refuseHandover(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact, handover handoverDecision, step record.DesignStep) error {
	outcome := record.RelayNone
	ref := stepRef(fact.Key, step)
	if handover.root != nil {
		approvals, err := e.store.ApprovalsOf(ctx, tx, fact.Key)
		if err != nil {
			return err
		}
		approval := Decision{Kind: record.DecisionDesignApproved, Artifact: fact.ArtifactID, Version: fact.Version, Mark: fact.Mark}
		if RefSuperseded(approvals, fact.Key, ref, approval) == nil {
			if outcome, err = e.relayRefusedHandover(ctx, tx, fact, *handover.root, ref); err != nil {
				return err
			}
		}
	}
	e.warnOnCommit(ctx, "workflow: a person's approval of a parked root is older than a change of the root's status; the root is not queued as their handover",
		"issue", fact.Key, "artifact", fact.ArtifactID, "version", fact.Version, "actor", fact.Actor.Name(),
		"approval_seq", fact.Mark.Seq, "status_change_seq", fact.StatusChangedSeq, "controller_told", outcome == record.RelaySent)
	return nil
}

// relayRefusedHandover hands the refused handover's approval, which still stands, to the one rule
// for a decision nobody in its tree hears (refuseHandover), under ref, the reference of the
// document's step, with the reason that says why it queued nothing.
func (e *Engine) relayRefusedHandover(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact, root record.Issue, ref string) (record.RelayOutcome, error) {
	reason := fmt.Sprintf("the approval, at Dispatch event %d, came before a change of %s's status: its status changed after the approval, by event %d, "+
		"so Legion did not queue %s as the person's handover; set %s to todo to bring it back", fact.Mark.Seq, fact.Key, fact.StatusChangedSeq, fact.Key, fact.Key)
	return record.RelayParkedDecision(ctx, tx, e.store, fact.Key, root, true,
		record.ParkedDecision{Ref: ref, Decision: record.DecisionDesignApproved, Actor: fact.Actor.Name(), At: e.decidedAt(fact.Mark),
			Seq: fact.Mark.Seq, Artifact: fact.ArtifactID, Version: fact.Version},
		record.Notice{Version: fact.Version, Reason: reason})
}

// approvalRead applies the approval seed's read of Dispatch (intake.ApprovalRead) to the tree root
// it read, at the generation it was queued for: a read of an earlier generation applies nothing.
// Each document the read found is written to the record's cache (record.Store.PutApproval, which
// never lowers the version approved), and what the read brings that the cache did not hold is told
// (readDocument): a person's approval the cache did not hold yet is told as a live one is, the news
// of the approved design is queued and the root's architect is told design-approved, and the
// latest review of a document the cache held no row of is applied as its live event would have
// been. Whether the design is approved is judged from the read alone (record.Approved over the
// read's rows, under the steps `gates.design` names), never from the cache. Where it is, each
// running task of the tree whose step waits for approval starts from the start it kept
// (startApproved); otherwise each keeps waiting, and the next event of a root document or the next
// implementation start reads Dispatch again.
func (e *Engine) approvalRead(ctx context.Context, tx pgx.Tx, fact intake.ApprovalRead) (intake.Result, error) {
	root, err := e.recordedRoot(ctx, tx, fact.Root)
	if err != nil || root == nil || root.Generation != fact.Generation {
		return intake.Result{}, err
	}
	cached, err := e.store.ApprovalsOf(ctx, tx, root.Key)
	if err != nil {
		return intake.Result{}, err
	}
	read := make(map[record.DesignStep]record.DesignApproval, len(fact.Documents))
	raised := false
	for _, document := range fact.Documents {
		row := record.DesignApproval{Issue: root.Key, Step: document.Step, ArtifactID: document.ArtifactID}
		if document.ApprovedVersion > 0 {
			row = approvedRow(row, document.ArtifactID, document.ApprovedVersion, document.Mark)
		}
		read[document.Step] = row
		before, held := cached[document.Step]
		if !held {
			before = record.DesignApproval{Issue: root.Key, Step: document.Step}
		}
		if err := e.store.PutApproval(ctx, tx, row); err != nil {
			return intake.Result{}, err
		}
		rose, err := e.readDocument(ctx, tx, root.Key, before, document)
		if err != nil {
			return intake.Result{}, err
		}
		raised = raised || rose
	}
	if raised {
		if err := record.QueueDesignNews(ctx, e.store, tx, root.Tree, e.now()); err != nil {
			return intake.Result{}, err
		}
	}
	waiters, err := e.approvalWaiters(ctx, tx, root.Tree)
	if err != nil || len(waiters) == 0 {
		return intake.Result{}, err
	}
	if !record.Approved(e.cfg.Steps, read) {
		e.logOnCommit(ctx, "workflow: Dispatch shows the root's design not approved, so its implementation steps keep waiting", "issue", root.Key,
			"waiting", len(waiters), "required", record.StepNames(record.RequiredSteps(e.cfg.Steps, read)))
		return intake.Result{}, nil
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, root.Tree)
	if err != nil || lingers {
		return intake.Result{}, err
	}
	for _, waiter := range waiters {
		if err := e.startApproved(ctx, tx, waiter); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, nil
}

// readDocument tells what the approval seed's read of document, a design document of root, brings
// that before, the record's approval of the document's step before the read, did not hold, and
// reports whether the read raised the version approved. A person's approval that raises it
// (raises) is told to the architect as design-approved. Where before is no row of the document,
// the document's latest review (intake.ApprovalDocument.Review) is applied as its live event is
// applied to a document the record holds (readReview), since that event, which found no row, could
// apply nothing but the read. A latest review that is the approval raised and answers the root's
// wait is named by the resume that answer queues in place of design-approved, as in rootDocument.
// A latest review that is a changes request is applied after the approval the read raises, which
// came before it, so the architect is told the person's latest word last.
func (e *Engine) readDocument(ctx context.Context, tx pgx.Tx, root string, before record.DesignApproval, document intake.ApprovalDocument) (bool, error) {
	review := document.Review
	if before.ArtifactID == document.ArtifactID {
		review = nil
	}
	answered := false
	if review != nil && review.Kind == intake.DispatchArtifactApproved {
		var err error
		if answered, err = e.readReview(ctx, tx, root, document.Step, review.Event(root, document.ArtifactID)); err != nil {
			return false, err
		}
	}
	rose := raises(before, document.ArtifactID, document.ApprovedVersion)
	if rose {
		first := firstApproval(before, document.ArtifactID)
		if err := e.architectTookFirst(ctx, tx, root, document.Step, document.ApprovedVersion, first); err != nil {
			return false, err
		}
		if !answered {
			if err := e.tellDesignApproved(ctx, tx, root, document.Step, document.ArtifactID, document.ApprovedVersion, document.Mark,
				document.Actor.Name(), first); err != nil {
				return false, err
			}
		}
	}
	if review != nil && review.Kind != intake.DispatchArtifactApproved {
		if _, err := e.readReview(ctx, tx, root, document.Step, review.Event(root, document.ArtifactID)); err != nil {
			return false, err
		}
	}
	return rose, nil
}

// readReview applies review, a latest review of root's design document of step as the approval
// seed read it, to the root as its record stands now (reviewRoot), and reports whether it answered
// the root's wait. The record is read again for each review, since a review the same read applied
// before it may have answered that wait.
func (e *Engine) readReview(ctx context.Context, tx pgx.Tx, root string, step record.DesignStep, review intake.DispatchArtifact) (bool, error) {
	issue, err := e.store.Issue(ctx, tx, root)
	if err != nil || issue == nil {
		return false, err
	}
	return e.reviewRoot(ctx, tx, *issue, step, review)
}

// architectTookFirst records that the root's architect took version of step's document where it is
// the document's first approval: the architect asked for that approval and is told it by the
// design-approved notice, so the news reconcile owes it no summary of the version it asked
// approved. A step the architect's record already knows keeps the version it holds
// (Store.FillTold), so a later approval is still news to it.
func (e *Engine) architectTookFirst(ctx context.Context, tx pgx.Tx, root string, step record.DesignStep, version int, first bool) error {
	if !first {
		return nil
	}
	return e.store.FillTold(ctx, tx, root, record.AudienceArchitect, "", map[record.DesignStep]int{step: version}, e.now())
}

// startApproved starts the step of waiter's task that waits for approval, now that the approval
// seed's read shows the design approved (approvalRead), as the hand-on of a freed agent starts a
// step that waited for its agent (handOn): the issue and the task's scope are read again, since
// each start before it changed the issue's running steps, the wait ends, and the step starts
// through Engine.start from the start the wait kept (record.PlanTask.WaitedStart), marked approved
// so it does not wait for approval again. It can wait for its agent then, as any start can. The
// news of the tree is reconciled after the start (queueMovedNews), as every other start of a step
// does: the holder that begins work here took no version while its step waited, so the release
// that owed this start found nobody to tell and queued nothing. A step whose start the issue's
// wait on its open children holds is left waiting: the return out of that wait starts it, and asks
// Dispatch again.
func (e *Engine) startApproved(ctx context.Context, tx pgx.Tx, waiter approvalWaiter) error {
	issue, err := e.store.Issue(ctx, tx, waiter.issue)
	if err != nil || issue == nil {
		return err
	}
	s, err := e.scopeOf(ctx, tx, *issue, waiter.task)
	if err != nil {
		return err
	}
	w := s.walk
	if w.State != record.TaskRunning || w.Wait != record.StepWaitApproval || record.StartHeldByChildren(*issue, s.plan, waiter.task, w.placePhase()) {
		return nil
	}
	row, ok := s.plan.TaskOf(waiter.task)
	if !ok {
		return fmt.Errorf("start task %s of %s on its approval: its plan holds no such task", waiter.task, issue.Key)
	}
	if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, waiter.task, record.StepWaitNone, nil); err != nil {
		return err
	}
	s.walk.Wait, s.walk.WaitSince = record.StepWaitNone, nil
	role := w.endingRole(w.placePhase())
	e.logOnCommit(ctx, "workflow: Dispatch shows the design approved, so an implementation step that waited for it starts", "issue", issue.Key,
		"tree", issue.Tree, "task", waiter.task, "place", placeWords(w.Place), "role", role)
	if err := e.startWaitedWith(ctx, tx, s, role, row.WaitedStart, startMarks{approved: true}); err != nil {
		return err
	}
	return e.queueMovedNews(ctx, tx, *issue)
}

// approvalUnread applies the end of an approval seed that could not read Dispatch by its deadline
// (intake.ApprovalUnread) to the tree root it was queued for, at that generation. The root's
// architect is told once, in an approval-unread notice, which tasks of the tree wait for approval,
// which documents a person approves, the deadline and why the read failed. Nothing starts: the
// tasks keep waiting, and the next event of a root document or the next implementation start
// queues a new read. A tree with no task waiting is told nothing.
func (e *Engine) approvalUnread(ctx context.Context, tx pgx.Tx, fact intake.ApprovalUnread) (intake.Result, error) {
	root, err := e.recordedRoot(ctx, tx, fact.Root)
	if err != nil || root == nil || root.Generation != fact.Generation {
		return intake.Result{}, err
	}
	waiters, err := e.approvalWaiters(ctx, tx, root.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	if len(waiters) == 0 {
		e.logOnCommit(ctx, "workflow: the approval seed could not read Dispatch, and no task of the tree waits for approval", "issue", root.Key,
			"deadline", fact.Deadline, "reason", fact.Reason)
		return intake.Result{}, nil
	}
	cached, err := e.store.ApprovalsOf(ctx, tx, root.Key)
	if err != nil {
		return intake.Result{}, err
	}
	e.warnOnCommit(ctx, "workflow: the approval seed could not read Dispatch by its deadline; the root's architect is told", "issue", root.Key,
		"waiting", len(waiters), "deadline", fact.Deadline, "reason", fact.Reason)
	return intake.Result{}, e.notice(ctx, tx, root.Key, record.Notice{Kind: "approval-unread", Role: claim.RoleArchitect,
		Reason: approvalUnreadWords(root.Key, waiters, record.RequiredSteps(e.cfg.Steps, cached), cached, fact.Deadline, fact.Reason)})
}

// approvalUnreadWords is the reason of an approval-unread notice of root: the tasks that wait for
// approval, the documents a person approves (steps, with each document's id where the record's
// cache holds it), the deadline the read missed and Dispatch's error, quoted.
func approvalUnreadWords(root string, waiters []approvalWaiter, steps []record.DesignStep, cached map[record.DesignStep]record.DesignApproval,
	deadline time.Time, reason string) string {
	tasks := make([]string, len(waiters))
	for i, waiter := range waiters {
		tasks[i] = fmt.Sprintf("task %s of %s", waiter.task, waiter.issue)
	}
	documents := make([]string, len(steps))
	for i, step := range steps {
		documents[i] = fmt.Sprintf("the %s step (%s)", step, stepRef(root, step))
		if row, held := cached[step]; held && row.ArtifactID != "" {
			documents[i] = fmt.Sprintf("the %s step (%s, document %s)", step, stepRef(root, step), row.ArtifactID)
		}
	}
	return fmt.Sprintf("The daemon could not read from Dispatch by %s whether a person has approved the design of %s: %q. "+
		"These wait for that approval before their implementation step starts: %s. A person approves %s. "+
		"They keep waiting; the next review or version of a document of %s, or the next implementation start, reads Dispatch again.",
		deadline.UTC().Format(time.RFC3339), root, reason, strings.Join(tasks, ", "), listed(documents, "and"), root)
}
