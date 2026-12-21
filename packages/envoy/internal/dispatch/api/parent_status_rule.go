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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// R24, the parent-status rule, is rule 1 of the issue tree, as the proved model in
// packages/daemon/internal/core/lean/Cores/Tree states it: a closed issue of a project the rule
// holds in has no open issue below it, at any depth and in any project. Dispatch keeps it with
// three refusals and one move:
//
//   - the close of an issue of such a project is refused while an issue below it is open
//     (parentStatusConflictOf);
//   - the create of an issue, and the move of an issue that is open or has an open issue below it,
//     under a closed issue that is, or has above it, a closed issue of such a project, are refused
//     (createParentConflict, parentStatusConflictOf);
//   - a person or the child's project controller can reopen a closed child in a listed tree.
//     The reopen moves each closed issue of a listed project above it to in_progress in the
//     same transaction (reopenAbove).
//
// The close and the writes that can put an open issue below it run one after the other on the
// deployment dependency lock, the first lock each of them takes (lockIssueDependencyWrite): the
// close of an issue of such a project is a dependency write (writeIssue), as every create with a
// parent and every move already is, so the second of two such writes reads what the first
// committed. A reopen holds the owner lock of every issue above it (lockPatchOwnersAndParent), so a
// close of one of them runs before it or after it. No write takes a lock out of the order every
// write keeps: the dependency locks, then the rank lock, then the owner locks in one sorted call.
//
// A hold of an issue (triage, icebox, backlog) and every other write are outside the rule. At each
// start, Dispatch moves to in_progress each closed issue of such a project with an open issue
// below it, through the same reopen (RunParentStatusRepairAtBoot).

// group is one of the three groups that include_children reads each issue status in: it writes the
// status on each open issue under the issue the call names that is not in the status's group. The
// zero group is no group: statusGroup gives it for a string that is not a status.
type group string

const (
	// groupNotStarted holds the statuses of work that nobody started: triage, icebox and
	// backlog.
	groupNotStarted group = "not started"
	// groupInWork holds the statuses of work that is planned or that runs: todo, in_progress,
	// testing, needs_review and retro.
	groupInWork group = "in work"
	// groupDone holds done alone.
	groupDone group = "done"
)

// statusGroup is the group of an issue status of model.IssueStatuses.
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

// ParentStatusRule is DISPATCH_PARENT_STATUS_RULE_PROJECTS as the server holds it: the projects
// that R24 holds in. The zero value holds in no project, which is the rule off. Its fields are
// unexported, so outside this package only that zero value can be made, and NewParentStatusRule,
// which refuses a project no row has.
type ParentStatusRule struct {
	// projects is the projects the rule holds in, sorted.
	projects []string
}

// On reports whether the rule holds in some project.
func (rule ParentStatusRule) On() bool { return len(rule.projects) != 0 }

// holds reports whether the rule holds in project.
func (rule ParentStatusRule) holds(project string) bool {
	_, listed := slices.BinarySearch(rule.projects, project)
	return listed
}

// NewParentStatusRule is the rule in projects, as DISPATCH_PARENT_STATUS_RULE_PROJECTS names them:
// project keys the boot read already. A key that no project has refuses it, named, so a typo
// never leaves the rule off in the project it meant. No project is the rule off, which reads
// nothing.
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

// parentStatusRuleActor is Dispatch's own system actor for R24. It writes each reopen that the
// rule makes (reopenAbove, RunParentStatusRepairAtBoot), and it is the author of the comment that
// each of those reopens and each option of a status change leaves. A status that an option writes
// stays the caller's.
var parentStatusRuleActor = model.Actor{Kind: "system", ID: "parent-status-rule"}

// issueWriter is who makes a write of an issue.
type issueWriter struct {
	// actor is the actor the write records (actorFrom).
	actor model.Actor
	// credential is the credential of the caller that optionalActor resolved, which actor no
	// longer carries (model.Actor.Recorded). It is nil for the start-up repair, which has no
	// request.
	credential *model.Credential
	// callerProject is the one project the request's credential names (callerProject), empty
	// for a credential that names none and for the repair. A PATCH (writeIssue) and a status
	// change (planStatusChangeUnderLocks) ask access.CredentialCovers about each issue of another
	// project they write with it, and R24's conflict and the open-child check leave out of
	// their answers each issue of a private project that the credential does not name
	// (seenConflictIssues, seenForeignChildren).
	callerProject string
}

