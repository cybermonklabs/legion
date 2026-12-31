package daemon

import (
	"context"
	"net/http"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// listedIssueReads answers each issue read with the issue's row in the listing that Dispatch gives the boot, and records
// the read. It decides nothing of its own: an issue the listing does not hold reads as Dispatch's 404.
type listedIssueReads struct {
	*outboxDispatch
	project string
	mu      sync.Mutex
	rows    []dispatch.IssueSummary
	reads   []string
}

func (d *listedIssueReads) listed(rows []dispatch.IssueSummary) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rows = rows
}

func (d *listedIssueReads) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads = append(d.reads, key)
	for _, row := range d.rows {
		if row.Key == key {
			return dispatch.Issue{Key: row.Key, Project: d.project, Status: row.Status, HandedOver: row.HandedOver, LastSeq: row.LastSeq}, nil
		}
	}
	return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound}
}

func (d *listedIssueReads) readsOf(key string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, read := range d.reads {
		if read == key {
			n++
		}
	}
	return n
}
