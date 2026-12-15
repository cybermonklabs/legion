package claudebridge

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
)

// The bridge's use of its journal (journal.go). The loop never waits on the journal: it queues
// records (record), one goroutine appends every record queued while the batch before it was being
// made durable, and the loop acts on each batch's end as one more input (journaled). What waits on
// a record waits in the loop's state, not in a call:
//
//   - a frame with a native UUID is written to Claude Code only once its handover record is
//     durable, and while that record is being made durable the loop acts on none of Claude
//     Code's output and starts nothing else (recording);
//   - a delivery is answered taken only once its take record is durable;
//   - output of a turn that holds a hand-over is acted on only once its output record is durable
//     (outputwire.go);
//   - a marked delivery's late settled or refused line is written only once the journal holds it
//     durable with its owed or undecided mark (Receipts).
//
// A batch that cannot be written is tried again rereadDelay later on the bridge's clock, and the
// journal is unwritable (journalDown) until a batch is durable again. A journal that cannot be
// opened is unwritable too, and its open is tried again the same way.

// journalOp is records the loop appends, and what it does once they are durable (durable) or at
// the first failure to make them so (unwritable, which answers whether the op is tried again).
// written, for a handover under a capture's pause (recordHandover), is closed once its frame is
// written to Claude Code or will not be, which ends the pause. part, a part of a line Claude Code
// wrote, is read from the spool into the op's one record each time the record is appended, so
// the op holds none of its bytes while it waits.
type journalOp struct {
	records    []JournalRecord
	part       *nativeLine
	durable    func()
	unwritable func(err error) bool
	failed     bool
	abandoned  bool
	written    chan struct{}
	released   bool
}

// journalOpened is the end of an open of the journal.
type journalOpened struct {
	journal *Journal
	err     error
}

// claudeConfigDir is the Claude configuration directory env names: CLAUDE_CONFIG_DIR, else
// $HOME/.claude. The transcript read and the journal both resolve it here, so the journal lies in
// the tree whose transcript it records.
func claudeConfigDir(env []string) (string, error) {
	if config := envValue(env, "CLAUDE_CONFIG_DIR"); config != "" {
		return config, nil
	}
	home := envValue(env, "HOME")
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return "", err
		}
	}
	return filepath.Join(home, ".claude"), nil
}

// transcriptRows is what the journal's rewrites ask of the transcript (JournalHolds): the user
// rows and fold attachments the reads that succeeded found in a file they then synced (syncs), by
// UUID, and nothing before the first read succeeds. The loop adds to it, and so does the
// journal's goroutine, which reads the transcript before each rewrite of its own (read) on from
// where its last read ended (from); the journal's goroutine asks it.
type transcriptRows struct {
	mu     sync.Mutex
	loaded bool
	rows   map[string]struct{}
	from   map[string]nativeFile
	syncs  transcriptSyncs
}

func (t *transcriptRows) add(written map[string]struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.rows == nil {
		t.rows = make(map[string]struct{}, len(written))
	}
	for uuid := range written {
		t.rows[uuid] = struct{}{}
	}
	t.loaded = true
}

var errNoTranscriptRead = errors.New("no read of the native transcript has succeeded yet")

func (t *transcriptRows) holds(a JournalAttempt) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.loaded {
		return false, errNoTranscriptRead
	}
	_, held := t.rows[a.UUID]
	return held, nil
}

// read reads the transcript, on from where the last of its reads ended, and adds the rows it
// found: the loop adds only what its own reads find, which need not include the row of a Send
// taken by its echo, so without this read such a Send's records would stay. The file is read
// outside the lock, so the loop's add never waits on it.
func (t *transcriptRows) read(cfg Config) {
	t.mu.Lock()
	from := maps.Clone(t.from)
	t.mu.Unlock()
	rows, ended, _, _, err := cfg.nativeWrites(from, &t.syncs)
	if err != nil {
		return
	}
	t.mu.Lock()
	t.from = ended
	t.mu.Unlock()
	t.add(rows.durable)
}

// JournalPath is where this bridge's journal lies: claudelaunch.JournalPath under the Claude
// configuration directory the transcript read resolves (claudeConfigDir), for the session cfg names.
func (cfg Config) JournalPath() (string, error) {
	config, err := claudeConfigDir(cfg.Env)
	if err != nil {
		return "", err
	}
	return claudelaunch.JournalPath(config, cfg.SessionID), nil
}

// openJournal opens the journal apart from the loop, which takes the outcome from journalOpening.
func (b *bridge) openJournal(ctx context.Context) {
	opened := make(chan journalOpened)
	b.journalOpening = opened
	path, err := b.cfg.JournalPath()
	opts := b.journalOptions(path)
	stop := b.stop
	go func() {
		var j *Journal
		if err == nil {
			j, err = OpenJournal(ctx, opts)
		}
		select {
		case opened <- journalOpened{journal: j, err: err}:
		case <-stop:
			if j != nil {
				_ = j.Close()
			}
		}
	}()
}

