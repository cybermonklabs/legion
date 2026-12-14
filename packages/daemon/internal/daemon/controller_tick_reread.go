package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// applyControllerTick is one turn: it re-reads from Dispatch the issues anything is currently
// waiting on, and whether each blocker that holds an issue, or held one that has not started, has
// merged its work, and applies the tick carrying what it saw. The read runs here, before the fact,
// because every handler decides inside the fact's transaction and performs no I/O; the mirror
// handler writes the rows and the merges there, ahead of the two handlers that judge from them. So
// a blocker whose closing event the daemon never consumed, or whose work merged, is caught within
// one wake interval instead of standing until the next boot's listing or its close. The turn then
// queues a seed for each step resting on an issue of another project
// (queueBasisSeedsOfOtherProjects), whose events the daemon never hears.
func (w *workflowRuntime) applyControllerTick(ctx context.Context, at time.Time) {
	eventID := fmt.Sprintf("controller-tick:%s:%s:%d", w.dispatchProject, w.bootID, at.UnixNano())
	observed, merges := w.observeWaitedOn(ctx)
	fact := intake.ControllerTick{Observed: observed, Merges: merges}
	if _, err := intake.ApplyFact(ctx, w.pool, "controller", eventID, fact, w.handlers...); err != nil {
		w.log.Warn("apply the controller wake tick failed", "error", err)
	}
	w.queueBasisSeedsOfOtherProjects(ctx)
}

// observeWaitedOn is what Dispatch says now about the issues this daemon is holding something
// back for, and about the children of every issue whose phases have started or whose first phase
// waits on its children, and the turn's read of each blocker's merge (readMerges). It is empty on
// a turn where nothing waits and no such issue stands — nothing read from Dispatch at all — and
// empty is the tick exactly as it has always been. Each todo it reads of a closed member past
// that member's record carries the source the turn read for it (sourceTodoReadings).
//
// A failed read never costs the turn: it is logged and the tick is applied with whatever was
// read, since the tick is also the controller's daily-report wake and the only wake a tree
// waiting on a refused root claim gets.
func (w *workflowRuntime) observeWaitedOn(ctx context.Context) ([]intake.IssueStatus, []record.BlockerMerge) {
	keys, parents, stored, recorded, err := w.waitedOn(ctx)
	if err != nil {
		w.log.Warn("the controller tick's read of what this project waits on failed", "error", err)
		return nil, nil
	}
	if len(keys) == 0 && len(parents) == 0 {
		return nil, nil
	}
	readings := make(map[string]intake.DispatchIssue)
	issues := make(map[string]dispatch.Issue)
	observed := w.sourceTodoReadings(ctx, w.readObserved(ctx, keys, parents, readings, issues), readings)
	return observed, w.readMerges(ctx, stored, recorded, issues, observed)
}

// waitedOn is the distinct keys of everything this daemon holds something back for, in one short
// read-only transaction: blockers.WaitedOn's selection of the keys, of the parents whose
// Dispatch children the turn reads, among them every issue whose own first phase the
// children-first rule can hold (record.ChildrenFirstCandidates), and of the blockers whose merge
// it reads, with the merge read the store holds of each and the pull requests the record holds of
// each (record.Store.PullRequestSetsOf). It judges under the daemon's own rule, and the clock it
// hands over decides nothing there; it is the runtime's own (clockNow), the one every other
// judgement of this runtime reads.
func (w *workflowRuntime) waitedOn(ctx context.Context) ([]string, []string, []record.BlockerMerge, map[string][]record.PullRequest, error) {
	var keys, parents []string
	var merges []record.BlockerMerge
	var recorded map[string][]record.PullRequest
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if keys, parents, merges, err = blockers.WaitedOn(ctx, tx, w.records, w.dispatchProject, w.gatedSteps, w.clockNow()); err != nil || len(merges) == 0 {
			return err
		}
		blocking := make([]string, len(merges))
		for i, merge := range merges {
			blocking[i] = merge.Issue
		}
		recorded, err = w.records.PullRequestSetsOf(ctx, tx, blocking)
		return err
	})
	return keys, parents, merges, recorded, err
}

