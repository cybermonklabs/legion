package accesslog

import (
	"context"
	"log/slog"
	"time"
)

// Edit is a document edit's hand on its request's line, which StartEdit gives the edit. The line
// names, after the fields a stream reports, what the edit reached and leaves out what it did not:
// a 0 is a measured 0, and a refused edit's line shows how far it came. The load and the wait for
// the other servers are also in edit_lock_held_ms where the edit makes them under its lock, so the
// fields do not add up to elapsed_ms. What the document service does once the edit's commit is
// through runs on a context of its own and shows in elapsed_ms alone. Each time is read on the clock
// the request is timed on (HandlerOn). The zero Edit, which a context that carries no edit gets,
// records nothing.
type Edit struct{ rec *recorder }

type editFacts struct {
	started                                         bool
	queueWait, lockWait, lockHeld, load, serverWait *time.Duration
	locked                                          time.Time
	documentOpen                                    *bool
	historyBytes                                    *int64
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

// AwaitTurn records that a conditional edit joins the queue of its document's conditional edits now,
// for edit_queue_wait_ms. The caller calls answered once the edit has its turn or gave up.
func (e Edit) AwaitTurn() (answered func()) {
	return e.timed(func(facts *editFacts) **time.Duration { return &facts.queueWait })
}

// AwaitLock records that the edit asks for its document owner's lock now, for edit_lock_wait_ms.
// The caller calls answered when the database has answered, with whether it granted the lock: a
// wait that ended with no lock is named too. Only the first lock counts, since the edit takes the
// same lock again below the route and waits for nothing there.
func (e Edit) AwaitLock() (answered func(granted bool)) {
	if e.rec == nil {
		return func(bool) {}
	}
	asked := e.rec.clock.Now()
	return func(granted bool) {
		now := e.rec.clock.Now()
		e.rec.mu.Lock()
		defer e.rec.mu.Unlock()
		facts := &e.rec.edit
		if facts.lockWait != nil {
			return
		}
		facts.lockWait = new(now.Sub(asked))
		if granted {
			facts.locked = now
		}
	}
}

// ReleaseLock records that the edit's transaction ended now, which gave its lock back, for
// edit_lock_held_ms. Only the first call after a grant counts, so a rollback deferred past a commit
// changes nothing.
func (e Edit) ReleaseLock() {
	if e.rec == nil {
		return
	}
	now := e.rec.clock.Now()
	e.rec.mu.Lock()
	defer e.rec.mu.Unlock()
	facts := &e.rec.edit
	if !facts.locked.IsZero() && facts.lockHeld == nil {
		facts.lockHeld = new(now.Sub(facts.locked))
	}
}

// Load records that the edit starts to load its document from the store now, for edit_load_ms. The
// caller calls loaded once the document is decoded or the load failed. A second load adds to the
// first.
func (e Edit) Load() (loaded func()) {
	return e.timed(func(facts *editFacts) **time.Duration { return &facts.load })
}

// AskServers records that the edit asks the other servers about its document now, for
// edit_servers_wait_ms. The caller calls answered once they answered or it goes on without them. A
// second question adds to the first.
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
		total := part(&e.rec.edit)
		if *total != nil {
			spent += **total
		}
		*total = &spent
	}
}

// FoundDocument records whether this process had the edit's document open when the edit read it, as
// edit_document_open. True beside an edit_load_ms is a room that was behind the stored document.
func (e Edit) FoundDocument(open bool) {
	if e.rec == nil {
		return
	}
	e.rec.mu.Lock()
	e.rec.edit.documentOpen = &open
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

const (
	fieldEditQueueWaitMS   = "edit_queue_wait_ms"
	fieldEditLockWaitMS    = "edit_lock_wait_ms"
	fieldEditLockHeldMS    = "edit_lock_held_ms"
	fieldEditLoadMS        = "edit_load_ms"
	fieldEditServersWaitMS = "edit_servers_wait_ms"
	fieldEditDocumentOpen  = "edit_document_open"
	fieldEditHistoryBytes  = "edit_history_bytes"
)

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
	return attrs
}
