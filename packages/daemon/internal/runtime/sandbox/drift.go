package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.IssuePodReplacer        = (*Runtime)(nil)
	_ runtime.CheckedIssuePodReplacer = (*Runtime)(nil)
	_ runtime.IssuePodEvicter         = (*Runtime)(nil)
	_ runtime.ActReader               = (*Runtime)(nil)
	_ runtime.PlanSlotsDrift          = (*Runtime)(nil)
)

func roundCovers(kind podKind) bool {
	_, controller := kind.(controllerPod)
	return !controller
}

const podShapeAnnotation = "legion.dev/pod-shape"

type podShapeRecord struct {
	Image     string                      `json:"image"`
	Resources corev1.ResourceRequirements `json:"resources"`
	Volumes   []corev1.Volume             `json:"volumes,omitempty"`
	Mounts    []corev1.VolumeMount        `json:"mounts,omitempty"`
	Disk      string                      `json:"disk"`
	Sandbox   *sandboxShape               `json:"sandbox,omitempty"`
}

type sandboxShape struct {
	RuntimeClass  string                `json:"runtime_class"`
	DefaultMemory int                   `json:"default_memory"`
	ComputeClass  string                `json:"compute_class"`
	StorageClass  string                `json:"storage_class,omitempty"`
	KeepVolume    bool                  `json:"keep_volume,omitempty"`
	Metadata      *sandboxMetadataShape `json:"metadata,omitempty"`
}

type sandboxMetadataShape struct {
	WorkloadPool     string          `json:"workload_pool"`
	IdentityProvider string          `json:"identity_provider"`
	ServiceAccount   string          `json:"service_account,omitempty"`
	LauncherEnv      []corev1.EnvVar `json:"launcher_env,omitempty"`
}

func podShape(r *Runtime, kind podKind, microVM *MicroVM, virtual bool) string {
	var where *sandboxShape
	if microVM != nil {
		where = &sandboxShape{
			RuntimeClass: microVM.RuntimeClass, DefaultMemory: microVM.DefaultMemory,
			ComputeClass: microVM.ComputeClass, StorageClass: microVMDiskClass(kind, microVM), KeepVolume: keptVolume(kind, microVM, virtual),
		}
		if endpoint := metadataEndpointForPod(r, kind, microVM); endpoint != nil {
			where.Metadata = &sandboxMetadataShape{
				WorkloadPool: endpoint.WorkloadPool, IdentityProvider: endpoint.IdentityProvider,
				ServiceAccount: endpoint.ServiceAccount,
				LauncherEnv:    r.appendLauncherMetadataEnv(nil),
			}
		}
	}
	encoded, err := json.Marshal(podShapeRecord{
		Image:     r.image,
		Resources: kind.resources(r),
		Volumes:   r.pod.Volumes,
		Mounts:    r.pod.VolumeMounts,
		Disk:      r.volumeSize.String(),
		Sandbox:   where,
	})
	if err != nil {
		r.log.Error("sandbox runtime: the pod shape cannot be encoded; pods will be compared by image alone", "error", err)
		return ""
	}
	return string(encoded)
}

type podShapeKey struct {
	kind    podKind
	sandbox SandboxType
	virtual bool
	scoped  bool
}

func podShapes(r *Runtime) map[podShapeKey]string {
	shapes := map[podShapeKey]string{
		{kind: issuePod{}, sandbox: SandboxGVisor}:      podShape(r, issuePod{}, nil, false),
		{kind: controllerPod{}, sandbox: SandboxGVisor}: podShape(r, controllerPod{}, nil, false),
	}
	if microVM := r.sandboxConfig.MicroVM; microVM != nil {
		shapes[podShapeKey{kind: issuePod{}, sandbox: SandboxMicroVM}] = podShape(r, issuePod{}, microVM, false)
		shapes[podShapeKey{kind: issuePod{}, sandbox: SandboxMicroVM, virtual: true}] = podShape(r, issuePod{}, microVM, true)
		shapes[podShapeKey{kind: issuePod{}, sandbox: SandboxMicroVM, scoped: true}] = podShape(r, issuePod{}, microVM.retainingVolume(), false)
		if r.sandboxConfig.Controller() == SandboxMicroVM {
			shapes[podShapeKey{kind: controllerPod{}, sandbox: SandboxMicroVM}] = podShape(r, controllerPod{}, microVM, false)
		}
	}
	return shapes
}

