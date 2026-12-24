package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/engineevent"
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

const IssuePatchApplicationName = "dispatch-issue-patch"

const issueUpdatedNow = "greatest(updated_at, clock_timestamp())"

type updateIssueInput struct {
	Title         *string               `json:"title"`
	Status        *string               `json:"status"`
	Rank          *rankInput            `json:"rank"`
	Labels        *[]string             `json:"labels"`
	LabelsAdd     *[]string             `json:"labels_add"`
	ExpectedSeq   *int64                `json:"expected_sequence"`
	Priority      json.RawMessage       `json:"priority"`
	Route         *string               `json:"route"`
	ExternalLinks *[]model.ExternalLink `json:"external_links"`
	Assignee      json.RawMessage       `json:"assignee"`
	Parent        json.RawMessage       `json:"parent"`
	Needs         json.RawMessage       `json:"needs"`
	BlockedBy     json.RawMessage       `json:"blocked_by"`
	waits         issueWaitsInput
	NeedsAdd      *[]string `json:"needs_add"`
	NeedsRemove   *[]string `json:"needs_remove"`
	// may change at most one relation (refuseAdvancesRevision).
	Advances         *[]string       `json:"advances"`
	AdvancesRevision *int64          `json:"advances_revision"`
	Components       json.RawMessage `json:"components"`
	Repo             json.RawMessage `json:"repo"`
	DueDate          json.RawMessage `json:"due_date"`
	Actor            *model.Actor    `json:"actor"`
	// while a child of another project is open (refuseOpenForeignChildren). The Legion daemon's
	RefuseOpenForeignChildren bool `json:"refuse_open_foreign_children"`
}

func (s *server) patchIssue(w http.ResponseWriter, r *http.Request) {
	var input updateIssueInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerIssueWrite(w, r, issueWriteCall{fields: input})
}

func (s *server) answerIssueWrite(w http.ResponseWriter, r *http.Request, call issueWriteCall) {
	writer, err := s.requestWriter(r, call.fields.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if call.fields.Labels != nil {
		warnOfALoneCR(r, "labels", (*call.fields.Labels)...)
	}
	if call.fields.LabelsAdd != nil {
		warnOfALoneCR(r, "labels_add", (*call.fields.LabelsAdd)...)
	}
	if call.fields.ExternalLinks != nil {
		for _, link := range *call.fields.ExternalLinks {
			warnOfALoneCR(r, "external_links.url", link.URL)
		}
	}
	call.writer, call.key = writer, r.PathValue("key")
	call.outliving, call.adviceRoute = outlivingTheClient(r), routeName(r.Context())
	written, err := s.writeIssue(r.Context(), call)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, withAdvice(issuePatchAnswer{Issue: written.issue, NeedsChange: written.needsChange}, written.advice))
}

type issuePatchAnswer struct {
	model.Issue
	NeedsChange *issueNeedsChange `json:"needs_change,omitempty"`
}

type issueWriteCall struct {
	writer              issueWriter
	key                 string
	fields              updateIssueInput
	gates               []issueDesignGate
	outliving           context.Context
	adviceRoute         string
	comment             *issueComment
	step                *issueWriteCallStep
	outageEnd           *outageEndWrite
	writeID             string
	forceStatusBoundary bool
	rankVisibility      []byte
	heldClose           *issueCloseCoreAttempt
}

type issueWriteCallStep struct {
	named       string
	fence       *issueWriteFence
	claim       *requestKeyClaim
	leaves      func(ctx context.Context, tx pgx.Tx, before model.Issue) (bool, error)
	moved       func(before model.Issue) statusChangeMove
	sweepsLater bool
}

type issueWriteFence struct {
	sequence int64
	own      map[int64]bool
}

// refuseForeignEvents is the fence of one step, which holds the named issue's owner lock: 409
func (fence *issueWriteFence) refuseForeignEvents(ctx context.Context, tx pgx.Tx, named string) error {
	rows, err := tx.Query(ctx, `select id from events where issue_key = $1 and seq > $2 order by id`, named, fence.sequence)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !fence.own[id] {
			return errIssueChanged()
		}
	}
	return nil
}

func errIssueChanged() error {
	return errorf(apicode.IssueChanged, "issue changed since the hand-over read")
}

