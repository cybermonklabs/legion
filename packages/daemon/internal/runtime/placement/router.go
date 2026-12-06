// Package placement routes project work between two namespace-specific Sandbox runtimes.
package placement

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

type issueLock struct {
	// Selection is separate from the operation turn: sandbox callbacks read the same issue
	// through the router while its launch holds the turn. Reads never wait on that launch.
	selection sync.Mutex
	turn      chan struct{}
}

type issuePlacements struct {
	runtimes [2]*sandbox.Runtime
	n        int
}

type Runtime struct {
	public, private *sandbox.Runtime
	gate            *privacy.Gate
	mu              sync.Mutex
	issues          map[string]*issueLock
}

func New(public, private *sandbox.Runtime, gate *privacy.Gate) (*Runtime, error) {
	if public == nil || private == nil || public.Namespace() == private.Namespace() {
		return nil, errors.New("placement: two runtimes in distinct namespaces are required")
	}
	return &Runtime{public: public, private: private, gate: gate, issues: map[string]*issueLock{}}, nil
}

func (r *Runtime) PlacesPrivate() bool { return true }
func (r *Runtime) lock(issue string) *issueLock {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.issues[issue]
	if l == nil {
		l = &issueLock{turn: make(chan struct{}, 1)}
		r.issues[issue] = l
	}
	return l
}

type heldTurn struct {
	owner    *Runtime
	issue    string
	previous *heldTurn
}
type turnKey struct{}

func (r *Runtime) take(ctx context.Context, issue string) (context.Context, func(), error) {
	prior, _ := ctx.Value(turnKey{}).(*heldTurn)
	for h := prior; h != nil; h = h.previous {
		if h.owner == r && h.issue == issue {
			return ctx, func() {}, nil
		}
	}
	l := r.lock(issue)
	select {
	case <-ctx.Done():
		return ctx, func() {}, ctx.Err()
	case l.turn <- struct{}{}:
		return context.WithValue(ctx, turnKey{}, &heldTurn{r, issue, prior}), func() { <-l.turn }, nil
	}
}

// find asks both placements under the same issue selection lock. A released kept volume counts
// too, so a new placement can never silently abandon an old placement's workspace.
func (r *Runtime) find(issue string) (issuePlacements, error) {
	l := r.lock(issue)
	l.selection.Lock()
	defer l.selection.Unlock()
	var found issuePlacements
	for _, candidate := range [2]*sandbox.Runtime{r.public, r.private} {
		present, err := candidate.HasIssue(issue)
		if err != nil {
			return issuePlacements{}, err
		}
		if present {
			found.runtimes[found.n] = candidate
			found.n++
		}
	}
	return found, nil
}

func (r *Runtime) target(ctx context.Context) (*sandbox.Runtime, error) {
	if r.gate == nil {
		return r.public, nil
	}
	if reason := r.gate.PlacementHold(ctx); reason != "" {
		return nil, fmt.Errorf("placement: work held: %s", reason)
	}
	if r.gate.Last().Privacy.State == dispatch.PrivacyPublic {
		return r.public, nil
	}
	return r.private, nil
}

func (r *Runtime) located(loc runtime.Locator) (*sandbox.Runtime, error) {
	if err := loc.Validate(); err != nil {
		return nil, err
	}
	if loc.Sandbox != nil {
		for _, rt := range []*sandbox.Runtime{r.public, r.private} {
			if loc.Sandbox.Namespace == rt.Namespace() {
				return rt, nil
			}
		}
	}
	return nil, errors.New("placement: locator names neither namespace")
}

func issueOf(token claim.Token) string {
	if issue, _, ok := token.Cut(); ok {
		_, rest, _ := strings.Cut(issue, "-")
		_, rest, _ = strings.Cut(rest, "-")
		return strings.ToUpper(rest)
	}
	return string(token)
}

