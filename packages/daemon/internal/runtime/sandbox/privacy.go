package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Namespace is the namespace every locator and object of this runtime belongs to.
func (r *Runtime) Namespace() string { return r.namespace }

// HasIssue includes a released kept volume: it still belongs to this placement and must not be
// bypassed by a launch in the other namespace. A pending delete is absent only after our own
// foreground delete has completed, as recorded by storedTaken.
func (r *Runtime) HasIssue(issue string) (bool, error) {
	name, err := issueSandboxName(r.project, issue)
	if err != nil {
		return false, err
	}
	return r.HasSandbox(name)
}

func (r *Runtime) HasSandbox(name string) (bool, error) {
	u, took, held, err := r.storedTaken(name)
	return u != nil && !(held && took.uid == u.GetUID() && !took.released), err
}

func (r *Runtime) wrongPlacement() bool {
	if r.privacy == nil {
		return r.privatePlacement
	}
	p := r.privacy.Last().Privacy
	switch p.State {
	case dispatch.PrivacyPublic:
		return r.privatePlacement
	case dispatch.PrivacyClosing, dispatch.PrivacyPrivate:
		return !r.privatePlacement
	}
	return false
}

// podMakingGate is held through each create or Running patch, never through the pod's boot.
// Confirmation takes the same lock exclusively before its authoritative API census.
func (r *Runtime) podMakingGate(ctx context.Context) (func(), error) {
	if r.placementLock != nil {
		r.placementLock.RLock()
	}
	release := func() {
		if r.placementLock != nil {
			r.placementLock.RUnlock()
		}
	}
	if r.privacy == nil {
		if !r.privatePlacement {
			return release, nil
		}
		release()
		return func() {}, errors.New("privacy: no state permits a private pod")
	}
	if reason := r.privacy.PlacementHold(ctx); reason != "" {
		release()
		return func() {}, fmt.Errorf("privacy: pod held: %s", reason)
	}
	if r.wrongPlacement() {
		release()
		return func() {}, errors.New("privacy: pod held in the wrong placement")
	}
	return release, nil
}

// PlacementDrift adds the daemon-decided transition beside repository drift. Only the pod the
// caller read contributes a reason, including a suspended pod still named by the API.
func (r *Runtime) PlacementDrift(issue, podUID string) runtime.DriftReasons {
	pod, read := r.IssuePod(issue)
	if !read || pod == "" || pod != podUID {
		return nil
	}
	if r.wrongPlacement() {
		return runtime.DriftReasons{{Kind: runtime.DriftPlacement, Text: "the project's state requires the other placement; push the workspace before its Sandbox is deleted"}}
	}
	if r.privacy != nil && (r.privatePlacement || r.privacy.Last().Privacy.PublicSince != nil) {
		r.launchers.mu.Lock()
		defer r.launchers.mu.Unlock()
		for _, session := range r.launchers.sessions {
			if session.podUID == podUID && (r.privatePlacement && !session.holdsPrivateWork || !r.privatePlacement && !session.discardsCancelledReadiness) {
				return runtime.DriftReasons{{Kind: runtime.DriftPlacement, Text: "the pod's launcher cannot enforce this placement's readiness; push before its update round replaces it"}}
			}
		}
	}
	return nil
}

// readiness reads once before the launch and once at the last send boundary. An epoch is never
// silently replaced by another: the entire start must be retried under its new state.
func (r *Runtime) readiness(ctx context.Context) (dispatch.Privacy, error) {
	if r.privacy == nil {
		if r.privatePlacement {
			return dispatch.Privacy{}, errors.New("privacy: private state unread")
		}
		return dispatch.Privacy{State: dispatch.PrivacyPublic}, nil
	}
	if reason := r.privacy.PlacementHold(ctx); reason != "" {
		return dispatch.Privacy{}, fmt.Errorf("privacy: start held: %s", reason)
	}
	if r.wrongPlacement() {
		return dispatch.Privacy{}, errors.New("privacy: start held in the wrong placement")
	}
	return r.privacy.Last().Privacy, nil
}

