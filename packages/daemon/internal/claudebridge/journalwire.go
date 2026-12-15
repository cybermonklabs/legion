package claudebridge

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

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
// rows and fold attachments the reads that succeeded found, by UUID, once a sync has made them
// durable, and nothing before the first read succeeds. Claude Code, which writes the transcript,
// never syncs it, so a machine crash on a disk that survives could drop a row a read found after
// a rewrite had dropped its take. The loop adds to it (found), so does a restart's read, and so
// does the journal's goroutine, which reads the transcript before each rewrite of its own (read)
// on from where its last read ended (from); the journal's goroutine asks it.
//
// No read, answer, stop or append waits on a sync: found keeps each row by where it lies in its
// file (pending), and a goroutine of its own (syncAll) fsyncs each file such a row lies in, one
// fsync at a time, and once for the file's inode its directory, since a new file's entry is not
// durable with its data. A row counts once its directory's fsync and an fsync of its file have
// succeeded where the file's size, taken by fstat before that fsync began, reaches the row's end:
// a row appended while an fsync runs waits for a later one. A failed fsync is never tried again:
// the kernel may have dropped what it failed to write and still serve it from its cache, so a
// later fsync can succeed without it. So no row whose bytes start below the file's size at a failed
// fsync of the file, taken by fstat once the fsync returned, ever counts; a row that starts at or
// past that size was written after the failure, the file being append-only, and counts once a
// later fsync covers it. No offset places a row after a directory entry the kernel dropped, so once
// the directory's fsync fails no row of that file counts.
//
// All of this rests on Claude Code never fsyncing its transcript, so that the bridge is the one
// process that does: the kernel reports a writeback error once, to the handles open when it
// happened or, where no process has seen it, to the next one opened (lib/errseq.c), so a second
// syncer could take an error the bridge never sees. syncAll keeps one handle of each inode open
// from the first sync of it until the bridge stops (close) or the file's path names another inode
// (gone), so each later error reaches it.
//
// A later bridge's first fsync of the file could succeed without what the kernel dropped too, so
// each failure is recorded in the journal (JournalSyncFailed) before any row of its file counts,
// and the failures the journal holds when it opens (opened) bar the rows of their files as this
// bridge's own do; no row counts before it opens. Where the record cannot be made durable, this
// bridge still bars those rows and a later one may not. Each row that counts or is lost wakes
// changed, where set; lost keeps each row no sync can cover any more. log, where set, takes each
// failed fsync and each failure the journal could not record; fsync, where set, syncs a file in
// place of File.Sync; recording, where set, runs before each failure's record is appended.
type transcriptRows struct {
	mu        sync.Mutex
	loaded    bool
	rows      map[string]struct{}
	pending   map[string]pendingRow
	lost      map[string]struct{}
	files     map[transcriptInode]*transcriptSync
	syncing   bool
	closed    bool
	from      map[string]nativeFile
	journal   *Journal
	barred    map[transcriptInode]syncFailure
	changed   chan struct{}
	log       *log.Logger
	fsync     func(*os.File) error
	recording func()
}

// transcriptFile is the rows a read found in one file of the transcript: its path, its directory,
// its inode, and where each row lies, by UUID.
type transcriptFile struct {
	path, dir string
	inode     transcriptInode
	rows      map[string]rowSpan
}

type transcriptInode struct{ dev, ino uint64 }

// rowSpan is where a row lies in its file: from start up to end.
type rowSpan struct{ start, end int64 }

type pendingRow struct {
	inode transcriptInode
	span  rowSpan
}

// transcriptSync is what the fsyncs of one inode of the transcript made durable: synced, the
// file's size as the latest fsync of it that succeeded began, and directory, whether its
// directory's fsync has succeeded. failure is what the failed fsyncs of it bar, this bridge's and
// those the journal held when it opened, and journaled what of that the journal holds or could not
// be made to hold; gone is its path naming another inode. path and dir are where the latest read
// found it, and file the handle syncAll keeps of it.
type transcriptSync struct {
	path, dir          string
	file               *os.File
	synced             int64
	directory, gone    bool
	failure, journaled syncFailure
}

