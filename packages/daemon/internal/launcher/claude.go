package launcher

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"golang.org/x/sys/unix"
)

const SavedMarkerSuffix = ".legion-saved"

const saveInterval = 2 * time.Second

const saveTimeout = 10 * time.Second

const tailWindow = 4096

const resumeLookupTimeout = 30 * time.Second

type resumeLookup struct {
	timeout time.Duration
	backoff []time.Duration
}

func (l resumeLookup) bound() time.Duration { return cmp.Or(l.timeout, resumeLookupTimeout) }

func (l resumeLookup) pause(attempt int) time.Duration {
	if len(l.backoff) != 0 {
		return l.backoff[min(attempt, len(l.backoff)-1)]
	}
	return min(500*time.Millisecond<<min(attempt, 3), 4*time.Second)
}

type sessionDial struct {
	clientURL, dsnFile string
	clock              clock.Clock
	lookup             resumeLookup
}

func newSessionDial(env []string, clientURL string, lookup resumeLookup) (sessionDial, error) {
	if clientURL != "" {
		return sessionDial{clientURL: clientURL, lookup: lookup}, nil
	}
	if file := strings.TrimSpace(shimwire.EnvValue(env, ompsessions.DSNFileVariable)); file != "" {
		return sessionDial{dsnFile: file, lookup: lookup}, nil
	}
	return sessionDial{}, fmt.Errorf("%s names no file", ompsessions.DSNFileVariable)
}

func (d sessionDial) url() (string, error) {
	if d.dsnFile == "" {
		return d.clientURL, nil
	}
	return ompsessions.ReadDSN(d.dsnFile)
}

func (d sessionDial) connect(ctx context.Context) (*ompsessions.Conn, error) {
	dsn, err := d.url()
	if err != nil {
		return nil, err
	}
	return ompsessions.ConnectURL(ctx, dsn)
}

func (d sessionDial) dial(parent context.Context, ready func(context.Context, *ompsessions.Conn) error) (*ompsessions.Conn, error) {
	clk := d.clock
	if clk == nil {
		clk = clock.Real()
	}
	bound := d.lookup.bound()
	ctx, cancel := clk.WithTimeout(parent, bound)
	defer cancel()
	for attempt := 0; ; attempt++ {
		dsn, err := d.url()
		if err != nil {
			return nil, err
		}
		conn, err := ompsessions.ConnectURL(ctx, dsn)
		if err == nil {
			if err = ready(ctx, conn); err == nil {
				return conn, nil
			}
			closeSessions(conn)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%v (after %d attempts in %s)", err, attempt+1, bound)
		case <-clk.After(d.lookup.pause(attempt)):
		}
	}
}

func closeSessions(conn *ompsessions.Conn) {
	if conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), sessionDrain)
		_ = conn.Close(ctx)
		cancel()
	}
}

type claudeKeeper struct {
	log                   io.Writer
	sessions              sessionDial
	configDir             string
	session               string
	conn                  *ompsessions.Conn
	tablesOff             bool
	transcript, record    *keptFile
	confirming            atomic.Bool
	restoredSum           [sha256.Size]byte
	rejected              *rejectedTranscript
	appendRow, replaceRow rowWrite
	ctx                   context.Context
	interrupt             context.CancelFunc
	quit                  chan struct{}
	done                  chan struct{}
	saved                 func()
	clock                 clock.Clock
}

type rowWrite func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, mtime time.Time) error

type keptFile struct {
	path    string
	lines   bool
	marker  bool
	extends bool
	keptState
	pending []pendingSave
	stopped bool
}

type pendingSave struct {
	saved, from int64
	sum         [sha256.Size]byte
	dev, ino    uint64
}

type keptState struct {
	saved    int64
	dev, ino uint64
	tail     []byte
	size     int64
	mtime    time.Time
}

