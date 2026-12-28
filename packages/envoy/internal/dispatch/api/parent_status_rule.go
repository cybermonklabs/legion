package api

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
)

type group string

const (
	groupNotStarted group = "not started"
	groupInWork     group = "in work"
	groupDone       group = "done"
)

func statusGroup(status string) group {
	switch status {
	case model.IssueStatusTriage, "icebox", "backlog":
		return groupNotStarted
	case "todo", "in_progress", "testing", "needs_review", "retro":
		return groupInWork
	case "done":
		return groupDone
	}
	return ""
}

type ParentStatusRule struct {
	projects []string
}

func (rule ParentStatusRule) On() bool { return len(rule.projects) != 0 }

func (rule ParentStatusRule) holds(project string) bool {
	_, listed := slices.BinarySearch(rule.projects, project)
	return listed
}

func NewParentStatusRule(ctx context.Context, q store.Queryer, projects []string) (ParentStatusRule, error) {
	if len(projects) == 0 {
		return ParentStatusRule{}, nil
	}
	var unknown []string
	if err := q.QueryRow(ctx, `
		select coalesce(array_agg(listed.key order by listed.key), '{}')
		from unnest($1::text[]) as listed(key)
		where not exists (select 1 from projects p where p.key = listed.key)
	`, projects).Scan(&unknown); err != nil {
		return ParentStatusRule{}, fmt.Errorf("read the projects of DISPATCH_PARENT_STATUS_RULE_PROJECTS: %w", err)
	}
	if len(unknown) > 0 {
		return ParentStatusRule{}, fmt.Errorf("DISPATCH_PARENT_STATUS_RULE_PROJECTS names %s, which no project has: name only projects this Dispatch holds",
			strings.Join(unknown, ", "))
	}
	sorted := slices.Sorted(slices.Values(projects))
	return ParentStatusRule{projects: slices.Compact(sorted)}, nil
}

var parentStatusRuleActor = model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}

type issueWriter struct {
	actor         model.Actor
	credential    *model.Credential
	caller        model.Actor
	callerProject string
}

func (s *server) requestWriter(r *http.Request, supplied *model.Actor) (issueWriter, error) {
	return s.writerBy(r, supplied, s.recordedActor)
}

// judgedWriter is requestWriter for a gate: it records no use of the session, since the gate may
// still refuse the request.
func (s *server) judgedWriter(r *http.Request, supplied *model.Actor) (issueWriter, error) {
	return s.writerBy(r, supplied, judgedActor)
}

func (s *server) writerBy(r *http.Request, supplied *model.Actor, resolve func(*http.Request, model.Actor, bool, *model.Actor) (model.Actor, error)) (issueWriter, error) {
	caller, human, ok := admittedCallerOf(r)
	if !ok {
		return issueWriter{}, errNoAdmittedCaller
	}
	actor, err := resolve(r, caller, human, supplied)
	if err != nil {
		return issueWriter{}, err
	}
	callerProject, _, err := s.callerProject(r)
	if err != nil {
		return issueWriter{}, err
	}
	return issueWriter{actor: actor, credential: caller.Credential, caller: caller, callerProject: callerProject}, nil
}

func parentStatusRuleWriter() issueWriter {
	return issueWriter{actor: parentStatusRuleActor}
}

type statusChangeOptions struct {
	includeChildren bool
	unlinkChildren  bool
}

type issueWritePlan struct {
	steps []issueWriteStep
}

type issueWriteStep struct {
	key          string
	title        string
	project      string
	statusBefore string
	statusAfter  *string
	parentBefore *string
	reparent     bool
	parentAfter  *string
}

func (step issueWriteStep) changesStatus() bool {
	return step.statusAfter != nil && *step.statusAfter != step.statusBefore
}

func (step issueWriteStep) changesParent() bool {
	return step.reparent && !stringPointersEqual(step.parentBefore, step.parentAfter)
}

func issueWritePlanOfPatch(before model.Issue, status *string, parentProvided bool, parent *string) issueWritePlan {
	return issueWritePlan{steps: []issueWriteStep{{
		key:          before.Key,
		title:        before.Title,
		project:      before.Project,
		statusBefore: before.Status,
		statusAfter:  status,
		parentBefore: before.Parent,
		reparent:     parentProvided,
		parentAfter:  parent,
	}}}
}