// readObserved is Dispatch's answer for keys and for the children of parents, in every project:
// readWaited's reads, then a list of each parent's children in every project, which reads singly
// each child of another project that readWaited did not read already (readBlocker). Dispatch takes
// a parent of any project, and the project's listing names no issue of another, so the list of
// the parent's own children (dispatch.Client.ListChildren, one request for each parent) is the one
// read that shows such a child; its summary names no project, which the child's single read does,
// so the mirror row it writes is the child's own project's (blockers.Mirror.put). A child of this
// project in that list is left to readWaited, which reads it from the project's listing. A child
// of another project reaches the daemon so within one wake interval, and so do its close, its move
// to icebox and its move to another parent, since every such child the mirror holds open under a
// started parent is also among keys (waitedOn) and read singly there. A child the list shows done
// or in icebox and the mirror already holds closed (closedInMirror) holds nothing and is not read
// again: its parent can stand for days while the list keeps naming it. Its reopening shows in the
// list, and it is read at that tick.
//
// A list that fails is logged, one warning for each parent it names, and leaves out what it would
// have read: the rest of the turn goes on, and the row of a child left out keeps the last thing
// Dispatch said about it. Every todo the turn reads is kept in readings as the whole reading
// (readWaited, readBlocker), for the turn's read of its source (sourceTodoReadings), and every
// issue it reads singly is kept in issues, for the turn's read of its merge (readMerges).
func (w *workflowRuntime) readObserved(ctx context.Context, keys, parents []string, readings map[string]intake.DispatchIssue,
	issues map[string]dispatch.Issue,
) []intake.IssueStatus {
	observed := w.readWaited(ctx, keys, parents, readings, issues)
	if len(parents) == 0 {
		return observed
	}
	read := make(map[string]struct{}, len(observed))
	for _, status := range observed {
		read[status.Key] = struct{}{}
	}
	var listed []dispatch.IssueSummary
	for _, parent := range parents {
		children, err := w.dispatch.ListChildren(ctx, parent)
		if err != nil {
			w.log.Warn("the controller tick's read of an issue's children in every project failed", "parent", parent, "error", err)
			continue
		}
		for _, child := range children {
			if _, already := read[child.Key]; already || blockers.OwnKey(w.dispatchProject, child.Key) {
				continue
			}
			read[child.Key] = struct{}{}
			listed = append(listed, child)
		}
	}
	closed := w.closedInMirror(ctx, listed)
	for _, child := range listed {
		if _, held := closed[child.Key]; held {
			continue
		}
		if status, ok := w.readBlocker(ctx, child.Key, readings, issues); ok {
			observed = append(observed, status)
		}
	}
	return observed
}

// closedInMirror is each of listed that the list shows closed, done or in icebox, under the same
// parent the mirror holds it under, and that the mirror already holds closed too (record.ChildOpen
// of a child no record holds), read in one short read-only transaction. A closed child moved under
// another parent is read again, so its row takes the parent the list shows. A read that fails is
// logged and answers none, so every child is read as before.
func (w *workflowRuntime) closedInMirror(ctx context.Context, listed []dispatch.IssueSummary) map[string]struct{} {
	parents := make(map[string]string, len(listed))
	var keys []string
	for _, child := range listed {
		if !record.ChildOpen(record.DispatchIssueRow{Status: child.Status}, nil) {
			keys = append(keys, child.Key)
			parents[child.Key] = ""
			if child.Parent != nil {
				parents[child.Key] = *child.Parent
			}
		}
	}
	if len(keys) == 0 {
		return nil
	}
	var rows []record.DispatchIssueRow
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = w.records.DispatchIssuesOf(ctx, tx, keys)
		return err
	}); err != nil {
		w.log.Warn("the controller tick could not read the mirror of the closed children of another project it lists; it reads each of them", "error", err)
		return nil
	}
	closed := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if !record.ChildOpen(row, nil) && row.Parent == parents[row.Key] {
			closed[row.Key] = struct{}{}
		}
	}
	return closed
}

