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

type journalOpened struct {
	journal *Journal
	err     error
}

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

type transcriptRows struct {
	mu                  sync.Mutex
	loaded              bool
	rows                map[string]struct{}
	pending             map[string]pendingRow
	lost                map[string]struct{}
	files               map[transcriptInode]*transcriptSync
	syncing             bool
	closed              bool
	unwritable          bool
	from                map[string]nativeFile
	journal             *Journal
	barred              map[transcriptInode]syncFailure
	root                string
	pinned              map[string]int
	aliases             map[string]string
	readFailed, marking bool
	dirs                map[transcriptInode]*dirSync
	changed             chan struct{}
	log                 *log.Logger
	fsync               func(*os.File) error
	recording           func()
	saveGate            bool
	clock               Clock
}

const saveGatePoll = 200 * time.Millisecond

type dirSync struct {
	entries map[transcriptInode]bool
	failed  error
}

type transcriptFile struct {
	path, dir string
	inode     transcriptInode
	rows      map[string]rowSpan
}

type transcriptInode struct{ dev, ino uint64 }

type rowSpan struct{ start, end int64 }

type pendingRow struct {
	inode transcriptInode
	span  rowSpan
}

type transcriptSync struct {
	path, dir          string
	file               *os.File
	synced             int64
	directory, gone    bool
	failure, journaled syncFailure
	saved              int64
}

func (s *transcriptSync) unrecorded() bool { return !s.journaled.covers(s.failure) }

type syncFailure struct {
	size      int64
	directory bool
}

func (f syncFailure) bars(start int64) bool { return f.directory || start < f.size }

func (f syncFailure) covers(g syncFailure) bool {
	return f.directory || !g.directory && f.size >= g.size
}

func (f syncFailure) and(g syncFailure) syncFailure {
	return syncFailure{size: max(f.size, g.size), directory: f.directory || g.directory}
}

func syncFailureOf(r JournalRecord) syncFailure {
	return syncFailure{size: r.Size, directory: r.DirectoryFailed}
}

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

func (t *transcriptRows) startSyncs() {
	if t.journal != nil && !t.closed && !t.syncing && (len(t.pending) > 0 || t.toRecord() != nil) {
		t.syncing = true
		go t.syncAll()
	}
}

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

func (t *transcriptRows) recordsAgain() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.unwritable {
		t.unwritable = false
		t.startSyncs()
	}
}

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
			for uuid, p := range t.pending {
				if p.inode == inode && p.span.end > r.synced && p.span.end <= target {
					t.lose(uuid)
				}
			}
		}
		t.settle()
	}
}

func (s *transcriptSync) covers(span rowSpan) bool { return s.directory && span.end <= s.synced }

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

type syncResult struct {
	synced, failed int64
	err            error
	at             string
	gone, all      bool
	file           *os.File
}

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
	start := time.Now()
	var err error
	switch {
	case t.fsync != nil:
		err = t.fsync(file)
	case os.Getenv("PROBE_BRIDGE_TRANSCRIPT_SYNC") == "simulate":
	default:
		err = file.Sync()
	}
	if os.Getenv("PROBE_BRIDGE_TRANSCRIPT_SYNC") != "" {
		fmt.Fprintf(os.Stderr, "bridge sync %s %s %d %v\n", os.Getenv("PROBE_BRIDGE_TRANSCRIPT_SYNC"), file.Name(), time.Since(start).Microseconds(), err)
	}
	return err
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

func (t *transcriptRows) durable(uuid string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.rows[uuid]
	return ok
}

func (t *transcriptRows) rowSync(uuid string) (synced, found, lost bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, synced = t.rows[uuid]
	_, found = t.pending[uuid]
	_, lost = t.lost[uuid]
	return synced, found, lost
}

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

func (t *transcriptRows) markReads() {
	t.mu.Lock()
	t.marking = true
	t.mu.Unlock()
}

func (cfg Config) JournalPath() (string, error) {
	config, err := claudeConfigDir(cfg.Env)
	if err != nil {
		return "", err
	}
	return claudelaunch.JournalPath(config, cfg.SessionID), nil
}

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

func (b *bridge) recordHandover(op *journalOp) {
	if b.captureGate != nil {
		op.written = make(chan struct{})
	}
	b.record(op)
}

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
	b.journalRetry = b.cfg.clock().After(rereadDelay)
	if errors.Is(err, ErrJournalUnconfirmed) {
		b.journalFlushing = true
		b.failQueue(ops, err, fmt.Errorf("%w: an earlier batch failed: %v", ErrJournalNotWritten, err))
	} else {
		b.journalOps = append(ops, b.journalOps...)
		b.failQueue(nil, err, err)
	}
	b.markFailedWrite()
}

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

func (b *bridge) indexDurable(records []JournalRecord) {
	b.indexTakes(records)
	for i := range records {
		if r := &records[i]; r.Kind == JournalStopTarget || r.Kind == JournalReleased || r.Kind == JournalWithdrawn && r.Provisional {
			continue
		}
		b.indexJournal(records[i : i+1])
	}
}

func (op *journalOp) release() {
	if op.written != nil && !op.released {
		op.released = true
		close(op.written)
	}
}

func (b *bridge) journalFailed(err error) {
	b.failQueue(nil, err, err)
	if b.journalRetry == nil {
		b.journalRetry = b.cfg.clock().After(rereadDelay)
	}
}

func (b *bridge) failQueue(unconfirmed []*journalOp, err, queuedErr error) {
	queued := b.journalOps
	b.journalOps = nil
	b.unconfirmed = append(b.unconfirmed, b.notifyUnwritable(unconfirmed, err)...)
	kept := b.notifyUnwritable(queued, queuedErr)
	b.journalOps = append(kept, b.journalOps...)
}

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

func (b *bridge) openOutlasted() {
	b.openBound = nil
	err := fmt.Errorf("the journal's open has not ended within %v", untakenReportAfter)
	b.log.Printf("%v; nothing is handed to Claude Code that it does not record", err)
	b.failQueue(nil, err, err)
}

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

func (b *bridge) journalWritable() bool {
	return b.journal != nil && !b.journalDown
}

func (b *bridge) handoverRecord(d delivery, line []byte) JournalRecord {
	return JournalRecord{Kind: JournalHandover, ID: d.id, UUID: d.uuid, LegacyUUID: d.legacy, DispatchMessageID: d.message, Line: line, RowUUID: d.row,
		ReceiptRequired: d.receipts, ClaudePID: b.claudePID, ClaudeStart: b.claudeStart, ClaudeVersion: b.claudeVersion, CaptureID: b.captureID, Reason: d.rerun}
}

func markRecord(kind JournalKind, d delivery) JournalRecord {
	r := JournalRecord{Kind: kind, ID: d.id, UUID: d.uuid}
	if d.rowSeen {
		r.DispatchMessageID, r.ReceiptRequired = d.message, true
	}
	return r
}

func recordUnrecorded(what string, err error) string {
	return fmt.Sprintf("the bridge could not record %s: %v", what, err)
}