type plannedWrite interface{ issueWrite() issueWriteStep }

func (step issueWriteStep) issueWrite() issueWriteStep { return step }

func issueWriteLocks[Step plannedWrite](steps []Step) []string {
	var keys []string
	for _, planned := range steps {
		step := planned.issueWrite()
		keys = append(keys, step.key)
		if step.parentBefore != nil {
			keys = append(keys, *step.parentBefore)
		}
		if step.parentAfter != nil {
			keys = append(keys, *step.parentAfter)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func locksHeld[Step plannedWrite](held []string, steps []Step) bool {
	for _, lock := range issueWriteLocks(steps) {
		if _, locked := slices.BinarySearch(held, lock); !locked {
			return false
		}
	}
	return true
}

func lockIssueWriteOwners(ctx context.Context, tx pgx.Tx, keys []string) error {
	owners := make([]store.Owner, 0, len(keys))
	for _, key := range keys {
		owners = append(owners, store.IssueOwner(key))
	}
	return store.LockOwners(ctx, tx, owners...)
}

func readIssueProjects(ctx context.Context, q store.Queryer, keys []string) (map[string]string, error) {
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
	key, title, status, project string
	parent                      *string
	lastSeq                     int
	private                     bool
}

func readIssueWriteRows(ctx context.Context, q store.Queryer, keys []string) (map[string]issueWriteRow, error) {
	var collected []issueWriteRow
	err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `
		select i.key, i.title, i.status, i.project_key, i.parent_key, i.last_seq, p.visibility = 'private'
		from issues i
		join projects p on p.key = i.project_key
		where i.key = any($1)
	`, keys)
		if err != nil {
			return err
		}
		collected, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueWriteRow, error) {
			var read issueWriteRow
			err := row.Scan(&read.key, &read.title, &read.status, &read.project, &read.parent, &read.lastSeq, &read.private)
			return read, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues of a plan: %w", err)
	}
	read := make(map[string]issueWriteRow, len(collected))
	for _, row := range collected {
		read[row.key] = row
	}
	return read, nil
}

func (call *issueWriteCall) unlinkFrom(parent string) {
	call.fields.Parent = json.RawMessage("null")
	call.step.leaves = func(_ context.Context, _ pgx.Tx, before model.Issue) (bool, error) {
		return before.Status == "done" || before.Parent == nil || *before.Parent != parent, nil
	}
}

type plannedIssue struct {
	key, title, status, project string
	parent                      *string
	private                     bool
}

func (issue *plannedIssue) open() bool { return issue.status != "done" }

func readRuleSubtrees(ctx context.Context, q store.Queryer, roots []string) ([]*plannedIssue, error) {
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
	rows, err := readIssueWriteRows(ctx, q, keys)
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
	return len(chain) != 0 && chain[0].status == "done" && slices.ContainsFunc(chain, func(issue issueWriteRow) bool {
		return issue.status == "done" && holds(issue.project)
	})
}

func childrenOf(issues []*plannedIssue) map[string][]*plannedIssue {
	children := map[string][]*plannedIssue{}
	for _, issue := range issues {
		if issue.parent != nil {
			children[*issue.parent] = append(children[*issue.parent], issue)
		}
	}
	return children
}

func openBelow(key string, children map[string][]*plannedIssue) []parentStatusConflictIssue {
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

func parentStatusConflictOf(ctx context.Context, q pgx.Tx, plan issueWritePlan, holds func(string) bool, caller string) (*parentStatusConflict, error) {
	if holds == nil {
		return nil, nil
	}
	var closes, moves []issueWriteStep
	for _, step := range plan.steps {
		if step.changesStatus() && *step.statusAfter == "done" && holds(step.project) {
			closes = append(closes, step)
		}
		if step.changesParent() && step.parentAfter != nil {
			moves = append(moves, step)
		}
	}
	if len(closes) == 0 && len(moves) == 0 {
		return nil, nil
	}
	roots := make([]string, 0, len(closes)+len(moves))
	for _, step := range closes {
		roots = append(roots, step.key)
	}
	for _, step := range moves {
		roots = append(roots, step.key)
	}
	read, err := readRuleSubtrees(ctx, q, roots)
	if err != nil {
		return nil, err
	}
	issues := make(map[string]*plannedIssue, len(read)+len(plan.steps))
	for _, issue := range read {
		issues[issue.key] = issue
	}
	for _, step := range plan.steps {
		issue, ok := issues[step.key]
		if !ok {
			issue = &plannedIssue{key: step.key, title: step.title, status: step.statusBefore, parent: step.parentBefore, project: step.project}
			issues[step.key] = issue
		}
		if step.statusAfter != nil {
			issue.status = *step.statusAfter
		}
		if step.reparent {
			issue.parent = step.parentAfter
		}
	}
	children := childrenOf(read)
	conflict := &parentStatusConflict{}
	for _, step := range closes {
		conflict.issues = append(conflict.issues, openBelow(step.key, children)...)
	}
	for _, step := range moves {
		moved := issues[step.key]
		if !moved.open() && len(openBelow(step.key, children)) == 0 {
			continue
		}
		chain, err := readRuleChain(ctx, q, *step.parentAfter)
		if err != nil {
			return nil, err
		}
		for i, above := range chain {
			if planned, ok := issues[above.key]; ok {
				chain[i].status = planned.status
			}
		}
		if !closedUnderTheRule(chain, holds) {
			continue
		}
		parent := chain[0]
		conflict.issues = append(conflict.issues, parentStatusConflictIssue{
			Key: parent.key, Title: parent.title, Status: parent.status, Relation: relationParent, of: step.key, reason: "is done",
			project: parent.project, private: parent.private,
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
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return items
	}
	return slices.DeleteFunc(slices.Clone(items), func(item T) bool {
		project, _ := projectOf(item)
		return !slices.Contains(viewer.Sees, project)
	})
}

func seesAnswerProject(ctx context.Context, caller, project string, private bool) bool {
	if caller != "" && !access.CredentialCovers(listedCredential(ctx, caller), project, private) {
		return false
	}
	viewer, held := viewerFrom(ctx)
	return !held || viewerSeesEveryRow(viewer) || slices.Contains(viewer.Sees, project)
}

func seenBy[T any](ctx context.Context, caller string, items []T, projectOf func(T) (string, bool)) []T {
	if caller == "" {
		return items
	}
	credential := listedCredential(ctx, caller)
	seen := make([]T, 0, len(items))
	for _, item := range items {
		if project, private := projectOf(item); access.CredentialCovers(credential, project, private) {
			seen = append(seen, item)
		}
	}
	return seen
}

func createParentConflict(chain []issueWriteRow, rule ParentStatusRule) *parentStatusConflict {
	if !closedUnderTheRule(chain, rule.holds) {
		return nil
	}
	parent := chain[0]
	return &parentStatusConflict{issues: []parentStatusConflictIssue{{
		Key: parent.key, Title: parent.title, Status: parent.status, Relation: relationParent, reason: "is done",
		project: parent.project, private: parent.private,
	}}}
}

const (
	relationParent     = "parent"
	relationChild      = "child"
	relationDescendant = "descendant"
)

type parentStatusConflict struct {
	issues []parentStatusConflictIssue
}

type parentStatusConflictIssue struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Relation string `json:"relation"`
	of       string
	reason   string
	project  string
	private  bool
}

type parentStatusConflictBody struct {
	Code   string                      `json:"code"`
	Error  string                      `json:"error"`
	Issues []parentStatusConflictIssue `json:"issues"`
}

func (conflict *parentStatusConflict) Error() string {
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

func (conflict *parentStatusConflict) body(code string) parentStatusConflictBody {
	return parentStatusConflictBody{
		Code:   code,
		Error:  conflict.Error(),
		Issues: conflict.issues,
	}
}

type reopenAbove struct {
	cause string
	moves []reopenMove
}

type reopenMove struct {
	before   model.Issue
	private  bool
	restore  restoration
	restored []*model.Event
}

type reopenedIssue struct {
	issue           model.Issue
	previousLastSeq int
	private         bool
}

type reopenedIssues []reopenedIssue

func (moved reopenedIssues) appendEntries(ctx context.Context, entries []statusChangeEntry, caller string, seqOf func(string) int) []statusChangeEntry {
	for _, move := range moved {
		issue := move.issue
		if !seesAnswerProject(ctx, caller, issue.Project, move.private) {
			continue
		}
		if seqOf != nil {
			issue.LastSeq = seqOf(issue.Key)
		}
		entries = append(entries, answeredStatusChangeEntry(issue, move.previousLastSeq))
	}
	return entries
}

func (rule ParentStatusRule) ancestorsToReopen(chain []string, rows map[string]issueWriteRow) iter.Seq[issueWriteRow] {
	return func(yield func(issueWriteRow) bool) {
		for _, key := range chain {
			if row, found := rows[key]; found && row.status == "done" && rule.holds(row.project) && !yield(row) {
				return
			}
		}
	}
}

func previewReopenAbove(ctx context.Context, tx pgx.Tx, writer issueWriter, rule ParentStatusRule, above []string) ([]statusChangeEntry, error) {
	rows, err := readIssueWriteRows(ctx, tx, above)
	if err != nil {
		return nil, err
	}
	var entries []statusChangeEntry
	for row := range rule.ancestorsToReopen(above, rows) {
		if seesAnswerProject(ctx, writer.callerProject, row.project, row.private) {
			entries = append(entries, statusChangeEntry{Key: row.key, Status: "in_progress", Parent: row.parent, PreviousLastSeq: row.lastSeq})
		}
	}
	return entries, nil
}

func (s *server) planReopenAbove(
	documentCtx context.Context, tx pgx.Tx, ledger *docs.Ledger, rule ParentStatusRule, cause string, chain []string,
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
		key, seen := row.key, projectSeen(documentCtx)(row.project)
		err := store.AsOwner(documentCtx, tx, store.OwnerRepairsIssueTree, func(tx pgx.Tx) error {
			return ledger.AsOwner(store.OwnerRepairsIssueTree, seen, func() error {
				before, err := s.loadIssue(documentCtx, tx, key)
				if err != nil {
					return err
				}
				restore, err := s.prepareRestoration(documentCtx, tx, key, parentStatusRuleActor)
				if err != nil {
					return err
				}
				restored, err := s.recordRestoredAsksTx(documentCtx, tx, ledger, key, restore, parentStatusRuleActor)
				if err != nil {
					return err
				}
				if !seen {
					restored = nil
				}
				above.moves = append(above.moves, reopenMove{before: before, private: row.private, restore: restore, restored: restored})
				return nil
			})
		})
		if err != nil {
			return reopenAbove{}, err
		}
	}
	return above, nil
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

func (s *server) queueReopenAboveEvents(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, above reopenAbove,
) (reopenedIssues, []*model.Event, map[string]string, error) {
	var causeProject string
	if len(above.moves) > 0 {
		projects, err := readIssueProjects(ctx, tx, []string{above.cause})
		if err != nil {
			return nil, nil, nil, err
		}
		causeProject = projects[above.cause]
	}
	var appended []*model.Event
	moved := make(reopenedIssues, 0, len(above.moves))
	comments := make(map[string]string, len(above.moves))
	for _, move := range above.moves {
		key, seen := move.before.Key, projectSeen(ctx)(move.before.Project)
		err := store.AsOwner(ctx, tx, store.OwnerRepairsIssueTree, func(tx pgx.Tx) error {
			return ledger.AsOwner(store.OwnerRepairsIssueTree, seen, func() error {
				after, err := s.loadIssue(ctx, tx, key)
				if err != nil {
					return err
				}
				payload, err := buildIssueWriteEventPayload(ctx, tx, move.before, after, issueChangedFields(move.before, after))
				if err != nil {
					return err
				}
				updated, err := s.queueIssueChangeEvent(ledger, "issue.updated", parentStatusRuleActor, payload, events.IssueLoginsOf(key))
				if err != nil {
					return err
				}
				if seen {
					appended = append(appended, updated)
				}
				if after.Parent != nil {
					child, err := s.queueChildStatusEvent(ctx, tx, ledger, parentStatusRuleActor, move.before.Status, after)
					if err != nil {
						return err
					}
					if child != nil {
						appended = append(appended, child)
					}
				}
				commented, stored, err := s.queueIssueComment(ctx, tx, ledger, key, parentStatusRuleActor, fmt.Sprintf(
					"Dispatch moved this issue from `%s` to `in_progress` in the write that reopened %s below it. %s",
					move.before.Status, issueBelowForComment(move.before.Project, causeProject, above.cause), statusChangeRuleSentence))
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

func issueBelowForComment(commentProject, issueProject, key string) string {
	if issueProject == "" || issueProject != commentProject {
		return "an issue"
	}
	return key
}