// openJournalNow opens the journal before Claude Code starts, for the capture to record in. Run
// takes the outcome as any open's (journalOpenEnded) once Claude Code has started; the journal
// is the bridge's at once, so Run's end closes it whatever happens before.
func (b *bridge) openJournalNow(ctx context.Context) journalOpened {
	path, err := b.cfg.JournalPath()
	var j *Journal
	if err == nil {
		j, err = OpenJournal(ctx, b.journalOptions(path))
	}
	b.journal = j
	return journalOpened{journal: j, err: err}
}

func (b *bridge) journalOptions(path string) JournalOptions {
	cfg := b.cfg
	return JournalOptions{Path: path, Sink: b.cfg.JournalSink, Holds: b.rows.holds, Read: func() { b.rows.read(cfg) },
		openFile: b.cfg.journalFile, rewriteEvery: b.cfg.rewriteEvery}
}

// journalOpenEnded takes the end of the open: an open journal is the bridge's from now on, and a
// failed one leaves the journal unwritable until an open that is tried again succeeds. Dispatch
// hears of each withdrawal the journal holds where it has not (replyWithdrawals).
func (b *bridge) journalOpenEnded(o journalOpened) {
	b.journalOpening = nil
	if o.err != nil {
		b.log.Printf("the journal cannot be opened: %v; nothing is handed to Claude Code that it does not record", o.err)
		b.journalFailed(o.err)
		return
	}
	b.journal = o.journal
	records := o.journal.Records()
	b.indexJournal(records)
	b.pumpJournal()
	b.recoverJournal()
	b.replyWithdrawals(records)
	b.startQueued()
}

// record queues op to be appended.
func (b *bridge) record(op *journalOp) {
	if b.journalDown || b.journal == nil && b.journalOpening == nil {
		err := b.journalErr
		if err == nil {
			err = errJournalClosed
		}
		if kept := b.notifyUnwritable([]*journalOp{op}, err); len(kept) == 0 {
			return
		}
	}
	b.journalOps = append(b.journalOps, op)
	if b.journal == nil && b.journalOpening == nil && b.journalRetry == nil {
		b.journalRetry = b.cfg.clock().After(rereadDelay)
	}
	b.pumpJournal()
}

var errJournalClosed = errors.New("the journal is not open")

// recordHandover records a frame's handover. Where a capture runs, its forwarding of model
// responses is paused from before the record's append until the frame's line is written to
// Claude Code, so no response the capture records before the handover reaches Claude Code after
// it, and none it records after reaches Claude Code before it.
func (b *bridge) recordHandover(op *journalOp) {
	if b.captureGate != nil {
		op.written = make(chan struct{})
	}
	b.record(op)
}

// pumpJournal hands the appender the queued ops, where none is in flight and no retry waits: a
// handover under a capture's pause in a batch of its own, and every other queued op in one batch;
// or the flush of a batch the store has not confirmed.
func (b *bridge) pumpJournal() {
	if b.journal == nil || b.journalFlight != nil || b.journalRetry != nil || len(b.journalOps) == 0 && !b.journalFlushing {
		return
	}
	j, done, stop, flush := b.journal, b.journalDone, b.stop, b.journalFlushing
	var records []JournalRecord
	var paused *journalOp
	switch {
	case flush:
		b.journalFlight = []*journalOp{}
	case b.journalOps[0].written != nil:
		paused = b.journalOps[0]
		b.journalFlight, b.journalOps = b.journalOps[:1:1], b.journalOps[1:]
		records = paused.records
	default:
		n := slices.IndexFunc(b.journalOps, func(op *journalOp) bool { return op.written != nil })
		if n < 0 {
			n = len(b.journalOps)
		}
		b.journalFlight, b.journalOps = b.journalOps[:n:n], b.journalOps[n:]
		for _, op := range b.journalFlight {
			records = append(records, op.records...)
			if op.part == nil {
				continue
			}
			data, err := op.part.load()
			if err != nil {
				// A record without the part's bytes would claim them: the part goes unrecorded,
				// and Claude Code's output fails.
				b.failOutput(fmt.Errorf("read native output spool: %w", err))
				records = records[:len(records)-1]
				continue
			}
			records[len(records)-1].Data = data
		}
	}
	gate := b.captureGate
	go func() {
		var err error
		switch {
		case flush:
			err = j.Flush()
		case paused != nil:
			_ = gate.WithForwardPaused(func() error {
				err = j.Append(records...)
				select {
				case done <- err:
				case <-stop:
					return err
				}
				if err == nil {
					select {
					case <-paused.written:
					case <-stop:
					}
				}
				return err
			})
			return
		default:
			err = j.Append(records...)
		}
		select {
		case done <- err:
		case <-stop:
		}
	}()
}