func (l launch) shapeKey() podShapeKey {
	if l.microVM != nil {
		return podShapeKey{kind: l.kind, sandbox: SandboxMicroVM, virtual: l.virtual != nil, scoped: l.spec.KeepIssueVolume}
	}
	return podShapeKey{kind: l.kind, sandbox: SandboxGVisor}
}

func (r *Runtime) storedShapeKey(s *sandbox, pod *corev1.Pod) podShapeKey {
	where := r.sandboxConfig.ofIssueLabel(s.Labels[labelIssue])
	return podShapeKey{
		kind: issuePod{}, sandbox: where,
		virtual: where == SandboxMicroVM && pod.Labels[labelWorkspace] == workspaceVirtual,
		scoped:  where == SandboxMicroVM && ownsScopedVolume(s),
	}
}

func (c SandboxConfig) ofIssueLabel(label string) SandboxType {
	issue := label
	if i := slices.IndexFunc(c.CanaryIssues, func(key string) bool { return labelValue(key) == label }); i >= 0 {
		issue = c.CanaryIssues[i]
	}
	return c.Of(issue)
}

func podShapeDrift(s *sandbox, want string) runtime.DriftReasons {
	held := s.Spec.PodTemplate.Metadata.Annotations[podShapeAnnotation]
	if held == want {
		return nil
	}
	var now podShapeRecord
	if err := json.Unmarshal([]byte(want), &now); err != nil {
		return nil
	}
	if held == "" {
		return templateImageDrift(s, now.Image)
	}
	var was podShapeRecord
	if err := json.Unmarshal([]byte(held), &was); err != nil {
		return runtime.DriftReasons{{Kind: runtime.DriftUnreadableShape, Text: fmt.Sprintf("its recorded shape %q cannot be read: %v", held, err)}}
	}
	var drifted runtime.DriftReasons
	named := func(kind runtime.DriftKind, inPod, handed any) {
		if equality.Semantic.DeepEqual(inPod, handed) {
			return
		}
		drifted = append(drifted, runtime.DriftReason{Kind: kind, Text: string(kind) + " " + shapeValue(inPod) + ", now " + shapeValue(handed)})
	}
	if was.Image != now.Image {
		drifted = append(drifted, runtime.DriftReason{Kind: runtime.DriftImage, Text: "image " + was.Image + ", now " + now.Image})
	}
	named(runtime.DriftResources, was.Resources, now.Resources)
	named(runtime.DriftVolumes, was.Volumes, now.Volumes)
	named(runtime.DriftMounts, was.Mounts, now.Mounts)
	if !sameQuantity(was.Disk, now.Disk) {
		drifted = append(drifted, runtime.DriftReason{Kind: runtime.DriftDisk, Text: "disk " + was.Disk + ", now " + now.Disk})
	}
	named(runtime.DriftSandbox, was.Sandbox, now.Sandbox)
	return drifted
}

func shapeValue(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(encoded)
}

func sameQuantity(held, want string) bool {
	if held == want {
		return true
	}
	heldQuantity, heldErr := resource.ParseQuantity(held)
	wantQuantity, wantErr := resource.ParseQuantity(want)
	return heldErr == nil && wantErr == nil && heldQuantity.Cmp(wantQuantity) == 0
}

func templateImageDrift(s *sandbox, image string) runtime.DriftReasons {
	if other, drifted := imageOtherThan(&s.Spec.PodTemplate.Spec, image); drifted {
		return runtime.DriftReasons{{Kind: runtime.DriftImage, Text: "image " + other + ", now " + image}}
	}
	return nil
}

func (r *Runtime) shapeDrift(s *sandbox, key podShapeKey) runtime.DriftReasons {
	drifted := podShapeDrift(s, r.podShapes[key])
	if key.virtual && r.sandboxConfig.Virtual != nil &&
		s.Spec.PodTemplate.Metadata.Labels[r.sandboxConfig.Virtual.MetadataDenialLabel] != metadataDenied {
		drifted = append(drifted, runtime.DriftReason{Kind: runtime.DriftSandbox, Text: "the virtual workspace lacks the configured metadata denial label"})
	}
	return drifted
}

