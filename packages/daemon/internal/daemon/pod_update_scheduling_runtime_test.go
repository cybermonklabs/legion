//go:build e2e

package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

const (
	schedulingEnqueueLog   = "supervise: pod update ask enqueued"
	schedulingDecisionLog  = "supervise: pod update replacement decided"
	schedulingSweepLog     = "supervise: orphan sweep completed"
	schedulingOperationLog = "supervise: pod update replacement operation completed"
	schedulingFinishLog    = "supervise: pod update standing records finish completed"
	schedulingGrace        = 10 * time.Minute
	schedulingLimit        = 2 * time.Minute
	schedulingOrphanHold   = 20 * time.Minute
)

type schedulingCall struct {
	Method  string    `json:"method"`
	Issue   string    `json:"issue"`
	Pod     string    `json:"pod"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended,omitempty"`
	Error   string    `json:"error,omitempty"`
}

type schedulingBarrier struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	letOnce sync.Once
}

func newSchedulingBarrier() *schedulingBarrier {
	return &schedulingBarrier{entered: make(chan struct{}), release: make(chan struct{})}
}

func (b *schedulingBarrier) letGo() { b.letOnce.Do(func() { close(b.release) }) }

func (b *schedulingBarrier) releaseBy(ctx context.Context, deadline time.Time) func() {
	timer := time.AfterFunc(time.Until(deadline), b.letGo)
	stop := context.AfterFunc(ctx, b.letGo)
	return func() {
		timer.Stop()
		stop()
		b.letGo()
	}
}

type schedulingRuntime struct {
	runtime.Runtime
	real         *sandbox.Runtime
	rig          *schedulingRig
	mu           sync.Mutex
	drift        map[string]bool
	unread       map[string]bool
	calls        []schedulingCall
	orphan       *schedulingBarrier
	replacements map[string]*schedulingBarrier
	awaiting     map[claim.Token]runtime.Locator
	failReplace  map[string]bool
	failAct      map[string]bool
	actHeldUntil time.Time
}

func (r *schedulingRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	finish := r.record("Spawn", spec.Issue, "")
	loc, err := r.spawn(ctx, spec)
	finish(err)
	return loc, err
}

func (r *schedulingRuntime) spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.mu.Lock()
	waiting, held := r.awaiting[spec.Claim]
	r.mu.Unlock()
	if held {
		return runtime.Locator{}, &runtime.AwaitingPodRound{Pod: waiting, Reason: "fixture restores a usable recorded wait on the independently read real pod"}
	}
	return r.Runtime.Spawn(ctx, spec)
}

func (r *schedulingRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	finish := r.record("Resume", spec.Issue, "")
	defer finish(runtime.ErrSessionFileMissing)
	return runtime.Locator{}, runtime.ErrSessionFileMissing
}

func (r *schedulingRuntime) record(method, issue, pod string) func(error) {
	r.mu.Lock()
	i := len(r.calls)
	r.calls = append(r.calls, schedulingCall{Method: method, Issue: issue, Pod: pod, Started: time.Now().UTC()})
	r.mu.Unlock()
	return func(err error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.calls[i].Ended = time.Now().UTC()
		if err != nil {
			r.calls[i].Error = err.Error()
		}
	}
}

func (r *schedulingRuntime) observations() []schedulingCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]schedulingCall(nil), r.calls...)
}

