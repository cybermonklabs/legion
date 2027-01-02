package issuekit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (w *issueWrite) writeRows(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, actor := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.call.Writer.Actor
	ledger, before := w.opened.Ledger, w.found.before
	err := w.owners.feed.LockProjects(ctx, tx)
	if err != nil {
		return nil, err
	}
	w.rows.p0Role, err = RecheckPatchP0(ctx, tx, core.LockProjectP0ControllerMatch, w.found.p0Decision, before.Project, key, actor.ID, read.P0(), w.owners.move)
	if err != nil {
		return nil, err
	}
	if w.changing.statusAuthority, err = RecheckStatusController(ctx, tx, lockProjectStatusControllerMatch, call.Writer, before,
		w.decided.reopen, w.changing.statusAuthority, w.decided.labelController); err != nil {
		return nil, err
	}
	if err := boardrank.WriteRun(ctx, tx, w.columns.rankPlaced.Rewritten); err != nil {
		return nil, err
	}
	if read.RepoProvided && !w.decided.closing && before.ClosedAt == nil {
		corrected, err := refs.IssueRepositoryAfter(ctx, tx, key, true, read.Repo, read.ParentNamed, w.decided.afterParent)
		if err != nil {
			return nil, err
		}
		if corrected != nil && (before.ResolvedRepo == nil || !strings.EqualFold(*before.ResolvedRepo, *corrected)) {
			if err := workflowstore.RestartTasksForRepository(ctx, tx, key, *corrected); err != nil {
				return nil, err
			}
		}
	}
	if before.Status == "todo" && input.Status != nil && *input.Status == "todo" &&
		before.ClosedAt == nil && !w.decided.parentChanged && before.Parent == nil && core.CarriesLegion(before.Labels) &&
		call.Writer.Credential.IsPerson() && actor.Kind == "user" && actor.ID != "" {
		lifecycle, err := workflowstore.ReadTaskLifecycle(ctx, tx, key, false, func(string) bool { return true })
		if err != nil {
			return nil, err
		}
		if lifecycle.Holding != nil {
			w.change.resumeHeld = true
			w.changing.changed = true
		}
	}
	if w.changing.changed {
		w.changing.sets = append(w.changing.sets, "updated_at = "+issueUpdatedNow)
		if _, err := tx.Exec(ctx, `update issues set `+strings.Join(w.changing.sets, ", ")+` where key = $1`, w.columns.args...); err != nil {
			return nil, err
		}
	}
	if w.decided.closing || w.decided.reopening {
		ledger.IssueOpenChanged(key)
	}
	if err := writeReopenedAbove(ctx, tx, w.prepared.above); err != nil {
		return nil, err
	}
	ledger.IssueOpenChanged(w.prepared.above.keys()...)
	if w.decided.previousClaim != nil {
		if err := clearIssueClaim(ctx, tx, key); err != nil {
			return nil, err
		}
	}
	if read.ComponentsProvided {
		if err := writeIssueComponents(ctx, tx, key, before.Project, *read.Components); err != nil {
			return nil, err
		}
	}
	if read.Waits.Provided {
		if err := writeBlockedBy(ctx, tx, w.locks.trees, key, before.Project, call.Writer.CallerProject, read.Targets, read.Targets.Targets, w.decided.blockersMoved.Removed); err != nil {
			return nil, err
		}
	}
	if w.decided.needsChange != nil {
		if err := writeBlockedBy(ctx, tx, w.locks.trees, key, before.Project, call.Writer.CallerProject, read.Targets, w.decided.needsChange.Added, w.decided.needsChange.Removed); err != nil {
			return nil, err
		}
	}
	if w.changing.statusAuthority.ManagingResume {
		if err := RequireRunnableChild(ctx, tx, key); err != nil {
			return nil, err
		}
	}
	if read.AdvancesProvided {
		if err := writeIssueAdvances(ctx, tx, key, w.decided.heldAdvances, read.Advances, actor, w.server.Clock().Now().UTC()); err != nil {
			return nil, err
		}
	}
	if read.ParentProvided && read.Parent != nil {
		if err := assertParentLeavesNoDependencyCycle(ctx, tx, w.locks.trees, key, *read.Parent); err != nil {
			return nil, err
		}
	}

	if input.ExternalLinks != nil {
		if err := writeExternalLinks(ctx, tx, key, *input.ExternalLinks); err != nil {
			return nil, err
		}
		w.changing.changed = true
	}
	if w.decided.recheckCloseBasis {
		after, err := w.server.readCloseCheckInputs(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		if after.Artifact != "" && !call.CloseRead.Inputs.Basis.Equal(after.Basis) {
			return nil, closeBasisChanged(key)
		}
		if after.Artifact != "" && !call.CloseRead.Inputs.EqualBesideApproval(after) {
			return nil, core.ErrStaleCloseChecks
		}
	}
	if call.Gates != nil {
		publication := DesignGatePublication{By: actor}
		if call.GatesOpen != nil {
			publication.TellsOpen, publication.Open, publication.OpenPresent = true, call.GatesOpen.Open, true
		}
		_, _, moved, err := WriteDesignGates(ctx, tx, key, call.Gates, publication)
		if err != nil {
			return nil, err
		}
		for _, change := range DesignGateTaskChanges(key, moved) {
			event, err := w.server.QueueEvent(ledger, change)
			if err != nil {
				return nil, err
			}
			w.rows.gateEvents = append(w.rows.gateEvents, event)
		}
	}
	return nil, nil
}

func (w *issueWrite) answerUnchanged(ctx context.Context) (*IssueWriteResult, error) {
	call, key, ledger, before := w.call, w.call.Key, w.opened.Ledger, w.found.before
	if !w.changing.changed {
		if call.OutageEnd != nil {
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				return call.OutageEnd.Queue(ctx, b)
			}); err != nil {
				return nil, err
			}
		}
		current := before
		if w.scope.commits() {
			if err := ledger.CommitReading(ctx, w.server.GoingIssueCommit(ctx, "field", before, key, http.StatusOK)); err != nil {
				return nil, err
			}
			if len(w.rows.gateEvents) > 0 {
				current.LastSeq = appendedIssueLastSeq(key, w.rows.gateEvents)
				w.server.PublishAt(ctx, ledger.CommittedAt(), core.AppendedEvents(w.rows.gateEvents...)...)
			}
		}
		return &IssueWriteResult{Issue: current, Advice: w.prepared.advice, PreviousLastSeq: before.LastSeq, Appended: w.rows.gateEvents, NeedsChange: w.decided.needsChange}, nil
	}
	return nil, nil
}