func newClaudeKeeper(env []string, resume, clientURL string, log io.Writer) (*claudeKeeper, error) {
	session := shimwire.EnvValue(env, claudelaunch.SessionVariable)
	if session == "" || shimwire.EnvValue(env, ompsessions.StorageVariable) != ompsessions.SQLStorage {
		return nil, nil
	}
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("keep Claude Code session %s: "+format, append([]any{session}, args...)...)
	}
	configDir := shimwire.EnvValue(env, "CLAUDE_CONFIG_DIR")
	if !filepath.IsAbs(configDir) {
		return nil, refuse("CLAUDE_CONFIG_DIR %q is no absolute directory", configDir)
	}
	configDir = filepath.Clean(configDir)
	if !claudelaunch.IsSessionID(session) {
		return nil, refuse("%s is no Claude Code session id", claudelaunch.SessionVariable)
	}
	sessions, err := newSessionDial(env, clientURL, resumeLookup{})
	if err != nil {
		return nil, refuse("%v", err)
	}
	k := &claudeKeeper{log: log, sessions: sessions, configDir: configDir, session: session,
		tablesOff: !ompsessions.CreatesTables(shimwire.EnvValue(env, ompsessions.CreateTableVariable)),
		appendRow: ompsessions.Append, replaceRow: ompsessions.Replace, quit: make(chan struct{}), done: make(chan struct{}),
		transcript: &keptFile{lines: true, marker: resume == "", keptState: keptState{saved: ompsessions.Absent}},
		record:     &keptFile{path: filepath.Join(configDir, "legion-phase-stall-"+session+".json"), keptState: keptState{saved: ompsessions.Absent}}}
	if resume != "" {
		id, err := claudelaunch.ResumeSession(configDir, resume)
		if err != nil {
			return nil, refuse("%v", err)
		}
		if id != session {
			return nil, refuse("the resumed transcript %s is session %s's", resume, id)
		}
		k.transcript.path = filepath.Clean(resume)
	}
	k.ctx, k.interrupt = context.WithCancel(context.Background())
	return k, nil
}

func (k *claudeKeeper) takeSeams(cfg Config) {
	if k == nil {
		return
	}
	k.sessions.lookup, k.saved = cfg.resumeLookup, cfg.keeperSaved
}

func (k *claudeKeeper) open(parent context.Context, conn *ompsessions.Conn) error {
	return k.openForStart(parent, conn, true)
}

func (k *claudeKeeper) openForStart(parent context.Context, conn *ompsessions.Conn, restore bool) error {
	if k == nil {
		closeSessions(conn)
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, k.sessions.lookup.bound())
	defer cancel()
	if conn != nil && k.ensureTables(ctx, conn) != nil {
		closeSessions(conn)
		conn = nil
	}
	if conn == nil {
		var err error
		if conn, err = k.sessions.dial(ctx, k.ensureTables); err != nil {
			return fmt.Errorf("keep Claude Code session %s: %v", k.session, err)
		}
	}
	k.conn = conn
	if !restore {
		return k.checkRestoreForStart(ctx)
	}
	return k.restoreForStart(ctx)
}

func (k *claudeKeeper) checkRestoreForStart(ctx context.Context) error {
	if k.transcript.path == "" {
		return nil
	}
	restoreTranscript := false
	for _, f := range [...]*keptFile{k.transcript, k.record} {
		row, found, err := ompsessions.Read(ctx, k.conn, f.path)
		if err != nil {
			return fmt.Errorf("keep Claude Code session %s: read %s before replacement: %w", k.session, f.path, err)
		}
		if !found {
			continue
		}
		replace, _, err := restoresFile(f.path, row)
		if err == nil && replace {
			err = checkRestoreDirectory(filepath.Dir(f.path), true)
		}
		if err != nil {
			return fmt.Errorf("keep Claude Code session %s: restore %s before replacement: %w", k.session, f.path, err)
		}
		if f == k.transcript {
			restoreTranscript = replace
		}
	}
	marker := k.transcript.path + SavedMarkerSuffix
	info, err := os.Lstat(marker)
	switch {
	case errors.Is(err, os.ErrNotExist):
		err = checkRestoreDirectory(filepath.Dir(marker), restoreTranscript)
	case err == nil && !info.Mode().IsRegular():
		err = fmt.Errorf("is a %s", rolefile.Kind(info.Mode()))
	case err == nil:
		err = unix.Access(marker, unix.W_OK)
	}
	if err != nil {
		return fmt.Errorf("keep Claude Code session %s: check saved marker %s before replacement: %w", k.session, marker, err)
	}
	return nil
}

