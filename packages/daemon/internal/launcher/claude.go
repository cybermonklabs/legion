package launcher

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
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
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/agentrun/codex"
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
	program               keptProgram
	sessions              sessionDial
	configDir             string
	session               string
	conn                  *ompsessions.Conn
	tablesOff             bool
	resumes               bool
	ordered               bool
	transcript, sources   *keptFile
	record, hostRecords   *keptFile
	confirming            atomic.Bool
	restoredSum           [sha256.Size]byte
	rejected              *rejectedTranscript
	appendRow, replaceRow rowWrite
	fence                 *ompsessions.KeeperFence
	claimFence            *ompsessions.KeeperFence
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
	missed                error
	told                  func(missed error)
	clock                 clock.Clock
	placeholder           bool
	earlier               []*keptConversation
	mu                    sync.Mutex
	heard                 string
	opened                []string
}

type keptConversation struct {
	session               string
	conn                  *ompsessions.Conn
	reopened              int
	transcript, sources   *keptFile
	record, hostRecords   *keptFile
	fence                 *ompsessions.KeeperFence
	unfenced              *ompsessions.UnfencedWrite
	claimed               map[string]ompsessions.KeeperRow
	locals                map[string]localFile
	sourcesPending        bool
	appendRow, replaceRow rowWrite
	rewrites              uint64
	ordered, placeholder  bool
}

type localFile struct {
	content []byte
	written time.Time
	err     error
}

type rowWrite func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, mtime time.Time) error

