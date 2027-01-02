package treelock

import (
	"context"
	"fmt"
	"slices"
)

type heldRow struct {
	issue   string
	version int64
}

// Mark is what a transaction held when a savepoint began.
type Mark struct {
	taken     bool
	admission bool
	rows      int
}

// IssueChangedError refuses to write the whole row of an issue from a copy that is older than the row.
type IssueChangedError struct{ Issue string }

func (e *IssueChangedError) Error() string {
	return fmt.Sprintf("the row of %s changed after this transaction read its copy", e.Issue)
}

// HoldIssue remembers that the transaction holds the lock of an issue's row, and the version at which it found the row. No
// other transaction changes the row from then on, so only the first version counts.
func HoldIssue(ctx context.Context, issue string, found int64) {
	h := HeldOf(ctx)
	if h == nil {
		return
	}
	if _, held := h.issueRow(issue); !held {
		h.rows = append(h.rows, heldRow{issue: issue, version: found})
	}
}

// CheckIssueCopy holds the row of an issue that the transaction locked and found at version found. It refuses a copy that was
// read before another transaction changed the row.
//
// A copy of version 0 was read from no row, and it passes over a row that exists. Only admit's putNewRoot and the workflow's
// enterChild build an issue by hand, and both hold the lock of admission, so no other writer may rely on this.
func CheckIssueCopy(ctx context.Context, issue string, copied, found int64) error {
	h := HeldOf(ctx)
	if h == nil {
		return nil
	}
	first, held := h.issueRow(issue)
	if !held {
		HoldIssue(ctx, issue, found)
		first = found
	}
	if copied == 0 || copied == first || held && copied > first {
		return nil
	}
	return &IssueChangedError{Issue: issue}
}

func (h *Held) issueRow(issue string) (int64, bool) {
	at := slices.IndexFunc(h.rows, func(row heldRow) bool { return row.issue == issue })
	if at < 0 {
		return 0, false
	}
	return h.rows[at].version, true
}