func (r *schedulingRuntime) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) (err error) {
	finish := r.record("ReconcileOrphans", "", "")
	defer func() { finish(err) }()
	r.mu.Lock()
	b := r.orphan
	r.orphan = nil
	r.mu.Unlock()
	if b != nil {
		b.once.Do(func() { close(b.entered) })
		select {
		case <-b.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	actual := known
	r.rig.mu.Lock()
	if len(r.rig.aliases) > 0 {
		actual = make([]runtime.Known, 0, len(known))
		for _, k := range known {
			if alias, ok := r.rig.aliases[k.Claim]; ok {
				k = runtime.Known{Claim: alias.physical.Claim, Locator: &alias.physical}
			}
			actual = append(actual, k)
		}
	}
	r.rig.mu.Unlock()
	return r.Runtime.ReconcileOrphans(ctx, actual, grace)
}

func (r *schedulingRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) (err error) {
	issue := r.rig.issueOf(k.Claim)
	pod := ""
	if k.Locator != nil && k.Locator.Sandbox != nil {
		pod = k.Locator.Sandbox.PodUID
	}
	finish := r.record("ReplacePod", issue, pod)
	defer func() { finish(err) }()
	r.mu.Lock()
	b := r.replacements[issue]
	failed := r.failReplace[issue]
	r.mu.Unlock()
	if failed {
		return errors.New("proof: the API server did not answer the replacement call")
	}
	if b != nil {
		b.once.Do(func() { close(b.entered) })
		select {
		case <-b.release:
		case <-r.rig.ctx.Done():
			return r.rig.ctx.Err()
		}
	}
	return r.Runtime.ReplacePod(ctx, k, due)
}

func (r *schedulingRuntime) injected(issue string, reasons runtime.DriftReasons, err error) (runtime.DriftReasons, error) {
	if err != nil {
		return reasons, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unread[issue] {
		return nil, errors.New("proof: the real pod's read is temporarily unavailable")
	}
	if r.drift[issue] {
		reasons = append(reasons, runtime.DriftReason{Kind: runtime.DriftAccount, Text: "proof service account moved"})
	}
	return reasons, nil
}

func (r *schedulingRuntime) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	issue := r.rig.issueOf(k.Claim)
	r.rig.mu.Lock()
	if alias, ok := r.rig.aliases[k.Claim]; ok {
		k = runtime.Known{Claim: alias.physical.Claim, Locator: &alias.physical}
	}
	r.rig.mu.Unlock()
	reasons, err := r.Runtime.PodDrift(ctx, k)
	return r.injected(issue, reasons, err)
}

func (r *schedulingRuntime) IssuePodDrift(ctx context.Context, issue, pod string, roles []claim.Role) (runtime.DriftReasons, error) {
	reasons, err := r.real.IssuePodDrift(ctx, issue, pod, roles)
	return r.injected(issue, reasons, err)
}

func (r *schedulingRuntime) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) (err error) {
	r.mu.Lock()
	failed, until := r.failAct[issue], r.actHeldUntil
	r.mu.Unlock()
	if !failed {
		return r.real.ReadAct(ctx, issue, act, decide)
	}
	finish := r.record("ReadAct", issue, "")
	defer func() { finish(err) }()
	if wait := time.Until(until); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return errors.New("proof: the API server answered neither read of the act")
}
func (r *schedulingRuntime) IssuePod(issue string) (string, bool) { return r.real.IssuePod(issue) }
func (r *schedulingRuntime) IssueSandbox(issue string) (string, bool) {
	return r.real.IssueSandbox(issue)
}
func (r *schedulingRuntime) PodLacks(issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	return r.real.PodLacks(issue, slot, role)
}
func (r *schedulingRuntime) PodSlotsDrift(ctx context.Context, issue, pod string) (runtime.DriftReasons, error) {
	return r.real.PodSlotsDrift(ctx, issue, pod)
}
func (r *schedulingRuntime) PodLacksMergedHeads(issue string) (string, bool) {
	return r.real.PodLacksMergedHeads(issue)
}
func (r *schedulingRuntime) LaunchSession(loc runtime.Locator) (string, bool) {
	return r.real.LaunchSession(loc)
}
func (r *schedulingRuntime) IssueKeepsVolume(issue string, since time.Time) bool {
	return r.real.IssueKeepsVolume(issue, since)
}
func (r *schedulingRuntime) WorkspaceWork(ctx context.Context, issue string, token claim.Token, heads []string) (runtime.WorkspaceWork, error) {
	return r.real.WorkspaceWork(ctx, issue, token, heads)
}
func (r *schedulingRuntime) PodWorkspaceWork(ctx context.Context, issue string, heads []string) (runtime.WorkspaceWork, error) {
	return r.real.PodWorkspaceWork(ctx, issue, heads)
}
func (r *schedulingRuntime) SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error), settle ...func(context.Context, runtime.ActRead) error) error {
	return r.real.SuspendIssue(ctx, issue, tree, authorize, settle...)
}

type schedulingIssueRuntime struct{ *schedulingRuntime }