// unrecorded is whether a failure of s waits for its record in the journal.
func (s *transcriptSync) unrecorded() bool { return !s.journaled.covers(s.failure) }

// syncFailure is what failed fsyncs of a transcript file bar: each row that starts below size, the
// largest size the file had once an fsync of it failed, and where directory, its directory's fsync
// having failed, every row.
type syncFailure struct {
	size      int64
	directory bool
}

func (f syncFailure) bars(start int64) bool { return f.directory || start < f.size }

// covers is whether f bars every row g bars.
func (f syncFailure) covers(g syncFailure) bool {
	return f.directory || !g.directory && f.size >= g.size
}

func (f syncFailure) and(g syncFailure) syncFailure {
	return syncFailure{size: max(f.size, g.size), directory: f.directory || g.directory}
}

func syncFailureOf(r JournalRecord) syncFailure {
	return syncFailure{size: r.Size, directory: r.DirectoryFailed}
}

// opened gives t the journal once it is open: each failure it holds bars the rows of its file from
// now on, and t records its own failures in it.
func (t *transcriptRows) opened(j *Journal) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.journal = j
	for _, r := range j.Records() {
		if r.Kind != JournalSyncFailed {
			continue
		}
		inode, failure := transcriptInode{dev: r.Dev, ino: r.Ino}, syncFailureOf(r)
		if t.barred == nil {
			t.barred = make(map[transcriptInode]syncFailure)
		}
		t.barred[inode] = t.barred[inode].and(failure)
		if s := t.files[inode]; s != nil {
			s.failure, s.journaled = s.failure.and(failure), s.journaled.and(failure)
		}
	}
	t.settle()
	t.startSyncs()
}

// found keeps each row of files until a sync covers it, and starts the syncs they wait on.
func (t *transcriptRows) found(files []transcriptFile) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.loaded = true
	for _, f := range files {
		s := t.files[f.inode]
		if s == nil {
			if t.files == nil {
				t.files = make(map[transcriptInode]*transcriptSync)
			}
			s = &transcriptSync{failure: t.barred[f.inode], journaled: t.barred[f.inode]}
			t.files[f.inode] = s
		}
		s.path, s.dir = f.path, f.dir
		for uuid, span := range f.rows {
			_, counted := t.rows[uuid]
			_, waits := t.pending[uuid]
			if counted || waits {
				continue
			}
			if t.pending == nil {
				t.pending = make(map[string]pendingRow)
			}
			t.pending[uuid] = pendingRow{inode: f.inode, span: span}
		}
	}
	t.settle()
	t.startSyncs()
}

// settle counts each pending row a sync has covered once the journal is open and holds the
// failures of its file, and drops each one a failure bars, which never counts.
func (t *transcriptRows) settle() {
	if t.journal == nil {
		return
	}
	counted := false
	for uuid, p := range t.pending {
		s := t.files[p.inode]
		switch {
		case s.gone || s.failure.bars(p.span.start):
			t.lose(uuid)
		case s.unrecorded():
		case s.directory && p.span.end <= s.synced:
			if t.rows == nil {
				t.rows = make(map[string]struct{})
			}
			t.rows[uuid] = struct{}{}
			delete(t.pending, uuid)
			counted = true
		}
	}
	if counted {
		t.notify()
	}
}

func (t *transcriptRows) lose(uuid string) {
	delete(t.pending, uuid)
	if t.lost == nil {
		t.lost = make(map[string]struct{})
	}
	t.lost[uuid] = struct{}{}
	t.notify()
}

func (t *transcriptRows) notify() {
	if t.changed != nil {
		select {
		case t.changed <- struct{}{}:
		default:
		}
	}
}

