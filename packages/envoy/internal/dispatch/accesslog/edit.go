package accesslog

import (
	"context"
	"log/slog"
	"time"
)

// Edit is a document edit's hand on its request's line, which StartEdit gives the edit. The line
// names, after the fields a stream reports, what the edit reached and leaves out what it did not:
// a 0 is a measured 0, and a refused edit's line shows how far it came. The load and the wait for
// another server are also in edit_lock_held_ms where the edit makes them under its lock, so the
// fields do not add up to elapsed_ms. An edit that takes a step again, such as one that runs again in
// a second transaction, shows the sum of that step's times. What the document service does once the
// edit's commit is through runs on a context of its own and shows in elapsed_ms alone. Each time is
// read on the clock the request is timed on (HandlerOn). The zero Edit, which a context that carries
// no edit gets, records nothing.
type Edit struct{ rec *recorder }

type editFacts struct {
	started                                         bool
	queueWait, lockWait, lockHeld, load, serverWait *time.Duration
	locked                                          *time.Time
	documentOpen                                    *bool
	historyBytes                                    *int64
	operations, documentBytes                       *int
}

// StartEdit says that ctx's request edits a document, and gives the edit its hand on the line. The
// layers below the route reach the same hand with EditOf. A context that carries no line, or one
// Detached masks, gets the zero Edit.
func StartEdit(ctx context.Context) Edit {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return Edit{}
	}
	rec.mu.Lock()
	rec.edit.started = true
	rec.mu.Unlock()
	return Edit{rec: rec}
}

// EditOf is the hand of the edit ctx's request started, or the zero Edit for a request that
// started none.
func EditOf(ctx context.Context) Edit {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return Edit{}
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if !rec.edit.started {
		return Edit{}
	}
	return Edit{rec: rec}
}

// AwaitTurn records that the edit starts to wait for its turn among the writes of its document's
// owner now, for edit_queue_wait_ms. The caller calls answered once the wait ends, and a second wait
// adds to the first. An edit that never waits needs one call that measures nothing.
func (e Edit) AwaitTurn() (answered func()) {
	return e.timed(func(facts *editFacts) **time.Duration { return &facts.queueWait })
}

// AwaitLock records that the edit starts to open a transaction now, for edit_lock_wait_ms. The
// caller calls answered once the transaction has the lock of the document's owner and passed its first
// checks, or ended before that, with which of the two. The caller leaves out the answer of a try that
// found the lock busy at once, after which the edit waits for its turn again. Waits for other locks
// after it are part of edit_lock_held_ms.
func (e Edit) AwaitLock() (answered func(granted bool)) {
	if e.rec == nil {
		return func(bool) {}
	}
	asked := e.rec.clock.Now()
	return func(granted bool) {
		now := e.rec.clock.Now()
		e.rec.mu.Lock()
		defer e.rec.mu.Unlock()
		add(&e.rec.edit.lockWait, now.Sub(asked))
		if granted {
			e.rec.edit.locked = &now
		}
	}
}

// ReleaseLock records edit_lock_held_ms through the return of the edit's commit or rollback.
// PostgreSQL can release the lock earlier if it aborts the transaction. Only the first call after
// each grant counts, so a rollback deferred past a commit changes nothing.
func (e Edit) ReleaseLock() {
	if e.rec == nil {
		return
	}
	now := e.rec.clock.Now()
	e.rec.mu.Lock()
	defer e.rec.mu.Unlock()
	facts := &e.rec.edit
	if facts.locked == nil {
		return
	}
	add(&facts.lockHeld, now.Sub(*facts.locked))
	facts.locked = nil
}

// Load records edit_load_ms through the store read, decoding and fork construction, including
// a resident-room check or copy during that load. The caller calls loaded once the load ends or
// fails. A second load adds to the first.
func (e Edit) Load() (loaded func()) {
	return e.timed(func(facts *editFacts) **time.Duration { return &facts.load })
}

// AskServers records that the edit asks the other servers about its document now, for
// edit_servers_wait_ms. The caller calls answered once the server that owns the document answered or
// the edit goes on without it. A second question adds to the first.
func (e Edit) AskServers() (answered func()) {
	return e.timed(func(facts *editFacts) **time.Duration { return &facts.serverWait })
}

func (e Edit) timed(part func(*editFacts) **time.Duration) (done func()) {
	if e.rec == nil {
		return func() {}
	}
	started := e.rec.clock.Now()
	return func() {
		spent := e.rec.clock.Now().Sub(started)
		e.rec.mu.Lock()
		defer e.rec.mu.Unlock()
		add(part(&e.rec.edit), spent)
	}
}

func add(total **time.Duration, spent time.Duration) {
	if *total != nil {
		spent += **total
	}
	*total = &spent
}

// FoundDocument records whether this process had the edit's document open at its first read,
// including prevalidation, as edit_document_open.
func (e Edit) FoundDocument(open bool) {
	if e.rec == nil {
		return
	}
	e.rec.mu.Lock()
	if e.rec.edit.documentOpen == nil {
		e.rec.edit.documentOpen = &open
	}
	e.rec.mu.Unlock()
}

// ReadHistory records the size of the stored history of the edit's document, as edit_history_bytes.
func (e Edit) ReadHistory(bytes int64) {
	if e.rec == nil {
		return
	}
	e.rec.mu.Lock()
	e.rec.edit.historyBytes = &bytes
	e.rec.mu.Unlock()
}

// AskOperations records how many operations the edit asks for, as edit_operations.
func (e Edit) AskOperations(count int) {
	if e.rec == nil {
		return
	}
	e.rec.mu.Lock()
	defer e.rec.mu.Unlock()
	e.rec.edit.operations = &count
}

// WroteDocument records the size of the edit's document as Markdown, with the edit in it, as
// edit_document_bytes.
func (e Edit) WroteDocument(bytes int) {
	if e.rec == nil {
		return
	}
	e.rec.mu.Lock()
	defer e.rec.mu.Unlock()
	e.rec.edit.documentBytes = &bytes
}

func (facts editFacts) attrs(attrs []slog.Attr) []slog.Attr {
	for _, part := range []struct {
		field string
		spent *time.Duration
	}{
		{fieldEditQueueWaitMS, facts.queueWait},
		{fieldEditLockWaitMS, facts.lockWait},
		{fieldEditLockHeldMS, facts.lockHeld},
		{fieldEditLoadMS, facts.load},
		{fieldEditServersWaitMS, facts.serverWait},
	} {
		if part.spent != nil {
			attrs = append(attrs, slog.Int64(part.field, part.spent.Milliseconds()))
		}
	}
	if facts.documentOpen != nil {
		attrs = append(attrs, slog.Bool(fieldEditDocumentOpen, *facts.documentOpen))
	}
	if facts.historyBytes != nil {
		attrs = append(attrs, slog.Int64(fieldEditHistoryBytes, *facts.historyBytes))
	}
	if facts.operations != nil {
		attrs = append(attrs, slog.Int(fieldEditOperations, *facts.operations))
	}
	if facts.documentBytes != nil {
		attrs = append(attrs, slog.Int(fieldEditDocumentBytes, *facts.documentBytes))
	}
	return attrs
}
