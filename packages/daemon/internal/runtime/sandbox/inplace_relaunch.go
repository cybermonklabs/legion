package sandbox

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var _ runtime.InPlaceRelauncher = (*Runtime)(nil)

func (r *Runtime) PrepareRelaunchStop(ctx context.Context, loc runtime.Locator, storedRole claim.Role, generation uint64, backend runtime.Backend, mayReplacePod bool, attemptID string) (runtime.RelaunchStopPlan, error) {
	if err := r.checkLocator(loc); err != nil {
		return runtime.RelaunchStopPlan{}, err
	}
	if mayReplacePod && !loc.Claim.IsController() {
		return runtime.RelaunchStopPlan{}, errors.New("only the controller may replace its pod during reach recovery")
	}
	session := r.launchers.originalSession(loc, "")
	if session == nil && !mayReplacePod {
		return runtime.RelaunchStopPlan{}, runtime.ErrLauncherNotConnected
	}
	s, err := r.storedSandbox(loc.Sandbox.Name)
	if err != nil {
		return runtime.RelaunchStopPlan{}, err
	}
	if s == nil {
		return runtime.RelaunchStopPlan{}, runtime.ErrRelaunchReplacesPod
	}
	if !mayReplacePod {
		l := r.relaunchLaunch(s, loc.Claim, storedRole)
		pod := r.storedPod(s.Name)
		decision, err := r.replacement(ctx, s, pod, &l)
		if err != nil {
			return runtime.RelaunchStopPlan{}, err
		}
		if decision.replace {
			return runtime.RelaunchStopPlan{}, fmt.Errorf("%w: %s", runtime.ErrRelaunchReplacesPod, decision.why)
		}
		if decision.lacks.Any() {
			return runtime.RelaunchStopPlan{}, fmt.Errorf("%w: the pod lacks this claim's slot or stored role", runtime.ErrRelaunchReplacesPod)
		}
		kept, readable := r.keptBy(s, string(pod.UID), l)
		if !readable {
			return runtime.RelaunchStopPlan{}, fmt.Errorf("%w: the pod's stored template cannot be read", runtime.ErrRelaunchReplacesPod)
		}
		l.kept = &kept
		if _, moved := r.movedSessionStore(pod); moved {
			return runtime.RelaunchStopPlan{}, fmt.Errorf("%w: the pod uses a different session store", runtime.ErrRelaunchReplacesPod)
		}
		if err := r.listenerCredential(&l, pod); err != nil {
			return runtime.RelaunchStopPlan{}, err
		}
		if backend == runtime.BackendOmp {
			if err := r.resumeDirectoryCapability(l, s, pod); err != nil {
				return runtime.RelaunchStopPlan{}, err
			}
		}
	}
	command := r.stopFrame(generation)
	command.ID = "reach-" + attemptID
	data := runtime.RelaunchStopPlanData{AttemptID: attemptID, Target: loc, Role: storedRole, Generation: generation,
		Backend: backend, StopGrace: r.terminationGrace, RequestWait: r.bootTimeout + r.terminationGrace,
		SandboxUID: string(s.UID), LauncherStop: command, MayReplacePod: mayReplacePod}
	if session != nil {
		data.LauncherID = session.id
	}
	return runtime.NewRelaunchStopPlan(data)
}

func (r *Runtime) relaunchLaunch(s *sandbox, token claim.Token, role claim.Role) launch {
	kind := podKindFor(role)
	l := launch{spec: runtime.SpawnSpec{Claim: token, Role: role}, name: s.Name, kind: kind, roles: kind.roles(r.issueRoles)}
	if _, issue := kind.(issuePod); issue && r.sandboxConfig.ofIssueLabel(s.Labels[labelIssue]) == SandboxMicroVM {
		l.microVM = r.sandboxConfig.MicroVM
	}
	return l
}

