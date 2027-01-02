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
// a second transaction, shows the sum of that step's times. What it did again under its lock, and the
// size of its document, are those of its last run. What the document service does once the
// edit's commit is through runs on a context of its own and shows in elapsed_ms alone. Each time is
// read on the clock the request is timed on (HandlerOn). The zero Edit, which a context that carries
// no edit gets, records nothing.
type Edit struct{ rec *recorder }

type editFacts struct {
	runs                                                    int
	queueWait, lockWait, lockHeld, load, serverWait, commit *time.Duration
	locked                                                  *time.Time
	documentOpen                                            *bool
	historyBytes                                            *int64
	operations, documentBytes                               *int
	again                                                   EditCase
	loadsUnderLock                                          int
}

// EditCase names why an edit had to do under its lock what it does before it: load or copy its
// document, or render the whole of it.
type EditCase string

const (
	// EditWaitingUpdate: the open document held an update that waits for a missing one. The edit then
	// copied it under the lock, or loaded it there where another request held it while it still lacked a
	// stored write.
	EditWaitingUpdate EditCase = "waiting_update"
	// EditNewSchema: a new block schema was installed between the edit's load and its commit.
	EditNewSchema EditCase = "new_schema"
	// EditReplacedHistory: the document's history was replaced between the edit's load and its lock.
	EditReplacedHistory EditCase = "replaced_history"
	// EditCompactedHistory: a compaction took in an update that was stored after the edit's load.
	EditCompactedHistory EditCase = "compacted_history"
	// EditUnstoredText: the edit's copy of the open document holds a page's text that the store refused
	// or lost, or a repair by the server that is not stored yet.
	EditUnstoredText EditCase = "unstored_text"
	// EditUnfitUpdate: an update that was stored after the edit's load waits for a missing one, or takes
	// the document past its limit of items.
	EditUnfitUpdate EditCase = "unfit_update"
	// EditClosedDocument: the document that the edit read while it was open closed before the edit's lock,
	// so the edit loaded it under the lock. Each case below is one in which the edit copied the open
	// document under its lock; an edit of none of them writes without a copy.
	EditClosedDocument EditCase = "closed_document"
	// EditLaterWrite: an earlier write of the edit's transaction had changed the document.
	EditLaterWrite EditCase = "later_write"
	// EditNoOpenTree: the edit holds no reading of the open document, as where that is outside the block
	// schema, or its transaction had read the document before.
	EditNoOpenTree EditCase = "no_open_tree"
	// EditBlocksWithoutID: a block of the document has no id of its own, so the edit gives it one first.
	EditBlocksWithoutID EditCase = "blocks_without_id"
	// EditOwedPlaces: a stored comment or suggestion marks several texts of the document, and the edit
	// first removes the marks outside its place.
	EditOwedPlaces EditCase = "owed_places"
	// EditTableRemoval: an operation removes a row or a column of a table under a token.
	EditTableRemoval EditCase = "table_removal"
	// EditImageLinks: the written document is too large and is stored without the links of its images.
	EditImageLinks EditCase = "image_links"
	// EditItemLimit: the document is near the number of items that one update may hold.
	EditItemLimit EditCase = "item_limit"
	// EditMovedDocument: the open document changed between the reading and the write in each try.
	EditMovedDocument EditCase = "moved_document"
	// EditUnreadWrite: the written document cannot be read back.
	EditUnreadWrite EditCase = "unread_write"
)

// StartEdit says that a run of the document edit of ctx's request starts, and gives the run its hand on
// the line. An edit whose transaction PostgreSQL ended for another write, or that met a change of a
// block that it changes too, runs again from here, as edit_runs. The layers below the route reach the
// same hand with EditOf. A context that carries no line, or one Detached masks, gets the zero Edit.
func StartEdit(ctx context.Context) Edit {
	rec, _ := ctx.Value(callerKey{}).(*recorder)
	if rec == nil {
		return Edit{}
	}
	rec.mu.Lock()
	rec.edit.runs++
	rec.edit.again, rec.edit.loadsUnderLock, rec.edit.documentBytes, rec.edit.commit = "", 0, nil, nil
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
	if rec.edit.runs == 0 {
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
// a resident-room check or copy during that load, or through the read of the updates that the open
// document lacks. The caller calls loaded once the load ends or fails, and not at all where it had
// nothing to read. A second load adds to the first.
func (e Edit) Load() (loaded func()) {
	return e.timed(func(facts *editFacts) **time.Duration { return &facts.load })
}

// AskServers records that the edit asks the other servers about its document now, for
// edit_servers_wait_ms. The caller calls answered once each server that it asked has answered or the
// edit goes on without it. A second question adds to the first.
func (e Edit) AskServers() (answered func()) {
	return e.timed(func(facts *editFacts) **time.Duration { return &facts.serverWait })
}

// Commit records that the edit passed its last check and the database commits it now, for edit_commit_ms. The caller
// calls committed once the database has answered, also with an error.
func (e Edit) Commit() (committed func()) {
	return e.timed(func(facts *editFacts) **time.Duration { return &facts.commit })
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

// WorkedAgain records that the edit loads or copies its document, or renders the whole of it, under its lock, as
// edit_again_under_lock. The first case of a run counts, because each later one follows from it or
// adds nothing to the time of the lock that the first does not explain.
func (e Edit) WorkedAgain(why EditCase) {
	if e.rec == nil || why == "" {
		return
	}
	e.rec.mu.Lock()
	defer e.rec.mu.Unlock()
	if e.rec.edit.again == "" {
		e.rec.edit.again = why
	}
}

// LoadsUnderLock records one load of the edit's document under its lock. The line says of an edit with
// more than one that it loaded twice, as edit_loaded_twice.
func (e Edit) LoadsUnderLock() {
	if e.rec == nil {
		return
	}
	e.rec.mu.Lock()
	defer e.rec.mu.Unlock()
	e.rec.edit.loadsUnderLock++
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
		{fieldEditCommitMS, facts.commit},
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
	if facts.again != "" {
		attrs = append(attrs, slog.String(fieldEditAgain, string(facts.again)))
	}
	if facts.runs > 1 {
		attrs = append(attrs, slog.Int(fieldEditRuns, facts.runs))
	}
	if facts.loadsUnderLock > 1 {
		attrs = append(attrs, slog.Bool(fieldEditLoadedTwice, true))
	}
	return attrs
}