// readWaited is Dispatch's answer for keys and for the children of parents of this project, read
// by the plan blockers.ReadPlan gives. Where no parent stands, it is one read of the issue's row
// (IssueRow) for each key while they number blockers.ReadFanout or fewer; above that it is one
// whole-project listing, whose every summary is taken — it is one request for all of them, and a
// summary of a key not asked for is a reading of Dispatch like any other, which changes a value
// only where the copy holds it from an older reading or from none (record.Store.PutDispatchIssue).
// A key of another project is read one at a time in every branch, since the listing is of this
// daemon's project alone and names no issue of another.
//
// The children of parents of this project are read from the listing, which names an issue's
// children (dispatch.IssueSummary.Parent). Above the bound the listing takes them with every other
// summary. At or below it, where some parent stands, the turn lists the project once and takes the
// summary of each key of this project it waits on and of each issue whose parent is one of
// parents (blockers.Taken). The listing already holds every key of this project, with the fields a
// single read gives (blockers.Observed), so the turn reads none of them singly as well: that would
// repeat up to blockers.ReadFanout requests on nearly every turn of a project at work. A child
// filed and not released reaches the daemon so within one wake interval, and so does its close,
// its move to icebox and its move to another parent, since every child the mirror already holds
// under a started parent is among keys (waitedOn). That branch takes the keys and the children
// alone, not the whole listing, so a turn writes the mirror rows of what it waits on and of those
// children and no others.
//
// This turn is the only reader of a foreign key for the mirror: the consumer decodes an event whose
// subject key is another project's to no fact, or, where admission's rank read watches the key, to
// a rank input that writes no mirror row (intake.ForeignIssue), so a foreign blocker's close
// reaches the mirror only at the daemon's next turn: the first turn comes about a minute after the
// runtime starts (firstControllerTick), then one every controller_wake_interval_seconds, so the
// close arrives at most one interval after it, and a link to a foreign issue already done counts
// as unfinished until that turn too (blockers.Unfinished). The cost is one request per
// foreign key, sequential, on the wake path and outside the tick's transaction: it is zero for a
// project waiting on its own issues alone, and begins with the first foreign link.
//
// A key whose read fails is logged and left out, and so is one Dispatch no longer serves, which
// is no error at all: the rest of the turn goes on with what was read, and the row of a key left
// out keeps the last thing Dispatch said about it. A listing that fails is logged and leaves out
// what it would have read: above the bound the turn goes on with nothing read, and where a parent
// stands it leaves out the children of parents, and the turn reads this project's keys one at a
// time instead, as it reads them where no parent stands.
func (w *workflowRuntime) readWaited(ctx context.Context, keys, parents []string, readings map[string]intake.DispatchIssue,
	issues map[string]dispatch.Issue,
) []intake.IssueStatus {
	listProject, all, single := blockers.ReadPlan(w.dispatchProject, keys, parents)
	if all {
		summaries, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
		if err != nil {
			w.log.Warn("the controller tick's re-read of the project's issues failed", "blockers", len(keys), "error", err)
			return nil
		}
		observed := make([]intake.IssueStatus, 0, len(summaries)+len(single))
		for _, summary := range summaries {
			observed = append(observed, w.observedSummary(summary, readings))
		}
		return w.readSingly(ctx, observed, single, readings, issues)
	}
	observed := w.readSingly(ctx, make([]intake.IssueStatus, 0, len(keys)), single, readings, issues)
	if !listProject {
		return observed
	}
	summaries, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
	if err != nil {
		w.log.Warn("the controller tick's read of the children of the issues whose phases have started failed", "parents", len(parents), "error", err)
		var own []string
		for _, key := range keys {
			if blockers.OwnKey(w.dispatchProject, key) {
				own = append(own, key)
			}
		}
		return w.readSingly(ctx, observed, own, readings, issues)
	}
	for _, summary := range summaries {
		if blockers.Taken(w.dispatchProject, summary, keys, parents) {
			observed = append(observed, w.observedSummary(summary, readings))
		}
	}
	return observed
}

