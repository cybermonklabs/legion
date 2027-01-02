//go:build linux

// Package executor runs a harness session's tools beside its workspace. It writes tool_started
// fenced by the epoch of the driver's Run before any tool runs, runs each tool under toolwrap (a
// supervisor that outlives the executor) in a process group of its own, and appends the tool's
// output and result to the log as facts. A record per call in the executor's directory lets a
// restarted executor, or a new driver after a crash, attach to a tool still running, collect one
// that ended, and report a call with no record left as missing.
//
// A record still starting is live while its toolwrap lives: the tool counts as started from the
// moment toolwrap is spawned, so a call whose record is left is never shown as one that may have
// run. Only a starting record with no live toolwrap is missing, and dropped. One executor holds a
// directory (a flock) and a session's command slot from the starting record until the record says
// running, so a starting record a command finds was left by an executor that died before it
// released the tool. Toolwrap makes the record running before it opens the gate; when its standard
// input ends without the go line, it keeps the gate shut and records the call exited as not
// started, so the live call's result says the tool did not run.
//
// The executor runs on Linux only: it tells a live process from a gone one by its start time in
// /proc, which no other system has, and every answer of a follower and of Reconcile rests on that.
// New refuses to open elsewhere rather than answer wrongly; legion-toolwrap builds for every
// release target, so the archives stay alike.
//
// Keep output on disk: a tool's output can exceed memory. Records can go on tmpfs. A host
// deployment using $XDG_RUNTIME_DIR or /dev/shm should keep that directory across logout with
// loginctl enable-linger or logind's RemoveIPC=no, as appropriate. If the directory disappears,
// the executor exits so its supervisor can restart it and the driver can settle its calls.
//
// Concurrent `legion-harness run` processes register distinct executor IDs. Other drivers on
// this host reach them over their registered loopback endpoints.
package executor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// Log is the part of the harness log (sessionlog.PG) the executor uses: it writes the fenced
// tool_started and the unfenced output chunks and results, and reads how many of a call's chunks
// the log already holds when it follows a call again after a restart.
type Log interface {
	Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error)
	AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error)
	// EndNotStarted writes this executor's not_started result for one call, fenced by the call's
	// placement, every attempt of the call that may still start and, unless the attempt's right
	// was consumed and its gate proven shut, the live lease. It closes the attempt's right as
	// no_fork when that right was never consumed; a consumed right stays consumed.
	EndNotStarted(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, epoch int64, dir string, attempt *sessionlog.NotStartedAttempt, result event.Event) (int64, bool, error)
	FullChunks(ctx context.Context, sid uuid.UUID, callID string, size int) (int, error)
	Head(ctx context.Context, sid uuid.UUID) (sessionlog.Head, error)
	CanStopToolSession(ctx context.Context, sid uuid.UUID, epoch int64) (bool, error)
	// ReserveToolAttempt admits one fork before it is made. A reaper-kind reservation is the
	// only launch that opens a generation; a call must name the generation its reaper recorded.
	ReserveToolAttempt(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, epoch int64, req sessionlog.LaunchRequest) (sessionlog.LaunchTicket, error)
	// ConsumeLaunchTicket takes an admitted attempt's fork right, once, recording the identity
	// of the process that will fork. A repeat, a replaced reporter, a seal or a stop answers
	// false, and then nothing may fork.
	ConsumeLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, f sessionlog.Forker) (bool, error)
	// AbortLaunchTicket closes a right with the proof that no fork followed it.
	AbortLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, proof string) error
	// HandoffLaunchTicket closes the reaper's own right against the child it became, binding
	// every inside right of that generation to the child's identity rather than to the
	// executor's, which is the process that consumed the reaper's right before the reaper
	// existed.
	HandoffLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, detail string, child sessionlog.Forker) error
	// ExecFailedLaunchTicket closes a call or helper right whose clone failed to exec, with the
	// reaper's kept reading that the clone's own call leaf, leaf, held nothing once the clone
	// was reaped. No child identity is given for it, because Go's Start gives none.
	ExecFailedLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, detail string, leaf uint64) error
	// AdoptLaunchTicket closes an earlier incarnation's consumed right against the child its
	// surviving reaper reports, proven by that reaper's own identity.
	AdoptLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, original, attemptID, launcherID uuid.UUID, detail string, reaper, child sessionlog.Forker) error
	// AdoptAbortLaunchTicket closes an earlier incarnation's consumed right whose surviving
	// reaper aborted it and proved that no clone was made under it.
	AdoptAbortLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, original, attemptID, launcherID uuid.UUID, proof string, reaper sessionlog.Forker) error
	// AdoptExecFailedLaunchTicket closes an earlier incarnation's consumed right whose clone
	// failed to exec, on its surviving reaper's kept reading of the clone's call leaf as empty,
	// proven by that reaper's own identity.
	AdoptExecFailedLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, original, attemptID, launcherID uuid.UUID, detail string, reaper sessionlog.Forker, leaf uint64) error
	// OpenLaunchTickets lists an incarnation's rights the log does not hold as closed. Any one
	// of them keeps that incarnation's evidence owed.
	OpenLaunchTickets(ctx context.Context, sid uuid.UUID, executorID string, incarnation uuid.UUID) ([]sessionlog.OpenTicket, error)
	// LaunchRight reads one attempt's right in the session, open or closed, with the epoch of its
	// reservation. It answers sessionlog.ErrNoTicket when the session holds no right for it.
	LaunchRight(ctx context.Context, sid, attempt uuid.UUID) (sessionlog.LaunchRight, error)
	// StopStatus reads the session's pending stop and what still owes evidence for it.
	StopStatus(ctx context.Context, sid uuid.UUID) (sessionlog.StopStatus, error)
	// ConfirmDrained issues the challenge a trusted observer must hold before it reads
	// emptiness, and refuses while any outside right of the sealed instance can still fork.
	ConfirmDrained(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, req sessionlog.DrainRequest) (sessionlog.Drain, error)
	// AppendEvidence writes authenticated evidence about an incarnation's processes.
	AppendEvidence(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, ev event.Event) (int64, error)
	// IncarnationPlacement reads where an incarnation registered, so a lost one is acted on only
	// from the host and boot it ran on.
	IncarnationPlacement(ctx context.Context, executorID string, incarnation uuid.UUID) (sessionlog.Placement, error)
}

// Config is an executor's setting.
type Config struct {
	ID string
	// Token is this executor's bearer, which the log authenticates on every admission. It is the
	// same token the registration carries.
	Token string
	// URL is where the driver reaches this executor, as the registration records it.
	URL string
	// CgroupRoot is the delegated cgroup v2 subtree this executor places a session's processes
	// in. Empty means this executor runs where it has none, and a generation then names the
	// cgroup this executor is itself in, as a scope it may never kill as a group.
	CgroupRoot string
	Dir        string
	OutputDir  string
	Toolwrap   string
	// Reaper is the supervisor binary that forks this executor's tools. Empty takes it from
	// beside this executable, as the helper is taken.
	Reaper string
	// TrustReadOnlyUnmapped starts each reaper with reaper.Supervisor.TrustReadOnlyUnmapped. It
	// is for a test under a sandbox that hides root, such as Bazel's linux-sandbox; a production
	// executor leaves it off, so its reapers trust only what root or they themselves own.
	TrustReadOnlyUnmapped bool
	User                  *toolwrap.Identity
	EnableToolNamespaces  bool
	Resolve               command.Resolver
	Log                   Log
	Start                 procgroup.Starter
	Grace                 time.Duration
	Poll                  time.Duration
	FollowGiveUp          time.Duration
	Logf                  func(format string, args ...any)
	Activity              func(delta int)
	IdleRelease           time.Duration
}

