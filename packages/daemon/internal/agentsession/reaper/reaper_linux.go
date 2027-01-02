// Package reaper is the independent process supervisor of one executor generation. It owns every
// tool process of its generation, outlives the executor that started it, and answers one captured
// socket. A fork right is claimed once; an abort is irreversible; a started child is tracked by
// pid and start time, so a pid the kernel reused is never taken for it.
package reaper

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/procreap"
)

var (
	// ErrGeneration is a client of another generation reaching this reaper.
	ErrGeneration = errors.New("reaper: the socket belongs to another generation")
	// ErrClaimed is a second claim of one attempt's fork right.
	ErrClaimed = errors.New("reaper: the attempt's fork right is already claimed")
	// ErrNoClaim is a start of an attempt whose fork right was never claimed.
	ErrNoClaim = errors.New("reaper: the attempt has no claimed fork right")
	// ErrAborted is a start of an attempt whose fork right was irrevocably aborted.
	ErrAborted = errors.New("reaper: the attempt was aborted and can never start a process")
	// ErrStarted is a second start of one attempt: its child is already tracked.
	ErrStarted = errors.New("reaper: the attempt already started its process")
	// ErrNoAnswer is a reaper that did not answer within the client's deadline, as a stopped or
	// wedged one does not. It is a refusal, never a reason to wait.
	ErrNoAnswer = errors.New("reaper: the reaper did not answer")
	// ErrNoProgram is a launch whose program could not be opened. It is raised before anything
	// is recorded or cloned, so it is one of the refusals that prove a call never started.
	ErrNoProgram = errors.New("reaper: the program cannot be opened, so nothing was cloned")
	// ErrNotRecorded is a launch whose clone could not first be recorded durably. Nothing is
	// cloned without that record, so it is one of the refusals that precede the fork.
	ErrNotRecorded = errors.New("reaper: the clone could not be recorded, so nothing was cloned")
	// ErrInstanceUnpinned is a launch in a generation whose record names a cgroup instance that
	// this reaper could not pin again after a restart. Its call leaf could not be made under that
	// instance, so nothing is cloned: a tool cloned outside every leaf could not be killed or read
	// by the drain. It is raised before the generation is marked as started.
	ErrInstanceUnpinned = errors.New("reaper: this generation's recorded cgroup instance could not be pinned again, so nothing was cloned")
)

// refusalsBeforeFork are this reaper's refusals that are raised before a clone is attempted.
var refusalsBeforeFork = []error{
	ErrNoProgram, ErrNotRecorded, ErrNoClaim, ErrAborted, ErrNotSealed, ErrNoInstance, ErrRights, ErrGeneration,
	ErrInstanceUnpinned,
}

// namedRefusals are the sentinels a client reads back from a reaper's answer: every refusal
// that precedes the fork, and the refusals that do not.
var namedRefusals = append([]error{ErrClaimed, ErrStarted, ErrChallengeBinding, ErrJournalLost}, refusalsBeforeFork...)

// RefusedBeforeFork says whether an error from a launch is one of this reaper's refusals, every
// one of which is raised before a clone is attempted. It is the proof an executor needs to end a
// call as never started; anything else — a transport failure, a start that failed inside the
// child — leaves a process that may have existed, and must be reconciled rather than settled.
func RefusedBeforeFork(err error) bool {
	for _, refusal := range refusalsBeforeFork {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// State is where one attempt's fork right stands. The transitions are claimed → aborted,
// claimed → started and claimed → failed, and each end is final. An abort may also come first,
// before any claim, as a tombstone: the attempt is then aborted and can never be claimed.
type State string

const (
	StateClaimed State = "claimed"
	StateAborted State = "aborted"
	StateStarted State = "started"
	// StateFailed is a clone whose exec failed inside the child. A process existed and was reaped
	// by this reaper before Start returned, so it is never a proof that nothing was cloned.
	StateFailed State = "failed"
)

// Child is a tracked tool process: its pid and the start time that tells it from a later process
// the kernel gave the same pid.
type Child struct {
	PID      int    `json:"pid"`
	Start    uint64 `json:"start"`
	BootID   string `json:"boot_id"`
	PIDNS    uint64 `json:"pid_ns"`
	CgroupNS uint64 `json:"cgroup_ns"`
}

// consumeIdentity reads, at the moment the right was consumed, what tells this process from a
// later one the kernel gives the same pid: its start time, the boot it belongs to, and the pid
// and cgroup namespaces it was placed in. newPIDNS says it was cloned into a pid namespace of
// its own.
//
// A tool that ended before Start returned is a zombie until this reaper waits for it, and the
// kernel drops a process's namespaces when it exits, so its cgroup namespace can no longer be
// read. Where it was placed is still known. No launch gives a child a cgroup namespace of its
// own (NamespaceAttrs has no CLONE_NEWCGROUP, and the plain launch only makes a session), so
// the child's is this reaper's. A child left in this reaper's pid namespace shares that too. A
// child cloned into a new pid namespace was the only member of it; when that namespace cannot
// be read it stays zero, and a handoff that must name it is refused rather than given one the
// child was not in.
func consumeIdentity(pid int, newPIDNS bool) Child {
	child := Child{PID: pid}
	child.Start = startTicks(pid)
	if boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		child.BootID = trimLine(string(boot))
	}
	child.PIDNS = namespaceInode(pid, "pid")
	if child.PIDNS == 0 && !newPIDNS {
		child.PIDNS = namespaceInode(os.Getpid(), "pid")
	}
	child.CgroupNS = namespaceInode(pid, "cgroup")
	if child.CgroupNS == 0 {
		child.CgroupNS = namespaceInode(os.Getpid(), "cgroup")
	}
	return child
}

// startTicks is pid's start time in clock ticks since boot, read whatever state the process is
// in, or zero when /proc cannot say. The reaper reads it just after the clone and before it
// waits, so the pid still names the reaper's own child — a zombie at worst, whose pid the kernel
// cannot give to another process until this reaper reaps it. procreap.StartTime answers no start
// time for a zombie, so a tool that exited at once would be answered with no start time, and the
// client refuses a launch answered with no child.
func startTicks(pid int) uint64 {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0
	}
	// The command name is in parentheses and may hold anything, so the fields are counted from
	// the last closing one. The state is the first of them, and the start time the twentieth.
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return 0
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 {
		return 0
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0
	}
	return start
}

func namespaceInode(pid int, kind string) uint64 {
	var stat syscall.Stat_t
	if err := syscall.Stat("/proc/"+strconv.Itoa(pid)+"/ns/"+kind, &stat); err != nil {
		return 0
	}
	return stat.Ino
}

func trimLine(s string) string { return strings.TrimSpace(s) }

// Attempt is one attempt's fork right as the reaper still holds it, for an executor that
// reconnects after its own restart, or one that adopts this reaper's generation.
type Attempt struct {
	AttemptID uuid.UUID `json:"attempt_id"`
	State     State     `json:"state"`
	Child     Child     `json:"child,omitzero"`
	Live      bool      `json:"live"`
	// Cloned says a clone was made, or begun, under this right. A cloned attempt never proves
	// that no process of it existed, whatever its state.
	Cloned bool `json:"cloned,omitempty"`
	// ExecError is why a failed attempt's exec failed inside its clone.
	ExecError string `json:"exec_error,omitempty"`
	// LeafID is the kernel id of the call leaf the clone was made into, zero when the reaper
	// made none, as a standalone reaper does not.
	LeafID uint64 `json:"leaf_id,omitempty"`
	// LeafEmpty says a failed attempt's leaf, LeafID, read populated 0 once Start had reaped
	// its clone, and that the reading is on disk. It proves that no process of the attempt runs,
	// not that none existed: it closes a right as a failed exec, never as a right never used.
	// startWithEnv says why the reading covers every process the attempt could have made.
	LeafEmpty bool `json:"leaf_empty,omitempty"`
}