func (r *schedulingIssueRuntime) ReplaceIssuePod(ctx context.Context, issue, pod string, due func(context.Context) error) (err error) {
	finish := r.record("ReplaceIssuePod", issue, pod)
	defer func() { finish(err) }()
	return r.real.ReplaceIssuePod(ctx, issue, pod, due)
}

var (
	_ runtime.Runtime             = (*schedulingRuntime)(nil)
	_ runtime.ActReader           = (*schedulingRuntime)(nil)
	_ runtime.IssuePodDriftReader = (*schedulingRuntime)(nil)
	_ issuePods                   = (*schedulingRuntime)(nil)
	_ runtime.IssuePodReplacer    = (*schedulingIssueRuntime)(nil)
)

type schedulingReplacementDelegate struct {
	runtime.Runtime
	replace func(context.Context, runtime.Known, func(context.Context) error) error
}

func (r schedulingReplacementDelegate) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	return r.replace(ctx, k, due)
}

func TestSchedulingPauseBarrierReleasesWhileObservationIsBlocked(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	barrier := newSchedulingBarrier()
	defer barrier.letGo()
	token := claim.Token("synthetic-claim")
	rig := &schedulingRig{t: t, ctx: ctx, issues: map[claim.Token]string{token: "synthetic-issue"}}
	delegateContext, cancelDelegate := context.WithCancel(context.WithValue(ctx, token, "original-call"))
	cancelDelegate()
	delegated := make(chan context.Context, 1)
	sentinel := errors.New("replacement delegate result")
	rt := &schedulingRuntime{
		rig: rig, replacements: map[string]*schedulingBarrier{"synthetic-issue": barrier},
		Runtime: schedulingReplacementDelegate{replace: func(call context.Context, _ runtime.Known, _ func(context.Context) error) error {
			delegated <- call
			return sentinel
		}},
	}
	replaced := make(chan error, 1)
	go func() { replaced <- rt.ReplacePod(delegateContext, runtime.Known{Claim: token}, nil) }()
	select {
	case <-barrier.entered:
	case <-ctx.Done():
		t.Fatal("runtime replacement did not enter its fixture barrier")
	}
	observing, finishObservation, observed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer func() {
		close(finishObservation)
		<-observed
	}()
	deadline := time.Now().Add(20 * time.Millisecond)
	go func() {
		rig.until(deadline, func() bool {
			close(observing)
			<-finishObservation
			return true
		})
		close(observed)
	}()
	select {
	case <-observing:
	case <-ctx.Done():
		t.Fatal("independent observation did not start")
	}
	select {
	case <-delegated:
		t.Fatal("replacement bypassed its fixture barrier on the original call's cancellation")
	default:
	}
	releaseReplacement := barrier.releaseBy(ctx, deadline)
	defer releaseReplacement()
	select {
	case call := <-delegated:
		if ctx.Err() != nil || time.Now().Before(deadline) {
			t.Fatal("replacement barrier did not release at its independent observation deadline")
		}
		if call != delegateContext || call.Err() != context.Canceled || call.Value(token) != "original-call" {
			t.Fatalf("replacement lost its original delegate context: %v", call)
		}
	case <-ctx.Done():
		t.Fatal("a slow observation held the replacement barrier past its independent deadline")
	}
	select {
	case <-observed:
		t.Fatal("replacement release depended on completing the independent observation")
	default:
	}
	select {
	case err := <-replaced:
		if !errors.Is(err, sentinel) {
			t.Fatalf("replacement result=%v, want the delegate's result", err)
		}
	case <-ctx.Done():
		t.Fatal("replacement delegate did not return")
	}
}

func TestSchedulingPauseBarrierReleasesOnEveryFixtureExit(t *testing.T) {
	for _, scenario := range []string{"active-witness", "context-ended", "cleanup"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			barrier := newSchedulingBarrier()
			cleanup := barrier.releaseBy(ctx, time.Now().Add(time.Hour))
			defer cleanup()
			select {
			case <-barrier.release:
				t.Fatal("replacement barrier released before its witness, deadline or fixture exit")
			default:
			}
			switch scenario {
			case "active-witness":
				barrier.letGo()
			case "context-ended":
				cancel()
			case "cleanup":
				cleanup()
			}
			select {
			case <-barrier.release:
			case <-time.After(time.Second):
				t.Fatalf("replacement barrier did not release after %s", scenario)
			}
		})
	}
}