var _ command.Commander = (*Executor)(nil)

var (
	// ErrDirHeld means another executor holds the record or output directory.
	ErrDirHeld = errors.New("executor: another executor holds the directory")
	// ErrLiveTools means a retired executor's records name a live supervisor.
	ErrLiveTools = errors.New("executor: a record of the directory names a live toolwrap")
)

const (
	defaultPoll = 100 * time.Millisecond
	readyBound  = 30 * time.Second
	// DefaultFollowGiveUp outlasts a passing failure to read a file, such as a process out of
	// file descriptors or a disk being cleared, and ends a broken one well before a tool's
	// default deadline of 300 s would have.
	DefaultFollowGiveUp = 2 * time.Minute
)

// ToolwrapName is the supervisor binary's name, cmd/legion-toolwrap: a program of its own rather
// than a command of `legion`, whose start costs every tool call the load of the whole CLI.
const ToolwrapName = "legion-toolwrap"

// Executor runs tools for the sessions whose drivers command it. It handles one command at a time
// per session.
type Executor struct {
	cfg             Config
	locks           []lockedDirectory
	identityPath    string
	identity        string
	lost            chan struct{}
	ctx             context.Context
	cancel          context.CancelFunc
	wg              sync.WaitGroup
	incarnation     string
	namespaced      bool
	namespaceNotice string
	told            map[uuid.UUID]struct{}

	// skipResultSettle is set by tests only. It is the control for settleBeforeResult: a follower
	// that sends its result without settling the call's launch right first.
	skipResultSettle bool
	// resultSettleBound, when set by a test, replaces resultSettleBound for this executor's
	// followers.
	resultSettleBound time.Duration
	// afterIdentityCheck, set only by a test, runs between the identity check that guards a
	// kept attempt's write or removal and that file operation, the interval in which a
	// replacement of the record directory is hardest to see.
	afterIdentityCheck func()

	directoryFallback sync.Once
	// incarnationMu guards incarnation for credential, which work New starts in the background,
	// the follower and the settle of a kept proof, may read before BindRegistration sets it.
	incarnationMu sync.Mutex

	// generationsMu guards the per-session generation state. A session's own lock inside it
	// serialises opening that session's generation, so one admission happens at a time and the
	// instance is recorded before anything of that generation forks.
	generationsMu sync.Mutex
	generations   map[uuid.UUID]*sessionState
	idle          map[uuid.UUID]idleEntry
	leftovers     map[string]leftoverKind
	removeDir     func(string) error

	mu               sync.Mutex
	sessions         map[uuid.UUID]*session
	watching         map[callKey]bool
	activeNamespaces map[callKey]toolwrap.Record
	lostErr          error

	// closes holds the launch rights whose handoff or abort the log has not yet taken, so the
	// next EndProcesses closes them before it reports on this incarnation.
	closes ticketCloses
}

type callKey struct {
	session uuid.UUID
	call    string
}

type session struct {
	mu     sync.Mutex
	e      *Executor
	sid    uuid.UUID
	users  int
	loaded bool
	newest int64
}

// New opens the executor's directory, which no other executor may hold, and resumes the calls its
// records hold: it follows each running call, and each starting call whose toolwrap lives, to its
// end, reports each exited one, and drops each starting record with no live toolwrap.
func New(cfg Config) (*Executor, error) {
	return newOnOS(&cfg, runtime.GOOS)
}

func newOnOS(cfg *Config, goos string) (*Executor, error) {
	settled, err := settleConfig(cfg, goos)
	if err != nil {
		return nil, err
	}
	locks, err := lockDirs(settled...)
	if err != nil {
		return nil, err
	}
	return newWithLocks(cfg, locks)
}

// settleConfig checks what an executor cannot run without and fills in what it may default, then
// settles its directories. Every constructor calls it before anything is locked or registered,
// so a second way of building an executor cannot start one with, say, a zero poll interval that
// panics the first time a call is followed.
func settleConfig(cfg *Config, goos string) ([]string, error) {
	if goos != "linux" {
		return nil, fmt.Errorf("executor: the harness executor runs on Linux only, not %s: it reads each process's start time from /proc", goos)
	}
	switch {
	case cfg.ID == "", cfg.Dir == "", cfg.Resolve == nil, cfg.Log == nil, cfg.Start == nil:
		return nil, errors.New("executor: the config needs ID, Dir, Resolve, Log and Start")
	case cfg.Token == "":
		// The log authenticates this bearer on every admission. An empty one fails at the first
		// reservation with nothing logged on either side, which cost someone else a day, so it
		// is refused here where the field can be named.
		return nil, errors.New("executor: the config needs Token, the bearer the log authenticates, equal to the registration's")
	}
	if cfg.Toolwrap == "" {
		self, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("executor: find %s beside this executable: %w", ToolwrapName, err)
		}
		cfg.Toolwrap = toolwrapBeside(self)
	}
	if cfg.Grace == 0 {
		cfg.Grace = procgroup.StopGrace
	}
	if cfg.Poll == 0 {
		cfg.Poll = defaultPoll
	}
	if cfg.FollowGiveUp == 0 {
		cfg.FollowGiveUp = DefaultFollowGiveUp
	}
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	if err := supervisorPresent(cfg.Toolwrap); err != nil {
		return nil, err
	}
	return settleDirs(cfg)
}

// settleDirs makes the record and output directories absolute and present, and answers the paths
// whose locks this executor must hold.
func settleDirs(cfg *Config) ([]string, error) {
	if cfg.OutputDir == "" {
		cfg.OutputDir = cfg.Dir
	}
	var err error
	if cfg.Dir, err = filepath.Abs(cfg.Dir); err != nil {
		return nil, fmt.Errorf("executor: record directory: %w", err)
	}
	if cfg.OutputDir, err = filepath.Abs(cfg.OutputDir); err != nil {
		return nil, fmt.Errorf("executor: output directory: %w", err)
	}
	for _, dir := range [...]string{cfg.Dir, cfg.OutputDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("executor: %w", err)
		}
	}
	return []string{cfg.Dir, cfg.OutputDir}, nil
}

