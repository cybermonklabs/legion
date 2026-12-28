package fake

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) FailPodDrift(err error) { r.fail("PodDrift", err) }

func (r *Runtime) FailPodRepository(err error) { r.fail("PodRepository", err) }

func (r *Runtime) FailReplacePod(err error) { r.fail("ReplacePod", err) }

func (r *Runtime) FailReplacePodAfterItsSuspension(err error) {
	r.fail("ReplacePodAfterItsSuspension", err)
}

func (r *Runtime) ScriptSuspendedOver(pod string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.suspendedOver[pod] = true
}

func (r *Runtime) ScriptSandboxGone(uid string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sandboxGone[uid] = true
}

func (r *Runtime) HoldReplacePod(hold func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdReplace = hold
}

func (r *Runtime) FindNoPodToReplace(none bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replaceNoPod = none
}

// FindPodAlreadyMarked has every round's replacement answer AlreadyMarked, as the sandbox runtime
// does where the Sandbox already records a round's decision over the pod: no last word runs.
func (r *Runtime) FindPodAlreadyMarked(marked bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replaceAlreadyMarked = marked
}

func (r *Runtime) FailReplaceIssuePod(err error) { r.fail("ReplaceIssuePod", err) }

func (r *Runtime) FailEvictIssuePod(err error) { r.fail("EvictIssuePod", err) }

func (r *Runtime) HoldReplaceIssuePod(hold func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdIssue = hold
}

func (r *Runtime) FailReplaceCheckedIssuePod(err error) { r.fail("ReplaceCheckedIssuePod", err) }

// ScriptPodGoneAtTheMark has the issue's pod go while apply runs, before its mark reads the pod
// again, as a pod replaced during the caller's transaction does in the sandbox runtime.
func (r *Runtime) ScriptPodGoneAtTheMark(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.goneAtMark[issue] = true
}

// ScriptRoundMarkedWith records that the Sandbox already carries a round's decision over pod,
// made by op: a checked replacement that names the same pod and the same operation replays its own
// mark, and one that names another operation, or none, finds it foreign.
func (r *Runtime) ScriptRoundMarkedWith(pod string, op runtime.RoundOperation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.decided[pod] = true
	r.markedOp[pod] = string(op)
}

// ScriptRoundMarkedByALaunch records that pod is named by a launch's own decision alone, which no
// operation made, so a checked replacement over it runs no apply and answers AlreadyMarked.
func (r *Runtime) ScriptRoundMarkedByALaunch(pod string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.decided[pod] = true
	r.markedByALaunch[pod] = true
}

func (r *Runtime) HoldReplaceCheckedIssuePod(hold func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdChecked = hold
}

func (r *Runtime) PodDrift(_ context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "PodDrift", Pod: copyKnown(k)})
	if err := r.failures["PodDrift"]; err != nil {
		return nil, err
	}
	if k.Locator == nil {
		return nil, nil
	}
	if r.gone[k.Claim] {
		return nil, runtime.ErrPodGone
	}
	if k.Locator.Sandbox != nil && r.decided[k.Locator.Sandbox.PodUID] {
		return nil, runtime.ErrPodDecided
	}
	if k.Locator.Sandbox != nil && r.roundTook[k.Locator.Sandbox.PodUID] {
		return nil, nil
	}
	return append(runtime.DriftReasons(nil), r.drift[k.Claim]...), nil
}

func (r *Runtime) IssuePodDrift(_ context.Context, issue, podUID string, _ []claim.Role) (runtime.DriftReasons, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "IssuePodDrift", Issue: issue})
	if err := r.failures["PodDrift"]; err != nil {
		return nil, err
	}
	pod, read := r.issuePods[issue]
	now, live := r.podNow(pod)
	if !read || !live || now != podUID {
		return nil, runtime.ErrPodGone
	}
	if r.decided[podUID] {
		return nil, runtime.ErrPodDecided
	}
	if r.roundTook[podUID] {
		return nil, nil
	}
	return append(runtime.DriftReasons(nil), r.issueDrift[issue]...), nil
}

func (r *Runtime) PodRepository(_ context.Context, k runtime.Known) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "PodRepository", Pod: copyKnown(k)})
	if err := r.failures["PodRepository"]; err != nil {
		return "", err
	}
	if k.Locator == nil || r.gone[k.Claim] {
		return "", nil
	}
	return r.repository[k.Claim], nil
}

func (r *Runtime) IssuePod(issue string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "IssuePod", Issue: issue})
	pod, read := r.issuePods[issue]
	if now, live := r.podNow(pod); live {
		return now, read
	}
	return "", read
}

func (r *Runtime) IssueKeepsVolume(issue string, since time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	created, kept := r.keptVolumes[issue]
	return kept && created.Before(since.Truncate(time.Second))
}

