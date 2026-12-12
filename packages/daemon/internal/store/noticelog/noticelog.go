// Package noticelog writes the line `outbox notice queued` (queuedLine): one Info line for each
// outbox row of kind notice, with the row's id, the notice's kind and the row's issue, once the
// transaction that inserted the row commits. A transaction that rolls back writes none. With the
// line `outbox notice published` that the outbox runner writes when the notice reaches its
// architect, the daemon's log shows each notice from the moment it was queued, under the same
// field names.
//
// Both internal/record and internal/store insert outbox rows, and only internal/store can wait for
// a commit (store.OnCommit). internal/record cannot import internal/store, since internal/store's
// own tests import internal/record, so the line is a package of its own that imports nothing of
// the daemon: internal/store installs its wait for a commit here at its init (Install), and both
// packages call Queued for each row they insert, which skips a row of any other kind.
package noticelog

import (
	"context"
	"encoding/json"
	"log/slog"
)

// queuedLine is the message of the line each outbox row of kind notice writes once its
// transaction commits.
const queuedLine = "outbox notice queued"

// noticeKind is the outbox kind of a notice, record.OutboxKindNotice, which this package cannot
// import, since internal/record imports it.
// TestEachNoticeTheOutboxQueuesIsLoggedOnceItsTransactionCommits holds the two to one spelling.
const noticeKind = "notice"

// wait is internal/store's wait for a commit, which Install sets at that package's init: it hands
// write the logger of ctx's transaction once that transaction commits.
var wait func(ctx context.Context, write func(log *slog.Logger))

// Install sets the wait Queued hands its line to. internal/store calls it once, from its init, so
// it is set before any transaction opens.
func Install(w func(ctx context.Context, write func(log *slog.Logger))) {
	wait = w
}

// Queued writes, once the transaction of ctx commits, the line of outbox row row of kind
// outboxKind, keyed by issue, whose JSON is payload: `outbox notice queued` with the row, the
// notice's kind and the issue. A row of any kind but notice writes none, so a caller calls it for
// every row it inserts. The kind is read from payload now rather than on commit, so the hook holds
// no payload. A payload whose kind does not decode still writes the line, with the row, the issue
// and the decode error. A notice panics when internal/store is not linked into the binary, since
// then nothing installed a wait and no commit can be waited for.
func Queued(ctx context.Context, row int64, outboxKind, issue string, payload []byte) {
	if outboxKind != noticeKind {
		return
	}
	if wait == nil {
		panic("noticelog.Queued: internal/store is not linked, so no commit can be waited for")
	}
	var notice struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(payload, &notice); err != nil {
		wait(ctx, func(log *slog.Logger) {
			log.Info(queuedLine, "row", row, "issue", issue, "error", err)
		})
		return
	}
	kind := notice.Kind
	wait(ctx, func(log *slog.Logger) {
		log.Info(queuedLine, "row", row, "kind", kind, "issue", issue)
	})
}