// requestWriter is the writer of a request: the actor that actorFrom records, the credential of
// the caller that optionalActor resolved, and the one project that credential names. It resolves
// the caller once and refuses what actorFrom refuses.
func (s *server) requestWriter(r *http.Request, supplied *model.Actor) (issueWriter, error) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		return issueWriter{}, err
	}
	actor, err := recordedActor(r, caller, human, supplied)
	if err != nil {
		return issueWriter{}, err
	}
	callerProject, _ := s.callerProject(r)
	return issueWriter{actor: actor, credential: caller.Credential, callerProject: callerProject}, nil
}

// parentStatusRuleWriter is the writer of the start-up repair: Dispatch's system actor, with no
// request and no credential.
func parentStatusRuleWriter() issueWriter {
	return issueWriter{actor: parentStatusRuleActor}
}

// childReopenRuleText describes requests for new work, not the daemon's rollback of a close.
const childReopenRuleText = "In a listed project or below an issue of a listed project, only a person " +
	"or the child's project controller can request new work by reopening a closed child. Other requests receive 409 ISSUE_CLOSED. "

// acceptanceUndoRuleText applies only to plain PATCH. An undo may not undo a person's later close.
const acceptanceUndoRuleText = "The issue's proven Legion daemon can use a status-only PATCH with expected_sequence " +
	"to restore the status that preceded its own current acceptance close. It cannot reopen other closes. " +
	"When a person later closes an ancestor, the undo is refused with 409 ACCEPTANCE_UNDO_SUPERSEDED. "

type closedIssueFields uint8

const (
	closedStatus closedIssueFields = 1 << iota
	closedSidecar
	closedOther
)

// fieldsOnClosedIssue separates a status write from the metadata a closed issue can still take.
// External links are metadata only if they add no new URL, so links can move to a replacement.
func fieldsOnClosedIssue(call issueWriteCall, before model.Issue, componentsProvided, updatesOther bool) closedIssueFields {
	input := call.fields
	var fields closedIssueFields
	if input.Status != nil {
		fields |= closedStatus
	}
	if input.Rank != nil || componentsProvided || input.ExternalLinks != nil || call.gates != nil {
		fields |= closedSidecar
	}
	if updatesOther || input.Title != nil || input.Labels != nil || input.LabelsAdd != nil || input.Route != nil ||
		input.Advances != nil || input.ExternalLinks != nil && !isExternalLinksSubset(*input.ExternalLinks, before.ExternalLinks) {
		fields |= closedOther
	}
	return fields
}

func (fields closedIssueFields) permits(reopening bool) bool {
	return fields != 0 && fields&closedOther == 0 && (fields&closedStatus == 0 || reopening)
}

type patchReopenDecision uint8

const (
	reopenNoCheck patchReopenDecision = iota
	reopenAsController
	reopenAcceptanceUndo
)

func (rule ParentStatusRule) decidePatchReopen(ctx context.Context, tx pgx.Tx, call issueWriteCall, before model.Issue, chain []string, fields closedIssueFields) (patchReopenDecision, error) {
	if !rule.childReopenNeedsController(call.writer, before, chain) {
		return reopenNoCheck, nil
	}
	// A status-change step or a marked write is not a plain fenced status rollback.
	if fields == closedStatus && call.step == nil && call.writeID == "" && call.fields.ExpectedSeq != nil && call.writer.provesProjectDaemon(before.Project) {
		undo, err := call.canUndoAcceptanceClose(ctx, tx, before, chain)
		if err != nil {
			return reopenNoCheck, err
		}
		if undo {
			return reopenAcceptanceUndo, nil
		}
	}
	return reopenAsController, requireChildReopenController(projectStatusControllerMatches(ctx, tx, call.writer, before.Project))
}

func (decision patchReopenDecision) recheck(ctx context.Context, tx pgx.Tx, writer issueWriter, project string) error {
	if decision != reopenAsController {
		return nil
	}
	// A publication can replace the controller during ask restoration.
	return requireChildReopenController(lockProjectStatusControllerMatch(ctx, tx, writer, project))
}

// acceptancePreviousStatus marks only the acceptance close that the proven daemon can roll back.
func (call issueWriteCall) acceptancePreviousStatus(before, after model.Issue, closing bool) string {
	if closing && after.Parent != nil && call.fields.RefuseOpenForeignChildren && call.writer.provesProjectDaemon(before.Project) {
		return before.Status
	}
	return ""
}