func (r *Runtime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) (runtime.RoundMark, error) {
	r.mu.Lock()
	hold := r.holdReplace
	r.mu.Unlock()
	if hold != nil {
		hold()
	}
	pod := ""
	if k.Locator != nil && k.Locator.Sandbox != nil {
		pod = k.Locator.Sandbox.PodUID
	}
	r.mu.Lock()
	if r.replaceNoPod || r.suspendedOver[pod] {
		r.calls = append(r.calls, Call{Method: "ReplacePodNoPod", Pod: copyKnown(k)})
		r.mu.Unlock()
		return runtime.PodGone, nil
	}
	if r.replaceAlreadyMarked {
		r.calls = append(r.calls, Call{Method: "ReplacePodAlreadyMarked", Pod: copyKnown(k)})
		r.mu.Unlock()
		return runtime.AlreadyMarked, nil
	}
	r.mu.Unlock()
	if err := due(ctx); err != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.calls = append(r.calls, Call{Method: "ReplacePodNotDue", Pod: copyKnown(k)})
		return 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "ReplacePod", Pod: copyKnown(k)})
	if err := r.failures["ReplacePodAfterItsSuspension"]; err != nil {
		r.suspendedOver[pod] = true
		r.roundTook[pod] = true
		return runtime.Marked, err
	}
	if err := r.failures["ReplacePod"]; err != nil {
		return 0, err
	}
	delete(r.drift, k.Claim)
	r.decided[pod] = true
	return runtime.Marked, nil
}

func (r *Runtime) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if !r.turn.TryLock() {
		return runtime.ErrTurnBusy
	}
	defer r.turn.Unlock()
	state, err := r.actState(issue, act)
	if err != nil {
		return err
	}
	return decide(ctx, state)
}

func (r *Runtime) actState(issue string, act runtime.RecordedAct) (runtime.ActState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch act.Takes {
	case runtime.TakesPod:
		if r.podTaken(issue, act.Target) {
			return runtime.ActMade, nil
		}
		return runtime.ActNotMade, nil
	case runtime.TakesVolume:
		held, read := r.issuePods[issue]
		now, live := r.podNow(held)
		switch {
		case r.sandboxGone[act.Target]:
			return runtime.ActMade, nil
		case read && live && !r.podTaken(issue, now):
			return runtime.ActNotMade, nil
		}
		return runtime.ActUncertain, nil
	}
	return runtime.ActUncertain, fmt.Errorf("fake runtime: no act takes %q", act.Takes)
}

func (r *Runtime) EndIssuePod(ctx context.Context, issue string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	r.turn.Lock()
	defer r.turn.Unlock()
	if act, err := authorize(ctx); err != nil || !act {
		return err
	}
	read := func(_ context.Context, act runtime.RecordedAct) (runtime.ActState, error) {
		return r.actState(issue, act)
	}
	for _, s := range settle {
		if err := s(ctx, read); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "EndIssuePod", Issue: issue})
	r.issuePods[issue] = ""
	return nil
}

func (r *Runtime) podGone(issue, pod string) bool {
	_, gone := r.replaced[pod]
	gone = gone || r.suspendedOver[pod]
	if held, read := r.issuePods[issue]; read {
		now, live := r.podNow(held)
		gone = gone || !live || now != pod
	}
	return gone
}

// replaysOwnMark tells whether the decision the fake records over pod is the one op made, which a
// call naming that operation replays. The caller holds r.mu.
func (r *Runtime) replaysOwnMark(pod string, op runtime.RoundOperation) bool {
	return op != "" && r.decided[pod] && !r.markedByALaunch[pod] && r.markedOp[pod] == string(op)
}

// foreignMark tells whether the decision the fake records over pod stops the caller before its
// apply. A caller that names no operation reads only a round's own mark, as the daemon's rounds
// do; one that names an operation reads every other decision, a launch's own included, as foreign.
func (r *Runtime) foreignMark(pod string, op runtime.RoundOperation) bool {
	if op == "" {
		return r.decided[pod] && !r.markedByALaunch[pod]
	}
	return r.decided[pod] && !r.replaysOwnMark(pod, op)
}

func (r *Runtime) podTaken(issue, pod string) bool {
	return r.took[pod] || r.decided[pod] || r.podGone(issue, pod)
}

