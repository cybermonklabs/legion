package api

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func createRankPrecedingWriteIssueAttempt(ctx context.Context, s *server, call issueWriteCall) (issueWriteResult, error) {
	input, actor := call.fields, call.writer.actor
	changesBlockers := input.NeedsAdd != nil || input.NeedsRemove != nil
	if input.waits.provided && changesBlockers {
		return issueWriteResult{}, errorf(apicode.BlockedByInput, "%s cannot be set beside needs_add or needs_remove", input.waits.field)
	}
	waits, err := resolveIssueWaits(input.waits)
	if err != nil {
		return issueWriteResult{}, err
	}
	waitsProvided := waits.provided
	blockerAdds, blockerRemoves, err := normalizeNeedsChange(input.NeedsAdd, input.NeedsRemove)
	if err != nil {
		return issueWriteResult{}, err
	}
	var advances []string
	if input.Advances != nil {
		var err error
		advances, err = normalizeIssueAdvances(*input.Advances)
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	if input.Title != nil {
		*input.Title = strings.TrimSpace(pmdoc.LineFeeds(*input.Title))
		if *input.Title == "" {
			return issueWriteResult{}, errorf(apicode.InvalidIssue, "title must not be blank")
		}
		if length := text.Units16(*input.Title); length > contracts.IssueTitleMax {
			return issueWriteResult{}, capExceededError("title", length, contracts.IssueTitleMax)
		}
	}
	status := ""
	if input.Status != nil {
		status = strings.TrimSpace(*input.Status)
		if status == "" {
			return issueWriteResult{}, errorf(apicode.InvalidIssue, "status must not be blank")
		}
		if !model.IsIssueStatus(status) {
			return issueWriteResult{}, errorf(apicode.InvalidStatus, "status is not in the Legion lifecycle")
		}
	}
	if input.RefuseOpenForeignChildren && status != "retro" && status != "done" {
		return issueWriteResult{}, errorf(apicode.InvalidIssue, "refuse_open_foreign_children goes only with status retro or done")
	}
	if input.Route != nil && *input.Route != "" {
		if _, err := model.ParseRoute(*input.Route); err != nil {
			return issueWriteResult{}, errorf(apicode.RouteInvalid, "invalid route")
		}
	}
	var labels, labelsAdd []string
	if input.Labels != nil && input.LabelsAdd != nil {
		return issueWriteResult{}, errorf(apicode.LabelsInput, "labels and labels_add cannot both be set")
	}
	if input.Labels != nil {
		own := ""
		if slices.ContainsFunc(*input.Labels, func(value string) bool {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), repoLabelPrefix)
		}) {
			var err error
			if own, err = heldOwnRepoLabel(ctx, s.deps.Store.Pool, call.key); err != nil {
				return issueWriteResult{}, err
			}
		}
		if labels, err = normalizeLabels(*input.Labels, replacementLabelLimit(own)); err != nil {
			return issueWriteResult{}, err
		}
	}
	if input.LabelsAdd != nil {
		var err error
		labelsAdd, err = normalizeIssueLabels(*input.LabelsAdd)
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	priority, priorityProvided, err := parseIssuePriority(input.Priority)
	if err != nil {
		return issueWriteResult{}, err
	}
	assignee, assigneeProvided, err := s.parseIssueAssignee(ctx, input.Assignee, call.key)
	if err != nil {
		return issueWriteResult{}, err
	}
	parent, parentProvided, err := parseIssueParent(input.Parent)
	if err != nil {
		return issueWriteResult{}, err
	}
	components, componentsProvided, err := parseIssueComponents(input.Components)
	if err != nil {
		return issueWriteResult{}, err
	}
	repo, repoProvided, err := parseIssueRepo(input.Repo, "repo", apicode.InvalidIssue)
	if err != nil {
		return issueWriteResult{}, err
	}
	dueDate, dueDateProvided, err := parseIssueDueDate(input.DueDate)
	if err != nil {
		return issueWriteResult{}, err
	}
	if input.ExternalLinks != nil {
		for i := range *input.ExternalLinks {
			link := &(*input.ExternalLinks)[i]
			link.Kind = pmdoc.LineFeeds(link.Kind)
		}
	}

	key := call.key
	parentKey := ""
	if parent != nil {
		parentKey = *parent
	}
	targets := waits
	if input.NeedsAdd != nil {
		targets = needsAddWaits(blockerAdds)
	}
	callerProject := call.writer.callerProject
	if (callerProject != "" || viewerHidesRows(ctx)) && (parentKey != "" || len(targets.targets) > 0) {
		if _, err := createRankPrecedingForeignDependencyTargets(ctx, s.deps.Store.Pool, callerProject, callerProject, targets, parentKey); err != nil {
			return issueWriteResult{}, err
		}
	}
	closes := input.Status != nil && status == "done"
	p0 := p0Write{priority: priority, namesPriority: priorityProvided, parent: parent, namesParent: parentProvided}
	if closes {
		if err := s.probeEqualMove(ctx, call); err != nil {
			return issueWriteResult{}, err
		}
		if err := s.refuseP0BeforeSettlement(ctx, call.writer, key, p0); err != nil {
			return issueWriteResult{}, err
		}
		var replacement *[]string
		if input.Labels != nil {
			replacement = &labels
		}
		if err := s.refuseUnauthorizedCloseBeforeSettlement(ctx, call, parentProvided, parent, replacement, labelsAdd); err != nil {
			return issueWriteResult{}, err
		}
		s.settleIssueBeforeClose(call.outliving, key)
	}
	pool, err := s.readyPool()
	if err != nil {
		return issueWriteResult{}, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issueWriteResult{}, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	if s.deps.TestHooksEnabled {
		if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, IssuePatchApplicationName); err != nil {
			return issueWriteResult{}, fmt.Errorf("name the transaction: %w", err)
		}
	}
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	rankPlan, err := planBoardMove(ctx, tx, call)
	if err != nil {
		return issueWriteResult{}, err
	}

	dependencyWrite := waitsProvided || changesBlockers || parentProvided || priorityProvided || input.RefuseOpenForeignChildren
	ruleStatus := input.Status != nil && s.deps.ParentStatusRule.On()
	var checkStatusRights bool
	var project string
	if dependencyWrite || ruleStatus || input.Rank != nil {
		if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
			return issueWriteResult{}, err
		}
		checkStatusRights = ruleStatus && s.deps.ParentStatusRule.holds(project)
		dependencyWrite = dependencyWrite || (closes && checkStatusRights)
		if dependencyWrite {
			if err := createRankPrecedingLockIssueDependencyWrite(ctx, tx, project, callerProject, targets, parentKey); err != nil {
				return issueWriteResult{}, err
			}
		}
		if input.Rank != nil && !rankPlan.Equal {
			if err := boardrank.Lock(ctx, tx, project); err != nil {
				return issueWriteResult{}, err
			}
		}
	}

	if call.outageEnd != nil {
		replayed, err := call.outageEnd.prepare(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
		}
		if replayed {
			if err := tx.Commit(ctx); err != nil {
				return issueWriteResult{}, err
			}
			return issueWriteResult{}, nil
		}
	}

	var move priorityMove
	var inheriting []refs.IssueDescendant
	if priorityProvided || parentProvided {
		if move, err = readPriorityMove(ctx, tx, key, p0); err != nil {
			return issueWriteResult{}, err
		}
		if len(move.changed) > 0 {
			if inheriting, err = refs.IssueInheritingDescendantRows(ctx, tx, key); err != nil {
				return issueWriteResult{}, err
			}
		}
	}

	named := make([]string, 0, 3+len(inheriting))
	if parent != nil {
		named = append(named, *parent)
		if checkStatusRights {
			var ancestors []string
			if err := tx.QueryRow(ctx, `select `+sameProjectAncestorsTerm("$1", "$2"), *parent, project).Scan(&ancestors); err != nil {
				return issueWriteResult{}, err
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
		named = append(named, rankPlan.Owners...)
	}
	step := call.step
	if step != nil && step.fence != nil {
		named = append(named, step.named)
	}
	for _, below := range inheriting {
		named = append(named, below.Key)
	}
	var chain []string
	if input.Status != nil || parentProvided {
		chain, err = createRankPrecedingLockPatchOwnersAndParent(ctx, tx, key, ruleStatus && !closes, checkStatusRights, named...)
	} else {
		err = createRankPrecedingLockPatchOwners(ctx, tx, key, named...)
	}
	if err != nil {
		return issueWriteResult{}, err
	}
	if rankPlan.Equal {
		if err := boardrank.TryRankKeys(ctx, tx, rankPlan.RankProjects); err != nil {
			return issueWriteResult{}, err
		}
	}
	if step != nil && step.fence != nil {
		if err := step.fence.refuseForeignEvents(ctx, tx, step.named); err != nil {
			return issueWriteResult{}, err
		}
	}
	before, err := s.loadIssue(ctx, tx, key)
	if err != nil {
		return issueWriteResult{}, err
	}
	if s.afterIssueLoad != nil {
		s.afterIssueLoad(ctx, key)
	}
	p0Decision, err := decidePatchP0(ctx, tx, call.writer, before.Project, key, p0, before.Priority, move)
	if err != nil {
		return issueWriteResult{}, err
	}
	if input.ExpectedSeq != nil && *input.ExpectedSeq != int64(before.LastSeq) {
		if call.step == nil {
			return issueWriteResult{}, errorf(apicode.IssueChanged, "the issue changed since the sequence you read")
		}
		return issueWriteResult{}, errIssueChanged()
	}
	if step != nil && step.leaves != nil {
		leaves, err := step.leaves(ctx, tx, before)
		if err != nil {
			return issueWriteResult{}, err
		}
		if leaves {
			return issueWriteResult{issue: before, previousLastSeq: before.LastSeq}, nil
		}
	}
	namedLastSeq, holdsNamed := 0, false
	if step != nil {
		switch {
		case step.fence == nil && step.claim == nil:
		case step.named == key:
			namedLastSeq, holdsNamed = before.LastSeq, true
		case step.fence != nil || (before.Parent != nil && *before.Parent == step.named):
			if err := tx.QueryRow(ctx, `select last_seq from issues where key = $1`, step.named).Scan(&namedLastSeq); err != nil {
				return issueWriteResult{}, err
			}
			holdsNamed = true
		}
	}
	var commentBody string
	if call.comment != nil {
		commentBody = call.comment.words(before)
	}
	var moved *statusChangeMove
	if step != nil && step.moved != nil {
		move := step.moved(before)
		moved = &move
	}
	if parentProvided && parent != nil {
		if err := validateIssueParent(ctx, tx, key, callerProject, *parent); err != nil {
			return issueWriteResult{}, err
		}
	}
	closing := closes && before.ClosedAt == nil
	reopening := input.Status != nil && !closes && before.ClosedAt != nil
	var reopen patchReopenDecision
	if before.ClosedAt != nil {
		fields := fieldsOnClosedIssue(call, before, componentsProvided,
			priorityProvided || assigneeProvided || parentProvided || waitsProvided || changesBlockers || repoProvided || dueDateProvided)
		if !fields.permits(reopening) {
			return issueWriteResult{}, errorf(apicode.IssueClosed, "issue is closed")
		}
		if reopening {
			reopen, err = s.deps.ParentStatusRule.decidePatchReopen(ctx, tx, call, before, chain, fields)
			if err != nil {
				return issueWriteResult{}, err
			}
			if reopen == reopenUndoKept {
				return issueWriteResult{issue: before, previousLastSeq: before.LastSeq}, nil
			}
		}
	}
	var needsChange *issueNeedsChange
	if changesBlockers {
		change, err := mergeNeeds(before.BlockedBy, blockerAdds, blockerRemoves)
		if err != nil {
			return issueWriteResult{}, err
		}
		needsChange = &change
	}
	var labelsMerged error
	if input.LabelsAdd != nil {
		labels, labelsMerged = mergeIssueLabels(before.Labels, labelsAdd, ownRepoLabel(before.Labels, before.ExternalLinks))
	}
	if input.Labels != nil {
		labels, err = normalizeLabels(*input.Labels, replacementLabelLimit(ownRepoLabel(before.Labels, before.ExternalLinks)))
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	afterParent := before.Parent
	if parentProvided {
		afterParent = parent
	}
	statusChanged := input.Status != nil && before.Status != status
	parentChanged := parentProvided && !stringPointersEqual(before.Parent, afterParent)
	var labelsAfter *[]string
	if input.Labels != nil || (input.LabelsAdd != nil && labelsMerged == nil) {
		labelsAfter = &labels
	}
	var statusAfter *string
	if input.Status != nil {
		statusAfter = &status
	}
	plan := issueWritePlanOfPatch(before, statusAfter, parentProvided, parent)
	statusAuthority, err := s.authorizeChildStatus(ctx, tx, call.writer, plan.steps[0], labelsAfter, true)
	if err != nil {
		return issueWriteResult{}, err
	}
	if reopen == reopenAsController && s.deps.ParentStatusRule.holds(before.Project) {
		statusAuthority.controller = true
	}
	var labelController bool
	if input.Labels != nil {
		labelController, err = checkLegionLabelRemoval(ctx, tx, call.writer, before.Key, before.Project, before.Labels, labels, statusAuthority.controller)
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	if s.deps.ParentStatusRule.On() {
		conflict, err := parentStatusConflictOf(ctx, tx, plan, s.deps.ParentStatusRule.holds, callerProject)
		if err != nil {
			return issueWriteResult{}, err
		}
		if conflict != nil {
			return issueWriteResult{}, conflict
		}
	}
	if input.RefuseOpenForeignChildren {
		if err := refuseOpenForeignChildren(ctx, tx, key, before.Project, callerProject); err != nil {
			return issueWriteResult{}, err
		}
	}
	var heldAdvances []string
	if input.Advances != nil {
		heldAdvances = ownAdvances(before.Advances)
		if err := refuseAdvancesRevision(heldAdvances, before.AdvancesRevision, input.AdvancesRevision, advances); err != nil {
			return issueWriteResult{}, err
		}
	}
	var projectDefault string
	if assigneeProvided && (before.Assignee == nil) != (assignee == nil) {
		if err := tx.QueryRow(ctx, `select default_assignee from projects where key = $1`, before.Project).Scan(&projectDefault); err != nil {
			return issueWriteResult{}, err
		}
	}
	var previousClaim *model.IssueClaim
	if closing {
		previousClaim = before.Claim
	}
	var sets []string
	args := []any{key}
	set := func(column string, value any) {
		args = append(args, value)
		sets = append(sets, column+" = $"+strconv.Itoa(len(args)))
	}
	if input.Title != nil {
		set("title", *input.Title)
	}
	writeStatus := input.Status != nil
	if checkStatusRights && status == "todo" && !statusChanged && before.Parent != nil && call.writeID == "" {
		managed, err := legionManagedStatus(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
		}
		writeStatus = !managed
	}
	if writeStatus {
		args = append(args, status)
		placeholder := "$" + strconv.Itoa(len(args))
		sets = append(sets, "status = "+placeholder, "closed_at = case when "+placeholder+" = 'done' then now() else null end")
	}
	var rankPlaced boardrank.Placed
	if input.Rank != nil {
		if rankPlaced, err = boardrank.Allocate(ctx, tx, call.rankVisibility, rankPlan); err != nil {
			return issueWriteResult{}, err
		}
		set("rank", rankPlaced.Rank)
	}
	if priorityProvided {
		set("priority", priority)
	}
	if assigneeProvided {
		set("assignee", assignee)
	}
	if parentProvided {
		var parentValue any
		if parent != nil {
			parentValue = *parent
		}
		set("parent_key", parentValue)
	}
	if input.LabelsAdd != nil {
		if labelsMerged != nil {
			return issueWriteResult{}, labelsMerged
		}
		set("labels", labels)
	}
	if input.Labels != nil {
		set("labels", labels)
	}
	if input.Route != nil {
		var route any
		if *input.Route != "" {
			route = *input.Route
		}
		set("route", route)
	}
	if repoProvided {
		set("repo", repo)
	}
	if dueDateProvided {
		set("due_date", dueDate)
	}
	linksMoved := needsChange != nil && needsChange.moved()
	changed := len(sets) > 0 || componentsProvided || waitsProvided || linksMoved || input.Advances != nil
	var closingAsks withdrawal
	var restore restoration
	var restoredEvents []*model.Event
	switch {
	case closing:
		closingAsks, err = s.prepareWithdrawal(documentCtx, tx, key, actor)
	case reopening:
		if restore, err = s.prepareRestoration(documentCtx, tx, key, actor); err == nil {
			restoredEvents, err = s.recordRestoredAsksTx(documentCtx, tx, ledger, key, restore, actor)
		}
	}
	if err != nil {
		return issueWriteResult{}, err
	}
	var above reopenAbove
	if reopening && s.deps.ParentStatusRule.On() {
		if above, err = createRankPrecedingPlanReopenAbove(s, documentCtx, tx, ledger, s.deps.ParentStatusRule, key, chain); err != nil {
			return issueWriteResult{}, err
		}
		restoredEvents = append(restoredEvents, above.restoredEvents()...)
	}
	afterRow := adviceIssueRow{project: before.Project, parent: afterParent, labels: before.Labels}
	afterStatus := before.Status
	if input.Status != nil {
		afterStatus = status
	}
	if labelsAfter != nil {
		afterRow.labels = *labelsAfter
	}
	advice := s.writeAdviceBefore(ctx, tx, call.adviceRoute, key, actor, afterStatus, afterRow, adviceAsks{
		excluded: scopedAskIDs(closingAsks.asks),
		opened:   scopedAskIDs(restore.restored),
	})
	if input.ExternalLinks != nil {
		if err := refuseTakenExternalLinks(ctx, tx, key, *input.ExternalLinks); err != nil {
			return issueWriteResult{}, err
		}
	}
	p0Role, err := recheckPatchP0(ctx, tx, p0Decision, before.Project, key, actor.ID, p0, move)
	if err != nil {
		return issueWriteResult{}, err
	}
	if err := reopen.recheck(ctx, tx, call.writer, before.Project); err != nil {
		return issueWriteResult{}, err
	}
	if reopen != reopenAsController && (statusAuthority.controller || labelController) {
		matched, err := lockProjectStatusControllerMatch(ctx, tx, call.writer, before.Project)
		if err != nil {
			return issueWriteResult{}, err
		}
		switch {
		case matched:
		case labelController:
			return issueWriteResult{}, legionLabelRefusal(key)
		case statusAuthority.controllerGranted:
			return issueWriteResult{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: the writer no longer holds the project's controller role.", key, before.Status))
		default:
			statusAuthority.controller = false
		}
	}
	if err := boardrank.WriteRun(ctx, tx, rankPlaced.Rewritten); err != nil {
		return issueWriteResult{}, err
	}
	if changed {
		sets = append(sets, "updated_at = "+issueUpdatedNow)
		if _, err := tx.Exec(ctx, `update issues set `+strings.Join(sets, ", ")+` where key = $1`, args...); err != nil {
			return issueWriteResult{}, err
		}
	}
	if err := writeReopenedAbove(ctx, tx, above); err != nil {
		return issueWriteResult{}, err
	}
	if previousClaim != nil {
		if err := writeIssueClaim(ctx, tx, key, nil); err != nil {
			return issueWriteResult{}, err
		}
	}
	if componentsProvided {
		if err := writeIssueComponents(ctx, tx, key, before.Project, *components); err != nil {
			return issueWriteResult{}, err
		}
	}
	if waitsProvided {
		if err := writeBlockedBy(ctx, tx, key, before.Project, callerProject, waits); err != nil {
			return issueWriteResult{}, err
		}
	}
	if needsChange != nil {
		if err := writeNeedsChange(ctx, tx, key, before.Project, callerProject, blockerAdds, *needsChange); err != nil {
			return issueWriteResult{}, err
		}
	}
	if input.Advances != nil {
		if err := writeIssueAdvances(ctx, tx, key, heldAdvances, advances, actor, s.clock().Now().UTC()); err != nil {
			return issueWriteResult{}, err
		}
	}
	if parentProvided && parent != nil {
		if err := assertParentLeavesNoDependencyCycle(ctx, tx, key, *parent); err != nil {
			return issueWriteResult{}, err
		}
	}

	if input.ExternalLinks != nil {
		if err := writeExternalLinks(ctx, tx, key, *input.ExternalLinks); err != nil {
			return issueWriteResult{}, err
		}
		changed = true
	}
	if call.gates != nil {
		if _, _, err := writeDesignGates(ctx, tx, key, call.gates, designGatePublication{by: actor}); err != nil {
			return issueWriteResult{}, err
		}
	}
	if !changed {
		if call.outageEnd != nil {
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				return call.outageEnd.queue(ctx, b)
			}); err != nil {
				return issueWriteResult{}, err
			}
		}
		if err := ledger.Commit(ctx); err != nil {
			return issueWriteResult{}, err
		}
		return issueWriteResult{issue: before, advice: advice, previousLastSeq: before.LastSeq, needsChange: needsChange}, nil
	}
	owners := []model.Event{issueOwner(key).event("", actor, nil)}
	ownerKeys := map[string]bool{key: true}
	addOwner := func(parentKey *string) {
		if parentKey == nil || ownerKeys[*parentKey] {
			return
		}
		ownerKeys[*parentKey] = true
		owners = append(owners, issueOwner(*parentKey).event("", actor, nil))
	}
	if statusChanged {
		addOwner(afterParent)
	}
	if parentChanged {
		addOwner(before.Parent)
		addOwner(afterParent)
	}
	for _, below := range inheriting {
		addOwner(&below.Key)
	}
	for _, owner := range above.owners() {
		addOwner(owner)
	}
	if len(owners) > 1 {
		if err := s.deps.Events.LockOwners(ctx, tx, owners...); err != nil {
			return issueWriteResult{}, err
		}
	}
	var withdrawn []model.Ask
	appended := append([]*model.Event{}, restoredEvents...)
	if closing {
		if withdrawn, appended, err = s.recordWithdrawnAsksTx(ledger, key, closingAsks, actor); err != nil {
			return issueWriteResult{}, err
		}
	}
	after, err := s.loadIssue(ctx, tx, key)
	if err != nil {
		return issueWriteResult{}, err
	}
	eventType := "issue.updated"
	if statusChanged && after.Status == "done" {
		eventType = "issue.closed"
	}
	changedFields := issueChangedFields(before, after)
	payload, err := buildIssueWriteEventPayload(ctx, tx, before, after, changedFields)
	if err != nil {
		return issueWriteResult{}, err
	}
	payload.P0Role = p0Role
	payload.StatusRights = statusAuthority.marked
	if statusAuthority.controller {
		payload.StatusRole = "controller"
	}
	payload.WriteID = call.writeID
	payload.AcceptancePreviousStatus = call.acceptancePreviousStatus(before, after, closing)
	payload.ClosedByPerson = closing && call.writer.credential.IsPerson()
	var movedAssignees []string
	if slices.Contains(changedFields, "assignee") {
		reached := func(side *string) string {
			if side == nil {
				return projectDefault
			}
			return *side
		}
		movedAssignees = []string{reached(before.Assignee), reached(after.Assignee)}
	}
	var logins *events.Logins
	if statusChanged || movedAssignees != nil {
		if statusChanged && slices.Contains(changedFields, "closed_at") {
			logins = events.IssueLoginsOf(key, movedLogins(nil, movedAssignees...)...)
		} else {
			payload.ThreadLogins = movedLogins(nil, movedAssignees...)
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
			return issueWriteResult{}, err
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, issueNode)
			return nil
		}); err != nil {
			return issueWriteResult{}, err
		}
	}
	if parentChanged {
		if err := s.deps.SpecForm.lockSpecTermsOfMove(ctx, tx, before.Parent, after.Parent); err != nil {
			return issueWriteResult{}, err
		}
	}
	if closing {
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			b.Queue("", `
				update issues set closed_at = clock_timestamp() where key = $1 and closed_at is not null returning closed_at
			`, key).QueryRow(func(row pgx.Row) error { return row.Scan(&after.ClosedAt) })
			return nil
		}); err != nil {
			return issueWriteResult{}, err
		}
	}
	event, err := s.queueIssueChangeEvent(ledger, eventType, actor, payload, logins)
	if err != nil {
		return issueWriteResult{}, err
	}
	if call.writeID != "" {
		if err := queueWriteID(ledger, call.writeID, key); err != nil {
			return issueWriteResult{}, err
		}
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, issueNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return issueWriteResult{}, err
	}
	appended = append(appended, event)
	if previousClaim != nil {
		released, err := s.queueEvent(ledger, claimEvent("issue.released", key, actor, after, previousClaim, "closed", payload.Ancestors))
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, released)
	}
	if statusChanged && after.Parent != nil {
		childEvent, err := s.queueChildStatusEvent(ledger, actor, before.Status, after)
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, childEvent)
	}
	movedAbove, aboveEvents, aboveComments, err := s.queueReopenAboveEvents(ctx, tx, ledger, above)
	if err != nil {
		return issueWriteResult{}, err
	}
	appended = append(appended, aboveEvents...)
	if parentChanged {
		if before.Parent != nil {
			removedEvent, err := s.queueEvent(ledger, issueOwner(*before.Parent).event(
				contracts.DispatchChildRemoved, actor, map[string]any{contracts.DispatchChildKeyField: after.Key},
			))
			if err != nil {
				return issueWriteResult{}, err
			}
			appended = append(appended, removedEvent)
		}
		if after.Parent != nil {
			addedEvent, err := s.queueEvent(ledger, issueOwner(*after.Parent).event(
				contracts.DispatchChildAdded, actor, map[string]any{contracts.DispatchChildKeyField: after.Key},
			))
			if err != nil {
				return issueWriteResult{}, err
			}
			appended = append(appended, addedEvent)
		}
	}
	if len(inheriting) > 0 {
		inherited, err := s.queueInheritedPriorityEvents(ctx, tx, ledger, actor, key, payload.Ancestors, inheriting, move.changed)
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, inherited...)
	}
	if appended, err = s.appendRankRunEvents(ctx, tx, ledger, actor, key, rankPlaced.Rewritten, appended); err != nil {
		return issueWriteResult{}, err
	}
	if call.comment != nil {
		commented, stored, err := s.queueIssueComment(ctx, tx, ledger, key, call.comment.author, commentBody)
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, commented)
		commentBody = stored
	}
	var namedEvents []int64
	if step != nil {
		switch {
		case step.claim != nil:
			var closedAsks []string
			if closing && key == step.named {
				closedAsks = askIDs(withdrawn)
			}
			if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
				answered := after
				answered.LastSeq = appendedIssueLastSeq(key, appended)
				entries := []statusChangeEntry{answeredStatusChangeEntry(answered, before.LastSeq)}
				entries = movedAbove.appendEntries(ctx, entries, call.writer.callerProject, func(key string) int {
					return appendedIssueLastSeq(key, appended)
				})
				return queueStatusChangeStep(recoveryHandle[statusChangeRecovery]{}, b, step, entries, moved, namedLastSeq, holdsNamed, closedAsks, &namedEvents)
			}); err != nil {
				return issueWriteResult{}, err
			}
		case holdsNamed:
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				b.Queue("read back the events of the named issue", `
					select coalesce(array_agg(id order by id), '{}') from events where issue_key = $1 and seq > $2
				`, step.named, namedLastSeq).QueryRow(func(row pgx.Row) error { return row.Scan(&namedEvents) })
				return nil
			}); err != nil {
				return issueWriteResult{}, err
			}
		}
	}
	var changedLinks []string
	if input.ExternalLinks != nil {
		changedLinks = changedLinkURLs(before.ExternalLinks, after.ExternalLinks)
		if len(changedLinks) > 0 {
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				s.deps.Attributor.QueueLinkedReads(b, changedLinks)
				return nil
			}); err != nil {
				return issueWriteResult{}, err
			}
		}
	}
	if call.outageEnd != nil {
		if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
			return call.outageEnd.queue(ctx, b)
		}); err != nil {
			return issueWriteResult{}, err
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		return issueWriteResult{}, writeIDTaken(err, call.writeID)
	}
	after.LastSeq = appendedIssueLastSeq(key, appended)
	for index, moved := range movedAbove {
		movedAbove[index].issue.LastSeq = appendedIssueLastSeq(moved.issue.Key, appended)
	}
	s.publish(ctx, appendedEvents(appended...)...)
	if input.ExternalLinks != nil {
		s.leaveRelinkedHeadsUnread(call.outliving, changedLinks)
	}
	if call.comment != nil {
		s.storeBodyDisplayTrees(ctx, key, commentBody)
	}
	for _, moved := range above.keys() {
		s.storeBodyDisplayTrees(ctx, moved, aboveComments[moved])
	}
	if closing && (step == nil || !step.sweepsLater) {
		s.sweepClosedIssueAsks(call.outliving, key, withdrawn, actor)
	}
	return issueWriteResult{
		issue: after, advice: advice, previousLastSeq: before.LastSeq, wrote: true, appended: appended,
		namedEvents: namedEvents, closed: closing, withdrawn: withdrawn, moved: moved, needsChange: needsChange,
		reopenedAbove: movedAbove,
	}, nil
}

func createRankPrecedingPlanReopenAbove(
	s *server, documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, rule ParentStatusRule, cause string, chain []string,
) (reopenAbove, error) {
	above := reopenAbove{cause: cause}
	if len(chain) == 0 {
		return above, nil
	}
	rows, err := readIssueWriteRows(documentCtx, tx, chain)
	if err != nil {
		return reopenAbove{}, err
	}
	for row := range rule.ancestorsToReopen(chain, rows) {
		key := row.key
		before, err := s.loadIssue(documentCtx, tx, key)
		if err != nil {
			return reopenAbove{}, err
		}
		restore, err := s.prepareRestoration(documentCtx, tx, key, parentStatusRuleActor)
		if err != nil {
			return reopenAbove{}, err
		}
		restored, err := s.recordRestoredAsksTx(documentCtx, tx, ledger, key, restore, parentStatusRuleActor)
		if err != nil {
			return reopenAbove{}, err
		}
		above.moves = append(above.moves, reopenMove{before: before, private: row.private, restore: restore, restored: restored})
	}
	return above, nil
}
