package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.IssuePodReplacer = (*Runtime)(nil)
	_ runtime.ActReader        = (*Runtime)(nil)
)

// A running issue pod whose configuration has drifted is not replaced where it is found: every
// role of the issue runs in that one pod, and ending it ends each of their processes mid-turn and
// deletes the disk they work on, with everything unpushed on it. Each reason PodDrift gives has a
// kind (runtime.DriftKind), declared as one the pod's roles keep working under, which drains, or
// one they cannot, which breaks. A pod whose drift only drains — its image, its reservation, the
// operator's volumes and mounts, its disk, its sandbox, a role's overlays, its leak check digest,
// an owner the daemon newly serves, an exchange identity its roles still trade with — keeps
// working on what it was made with, however long, until a release of it builds the next pod from
// the configuration then. For a kind that breaks the daemon opens an update round over the pod.
// The round asks each role in it to do the steps of its update message (supervise.UpdateTask) and
// answer (api's claims/ready-for-update), and replaces the pod once every asked role has
// answered, no turn runs and no claim's activity report holds it (internal/daemon's
// roundEnd.holding), or at the round's bound (pod_update_grace_minutes) whatever the roles
// answered and whatever runs, a holding suspension excepted. PodDrift is what the round is opened
// on, and ReplacePod what ends the round, or ReplaceIssuePod where no role process is left in the
// pod to name it through; the round itself, its ask and its sweep are the daemon's
// (internal/daemon).
//
// A launch never replaces a live pod a round covers for one of these reasons (relaunch,
// roundCovers): it keeps the pod and starts its role in it, where the pod was built with that role
// (a role the deployment defined since waits, runtime.ErrAwaitsPodUpdate), whatever kind the
// drift is and however old the pod, since a round, or for drift that drains a release, not the
// launch, is what ends the roles already running there. The one exception is the round's own:
// where the round over the pod is over and no role process runs in it (Options.RoundPodEnds), the
// launch replaces the pod as that round's replacement, under the round's mark, rather than start a
// role the round would end a moment later. A pod no round covers has no such round to wait for,
// so its launch replaces it for every kind of drift, as every launch did before the round existed
// — save a launch installing a stale-plugin pair, which replaces such a pod for its shape only
// where the pod was built on another image (podImageDrift).

// roundCovers is whether an update round can be opened over a pod of kind: the one predicate that
// says who replaces such a pod when it has drifted, read by both sides of that answer. PodDrift
// answers nothing for a pod it excludes, so no round is ever opened over one; a launch into a live
// pod it excludes replaces that pod for the facets its roles' addresses carry, for the
// ServiceAccount it runs as and for the shape its template was built from (relaunch, movedInPod,
// accountDrift, shapeDrift), where a launch into a pod it covers keeps the pod — for the account
// and the image as for every other kind of drift — and leaves it to a release of it where its
// drift only drains, or to its round where a kind of it breaks, unless that round is over with no
// role process in the pod, when the launch makes the round's own replacement
// (Options.RoundPodEnds). A launch installing a stale-plugin pair reads one key of an excluded
// pod's shape alone, the image (podImageDrift): it replaces a controller pod built on another
// image, and keeps a controller pod whose other facets alone drifted — its reservation, an
// operator volume or mount, its disk — and installs the pair into it. A drifted pod a round
// covers, every issue pod, it keeps as every launch does, whatever of the shape moved, the image
// included, and installs the pair into it; where that pod's round is over with no role process
// in it, it makes the round's replacement as every launch does, and installs nothing.
//
// A round covers every issue pod and nothing else. The project controller's pod is the one kind it
// excludes: the controller holds no issue workspace and has nothing to push, so there is nobody in
// it to task and no disk to protect, and a drift neither its launch nor a round replaced would
// leave it in the pod it was created in for ever — with no broker, so the token its slack_post is
// granted never reaches it, with none of the files role_config_files.controller names, and writing
// its session against the store that pod projects, while nothing said so.
func roundCovers(kind podKind) bool {
	_, controller := kind.(controllerPod)
	return !controller
}

// podShapeAnnotation records on a pod template's metadata the configuration the pod was built
// from (podShape). It is written where the template is built (podTemplate) and reaches the cluster
// with it, so every write of a template records the shape that template has, and no later sweep
// has to rebuild a launch to learn it: a launch's inputs are an issue's state and freshly minted
// GitHub App tokens, which a sweep over every pod of the fleet must not mint.
const podShapeAnnotation = "legion.dev/pod-shape"

