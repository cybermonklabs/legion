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
	"math"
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

// SourcesSuffix ends the name of the list that claude-envoy keeps beside a transcript, of the other sessions whose words it
// holds (packages/claude-envoy/src/transcript-sources.ts).
const SourcesSuffix = ".envoy-sources.ndjson"

const saveInterval = 2 * time.Second

const saveTimeout = 10 * time.Second

const tailWindow = 4096

const wholeFile = math.MaxInt64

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
	transcript, sources   *keptFile
	record                *keptFile
	readRow               rowRead
	appendRow, replaceRow rowWrite
	ctx                   context.Context
	interrupt             context.CancelFunc
	quit                  chan struct{}
	done                  chan struct{}
	saved                 func()
	clock                 clock.Clock
}

type rowRead func(ctx context.Context, conn *ompsessions.Conn, path string) (content []byte, ok bool, err error)

type rowWrite func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, mtime time.Time) error

type keptFile struct {
	path    string
	lines   bool
	marker  bool
	list    bool
	lost    bool
	seen    []byte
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
		readRow:   ompsessions.Read, appendRow: ompsessions.Append, replaceRow: ompsessions.Replace, quit: make(chan struct{}), done: make(chan struct{}),
		transcript: &keptFile{lines: true, marker: resume == "", keptState: keptState{saved: ompsessions.Absent}},
		sources:    &keptFile{list: true, keptState: keptState{saved: ompsessions.Absent}},
		record:     &keptFile{path: filepath.Join(configDir, "legion-phase-stall-"+session+".json"), keptState: keptState{saved: ompsessions.Absent}}}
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
	k.transcript.path = path
	k.sources.path = strings.TrimSuffix(path, ".jsonl") + SourcesSuffix
}

func (k *claudeKeeper) takeSeams(cfg Config) {
	if k == nil {
		return
	}
	k.sessions.lookup, k.saved = cfg.resumeLookup, cfg.keeperSaved
}

