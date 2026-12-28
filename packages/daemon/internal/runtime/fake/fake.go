package fake

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.Runtime                 = (*Runtime)(nil)
	_ runtime.IssuePodReader          = (*Runtime)(nil)
	_ runtime.IssuePodReplacer        = (*Runtime)(nil)
	_ runtime.IssuePodEvicter         = (*Runtime)(nil)
	_ runtime.CheckedIssuePodReplacer = (*Runtime)(nil)
	_ runtime.LaunchSessionNamer      = (*Runtime)(nil)
	_ runtime.WorkspaceWorkReader     = (*Runtime)(nil)
	_ runtime.PodWorkspaceReader      = (*Runtime)(nil)
	_ runtime.IssueVolumeReader       = (*Runtime)(nil)
	_ runtime.ActReader               = (*Runtime)(nil)
	_ runtime.GatewayClassWriter      = (*Runtime)(nil)
)

type Call struct {
	Method       string
	Spec         runtime.SpawnSpec
	Locator      runtime.Locator
	Previous     *runtime.Locator
	Released     runtime.Known
	Pod          runtime.Known
	Known        []runtime.Known
	Grace        time.Duration
	Tree         string
	Issue        string
	PodUID       string
	Token        claim.Token
	MergedHeads  []string
	GatewayClass runtime.GatewayClassTarget
	BootID       int64
}

type SpawnResult struct {
	Locator runtime.Locator
	Err     error
}

type ProbeResult struct {
	Kind        runtime.ObservationKind
	Detail      string
	OutOfMemory bool
	Err         error
}

type Runtime struct {
	InPod                 bool
	ProvisionGrace        time.Duration
	TryBound              time.Duration
	Now                   func() time.Time
	OnResume              func(ctx context.Context) error
	OnSpawn               func(ctx context.Context) error
	RefuseLookupByID      bool
	RefuseRunningPrevious bool
	RoundPodEnds          runtime.RoundPodEnds

	mu                    sync.Mutex
	pending               *sync.Cond
	calls                 []Call
	spawns                []SpawnResult
	resumes               []SpawnResult
	probes                []ProbeResult
	failures              map[string]error
	drift                 map[claim.Token]runtime.DriftReasons
	issueDrift            map[string]runtime.DriftReasons
	repository            map[claim.Token]string
	gone                  map[claim.Token]bool
	issuePods             map[string]string
	keptVolumes           map[string]time.Time
	sessions              map[claim.Token]string
	work                  map[string]runtime.WorkspaceWork
	holdReplace           func()
	replaceNoPod          bool
	replaceAlreadyMarked  bool
	holdIssue             func()
	holdChecked           func()
	stopped               map[stoppedProcess]bool
	holdStop              func(runtime.Locator)
	suspendedOver         map[string]bool
	onRead                func()
	took                  map[string]bool
	roundTook             map[string]bool
	decided               map[string]bool
	goneAtMark            map[string]bool
	markedOp              map[string]string
	markedByALaunch       map[string]bool
	replaced              map[string]string
	built                 int
	sandboxGone           map[string]bool
	turn                  sync.Mutex
	holdResume            func()
	holdProbe             func(runtime.Locator)
	queue                 []runtime.Observation
	minted                int
	probesOf              map[claim.Token][]ProbeResult
	gatewayWrites         map[runtime.GatewayClassTarget]gatewayWrite
	gatewayDifferences    []runtime.GatewayClassTarget
	gatewayDifferencesErr error
}

type gatewayWrite struct {
	write runtime.GatewayClassWrite
	err   error
}

func NewRuntime() *Runtime {
	fake := &Runtime{
		Now:             time.Now,
		failures:        map[string]error{},
		drift:           map[claim.Token]runtime.DriftReasons{},
		issueDrift:      map[string]runtime.DriftReasons{},
		repository:      map[claim.Token]string{},
		gone:            map[claim.Token]bool{},
		probesOf:        map[claim.Token][]ProbeResult{},
		issuePods:       map[string]string{},
		keptVolumes:     map[string]time.Time{},
		sessions:        map[claim.Token]string{},
		work:            map[string]runtime.WorkspaceWork{},
		replaced:        map[string]string{},
		suspendedOver:   map[string]bool{},
		took:            map[string]bool{},
		roundTook:       map[string]bool{},
		decided:         map[string]bool{},
		goneAtMark:      map[string]bool{},
		markedOp:        map[string]string{},
		markedByALaunch: map[string]bool{},
		sandboxGone:     map[string]bool{},
		gatewayWrites:   map[runtime.GatewayClassTarget]gatewayWrite{},
		stopped:         map[stoppedProcess]bool{},
	}
	fake.pending = sync.NewCond(&fake.mu)
	return fake
}