type keptFile struct {
	path    string
	lines   bool
	marker  bool
	list    bool
	seen    []byte
	grows   bool
	extends bool
	recheck bool
	changed bool
	keptState
	pending   []pendingSave
	stopped   bool
	lost      error
	confirmed confirmedPrefix
	restored  time.Time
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

func (k *claudeKeeper) newWorkspace(parent context.Context, env []string, log io.Writer) (time.Time, error) {
	if k == nil || !k.ordered || k.conn == nil {
		return time.Time{}, nil
	}
	ctx, cancel := context.WithTimeout(parent, k.sessions.lookup.bound())
	defer cancel()
	written, found, err := ompsessions.Written(ctx, k.conn, k.transcript.path)
	if err != nil {
		return time.Time{}, fmt.Errorf("resume session %s: %w: %v", k.transcript.path, shimwire.SessionStoreUnreachable, err)
	}
	if !found {
		return time.Time{}, nil
	}
	return workspaceMadeAfter(written, env, k.transcript.path, log), nil
}

type keptProgram struct {
	name    string
	dir     func(command shimwire.LauncherStart, env []string) string
	find    func(dir, session string) (string, error)
	keeps   func(dir, file, session string) bool
	ordered func(dir, directory, session string) string
}

var claudeProgram = keptProgram{
	name: "Claude Code", dir: agentConfig,
	find: func(dir, session string) (string, error) {
		return rolefile.FindBelow(filepath.Join(dir, "projects"), session+".jsonl")
	},
	keeps: func(dir, file, session string) bool {
		id, err := claudelaunch.ResumeSession(dir, file)
		return err == nil && id == session
	},
	ordered: func(dir, directory, session string) string {
		return claudelaunch.TranscriptPath(dir, claudelaunch.Resolved(directory), session)
	},
}

var keptPrograms = map[string]keptProgram{
	shimwire.AgentProgramClaudeCode: claudeProgram,
	shimwire.AgentProgramCodex: {
		name: "Codex",
		dir: func(_ shimwire.LauncherStart, env []string) string {
			return filepath.Join(shimwire.EnvValue(env, "XDG_STATE_HOME"), codexHomeDir)
		},
		find: func(dir, session string) (string, error) {
			files, err := codex.Files(dir, session)
			if err != nil || len(files) == 0 {
				return "", err
			}
			return files[len(files)-1], nil
		},
		keeps: codex.Keeps,
	},
}

func agentKeeper(command shimwire.LauncherStart, env []string, clientURL string, log io.Writer) (*claudeKeeper, error) {
	order := command.Agent
	if order == nil {
		return newClaudeKeeper(env, command.ResumeFile, clientURL, log)
	}
	program, keeps := keptPrograms[order.Program]
	if !keeps {
		return nil, nil // The program keeps its own conversations.
	}
	session := order.Conversation
	var claimFence *ompsessions.KeeperFence
	if command.Claim != "" {
		digest := sha256.Sum256([]byte("legion-launcher-claim:" + command.Claim))
		claimFence = &ompsessions.KeeperFence{Session: fmt.Sprintf("%x-%x-%x-%x-%x",
			digest[:4], digest[4:6], digest[6:8], digest[8:10], digest[10:16])}
		session = cmp.Or(session, claimFence.Session)
	}
	k, err := newKeeper(program, mergeEnv(env, []string{
		claudelaunch.SessionVariable + "=" + cmp.Or(session, claudelaunch.NewSessionID()),
		"CLAUDE_CONFIG_DIR=" + program.dir(command, env),
	}), "", clientURL, log)
	if k == nil {
		return k, err
	}
	k.claimFence = claimFence
	if order.Conversation == "" {
		k.placeholder = true
		return k, err
	}
	if program.ordered != nil {
		k.nameTranscript(program.ordered(k.configDir, order.Directory, k.session))
	}
	k.ordered = true
	return k, nil
}

func claudeResumeInWorkspace(command shimwire.LauncherStart, env []string) string {
	session, configDir, dir := shimwire.EnvValue(env, claudelaunch.SessionVariable), shimwire.EnvValue(env, "CLAUDE_CONFIG_DIR"), shimwire.EnvValue(env, "LEGION_WORKSPACE")
	if command.Agent != nil || command.ResumeFile == "" || session == "" || configDir == "" || dir == "" ||
		command.ResumeFile != claudelaunch.TranscriptPath(configDir, dir, session) {
		return command.ResumeFile
	}
	return claudelaunch.TranscriptPath(configDir, claudelaunch.Resolved(dir), session)
}

func (k *claudeKeeper) keep(session string) {
	k.session, k.sourcesPending = session, false
	k.transcript = &keptFile{lines: true, marker: true, keptState: keptState{saved: ompsessions.Absent}}
	k.sources = &keptFile{list: true, keptState: keptState{saved: ompsessions.Absent}}
	k.record = &keptFile{path: filepath.Join(k.configDir, "legion-phase-stall-"+session+".json"), keptState: keptState{saved: ompsessions.Absent}}
	k.hostRecords = &keptFile{path: filepath.Join(k.configDir, "envoy-host-records-"+session+".ndjson"), lines: true, grows: true,
		keptState: keptState{saved: ompsessions.Absent}}
}

func (k *claudeKeeper) current() keptConversation {
	return keptConversation{session: k.session, conn: k.conn, reopened: k.reopened, transcript: k.transcript, sources: k.sources,
		record: k.record, hostRecords: k.hostRecords, fence: k.fence, unfenced: k.unfenced, claimed: k.claimed, locals: k.locals,
		sourcesPending: k.sourcesPending, appendRow: k.appendRow, replaceRow: k.replaceRow, rewrites: k.rewrites,
		ordered: k.ordered, placeholder: k.placeholder}
}

func (k *claudeKeeper) take(c keptConversation) {
	k.session, k.transcript, k.sources, k.record, k.hostRecords = c.session, c.transcript, c.sources, c.record, c.hostRecords
	k.fence, k.unfenced, k.claimed, k.locals = c.fence, c.unfenced, c.claimed, c.locals
	k.sourcesPending, k.rewrites, k.ordered, k.placeholder = c.sourcesPending, c.rewrites, c.ordered, c.placeholder
	k.reopened = k.conn.Reopened()
	if c.conn != k.conn || c.reopened != k.reopened {
		k.readAgain()
	}
	if c.fence != nil {
		k.appendRow, k.replaceRow = c.appendRow, c.replaceRow
	}
}

func (k *claudeKeeper) rotate(ctx context.Context) {
	k.mu.Lock()
	opened := k.opened
	k.opened = nil
	k.mu.Unlock()
	for i, session := range opened {
		switch {
		case !claudelaunch.IsSessionID(session):
			k.logf("does not keep the conversation %q, which is no session id", session)
			continue
		case session == k.session:
			continue
		}
		left := k.current()
		if err := k.turnTo(ctx, session); err != nil {
			k.take(left)
			k.mu.Lock()
			k.opened = append(slices.Clone(opened[i:]), k.opened...)
			k.mu.Unlock()
			if errors.Is(err, ompsessions.ErrStaleKeeper) {
				k.stale = true
				k.logf("stops saving for the rest of the generation: %v; the conversation %s that the adapter opened gets no claim and no row of this launcher", err, session)
			} else {
				k.missed = err
				k.logf("could not keep the conversation %s: %v; it is tried again at the next save", session, err)
			}
			return
		}
		if !left.placeholder {
			k.earlier = append(k.earlier, &left)
		}
	}
}

func (k *claudeKeeper) turnTo(ctx context.Context, session string) error {
	if k.fence != nil {
		if err := k.holdsClaim(ctx); err != nil {
			return err
		}
	}
	for i, held := range k.earlier {
		if held.session == session {
			k.earlier = slices.Delete(k.earlier, i, i+1)
			k.take(*held)
			return nil
		}
	}
	fence := k.fence
	k.keep(session)
	k.unfenced, k.claimed, k.locals, k.rewrites = nil, nil, nil, 0
	k.ordered, k.placeholder = false, false
	if fence == nil {
		return nil
	}
	k.own(fence.Claim, fence.Generation, fence.Owner)
	if err := k.connect(ctx); err != nil {
		return err
	}
	opening, err := ompsessions.AcquireKeeper(ctx, k.conn, *k.fence,
		ompsessions.KeeperFiles{Phase: k.record.path, Records: k.hostRecords.path}, k.unsaved, k.captureSources, k.kept(session))
	if err != nil {
		return err
	}
	k.nameTranscript(opening.Files.Transcript)
	k.unfenced, k.sourcesPending = opening.Unfenced, opening.SourcesPending
	for _, f := range k.files() {
		row, there := opening.Rows[f.path]
		if f.path == "" || !there {
			continue
		}
		f.saved = int64(len(row.Content))
		if f.list {
			f.tail, f.mtime = row.Content, row.Written
			f.seen, _ = ompsessions.KeeperSourceLines(row.Content)
			if err := k.fillList(f, opening.Rows[k.transcript.path].Content); err != nil {
				return err
			}
			continue
		}
		if !blank(row.Content) && string(bytes.TrimRight(row.Content, "\n")) != ompsessions.KeeperEmptyPhase {
			f.stopped = true
			f.lost = fmt.Errorf("the saved row of %s already holds %d bytes of another run", f.path, len(row.Content))
			k.logf("does not save %s: the row of the conversation the adapter opened holds %d bytes already; nothing of it is overwritten",
				f.path, len(row.Content))
		}
	}
	return nil
}

func (k *claudeKeeper) follow(conversation string) {
	if k == nil || conversation == "" {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if conversation != k.heard {
		k.heard, k.opened = conversation, append(k.opened, conversation)
	}
}

func newClaudeKeeper(env []string, resume, clientURL string, log io.Writer) (*claudeKeeper, error) {
	return newKeeper(claudeProgram, env, resume, clientURL, log)
}

func newKeeper(program keptProgram, env []string, resume, clientURL string, log io.Writer) (*claudeKeeper, error) {
	session := shimwire.EnvValue(env, claudelaunch.SessionVariable)
	if session == "" || shimwire.EnvValue(env, ompsessions.StorageVariable) != ompsessions.SQLStorage {
		return nil, nil
	}
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("keep %s session %s: "+format, append([]any{program.name, session}, args...)...)
	}
	configDir := shimwire.EnvValue(env, "CLAUDE_CONFIG_DIR")
	if !filepath.IsAbs(configDir) {
		return nil, refuse("CLAUDE_CONFIG_DIR %q is no absolute directory", configDir)
	}
	configDir = filepath.Clean(configDir)
	if !claudelaunch.IsSessionID(session) {
		return nil, refuse("%s is no session id", claudelaunch.SessionVariable)
	}
	sessions, err := newSessionDial(env, clientURL, resumeLookup{})
	if err != nil {
		return nil, refuse("%v", err)
	}
	k := &claudeKeeper{log: log, program: program, sessions: sessions, configDir: configDir, heard: session, resumes: resume != "",
		tablesOff: !ompsessions.CreatesTables(shimwire.EnvValue(env, ompsessions.CreateTableVariable)),
		appendRow: ompsessions.Append, replaceRow: ompsessions.Replace, quit: make(chan struct{}), done: make(chan struct{}),
		requests: make(chan keeperCall, keeperRequestQueue)}
	k.keep(session)
	k.transcript.marker = resume == ""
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

func (k *claudeKeeper) kept(session string) func(ompsessions.KeeperFiles) error {
	return func(files ompsessions.KeeperFiles) error {
		if files.Transcript == "" && files.Sources == "" {
			return nil
		}
		if !k.program.keeps(k.configDir, files.Transcript, session) || filepath.Clean(files.Transcript) != files.Transcript ||
			files.Sources != "" && files.Sources != ompsessions.KeeperSourcesPath(files.Transcript) {
			return fmt.Errorf("%w: the transcript %s and its source list %s are not a file in which %s keeps the session %s below %s and the list beside it",
				ompsessions.ErrKeeperFiles, cmp.Or(files.Transcript, `""`), cmp.Or(files.Sources, `""`), k.program.name, session, k.configDir)
		}
		return nil
	}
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
	return k.openForStart(parent, conn, true)
}

func (k *claudeKeeper) openForStart(parent context.Context, conn *ompsessions.Conn, restore bool) error {
	if k == nil {
		closeSessions(conn)
		return nil
	}
	if restore {
		if err := k.readLocals(); err != nil {
			closeSessions(conn)
			return fmt.Errorf("keep %s session %s: %w", k.program.name, k.session, err)
		}
	}
	ctx, cancel := context.WithTimeout(parent, k.sessions.lookup.bound())
	defer cancel()
	var refused error
	ready := func(ctx context.Context, conn *ompsessions.Conn) error {
		if err := k.ensureTables(ctx, conn); err != nil {
			return err
		}
		if !restore {
			return nil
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
			if k.ordered {
				return fmt.Errorf("keep %s session %s: %w: %v", k.program.name, k.session, shimwire.SessionStoreUnreachable, err)
			}
			return fmt.Errorf("keep %s session %s: %v", k.program.name, k.session, err)
		}
	}
	k.conn, k.locals = conn, nil
	if refused != nil {
		return fmt.Errorf("keep %s session %s: %w", k.program.name, k.session, refused)
	}
	if k.placeholder {
		k.claimed = nil
		return nil
	}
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
	for _, f := range k.files() {
		if f.path == "" {
			continue
		}
		if f.list {
			if err := k.checkListForStart(ctx, f.path); err != nil {
				return fmt.Errorf("session %s source list %s: %w", k.session, f.path, err)
			}
			continue
		}
		row, found, err := ompsessions.Read(ctx, k.conn, f.path)
		if err != nil {
			return fmt.Errorf("keep Claude Code session %s: read %s before replacement: %w", k.session, f.path, err)
		}
		if f == k.transcript && k.confirming.Load() {
			if !found || blank(row) {
				return shimwire.SessionGone
			}
			if err := k.checkMessages(ctx, bytes.NewReader(row)); err != nil {
				return err
			}
			if k.rejected != nil && sha256.Sum256(row) != k.rejected.original {
				return errors.New("the recorded Claude Code session changed since the failed start")
			}
		}
		if !found {
			continue
		}
		replace, extends, err := restoresFile(f.path, row)
		if err == nil && !extends && f == k.transcript && k.confirming.Load() && k.rejected == nil {
			err = errors.New("the local Claude Code transcript differs from the recorded session")
		}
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
	if k.fence == nil && k.transcript.path == "" {
		return nil
	}
	for _, f := range [...]*keptFile{k.sources, k.transcript, k.record, k.hostRecords} {
		if f.path == "" {
			continue
		}
		if err := k.restore(ctx, f); err != nil {
			return fmt.Errorf("keep %s session %s: restore %s: %w", k.program.name, k.session, f.path, err)
		}
	}
	k.claimed = nil
	if k.transcript.path == "" {
		return nil
	}
	if _, err := rolefile.StatFile(k.transcript.path); k.ordered && errors.Is(err, os.ErrNotExist) {
		k.logf("the database holds no copy of %s", k.transcript.path)
		return nil
	}
	return writeMarker(k.transcript.path)
}

func (k *claudeKeeper) checkResumed() error {
	if k == nil || !k.resumes {
		return nil
	}
	file, err := rolefile.OpenFile(k.transcript.path, unix.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("resume Claude Code session %s: %w", k.session, err)
	}
	defer file.Close()
	holds, err := claudelaunch.HoldsConversation(file)
	if err != nil {
		return fmt.Errorf("resume Claude Code session %s: read %s: %w", k.session, k.transcript.path, err)
	}
	if !holds {
		return fmt.Errorf("resume Claude Code session %s: %s holds no line that Claude Code resumes: %w", k.session, k.transcript.path, shimwire.SessionGone)
	}
	return nil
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
	k.readAgain()
	return nil
}

func (k *claudeKeeper) readAgain() {
	k.sources.recheck = true
	for _, f := range k.files() {
		f.confirmed = confirmedPrefix{}
	}
}

func (k *claudeKeeper) ensureTables(ctx context.Context, conn *ompsessions.Conn) error {
	return ompsessions.EnsureTables(ctx, conn, !k.tablesOff)
}

func (k *claudeKeeper) restore(ctx context.Context, f *keptFile) error {
	if f.list && k.fence == nil {
		return nil
	}
	row, ok := k.claimed[f.path]
	if k.fence == nil {
		var err error
		if row.Content, ok, err = k.readRow(ctx, f.path); err != nil {
			return err
		}
	}
	if f.list {
		return k.restoreList(f, row)
	}
	confirm := f == k.transcript && k.confirming.Load()
	if f == k.transcript && (k.resumes || confirm) && blank(row.Content) {
		return shimwire.SessionGone
	}
	if !ok {
		return nil
	}
	if confirm {
		if err := k.checkMessages(ctx, bytes.NewReader(row.Content)); err != nil {
			return err
		}
		k.restoredSum = sha256.Sum256(row.Content)
		if rejected := k.rejected; rejected != nil {
			original := k.restoredSum
			if k.fenced() && bytes.HasSuffix(row.Content, []byte{'\n'}) {
				original = sha256.Sum256(row.Content[:len(row.Content)-1])
			}
			if err := rejected.restore(f.path, row.Content, original); err != nil {
				return err
			}
			k.rejected = nil
		}
	}
	f.saved = int64(len(row.Content))
	if _, err := rolefile.StatFile(f.path); f == k.transcript && k.ordered && blank(row.Content) && errors.Is(err, os.ErrNotExist) {
		return nil
	}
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
		if confirm && !bytes.HasPrefix(row.Content, local) {
			return errors.New("the local Claude Code transcript differs from the recorded session")
		}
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
				if whole := f.complete(local); len(whole) < len(local) {
					return writeRestored(f.path, whole, local, false)
				}
				return nil
			}
		}
		if !f.grows {
			rest = f.complete(rest)
		}
		if f == k.transcript && k.fence == nil {
			if err := rolefile.Remove(k.sources.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err := writeRestored(f.path, slices.Concat(row.Content, rest), local, missing); err != nil {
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
	if confirm {
		sum, err := transcriptSum(file, f.saved)
		if err != nil {
			return err
		}
		if sum != k.restoredSum {
			return errors.New("the local Claude Code transcript changed during restore")
		}
	}
	f.extends, f.confirmed = true, confirmedPrefix{}
	f.source, f.tail, f.digest = f.saved, lastWindow(row.Content), digestOf(row.Content)
	f.spans = []keptSpan{{end: f.source}}
	f.dev, f.ino = fileID(info)
	f.restored = info.ModTime()
	return nil
}

func stamp(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }

func (k *claudeKeeper) readLocals() error {
	if k.fence == nil || k.placeholder {
		return nil
	}
	path := k.transcript.path
	if path == "" {
		found, err := k.find()
		if err != nil {
			return err
		}
		path = found
	}
	sources := ompsessions.KeeperSourcesPath(path)
	k.locals = make(map[string]localFile)
	for _, path := range []string{path, sources, k.hostRecords.path} {
		limit := int64(math.MaxInt64)
		if path == sources {
			limit = ompsessions.KeeperSourcesMaxBytes + 1
		}
		content, written, err := readHead(path, limit)
		if !errors.Is(err, os.ErrNotExist) {
			k.locals[path] = localFile{content: content, written: written, err: err}
		}
	}
	return nil
}

func (k *claudeKeeper) unsaved(path string, row []byte) ([]byte, time.Time) {
	if path == k.transcript.path && k.confirming.Load() {
		return nil, time.Time{}
	}
	local, there := k.locals[path]
	if !there || local.err != nil {
		return nil, time.Time{}
	}
	f := k.transcript
	if path == k.hostRecords.path {
		f = k.hostRecords
	}
	rest, agrees := f.behind(row, local.content)
	added := storable(f.complete(rest))
	if !agrees || len(added) == 0 && bytes.HasPrefix(local.content, row) {
		return nil, time.Time{}
	}
	return added, local.written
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

func restoresFile(path string, row []byte) (replace, extends bool, err error) {
	local, _, err := readHead(path, int64(len(row))+1)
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
	f := k.transcript
	if r == nil && (!k.confirming.Load() || !f.extends || f.saved <= 0) {
		return nil
	}
	file, err := openJournalFile(f.path, unix.O_RDONLY)
	if err != nil {
		return r
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return r
	}
	// A child can exit before readiness. Only claim an append to the exact
	// file and prefix we restored. The retry also checks the final bytes.
	length, expected, original := f.saved, k.restoredSum, k.restoredSum
	if r != nil {
		if !os.SameFile(r.file, info) {
			return r
		}
		length, expected, original = r.file.Size(), r.written, r.original
	} else if dev, ino := fileID(info); dev != f.dev || ino != f.ino {
		return nil
	}
	if info.Size() <= length {
		return r
	}
	if prefix, err := transcriptSum(file, length); err != nil || prefix != expected {
		return r
	}
	sum, err := transcriptSum(file, info.Size())
	if err != nil {
		return r
	}
	return &rejectedTranscript{file: info, original: original, written: sum}
}

func (r *rejectedTranscript) restore(path string, row []byte, original [sha256.Size]byte) error {
	if original != r.original {
		return errors.New("the recorded Claude Code session changed since the failed start")
	}
	parent, name, err := rolefile.Walk(path)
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
	k.missed = nil
	k.saveAll(ctx)
	if k.stale {
		k.missed = nil
	}
	if k.told != nil {
		k.told(k.missed)
	}
}

func (k *claudeKeeper) saveAll(ctx context.Context) {
	if k.stale {
		return
	}
	if k.claimFence != nil {
		if err := k.holdsClaim(ctx); err != nil {
			if errors.Is(err, ompsessions.ErrStaleKeeper) {
				k.stale = true
				k.logf("stops saving for the rest of the generation: %v; nothing of it is overwritten", err)
			} else {
				k.missedIfBehind(err)
				k.logf("could not read the claim of this generation: %v; its conversations are saved at the next save", err)
			}
			return
		}
	}
	k.rotate(ctx)
	k.saveKept(ctx)
	if len(k.earlier) == 0 || k.stale {
		return
	}
	if k.fence != nil {
		if err := k.holdsClaim(ctx); err != nil {
			if errors.Is(err, ompsessions.ErrStaleKeeper) {
				k.stale = true
				k.logf("stops saving for the rest of the generation: %v; nothing of it is overwritten", err)
				return
			}
			k.missedIfBehind(err)
			k.logf("could not read the claim of this generation: %v; the conversations it left are saved at the next save", err)
			return
		}
	}
	current := k.current()
	for _, left := range k.earlier {
		k.take(*left)
		k.saveKept(ctx)
		*left = k.current()
		if k.stale {
			break
		}
	}
	k.take(current)
}

func (k *claudeKeeper) missedIfBehind(err error) {
	k.mu.Lock()
	opened := len(k.opened)
	k.mu.Unlock()
	behind := opened > 0 || k.behind(k.session, k.transcript, k.placeholder)
	for _, left := range k.earlier {
		behind = behind || k.behind(left.session, left.transcript, left.placeholder)
	}
	if behind {
		k.missed = err
	}
}

func (k *claudeKeeper) behind(session string, transcript *keptFile, placeholder bool) bool {
	if placeholder {
		return false
	}
	path := transcript.path
	if path == "" {
		found, err := k.findOf(session)
		if err != nil || found == "" {
			return err != nil
		}
		path = found
	}
	file, err := rolefile.OpenFile(path, unix.O_RDONLY, 0)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || transcript.stopped {
		return true
	}
	if transcript.mtime.IsZero() {
		return info.Size() != transcript.saved || !info.ModTime().Equal(transcript.restored)
	}
	return info.Size() != transcript.size || !info.ModTime().Equal(transcript.mtime)
}

func (k *claudeKeeper) holdsClaim(ctx context.Context) error {
	if err := k.connect(ctx); err != nil {
		return err
	}
	fence := k.fence
	if k.claimFence != nil {
		fence = k.claimFence
	}
	_, err := ompsessions.ReadKeeperRanges(ctx, k.conn, *fence, k.sources.saved, nil)
	return err
}

func (k *claudeKeeper) saveKept(ctx context.Context) {
	if k.placeholder {
		return
	}
	if err := k.bind(ctx, k.transcript); err != nil {
		k.saveFailure(k.transcript, err)
	} else if k.transcript.stopped {
		k.missed = k.transcript.lost
		if !k.sources.stopped && k.sources.path != "" {
			k.saveFailure(k.sources, k.saveList(ctx, k.sources))
		}
	} else {
		k.keepFile(ctx, k.transcript)
	}
	if k.stale {
		return
	}
	k.keepFile(ctx, k.record)
	if !k.stale {
		k.keepFile(ctx, k.hostRecords)
	}
}

func (k *claudeKeeper) keepFile(ctx context.Context, f *keptFile) {
	if !f.stopped && f.path != "" {
		k.saveFailure(f, k.saveFile(ctx, f))
	}
}

func (k *claudeKeeper) saveFailure(f *keptFile, err error) {
	var moved *ompsessions.MovedError
	logged := f.changed
	f.changed = errors.Is(err, errRecordChanged)
	if errors.Is(err, ompsessions.ErrStaleKeeper) {
		k.stale = true
		k.logf("stops saving for the rest of the generation: %v; nothing of it is overwritten", err)
		return
	}
	if err != nil && (f == k.transcript || f == k.sources) {
		k.missed = err
	}
	if errors.As(err, &moved) && moved.Path == k.sources.path {
		k.sources.recheck = true
		k.logf("could not save %s: %v; the source list is reconciled before the next transcript save", f.path, err)
		return
	}
	if errors.As(err, &moved) {
		f.stopped, f.lost = true, err
		k.logf("stops saving %s for the rest of the generation: %v; nothing of it is overwritten", f.path, moved)
		return
	}
	if err != nil && !(f.changed && logged) {
		k.logf("could not save %s: %v; it is tried again at the next save", cmp.Or(f.path, "the transcript"), err)
	}
}

func (k *claudeKeeper) find() (string, error) { return k.findOf(k.session) }

func (k *claudeKeeper) findOf(session string) (string, error) {
	return k.program.find(k.configDir, session)
}

func (k *claudeKeeper) saveFile(ctx context.Context, f *keptFile) error {
	err := k.saveChanges(ctx, f)
	var moved *ompsessions.MovedError
	if !errors.As(err, &moved) || moved.Path != f.path {
		return err
	}
	adopted, readErr := k.adopt(ctx, f, moved.Held)
	switch {
	case readErr != nil:
		return fmt.Errorf("read the row it moved to: %w", readErr)
	case adopted:
		f.recheck = true
		return k.saveChanges(ctx, f)
	}
	return err
}

func (k *claudeKeeper) saveChanges(ctx context.Context, f *keptFile) error {
	file, err := openJournalFile(f.path, unix.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return k.saveSources(ctx, f)
	}
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	state := keptState{size: info.Size(), mtime: info.ModTime()}
	state.dev, state.ino = fileID(info)
	same := state.dev == f.dev && state.ino == f.ino
	if f.extends && same && !f.recheck && state.size == f.size && state.mtime.Equal(f.mtime) {
		return k.saveCaptured(ctx, f, f.keptState, true, nil)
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
				return k.saveCaptured(ctx, f, state, true, nil)
			}
			state.tail = lastWindow(window[:len(f.tail)+len(added)])
			if state.digest, err = f.digest.Clone(); err != nil {
				return err
			}
			_, _ = state.digest.Write(added)
			state.spans = extendSpans(f.spans, keptSpan{start: f.source, end: state.source, stored: f.saved})
			return k.saveCaptured(ctx, f, state, true, added)
		}
	}
	if f.holdsRecords() {
		return errRecordChanged
	}
	content := make([]byte, state.size)
	if _, err := file.ReadAt(content, 0); err != nil {
		return err
	}
	if f.extends && f == k.transcript {
		k.rewrites++
	}
	f.extends, f.recheck, f.confirmed = false, false, confirmedPrefix{}
	if content = f.complete(content); len(content) == 0 {
		return k.saveSources(ctx, f)
	}
	state.saved, state.source = int64(len(content)), int64(len(content))
	if k.fence != nil {
		state.saved = max(state.saved, f.saved+1)
	}
	state.tail, state.digest, state.spans = lastWindow(content), digestOf(content), []keptSpan{{end: state.source}}
	return k.saveCaptured(ctx, f, state, false, content)
}

func (k *claudeKeeper) saveCaptured(ctx context.Context, f *keptFile, state keptState, appended bool, content []byte) error {
	if err := k.saveSources(ctx, f); err != nil {
		return err
	}
	if appended && len(content) == 0 {
		k.hold(f, state)
		return nil
	}
	return k.saveRow(ctx, f, state, appended, content)
}

func (k *claudeKeeper) saveSources(ctx context.Context, f *keptFile) error {
	if f == k.transcript && k.sources.path != "" && !k.sources.stopped {
		return k.saveList(ctx, k.sources)
	}
	return nil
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
	return k.adoptRow(f, row), nil
}

func (k *claudeKeeper) adoptRow(f *keptFile, row []byte) bool {
	for _, p := range f.pending {
		if p.state.saved == int64(len(row)) && sha256.Sum256(row[p.from:]) == p.sum {
			p.state.size = -1
			k.commit(f, p.state)
			return true
		}
	}
	return false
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
		fmt.Fprintf(k.log, "legion launcher: %s session %s: "+format+"\n", append([]any{k.program.name, k.session}, args...)...)
	}
}

func openJournalFile(path string, flags int) (*os.File, error) {
	return rolefile.OpenFile(path, flags, 0o600)
}

func writeMarker(transcript string) error {
	path := transcript + SavedMarkerSuffix
	marker, err := openJournalFile(path, unix.O_WRONLY|unix.O_CREAT)
	if err != nil {
		return err
	}
	return marker.Close()
}

func writeRestored(path string, content, expected []byte, missing bool) error {
	parent, name, err := restoreParent(path)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(parent)
	if missing {
		return installRestored(parent, name, content, true)
	}
	existing, err := rolefile.OpenRegular(parent, name, path, unix.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer existing.Close()
	partial, err := io.ReadAll(io.LimitReader(existing, int64(len(expected))+1))
	if err != nil {
		return err
	}
	if !bytes.Equal(partial, expected) {
		return errors.New("the transcript changed before restore")
	}
	return installRestored(parent, name, content, false)
}

func restoreParent(path string) (int, string, error) {
	if err := rolefile.MakeDirectories(filepath.Dir(path), 0o700); err != nil {
		return -1, "", err
	}
	return rolefile.Walk(path)
}

func installRestored(parent int, name string, content []byte, exclusive bool) error {
	temp := ".legion-restore-" + randomID()
	staged, err := rolefile.OpenRegular(parent, temp, temp, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = staged.Write(content); err == nil {
		err = staged.Sync()
	}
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

func readHead(path string, limit int64) (head []byte, written time.Time, err error) {
	file, err := openJournalFile(path, unix.O_RDONLY)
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
