package launcher

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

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

const wholeFile = math.MaxInt64

const resumeLookupTimeout = 30 * time.Second

var errRecordChanged = errors.New("the local file no longer holds the saved record at its start, so nothing is saved over the record until it does; " +
	"the next start of the session puts the saved record back")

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
	resumes               bool
	transcript, sources   *keptFile
	record, hostRecords   *keptFile
	loadRow               rowRead
	appendRow, replaceRow rowWrite
	fence                 *ompsessions.KeeperFence
	unfenced              *ompsessions.UnfencedWrite
	claimed               map[string]ompsessions.KeeperRow
	locals                map[string]localFile
	sourcesPending        bool
	rewrites              uint64
	reopened              int
	stale                 bool
	listener              net.Listener
	requests              chan keeperCall
	ctx                   context.Context
	interrupt             context.CancelFunc
	quit                  chan struct{}
	done                  chan struct{}
	saved                 func()
	clock                 clock.Clock
}

type rowRead func(ctx context.Context, conn *ompsessions.Conn, path string) (content []byte, ok bool, err error)

type localFile struct {
	content []byte
	written time.Time
}

type rowWrite func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, mtime time.Time) error

type keptFile struct {
	path    string
	lines   bool
	marker  bool
	list    bool
	lost    bool
	seen    []byte
	grows   bool
	extends bool
	recheck bool
	changed bool
	keptState
	pending   []pendingSave
	stopped   bool
	confirmed confirmedPrefix
}

type confirmedPrefix struct {
	end    int64
	digest hash.Cloner
}

type pendingSave struct {
	state keptState
	from  int64
	sum   [sha256.Size]byte
}

type keptState struct {
	saved, source int64
	spans         []keptSpan
	dev, ino      uint64
	tail          []byte
	digest        hash.Cloner
	size          int64
	mtime         time.Time
}

type keptSpan struct {
	start, end, stored int64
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
	k := &claudeKeeper{log: log, sessions: sessions, configDir: configDir, session: session, resumes: resume != "",
		tablesOff: !ompsessions.CreatesTables(shimwire.EnvValue(env, ompsessions.CreateTableVariable)),
		appendRow: ompsessions.Append, replaceRow: ompsessions.Replace, quit: make(chan struct{}), done: make(chan struct{}),
		requests:    make(chan keeperCall, keeperRequestQueue),
		transcript:  &keptFile{lines: true, marker: resume == "", keptState: keptState{saved: ompsessions.Absent}},
		sources:     &keptFile{list: true, keptState: keptState{saved: ompsessions.Absent}},
		record:      &keptFile{path: filepath.Join(configDir, "legion-phase-stall-"+session+".json"), keptState: keptState{saved: ompsessions.Absent}},
		hostRecords: &keptFile{path: filepath.Join(configDir, "envoy-host-records-"+session+".ndjson"), lines: true, grows: true, keptState: keptState{saved: ompsessions.Absent}}}
	if resume != "" {
		id, err := claudelaunch.ResumeSession(configDir, resume)
		if err != nil {
			return nil, refuse("%v", err)
		}
		if id != session {
			return nil, refuse("the resumed transcript %s is session %s's", resume, id)
		}
		k.nameTranscript(filepath.Clean(resume))
	}
	k.ctx, k.interrupt = context.WithCancel(context.Background())
	return k, nil
}

func (k *claudeKeeper) nameTranscript(path string) {
	k.transcript.path, k.sources.path = path, ompsessions.KeeperSourcesPath(path)
}

func (k *claudeKeeper) takeSeams(cfg Config) {
	if k == nil {
		return
	}
	k.sessions.lookup, k.saved = cfg.resumeLookup, cfg.keeperSaved
}

func (k *claudeKeeper) files() [4]*keptFile {
	return [...]*keptFile{k.transcript, k.record, k.hostRecords, k.sources}
}