// podShapeRecord is what podShapeAnnotation holds: the configuration a pod is built from that no
// running pod can be changed to carry, so a pod whose own differs from the runtime's now must be
// replaced to run as a pod created now does. Each field is the operator's or the deployment's own
// value, never the daemon's own derivation of it, which the daemon changes with its own releases:
// volumes and mounts are runtime.kubernetes.pod's alone (Options.Pod), and resources the pod
// kind's one reservation. Sandbox is where a microVM pod runs (sandboxShape), and nil for a gVisor
// pod, which so records exactly what it recorded before the sandbox setting existed.
//
// The field order is fixed and encoding/json's own: Go sorts a map's keys, so a ResourceList
// encodes the same whatever order it was built in, and a resource.Quantity marshals as its own
// canonical string. Two equal configurations must never encode differently — every pod of the
// fleet would read as drifted at once — which TestPodShapeEncodesEqualConfigurationsIdentically
// holds this to.
type podShapeRecord struct {
	Image     string                      `json:"image"`
	Resources corev1.ResourceRequirements `json:"resources"`
	Volumes   []corev1.Volume             `json:"volumes,omitempty"`
	Mounts    []corev1.VolumeMount        `json:"mounts,omitempty"`
	Disk      string                      `json:"disk"`
	Sandbox   *sandboxShape               `json:"sandbox,omitempty"`
	// Roles are the kind's roles beyond Legion's six, by name: each role the deployment defines,
	// for an issue pod (podKind.roles), and none for the controller's pod or for a deployment
	// that defines none, whose annotation is then the one a release before the roles of a
	// deployment wrote, so no pod drifts for the field itself. A role added makes every issue
	// pod's annotation differ, so PodDrift decodes its Sandbox, and the pod drifts on its roles
	// only where a role it is read for is one it was built without (rolesDrift).
	Roles []string `json:"roles,omitempty"`
}

// sandboxShape is the sandbox a microVM pod runs in, as its shape records it: the RuntimeClass
// (microVMRuntimeClass), the ComputeClass whose nodes run it, the StorageClass its disk is on
// (diskSpec), whether it keeps its volume (keptVolume), and the metadata endpoint its launcher
// serves, nil for none — each runtime.kubernetes.sandbox.microvm's own (MicroVM). The StorageClass
// is a microVM issue pod's alone: the controller's disk stays on runtime.kubernetes.storage_class
// in either sandbox (diskSpec), so the controller's shape records none, and the key is left out of
// its encoding (omitempty), which changes no issue pod's, whose class is never empty (New refuses
// an empty one while an issue pod runs in a microVM). A gVisor pod records none
// (podShapeRecord.Sandbox), so every gVisor shape encodes byte for byte as it did before the
// setting existed and the setting's arrival drifts no gVisor pod, and the gVisor pods' storage
// class stays out of every shape as it always was. KeepVolume is written only when it is true, so
// a shape with keep_volume off, and the controller's, which ignores the setting (keptVolume),
// encodes byte for byte as it did before that setting existed. A change of the microVM block's
// storage class, keep_volume or metadata endpoint drifts each microVM issue pod and no other, and a
// change of an issue's sandbox drifts that issue's pod, from null to a microVM or back: drift of
// the sandbox kind, which drains, so each such pod keeps working until a release of it and its
// next pod takes the new block. A change of the block's metadata endpoint or compute class, or of
// the project's type, has the controller's next launch that installs nothing replace its pod, and
// a change of the block's storage class or keep_volume alone does not (relaunch, roundCovers).
type sandboxShape struct {
	RuntimeClass string                `json:"runtime_class"`
	ComputeClass string                `json:"compute_class"`
	StorageClass string                `json:"storage_class,omitempty"`
	KeepVolume   bool                  `json:"keep_volume,omitempty"`
	Metadata     *sandboxMetadataShape `json:"metadata,omitempty"`
}

// sandboxMetadataShape is the metadata endpoint a microVM pod's launcher serves, as its shape
// records it (MetadataEndpoint).
type sandboxMetadataShape struct {
	WorkloadPool     string `json:"workload_pool"`
	IdentityProvider string `json:"identity_provider"`
}

// podShape is the configuration a pod of kind is built from now, as its template's annotation
// records it: the image every container runs, the kind's own reservation (podKind.resources), the
// operator's volumes and mounts, the size of the pod's disk, and, for a pod that runs in a
// microVM, where that microVM runs and whether the pod keeps its volume (microVM, launch.microVM;
// nil for a gVisor pod, which records no sandbox), its disk's class an issue pod's alone
// (microVMDiskClass). An encoding failure is unreachable — every field is an API object, a string
// or a bool — and is logged and recorded as no shape, compared by image alone.
//
// Every field is settled when the runtime is built and never written again, so the runtime calls
// this once per kind and sandbox, as it is built, and keeps what it answers (podShapes,
// r.podShapes): the pod template that records a shape and the sweep that compares one read that
// string.
func podShape(r *Runtime, kind podKind, microVM *MicroVM) string {
	var where *sandboxShape
	if microVM != nil {
		where = &sandboxShape{
			RuntimeClass: microVMRuntimeClass, ComputeClass: microVM.ComputeClass, StorageClass: microVMDiskClass(kind, microVM),
			KeepVolume: keptVolume(kind, microVM),
		}
		if endpoint := microVM.Metadata; endpoint != nil {
			where.Metadata = &sandboxMetadataShape{WorkloadPool: endpoint.WorkloadPool, IdentityProvider: endpoint.IdentityProvider}
		}
	}
	var roles []string
	for _, role := range kind.roles(r) {
		if claim.IsDeploymentRole(role) {
			roles = append(roles, string(role))
		}
	}
	encoded, err := json.Marshal(podShapeRecord{
		Image:     r.image,
		Resources: kind.resources(r),
		Volumes:   r.pod.Volumes,
		Mounts:    r.pod.VolumeMounts,
		Disk:      r.volumeSize.String(),
		Sandbox:   where,
		Roles:     roles,
	})
	if err != nil {
		r.log.Error("sandbox runtime: the pod shape cannot be encoded; pods will be compared by image and roles alone", "error", err)
		return ""
	}
	return string(encoded)
}