// launch is Spawn's and Resume's one path. After the placement it chooses, an issue's claim asks the
// gate's start rule (privacy.Gate.AdmitsClaim) immediately before it creates or resumes a pod:
// while the project is closing or private, no pod starts for an issue whose repository the project
// has not admitted. The controller's claim names no issue, so it passes.
func (r *Runtime) launch(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec, resume bool) (runtime.Locator, error) {
	ctx, release, err := r.take(ctx, issueOf(spec.Claim))
	if err != nil {
		return runtime.Locator{}, err
	}
	defer release()
	var found issuePlacements
	if !spec.Claim.IsController() {
		found, err = r.find(spec.Issue)
		if err != nil {
			return runtime.Locator{}, err
		}
	}
	target, err := r.target(ctx)
	if err != nil {
		return runtime.Locator{}, err
	}
	for _, existing := range found.runtimes[:found.n] {
		if existing != target {
			pod, _ := existing.IssuePod(spec.Issue)
			if pod == "" {
				return runtime.Locator{}, fmt.Errorf("%w: the issue's retained Sandbox must drain before changing placement", runtime.ErrAwaitingPodRound)
			}
			return runtime.Locator{}, &runtime.AwaitingPodRound{Pod: runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim, Incarnation: fmt.Sprintf("%s/%d", pod, spec.Generation),
				Sandbox: &runtime.SandboxLocator{Namespace: existing.Namespace(), Name: sandbox.SandboxName(spec.Claim), PodUID: pod, Container: runtime.IssuePodContainer, Generation: spec.Generation}},
				Reason: "the issue's Sandbox must drain in its old placement before new work starts"}
		}
	}
	if r.gate != nil && !spec.Claim.IsController() && spec.Issue != "" {
		if reason := r.gate.AdmitsClaim(ctx, spec.Issue, string(spec.Claim)); reason != "" {
			return runtime.Locator{}, fmt.Errorf("placement: work held: %s", reason)
		}
	}
	if !resume {
		return target.Spawn(ctx, spec)
	}
	// The previous locator is only a hint; it cannot be handed to a namespace runtime that did
	// not mint it. The session itself is retained and still names exactly the same agent.
	if prev != nil && (prev.Sandbox == nil || prev.Sandbox.Namespace != target.Namespace()) {
		prev = nil
	}
	return target.Resume(ctx, prev, spec)
}
func (r *Runtime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return r.launch(ctx, nil, spec, false)
}
func (r *Runtime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return r.launch(ctx, prev, spec, true)
}
func (r *Runtime) Suspend(ctx context.Context, loc runtime.Locator) error {
	rt, err := r.located(loc)
	if err != nil {
		return err
	}
	return rt.Suspend(ctx, loc)
}
func (r *Runtime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	rt, err := r.located(loc)
	if err != nil {
		return runtime.Observation{}, err
	}
	return rt.Probe(ctx, loc)
}
func (r *Runtime) AdoptWorkingCopy(ctx context.Context, loc runtime.Locator, id runtime.GitIdentity, branch string) error {
	rt, err := r.located(loc)
	if err != nil {
		return err
	}
	return rt.AdoptWorkingCopy(ctx, loc, id, branch)
}
func (r *Runtime) StartAtBranch(ctx context.Context, loc runtime.Locator, at runtime.StartAt) (runtime.StartedAt, error) {
	rt, err := r.located(loc)
	if err != nil {
		return runtime.StartedAt{}, err
	}
	return rt.StartAtBranch(ctx, loc, at)
}
func (r *Runtime) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	if k.Locator == nil {
		return nil, nil
	}
	rt, err := r.located(*k.Locator)
	if err != nil {
		return nil, err
	}
	return rt.PodDrift(ctx, k)
}
func (r *Runtime) PodRepository(ctx context.Context, k runtime.Known) (string, error) {
	if k.Locator == nil {
		return "", nil
	}
	rt, err := r.located(*k.Locator)
	if err != nil {
		return "", err
	}
	return rt.PodRepository(ctx, k)
}
func (r *Runtime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if err := k.Validate(); err != nil {
		return err
	}
	if k.Locator == nil {
		return nil
	}
	ctx, release, err := r.take(ctx, issueOf(k.Claim))
	if err != nil {
		return err
	}
	defer release()
	rt, err := r.located(*k.Locator)
	if err != nil {
		return err
	}
	return rt.ReplacePod(ctx, k, due)
}
func (r *Runtime) Release(ctx context.Context, k runtime.Known) error {
	if err := k.Validate(); err != nil {
		return err
	}
	ctx, release, err := r.take(ctx, issueOf(k.Claim))
	if err != nil {
		return err
	}
	defer release()
	if k.Locator != nil {
		rt, err := r.located(*k.Locator)
		if err != nil {
			return err
		}
		return rt.Release(ctx, k)
	}
	return errors.Join(r.public.Release(ctx, k), r.private.Release(ctx, k))
}
func (r *Runtime) ProvisionsWorkspaces() bool { return true }
func (r *Runtime) ProvisionBound() time.Duration {
	return max(r.public.ProvisionBound(), r.private.ProvisionBound())
}
func (r *Runtime) LaunchBound() time.Duration {
	return max(r.public.LaunchBound(), r.private.LaunchBound())
}
func (r *Runtime) CleanupTree(ctx context.Context, tree string) error {
	ctx, release, err := r.take(ctx, "tree:"+tree)
	if err != nil {
		return err
	}
	defer release()
	return errors.Join(r.public.CleanupTree(ctx, tree), r.private.CleanupTree(ctx, tree))
}

