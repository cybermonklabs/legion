package claudebridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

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
// opened is unwritable too, and its open is tried again the same way; an open tried again that has
// not ended within untakenReportAfter counts as one that failed, for all that waits on it
// (openOutlasted). As the journal becomes unwritable, each frame that waits queued gets the answer
// of one that comes while it is (holdQueuedUnrecorded). The log says each outage once, from the
// first failure to the next durable batch, whatever the retries between, so a reader can count
// outages and their length:
//
//	bridge: journal outage started: <error>
//	bridge: journal outage ended: duration_ms=<n>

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
// fsync at a time, and once for the file's inode each directory from its own up to the
// configuration directory (root), since the entry of a new file or directory is durable with its
// directory's fsync, not its own (syncDirs). A row counts once those directories' fsyncs and an
// fsync of its file have succeeded where the file's size, taken by fstat before that fsync began,
// reaches the row's end: a row appended while an fsync runs waits for a later one. A failed fsync
// is never tried again: the kernel may have dropped what it failed to write and still serve it
// from its cache, so a later fsync can succeed without it. So no row whose bytes start below the
// file's size at a failed fsync of the file, taken by fstat once the fsync returned, ever counts;
// a row that starts at or past that size was written after the failure, the file being
// append-only, and counts once a later fsync covers it. No offset places a row after a directory
// entry the kernel dropped, so once the fsync of a directory above a file fails no row of that
// file counts, and neither does one of a file that, or a directory above which, cannot be stat'ed
// or opened, since no sync can make it durable then.
//
// All of this rests on Claude Code never fsyncing its transcript, so that the bridge is the one
// process that does: the kernel reports a writeback error once, to the handles open when it
// happened or, where no process has seen it, to the next one opened (lib/errseq.c), so a second
// syncer could take an error the bridge never sees. syncAll keeps one handle of each inode open
// from the first sync of it until the bridge stops (close) or the file's path names another inode
// (gone), so each later error reaches it.
//
// A later bridge's first fsync of the file could succeed without what the kernel dropped too, so
// each failure is recorded in the journal (JournalSyncFailed) before any later row of its file
// counts, and the failures the journal holds when it opens (opened) bar the rows of their files
// as this bridge's own do; no row counts before it opens. Where the record cannot be made durable
// (unwritable), the later rows of that file wait, and the record is appended again once the
// journal records again (recordsAgain) or opens again. Each row that counts or is lost wakes
// changed, where set; lost keeps each row no sync can cover any more. log, where set, takes each
// failed fsync and each failure the journal could not record; fsync, where set, syncs a file or a
// directory in place of File.Sync; recording, where set, runs before each failure's record is
// appended. aliases is the attempt UUID each row id of the bridge's own stands for (alias): a row
// found under such an id is kept under its attempt too, so the syncs and the journal's rewrites
// read the take of a frame handed over again under its row as any other take.
//
// Where the pod's disk dies with the pod (saveGate, claudelaunch.SaveGateVariable), a restart in a
// new pod restores the transcript from the launcher's last committed save alone, so a row counts
// only once that save covers it too: the saved length the launcher writes beside the file after
// each commit (claudelaunch.SavedLengthSuffix) names the file's inode and reaches the row's end.
// syncAll reads it after each fsync, and every saveGatePoll on the bridge's clock while a row its
// fsync covered waits for it alone. A save that never commits leaves the row pending, never lost:
// its take's bound (unreadBound) tells the client it cannot be told, and the settled line stays
// owed.
type transcriptRows struct {
	mu         sync.Mutex
	loaded     bool
	rows       map[string]struct{}
	pending    map[string]pendingRow
	lost       map[string]struct{}
	files      map[transcriptInode]*transcriptSync
	syncing    bool
	closed     bool
	unwritable bool
	from       map[string]nativeFile
	journal    *Journal
	barred     map[transcriptInode]syncFailure
	root       string
	// pinned counts, by UUID, the takes whose rows a rewrite must not settle yet (pin).
	pinned  map[string]int
	aliases map[string]string
	// readFailed is whether the last of the journal's own reads failed, and marking whether the
	// bridge's first read of the restored transcript has decided what waited for it (mark).
	readFailed, marking bool
	// dirs is what the fsyncs of each directory syncDirs fsynced covered. Only the goroutine that
	// runs syncAll touches it, and one runs at a time (syncing).
	dirs      map[transcriptInode]*dirSync
	changed   chan struct{}
	log       *log.Logger
	fsync     func(*os.File) error
	recording func()
	saveGate  bool
	clock     Clock
}