func (k *claudeKeeper) open(parent context.Context, conn *ompsessions.Conn) error {
	if k == nil {
		closeSessions(conn)
		return nil
	}
	k.readLocals()
	ctx, cancel := context.WithTimeout(parent, k.sessions.lookup.bound())
	defer cancel()
	var refused error
	ready := func(ctx context.Context, conn *ompsessions.Conn) error {
		if err := k.ensureTables(ctx, conn); err != nil {
			return err
		}
		err := k.acquire(ctx, conn)
		if errors.Is(err, ompsessions.ErrStaleKeeper) || errors.Is(err, ompsessions.ErrKeeperFiles) {
			refused = err
			return nil
		}
		return err
	}
	if conn != nil && ready(ctx, conn) != nil {
		closeSessions(conn)
		conn = nil
	}
	if conn == nil {
		var err error
		if conn, err = k.sessions.dial(ctx, ready); err != nil {
			if k.resumes {
				return fmt.Errorf("resume session %s: %w: %v", k.transcript.path, shimwire.SessionStoreUnreachable, err)
			}
			return fmt.Errorf("keep Claude Code session %s: %v", k.session, err)
		}
	}
	k.conn, k.locals = conn, nil
	if refused != nil {
		return fmt.Errorf("keep Claude Code session %s: %w", k.session, refused)
	}
	if k.fence == nil && k.transcript.path == "" {
		return nil
	}
	for _, f := range k.files() {
		if f.path == "" {
			continue
		}
		if err := k.restore(ctx, f); err != nil {
			return fmt.Errorf("keep Claude Code session %s: restore %s: %w", k.session, f.path, err)
		}
	}
	k.claimed = nil
	if k.transcript.path == "" {
		return nil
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
	k.conn, k.reopened = conn, 0
	for _, f := range k.files() {
		f.confirmed = confirmedPrefix{}
	}
	return nil
}

func (k *claudeKeeper) ensureTables(ctx context.Context, conn *ompsessions.Conn) error {
	return ompsessions.EnsureTables(ctx, conn, !k.tablesOff)
}

func (k *claudeKeeper) restore(ctx context.Context, f *keptFile) error {
	row, ok := k.claimed[f.path]
	if k.fence == nil {
		var err error
		if row.Content, ok, err = k.readRow(ctx, f.path); err != nil {
			return err
		}
	}
	if f.list {
		return k.restoreList(f, row.Content, ok)
	}
	if f == k.transcript && k.resumes && blank(row.Content) {
		return shimwire.SessionGone
	}
	if !ok {
		return nil
	}
	f.saved = int64(len(row.Content))
	local, written, err := readHead(f.path, f.saved+1)
	if err == nil && !bytes.HasPrefix(local, row.Content) {
		local, written, err = readHead(f.path, math.MaxInt64)
	}
	missing := errors.Is(err, os.ErrNotExist)
	switch {
	case err != nil && !missing:
		return err
	case missing && f == k.record && string(bytes.TrimRight(row.Content, "\n")) == ompsessions.KeeperEmptyPhase:
		return nil
	case missing || !bytes.HasPrefix(local, row.Content):
		rest, agrees := f.behind(row.Content, local)
		if !agrees {
			if k.fence == nil {
				if row.Written, _, err = ompsessions.Written(ctx, k.conn, f.path); err != nil {
					return err
				}
			}
			localWins, taken := !f.grows && written.UnixMilli() >= row.Written.UnixMilli(), "saved row"
			if localWins {
				taken = "local file"
			}
			k.logf("%s holds %d bytes, written %s, and its saved row %d bytes, written %s; neither begins with the other: the %s is taken",
				f.path, len(local), stamp(written), len(row.Content), stamp(row.Written), taken)
			if localWins {
				return nil
			}
		}
		if err := writeRestored(f.path, row.Content, rest); err != nil {
			return err
		}
	}
	info, err := os.Lstat(f.path)
	if err != nil {
		return err
	}
	f.extends, f.confirmed = true, confirmedPrefix{}
	f.source, f.tail, f.digest = f.saved, lastWindow(row.Content), digestOf(row.Content)
	f.spans = []keptSpan{{end: f.source}}
	f.dev, f.ino = fileID(info)
	return nil
}

func (k *claudeKeeper) restoreList(f *keptFile, row []byte, ok bool) error {
	if k.fence != nil {
		if _, _, err := readHead(f.path, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		f.saved, f.tail, f.seen = int64(len(row)), row, sourceText(row)
		if k.sourcesPending {
			if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		}
		return writeRestored(f.path, row, nil)
	}
	if !ok && k.transcript.saved == ompsessions.Absent {
		return nil
	}
	if ok {
		f.saved, f.tail, f.seen, f.lost = int64(len(row)), row, row, len(row) == 0
	}
	if len(row) > 0 {
		local, _, err := readHead(f.path, int64(len(row))+1)
		if err != nil && !errors.Is(err, os.ErrNotExist) || bytes.HasPrefix(local, row) {
			return err
		}
		info, err := os.Lstat(k.transcript.path)
		if err == nil && k.transcript.extends && info.Size() == k.transcript.source && bytes.HasPrefix(row, local) {
			return writeRestored(f.path, row, nil)
		}
		f.lost = true
	}
	err := os.Remove(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	f.lost = true
	return err
}

func stamp(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }

func (k *claudeKeeper) readLocals() {
	if k.fence == nil {
		return
	}
	path := cmp.Or(k.transcript.path, k.find())
	k.locals = make(map[string]localFile)
	for _, path := range []string{path, ompsessions.KeeperSourcesPath(path), k.hostRecords.path} {
		if content, written, err := readHead(path, math.MaxInt64); err == nil {
			k.locals[path] = localFile{content, written}
		}
	}
}

func (k *claudeKeeper) unsaved(path string, row []byte) ([]byte, time.Time) {
	local, there := k.locals[path]
	if !there {
		return nil, time.Time{}
	}
	f := k.transcript
	if path == k.hostRecords.path {
		f = k.hostRecords
	}
	rest, agrees := f.behind(row, local.content)
	if !agrees || bytes.Equal(row, local.content) {
		return nil, time.Time{}
	}
	return storable(f.complete(rest)), local.written
}

func storable(lines []byte) []byte {
	end := 0
	for line := range bytes.Lines(lines) {
		if !utf8.Valid(line) || bytes.IndexByte(line, 0) >= 0 {
			break
		}
		end += len(line)
	}
	return lines[:end]
}

func (f *keptFile) behind(row, local []byte) (rest []byte, agrees bool) {
	if !f.lines {
		return nil, bytes.HasPrefix(bytes.TrimRight(row, "\n"), bytes.TrimRight(local, "\n"))
	}
	for {
		row, local = bytes.TrimLeft(row, "\n"), bytes.TrimLeft(local, "\n")
		if len(row) == 0 || len(local) == 0 {
			return local, true
		}
		saved, savedRest, _ := bytes.Cut(row, []byte{'\n'})
		line, lineRest, ended := bytes.Cut(local, []byte{'\n'})
		if !bytes.Equal(saved, line) {
			return nil, !ended
		}
		row, local = savedRest, lineRest
	}
}

func (f *keptFile) holdsRecords() bool {
	return f.grows && f.extends && (f.source > int64(len(f.tail)) || !blank(f.tail))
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
		case call := <-k.requests:
			k.serve(call)
			continue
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
	if k.listener != nil {
		_ = k.listener.Close()
	}
	k.interrupt()
	closeSessions(k.conn)
}

func (k *claudeKeeper) save(ctx context.Context) {
	if k.stale {
		return
	}
	bound := true
	if err := k.bind(ctx, k.transcript); err != nil {
		k.saveFailure(ctx, k.transcript, err)
		bound = false
	}
	length := int64(0)
	if info, err := os.Lstat(k.transcript.path); err == nil {
		length = info.Size()
	}
	if bound && k.keep(ctx, k.sources, wholeFile) {
		k.keep(ctx, k.transcript, length)
	}
	if k.stale {
		return
	}
	k.keep(ctx, k.record, wholeFile)
	if !k.stale {
		k.keep(ctx, k.hostRecords, wholeFile)
	}
}

func (k *claudeKeeper) keep(ctx context.Context, f *keptFile, upTo int64) (settled bool) {
	if f.stopped || f.path == "" {
		return true
	}
	return k.saveFailure(ctx, f, k.saveFile(ctx, f, upTo))
}

func (k *claudeKeeper) saveFailure(ctx context.Context, f *keptFile, err error) bool {
	var moved *ompsessions.MovedError
	logged := f.changed
	f.changed = errors.Is(err, errRecordChanged)
	if errors.Is(err, ompsessions.ErrStaleKeeper) {
		k.stale = true
		k.logf("stops saving for the rest of the generation: %v; nothing of it is overwritten", err)
		return false
	}
	if errors.As(err, &moved) {
		if err = k.markIncomplete(ctx, f); err == nil {
			f.stopped = true
			k.logf("stops saving %s for the rest of the generation: %v; nothing of it is overwritten", f.path, moved)
			return true
		}
	}
	if errors.Is(err, ompsessions.ErrStaleKeeper) {
		k.stale = true
	}
	if err != nil && !(f.changed && logged) {
		k.logf("could not save %s: %v; it is tried again at the next save", cmp.Or(f.path, "the transcript"), err)
	}
	return err == nil
}

func sourceText(content []byte) []byte {
	var text []byte
	for line := range bytes.Lines(content) {
		if !bytes.Equal(line, []byte{'\n'}) {
			text = append(text, line...)
		}
	}
	return text
}

func (k *claudeKeeper) incompleteSources() []byte {
	return ompsessions.KeeperIncompleteSources(k.session)
}

func (k *claudeKeeper) captureSources(files ompsessions.KeeperFiles, transcript, sources ompsessions.KeeperRow, pending bool) ompsessions.KeeperRow {
	saved := sourceText(sources.Content)
	local, present := k.locals[files.Sources]
	list := sourceText(local.content)
	conversation, onDisk := k.locals[files.Transcript]
	rest, agrees := k.transcript.behind(transcript.Content, conversation.content)
	covered := !onDisk || agrees && len(rest) == 0
	complete := wholeLines(list)
	if !onDisk || agrees {
		switch {
		case pending && !present && covered:
			return sources
		case pending && complete && blank(transcript.Content):
			return ompsessions.KeeperRow{Content: list, Written: local.written}
		case wholeLines(saved):
			if present && complete && bytes.HasPrefix(list, saved) {
				return ompsessions.KeeperRow{Content: list, Written: local.written}
			}
			if covered && (!present || bytes.HasPrefix(saved, list) && (len(list) == 0 || complete)) {
				return sources
			}
		}
	}
	if complete && bytes.HasPrefix(list, saved) {
		saved = list
	}
	mark := k.incompleteSources()
	if !bytes.Contains(saved, mark) {
		saved = append(bytes.Clone(saved), mark...)
	}
	return ompsessions.KeeperRow{Content: saved, Written: local.written}
}

func (k *claudeKeeper) markIncomplete(ctx context.Context, f *keptFile) error {
	if !f.list || k.transcript.stopped {
		return nil
	}
	row, ok, err := k.readRow(ctx, f.path)
	mark := k.incompleteSources()
	if err != nil || !ok || bytes.Contains(sourceText(row), mark) {
		return err
	}
	return k.appendRow(ctx, k.conn, f.path, int64(len(row)), mark, time.Now())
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

func (k *claudeKeeper) saveFile(ctx context.Context, f *keptFile, upTo int64) error {
	err := k.saveChanges(ctx, f, upTo)
	var moved *ompsessions.MovedError
	if !errors.As(err, &moved) {
		return err
	}
	adopted, readErr := k.adopt(ctx, f, moved.Held)
	switch {
	case readErr != nil:
		return fmt.Errorf("read the row it moved to: %w", readErr)
	case adopted:
		return k.saveChanges(ctx, f, upTo)
	}
	return err
}

func (k *claudeKeeper) saveChanges(ctx context.Context, f *keptFile, upTo int64) error {
	if f.list {
		return k.saveList(ctx, f)
	}
	file, err := rolefile.OpenRegular(unix.AT_FDCWD, f.path, f.path, unix.O_RDONLY, 0)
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
	state := keptState{size: min(info.Size(), upTo), mtime: info.ModTime()}
	state.dev, state.ino = fileID(info)
	same := state.dev == f.dev && state.ino == f.ino
	if f.extends && same && !f.recheck && state.size == f.size && state.mtime.Equal(f.mtime) {
		return nil
	}
	if f.extends && state.size >= f.source {
		window := make([]byte, state.size-f.source+int64(len(f.tail)))
		if _, err := file.ReadAt(window, f.source-int64(len(f.tail))); err != nil {
			return err
		}
		keeps := bytes.Equal(window[:len(f.tail)], f.tail)
		if keeps && (f.recheck || !same) {
			prefix := sha256.New()
			if _, err := io.Copy(prefix, io.NewSectionReader(file, 0, f.source)); err != nil {
				return err
			}
			if keeps = bytes.Equal(prefix.Sum(nil), f.digest.Sum(nil)); keeps {
				f.recheck = false
			}
		}
		if keeps {
			added := f.complete(window[len(f.tail):])
			state.saved, state.source = f.saved+int64(len(added)), f.source+int64(len(added))
			state.tail, state.digest, state.spans = f.tail, f.digest, f.spans
			if len(added) == 0 {
				k.hold(f, state)
				return nil
			}
			state.tail = lastWindow(window[:len(f.tail)+len(added)])
			if state.digest, err = f.digest.Clone(); err != nil {
				return err
			}
			_, _ = state.digest.Write(added)
			state.spans = extendSpans(f.spans, keptSpan{start: f.source, end: state.source, stored: f.saved})
			return k.saveRow(ctx, f, state, true, added)
		}
	}
	if f.holdsRecords() {
		return errRecordChanged
	}
	content := make([]byte, state.size)
	if _, err := file.ReadAt(content, 0); err != nil {
		return err
	}
	if content = f.complete(content); len(content) == 0 {
		return nil
	}
	if f.extends && f == k.transcript {
		k.rewrites++
	}
	f.extends, f.recheck, f.confirmed = false, false, confirmedPrefix{}
	state.saved, state.source = int64(len(content)), int64(len(content))
	if k.fence != nil {
		state.saved = max(state.saved, f.saved+1)
	}
	state.tail, state.digest, state.spans = lastWindow(content), digestOf(content), []keptSpan{{end: state.source}}
	return k.saveRow(ctx, f, state, false, content)
}

func (k *claudeKeeper) saveList(ctx context.Context, f *keptFile) error {
	list, written, err := readList(f.path)
	if k.fence != nil {
		list = sourceText(list)
	}
	unread := err != nil && !errors.Is(err, os.ErrNotExist)
	if k.fence != nil && len(f.seen) > 0 && !bytes.HasPrefix(list, f.seen) && !(wholeLines(list) && bytes.HasPrefix(f.seen, list)) {
		f.lost = true
	}
	switch {
	case f.lost:
	case unread:
		k.logf("cannot read %s: %v; the source evidence is incomplete until a later save", f.path, err)
	case bytes.HasPrefix(list, f.seen):
		f.seen = list
	case !bytes.HasSuffix(list, []byte("\n")) || !bytes.HasPrefix(f.seen, list):
		f.lost = true
		k.logf("%s no longer extends its source evidence; the saved list stays incomplete", f.path)
	}
	var want []byte
	if !f.lost && !unread && wholeLines(f.seen) {
		want = f.seen
	}
	if k.fence != nil && k.sourcesPending && !f.lost && len(want) == 0 {
		return nil
	}
	if k.fence != nil {
		saved := sourceText(f.tail)
		if len(want) == 0 {
			if len(saved) == 0 && len(list) == 0 && !f.lost && !unread {
				return nil
			}
			want = saved
			if !bytes.Contains(saved, k.incompleteSources()) {
				want = append(bytes.Clone(saved), k.incompleteSources()...)
			}
			f.lost = true
		}
		if bytes.Equal(want, saved) && len(f.pending) == 0 {
			return nil
		}
		appended := !k.sourcesPending
		content := want
		if appended {
			if !bytes.HasPrefix(want, saved) {
				return errors.New("the source list no longer extends its saved evidence")
			}
			content = want[len(saved):]
		}
		state := keptState{saved: int64(len(content)), tail: want, mtime: written}
		if appended {
			state.saved = max(state.saved+f.saved, f.saved+1)
		} else {
			state.saved = max(state.saved, f.saved+1)
		}
		if err := k.saveRow(ctx, f, state, appended, content); err != nil {
			return err
		}
		k.sourcesPending = false
		return nil
	}
	if bytes.Equal(want, f.tail) && len(f.pending) == 0 {
		return nil
	}
	if err := k.connect(ctx); err != nil {
		return err
	}
	added, appended := want, len(want) > len(f.tail) && f.saved != ompsessions.Absent
	if appended {
		added = want[len(f.tail):]
	}
	return k.saveRow(ctx, f, keptState{saved: int64(len(want)), tail: want, mtime: written}, appended, added)
}

func readList(path string) (list []byte, written time.Time, err error) {
	file, err := rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY, 0)
	if err != nil {
		return nil, time.Now(), err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, time.Now(), err
	}
	if list, err = io.ReadAll(file); err != nil {
		return nil, time.Now(), err
	}
	return list, info.ModTime(), nil
}

func wholeLines(content []byte) bool {
	lines, valid := ompsessions.KeeperSourceLines(content)
	return valid && len(lines) > 0
}

func (f *keptFile) complete(content []byte) []byte {
	if f.lines {
		return content[:bytes.LastIndexByte(content, '\n')+1]
	}
	return content
}

func extendSpans(spans []keptSpan, added keptSpan) []keptSpan {
	extended := slices.Clone(spans)
	if last := len(extended) - 1; last >= 0 && extended[last].stored+extended[last].end-extended[last].start == added.stored {
		extended[last].end = added.end
		return extended
	}
	return append(extended, added)
}

func (k *claudeKeeper) saveRow(ctx context.Context, f *keptFile, state keptState, appended bool, content []byte) error {
	if err := k.connect(ctx); err != nil {
		return err
	}
	write, from := k.replaceRow, int64(0)
	if appended {
		write, from = k.appendRow, f.saved
	}
	err := write(ctx, k.conn, f.path, f.saved, content, state.mtime)
	var moved *ompsessions.MovedError
	switch {
	case err == nil:
		k.commit(f, state)
	case errors.Is(err, ompsessions.ErrOpeningMetadata), errors.Is(err, ompsessions.ErrStaleKeeper):
		return err
	case !errors.As(err, &moved):
		padding := max(0, int(state.saved-from)-len(content))
		sum := sha256.Sum256(slices.Concat(content, bytes.Repeat([]byte{'\n'}, padding)))
		if !slices.ContainsFunc(f.pending, func(p pendingSave) bool {
			return p.state.saved == state.saved && p.from == from && p.sum == sum
		}) {
			f.pending = append(f.pending, pendingSave{state: state, from: from, sum: sum})
		}
	}
	return err
}

func (k *claudeKeeper) adopt(ctx context.Context, f *keptFile, held int64) (bool, error) {
	if !slices.ContainsFunc(f.pending, func(p pendingSave) bool { return p.state.saved == held }) {
		return false, nil
	}
	row, ok, err := k.readRow(ctx, f.path)
	if err != nil || !ok {
		return false, err
	}
	for _, p := range f.pending {
		if p.state.saved == int64(len(row)) && sha256.Sum256(row[p.from:]) == p.sum {
			p.state.size = -1
			k.commit(f, p.state)
			return true, nil
		}
	}
	return false, nil
}

func (k *claudeKeeper) commit(f *keptFile, state keptState) {
	f.pending = nil
	k.hold(f, state)
	if f.list && k.fence != nil {
		k.sourcesPending = false
	}
}

func (k *claudeKeeper) hold(f *keptFile, state keptState) {
	f.keptState, f.extends = state, true
	if f.marker && f.source > 0 {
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

func writeMarker(transcript string) error {
	path := transcript + SavedMarkerSuffix
	marker, err := rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_WRONLY|unix.O_CREAT, 0o600)
	if err != nil {
		return err
	}
	return marker.Close()
}

func writeRestored(path string, row, rest []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	staged, err := os.CreateTemp(filepath.Dir(path), ".legion-restore-*")
	if err != nil {
		return err
	}
	if _, err = staged.Write(row); err == nil {
		_, err = staged.Write(rest)
	}
	if err == nil {
		err = staged.Sync()
	}
	if closeErr := staged.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(staged.Name(), path)
	}
	if err != nil {
		_ = os.Remove(staged.Name())
	}
	return err
}

func readHead(path string, limit int64) (head []byte, written time.Time, err error) {
	file, err := rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY, 0)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	head, err = io.ReadAll(io.LimitReader(file, limit))
	return head, info.ModTime(), err
}

func lastWindow(content []byte) []byte {
	return bytes.Clone(content[max(0, len(content)-tailWindow):])
}

func digestOf(content []byte) hash.Cloner {
	digest := sha256.New().(hash.Cloner)
	_, _ = digest.Write(content)
	return digest
}

func blank(row []byte) bool { return len(bytes.Trim(row, "\n")) == 0 }

func fileID(info os.FileInfo) (dev, ino uint64) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(stat.Dev), stat.Ino
	}
	return 0, 0
}
