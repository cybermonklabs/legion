package executor

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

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
	mu  sync.Mutex
	gen *generation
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
	incarnation, err := uuid.Parse(e.incarnation)
	if err != nil || incarnation == uuid.Nil {
		return sessionlog.ExecutorCredential{}, fmt.Errorf("executor: this process has no registry incarnation: %q", e.incarnation)
	}
	return sessionlog.ExecutorCredential{ExecutorID: e.cfg.ID, Incarnation: incarnation, Token: e.cfg.Token}, nil
}

// openGeneration makes sure this session has an open reaper generation on this incarnation, and
// returns it. It is the only path that opens one, and it opens it the only way the log allows:
// a reaper-kind launch naming the next consecutive generation, with the cgroup instance this
// generation's processes will be placed in.
//
// The cgroup instance is pinned and named to the log inside the same admission, before any fork
// can happen, so no process of this generation can exist that no record covers. A log that
// refuses the generation refuses it here, before a tool is started and before the reaper is told
// anything: on that refusal no process of the generation exists and none ever did.
func (e *Executor) openGeneration(ctx context.Context, s *sessionState, session uuid.UUID, epoch int64) (*generation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != nil {
		return s.gen, nil
	}
	reporter, err := e.credential()
	if err != nil {
		return nil, err
	}
	instance, cgroupID, scope, err := e.pinInstance(session)
	if err != nil {
		return nil, err
	}
	// Generation numbering is the log's rule, not ours: the first on an incarnation is 1 and each
	// later one is the next consecutive. We never guess a higher number to get past a refusal.
	const first = int64(1)
	launch := launchScope{
		session: session, incarnation: reporter.Incarnation, generation: first,
		kind: "reaper", instance: cgroupID,
	}
	request := sessionlog.LaunchRequest{
		AttemptID:  launch.attempt(),
		LaunchKind: "reaper",
		Generation: first,
		CgroupID:   cgroupID,
		LauncherID: launch.launcher(),
	}
	if _, err := e.cfg.Log.ReserveToolAttempt(ctx, session, reporter, epoch, request); err != nil {
		if instance != nil {
			_ = instance.Close()
		}
		if errors.Is(err, sessionlog.ErrStaleGeneration) {
			return nil, fmt.Errorf("%w: %w", ErrStaleGeneration, err)
		}
		return nil, err
	}
	// The reaper this generation will fork through is started by startReaper, which is built and
	// tested as a separate binary. It is deliberately not attached here yet: startToolwrap still
	// forks the helper in this process, so attaching a launcher would let a call fork under a
	// right that says the reaper took it. Until the handover is wired the launcher stays nil and
	// Run refuses with ErrNoReaperLaunch rather than forking under an inside ticket.
	s.gen = &generation{number: first, cgroupID: cgroupID, instance: instance, scope: scope}
	return s.gen, nil
}

// admitLaunch asks the log to admit one call's fork and then takes the fork right for it. It
// returns the ticket's launcher, so the caller can close the right against what became of it.
//
// Nothing forks before this returns: the reservation is checked against the stop, hold, ancestor
// and fence rules, and the right is consumed exactly once, recording the identity of the process
// that will do the forking so a later reconciliation can prove that exact process is gone.
func (e *Executor) admitLaunch(ctx context.Context, session uuid.UUID, epoch int64, call string, gen *generation) (uuid.UUID, uuid.UUID, error) {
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
		AttemptID:  attempt,
		LaunchKind: "call",
		CallID:     call,
		Generation: gen.number,
		CgroupID:   gen.cgroupID,
		LauncherID: launcher,
	}
	if _, err := e.cfg.Log.ReserveToolAttempt(ctx, session, reporter, epoch, request); err != nil {
		if errors.Is(err, sessionlog.ErrStaleGeneration) {
			return uuid.Nil, uuid.Nil, fmt.Errorf("%w: %w", ErrStaleGeneration, err)
		}
		return uuid.Nil, uuid.Nil, err
	}
	granted, err := e.cfg.Log.ConsumeLaunchTicket(ctx, session, reporter, attempt, launcher, e.forker())
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if !granted {
		// The reservation stands and the right is gone, so a fork for this attempt already
		// happened: this call was started. A stop or a seal refuses the reservation above
		// instead, and a replaced reporter cannot reach here with a current credential.
		return uuid.Nil, uuid.Nil, fmt.Errorf("%w: the fork right for %s was already taken", sessionlog.ErrStarted, call)
	}
	return attempt, launcher, nil
}
