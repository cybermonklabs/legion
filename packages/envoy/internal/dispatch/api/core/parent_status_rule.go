package core

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
)

type group string

const (
	groupNotStarted group = "not started"
	groupInWork     group = "in work"
	GroupDone       group = "done"
)

func StatusGroup(status string) group {
	switch status {
	case model.IssueStatusTriage, "icebox", "backlog":
		return groupNotStarted
	case "todo", "in_progress", "testing", "needs_review", "retro":
		return groupInWork
	case "done":
		return GroupDone
	}
	return ""
}

type ParentStatusRule struct {
	Projects []string `json:"-" dispatch:"private"`
}

func (rule ParentStatusRule) On() bool { return len(rule.Projects) != 0 }

func (rule ParentStatusRule) Holds(project string) bool {
	_, listed := slices.BinarySearch(rule.Projects, project)
	return listed
}

var ParentStatusRuleActor = model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}

type IssueWriter struct {
	Actor         model.Actor       `json:"-" dispatch:"private"`
	Credential    *model.Credential `json:"-" dispatch:"private"`
	Caller        model.Actor       `json:"-" dispatch:"private"`
	CallerProject string            `json:"-" dispatch:"private"`
}

func (s *Server) RequestWriter(r *http.Request, supplied *model.Actor) (IssueWriter, error) {
	writer, noted, err := s.ResolveRequestWriter(r, supplied)
	if err != nil {
		return IssueWriter{}, err
	}
	if err := s.writeAsSession(r, writer.Caller, noted, supplied); err != nil {
		return IssueWriter{}, err
	}
	return writer, nil
}

func (s *Server) ResolveRequestWriter(r *http.Request, supplied *model.Actor) (IssueWriter, string, error) {
	caller, human, ok := AdmittedCallerOf(r)
	if !ok {
		return IssueWriter{}, "", ErrNoAdmittedCaller
	}
	actor, noted, err := s.ResolveRecordedActor(r, caller, human, supplied)
	if err != nil {
		return IssueWriter{}, "", err
	}
	writer, err := s.issueWriterAs(r, caller, actor)
	return writer, noted, err
}

func (s *Server) issueWriterAs(r *http.Request, caller, actor model.Actor) (IssueWriter, error) {
	callerProject, _, err := s.CallerProject(r)
	if err != nil {
		return IssueWriter{}, err
	}
	return IssueWriter{Actor: actor, Credential: caller.Credential, Caller: caller, CallerProject: callerProject}, nil
}

type statusChangeOptions struct {
	includeChildren bool
	unlinkChildren  bool
}

type IssueWritePlan struct {
	Steps []IssueWriteStep `json:"-" dispatch:"private"`
}

type IssueWriteStep struct {
	Key          string  `json:"-" dispatch:"private"`
	Title        string  `json:"-" dispatch:"private"`
	Project      string  `json:"-" dispatch:"private"`
	StatusBefore string  `json:"-" dispatch:"private"`
	StatusAfter  *string `json:"-" dispatch:"private"`
	ParentBefore *string `json:"-" dispatch:"private"`
	Reparent     bool    `json:"-" dispatch:"private"`
	ParentAfter  *string `json:"-" dispatch:"private"`
	fold         bool
}

func (step IssueWriteStep) ChangesStatus() bool {
	return step.StatusAfter != nil && *step.StatusAfter != step.StatusBefore
}

func (step IssueWriteStep) ChangesParent() bool {
	return step.Reparent && !StringPointersEqual(step.ParentBefore, step.ParentAfter)
}

func (step IssueWriteStep) reaches(holds func(string) bool) (closes, moves bool) {
	closes = step.ChangesStatus() && *step.StatusAfter == "done" && holds(step.Project)
	moves = step.ChangesParent() && step.ParentAfter != nil
	return closes, moves
}

func issueWritePlanOfPatch(call IssueWriteCall, read issueWriteRead, before model.Issue) IssueWritePlan {
	var status *string
	if call.Fields.Status != nil {
		status = &read.status
	}
	return IssueWritePlan{Steps: []IssueWriteStep{{
		Key:          before.Key,
		Title:        before.Title,
		Project:      before.Project,
		StatusBefore: before.Status,
		StatusAfter:  status,
		ParentBefore: before.Parent,
		Reparent:     read.parentProvided,
		ParentAfter:  read.parent,
		fold:         read.fold != nil,
	}}}
}

func (step IssueWriteStep) IssueWrite() IssueWriteStep { return step }

