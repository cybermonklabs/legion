package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.IssuePodReplacer      = (*Runtime)(nil)
	_ runtime.RepositoryPodReplacer = (*Runtime)(nil)
	_ runtime.IssuePodDeleter       = (*Runtime)(nil)
	_ runtime.ActReader             = (*Runtime)(nil)
	_ runtime.PlanSlotsDrift        = (*Runtime)(nil)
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
	limited bool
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
		if r.limitsKeptVolumes() {
			shapes[podShapeKey{kind: issuePod{}, sandbox: SandboxMicroVM, limited: true}] = podShape(r, issuePod{}, microVM.withoutKeptVolume(), false)
		}
		if r.sandboxConfig.Controller() == SandboxMicroVM {
			shapes[podShapeKey{kind: controllerPod{}, sandbox: SandboxMicroVM}] = podShape(r, controllerPod{}, microVM, false)
		}
	}
	return shapes
}

func (l launch) shapeKey() podShapeKey {
	if l.microVM != nil {
		return podShapeKey{kind: l.kind, sandbox: SandboxMicroVM, virtual: l.virtual != nil, scoped: l.spec.KeepIssueVolume, limited: l.keptLimited}
	}
	return podShapeKey{kind: l.kind, sandbox: SandboxGVisor}
}

func (r *Runtime) storedShapeKey(u *unstructured.Unstructured, pod *corev1.Pod) podShapeKey {
	label, _, _ := unstructured.NestedString(u.Object, "metadata", "labels", labelIssue)
	where := r.sandboxConfig.ofIssueLabel(label)
	virtual := where == SandboxMicroVM && pod.Labels[labelWorkspace] == workspaceVirtual
	return podShapeKey{
		kind: issuePod{}, sandbox: where, virtual: virtual,
		scoped:  where == SandboxMicroVM && storedOwnsScopedVolume(u),
		limited: where == SandboxMicroVM && !virtual && r.limitsKeptVolumes() && storedRefusedKept(u),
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
	if mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode"); mode == modeSuspended {
		round, _, _ := unstructured.NestedString(u.Object, "metadata", "annotations", roundDisplacedAnnotation)
		if round != podUID {
			return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, runtime.ErrPodGone)
		}
		return nil, nil
	}
	var drifted runtime.DriftReasons
	shape := r.storedShapeKey(u, pod)
	annotations, _, _ := unstructured.NestedStringMap(u.Object, "spec", "podTemplate", "metadata", "annotations")
	s, err := decodeSandbox(u)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, err)
	}
	if annotations[podShapeAnnotation] != r.podShapes[shape] {
		drifted = r.shapeDrift(s, shape)
	}
	if len(s.Spec.VolumeClaimTemplates) > 0 && !ownsKeptVolume(s) {
		drifted = append(drifted, runtime.DriftReason{Kind: runtime.DriftSupersededDisk, Text: "the issue Sandbox still has the disk template of its previous release"})
	}
	built := builtRoles(pod.Spec)
	lacking := lackedRoles(built, roles)
	drifted = append(drifted, rolesDrift(built, lacking)...)
	drifted = append(drifted, r.leakCheckDrift(recordedLeakChecker(annotations, u.GetAnnotations(), string(pod.UID)))...)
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
			facet, err := r.slotGhOwnerDrift(ctx, pod, u.GetUID(), role, narrowed, owners, readHolders)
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

func (r *Runtime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if err := k.Validate(); err != nil {
		return fmt.Errorf("sandbox runtime: replace pod: %w", err)
	}
	if k.Locator == nil {
		return nil
	}
	if err := r.checkLocator(*k.Locator); err != nil {
		return err
	}
	return r.replaceRoundPod(ctx, k.Locator.Sandbox.Name, k.Locator.Sandbox.PodUID, ghrepo.Repository{}, "", due, "claim", string(k.Claim))
}

func (r *Runtime) ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) error {
	return r.replaceIssueRoundPod(ctx, issue, podUID, ghrepo.Repository{}, "", due)
}

// ReplaceIssuePodInRepository replaces the exact old pod with a pod built from the planned checkout.
func (r *Runtime) ReplaceIssuePodInRepository(ctx context.Context, issue, podUID string, repo ghrepo.Repository, branch string, due func(context.Context) error) error {
	if repo.IsZero() || branch == "" {
		return fmt.Errorf("replace the pod of %s: the replacement needs its repository and default branch", issue)
	}
	return r.replaceIssueRoundPod(ctx, issue, podUID, repo, branch, due)
}