// podShapeKey is what picks the shape a pod is built from and compared with (r.podShapes): its
// kind, and the sandbox it runs in. An issue pod has one shape per sandbox, and so has the
// controller's pod, whose sandbox is the project's type (SandboxConfig.Controller).
type podShapeKey struct {
	kind    podKind
	sandbox SandboxType
}

// podShapes are the shapes the runtime's pods are built from now, each encoded once (podShape):
// an issue pod's in gVisor and, where the configuration names a microvm block, in a microVM, and
// the controller's pod's in gVisor and, where the project's type is microvm
// (SandboxConfig.Controller), in a microVM. Without that last key a microVM controller's template
// would record no shape, which podShapeDrift reads as no drift, so no launch would ever move the
// controller's pod into or out of a microVM.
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

// shapeKey is the key of the shape l's pod is built from: its kind, in the sandbox prepare decided
// for it (launch.microVM), an issue pod's from its issue and the controller's from the project's
// type.
func (l launch) shapeKey() podShapeKey {
	if l.microVM != nil {
		return podShapeKey{kind: l.kind, sandbox: SandboxMicroVM}
	}
	return podShapeKey{kind: l.kind, sandbox: SandboxGVisor}
}

// storedShapeKey is the key of the shape the issue pod of the stored Sandbox u is compared with
// now: the issue pod's in the sandbox the configuration now gives the issue the Sandbox is labelled
// with (labelIssue, SandboxConfig.ofIssueLabel), the issue a launch decides its pod's sandbox from
// (prepare). PodDrift, its one caller, asks it only of a pod a round covers (roundCovers), an issue
// pod.
func (r *Runtime) storedShapeKey(u *unstructured.Unstructured) podShapeKey {
	label, _, _ := unstructured.NestedString(u.Object, "metadata", "labels", labelIssue)
	return podShapeKey{kind: issuePod{}, sandbox: r.sandboxConfig.ofIssueLabel(label)}
}

// ofIssueLabel is Of for the issue whose legion.dev/issue label holds label. The label holds an
// issue key as labelValue writes it, which past a label value's 63 characters is a hashed form.
// So the canary list is matched through that same form, and a key of any length reads as its
// launch decides it (prepare). Each reader of a stored issue Sandbox that asks where its issue's
// pod runs asks it: the shape that its pod is compared with (storedShapeKey), and the disk that the
// boot census compares it with (IssueDisks.templates).
func (c SandboxConfig) ofIssueLabel(label string) SandboxType {
	issue := label
	if i := slices.IndexFunc(c.CanaryIssues, func(key string) bool { return labelValue(key) == label }); i >= 0 {
		issue = c.CanaryIssues[i]
	}
	return c.Of(issue)
}

// podShapeDrift names what the pod of the Sandbox read as s was built from that the runtime would
// build a pod from otherwise now (want, podShape), one reason per key, each of the key's own kind:
// `image`, `resources`, `volumes`, `mounts`, `disk` or `sandbox`, with what the pod holds and
// would be handed now. `sandbox` is where a microVM pod runs (sandboxShape) and null for a gVisor
// pod, so a pod whose issue moved from one sandbox to the other reads null on one side. A
// recorded shape this daemon cannot read is one reason of its own kind
// (runtime.DriftUnreadableShape). Nil means nothing drifted.
//
// It reads the stored Sandbox's template, never the pod: GKE Autopilot rewrites a pod's
// requirements at admission, so a pod need not match the template it was made from, which is why
// the repository cache's own check reads the template too (templateResized).
//
// A template carrying no shape at all was written before this release, and is compared here by
// image alone, exactly as imageDrift compares a pod (its roles are read apart, from its launcher's
// command, rolesDrift): such a Sandbox never reads as having drifted resources, volumes or mounts,
// whatever its pod holds, since nothing recorded what it was built from and a guess would replace
// pods the operator never changed.
//
// Equality is semantic, not textual: a quantity spelled otherwise (1024Mi for 1Gi) is the same
// reservation and the same disk, and a configuration that encodes differently but means the same
// is no drift.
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

// shapeValue is one part of a shape as a drift reason names it: its own JSON, which is how the
// annotation holds it, so a reason names exactly what differs. An unencodable value is
// unreachable, since the value was decoded from that same JSON.
func shapeValue(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(encoded)
}