func checkRestoreDirectory(dir string, create bool) error {
	for {
		info, err := os.Stat(dir)
		switch {
		case err == nil && info.IsDir():
			if err := unix.Access(dir, unix.W_OK|unix.X_OK); err != nil {
				return fmt.Errorf("write in %s: %w", dir, err)
			}
			return nil
		case err == nil:
			return fmt.Errorf("%s is not a directory", dir)
		case !create || !errors.Is(err, os.ErrNotExist):
			return err
		}
		if _, linkErr := os.Lstat(dir); linkErr == nil {
			return err
		} else if !errors.Is(linkErr, os.ErrNotExist) {
			return linkErr
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return err
		}
		dir = parent
	}
}

func (k *claudeKeeper) restoreForStart(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, k.sessions.lookup.bound())
	defer cancel()
	if k.transcript.path == "" {
		return nil
	}
	for _, f := range [...]*keptFile{k.transcript, k.record} {
		if err := k.restore(ctx, f); err != nil {
			return fmt.Errorf("keep Claude Code session %s: restore %s: %v", k.session, f.path, err)
		}
	}
	return writeMarker(k.transcript.path)
}

func (k *claudeKeeper) connect(ctx context.Context) error {
	if k.conn != nil && !k.conn.IsClosed() {
		return nil
	}
	conn, err := k.sessions.connect(ctx)
	if err != nil {
		return err
	}
	if err := k.ensureTables(ctx, conn); err != nil {
		closeSessions(conn)
		return err
	}
	k.conn = conn
	return nil
}

func (k *claudeKeeper) ensureTables(ctx context.Context, conn *ompsessions.Conn) error {
	return ompsessions.EnsureTables(ctx, conn, !k.tablesOff)
}

func (k *claudeKeeper) restore(ctx context.Context, f *keptFile) error {
	row, ok, err := ompsessions.Read(ctx, k.conn, f.path)
	confirm := f == k.transcript && k.confirming.Load()
	if err == nil && !ok && confirm {
		return shimwire.SessionGone
	}
	if err != nil || !ok {
		return err
	}
	if confirm {
		if err := k.checkMessages(ctx, bytes.NewReader(row)); err != nil {
			return err
		}
		k.restoredSum = sha256.Sum256(row)
		if rejected := k.rejected; rejected != nil {
			if err := rejected.restore(f.path, row, k.restoredSum); err != nil {
				return err
			}
			k.rejected = nil
		}
	}
	f.saved, f.tail = int64(len(row)), lastWindow(row)
	replace, extends, err := restoresFile(f.path, row)
	if confirm && err == nil && !extends {
		return errors.New("the local Claude Code transcript differs from the recorded session")
	}
	if err != nil || !extends {
		return err
	}
	if replace {
		if err := writeRestored(f.path, row); err != nil {
			return err
		}
	}
	file, err := openJournalFile(f.path, unix.O_RDONLY)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if confirm && (!info.Mode().IsRegular() || info.Size() != f.saved) {
		return errors.New("the local Claude Code transcript has unrecorded changes")
	}
	f.extends = true
	f.dev, f.ino = fileID(info)
	return nil
}

func restoresFile(path string, row []byte) (replace, extends bool, err error) {
	local, err := readHead(path, len(row)+1)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return true, true, nil
	case err != nil:
		return false, false, err
	case len(local) < len(row) && bytes.HasPrefix(row, local):
		return true, true, nil
	default:
		return false, bytes.HasPrefix(local, row), nil
	}
}

func (k *claudeKeeper) run() {
	if k == nil {
		return
	}
	defer close(k.done)
	clk := k.clock
	if clk == nil {
		clk = clock.Real()
	}
	ticker := clock.NewTicker(clk, saveInterval, false)
	defer ticker.Stop()
	for {
		select {
		case <-k.quit:
			return
		case <-ticker.C():
			ticker.Took()
		}
		ctx, cancel := context.WithTimeout(k.ctx, saveTimeout)
		k.save(ctx)
		cancel()
		if k.saved != nil {
			k.saved()
		}
		ticker.Next()
	}
}

