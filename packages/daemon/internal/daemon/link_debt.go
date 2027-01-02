package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const linkDebtPassLine = "workflow: the link debt pass read the links of the issues Dispatch's current rows show"

type linkDebtPass struct {
	selected, paid, held, freed, behind, stale, missing, left int
	yielded                                                   bool
	elapsed                                                   time.Duration
}

func (w *workflowRuntime) nativeLinkIssue(key string) bool {
	return w.taskIssues != nil && claim.KeyOfProject(w.dispatchProject, key)
}

func (w *workflowRuntime) wakeLinkDebt() { wake(w.linkDebtWake) }

func (w *workflowRuntime) noteLinkDebt(ctx context.Context, key string, seq int64) error {
	if !w.nativeLinkIssue(key) || seq <= 0 {
		return nil
	}
	var raised bool
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		raised, err = w.records.NoteLinksOwed(ctx, tx, key, seq)
		return err
	})
	if err == nil && raised {
		w.wakeLinkDebt()
	}
	return err
}

func (w *workflowRuntime) noteReadLinksOwed(ctx context.Context, reads map[string]dispatch.Issue) error {
	revisions := make(map[string]int64, len(reads))
	for key, read := range reads {
		if w.nativeLinkIssue(key) && read.Key == key && read.Project == w.dispatchProject {
			revisions[key] = read.LastSeq
		}
	}
	return w.noteListedLinkRevisions(ctx, revisions)
}

func (w *workflowRuntime) noteListedLinksOwed(ctx context.Context, listed []dispatch.IssueSummary) error {
	revisions := make(map[string]int64, len(listed))
	for _, issue := range listed {
		if w.nativeLinkIssue(issue.Key) && issue.LastSeq > revisions[issue.Key] {
			revisions[issue.Key] = issue.LastSeq
		}
	}
	return w.noteListedLinkRevisions(ctx, revisions)
}

func (w *workflowRuntime) noteListedLinkRevisions(ctx context.Context, revisions map[string]int64) error {
	if len(revisions) == 0 {
		return nil
	}
	raised, err := w.records.NoteListedLinksOwed(ctx, w.pool, w.dispatchProject, revisions)
	if raised != 0 {
		w.wakeLinkDebt()
	}
	return err
}

func (w *workflowRuntime) payLinkDebt(ctx context.Context, timer bool) (pass linkDebtPass) {
	if w.taskIssues == nil {
		return pass
	}
	start := time.Now()
	defer func() {
		pass.elapsed = time.Since(start)
		w.log.Info(linkDebtPassLine, "selected", pass.selected, "paid", pass.paid, "held", pass.held,
			"freed", pass.freed, "behind", pass.behind, "stale", pass.stale, "missing", pass.missing,
			"left", pass.left, "yielded", pass.yielded, "elapsed", pass.elapsed)
	}()
	w.linkDebtYielded = false
	if timer || w.linkDebtFailed == nil {
		w.linkDebtFailed = make(map[string]int64)
	}
	owed, err := store.ReadOnly(ctx, w.pool, "read outstanding pull request link revisions", func(ctx context.Context, tx pgx.Tx) ([]record.OwedLinks, error) {
		return w.records.LinksOwed(ctx, tx, w.dispatchProject)
	})
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("workflow: could not read outstanding pull request link revisions", "error", err)
		}
		return pass
	}
	pass.selected = len(owed)
	if w.linkDebtAfter != "" {
		at, found := slices.BinarySearchFunc(owed, w.linkDebtAfter, func(one record.OwedLinks, key string) int {
			return strings.Compare(one.Key, key)
		})
		if found {
			at++
		}
		owed = slices.Concat(owed[at:], owed[:at])
	}
	for at, item := range owed {
		if ctx.Err() != nil {
			pass.left = len(owed) - at
			return pass
		}
		if !w.nativeLinkIssue(item.Key) || w.linkDebtFailed[item.Key] >= item.Through {
			continue
		}
		w.linkDebtAfter = item.Key
		if w.payIssueLinks(ctx, item, &pass) {
			pass.left = len(owed) - at
			return pass
		}
		if len(w.issueReconcileWake) != 0 && at+1 < len(owed) {
			w.linkDebtYielded, pass.yielded = true, true
			pass.left = len(owed) - at - 1
			return pass
		}
	}
	w.linkDebtAfter = ""
	return pass
}

func (w *workflowRuntime) payIssueLinks(ctx context.Context, item record.OwedLinks, pass *linkDebtPass) (stop bool) {
	result, readFailed, err := w.readOwnLinks(ctx, item)
	if err == nil && len(result.Held)+len(result.Freed) != 0 {
		pass.held += len(result.Held)
		pass.freed += len(result.Freed)
		seen := make(map[string]bool)
		retry := len(result.Freed) != 0
		for _, link := range result.Held {
			holder := link.Issue
			if seen[holder] || !w.nativeLinkIssue(holder) {
				continue
			}
			seen[holder] = true
			local, err := w.recordOf(ctx, holder)
			if err != nil || local == nil {
				continue
			}
			retry = true
			if _, _, err := w.readOwnLinks(ctx, record.OwedLinks{Key: holder, Through: local.LinksOwedSeq}); err != nil && ctx.Err() == nil {
				w.log.Warn("workflow: could not read the holder's pull request links", "issue", holder, "error", err)
			}
		}
		if retry {
			result, readFailed, err = w.readOwnLinks(ctx, item)
		}
	}
	if err != nil {
		w.linkDebtFailed[item.Key] = item.Through
		var behind issueDetailBehind
		switch {
		case errors.As(err, &behind):
			pass.behind++
		case readFailed && dispatch.Missing(err):
			pass.missing++
		default:
			if ctx.Err() == nil {
				w.log.Warn("workflow: could not settle an issue's pull request links", "issue", item.Key, "through", item.Through, "error", err)
			}
			return readFailed
		}
		return false
	}
	switch {
	case result.Stale:
		pass.stale++
	case len(result.Held)+len(result.Freed) != 0:
		w.linkDebtFailed[item.Key] = item.Through
		w.log.Info("workflow: an issue still needs its pull request links read", "issue", item.Key, "held", result.Held, "freed", result.Freed)
	default:
		pass.paid++
		delete(w.linkDebtFailed, item.Key)
	}
	return false
}

func (w *workflowRuntime) readOwnLinks(ctx context.Context, item record.OwedLinks) (workflow.LinkRead, bool, error) {
	var ticket int64
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ticket, err = w.records.LinkReadTicket(ctx, tx)
		return err
	}); err != nil {
		return workflow.LinkRead{}, false, err
	}
	row, err := w.readIssueThrough(ctx, item.Key, item.Through)
	if err != nil {
		return workflow.LinkRead{}, true, err
	}
	read := intake.ObservedIssue(row)
	if row.Key != item.Key || row.Project != w.dispatchProject || !read.LinksKnown {
		return workflow.LinkRead{}, false, fmt.Errorf("Dispatch did not give %s's pull request links in project %s", item.Key, w.dispatchProject)
	}
	var result workflow.LinkRead
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = w.engine.TakeReadLinks(ctx, tx, read, ticket)
		return err
	})
	return result, false, err
}
