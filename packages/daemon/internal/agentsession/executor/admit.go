//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// A launch's identity names the authorization it was admitted under, not just the call. Two
// physical launches of one call — a pre-start crash on one incarnation and a retry on the next —
// are independently authorized, so they must be distinct attempts: sharing an identity would let
// the second reuse the first's fork right. An exact retry of one launch, under the same
// incarnation, generation, kind and instance, is the same attempt and answers the first receipt.
var attemptNamespace = uuid.MustParse("6f1d2f0e-6a4a-4f7a-9d2e-2a1f9c7b5d10")

// launchScope is everything that authorized one physical launch. Every field is part of the
// identity: drop one and two separately authorized launches alias.
type launchScope struct {
	session     uuid.UUID
	incarnation uuid.UUID
	generation  int64
	kind        string
	instance    uint64
	call        string
}

func (s launchScope) key(prefix string) string {
	return strings.Join([]string{
		prefix, s.session.String(), s.incarnation.String(),
		strconv.FormatInt(s.generation, 10), s.kind,
		strconv.FormatUint(s.instance, 10), s.call,
	}, "\x00")
}

func (s launchScope) attempt() uuid.UUID {
	return uuid.NewSHA1(attemptNamespace, []byte(s.key("attempt")))
}

// launcher is the attempt's designated launcher, derived from the same scope so an exact retry
// names the same one. It is an identity, never a credential: the log authenticates the
// executor's registration and bearer, and this only says which launcher the right belongs to.
func (s launchScope) launcher() uuid.UUID {
	return uuid.NewSHA1(attemptNamespace, []byte(s.key("launcher")))
}

// ErrNoReaperLaunch is a call admitted under an inside ticket that this executor cannot hand to
// its reaper to fork. The executor refuses rather than forking the tool itself: a right admitted
// as inside the reaper's generation must be taken by the reaper, or the record would say a
// process came from somewhere it did not.
var ErrNoReaperLaunch = errors.New("executor: this executor cannot launch through its reaper, so it will not fork under an inside ticket")

// cgroupScope says whether this generation's cgroup instance belongs to the session alone.
type cgroupScope string

const (
	// scopeDelegated is a leaf of this executor's own delegated subtree, made for this session.
	// It holds this session's processes and nothing else, so it may be killed as a group.
	scopeDelegated cgroupScope = "delegated"
	// scopeShared is the cgroup this executor itself is in, used when no subtree is delegated.
	// It holds this executor, every other session it serves, and whatever else the machine put
	// there. Its identity is true, and it must never be killed or retired as a group.
	scopeShared cgroupScope = "shared"
)

// ErrSharedCgroup is a group action asked of a cgroup that is not this session's alone. It is
// refused in every environment: the group holds processes no session owns, including this
// executor itself.
var ErrSharedCgroup = errors.New("executor: this generation's cgroup is shared, so it can never be killed or retired as a group")

// generation is one session's open reaper generation on this incarnation. It exists only after
// the log has admitted a reaper-kind launch for it, which is the only launch that may open one.
type generation struct {
	number   int64
	cgroupID uint64
	instance *reaper.Instance
	scope    cgroupScope

	// launcher is the running reaper this generation's tools are forked by. While it is nil no
	// call may fork: the executor refuses rather than forking a tool itself under a right that
	// says the reaper took it.
	launcher *reaper.Client
	reaper   *exec.Cmd

	// forker is the reaper's own identity, as the log recorded it at the handoff. An inside
	// right of this generation is granted only to this tuple, so a call the executor forked
	// itself can never consume one.
	forker sessionlog.Forker

	// adopted marks a generation reached through another incarnation's reaper rather than
	// opened here, so its client is closed when the work that adopted it is done.
	adopted bool
}

// killGroup ends every process of this generation's cgroup. It refuses outright for a shared
// scope rather than killing a group this session does not own. The refusal is here, in the
// kernel path, as well as in what this executor asks the log to retire.
func (g *generation) killGroup() error {
	if g.scope != scopeDelegated || g.instance == nil {
		return fmt.Errorf("%w: scope %s", ErrSharedCgroup, g.scope)
	}
	return g.instance.Kill()
}

// groupRetirable says whether this executor may ask the log to retire this generation's cgroup
// as a group. A shared scope never may, so no group retirement can be recorded for it.
func (g *generation) groupRetirable() bool { return g.scope == scopeDelegated }

// sessionState is what this executor holds for one session.
type sessionState struct {
	mu      sync.Mutex
	gen     *generation
	uses    int
	closing chan struct{}
	owed    bool
	dead    bool
}

func (e *Executor) sessionState(session uuid.UUID) *sessionState {
	e.generationsMu.Lock()
	defer e.generationsMu.Unlock()
	if s, held := e.generations[session]; held {
		return s
	}
	s := &sessionState{}
	e.generations[session] = s
	return s
}