func (d *launchers) originalSession(loc runtime.Locator, launcherID string) *launcherSession {
	d.mu.Lock()
	session := d.sessions[loc.Claim]
	d.mu.Unlock()
	if session == nil || session.podUID != loc.Sandbox.PodUID || (launcherID != "" && session.id != launcherID) {
		return nil
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.closed {
		return nil
	}
	select {
	case <-session.ready:
		return session
	default:
		return nil
	}
}

func (r *Runtime) relaunchFinding(ctx context.Context, plan runtime.RelaunchStopPlan) (runtime.RelaunchStopFinding, error) {
	obs, err := r.Probe(ctx, plan.Data().Target)
	kind := runtime.RelaunchStopUnresolved
	if err == nil && endsProcess(obs.Kind) {
		kind = runtime.RelaunchStopEnded
	}
	return runtime.RelaunchStopFinding{Kind: kind, Observation: obs}, err
}

func (r *Runtime) ContinueRelaunchStop(ctx context.Context, plan runtime.RelaunchStopPlan, maySend bool) (runtime.RelaunchStopFinding, error) {
	unresolved := runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopUnresolved}
	if err := plan.Validate(); err != nil {
		return unresolved, err
	}
	data := plan.Data()
	if err := r.checkLocator(data.Target); err != nil {
		return unresolved, err
	}
	finding, err := r.relaunchFinding(ctx, plan)
	if err != nil || finding.Kind == runtime.RelaunchStopEnded || !maySend {
		return finding, err
	}
	if data.DispatchID == "" || data.DispatchSequence == 0 {
		return unresolved, errors.New("relaunch stop has no durable dispatch identity")
	}
	bounded, cancel := context.WithTimeout(ctx, data.RequestWait)
	defer cancel()
	unlockPod, err := r.lockPod(bounded, data.Target.Sandbox.Name)
	if err != nil {
		return unresolved, err
	}
	defer unlockPod()
	unlockStop, err := r.launchers.stopTurn(bounded, data.Target.Claim, data.Target.Sandbox.PodUID)
	if err != nil {
		return unresolved, err
	}
	defer unlockStop()
	finding, err = r.relaunchFinding(bounded, plan)
	if err != nil || finding.Kind == runtime.RelaunchStopEnded {
		return finding, err
	}
	if data.PodSuspension {
		return r.continueRelaunchPodStop(bounded, plan)
	}
	session := r.launchers.originalSession(data.Target, data.LauncherID)
	if session == nil {
		if data.MayReplacePod {
			return podStopProposal(plan)
		}
		return runtime.FirstDispatchNotSent(plan, runtime.ErrLauncherNotConnected), runtime.ErrLauncherNotConnected
	}
	// A changed launcher is not evidence that the old command returned, even if it reports the
	// same generation. In particular it must not receive an old frame prepared without its ID.
	if data.LauncherID == "" || session.id != data.LauncherID {
		return unresolved, errors.New("the original launcher identity is not available")
	}
	began := false
	answer, _, sendErr := r.launchers.requestSessionWrite(bounded, session, data.LauncherStop, data.LauncherStop.ID, &began)
	if !began && sendErr != nil {
		return runtime.FirstDispatchNotSent(plan, sendErr), sendErr
	}
	finding, probeErr := r.relaunchFinding(bounded, plan)
	if finding.Kind == runtime.RelaunchStopEnded {
		return finding, nil
	}
	if sendErr != nil {
		return finding, errors.Join(sendErr, probeErr)
	}
	result, ok := answer.(shimwire.LauncherStopResult)
	if !ok {
		return finding, fmt.Errorf("relaunch stop: launcher answered %T", answer)
	}
	if result.OK {
		return finding, probeErr
	}
	// The next authenticated state from this same manager follows serve's queued-stop drain.
	// No other stop sender may select a successor connection while this turn is held.
	session.close()
	fresh, drainErr := r.launchers.await(bounded, data.Target.Claim, data.Target.Sandbox.PodUID)
	if drainErr != nil || fresh == session || fresh.id != data.LauncherID {
		return finding, fmt.Errorf("relaunch stop was negative; handler completion is uncorrelated: %v", errors.Join(drainErr, probeErr))
	}
	finding, probeErr = r.relaunchFinding(bounded, plan)
	if finding.Kind == runtime.RelaunchStopEnded {
		return finding, nil
	}
	state, connected := r.launchers.state(data.Target.Claim, data.Target.Sandbox.PodUID)
	if probeErr == nil && connected && state.Child != nil && state.Child.Generation == data.Generation {
		if data.MayReplacePod {
			return podStopProposal(plan)
		}
		finding.Kind = runtime.RelaunchStopOutlived
		return finding, runtime.ErrProcessOutlivedStop
	}
	return finding, probeErr
}

func podStopProposal(plan runtime.RelaunchStopPlan) (runtime.RelaunchStopFinding, error) {
	next, err := plan.WithPodSuspension()
	if err != nil {
		return runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopUnresolved}, err
	}
	return runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopNeedsPodSuspension, NextPlan: &next}, nil
}

func (r *Runtime) continueRelaunchPodStop(ctx context.Context, plan runtime.RelaunchStopPlan) (runtime.RelaunchStopFinding, error) {
	data := plan.Data()
	unresolved := runtime.RelaunchStopFinding{Kind: runtime.RelaunchStopUnresolved}
	s, err := r.readSandbox(ctx, data.Target.Sandbox.Name)
	if err != nil {
		return unresolved, err
	}
	if s == nil || string(s.UID) != data.SandboxUID {
		return r.relaunchFinding(ctx, plan)
	}
	pod, err := r.kube.CoreV1().Pods(r.namespace).Get(ctx, s.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || (err == nil && (!ownedBy(pod, s.UID) || string(pod.UID) != data.Target.Sandbox.PodUID)) {
		return r.relaunchFinding(ctx, plan)
	}
	if err != nil {
		return unresolved, err
	}
	if s.mode() != modeSuspended {
		if r.livePod(s, pod) {
			s, err = r.suspendDisplacing(ctx, s, pod, launchReplacement)
		} else {
			s, err = r.suspendRecordingEnd(ctx, s, pod)
		}
		if err != nil {
			return unresolved, err
		}
	}
	if _, err := r.awaitPodGone(ctx, s, true); err != nil {
		return unresolved, err
	}
	return r.relaunchFinding(ctx, plan)
}