func (w *issueWrite) lockEventOwners(ctx context.Context) (*IssueWriteResult, error) {
	read, key, tx, actor, before := w.read, w.call.Key, w.opened.Tx, w.call.Writer.Actor, w.found.before
	var err error
	owners := []model.Event{core.IssueOwner(key).Event(actor)}
	ownerKeys := map[string]bool{key: true}
	addOwner := func(parentKey *string) {
		if parentKey == nil || ownerKeys[*parentKey] {
			return
		}
		ownerKeys[*parentKey] = true
		owners = append(owners, core.IssueOwner(*parentKey).Event(actor))
	}
	if w.decided.statusChanged {
		addOwner(w.decided.afterParent)
	}
	if w.decided.parentChanged {
		addOwner(before.Parent)
		addOwner(w.decided.afterParent)
	}
	for _, below := range w.owners.inheriting {
		addOwner(&below.Key)
	}
	for _, owner := range w.prepared.above.owners() {
		addOwner(owner)
	}
	var blockers []string
	if w.decided.statusChanged && (before.Status == "done") != (read.Status == "done") {
		blockers = append(blockers, before.Key)
	}
	for _, move := range w.prepared.above.moves {
		if move.before.Status == "done" {
			blockers = append(blockers, move.before.Key)
		}
	}
	w.eligibility, err = w.scope.eligibilityNotices(ctx, tx, blockers, actor)
	if err != nil {
		return nil, err
	}
	for _, notice := range w.eligibility {
		if !slices.Contains(w.owners.named, *notice.IssueKey) {
			return nil, core.Errorf(apicode.ParentContended,
				"the issues that wait for %s changed while this request took its locks. Read the issue and retry.", key)
		}
		addOwner(notice.IssueKey)
	}
	if len(owners) > 1 {
		if err := w.scope.lockEventOwners(ctx, tx, owners); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (w *issueWrite) queueChange(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, actor := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.call.Writer.Actor
	ledger, documentCtx, before := w.opened.Ledger, w.opened.DocumentCtx, w.found.before
	var err error
	w.changing.appended = append([]*model.Event{}, w.prepared.restoredEvents...)
	if w.decided.closing {
		if w.changing.appended, err = w.prepared.closingAsks.Write(documentCtx, ledger); err != nil {
			return nil, err
		}
	}
	w.changing.appended = append(w.changing.appended, w.rows.gateEvents...)
	reopened := w.prepared.above.keys()
	if w.decided.reopening {
		reopened = append([]string{key}, reopened...)
	}
	for _, issue := range reopened {
		released, err := w.server.settleReopenedTaskCI(ctx, tx, issue, call.Writer.CallerProject, actor)
		if err != nil {
			return nil, err
		}
		for i := range released {
			w.changing.appended = append(w.changing.appended, &released[i])
		}
	}
	w.change.after, err = w.server.LoadIssue(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	kind := model.IssueUpdated
	if w.decided.statusChanged && w.change.after.Status == "done" {
		kind = model.IssueClosed
	}
	changedFields := IssueChangedFields(before, w.change.after)
	if w.change.resumeHeld {
		changedFields = append(changedFields, "status")
	}
	w.change.payload, err = buildIssueWriteEventPayload(ctx, tx, before, w.change.after, changedFields)
	if err != nil {
		return nil, err
	}
	w.change.payload.P0Role = w.rows.p0Role
	switch {
	case w.changing.statusAuthority.marked:
		w.change.payload.StatusRights = new(true)
	case input.Status == nil || w.changing.statusAuthority.repeatParkNoop:
		markParkUnchanged(&w.change.payload)
	}
	w.change.payload.StatusRole = w.changing.statusAuthority.parkRole
	if w.change.payload.StatusRole == "" && w.changing.statusAuthority.managingAdmission && w.decided.statusChanged {
		w.change.payload.StatusRole = managingArchitectStatusRole
	}
	if w.changing.statusAuthority.controller && w.decided.statusChanged || w.decided.labelController {
		w.change.payload.StatusRole = controllerStatusRole
	}
	w.change.payload.WriteID = call.WriteID
	w.change.payload.AcceptancePreviousStatus = call.AcceptancePreviousStatus(before, w.change.after, w.decided.closing)
	w.change.payload.ClosedByPerson = w.decided.closing && call.Writer.Credential.IsPerson()
	if kind == model.IssueClosed {
		if read.Fold != nil {
			if err := workflowstore.RevokeFoldedTaskAttempts(ctx, tx, key); err != nil {
				return nil, err
			}
			w.change.payload.Close = read.Fold.Mark(actor)
		} else {
			w.change.payload.Close = call.Close.Mark(actor)
		}
	}
	cancelled := w.change.payload.Close != nil && w.change.payload.Close.Disposition == model.IssueCloseCancelled
	cause, stops := stopCauseOf(before, w.change.after, cancelled)
	w.change.stopCause = cause
	if w.decided.statusChanged || w.change.payload.LegionLabelChange == "removed" {
		w.change.payload.TaskStops = &stops
	}
	if (w.decided.statusChanged || w.change.resumeHeld) && w.change.after.Status == "todo" {
		auth := w.changing.statusAuthority
		person := call.Writer.Credential.IsPerson() && actor.Kind == "user" && actor.ID != ""
		w.change.payload.TaskResumes = new(!stops && (person || auth.managedTodo && (auth.controller || auth.managingAdmission)))
	}
	if w.decided.statusChanged {
		w.scope.explain(&w.change.payload)
	}
	var movedAssignees []string
	if slices.Contains(changedFields, "assignee") {
		reached := func(side *string) string {
			if side == nil {
				return w.decided.projectDefault
			}
			return *side
		}
		movedAssignees = []string{reached(before.Assignee), reached(w.change.after.Assignee)}
	}
	var logins *events.Logins
	if w.decided.statusChanged || movedAssignees != nil {
		if w.decided.statusChanged && slices.Contains(changedFields, "closed_at") {
			logins = events.IssueLoginsOf(askrows.RowOpenAsksUnchecked, key, events.MovedLogins(nil, movedAssignees...)...)
		} else {
			w.change.payload.ThreadLogins = events.MovedLogins(nil, movedAssignees...)
		}
	}
	var issueNode graphstore.Uncaused
	if len(changedFields) > 0 {
		issueNode, err = graphstore.PlanChangedForRun(ctx, time.Now().UTC(), actor, func() (graphstore.Node, error) {
			var creator model.Actor
			if before.CreatedBy != nil {
				creator = *before.CreatedBy
			}
			return graphstore.IssueNode(key, before.Project, creator, before.CreatedAt), nil
		})
		if err != nil {
			return nil, err
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, issueNode)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if w.decided.parentChanged {
		if err := w.server.Deps.SpecForm.LockSpecTermsOfMove(ctx, tx, before.Parent, w.change.after.Parent); err != nil {
			return nil, err
		}
	}
	if w.decided.closing {
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			b.Queue("", `
			update issues set closed_at = clock_timestamp() where key = $1 and closed_at is not null returning closed_at
		`, key).QueryRow(func(row pgx.Row) error { return row.Scan(&w.change.after.ClosedAt) })
			return nil
		}); err != nil {
			return nil, err
		}
	}
	event, err := w.server.queueIssueChangeEvent(ledger, kind, actor, w.change.payload, logins)
	if err != nil {
		return nil, err
	}
	if call.WriteID != "" {
		if err := queueWriteID(ledger, call.WriteID, key); err != nil {
			return nil, err
		}
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, issueNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return nil, err
	}
	w.changing.appended = append(w.changing.appended, event)
	if kind == model.IssueClosed && w.change.payload.Reason != nil {
		supplement := w.change.payload
		supplement.Changed = []string{}
		supplement.WriteID = ""
		supplement.Close = nil
		supplement.TaskStops = nil
		supplement.TaskResumes = nil
		supplement.FinalClosedAt = true
		updated, err := w.server.queueIssueChangeEvent(ledger, model.IssueUpdated, actor, supplement, nil)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, updated)
	}
	return nil, nil
}

func (w *issueWrite) queueStop(ctx context.Context) (*IssueWriteResult, error) {
	key, tx, actor, ledger := w.call.Key, w.opened.Tx, w.call.Writer.Actor, w.opened.Ledger
	// R36's fan-out. The transaction this runs in opens at `pool.BeginTx` and commits at
	// `ledger.CommitReading`; every statement between them, this one included, commits or rolls
	// back together, so no daemon is told of a stop that did not happen. It sits **after** the
	// stopping event is queued (queueChange) because the notification's `by_seq` is that
	// event's own sequence, read from the stopped issue's row when the notification inserts.
	//
	// It re-derives no authority. `stopCauseOf` reads the issue's state before and after this
	// write, and the close disposition this same write records on its `issue.closed` event, and
	// nothing else. By the time it runs, a status move has passed `statusAuthority`, a label
	// removal has passed `checkLegionLabelRemoval`, and a close has passed its own authorization:
	// `judgeVerifiedClose` for a reasoned close, `authorizeChildFold` for a fold. So a write that
	// was refused never reaches here, and a write that was permitted is not judged a second time.
	//
	// Cancellation is read from the recorded disposition rather than from `call.close.cancelled`
	// because two writers cancel a close here and only one of them sets that flag: a fold carries
	// its cancellation in `fold.mark`, with `call.close` nil. Reading the flag would stop the
	// descendants of a reasoned cancellation and leave a folded child's running.
	//
	// A stop runs only as planned before the locks (mayStop): with its tree held exclusive and its
	// recipients locked in the one sorted set of owners, with the stopped issue. A stop the plan
	// missed, a label removal from an issue that gained legion after the plan read it, holds neither,
	// so it is refused with 409 PARENT_CONTENDED and the retry plans it. The recipients are read
	// again under the locks. Every Dispatch writer that moves an issue into or out of the set, or
	// opens or closes one, takes the tree lock this stop holds, so the two reads agree; a
	// writer that skipped it would change the set here, and the stop is then refused the same way
	// rather than lock the new recipient late, out of the owner order a concurrent writer takes.
	if cause := w.change.stopCause; cause != "" {
		if !w.locks.mayStop {
			return nil, core.Errorf(apicode.ParentContended,
				"%s changed while this request read it, so its stop was not locked. Read the issue and retry.", key)
		}
		recipients, err := StopFanoutRecipients(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		if err := w.scope.refuseUnlockedStop(key, recipients); err != nil {
			return nil, err
		}
		stopEvents, err := w.server.queueDescendantStops(ledger, actor, key, cause, recipients)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, stopEvents...)
	}
	return nil, nil
}

func (w *issueWrite) queueFollowing(ctx context.Context) (*IssueWriteResult, error) {
	key, tx, actor, ledger, before := w.call.Key, w.opened.Tx, w.call.Writer.Actor, w.opened.Ledger, w.found.before
	if w.decided.previousClaim != nil {
		released, err := w.server.QueueEvent(ledger, ClaimEvent(model.IssueReleased, key, actor, w.change.after, w.decided.previousClaim, "closed", w.change.payload.Ancestors))
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, released)
	}
	if w.decided.statusChanged && w.change.after.Parent != nil {
		childEvent, err := w.server.queueChildStatusEvent(ledger, actor, before.Status, w.change.after)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, childEvent)
	}
	moved, aboveEvents, comments, err := w.server.queueReopenAboveEvents(ctx, tx, ledger, w.prepared.above, w.scope)
	if err != nil {
		return nil, err
	}
	w.above = issueWriteAbove{moved: moved, comments: comments}
	w.changing.appended = append(w.changing.appended, aboveEvents...)
	if w.decided.reopening {
		now := w.server.CheckInClock().Now()
		for _, opened := range append([]string{key}, w.prepared.above.keys()...) {
			restarted, err := checkins.RestartOnReopen(ctx, tx, opened, now)
			if err != nil {
				return nil, err
			}
			by := actor
			if opened != key {
				by = core.ParentStatusRuleActor
			}
			for _, change := range restarted {
				event, err := w.server.QueueEvent(ledger, model.CheckInChangedEvent.New(core.IssueOwner(opened).Event(by), by, change))
				if err != nil {
					return nil, err
				}
				w.changing.appended = append(w.changing.appended, event)
			}
		}
	}
	for _, notice := range w.eligibility {
		event, err := w.server.QueueEvent(ledger, notice)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, event)
	}
	if err := w.server.QueueRankOrderChanges(ctx, tx, ledger, actor, w.prepared.rankOrders, &w.changing.appended); err != nil {
		return nil, err
	}
	if w.decided.parentChanged {
		if before.Parent != nil {
			removedEvent, err := w.server.QueueEvent(ledger, model.ChildRemoved.New(
				core.IssueOwner(*before.Parent).Event(actor), actor, model.ChildEventPayload{ChildKey: w.change.after.Key},
			))
			if err != nil {
				return nil, err
			}
			w.changing.appended = append(w.changing.appended, removedEvent)
		}
		if w.change.after.Parent != nil {
			addedEvent, err := w.server.QueueEvent(ledger, model.ChildAdded.New(
				core.IssueOwner(*w.change.after.Parent).Event(actor), actor, model.ChildEventPayload{ChildKey: w.change.after.Key},
			))
			if err != nil {
				return nil, err
			}
			w.changing.appended = append(w.changing.appended, addedEvent)
		}
	}
	if len(w.owners.inheriting) > 0 {
		inherited, err := w.server.queueInheritedPriorityEvents(ctx, tx, ledger, actor, key, w.change.payload.Ancestors, w.owners.inheriting, w.owners.move.changed)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, inherited...)
	}
	if w.changing.appended, err = w.server.appendRankRunEvents(ctx, tx, ledger, actor, key, w.columns.rankPlaced.Rewritten, w.changing.appended); err != nil {
		return nil, err
	}
	if w.prepared.comment != nil {
		commented, stored, err := conversationkit.Of(w.server.Server).QueuePreparedIssueComment(ctx, tx, ledger, w.prepared.comment)
		if err != nil {
			return nil, err
		}
		w.changing.appended = append(w.changing.appended, commented)
		w.changing.commentBody = stored
	}
	return nil, nil
}