// credential is this executor's current registration, which the log authenticates on every
// admission. It is not valid before BindRegistration.
func (e *Executor) credential() (sessionlog.ExecutorCredential, error) {
	bound := e.incarnationID()
	incarnation, err := uuid.Parse(bound)
	if err != nil || incarnation == uuid.Nil {
		return sessionlog.ExecutorCredential{}, fmt.Errorf("executor: this process has no registry incarnation: %q", bound)
	}
	return sessionlog.ExecutorCredential{ExecutorID: e.cfg.ID, Incarnation: incarnation, Token: e.cfg.Token}, nil
}

// incarnationID is the registry incarnation BindRegistration installed, or "" before it. Work that
// New starts in the background reads it, so it is read under incarnationMu.
func (e *Executor) incarnationID() string {
	e.incarnationMu.Lock()
	defer e.incarnationMu.Unlock()
	return e.incarnation
}

// openGeneration makes sure this session has an open reaper generation on this incarnation, and
// returns it. It is the only path that opens one, and it opens it the only way the log allows:
// a reaper-kind launch naming the next consecutive generation, with the cgroup instance this
// generation's processes will be placed in.
//
// The cgroup instance is identified, and pinned when it is the session's own, and named to the
// log inside the same admission, before any fork can happen, so no process of this generation
// can exist that no record covers. A log that refuses the generation refuses it here, before a
// tool is started and before the reaper is told anything: on that refusal no process of the
// generation exists and none ever did.
func (e *Executor) openGeneration(ctx context.Context, s *sessionState, session uuid.UUID, epoch int64) (*generation, error) {
	diagL := time.Now()
	s, err := e.lockState(ctx, s, session, true)
	diagPhase("gen.lock", diagL)
	if err != nil {
		return nil, err
	}
	defer s.mu.Unlock()
	if s.owed {
		diagO := time.Now()
		if err := e.settleOwed(ctx, session, s); err != nil {
			return nil, err
		}
		diagPhase("gen.settleowed", diagO)
	}
	if s.gen != nil {
		e.takeUse(session, s)
		return s.gen, nil
	}
	defer func() {
		if s.gen == nil && s.uses == 0 {
			e.dropStateLocked(session, s)
		}
	}()
	reporter, err := e.credential()
	if err != nil {
		return nil, err
	}
	// Generation numbering is the log's rule, not ours: the first on an incarnation is 1 and each
	// later one is the next consecutive. We never guess a higher number to get past a refusal.
	diagT := time.Now()
	number, err := e.nextGeneration(ctx, session, reporter)
	diagPhase("gen.next", diagT)
	diagT = time.Now()
	if err != nil {
		return nil, err
	}
	instance, cgroupID, scope, err := e.pinInstance(session, reporter.Incarnation, number)
	if err != nil {
		return nil, err
	}
	diagPhase("gen.pin", diagT)
	diagT = time.Now()
	launch := launchScope{
		session: session, incarnation: reporter.Incarnation, generation: number,
		kind: "reaper", instance: cgroupID,
	}
	request := sessionlog.LaunchRequest{
		AttemptID:  launch.attempt(),
		LaunchKind: "reaper",
		Generation: number,
		CgroupID:   cgroupID,
		LauncherID: launch.launcher(),
	}
	if _, err := e.cfg.Log.ReserveToolAttempt(ctx, session, reporter, epoch, request); err != nil {
		if instance != nil {
			_ = instance.Close()
		}
		if errors.Is(err, sessionlog.ErrStaleGeneration) {
			return nil, fmt.Errorf("%w: %w", command.ErrStaleGeneration, err)
		}
		return nil, err
	}
	diagPhase("gen.reserve", diagT)
	diagT = time.Now()
	// The executor is the process that will clone the reaper, so it consumes the reaper's own
	// right with its own identity. That right is outside: the reaper does not exist yet.
	granted, err := e.cfg.Log.ConsumeLaunchTicket(ctx, session, reporter, request.AttemptID, request.LauncherID, e.forker())
	if err != nil || !granted {
		if instance != nil {
			_ = instance.Close()
		}
		if err != nil {
			return nil, err
		}
		return nil, errors.New("executor: the log did not grant the right to start this session's reaper")
	}
	diagPhase("gen.consume", diagT)
	diagT = time.Now()
	// The reaper is given the cgroup to pin only when it is the session's own. A shared scope is
	// the cgroup this executor itself sits in: the reaper must not make call leaves under it,
	// and must never treat it as a group to end. Such an executor launches without leaves, which
	// is exactly the weaker evidence it registered as fence_only.
	cmd, launcher, err := e.startReaper(session, reporter.Incarnation, number, cgroupID, delegatedPath(instance, scope))
	if err != nil {
		if abortErr := e.cfg.Log.AbortLaunchTicket(ctx, session, reporter, request.AttemptID, request.LauncherID, "the reaper did not start"); abortErr != nil {
			e.cfg.Logf("executor: abort the unstarted reaper's right: %v", abortErr)
		}
		if instance != nil {
			_ = instance.Close()
		}
		return nil, err
	}
	diagPhase("gen.startreaper", diagT)
	diagT = time.Now()
	identity, err := launcher.Identity()
	if err == nil {
		err = e.cfg.Log.HandoffLaunchTicket(ctx, session, reporter, request.AttemptID, request.LauncherID,
			ReaperName, forkerOf(identity))
	}
	if err != nil {
		_ = launcher.Close()
		if cmd != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		if instance != nil {
			_ = instance.Close()
		}
		return nil, fmt.Errorf("executor: hand this generation's fork right to its reaper: %w", err)
	}
	diagPhase("gen.identity+handoff", diagT)
	s.gen = &generation{
		number: number, cgroupID: cgroupID, instance: instance, scope: scope,
		launcher: launcher, reaper: cmd, forker: forkerOf(identity),
	}
	e.takeUse(session, s)
	return s.gen, nil
}