type issueWriteResult struct {
	issue           model.Issue
	advice          *writeAdvice
	previousLastSeq int
	wrote           bool
	appended        []*model.Event
	namedEvents     []int64
	closed          bool
	withdrawn       []model.Ask
	moved           *statusChangeMove
	needsChange     *issueNeedsChange
	reopenedAbove   reopenedIssues
}

func (s *server) writeIssueAttempt(ctx context.Context, call issueWriteCall, settleBeforeClose func(context.Context, string)) (issueWriteResult, error) {
	held := call.heldClose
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
	assignee, assigneeProvided, err := s.parseIssueAssignee(ctx, input.Assignee)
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
		if _, err := foreignDependencyTargets(ctx, s.deps.Store.Pool, callerProject, callerProject, targets, parentKey); err != nil {
			return issueWriteResult{}, err
		}
	}
	closes := input.Status != nil && status == "done"
	p0 := p0Write{priority: priority, namesPriority: priorityProvided, parent: parent, namesParent: parentProvided}
	if closes && held == nil {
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
		settleBeforeClose(call.outliving, key)
	}
	var tx pgx.Tx
	if held == nil {
		pool, err := s.readyPool()
		if err != nil {
			return issueWriteResult{}, err
		}
		tx, err = pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			return issueWriteResult{}, fmt.Errorf("begin transaction: %w", err)
		}
		defer tx.Rollback(ctx)
		if s.deps.TestHooksEnabled {
			if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, IssuePatchApplicationName); err != nil {
				return issueWriteResult{}, fmt.Errorf("name the transaction: %w", err)
			}
		}
	} else {
		tx = held.tx
	}
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	ledgerPassed := false
	defer func() {
		if !ledgerPassed {
			ledger.Discard()
		}
	}()
	rankPlan, err := planBoardMove(ctx, tx, call)
	if err != nil {
		return issueWriteResult{}, err
	}

	mayStop := input.Status != nil && isWorkStopStatus(status) ||
		input.Labels != nil && !carriesLegion(*input.Labels)
	dependencyWrite := waitsProvided || changesBlockers || parentProvided || priorityProvided || input.RefuseOpenForeignChildren ||
		held == nil && (mayStop || input.Labels != nil || input.LabelsAdd != nil)
	ruleStatus := held == nil && input.Status != nil && s.deps.ParentStatusRule.On()
	planParentBasis := s.deps.ParentStatusRule.On() && (parentProvided || held != nil)
	var checkStatusRights bool
	var project string
	if dependencyWrite || ruleStatus || input.Rank != nil || held == nil && input.Status != nil {
		var wasClosed bool
		if err := tx.QueryRow(ctx, `select project_key, status = 'done' from issues where key = $1`, key).Scan(&project, &wasClosed); err != nil {
			return issueWriteResult{}, err
		}
		checkStatusRights = ruleStatus && s.deps.ParentStatusRule.holds(project)
		statusBoundary := ruleStatus && (wasClosed != closes || call.forceStatusBoundary)
		dependencyWrite = dependencyWrite || statusBoundary
		planParentBasis = planParentBasis || statusBoundary
		dependencyWrite = dependencyWrite || held == nil && wasClosed && input.Status != nil
		if dependencyWrite {
			if err := lockIssueDependencyWrite(ctx, tx, project, callerProject, targets, parentKey); err != nil {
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
	var basisParents map[string]string
	if planParentBasis {
		basisParents, err = s.closeBasisParents(ctx, tx, key, parent)
		if err != nil {
			return issueWriteResult{}, err
		}
		for key := range basisParents {
			named = append(named, key)
		}
	}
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
	var stopChildren []refs.IssueDescendant
	if mayStop && held != nil {
		stopChildren = held.fact.issue.Descendants
	} else if mayStop {
		stopChildren, err = refs.IssueDescendantRows(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
		}
		for _, child := range stopChildren {
			named = append(named, child.Key)
		}
	}
	var chain []string
	if held == nil {
		if input.Status != nil || parentProvided {
			chain, err = lockPatchOwnersAndParent(ctx, tx, key, ruleStatus && !closes, checkStatusRights, named...)
		} else {
			err = lockPatchOwners(ctx, tx, key, named...)
		}
		if err != nil {
			return issueWriteResult{}, err
		}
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
	var before model.Issue
	if held == nil {
		before, err = s.loadIssue(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
		}
	} else {
		before = held.before
	}
	if ruleStatus && !planParentBasis && (before.Status == "done") != closes {
		return issueWriteResult{}, errIssueStatusBoundaryMoved
	}
	if s.afterIssueLoad != nil {
		s.afterIssueLoad(ctx, key)
	}
	parentChanged := parentProvided && !stringPointersEqual(before.Parent, parent)
	redistributing := parentChanged && parent != nil && legionProjectOf(*parent) == before.Project &&
		call.writer.provesProjectRedistributor(before.Project)
	var adoption workAdoption
	if parentChanged && parent != nil && !closes && !redistributing {
		adoption, err = readWorkAdoption(ctx, tx, call.writer, &before, *parent, move.after.priority, priorityProvided)
		if err != nil {
			return issueWriteResult{}, err
		}
		if adoption.priority != nil {
			move.setAfter(passedDownPriority(key, adoption.priority, nil, nil))
		}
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
	stopping := statusChanged && isWorkStopStatus(status) ||
		input.Labels != nil && carriesLegion(before.Labels) && !carriesLegion(labels)
	if parentChanged && !personOrStatusRepair(call.writer) && !redistributing {
		managed, err := legionManagedStatus(ctx, tx, key)
		if err != nil {
			return issueWriteResult{}, err
		}
		if managed || before.Mode == "a2" {
			controller, err := lockStatusControllerForIssueWrite(ctx, tx, call.writer, before.Project)
			if err != nil {
				return issueWriteResult{}, err
			}
			if !controller {
				var refusal string
				if afterParent == nil {
					refusal = "only a person or its project controller can detach a Legion child"
				} else {
					receives, err := currentStatusArchitect(ctx, tx, call.writer, *afterParent)
					if err != nil {
						return issueWriteResult{}, err
					}
					if !receives {
						refusal = "only the receiving architect, a person or the project's controller can reparent Legion work"
					}
				}
				if refusal != "" {
					if statusChanged {
						refusal += fmt.Sprintf(". The request also asks to move %s to %s. Neither change was applied.", key, status)
					}
					return issueWriteResult{}, statusWriteRefusal(refusal)
				}
			}
		}
	}
	if adoption.receiving && !closing {
		if err := adoption.adoptWork(ctx, tx, call.writer.actor, &before, *parent, repoProvided); err != nil {
			return issueWriteResult{}, err
		}
	}
	var labelsAfter *[]string
	if input.Labels != nil || (input.LabelsAdd != nil && labelsMerged == nil) {
		labelsAfter = &labels
	}
	var statusAfter *string
	if input.Status != nil {
		statusAfter = &status
	}
	plan := issueWritePlanOfPatch(before, statusAfter, parentProvided, parent)
	var statusAuthority statusAuthorization
	if held == nil {
		statusAuthority, err = s.authorizeChildStatus(ctx, tx, call.writer, plan.steps[0], labelsAfter, true)
		if err != nil {
			return issueWriteResult{}, err
		}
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
	writeAdvances := input.Advances != nil || len(adoption.advances) != 0
	if writeAdvances {
		heldAdvances = ownAdvances(before.Advances)
		if input.Advances != nil {
			if err := refuseAdvancesRevision(heldAdvances, before.AdvancesRevision, input.AdvancesRevision, advances); err != nil {
				return issueWriteResult{}, err
			}
		} else {
			advances = heldAdvances
		}
		for _, id := range adoption.advances {
			if !slices.Contains(advances, id) {
				advances = append(advances, id)
			}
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
		if closes {
			set("engine_cancelled_close", held != nil && held.fact.reason == "cancelled_by_parent")
		}
	}
	var rankBefore engineevent.EngineSnapshotRank
	var rankPlaced boardrank.Placed
	if input.Rank != nil {
		if rankPlaced, err = boardrank.Allocate(ctx, tx, call.rankVisibility, rankPlan); err != nil {
			return issueWriteResult{}, err
		}
		rankChanged := rankPlaced.Rank != before.Rank || len(rankPlaced.Rewritten) != 0
		if rankChanged {
			rankBefore, err = projectAdmissionRank(ctx, tx, before.Project)
			if err != nil {
				return issueWriteResult{}, err
			}
		}
		set("rank", rankPlaced.Rank)
	}
	if rankBefore.OrderedKeys == nil && (statusChanged && (before.Status == "done" || status == "done") ||
		waitsProvided || changesBlockers || labelsAfter != nil && carriesLegion(before.Labels) != carriesLegion(*labelsAfter)) {
		var committedRank bool
		if err := tx.QueryRow(ctx, `select exists(select from project_engine_rank where project_key=$1)`, before.Project).Scan(&committedRank); err != nil {
			return issueWriteResult{}, err
		}
		if committedRank {
			rankBefore, err = projectAdmissionRank(ctx, tx, before.Project)
			if err != nil {
				return issueWriteResult{}, err
			}
		}
	}
	if priorityProvided {
		set("priority", priority)
	} else if adoption.priority != nil {
		set("priority", adoption.priority)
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
	} else if adoption.repo != nil {
		set("repo", adoption.repo)
	}
	if dueDateProvided {
		set("due_date", dueDate)
	}
	if stopping {
		sets = append(sets, workStopEpochSQL)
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
			restoredEvents, err = s.recordRestoredAsksTx(documentCtx, ledger, key, restore, actor)
		}
	}
	if err != nil {
		return issueWriteResult{}, err
	}
	var above reopenAbove
	if reopening && s.deps.ParentStatusRule.On() {
		if above, err = s.planReopenAbove(documentCtx, tx, ledger, s.deps.ParentStatusRule, key, chain); err != nil {
			return issueWriteResult{}, err
		}
		restoredEvents = append(restoredEvents, above.restoredEvents()...)
	}
	var advice *writeAdvice
	if held == nil {
		afterRow := adviceIssueRow{project: before.Project, parent: afterParent, labels: before.Labels}
		afterStatus := before.Status
		if input.Status != nil {
			afterStatus = status
		}
		if labelsAfter != nil {
			afterRow.labels = *labelsAfter
		}
		advice = s.writeAdviceBefore(ctx, tx, call.adviceRoute, key, actor, afterStatus, afterRow, adviceAsks{
			excluded: scopedAskIDs(closingAsks.asks),
			opened:   scopedAskIDs(restore.restored),
		})
	}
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
	if adoption.custodian != nil {
		if err := writeIssueClaim(ctx, tx, key, adoption.custodian); err != nil {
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
	if writeAdvances {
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
	if held == nil {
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
	// An issue's own field write made for a run (store.WithRun, which withinGoingRun puts on a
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
	engineController := statusAuthority.controller
	if statusChanged && !engineController && !s.deps.ParentStatusRule.holds(before.Project) {
		engineController, err = lockStatusControllerForIssueWrite(ctx, tx, call.writer, before.Project)
		if err != nil {
			return issueWriteResult{}, err
		}
	}
	if len(above.moves) > 0 || len(basisParents) > 0 || len(stopChildren) > 0 {
		projects := []string{after.Project}
		for _, project := range basisParents {
			projects = append(projects, project)
		}
		for _, move := range above.moves {
			projects = append(projects, move.before.Project)
		}
		for _, child := range stopChildren {
			projects = append(projects, legionProjectOf(child.Key))
		}
		if err := events.LockEngineProjects(ctx, tx, projects); err != nil {
			return issueWriteResult{}, err
		}
	}
	var closeFact *issueCloseCoreFact
	if held != nil {
		closeFact = &held.fact
		if closeFact.basis != nil {
			if err := s.persistEngineCloseBasis(ctx, tx, closeFact.issue, actor, *closeFact.basis, false); err != nil {
				return issueWriteResult{}, err
			}
		}
	}
	if err := queueIssueEngineEvents(ledger, call.writer, engineController, statusAuthority.architect, before, after, changedFields, call.writeID, closeFact, nil); err != nil {
		return issueWriteResult{}, err
	}
	if reopening && call.writer.credential.IsPerson() {
		if err := s.queueRetainedDefects(ctx, tx, ledger, key, actor, &appended); err != nil {
			return issueWriteResult{}, err
		}
	}
	if previousClaim != nil {
		released, err := s.queueEvent(ledger, claimEvent("issue.released", key, actor, after, previousClaim, "closed", payload.Ancestors))
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, released)
	}
	if adoption.custodian != nil {
		transferred, err := s.queueEvent(ledger, claimEvent("issue.claimed", key, actor, after, before.Claim, "handover", payload.Ancestors))
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, transferred)
	}
	if stopping {
		stopped, err := s.stopWorkDescendants(ctx, tx, ledger, call.writer, key, stopChildren)
		if err != nil {
			return issueWriteResult{}, err
		}
		appended = append(appended, stopped...)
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
				"child.removed", actor, map[string]any{"child_key": after.Key},
			))
			if err != nil {
				return issueWriteResult{}, err
			}
			appended = append(appended, removedEvent)
		}
		if after.Parent != nil {
			addedEvent, err := s.queueEvent(ledger, issueOwner(*after.Parent).event(
				"child.added", actor, map[string]any{"child_key": after.Key},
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
	if rankBefore.OrderedKeys != nil {
		rank, err := s.queueCommittedRank(ctx, tx, ledger, after.Project, rankBefore, actor)
		if err != nil {
			return issueWriteResult{}, err
		}
		if rank != nil {
			appended = append(appended, rank)
		}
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
				return queueStatusChangeStep(b, step, entries, moved, namedLastSeq, holdsNamed, closedAsks, &namedEvents)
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
	if (before.Status == "done") != (after.Status == "done") || parentChanged {
		if err := s.queueParentCloseBases(ctx, tx, ledger, basisParents, actor, &appended); err != nil {
			return issueWriteResult{}, err
		}
	}
	if held != nil {
		if err := ledger.FlushWrites(ctx); err != nil {
			return issueWriteResult{}, err
		}
		held.commit.ledgers = append(held.commit.ledgers, ledger)
		ledgerPassed = true
		after.LastSeq = appendedIssueLastSeq(key, appended)
		return issueWriteResult{issue: after, appended: appended, withdrawn: withdrawn, closed: closing, wrote: true}, nil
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
	return issueWriteResult{
		issue: after, advice: advice, previousLastSeq: before.LastSeq, wrote: true, appended: appended,
		namedEvents: namedEvents, closed: closing, withdrawn: withdrawn, moved: moved, needsChange: needsChange,
		reopenedAbove: movedAbove,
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

var githubIssueLink = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/issues/[0-9]+$`)

const repoLabelPrefix = "repo:"

func ownRepoLabel(labels []string, links []model.ExternalLink) string {
	for _, label := range labels {
		key := strings.ToLower(label)
		repo, isRepoLabel := strings.CutPrefix(key, repoLabelPrefix)
		if !isRepoLabel {
			continue
		}
		for _, link := range links {
			if match := githubIssueLink.FindStringSubmatch(link.URL); match != nil && strings.ToLower(match[1]) == repo {
				return key
			}
		}
	}
	return ""
}

func heldOwnRepoLabel(ctx context.Context, q queryer, key string) (string, error) {
	var labels []string
	if err := q.QueryRow(ctx, `select labels from issues where key = $1`, key).Scan(&labels); errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	rows, err := q.Query(ctx, issueExternalLinksStatement, key)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	links, err := scanExternalLinks(rows)
	if err != nil {
		return "", err
	}
	return ownRepoLabel(labels, links), nil
}

func replacementLabelLimit(own string) labelLimit {
	return func(key string) (int, bool) {
		if own != "" && key == own {
			return 0, false
		}
		return contracts.IssueLabelMax, true
	}
}

func mergeIssueLabels(existing, added []string, own string) ([]string, error) {
	counted := len(existing) + len(added)
	if own != "" {
		counted--
	}
	if counted > contracts.MaxIssueLabels {
		return nil, countExceededError(apicode.LabelsInput, "labels", counted, contracts.MaxIssueLabels)
	}
	labels := append(make([]string, 0, len(existing)+len(added)), existing...)
	seen := make(map[string]struct{}, len(existing)+len(added))
	for _, label := range existing {
		seen[labelKey(label)] = struct{}{}
	}
	for _, label := range added {
		key := labelKey(label)
		if _, held := seen[key]; held {
			continue
		}
		seen[key] = struct{}{}
		labels = append(labels, label)
	}
	return labels, nil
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

func (s *server) queueInheritedPriorityEvents(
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
		event, err := s.queueEvent(ledger, issueOwner(key).event("issue.updated", actor, payload))
		if err != nil {
			return nil, err
		}
		queued = append(queued, event)
	}
	return queued, nil
}

func askIDs(asks []model.Ask) []string {
	ids := make([]string, 0, len(asks))
	for _, ask := range asks {
		ids = append(ids, ask.ID)
	}
	return ids
}

func isExternalLinksSubset(requested, existing []model.ExternalLink) bool {
	existingURLs := make(map[string]bool, len(existing))
	for _, link := range existing {
		existingURLs[link.URL] = true
	}
	for _, link := range requested {
		if !existingURLs[link.URL] {
			return false
		}
	}
	return true
}

// refuseTakenExternalLinks refuses links at the first of them, in the request's order, that the
func refuseTakenExternalLinks(ctx context.Context, tx pgx.Tx, key string, links []model.ExternalLink) error {
	if len(links) == 0 {
		return nil
	}
	urls := make([]string, len(links))
	for index, link := range links {
		urls[index] = link.URL
	}
	rows, err := tx.Query(ctx, `select l.url, l.issue_key, i.project_key from issue_external_links l join issues i on i.key = l.issue_key
		where l.url = any($1) and l.issue_key <> $2`, urls, key)
	if err != nil {
		return err
	}
	viewer, held := viewerFrom(ctx)
	hides := held && !viewerSeesEveryRow(viewer)
	owners := make(map[string]string, len(links))
	var url, owner, project string
	if _, err := pgx.ForEachRow(rows, []any{&url, &owner, &project}, func() error {
		if hides && !slices.Contains(viewer.Sees, project) {
			owner = "an issue of another project"
		}
		owners[url] = owner
		return nil
	}); err != nil {
		return err
	}
	for _, link := range links {
		if err := validateExternalURL(link.URL); err != nil {
			return err
		}
		if owner, taken := owners[link.URL]; taken {
			return errorf(apicode.ExternalLinkTaken, "%s is already linked from %s", link.URL, owner)
		}
		owners[link.URL] = key
	}
	return nil
}

// transaction holds its id. refuseTakenExternalLinks refused a URL another issue held before the
func writeExternalLinks(ctx context.Context, tx pgx.Tx, key string, links []model.ExternalLink) error {
	urls := make([]string, len(links))
	kinds := make([]string, len(links))
	for index, link := range links {
		urls[index] = link.URL
		kinds[index] = cmp.Or(link.Kind, "url")
	}
	err := store.RunWrite(ctx, tx, func(write *store.WriteBatch) error {
		write.Queue("", `delete from issue_external_links where issue_key = $1`, key)
		if len(links) > 0 {
			write.Queue("", `
				insert into issue_external_links (issue_key, url, kind)
				select $1, link.url, link.kind from unnest($2::text[], $3::text[]) as link(url, kind)
				order by link.url
			`, key, urls, kinds)
		}
		return nil
	})
	if isUniqueViolation(err) {
		return errorf(apicode.ExternalLinkTaken, "%s is already linked from another issue", takenExternalLink(err, urls))
	}
	return err
}

func (s *server) leaveRelinkedHeadsUnread(ctx context.Context, changed []string) {
	if len(changed) == 0 {
		return
	}
	if err := s.deps.Attributor.LeaveLinkedHeadsUnread(ctx, s.deps.Store.Pool, changed); err != nil {
		slog.Warn("dispatch: leave the pull request heads of changed links unread", "links", len(changed), "error", err)
	}
}

func changedLinkURLs(before, after []model.ExternalLink) []string {
	held := make(map[string]bool, len(before))
	for _, link := range before {
		held[link.URL] = true
	}
	var changed []string
	for _, link := range after {
		if held[link.URL] {
			delete(held, link.URL)
			continue
		}
		changed = append(changed, link.URL)
	}
	for url := range held {
		changed = append(changed, url)
	}
	return changed
}

func takenExternalLink(err error, urls []string) string {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		if url, found := strings.CutPrefix(pgError.Detail, "Key (url)=("); found {
			if url, found = strings.CutSuffix(url, ") already exists."); found {
				return url
			}
		}
	}
	return strings.Join(urls, ", ")
}