func (w *issueWrite) queueReadBacks(ctx context.Context) (*IssueWriteResult, error) {
	call, input, key, ledger, before, step := w.call, w.call.Fields, w.call.Key, w.opened.Ledger, w.found.before, w.call.Step
	if step != nil {
		switch {
		case step.Claim != nil:
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				answered := w.change.after
				answered.LastSeq = appendedIssueLastSeq(key, w.changing.appended)
				entries := []core.StatusChangeEntry{AnsweredStatusChangeEntry(answered, before.LastSeq)}
				entries = w.above.moved.AppendEntries(ctx, entries, call.Writer.CallerProject, func(key string) int {
					return appendedIssueLastSeq(key, w.changing.appended)
				})
				return step.Point.QueueStep(b, step, entries, w.found.moved, w.found.namedLastSeq, w.found.holdsNamed, &w.readBack.namedEvents)
			}); err != nil {
				return nil, err
			}
		case w.found.holdsNamed:
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				b.Queue("read back the events of the named issue", `
				select coalesce(array_agg(id order by id), '{}') from events where issue_key = $1 and seq > $2
			`, step.Named, w.found.namedLastSeq).QueryRow(func(row pgx.Row) error { return row.Scan(&w.readBack.namedEvents) })
				return nil
			}); err != nil {
				return nil, err
			}
		}
	}
	if input.ExternalLinks != nil {
		w.readBack.changedLinks = changedLinkURLs(before.ExternalLinks, w.change.after.ExternalLinks)
		if len(w.readBack.changedLinks) > 0 {
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				w.server.Deps.Attributor.QueueLinkedReads(b, w.readBack.changedLinks)
				return nil
			}); err != nil {
				return nil, err
			}
		}
	}
	if call.OutageEnd != nil {
		if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
			return call.OutageEnd.Queue(ctx, b)
		}); err != nil {
			return nil, err
		}
	}
	if !w.scope.commits() {
		displays := w.above.comments
		if call.Comment != nil {
			displays[key] = w.changing.commentBody
		}
		return &IssueWriteResult{
			Issue: w.change.after, Advice: w.prepared.advice, PreviousLastSeq: before.LastSeq, Wrote: true, Appended: w.changing.appended,
			NamedEvents: w.readBack.namedEvents, Moved: w.found.moved, NeedsChange: w.decided.needsChange,
			ReopenedAbove: w.above.moved, Displays: displays,
		}, nil
	}
	if call.Close != nil {
		if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
			call.Close.QueueClosed(b, key)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (w *issueWrite) commitAndPublish(ctx context.Context) (*IssueWriteResult, error) {
	call, input, key, ledger, before := w.call, w.call.Fields, w.call.Key, w.opened.Ledger, w.found.before
	goingCommit := w.server.GoingIssueCommit(ctx, "field", before, key, http.StatusOK)
	var admissionReply json.RawMessage
	if _, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim); keyed && input.CheckAdmission && w.decided.statusChanged {
		priorCommit := goingCommit
		goingCommit = func(ctx context.Context, tx pgx.Tx) error {
			if priorCommit != nil {
				if err := priorCommit(ctx, tx); err != nil {
					return err
				}
			}
			issue := w.change.after
			issue.LastSeq = appendedIssueLastSeq(key, w.changing.appended)
			ProjectWrittenIssue(ctx, tx, &issue)
			reply, err := json.Marshal(displaymodel.WithAdvice(core.IssuePatchAnswer{Issue: issue, NeedsChange: w.decided.needsChange, AdmissionChecked: true}, w.prepared.advice))
			if err != nil {
				return fmt.Errorf("encode the checked admission reply: %w", err)
			}
			admissionReply = reply
			point := core.IssueAdmissionRecovery{Reply: string(reply), Issue: issue.Key, Project: issue.Project, Revision: issue.LastSeq}
			for _, event := range w.changing.appended {
				if event.ID != 0 && !slices.Contains(point.EventIDs, event.ID) {
					point.EventIDs = append(point.EventIDs, event.ID)
				}
			}
			return call.Admission.Bind(ctx, tx, point)
		}
	}
	if err := ledger.CommitReading(ctx, goingCommit); err != nil {
		return nil, writeIDTaken(err, call.WriteID)
	}
	written := w.change.after
	written.LastSeq = appendedIssueLastSeq(key, w.changing.appended)
	for index, moved := range w.above.moved {
		w.above.moved[index].issue.LastSeq = appendedIssueLastSeq(moved.issue.Key, w.changing.appended)
	}
	w.server.PublishAt(ctx, ledger.CommittedAt(), core.AppendedEvents(w.changing.appended...)...)
	if input.ExternalLinks != nil {
		w.server.leaveRelinkedHeadsUnread(call.Outliving, w.readBack.changedLinks)
	}
	if call.Comment != nil {
		conversationkit.Of(w.server.Server).StoreBodyDisplayTrees(ctx, key, w.changing.commentBody)
	}
	for _, moved := range w.prepared.above.keys() {
		conversationkit.Of(w.server.Server).StoreBodyDisplayTrees(ctx, moved, w.above.comments[moved])
	}
	return &IssueWriteResult{
		Issue: written, Advice: w.prepared.advice, PreviousLastSeq: before.LastSeq, Wrote: true, Appended: w.changing.appended,
		NamedEvents: w.readBack.namedEvents, Moved: w.found.moved, NeedsChange: w.decided.needsChange,
		ReopenedAbove: w.above.moved, AdmissionReply: admissionReply,
	}, nil
}