func (r *Runtime) ScriptSpawn(results ...SpawnResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spawns = append(r.spawns, results...)
}

func (r *Runtime) ScriptResume(results ...SpawnResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resumes = append(r.resumes, results...)
}

func (r *Runtime) ScriptProbe(results ...ProbeResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.probes = append(r.probes, results...)
}

func (r *Runtime) ScriptProbeOf(token claim.Token, results ...ProbeResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.probesOf[token] = append(r.probesOf[token], results...)
}

func (r *Runtime) Emit(observations ...runtime.Observation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, observation := range observations {
		if observation.At.IsZero() {
			observation.At = r.Now()
		}
		r.queue = append(r.queue, observation)
	}
	r.pending.Broadcast()
}

func (r *Runtime) FailStop(err error) { r.fail("Stop", err) }

func (r *Runtime) FailRelease(err error) { r.fail("Release", err) }

func (r *Runtime) FailReleaseOf(token claim.Token, err error) { r.fail("Release:"+string(token), err) }

func (r *Runtime) FailReconcileOrphans(err error) { r.fail("ReconcileOrphans", err) }

func (r *Runtime) FailCleanupTree(err error) { r.fail("CleanupTree", err) }

func (r *Runtime) ScriptPodDrift(token claim.Token, reasons ...runtime.DriftReason) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reasons == nil {
		delete(r.drift, token)
		return
	}
	r.drift[token] = reasons
}

func (r *Runtime) ScriptIssuePodDrift(issue string, reasons ...runtime.DriftReason) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reasons == nil {
		delete(r.issueDrift, issue)
		return
	}
	r.issueDrift[issue] = reasons
}

func (r *Runtime) ScriptPodGone(token claim.Token, gone bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !gone {
		delete(r.gone, token)
		return
	}
	r.gone[token] = true
}

func (r *Runtime) ScriptPodRepository(token claim.Token, repo string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if repo == "" {
		delete(r.repository, token)
		return
	}
	r.repository[token] = repo
}

func (r *Runtime) ScriptIssuePod(issue, pod string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.issuePods[issue] = pod
}

func (r *Runtime) ScriptKeptVolume(issue string, created time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if created.IsZero() {
		delete(r.keptVolumes, issue)
		return
	}
	r.keptVolumes[issue] = created
}

func (r *Runtime) ScriptLaunchSession(token claim.Token, session string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if session == "" {
		delete(r.sessions, token)
		return
	}
	r.sessions[token] = session
}

func (r *Runtime) LaunchSession(loc runtime.Locator) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	session, named := r.sessions[loc.Claim]
	return session, named
}

func (r *Runtime) ScriptWorkspaceWork(issue string, work runtime.WorkspaceWork) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.work[issue] = work
}

func (r *Runtime) FailWorkspaceWork(issue string, err error) { r.fail("WorkspaceWork:"+issue, err) }

func (r *Runtime) WorkspaceWork(_ context.Context, issue string, token claim.Token, mergedHeads []string) (runtime.WorkspaceWork, error) {
	r.reading()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "WorkspaceWork", Issue: issue, Token: token, MergedHeads: slices.Clone(mergedHeads)})
	return r.workspaceWork(issue)
}

func (r *Runtime) OnWorkspaceWork(during func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onRead = during
}

func (r *Runtime) reading() {
	r.mu.Lock()
	during := r.onRead
	r.mu.Unlock()
	if during != nil {
		during()
	}
}

func (r *Runtime) PodWorkspaceWork(_ context.Context, issue string, mergedHeads []string) (runtime.WorkspaceWork, error) {
	r.reading()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "PodWorkspaceWork", Issue: issue, MergedHeads: slices.Clone(mergedHeads)})
	pod := ""
	if scripted, ok := r.issuePods[issue]; ok && scripted != "" {
		if now, live := r.podNow(scripted); live {
			pod = now
		}
	}
	work, err := r.workspaceWork(issue)
	work.PodUID = pod
	return work, err
}

func (r *Runtime) workspaceWork(issue string) (runtime.WorkspaceWork, error) {
	if err := r.failures["WorkspaceWork:"+issue]; err != nil {
		return runtime.WorkspaceWork{}, err
	}
	work := r.work[issue]
	work.Commits = append([]string(nil), work.Commits...)
	return work, nil
}