func podImageDrift(s *sandbox, want string) bool {
	held := s.Spec.PodTemplate.Metadata.Annotations[podShapeAnnotation]
	if held == want {
		return false
	}
	var now podShapeRecord
	if err := json.Unmarshal([]byte(want), &now); err != nil {
		return false
	}
	if held == "" {
		_, drifted := imageOtherThan(&s.Spec.PodTemplate.Spec, now.Image)
		return drifted
	}
	var was podShapeRecord
	if err := json.Unmarshal([]byte(held), &was); err != nil {
		return false
	}
	return was.Image != now.Image
}

func (r *Runtime) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	if err := k.Validate(); err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod drift: %w", err)
	}
	if k.Locator == nil {
		return nil, nil
	}
	if err := r.checkLocator(*k.Locator); err != nil {
		return nil, err
	}
	slot, _ := k.Locator.Claim.Slot()
	role := claim.Role(slot)
	if !roundCovers(podKindFor(role)) {
		return nil, nil
	}
	roles := []claim.Role{role}
	if base, ok := claim.NumberedAgentRole(string(slot), r.issueRoles); ok {
		roles = append(roles, base)
	}
	return r.drift(ctx, k.Locator.Sandbox.Name, k.Locator.Sandbox.PodUID, roles, string(k.Claim))
}

func (r *Runtime) IssuePodDrift(ctx context.Context, issue, podUID string, roles []claim.Role) (runtime.DriftReasons, error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod drift of %s: %w", issue, err)
	}
	return r.drift(ctx, name, podUID, roles, issue)
}

func (r *Runtime) drift(ctx context.Context, name, podUID string, roles []claim.Role, of string) (runtime.DriftReasons, error) {
	u, err := r.storedObject(name)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, err)
	}
	if u == nil {
		return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, runtime.ErrPodGone)
	}
	pod := r.storedPod(name)
	if !ownedBy(pod, u.GetUID()) || string(pod.UID) != podUID {
		return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, runtime.ErrPodGone)
	}
	marks := u.GetAnnotations()
	if mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode"); mode == modeSuspended {
		return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, runtime.ErrPodGone)
	}
	if decidedMarks(marks, podUID) {
		return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, runtime.ErrPodDecided)
	}
	s, err := decodeSandbox(u)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, err)
	}
	reasons, err := r.podDrift(ctx, s, pod, roles, of)
	if err != nil {
		return nil, err
	}
	unbound, err := r.launcherBinding(ctx, s, podUID, nil)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, err)
	}
	if unbound != "" {
		reasons = append(reasons, runtime.DriftReason{Kind: runtime.DriftLauncherBinding, Text: unbound})
	}
	return reasons, nil
}