// startSyncs starts syncAll where the journal is open, and a row or a failure's record waits.
func (t *transcriptRows) startSyncs() {
	if t.journal != nil && !t.closed && !t.syncing && (len(t.pending) > 0 || t.toRecord() != nil) {
		t.syncing = true
		go t.syncAll()
	}
}

// toRecord is a file whose failure waits for its record.
func (t *transcriptRows) toRecord() *transcriptInode {
	for inode, s := range t.files {
		if s.unrecorded() {
			return &inode
		}
	}
	return nil
}

// syncAll records each failure the journal does not hold yet, and fsyncs the files pending rows lie
// in, one at a time, until no row is pending, or until a file or its directory cannot be opened,
// which the next read's found tries again, or the bridge stops (close).
func (t *transcriptRows) syncAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for {
		if t.closed {
			t.closeFiles()
			t.syncing = false
			return
		}
		if inode := t.toRecord(); inode != nil {
			t.record(*inode)
			continue
		}
		var inode transcriptInode
		var s *transcriptSync
		for _, p := range t.pending {
			if f := t.files[p.inode]; !f.unrecorded() {
				inode, s = p.inode, f
				break
			}
		}
		if s == nil {
			t.syncing = false
			return
		}
		var target int64
		for _, p := range t.pending {
			if p.inode == inode {
				target = max(target, p.span.end)
			}
		}
		file, path, dir, directory := s.file, s.path, s.dir, s.directory
		t.mu.Unlock()
		r, opened := t.syncFile(file, inode, path, dir, directory)
		t.mu.Lock()
		if r.file != nil {
			s.file = r.file
		}
		if !opened {
			t.syncing = false
			return
		}
		switch {
		case r.gone:
			s.gone = true
			if s.file != nil {
				_ = s.file.Close()
				s.file = nil
			}
		case r.dirFailed:
			s.failure.directory = true
			if t.log != nil {
				t.log.Printf("the native transcript's directory could not be synced at %s: %v; no row of %s then settles a take", r.at, r.err, path)
			}
		case r.err != nil:
			s.synced = max(s.synced, r.synced)
			s.failure.size = max(s.failure.size, r.failed)
			if t.log != nil {
				t.log.Printf("the native transcript could not be synced at %s: %v; no row of %s below its %d bytes then settles a take", r.at, r.err, path, s.failure.size)
			}
		default:
			s.synced = max(s.synced, r.synced)
			s.directory = true
		}
		if r.err == nil && !r.gone && r.synced < target {
			// The file is shorter than rows it held when this sync began, so it was cut: no
			// sync of it can cover them.
			for uuid, p := range t.pending {
				if p.inode == inode && p.span.end > r.synced && p.span.end <= target {
					t.lose(uuid)
				}
			}
		}
		t.settle()
	}
}

// record appends the failure of the file inode to the journal, outside the lock, before any row
// of that file counts. Where the append fails, the rows of the file this bridge bars stay barred,
// but a later bridge may count them: a failed fsync, then a failed journal write, then a restart.
func (t *transcriptRows) record(inode transcriptInode) {
	s := t.files[inode]
	failure, j := s.failure, t.journal
	t.mu.Unlock()
	if t.recording != nil {
		t.recording()
	}
	err := j.Append(JournalRecord{Kind: JournalSyncFailed, Dev: inode.dev, Ino: inode.ino, Size: failure.size, DirectoryFailed: failure.directory})
	t.mu.Lock()
	if err != nil && t.log != nil {
		t.log.Printf("the failed fsync of the native transcript at %s could not be recorded in the journal: %v; a restarted bridge may settle a take by a row of it this bridge never settles", s.path, err)
	}
	s.journaled = s.journaled.and(failure)
	t.settle()
}

// close closes each handle syncAll keeps, at once where no sync runs, or else once the running
// sync ends: the bridge stops.
func (t *transcriptRows) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	if !t.syncing {
		t.closeFiles()
	}
}

func (t *transcriptRows) closeFiles() {
	for _, s := range t.files {
		if s.file != nil {
			_ = s.file.Close()
			s.file = nil
		}
	}
}