// newWithLocks builds the executor over directory locks the caller already holds, which is how
// Prepared hands over the directories it took before registration.
func newWithLocks(cfg *Config, locks []lockedDirectory) (*Executor, error) {
	ctx, cancel := context.WithCancel(context.Background())
	e := &Executor{
		cfg: *cfg, locks: locks, ctx: ctx, cancel: cancel, lost: make(chan struct{}),
		identityPath: filepath.Join(cfg.Dir, ".identity"), identity: uuid.NewString() + "\n",
		sessions: map[uuid.UUID]*session{}, watching: map[callKey]bool{}, told: map[uuid.UUID]struct{}{},
		generations: map[uuid.UUID]*sessionState{},
	}
	if cfg.EnableToolNamespaces {
		var err error
		if cfg.User != nil {
			err = errors.New("a separate Unix tool user is configured")
		} else {
			probe, stop := context.WithTimeout(ctx, 3*time.Second)
			err = toolwrap.CheckNamespace(probe, cfg.Toolwrap)
			stop()
		}
		if err == nil {
			e.namespaced = true
		} else {
			e.namespaceNotice = fmt.Sprintf("Only process-group cleanup is available on this executor: %v. Tools that leave the group can survive a stop.", err)
			cfg.Logf("executor: %s", e.namespaceNotice)
		}
	}
	if err := e.openRecords(); err != nil {
		_ = e.Close()
		return nil, err
	}
	e.followSessionEnds()
	e.startIdleRelease()
	return e, nil
}

func (e *Executor) claimNamespaceNotice(sid uuid.UUID) bool {
	if e.namespaceNotice == "" {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, told := e.told[sid]; told {
		return false
	}
	e.told[sid] = struct{}{}
	return true
}

func (e *Executor) forgetSessions(sids ...uuid.UUID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, sid := range sids {
		delete(e.told, sid)
	}
}

func (e *Executor) openRecords() error {
	tmp, err := os.CreateTemp(e.cfg.Dir, ".identity-*")
	if err != nil {
		return fmt.Errorf("executor: write identity: %w", err)
	}
	_, err = tmp.WriteString(e.identity)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), e.identityPath)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("executor: write identity: %w", err)
	}
	if err := e.removeOrphans(); err != nil {
		return err
	}
	return e.resume()
}

// Lost closes when the executor finds an identity or a watched record unexpectedly gone.
func (e *Executor) Lost() <-chan struct{} { return e.lost }

// Err reports why the executor is lost, or nil if it has not found a loss.
func (e *Executor) Err() error {
	select {
	case <-e.lost:
		return e.lostErr
	default:
		return nil
	}
}

func (e *Executor) lose(reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lostErr == nil {
		e.lostErr = fmt.Errorf("%w: %s: %s", command.ErrRecordDirLost, e.cfg.Dir, reason)
		close(e.lost)
		e.cancel()
	}
	return e.lostErr
}

func (e *Executor) checkIdentity() error {
	if err := e.Err(); err != nil {
		return err
	}
	data, err := os.ReadFile(e.identityPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return e.lose(".identity is missing")
	case errors.Is(err, syscall.ENOTDIR):
		return e.lose("the record directory is no longer a directory")
	case errors.Is(err, syscall.EISDIR):
		return e.lose(".identity is no longer a file")
	case err != nil:
		return fmt.Errorf("executor: read identity: %w", err)
	case string(data) != e.identity:
		return e.lose(".identity changed")
	}
	return e.Err()
}

func toolwrapBeside(self string) string {
	return filepath.Join(filepath.Dir(self), ToolwrapName)
}

func supervisorPresent(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("executor: the supervisor binary: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("executor: the supervisor binary %s is not a file", path)
	}
	return nil
}

// Close stops following calls and frees the directory without stopping any tool.
// The next executor reattaches to the live boundaries in the saved records. It waits for every
// command in progress, whose work ends with the executor's, before it releases the directory
// locks: a command that wrote a record or a kept attempt after the release could write under a
// successor that already holds the directory.
func (e *Executor) Close() error {
	e.mu.Lock()
	graceful := e.ctx.Err() == nil
	e.cancel()
	e.mu.Unlock()
	e.wg.Wait()
	if graceful {
		e.logLiveBoundaries()
	}
	return closePreparedDirs(e.locks)
}

// begin counts one command that may write this executor's files, so that Close waits for it, and
// answers the context the command works under, which ends when either the caller's or the
// executor's does. Once Close began it refuses the command instead. done ends the count.
func (e *Executor) begin(ctx context.Context) (context.Context, func(), error) {
	e.mu.Lock()
	if err := e.ctx.Err(); err != nil {
		e.mu.Unlock()
		if cause := e.Err(); cause != nil {
			return ctx, nil, cause
		}
		return ctx, nil, err
	}
	e.wg.Add(1)
	e.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(e.ctx, cancel)
	return ctx, func() {
		stop()
		cancel()
		e.wg.Done()
	}, nil
}

// errClosed ends a command whose executor closed while it ran. Such a command changes nothing
// more: not this executor's files, not a toolwrap it holds, not the log. A process that stopped
// at that point would change none of them either, and the next executor resumes from the records
// as they stand.
var errClosed = errors.New("executor: the executor closed while the command ran")

// closed answers errClosed, or why the executor was lost, once the executor's work has ended.
func (e *Executor) closed() error {
	if e.ctx.Err() == nil {
		return nil
	}
	if cause := e.Err(); cause != nil {
		return fmt.Errorf("%w: %w", errClosed, cause)
	}
	return errClosed
}