type attempt struct {
	state State
	child Child
	// cloned says a clone was attempted for this attempt, set durably before the call that makes
	// it. A start that fails inside the child — an exec refused, a cgroup that would not take
	// it — leaves a process that existed, so state alone cannot prove that nothing was cloned.
	cloned bool
	// abortKept says the abort is on disk. Only a kept abort proves no fork: an abort this
	// process holds only in memory would be forgotten by a restart, and a later claim could
	// then open the right again.
	abortKept bool
	// execError is why a failed attempt's exec failed.
	execError string
	// leafID is the kernel id of the leaf the clone was made into, kept on the cloned line
	// before the clone. Zero is no leaf.
	leafID uint64
	// leafEmpty says the failed line kept that leafID read populated 0 after the clone was
	// reaped. A reading the journal did not take proves nothing, as an unkept abort does not.
	leafEmpty bool
	// leaf is this call's own cgroup, which the tool was cloned into. The reaper is never in it,
	// so ending it cannot end the reaper.
	leaf *Instance
	// leafGone says a restarted reaper found the leaf this attempt cloned into removed: nothing
	// is at the leaf's path, or a cgroup with another kernel id is. Cgroup v2 removes a cgroup
	// only while it is unpopulated, and it has no rename, so the leaf held no process when it
	// went, and a cgroup later made at its name is another one, never read or killed as this
	// attempt's. A leaf read empty is the same cover; this is that cover kept by the kernel.
	leafGone bool
	// leafUnread is why a restarted reaper could not read the leaf this attempt cloned into. An
	// attempt whose leaf cannot be read is never covered: it may still hold the clone.
	leafUnread error
	// inFlight says the cloned mark is on disk and Start has not yet returned: the clone may be
	// made at any moment, and no reading of the attempt can yet cover the process it makes. It is
	// held in memory only. An attempt read back from the journal is never in flight, because the
	// process that was about to clone for it is gone.
	inFlight bool
	// flightLeaf is the leaf a launch in flight clones into, and after a failed exec the same leaf
	// until dropLeaf retires it or makes it leaf. It lets KillCalls kill and callsEnded read a leaf
	// the launch still owns. It is a second reference, never an owner: nothing closes it through
	// this field, and it is cleared under mu, with the leaves write lock held, before the owner's
	// handle is closed or handed on.
	flightLeaf *Instance
}

// Supervisor owns one generation's attempts and children.
type Supervisor struct {
	generation     int64
	listener       net.Listener
	reportsPath    string
	generationPath string
	exitsPath      string
	attemptsPath   string
	// bookkeeping counts the per-child goroutines that write an exit record and retire a leaf,
	// so Close can wait for them rather than leaving writes behind it.
	bookkeeping sync.WaitGroup

	// Hold leaves for reading from snapshot through the last descriptor use.
	// Retirement takes the write lock before mu and retains it through detachment.
	leaves sync.RWMutex

	mu sync.Mutex
	// asked binds a drain id to the challenge it was first asked with, so a differing tuple
	// under that id is refused while the drain is still pending, not only once it has settled.
	asked    map[string]Challenge
	attempts map[uuid.UUID]*attempt
	clients  int
	since    time.Time
	reports  map[string]Observation
	exits    map[uuid.UUID]Exit
	// generationRecord is the durable record of this generation and the cgroup instance its
	// children belong to, written before any fork.
	generationRecord *generationRecord
	// instance is this generation's pinned cgroup, held by the reaper itself so every reading
	// and kill is made by the process that owns it.
	instance *Instance
	paused   bool
	// unpinned is why a restarted reaper could not pin again the instance its record names. A
	// launch is then refused with ErrInstanceUnpinned, which carries it.
	unpinned error
	// journalLost says a restarted reaper found its generation marked as started and its
	// attempts journal gone. The calls that generation cloned are then unknown, not absent, so
	// callsEnded answers errCallUnobservable rather than reading the empty set as ended.
	journalLost error
	// sealed closes admission: no new call may be launched into this generation after it, so
	// the set of calls an emptiness reading covers is fixed before anything is counted.
	sealed bool
	// sealPath is the durable record of the seal, beside the socket. A restarted reaper reads it
	// back before it serves, so it is as sealed as the reaper that sealed.
	sealPath string
	// attemptsSynced says the attempts journal's directory was synced after the journal was
	// first written, so its name is as durable as its lines. The caller of keepAttempt holds mu.
	attemptsSynced bool
	// journalBroken is why the attempts journal can take no more lines: an append failed and the
	// journal could not be cut back to where it was. Every later keepAttempt fails with it, so no
	// transition is acted on whose line could land after a torn one. The caller of keepAttempt
	// holds mu.
	journalBroken error
	// writeJournal, when set, replaces the write of one journal line. It exists for the tests of
	// a failed or short append; it is set before the append and never by a production reaper.
	writeJournal func(f *os.File, line []byte) (int, error)
	// trustReadOnlyUnmapped is the test sandbox's opt-in to trustedPath's one exception. It is
	// set before Serve and never after, so the launches that read it need no lock.
	trustReadOnlyUnmapped bool
	// beforeClone, when set, runs after a launch's checks and its leaf, just before the checks
	// are taken again under the lock and the clone is made. It exists for the tests of that
	// window; it is set before the launch and never by a production reaper.
	beforeClone func(uuid.UUID)
	// afterCloneMark, when set, runs after the cloned mark is on disk and mu is released, just
	// before the clone. It exists for the tests of a launch in flight; it is set before the
	// launch and never by a production reaper.
	afterCloneMark func(uuid.UUID)
}

// logf writes the reaper's own failures where its operator can see them. A reaper that cannot
// keep a result says so rather than losing it quietly.
func (s *Supervisor) logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

// Listen captures a socket for generation and owns it until Close. It reads back what an earlier
// reaper on this socket recorded: the cgroup instance this generation is bound to, the drain
// reports it already answered, what became of the children it reaped, every attempt it held, and
// whether it sealed admission, so a restart answers from the record rather than afresh. The seal
// is read before the socket is served: a restarted reaper of a sealed generation refuses every
// claim and launch from its first request, as the reaper that sealed it did.
func Listen(socket string, generation int64) (*Supervisor, error) {
	kept, asked, err := readReports(reportsPath(socket))
	if err != nil {
		return nil, err
	}
	ended, err := readExits(exitsPath(socket))
	if err != nil {
		return nil, err
	}
	// Every claim is on the journal before it is granted, so a generation that forked has a
	// journal. Whether the file is there is read apart from its lines: readAttempts reads a
	// missing journal as no attempts, which is true only of a generation that never forked.
	_, journalErr := os.Lstat(attemptsPath(socket))
	if journalErr != nil && !errors.Is(journalErr, os.ErrNotExist) {
		return nil, fmt.Errorf("reaper: read attempts: %w", journalErr)
	}
	held, err := readAttempts(attemptsPath(socket))
	if err != nil {
		return nil, err
	}
	sealed, err := readSeal(sealPath(socket))
	if err != nil {
		return nil, err
	}
	var bound *generationRecord
	var pinned *Instance
	var unpinned, journalLost error
	switch record, err := readGeneration(generationPath(socket)); {
	case err == nil:
		bound = &record
		// A restarted reaper pins the same cgroup again, so it keeps answering for the instance
		// its children are in rather than losing it. A path that no longer names that instance
		// is left unpinned: the generation is then known but unobservable, which is reported
		// rather than guessed at, and no launch is made into it.
		if record.Path != "" {
			again, err := Pin(record.Path)
			switch {
			case err != nil:
				unpinned = err
			case again.KernelID == record.InstanceID:
				pinned = again
			default:
				unpinned = fmt.Errorf("%w: %s is instance %d, not the recorded %d", ErrInstanceChanged, record.Path, again.KernelID, record.InstanceID)
				_ = again.Close()
			}
		}
		if record.Started && errors.Is(journalErr, os.ErrNotExist) {
			journalLost = fmt.Errorf("reaper: generation %d is recorded as started, and its attempts journal %s is gone", record.Generation, attemptsPath(socket))
		}
	case !errors.Is(err, ErrNoInstance):
		return nil, err
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("reaper: listen: %w", err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("reaper: socket mode: %w", err)
	}
	repinLeaves(pinned, held, Pin)
	return &Supervisor{
		generation:       generation,
		listener:         l,
		reportsPath:      reportsPath(socket),
		generationPath:   generationPath(socket),
		exitsPath:        exitsPath(socket),
		attemptsPath:     attemptsPath(socket),
		attempts:         held,
		since:            time.Now(),
		reports:          kept,
		asked:            asked,
		exits:            ended,
		generationRecord: bound,
		instance:         pinned,
		unpinned:         unpinned,
		journalLost:      journalLost,
		sealed:           sealed,
		sealPath:         sealPath(socket),
	}, nil
}

// TrustReadOnlyUnmapped lets this supervisor launch a program beneath directories owned by an id
// its user namespace does not map, when each is on a read-only mount and no group or other may
// write it. Bazel's linux-sandbox hides root that way: every directory root owns, such as /home,
// shows the overflow uid, and nothing inside can say who really owns it. The owner could still
// write it from outside the namespace, so this is for a sandboxed test, which accepts that
// risk, and never for a production executor. It must be called before Serve.
func (s *Supervisor) TrustReadOnlyUnmapped() {
	s.trustReadOnlyUnmapped = true
}

// pause and resume make the supervisor stop answering without closing its socket, as a stopped
// reaper does. They exist for the tests of the client's deadline.
func (s *Supervisor) pause() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = true
}