// journaled takes the end of the batch in flight.
func (b *bridge) journaled(err error) {
	ops := b.journalFlight
	b.journalFlight = nil
	switch {
	case err == nil:
		b.journalFlushing = false
		if b.journalDown {
			b.journalDown, b.journalErr, b.outputHeldLogged = false, nil, false
			b.log.Printf("the journal records again")
		}
		b.journalDurable(append(b.unconfirmed, ops...))
		b.unconfirmed = nil
	case errors.Is(err, ErrJournalUnconfirmed):
		// The records are in the file and the store may hold them: the journal sends that batch
		// again before any later record, so they are made durable with Flush, never appended again.
		b.journalFlushing = true
		b.unconfirmed = append(b.unconfirmed, b.notifyUnwritable(ops, err)...)
		b.markFailedWrite()
		b.journalRetry = b.cfg.clock().After(rereadDelay)
		return
	default:
		b.journalOps = append(b.notifyUnwritable(ops, err), b.journalOps...)
		b.markFailedWrite()
		b.journalRetry = b.cfg.clock().After(rereadDelay)
		return
	}
	b.pumpJournal()
}

// journalDurable acts on ops, whose records are durable.
func (b *bridge) journalDurable(ops []*journalOp) {
	for _, op := range ops {
		b.indexJournal(op.records)
		if op.abandoned {
			op.release()
			continue
		}
		op.durable()
	}
	b.publishReceipts()
}

// release ends the capture's pause a handover op holds, where its frame will not be written.
func (op *journalOp) release() {
	if op.written != nil && !op.released {
		op.released = true
		close(op.written)
	}
}

// journalFailed fails every queued op where the journal could not be opened, and tries the open
// again.
func (b *bridge) journalFailed(err error) {
	b.journalOps = b.notifyUnwritable(b.journalOps, err)
	if b.journalRetry == nil {
		b.journalRetry = b.cfg.clock().After(rereadDelay)
	}
}

// notifyUnwritable marks the journal unwritable and calls each op's unwritable at its first
// failure, answering the ops tried again.
func (b *bridge) notifyUnwritable(ops []*journalOp, err error) []*journalOp {
	if !b.journalDown {
		b.journalDown = true
		b.log.Printf("the journal cannot record: %v", err)
	}
	b.journalErr = err
	var kept []*journalOp
	for _, op := range ops {
		if !op.failed {
			op.failed = true
			if !op.unwritable(err) {
				op.abandoned = true
				op.release()
				continue
			}
		}
		if !op.abandoned {
			kept = append(kept, op)
		}
	}
	return kept
}

// retryJournal is the end of the wait after a failure: the open, the flush of an unconfirmed
// batch, or the append of what is kept, and the next queued frame, which a failure held back.
// The journal counts as writable again until this try fails: with nothing kept to append, only a
// held frame's own handover record can show that it records again.
func (b *bridge) retryJournal(ctx context.Context) {
	b.journalRetry = nil
	b.journalDown = false
	switch {
	case b.journal == nil && b.journalOpening == nil:
		b.openJournal(ctx)
	default:
		b.pumpJournal()
	}
	b.startQueued()
}

// journalWritable is whether a frame may be handed over now: the journal is open and the last
// batch was made durable, or nothing has failed yet.
func (b *bridge) journalWritable() bool {
	return b.journal != nil && !b.journalDown
}

// handoverRecord is the record of d's frame, line, which the bridge writes to Claude Code once it
// is durable.
func (b *bridge) handoverRecord(d delivery, line []byte) JournalRecord {
	return JournalRecord{Kind: JournalHandover, ID: d.id, UUID: d.uuid, LegacyUUID: d.legacy, Message: d.message, Line: line,
		ReceiptRequired: d.receipts, ClaudePID: b.claudePID, ClaudeStart: b.claudeStart, ClaudeVersion: b.claudeVersion, CaptureID: b.captureID}
}

// markRecord is an owed or undecided mark of d. The mark of a line marked row_seen carries its
// message and receipts mark, which a handover record carries for any other line (oweSeen).
func markRecord(kind JournalKind, d delivery) JournalRecord {
	r := JournalRecord{Kind: kind, ID: d.id, UUID: d.uuid}
	if d.rowSeen {
		r.Message, r.ReceiptRequired = d.message, true
	}
	return r
}

// recordUnrecorded is why a record could not be written, as a refusal's reason gives it.
func recordUnrecorded(what string, err error) string {
	return fmt.Sprintf("the bridge could not record %s: %v", what, err)
}