func (e *Executor) resume() error {
	checked := make(map[uuid.UUID]bool)
	if err := visitSessionFiles(e.cfg.Dir, func(sid uuid.UUID, name string) error {
		call, ok := strings.CutSuffix(name, ".json")
		if !ok || validCall(call) != nil {
			return nil
		}
		if !checked[sid] {
			checked[sid] = true
			head, err := e.cfg.Log.Head(e.ctx, sid)
			if err != nil && !errors.Is(err, sessionlog.ErrNoSession) {
				e.cfg.Logf("executor: could not check session state while recovering %s: %v", sid, err)
			}
			if head.QuarantineReason != "" {
				s := e.session(sid)
				err := e.stopScopes(sid)
				s.unlock()
				if err != nil {
					e.cfg.Logf("executor: could not confirm cleanup on recovery of %s: %v", sid, err)
				}
			}
		}
		path := recordPath(e.cfg.Dir, sid, call)
		rec, err := toolwrap.ReadRecord(path)
		switch {
		case err != nil:
			e.cfg.Logf("executor: resume %s: %v", path, err)
		case rec == nil:
		case rec.State == toolwrap.StateStarting && !toolwrap.Alive(rec.Supervisor, rec.SupervisorStart):
			if err := e.dropStarting(rec); err != nil {
				e.cfg.Logf("executor: resume %s: %v", path, err)
			}
		default:
			e.follow(sid, call, nil)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("executor: %w", err)
	}
	// Every session's head was checked above. A call whose record is gone but whose kept
	// attempt carries the proof that its gate stayed shut — a dead starting record dropped just
	// now, or a Run whose not_started write failed before this executor stopped — still has to be
	// ended, and a right of it never consumed still has to be closed. It is ended in the
	// background: this executor has no registration to present until it is bound, after New
	// returns.
	if err := visitSessionFiles(e.cfg.Dir, func(sid uuid.UUID, name string) error {
		if call, ok := strings.CutSuffix(name, ".attempt"); ok && e.unrecordedProof(sid, call) {
			e.settleKeptLater(sid, call)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("executor: %w", err)
	}
	return nil
}

func (e *Executor) session(sid uuid.UUID) *session {
	s := e.sessionEntry(sid)
	s.mu.Lock()
	return s
}

func (e *Executor) sessionEntry(sid uuid.UUID) *session {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.sessions[sid]
	if s == nil {
		s = &session{e: e, sid: sid}
		e.sessions[sid] = s
	}
	s.users++
	return s
}

func (s *session) unlock() {
	s.mu.Unlock()
	s.release()
}

func (s *session) release() {
	s.e.mu.Lock()
	defer s.e.mu.Unlock()
	if s.users--; s.users == 0 && s.e.sessions[s.sid] == s {
		delete(s.e.sessions, s.sid)
	}
}

func (e *Executor) observe(s *session, sid uuid.UUID, epoch int64) error {
	path := filepath.Join(sessionDir(e.cfg.Dir, sid), "epoch")
	if !s.loaded {
		data, err := os.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return fmt.Errorf("executor: %w", err)
		default:
			if s.newest, err = strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err != nil {
				return fmt.Errorf("executor: %s: %w", path, err)
			}
		}
		s.loaded = true
	}
	if epoch < s.newest {
		return fmt.Errorf("%w: epoch %d, newest %d", command.ErrStale, epoch, s.newest)
	}
	if epoch == s.newest {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("executor: %w", err)
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(strconv.FormatInt(epoch, 10)), 0o600); err != nil {
		return fmt.Errorf("executor: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("executor: %w", err)
	}
	s.newest = epoch
	return nil
}

// BindRegistration installs this process's registry incarnation before serving commands.
func (e *Executor) BindRegistration(incarnation uuid.UUID) {
	e.incarnationMu.Lock()
	defer e.incarnationMu.Unlock()
	e.incarnation = incarnation.String()
}

// Run starts a planned call: a starting record, toolwrap with the tool held at its gate, the
// fenced tool_started, and only then the tool. If the fenced write fails, the tool never runs and
// the record goes. Run returns once the tool runs; its output and result reach the log as it
// goes.
func (e *Executor) Run(ctx context.Context, r command.Run) error {
	ctx, done, err := e.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	if e.cfg.Activity != nil {
		e.cfg.Activity(1)
		defer e.cfg.Activity(-1)
	}
	s := e.session(r.Session)
	defer s.unlock()
	if err := e.checkIdentity(); err != nil {
		return err
	}
	if err := validCall(r.Call); err != nil {
		return err
	}
	if err := e.observe(s, r.Session, r.Epoch); err != nil {
		return err
	}
	path := recordPath(e.cfg.Dir, r.Session, r.Call)
	if rec, err := toolwrap.ReadRecord(path); err != nil {
		return err
	} else if rec != nil {
		return fmt.Errorf("%w: %s is %s", command.ErrHasRecord, r.Call, rec.State)
	}
	prog, err := e.cfg.Resolve(r.Name, r.Args)
	if err != nil {
		return fmt.Errorf("executor: tool %s: %w", r.Name, err)
	}
	if (len(prog.Argv) == 0) == (prog.File == "") {
		return fmt.Errorf("executor: tool %s must resolve to exactly one of argv or a file tool", r.Name)
	}
	if prog.File != "" && r.Reply <= 0 {
		return fmt.Errorf("%w: file tool %s needs a positive model reply sequence", command.ErrNotStarted, r.Name)
	}
	if !filepath.IsAbs(r.Dir) || filepath.Clean(r.Dir) != r.Dir {
		return fmt.Errorf("%w: workspace directory %q is not an absolute, clean path", command.ErrNotStarted, r.Dir)
	}
	spec := toolwrap.Spec{
		Session: r.Session, Call: r.Call, Reply: r.Reply, Epoch: r.Epoch, Record: path,
		Output: outputPath(e.cfg.OutputDir, r.Session, r.Call), Argv: prog.Argv, File: prog.File, Env: environ(r.Env),
		Dir: r.Dir, User: e.cfg.User, Deadline: r.Deadline.Milliseconds(), Grace: e.cfg.Grace.Milliseconds(),
		SecretEnv: r.SecretEnv,
	}
	if err := os.MkdirAll(sessionDir(e.cfg.Dir, r.Session), 0o700); err != nil {
		return fmt.Errorf("executor: %w", err)
	}
	if prog.Stdin != nil {
		spec.Stdin = stdinPath(e.cfg.Dir, r.Session, r.Call)
		if err := os.WriteFile(spec.Stdin, prog.Stdin, 0o600); err != nil {
			return fmt.Errorf("executor: %w", err)
		}
	}
	if err := toolwrap.WriteRecord(path, &toolwrap.Record{State: toolwrap.StateStarting, Session: r.Session, Call: r.Call, Epoch: r.Epoch, Output: spec.Output}); err != nil {
		e.removeCall(r.Session, r.Call, spec.Output)
		return err
	}
	// The call's kept attempt names the workspace, so any later not_started for it can go
	// through the fenced door. One that already names an attempt is an earlier Run's, possibly
	// with the proof that its gate stayed shut, and stays until the call's result is durable.
	kept, _ := e.keptAttempt(r.Session, r.Call)
	if kept.Attempt == uuid.Nil {
		kept = callAttempt{Dir: r.Dir}
		if err := e.keepAttempt(r.Session, r.Call, kept); err != nil {
			e.removeCall(r.Session, r.Call, spec.Output)
			return err
		}
	}
	// A workspace directory that does not exist is refused here, before the log is asked for
	// anything and before the reaper clones the helper, which enters the directory itself. The
	// refusal then carries its proof: nothing was cloned. Anything short of a definite absence —
	// a directory this executor may not read, for one — is left to the helper, whose failure
	// after the clone is answered as one that may have run.
	if err := missingWorkspace(r.Dir); err != nil {
		return e.refuseStart(ctx, r, spec.Output, nil, fmt.Errorf("%w: %w", ErrNoFork, err))
	}
	// Nothing of this session forks until the log has opened its generation, named the cgroup
	// instance that generation's processes belong to, and granted this call's fork right. Every
	// refusal here is definitive: the fork happens only after a granted consume, so a call
	// refused before that demonstrably never ran. It ends as a durable not_started, which is the
	// half a driver cannot author for itself.
	gen, err := e.openGeneration(ctx, e.sessionState(r.Session), r.Session, r.Epoch)
	if err != nil {
		return e.refuseStart(ctx, r, spec.Output, nil, err)
	}
	var exited <-chan struct{}
	defer func() { e.releaseUseAfter(r.Session, gen, exited) }()
	// A call's fork right is inside the reaper's generation, so the reaper must be the process
	// that takes it. Until this executor hands the tool to its reaper, it refuses rather than
	// forking the tool itself: a record that says a process came from the reaper when the
	// executor forked it is worse than a call that did not run.
	if gen.launcher == nil {
		return e.refuseStart(ctx, r, spec.Output, nil, ErrNoReaperLaunch)
	}
	attempt, launcher, err := e.admitLaunch(ctx, r.Session, r.Epoch, r.Call, r.Dir, gen)
	if err == nil && (kept.Attempt != attempt || kept.Proof != "") {
		// The attempt is kept before anything can fork for it, so whatever ends it, here or
		// after a restart, names it. A right the log just granted was never consumed before, so
		// no proof kept for it can be about this fork, and none is carried over. A refused
		// admission keeps nothing new: nothing forks for it, so no proof could ever be read for
		// it, and it must not replace an earlier Run's attempt that carries one.
		kept = callAttempt{Dir: r.Dir, Attempt: attempt, Launcher: launcher}
		if keepErr := e.keepAttempt(r.Session, r.Call, kept); keepErr != nil {
			return e.refuseUnkept(ctx, r, spec.Output, gen, attempt, launcher, keepErr)
		}
	}
	if err != nil {
		if attempt == uuid.Nil {
			if proven := kept.proven(); proven != nil && errors.Is(err, sessionlog.ErrAttemptOpen) {
				// The open attempt is this executor's earlier one, under an incarnation since
				// replaced, whose gate was proven shut. This Run, under the live lease, ends the call
				// with that proof rather than leaving the call blocked; the earlier attempt's
				// consumed right stays consumed.
				return e.refuseStart(ctx, r, spec.Output, proven, fmt.Errorf("%w: attempt %s", errGateShut, proven.AttemptID))
			}
			return e.refuseStart(ctx, r, spec.Output, nil, err)
		}
		if errors.Is(err, sessionlog.ErrStarted) {
			// This exact attempt's right is already consumed. An earlier Run of it whose start was
			// refused under a lease that then moved kept the proof that its gate stayed shut; this
			// Run, under the live lease, settles that attempt with the proof rather than passing it.
			// With no proof, a process of the attempt may exist, and the driver must reconcile.
			proven := kept.proven()
			if proven == nil || proven.AttemptID != attempt || proven.LauncherID != launcher {
				return e.refuseStart(ctx, r, spec.Output, nil, err)
			}
			return e.refuseStart(ctx, r, spec.Output, proven, fmt.Errorf("%w: attempt %s", errGateShut, attempt))
		}
		return e.refuseStart(ctx, r, spec.Output, &sessionlog.NotStartedAttempt{AttemptID: attempt, LauncherID: launcher,
			Proof: "the log refused the fork right before the reaper was asked to fork: " + err.Error()}, err)
	}
	sup, err := e.startToolwrap(ctx, &spec, gen, attempt, launcher)
	if err != nil {
		// Two shapes, told apart by proof rather than by where the failure happened. A failure
		// carrying ErrNoFork cloned nothing, so there is nothing to release and the call ends as
		// a durable not_started. Anything else may have run — a helper started whose ready line
		// never came, a release that could not be confirmed — and the driver must reconcile.
		if errors.Is(err, ErrNoFork) {
			return e.refuseStart(ctx, r, spec.Output, &sessionlog.NotStartedAttempt{AttemptID: attempt, LauncherID: launcher,
				Proof: "the reaper refused before it forked: " + err.Error()}, err)
		}
		if closed := e.closed(); closed != nil {
			return fmt.Errorf("%w: start the toolwrap of %s: %w", closed, r.Call, err)
		}
		e.removeCall(r.Session, r.Call, spec.Output)
		return fmt.Errorf("executor: %s may have run in workspace directory %q: %w", r.Call, r.Dir, err)
	}
	started, err := event.New(event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{
		CallID: r.Call, ExecutorID: e.cfg.ID, PID: sup.pid, PGID: sup.pid,
		WorkspaceDir: r.Dir, ExecutorIncarnation: e.incarnation,
		AttemptID: &attempt, Generation: gen.number, CgroupID: gen.cgroupID,
		Namespace: e.namespaced,
	})
	if err == nil {
		started.Epoch = r.Epoch
		_, err = e.cfg.Log.Write(ctx, r.Session, r.Epoch, started)
	}
	exited = sup.exited
	if err != nil {
		if closed := e.closed(); closed != nil {
			// The executor closed while the write was in flight. The Run leaves the held tool,
			// its record and its kept attempt as they stand, as a process that stopped here
			// would, and the next executor resumes the call from them. A process that stops
			// closes its end of the gate with it, so this Run closes that end too: toolwrap then
			// reads the end of its input, records the call not started and ends, and a
			// reconciliation or the next executor settles it. Left open, the gate would hold the
			// tool for as long as this process lives.
			_ = sup.in.Close()
			return fmt.Errorf("%w: tool_started for %s: %w", closed, r.Call, err)
		}
		// The tool was held at its gate. Whether it stayed there is read from toolwrap's own
		// record once toolwrap has ended, never assumed: toolwrap makes the record running before
		// it opens the gate. Only with that proof does the call end as not_started, through the
		// log's fenced door, with an error a driver reads as settled. The proof is kept before
		// the record it was read from goes, so a failed write, a moved lease or a restart still
		// has it; without it kept, the record stays for the next follower to read again.
		sup.abort(e.cfg.Grace)
		proof, shut := gateShut(path)
		if !shut {
			e.removeCall(r.Session, r.Call, spec.Output)
			return fmt.Errorf("executor: tool_started for %s failed, and its gate could not be proven shut, so whether the tool ran is unknown: %w", r.Call, err)
		}
		kept.Proof = proof
		if keepErr := e.keepAttempt(r.Session, r.Call, kept); keepErr != nil {
			return fmt.Errorf("executor: tool_started for %s failed, and the proof that its gate stayed shut could not be kept: %w", r.Call, errors.Join(err, keepErr))
		}
		e.removeCall(r.Session, r.Call, spec.Output)
		held := kept.proven()
		if !errors.Is(err, sessionlog.ErrFenced) {
			resErr := e.writeNotStarted(ctx, r, held, err)
			if resErr == nil {
				e.dropAttempt(r.Session, r.Call)
				return fmt.Errorf("%w: tool_started for %s, so the tool did not run: %w", command.ErrNotStarted, r.Call, err)
			}
			if !errors.Is(resErr, sessionlog.ErrFenced) {
				e.cfg.Logf("executor: record that %s did not start: %v", r.Call, resErr)
				return fmt.Errorf("executor: tool_started for %s was refused, and its not_started could not be recorded: %w", r.Call, errors.Join(err, resErr))
			}
			err = errors.Join(err, resErr)
		}
		// The lease moved while the tool was held, so the call is the live holder's now, and this
		// Run writes nothing. The kept proof lets the live holder's Run of this attempt, or of a
		// replacement's, settle it under its own lease.
		return fmt.Errorf("%w: tool_started for %s was refused under a lease that is no longer live, so the tool did not run: %w", command.ErrNotStarted, r.Call, err)
	}
	if err := sup.release(); err != nil {
		if closed := e.closed(); closed != nil {
			return fmt.Errorf("%w: release %s: %w", closed, r.Call, err)
		}
		sup.abort(e.cfg.Grace)
		if proof, shut := gateShut(path); shut {
			return e.endUnreleased(ctx, r, spec.Output, kept, proof, err)
		}
		if rec, rerr := toolwrap.ReadRecord(path); rerr == nil && rec == nil {
			e.removeCall(r.Session, r.Call, spec.Output)
			return fmt.Errorf("executor: toolwrap ended before it released %s, so the tool did not run: %w", r.Call, err)
		}
		e.cfg.Logf("executor: release %s: %v", r.Call, err)
	}
	e.follow(r.Session, r.Call, sup.exited)
	return nil
}

func environ(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func (e *Executor) removeCall(sid uuid.UUID, call, output string) {
	e.markRemoved(sid, call)
	for _, path := range [...]string{recordPath(e.cfg.Dir, sid, call), output, stdinPath(e.cfg.Dir, sid, call), logPath(e.cfg.Dir, sid, call)} {
		if path == "" {
			continue
		}
		if err := toolwrap.RemoveFile(path); err != nil {
			e.cfg.Logf("executor: %v", err)
		}
	}
}

func (e *Executor) markRemoved(sid uuid.UUID, call string) {
	key := callKey{sid, call}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, followed := e.watching[key]; followed {
		e.watching[key] = true
	}
}

type supervisor struct {
	in      *os.File
	pid     int
	attempt uuid.UUID
	answers chan toolwrap.Ready
	exited  chan struct{}
	// handoff closes the call's launch right against the child the reaper made, once. The right
	// became that child when the reaper named it, whatever the helper does next, so every end of
	// the supervisor hands it off: a release that answers the tool runs, after the fenced
	// tool_started, so the close adds no round trip between the plan and the start, and an abort,
	// which shuts the gate first. A call that ends not_started has its right handed off too. The
	// log never closes a consumed right on the gate's proof, which is this executor's word; the
	// handoff owes the drain's evidence that the child is gone, as any handoff does, and the stop
	// completes on that evidence. A Run that stops before either keeps its right consumed for the
	// next executor's adoption, the drain or a fence.
	handoff func()
}

// handOff runs the supervisor's handoff, if it has one.
func (s *supervisor) handOff() {
	if s.handoff != nil {
		s.handoff()
	}
}

// startToolwrap starts the call's helper and follows it. The helper is forked by this
// generation's reaper, never by this process: the fork right admitted for the call is the
// reaper's, and the reaper is what waits for the child, because it is the parent.
//
// The right is closed here, once the launch has an answer: handed off against the child the
// reaper made, or aborted with the reaper's proof that nothing was cloned. A right left consumed
// keeps the incarnation's evidence owed, so a stop could never complete after this call.
func (e *Executor) startToolwrap(ctx context.Context, spec *toolwrap.Spec, gen *generation, attempt, launcher uuid.UUID) (*supervisor, error) {
	if gen == nil || gen.launcher == nil {
		return nil, ErrNoReaperLaunch
	}
	launch := ticketClose{session: spec.Session, gen: gen, attempt: attempt, launcher: launcher, what: "call " + spec.Call}
	// refused closes the right of a launch this process gave up on before the reaper was asked
	// to clone anything. Only the reaper's abort and its proof that nothing was cloned let the
	// launch be answered as one that forked nothing. Without that proof the right stays consumed,
	// its close is kept, and the launch is not said to have cloned nothing.
	refused := func(err error) (*supervisor, error) {
		launch.refused = err
		if closeErr := e.tryClose(ctx, launch); closeErr != nil && !errors.Is(closeErr, sessionlog.ErrNoTicket) {
			e.closeFailed(launch, closeErr)
			return nil, fmt.Errorf("executor: the launch was refused (%v), and its reaper did not prove that nothing was cloned: %v", err, closeErr)
		}
		return nil, fmt.Errorf("%w: %w", ErrNoFork, err)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return refused(err)
	}
	defer inR.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inW.Close()
		return refused(err)
	}
	defer func() {
		if outR != nil {
			_ = outR.Close()
		}
	}()
	stderr, err := os.OpenFile(logPath(e.cfg.Dir, spec.Session, spec.Call), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		_ = inW.Close()
		_ = outW.Close()
		return refused(err)
	}
	defer stderr.Close()
	argv := []string{e.cfg.Toolwrap}
	if e.namespaced {
		argv = append(argv, toolwrap.ModeNamespace)
	}
	// The helper's three streams are handed to the reaper as descriptors, and the namespace mode
	// is named rather than supplied as process attributes.
	// The helper is launched with no working directory of its own: it enters the workspace
	// itself, after reading its spec, so a workspace it cannot enter is reported as that rather
	// than as the reaper failing to exec its own binary.
	child, err := e.launchToolwrap(gen, attempt, argv, "", [3]*os.File{inR, outW, stderr}, e.namespaced)
	_ = outW.Close()
	if err != nil {
		// The reaper refused before anything could be cloned, or it did not: only its own named
		// refusals prove the first, and ImplA9 measured why the difference is not cosmetic. A
		// program missing at the moment of the exec is a child that was cloned, failed to exec
		// and was reaped — no process survives it, but "nothing was cloned" is still false, and
		// a not_started written on it would be a true outcome resting on a false proof.
		_ = inW.Close()
		if reaper.RefusedBeforeFork(err) {
			return refused(fmt.Errorf("launch toolwrap through the reaper: %w", err))
		}
		// Whether a clone was made is the reaper's record to say, not this answer's: the close
		// reads it, and hands the right off or aborts it with proof accordingly.
		e.closeLaunch(ctx, launch)
		return nil, fmt.Errorf("launch toolwrap through the reaper: %w", err)
	}
	// Past this line a process exists. No failure below may claim nothing was cloned. The right
	// is handed off against that process when the helper is released, or when it is aborted,
	// whatever it then answers: a call that ends not_started has its right handed off too, and
	// the drain's evidence that the child is gone settles the handoff. A Run that stops before
	// either leaves the right consumed for the next executor's adoption, the drain or a fence.
	// While the right is consumed, or handed off without that evidence, the incarnation's
	// evidence stays owed, as it must while the child may live.
	launch.child = &child
	sup := &supervisor{in: inW, pid: child.PID, attempt: attempt,
		answers: make(chan toolwrap.Ready, 2), exited: make(chan struct{}),
		handoff: sync.OnceFunc(func() { e.closeLaunch(ctx, launch) })}
	key := callKey{session: spec.Session, call: spec.Call}
	if e.namespaced {
		spec.NamespacePID = child.PID
		spec.NamespaceStart, _ = toolwrap.StartTime(spec.NamespacePID)
		if spec.NamespaceStart != 0 {
			e.mu.Lock()
			if e.activeNamespaces == nil {
				e.activeNamespaces = make(map[callKey]toolwrap.Record)
			}
			e.activeNamespaces[key] = toolwrap.Record{Session: spec.Session, Call: spec.Call, Namespace: true,
				Supervisor: spec.NamespacePID, SupervisorStart: spec.NamespaceStart}
			e.mu.Unlock()
		}
	}
	// The reaper is the helper's parent and the only process that can wait for it. The executor
	// follows the attempt instead: it asks the reaper what became of that attempt's child, which
	// answers from a durable record, so a restarted executor reads the result rather than waiting
	// on a process that is not its child and never relaunches on an unclear answer.
	go func() {
		e.followExit(gen, attempt)
		if e.namespaced {
			e.mu.Lock()
			delete(e.activeNamespaces, key)
			e.mu.Unlock()
		}
		close(sup.exited)
	}()
	go sup.read(outR, logPath(e.cfg.Dir, spec.Session, spec.Call))
	outR = nil
	if e.namespaced && spec.NamespaceStart == 0 {
		sup.abort(e.cfg.Grace)
		return nil, fmt.Errorf("executor: cannot identify tool namespace init")
	}
	line, err := json.Marshal(spec)
	if err != nil {
		sup.abort(e.cfg.Grace)
		return nil, err
	}
	if _, err := inW.Write(append(line, '\n')); err != nil {
		sup.abort(e.cfg.Grace)
		return nil, fmt.Errorf("executor: hand toolwrap its spec: %w", err)
	}
	r, err := sup.answer(ctx)
	if err == nil && (r.Error != "" || r.PID <= 0) {
		err = fmt.Errorf("executor: toolwrap: %s", r.Error)
	}
	if err != nil {
		sup.abort(e.cfg.Grace)
		return nil, err
	}
	sup.pid = r.PID
	if r.DirectoryFallback {
		e.directoryFallback.Do(func() {
			e.cfg.Logf("executor: cannot enter a pinned directory through /proc/self/fd at fork; checking it in the held child")
		})
	}
	return sup, nil
}

func (s *supervisor) read(out *os.File, log string) {
	defer out.Close()
	lines := bufio.NewReader(out)
	for range 2 {
		var r toolwrap.Ready
		line, err := lines.ReadBytes('\n')
		switch {
		case err != nil:
			r.Error = fmt.Sprintf("toolwrap ended before it answered (%v); its log is %s", err, log)
		case json.Unmarshal(line, &r) != nil:
			r.Error = fmt.Sprintf("toolwrap answered %q", line)
		}
		s.answers <- r
		if r.Error != "" {
			return
		}
	}
}

func (s *supervisor) answer(ctx context.Context) (toolwrap.Ready, error) {
	bound := time.NewTimer(readyBound)
	defer bound.Stop()
	select {
	case r := <-s.answers:
		return r, nil
	case <-ctx.Done():
		return toolwrap.Ready{}, ctx.Err()
	case <-bound.C:
		return toolwrap.Ready{}, fmt.Errorf("executor: toolwrap did not answer within %s", readyBound)
	}
}

// abort shuts the gate, hands the right off to the helper the reaper made, and, if the helper
// outlives its grace, signals it. The helper is the reaper's child, so this signals the pid rather
// than waiting on a process this executor does not own: the ending still comes from the reaper's
// record, through s.exited. The handoff comes before the wait, so the right's close does not wait
// out the grace.
func (s *supervisor) abort(grace time.Duration) {
	_ = s.in.Close()
	s.handOff()
	select {
	case <-s.exited:
	case <-time.After(grace + toolwrap.KillBound):
		if s.pid > 0 {
			_ = syscall.Kill(s.pid, syscall.SIGKILL)
		}
		<-s.exited
	}
}

func (s *supervisor) release() error {
	_, err := s.in.WriteString(toolwrap.GoLine)
	_ = s.in.Close()
	if err != nil {
		return err
	}
	r, err := s.answer(context.Background())
	if err == nil && (r.Error != "" || !r.Running) {
		err = fmt.Errorf("executor: toolwrap: %s", r.Error)
	}
	if err == nil {
		s.handOff()
	}
	return err
}

// Kill ends a running call's process group, for a cancel: through its toolwrap, which records the
// call as cancelled, or, where toolwrap is gone, by itself. A call with no running process is
// left as it is.
func (e *Executor) Kill(ctx context.Context, k command.Kill) error {
	ctx, done, err := e.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	if e.cfg.Activity != nil {
		e.cfg.Activity(1)
		defer e.cfg.Activity(-1)
	}
	s := e.session(k.Session)
	defer s.unlock()
	if err := e.checkIdentity(); err != nil {
		return err
	}
	if k.All == (k.Call != "") {
		return errors.New("executor: stop requires either a call or the entire session")
	}
	if k.Call != "" {
		if err := validCall(k.Call); err != nil {
			return err
		}
	}
	if k.All {
		ok, err := e.cfg.Log.CanStopToolSession(ctx, k.Session, k.Epoch)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: epoch %d cannot stop the session", command.ErrStale, k.Epoch)
		}
	}
	if err := e.observe(s, k.Session, k.Epoch); err != nil {
		return err
	}
	if k.All {
		return e.stopScopes(k.Session)
	}
	path := recordPath(e.cfg.Dir, k.Session, k.Call)
	rec, err := toolwrap.ReadRecord(path)
	if err != nil || rec == nil {
		return err
	}
	if rec.Namespace {
		return e.stopNamespaceRecord(path, rec)
	}
	switch rec.State {
	case toolwrap.StateStarting:
		return e.killStarting(k.Session, k.Call, rec)
	case toolwrap.StateExited:
		return e.stopExited(path, rec)
	}
	if toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) {
		if err := syscall.Kill(rec.Supervisor, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("executor: stop toolwrap: %w", err)
		}
		toolwrap.WaitFor(e.cfg.Grace+toolwrap.KillBound+time.Second, func() bool {
			now, err := toolwrap.ReadRecord(path)
			return err != nil || now == nil || now.State == toolwrap.StateExited || !toolwrap.Alive(rec.Supervisor, rec.SupervisorStart)
		})
		if rec, err = toolwrap.ReadRecord(path); err != nil || rec == nil {
			return err
		}
		if rec.State == toolwrap.StateExited {
			return e.stopExited(path, rec)
		}
	}
	if err := e.stopRecordedGroup(rec); err != nil {
		return err
	}
	rec.State, rec.Ended = toolwrap.StateExited, toolwrap.EndedCancelled
	if err := toolwrap.WriteRecord(path, rec); err != nil {
		return err
	}
	e.follow(k.Session, k.Call, nil)
	return nil
}

func (e *Executor) stopExited(path string, rec *toolwrap.Record) error {
	if rec.GroupStopped {
		return nil
	}
	if err := toolwrap.StopExitedGroup(rec, e.cfg.Grace); err != nil {
		if len(rec.GroupRemaining) != 0 {
			return errors.Join(err, toolwrap.WriteRecord(path, rec))
		}
		return err
	}
	rec.GroupStopped = true
	rec.GroupRemaining = nil
	return toolwrap.WriteRecord(path, rec)
}

func (e *Executor) killStarting(sid uuid.UUID, call string, rec *toolwrap.Record) error {
	if toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) {
		if err := syscall.Kill(rec.Supervisor, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("executor: stop starting toolwrap: %w", err)
		}
		if !toolwrap.WaitFor(toolwrap.KillBound, func() bool { return !toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) }) {
			return fmt.Errorf("executor: starting toolwrap %d did not stop", rec.Supervisor)
		}
	}
	if toolwrap.Alive(rec.PID, rec.Start) {
		if err := toolwrap.StopGroup(rec.PGID, e.cfg.Grace, toolwrap.KillBound); err != nil {
			return err
		}
	}
	path := recordPath(e.cfg.Dir, sid, call)
	now, err := toolwrap.ReadRecord(path)
	if err != nil || now == nil {
		return err
	}
	if now.State != toolwrap.StateExited {
		now.Ended = toolwrap.EndedNotStarted
		if now.State == toolwrap.StateRunning {
			now.Ended = toolwrap.EndedCancelled
		}
		now.State = toolwrap.StateExited
		if err := toolwrap.WriteRecord(path, now); err != nil {
			return err
		}
	}
	e.follow(sid, call, nil)
	return nil
}

