package sandbox

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) StartupPodFailed(ctx context.Context, issue, uid string) (bool, error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return false, err
	}
	_, pod, err := r.failedStartupPod(ctx, name, issue, uid)
	return pod != nil, err
}

func (r *Runtime) failedStartupPod(ctx context.Context, name, issue, uid string) (*sandbox, *corev1.Pod, error) {
	s, err := r.readSandbox(ctx, name)
	if err != nil || s == nil || s.UID == "" || s.mode() != modeRunning || s.DeletionTimestamp != nil ||
		s.Labels[labelProject] != r.project || s.Labels[labelIssue] != labelValue(issue) {
		return nil, nil, err
	}
	pod, err := r.apiPod(ctx, name)
	if err != nil || uid == "" || !ownedBy(pod, s.UID) || string(pod.UID) != uid || pod.DeletionTimestamp != nil || terminal(pod) ||
		pod.Labels[labelProject] != r.project || pod.Labels[labelIssue] != labelValue(issue) {
		return nil, nil, err
	}
	if key, ok := podIssue(pod); !ok || key != issue {
		return nil, nil, nil
	}
	status := containerStatus(pod, runtime.IssuePodContainer)
	if status != nil && status.Ready {
		return nil, nil, runtime.ErrStartupPodRecovered
	}
	otherPodConnected := false
	for _, session := range r.launchers.Sessions() {
		if session.PodUID == uid {
			return nil, nil, runtime.ErrStartupPodRecovered
		}
		otherPodConnected = otherPodConnected || session.Issue == issue
	}
	if otherPodConnected {
		return nil, nil, nil
	}
	if status == nil || status.State.Waiting == nil || status.State.Waiting.Reason != "CrashLoopBackOff" {
		return nil, nil, nil
	}
	if last := status.LastTerminationState.Terminated; last == nil || last.Reason != "StartError" || last.ExitCode != 128 {
		return nil, nil, nil
	}
	if len(builtRoles(pod.Spec)) == 0 {
		return nil, nil, nil
	}
	return s, pod, nil
}

func (r *Runtime) ReplaceStartupPod(ctx context.Context, issue, uid string, repo ghrepo.Repository, due func(context.Context) error) error {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return err
	}
	release, err := r.lockPod(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	s, pod, err := r.failedStartupPod(ctx, name, issue, uid)
	if err != nil {
		return err
	}
	if pod == nil {
		return fmt.Errorf("pod %s of %s no longer has the recorded startup failure: %w", uid, issue, runtime.ErrTaskPodHeld)
	}
	if err := r.checkScopedDisk(s); err != nil {
		return err
	}
	return r.replaceRunningPod(ctx, s, pod, repo, "", func(ctx context.Context) error {
		if err := due(ctx); err != nil {
			return err
		}
		current, checked, err := r.failedStartupPod(ctx, name, issue, uid)
		if err != nil {
			return err
		}
		if checked == nil || current.UID != s.UID || !sameJudgedSandbox(s, current) || !sameJudgedPod(pod, checked) {
			return runtime.ErrTaskPodHeld
		}
		return r.releaseHolds("replace the failed startup pod of " + issue)
	})
}