func (r *Runtime) startReadiness(command shimwire.LauncherStart) error {
	if r.privacy == nil {
		return nil
	}
	read := r.privacy.Current()
	p := read.Privacy
	if read.Err != nil || r.wrongPlacement() {
		return errors.New("privacy: start readiness was cancelled")
	}
	if r.privatePlacement {
		want := command.PrivateReadiness
		if want == nil || !p.PrivateReady() || want.State != string(p.State) || !sameEpoch(want.ClosingSince, p.ClosingSince) {
			return errors.New("privacy: private start readiness was cancelled")
		}
	} else if !p.PublicReady() || !sameEpoch(command.PublicReadiness, p.PublicSince) {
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

// admitsRepository is the privacy gate's start rule for a role's start in a pod of issue
// (privacy.Gate.AdmitsClaim), which the launcher start asks before it sends LauncherStart: a
// start into a pod that already runs creates no pod, so the placement router's check of the create
// does not reach it. A runtime with no gate holds nothing for it.
func (r *Runtime) admitsRepository(ctx context.Context, issue string, token claim.Token) error {
	if r.privacy == nil {
		return nil
	}
	if reason := r.privacy.AdmitsClaim(ctx, issue, string(token)); reason != "" {
		return fmt.Errorf("privacy: start held: %s", reason)
	}
	return nil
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
	err := send(starting)
	cancel()
	<-done
	if err == nil {
		err = r.startReadiness(command)
	}
	return err
}

// PrivateOptions keeps the full private pod block, but never any public sink's credentials.
// Cache volumes and the cache service remain; only the shared bucket and its public account go.
func PrivateOptions(public Options, namespace string, pod Pod) Options {
	o := public
	o.Namespace, o.Pod, o.PrivatePlacement = namespace, pod, true
	o.SessionStore = ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "SESSION_DSN"}
	o.RepositoryCache.Bucket, o.RepositoryCache.ServiceAccount = "", ""
	o.Dispatch.Transition = ""
	o.ControllerSlackChannels, o.ExperimentVariants, o.NATSUser = nil, nil, ""
	o.LaunchSecrets = slices.DeleteFunc(slices.Clone(o.LaunchSecrets), sharedSecret)
	o.ProvidersSecrets = slices.DeleteFunc(slices.Clone(o.ProvidersSecrets), sharedSecret)
	o.ProviderKeys = maps.Clone(o.ProviderKeys)
	for name := range o.ProviderKeys {
		if sharedSecret(name) {
			delete(o.ProviderKeys, name)
		}
	}
	o.Pod.Env = maps.Clone(o.Pod.Env)
	for name := range o.Pod.Env {
		if sharedVariable(name) {
			delete(o.Pod.Env, name)
		}
	}
	return o
}

func sharedSecret(name string) bool { return name == "ENVOY_TOKEN" || name == "NATS_NKEY_SEED" }
func sharedVariable(name string) bool {
	return sharedSecret(name) || name == "ENVOY_TOKEN_FILE" || name == "NATS_NKEY_SEED_FILE" || name == "OTEL_RESOURCE_ATTRIBUTES" || name == "LEGION_SLACK_CHANNELS"
}

func (r *Runtime) placementWait(spec runtime.SpawnSpec, name, reason string) error {
	if pod := r.storedPod(name); pod != nil {
		return &runtime.AwaitingPodRound{Pod: r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation), Reason: reason}
	}
	return fmt.Errorf("%w: %s", runtime.ErrAwaitingPodRound, reason)
}

func privateSpec(spec runtime.SpawnSpec) runtime.SpawnSpec {
	spec.Secrets = maps.Clone(spec.Secrets)
	for name := range spec.Secrets {
		if sharedSecret(name) {
			delete(spec.Secrets, name)
		}
	}
	spec.Env = maps.Clone(spec.Env)
	for name := range spec.Env {
		if sharedVariable(name) {
			delete(spec.Env, name)
		}
	}
	if spec.Prompt.PrivateAddressing != "" {
		spec.Prompt.Addressing = spec.Prompt.PrivateAddressing
	}
	return privateExperimentSpec(spec)
}

// privateExperimentSpec enforces the final placement, not just the state the daemon read while
// resolving arms. The router may select private after that read, so an earlier public spec must
// lose both a forbidden arm's overlays and its own instructions before any prompt is rendered.
func privateExperimentSpec(spec runtime.SpawnSpec) runtime.SpawnSpec {
	metadata := func(variant runtime.Variant) (runtime.VariantPrivacy, bool) {
		for _, entry := range spec.VariantPrivacy {
			if entry.Experiment == variant.Experiment && entry.Name == variant.Name {
				return entry, true
			}
		}
		return runtime.VariantPrivacy{}, false
	}
	forbidden := func(variant runtime.Variant) bool {
		if len(variant.ConfigFiles) == 0 {
			return false
		}
		entry, known := metadata(variant)
		return !known || !entry.Safe
	}
	if !slices.ContainsFunc(spec.Variants, forbidden) {
		return spec
	}
	// A spec with overlays but no association cannot prove which instructions are safe.
	// Daemon launches carry the association, preserving every instructions-only arm.
	missingAssociation := slices.ContainsFunc(spec.Variants, func(variant runtime.Variant) bool {
		_, known := metadata(variant)
		return len(variant.ConfigFiles) > 0 && !known
	})
	if missingAssociation {
		spec.Prompt.VariantInstructionsPaths = nil
	} else {
		blocked := func(path string) bool {
			for _, entry := range spec.VariantPrivacy {
				if !entry.Safe && entry.InstructionsPath == path {
					return true
				}
			}
			return false
		}
		if slices.ContainsFunc(spec.Prompt.VariantInstructionsPaths, blocked) {
			spec.Prompt.VariantInstructionsPaths = slices.DeleteFunc(slices.Clone(spec.Prompt.VariantInstructionsPaths), blocked)
		}
	}
	spec.Variants = slices.DeleteFunc(slices.Clone(spec.Variants), forbidden)
	return spec
}

// DrainPlacement ends non-workspace pods and released disks in a placement no longer selected.
// Active issue pods are exclusively their rounds': no clock or failed workspace read deletes one.
func (r *Runtime) DrainPlacement(ctx context.Context) error {
	if !r.wrongPlacement() {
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
	if err != nil || s == nil || !r.wrongPlacement() {
		return err
	}
	labels := s.Labels
	issue := labels[labelIssue]
	if issue != "" && labels[labelCache] == "" && labels[labelProbe] == "" {
		if s.mode() != modeSuspended {
			return nil
		}
		// A released kept disk already passed the release's real workspace check. Any other
		// kept disk with no live launcher is unknown and remains intact.
		if (r.storedPod(s.Name) != nil || ownsKeptVolume(s)) && !releasedKept(u) {
			work, err := r.PodWorkspaceWork(ctx, issue, true)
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

// PlacementEmpty runs confirm only with the create lock exclusive and both API lists empty.
// Terminating Sandboxes and pods, and probe pods, remain writers until the API removes them.
func (r *Runtime) PlacementEmpty(ctx context.Context, private bool, confirm func(context.Context) error) (bool, error) {
	if private != r.privatePlacement {
		return true, confirm(ctx)
	}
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
	if len(sandboxes.Items) != 0 || len(pods.Items) != 0 {
		return false, nil
	}
	return true, confirm(ctx)
}