// Reconcile sorts calls as live, exited or missing (Reconciliation), and follows each live or
// exited call to its result. A starting record is live while its toolwrap lives, and missing
// once no toolwrap of it is left, when the record is dropped. A running record whose toolwrap and
// tool are both gone with no exit recorded is exited, as a call whose end is unknown. A call with
// no record whose kept attempt carries the proof that its gate stayed shut is first ended with
// that proof, and is then exited: its result is in the log. A consumed right of it stays consumed.
func (e *Executor) Reconcile(ctx context.Context, r command.Reconcile) (command.Reconciliation, error) {
	if e.cfg.Activity != nil {
		e.cfg.Activity(1)
		defer e.cfg.Activity(-1)
	}
	out := command.Reconciliation{Live: []string{}, Exited: []string{}, Missing: []string{}}
	ctx, done, err := e.begin(ctx)
	if err != nil {
		return out, err
	}
	defer done()
	s := e.session(r.Session)
	defer s.unlock()
	if err := e.checkIdentity(); err != nil {
		return out, err
	}
	if err := e.observe(s, r.Session, r.Epoch); err != nil {
		return out, err
	}
	head, err := e.cfg.Log.Head(ctx, r.Session)
	if err != nil && !errors.Is(err, sessionlog.ErrNoSession) {
		return out, err
	}
	if head.QuarantineReason != "" {
		if err := e.stopScopes(r.Session); err != nil {
			return out, err
		}
	}
	for _, call := range r.Calls {
		if validCall(call) != nil {
			out.Missing = append(out.Missing, call)
			continue
		}
		rec, err := toolwrap.ReadRecord(recordPath(e.cfg.Dir, r.Session, call))
		if errors.Is(err, toolwrap.ErrMalformedRecord) {
			e.cfg.Logf("executor: cannot account for %s/%s: %v", r.Session, call, err)
			out.Missing = append(out.Missing, call)
			continue
		}
		if err != nil {
			return out, err
		}
		switch {
		case rec == nil:
			e.mu.Lock()
			active, ok := e.activeNamespaces[callKey{session: r.Session, call: call}]
			e.mu.Unlock()
			if ok {
				if err := e.stopNamespaceRecord(recordPath(e.cfg.Dir, r.Session, call), &active); err != nil {
					return out, err
				}
			}
			if err := e.accountUnrecorded(ctx, r, call, &out); err != nil {
				return out, err
			}
		case rec.State == toolwrap.StateStarting && toolwrap.Alive(rec.Supervisor, rec.SupervisorStart):
			out.Live = append(out.Live, call)
			e.follow(r.Session, call, nil)
		case rec.State == toolwrap.StateStarting:
			if err := e.dropStarting(rec); err != nil {
				return out, err
			}
			if err := e.accountUnrecorded(ctx, r, call, &out); err != nil {
				return out, err
			}
		case rec.State == toolwrap.StateRunning && (toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) || toolwrap.Alive(rec.PID, rec.Start)):
			out.Live = append(out.Live, call)
			e.follow(r.Session, call, nil)
		case rec.State == toolwrap.StateRunning:
			if err := e.markLost(r.Session, call); err != nil {
				return out, err
			}
			out.Exited = append(out.Exited, call)
			e.follow(r.Session, call, nil)
		default:
			out.Exited = append(out.Exited, call)
			e.follow(r.Session, call, nil)
		}
	}
	return out, nil
}