// syncResult is what one sync of a transcript file did: synced is the file's size as its fsync
// began; where that fsync or its directory's failed, err is why, at the path that failed, failed
// the file's size by fstat once the fsync returned, and dirFailed whether it was the directory's;
// gone is the file's path naming another inode; file is the handle the sync opened, where it
// opened one.
type syncResult struct {
	synced, failed  int64
	err             error
	at              string
	gone, dirFailed bool
	file            *os.File
}

// syncFile fsyncs file, the handle of inode, opening it at path where it is nil, while path still
// names inode, and its directory, dir, unless directory says that already succeeded; opened is
// false where either could not be opened.
func (t *transcriptRows) syncFile(file *os.File, inode transcriptInode, path, dir string, directory bool) (syncResult, bool) {
	fsync := t.fsync
	if fsync == nil {
		fsync = (*os.File).Sync
	}
	var r syncResult
	info, err := os.Stat(path)
	if err != nil {
		return r, false
	}
	if !isInode(info, inode) {
		return syncResult{gone: true}, true
	}
	if file == nil {
		if file, err = os.Open(path); err != nil {
			return r, false
		}
		if info, err = file.Stat(); err != nil || !isInode(info, inode) {
			_ = file.Close()
			return syncResult{gone: err == nil}, err == nil
		}
		r.file = file
	}
	if info, err = file.Stat(); err != nil {
		return r, false
	}
	if err := fsync(file); err != nil {
		r.err, r.at, r.failed = err, path, r.synced
		if after, statErr := file.Stat(); statErr == nil {
			r.failed = max(r.failed, after.Size())
		}
		return r, true
	}
	if info, err = file.Stat(); err == nil {
		r.synced = info.Size()
	}
	if directory {
		return r, true
	}
	d, err := os.Open(dir)
	if err != nil {
		return r, false
	}
	err = fsync(d)
	_ = d.Close()
	if err != nil {
		r.err, r.at, r.dirFailed = err, dir, true
	}
	return r, true
}

func isInode(info os.FileInfo, inode transcriptInode) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (transcriptInode{dev: uint64(stat.Dev), ino: stat.Ino}) == inode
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

// durable is whether a sync has made the row of uuid a read found durable.
func (t *transcriptRows) durable(uuid string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.rows[uuid]
	return ok
}

// rowSync is what the syncs say of the row of uuid: synced once a sync covered it; found while a
// read found it and it waits for a sync; lost where no sync can cover it any more, its file's
// fsync having failed below it, its file cut or its path naming another inode.
func (t *transcriptRows) rowSync(uuid string) (synced, found, lost bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, synced = t.rows[uuid]
	_, found = t.pending[uuid]
	_, lost = t.lost[uuid]
	return synced, found, lost
}

// read reads the transcript, on from where the last of its reads ended, and keeps the rows it
// found (found): the loop keeps only what its own reads find, which need not include the row of a
// Send taken by its echo, so without this read such a Send's records would stay. The file is read
// outside the lock, so the loop never waits on it.
func (t *transcriptRows) read(cfg Config) {
	t.mu.Lock()
	from := maps.Clone(t.from)
	t.mu.Unlock()
	rows, ended, _, _, err := cfg.nativeWrites(from)
	if err != nil {
		return
	}
	t.mu.Lock()
	t.from = ended
	t.mu.Unlock()
	t.found(rows.found)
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
// failed one leaves the journal unwritable until an open that is tried again succeeds. The
// transcript's rows take it before the restart reads the transcript (transcriptRows.opened).
// Dispatch hears of each withdrawal the journal holds where it has not (replyWithdrawals).
func (b *bridge) journalOpenEnded(o journalOpened) {
	b.journalOpening = nil
	if o.err != nil {
		b.log.Printf("the journal cannot be opened: %v; nothing is handed to Claude Code that it does not record", o.err)
		b.journalFailed(o.err)
		return
	}
	b.journal = o.journal
	b.rows.opened(o.journal)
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
