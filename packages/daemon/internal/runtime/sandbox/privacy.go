package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// podMakingGate is held through each create or Running patch, never through the pod's boot.
// Confirmation takes the same lock exclusively before its authoritative API census.
func (r *Runtime) podMakingGate(ctx context.Context, want privacy.Login) (func(), error) {
	if r.placementLock != nil {
		r.placementLock.RLock()
	}
	release := func() {
		if r.placementLock != nil {
			r.placementLock.RUnlock()
		}
	}
	if r.privacy == nil {
		return release, nil
	}
	if _, err := r.readiness(ctx); err != nil {
		release()
		return func() {}, err
	}
	decision := r.privacy.Login(r.privacy.Current())
	if decision.Reason != "" || want != privacy.LoginNone && decision.Login != want {
		release()
		return func() {}, errors.New("privacy: pod login readiness changed before create")
	}
	return release, nil
}

func (r *Runtime) PlacementDrift(issue, podUID string) runtime.DriftReasons {
	if r.privacy == nil {
		return nil
	}
	read := r.privacy.Current()
	if read.Err != nil {
		return nil
	}
	uid, readable := r.IssuePod(issue)
	if !readable || uid == "" || uid != podUID {
		return nil
	}
	name, err := issueSandboxName(r.project, issue)
	if err != nil {
		return nil
	}
	pod := r.storedPod(name)
	if pod == nil || string(pod.UID) != podUID {
		return nil
	}
	actual := podSessionLogin(&pod.Spec)
	old := oldLogin(read.Privacy)
	if old == privacy.LoginUnknown {
		return nil
	}
	if actual == old || actual == privacy.LoginUnknown {
		return runtime.DriftReasons{{Kind: runtime.DriftLogin, Text: "the pod's session login no longer permits new project work; push before its update round replaces it"}}
	}
	r.launchers.mu.Lock()
	defer r.launchers.mu.Unlock()
	for _, session := range r.launchers.sessions {
		if session.podUID == podUID && (actual == privacy.LoginPrivate && !session.holdsPrivateWork ||
			actual == privacy.LoginPublic && read.Privacy.PublicSince != nil && !session.discardsCancelledReadiness) {
			return runtime.DriftReasons{{Kind: runtime.DriftLogin, Text: "the pod's launcher cannot enforce login readiness; push before its update round replaces it"}}
		}
	}
	return nil
}

func oldLogin(p dispatch.Privacy) privacy.Login {
	switch p.State {
	case dispatch.PrivacyClosing, dispatch.PrivacyPrivate:
		return privacy.LoginPublic
	case dispatch.PrivacyPublic:
		return privacy.LoginPrivate
	default:
		return privacy.LoginUnknown
	}
}

func (r *Runtime) readiness(ctx context.Context) (dispatch.Privacy, error) {
	if r.privacy == nil {
		return dispatch.Privacy{State: dispatch.PrivacyPublic}, nil
	}
	read := r.privacy.Fresh(ctx)
	decision := r.privacy.Login(read)
	if decision.Reason != "" {
		return dispatch.Privacy{}, fmt.Errorf("privacy: start held: %s", decision.Reason)
	}
	if decision.Login == privacy.LoginPrivate && r.privateSessionDSNClass == "" {
		return dispatch.Privacy{}, errors.New("privacy: no private session login is configured")
	}
	return read.Privacy, nil
}

func (r *Runtime) startReadiness(command shimwire.LauncherStart) error {
	if r.privacy == nil {
		return nil
	}
	read := r.privacy.Current()
	p := read.Privacy
	if decision := r.privacy.Login(read); decision.Reason != "" {
		return errors.New("privacy: start readiness was cancelled")
	}
	if p.State == dispatch.PrivacyClosing || p.State == dispatch.PrivacyPrivate {
		want := command.PrivateReadiness
		if command.PublicReadiness != nil || want == nil || !p.PrivateReady() || want.State != string(p.State) || !sameEpoch(want.ClosingSince, p.ClosingSince) {
			return errors.New("privacy: private start readiness was cancelled")
		}
	} else if command.PrivateReadiness != nil || !p.PublicReady() || !sameEpoch(command.PublicReadiness, p.PublicSince) {
		return errors.New("privacy: return start readiness was cancelled")
	}
	return nil
}

func sameEpoch(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func (r *Runtime) launchWithReadiness(ctx context.Context, command shimwire.LauncherStart, send func(context.Context) error) error {
	if r.privacy == nil {
		return send(ctx)
	}
	starting, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			changed := r.privacy.Changed()
			if r.startReadiness(command) != nil {
				cancel()
				return
			}
			select {
			case <-starting.Done():
				return
			case <-changed:
			}
		}
	}()
	err := r.startReadiness(command)
	if err == nil {
		err = send(starting)
	}
	cancel()
	<-done
	if err == nil {
		err = r.startReadiness(command)
	}
	return err
}