// sameQuantity is whether two spellings of a quantity are the same amount, so a disk written
// 1024Mi and one written 1Gi are no drift. A spelling neither Kubernetes nor this daemon can parse
// is compared as text.
func sameQuantity(held, want string) bool {
	if held == want {
		return true
	}
	heldQuantity, heldErr := resource.ParseQuantity(held)
	wantQuantity, wantErr := resource.ParseQuantity(want)
	return heldErr == nil && wantErr == nil && heldQuantity.Cmp(wantQuantity) == 0
}

// templateImageDrift is how a Sandbox written before this release is compared by image (its roles
// are compared apart, rolesDrift): the first container
// of its stored template — an init container or the pod's own — running an image other than the
// one this runtime launches every container with, as one reason of the image's kind. A pod is
// built whole from one image, so one container's drift is the pod's.
func templateImageDrift(s *sandbox, image string) runtime.DriftReasons {
	if other, drifted := imageOtherThan(&s.Spec.PodTemplate.Spec, image); drifted {
		return runtime.DriftReasons{{Kind: runtime.DriftImage, Text: "image " + other + ", now " + image}}
	}
	return nil
}

// shapeDrift is why the pod of the Sandbox read as s, a pod of the kind and sandbox key names, was
// built from a configuration other than the one such a pod is built from now: podShapeDrift
// against the shape the runtime computed for that key when it was built (r.podShapes).
//
// It is the one reading of a pod's shape, which both sides of a drifted pod's replacement take:
// the round names its reasons in the task it opens with (PodDrift, storedShapeKey), and a launch
// into a live pod no round covers that installs nothing replaces that pod when it answers anything
// (relaunch, launch.shapeKey, roundCovers). So the two can never disagree about whether a pod's
// shape has moved, or about which kind's shape, in which sandbox, it is compared with. A launch
// installing a stale-plugin pair into such a pod reads the image key of that same shape alone
// (podImageDrift).
func (r *Runtime) shapeDrift(s *sandbox, key podShapeKey) runtime.DriftReasons {
	return podShapeDrift(s, r.podShapes[key])
}

// podImageDrift is whether the pod of the Sandbox read as s was built from an image other than the
// one want names, want being the shape a pod of its kind is built from now (podShape,
// r.podShapes): the image its recorded shape holds, or, for a Sandbox whose template records no
// shape, the image a container of that template runs, read as templateImageDrift reads it
// (imageOtherThan). It is podShapeDrift's image key, read from the shape as data and never from
// the phrase podShapeDrift names it in.
//
// It is what a launch installing a stale-plugin pair into a live pod no round covers, the project
// controller's, replaces that pod for (relaunch). The install puts the release's plugins under the
// agent and nothing more: a pod built on another image would go on running another release's
// legion launcher as its process 1 and another release's Oh My Pi, where a fresh pod on the
// configured image carries the release's own launcher, Oh My Pi and plugins. A pod whose other
// facets alone drifted answers false, and that launch keeps it and installs into it.
//
// A recorded shape this daemon cannot read answers false as well: it names no image, and this
// reading guesses none. Such a launch then goes on as it did before this was asked: keptBy reads
// that same record, cannot read it either, and the launch replaces the pod as it replaces any pod
// whose template says nothing it can read.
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
// volumes and mounts, the disk, and the sandbox its issue's pod runs in — and rolesDrift, the
// roles its launcher runs), the leak check digest its install is held to (leakCheckDrift), the
// ServiceAccount the pod runs as (accountDrift), and what driftedInPod reads of the pod itself —
// the operator's volume and mount holding its role's overlays, the secrets broker's enrollment,
// the exchange identity, the session store, and the GitHub owners its gh volume projects a
// directory for. Beside them is the contract of the daemon that made the pod, read against the
// floor (floorDrift). The daemon opens an update round over the pod for a kind that breaks
// (runtime.DriftReasons.Breaks), and for the slot of a claim the pod was built without, which a
// start waits on (runtime.DriftKind.StartWaits, runtime.DriftReasons.OpensRound); a pod whose drift
// only drains otherwise keeps working until a release of it. The two facets whose worker cannot be
// reached at all stay a launch's business and are never a round's (movedInPod).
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
// holds. It reads nothing of the store: the slots the issue's plan names are a question of the
// pod, which the sweep asks once for each issue (PodSlotsDrift). The Sandbox itself is decoded
// only where the two shapes differ.
func (r *Runtime) PodDrift(_ context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	if err := k.Validate(); err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod drift: %w", err)
	}
	if k.Locator == nil {
		return nil, nil
	}
	if err := r.checkLocator(*k.Locator); err != nil {
		return nil, err
	}
	// The facets that are a launcher's own are read for the launcher of the claim's slot
	// (launcherOf), the agent's name, not its role: a keyed agent re-roled onto a step of another
	// role still runs in its own slot's container.
	slot, _ := k.Locator.Claim.Slot()
	launcher := launcherOf(slot)
	if !roundCovers(podKindFor(launcher)) {
		return nil, nil
	}
	return r.drift(k.Locator.Sandbox.Name, k.Locator.Sandbox.PodUID, []claim.Role{launcher}, string(k.Claim))
}