func (r *Runtime) podDrift(ctx context.Context, s *sandbox, pod *corev1.Pod, roles []claim.Role, of string) (runtime.DriftReasons, error) {
	var drifted runtime.DriftReasons
	shape := r.storedShapeKey(s, pod)
	annotations := s.Spec.PodTemplate.Metadata.Annotations
	if annotations[podShapeAnnotation] != r.podShapes[shape] {
		drifted = append(drifted, r.shapeDrift(s, shape)...)
	}
	built := builtRoles(pod.Spec)
	lacking := lackedRoles(built, roles)
	drifted = append(drifted, rolesDrift(built, lacking)...)
	drifted = append(drifted, r.leakCheckDrift(recordedLeakChecker(annotations, s.Annotations, string(pod.UID)))...)
	if account, accountDrifted := accountDrift(pod, r.pod.ServiceAccount); accountDrifted {
		drifted = append(drifted, runtime.DriftReason{Kind: runtime.DriftAccount, Text: "account " + account + ", now " + serviceAccountOr(r.pod.ServiceAccount)})
	}
	contract := templateContract(annotations)
	narrowed := r.contracts.NarrowedGitHub(contract)
	repo, _ := fetchRepository(pod)
	owners := make(map[appauth.AppRole][]string, len(appauth.Roles))
	for _, app := range appauth.Roles {
		owners[app] = ghOwnerDirs(r.gitHubDirs(repo, []appauth.AppRole{app}))
	}
	var holders map[slotKey]slotHolder
	readHolders := func() (map[slotKey]slotHolder, error) {
		if holders != nil {
			return holders, nil
		}
		var issues []string
		if issue, provisioned := podIssue(pod); provisioned {
			issues = []string{issue}
		}
		read, err := r.slotHolders(ctx, issues)
		holders = read
		return read, err
	}
	for _, role := range roles {
		lacked := slices.Contains(lacking, role)
		facets := r.driftedFacets(pod, role, lacked)
		if !lacked {
			facet, err := r.slotGhOwnerDrift(ctx, pod, s.UID, role, narrowed, owners, readHolders)
			if err != nil {
				return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, err)
			}
			if facet.kind != "" {
				facets = append(facets, facet)
			}
		}
		for _, facet := range facets {
			drifted = drifted.Union(runtime.DriftReason{Kind: facet.kind, Text: facet.moved.String()})
		}
	}
	if floor, below := r.contracts.Below(contract); below {
		drifted = append(drifted, floor)
	}
	return drifted, nil
}

func (r *Runtime) PodRepository(_ context.Context, k runtime.Known) (string, error) {
	if err := k.Validate(); err != nil {
		return "", fmt.Errorf("sandbox runtime: pod repository: %w", err)
	}
	if k.Locator == nil {
		return "", nil
	}
	if err := r.checkLocator(*k.Locator); err != nil {
		return "", err
	}
	pod := r.storedPod(k.Locator.Sandbox.Name)
	if pod == nil || string(pod.UID) != k.Locator.Sandbox.PodUID {
		return "", nil
	}
	return fetchRepositoryName(pod), nil
}

func (r *Runtime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) (runtime.RoundMark, error) {
	if err := k.Validate(); err != nil {
		return 0, fmt.Errorf("sandbox runtime: replace pod: %w", err)
	}
	if k.Locator == nil {
		return runtime.PodGone, nil
	}
	if err := r.checkLocator(*k.Locator); err != nil {
		return 0, err
	}
	return r.replaceRoundPod(ctx, k.Locator.Sandbox.Name, k.Locator.Sandbox.PodUID, "", marking(due), "claim", string(k.Claim))
}

func (r *Runtime) ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) (runtime.RoundMark, error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return 0, fmt.Errorf("sandbox runtime: replace the pod of %s: %w", issue, err)
	}
	return r.replaceRoundPod(ctx, name, podUID, "", marking(due), "issue", issue)
}

func (r *Runtime) ReplaceCheckedIssuePod(ctx context.Context, issue, podUID string, op runtime.RoundOperation,
	apply func(context.Context, func() error, bool) error) (runtime.RoundMark, error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return 0, fmt.Errorf("sandbox runtime: replace the pod of %s: %w", issue, err)
	}
	return r.replaceRoundPod(ctx, name, podUID, op, apply, "issue", issue)
}

func marking(due func(context.Context) error) func(context.Context, func() error, bool) error {
	return func(ctx context.Context, mark func() error, _ bool) error {
		if err := due(ctx); err != nil {
			return err
		}
		return mark()
	}
}

func (r *Runtime) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return fmt.Errorf("sandbox runtime: read an act on the pod of %s: %w", issue, err)
	}
	release, free := r.tryLockPod(name)
	if !free {
		return runtime.ErrTurnBusy
	}
	defer release()
	state, err := r.actState(ctx, name, act)
	if err != nil {
		return fmt.Errorf("sandbox runtime: read an act on the pod of %s: %w", issue, err)
	}
	return decide(ctx, state)
}