func (r *Runtime) ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) (runtime.RoundMark, error) {
	r.mu.Lock()
	hold := r.holdIssue
	r.mu.Unlock()
	if hold != nil {
		hold()
	}
	r.turn.Lock()
	defer r.turn.Unlock()
	call := Call{Issue: issue, PodUID: podUID}
	r.mu.Lock()
	if r.podGone(issue, podUID) {
		call.Method = "ReplaceIssuePodNoPod"
		r.calls = append(r.calls, call)
		r.mu.Unlock()
		return runtime.PodGone, nil
	}
	if r.replaceAlreadyMarked {
		call.Method = "ReplaceIssuePodAlreadyMarked"
		r.calls = append(r.calls, call)
		r.mu.Unlock()
		return runtime.AlreadyMarked, nil
	}
	r.mu.Unlock()
	if err := due(ctx); err != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		call.Method = "ReplaceIssuePodNotDue"
		r.calls = append(r.calls, call)
		return 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	call.Method = "ReplaceIssuePod"
	r.calls = append(r.calls, call)
	if err := r.failures["ReplaceIssuePod"]; err != nil {
		return 0, err
	}
	r.decided[podUID] = true
	return runtime.Marked, nil
}

// ReplaceCheckedIssuePod answers as the sandbox runtime does: a pod gone runs no apply; a decision
// the caller's own operation did not make answers AlreadyMarked and runs no apply; a decision that
// operation made replays, so apply runs with replay true and its mark writes nothing; apply that
// calls no mark is Declined; the mark writes at most once, and only while apply runs; a mark then
// apply's error answers Marked with that error.
func (r *Runtime) ReplaceCheckedIssuePod(ctx context.Context, issue, podUID string, op runtime.RoundOperation,
	apply func(context.Context, func() error, bool) error) (runtime.RoundMark, error) {
	r.mu.Lock()
	hold := r.holdChecked
	r.mu.Unlock()
	if hold != nil {
		hold()
	}
	r.turn.Lock()
	defer r.turn.Unlock()
	call := Call{Issue: issue, PodUID: podUID}
	r.mu.Lock()
	switch {
	case r.podGone(issue, podUID):
		call.Method = "ReplaceCheckedIssuePodNoPod"
		r.calls = append(r.calls, call)
		r.mu.Unlock()
		return runtime.PodGone, nil
	case r.replaceAlreadyMarked, r.foreignMark(podUID, op):
		call.Method = "ReplaceCheckedIssuePodAlreadyMarked"
		r.calls = append(r.calls, call)
		r.mu.Unlock()
		return runtime.AlreadyMarked, nil
	}
	r.mu.Unlock()
	var (
		once          sync.Mutex
		spent, marked bool
	)
	r.mu.Lock()
	replay := r.replaysOwnMark(podUID, op)
	r.mu.Unlock()
	err := apply(ctx, func() error {
		once.Lock()
		defer once.Unlock()
		if spent {
			return runtime.ErrMarkSpent
		}
		spent = true
		if replay {
			marked = true
			return nil
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if err := r.failures["ReplaceCheckedIssuePod"]; err != nil {
			return err
		}
		if r.goneAtMark[issue] {
			delete(r.goneAtMark, issue)
			r.buildIn(podUID)
			return fmt.Errorf("replace %s's pod: pod %s is no longer the pod of its sandbox, so this round records nothing: %w", issue, podUID, runtime.ErrPodGone)
		}
		r.decided[podUID] = true
		r.markedOp[podUID] = string(op)
		marked = true
		return nil
	}, replay)
	once.Lock()
	spent = true
	once.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case !marked && err != nil:
		call.Method = "ReplaceCheckedIssuePodNotMarked"
		r.calls = append(r.calls, call)
		return 0, err
	case !marked:
		call.Method = "ReplaceCheckedIssuePodDeclined"
		r.calls = append(r.calls, call)
		return runtime.Declined, nil
	}
	call.Method = "ReplaceCheckedIssuePod"
	r.calls = append(r.calls, call)
	return runtime.Marked, err
}

// EvictIssuePod answers as the API server does for the pod the fake holds for issue: the recorded
// instance is replaced by a new one (Evicted), another instance stands (Replaced), or none does
// (Absent). An identity with no name or UID is refused before anything is recorded.
func (r *Runtime) EvictIssuePod(_ context.Context, issue string, pod runtime.PodIdentity) (runtime.EvictOutcome, error) {
	if pod.Name == "" || pod.UID == "" {
		return 0, fmt.Errorf("evict the pod of %s: %w", issue, runtime.ErrNoPodIdentity)
	}
	r.turn.Lock()
	defer r.turn.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "EvictIssuePod", Issue: issue, PodUID: pod.UID})
	if err := r.failures["EvictIssuePod"]; err != nil {
		return 0, err
	}
	held, read := r.issuePods[issue]
	now, live := r.podNow(held)
	switch {
	case !read || !live || now == "":
		return runtime.Absent, nil
	case now != pod.UID:
		return runtime.Replaced, nil
	}
	r.buildIn(now)
	delete(r.decided, now)
	r.roundTook[now] = true
	return runtime.Evicted, nil
}