// IssuePodDrift satisfies runtime.IssuePodDriftReader: PodDrift's reading of the pod podUID of
// issue's Sandbox, asked by the issue alone, with the facets that are a role's own read for the
// launcher of each of slots (launcherOf, as PodDrift reads a claim's slot). It answers
// runtime.ErrPodGone as PodDrift does, and an error for an issue key no Sandbox name can be built
// from.
func (r *Runtime) IssuePodDrift(_ context.Context, issue, podUID string, slots []claim.Agent) (runtime.DriftReasons, error) {
	name, err := issueSandboxName(r.project, issue)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod drift of %s: %w", issue, err)
	}
	launchers := make([]claim.Role, 0, len(slots))
	for _, slot := range slots {
		launchers = append(launchers, launcherOf(slot))
	}
	return r.drift(name, podUID, launchers, issue)
}

// drift is PodDrift's reading of the issue pod podUID of the Sandbox named name, the facets that
// are a role's own read for each of roles, each reason once. of names what the caller reads it
// for, a claim or an issue, in an error.
func (r *Runtime) drift(name, podUID string, roles []claim.Role, of string) (runtime.DriftReasons, error) {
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
		// This round's own replacement, between its suspension and the pod's end: the pod is
		// there, and what it was built from is what the replacement is about to build again.
		return nil, nil
	}
	var drifted runtime.DriftReasons
	shape := r.storedShapeKey(u)
	annotations, _, _ := unstructured.NestedStringMap(u.Object, "spec", "podTemplate", "metadata", "annotations")
	if annotations[podShapeAnnotation] != r.podShapes[shape] {
		// Only a template whose recorded shape differs is decoded; shapeDrift reads that same
		// recorded shape against that same key's and answers nothing where the two are equal, so
		// the skipped decode hides no reason.
		s, err := decodeSandbox(u)
		if err != nil {
			return nil, fmt.Errorf("sandbox runtime: pod drift %s: %w", of, err)
		}
		// drift reads an issue pod alone (roundCovers), and a pod built before a role of the
		// deployment lacks only that role's launcher: the pod is read against the launchers it is
		// read for, a claim's slot's or each of the group's (launcherOf), and drifts on its roles
		// only where one of them is a launcher it was built without (rolesDrift). Every other role
		// keeps working in it.
		drifted = append(r.shapeDrift(s, shape), rolesDrift(s, roles)...)
	}
	// The leak check digest the pod records, read from the same stored template's annotations and,
	// where the template records none, from the Sandbox's record of the check this daemon pushed
	// into this very pod (recordedLeakChecker, leakCheckDrift). Such a pod keeps working: its
	// roles are told the digest it records while they push (keptPod.checker).
	drifted = append(drifted, r.leakCheckDrift(recordedLeakChecker(annotations, u.GetAnnotations(), string(pod.UID)))...)
	// The account the pod runs as is read from the live pod this call already holds, and both
	// sides go through serviceAccountOr, so a configured account left unset matches a pod on
	// `default` rather than reading every pod of the deployment as drifted (accountDrift). The
	// kind gate in PodDrift (!roundCovers) is what keeps the controller's pod out of this reason,
	// as it does of every other. Its kind breaks (runtime.DriftAccount): no role can keep working
	// in a pod on an account the operator replaced, so the round over it replaces the pod after the
	// read of its workspace whatever the read finds (R7 of #5285, spec v23).
	if account, accountDrifted := accountDrift(pod, r.pod.ServiceAccount); accountDrifted {
		drifted = append(drifted, runtime.DriftReason{Kind: runtime.DriftAccount, Text: "account " + account + ", now " + serviceAccountOr(r.pod.ServiceAccount)})
	}
	// The facets that are a launcher's own, for each launcher read (a claim's slot, launcherOf).
	// The exchange identity's kind breaks only where a launch of that launcher into this pod is
	// refused until a round replaces it (driftedFacets, runtime.DriftExchangeIdentity), and a
	// phrase two launchers read under different kinds is one reason, of the kind that breaks
	// (runtime.DriftReasons.Union).
	for _, role := range roles {
		for _, facet := range r.driftedFacets(pod, role) {
			drifted = drifted.Union(runtime.DriftReason{Kind: facet.kind, Text: facet.moved.String()})
		}
	}
	if reason, below := r.floorDrift(annotations); below {
		drifted = append(drifted, reason)
	}
	return drifted, nil
}

// contractAnnotation records on a pod template's metadata the daemon API contract of the daemon
// that made the pod (Contracts.Daemon, api.DaemonAPIVersion()). It is written where the template is
// built (podTemplate), so every pod this release makes carries it, and read against the floor
// (floorDrift). A template that carries none was made by a daemon before the record existed.
const contractAnnotation = "legion.dev/daemon-api-version"