func (r *Runtime) actState(ctx context.Context, name string, act runtime.RecordedAct) (runtime.ActState, error) {
	s, err := r.readSandbox(ctx, name)
	if err != nil {
		return runtime.ActUncertain, fmt.Errorf("read sandbox %s: %w", name, err)
	}
	if s == nil {
		return runtime.ActMade, nil
	}
	switch act.Takes {
	case runtime.TakesPod:
		var pod *corev1.Pod
		if s.mode() != modeSuspended {
			if pod, err = r.apiPod(ctx, name); err != nil {
				return runtime.ActUncertain, err
			}
		}
		if podTaken(s, pod, act.Target) || decidedPod(s, pod, act.Target) {
			return runtime.ActMade, nil
		}
		return runtime.ActNotMade, nil
	case runtime.TakesVolume:
		if string(s.UID) != act.Target {
			return runtime.ActMade, nil
		}
		if s.DeletionTimestamp != nil {
			return runtime.ActUncertain, nil
		}
		if s.mode() == modeSuspended {
			return runtime.ActSuspended, nil
		}
		pod, err := r.apiPod(ctx, name)
		if err != nil {
			return runtime.ActUncertain, err
		}
		if ownedBy(pod, s.UID) && pod.DeletionTimestamp == nil {
			return runtime.ActNotMade, nil
		}
		return runtime.ActUncertain, nil
	}
	return runtime.ActUncertain, fmt.Errorf("no act takes %q", act.Takes)
}

func podTaken(s *sandbox, pod *corev1.Pod, uid string) bool {
	return s == nil || s.mode() == modeSuspended || !ownedBy(pod, s.UID) || string(pod.UID) != uid
}

func decidedMarks(marks map[string]string, podUID string) bool {
	return marks[roundDisplacedAnnotation] == podUID || marks[displacedAnnotation] == podUID
}

func decidedPod(s *sandbox, pod *corev1.Pod, uid string) bool {
	return !podTaken(s, pod, uid) && decidedMarks(s.Annotations, uid)
}

func (r *Runtime) apiPod(ctx context.Context, name string) (*corev1.Pod, error) {
	pod, err := r.kube.CoreV1().Pods(r.namespace).Get(ctx, name, metav1.GetOptions{})
	if fault.Kubernetes(fault.KubePodGet, err).Class == fault.Gone {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read pod %s: %w", name, err)
	}
	return pod, nil
}