func (s *Supervisor) resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = false
}

// Close stops answering. It kills nothing: the children outlive the socket, and the next
// executor of this generation reattaches to them.
//
// It waits for the bookkeeping of children that have already exited — their durable exit record
// and the retirement of their leaf — so a closed supervisor writes nothing more. Without that a
// caller that closes and then removes the directory races those writes, and the files reappear
// under it.
func (s *Supervisor) Close() error {
	err := s.listener.Close()
	s.bookkeeping.Wait()
	return err
}

// Clients is how many clients are connected now.
func (s *Supervisor) Clients() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clients
}

// Idle is how long the supervisor has had no client. It is zero while one is connected.
func (s *Supervisor) Idle() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clients > 0 {
		return 0
	}
	return time.Since(s.since)
}

// Serve answers connections until Close.
func (s *Supervisor) Serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.clients++
		s.mu.Unlock()
		go func() {
			defer func() {
				s.mu.Lock()
				s.clients--
				if s.clients == 0 {
					s.since = time.Now()
				}
				s.mu.Unlock()
			}()
			s.answer(conn)
		}()
	}
}

type request struct {
	Op         string    `json:"op"`
	Generation int64     `json:"generation"`
	Attempt    uuid.UUID `json:"attempt,omitzero"`
	Argv       []string  `json:"argv,omitempty"`
	// Env is the environment this launch asks for, carried over the authenticated socket
	// rather than through argv, where its values would be readable by every process. EnvSet
	// tells an empty environment, which a caller may ask for, from none named, which inherits.
	Env      []string `json:"env,omitempty"`
	EnvSet   bool     `json:"env_set,omitempty"`
	Dir      string   `json:"dir,omitempty"`
	Instance uint64   `json:"instance,omitempty"`
	// Namespace asks for the one approved set of process attributes: the tool namespaces the
	// helper is started with. The caller names the mode it wants, never the attributes
	// themselves, so a client cannot ask this reaper to fork with attributes of its choosing.
	Namespace bool `json:"namespace,omitempty"`
	// Path is the cgroup a bind pins, so the reaper holds the descriptor rather than the caller.
	Path string `json:"path,omitempty"`
	// Challenge is the drain challenge a report must answer under, and RequestSeq the pending
	// stop it was issued for.
	Challenge  *Challenge `json:"challenge,omitempty"`
	RequestSeq int64      `json:"request_seq,omitempty"`
}

type response struct {
	Error    string       `json:"error,omitempty"`
	Child    Child        `json:"child,omitzero"`
	Live     bool         `json:"live,omitempty"`
	Attempts []Attempt    `json:"attempts,omitempty"`
	Instance uint64       `json:"instance,omitempty"`
	NoFork   bool         `json:"no_fork,omitempty"`
	Exit     *Exit        `json:"exit,omitempty"`
	Report   *Observation `json:"report,omitempty"`
}

// answer serves one client. Every read takes the request and any descriptors that came with it
// in the same message, so a launch's rights can never be attributed to another request.
func (s *Supervisor) answer(conn net.Conn) {
	defer conn.Close()
	unixConn, isUnix := conn.(*net.UnixConn)
	if !isUnix {
		return
	}
	enc := json.NewEncoder(conn)
	var pending []byte
	data := make([]byte, 64<<10)
	oob := make([]byte, unix.CmsgSpace(stdioRights*4)+unix.CmsgSpace(4))
	for {
		n, oobn, flags, _, err := unixConn.ReadMsgUnix(data, oob)
		if err != nil {
			return
		}
		var stdio [stdioRights]*os.File
		var rightsErr error
		if oobn > 0 {
			stdio, rightsErr = filesFromRights(oob[:oobn], flags)
		}
		pending = append(pending, data[:n]...)
		for {
			cut := bytes.IndexByte(pending, '\n')
			if cut < 0 {
				break
			}
			line := pending[:cut]
			pending = pending[cut+1:]
			var req request
			if err := json.Unmarshal(line, &req); err != nil {
				_ = enc.Encode(response{Error: err.Error()})
				closeRights(stdio)
				return
			}
			if req.Generation != s.generation {
				_ = enc.Encode(response{Error: ErrGeneration.Error()})
				closeRights(stdio)
				return
			}
			if req.Op == "launch" {
				if rightsErr != nil {
					_ = enc.Encode(response{Error: rightsErr.Error()})
					continue
				}
				if stdio[0] == nil {
					_ = enc.Encode(response{Error: fmt.Errorf("%w: none arrived", ErrRights).Error()})
					continue
				}
				res := s.doLaunch(req, stdio)
				stdio = [stdioRights]*os.File{}
				if err := enc.Encode(res); err != nil {
					return
				}
				continue
			}
			// A request that is not a launch must carry no descriptors: an unused right would
			// otherwise sit in this process until the connection closed.
			closeRights(stdio)
			stdio = [stdioRights]*os.File{}
			if err := enc.Encode(s.do(req)); err != nil {
				return
			}
		}
		closeRights(stdio)
	}
}

func closeRights(stdio [stdioRights]*os.File) {
	for _, f := range stdio {
		if f != nil {
			_ = f.Close()
		}
	}
}

// doLaunch forks the attempt's tool with the caller's three descriptors as its stdio. The
// descriptors are closed here whatever happens, so a refused or failed launch leaks none.
func (s *Supervisor) doLaunch(req request, stdio [stdioRights]*os.File) response {
	child, err := s.forkWithRights(req, stdio)
	if err != nil {
		return fail(err)
	}
	return response{Child: child}
}