func (r *Runtime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	watching, cancel := context.WithCancel(ctx)
	a, err := r.public.Observe(watching)
	if err != nil {
		cancel()
		return nil, err
	}
	b, err := r.private.Observe(watching)
	if err != nil {
		cancel()
		return nil, err
	}
	out := make(chan runtime.Observation)
	var joined sync.WaitGroup
	for _, in := range []<-chan runtime.Observation{a, b} {
		joined.Add(1)
		go func() {
			defer joined.Done()
			for {
				select {
				case <-watching.Done():
					return
				case observation, ok := <-in:
					if !ok {
						return
					}
					select {
					case out <- observation:
					case <-watching.Done():
						return
					}
				}
			}
		}()
	}
	go func() { joined.Wait(); cancel(); close(out) }()
	return out, nil
}

func (r *Runtime) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	var public, private []runtime.Known
	for _, k := range known {
		if err := k.Validate(); err != nil {
			return err
		}
		if k.Locator != nil {
			rt, err := r.located(*k.Locator)
			if err != nil {
				return err
			}
			if rt == r.public {
				public = append(public, k)
			} else {
				private = append(private, k)
			}
			continue
		}
		// A locatorless controller claim still owns its existing Sandbox. Do not assign it
		// from privacy alone: a retained old controller must survive until the explicit drain.
		if k.Claim.IsController() {
			for _, rt := range []*sandbox.Runtime{r.public, r.private} {
				present, err := rt.HasSandbox(sandbox.SandboxName(k.Claim))
				if err != nil {
					return err
				}
				if present {
					if rt == r.public {
						public = append(public, k)
					} else {
						private = append(private, k)
					}
				}
			}
			continue
		}
		found, err := r.find(issueOf(k.Claim))
		if err != nil {
			return err
		}
		for _, rt := range found.runtimes[:found.n] {
			if rt == r.public {
				public = append(public, k)
			} else {
				private = append(private, k)
			}
		}
	}
	return errors.Join(r.public.ReconcileOrphans(ctx, public, grace), r.private.ReconcileOrphans(ctx, private, grace))
}

