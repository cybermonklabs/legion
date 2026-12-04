package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A reader reads an issue it may read whose parent is an issue it may not read as it would read
// that issue where no such parent existed: its parent reads null, as the event log reads the
// issue row an issue event holds (maskIssueRowPayload). Of the fields of an issue that name another
// issue, parent alone is a column of the issue's own row, which a reader reads whole. The others
// already read so under row security, which every read of an issue runs under: blocked_by, blocks
// and a child's needs are issue_links rows, which a reader reads only where it may read both ends,
// and resolved_priority and priority_from climb the parent chain through the issues the reader may
// read (refs.IssuePriorityTerms), so the climb stops below a hidden issue and the issue resolves
// none from it or from any issue above it.
//
// So each answer that carries an issue's parent reads, in one statement under the request's viewer,
// which of the parents it names the reader may read (readableRowsOf), and answers every other
// parent as null: the single read and the listing of both versions (readIssueParts,
// readIssueListing), whose ?parent= filter naming a hidden issue matches no issue, the
// architecture tree (loadTreeIssues), and the answers of the writes that answer an issue as it
// stands - the PATCH of both versions, the claim and its release, the status change and its dry
// run, and the create that finds the GitHub issue it names already held. So do the answers a
// status change's request key gives from its recovery point, which holds each issue as its step's
// write read it (replayStatusChange, refuseStatusChangeKey), and the near-copy gate's records of
// both versions, each of which keeps the parent its create named (leaveOutHiddenNearCopyParents).
// A create answers a parent its caller named, which validateIssueParent read under the same
// viewer, so it asks nothing.
// With no viewer or a viewer that sees every project (model.Viewer.SeesEveryProject) nothing is
// read and every parent is answered as stored. The stored row never changes: a write keeps a
// hidden parent where it does not name parent, as it keeps every field it does not name, and
// replaces or clears it where it does, as it would where no hidden parent stood (writeIssue),
// since a client sends parent only when a person changed it; a write that names blocked_by
// replaces the blockers its writer sees and keeps each hidden one, since a client sends back the
// whole list it read (writeBlockedBy).

// readerReadsEveryIssue reports whether the request's viewer reads every issue, so that an answer
// asks nothing of which issues it may read: no viewer (the server's own work) or a viewer that
// sees every project.
func readerReadsEveryIssue(ctx context.Context) bool {
	viewer, ok := store.ViewerFrom(ctx)
	return !ok || viewer.SeesEveryProject()
}

// leaveOutHiddenParents sets each parent of parents that names an issue the request's viewer may
// not read to nil, reading which it may read in one statement through q (readableRowsOf), so a
// parent the statement does not answer reads as hidden. A nil parent is left as it is and asked
// about by no one, and a viewer that reads every issue is asked nothing.
func leaveOutHiddenParents(ctx context.Context, q queryer, parents ...**string) error {
	if readerReadsEveryIssue(ctx) {
		return nil
	}
	var named pageRows
	for _, parent := range parents {
		if *parent != nil {
			named.issues = append(named.issues, **parent)
		}
	}
	readable, err := readableRowsOf(ctx, q, named)
	if err != nil {
		return err
	}
	for _, parent := range parents {
		if *parent != nil && readable.hidden(rowIssue, **parent) {
			*parent = nil
		}
	}
	return nil
}
