package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// applyControllerTick is one turn: it re-reads from Dispatch the issues anything is currently
// waiting on and applies the tick carrying what it saw. The read runs here, before the fact,
// because every handler decides inside the fact's transaction and performs no I/O; the mirror
// handler writes the rows there, ahead of the two handlers that judge from them. So a blocker
// whose closing event the daemon never consumed is caught within one wake interval instead of
// standing until the next boot's listing. The tick also lists each parent's children in every
// project and queues a seed for each step resting on an issue of another project.
//
// Foreign reads are logged after the fact so the line records what the copy took from Dispatch.
func (w *workflowRuntime) applyControllerTick(ctx context.Context, at time.Time) {
	eventID := fmt.Sprintf("controller-tick:%s:%s:%d", w.dispatchProject, w.bootID, at.UnixNano())
	observed, foreign := w.observeWaitedOn(ctx)
	fact := intake.ControllerTick{Observed: observed}
	result, err := intake.ApplyFact(ctx, w.pool, "controller", eventID, fact, w.handlers...)
	if err != nil {
		w.log.Warn("apply the controller wake tick failed", "error", err)
	}
	for _, read := range foreign {
		w.logForeignRead(read, err == nil, slices.Contains(result.CopyChanged, read.key))
	}
	w.queueBasisSeedsOfOtherProjects(ctx)
}

// foreignRead is one turn's read of a key of another project and what the turn knew of the key
// before it, for the one line the turn writes of that read (logForeignRead).
type foreignRead struct {
	key string
	// waiting is the issues of this project that wait on key, sorted, as the judgement waitedOn
	// reads names them (blockers.Blocked); empty for a key the turn reads for another reason.
	waiting []string
	// copied is the copy's row of key before the turn, nil where the copy held none.
	copied *record.DispatchIssueRow
	// reading is what Dispatch served, where err is nil; err is why the read failed (readBlocker).
	reading intake.IssueStatus
	err     error
}

// logForeignRead writes, at info, the one line of a turn's read of a key of another project, once
// the tick carrying the reading is applied (written) or its apply failed: the key, the issues
// waiting on it, what Dispatch served (the reading's status and sequence, the issue's own
// last_seq) or why the read failed, and copy, what the copy did with the reading as the mirror
// reported it (changed, intake.Result.CopyChanged): applied where the reading changed the copy's
// row, kept where it changed nothing of it, read failed, or not written where the apply failed.
// With kept and read failed the line names the row the copy held before the turn, left out where
// it held no row.
func (w *workflowRuntime) logForeignRead(read foreignRead, written, changed bool) {
	attrs := []any{"blocker", read.key, "waiting", read.waiting}
	if read.err != nil {
		attrs = append(attrs, "error", read.err, "copy", "read failed")
		if read.copied != nil {
			attrs = append(attrs, "copy_status", read.copied.Status, "copy_seq", read.copied.Seq)
		}
	} else {
		attrs = append(attrs, "served_status", read.reading.Status, "served_seq", read.reading.Seq)
		switch {
		case !written:
			attrs = append(attrs, "copy", "not written")
		case !changed:
			attrs = append(attrs, "copy", "kept")
			if read.copied != nil {
				attrs = append(attrs, "copy_status", read.copied.Status, "copy_seq", read.copied.Seq)
			}
		default:
			attrs = append(attrs, "copy", "applied")
		}
	}
	w.log.Info("the controller tick re-read a blocker of another project", attrs...)
}

// observeWaitedOn is what Dispatch says now about the issues this daemon is holding something
// back for and about the children of parents in Legion's work. The returned foreign reads
// carry the details the tick logs after it applies the fact.
//
// A failed read never costs the turn: it is logged and the tick is applied with whatever was
// read, since the tick is also the controller's daily-report wake and the only wake a tree
// waiting on a refused root claim gets.
func (w *workflowRuntime) observeWaitedOn(ctx context.Context) ([]intake.IssueStatus, []foreignRead) {
	waiting, err := w.waitedOn(ctx)
	if err != nil {
		w.log.Warn("the controller tick's read of what this project waits on failed", "error", err)
		return nil, nil
	}
	if len(waiting.keys) == 0 && len(waiting.parents) == 0 {
		return nil, nil
	}
	return w.readObserved(ctx, waiting)
}