func (s *Supervisor) do(req request) response {
	s.mu.Lock()
	stopped := s.paused
	s.mu.Unlock()
	if stopped {
		// A stopped reaper answers nothing at all. What ends the caller's ask is its own
		// deadline, which is the behaviour under test.
		select {}
	}
	switch req.Op {
	case "hello":
		return response{}
	case "identity":
		return response{Child: s.Identity()}
	case "exit":
		if exit, found := s.Exit(req.Attempt); found {
			return response{Exit: &exit}
		}
		return response{}
	case "claim":
		return fail(s.Claim(req.Attempt))
	case "abort":
		return fail(s.Abort(req.Attempt))
	case "start":
		child, err := s.Start(req.Attempt, req.Argv, req.Dir)
		if err != nil {
			return fail(err)
		}
		return response{Child: child}
	case "live":
		return response{Live: s.Live()}
	case "attempts":
		return response{Attempts: s.Attempts()}
	case "bind":
		return fail(s.Bind(req.Instance, req.Path))
	case "report":
		if req.Challenge == nil {
			return fail(ErrNoChallenge)
		}
		seen, err := s.ReportOwn(*req.Challenge, req.Generation, req.RequestSeq)
		if err != nil {
			return fail(err)
		}
		return response{Report: &seen}
	case "kill":
		return fail(s.KillOwn())
	case "seal":
		// A seal that could not be kept is refused, never answered as done: a caller told it
		// sealed would read an emptiness that a restart of this reaper could no longer hold.
		return fail(s.Seal())
	case "instance":
		instance, err := s.Instance()
		if err != nil {
			return fail(err)
		}
		return response{Instance: instance}
	case "no-fork":
		proof, err := s.NoFork(req.Attempt)
		if err != nil {
			return fail(err)
		}
		return response{NoFork: proof}
	}
	return response{Error: fmt.Sprintf("reaper: unknown operation %q", req.Op)}
}

func fail(err error) response {
	if err != nil {
		return response{Error: err.Error()}
	}
	return response{}
}

// Claim takes the attempt's one fork right. A second claim is refused, so no retry and no
// replacement launcher can fork again. The claim is on disk before it is granted, so a reaper
// that restarts still holds it.
//
// An aborted attempt answers ErrAborted, a tombstone included: an attempt aborted before this
// reaper ever saw its claim can never be claimed afterwards, so a claim that arrives late cannot
// open a right the abort closed.
//
// A new claim in a sealed generation is refused with ErrNotSealed, before anything is kept: the
// seal fixed the calls a drain covers, so no new right may be opened after it. A right claimed
// before the seal still answers ErrClaimed, and its launch is what the seal refuses.
func (s *Supervisor) Claim(id uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at, held := s.attempts[id]; held {
		if at.state == StateAborted {
			return ErrAborted
		}
		return ErrClaimed
	}
	if s.journalLost != nil {
		// A claim of an attempt the lost journal held, and maybe cloned, would be granted again.
		return fmt.Errorf("%w: %w", ErrJournalLost, s.journalLost)
	}
	if s.sealed {
		return fmt.Errorf("%w: this generation is sealed", ErrNotSealed)
	}
	if err := s.keepAttempt(attemptLine{AttemptID: id, Op: opClaim}); err != nil {
		return err
	}
	s.attempts[id] = &attempt{state: StateClaimed}
	return nil
}

// Abort gives up the attempt's fork right for good. It is idempotent, and it refuses to undo a
// clone: a clone made or begun, started or failed, is evidence of a process, not a right to
// abandon.
//
// An attempt this reaper never saw is aborted too, as a tombstone, so no claim of it can follow.
// That is sound only because every claim is on disk before it is granted: a reaper that has no
// record of an attempt never claimed it, and so never cloned for it.
//
// The abort is on disk before it is answered. When it cannot be written, the attempt is still
// aborted in this process, so nothing more is cloned for it here, but it proves nothing: NoFork
// answers false until an abort is kept, and Abort may be asked again to keep it.
func (s *Supervisor) Abort(id uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, held := s.attempts[id]
	switch {
	case !held && s.journalLost != nil:
		// The tombstone is a proof only where every claim is on disk. With the journal gone, an
		// attempt this reaper does not hold may have been claimed and cloned.
		return fmt.Errorf("%w: %w", ErrJournalLost, s.journalLost)
	case !held:
		at = &attempt{state: StateAborted}
		s.attempts[id] = at
	case at.state == StateStarted || at.state == StateFailed || at.cloned:
		return ErrStarted
	case at.state == StateAborted && at.abortKept:
		return nil
	}
	at.state = StateAborted
	if err := s.keepAttempt(attemptLine{AttemptID: id, Op: opAbort}); err != nil {
		return err
	}
	at.abortKept = true
	return nil
}

// Start forks the attempt's process and tracks it. It refuses an unclaimed attempt, an aborted
// one, and a second start. It also refuses before the generation has durably named the cgroup
// instance its children belong to, so no process can exist that no record covers.
func (s *Supervisor) Start(id uuid.UUID, argv []string, dir string) (Child, error) {
	return s.startWith(id, argv, dir, [stdioRights]*os.File{}, false)
}

// startWith forks the attempt's process with the given stdio, which is what a launch over the
// socket supplies. A zero stdio leaves the child with none, which is what a caller in this
// process asks for.
func (s *Supervisor) startWith(id uuid.UUID, argv []string, dir string, stdio [stdioRights]*os.File, namespaced bool) (Child, error) {
	return s.startWithEnv(id, argv, dir, nil, false, stdio, namespaced)
}