// canUndoAcceptanceClose runs once the writer holds the child and all its ancestors. It checks the
// child's current close and keeps any later close of an ancestor by a person.
func (call issueWriteCall) canUndoAcceptanceClose(ctx context.Context, q queryer, before model.Issue, chain []string) (bool, error) {
	var undo, superseded bool
	err := q.QueryRow(ctx, `
		with child_close as (
			select id, payload->>'acceptance_previous_status' = $2 and actor->>'id' = $3
				and (payload->>'closed_at')::timestamptz = $4 as matches
			from events where issue_key = $1 and type = 'issue.closed'
			order by seq desc limit 1
		)
		select coalesce((select matches from child_close), false),
			exists (
				select 1 from issues i
				join child_close on child_close.matches
				cross join lateral (
					select id, actor from events where issue_key = i.key and type = 'issue.closed'
					order by seq desc limit 1
				) closer
				where i.key = any($5) and i.closed_at is not null
					and closer.id > child_close.id and closer.actor->>'kind' = 'user'
			)
	`, before.Key, *call.fields.Status, call.writer.actor.ID, before.ClosedAt, chain).Scan(&undo, &superseded)
	if err != nil {
		return false, fmt.Errorf("read the current acceptance close of %s: %w", before.Key, err)
	}
	if undo && superseded {
		return false, errorf(apicode.AcceptanceUndoSuperseded, "a person closed an ancestor after the daemon closed this issue")
	}
	return undo, nil
}

// childReopenNeedsController covers a closed child in, or under an issue in, a listed project.
// A person's own writes and Dispatch's startup repair do not use the published controller.
func (rule ParentStatusRule) childReopenNeedsController(writer issueWriter, issue model.Issue, ancestors []string) bool {
	if !rule.On() || issue.Parent == nil || writer.actor == parentStatusRuleActor || writer.credential.Holds(model.ScopePerson) {
		return false
	}
	return rule.holds(issue.Project) || slices.ContainsFunc(ancestors, func(key string) bool {
		return rule.holds(legionProjectOf(key))
	})
}

// requireChildReopenController preserves the closed-issue refusal for an unbound writer.
func requireChildReopenController(matches bool, err error) error {
	if err != nil {
		return err
	}
	if !matches {
		return errorf(apicode.IssueClosed, "only a person or the project's controller can reopen a closed child issue")
	}
	return nil
}

// statusChangeOptions is the two options of a status change (POST
// /api/v1/issues/{key}/status-change): include_children and unlink_children, as statusChange
// carries them. The read of a status change (readStatusChange) builds its steps from them. A
// PATCH and the start-up repair carry none.
type statusChangeOptions struct {
	// includeChildren is that the call moves the open issues under the issue it names with that
	// issue.
	includeChildren bool
	// unlinkChildren is that the call removes each open child from the issue it names.
	unlinkChildren bool
}

// issueWritePlan is a write of one or more issues, step by step, as parentStatusConflictOf judges
// it before the first step writes. A step may write the status, the parent, or neither (the plan
// of a PATCH that writes the title or the labels alone).
type issueWritePlan struct {
	steps []issueWriteStep
}

// issueWriteStep is the write of one issue in a plan: the issue as the plan read it under its
// owner lock, and what the step writes.
type issueWriteStep struct {
	key   string
	title string
	// project is the issue's project, which no write changes.
	project      string
	statusBefore string
	// statusAfter is the status the step writes, or nil when the step writes no status.
	statusAfter *string
	// parentBefore is the parent the issue has before the step.
	parentBefore *string
	// reparent is that the step writes the parent: parentAfter, or no parent (an unlink) when
	// parentAfter is nil.
	reparent    bool
	parentAfter *string
}

// changesStatus reports whether the step writes a status other than the one the issue has.
func (step issueWriteStep) changesStatus() bool {
	return step.statusAfter != nil && *step.statusAfter != step.statusBefore
}

// changesParent reports whether the step writes a parent other than the one the issue has.
func (step issueWriteStep) changesParent() bool {
	return step.reparent && !stringPointersEqual(step.parentBefore, step.parentAfter)
}

// issueWritePlanOfPatch is the plan of a PATCH: one step, from the status and the parent of its
// body, over the issue as the PATCH read it under its owner locks. status is nil when the body
// names no status.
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