func (r *Runtime) placementWait(spec runtime.SpawnSpec, name, reason string) error {
	if pod := r.storedPod(name); pod != nil {
		return &runtime.AwaitingPodRound{Pod: r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation), Reason: reason}
	}
	return fmt.Errorf("%w: %s", runtime.ErrAwaitingPodRound, reason)
}

func privateSpec(spec runtime.SpawnSpec) runtime.SpawnSpec {
	spec.Secrets = maps.Clone(spec.Secrets)
	delete(spec.Secrets, "ENVOY_TOKEN")
	delete(spec.Secrets, "ENVOY_TOKEN_FILE")
	spec.Env = maps.Clone(spec.Env)
	delete(spec.Env, "ENVOY_TOKEN")
	delete(spec.Env, "ENVOY_TOKEN_FILE")
	return spec
}

// Active issue pods are exclusively their rounds': no clock or failed workspace read deletes one.
func (r *Runtime) DrainPlacement(ctx context.Context) error {
	if r.privacy == nil || r.privacy.Current().Err != nil {
		return nil
	}
	list, err := r.sandboxClient().List(ctx, metav1.ListOptions{LabelSelector: labelProject + "=" + r.project})
	if err != nil {
		return err
	}
	var errs []error
	for i := range list.Items {
		u := &list.Items[i]
		if u.GetDeletionTimestamp() != nil {
			continue
		}
		if err := r.drainPlacementSandbox(ctx, u); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (r *Runtime) drainPlacementSandbox(ctx context.Context, u *unstructured.Unstructured) error {
	release, err := r.lockPod(ctx, u.GetName())
	if err != nil {
		return err
	}
	defer release()
	s, err := r.readSandbox(ctx, u.GetName())
	if err != nil || s == nil || r.privacy == nil {
		return err
	}
	read := r.privacy.Current()
	if read.Err != nil {
		return read.Err
	}
	login := podSessionLogin(&s.Spec.PodTemplate.Spec)
	if login == privacy.LoginUnknown {
		return fmt.Errorf("privacy: sandbox %s has unknown session login", s.Name)
	}
	if login != oldLogin(read.Privacy) {
		return nil
	}
	labels := s.Labels
	issue := labels[labelIssue]
	if issue != "" && labels[labelCache] == "" && labels[labelProbe] == "" {
		if s.mode() != modeSuspended {
			return nil
		}
		// A released kept disk already passed the release's real workspace check. Any other
		// kept disk with no live launcher is unknown and remains intact.
		kept := ownsKeptVolume(s)
		released := kept && s.UID != "" && s.Annotations[secretsReleasedAnnotation] == string(s.UID)
		if (r.storedPod(s.Name) != nil || kept) && !released {
			heads, err := r.store.MergedHeads(ctx, r.project, issue)
			if err != nil {
				return fmt.Errorf("privacy: read the merged heads of %s before its workspace: %w", issue, err)
			}
			work, err := r.PodWorkspaceWork(ctx, issue, true, heads)
			if err != nil || work.HoldsWork() {
				return err
			}
		}
	}
	pod := r.storedPod(s.Name)
	if s.mode() != modeSuspended {
		if _, err := r.suspendDisplacing(ctx, s, pod, roundReplacement); err != nil {
			return err
		}
	}
	if _, err := r.awaitPodGone(ctx, s, false); err != nil {
		return err
	}
	return r.deleteStoredSandbox(ctx, s.Name)
}

// Terminating Sandboxes and pods, and probe pods, remain writers until the API removes them.
func (r *Runtime) PlacementEmpty(ctx context.Context, private bool, confirm func(context.Context) error) (bool, error) {
	if r.placementLock != nil {
		r.placementLock.Lock()
		defer r.placementLock.Unlock()
	}
	selector := metav1.ListOptions{LabelSelector: labelProject + "=" + r.project}
	sandboxes, err := r.sandboxClient().List(ctx, selector)
	if err != nil {
		return false, err
	}
	pods, err := r.kube.CoreV1().Pods(r.namespace).List(ctx, selector)
	if err != nil {
		return false, err
	}
	want := privacy.LoginPublic
	if private {
		want = privacy.LoginPrivate
	}
	for i := range sandboxes.Items {
		u := &sandboxes.Items[i]
		s, err := decodeSandbox(u)
		if err != nil {
			return false, err
		}
		if login := podSessionLogin(&s.Spec.PodTemplate.Spec); login == want || login == privacy.LoginUnknown {
			return false, nil
		}
	}
	for i := range pods.Items {
		pod := &pods.Items[i]
		if login := podSessionLogin(&pod.Spec); login == want || login == privacy.LoginUnknown {
			return false, nil
		}
	}
	return true, confirm(ctx)
}