// startWithEnv is startWith with the launch's own environment. envSet distinguishes an empty
// environment, which a caller may ask for, from none named, which inherits this reaper's.
func (s *Supervisor) startWithEnv(id uuid.UUID, argv []string, dir string, env []string, envSet bool, stdio [stdioRights]*os.File, namespaced bool) (Child, error) {
	if len(argv) == 0 {
		return Child{}, errors.New("reaper: the attempt names no program")
	}
	// The program is opened, tested for execute permission, and then executed **through that
	// descriptor**, before anything is recorded or cloned. Two separate things rest on this.
	//
	// A program that is missing or not executable is refused here, with nothing cloned and no
	// record of a fork: Go's Start clones first and execs inside the child, so a failure found
	// there is a process that existed and was reaped, which cannot be called a call that never
	// started — the outcome would be right and the proof behind it false.
	//
	// What runs must also be the file this reaper checked. Main named two ways to hold that:
	// execute the descriptor, or verify that the program and every directory above it is owned
	// by root or by this process and writable by nobody else. Execing the descriptor through
	// /proc/self/fd was measured to break the namespaced launch — the helper dies before it
	// answers — so this takes the second: the ownership of the path is verified here, and a
	// program nobody else can replace cannot be swapped between this check and the exec.
	program, err := os.OpenFile(argv[0], os.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return Child{}, fmt.Errorf("%w: %s: %w", ErrNoProgram, argv[0], err)
	}
	defer program.Close()
	if err := unix.Faccessat(int(program.Fd()), "", unix.X_OK, unix.AT_EMPTY_PATH|unix.AT_EACCESS); err != nil {
		return Child{}, fmt.Errorf("%w: %s: %w", ErrNoProgram, argv[0], err)
	}
	s.mu.Lock()
	at, held := s.attempts[id]
	switch {
	case s.sealed:
		s.mu.Unlock()
		return Child{}, fmt.Errorf("%w: this generation is sealed", ErrNotSealed)
	case !held:
		s.mu.Unlock()
		return Child{}, ErrNoClaim
	case at.state == StateAborted:
		s.mu.Unlock()
		return Child{}, ErrAborted
	case at.state == StateStarted || at.state == StateFailed || at.cloned:
		// A second start, or one racing a clone another launch of this attempt already began.
		s.mu.Unlock()
		return Child{}, ErrStarted
	case s.generationRecord == nil:
		s.mu.Unlock()
		return Child{}, ErrNoInstance
	case s.generationRecord.Path != "" && s.instance == nil:
		// The record names a cgroup and this reaper holds none: it restarted and could not pin
		// that cgroup again. callLeaf would make no leaf, and the tool would be cloned into this
		// reaper's own cgroup, where no kill or drain of the calls reaches it.
		refused := fmt.Errorf("%w: %s", ErrInstanceUnpinned, s.generationRecord.Path)
		if s.unpinned != nil {
			refused = fmt.Errorf("%w: %w", refused, s.unpinned)
		}
		s.mu.Unlock()
		return Child{}, refused
	}
	// The record says this generation has forked, written before the fork rather than after it,
	// so a crash in between cannot leave a child no record covers.
	if err := s.markStarted(); err != nil {
		s.mu.Unlock()
		return Child{}, err
	}
	s.mu.Unlock()
	if err := trustedPath(argv[0], s.trustReadOnlyUnmapped); err != nil {
		return Child{}, fmt.Errorf("%w: %w", ErrNoProgram, err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	if envSet {
		cmd.Env = env
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio[0], stdio[1], stdio[2]
	// The only attributes this reaper applies are its own: a process group of its own always,
	// and the one approved namespace set when the caller asked for that mode. A caller never
	// supplies attributes, so it cannot ask this reaper to fork with any of its choosing.
	if namespaced {
		cmd.SysProcAttr = toolwrap.NamespaceAttrs()
	} else {
		// A session of its own, not merely a process group. The helper identifies its call's
		// surviving group members by their session id, so a tool started with Setpgid alone
		// leaves a group that cannot be verified from the exited record.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	// The tool is cloned straight into a leaf of its own under the session's instance, never
	// moved into one afterwards: a process written to cgroup.procs after it exists has already
	// had a window in which it could fork outside the group, and a descendant made in that
	// window would survive a kill of the group. The reaper is in none of these leaves, so the
	// kill that ends a call can never end the witness that has to report it.
	leaf, err := s.callLeaf(id)
	if err != nil {
		return Child{}, err
	}
	if leaf != nil {
		cmd.SysProcAttr.UseCgroupFD = true
		cmd.SysProcAttr.CgroupFD = leaf.FD()
	}
	if s.beforeClone != nil {
		s.beforeClone(id)
	}
	// The checks above were made under a lock this launch has since let go of, to check the
	// path and make the leaf. An abort or a seal in that gap answers NoFork true and fixes the
	// calls a drain covers, so the clone must not follow it: the checks are taken again under
	// the lock that marks the clone, and the mark is on disk before the clone is made.
	//
	// From the mark on, this attempt can no longer prove that no clone happened. Start clones
	// and execs inside the child: when it fails, a process may have existed and been reaped
	// here, and only this mark — kept before the call, not after it — keeps a later reader,
	// a restarted reaper among them, from reading the failure as a call that never started.
	//
	// The mark names the leaf the clone is made into, so a failed exec's later reading of that
	// leaf can be tied to this clone and to no other cgroup.
	//
	// The same critical section marks the launch in flight, so no drain can read this attempt
	// between the durable mark and the clone and find nothing of it: until Start returns, the
	// clone may be made at any moment, and callsEnded answers that the calls have not ended. The
	// leaf is kept where KillCalls reaches it, as a second reference; this launch still owns it.
	//
	// A launch that finds the attempt already cloned by another launch of it answers ErrStarted
	// before the seal is looked at: the clone that did happen is the true answer, and the leaf
	// directory is that other launch's too, so it must not be retired here.
	var leafID uint64
	if leaf != nil {
		leafID = leaf.KernelID
	}
	s.mu.Lock()
	var refused error
	switch {
	case at.state == StateStarted || at.state == StateFailed || at.cloned:
		refused = ErrStarted
	case s.sealed:
		refused = fmt.Errorf("%w: this generation was sealed before the clone", ErrNotSealed)
	case at.state == StateAborted:
		refused = ErrAborted
	default:
		if err := s.keepAttempt(attemptLine{AttemptID: id, Op: opCloned, LeafID: leafID}); err != nil {
			refused = fmt.Errorf("%w: %w", ErrNotRecorded, err)
		} else {
			at.cloned, at.leafID = true, leafID
			at.inFlight, at.flightLeaf = true, leaf
		}
	}
	s.mu.Unlock()
	if refused != nil {
		if errors.Is(refused, ErrStarted) {
			// The leaf is the other launch's too: this handle goes, the directory stays.
			if leaf != nil {
				_ = leaf.Close()
			}
		} else {
			s.dropLeaf(at, leaf)
		}
		return Child{}, refused
	}
	if s.afterCloneMark != nil {
		s.afterCloneMark(id)
	}
	if err := cmd.Start(); err != nil {
		// The clone was made and its exec failed inside the child, which Start has already
		// reaped. Go's Start reports no pid for it, so the record keeps what is known: a clone
		// happened, it is gone, and why its exec failed. No pid is invented for it.
		//
		// What the record can also keep is a proof that nothing of the attempt runs, and the
		// call leaf is what gives it. The clone is made with CLONE_INTO_CGROUP into this leaf,
		// made and pinned for this attempt alone, and Go does not fall back to a plain clone when
		// that one fails: the child is in the leaf from its first instruction, or it was never
		// made. When Start fails, either no child was made — an argument Go could not convert, a
		// clone the kernel refused — or the child reported its own failure through Go's status
		// pipe before its exec took effect, and Start waited for it to exit. Either way nothing
		// ran in the child but Go's pre-exec code, which neither forks nor moves any process to
		// another cgroup. A process the child had made would have inherited the leaf, and the
		// leaf's populated counts every live process in it and beneath it. So populated 0, read
		// through the pinned descriptor now that Start has returned, says no process of this
		// attempt is alive anywhere. It is the reading the drain trusts for a call leaf whose
		// tool did run.
		//
		// A leaf that reads populated, or cannot be read, proves nothing, and a standalone
		// reaper's clone has no leaf to read: those attempts are kept as failed with no proof,
		// and their rights stay owed.
		leafEmpty := false
		if leaf != nil {
			empty, readErr := leaf.Empty()
			if readErr != nil {
				s.logf("reaper: read the call leaf of the failed exec of %s: %v", id, readErr)
			}
			leafEmpty = readErr == nil && empty
		}
		// Start has returned, so the launch is no longer in flight. Its leaf stays where the
		// drain reaches it, as flightLeaf, until dropLeaf retires it or makes it the attempt's.
		s.mu.Lock()
		at.inFlight = false
		at.state, at.execError = StateFailed, err.Error()
		line := attemptLine{AttemptID: id, Op: opFailed, ExecError: at.execError, LeafID: leafID, LeafEmpty: leafEmpty}
		if keepErr := s.keepAttempt(line); keepErr != nil {
			s.logf("reaper: keep the failed exec of %s: %v", id, keepErr)
		} else {
			at.leafEmpty = leafEmpty && leafID != 0 && leafID == at.leafID
		}
		s.mu.Unlock()
		s.dropLeaf(at, leaf)
		return Child{}, fmt.Errorf("reaper: start: %w", err)
	}
	child := consumeIdentity(cmd.Process.Pid, namespaced)
	// The reaper is the parent, so the reaper waits. What became of the child is kept durably
	// under its attempt, for an executor that asks later or after its own restart. The call's
	// leaf goes only once nothing is left in it: a call that returns while leaving a process
	// behind keeps its leaf, so KillCalls still ends it and callsEnded still reads it. Dropping
	// it on the child's exit alone would make the drain report ended while that process ran.
	//
	// The leaf passes from the launch in flight to the attempt in one critical section, so a
	// drain reads it in one place or the other, never in neither.
	s.mu.Lock()
	at.state, at.child, at.leaf = StateStarted, child, leaf
	at.inFlight, at.flightLeaf = false, nil
	if err := s.keepAttempt(attemptLine{AttemptID: id, Op: opStarted, Child: &child}); err != nil {
		// The clone mark is already on disk, so a restart still refuses to read this attempt as
		// one that never forked; what it loses is the child's identity, and the log says so.
		s.logf("reaper: keep the child of %s: %v", id, err)
	}
	s.bookkeeping.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.bookkeeping.Done()
		s.recordExit(id, cmd)
		s.leaves.Lock()
		defer s.leaves.Unlock()
		s.mu.Lock()
		at, held := s.attempts[id]
		var candidate *Instance
		if held {
			candidate = at.leaf
		}
		s.mu.Unlock()
		retired, err := retireCallLeaf(candidate)
		if err != nil {
			s.logf("reaper: %v", err)
		}
		if !retired {
			return
		}
		s.mu.Lock()
		if at, held := s.attempts[id]; held && at.leaf == candidate {
			at.leaf = nil
		}
		s.mu.Unlock()
	}()
	return child, nil
}

// NoFork answers whether this attempt's right proves no process of it can exist: the right was
// aborted, the abort is on disk, and no clone was ever made or begun under it. A claimed right
// proves nothing yet, since a launch may still use it; a started or failed attempt is never
// such a proof, whatever became of its child. An attempt this reaper never held is refused
// rather than answered, so a caller cannot read silence as a proof.
func (s *Supervisor) NoFork(id uuid.UUID) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, held := s.attempts[id]
	if !held {
		return false, ErrNoClaim
	}
	// The proof is that no clone was ever attempted under this right, not that the attempt
	// failed to reach StateStarted: a clone whose exec fails leaves a process that existed.
	// ImplA9 measured one against a build where this answered from the state alone — strace
	// showed the clone, the ENOENT, and this reaper's own wait4.
	return at.state == StateAborted && at.abortKept && !at.cloned, nil
}

// dropLeaf retires the leaf of a launch that left no child behind in it: a launch refused after
// its leaf was made, or a clone whose exec failed and which Start already reaped. A leaf that
// cannot be retired stays pinned under its attempt, so the drain still kills and reads it.
//
// A failed exec's leaf is also the attempt's flightLeaf until here. That second reference is
// cleared in the critical section that decides the leaf's owner, with the leaves write lock held
// throughout, so no reader takes it after the handle is closed, and a leaf is never in neither
// place while it may still hold a process.
func (s *Supervisor) dropLeaf(at *attempt, leaf *Instance) {
	if leaf == nil {
		return
	}
	s.leaves.Lock()
	defer s.leaves.Unlock()
	retired, err := retireCallLeaf(leaf)
	if err != nil {
		s.logf("reaper: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.flightLeaf == leaf {
		at.flightLeaf = nil
	}
	if retired {
		return
	}
	if at.leaf == nil {
		at.leaf = leaf
		return
	}
	_ = leaf.Close()
}

// Report answers the drain's observation of the instance. The first answer for a DrainID is kept
// and re-sent for every later ask, including after this reaper has restarted, so a retry can
// never produce a second, different observation of the same drain.
func (s *Supervisor) Report(i *Instance, c Challenge, generation int64, requestSeq int64) (Observation, error) {
	return s.report(c, generation, requestSeq, func() (Observation, error) { return i.Observe(c, generation, requestSeq) })
}

// reportAs keeps and replays a report whose emptiness the caller established, for the normal
// path, where the reaper cannot use the instance's own `populated` because it is inside it.
func (s *Supervisor) reportAs(i *Instance, c Challenge, generation, requestSeq int64, empty bool) (Observation, error) {
	return s.report(c, generation, requestSeq, func() (Observation, error) { return i.ObserveAs(c, generation, requestSeq, empty) })
}

// report is the durable half both share: the first answer for a DrainID is written and then
// replayed for every later ask, so a retry, or a crash and a retry, can never produce a second,
// different observation of the same drain.
// report answers a drain once and replays that answer for every later ask of the same drain id.
// The replay is exact: a later ask under the same drain id with any other tuple — another
// request, another generation, another instance — is refused rather than answered, because the
// kept observation is the answer to the challenge that produced it and to no other. The hosted
// probe run 52098162537 caught this answering a challenge for another request with a nil error,
// which is the worst shape a refusal can fail in: the caller reads a report it never earned.
func (s *Supervisor) report(c Challenge, generation, requestSeq int64, observe func() (Observation, error)) (Observation, error) {
	if c.DrainID == "" {
		return Observation{}, ErrNoChallenge
	}
	s.mu.Lock()
	kept, found := s.reports[c.DrainID]
	asked, seenBefore := s.asked[c.DrainID]
	s.mu.Unlock()
	switch {
	case found:
		// A terminal answer is frozen: the drain is settled and every later ask of it gets the
		// same bytes, including after this reaper restarts.
		if err := sameChallenge(kept.Challenge, c, generation, requestSeq); err != nil {
			return Observation{}, err
		}
		return kept, nil
	case seenBefore:
		// Pending: nothing is frozen yet, but the drain id is already bound to its challenge, so
		// a differing tuple under it is refused now rather than when it settles.
		if err := sameChallenge(asked, c, generation, requestSeq); err != nil {
			return Observation{}, err
		}
	}
	seen, err := observe()
	if err != nil {
		return Observation{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if kept, found := s.reports[c.DrainID]; found {
		if err := sameChallenge(kept.Challenge, c, generation, requestSeq); err != nil {
			return Observation{}, err
		}
		return kept, nil
	}
	if asked, seenBefore := s.asked[c.DrainID]; seenBefore {
		if err := sameChallenge(asked, c, generation, requestSeq); err != nil {
			return Observation{}, err
		}
	} else {
		if err := s.keepChallenge(c.DrainID, c); err != nil {
			return Observation{}, err
		}
		s.asked[c.DrainID] = c
	}
	if !seen.Empty {
		// A still-populated reading is not an answer to keep. Freezing it would make a caller
		// polling one drain id — which N4 requires it to keep stable — read the same crowded
		// cgroup forever, which is how the hosted run never saw its group empty. Only the
		// terminal reading settles a drain.
		return seen, nil
	}
	if err := s.keepReport(c.DrainID, seen); err != nil {
		return Observation{}, err
	}
	s.reports[c.DrainID] = seen
	return seen, nil
}

// Attempts is every attempt this reaper still owns, for an executor that reconnects after its
// own restart. Live says whether a started attempt's child is the process the reaper recorded.
// LeafEmpty is answered only for a failed attempt whose leaf reading the journal holds.
func (s *Supervisor) Attempts() []Attempt {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := make([]Attempt, 0, len(s.attempts))
	for id, at := range s.attempts {
		found = append(found, Attempt{
			AttemptID: id, State: at.state, Child: at.child,
			Live:   at.state == StateStarted && procreap.Alive(at.child.PID, at.child.Start),
			Cloned: at.cloned, ExecError: at.execError,
			LeafID: at.leafID, LeafEmpty: at.state == StateFailed && at.leafEmpty,
		})
	}
	return found
}

// Live reports whether any child of this generation is still running.
func (s *Supervisor) Live() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, at := range s.attempts {
		if at.state == StateStarted && procreap.Alive(at.child.PID, at.child.Start) {
			return true
		}
	}
	return false
}

// Client talks to one generation's captured socket.
//
// The socket is one stream with no request ids: an answer is matched to its request only by
// its place in the stream. So once an exchange fails part way — a write that failed, a read that
// failed, a deadline that passed — the stream can no longer be trusted: the reaper may still
// answer the request given up on, and that late answer would be read as the answer to the next
// request. The client then closes the connection, and no later call reads from that stream. The
// next call dials the same socket again, with the same checks as Dial, and goes on over the new
// stream: the reaper answers each connection on its own, so a late answer on the closed one is
// never read. A call whose dial fails is refused with ErrBroken, and so is every call after Close.
type Client struct {
	// Deadline bounds every ask. A reaper that cannot answer within it, because it was stopped
	// or is wedged, is refused with ErrNoAnswer rather than waited for: the executor turns that
	// into missing evidence, and nothing blocks on a reaper.
	Deadline time.Duration

	generation int64
	// socket is the path Dial reached, dialled again after a broken stream.
	socket string
	conn   *net.UnixConn
	lines  *bufio.Reader
	enc    *json.Encoder
	mu     sync.Mutex
	// broken is the failure that ended this client's stream, nil while the stream is sound. It
	// is guarded by mu.
	broken error
	// connMu guards conn and closed between a call that swaps in a new stream and Close. A call
	// holds mu and then connMu to swap; Close takes only connMu, so it still ends a call's read
	// at once.
	connMu sync.Mutex
	// closed is set by Close, after which the client never dials again.
	closed bool
}

// AskDeadline is how long a client waits for an answer before refusing.
const AskDeadline = 5 * time.Second

// ErrBroken is a call on a client whose connection failed before and could not be dialled again,
// or that was closed: a write or read failed, or a deadline passed, and the client closed the
// connection rather than read a late answer as the answer to another request. Nothing was sent
// for the call.
var ErrBroken = errors.New("reaper: the client's connection failed earlier and was closed, and the reaper could not be dialled again")

// ErrNoChild is a launch the reaper answered with no error and no child: no pid, or no start
// time to tell the child from a later process given the same pid. It is not a refusal that
// precedes the fork, so the attempt's right is reconciled from the reaper's record, never closed
// as never started on this answer.
var ErrNoChild = errors.New("reaper: the reaper answered the launch with no child")

// Dial reaches the reaper of generation on socket, and refuses a reaper of another generation.
// It also refuses a socket served by a process of another user: the reaper is its executor's own
// child and never changes its credentials, so a server running as anyone else is not it.
func Dial(socket string, generation int64) (*Client, error) {
	c := &Client{Deadline: AskDeadline, generation: generation, socket: socket}
	if err := c.connect(); err != nil {
		return nil, err
	}
	return c, nil
}

// connect dials the client's socket, checks the server's user, and greets the reaper of the
// client's generation over the new stream. Only then does the new stream replace the old one.
// The caller holds mu, or is Dial.
func (c *Client) connect() error {
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: c.socket, Net: "unix"})
	if err != nil {
		return fmt.Errorf("reaper: dial: %w", err)
	}
	if err := samePeer(conn); err != nil {
		_ = conn.Close()
		return err
	}
	lines, enc := bufio.NewReader(conn), json.NewEncoder(conn)
	if err := hello(conn, lines, enc, c.generation, c.Deadline); err != nil {
		_ = conn.Close()
		return err
	}
	c.connMu.Lock()
	defer c.connMu.Unlock()
	if c.closed {
		_ = conn.Close()
		return fmt.Errorf("reaper: dial: the client was closed: %w", net.ErrClosed)
	}
	c.conn, c.lines, c.enc, c.broken = conn, lines, enc, nil
	return nil
}

// hello asks a fresh stream's reaper to answer for generation, within deadline when it is set.
func hello(conn *net.UnixConn, lines *bufio.Reader, enc *json.Encoder, generation int64, deadline time.Duration) error {
	if deadline > 0 {
		if err := conn.SetDeadline(time.Now().Add(deadline)); err != nil {
			return fmt.Errorf("reaper: hello: %w", err)
		}
		defer func() { _ = conn.SetDeadline(time.Time{}) }()
	}
	if err := enc.Encode(request{Op: "hello", Generation: generation}); err != nil {
		return noAnswer("hello", err)
	}
	line, err := lines.ReadBytes('\n')
	if err != nil {
		return noAnswer("hello", err)
	}
	var res response
	if err := json.Unmarshal(line, &res); err != nil {
		return fmt.Errorf("reaper: decode hello: %w", err)
	}
	return named(res.Error)
}

// ErrPeer is a reaper socket whose server runs as another user than this process.
var ErrPeer = errors.New("reaper: the socket's server is not this process's user")

// samePeer reads the kernel's credentials for the socket's server, SO_PEERCRED, and requires its
// user to be this process's effective one.
func samePeer(conn *net.UnixConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return fmt.Errorf("reaper: dial: %w", err)
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return fmt.Errorf("reaper: dial: %w", err)
	}
	if credErr != nil {
		return fmt.Errorf("reaper: read the socket server's credentials: %w", credErr)
	}
	if want := uint32(os.Geteuid()); cred.Uid != want {
		return fmt.Errorf("%w: uid %d, not %d", ErrPeer, cred.Uid, want)
	}
	return nil
}

// Close closes the connection. Closing a client that is already closed, by a caller or by the
// failure that broke it, is not an error.
func (c *Client) Close() error {
	c.connMu.Lock()
	c.closed = true
	conn := c.conn
	c.connMu.Unlock()
	if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}

// usable makes a call on a broken client go over a new stream, dialled before anything is
// written, or refuses it. The caller holds c.mu.
func (c *Client) usable(op string) error {
	if c.broken == nil {
		return nil
	}
	c.connMu.Lock()
	closed := c.closed
	c.connMu.Unlock()
	if closed {
		return fmt.Errorf("%w: %s: the client was closed after: %v", ErrBroken, op, c.broken)
	}
	if err := c.connect(); err != nil {
		return fmt.Errorf("%w: %s: the earlier failure was: %v; dialling again: %v", ErrBroken, op, c.broken, err)
	}
	return nil
}

// breakOff ends the stream after a failed exchange: it closes the connection, so no late answer
// can be read from it, and keeps why, so the next call dials a new stream first. It answers err.
// The caller holds c.mu.
func (c *Client) breakOff(err error) error {
	c.broken = err
	_ = c.conn.Close()
	return err
}

func (c *Client) ask(req request) (response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.usable(req.Op); err != nil {
		return response{}, err
	}
	req.Generation = c.generation
	if c.Deadline > 0 {
		if err := c.conn.SetDeadline(time.Now().Add(c.Deadline)); err != nil {
			return response{}, c.breakOff(fmt.Errorf("reaper: %s: %w", req.Op, err))
		}
		defer func() { _ = c.conn.SetDeadline(time.Time{}) }()
	}
	if err := c.enc.Encode(req); err != nil {
		return response{}, c.breakOff(noAnswer(req.Op, err))
	}
	line, err := c.lines.ReadBytes('\n')
	if err != nil {
		return response{}, c.breakOff(noAnswer(req.Op, err))
	}
	var res response
	if err := json.Unmarshal(line, &res); err != nil {
		// A line that is not an answer says the stream is not the one this client thinks it is.
		return response{}, c.breakOff(fmt.Errorf("reaper: decode %s: %w", req.Op, err))
	}
	return res, named(res.Error)
}

// noAnswer names a reaper that did not answer in time as exactly that, so the caller refuses
// instead of waiting. A connection error is the same case: the reaper is not answering.
func noAnswer(op string, err error) error {
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return fmt.Errorf("%w: %s: %w", ErrNoAnswer, op, err)
	}
	return fmt.Errorf("reaper: %s: %w", op, err)
}