func (r *Runtime) replaceRoundPod(ctx context.Context, name, podUID string, op runtime.RoundOperation,
	apply func(context.Context, func() error, bool) error, key, of string) (runtime.RoundMark, error) {
	release, err := r.lockPod(ctx, name)
	if err != nil {
		return 0, fmt.Errorf("replace %s's pod: take its pod's launch turn: %w", of, err)
	}
	defer release()
	// The marks are read from the API server, not the store: a round whose mark the store has not
	// shown yet, past awaitMarkStored's bound or the caller's deadline, still stands, and a call that
	// missed it would not refuse another operation and would mark again instead of replaying.
	s, err := r.readSandbox(ctx, name)
	if err != nil {
		if permanentSandboxRead(err) {
			return 0, fmt.Errorf("replace %s's pod: read its sandbox %s: %w", of, name, err)
		}
		return 0, fmt.Errorf("replace %s's pod: %w", of, errors.Join(&runtime.AwaitingPodRound{
			Pod:    r.roundLocator(name, podUID),
			Reason: fmt.Sprintf("its Sandbox could not be read from the API server (%v); nothing is written, and the next try reads it", err),
		}, ctx.Err()))
	}
	// The store selects this project's Sandboxes (sandbox.go:465), and the launch refuses another's
	// (relaunch.go:1081); the live read checks it the same way, so no round marks a Sandbox that is
	// not this project's.
	if s != nil && s.Labels[labelProject] != r.project {
		return 0, fmt.Errorf("replace %s's pod: sandbox %s exists but is not project %s's (%s=%q)", of, name, r.project, labelProject, s.Labels[labelProject])
	}
	held, _ := r.storedSandbox(name)
	storeHeld := s != nil && held != nil && held.UID == s.UID
	v := r.viewOf(name, s)
	if podTaken(s, v.pod, podUID) {
		return runtime.PodGone, nil
	}
	// PodGone for a pod no round covers, the controller's, means it is no round's to replace: its
	// launch reads no round mark (roundCovers), so a mark there would be carried out by nothing.
	if kind, err := podKindOf(s.Labels); err != nil {
		return 0, fmt.Errorf("replace %s's pod: read what sandbox %s holds: %w", of, name, err)
	} else if !roundCovers(kind) {
		return runtime.PodGone, nil
	}
	decided := s.Annotations[roundDisplacedAnnotation] == podUID
	replay := false
	if op != "" {
		decided = decidedMarks(s.Annotations, podUID)
		replay = s.Annotations[roundDisplacedAnnotation] == podUID && s.Annotations[roundOperationAnnotation] == string(op)
	}
	mark := runtime.AlreadyMarked
	var written *sandbox
	if !decided || replay {
		if err := r.checkScopedDisk(s); err != nil {
			return 0, fmt.Errorf("replace %s's pod: %w", of, err)
		}
		if !replay {
			if err := r.releaseHolds("replace " + of + "'s pod"); err != nil {
				return 0, err
			}
		}
		var (
			mu            sync.Mutex
			spent, marked bool
		)
		err := apply(ctx, func() error {
			mu.Lock()
			defer mu.Unlock()
			if spent {
				return runtime.ErrMarkSpent
			}
			spent = true
			if replay {
				marked = true
				return nil
			}
			stands, err := r.apiPod(ctx, name)
			if err != nil {
				return fmt.Errorf("replace %s's pod: read the pod it replaces: %w", of, err)
			}
			if podTaken(s, stands, podUID) {
				return fmt.Errorf("replace %s's pod: pod %s is no longer the pod of its sandbox, so this round records nothing: %w", of, podUID, runtime.ErrPodGone)
			}
			if written, err = r.recordEnding(ctx, s, stands, true, roundReplacement, op); err != nil {
				failed := fmt.Errorf("replace %s's pod: record the round's decision on its sandbox: %w", of, err)
				landed, readErr := r.markLanded(ctx, s, displacing(stands.UID, roundReplacement, op))
				if landed == nil {
					return errors.Join(failed, readErr)
				}
				written, marked = landed, true
				return fmt.Errorf("%w; the Sandbox holds the mark all the same, so the mark stands", failed)
			}
			marked = true
			return nil
		}, replay)
		mu.Lock()
		spent = true
		mu.Unlock()
		switch {
		case !marked && err != nil:
			return 0, err
		case !marked:
			return runtime.Declined, nil
		case err != nil:
			return runtime.Marked, errors.Join(err, r.stopPodRoles(ctx, s, v.pod), r.awaitMarkStored(ctx, written, storeHeld, podUID, of))
		}
		mark = runtime.Marked
	}
	if err := r.stopPodRoles(ctx, s, v.pod); err != nil {
		return mark, errors.Join(fmt.Errorf("replace %s's pod: stop the roles in pod %s: %w", of, podUID, err),
			r.awaitMarkStored(ctx, written, storeHeld, podUID, of))
	}
	if err := r.awaitMarkStored(ctx, written, storeHeld, podUID, of); err != nil {
		return mark, err
	}
	r.log.Info("sandbox runtime: an update round decided to replace the pod; its roles are stopped, and the next launch into its sandbox evicts it",
		"sandbox", name, "pod", podUID, key, of, "mark", mark.String(), "operation", string(op), "replayed", replay)
	return mark, nil
}

// permanentSandboxRead reports whether a failed read of a round's Sandbox fails the same way on the
// next try, so the round answers it for the caller to see and charge instead of the wait, which
// would retry the round for ever with no signal. The launch's own read classifies with the same
// rules (relaunch.go:1051) and answers every failure but Gone as itself (:1067-1080). Permanent here:
// a refusal those rules class as permanent or as the caller's fault (Forbidden, Invalid);
// Unauthorized, which the Sandbox read's rules leave unclassed, so Transient (fault/kubernetes.go:59,
// 70; fault.go:59-60), while the probe's rules class it as permanent (fault/kubernetes.go:62); and a
// Sandbox that does not decode. Everything else (a timeout, a conflict, a server error, a lost
// connection) is the wait, and the next try reads again.
func permanentSandboxRead(err error) bool {
	class := fault.Kubernetes(fault.KubeSandboxGet, err).Class
	var undecodable *undecodableSandbox
	return class == fault.Permanent || class == fault.CallerFault || apierrors.IsUnauthorized(err) || errors.As(err, &undecodable)
}