func (r *Runtime) replaceIssueRoundPod(ctx context.Context, issue, podUID string, repo ghrepo.Repository, branch string, due func(context.Context) error) error {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return fmt.Errorf("sandbox runtime: replace the pod of %s: %w", issue, err)
	}
	return r.replaceRoundPod(ctx, name, podUID, repo, branch, due, "issue", issue)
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
		if podTaken(s, pod, act.Target) {
			return runtime.ActMade, nil
		}
		return runtime.ActNotMade, nil
	case runtime.TakesVolume:
		if string(s.UID) != act.Target {
			return runtime.ActMade, nil
		}
		if s.mode() == modeSuspended || s.DeletionTimestamp != nil {
			return runtime.ActUncertain, nil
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

func (r *Runtime) replaceRoundPod(ctx context.Context, name, podUID string, repo ghrepo.Repository, branch string, due func(context.Context) error, key, of string) error {
	release, err := r.lockPod(ctx, name)
	if err != nil {
		return fmt.Errorf("replace %s's pod: take its pod's launch turn: %w", of, err)
	}
	defer release()
	s, err := r.readSandbox(ctx, name)
	if err != nil {
		return fmt.Errorf("replace %s's pod: %w", of, err)
	}
	v := r.viewOf(name, s)
	if podTaken(s, v.pod, podUID) {
		return nil
	}
	if err := r.checkScopedDisk(s); err != nil {
		return fmt.Errorf("replace %s's pod: %w", of, err)
	}
	if err := r.releaseHolds("replace " + of + "'s pod"); err != nil {
		return err
	}
	if repo.IsZero() {
		retained, found, err := r.checkoutRepository(ctx, s, v.pod)
		if err != nil {
			return fmt.Errorf("replace %s's pod: %w", of, err)
		}
		if !found {
			return fmt.Errorf("replace %s's pod: cannot identify the repository of pod %s", of, podUID)
		}
		repo = retained
	}
	if err := r.replaceRunningPod(ctx, s, v.pod, repo, branch, due); err != nil {
		if errors.Is(err, errPodNotTheTarget) {
			r.log.Info("sandbox runtime: the pod a finished update round would replace is already gone or replaced", "sandbox", name, "pod", v.pod.UID, key, of, "error", err)
			return nil
		}
		return fmt.Errorf("replace %s's pod: %w", of, err)
	}
	r.log.Info("sandbox runtime: the pod of a finished update round is replaced", "sandbox", name, "pod", v.pod.UID, key, of)
	return nil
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
	return pod, nil
}

func (r *Runtime) PodSlotsDrift(ctx context.Context, issue, podUID string) (runtime.DriftReasons, error) {
	pod, err := r.livePodOf(issue)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod slots drift of %s: %w", issue, err)
	}
	if pod == nil || string(pod.UID) != podUID {
		return nil, nil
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

func (r *Runtime) TaskPodPlacement(_ context.Context, issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack, error) {
	pod, err := r.livePodOf(issue)
	if err != nil || pod == nil {
		return "", runtime.PodLack{}, err
	}
	return string(pod.UID), podLack(pod, slot, role), nil
}

func (r *Runtime) PodLacks(issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	pod, _ := r.livePodOf(issue)
	if pod == nil {
		return "", runtime.PodLack{}
	}
	lack := podLack(pod, slot, role)
	if !lack.Any() {
		return "", lack
	}
	return string(pod.UID), lack
}

func (r *Runtime) IssuePodSlots(issue string) ([]claim.Agent, bool) {
	own, err := issueSandboxName(r.project, issue)
	if err != nil {
		return nil, false
	}
	building := r.turnHeld(own)
	name, _ := r.issueSandbox(issue)
	building = building || r.turnHeld(name)
	s, err := r.storedSandbox(name)
	if err != nil || s == nil {
		return nil, building
	}
	if pod := r.storedPod(name); r.livePod(s, pod) {
		return agentSlotsOf(pod.Spec), false
	}
	if coming := agentSlotsOf(s.Spec.PodTemplate.Spec); s.mode() != modeSuspended && slices.ContainsFunc(coming, claim.IsPodPlace) {
		return coming, false
	}
	return nil, building
}

func agentSlotsOf(pod corev1.PodSpec) []claim.Agent {
	built := builtRoles(pod)
	slots := make([]claim.Agent, len(built))
	for i, role := range built {
		slots[i] = slotOf(role)
	}
	return slots
}

func podLack(pod *corev1.Pod, slot claim.Agent, role claim.Role) runtime.PodLack {
	built := builtRoles(pod.Spec)
	return runtime.PodLacks(func(name claim.Role) bool { return len(lackedRoles(built, []claim.Role{name})) > 0 }, slot, role)
}
