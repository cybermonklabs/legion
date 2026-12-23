package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.IssuePodReplacer = (*Runtime)(nil)
	_ runtime.ActReader        = (*Runtime)(nil)
	_ runtime.PlanSlotsDrift   = (*Runtime)(nil)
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
	WorkloadPool     string `json:"workload_pool"`
	IdentityProvider string `json:"identity_provider"`
}

func podShape(r *Runtime, kind podKind, microVM *MicroVM) string {
	var where *sandboxShape
	if microVM != nil {
		where = &sandboxShape{
			RuntimeClass: microVM.RuntimeClass, DefaultMemory: microVM.DefaultMemory,
			ComputeClass: microVM.ComputeClass, StorageClass: microVMDiskClass(kind, microVM), KeepVolume: keptVolume(kind, microVM),
		}
		if endpoint := microVM.Metadata; endpoint != nil {
			where.Metadata = &sandboxMetadataShape{WorkloadPool: endpoint.WorkloadPool, IdentityProvider: endpoint.IdentityProvider}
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
}

func podShapes(r *Runtime) map[podShapeKey]string {
	shapes := map[podShapeKey]string{
		{kind: issuePod{}, sandbox: SandboxGVisor}:      podShape(r, issuePod{}, nil),
		{kind: controllerPod{}, sandbox: SandboxGVisor}: podShape(r, controllerPod{}, nil),
	}
	if microVM := r.sandboxConfig.MicroVM; microVM != nil {
		shapes[podShapeKey{kind: issuePod{}, sandbox: SandboxMicroVM}] = podShape(r, issuePod{}, microVM)
		if r.sandboxConfig.Controller() == SandboxMicroVM {
			shapes[podShapeKey{kind: controllerPod{}, sandbox: SandboxMicroVM}] = podShape(r, controllerPod{}, microVM)
		}
	}
	return shapes
}

func (l launch) shapeKey() podShapeKey {
	if l.microVM != nil {
		return podShapeKey{kind: l.kind, sandbox: SandboxMicroVM}
	}
	return podShapeKey{kind: l.kind, sandbox: SandboxGVisor}
}

func (r *Runtime) storedShapeKey(u *unstructured.Unstructured) podShapeKey {
	label, _, _ := unstructured.NestedString(u.Object, "metadata", "labels", labelIssue)
	return podShapeKey{kind: issuePod{}, sandbox: r.sandboxConfig.ofIssueLabel(label)}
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
	return podShapeDrift(s, r.podShapes[key])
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

// PodDrift satisfies runtime.Runtime: why the pod k's process runs in no longer matches the
// configuration a pod created now is built from, each reason with its kind (runtime.DriftKind)
// and a phrase an operator reads in a task and in a log line, nil when nothing drifted.
//
// It is the configuration a running pod cannot be changed to carry, read from four sources: what
// its template was built from (shapeDrift — the image, the kind's reservation, the operator's
// volumes and mounts, the disk, and the sandbox its issue's pod runs in), the leak check digest
// its install is held to (leakCheckDrift), the ServiceAccount the pod runs as (accountDrift), and
// what the live pod itself holds: the roles its launcher runs (rolesDrift) and what driftedInPod
// reads — the operator's volume and mount holding its role's overlays, the secrets broker's
// enrollment, the exchange identity, the session store, and the GitHub owners its gh volume
// projects a directory for. Beside them is the contract of the daemon that made the pod, read
// against the floor (Contracts.Below). The daemon opens an update round over the pod for a kind
// that breaks (runtime.DriftReasons.Breaks), and for the roles of a claim the pod was built
// without, which a start waits on (runtime.DriftKind.StartWaits, runtime.DriftReasons.OpensRound);
// a pod whose drift only drains otherwise keeps working until a release of it. The two facets
// whose worker cannot be reached at all stay a launch's business and are never a round's
// (movedInPod). No reason of it says that a review role's pod lacks the role-init that prepares
// its recorded review commits: the daemon judges that by the claim's role and the plan in force
// (PodLacksReviewCommits, internal/daemon's groupDrift), which a slot's name does not show.
//
// It answers nothing for a claim with no process — such a claim records no pod, so no pod of it
// is gone — and nothing for a pod no round covers (roundCovers), today the project controller's:
// there is nobody in such a pod to task, so its drift is its launch's to replace rather than a
// round's.
//
// It answers runtime.ErrPodGone where the Sandbox or the pod is absent, where the pod running
// now is not the one the locator records, and where the Sandbox is suspended for anything but
// this round's own replacement: a pod that is not there, and a pod on its way out, need no round,
// and neither has drifted from nothing. That is the whole difference between a round that ends
// over the pod it was opened on and a round whose pod went with the work on its disk, which only
// the caller can tell its workers of (runtime.ErrPodGone, internal/daemon's groupDrift).
//
// The one suspended Sandbox that is not gone is the one this round's own ReplacePod suspended: it
// names the locator's own pod under the mark only that act writes (roundDisplacedAnnotation,
// displacing) and it is waiting that pod out. Such a pod is answered for as a pod that is
// there and has not drifted — no reasons and no error — so a sweep that reads the Sandbox between
// the suspension and the pod's end ends the round as the replacement it is. Any other suspended
// Sandbox is some other act's: an operator's suspension, a tree moved on, or a launch replacing
// the pod, which names it as displaced too (displacedAnnotation) and takes its disk with whatever
// the workers have not pushed. Nothing the round decides over such a pod is true, and the round
// that was opened on it ends as a round whose pod went.
//
// The sweep asks this of every claim of the deployment at every tick, so the steady state — a
// Sandbox running and a pod built from the configuration the runtime still has — costs one read
// of the operating mode, one of the issue the Sandbox is labelled with and one of the annotations
// the stored template records, against the shape the runtime holds for an issue pod in that
// issue's sandbox (r.podShapes, storedShapeKey), all strings of the object this call already
// holds. The Sandbox itself is decoded only where the two shapes differ.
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

// IssuePodDrift satisfies runtime.IssuePodDriftReader: PodDrift's reading of the pod podUID of
// issue's Sandbox, asked by the issue alone, with the facets driftedFacets reads for each of
// roles. It answers runtime.ErrPodGone as PodDrift does, and an error for an issue key no Sandbox
// name can be built from.
func (r *Runtime) IssuePodDrift(ctx context.Context, issue, podUID string, roles []claim.Role) (runtime.DriftReasons, error) {
	name, err := issueSandboxName(r.project, issue)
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
	shape := r.storedShapeKey(u)
	annotations, _, _ := unstructured.NestedStringMap(u.Object, "spec", "podTemplate", "metadata", "annotations")
	if annotations[podShapeAnnotation] != r.podShapes[shape] {
		s, err := decodeSandbox(u)
		if err != nil {
			return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, err)
		}
		drifted = r.shapeDrift(s, shape)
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
	var holders map[slotKey]slotHolder
	readHolders := func() (map[slotKey]slotHolder, error) {
		if holders != nil {
			return holders, nil
		}
		var issues []string
		if issue, provisioned := provisionedIssue(pod.Spec); provisioned {
			issues = []string{issue}
		}
		read, err := r.slotHolders(ctx, issues)
		holders = read
		return read, err
	}
	for _, role := range roles {
		lacked := slices.Contains(lacking, role)
		facets := r.driftedFacets(pod, role, lacked)
		if narrowed && !lacked {
			dirs, lacks, err := r.narrowedGhOwners(ctx, pod, u.GetUID(), role, readHolders)
			if err != nil {
				return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, err)
			}
			if lacks {
				facets = slices.DeleteFunc(facets, func(f driftedFacet) bool { return f.kind == runtime.DriftGhOwner })
				facets = append(facets, driftedFacet{runtime.DriftGhNarrowedOwner, dirs})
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

// PodRepository satisfies runtime.Runtime: the repository the pod k's process runs in was built
// from, as that pod's own workspace fetch names it (fetchRepository, the `--repo` this runtime
// wrote into the fetch container when it created the pod). A pod clones one repository into the
// issue's workspace and is built with the gh owner directories and the token of that
// repository's owner, and none of the three can be changed under a running pod, so this is the
// repository every role in it works until the pod is replaced.
//
// It answers "" for a claim with no process, for a pod this runtime no longer holds, and for a
// pod whose fetch names no repository — the project controller's, which clones none. Each of
// those is an unknown rather than a statement, and the daemon adds no reason for an unknown
// (internal/daemon's groupDrift). A pod that is not there is PodDrift's to report as
// runtime.ErrPodGone, which is what ends the round open over it; read here it would say that
// same pod twice, in two voices.
//
// It compares nothing. The repository an issue works now is the daemon's record, and the daemon
// is what reads this against it: the pod's shape record (podShapeRecord) is computed once per
// pod kind at this runtime's construction and holds nothing of any one issue, so the repository
// cannot live there.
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

// ReplacePod satisfies runtime.Runtime: it ends the pod k's process runs in, once its update round
// is over, and waits until the cluster no longer has it. It is what a launch does to a live pod it
// replaces, and nothing more — under the pod's launch turn, the Suspended patch that names the
// replaced pod on the Sandbox in the same write (displacing, suspendOver), then the wait for the
// pod's end — so every role still running there is reported ended by the daemon's own act
// (Displaced) and resumed uncharged on its session, as it is for a pod a launch replaces. That one
// patch names the pod under the round's own mark as well (roundDisplacedAnnotation,
// roundReplacement), which no launch writes for a reason of its own: it is what a sweep reading
// the Sandbox before the pod ends tells this replacement by, where a launch's replacement of the
// same pod is a pod gone (PodDrift).
//
// It creates and provisions nothing: the first of those resumes finds the Sandbox Suspended and
// provisions a fresh pod from the current configuration, which is the launch path a replacement
// has always taken. It is a no-op when the Sandbox is absent or already suspended, or when the pod
// the locator records is no longer the Sandbox's own: there is then no pod of that round to end.
//
// The pod may show that an init container failed on the Sandbox's kept volume for a cause local
// to it (volumeFault, localInitFailure). The same patch then writes the reset mark on the Sandbox
// (volumeResetAnnotation, suspendOver), from the pod as it stood before the suspension. The launch
// after the round reads no pod, and it resets the volume on the mark (volumeReset). Every other
// pod is suspended over with the two names alone.
//
// due is asked last of all, under the pod's launch turn and one statement before the suspension,
// and its error is returned having written nothing. That is where it belongs rather than at the
// top: taking the launch turn waits out whatever launch holds it, which under a fleet-wide roll
// is a pod boot of minutes, and a round the caller found complete before that wait is exactly a
// round a worker can start a turn in during it. Asked here, the caller reads the claims one
// statement before the write that ends their processes, and nothing it refuses is ever cut.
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
	return r.replaceRoundPod(ctx, k.Locator.Sandbox.Name, k.Locator.Sandbox.PodUID, due, "claim", string(k.Claim))
}

// ReplaceIssuePod satisfies runtime.IssuePodReplacer: it ends the pod podUID of issue's Sandbox,
// once the update round over that pod is over and no role process runs in it, and waits until
// the cluster no longer has it. It is ReplacePod's act keyed by the issue rather than by a
// claim's locator: the round's claims record no process in the pod, so no locator names it, and
// the Sandbox is the issue's one Sandbox (issueSandboxName). The act is ReplacePod's own
// (replaceRoundPod): the launch turn, the round's own displaced-pod mark, the reset mark of a pod
// that failed on its kept volume, the wait for the pod's end, and due asked last. So a sweep that
// reads the Sandbox before the pod ends tells this replacement from a launch's, as it tells
// ReplacePod's (PodDrift).
//
// It is a no-op when the issue has no Sandbox, when the Sandbox is already suspended, and when
// the pod the Sandbox holds is not podUID: there is then no pod of that round to end. An issue
// key no Sandbox name can be built from is an error.
func (r *Runtime) ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) error {
	name, err := issueSandboxName(r.project, issue)
	if err != nil {
		return fmt.Errorf("sandbox runtime: replace the pod of %s: %w", issue, err)
	}
	return r.replaceRoundPod(ctx, name, podUID, due, "issue", issue)
}

// ReadAct satisfies runtime.ActReader: whether a recorded act on issue's pod was made, read from
// the API server under the pod's launch turn (GPT-6.1 Sol's point 2 on #5285 at fa9deb04,
// the Legion reviewer's point A). The turn is taken without waiting (tryLockPod): a launch, a
// replacement or a release that holds it may be making the act now, so ReadAct answers
// runtime.ErrTurnBusy and reads nothing. Under the turn no act of this daemon on the pod runs, and
// the Sandbox and its pod are read from the API server, never from the stores: a store whose feed
// fails holds what it last heard, a Sandbox Running over a pod whose suspension landed among it.
// decide runs under the turn. A Sandbox name no issue key builds, and a read that fails, are
// errors, and decide is not called.
//
// An act that takes the pod (runtime.TakesPod, the pod's uid its target) is made where the pod is
// taken (podTaken): the issue has no Sandbox, its Sandbox is Suspended — the suspension landed,
// whether or not the pod is still there to see — or the Sandbox's own pod is another or none; it is
// not made where the Sandbox runs the target as its own pod. ReplacePod writes its suspension before it waits for the
// pod to go (replaceRoundPod), so a call whose wait ran out has taken the pod all the same.
//
// An act that takes the kept volume (runtime.TakesVolume, the uid of the Sandbox that owns it its
// target) is made only where no Sandbox of that uid is left: the delete is foreground, so the
// Sandbox's absence is the API server's confirmation that the volume it owned is gone
// (deleteSandbox; GPT-6.1 Sol's point 4 on #5285 at fa9deb04). A Suspended Sandbox of that uid, or
// one that runs no pod of its own, says only that the pod was taken, and the act reads uncertain.
// A Sandbox of that uid Running with a live pod of its own, which is not being deleted, uses the
// volume again: the act was not made.
func (r *Runtime) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	name, err := issueSandboxName(r.project, issue)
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

func (r *Runtime) replaceRoundPod(ctx context.Context, name, podUID string, due func(context.Context) error, key, of string) error {
	release, err := r.lockPod(ctx, name)
	if err != nil {
		return fmt.Errorf("replace %s's pod: take its pod's launch turn: %w", of, err)
	}
	defer release()
	s, err := r.storedSandbox(name)
	if err != nil {
		return fmt.Errorf("replace %s's pod: %w", of, err)
	}
	v := r.viewOf(name, s)
	if podTaken(s, v.pod, podUID) {
		return nil
	}
	if err := r.releaseHolds("replace " + of + "'s pod"); err != nil {
		return err
	}
	if err := due(ctx); err != nil {
		return err
	}
	if _, err := r.suspendDisplacing(ctx, s, v.pod, roundReplacement); err != nil {
		return fmt.Errorf("replace %s's pod: suspend its sandbox: %w", of, err)
	}
	if _, err := r.awaitPodGone(ctx, s, false); err != nil {
		return fmt.Errorf("replace %s's pod: wait out its pod: %w", of, err)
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
	name, err := issueSandboxName(r.project, issue)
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

// PodSlotsDrift satisfies runtime.PlanSlotsDrift: why the issue's live pod drifts from the slots
// its plan in force names (slotsDrift), from one read of that plan's agents (Store.PlanAgents),
// and a read of the App of each agent's own role whose name no runtime role has (agentSlots). It
// reads the live pod's own spec once (livePodOf), as PodLacks does, so it and the launch's wait
// judge one pod, and binds its answer to the pod the round reads: it answers nothing where the
// issue has no live pod or where that pod's uid is not podUID, so a replacement between the round's
// read and this one does not carry a gone pod's slots onto the new one. A read of the plan or of
// the issue's Sandbox that fails is returned, and the caller reads the pod as unread.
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

// PodLacks satisfies runtime.IssuePodRoles: what the issue's live pod was built without of a launch
// whose claim runs in slot on a step of role (podLack over builtRoles), and that pod's uid, both
// from one observation of the pod (livePodOf), so no replacement between two reads pairs one pod's
// missing names with another's uid. The uid is "" where the pod lacks neither name. A Sandbox that
// cannot be read answers no lack, by livePodOf's rule.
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

func podLack(pod *corev1.Pod, slot claim.Agent, role claim.Role) runtime.PodLack {
	built := builtRoles(pod.Spec)
	return runtime.PodLacks(func(name claim.Role) bool { return len(lackedRoles(built, []claim.Role{name})) > 0 }, slot, role)
}