func LockIssueWriteOwners(ctx context.Context, tx pgx.Tx, keys []string) error {
	owners := make([]store.Owner, 0, len(keys))
	for _, key := range keys {
		owners = append(owners, store.IssueOwner(key))
	}
	return store.LockOwners(ctx, tx, owners...)
}

func ReadIssueProjects(ctx context.Context, q store.Queryer, keys []string) (map[string]string, error) {
	projects := make(map[string]string, len(keys))
	if len(keys) == 0 {
		return projects, nil
	}
	err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `select key, project_key from issues where key = any($1::text[])`, keys)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key, project string
			if err := rows.Scan(&key, &project); err != nil {
				return err
			}
			projects[key] = project
		}
		return rows.Err()
	})
	return projects, err
}

type ruleIssue struct {
	key, status string
	parent      *string
}

type issueWriteRow struct {
	Key, Title, Status, Project string  `json:"-" dispatch:"private"`
	Parent                      *string `json:"-" dispatch:"private"`
	LastSeq                     int     `json:"-" dispatch:"private"`
	Private, ProvenSessions     bool    `json:"-" dispatch:"private"`
	Closed                      bool    `json:"-" dispatch:"private"`
}

func ReadIssueWriteRows(ctx context.Context, q store.Queryer, keys []string) (map[string]issueWriteRow, error) {
	var collected []issueWriteRow
	err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `
		select i.key, i.title, i.status, i.project_key, i.parent_key, i.last_seq, p.visibility = 'private', p.proven_sessions,
		       i.closed_at is not null
		from issues i
		join projects p on p.key = i.project_key
		where i.key = any($1)
	`, keys)
		if err != nil {
			return err
		}
		collected, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueWriteRow, error) {
			var read issueWriteRow
			err := row.Scan(&read.Key, &read.Title, &read.Status, &read.Project, &read.Parent, &read.LastSeq, &read.Private, &read.ProvenSessions, &read.Closed)
			return read, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues of a plan: %w", err)
	}
	read := make(map[string]issueWriteRow, len(collected))
	for _, row := range collected {
		read[row.Key] = row
	}
	return read, nil
}

func (call *IssueWriteCall) UnlinkFrom(parent string) {
	call.Fields.Parent = json.RawMessage("null")
	call.Step.Leaves = func(_ context.Context, _ Queryer, before model.Issue) (bool, error) {
		return before.Status == "done" || before.Parent == nil || *before.Parent != parent, nil
	}
}

type plannedIssue struct {
	key, title, status, project string
	parent                      *string
	private                     bool
}

func (issue *plannedIssue) open() bool { return issue.status != "done" }