// EndProcesses ends every process of a session's incarnation(s) for the given stop request. It
// validates that requestSeq names an exact pending stop, takes the log's drain challenge, kills
// the generation's group, reads emptiness through the pinned descriptor under that challenge,
// and appends the authenticated evidence for each owed incarnation.
//
// The outcomes are a progress report, never evidence: a stop settles only on the durable
// evidence appended here, so an incarnation whose processes could not be examined is reported as
// still owing evidence rather than as ended.
//
// First it checks that the request names an exact pending stop, and refuses one that does not
// before it writes anything. Then it ends each call of the session whose record is gone but whose
// kept attempt carries the proof that its gate stayed shut, also under a result the driver
// already wrote. That closes an attempt's right only when the right was never consumed; a consumed
// right, which the stop waits for, stays consumed. A call it cannot end is logged and stays owed.
// When it ended one, it reads the stop again, since that can change what the stop waits for.
func (e *Executor) EndProcesses(ctx context.Context, r command.EndProcesses) ([]command.IncarnationOutcome, error) {
	if e.cfg.Activity != nil {
		e.cfg.Activity(1)
		defer e.cfg.Activity(-1)
	}
	ctx, done, err := e.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	status, err := e.pendingStop(ctx, r)
	if err != nil {
		return nil, err
	}
	settled := false
	for _, call := range e.unrecordedProofs(r.Session) {
		ended, err := e.settleKept(ctx, r.Session, call, e.newestEpoch(r.Session, 0))
		if err != nil {
			e.cfg.Logf("executor: end %s/%s with its kept proof before the stop: %v", r.Session, call, err)
		}
		settled = settled || ended
	}
	if settled {
		if status, err = e.pendingStop(ctx, r); err != nil {
			return nil, err
		}
	}
	return e.endProcesses(ctx, r, status)
}

