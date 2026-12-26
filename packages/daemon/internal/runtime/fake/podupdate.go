package fake

import (
	"context"
	"fmt"
	"strings"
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

func (r *Runtime) FailReplaceIssuePod(err error) { r.fail("ReplaceIssuePod", err) }

func (r *Runtime) HoldReplaceIssuePod(hold func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdIssue = hold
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
	if k.Locator.Sandbox != nil && r.roundTook[k.Locator.Sandbox.PodUID] {
		return nil, nil
	}
	return append(runtime.DriftReasons(nil), r.drift[k.Claim]...), nil
}

func (r *Runtime) IssuePodDrift(_ context.Context, issue, _, podUID string, _ []claim.Role) (runtime.DriftReasons, error) {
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

func (r *Runtime) IssuePodOf(issue, name string) (string, string, bool) {
	shared := "legion-" + strings.ToLower(issue)
	if name != "" && name != shared {
		return name, "", true
	}
	pod, read := r.IssuePod(issue)
	return shared, pod, read
}

func (r *Runtime) IssueKeepsVolume(issue string, since time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	created, kept := r.keptVolumes[issue]
	return kept && created.Before(since.Truncate(time.Second))
}

func (r *Runtime) IssueKeepsVolumeOf(issue, name string, since time.Time) bool {
	return (name == "" || name == "legion-"+strings.ToLower(issue)) && r.IssueKeepsVolume(issue, since)
}

func (r *Runtime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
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
		return nil
	}
	r.mu.Unlock()
	if err := due(ctx); err != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.calls = append(r.calls, Call{Method: "ReplacePodNotDue", Pod: copyKnown(k)})
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "ReplacePod", Pod: copyKnown(k)})
	if err := r.failures["ReplacePodAfterItsSuspension"]; err != nil {
		r.suspendedOver[pod] = true
		r.roundTook[pod] = true
		return err
	}
	if err := r.failures["ReplacePod"]; err != nil {
		return err
	}
	delete(r.drift, k.Claim)
	r.took[pod] = true
	r.roundTook[pod] = true
	return nil
}

func (r *Runtime) ReadSharedAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	return r.ReadAct(ctx, issue, "", act, decide)
}

func (r *Runtime) ReadAct(ctx context.Context, issue, _ string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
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

func (r *Runtime) podTaken(issue, pod string) bool {
	return r.took[pod] || r.podGone(issue, pod)
}

func (r *Runtime) ReplaceIssuePod(ctx context.Context, issue, _, podUID string, due func(context.Context) error) error {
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
		return nil
	}
	r.mu.Unlock()
	if err := due(ctx); err != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		call.Method = "ReplaceIssuePodNotDue"
		r.calls = append(r.calls, call)
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	call.Method = "ReplaceIssuePod"
	r.calls = append(r.calls, call)
	if err := r.failures["ReplaceIssuePod"]; err != nil {
		return err
	}
	r.replaced[podUID] = ""
	r.roundTook[podUID] = true
	return nil
}