func (k *claudeKeeper) open(parent context.Context, conn *ompsessions.Conn) error {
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
	if k.transcript.path == "" {
		return nil
	}
	for _, f := range [...]*keptFile{k.transcript, k.sources, k.record} {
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

// restore puts a saved row back on the disk, and leaves a file that is longer or differs as it is. The list of sources has rules
// of its own, and its row is read after the transcript's: a save of another pod between the two leaves no older list that way.
func (k *claudeKeeper) restore(ctx context.Context, f *keptFile) error {
	row, ok, err := k.readRow(ctx, k.conn, f.path)
	if err == nil && f.list {
		return k.restoreList(f, row, ok)
	}
	if err != nil || !ok {
		return err
	}
	f.saved, f.tail = int64(len(row)), lastWindow(row)
	local, err := readHead(f.path, len(row)+1)
	switch {
	case errors.Is(err, os.ErrNotExist) || err == nil && len(local) < len(row) && bytes.HasPrefix(row, local):
		if err := writeRestored(f.path, row); err != nil {
			return err
		}
	case err != nil:
		return err
	case !bytes.HasPrefix(local, row):
		return nil
	}
	info, err := os.Lstat(f.path)
	if err != nil {
		return err
	}
	f.extends = true
	f.dev, f.ino = fileID(info)
	return nil
}

// restoreList leaves a list of sources that goes on from the saved one, and puts the saved one back where the disk has none or
// only its beginning. It does that only beside a transcript that the table holds to its last byte: the saved list says nothing
// about later rows. Any other list can be older than the transcript, so it is removed, and then no later list is saved. An empty
// row says that the list was lost before, so it stays empty in each later pod too.
func (k *claudeKeeper) restoreList(f *keptFile, row []byte, ok bool) error {
	if !ok && k.transcript.saved == ompsessions.Absent {
		return nil
	}
	if ok {
		f.saved, f.tail, f.seen, f.lost = int64(len(row)), row, row, len(row) == 0
	}
	if len(row) > 0 {
		local, err := readHead(f.path, len(row)+1)
		if err != nil && !errors.Is(err, os.ErrNotExist) || bytes.HasPrefix(local, row) {
			return err
		}
		info, err := os.Lstat(k.transcript.path)
		if err == nil && k.transcript.extends && info.Size() == k.transcript.saved && bytes.HasPrefix(row, local) {
			return writeRestored(f.path, row)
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

// save reads the length of the transcript before it reads the list of sources, saves the transcript no further than that, and
// leaves it out of a pass that could not save the list: a later pod must find no words whose session is missing from a list
// that calls itself whole. A list that another writer moved holds the transcript back only until markIncomplete has succeeded.
func (k *claudeKeeper) save(ctx context.Context) {
	if k.transcript.path == "" {
		if path := k.find(); path != "" {
			k.nameTranscript(path)
		}
	}
	length := int64(0)
	if info, err := os.Lstat(k.transcript.path); err == nil {
		length = info.Size()
	}
	if k.keep(ctx, k.sources, wholeFile) {
		k.keep(ctx, k.transcript, length)
	}
	k.keep(ctx, k.record, wholeFile)
}

func (k *claudeKeeper) keep(ctx context.Context, f *keptFile, upTo int64) (settled bool) {
	if f.stopped || f.path == "" {
		return true
	}
	err := k.saveFile(ctx, f, upTo)
	var moved *ompsessions.MovedError
	if errors.As(err, &moved) {
		if err = k.markIncomplete(ctx, f); err == nil {
			f.stopped = true
			k.logf("stops saving %s for the rest of the generation: %v; nothing of it is overwritten", f.path, moved)
			return true
		}
	}
	if err != nil {
		k.logf("could not save %s: %v; it is tried again at the next save", f.path, err)
	}
	return err == nil
}

// markIncomplete adds a line to a list of sources that another writer moved. That list lacks the sources that only this launcher
// saw, and the rows it saves from now on come from them too, so without the line a later pod would take the list for whole. An
// empty row gets the line as well: the other writer can fill it again. A launcher that saves no more rows leaves the list alone.
func (k *claudeKeeper) markIncomplete(ctx context.Context, f *keptFile) error {
	if !f.list || k.transcript.stopped {
		return nil
	}
	row, ok, err := k.readRow(ctx, k.conn, f.path)
	mark := fmt.Appendf(nil, "{\"session\":%q,\"complete\":false,\"sources\":[]}\n", k.session)
	if err != nil || !ok || bytes.Contains(row, mark) {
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
	dev, ino := fileID(info)
	size := min(info.Size(), upTo)
	same := f.extends && dev == f.dev && ino == f.ino
	if same && size == f.size && info.ModTime().Equal(f.mtime) {
		return nil
	}
	if err := k.connect(ctx); err != nil {
		return err
	}
	state := keptState{saved: f.saved, dev: dev, ino: ino, tail: f.tail, size: size, mtime: info.ModTime()}
	if same && size >= f.saved {
		from := f.saved - int64(len(f.tail))
		window := make([]byte, size-from)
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
	content := make([]byte, size)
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

// saveList saves the list of sources as far as the launcher saw it grow, in whole lines, and empties its row where it cannot tell:
// claude-envoy reads an empty list as unknown, but one cut at the end of a line as whole. A list on the disk that has only the
// first of those lines changes nothing, since the saved one names at least as much. One that is gone, cut elsewhere or goes on
// otherwise has lost a line for good, whatever it holds later.
func (k *claudeKeeper) saveList(ctx context.Context, f *keptFile) error {
	list, written, err := readList(f.path)
	unread := err != nil && !errors.Is(err, os.ErrNotExist)
	switch {
	case f.lost:
	case unread:
		k.logf("cannot read %s: %v; the table keeps no list in its place", f.path, err)
	case bytes.HasPrefix(list, f.seen):
		f.seen = list
	case !bytes.HasSuffix(list, []byte("\n")) || !bytes.HasPrefix(f.seen, list):
		f.lost = true
		k.logf("%s does not go on from what it held; the table keeps an empty list for this session from now on", f.path)
	}
	var want []byte
	if !f.lost && !unread && wholeLines(f.seen) {
		want = f.seen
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

// wholeLines reports whether content is one or more finished lines of JSON. PostgreSQL would refuse each save of a zero byte or
// of broken UTF-8, which JSON does not have, and the transcript would wait for that save for ever.
func wholeLines(content []byte) bool {
	if !utf8.Valid(content) || !bytes.HasSuffix(content, []byte("\n")) {
		return false
	}
	for line := range bytes.Lines(content) {
		if !json.Valid(line) {
			return false
		}
	}
	return true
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
	row, ok, err := k.readRow(ctx, k.conn, f.path)
	if err != nil || !ok {
		return false, err
	}
	for _, p := range f.pending {
		if p.saved == int64(len(row)) && sha256.Sum256(row[p.from:]) == p.sum {
			tail := row
			if !f.list {
				tail = lastWindow(row)
			}
			k.commit(f, keptState{saved: p.saved, dev: p.dev, ino: p.ino, tail: tail, size: -1})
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

func writeMarker(transcript string) error {
	path := transcript + SavedMarkerSuffix
	marker, err := rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_WRONLY|unix.O_CREAT, 0o600)
	if err != nil {
		return err
	}
	return marker.Close()
}

func writeRestored(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	staged, err := os.CreateTemp(filepath.Dir(path), ".legion-restore-*")
	if err != nil {
		return err
	}
	_, err = staged.Write(content)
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

func readHead(path string, limit int) ([]byte, error) {
	file, err := rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY, 0)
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