// forkerOf is the reaper's identity as the log records a forker: the same five fields, taken
// from the reaper itself rather than assembled from anything this process knows.
func forkerOf(child reaper.Child) sessionlog.Forker {
	return sessionlog.Forker{
		PID: child.PID, StartTicks: int64(child.Start), BootID: child.BootID,
		PIDNamespace: child.PIDNS, CgroupNamespace: child.CgroupNS,
	}
}

// admitLaunch asks the log to admit one call's fork and then takes the fork right for it. It
// returns the ticket's launcher, so the caller can close the right against what became of it.
//
// Nothing forks before this returns: the reservation is checked against the stop, hold, ancestor
// and fence rules and against the session's workspace directory, which must be dir, and the
// right is consumed exactly once, recording the identity of the process that will do the forking
// so a later reconciliation can prove that exact process is gone.
//
// The reaper claims the attempt before the log's right is consumed, and keeps the claim on disk.
// A consumed right then always has a claim behind it, so whatever happens to this process after
// the consume, the reaper can prove what became of the right: a clone it recorded, or an abort
// that proves none was made.
func (e *Executor) admitLaunch(ctx context.Context, session uuid.UUID, epoch int64, call, dir string, gen *generation) (uuid.UUID, uuid.UUID, error) {
	reporter, err := e.credential()
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	scope := launchScope{
		session: session, incarnation: reporter.Incarnation, generation: gen.number,
		kind: "call", instance: gen.cgroupID, call: call,
	}
	attempt, launcher := scope.attempt(), scope.launcher()
	request := sessionlog.LaunchRequest{
		AttemptID:    attempt,
		LaunchKind:   "call",
		CallID:       call,
		Generation:   gen.number,
		CgroupID:     gen.cgroupID,
		LauncherID:   launcher,
		WorkspaceDir: dir,
	}
	diagT := time.Now()
	if _, err := e.cfg.Log.ReserveToolAttempt(ctx, session, reporter, epoch, request); err != nil {
		if errors.Is(err, sessionlog.ErrStaleGeneration) {
			return uuid.Nil, uuid.Nil, fmt.Errorf("%w: %w", command.ErrStaleGeneration, err)
		}
		return uuid.Nil, uuid.Nil, err
	}
	diagPhase("admit.reserve", diagT)
	diagT = time.Now()
	// A claim already held is this attempt's own, taken by an earlier Run of it.
	if err := gen.launcher.Claim(attempt); err != nil && !errors.Is(err, reaper.ErrClaimed) {
		// The right stands reserved and unconsumed, so the caller names the attempt in whatever
		// it writes for the call, and nothing of it was cloned.
		return attempt, launcher, fmt.Errorf("executor: the reaper did not claim the fork right for %s: %w", call, err)
	}
	diagPhase("admit.claim", diagT)
	diagT = time.Now()
	// The reaper is the process that will fork this tool, so the right is consumed with the
	// reaper's identity. Passing this executor's own would be refused, and rightly: it is not
	// the process the record would then be describing.
	granted, err := e.cfg.Log.ConsumeLaunchTicket(ctx, session, reporter, attempt, launcher, gen.forker)
	diagPhase("admit.consume", diagT)
	if err != nil {
		// The consume may have committed with its answer lost, so the right is closed here
		// against the claim, which nothing launched: the reaper aborts it and proves no clone.
		e.closeLaunch(ctx, ticketClose{session: session, gen: gen, attempt: attempt, launcher: launcher,
			what: "call " + call, refused: fmt.Errorf("the consume of its right failed: %w", err)})
		// The attempt stands reserved, so the caller names it in whatever it writes for the call.
		return attempt, launcher, err
	}
	if !granted {
		// The reservation stands and the right is gone, so a fork for this attempt already
		// happened: this call was started. A stop or a seal refuses the reservation above
		// instead, and a replaced reporter cannot reach here with a current credential.
		return attempt, launcher, fmt.Errorf("%w: the fork right for %s was already taken", sessionlog.ErrStarted, call)
	}
	return attempt, launcher, nil
}