func writeReopenedAbove(ctx context.Context, tx pgx.Tx, above reopenAbove) error {
	if len(above.moves) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		update issues set status = 'in_progress', closed_at = null, updated_at = `+issueUpdatedNow+`
		where key = any($1)
	`, above.keys()); err != nil {
		return fmt.Errorf("reopen the closed issues above %s: %w", above.cause, err)
	}
	return nil
}

func (s *Server) settleReopenedTaskCI(ctx context.Context, tx pgx.Tx, issue string, callerProject core.ProjectTie, actor model.Actor) ([]model.Event, error) {
	if tasks, err := workflowstore.HasTaskSlots(ctx, tx, issue); err != nil || !tasks {
		return nil, err
	}
	return legionkit.Of(s.Server).SettleHeldCI(ctx, tx, issue, callerProject, actor, "")
}

func appendedIssueLastSeq(key string, appended []*model.Event) int {
	last := 0
	for _, event := range appended {
		if event.IssueKey != nil && *event.IssueKey == key && event.Seq > last {
			last = event.Seq
		}
	}
	return last
}

func (s *Server) queueInheritedPriorityEvents(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, written string, ancestors []string,
	inheriting []refs.IssueDescendant, changed []string,
) ([]*model.Event, error) {
	chains := make(map[string][]string, len(inheriting)+1)
	chains[written] = ancestors
	keys := make([]string, 0, len(inheriting))
	for _, below := range inheriting {
		if _, seen := chains[below.Key]; seen {
			continue
		}
		above := chains[below.Parent]
		above = above[:min(len(above), refs.IssueDepthCap-1)]
		chain := make([]string, 0, len(above)+1)
		chains[below.Key] = append(append(chain, below.Parent), above...)
		keys = append(keys, below.Key)
	}
	issues, err := s.loadIssues(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	queued := make([]*model.Event, 0, len(keys))
	for _, key := range keys {
		issue, stored := issues[key]
		if !stored {
			continue
		}
		payload := model.NewIssueEventPayload(issue, model.ReferenceChanges{})
		payload.Changed = changed
		payload.Ancestors = chains[key]
		markParkUnchanged(&payload)
		event, err := s.QueueEvent(ledger, model.IssueUpdated.New(core.IssueOwner(key).Event(actor), actor, payload))
		if err != nil {
			return nil, err
		}
		queued = append(queued, event)
	}
	return queued, nil
}