func (k *claudeKeeper) finish(deadline time.Time) {
	if k == nil {
		return
	}
	close(k.quit)
	select {
	case <-k.done:
	case <-time.After(time.Until(deadline)):
		k.interrupt()
		<-k.done
	}
	if time.Now().Before(deadline) {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		k.save(ctx)
		cancel()
	}
	k.close()
}

func (k *claudeKeeper) close() {
	if k == nil {
		return
	}
	k.interrupt()
	closeSessions(k.conn)
}

type rejectedTranscript struct {
	file     os.FileInfo
	original [sha256.Size]byte
	written  [sha256.Size]byte
}

func transcriptSum(file *os.File, size int64) (sum [sha256.Size]byte, err error) {
	hash := sha256.New()
	if _, err := io.CopyN(hash, io.NewSectionReader(file, 0, size), size); err != nil {
		return sum, err
	}
	copy(sum[:], hash.Sum(nil))
	return sum, nil
}

func (k *claudeKeeper) stoppedTranscript() *rejectedTranscript {
	r := k.rejected
	if r == nil {
		return nil
	}
	file, err := openJournalFile(k.transcript.path, unix.O_RDONLY)
	if err != nil {
		return r
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !os.SameFile(r.file, info) || info.Size() <= r.file.Size() {
		return r
	}
	if prefix, err := transcriptSum(file, r.file.Size()); err != nil || prefix != r.written {
		return r
	}
	sum, err := transcriptSum(file, info.Size())
	if err != nil {
		return r
	}
	return &rejectedTranscript{file: info, original: r.original, written: sum}
}

func (r *rejectedTranscript) restore(path string, row []byte, original [sha256.Size]byte) error {
	if original != r.original {
		return errors.New("the recorded Claude Code session changed since the failed start")
	}
	parent, name, err := rolefile.OpenParent(path, 0)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(parent)
	file, err := rolefile.OpenRegular(parent, name, path, unix.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !os.SameFile(r.file, info) || r.file.Size() != info.Size() {
		return errors.New("the rejected transcript was replaced or resized")
	}
	sum, err := transcriptSum(file, info.Size())
	if err != nil || sum != r.written {
		return errors.New("the rejected transcript was changed")
	}
	archive := ".legion-rejected-" + randomID()
	if err := rolefile.RenameNoReplace(parent, name, archive); err != nil {
		return err
	}
	moved, err := rolefile.OpenRegular(parent, archive, archive, unix.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer moved.Close()
	if held, err := moved.Stat(); err != nil || !os.SameFile(info, held) {
		return fmt.Errorf("the transcript changed during recovery; preserved at %s", archive)
	}
	return installRestored(parent, name, row, true)
}

func (k *claudeKeeper) confirmResume(ctx context.Context) error {
	f := k.transcript
	file, err := openJournalFile(f.path, unix.O_RDONLY)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	dev, ino := fileID(info)
	if !f.extends || dev != f.dev || ino != f.ino {
		return errors.New("the Claude Code transcript changed during resume")
	}
	err = k.checkMessages(ctx, io.LimitReader(file, info.Size()))
	if err == nil && info.Size() < f.saved {
		err = errors.New("the Claude Code transcript was shortened during resume")
	}
	if err == nil {
		sum, readErr := transcriptSum(file, f.saved)
		if readErr != nil {
			return readErr
		}
		if sum != k.restoredSum {
			err = errors.New("the recorded messages in the Claude Code transcript changed during resume")
		}
	}
	if err != nil {
		if sum, readErr := transcriptSum(file, info.Size()); readErr == nil && sum != k.restoredSum {
			k.rejected = &rejectedTranscript{file: info, original: k.restoredSum, written: sum}
		}
		return err
	}
	k.confirming.Store(false)
	return nil
}

func (k *claudeKeeper) checkMessages(ctx context.Context, reader io.Reader) error {
	decoder := json.NewDecoder(reader)
	found := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var entry struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionId"`
		}
		if err := decoder.Decode(&entry); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("read the resumed Claude Code transcript: %w", err)
		}
		if entry.Type == "user" || entry.Type == "assistant" {
			if entry.SessionID != k.session {
				return errors.New("the Claude Code transcript contains messages from a different session")
			}
			found = true
		}
	}
	if !found {
		return errors.New("the Claude Code transcript has no messages for the recorded session")
	}
	return nil
}