// plannedWrite is a step of a plan that its builder checks under the plan's owner locks: an
// issueWriteStep, or a step that embeds one (statusChangeStep).
type plannedWrite interface{ issueWrite() issueWriteStep }

// issueWrite is the step itself, which a step that embeds it answers too.
func (step issueWriteStep) issueWrite() issueWriteStep { return step }

// issueWriteLocks is the owner locks that the steps of a plan need, in key order: each step's
// issue, and its current and new parent.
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

// locksHeld reports whether held, in key order, holds every owner lock that steps need
// (issueWriteLocks).
func locksHeld[Step plannedWrite](held []string, steps []Step) bool {
	for _, lock := range issueWriteLocks(steps) {
		if _, locked := slices.BinarySearch(held, lock); !locked {
			return false
		}
	}
	return true
}

// lockIssueWriteOwners takes the owner locks of the issues keys in one store.LockOwners call, the
// lock order every write of many owners takes: the planning transaction of a status change, which
// checks the whole plan under them.
func lockIssueWriteOwners(ctx context.Context, tx pgx.Tx, keys []string) error {
	owners := make([]store.Owner, 0, len(keys))
	for _, key := range keys {
		owners = append(owners, store.IssueOwner(key))
	}
	return store.LockOwners(ctx, tx, owners...)
}

// ruleIssue is an issue as the read of a status change holds it: its key, its status and its
// parent.
type ruleIssue struct {
	key, status string
	parent      *string
}

// issueWriteRow is an issue's row as the builder of a plan reads it to fill in its steps. project
// is the project the issue belongs to, and private whether that project is private, which a status
// change asks access.CredentialCovers about (planStatusChangeUnderLocks).
type issueWriteRow struct {
	key, title, status, project string
	parent                      *string
	lastSeq                     int
	private                     bool
}