// Contracts is what a pod's record of its maker is read against (floorDrift). Daemon is the
// contract this daemon speaks (api.DaemonAPIVersion()), which each pod it makes records
// (contractAnnotation). Floor is the oldest contract whose pods it can still run roles in
// (api.DaemonAPIFloor). FirstFloor is the contract a pod that records none counts as made at
// (api.DaemonAPIFirstFloor): it stands for every daemon before the record existed.
type Contracts struct{ Daemon, Floor, FirstFloor int }

// floorDrift is the floor's reason for a pod whose template's annotations are annotations, and
// whether the pod was made below the floor. A pod that records no contract counts as made at the
// first floor, so the move onto the release that began the record replaces no pod, and a later
// floor above the first replaces such a pod. A pod recorded above this daemon's own contract,
// after a pin moved back, is above the floor and gets no reason: a newer daemon's pod is no pod
// this one has declared it cannot serve. A record this daemon cannot read as a number is read as
// below the floor, since nothing shows the pod's maker is one this daemon can serve.
func (r *Runtime) floorDrift(annotations map[string]string) (runtime.DriftReason, bool) {
	floor := r.contracts.Floor
	raw, recorded := annotations[contractAnnotation]
	if !recorded {
		if r.contracts.FirstFloor >= floor {
			return runtime.DriftReason{}, false
		}
		return runtime.DriftReason{Kind: runtime.DriftFloor, Text: fmt.Sprintf("contract (no record, read as the first floor %d), below the floor %d",
			r.contracts.FirstFloor, floor)}, true
	}
	made, err := strconv.Atoi(raw)
	if err != nil {
		return runtime.DriftReason{Kind: runtime.DriftFloor, Text: fmt.Sprintf("contract %q (cannot be read), below the floor %d", raw, floor)}, true
	}
	if made >= floor {
		return runtime.DriftReason{}, false
	}
	return runtime.DriftReason{Kind: runtime.DriftFloor, Text: fmt.Sprintf("contract %d, below the floor %d", made, floor)}, true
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

// actState is what the API server holds now of act on the Sandbox named name (ReadAct).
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

// podTaken is whether the pod of uid is taken from the issue's Sandbox s, read from the stores or
// from the API server: there is no Sandbox, the Sandbox is Suspended — a suspension that landed
// takes the pod, whether or not the pod is still there to see — or the pod the Sandbox owns is
// another or none (pod, a same-named pod the Sandbox does not own being none). It is the one test of
// a taken pod: a round's replacement makes nothing of a pod that is taken (replaceRoundPod), and a
// recorded act that takes the pod is made once the pod is taken (actState).
func podTaken(s *sandbox, pod *corev1.Pod, uid string) bool {
	return s == nil || s.mode() == modeSuspended || !ownedBy(pod, s.UID) || string(pod.UID) != uid
}

// apiPod is the pod named name as the API server holds it now, nil where it holds none.
func (r *Runtime) apiPod(ctx context.Context, name string) (*corev1.Pod, error) {
	pod, err := r.kube.CoreV1().Pods(r.namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read pod %s: %w", name, err)
	}
	return pod, nil
}

// replaceRoundPod is the act ReplacePod and ReplaceIssuePod share: under the launch turn of the
// Sandbox named name, it ends that Sandbox's pod podUID as a finished update round's own
// replacement and waits until the cluster no longer has it. It answers nil having written nothing
// for a Sandbox that is absent or already suspended, and for a Sandbox whose own pod is not
// podUID. due is asked last, one statement before the suspension, and its error is returned
// having written nothing. key and of name what the caller replaces the pod for, the claim or the
// issue, in an error and on the line.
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
	// The pod the Sandbox owns, as every other reader of the two together takes it (viewOf): a
	// same-named pod it does not own is some earlier Sandbox's, and no pod of this round.
	v := r.viewOf(name, s)
	if podTaken(s, v.pod, podUID) {
		return nil
	}
	if err := due(ctx); err != nil {
		return err
	}
	if _, err := r.suspendOver(ctx, s, v.pod, displacing(v.pod.UID, roundReplacement)); err != nil {
		return fmt.Errorf("replace %s's pod: suspend its sandbox: %w", of, err)
	}
	if _, err := r.awaitPodGone(ctx, s); err != nil {
		return fmt.Errorf("replace %s's pod: wait out its pod: %w", of, err)
	}
	r.log.Info("sandbox runtime: the pod of a finished update round is replaced", "sandbox", name, "pod", v.pod.UID, key, of)
	return nil
}

// podKindFor is the kind of pod a claim of role runs in, the one decision a launch makes from its
// claim (prepare) and a round makes again from the locator it holds: the project controller's pod
// for the controller's claim, and the issue's pod for every workflow role.
func podKindFor(role claim.Role) podKind {
	if role == claim.RoleController {
		return controllerPod{}
	}
	return issuePod{}
}

// templateRoles are the roles the stored template of the Sandbox read as s builds its pod with
// (builtRoles). It reads every pod this layout builds, its template recording a shape or none, so
// a pod is judged by the roles it was built with, never by the roles the runtime has now. None is
// a template no launcher of this layout wrote.
func templateRoles(s *sandbox) []claim.Role {
	return builtRoles(s.Spec.PodTemplate.Spec)
}