// named turns the reaper's answer back into this package's sentinels, so a caller can tell an
// aborted attempt from a claimed one across the socket. A bare sentinel is answered as itself. A
// refusal that carries what was wrong with it, such as a missing program's path, is matched by
// its sentinel and the ": " after it, and still answers errors.Is against that sentinel: matched
// by its whole text alone, a missing program over the socket read as an unknown failure, not as
// a refusal that precedes the fork.
func named(text string) error {
	if text == "" {
		return nil
	}
	for _, sentinel := range namedRefusals {
		if text == sentinel.Error() {
			return sentinel
		}
	}
	for _, sentinel := range namedRefusals {
		if after, found := strings.CutPrefix(text, sentinel.Error()); found && strings.HasPrefix(after, ": ") {
			return fmt.Errorf("%w%s", sentinel, after)
		}
	}
	return errors.New(text)
}

func (c *Client) Claim(id uuid.UUID) error {
	_, err := c.ask(request{Op: "claim", Attempt: id})
	return err
}

func (c *Client) Abort(id uuid.UUID) error {
	_, err := c.ask(request{Op: "abort", Attempt: id})
	return err
}

func (c *Client) Start(id uuid.UUID, argv []string, dir string) (Child, error) {
	return launched(c.ask(request{Op: "start", Attempt: id, Argv: argv, Dir: dir}))
}

