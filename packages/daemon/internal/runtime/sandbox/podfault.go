package sandbox

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) podFault(l *launch, s *sandbox, pod *corev1.Pod, lacks string) string {
	if lacks != "" {
		return "it was built without " + lacks
	}
	if from, named := fetchRepository(pod); named && !l.spec.Repository.IsZero() && !r.renames.Same(from.String(), l.spec.Repository.String()) {
		return "its workspace is a clone of " + from.String() + ", and the issue's repository is now " + l.spec.Repository.String()
	}
	if gap := r.codexPodGap(*l, s, pod); gap != "" {
		return gap
	}
	if gap := r.reviewCommitsGap(*l, s); gap != "" {
		return gap
	}
	if _, moved := r.movedSessionStore(pod); moved {
		return "it uses a different session store"
	}
	if kept, readable := r.keptBy(s, string(pod.UID), *l); readable {
		if missing := r.credentialGap(*l, kept.trades); missing != "" {
			return "it carries no exchange identity and " + missing
		}
	}
	return ""
}

func (r *Runtime) credentialGap(l launch, trades bool) string {
	switch {
	case r.dispatchAwaitsPodRound(trades):
		return "dispatch_token_transition_file is not set"
	case r.listenerAwaitsPodRound(trades):
		return "envoy_token_file is not set, so its role would hold no credential for the Envoy listener"
	case r.captureSessionEvidence && !trades && l.runsOMP():
		return "capture_session_evidence needs a named Oh My Pi session"
	}
	return ""
}

func (r *Runtime) newPodGap(l launch) error {
	if l.runsCodex() {
		if _, err := r.codexInputs(l); err != nil {
			return err
		}
	}
	if missing := r.credentialGap(l, r.tradesIn(nil, l.spec.Role)); missing != "" {
		return errors.New("this daemon's configuration gives a pod no exchange identity, and " + missing)
	}
	return nil
}

func (r *Runtime) takePod(ctx context.Context, l launch, pod *corev1.Pod, fault string) ([]string, error) {
	if err := r.newPodGap(l); err != nil {
		return nil, fmt.Errorf("launch %s: pod %s cannot run %s (%s), and a new pod could not either: %w", l.spec.Claim, pod.Name, l.spec.Role, fault, err)
	}
	var taking runtime.PodTaking
	if r.startTakesPod != nil {
		taking = r.startTakesPod(l.spec.Claim, string(pod.UID))
	}
	waits := func(why string) error {
		return fmt.Errorf("launch %s: %w", l.spec.Claim, &runtime.AwaitingPodRound{
			Pod:    r.locatorFor(l.spec.Claim, l.spec.Role, pod.UID, l.spec.Generation),
			Reason: fmt.Sprintf("pod %s cannot run %s (%s), and the start waits to replace it: %s", pod.Name, l.spec.Role, fault, why),
		})
	}
	if l.slotsUnread != nil {
		return nil, waits("the roles that a new pod has to hold cannot be read: " + l.slotsUnread.Error())
	}
	if err := r.IssueRepositoryCacheWait(l.spec.Issue, l.spec.Repository); err != nil {
		return nil, waits(errors.Join(err, r.EnsureRepositoryCache(ctx, l.spec.Repository)).Error())
	}
	if taking.Held != "" {
		return nil, waits(taking.Held)
	}
	if err := r.CheckIssueRepositoryCache(ctx, l.spec.Issue, l.spec.Repository); err != nil {
		return nil, waits(err.Error())
	}
	return taking.Ends, nil
}