func (r *Runtime) ScriptGatewayClassWrite(target runtime.GatewayClassTarget, write runtime.GatewayClassWrite, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	target.SandboxUID = ""
	r.gatewayWrites[target] = gatewayWrite{write: write, err: err}
}

func (r *Runtime) WriteGatewayClass(_ context.Context, target runtime.GatewayClassTarget) (runtime.GatewayClassWrite, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "WriteGatewayClass", GatewayClass: target})
	unpinned := target
	unpinned.SandboxUID = ""
	if scripted, ok := r.gatewayWrites[unpinned]; ok {
		return scripted.write, scripted.err
	}
	if target.SandboxUID == "" {
		return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassUnpinned, SandboxUID: UnscriptedSandboxUID(target)}, nil
	}
	return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassWritten, SandboxUID: target.SandboxUID}, nil
}

func UnscriptedSandboxUID(target runtime.GatewayClassTarget) string {
	switch {
	case target.Controller:
		return "uid-sandbox-controller"
	case target.Issue != "":
		return "uid-sandbox-issue-" + target.Issue
	}
	return "uid-sandbox-" + target.Sandbox
}

func (r *Runtime) ScriptGatewayClassDifferences(targets []runtime.GatewayClassTarget, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gatewayDifferences, r.gatewayDifferencesErr = slices.Clone(targets), err
}

func (r *Runtime) SetGatewayClassBoot(bootID int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "SetGatewayClassBoot", BootID: bootID})
	if bootID <= 0 {
		return fmt.Errorf("fake runtime: %d is no boot's id", bootID)
	}
	return nil
}

func (r *Runtime) GatewayClassDifferences(context.Context) ([]runtime.GatewayClassTarget, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "GatewayClassDifferences"})
	return slices.Clone(r.gatewayDifferences), r.gatewayDifferencesErr
}

func (r *Runtime) HoldResume(hold func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdResume = hold
}

func (r *Runtime) HoldProbe(hold func(runtime.Locator)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdProbe = hold
}

func (r *Runtime) HoldStop(hold func(runtime.Locator)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdStop = hold
}

type stoppedProcess struct {
	claim       claim.Token
	incarnation string
}

func stoppedOf(loc runtime.Locator) stoppedProcess {
	return stoppedProcess{claim: loc.Claim, incarnation: loc.Incarnation}
}

func (r *Runtime) fail(method string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures[method] = err
}

func (r *Runtime) Calls() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Call(nil), r.calls...)
}

func (r *Runtime) CallsOf(method string) []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	var of []Call
	for _, call := range r.calls {
		if call.Method == method {
			of = append(of, call)
		}
	}
	return of
}

func (r *Runtime) Methods() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	methods := make([]string, 0, len(r.calls))
	for _, call := range r.calls {
		methods = append(methods, call.Method)
	}
	return methods
}