// markLanded reads the Sandbox from the API server after a mark whose write answered an error, and
// answers it when the write landed all the same, as a write whose answer was lost does: the same
// UID, carrying the marks as displacing wrote them. The mark then stands, and the round holds it as
// its own, so a retry finds it rather than writing it again.
func (r *Runtime) markLanded(ctx context.Context, s *sandbox, marks map[string]*string) (*sandbox, error) {
	live, err := r.readSandbox(ctx, s.Name)
	if err != nil || live == nil || live.UID != s.UID {
		return nil, err
	}
	for key, value := range marks {
		want := ""
		if value != nil {
			want = *value
		}
		if live.Annotations[key] != want {
			return nil, nil
		}
	}
	return live, nil
}

// awaitMarkStored keeps the pod's turn until the runtime's Sandbox store holds the round's mark as
// written; a call that wrote none (a replay, or a pod already marked) waits for nothing. The sweep
// reads that store (PodDrift): until it holds the mark, it reads the pod as one no round
// has decided and would open a second round over it. A resourceVersion cannot be ordered, so the
// store is read for the written UID and marks; under the pod's turn nothing else in this runtime
// writes them. Where the store held this Sandbox when the turn was taken (storeHeld), a store that
// holds it no more, or holds another UID, saw it go or be replaced, and the sweep reads that; a store
// that had not caught up with it yet is waited for. A store that does not hold the mark within the
// bound or the caller's deadline is a wait, so the call fails closed; the next round still finds the
// mark, since it reads the Sandbox from the API server.
func (r *Runtime) awaitMarkStored(ctx context.Context, written *sandbox, storeHeld bool, podUID, of string) error {
	if written == nil {
		return nil
	}
	err := r.await(ctx, r.bootTimeout, "the Sandbox store to hold the round's mark on "+written.Name, func(context.Context) (bool, error) {
		stored, err := r.storedSandbox(written.Name)
		if err != nil {
			return false, err
		}
		if stored == nil || stored.UID != written.UID {
			return storeHeld, nil
		}
		for _, key := range []string{roundDisplacedAnnotation, roundOperationAnnotation, displacedAnnotation} {
			if stored.Annotations[key] != written.Annotations[key] {
				return false, nil
			}
		}
		return true, nil
	})
	if err == nil {
		return nil
	}
	return fmt.Errorf("replace %s's pod: %w", of, errors.Join(&runtime.AwaitingPodRound{
		Pod:    r.roundLocator(written.Name, podUID),
		Reason: fmt.Sprintf("the round marked pod %s, and the Sandbox store does not hold that mark yet (%v); the next try reads it", podUID, err),
	}, ctx.Err()))
}

func (r *Runtime) roundLocator(name, podUID string) runtime.Locator {
	return runtime.Locator{Runtime: runtime.RuntimeSandbox, Sandbox: &runtime.SandboxLocator{Namespace: r.namespace, Name: name, PodUID: podUID}}
}

func (r *Runtime) stopPodRoles(ctx context.Context, s *sandbox, pod *corev1.Pod) error {
	podUID := string(pod.UID)
	var stopped []error
	for token, generation := range r.launchers.running(podUID) {
		if err := r.launchers.stop(ctx, token, podUID, r.stopFrame(generation)); err != nil {
			stopped = append(stopped, fmt.Errorf("stop %s's generation %d: %w", token, generation, err))
		}
	}
	silent, err := r.boundRolesWithNoLauncher(ctx, s, podUID)
	if err != nil {
		stopped = append(stopped, err)
	}
	if len(silent) > 0 {
		stopped = append(stopped, fmt.Errorf("no launcher of %s is connected, and the pod's role secrets bind it, so no stop reaches a role that may run in it",
			runtime.JoinRoles(silent)))
	}
	return errors.Join(stopped...)
}