// launched is a launch's answer as the caller gets it: the reaper's refusal, or the child it
// made. An answer with neither is ErrNoChild, never a zero Child with no error, which a caller
// would otherwise read as a launch that started a process it cannot name.
func launched(res response, err error) (Child, error) {
	if err != nil {
		return Child{}, err
	}
	if res.Child.PID <= 0 || res.Child.Start == 0 {
		return Child{}, fmt.Errorf("%w: pid %d, start time %d", ErrNoChild, res.Child.PID, res.Child.Start)
	}
	return res.Child, nil
}

func (c *Client) Live() (bool, error) {
	res, err := c.ask(request{Op: "live"})
	return res.Live, err
}

// Attempts is every attempt the reaper still owns, for an executor reconnecting after a restart.
func (c *Client) Attempts() ([]Attempt, error) {
	res, err := c.ask(request{Op: "attempts"})
	return res.Attempts, err
}

// Instance is the cgroup instance the reaper's generation is bound to. A reaper that recorded
// none answers ErrNoInstance: unknown, not none.
func (c *Client) Instance() (uint64, error) {
	res, err := c.ask(request{Op: "instance"})
	return res.Instance, err
}

// NoFork answers whether the attempt's right proves no process of it can exist.
func (c *Client) NoFork(id uuid.UUID) (bool, error) {
	res, err := c.ask(request{Op: "no-fork", Attempt: id})
	return res.NoFork, err
}