// roundFenceHolds answers as the sandbox runtime does for a launch's round fence: a fence that
// names a pod and an operation holds only over the decision that operation made over that pod; an
// empty fence holds only while no decision names the pod that stands; a half-set fence
// is a caller's mistake, answered at once; a nil fence is an unguarded start.
func (r *Runtime) roundFenceHolds(spec runtime.SpawnSpec) error {
	fence := spec.RoundFence
	if fence == nil {
		return nil
	}
	if (fence.PodUID == "") != (fence.Operation == "") {
		return fmt.Errorf("launch %s: its round fence names pod %q and operation %q; a fence names both or neither",
			spec.Claim, fence.PodUID, fence.Operation)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	standing := ""
	if held, read := r.issuePods[spec.Issue]; read {
		if now, live := r.podNow(held); live {
			standing = now
		}
	}
	holds := false
	switch {
	case fence.PodUID == "":
		holds = standing == "" || !r.decided[standing]
	default:
		holds = r.replaysOwnMark(fence.PodUID, fence.Operation) && (standing == "" || standing == fence.PodUID)
	}
	if holds {
		return nil
	}
	return &runtime.AwaitingPodRound{
		Pod: runtime.Locator{Claim: spec.Claim},
		Reason: fmt.Sprintf("its round fence names pod %q and operation %q, and the runtime records another decision over the pod of %s; "+
			"this launch writes nothing until the decision it carries out is the one its caller read", fence.PodUID, fence.Operation, spec.Issue),
	}
}

func (r *Runtime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.mu.Lock()
	r.calls = append(r.calls, Call{Method: "Spawn", Spec: spec})
	hook := r.OnSpawn
	r.mu.Unlock()
	if err := r.roundFenceHolds(spec); err != nil {
		return runtime.Locator{}, err
	}
	if hook != nil {
		if err := hook(ctx); err != nil {
			return runtime.Locator{}, err
		}
	}
	r.mu.Lock()
	next := SpawnResult{}
	if len(r.spawns) > 0 {
		next = r.spawns[0]
		r.spawns = r.spawns[1:]
	} else {
		next.Locator = r.mint(spec.Claim)
	}
	r.mu.Unlock()
	return r.launched(ctx, spec, next)
}

func (r *Runtime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.mu.Lock()
	hold := r.holdResume
	r.mu.Unlock()
	if hold != nil {
		hold()
	}
	r.mu.Lock()
	call := Call{Method: "Resume", Spec: spec}
	if prev != nil {
		recorded := *prev
		call.Previous = &recorded
	}
	r.calls = append(r.calls, call)
	hook := r.OnResume
	refused := r.RefuseLookupByID && spec.ResumeSession != "" && !spec.ResumeByAgent
	running := r.RefuseRunningPrevious && prev != nil && !r.stopped[stoppedOf(*prev)]
	r.mu.Unlock()
	if err := r.roundFenceHolds(spec); err != nil {
		return runtime.Locator{}, err
	}
	if refused {
		return runtime.Locator{}, fmt.Errorf("resume %s by session %s: the pod's launcher has not said it can look a session up by its id: %w",
			spec.Claim, spec.ResumeSession, runtime.ErrSessionLookupUnavailable)
	}
	if running {
		return runtime.Locator{}, fmt.Errorf("resume %s: its previous incarnation %s is still running", spec.Claim, prev.Incarnation)
	}
	if hook != nil {
		if err := hook(ctx); err != nil {
			return runtime.Locator{}, err
		}
	}
	r.mu.Lock()
	if err := (runtime.Known{Claim: spec.Claim, Locator: prev}).Validate(); err != nil {
		r.mu.Unlock()
		return runtime.Locator{}, err
	}
	next := SpawnResult{}
	if len(r.resumes) > 0 {
		next = r.resumes[0]
		r.resumes = r.resumes[1:]
	} else {
		next.Locator = r.mint(spec.Claim)
	}
	r.mu.Unlock()
	return r.launched(ctx, spec, next)
}

func (r *Runtime) launched(ctx context.Context, spec runtime.SpawnSpec, next SpawnResult) (runtime.Locator, error) {
	if next.Err != nil || next.Locator.Sandbox == nil {
		return next.Locator, next.Err
	}
	return r.launchInto(ctx, spec, next.Locator)
}

func (r *Runtime) launchInto(ctx context.Context, spec runtime.SpawnSpec, loc runtime.Locator) (runtime.Locator, error) {
	r.turn.Lock()
	defer r.turn.Unlock()
	r.mu.Lock()
	pod, live := r.podNow(loc.Sandbox.PodUID)
	switch {
	case !live:
		pod = r.buildIn(pod)
	case r.decided[pod]:
		// A pod a round or a launch decided to replace stands until the next launch into its
		// Sandbox, which evicts it and starts in the pod built in its place, asking no round
		// (the sandbox runtime's launch, relaunch.go's forced replacement of a decided pod).
		delete(r.decided, pod)
		r.roundTook[pod] = true
		pod, live = r.buildIn(pod), false
	}
	ends := r.RoundPodEnds
	r.mu.Unlock()
	if live && ends != nil {
		over, err := ends(ctx, spec.Claim, pod, spec.Repository)
		if err != nil {
			return runtime.Locator{}, err
		}
		if over {
			r.mu.Lock()
			r.calls = append(r.calls, Call{Method: "ReplaceRoundPodAtLaunch", Spec: spec, PodUID: pod})
			r.replaced[pod] = ""
			r.roundTook[pod] = true
			pod = r.buildIn(pod)
			r.mu.Unlock()
		}
	}
	if pod == loc.Sandbox.PodUID {
		return loc, nil
	}
	r.mu.Lock()
	delete(r.drift, spec.Claim)
	r.mu.Unlock()
	in := *loc.Sandbox
	in.PodUID = pod
	loc.Sandbox, loc.Incarnation = &in, runtime.SandboxIncarnation(pod, in.Generation)
	return loc, nil
}

func (r *Runtime) podNow(pod string) (string, bool) {
	for {
		next, gone := r.replaced[pod]
		switch {
		case !gone:
			return pod, true
		case next == "":
			return pod, false
		}
		pod = next
	}
}

func (r *Runtime) buildIn(replaced string) string {
	r.built++
	pod := fmt.Sprintf("fake-pod-%d", r.built)
	r.replaced[replaced] = pod
	return pod
}

func (r *Runtime) Stop(_ context.Context, loc runtime.Locator) error {
	r.mu.Lock()
	hold := r.holdStop
	r.mu.Unlock()
	if hold != nil {
		hold(loc)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "Stop", Locator: loc})
	if err := r.failures["Stop"]; err != nil {
		return err
	}
	r.stopped[stoppedOf(loc)] = true
	return nil
}

