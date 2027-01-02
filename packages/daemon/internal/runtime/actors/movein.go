package actors

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// MoveIn moves a project onto actors from the Agent Sandbox runtime: the daemon's
// sandboxmove.Mover, over the old cluster that `runtime.actors.move_from` names. A runtime with a
// MoveIn takes over each claim whose process the Agent Sandbox runtime recorded: it reports that
// process displaced, stops nothing of it, and before the claim's first start in an actor moves the
// old Sandbox of its issue, or of the controller, so that the actor starts with its work.
type MoveIn interface {
	// Issue moves the issue's old Sandbox, when one stands: it stops its execution, saves its work
	// by a push or a rescue, waits for its saved reports, and deletes it. It answers nil when the
	// issue has no old Sandbox or its move is done, and an error that holds the issue's start
	// otherwise, with the old Sandbox and its disk kept.
	Issue(ctx context.Context, issue string) error
	// Controller moves the controller's old Sandbox, when one stands: it stops its execution, copies
	// its /legion into the controller actor through seed, confirms the copy and the controller's
	// conversation in the session store, and deletes it. nil and an error as Issue.
	Controller(ctx context.Context, seed Seeder) error
}

// Seeder writes a tar stream into an actor's volume and answers the stream's sha256 and the
// regular files written: launcherconn.Link.Seed.
type Seeder interface {
	Seed(ctx context.Context, archive io.Reader) (sha string, files int, err error)
}

var _ Seeder = (*launcherconn.Link)(nil)

// moveBound bounds one move of an old Sandbox before the start it holds fails and is tried again:
// the stop, the copy of its disk and the push or rescue of its work.
const moveBound = 30 * time.Minute

// foreign says whether loc is a process that the Agent Sandbox runtime recorded and this runtime
// takes over: only while a MoveIn is set.
func (r *Runtime) foreign(loc runtime.Locator) bool {
	return r.moveIn != nil && loc.Runtime == runtime.RuntimeSandbox && loc.Validate() == nil
}

func (r *Runtime) displacedObservation(loc runtime.Locator) runtime.Observation {
	return runtime.Observation{
		Locator: loc, Kind: runtime.Gone, At: r.now(), Displaced: true,
		Detail: fmt.Sprintf("its %s is a process of the Agent Sandbox runtime, which this project leaves (runtime.actors.move_from): the actor runtime takes the claim over, moves its old Sandbox and starts it in an actor", loc.Label()),
	}
}

// displace keeps the foreign locators among known, each reported displaced once by Observe.
func (r *Runtime) displace(known []runtime.Known) {
	if r.moveIn == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range known {
		if k.Locator != nil && r.foreign(*k.Locator) {
			r.displaced[k.Claim] = *k.Locator
		}
	}
}

// takeDisplaced answers the foreign locators not yet reported, in the order of their claims, and
// forgets them.
func (r *Runtime) takeDisplaced() []runtime.Locator {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]runtime.Locator, 0, len(r.displaced))
	for _, loc := range r.displaced {
		out = append(out, loc)
	}
	clear(r.displaced)
	slices.SortFunc(out, func(a, b runtime.Locator) int {
		switch {
		case a.Claim < b.Claim:
			return -1
		case a.Claim > b.Claim:
			return 1
		}
		return 0
	})
	return out
}

// forgetDisplaced forgets loc when it is the foreign locator kept for its claim.
func (r *Runtime) forgetDisplaced(loc runtime.Locator) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if held, ok := r.displaced[loc.Claim]; ok && held.Incarnation == loc.Incarnation {
		delete(r.displaced, loc.Claim)
	}
}

// moveIssue moves the issue's old Sandbox before its actor is made or started.
func (r *Runtime) moveIssue(ctx context.Context, issue string) error {
	if r.moveIn == nil {
		return nil
	}
	moving, cancel := context.WithTimeout(ctx, moveBound)
	defer cancel()
	return r.moveIn.Issue(moving, issue)
}

// moveController copies the controller's old Sandbox into its running actor before the adoption,
// so that no role of the actor runs while its /legion is written, and the adoption's files replace
// the old ones.
func (r *Runtime) moveController(ctx context.Context, kind OwnerKind, link *launcherconn.Link) error {
	if r.moveIn == nil || kind != OwnerController {
		return nil
	}
	moving, cancel := context.WithTimeout(ctx, moveBound)
	defer cancel()
	return r.moveIn.Controller(moving, link)
}