func (k *claudeKeeper) save(ctx context.Context) {
	if k.confirming.Load() {
		return
	}
	for _, f := range [...]*keptFile{k.transcript, k.record} {
		if f.stopped {
			continue
		}
		if f.path == "" {
			if f.path = k.find(); f.path == "" {
				continue
			}
		}
		if err := k.saveFile(ctx, f); err != nil {
			var moved *ompsessions.MovedError
			if errors.As(err, &moved) {
				f.stopped = true
				k.logf("stops saving %s for the rest of the generation: %v; nothing of it is overwritten", f.path, err)
				continue
			}
			k.logf("could not save %s: %v; it is tried again at the next save", f.path, err)
		}
	}
}

func (k *claudeKeeper) find() string {
	projects := filepath.Join(k.configDir, "projects")
	entries, err := os.ReadDir(projects)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		file := filepath.Join(projects, entry.Name(), k.session+".jsonl")
		if info, err := os.Lstat(file); err == nil && info.Mode().IsRegular() {
			return file
		}
	}
	return ""
}

func (k *claudeKeeper) saveFile(ctx context.Context, f *keptFile) error {
	err := k.saveChanges(ctx, f)
	var moved *ompsessions.MovedError
	if !errors.As(err, &moved) {
		return err
	}
	adopted, readErr := k.adopt(ctx, f, moved.Held)
	switch {
	case readErr != nil:
		return fmt.Errorf("read the row it moved to: %w", readErr)
	case adopted:
		return k.saveChanges(ctx, f)
	}
	return err
}