// templateLacks answers, for a role, whether the Sandbox s's template was built without it: a
// template that holds roles (templateRoles) lacks each role it does not hold, and a template no
// launcher of this layout wrote holds none and lacks nothing. It is the one rule a launch into a
// kept pod (runtime.PodLacks, in relaunch), PodLacksRole and slotsDrift judge a pod by.
func templateLacks(s *sandbox) func(role claim.Role) bool {
	held := templateRoles(s)
	return func(role claim.Role) bool { return len(held) > 0 && !slices.Contains(held, role) }
}

// builtRoles are the roles a pod of spec runs: the --role values its launcher container's command
// names (issuePod.launcherContainer writes one for each role of the launch,
// controllerPod.launcherContainer the controller's), read off a running pod's spec or off a stored
// template's alike.
func builtRoles(spec corev1.PodSpec) []claim.Role {
	var roles []claim.Role
	for _, container := range spec.Containers {
		for i := 0; i+1 < len(container.Command); i++ {
			if container.Command[i] == "--role" {
				roles = append(roles, claim.Role(container.Command[i+1]))
				i++
			}
		}
	}
	return roles
}

// rolesDrift is the one reason a pod built before a role of the deployment drifts by: where
// roles (the launchers the pod is read for, drift's: the slot of a claim, or of each claim of the
// group, launcherOf) hold one that the Sandbox s's template was built without, `roles <the
// template's>, without <each such role>`, of the kind a start waits on (runtime.DriftRoles, which
// drains and opens a round at once). A pod read for launchers it was built with gets no reason,
// whatever roles the deployment defined since: those roles keep working in it, and a slot or role
// it lacks waits for it only once a start or a claim that needs it does (the outbox's
// roleWaitsForItsPod; internal/daemon's groupDrift adds that start's reason).
func rolesDrift(s *sandbox, roles []claim.Role) runtime.DriftReasons {
	held := templateRoles(s)
	var lacking []claim.Role
	for _, role := range roles {
		if !slices.Contains(held, role) && !slices.Contains(lacking, role) {
			lacking = append(lacking, role)
		}
	}
	if len(lacking) == 0 {
		return nil
	}
	return runtime.DriftReasons{{Kind: runtime.DriftRoles, Text: "roles " + runtime.JoinRoles(held) + ", without " + runtime.JoinRoles(lacking)}}
}

// PodSlotsDrift satisfies runtime.PlanSlotsDrift: why the pod k's process runs in drifts from the
// slots its issue's plan in force names (slotsDrift), from one read of that plan's agents
// (Store.PlanAgents), and a read of the App of each agent's first step whose name no role has
// (agentSlots). The daemon's sweep asks it once for each issue's pod, beside PodDrift of each
// claim in it, so a sweep reads each issue's plan once for its pod rather than once for each
// claim. A read that fails is returned, and the caller decides on the pod's other reasons alone.
// It answers nothing for a claim with no process, for a pod no round covers, and for a Sandbox
// the informers no longer hold, which PodDrift answers as gone. Nor does it for a Sandbox
// suspended, and it reads no plan for one: its pod is on its way out, as PodDrift answers it —
// the round's own replacement in flight, whose next launch builds the pod again from the plan in
// force, or a pod gone — and a slot the ending pod lacks would open a round over a pod being
// deleted.
func (r *Runtime) PodSlotsDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	if err := k.Validate(); err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod slots drift: %w", err)
	}
	if k.Locator == nil {
		return nil, nil
	}
	if err := r.checkLocator(*k.Locator); err != nil {
		return nil, err
	}
	if slot, _ := k.Locator.Claim.Slot(); !roundCovers(podKindFor(launcherOf(slot))) {
		return nil, nil
	}
	issue, ok := k.Locator.Claim.IssueKey()
	if !ok {
		return nil, nil
	}
	u, err := r.storedObject(k.Locator.Sandbox.Name)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod slots drift %s: %w", k.Claim, err)
	}
	if u == nil {
		return nil, nil
	}
	if mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode"); mode == modeSuspended {
		return nil, nil
	}
	agents, err := r.store.PlanAgents(ctx, r.project, issue)
	if err != nil {
		return nil, fmt.Errorf("sandbox runtime: pod slots drift %s: read the agents of its issue's plan: %w", k.Claim, err)
	}
	return r.slotsDrift(ctx, issue, agents, u)
}