// saveGatePoll is how often syncAll reads the saved length while a row waits for it alone: a
// fraction of the launcher's 2 s save interval.
const saveGatePoll = 200 * time.Millisecond

// dirSync is what the fsyncs of one directory above the transcript's files covered: the entry of
// each file or directory in it, by inode, that it held as an fsync of it that succeeded began;
// or, where an fsync of it failed, why, which bars every file below it.
type dirSync struct {
	entries map[transcriptInode]bool
	failed  error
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
// file's size as the latest fsync of it that succeeded began, and directory, whether the fsyncs
// of the directories above it have covered its entry (syncDirs). failure is what the failed
// fsyncs of it bar, this bridge's and those the journal held when it opened, and journaled what
// of that the journal holds; gone is its path naming another inode. path and dir are where the
// latest read found it, and file the handle syncAll keeps of it.
type transcriptSync struct {
	path, dir          string
	file               *os.File
	synced             int64
	directory, gone    bool
	failure, journaled syncFailure
	// saved is the launcher's committed save of the inode, where the save gate holds
	// (transcriptRows.saveGate).
	saved int64
}

// unrecorded is whether a failure of s waits for its record in the journal.
func (s *transcriptSync) unrecorded() bool { return !s.journaled.covers(s.failure) }

// syncFailure is what failed fsyncs of a transcript file bar: each row that starts below size, the
// largest size the file had once an fsync of it failed, and where directory, every row: the fsync
// of a directory above it failed, or it or such a directory could not be stat'ed or opened.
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
// now on, and t records its own failures in it, those it could not record before among them.
func (t *transcriptRows) opened(j *Journal) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.journal, t.unwritable = j, false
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
			t.keep(uuid, f.inode, span)
			if attempt, ok := t.aliases[uuid]; ok {
				t.keep(attempt, f.inode, span)
			}
		}
	}
	t.settle()
	t.startSyncs()
}

// keep keeps the row of uuid that lies at span in the file inode until a sync covers it, where no
// read found it before. The caller holds t.mu.
func (t *transcriptRows) keep(uuid string, inode transcriptInode, span rowSpan) {
	_, counted := t.rows[uuid]
	_, waits := t.pending[uuid]
	if counted || waits {
		return
	}
	if t.pending == nil {
		t.pending = make(map[string]pendingRow)
	}
	t.pending[uuid] = pendingRow{inode: inode, span: span}
}

// alias keeps each row found under row, a row id of the bridge's own, under uuid, the attempt it
// stands for, too: from now on, and as reads found it already, a restart's among them.
func (t *transcriptRows) alias(row, uuid string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.aliases == nil {
		t.aliases = make(map[string]string)
	}
	t.aliases[row] = uuid
	if p, ok := t.pending[row]; ok {
		t.keep(uuid, p.inode, p.span)
	}
	if _, ok := t.rows[row]; ok {
		delete(t.pending, uuid)
		t.rows[uuid] = struct{}{}
		t.notify()
	}
	if _, ok := t.lost[row]; ok {
		t.lose(uuid)
	}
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
		case s.directory && p.span.end <= s.synced && (!t.saveGate || p.span.end <= s.saved):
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

// toRecord is a file whose failure waits for its record, while the journal records.
func (t *transcriptRows) toRecord() *transcriptInode {
	if t.unwritable {
		return nil
	}
	for inode, s := range t.files {
		if s.unrecorded() {
			return &inode
		}
	}
	return nil
}

// recordsAgain has each failure the journal could not record appended again, now that the
// journal records again.
func (t *transcriptRows) recordsAgain() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.unwritable {
		t.unwritable = false
		t.startSyncs()
	}
}