func (k *claudeKeeper) saveChanges(ctx context.Context, f *keptFile) error {
	file, err := openJournalFile(f.path, unix.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	dev, ino := fileID(info)
	same := f.extends && dev == f.dev && ino == f.ino
	if same && info.Size() == f.size && info.ModTime().Equal(f.mtime) {
		return nil
	}
	if err := k.connect(ctx); err != nil {
		return err
	}
	state := keptState{saved: f.saved, dev: dev, ino: ino, tail: f.tail, size: info.Size(), mtime: info.ModTime()}
	if same && info.Size() >= f.saved {
		from := f.saved - int64(len(f.tail))
		window := make([]byte, info.Size()-from)
		if _, err := file.ReadAt(window, from); err != nil {
			return err
		}
		if bytes.Equal(window[:len(f.tail)], f.tail) {
			added := window[len(f.tail):]
			if f.lines {
				added = added[:bytes.LastIndexByte(added, '\n')+1]
			}
			if len(added) == 0 {
				k.hold(f, state)
				return nil
			}
			state.saved = f.saved + int64(len(added))
			state.tail = lastWindow(window[:len(f.tail)+len(added)])
			return k.saveRow(ctx, f, state, true, added)
		}
	}
	content := make([]byte, info.Size())
	if _, err := file.ReadAt(content, 0); err != nil {
		return err
	}
	if f.lines {
		content = content[:bytes.LastIndexByte(content, '\n')+1]
	}
	if len(content) == 0 {
		return nil
	}
	state.saved, state.tail = int64(len(content)), lastWindow(content)
	return k.saveRow(ctx, f, state, false, content)
}

func (k *claudeKeeper) saveRow(ctx context.Context, f *keptFile, state keptState, appended bool, content []byte) error {
	write, from := k.replaceRow, int64(0)
	if appended {
		write, from = k.appendRow, f.saved
	}
	err := write(ctx, k.conn, f.path, f.saved, content, state.mtime)
	var moved *ompsessions.MovedError
	switch {
	case err == nil:
		k.commit(f, state)
	case errors.Is(err, ompsessions.ErrOpeningMetadata):
		return err
	case !errors.As(err, &moved):
		pending := pendingSave{saved: state.saved, from: from, sum: sha256.Sum256(content), dev: state.dev, ino: state.ino}
		if !slices.Contains(f.pending, pending) {
			f.pending = append(f.pending, pending)
		}
	}
	return err
}

func (k *claudeKeeper) adopt(ctx context.Context, f *keptFile, held int64) (bool, error) {
	if !slices.ContainsFunc(f.pending, func(p pendingSave) bool { return p.saved == held }) {
		return false, nil
	}
	row, ok, err := ompsessions.Read(ctx, k.conn, f.path)
	if err != nil || !ok {
		return false, err
	}
	for _, p := range f.pending {
		if p.saved == int64(len(row)) && sha256.Sum256(row[p.from:]) == p.sum {
			k.commit(f, keptState{saved: p.saved, dev: p.dev, ino: p.ino, tail: lastWindow(row), size: -1})
			return true, nil
		}
	}
	return false, nil
}

func (k *claudeKeeper) commit(f *keptFile, state keptState) {
	f.pending = nil
	k.hold(f, state)
}

func (k *claudeKeeper) hold(f *keptFile, state keptState) {
	f.keptState, f.extends = state, true
	if f.marker && f.saved > 0 {
		if err := writeMarker(f.path); err != nil {
			k.logf("could not mark %s saved: %v; it is tried again at the next save", f.path, err)
			f.size = -1
			return
		}
		f.marker = false
	}
}

func (k *claudeKeeper) logf(format string, args ...any) {
	if k.log != nil {
		fmt.Fprintf(k.log, "legion launcher: Claude Code session %s: "+format+"\n", append([]any{k.session}, args...)...)
	}
}

func openJournalFile(path string, flags int) (*os.File, error) {
	parent, name, err := rolefile.OpenParent(path, 0)
	if err != nil {
		return nil, err
	}
	defer rolefile.CloseWalked(parent)
	return rolefile.OpenRegular(parent, name, path, flags, 0o600)
}

func writeMarker(transcript string) error {
	path := transcript + SavedMarkerSuffix
	marker, err := openJournalFile(path, unix.O_WRONLY|unix.O_CREAT)
	if err != nil {
		return err
	}
	return marker.Close()
}

func writeRestored(path string, content []byte) error {
	parent, name, err := restoreParent(path)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(parent)
	existing, err := rolefile.OpenRegular(parent, name, path, unix.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return installRestored(parent, name, content, true)
	}
	if err != nil {
		return err
	}
	defer existing.Close()
	partial, err := io.ReadAll(io.LimitReader(existing, int64(len(content))))
	if err != nil {
		return err
	}
	if len(partial) >= len(content) || !bytes.HasPrefix(content, partial) {
		return errors.New("the transcript changed before restore")
	}
	return installRestored(parent, name, content, false)
}

func restoreParent(path string) (int, string, error) {
	parent, name, err := rolefile.OpenParent(path, 0)
	if !errors.Is(err, os.ErrNotExist) {
		return parent, name, err
	}
	dir := filepath.Dir(path)
	ancestor, base, err := restoreParent(dir)
	if err != nil {
		return -1, "", err
	}
	defer rolefile.CloseWalked(ancestor)
	if err := rolefile.Mkdirat(ancestor, base, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return -1, "", err
	}
	parent, err = rolefile.OpenAncestor(ancestor, base, dir, 0)
	return parent, filepath.Base(path), err
}

func installRestored(parent int, name string, content []byte, exclusive bool) error {
	temp := ".legion-restore-" + randomID()
	staged, err := rolefile.OpenRegular(parent, temp, temp, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = staged.Write(content)
	if closeErr := staged.Close(); err == nil {
		err = closeErr
	}
	if err == nil && exclusive {
		err = unix.Linkat(parent, temp, parent, name, 0)
	} else if err == nil {
		err = unix.Renameat(parent, temp, parent, name)
	}
	if err != nil || exclusive {
		_ = rolefile.Unlinkat(parent, temp, 0)
	}
	return err
}

func readHead(path string, limit int) ([]byte, error) {
	file, err := openJournalFile(path, unix.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, int64(limit)))
}

func lastWindow(content []byte) []byte {
	return bytes.Clone(content[max(0, len(content)-tailWindow):])
}

func fileID(info os.FileInfo) (dev, ino uint64) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(stat.Dev), stat.Ino
	}
	return 0, 0
}