// observedSummary is summary, one of the project's listing, as the turn's observation
// (blockers.Observed). Where it shows todo, readings keeps the whole summary as a fact
// (intake.ListedIssue), for the turn's read of its source (sourceTodoReadings).
func (w *workflowRuntime) observedSummary(summary dispatch.IssueSummary, readings map[string]intake.DispatchIssue) intake.IssueStatus {
	if summary.Status == "todo" {
		readings[summary.Key] = intake.ListedIssue(summary)
	}
	return blockers.Observed(w.dispatchProject, summary)
}

// readSingly is observed with the answer of each of keys read one at a time (readBlocker) after
// it, a key whose read fails or that Dispatch no longer serves left out.
func (w *workflowRuntime) readSingly(ctx context.Context, observed []intake.IssueStatus, keys []string, readings map[string]intake.DispatchIssue,
	issues map[string]dispatch.Issue,
) []intake.IssueStatus {
	for _, key := range keys {
		if status, read := w.readBlocker(ctx, key, readings, issues); read {
			observed = append(observed, status)
		}
	}
	return observed
}

// readBlocker is one key read singly, and whether Dispatch answered for it. The observation
// carries all five values the copy holds of an issue — its status, its parent, its blockers, its
// labels and its rank — and the project Dispatch names on the issue, the one read that answers
// it, so the row of a blocker outside this project is that project's rather than this daemon's
// (blockers.Mirror.put).
//
// An answer that names no project at all is left out as a failed read is, and logged the same
// way: its row would be written under the empty project, which drops it out of every project's
// read, and leaving it out keeps the row as the last answer that named one left it. The key's
// own prefix decides which keys the turn reads singly (blockers.ReadPlan, blockers.OwnKey); the
// project a mirror row carries is the one this read saw on the issue. An answer that shows todo is
// kept in readings as the whole read (intake.ObservedIssue), for the turn's read of its source
// (sourceTodoReadings). Every answer it keeps is kept in issues too, for the turn's read of the
// blocker's merge, which takes its pull request and links from it rather than read the issue
// again (readMerges).
func (w *workflowRuntime) readBlocker(ctx context.Context, key string, readings map[string]intake.DispatchIssue,
	issues map[string]dispatch.Issue,
) (intake.IssueStatus, bool) {
	issue, err := w.dispatch.IssueRow(ctx, key)
	if err != nil {
		if dispatch.Missing(err) {
			w.log.Info("the controller tick re-read a blocker Dispatch no longer serves", "issue", key)
			return intake.IssueStatus{}, false
		}
		w.log.Warn("the controller tick's re-read of a blocker failed", "issue", key, "error", err)
		return intake.IssueStatus{}, false
	}
	parent := ""
	if issue.Parent != nil {
		parent = *issue.Parent
	}
	if issue.Project == "" {
		w.log.Warn("the controller tick re-read a blocker whose answer names no project", "issue", key)
		return intake.IssueStatus{}, false
	}
	issues[key] = issue
	if issue.Status == "todo" {
		readings[key] = intake.ObservedIssue(issue)
	}
	return intake.IssueStatus{Key: key, Project: issue.Project, Status: issue.Status, Blockers: issue.BlockedBy,
		Seq: issue.LastSeq, ClaimedBy: issue.Claim.Holder(), ClaimKnown: !issue.ClaimUnread, Parent: parent,
		Labels: issue.Labels, Rank: issue.Rank}, true
}