func ReadRuleSubtrees(ctx context.Context, q store.Queryer, roots []string) ([]*plannedIssue, error) {
	var issues []*plannedIssue
	err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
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

func readRuleChain(ctx context.Context, q store.Queryer, key string) ([]issueWriteRow, error) {
	above, err := refs.IssueAncestors(ctx, q, key)
	if err != nil {
		return nil, fmt.Errorf("read the issues above %s: %w", key, err)
	}
	keys := make([]string, 1, len(above)+1)
	keys[0] = key
	keys = append(keys, above...)
	rows, err := ReadIssueWriteRows(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	var chain []issueWriteRow
	if _, found := rows[key]; found {
		chain = make([]issueWriteRow, 0, len(keys))
		for _, ancestor := range keys {
			if row, found := rows[ancestor]; found {
				chain = append(chain, row)
			}
		}
	}
	return chain, nil
}

func closedUnderTheRule(chain []issueWriteRow, holds func(string) bool) bool {
	return len(chain) != 0 && chain[0].Status == "done" && slices.ContainsFunc(chain, func(issue issueWriteRow) bool {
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

func OpenBelow(key string, children map[string][]*plannedIssue) []parentStatusConflictIssue {
	var found []parentStatusConflictIssue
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
			relation := relationDescendant
			if parent == key {
				relation = relationChild
			}
			found = append(found, parentStatusConflictIssue{
				Key: below.key, Title: below.title, Status: below.status, Relation: relation, of: key, reason: "is not done",
				project: below.project, private: below.private,
			})
		}
	}
	walk(key)
	return found
}

func ParentStatusConflictOf(ctx context.Context, q Queryer, plan IssueWritePlan, holds func(string) bool, caller string) (*ParentStatusConflict, error) {
	if holds == nil {
		return nil, nil
	}
	var closes, moves []IssueWriteStep
	for _, step := range plan.Steps {
		closing, moving := step.reaches(holds)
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
	conflict := &ParentStatusConflict{}
	for _, step := range closes {
		conflict.issues = append(conflict.issues, OpenBelow(step.Key, children)...)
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
		conflict.issues = append(conflict.issues, parentStatusConflictIssue{
			Key: parent.Key, Title: parent.Title, Status: parent.Status, Relation: relationParent, of: step.Key, reason: "is done",
			project: parent.Project, private: parent.Private,
		})
	}
	if len(conflict.issues) == 0 {
		return nil, nil
	}
	conflict.issues = seenConflictIssues(ctx, conflict.issues, caller)
	return conflict, nil
}

func seenConflictIssues(ctx context.Context, issues []parentStatusConflictIssue, caller string) []parentStatusConflictIssue {
	projectOf := func(issue parentStatusConflictIssue) (string, bool) { return issue.project, issue.private }
	return seenByViewer(ctx, seenBy(ctx, caller, issues, projectOf), projectOf)
}

func seenByViewer[T any](ctx context.Context, items []T, projectOf func(T) (string, bool)) []T {
	viewer := ViewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return items
	}
	return slices.DeleteFunc(slices.Clone(items), func(item T) bool {
		project, _ := projectOf(item)
		return !slices.Contains(viewer.Sees, project)
	})
}

func SeesAnswerProject(ctx context.Context, caller, project string, private bool) bool {
	if caller != "" && !access.CredentialCovers(ListedCredential(ctx, caller), project, private) {
		return false
	}
	viewer := ViewerFrom(ctx)
	return access.SeesEveryRow(viewer) || slices.Contains(viewer.Sees, project)
}

func seenBy[T any](ctx context.Context, caller string, items []T, projectOf func(T) (string, bool)) []T {
	if caller == "" {
		return items
	}
	credential := ListedCredential(ctx, caller)
	seen := make([]T, 0, len(items))
	for _, item := range items {
		if project, private := projectOf(item); access.CredentialCovers(credential, project, private) {
			seen = append(seen, item)
		}
	}
	return seen
}

func createParentConflict(chain []issueWriteRow, rule ParentStatusRule) *ParentStatusConflict {
	if !closedUnderTheRule(chain, rule.Holds) {
		return nil
	}
	parent := chain[0]
	return &ParentStatusConflict{issues: []parentStatusConflictIssue{{
		Key: parent.Key, Title: parent.Title, Status: parent.Status, Relation: relationParent, reason: "is done",
		project: parent.Project, private: parent.Private,
	}}}
}

const (
	relationParent     = "parent"
	relationChild      = "child"
	relationDescendant = "descendant"
)

type ParentStatusConflict struct {
	issues []parentStatusConflictIssue
}

type parentStatusConflictIssue struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Status   string `json:"status" closedset:"issue_status"`
	Relation string `json:"relation"`
	of       string
	reason   string
	project  string
	private  bool
}

type ParentStatusConflictBody struct {
	Code   string                      `json:"code"`
	Error  string                      `json:"error"`
	Issues []parentStatusConflictIssue `json:"issues"`
}

func (conflict *ParentStatusConflict) Error() string {
	var text, waysOn strings.Builder
	text.WriteString("this change would leave a parent's status out of line with its children's.")
	for _, issue := range conflict.issues {
		of := issue.of
		if of == "" {
			of = "the new issue"
		}
		kin := "a child of"
		switch issue.Relation {
		case relationParent:
			kin = "the parent of"
			fmt.Fprintf(&waysOn, " Reopen %s first, or put the issue under an open parent or none.", issue.Key)
		case relationDescendant:
			kin = "below"
		}
		fmt.Fprintf(&text, " %s (%s) is %s %s and %s.", issue.Key, issue.Status, kin, of, issue.reason)
	}
	text.WriteString(" A closed issue has no open issue below it.")
	text.WriteString(waysOn.String())
	return text.String()
}

func (conflict *ParentStatusConflict) Body(code string) ParentStatusConflictBody {
	return ParentStatusConflictBody{
		Code:   code,
		Error:  conflict.Error(),
		Issues: conflict.issues,
	}
}

type reopenAbove struct {
	cause        string
	causeProject string
	moves        []reopenMove
}

type reopenMove struct {
	before   model.Issue
	private  bool
	restored []*model.Event
	comment  *PreparedIssueComment
}

type reopenedIssue struct {
	issue           model.Issue
	previousLastSeq int
	private         bool
}

type reopenedIssues []reopenedIssue

func (moved reopenedIssues) AppendEntries(ctx context.Context, entries []StatusChangeEntry, caller string, seqOf func(string) int) []StatusChangeEntry {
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

func (rule ParentStatusRule) AncestorsToReopen(chain []string, rows map[string]issueWriteRow) iter.Seq[issueWriteRow] {
	return func(yield func(issueWriteRow) bool) {
		for _, key := range chain {
			if row, found := rows[key]; found && row.Status == "done" && rule.Holds(row.Project) && !yield(row) {
				return
			}
		}
	}
}

func (s *Server) planReopenAbove(
	documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, rule ParentStatusRule, cause model.Issue, chain []string,
) (reopenAbove, error) {
	above := reopenAbove{cause: cause.Key, causeProject: cause.Project}
	if len(chain) == 0 {
		return above, nil
	}
	rows, err := ReadIssueWriteRows(documentCtx, tx, chain)
	if err != nil {
		return reopenAbove{}, err
	}
	for row := range rule.AncestorsToReopen(chain, rows) {
		key, seen := row.Key, ProjectSeen(documentCtx)(row.Project)
		err := store.AsOwner(documentCtx, tx, store.OwnerRepairsIssueTree, func(tx pgx.Tx) error {
			return ledger.AsOwner(store.OwnerRepairsIssueTree, seen, func() error {
				before, err := s.LoadIssue(documentCtx, tx, key)
				if err != nil {
					return err
				}
				restored, err := s.restoreAsks(documentCtx, tx, ledger, key, ParentStatusRuleActor)
				if err != nil {
					return err
				}
				if !seen {
					restored.Events = nil
				}
				above.moves = append(above.moves, reopenMove{before: before, private: row.Private, restored: restored.Events})
				return nil
			})
		})
		if err != nil {
			return reopenAbove{}, err
		}
	}
	return above, nil
}

func (above reopenAbove) comment(before model.Issue) string {
	return fmt.Sprintf(
		"Dispatch moved this issue from `%s` to `in_progress` in the write that reopened %s below it. %s",
		before.Status, IssueBelowForComment(before.Project, above.causeProject, above.cause), StatusChangeRuleSentence)
}

func (s *Server) prepareReopenAboveComments(ctx context.Context, tx pgx.Tx, above *reopenAbove) error {
	for index := range above.moves {
		move := &above.moves[index]
		err := store.AsOwner(ctx, tx, store.OwnerRepairsIssueTree, func(tx pgx.Tx) (err error) {
			move.comment, err = s.PrepareIssueComment(ctx, tx, IssueOwner(move.before.Key), ParentStatusRuleActor, above.comment(move.before))
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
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
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, above reopenAbove, joined *IssueWriteTransaction,
) (reopenedIssues, []*model.Event, map[string]string, error) {
	var appended []*model.Event
	moved := make(reopenedIssues, 0, len(above.moves))
	comments := make(map[string]string, len(above.moves))
	for _, move := range above.moves {
		key, seen := move.before.Key, ProjectSeen(ctx)(move.before.Project)
		err := store.AsOwner(ctx, tx, store.OwnerRepairsIssueTree, func(tx pgx.Tx) error {
			return ledger.AsOwner(store.OwnerRepairsIssueTree, seen, func() error {
				after, err := s.LoadIssue(ctx, tx, key)
				if err != nil {
					return err
				}
				payload, err := buildIssueWriteEventPayload(ctx, tx, move.before, after, IssueChangedFields(move.before, after))
				if err != nil {
					return err
				}
				joined.explain(&payload)
				updated, err := s.queueIssueChangeEvent(ledger, model.IssueUpdated, ParentStatusRuleActor, payload, events.IssueLoginsOf(askrows.RowOpenAsksUnchecked, key))
				if err != nil {
					return err
				}
				if seen {
					appended = append(appended, updated)
				}
				if after.Parent != nil {
					child, err := s.queueChildStatusEvent(ctx, tx, ledger, ParentStatusRuleActor, move.before.Status, after)
					if err != nil {
						return err
					}
					if child != nil {
						appended = append(appended, child)
					}
				}
				var commented *model.Event
				var stored string
				if move.comment != nil {
					commented, stored, err = s.QueuePreparedIssueComment(ctx, tx, ledger, move.comment)
				} else {
					commented, stored, err = s.QueueIssueComment(ctx, tx, ledger, IssueOwner(key), ParentStatusRuleActor, above.comment(move.before))
				}
				if err != nil {
					return err
				}
				if seen {
					appended = append(appended, commented)
				}
				comments[key] = stored
				moved = append(moved, reopenedIssue{issue: after, previousLastSeq: move.before.LastSeq, private: move.private})
				return nil
			})
		})
		if err != nil {
			return nil, nil, nil, err
		}
	}
	return moved, appended, comments, nil
}

func IssueBelowForComment(commentProject, issueProject, key string) string {
	if issueProject == "" || issueProject != commentProject {
		return "an issue"
	}
	return key
}