// syncAll records each failure the journal does not hold yet, and fsyncs the files pending rows lie
// in, one at a time, until no row of a file whose failures the journal holds is pending, or the
// bridge stops (close).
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
			if f := t.files[p.inode]; !f.unrecorded() && !f.covers(p.span) {
				inode, s = p.inode, f
				break
			}
		}
		if s == nil && t.awaitSaves() {
			continue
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
		r := t.syncFile(file, inode, path, dir, directory)
		saved := t.savedLength(path, inode)
		t.mu.Lock()
		s.saved = max(s.saved, saved)
		if r.file != nil {
			s.file = r.file
		}
		switch {
		case r.gone:
			s.gone = true
			if s.file != nil {
				_ = s.file.Close()
				s.file = nil
			}
		case r.all:
			s.failure.directory = true
			if t.log != nil {
				t.log.Printf("the native transcript could not be synced at %s: %v; no row of %s then settles a take", r.at, r.err, path)
			}
		case r.err != nil:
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

// covers is whether an fsync of s, its directories' included, covered span, so another fsync does
// nothing for its row: one the save gate keeps pending waits for the launcher's save alone.
func (s *transcriptSync) covers(span rowSpan) bool { return s.directory && span.end <= s.synced }

// awaitSaves waits saveGatePoll outside the lock where a pending row waits for the launcher's save
// alone, then reads again the saved length of each file such a row lies in and counts what it
// covers; it answers false, waiting for nothing, where no row does.
func (t *transcriptRows) awaitSaves() bool {
	if !t.saveGate {
		return false
	}
	waiting := make(map[transcriptInode]string)
	for _, p := range t.pending {
		if s := t.files[p.inode]; !s.gone && !s.unrecorded() && s.covers(p.span) {
			waiting[p.inode] = s.path
		}
	}
	if len(waiting) == 0 {
		return false
	}
	t.mu.Unlock()
	<-t.clock.After(saveGatePoll)
	saved := make(map[transcriptInode]int64, len(waiting))
	for inode, path := range waiting {
		saved[inode] = t.savedLength(path, inode)
	}
	t.mu.Lock()
	for inode, n := range saved {
		t.files[inode].saved = max(t.files[inode].saved, n)
	}
	t.settle()
	return true
}

// savedLength is how many of the first bytes of the file at path the launcher's committed save
// holds, where the saved length beside it names inode, and 0 otherwise: no save gate, no save yet,
// or a save of another file at that path. It waits for no writer (openRegular).
func (t *transcriptRows) savedLength(path string, inode transcriptInode) int64 {
	if !t.saveGate || path == "" {
		return 0
	}
	file, err := openRegular(path + claudelaunch.SavedLengthSuffix)
	if err != nil || file == nil {
		return 0
	}
	defer file.Close()
	var length claudelaunch.SavedLength
	if json.NewDecoder(io.LimitReader(file, 4096)).Decode(&length) != nil || length.Dev != inode.dev || length.Ino != inode.ino {
		return 0
	}
	return length.Saved
}

// record appends the failure of the file inode to the journal, outside the lock, before any later
// row of that file counts. Where the append fails, the journal is unwritable to t until the bridge
// says it records again (recordsAgain) or it opens again: the failure stays unrecorded, so those
// rows wait, since a restart after a failed fsync, with no record of it, would count rows of the
// file this bridge bars.
func (t *transcriptRows) record(inode transcriptInode) {
	s := t.files[inode]
	failure, j := s.failure, t.journal
	t.mu.Unlock()
	if t.recording != nil {
		t.recording()
	}
	err := j.Append(JournalRecord{Kind: JournalSyncFailed, Dev: inode.dev, Ino: inode.ino, Size: failure.size, DirectoryFailed: failure.directory})
	t.mu.Lock()
	if err != nil {
		t.unwritable = true
		if t.log != nil {
			t.log.Printf("the failed fsync of the native transcript at %s could not be recorded in the journal: %v; no later row of it settles a take until the journal records it", s.path, err)
		}
		return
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
// began; where the sync failed, err is why, at the path that failed, and failed the file's size by
// fstat once its fsync returned, or all where the failure bars every row of the file: a directory
// above it failed (syncDirs), or it could not be stat'ed or opened; gone is the file's path naming
// another inode; file is the handle the sync opened, where it opened one.
type syncResult struct {
	synced, failed int64
	err            error
	at             string
	gone, all      bool
	file           *os.File
}

// syncFile fsyncs file, the handle of inode, opening it at path where it is nil, while path still
// names inode, and the directories above it from dir up (syncDirs), unless directory says their
// fsyncs covered it already.
func (t *transcriptRows) syncFile(file *os.File, inode transcriptInode, path, dir string, directory bool) syncResult {
	info, err := os.Stat(path)
	if err != nil {
		return syncResult{err: err, at: path, all: true}
	}
	if !isInode(info, inode) {
		return syncResult{gone: true}
	}
	var r syncResult
	if file == nil {
		if file, err = os.Open(path); err != nil {
			return syncResult{err: err, at: path, all: true}
		}
		if info, err = file.Stat(); err != nil || !isInode(info, inode) {
			_ = file.Close()
			return syncResult{err: err, at: path, all: err != nil, gone: err == nil}
		}
		r.file = file
	}
	if info, err = file.Stat(); err != nil {
		r.err, r.at, r.all = err, path, true
		return r
	}
	r.synced = info.Size()
	if err := t.sync(file); err != nil {
		r.err, r.at, r.failed = err, path, r.synced
		if after, statErr := file.Stat(); statErr == nil {
			r.failed = max(r.failed, after.Size())
		}
		return r
	}
	if !directory {
		if at, err := t.syncDirs(inode, dir); err != nil {
			r.err, r.at, r.all = err, at, true
		}
	}
	return r
}

// syncDirs fsyncs dir, the directory of the file entry, and each directory above it up to root, so
// that the entry naming each of them survives a crash. A directory's fsync covers the entries it
// held as it began, so a directory is fsynced again only for an entry no fsync of it that
// succeeded covered: a file or directory created after its last one. A directory whose fsync
// failed fails every file below it, and one that cannot be opened fails this one; it answers the
// directory that failed, and why.
func (t *transcriptRows) syncDirs(entry transcriptInode, dir string) (string, error) {
	for _, path := range dirsUp(dir, t.root) {
		d, err := os.Open(path)
		if err != nil {
			return path, err
		}
		inode, err := fileInode(d)
		if err != nil {
			_ = d.Close()
			return path, err
		}
		s := t.dirs[inode]
		if s == nil {
			s = &dirSync{entries: make(map[transcriptInode]bool)}
			if t.dirs == nil {
				t.dirs = make(map[transcriptInode]*dirSync)
			}
			t.dirs[inode] = s
		}
		if s.failed == nil && !s.entries[entry] {
			if s.failed = t.sync(d); s.failed == nil {
				s.entries[entry] = true
			}
		}
		_ = d.Close()
		if s.failed != nil {
			return path, s.failed
		}
		entry = inode
	}
	return "", nil
}

// dirsUp is dir and each directory above it up to root, where dir lies below root, and dir alone
// otherwise.
func dirsUp(dir, root string) []string {
	dirs := []string{dir}
	if rel, err := filepath.Rel(root, dir); root == "" || err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return dirs
	}
	for d := filepath.Dir(dir); ; d = filepath.Dir(d) {
		dirs = append(dirs, d)
		if d == root {
			return dirs
		}
	}
}

func (t *transcriptRows) sync(file *os.File) error {
	if t.fsync != nil {
		return t.fsync(file)
	}
	return file.Sync()
}

func fileInode(file *os.File) (transcriptInode, error) {
	info, err := file.Stat()
	if err != nil {
		return transcriptInode{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return transcriptInode{}, fmt.Errorf("no inode of %s", file.Name())
	}
	return transcriptInode{dev: uint64(stat.Dev), ino: stat.Ino}, nil
}

func isInode(info os.FileInfo, inode transcriptInode) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (transcriptInode{dev: uint64(stat.Dev), ino: stat.Ino}) == inode
}

var errNoTranscriptRead = errors.New("no read of the native transcript has succeeded yet")

// holds answers the journal's rewrites (JournalHolds). A query of a delivery's attempt asks for
// its row; one of an observed row's uuid alone (no delivery id) asks for the row the line stands
// for, which for a block line is the one row found sharing its first 24 characters (blockRow).
func (t *transcriptRows) holds(a JournalAttempt) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.loaded {
		return false, errNoTranscriptRead
	}
	_, held := t.rows[a.UUID]
	if !held && a.ID == "" {
		_, held = t.rows[t.blockRow(a.UUID)]
	}
	return held && t.pinned[a.UUID] == 0, nil
}

// blockRow is the row found that a block line stands for (blockLinePrefix): the one row found,
// synced, waiting for a sync or lost, whose uuid shares the line's first 24 characters. It is ""
// for a uuid of another form, where the line's own row was found or lost, and where no row or more
// than one shares them.
func (t *transcriptRows) blockRow(line string) string {
	prefix, block := blockLinePrefix(line)
	if !block {
		return ""
	}
	if _, found := t.pending[line]; found {
		return ""
	}
	if _, lost := t.lost[line]; lost {
		return ""
	}
	var row string
	ambiguous := false
	match := func(id string) {
		if len(id) == 36 && id[:24] == prefix && id != row {
			ambiguous = ambiguous || row != ""
			row = id
		}
	}
	for id := range t.rows {
		match(id)
	}
	for id := range t.pending {
		match(id)
	}
	for id := range t.lost {
		match(id)
	}
	if ambiguous {
		return ""
	}
	return row
}

// pin keeps the take of uuid from settling in a rewrite (holds) until unpin: the owed mark that
// makes that take owe its client a settled line is appended only once the take is durable
// (holdUnsynced, settleSynced), and a rewrite between the two that dropped the take, its row being
// synced, would leave the mark owing a line of no take, which never goes out.
func (t *transcriptRows) pin(uuid string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pinned == nil {
		t.pinned = make(map[string]int)
	}
	t.pinned[uuid]++
}

func (t *transcriptRows) unpin(uuid string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pinned[uuid]--; t.pinned[uuid] <= 0 {
		delete(t.pinned, uuid)
	}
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
	t.mu.Lock()
	t.readFailed = err != nil
	if err == nil {
		t.from = ended
	}
	t.mu.Unlock()
	if err == nil {
		t.found(rows.found)
	}
}

// mark answers whether a rewrite of the journal's own may go on after the last of the journal's
// own reads (read), and the record of how far that read went to append first: the last row it read
// in each transcript file. That is once the bridge's first read of the restored transcript has
// decided what waited for it (markReads), where that read succeeded. Before that, a rewrite goes on
// with no record only while the journal holds no handover, held line or take, the records that
// name a row, and otherwise waits, dropping nothing: so no row past the newest mark loses the
// record that names it, and no frame a bridge that kept no journal left is past a mark before the
// first-start rule has decided what waited for that first read (JournalTranscriptRead).
func (t *transcriptRows) mark() (*JournalRecord, bool) {
	t.mu.Lock()
	marking, failed, journal := t.marking, t.readFailed, t.journal
	var rows []string
	for _, f := range t.from {
		if f.last != "" {
			rows = append(rows, f.last)
		}
	}
	t.mu.Unlock()
	switch {
	case !marking:
		return nil, journal != nil && !slices.ContainsFunc(journal.Records(), func(r JournalRecord) bool {
			return r.Kind == JournalHandover || r.Kind == JournalHeld || r.Kind == JournalTake
		})
	case failed:
		return nil, false
	}
	slices.Sort(rows)
	return &JournalRecord{Kind: JournalTranscriptRead, Rows: rows}, true
}

// markReads has each later rewrite of the journal's own record how far its read went first (mark).
func (t *transcriptRows) markReads() {
	t.mu.Lock()
	t.marking = true
	t.mu.Unlock()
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

// openJournal opens the journal apart from the loop, which takes the outcome from journalOpening,
// and the end of the open's bound from openBound (openOutlasted).
func (b *bridge) openJournal(ctx context.Context) {
	opened := make(chan journalOpened)
	b.journalOpening, b.openBound = opened, b.cfg.clock().After(untakenReportAfter)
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
	read := func() {
		b.rows.read(cfg)
		b.scan.read(cfg, &b.rows)
	}
	return JournalOptions{Path: path, Sink: b.cfg.JournalSink, Holds: b.rows.holds, Read: read, Mark: b.rows.mark,
		Log: b.log, openFile: b.cfg.journalFile, rewriteEvery: b.cfg.rewriteEvery}
}

// journalOpenEnded takes the end of the open: an open journal is the bridge's from now on, and
// counts as writable, as at a retry (retryJournal), also where the open outlasted its bound
// (openOutlasted); a failed one leaves the journal unwritable until an open that is tried again
// succeeds. The transcript's rows take it before the restart reads the transcript
// (transcriptRows.opened). A read made while no journal was open loaded no restored rows
// (readNative), so where one loaded a snapshot a read that loads them starts, or follows the read
// under way (awaitsRead), and no frame is handed over before it (sendable). Dispatch hears of each
// withdrawal, each older plugin's Send the first-start rule refused, and each give-up the journal
// holds where it has not (replyWithdrawals, replyCannotTells, replyGivenUps).
func (b *bridge) journalOpenEnded(o journalOpened) {
	b.journalOpening, b.openBound = nil, nil
	if o.err != nil {
		b.log.Printf("the journal cannot be opened: %v; nothing is handed to Claude Code that it does not record", o.err)
		b.journalFailed(o.err)
		return
	}
	b.journal, b.journalDown = o.journal, false
	if b.cfg.journalReady != nil {
		b.cfg.journalReady(o.journal)
	}
	b.rows.opened(o.journal)
	records := o.journal.Records()
	b.indexJournal(records)
	b.indexTakes(records)
	b.standing = b.standingWithdrawals(records)
	b.pumpJournal()
	if b.reading == nil && b.native != nil && !b.restoredLoaded {
		b.readNative()
	}
	b.recoverJournal()
	b.replyWithdrawals(records)
	b.replyCannotTells(records)
	b.replyGivenUps(records)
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

// journaled takes the end of the batch in flight. Where it failed, every queued op learns so too, as
// one recorded while the journal cannot record does (record): a frame's handover queued behind a
// record the journal keeps trying would otherwise go unanswered, and unheld, for the whole outage,
// since that record goes first at every retry. The queued ops' records are in neither the file nor
// the store, so each learns that the journal did not write it, also where the batch's own records
// are in the file (ErrJournalUnconfirmed): a frame's handover told otherwise is filed (markFiled).
func (b *bridge) journaled(err error) {
	ops := b.journalFlight
	b.journalFlight = nil
	if err == nil {
		b.journalFlushing = false
		recovered := !b.journalOutageSince.IsZero()
		if b.journalDown {
			b.journalDown, b.journalErr, b.outputHeldLogged = false, nil, false
			b.log.Printf("the journal records again")
		}
		if recovered {
			b.log.Printf("bridge: journal outage ended: duration_ms=%d", time.Since(b.journalOutageSince).Milliseconds())
			b.journalOutageSince = time.Time{}
		}
		b.journalDurable(append(b.unconfirmed, ops...))
		b.unconfirmed = nil
		b.rows.recordsAgain()
		if recovered {
			b.endUnsavedHolds()
		}
		b.pumpJournal()
		return
	}
	// An op's unwritable may record (failQueue): with the retry armed first, that record waits for
	// the retry.
	b.journalRetry = b.cfg.clock().After(rereadDelay)
	if errors.Is(err, ErrJournalUnconfirmed) {
		// The records are in the file and the store may hold them: the journal sends that batch
		// again before any later record, so they are made durable with Flush, never appended again.
		b.journalFlushing = true
		b.failQueue(ops, err, fmt.Errorf("%w: an earlier batch failed: %v", ErrJournalNotWritten, err))
	} else {
		b.journalOps = append(ops, b.journalOps...)
		b.failQueue(nil, err, err)
	}
	b.markFailedWrite()
}

// journalDurable acts on ops, whose records are durable.
func (b *bridge) journalDurable(ops []*journalOp) {
	for _, op := range ops {
		b.indexDurable(op.records)
		if op.abandoned {
			op.release()
			continue
		}
		op.durable()
	}
	b.publishReceipts()
}

// indexDurable indexes records, which this bridge made durable, as an open indexes the journal's
// (indexJournal), but for what its stops hold themselves: each stop's intent, from its press until
// its answer drops it (holdIntents, giveBack), and each withdrawal it recorded before its outcome
// (JournalRecord.Provisional), until it makes it (withdrawRecorded). Indexed as durable, such a
// withdrawal would refuse a later line, card or notice of its Send withdrawn while the stop might
// still give the Send back, and an intent or a release made durable after its stop placed or
// dropped that intent would undo what the stop holds now: another stop's intent, or its release.
func (b *bridge) indexDurable(records []JournalRecord) {
	b.indexTakes(records)
	for i := range records {
		if r := &records[i]; r.Kind == JournalStopTarget || r.Kind == JournalReleased || r.Kind == JournalWithdrawn && r.Provisional {
			continue
		}
		b.indexJournal(records[i : i+1])
	}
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
	b.failQueue(nil, err, err)
	if b.journalRetry == nil {
		b.journalRetry = b.cfg.clock().After(rereadDelay)
	}
}

// failQueue tells unconfirmed, the ops of a batch the store left unconfirmed, and then each op
// queued, that the journal cannot record: unconfirmed hears err, and the queued ops queuedErr. The
// ops of unconfirmed tried again wait for the Flush of their batch. The queued ops tried again go
// back to the queue, ahead of each record an op's unwritable makes meanwhile (endTurnWithout,
// holdUndecided): the queue is empty while they hear, so each such record is told once, as record
// tells it, and queued only where its own unwritable answers true (notifyUnwritable). The caller
// has armed the retry or has no journal open, so no such record starts a batch before them.
func (b *bridge) failQueue(unconfirmed []*journalOp, err, queuedErr error) {
	queued := b.journalOps
	b.journalOps = nil
	b.unconfirmed = append(b.unconfirmed, b.notifyUnwritable(unconfirmed, err)...)
	kept := b.notifyUnwritable(queued, queuedErr)
	b.journalOps = append(kept, b.journalOps...)
}

// notifyUnwritable marks the journal unwritable and calls each op's unwritable at its first
// failure, answering the ops tried again. Where the journal was writable until now, each frame
// that waits queued gets its answer first (holdQueuedUnrecorded): a frame an op's failure puts
// back in the queue has its answer from that op, and a line an op saves is that op's.
func (b *bridge) notifyUnwritable(ops []*journalOp, err error) []*journalOp {
	became := !b.journalDown
	if became {
		b.journalDown = true
		b.log.Printf("the journal cannot record: %v", err)
	}
	if b.journalOutageSince.IsZero() {
		b.journalOutageSince = time.Now()
		b.log.Printf("bridge: journal outage started: %v", err)
	}
	b.journalErr = err
	if became {
		b.holdQueuedUnrecorded(err)
	}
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

// openOutlasted takes the open under way, which has not ended within untakenReportAfter of its
// start, as one that failed, for all that waits on it: the journal is unwritable from now on, each
// op queued for it fails, and each frame queued meanwhile, or that comes later, gets the answer of
// one that comes while the journal cannot record, so a person reads a Send's held line within the
// 30 s they are promised however long the store blocks. The open goes on, and its end is taken as
// any open's (journalOpenEnded); no retry starts before it.
func (b *bridge) openOutlasted() {
	b.openBound = nil
	err := fmt.Errorf("the journal's open has not ended within %v", untakenReportAfter)
	b.log.Printf("%v; nothing is handed to Claude Code that it does not record", err)
	b.failQueue(nil, err, err)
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
// is durable, with the row id of the bridge's own line carries, where it carries one (delivery.row),
// and why a replay runs a UserPromptSubmit hook Legion does not own again (delivery.rerun).
func (b *bridge) handoverRecord(d delivery, line []byte) JournalRecord {
	return JournalRecord{Kind: JournalHandover, ID: d.id, UUID: d.uuid, LegacyUUID: d.legacy, DispatchMessageID: d.message, Line: line, RowUUID: d.row,
		ReceiptRequired: d.receipts, ClaudePID: b.claudePID, ClaudeStart: b.claudeStart, ClaudeVersion: b.claudeVersion, CaptureID: b.captureID, Reason: d.rerun}
}

// markRecord is an owed or undecided mark of d. The mark of a line marked row_seen carries its
// message and receipts mark, which a handover record carries for any other line (oweSeen).
func markRecord(kind JournalKind, d delivery) JournalRecord {
	r := JournalRecord{Kind: kind, ID: d.id, UUID: d.uuid}
	if d.rowSeen {
		r.DispatchMessageID, r.ReceiptRequired = d.message, true
	}
	return r
}

// recordUnrecorded is why a record could not be written, as a refusal's reason gives it.
func recordUnrecorded(what string, err error) string {
	return fmt.Sprintf("the bridge could not record %s: %v", what, err)
}
