package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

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
	name, err := issueSandboxName(r.project, issue)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod drift of %s: %w", issue, err)
	}
	return r.drift(ctx, name, podUID, roles, issue)
}

// for each role's own App's owners (narrowedOwners), which reads the slot's Secret, the stored
// no read beyond the stored objects. A reading that waits on no read of the API server
// (runtime.StoredReads) takes every slot's last answer and starts each slot's next read before it
// answers: the first slot whose last answer is a failed read answers that failure, and else a slot
// with no answer yet answers runtime.ErrReadPending. A live read answers its first slot's failure
// at once: reading the later slots would change nothing it answers and wait up to apiTimeout each.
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
	readHolders := r.podSlotHolders(ctx, pod)
	_, stored := runtime.StoredReads(ctx)
	pending := false
	var unread error
	for _, role := range roles {
		lacked := slices.Contains(lacking, role)
		facets := r.driftedFacets(pod, role, lacked)
		if narrowed && !lacked {
			dirs, lacks, err := r.narrowedOwners(ctx, pod, u.GetUID(), role, readHolders)
			if errors.Is(err, runtime.ErrReadPending) {
				pending = true
				continue
			}
			if err != nil {
				if !stored {
					return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, err)
				}
				if unread == nil {
					unread = err
				}
				continue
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
	if unread != nil {
		return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, unread)
	}
	if pending {
		return nil, fmt.Errorf("sandbox runtime: pod drift %s: the narrowed GitHub owners of its slots: %w", of, runtime.ErrReadPending)
	}
	if floor, below := r.contracts.Below(contract); below {
		drifted = append(drifted, floor)
	}
	return drifted, nil
}

// podSlotHolders reads the stored claims of pod's issue once, at its first call, for every slot of
// pod that asks (slotHolders).
func (r *Runtime) podSlotHolders(ctx context.Context, pod *corev1.Pod) func() (map[slotKey]slotHolder, error) {
	var holders map[slotKey]slotHolder
	return func() (map[slotKey]slotHolder, error) {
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
}

// narrowedOwners is narrowedGhOwners for drift. Its read of the slot's Secret is a live read of the
// API server, which waits up to apiTimeout, so a reading that waits on no such read
// (runtime.StoredReads), the pod-update walk's, which decides every issue after the one it reads,
// takes the slot's last completed answer instead (narrowedReads), and starts the slot's next read
// where none is in flight. A walk that skips the issue, as it does while a replacement of its pod
// or the finish of one runs, starts no read, so the first answer a walk takes after such a skip is
// not necessarily fresh. A slot with no answer yet is runtime.ErrReadPending, and only its first
// answer calls the reading's landed, so the walk reads it again then rather than a walk later; a
// read that refreshes a held answer calls nothing. A read that fails is an answer too, its error,
// so a slot is pending only until its first read ends. uid is the Sandbox's, which the slot's
// Secret must name as its owner; answers and reads are kept by the pod's own uid (narrowedSlot).
func (r *Runtime) narrowedOwners(ctx context.Context, pod *corev1.Pod, uid types.UID, role claim.Role,
	holders func() (map[slotKey]slotHolder, error)) (movedAddress, bool, error) {
	landed, stored := runtime.StoredReads(ctx)
	if !stored {
		return r.narrowedGhOwners(ctx, pod, uid, role, holders)
	}
	answer, held := r.narrowed.take(narrowedSlot{pod: pod.UID, role: role}, r.now(), r.lifetime, landed, func(reading context.Context) narrowedAnswer {
		moved, lacks, err := r.narrowedGhOwners(reading, pod, uid, role, r.podSlotHolders(reading, pod))
		return narrowedAnswer{moved: moved, lacks: lacks, err: err}
	})
	if !held {
		return movedAddress{}, false, runtime.ErrReadPending
	}
	return answer.moved, answer.lacks, answer.err
}

// narrowedAnswerLife is how long a slot's answer stays unasked before it goes, so a pod that is
// gone leaves nothing behind.
const narrowedAnswerLife = time.Hour

// narrowedReads is the last answer narrowedGhOwners gave each slot of each pod, read off the
// pod-update walk's path (narrowedOwners), and which slots such a read runs for now: one at a time
// for each slot.
type narrowedReads struct {
	mu      sync.Mutex
	answers map[narrowedSlot]narrowedAnswer
	reading map[narrowedSlot]bool
}

// narrowedSlot is one slot of one pod, by the uid of the pod itself rather than of its Sandbox: a
// pod the Sandbox makes again is built from the template as it stands then, so neither an answer
// nor a read of the pod before it says anything of its projection.
type narrowedSlot struct {
	pod  types.UID
	role claim.Role
}

// narrowedAnswer is one answer of narrowedGhOwners, and when a reading last asked for it.
type narrowedAnswer struct {
	moved movedAddress
	lacks bool
	err   error
	asked time.Time
}

// take answers slot's last answer, and whether there is one, and starts read for slot on a
// goroutine of its own where none runs, under lifetime, the runtime's, and apiTimeout, so no pass
// of the walk cuts it off. Where slot had no answer, landed is called once read's answer is held.
func (n *narrowedReads) take(slot narrowedSlot, now time.Time, lifetime context.Context, landed func(),
	read func(context.Context) narrowedAnswer) (narrowedAnswer, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.answers == nil {
		n.answers, n.reading = map[narrowedSlot]narrowedAnswer{}, map[narrowedSlot]bool{}
	}
	for kept, answer := range n.answers {
		if now.Sub(answer.asked) > narrowedAnswerLife {
			delete(n.answers, kept)
		}
	}
	answer, held := n.answers[slot]
	if held {
		answer.asked = now
		n.answers[slot] = answer
	}
	if !n.reading[slot] {
		n.reading[slot] = true
		go func() {
			reading, cancel := context.WithTimeout(lifetime, apiTimeout)
			defer cancel()
			got := read(reading)
			got.asked = now
			n.mu.Lock()
			n.answers[slot] = got
			delete(n.reading, slot)
			n.mu.Unlock()
			if !held {
				landed()
			}
		}()
	}
	return answer, held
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
	return r.replaceRoundPod(ctx, k.Locator.Sandbox.Name, k.Locator.Sandbox.PodUID, due, "claim", string(k.Claim))
}

func (r *Runtime) ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) error {
	name, err := issueSandboxName(r.project, issue)
	if err != nil {
		return fmt.Errorf("sandbox runtime: replace the pod of %s: %w", issue, err)
	}
	return r.replaceRoundPod(ctx, name, podUID, due, "issue", issue)
}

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