// sameChallenge says whether a later ask is the same drain the kept observation answered. A kept
// report survives this reaper's restart, so this is what stops a restart from laundering a
// changed tuple into an answer it was never given.
func sameChallenge(kept, asked Challenge, generation, requestSeq int64) error {
	switch {
	case kept != asked:
		return fmt.Errorf("%w: drain %s was answered for %+v, and this asks %+v",
			ErrChallengeBinding, asked.DrainID, kept, asked)
	case asked.Generation != generation:
		return fmt.Errorf("%w: the challenge names generation %d, this observer serves %d",
			ErrChallengeBinding, asked.Generation, generation)
	case asked.RequestSeq != requestSeq:
		return fmt.Errorf("%w: the challenge names request %d, the pending request is %d",
			ErrChallengeBinding, asked.RequestSeq, requestSeq)
	}
	return nil
}

// trustedPath says whether the program and every directory above it can be replaced by anyone
// but root or this process. A program under a directory a stranger may write could be swapped
// between the executability check and the exec, and this reaper would then fork something other
// than what it checked. Refusing is the point: a path nobody else can rewrite needs no window
// closed, and a path somebody else can rewrite is not one to fork a session's tool from.
//
// readOnlyUnmapped is TrustReadOnlyUnmapped's opt-in. Without it, which is every production
// executor, an owner this namespace does not map is a stranger like any other.
func trustedPath(program string, readOnlyUnmapped bool) error {
	// The components walked must be the ones the kernel will use. Walking the given path's
	// lexical ancestors while stat resolves symlinks checks a different chain: a symlink to a
	// world-writable directory is then trusted under one name and refused under another, and
	// the trusted name is the one an attacker would hand you. ReviewA45 measured exactly that.
	resolved, err := filepath.EvalSymlinks(program)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", program, err)
	}
	me, ns := uint32(os.Getuid()), thisUserNamespace()
	for path := resolved; ; path = filepath.Dir(path) {
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("read %s on the way to the program: %w", path, err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s gives no ownership", path)
		}
		c := component{path: path, uid: stat.Uid, mode: info.Mode()}
		if readOnlyUnmapped && !ns.rootMapped && stat.Uid == ns.overflowUID {
			var fs unix.Statfs_t
			if err := unix.Statfs(path, &fs); err != nil {
				return fmt.Errorf("read the mount of %s on the way to the program: %w", path, err)
			}
			c.readOnly = fs.Flags&unix.ST_RDONLY != 0
		}
		if err := trustedComponent(c, me, ns, readOnlyUnmapped); err != nil {
			return err
		}
		if path == "/" || filepath.Dir(path) == path {
			return nil
		}
	}
}

// component is one directory on the way to the program, or the program itself.
type component struct {
	path string
	uid  uint32
	mode os.FileMode
	// readOnly says the mount it is on is read-only in this namespace. It is read only where
	// the opt-in could accept the component.
	readOnly bool
}

// userNamespace is what trustedPath needs to know of the user namespace this process is in.
type userNamespace struct {
	// rootMapped says whether the parent namespace's root has an id here. Where it has none, the
	// kernel shows every file root owns as overflowUID.
	rootMapped  bool
	overflowUID uint32
}

// thisUserNamespace reads this process's user namespace once: a process's uid_map cannot change
// after it is written. A map it cannot read counts as mapping root, which only refuses more.
var thisUserNamespace = sync.OnceValue(func() userNamespace {
	ns := userNamespace{rootMapped: true, overflowUID: 65534}
	if data, err := os.ReadFile("/proc/sys/kernel/overflowuid"); err == nil {
		if id, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32); err == nil {
			ns.overflowUID = uint32(id)
		}
	}
	if data, err := os.ReadFile("/proc/self/uid_map"); err == nil {
		if mapped, err := mapsParentRoot(string(data)); err == nil {
			ns.rootMapped = mapped
		}
	}
	return ns
})

// mapsParentRoot says whether a uid_map gives the parent namespace's uid 0 an id in this one.
// Each line is "inside outside count", and the outside ids are the parent's.
func mapsParentRoot(uidMap string) (bool, error) {
	for _, line := range strings.Split(strings.TrimSpace(uidMap), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return false, fmt.Errorf("uid_map line %q is not three ids", line)
		}
		outside, err := strconv.ParseUint(fields[1], 10, 32)
		if err != nil {
			return false, fmt.Errorf("uid_map line %q: %w", line, err)
		}
		count, err := strconv.ParseUint(fields[2], 10, 32)
		if err != nil {
			return false, fmt.Errorf("uid_map line %q: %w", line, err)
		}
		if outside == 0 && count > 0 {
			return true, nil
		}
	}
	return false, nil
}

// trustedComponent is trustedPath's rule for one directory or the program itself.
func trustedComponent(c component, me uint32, ns userNamespace, readOnlyUnmapped bool) error {
	switch {
	case c.uid == 0 || c.uid == me:
	case readOnlyUnmapped && !ns.rootMapped && c.uid == ns.overflowUID:
		// In a user namespace that gives the parent's root no id, as Bazel's linux-sandbox does,
		// every file root owns shows this uid, and so does every file of any other owner the
		// namespace does not map, and of any user the namespace maps to this number. Which one
		// owns this component cannot be read from inside. It is accepted only on a read-only
		// mount that no group or other may write, so nothing in this namespace, whatever id it
		// holds, can replace the program. An owner outside the namespace still could; that is
		// the risk a sandboxed test accepts by opting in. The initial namespace maps root, so
		// a real uid of this number is refused there as any stranger is.
		if c.mode.Perm()&0o022 != 0 {
			return fmt.Errorf("%s is owned by an id this namespace does not map (shown as %d) and is writable by its group or others (%04o)",
				c.path, c.uid, c.mode.Perm())
		}
		if !c.readOnly {
			return fmt.Errorf("%s is owned by an id this namespace does not map (shown as %d) and is on a writable mount", c.path, c.uid)
		}
	default:
		return fmt.Errorf("%s is owned by uid %d, neither root nor this process", c.path, c.uid)
	}
	// World-writable without the sticky bit is the case that lets a stranger replace the
	// program. Group-writable is not, for an owner this process can name: the directory is owned
	// by root or by this process, so its group is one the owner chose, and a member of it could
	// replace the binary by any route anyway. Refusing that would refuse every ordinary install
	// and every test tree.
	if c.mode.Perm()&0o002 != 0 && c.mode&os.ModeSticky == 0 {
		return fmt.Errorf("%s is world-writable (%04o), so the program can be replaced", c.path, c.mode.Perm())
	}
	return nil
}