func (r *Runtime) boundRolesWithNoLauncher(ctx context.Context, s *sandbox, podUID string) ([]claim.Role, error) {
	pod := r.storedPod(s.Name)
	if !ownedBy(pod, s.UID) || string(pod.UID) != podUID || terminal(pod) ||
		runtime.PodEnd(pod.Status.Reason, pod.Status.Message) != "" {
		return nil, nil
	}
	connected := r.launchers.connectedRoles(podUID)
	var silent []claim.Role
	for _, role := range templateRoles(s) {
		if connected[role] {
			continue
		}
		if status := containerStatus(pod, podContainer(role)); status == nil || status.State.Running == nil {
			continue
		}
		name := roleSecretName(s.Name, role)
		secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, name, metav1.GetOptions{})
		switch {
		case fault.Kubernetes(fault.KubeSecretGet, err).Class == fault.Gone:
		case err != nil:
			return silent, fmt.Errorf("read launcher secret %s: %w", name, err)
		case ownedBySandbox(secret.OwnerReferences, s.UID) && secret.Annotations[launcherPodUIDAnnotation] == podUID:
			silent = append(silent, role)
		}
	}
	return silent, nil
}

func podKindFor(role claim.Role) podKind {
	if role == claim.RoleController {
		return controllerPod{}
	}
	return issuePod{}
}

func rolesDrift(built, lacking []claim.Role) runtime.DriftReasons {
	if len(lacking) == 0 {
		return nil
	}
	return runtime.DriftReasons{{Kind: runtime.DriftRoles, Text: "roles " + runtime.JoinRoles(built) + ", without " + runtime.JoinRoles(lacking)}}
}

func (r *Runtime) livePodOf(issue string) (*corev1.Pod, error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return nil, err
	}
	s, err := r.storedSandbox(name)
	if err != nil || s == nil {
		return nil, err
	}
	pod := r.storedPod(name)
	if !r.livePod(s, pod) {
		return nil, nil
	}
	if decidedPod(s, pod, string(pod.UID)) {
		return pod, runtime.ErrPodDecided
	}
	return pod, nil
}

func (r *Runtime) PodSlotsDrift(ctx context.Context, issue, podUID string) (runtime.DriftReasons, error) {
	pod, err := r.livePodOf(issue)
	if pod == nil || string(pod.UID) != podUID {
		if err != nil && !errors.Is(err, runtime.ErrPodDecided) {
			return nil, fmt.Errorf("sandbox runtime: pod slots drift of %s: %w", issue, err)
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod slots drift of %s: %w", issue, err)
	}
	agents, err := r.store.PlanAgents(ctx, r.project, issue)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod slots drift of %s: read the agents of its issue's plan: %w", issue, err)
	}
	return r.slotsDrift(ctx, issue, agents, pod)
}

func (r *Runtime) slotsDrift(ctx context.Context, issue string, agents map[claim.Agent]claim.Role, pod *corev1.Pod) (runtime.DriftReasons, error) {
	agentSlots, err := r.agentSlots(ctx, issue, r.issueRoles, agents)
	if err != nil {
		return nil, err
	}
	var slots []claim.Role
	for _, agent := range agentSlots {
		slots = append(slots, launcherOf(agent))
	}
	if len(slots) == 0 {
		return nil, nil
	}
	built := builtRoles(pod.Spec)
	if len(lackedRoles(built, slots)) == 0 {
		return nil, nil
	}
	now := append(slices.Clone(r.issueRoles), slots...)
	return runtime.DriftReasons{{Kind: runtime.DriftRoles, Text: "slots " + runtime.JoinRoles(built) + ", now " + runtime.JoinRoles(now)}}, nil
}

func (r *Runtime) PodLacks(issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	pod, err := r.livePodOf(issue)
	if pod == nil || err != nil {
		return "", runtime.PodLack{}
	}
	lack := podLack(pod, slot, role)
	if !lack.Any() {
		return "", lack
	}
	return string(pod.UID), lack
}

func podLack(pod *corev1.Pod, slot claim.Agent, role claim.Role) runtime.PodLack {
	built := builtRoles(pod.Spec)
	return runtime.PodLacks(func(name claim.Role) bool { return len(lackedRoles(built, []claim.Role{name})) > 0 }, slot, role)
}