// readIssueWriteRows reads the rows of the issues keys, by key, each with its project's visibility
// in the same statement.
func readIssueWriteRows(ctx context.Context, q queryer, keys []string) (map[string]issueWriteRow, error) {
	rows, err := q.Query(ctx, `
		select i.key, i.title, i.status, i.project_key, i.parent_key, i.last_seq, p.visibility = 'private'
		from issues i
		join projects p on p.key = i.project_key
		where i.key = any($1)
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the issues of a plan: %w", err)
	}
	collected, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueWriteRow, error) {
		var read issueWriteRow
		err := row.Scan(&read.key, &read.title, &read.status, &read.project, &read.parent, &read.lastSeq, &read.private)
		return read, err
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

// unlinkFrom makes call the unlink of its issue from parent, a step of a status change: it writes
// no parent, and it leaves an issue that is done or that is no longer under parent as it stands.
func (call *issueWriteCall) unlinkFrom(parent string) {
	call.fields.Parent = json.RawMessage("null")
	call.step.leaves = func(_ context.Context, _ pgx.Tx, before model.Issue) (bool, error) {
		return before.Status == "done" || before.Parent == nil || *before.Parent != parent, nil
	}
}

// plannedIssue is an issue that a check of the rule reads, with each step of the plan it judges
// written over it, with its project and whether that project is private.
type plannedIssue struct {
	key, title, status, project string
	parent                      *string
	private                     bool
}

// open reports whether the issue is open: not done.
func (issue *plannedIssue) open() bool { return issue.status != "done" }

// readRuleSubtrees reads every issue below the issues roots, at any depth and in any project, in
// the order of their projects and numbers, bounded by refs.IssueDepthCap as every recursive issue
// walk is. The walk carries the columns it answers, so it joins no key back to issues.
func readRuleSubtrees(ctx context.Context, q queryer, roots []string) ([]*plannedIssue, error) {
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
		return nil, fmt.Errorf("read the issues below %s: %w", strings.Join(roots, ", "), err)
	}
	issues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*plannedIssue, error) {
		var issue plannedIssue
		err := row.Scan(&issue.key, &issue.title, &issue.status, &issue.parent, &issue.project, &issue.private)
		return &issue, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues below %s: %w", strings.Join(roots, ", "), err)
	}
	return issues, nil
}

// readRuleChain reads the issue key and each issue above it, key first, bounded by
// refs.IssueDepthCap, with a plain read. Its callers - a create with a parent and a move - read it
// under the deployment dependency lock (lockIssueDependencyWrite), which every move and every close
// of an issue of a project the rule holds in takes first too, so the chain and the closed issues
// of such projects in it stand until the caller commits. It answers [] for a key no row has.
func readRuleChain(ctx context.Context, q queryer, key string) ([]issueWriteRow, error) {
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

// closedUnderTheRule reports whether the closed first issue has a listed closed issue at or above it.
func closedUnderTheRule(chain []issueWriteRow, holds func(string) bool) bool {
	return len(chain) != 0 && chain[0].status == "done" && slices.ContainsFunc(chain, func(issue issueWriteRow) bool {
		return issue.status == "done" && holds(issue.project)
	})
}

// childrenOf is the children of each issue of issues, by parent, in the order of issues.
func childrenOf(issues []*plannedIssue) map[string][]*plannedIssue {
	children := map[string][]*plannedIssue{}
	for _, issue := range issues {
		if issue.parent != nil {
			children[*issue.parent] = append(children[*issue.parent], issue)
		}
	}
	return children
}

// openBelow is each open issue below the issue key over children (childrenOf) that holds the rule
// against its close: each open child, and below each closed child, the nearest open issues, the
// walk passing on below closed issues alone. It lists them in the order of a walk that takes each
// issue's children in their order.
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

// parentStatusConflictOf is the one check of a plan, which its caller runs before the plan's first
// write, with the owner lock of each step's issue held, and for a step that writes a status or a
// parent, the locks of its current and new parent too. It answers the conflict with R24 as rule
// holds it, or nil when the plan keeps it. It judges the state after every step: it reads each
// issue below the issues the plan closes or moves, and writes each step's status and parent over
// them.
//
//   - A step that closes an issue of a project the rule holds in conflicts with each open issue
//     below it (openBelow).
//   - A step that puts an issue under a new parent, while that issue or an issue below it is open,
//     conflicts with that parent when it is closed and it, or an issue above it, is a closed issue
//     of a project the rule holds in (closedUnderTheRule). It reads that chain plainly, under the
//     deployment dependency lock the move took first (readRuleChain).
//
// A step that reopens an issue conflicts with nothing: its write moves the closed issues above it
// (reopenAbove). A plan with no such step reads nothing. The rule judges every issue, an issue that
// caller, the one project the request's credential names (empty where it names none), cannot see
// included. The answer leaves out each such issue (seenConflictIssues).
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
			// A step's issue is one the caller writes, so it is no issue the caller cannot see.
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
	conflict.issues = seenConflictIssues(conflict.issues, caller)
	return conflict, nil
}

// seenConflictIssues is issues without each issue of a private project that caller, the one
// project the request's credential names, does not name (seenBy). The rule already judged every
// issue, so a conflict refuses the write even if its answer lists none.
// Every builder of a conflict answers through here (parentStatusConflictOf, createParentConflict).
func seenConflictIssues(issues []parentStatusConflictIssue, caller string) []parentStatusConflictIssue {
	return seenBy(caller, issues, func(issue parentStatusConflictIssue) (string, bool) { return issue.project, issue.private })
}

func seesAnswerProject(caller, project string, private bool) bool {
	return caller == "" || access.CredentialCovers(access.Credential{Listed: []string{caller}}, project, private)
}

// seenBy filters an answer by the named project scope. A caller with no named project scope
// sees every item. The rule checks all issues before the answer hides any of them.
func seenBy[T any](caller string, items []T, projectOf func(T) (string, bool)) []T {
	if caller == "" {
		return items
	}
	seen := make([]T, 0, len(items))
	for _, item := range items {
		if project, private := projectOf(item); seesAnswerProject(caller, project, private) {
			seen = append(seen, item)
		}
	}
	return seen
}

// createParentConflict is the conflict of a new issue, which is in triage and so open, with its
// parent: the parent is closed, and it or an issue above it is a closed issue of a project rule
// holds in. chain is the parent and the issues above it, parent first, which the create read
// plainly under the deployment dependency lock (readRuleChain).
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

// The relations of an issue that holds R24 against a write to the issue that the write judged.
const (
	// relationParent is the closed parent that a create or a move puts an open issue under.
	relationParent = "parent"
	// relationChild is an open child of an issue that a close closes.
	relationChild = "child"
	// relationDescendant is an open issue below a closed child of an issue that a close closes,
	// the nearest one on its path.
	relationDescendant = "descendant"
)

// parentStatusConflict is a write that R24 refuses, with each issue that holds the rule against
// it. writeHandlerError answers it 409 PARENT_STATUS_CONFLICT. The status-change route answers it
// with the entries of the steps that committed before it (statusChangeConflict).
type parentStatusConflict struct {
	issues []parentStatusConflictIssue
}

// parentStatusConflictIssue is an issue that holds R24 against a write, with its status as the
// write would leave it.
type parentStatusConflictIssue struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"`
	// Relation is what this issue is to the issue that the write judged: the closed parent it
	// would go under, an open child, or an open issue further below (relationParent,
	// relationChild, relationDescendant).
	Relation string `json:"relation"`
	// of is the key of the issue that the write judged. It is empty for the issue that a create
	// files, which has no key yet.
	of string
	// reason is why this issue holds the rule against that issue, as the error text says it.
	reason string
	// project is the project this issue belongs to, and private whether that project is private,
	// which decide whether the answer names this issue to the caller (seenConflictIssues).
	project string
	private bool
}

// parentStatusConflictBody is the 409 PARENT_STATUS_CONFLICT body.
type parentStatusConflictBody struct {
	Code   string                      `json:"code"`
	Error  string                      `json:"error"`
	Issues []parentStatusConflictIssue `json:"issues"`
}

// Error names each issue that holds the rule with its status, so a client that reads no issues
// still shows them. Each issue is a sentence of its own. For each closed parent it names, it says
// the two ways on.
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

// body is the conflict as writeHandlerError answers it.
func (conflict *parentStatusConflict) body(code string) parentStatusConflictBody {
	return parentStatusConflictBody{
		Code:   code,
		Error:  conflict.Error(),
		Issues: conflict.issues,
	}
}

// reopenAbove is what the reopen of a closed issue adds to its write while the rule holds in some
// project: each closed issue above the reopened one, of a project the rule holds in, moved to
// in_progress in the reopen's own transaction, as Dispatch's system actor. The walk passes over the
// issues above that it leaves, of any status and any project, so an issue of a project the rule
// does not hold in is never reopened, and a closed one does not end the walk. Each issue it moves
// gets what a reopen of it writes: its row's status and closed_at, the asks its close withdrew
// restored, its issue.updated, a child.status on its parent, and a comment that names the issue
// whose reopen moved it.
type reopenAbove struct {
	// cause is the issue whose reopen moves them.
	cause string
	// moves is each issue it moves, parent first.
	moves []reopenMove
}

// reopenMove is one issue that reopenAbove moves: the issue as the write read it under its owner
// lock, whether its project is private, which decides whether an answer names it
// (reopenedIssue), and its asks' restoration, planned before the write's first write.
type reopenMove struct {
	before   model.Issue
	private  bool
	restore  restoration
	restored []*model.Event
}

// reopenedIssue is one issue that a reopen's walk moved, as the answer of a status change names
// it (statusChangeRun.steps): the issue as the write left it, its last_seq before the write, and
// its project with whether that project is private, so that a caller whose credential names one
// project is told of it only where access.CredentialCovers covers it (seenBy).
type reopenedIssue struct {
	issue           model.Issue
	previousLastSeq int
	private         bool
}

type reopenedIssues []reopenedIssue

// appendEntries records the same visible issues in the live answer and the request's recovery point.
// During recovery the write batch supplies the event sequence; a finished write already has it.
func (moved reopenedIssues) appendEntries(entries []statusChangeEntry, caller string, seqOf func(string) int) []statusChangeEntry {
	for _, move := range moved {
		issue := move.issue
		if !seesAnswerProject(caller, issue.Project, move.private) {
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

func previewReopenAbove(ctx context.Context, tx pgx.Tx, writer issueWriter, rule ParentStatusRule, issue model.Issue) ([]statusChangeEntry, error) {
	above, err := refs.IssueAncestors(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	if rule.childReopenNeedsController(writer, issue, above) {
		if err := requireChildReopenController(projectStatusControllerMatches(ctx, tx, writer, issue.Project)); err != nil {
			return nil, err
		}
	}
	rows, err := readIssueWriteRows(ctx, tx, above)
	if err != nil {
		return nil, err
	}
	var entries []statusChangeEntry
	for row := range rule.ancestorsToReopen(above, rows) {
		if seesAnswerProject(writer.callerProject, row.project, row.private) {
			entries = append(entries, statusChangeEntry{Key: row.key, Status: "in_progress", Parent: row.parent, PreviousLastSeq: row.lastSeq})
		}
	}
	return entries, nil
}

// planReopenAbove plans reopenAbove for the reopen of cause, whose write holds the owner locks of
// cause and of each issue of chain, the issues above it, parent first (lockPatchOwnersAndParent).
// It reads each issue of chain under those locks and plans the move of each closed one of a
// project rule holds in: its asks' restoration, whose document work runs here, before the write's
// first write, as the reopen's own does (prepareRestoration, recordRestoredAsksTx).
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
		key := row.key
		before, err := s.loadIssue(documentCtx, tx, key)
		if err != nil {
			return reopenAbove{}, err
		}
		restore, err := s.prepareRestoration(documentCtx, tx, key, parentStatusRuleActor)
		if err != nil {
			return reopenAbove{}, err
		}
		restored, err := s.recordRestoredAsksTx(documentCtx, ledger, key, restore, parentStatusRuleActor)
		if err != nil {
			return reopenAbove{}, err
		}
		above.moves = append(above.moves, reopenMove{before: before, private: row.private, restore: restore, restored: restored})
	}
	return above, nil
}

// keys is the key of each issue the walk moves, parent first.
func (above reopenAbove) keys() []string {
	keys := make([]string, 0, len(above.moves))
	for _, move := range above.moves {
		keys = append(keys, move.before.Key)
	}
	return keys
}

// owners is each event owner the walk appends to: each issue it moves and that issue's parent.
func (above reopenAbove) owners() []*string {
	owners := make([]*string, 0, 2*len(above.moves))
	for _, move := range above.moves {
		owners = append(owners, &move.before.Key, move.before.Parent)
	}
	return owners
}

// restoredEvents is the events of the asks each issue's move restores, queued already.
func (above reopenAbove) restoredEvents() []*model.Event {
	var restored []*model.Event
	for _, move := range above.moves {
		restored = append(restored, move.restored...)
	}
	return restored
}

// queueReopenAboveEvents queues what each move writes after the reopened issue's own events:
// its issue.updated, which names the logins of its open asks as a reopen's does, the child.status
// on its parent, and the comment of Dispatch's system actor. It answers each issue it moved, as
// the write leaves it, with its last_seq before the write, the events it queued, and each
// comment's body as its row holds it, by issue, for the write to store their display trees after
// its commit. The last_seq of each moved issue is the one its own events reach, which the caller
// fills in once every event of the write is queued (appendedIssueLastSeq).
func (s *server) queueReopenAboveEvents(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, above reopenAbove,
) (reopenedIssues, []*model.Event, map[string]string, error) {
	var appended []*model.Event
	moved := make(reopenedIssues, 0, len(above.moves))
	comments := make(map[string]string, len(above.moves))
	for _, move := range above.moves {
		key := move.before.Key
		after, err := s.loadIssue(ctx, tx, key)
		if err != nil {
			return nil, nil, nil, err
		}
		payload, err := buildIssueWriteEventPayload(ctx, tx, move.before, after, issueChangedFields(move.before, after))
		if err != nil {
			return nil, nil, nil, err
		}
		updated, err := s.queueIssueChangeEvent(ledger, "issue.updated", parentStatusRuleActor, payload, events.IssueLoginsOf(key))
		if err != nil {
			return nil, nil, nil, err
		}
		appended = append(appended, updated)
		if after.Parent != nil {
			child, err := s.queueChildStatusEvent(ledger, parentStatusRuleActor, move.before.Status, after)
			if err != nil {
				return nil, nil, nil, err
			}
			appended = append(appended, child)
		}
		commented, stored, err := s.queueIssueComment(ctx, tx, ledger, key, parentStatusRuleActor, fmt.Sprintf(
			"Dispatch moved this issue from `%s` to `in_progress` in the write that reopened %s below it. %s",
			move.before.Status, issueBelowForComment(move.before.Project, above.cause), statusChangeRuleSentence))
		if err != nil {
			return nil, nil, nil, err
		}
		appended = append(appended, commented)
		comments[key] = stored
		moved = append(moved, reopenedIssue{issue: after, previousLastSeq: move.before.LastSeq, private: move.private})
	}
	return moved, appended, comments, nil
}

func issueBelowForComment(commentProject, key string) string {
	// Readers of this stored comment need not have access to the other project's issues.
	if legionProjectOf(key) != commentProject {
		return "an issue"
	}
	return key
}