type waitingSet struct {
	keys, parents []string
	foreign       map[string]foreignRead
}

// waitedOn reads the admission judgement and the foreign blocker log's context in one transaction.
func (w *workflowRuntime) waitedOn(ctx context.Context) (waitingSet, error) {
	var waiting waitingSet
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		keys, parents, blocked, err := blockers.WaitedOn(ctx, tx, w.records, w.dispatchProject, w.gatedSteps)
		if err != nil {
			return err
		}
		waiting.keys, waiting.parents = keys, parents
		waiting.foreign, err = w.foreignReads(ctx, tx, keys, blocked)
		return err
	})
	return waiting, err
}

// foreignReads records which issues wait on each foreign key and what the copy held before the tick.
func (w *workflowRuntime) foreignReads(ctx context.Context, tx pgx.Tx, keys []string, blocked []record.BlockedIssue) (map[string]foreignRead, error) {
	foreignKeys := blockers.ForeignKeys(w.dispatchProject, keys)
	if len(foreignKeys) == 0 {
		return nil, nil
	}
	reads := make(map[string]foreignRead, len(foreignKeys))
	for _, key := range foreignKeys {
		reads[key] = foreignRead{key: key, waiting: []string{}}
	}
	for _, wait := range blocked {
		for _, blocker := range wait.BlockedBy {
			if read, named := reads[blocker]; named {
				read.waiting = append(read.waiting, wait.Issue)
				reads[blocker] = read
			}
		}
	}
	rows, err := w.records.DispatchIssuesOf(ctx, tx, foreignKeys)
	if err != nil {
		return nil, fmt.Errorf("read the copy's rows of the keys of other projects: %w", err)
	}
	for _, row := range rows {
		if read, asked := reads[row.Key]; asked {
			read.copied = &row
			reads[row.Key] = read
		}
	}
	return reads, nil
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
// Dispatch said about it.
func (w *workflowRuntime) readObserved(ctx context.Context, waiting waitingSet) ([]intake.IssueStatus, []foreignRead) {
	observed, reads := w.readWaited(ctx, waiting)
	if len(waiting.parents) == 0 {
		return observed, reads
	}
	read := make(map[string]struct{}, len(observed))
	for _, status := range observed {
		read[status.Key] = struct{}{}
	}
	var listed []dispatch.IssueSummary
	for _, parent := range waiting.parents {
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
		status, err := w.readBlocker(ctx, child.Key)
		reads = append(reads, foreignRead{key: child.Key, waiting: []string{}, reading: status, err: err})
		if err == nil {
			observed = append(observed, status)
		}
	}
	return observed, reads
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
// This turn is the only reader of a foreign key: an event whose subject key is another project's
// is dropped undecoded (intake.decodeDispatchFact), so a foreign blocker's close reaches the
// daemon only at its next turn: the first turn comes about a minute after the runtime starts
// (firstControllerTick), then one every controller_wake_interval_seconds, so the close arrives at
// most one interval after it, and a link to a foreign issue already done counts as unfinished
// until that turn too (blockers.Unfinished). The cost is one request per
// foreign key, sequential, on the wake path and outside the tick's transaction: it is zero for a
// project waiting on its own issues alone, and begins with the first foreign link. So each read
// of a foreign key leaves one line at info, failed or not (logForeignRead): no event of such a key
// reaches the daemon, so that line is the one record of the read, of what Dispatch served and of
// what the copy did with it. A key of this project has its events besides, and its read logs only
// where it fails.
//
// A key whose read fails is left out, and so is one Dispatch no longer serves, which is no error
// at all: the rest of the turn goes on with what was read, and the row of a key left out keeps
// the last thing Dispatch said about it. Such a read of a key of this project is logged here
// (logBlockerFailure); every read of a key of another project, one of foreign (waitedOn), is
// returned instead, failed or not, in the order the turn made them, for its line. A listing that
// fails is logged and leaves out what it would have read: above the bound the turn goes on with
// nothing read, and where a parent stands it leaves out the children of parents, and the turn
// reads this project's keys one at a time instead, as it reads them where no parent stands.
func (w *workflowRuntime) readWaited(ctx context.Context, waiting waitingSet) ([]intake.IssueStatus, []foreignRead) {
	var observed []intake.IssueStatus
	var reads []foreignRead
	// readSingly is one key read alone (readBlocker): Dispatch's answer joins observed, the read of
	// a key of another project joins reads with the answer or the failure, and a failed read of a
	// key of this project is logged.
	readSingly := func(key string) {
		status, err := w.readBlocker(ctx, key)
		if read, other := waiting.foreign[key]; other {
			read.reading, read.err = status, err
			reads = append(reads, read)
		} else if err != nil {
			w.logBlockerFailure(key, err)
		}
		if err == nil {
			observed = append(observed, status)
		}
	}
	list, all, single := blockers.ReadPlan(w.dispatchProject, waiting.keys, waiting.parents)
	if all {
		summaries, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
		if err != nil {
			w.log.Warn("the controller tick's re-read of the project's issues failed", "blockers", len(waiting.keys), "error", err)
			return nil, nil
		}
		observed = make([]intake.IssueStatus, 0, len(summaries)+len(single))
		for _, summary := range summaries {
			observed = append(observed, blockers.Observed(w.dispatchProject, summary))
		}
		for _, key := range single {
			readSingly(key)
		}
		return observed, reads
	}
	for _, key := range single {
		readSingly(key)
	}
	if !list {
		return observed, reads
	}
	summaries, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
	if err != nil {
		w.log.Warn("the controller tick's read of the children of the issues whose phases have started failed", "parents", len(waiting.parents), "error", err)
		for _, key := range waiting.keys {
			if blockers.OwnKey(w.dispatchProject, key) {
				readSingly(key)
			}
		}
		return observed, reads
	}
	for _, summary := range summaries {
		if blockers.Taken(w.dispatchProject, summary, waiting.keys, waiting.parents) {
			observed = append(observed, blockers.Observed(w.dispatchProject, summary))
		}
	}
	return observed, reads
}

// readBlocker is one key read singly: Dispatch's answer for it, or why there is none. The
// observation carries all five values the copy holds of an issue — its status, its parent, its
// blockers, its labels and its rank — and the project Dispatch names on the issue, the one read
// that answers it, so the row of a blocker outside this project is that project's rather than this
// daemon's (blockers.Mirror.put).
//
// Why there is none is the request's error, which for a key Dispatch no longer serves says so and
// still answers dispatch.Missing, or errNoProject for an answer that names no project at all: its
// row would be written under the empty project, which drops it out of every project's read, and
// leaving it out as a failed read is keeps the row as the last answer that named one left it. The
// caller logs the reason (logBlockerFailure, logForeignRead). The key's own prefix decides which
// keys the turn reads singly (blockers.ReadPlan and blockers.OwnKey); the project a mirror row carries is the one this
// read saw on the issue.
func (w *workflowRuntime) readBlocker(ctx context.Context, key string) (intake.IssueStatus, error) {
	issue, err := w.dispatch.IssueRow(ctx, key)
	if dispatch.Missing(err) {
		return intake.IssueStatus{}, fmt.Errorf("Dispatch no longer serves it: %w", err)
	}
	if err != nil {
		return intake.IssueStatus{}, err
	}
	reading, ok := intake.ReadingOf(key, issue)
	if !ok {
		return intake.IssueStatus{}, errNoProject
	}
	return reading, nil
}

// errNoProject is readBlocker's reason for an answer that names no project.
var errNoProject = errors.New("Dispatch's answer names no project")

// logBlockerFailure logs a failed read of a key of this project: a key Dispatch no longer serves
// at info, since that is no error at all, and a failed request or an answer that names no project
// as a warning.
func (w *workflowRuntime) logBlockerFailure(key string, err error) {
	switch {
	case dispatch.Missing(err):
		w.log.Info("the controller tick re-read a blocker Dispatch no longer serves", "issue", key)
	case errors.Is(err, errNoProject):
		w.log.Warn("the controller tick re-read a blocker whose answer names no project", "issue", key)
	default:
		w.log.Warn("the controller tick's re-read of a blocker failed", "issue", key, "error", err)
	}
}
