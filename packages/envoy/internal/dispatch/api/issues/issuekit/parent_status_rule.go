package issuekit

import (
	"context"

	"fmt"

	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
)

type IssueWritePlan struct {
	Steps []core.IssueWriteStep `json:"-" dispatch:"private"`
}

func IssueWritePlanOfPatch(call core.IssueWriteCall, read core.IssueWriteRead, before model.Issue) IssueWritePlan {
	var status *string
	if call.Fields.Status != nil {
		status = &read.Status
	}
	return IssueWritePlan{Steps: []core.IssueWriteStep{{
		Key:          before.Key,
		Title:        before.Title,
		Project:      before.Project,
		StatusBefore: before.Status,
		StatusAfter:  status,
		ParentBefore: before.Parent,
		Reparent:     read.ParentProvided,
		ParentAfter:  read.Parent,
		Fold:         read.Fold != nil,
	}}}
}

func ReadIssueWriteRows(ctx context.Context, q store.Queryer, keys []string) (map[string]core.IssueWriteRow, error) {
	rows, err := q.Query(ctx, `
		select i.key, i.title, i.status, i.project_key, i.parent_key, i.last_seq, p.visibility = 'private', p.proven_sessions,
		       i.closed_at is not null
		from issues i
		join projects p on p.key = i.project_key
		where i.key = any($1)
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the issues of a plan: %w", err)
	}
	collected, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (core.IssueWriteRow, error) {
		var read core.IssueWriteRow
		err := row.Scan(&read.Key, &read.Title, &read.Status, &read.Project, &read.Parent, &read.LastSeq, &read.Private, &read.ProvenSessions, &read.Closed)
		return read, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues of a plan: %w", err)
	}
	read := make(map[string]core.IssueWriteRow, len(collected))
	for _, row := range collected {
		read[row.Key] = row
	}
	return read, nil
}

// ReadTreeIssueRows reads rows that a walk of the issue tree found, those that the caller does not see too, for a rule that
// judges the whole tree. What a caller is told of them goes through SeesAnswerProject or ParentStatusConflictOf.
func ReadTreeIssueRows(ctx context.Context, q core.Queryer, keys []string) (read map[string]core.IssueWriteRow, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) (err error) {
		read, err = ReadIssueWriteRows(ctx, q, keys)
		return err
	})
	return read, err
}

type plannedIssue struct {
	key, title, status, project string
	parent                      *string
	private                     bool
}

func (issue *plannedIssue) open() bool { return issue.status != "done" }

// ReadRuleSubtrees reads the issues below roots, those that the caller does not see too: an open one among them keeps its
// parent open, whoever asks.
func ReadRuleSubtrees(ctx context.Context, q core.Queryer, roots []string) (issues []*plannedIssue, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `
			with recursive below as (
				select i.key, i.title, i.status, i.parent_key, i.project_key, i.number, 1 as depth
				from issues i where i.parent_key = any($1)
				union all
				select i.key, i.title, i.status, i.parent_key, i.project_key, i.number, b.depth + 1
				from issues i join below b on i.parent_key = b.key
				where b.depth < $2
			)
			select distinct on (b.project_key, b.number) b.key, b.title, b.status, b.parent_key, b.project_key, p.visibility = 'private'
			from below b join projects p on p.key = b.project_key
			order by b.project_key, b.number
		`, roots, refs.IssueDepthCap)
		if err != nil {
			return err
		}
		issues, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (*plannedIssue, error) {
			var issue plannedIssue
			err := row.Scan(&issue.key, &issue.title, &issue.status, &issue.parent, &issue.project, &issue.private)
			return &issue, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues below %s: %w", strings.Join(roots, ", "), err)
	}
	return issues, nil
}

func readRuleChain(ctx context.Context, q core.Queryer, key string) ([]core.IssueWriteRow, error) {
	above, err := refs.IssueAncestors(ctx, q, key)
	if err != nil {
		return nil, fmt.Errorf("read the issues above %s: %w", key, err)
	}
	keys := append([]string{key}, above.Every()...)
	rows, err := ReadTreeIssueRows(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	var chain []core.IssueWriteRow
	if _, found := rows[key]; found {
		chain = make([]core.IssueWriteRow, 0, len(keys))
		for _, ancestor := range keys {
			if row, found := rows[ancestor]; found {
				chain = append(chain, row)
			}
		}
	}
	return chain, nil
}

func closedUnderTheRule(chain []core.IssueWriteRow, holds func(string) bool) bool {
	return len(chain) != 0 && chain[0].Status == "done" && slices.ContainsFunc(chain, func(issue core.IssueWriteRow) bool {
		return issue.Status == "done" && holds(issue.Project)
	})
}

func ChildrenOf(issues []*plannedIssue) map[string][]*plannedIssue {
	children := map[string][]*plannedIssue{}
	for _, issue := range issues {
		if issue.parent != nil {
			children[*issue.parent] = append(children[*issue.parent], issue)
		}
	}
	return children
}

func OpenBelow(key string, children map[string][]*plannedIssue) []core.ParentStatusConflictIssue {
	var found []core.ParentStatusConflictIssue
	walked := map[string]bool{}
	var walk func(parent string)
	walk = func(parent string) {
		for _, below := range children[parent] {
			if walked[below.key] {
				continue
			}
			walked[below.key] = true
			if !below.open() {
				walk(below.key)
				continue
			}
			relation := core.RelationDescendant
			if parent == key {
				relation = relationChild
			}
			found = append(found, core.ParentStatusConflictIssue{
				Key: below.key, Title: below.title, Status: below.status, Relation: relation, Of: key, Reason: "is not done",
				Project: below.project, Private: below.private,
			})
		}
	}
	walk(key)
	return found
}

func ParentStatusConflictOf(ctx context.Context, q core.Queryer, plan IssueWritePlan, holds func(string) bool, caller core.ProjectTie) (*core.ParentStatusConflict, error) {
	if holds == nil {
		return nil, nil
	}
	var closes, moves []core.IssueWriteStep
	for _, step := range plan.Steps {
		closing, moving := step.Reaches(holds)
		if closing {
			closes = append(closes, step)
		}
		if moving {
			moves = append(moves, step)
		}
	}
	if len(closes) == 0 && len(moves) == 0 {
		return nil, nil
	}
	roots := make([]string, 0, len(closes)+len(moves))
	for _, step := range closes {
		roots = append(roots, step.Key)
	}
	for _, step := range moves {
		roots = append(roots, step.Key)
	}
	read, err := ReadRuleSubtrees(ctx, q, roots)
	if err != nil {
		return nil, err
	}
	issues := make(map[string]*plannedIssue, len(read)+len(plan.Steps))
	for _, issue := range read {
		issues[issue.key] = issue
	}
	for _, step := range plan.Steps {
		issue, ok := issues[step.Key]
		if !ok {
			issue = &plannedIssue{key: step.Key, title: step.Title, status: step.StatusBefore, parent: step.ParentBefore, project: step.Project}
			issues[step.Key] = issue
		}
		if step.StatusAfter != nil {
			issue.status = *step.StatusAfter
		}
		if step.Reparent {
			issue.parent = step.ParentAfter
		}
	}
	children := ChildrenOf(read)
	conflict := &core.ParentStatusConflict{}
	for _, step := range closes {
		conflict.Issues = append(conflict.Issues, OpenBelow(step.Key, children)...)
	}
	for _, step := range moves {
		moved := issues[step.Key]
		if !moved.open() && len(OpenBelow(step.Key, children)) == 0 {
			continue
		}
		chain, err := readRuleChain(ctx, q, *step.ParentAfter)
		if err != nil {
			return nil, err
		}
		for i, above := range chain {
			if planned, ok := issues[above.Key]; ok {
				chain[i].Status = planned.status
			}
		}
		if !closedUnderTheRule(chain, holds) {
			continue
		}
		parent := chain[0]
		conflict.Issues = append(conflict.Issues, core.ParentStatusConflictIssue{
			Key: parent.Key, Title: parent.Title, Status: parent.Status, Relation: core.RelationParent, Of: step.Key, Reason: "is done",
			Project: parent.Project, Private: parent.Private,
		})
	}
	if len(conflict.Issues) == 0 {
		return nil, nil
	}
	conflict.Issues = seenConflictIssues(ctx, conflict.Issues, caller)
	return conflict, nil
}

func seenConflictIssues(ctx context.Context, issues []core.ParentStatusConflictIssue, caller core.ProjectTie) []core.ParentStatusConflictIssue {
	projectOf := func(issue core.ParentStatusConflictIssue) (string, bool) { return issue.Project, issue.Private }
	return seenByViewer(ctx, seenBy(ctx, caller, issues, projectOf), projectOf)
}

func seenByViewer[T any](ctx context.Context, items []T, projectOf func(T) (string, bool)) []T {
	viewer, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return items
	}
	return slices.DeleteFunc(slices.Clone(items), func(item T) bool {
		project, _ := projectOf(item)
		return !slices.Contains(viewer.Sees, project)
	})
}

func SeesAnswerProject(ctx context.Context, caller core.ProjectTie, project string, private bool) bool {
	if caller.Tied() && !access.CredentialCovers(core.ListedCredential(ctx, caller), project, private) {
		return false
	}
	viewer, held := core.ViewerFrom(ctx)
	return !held || access.SeesEveryRow(viewer) || slices.Contains(viewer.Sees, project)
}

func seenBy[T any](ctx context.Context, caller core.ProjectTie, items []T, projectOf func(T) (string, bool)) []T {
	if !caller.Tied() {
		return items
	}
	credential := core.ListedCredential(ctx, caller)
	seen := make([]T, 0, len(items))
	for _, item := range items {
		if project, private := projectOf(item); access.CredentialCovers(credential, project, private) {
			seen = append(seen, item)
		}
	}
	return seen
}

func createParentConflict(chain []core.IssueWriteRow, rule core.ParentStatusRule) *core.ParentStatusConflict {
	if !closedUnderTheRule(chain, rule.Holds) {
		return nil
	}
	parent := chain[0]
	return &core.ParentStatusConflict{Issues: []core.ParentStatusConflictIssue{{
		Key: parent.Key, Title: parent.Title, Status: parent.Status, Relation: core.RelationParent, Reason: "is done",
		Project: parent.Project, Private: parent.Private,
	}}}
}

const (
	relationChild = "child"
)

type reopenAbove struct {
	cause string
	actor model.Actor
	moves []reopenMove
}

type reopenMove struct {
	before   model.Issue
	private  bool
	restored []*model.Event
	comment  *conversationkit.PreparedIssueComment
}

type reopenedIssue struct {
	issue           model.Issue
	previousLastSeq int
	private         bool
}

type reopenedIssues []reopenedIssue

func (moved reopenedIssues) AppendEntries(ctx context.Context, entries []core.StatusChangeEntry, caller core.ProjectTie, seqOf func(string) int) []core.StatusChangeEntry {
	for _, move := range moved {
		issue := move.issue
		if !SeesAnswerProject(ctx, caller, issue.Project, move.private) {
			continue
		}
		if seqOf != nil {
			issue.LastSeq = seqOf(issue.Key)
		}
		entries = append(entries, AnsweredStatusChangeEntry(issue, move.previousLastSeq))
	}
	return entries
}

func (s *Server) planReopenAbove(
	documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, rule core.ParentStatusRule, cause string, chain []string, writer model.Actor,
) (reopenAbove, error) {
	above := reopenAbove{cause: cause, actor: core.ParentStatusRuleActor.After(writer)}
	if len(chain) == 0 {
		return above, nil
	}
	rows, err := ReadTreeIssueRows(documentCtx, tx, chain)
	if err != nil {
		return reopenAbove{}, err
	}
	for row := range rule.AncestorsToReopen(chain, rows) {
		err := repairIssueTree(documentCtx, tx, ledger, func(tx pgx.Tx) error {
			before, err := s.LoadIssue(documentCtx, tx, row.Key)
			if err != nil {
				return err
			}
			restored, err := s.restoreAsks(documentCtx, tx, ledger, row.Key, above.actor)
			if err != nil {
				return err
			}
			above.moves = append(above.moves, reopenMove{before: before, private: row.Private, restored: restored.Events})
			return nil
		})
		if err != nil {
			return reopenAbove{}, err
		}
	}
	return above, nil
}

func repairIssueTree(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, repair func(pgx.Tx) error) error {
	return store.AsOwner(ctx, tx, store.OwnerRepairsIssueTree, func(tx pgx.Tx) error {
		return ledger.RepairAsOwner(store.OwnerRepairsIssueTree, func() error { return repair(tx) })
	})
}

func reopenAboveComment(before model.Issue, cause string) string {
	return fmt.Sprintf(
		"Dispatch moved this issue from `%s` to `in_progress` in the write that reopened %s below it. %s",
		before.Status, core.IssueBelowForComment(before.Project, cause), StatusChangeRuleSentence)
}

func (s *Server) prepareReopenAboveComments(ctx context.Context, tx pgx.Tx, above *reopenAbove) error {
	if len(above.moves) == 0 {
		return nil
	}
	return store.AsOwner(ctx, tx, store.OwnerRepairsIssueTree, func(tx pgx.Tx) (err error) {
		for index := range above.moves {
			move := &above.moves[index]
			move.comment, err = conversationkit.Of(s.Server).PrepareIssueComment(ctx, tx, core.IssueOwner(move.before.Key), above.actor, reopenAboveComment(move.before, above.cause))
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (above reopenAbove) keys() []string {
	keys := make([]string, 0, len(above.moves))
	for _, move := range above.moves {
		keys = append(keys, move.before.Key)
	}
	return keys
}

func (above reopenAbove) owners() []*string {
	owners := make([]*string, 0, 2*len(above.moves))
	for _, move := range above.moves {
		owners = append(owners, &move.before.Key, move.before.Parent)
	}
	return owners
}

func (above reopenAbove) restoredEvents() []*model.Event {
	var restored []*model.Event
	for _, move := range above.moves {
		restored = append(restored, move.restored...)
	}
	return restored
}

func (s *Server) queueReopenAboveEvents(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, above reopenAbove, scope issueWriteScope,
) (moved reopenedIssues, appended []*model.Event, comments map[string]string, err error) {
	if len(above.moves) == 0 {
		return nil, nil, nil, nil
	}
	err = repairIssueTree(ctx, tx, ledger, func(tx pgx.Tx) (err error) {
		moved, appended, comments, err = s.queueReopenedEvents(ctx, tx, ledger, above, scope)
		return err
	})
	return moved, appended, comments, err
}

func (s *Server) queueReopenedEvents(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, above reopenAbove, scope issueWriteScope,
) (reopenedIssues, []*model.Event, map[string]string, error) {
	var appended []*model.Event
	moved := make(reopenedIssues, 0, len(above.moves))
	comments := make(map[string]string, len(above.moves))
	for _, move := range above.moves {
		key := move.before.Key
		after, err := s.LoadIssue(ctx, tx, key)
		if err != nil {
			return nil, nil, nil, err
		}
		payload, err := buildIssueWriteEventPayload(ctx, tx, move.before, after, IssueChangedFields(move.before, after))
		if err != nil {
			return nil, nil, nil, err
		}
		scope.explain(&payload)
		updated, err := s.queueIssueChangeEvent(ledger, model.IssueUpdated, above.actor, payload, events.IssueLoginsOf(askrows.RowOpenAsksUnchecked, key))
		if err != nil {
			return nil, nil, nil, err
		}
		appended = append(appended, updated)
		if after.Parent != nil {
			child, err := s.queueChildStatusEvent(ledger, above.actor, move.before.Status, after)
			if err != nil {
				return nil, nil, nil, err
			}
			appended = append(appended, child)
		}
		var commented *model.Event
		var stored string
		if move.comment != nil {
			commented, stored, err = conversationkit.Of(s.Server).QueuePreparedIssueComment(ctx, tx, ledger, move.comment)
		} else {
			commented, stored, err = conversationkit.Of(s.Server).QueueIssueComment(ctx, tx, ledger, core.IssueOwner(key), above.actor, reopenAboveComment(move.before, above.cause))
		}
		if err != nil {
			return nil, nil, nil, err
		}
		appended = append(appended, commented)
		comments[key] = stored
		moved = append(moved, reopenedIssue{issue: after, previousLastSeq: move.before.LastSeq, private: move.private})
	}
	return moved, appended, comments, nil
}