// sourceTodoReadings is observed with the source of each reading that shows todo of a closed
// member past that member's record (record.ClosedMemberTodo): the whole reading, as readings kept
// it, and the newest status change of the issue's Dispatch event log at or below the reading's
// sequence (intake.NewestStatusChange), read here, outside any intake transaction
// (intake.TodoSource). Each such issue gets one log read for the reading, and no other reading gets
// one. The workflow judges each source again in the tick's own transaction (workflow's
// keepStaleTodo). It can record the reading with committed done kept only if the newest status
// change is already applied, or an exact identity proves the issue's own stale next-change write.
//
// The read is of the issue's whole log, from sequence 0 through its current end, paged by the
// client (dispatch.Client.EventsAfter), unlike the boot listing's read after the record's applied
// sequence (listedWrite). The newest change at or below the reading can be one the record has
// applied already, a todo it took with its committed done kept and a comment after it raised the
// reading's sequence, and a read after the record's sequence would never see that change. The
// reading's sequence bounds which change answers (NewestStatusChange), never the network read.
//
// A reading of an issue the daemon does not record, or of a record the rule does not name, carries
// no source. So does one whose records or log the turn could not read, which is logged: the
// mirror's todo then holds the member's parent (record.ChildOpen), and the next turn reads again.
func (w *workflowRuntime) sourceTodoReadings(ctx context.Context, observed []intake.IssueStatus, readings map[string]intake.DispatchIssue) []intake.IssueStatus {
	if len(readings) == 0 {
		return observed
	}
	var issues []record.Issue
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issues, err = w.records.IssuesOf(ctx, tx, w.dispatchProject, slices.Sorted(maps.Keys(readings)))
		return err
	}); err != nil {
		w.log.Warn("the controller tick could not read the records behind the todos it read; each closed member's newer todo holds its parent", "error", err)
		return observed
	}
	recorded := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		recorded[issue.Key] = issue
	}
	for i := range observed {
		status := &observed[i]
		reading, kept := readings[status.Key]
		issue, held := recorded[status.Key]
		if !kept || !held || reading.Seq != status.Seq || !record.ClosedMemberTodo(issue, status.Status, status.Seq) {
			continue
		}
		// One read for the issue on this turn, whatever else of the turn names it.
		delete(readings, status.Key)
		events, err := w.dispatch.EventsAfter(ctx, issue.Key, 0)
		var source *intake.TodoSource
		if err == nil {
			source, err = w.todoReadingSource(reading, issue.LastDispatchSeq, events)
		}
		if err != nil {
			w.log.Warn("the controller tick could not read the event log behind a closed member's newer todo; the todo holds its parent",
				"issue", issue.Key, "seq", status.Seq, "error", err)
			continue
		}
		status.Source = source
	}
	return observed
}

// todoReadingSource answers the source of reading: the newest status change of the issue's event
// log at or below reading.Seq (intake.NewestStatusChange). A listing's reading takes the links of
// the newest event in (after, reading.Seq] that names them, decoded by the live decoder
// (intake.DecodeDispatchEvent), and keeps them unknown where none does; a single-issue reading
// keeps its own links. Decoding grants no actor or movement authority. It returns an error, and
// the reading then carries no source, where the log ends before reading.Seq, where an event in
// that range cannot be decoded or names links that cannot be read, and where the log's status at
// reading.Seq is not the reading's status.
func (w *workflowRuntime) todoReadingSource(reading intake.DispatchIssue, after int64, events []json.RawMessage) (*intake.TodoSource, error) {
	change, err := intake.NewestStatusChange(events, reading.Seq)
	if err != nil {
		return nil, err
	}
	detailLinks := reading.LinksKnown
	var reached int64
	var status string
	for _, raw := range events {
		var mark struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &mark); err != nil {
			return nil, err
		}
		reached = mark.Seq
		if mark.Seq > reading.Seq {
			break
		}
		if mark.Seq <= after && (change == nil || mark.Seq != change.Seq) {
			continue
		}
		decoded, unread, err := intake.DecodeDispatchEvent(w.dispatchProject, reading.Key, raw)
		if err != nil {
			return nil, err
		}
		if mark.Seq > after && slices.ContainsFunc(unread, func(field string) bool { return strings.HasPrefix(field, intake.UnreadExternalLinksPrefix) }) {
			return nil, fmt.Errorf("the event of %s at %d names unreadable links", reading.Key, mark.Seq)
		}
		if fact, ok := decoded.(intake.DispatchIssue); ok {
			status = fact.Status
			if mark.Seq > after && fact.LinksKnown && !detailLinks {
				reading.Links, reading.LinksKnown = fact.Links, true
			}
		}
	}
	if reached < reading.Seq {
		return nil, fmt.Errorf("the event log of %s ends at %d, before its reading at %d", reading.Key, reached, reading.Seq)
	}
	if status != "" && status != reading.Status {
		return nil, fmt.Errorf("the bounded event log of %s shows %s, not the reading's %s", reading.Key, status, reading.Status)
	}
	return &intake.TodoSource{Reading: reading, LinksAfter: after, Change: change}, nil
}