// slotsDrift is the one reason a pod built before an agent of its issue's plan drifts by: where the
// plan in force of issue names agents (Store.PlanAgents) one of whose names no role of the runtime
// has (agentSlots), and the template of the stored Sandbox u lacks a slot of that name
// (templateLacks), `slots <the template's>, now <the slots a launch of the issue binds now>`, of
// the kind of a pod built before a role of the deployment (runtime.DriftRoles), which drains and
// opens a round at once (runtime.DriftKind.StartWaits): the template's roles are its launchers,
// one for each slot. So the update round opens over the pod, whose read keeps a pod that holds
// work, and a start of that agent, which waits while its pod lacks its slot (runtime.PodLacks, in
// the launch and in the outbox's wait for its pod), waits for that round alone. A slot
// the template holds and the plan no longer names is no reason, since the pod still runs every
// agent there is, and neither is a template no launcher of this layout wrote, which binds none.
// Where the plan names no agent beside the runtime's roles, as a plan of roles alone does, it
// decodes nothing. Its slots are the ones a launch builds (agentSlots, as issueSlots takes them),
// so an agent whose first step's role names no App on issue, which no build gives a slot, is no
// reason either: a round over it would build the same pod again, and the next sweep would open
// another. A read of the plan that fails there is returned, as PodSlotsDrift returns its own.
func (r *Runtime) slotsDrift(ctx context.Context, issue string, agents map[claim.Agent]claim.Role, u *unstructured.Unstructured) (runtime.DriftReasons, error) {
	slots, err := r.agentSlots(ctx, issue, r.issueRoles, agents)
	if err != nil {
		return nil, err
	}
	if len(slots) == 0 {
		return nil, nil
	}
	s, err := decodeSandbox(u)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(slots, templateLacks(s)) {
		return nil, nil
	}
	now := append(slices.Clone(r.issueRoles), slots...)
	return runtime.DriftReasons{{Kind: runtime.DriftRoles, Text: "slots " + runtime.JoinRoles(templateRoles(s)) + ", now " + runtime.JoinRoles(now)}}, nil
}

// PodLacksRole satisfies runtime.IssuePodRoles: the uid of the issue's live pod (livePod) whose
// template was built without name (templateLacks), and true; "" and false where the issue has no
// Sandbox, no live pod, or a pod built with name, and for a template no launcher of this layout
// wrote, which binds none. It reads the informers' stores alone and makes no API call. The outbox
// asks name both as the slot of a claim (claim.Token.Slot, the agent its token ends in, which can
// be a name no role has, such as the second implementer of a plan, `implementer-2`) and as the role
// of a start's step, whose own resources (its role_config_files overlays among them) a pod built
// without it lacks as it lacks a slot of that name: a slot is named by its agent, not by its
// step's role, and the claim's token names the slot alone.
func (r *Runtime) PodLacksRole(issue string, name claim.Role) (string, bool) {
	sandbox, err := issueSandboxName(r.project, issue)
	if err != nil {
		return "", false
	}
	s, err := r.storedSandbox(sandbox)
	if err != nil || s == nil {
		return "", false
	}
	pod := r.storedPod(sandbox)
	if !livePod(s, pod) {
		return "", false
	}
	if !templateLacks(s)(name) {
		return "", false
	}
	return string(pod.UID), true
}

// SlotWaitsForCredential satisfies runtime.IssuePodRoles: the uid of the issue's pod whose
// launcher of slot is connected and said in its hello no credential wait (slotLauncher), and
// false; "" and true where that launcher waits, or where no launcher of the slot is connected. A
// slot slotLauncher refuses is the error: an answer that it waits would let a re-role into it
// start with no credential wait.
func (r *Runtime) SlotWaitsForCredential(issue string, slot claim.Agent) (string, bool, error) {
	hello, connected, err := r.slotLauncher(issue, slot)
	if err != nil {
		return "", false, fmt.Errorf("the credential wait of the slot %s of %s: %w", slot, issue, err)
	}
	if !connected || hello.credentialWait {
		return "", true, nil
	}
	return hello.podUID, false, nil
}

var _ runtime.SlotCredentialChecks = (*Runtime)(nil)

// SlotChecksCredential satisfies runtime.SlotCredentialChecks: the uid of the issue's pod whose
// launcher of slot is connected and said in its hello it answers no credential check
// (slotLauncher), and false; "" and true where that launcher answers one, or where no launcher of
// the slot is connected. A slot slotLauncher refuses is the error.
func (r *Runtime) SlotChecksCredential(issue string, slot claim.Agent) (string, bool, error) {
	hello, connected, err := r.slotLauncher(issue, slot)
	if err != nil {
		return "", false, fmt.Errorf("the credential check of the slot %s of %s: %w", slot, issue, err)
	}
	if !connected || hello.credentialCheck {
		return "", true, nil
	}
	return hello.podUID, false, nil
}

// slotLauncher is what the connected launcher of slot of issue said in its hello (launchers.helloOf),
// and false where no launcher of the slot is connected. The launchers are held by the claim of
// their slot (LauncherResolver), so the token of the agent slot names is the key. It refuses a
// slot no claim token of the issue carries (claim.AgentToken), and a project no token spells: no
// launcher serves such a slot. It reads the launchers this runtime accepted and makes no API call.
func (r *Runtime) slotLauncher(issue string, slot claim.Agent) (launcherHello, bool, error) {
	project, err := claim.ProjectToken(r.project)
	if err != nil {
		return launcherHello{}, false, err
	}
	token, err := issuePod{}.claimToken(project, issue, slot)
	if err != nil {
		return launcherHello{}, false, err
	}
	hello, connected := r.launchers.helloOf(token)
	return hello, connected, nil
}