func (r *Runtime) Release(_ context.Context, k runtime.Known) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "Release", Released: copyKnown(k)})
	if err := k.Validate(); err != nil {
		return err
	}
	if err := r.failures["Release:"+string(k.Claim)]; err != nil {
		return err
	}
	if err := r.failures["Release"]; err != nil {
		return err
	}
	if k.Locator != nil {
		r.stopped[stoppedOf(*k.Locator)] = true
	}
	return nil
}

func (r *Runtime) Probe(_ context.Context, loc runtime.Locator) (runtime.Observation, error) {
	r.mu.Lock()
	hold := r.holdProbe
	r.mu.Unlock()
	if hold != nil {
		hold(loc)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "Probe", Locator: loc})
	next := ProbeResult{Kind: runtime.Alive}
	if r.stopped[stoppedOf(loc)] {
		next = ProbeResult{Kind: runtime.Gone}
	}
	if own := r.probesOf[loc.Claim]; len(own) > 0 {
		next, r.probesOf[loc.Claim] = own[0], own[1:]
	} else if len(r.probes) > 0 {
		next, r.probes = r.probes[0], r.probes[1:]
	}
	if next.Err != nil {
		return runtime.Observation{}, next.Err
	}
	return runtime.Observation{Locator: loc, Kind: next.Kind, At: r.Now(), Detail: next.Detail, OutOfMemory: next.OutOfMemory}, nil
}

func (r *Runtime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	r.mu.Lock()
	r.calls = append(r.calls, Call{Method: "Observe"})
	r.mu.Unlock()

	sweep := make(chan runtime.Observation)
	go func() {
		<-ctx.Done()
		r.mu.Lock()
		r.pending.Broadcast()
		r.mu.Unlock()
	}()
	go func() {
		defer close(sweep)
		for {
			r.mu.Lock()
			for len(r.queue) == 0 && ctx.Err() == nil {
				r.pending.Wait()
			}
			if ctx.Err() != nil {
				r.mu.Unlock()
				return
			}
			observation := r.queue[0]
			r.queue = r.queue[1:]
			r.mu.Unlock()
			select {
			case sweep <- observation:
			case <-ctx.Done():
				return
			}
		}
	}()
	return sweep, nil
}

func (r *Runtime) ReconcileOrphans(_ context.Context, known []runtime.Known, grace time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	recorded := make([]runtime.Known, len(known))
	for i, entry := range known {
		recorded[i] = copyKnown(entry)
	}
	r.calls = append(r.calls, Call{Method: "ReconcileOrphans", Known: recorded, Grace: grace})
	for _, entry := range known {
		if err := entry.Validate(); err != nil {
			return err
		}
	}
	return r.failures["ReconcileOrphans"]
}

func copyKnown(k runtime.Known) runtime.Known {
	if k.Locator != nil {
		loc := *k.Locator
		k.Locator = &loc
	}
	return k
}

func (r *Runtime) ProvisionsWorkspaces() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.InPod
}

func (r *Runtime) ProvisionBound() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ProvisionGrace
}

func (r *Runtime) LaunchBound() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.TryBound
}

func (r *Runtime) CleanupTree(_ context.Context, tree string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "CleanupTree", Tree: tree})
	return r.failures["CleanupTree"]
}

func (r *Runtime) mint(token claim.Token) runtime.Locator {
	r.minted++
	return runtime.Locator{
		Runtime:     runtime.RuntimeTmux,
		Claim:       token,
		Incarnation: fmt.Sprintf("%d:%d", 31000+r.minted, 900000+r.minted),
		Tmux: &runtime.TmuxLocator{
			Window: fmt.Sprintf("@%d", r.minted),
			Pane:   fmt.Sprintf("%%%d", r.minted),
		},
	}
}