// dropStarting removes a starting record whose toolwrap is gone. The proof that its kept attempt's
// gate stayed shut is read from the record and kept first, so the call can still end as not
// started once the record is gone; when that proof cannot be kept, the record stays for the next
// reader to read again.
func (e *Executor) dropStarting(rec *toolwrap.Record) error {
	if toolwrap.Alive(rec.PID, rec.Start) {
		_ = syscall.Kill(-rec.PGID, syscall.SIGKILL)
	}
	if _, err := e.keepGateProof(rec.Session, rec.Call); err != nil {
		return fmt.Errorf("executor: keep the gate proof of %s/%s before its record goes: %w", rec.Session, rec.Call, err)
	}
	e.removeCall(rec.Session, rec.Call, rec.Output)
	return nil
}

func (e *Executor) markLost(sid uuid.UUID, call string) error {
	path := recordPath(e.cfg.Dir, sid, call)
	rec, err := toolwrap.ReadRecord(path)
	if err != nil || rec == nil || rec.State == toolwrap.StateExited {
		return err
	}
	rec.Ended = toolwrap.EndedLost
	if rec.State == toolwrap.StateStarting {
		rec.Ended = toolwrap.EndedNotStarted
	}
	rec.State = toolwrap.StateExited
	return toolwrap.WriteRecord(path, rec)
}
