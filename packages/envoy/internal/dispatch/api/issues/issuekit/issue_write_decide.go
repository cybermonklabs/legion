package issuekit

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (w *issueWrite) planLocks(ctx context.Context) error {
	call, read, input, key, tx := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx
	mutation := core.GoingMutation(ctx)
	w.locks.restoresRank = mutation != nil && mutation.Rank != nil
	err := w.server.nameIssueWrite(ctx, tx)
	if err == nil {
		err = w.readRankVisibility(ctx, tx)
	}
	if err == nil {
		w.locks.rankPlan, err = PlanBoardMove(ctx, tx, w.call)
	}
	if err != nil {
		return err
	}

	// A write that may stop its issue is planned here, before any lock, because a stop locks more
	// than its own write needs. The plan must hold whenever stopCauseOf can stop the issue in queueStop;
	// a stop it misses is refused 409 PARENT_CONTENDED there. A reasoned close is read by its reason,
	// not by `call.close.cancelled`: judgeVerifiedClose sets that flag only after the locks, and only
	// a close with a reason can be cancelled (issue_close.go). A label list without legion is a stop
	// only when the issue carries legion now; read unlocked, a label a concurrent write adds is the
	// stop the plan misses.
	mayCancel := read.Closes && (read.Fold != nil || call.Close != nil && call.Close.Reason != "")
	// A status write locks the tree of its issue when it can open or close it: a close, or a move
	// out of an issue that is not open now (stopFanoutOpenSQL), read unlocked here as the labels are
	// below; a reopen this read misses is refused once the issue is locked. A blocker is met by its
	// done status (issue_unmet_blockers), so a reopen can unmeet the blocker a checked admission reads,
	// and must not commit between that read and the admission's commit. A move between two open
	// statuses changes no blocker and no stop's open descendants, and locks no tree. The same read gives
	// the status a park moves out of (parkPlansStop).
	prior := ""
	if input.Status != nil && !read.Closes {
		if err := tx.QueryRow(ctx, `select not (`+stopFanoutOpenSQL+`), i.status from issues i where i.key = $1`, key).Scan(&w.locks.mayReopen, &prior); err != nil &&
			!errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	mayPark := input.Status != nil && ParkPlansStop(prior, read.Status)
	mayRemoveLegion := false
	if read.DropsLegion(input) {
		var current []string
		if err := tx.QueryRow(ctx, labelsQuery, key).Scan(&current); err != nil &&
			!errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		mayRemoveLegion = core.CarriesLegion(current)
	}
	w.locks.mayStop = mayCancel || mayPark || mayRemoveLegion
	// A planned stop takes the tree lock that every parent write and every status write that opens
	// or closes an issue of the tree takes, so no issue joins or leaves the stopped issue's open descendants
	// while the stop runs: the recipients that lockOwners reads are the ones it commits with. A park or a
	// label removal need not open or close its issue, so it takes it as a planned stop; without
	// it a reparent under a closed descendant, whose owner the stop does not lock, could land
	// between the stop's last read of its recipients and its commit.
	w.locks.changesGraph = read.WritesGraph(input) || w.locks.mayStop || input.Status != nil && StatusWriteLocksDependencies(prior, !w.locks.mayReopen, read.Status)
	w.locks.ruleStatus = input.Status != nil && w.server.Deps.ParentStatusRule.On()
	readsProject := w.locks.changesGraph || input.CheckAdmission || input.Status != nil || input.Rank != nil || w.locks.restoresRank
	if readsProject {
		if w.locks.project, err = issues.ProjectOf(ctx, tx, key); err != nil {
			return err
		}
		if input.Status != nil || read.ParentProvided {
			if w.locks.provenSessions, err = w.scope.readProvenSessions(ctx, tx, key, w.locks.project); err != nil {
				return err
			}
		}
	}
	// The GitHub link reservations follow the proven-sessions setting, so that no write holds a
	// reservation while it waits on the setting's writer.
	if input.ExternalLinks != nil {
		var lockKeys []string
		for _, link := range *input.ExternalLinks {
			if github, ok := githubLinkForms(link.URL); ok {
				lockKeys = append(lockKeys, github.lockKey)
			}
		}
		if err := lockGitHubIssueLinks(ctx, tx, lockKeys); err != nil {
			return err
		}
	}
	if write, takesTrees := issueTreesOf(key, read, input, w.locks.changesGraph); takesTrees {
		if err := RefuseUnseenDependencies(ctx, tx, call.Writer.CallerProject, read.Targets, read.ParentKey); err != nil {
			return err
		}
		if w.locks.trees, err = w.scope.lockDependencies(ctx, tx, key, write); err != nil {
			return err
		}
	}
	w.locks.checkStatusRights = w.locks.ruleStatus && w.server.Deps.ParentStatusRule.Holds(w.locks.project)
	w.locks.authorityChain = w.locks.checkStatusRights || w.locks.provenSessions || read.Fold != nil
	return nil
}

func (w *issueWrite) lockOwners(ctx context.Context) error {
	call, read, input, key, tx := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx
	var err error
	if err := core.RefuseMissingIssue(ctx, tx, key); err != nil {
		return err
	}
	if read.PriorityProvided || read.ParentProvided {
		if w.owners.move, err = ReadPriorityMove(ctx, tx, key, read.P0()); err != nil {
			return err
		}
		if len(w.owners.move.changed) > 0 {
			if w.owners.inheriting, err = refs.IssueInheritingDescendantRows(ctx, tx, key); err != nil {
				return err
			}
		}
	}

	named := make([]string, 0, 3+len(w.owners.inheriting))
	unseenFold := read.Fold != nil && read.Fold.Unseen
	if read.Fold != nil && !unseenFold {
		named = append(named, read.Fold.Target)
	}
	if read.Parent != nil && !read.ParentAbsent {
		named = append(named, *read.Parent)
		if w.locks.authorityChain {
			var ancestors []string
			if err := tx.QueryRow(ctx, `select `+sameProjectAncestorsTerm("$1", "$2"), *read.Parent, w.locks.project).Scan(&ancestors); err != nil {
				return err
			}
			named = append(named, ancestors...)
		}
	}
	if input.Rank != nil {
		if input.Rank.After != nil {
			named = append(named, *input.Rank.After)
		}
		if input.Rank.Before != nil {
			named = append(named, *input.Rank.Before)
		}
		named = append(named, w.locks.rankPlan.Owners...)
	}
	step := call.Step
	if step != nil && step.Fence != nil {
		named = append(named, step.Named)
	}
	for _, below := range w.owners.inheriting {
		named = append(named, below.Key)
	}
	// VerifyTarget refuses an unseen fold once this issue is locked, so the write locks no issue that only a
	// fold which lands would touch.
	if !unseenFold {
		// A planned stop reads its recipients here, before the first owner lock, so that they join the one
		// sorted set of owners this write locks rather than being locked one at a time after it.
		reached, err := w.scope.reachedOwners(ctx, tx, key, issueWriteReach{stops: w.locks.mayStop, closes: read.Closes, reopens: w.locks.mayReopen})
		if err != nil {
			return err
		}
		named = append(named, reached...)
		if input.CheckAdmission {
			// CheckIssueAdmission reads the blockers at READ COMMITTED. Their owner locks, taken here in
			// the one lock order with the issue's own (store.LockOwners), make a write of a blocker -
			// every status write takes its issue's owner lock - either commit before that read, which
			// then sees it, or wait for this write's commit. The issue's tree, taken in planLocks, holds the
			// blocker set itself, so a write of a blocker needs no lock of that tree.
			blockers, err := legionkit.ReadAdmissionBlockerKeys(ctx, tx, key)
			if err != nil {
				return err
			}
			named = append(named, blockers...)
		}
	}
	w.owners.named = named
	w.owners.chain, err = w.scope.lockOwners(ctx, tx, key, issueOwnerChain{
		parent: input.Status != nil || read.ParentProvided, onReopen: w.locks.ruleStatus && !read.Closes,
		authority: w.locks.authorityChain || call.Close.NeedsManagingParent(),
	}, named)
	if err != nil {
		return err
	}
	if call.OutageEnd != nil {
		if err := store.LockOwner(ctx, tx, store.ProjectOwner(call.OutageEnd.Project)); err != nil {
			return err
		}
	}
	if step != nil && step.Fence != nil {
		if err := step.Fence.RefuseForeignEvents(ctx, tx, step.Named); err != nil {
			return err
		}
	}
	return nil
}

func (w *issueWrite) lockAlone(ctx context.Context) (err error) {
	call, read, input, key, tx, before := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.found.before
	reopens := input.Status != nil && !read.Closes && (before.ClosedAt != nil || before.Status == "done")
	var changesAsks []string
	if read.Closes || reopens {
		changesAsks = append(changesAsks, key)
	}
	if reopens {
		changesAsks = append(changesAsks, w.owners.chain...)
	}
	if err := docs.ClaimIssueDocuments(ctx, tx, changesAsks...); err != nil {
		return err
	}
	gate := input.Status != nil && before.Status != read.Status || reopens || w.movesParent()
	if gate || input.Rank != nil || w.locks.restoresRank || read.PriorityProvided || read.Waits.Provided || read.ChangesBlockers {
		seeds := []deliveryrank.Seed{{Issue: key, Gate: gate, Links: read.Waits.Provided || read.ChangesBlockers}}
		if reopens {
			for _, above := range w.owners.chain {
				seeds = append(seeds, deliveryrank.Seed{Issue: above, Gate: true})
			}
		}
		for _, other := range slices.Concat(before.BlockedBy, read.Targets.Targets, w.locks.rankPlan.Owners) {
			seeds = append(seeds, deliveryrank.Seed{Issue: other})
		}
		for _, below := range w.owners.inheriting {
			seeds = append(seeds, deliveryrank.Seed{Issue: below.Key})
		}
		locked, err := w.server.LockRankProjects(ctx, tx, seeds)
		if err != nil {
			return err
		}
		w.owners.rankProjects = locked.All
	}
	var feed core.ControllerFeed
	if read.Closes {
		feed.Closed = []string{key}
	}
	if read.PriorityProvided || input.Advances != nil || w.movesParent() {
		feed.Changed = []string{key}
	}
	if read.Closes || reopens || call.Comment != nil {
		w.owners.feed = feed
	} else if err := feed.LockProjects(ctx, tx); err != nil {
		return err
	}
	if input.Rank != nil {
		return boardrank.Lock(ctx, tx, w.locks.rankPlan.RankProjects...)
	}
	if w.locks.restoresRank {
		return boardrank.Lock(ctx, tx, w.locks.project)
	}
	return nil
}

func (w *issueWrite) movesParent() bool {
	return w.read.ParentProvided && !core.StringPointersEqual(w.found.before.Parent, w.read.Parent)
}

func (w *issueWrite) endOutage(ctx context.Context) (*IssueWriteResult, error) {
	if w.call.OutageEnd == nil {
		return nil, nil
	}
	replayed, err := w.call.OutageEnd.Prepare(ctx, w.opened.Tx, w.call.Key)
	if err != nil || !replayed {
		return nil, err
	}
	if w.call.Last != nil {
		if err := w.call.Last(w.opened.Tx, core.WriteAnswer{Status: http.StatusOK}); err != nil {
			return nil, err
		}
	}
	return &IssueWriteResult{}, w.opened.Tx.Commit(ctx)
}

func (w *issueWrite) readLocked(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, step, before := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.call.Step, w.found.before
	var err error
	if err := core.GoingMutation(ctx).CheckIssue(before); err != nil {
		return nil, err
	}
	if w.locks.trees != nil {
		if err := w.locks.trees.Hold(ctx, []string{key}); err != nil {
			return nil, err
		}
	}
	w.server.Hooks.AfterIssueLoadForAPI(ctx, key)
	if read.ParentNamed && read.Parent == nil && before.Parent != nil && read.ParentProvided != core.ParentSeen(ctx, before.Parent) {
		return nil, core.Errorf(apicode.ParentContended,
			"%s changed while this request waited to lock it, so nothing was applied: read the issue and retry", key)
	}
	if read.Fold != nil && before.Status == "done" {
		if err := read.Fold.VerifyRetry(ctx, tx, key, call.Writer); err != nil {
			return nil, err
		}
		return &IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
	}
	if call.Close != nil {
		answered, err := w.server.judgeVerifiedClose(ctx, tx, before, call.Close, w.opened.verified, call.Writer)
		if err != nil {
			return nil, err
		}
		if answered {
			return &IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
		}
	}
	w.found.p0Decision, err = DecidePatchP0(ctx, tx, call.Writer, before.Project, key, read.P0(), before.Priority, w.owners.move)
	if err != nil {
		return nil, err
	}
	if err := IssueSequenceRefusal(input.ExpectedSeq, before, call.Step != nil); err != nil {
		return nil, err
	}
	if err := legionkit.CheckIssueAdmission(ctx, tx, call, before); err != nil {
		return nil, err
	}
	if step != nil && step.Leaves != nil {
		leaves, err := step.Leaves(ctx, tx, before)
		if err != nil {
			return nil, err
		}
		if leaves {
			return &IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
		}
	}
	if step != nil {
		switch {
		case step.Fence == nil && step.Claim == nil:
		case step.Named == key:
			w.found.namedLastSeq, w.found.holdsNamed = before.LastSeq, true
		case step.Fence != nil || (before.Parent != nil && *before.Parent == step.Named):
			if err := tx.QueryRow(ctx, `select last_seq from issues where key = $1`, step.Named).Scan(&w.found.namedLastSeq); err != nil {
				return nil, err
			}
			w.found.holdsNamed = true
		}
	}
	if call.Comment != nil {
		w.changing.commentBody = call.Comment.Words(before)
	}
	if step != nil && step.Moved != nil {
		change := step.Moved(before)
		w.found.moved = &change
	}
	if read.ParentProvided && read.Parent != nil {
		if read.ParentAbsent {
			return nil, parentNotFound(*read.Parent)
		}
		if err := ValidateIssueParent(ctx, tx, key, call.Writer.CallerProject, *read.Parent); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (w *issueWrite) decide(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, before := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.found.before
	w.decided.closing = read.Closes && before.ClosedAt == nil
	w.decided.reopening = input.Status != nil && !read.Closes && before.ClosedAt != nil
	// A status write that opens its issue holds its tree exclusive (mayReopen). One that read its
	// issue open before the locks, and finds it closed under them, does not, so it is refused with
	// 409 PARENT_CONTENDED and the retry plans the reopen.
	if input.Status != nil && !w.locks.changesGraph && (before.ClosedAt != nil || before.Status == "done") {
		return nil, core.Errorf(apicode.ParentContended,
			"%s closed while this request read it, so its reopen was not locked. Read the issue and retry.", key)
	}
	fields, err := ClosedIssueWriteRefusal(call, read, before)
	if err != nil {
		return nil, err
	}
	if err := refuseUnreachedRoute(ctx, tx, before, input.Route); err != nil {
		return nil, err
	}
	if w.decided.reopening {
		w.decided.reopen, err = w.server.Deps.ParentStatusRule.DecidePatchReopen(ctx, tx, call, before, w.owners.chain, fields)
		if err != nil {
			return nil, err
		}
		if w.decided.reopen == core.ReopenUndoKept {
			return &IssueWriteResult{Issue: before, PreviousLastSeq: before.LastSeq}, nil
		}
	}
	if w.decided.closing && call.Close == nil && read.OrdinaryClose() {
		w.decided.recheckCloseBasis, err = w.server.ConfirmCloseCheckRead(ctx, tx, key, call.CloseRead)
		if err != nil {
			return nil, err
		}
	}
	w.decided.blockersMoved, err = BlockerChangeOf(ctx, tx, call.Writer.CallerProject, before, read)
	if err != nil {
		return nil, err
	}
	if read.ChangesBlockers {
		w.decided.needsChange = &w.decided.blockersMoved
	}
	w.decided.labels, w.decided.labelsAfter, w.decided.labelsMerged, err = PatchLabelsOf(call, read, before)
	if err != nil {
		return nil, err
	}
	w.decided.afterParent = before.Parent
	if read.ParentProvided {
		w.decided.afterParent = read.Parent
	}
	w.decided.statusChanged = input.Status != nil && before.Status != read.Status
	w.decided.parentChanged = read.ParentProvided && !core.StringPointersEqual(before.Parent, w.decided.afterParent)
	plan := IssueWritePlanOfPatch(call, read, before)
	w.changing.statusAuthority, w.decided.labelController, err = w.server.PatchStatusRights(
		ctx, tx, call, before, plan, w.locks.provenSessions, w.decided.labels, w.decided.labelsAfter, w.decided.reopen, read,
	)
	if err != nil {
		return nil, err
	}
	if err := w.scope.judgeParentStatus(ctx, tx, plan, call.Writer.CallerProject); err != nil {
		return nil, err
	}
	if input.RefuseOpenForeignChildren {
		if err := RefuseOpenForeignChildren(ctx, tx, key, before.Project, call.Writer.CallerProject, read.Status); err != nil {
			return nil, err
		}
	}
	if read.AdvancesProvided {
		w.decided.heldAdvances = OwnAdvances(before.Advances)
		if err := RefuseAdvancesRevision(w.decided.heldAdvances, before.AdvancesRevision, input.AdvancesRevision, read.Advances); err != nil {
			return nil, err
		}
	}
	if read.AssigneeProvided && (before.Assignee == nil) != (read.Assignee == nil) {
		if err := tx.QueryRow(ctx, `select default_assignee from projects where key = $1`, before.Project).Scan(&w.decided.projectDefault); err != nil {
			return nil, err
		}
	}
	if w.decided.closing {
		w.decided.previousClaim = before.Claim
	}
	return nil, nil
}

func refuseUnreachedRoute(ctx context.Context, q core.Queryer, before model.Issue, sent *string) error {
	viewer, limited := core.RestrictedPersonViewer(ctx)
	if !limited || sent == nil || *sent == "" || before.Route != nil && *before.Route == *sent {
		return nil
	}
	route, err := model.ParseRoute(*sent)
	if err != nil {
		return err
	}
	if route.Kind == "role" {
		if !access.WriterReachesRole(viewer, route.ID) {
			return core.Errorf(apicode.RouteInvalid, "what you write on this issue doesn't reach %s, so it can't be the issue's route: "+
				"its name gives no project that you see", *sent)
		}
		return nil
	}
	reaches, err := access.WriterReachesSession(ctx, q, viewer, route.ID, before.Project)
	if err == nil && !reaches {
		err = core.Errorf(apicode.RouteInvalid, "what you write on this issue doesn't reach %s, so it can't be the issue's route: "+
			"Dispatch knows no login of it that names this project", *sent)
	}
	return err
}

func (w *issueWrite) prepareColumns(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, before := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.found.before
	var err error
	w.columns.args = []any{key}
	set := func(column string, value any) {
		w.columns.args = append(w.columns.args, value)
		w.changing.sets = append(w.changing.sets, column+" = $"+strconv.Itoa(len(w.columns.args)))
	}
	if input.Title != nil {
		set("title", *input.Title)
	}
	writeStatus := input.Status != nil && (!w.changing.statusAuthority.repeatParkNoop || call.WriteID != "")
	if (w.locks.checkStatusRights || w.locks.provenSessions) && read.Status == "todo" && !w.decided.statusChanged && before.Parent != nil && call.WriteID == "" {
		managed, err := core.LegionManagedStatus(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		writeStatus = !managed
	}
	if writeStatus {
		w.columns.args = append(w.columns.args, read.Status)
		placeholder := "$" + strconv.Itoa(len(w.columns.args))
		w.changing.sets = append(w.changing.sets, "status = "+placeholder, "closed_at = case when "+placeholder+" = 'done' then now() else null end")
	}
	if w.locks.restoresRank {
		set("rank", *core.GoingMutation(ctx).Rank)
	} else if input.Rank != nil {
		if w.columns.rankPlaced, err = boardrank.Allocate(ctx, tx, call.RankVisibility, w.locks.rankPlan); err != nil {
			return nil, err
		}
		if err = requireRankNeighboursSeen(ctx, tx, call); err != nil {
			return nil, err
		}
		set("rank", w.columns.rankPlaced.Rank)
	}
	if read.PriorityProvided {
		set("priority", read.Priority)
	}
	if read.AssigneeProvided {
		set("assignee", read.Assignee)
	}
	if read.ParentNamed {
		var parentValue any
		if w.decided.afterParent != nil {
			parentValue = *w.decided.afterParent
		}
		set("parent_key", parentValue)
	}
	if input.LabelsAdd != nil {
		if w.decided.labelsMerged != nil {
			return nil, w.decided.labelsMerged
		}
		set("labels", w.decided.labels)
	}
	if input.Labels != nil {
		set("labels", w.decided.labels)
	}
	if input.Route != nil {
		var route any
		if *input.Route != "" {
			route = *input.Route
		}
		set("route", route)
	}
	if read.RepoProvided {
		set("repo", read.Repo)
	}
	if read.DueDateProvided {
		set("due_date", read.DueDate)
	}
	w.columns.linksMoved = w.decided.blockersMoved.Moved()
	w.columns.rankMoved = input.Rank != nil && (w.columns.rankPlaced.Rank != before.Rank || len(w.columns.rankPlaced.Rewritten) > 0)
	w.changing.changed = len(w.changing.sets) > 0 || read.ComponentsProvided || read.Waits.Provided || w.columns.linksMoved || read.AdvancesProvided
	return nil, nil
}

func (w *issueWrite) prepareRest(ctx context.Context) (*IssueWriteResult, error) {
	call, read, input, key, tx, actor := w.call, w.read, w.call.Fields, w.call.Key, w.opened.Tx, w.call.Writer.Actor
	ledger, documentCtx, before := w.opened.Ledger, w.opened.DocumentCtx, w.found.before
	var err error
	var restored asking.Restoration
	switch {
	case w.decided.closing:
		w.prepared.closingAsks, err = w.server.prepareWithdrawal(documentCtx, tx, ledger, key, actor)
	case w.decided.reopening:
		restored, err = w.server.restoreAsks(documentCtx, tx, ledger, key, actor)
	}
	if err != nil {
		return nil, err
	}
	w.prepared.restoredEvents = restored.Events
	if w.decided.reopening && w.server.Deps.ParentStatusRule.On() {
		if w.prepared.above, err = w.server.planReopenAbove(documentCtx, tx, ledger, w.server.Deps.ParentStatusRule, key, w.owners.chain, actor); err != nil {
			return nil, err
		}
		if err := w.scope.prepareReopenAbove(documentCtx, tx, &w.prepared.above); err != nil {
			return nil, err
		}
		w.prepared.restoredEvents = append(w.prepared.restoredEvents, w.prepared.above.restoredEvents()...)
	}
	afterRow := documentkit.AdviceIssueRow{Project: before.Project, Parent: w.decided.afterParent, Labels: before.Labels}
	afterStatus := before.Status
	if input.Status != nil {
		afterStatus = read.Status
	}
	if w.decided.labelsAfter != nil {
		afterRow.Labels = *w.decided.labelsAfter
	}
	w.prepared.advice = documentkit.Of(w.server.Server).WriteAdviceBefore(ctx, tx, call.AdviceRoute, key, actor, afterStatus, afterRow, documentkit.AdviceAsks{
		Excluded: w.prepared.closingAsks.AskIDs(),
		Opened:   restored.Restored,
	})
	if input.ExternalLinks != nil {
		if err := RefuseTakenExternalLinks(ctx, tx, key, before.ExternalLinks, *input.ExternalLinks); err != nil {
			return nil, err
		}
	}
	if call.Comment != nil {
		w.prepared.comment, err = conversationkit.Of(w.server.Server).PrepareIssueComment(documentCtx, tx, core.IssueOwner(key), call.Comment.Author, w.changing.commentBody)
		if err != nil {
			return nil, err
		}
	}
	moves := w.locks.restoresRank || w.columns.rankMoved || w.decided.parentChanged || w.columns.linksMoved ||
		len(w.prepared.above.moves) > 0 || deliveryrank.StatusMoves(before.Status, afterStatus)
	if moves || w.decided.statusChanged {
		seeds := []deliveryrank.Seed{{
			Issue: key, Gate: w.decided.parentChanged || (before.Status == "done") != (afterStatus == "done"),
			Links: w.columns.linksMoved, Enters: deliveryrank.InOrder(afterStatus), Moves: moves,
		}}
		for _, above := range w.prepared.above.keys() {
			seeds = append(seeds, deliveryrank.Seed{Issue: above, Gate: true, Enters: true, Moves: true})
		}
		for _, blocker := range slices.Concat(before.BlockedBy, read.Targets.Targets) {
			seeds = append(seeds, deliveryrank.Seed{Issue: blocker, Moves: moves})
		}
		for _, position := range w.columns.rankPlaced.Rewritten {
			seeds = append(seeds, deliveryrank.Seed{Issue: position.Key, Moves: true})
		}
		if w.prepared.movedOrders, err = w.scope.movedRankOrders(ctx, tx, w.owners.rankProjects, seeds); err != nil {
			return nil, err
		}
	}
	if call.Close != nil {
		// A write of the project's gated steps takes only the project's owner lock, and it changes which
		// checks verified close counts without a new revision of the issue. The close now holds that lock
		// (the issue is among the rank orders' seeds), so the checks it judged hold through its write.
		if err := w.server.confirmVerifiedCloseInputs(ctx, tx, key, w.opened.verified); err != nil {
			return nil, err
		}
	}
	return nil, nil
}