func (r *Runtime) LauncherResolver() stream.LauncherResolver {
	public, private := r.public.LauncherResolver(), r.private.LauncherResolver()
	return func(hello shimwire.LauncherHello) (stream.LauncherHandler, shimwire.LauncherHelloAck, string) {
		// Both resolvers authenticate the current pod UID before reading any Secret. The
		// same Sandbox name in the other namespace can never bind this launcher's credential.
		if handler, ack, _ := public(hello); handler != nil {
			return handler, ack, ""
		}
		return private(hello)
	}
}
func (r *Runtime) ProbeImage(ctx context.Context, p sandbox.ImageProbe) (bootprobe.ImageReport, error) {
	rt, err := r.target(ctx)
	if err != nil {
		return bootprobe.ImageReport{}, err
	}
	return rt.ProbeImage(ctx, p)
}
func (r *Runtime) RepositoryCaches() []sandbox.CacheStatus {
	return slices.Concat(r.public.RepositoryCaches(), r.private.RepositoryCaches())
}
func (r *Runtime) DispatchTokens() sandbox.DispatchTokens {
	a, b := r.public.DispatchTokens(), r.private.DispatchTokens()
	a.LiveLaunches += b.LiveLaunches
	a.TransitionLaunches += b.TransitionLaunches
	if b.LastTransitionLaunch.After(a.LastTransitionLaunch) {
		a.LastTransitionLaunch = b.LastTransitionLaunch
	}
	return a
}
func (r *Runtime) PodAt(addr netip.Addr) (string, bool) {
	if pod, ok := r.public.PodAt(addr); ok {
		return pod, true
	}
	return r.private.PodAt(addr)
}
func (r *Runtime) LaunchSession(loc runtime.Locator) (string, bool) {
	rt, err := r.located(loc)
	if err != nil {
		return "", false
	}
	return rt.LaunchSession(loc)
}
func (r *Runtime) DrainPlacement(ctx context.Context) error {
	return errors.Join(r.public.DrainPlacement(ctx), r.private.DrainPlacement(ctx))
}
func (r *Runtime) PlacementEmpty(ctx context.Context, private bool, confirm func(context.Context) error) (bool, error) {
	if private {
		return r.private.PlacementEmpty(ctx, true, confirm)
	}
	return r.public.PlacementEmpty(ctx, false, confirm)
}

var (
	_ runtime.Runtime                = (*Runtime)(nil)
	_ runtime.ActReader              = (*Runtime)(nil)
	_ runtime.IssuePodReader         = (*Runtime)(nil)
	_ runtime.IssuePodRoles          = (*Runtime)(nil)
	_ runtime.PlanSlotsDrift         = (*Runtime)(nil)
	_ runtime.IssuePodTaskBranches   = (*Runtime)(nil)
	_ runtime.IssuePodDriftReader    = (*Runtime)(nil)
	_ runtime.PlacementDriftReader   = (*Runtime)(nil)
	_ runtime.IssuePodReplacer       = (*Runtime)(nil)
	_ runtime.LaunchSessionNamer     = (*Runtime)(nil)
	_ runtime.IssueSuspender         = (*Runtime)(nil)
	_ runtime.IssueReleaser          = (*Runtime)(nil)
	_ runtime.IssueVolumeReader      = (*Runtime)(nil)
	_ runtime.WorkspaceWorkReader    = (*Runtime)(nil)
	_ runtime.PodWorkspaceReader     = (*Runtime)(nil)
	_ sandbox.RepositoryCacheReader  = (*Runtime)(nil)
	_ sandbox.DispatchTokenReader    = (*Runtime)(nil)
	_ sandbox.CallerPodReader        = (*Runtime)(nil)
	_ sandbox.IssueContractReader    = (*Runtime)(nil)
	_ sandbox.ImageProber            = (*Runtime)(nil)
	_ sandbox.LauncherResolverSource = (*Runtime)(nil)
	_ sandbox.PlacementLifecycle     = (*Runtime)(nil)
)
