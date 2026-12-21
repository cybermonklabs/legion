//go:build e2e

package daemon

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// These names are the production log contract consumed by this proof and the bounded report.
// In particular, neither a runtime call nor a completed replacement is a scheduling decision.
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

// schedulingRuntime preserves the real Sandbox runtime's optional reading interfaces. ReadAct is
// the real read, under the pod's launch turn, for every issue but the standing-records case's two
// (failAct), whose reads it fails or holds without taking that turn: hiding the read, or taking
// the turn in this wrapper, would hide recovery incorrectly forgetting a replacement whose call
// has not reached that turn yet.
// The type deliberately has no ReplaceIssuePod method; schedulingIssueRuntime adds it for the
// fallback arm. A no-process hold must test absence of that capability, not a failing method.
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
	// failReplace, failAct and actHeldUntil make the slow-recovery case's standing records: a
	// replacement call of a failReplace issue fails before it reaches the cluster, so its record
	// stands, and each read of a failAct issue's acts fails, so the record stands again. A read
	// fails at once, or, while actHeldUntil is ahead, at that time, as reads of an API server that
	// does not answer would.
	failReplace  map[string]bool
	failAct      map[string]bool
	actHeldUntil time.Time
}

func (r *schedulingRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.mu.Lock()
	waiting, held := r.awaiting[spec.Claim]
	r.mu.Unlock()
	if held {
		return runtime.Locator{}, &runtime.AwaitingPodRound{Pod: waiting, Reason: "fixture restores a usable recorded wait on the independently read real pod"}
	}
	return r.Runtime.Spawn(ctx, spec)
}

func (r *schedulingRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	// The agent stand-in has no session store. This is the launcher's normal missing-session
	// answer, not a fabricated successful resume; supervision must take its real fresh path.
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
	// Only the split fixture substitutes process identity. The real runtime still reconciles
	// and observes the actual physical process, never a fabricated locator.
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
		// The actual call is normally bounded to one sweep interval. The proof's barrier is
		// longer on purpose and ignores THAT context, not the rig's lifetime. Delegate with
		// the original context after release: an expired call must fail and a later ordinary
		// scheduling retry must finish. Do not take the real runtime's pod turn here.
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
func (r *schedulingRuntime) PodLacksWorkingCopy(issue string) (string, bool) {
	return r.real.PodLacksWorkingCopy(issue)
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
func (r *schedulingRuntime) ConfirmLaunch(ctx context.Context, loc runtime.Locator) error {
	return r.real.ConfirmLaunch(ctx, loc)
}
func (r *schedulingRuntime) WaitMemoryKillReports() { r.real.WaitMemoryKillReports() }

func (r *schedulingRuntime) ReleaseIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error), writing func(context.Context) error) (bool, error) {
	return r.real.ReleaseIssue(ctx, issue, tree, authorize, writing)
}

type schedulingIssueRuntime struct{ *schedulingRuntime }

func (r *schedulingIssueRuntime) ReplaceIssuePod(ctx context.Context, issue, pod string, due func(context.Context) error) (err error) {
	finish := r.record("ReplaceIssuePod", issue, pod)
	defer func() { finish(err) }()
	return r.real.ReplaceIssuePod(ctx, issue, pod, due)
}

var (
	_ runtime.Runtime                = (*schedulingRuntime)(nil)
	_ runtime.ActReader              = (*schedulingRuntime)(nil)
	_ runtime.IssuePodDriftReader    = (*schedulingRuntime)(nil)
	_ issuePods                      = (*schedulingRuntime)(nil)
	_ runtime.IssuePodRoles          = (*schedulingRuntime)(nil)
	_ runtime.PlanSlotsDrift         = (*schedulingRuntime)(nil)
	_ runtime.IssuePodWorkingCopy    = (*schedulingRuntime)(nil)
	_ runtime.IssuePodMergedHeads    = (*schedulingRuntime)(nil)
	_ runtime.LaunchSessionNamer     = (*schedulingRuntime)(nil)
	_ runtime.WorkspaceWorkReader    = (*schedulingRuntime)(nil)
	_ runtime.PodWorkspaceReader     = (*schedulingRuntime)(nil)
	_ runtime.IssueReleaser          = (*schedulingRuntime)(nil)
	_ runtime.LaunchConfirmer        = (*schedulingRuntime)(nil)
	_ runtime.MemoryKillReportWaiter = (*schedulingRuntime)(nil)
	_ runtime.IssuePodReplacer       = (*schedulingIssueRuntime)(nil)
)
