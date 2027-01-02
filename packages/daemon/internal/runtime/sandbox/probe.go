package sandbox

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	labelProbe            = "legion.dev/probe"
	probeContainer        = "probe"
	probeLogLines         = 100
	probeLogReadBytes     = 1 << 20
	probeLogBytes         = 64 << 10
	probeTerminationGrace = 5
	probeCommandReserve   = time.Minute
	probeStartupBudget    = 5 * time.Minute
)

var definitiveWaiting = map[string]bool{"InvalidImageName": true, "ErrImageNeverPull": true}

var pullWaiting = map[string]bool{"ErrImagePull": true, "ImagePullBackOff": true}

const imageNotFound = `rpc error: code = NotFound desc = failed to pull and unpack image "([^"]+)": (?:failed to resolve reference "([^"]+)"|failed to resolve image): (.+): not found$`

var (
	pullNotFound       = regexp.MustCompile(`^(?:Back-off pulling image "[^"]+": ErrImagePull: )?` + imageNotFound)
	pullFailedNotFound = regexp.MustCompile(`^Failed to pull image "[^"]+": ` + imageNotFound)
)

func namesOneReference(pattern *regexp.Regexp, message string) bool {
	m := pattern.FindStringSubmatch(message)
	return m != nil && m[1] == m[3] && (m[2] == "" || m[2] == m[1])
}

func registryHasNoImage(w *corev1.ContainerStateWaiting, events []corev1.Event) bool {
	if w == nil || !pullWaiting[w.Reason] || !namesOneReference(pullNotFound, w.Message) {
		return false
	}
	var pulls int32
	for _, event := range events {
		if event.Reason == "Failed" && namesOneReference(pullFailedNotFound, event.Message) {
			pulls += eventCount(event)
		}
	}
	return pulls >= 2
}

var digestHex = regexp.MustCompile(`^[0-9a-f]{64}$`)

type ImageProbe struct {
	Contract           int
	Budget             time.Duration
	CommandBudget      time.Duration
	commandReserve     time.Duration
	startupBudget      time.Duration
	onPhase            func(string)
	Retry              bootprobe.Retry
	RoleReferences     promptrefs.Names
	RequireResumeInCWD bool
	Resources          corev1.ResourceRequirements
	image              string
	blockWork          bool
}

func probeCommandBudget(budget time.Duration) time.Duration {
	return budget - probeCommandReserve
}

func (p ImageProbe) commandReserveDuration() time.Duration {
	if p.commandReserve > 0 {
		return p.commandReserve
	}
	return probeCommandReserve
}

func (p ImageProbe) commandBudget() time.Duration {
	return p.Budget - p.commandReserveDuration()
}

func (p ImageProbe) startupBudgetDuration() time.Duration {
	if p.startupBudget > p.Budget {
		return p.startupBudget
	}
	if p.startupBudget > 0 {
		return p.Budget
	}
	return probeStartupBudget
}

// ProbeImage: the daemon retries if it cannot finish reading the returned stream within 1 MiB. It
// keeps a separate, redacted tail for diagnostics.
func (r *Runtime) ProbeImage(ctx context.Context, p ImageProbe) (bootprobe.ImageReport, error) {
	if p.Contract < 1 || p.Budget <= 0 || p.Retry.Initial <= 0 || p.Retry.Max < p.Retry.Initial {
		return bootprobe.ImageReport{}, errors.New("image probe: a contract, a positive budget, and a positive retry wait are required")
	}
	if p.Budget <= p.commandReserveDuration() {
		return bootprobe.ImageReport{}, fmt.Errorf("image probe: budget %s must exceed command reserve %s", p.Budget, p.commandReserveDuration())
	}
	if p.RoleReferences.Zero() {
		return bootprobe.ImageReport{}, errors.New("image probe: ImageProbe.RoleReferences is required: the references of the role prompts a pod is handed")
	}
	if _, err := promptrefs.Decode(p.RoleReferences.Encode()); err != nil {
		return bootprobe.ImageReport{}, fmt.Errorf("image probe: ImageProbe.RoleReferences: %w", err)
	}
	var report bootprobe.ImageReport
	waits, reason := 0, ""
	for _, probe := range r.imageProbes(p) {
		got, err := r.probeOneImage(ctx, probe)
		if err != nil {
			return bootprobe.ImageReport{}, err
		}
		if probe.image == r.image {
			report = got
		}
		waits += got.CapacityWaits
		reason = cmp.Or(got.CapacityReason, reason)
	}
	report.CapacityWaits, report.CapacityReason = waits, reason
	return report, nil
}

func (r *Runtime) imageProbes(p ImageProbe) []ImageProbe {
	p.image, p.blockWork = r.image, false
	vm := r.sandboxConfig.MicroVM
	if vm == nil || vm.BlockWork == nil {
		return []ImageProbe{p}
	}
	block := p
	block.image, block.blockWork = vm.BlockWork.workerImage(r.image), true
	if block.image == r.image {
		return []ImageProbe{block}
	}
	return []ImageProbe{p, block}
}

func (r *Runtime) probeOneImage(ctx context.Context, p ImageProbe) (bootprobe.ImageReport, error) {
	_, hex, _ := strings.Cut(p.image, "@sha256:")
	if !digestHex.MatchString(hex) {
		return bootprobe.ImageReport{}, fmt.Errorf("image probe: image %q is not pinned by a sha256 digest", p.image)
	}
	digest := "sha256:" + hex
	name := probeName(r.project, hex, r.probeRun)
	subject := "worker image"
	if p.blockWork {
		subject = "Block work's worker image"
	}
	var report bootprobe.ImageReport
	waits, reason := 0, ""
	err := bootprobe.Run(ctx, subject, p.Retry, r.log, func(ctx context.Context) bootprobe.Outcome {
		outcome := r.probeAttempt(ctx, p, name, digest)
		switch {
		case outcome.Passed:
			report = outcome.Report
		case outcome.Waiting != "":
			waits, reason = waits+1, outcome.Waiting
		}
		return outcome
	})
	switch {
	case err != nil && p.blockWork && p.image != r.image:
		return bootprobe.ImageReport{}, fmt.Errorf("runtime.kubernetes.sandbox.microvm.block_work.worker_image %s: %w", p.image, err)
	case err != nil && p.blockWork:
		return bootprobe.ImageReport{}, fmt.Errorf("runtime.kubernetes.image %s, which runtime.kubernetes.sandbox.microvm.block_work also runs: %w", p.image, err)
	case err != nil:
		return bootprobe.ImageReport{}, err
	}
	report.CapacityWaits, report.CapacityReason = waits, reason
	return report, nil
}

func probeName(project, hex, run string) string {
	prefix, suffix := "legion-probe-", "-"+hex[:12]
	if run != "" {
		suffix += "-" + run
	}
	return prefix + dnsName(project, maxNameLength-len(prefix)-len(suffix)) + suffix
}

type Prober struct{ r *Runtime }

func NewProber(ctx context.Context, rc *rest.Config, opts Options) (*Prober, error) {
	c, err := clients(rc)
	if err != nil {
		return nil, err
	}
	return newProber(ctx, c, opts, clock.Real())
}

func newProber(ctx context.Context, c runtimeClients, opts Options, clk clock.Clock) (*Prober, error) {
	r, err := configureProber(opts)
	if err != nil {
		return nil, err
	}
	r.clock = clk
	run := make([]byte, 4)
	if _, err := rand.Read(run); err != nil {
		return nil, fmt.Errorf("sandbox runtime: draw the probe run: %w", err)
	}
	r.probeRun = fmt.Sprintf("%x", run)
	if err := r.startInformers(ctx, c); err != nil {
		return nil, err
	}
	return &Prober{r: r}, nil
}

func (p *Prober) ProbeImage(ctx context.Context, probe ImageProbe) (bootprobe.ImageReport, error) {
	return p.r.ProbeImage(ctx, probe)
}

func (r *Runtime) ProbeInputDigest(p ImageProbe) (string, error) {
	p.CommandBudget = p.commandBudget()
	probes := r.imageProbes(p)
	in := struct {
		Pod                podTemplate
		BlockWorkPod       *podTemplate `json:",omitempty"`
		PaneNATSUser       string
		RequireSessionID   bool
		RequireResumeInCWD bool
	}{
		Pod:                r.probeManifest("", probes[0], time.Time{}).Spec.PodTemplate,
		PaneNATSUser:       r.natsUser,
		RequireSessionID:   r.agentSecrets != nil && r.agentSecrets.ExchangeAudience != "",
		RequireResumeInCWD: p.RequireResumeInCWD,
	}
	if len(probes) > 1 {
		block := r.probeManifest("", probes[1], time.Time{}).Spec.PodTemplate
		in.BlockWorkPod = &block
	}
	data, err := json.Marshal(in)
	if err != nil {
		return "", fmt.Errorf("encode boot probe inputs: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func (p *Prober) ProbeInputDigest(probe ImageProbe) (string, error) {
	return p.r.ProbeInputDigest(probe)
}

func (r *Runtime) probeAttempt(ctx context.Context, p ImageProbe, name, digest string) bootprobe.Outcome {
	if err := r.await(ctx, p.Budget, "the pod of an earlier probe sandbox "+name+" to go", func(context.Context) (bool, error) {
		pod := r.storedPod(name)
		if pod == nil {
			return true, nil
		}
		s, err := r.storedSandbox(name)
		return s != nil && ownedBy(pod, s.UID), err
	}); err != nil {
		return unlessStopped(ctx, err, "probe sandbox "+name)
	}
	manifest := func() (*unstructured.Unstructured, error) {
		now := r.now()
		commandProbe := p
		commandProbe.CommandBudget = p.commandBudget()
		return encodeProbe(r.probeManifest(name, commandProbe, now.Add(p.startupBudgetDuration()+p.Budget+apiTimeout)))
	}
	uid, outcome, created := r.createProbe(ctx, name, digest, manifest, p.Budget)
	if !created {
		return outcome
	}
	defer func() {
		deleting, cancel := context.WithTimeout(context.WithoutCancel(ctx), apiTimeout)
		defer cancel()
		background := metav1.DeletePropagationBackground
		err := r.sandboxClient().Delete(deleting, name, metav1.DeleteOptions{
			PropagationPolicy: &background, Preconditions: &metav1.Preconditions{UID: &uid},
		})
		failure := fault.Kubernetes(fault.KubeProbeDelete, err)
		if err != nil && failure.Class != fault.Gone && !failure.RecognizedTransient() {
			r.log.Warn("sandbox runtime: failed to delete the probe sandbox", "sandbox", name, "err", err)
		}
	}()

	var (
		seen      bool
		finished  *corev1.Pod
		verdict   *bootprobe.Outcome
		readErr   error
		mountRead time.Time
	)
	startupBudget := p.startupBudgetDuration()
	if p.onPhase != nil {
		p.onPhase("startup")
	}
	err := r.await(ctx, startupBudget, "probe pod "+name+" to start", func(context.Context) (bool, error) {
		s, err := r.storedSandbox(name)
		if err != nil {
			readErr = err
			return false, err
		}
		live := s != nil && s.UID == uid && s.DeletionTimestamp == nil
		switch {
		case live:
			seen = true
		case seen || (s != nil && s.UID == uid):
			verdict = &bootprobe.Outcome{Detail: fmt.Sprintf("probe sandbox %s vanished before its pod started", name)}
			return true, nil
		default:
			return false, nil
		}
		pod := r.storedPod(name)
		if !ownedBy(pod, uid) {
			return false, nil
		}
		if terminal(pod) {
			finished = pod
			return true, nil
		}
		if probeStarted(pod) {
			return true, nil
		}
		if stuck := r.stuck(ctx, pod, name, digest, p.image, &mountRead); stuck != nil {
			verdict = stuck
			return true, nil
		}
		return false, nil
	})
	switch {
	case ctx.Err() != nil:
		return bootprobe.Outcome{}
	case readErr != nil:
		return bootprobe.Outcome{Detail: fmt.Sprintf("probe sandbox %s: %v", name, readErr)}
	case err != nil:
		return bootprobe.Outcome{Detail: r.unstarted(ctx, name, uid, startupBudget)}
	case verdict != nil:
		return *verdict
	}
	if finished == nil {
		if p.onPhase != nil {
			p.onPhase("command")
		}
		err = r.await(ctx, p.Budget, "probe pod "+name+" to finish", func(context.Context) (bool, error) {
			s, err := r.storedSandbox(name)
			if err != nil {
				readErr = err
				return false, err
			}
			live := s != nil && s.UID == uid && s.DeletionTimestamp == nil
			switch {
			case live:
				seen = true
			case seen || (s != nil && s.UID == uid):
				verdict = &bootprobe.Outcome{Detail: fmt.Sprintf("probe sandbox %s vanished before its pod finished", name)}
				return true, nil
			default:
				return false, nil
			}
			pod := r.storedPod(name)
			if !ownedBy(pod, uid) {
				return false, nil
			}
			if terminal(pod) {
				finished = pod
				return true, nil
			}
			return false, nil
		})
		switch {
		case ctx.Err() != nil:
			return bootprobe.Outcome{}
		case readErr != nil:
			return bootprobe.Outcome{Detail: fmt.Sprintf("probe sandbox %s: %v", name, readErr)}
		case err != nil:
			return bootprobe.Outcome{Detail: r.unfinished(ctx, name, uid, p.Budget)}
		case verdict != nil:
			return *verdict
		}
	}
	transcript, logErr := r.readProbeTranscript(ctx, name)
	return r.judge(name, digest, finished, transcript, logErr, p)
}

func kubeletFailure(pod *corev1.Pod) string {
	if pod.Status.Phase != corev1.PodFailed {
		return ""
	}
	if pod.Status.Reason != "" {
		return pod.Status.Reason + ": " + pod.Status.Message
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.DisruptionTarget && condition.Status == corev1.ConditionTrue {
			return fmt.Sprintf("marked a disruption target (%s)", condition.Reason)
		}
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == probeContainer && status.State.Terminated != nil {
			return ""
		}
	}
	return "its container " + probeContainer + " never ran to an exit"
}

func imageRefusal(digest, format string, args ...any) bootprobe.Outcome {
	return bootprobe.Outcome{Refusal: fmt.Errorf("worker image %s failed its probe: %s", digest, fmt.Sprintf(format, args...))}
}

func apiOutcome(digest string, failure fault.Error, doing string) bootprobe.Outcome {
	if failure.Class == fault.Permanent {
		return imageRefusal(digest, "%s: %v", doing, failure.Err)
	}
	return bootprobe.Outcome{Detail: fmt.Sprintf("%s: %v", doing, failure.Err)}
}

func unlessStopped(ctx context.Context, err error, detail string) bootprobe.Outcome {
	if ctx.Err() != nil {
		return bootprobe.Outcome{}
	}
	return bootprobe.Outcome{Detail: fmt.Sprintf("%s: %v", detail, err)}
}

func (r *Runtime) createProbe(ctx context.Context, name, digest string, manifest func() (*unstructured.Unstructured, error), budget time.Duration) (types.UID, bootprobe.Outcome, bool) {
	if err := r.releaseHolds("create probe sandbox " + name); err != nil {
		return "", bootprobe.Outcome{Refusal: err}, false
	}
	create := func() (types.UID, error) {
		object, err := manifest()
		if err != nil {
			return "", err
		}
		created, err := r.sandboxClient().Create(ctx, object, metav1.CreateOptions{})
		if err != nil {
			return "", err
		}
		return created.GetUID(), nil
	}
	uid, err := create()
	if err == nil {
		return uid, bootprobe.Outcome{}, true
	}
	doing := "create probe sandbox " + name
	created := fault.Kubernetes(fault.KubeProbeCreate, err)
	if !created.RecognizedTransient() {
		return "", apiOutcome(digest, created, doing), false
	}
	existing, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", apiOutcome(digest, fault.Kubernetes(fault.KubeProbeGet, err), "read the existing probe sandbox "+name), false
	}
	if owner, ok := existing.GetLabels()[labelProject]; owner != r.project {
		belongs := "no Legion project"
		if ok {
			belongs = "project " + owner
		}
		return "", imageRefusal(digest, "probe sandbox %s already exists and belongs to %s, not %s; not deleting it", name, belongs, r.project), false
	}
	leftover := existing.GetUID()
	r.log.Info("sandbox runtime: deleting a leftover probe sandbox from an earlier boot before probing the worker image",
		"sandbox", name, "uid", leftover)
	background := metav1.DeletePropagationBackground
	err = r.sandboxClient().Delete(ctx, name, metav1.DeleteOptions{
		PropagationPolicy: &background, Preconditions: &metav1.Preconditions{UID: &leftover},
	})
	failure := fault.Kubernetes(fault.KubeProbeDelete, err)
	if err != nil && failure.Class != fault.Gone && !failure.RecognizedTransient() {
		return "", apiOutcome(digest, failure, "delete the leftover probe sandbox "+name), false
	}
	if err := r.await(ctx, budget, "the leftover probe sandbox "+name+" and its pod to go", func(context.Context) (bool, error) {
		s, err := r.storedSandbox(name)
		return s == nil && r.storedPod(name) == nil, err
	}); err != nil {
		return "", unlessStopped(ctx, err, "leftover probe sandbox "+name), false
	}
	if uid, err = create(); err != nil {
		return "", apiOutcome(digest, fault.Kubernetes(fault.KubeProbeCreate, err), doing), false
	}
	return uid, bootprobe.Outcome{}, true
}

const mountRecheck = 15 * time.Second

func (r *Runtime) stuck(ctx context.Context, pod *corev1.Pod, name, digest, image string, mountRead *time.Time) *bootprobe.Outcome {
	w := probeWaiting(pod)
	if w != nil && definitiveWaiting[w.Reason] {
		unusable := imageRefusal(digest, "pod %s %s, container %s waiting: %s", name, phaseOf(pod), probeContainer, w.Reason)
		return &unusable
	}
	if w != nil && w.Reason == "CreateContainerConfigError" && missingObject(w.Message) {
		refused := bootprobe.Outcome{Refusal: fmt.Errorf("the probe pod %s cannot configure its container %s (waiting: %s), a ConfigMap or Secret it reads being missing: %s",
			name, probeContainer, w.Reason, w.Message)}
		return &refused
	}
	if pod.Status.Phase != corev1.PodPending {
		return nil
	}
	scheduling := schedulingBlockOf(pod, r.pod.Volumes)
	switch scheduling.kind {
	case schedulingMissingClaim:
		return r.volumeRefusal(name, scheduling.volume, scheduling.message)
	case schedulingUnboundClaims:
		return nil
	case schedulingClaimInUse:
		refused := bootprobe.Outcome{Refusal: fmt.Errorf("the probe pod %s cannot be placed: a ReadWriteOncePod claim it mounts is held by another pod, and every Legion pod mounts the claims runtime.kubernetes.pod.volumes gives volumes %s from, so they must be ReadWriteMany: %s",
			name, strings.Join(r.blockClaims(), ", "), scheduling.message)}
		return &refused
	case schedulingCapacity, schedulingOtherRefusal:
		if r.now().Sub(scheduling.since) > r.bootTimeout {
			waiting := bootprobe.Outcome{Waiting: fmt.Sprintf("probe pod %s is Unschedulable: %s", name, scheduling.message)}
			return &waiting
		}
	}
	if pod.Spec.NodeName == "" || r.now().Sub(*mountRead) < mountRecheck {
		return nil
	}
	*mountRead = r.now()
	events, err := r.podEvents(ctx, pod)
	if err != nil {
		return nil
	}
	if registryHasNoImage(w, events) {
		missing := imageRefusal(digest, "the registry does not have image %s: pod %s %s, container %s waiting: %s: %s",
			image, name, phaseOf(pod), probeContainer, w.Reason, w.Message)
		return &missing
	}
	secret := ProvidersSecretName(r.project)
	if failure := providersMountFailure(events, secret); failure != "" {
		refused := bootprobe.Outcome{Refusal: fmt.Errorf("the probe pod %s cannot mount the providers Secret %s, whose keys every pod mounts (%s): %s",
			name, secret, strings.Join(r.providersEntries(), ", "), r.providersMountFault(failure))}
		return &refused
	}
	if volume, message := missingVolume(events); message != "" {
		return r.blockVolumeRefusal(pod, name, volume, message)
	}
	if refused := r.shareRefusal(pod, name, events); refused != nil {
		return refused
	}
	return nil
}

func providersMountFailure(events []corev1.Event, secret string) string {
	for _, event := range events {
		if event.Reason != "FailedMount" || !strings.Contains(event.Message, `volume "`+providersVolume+`"`) {
			continue
		}
		if strings.Contains(event.Message, `secret "`+secret+`" not found`) || strings.Contains(event.Message, `secrets "`+secret+`" not found`) ||
			strings.Contains(event.Message, missingSecretKey) {
			return event.Message
		}
	}
	return ""
}

const missingSecretKey = "references non-existent secret key: "

func (r *Runtime) missingProvidersKey(message string) (before, setting string, missing bool) {
	before, key, missing := strings.Cut(message, missingSecretKey)
	if !missing {
		return message, "", false
	}
	return before, r.providersEntryOf(strings.TrimSpace(key)), true
}

func (r *Runtime) providersMountFault(failure string) string {
	_, setting, missingKey := r.missingProvidersKey(failure)
	switch {
	case !missingKey:
		return "the kubelet reports the Secret is not there"
	case setting != "":
		return "the kubelet reports the Secret holds no key for " + setting
	}
	return "the kubelet reports the Secret lacks a key the pod mounts, one no setting names"
}

var mountedVolume = regexp.MustCompile(`volume "([^"]+)"`)

func missingVolume(events []corev1.Event) (volume, message string) {
	for _, event := range events {
		if event.Reason != "FailedMount" {
			continue
		}
		named := mountedVolume.FindStringSubmatch(event.Message)
		if named == nil || named[1] == providersVolume || !missingObject(event.Message) {
			continue
		}
		return named[1], event.Message
	}
	return "", ""
}

var missingObjectForm = regexp.MustCompile(`(configmaps?|secrets?) "[^"]*" not found|couldn't find key \S+ in (ConfigMap|Secret) `)

func missingObject(message string) bool {
	return missingObjectForm.MatchString(message) ||
		strings.Contains(message, "configmap references non-existent config key: ") ||
		strings.Contains(message, "references non-existent secret key: ")
}

type schedulingBlockKind uint8

const (
	schedulingNone schedulingBlockKind = iota
	schedulingCapacity
	schedulingMissingClaim
	schedulingUnboundClaims
	schedulingClaimInUse
	schedulingOtherRefusal
)

type schedulingBlock struct {
	kind            schedulingBlockKind
	since           time.Time
	message, volume string
}

func (r *Runtime) schedulingBlock(pod *corev1.Pod) schedulingBlock {
	if pod == nil {
		return schedulingBlock{}
	}
	return schedulingBlockOf(pod, pod.Spec.Volumes)
}

func schedulingBlockOf(pod *corev1.Pod, volumes []corev1.Volume) schedulingBlock {
	if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodPending || pod.Spec.NodeName != "" {
		return schedulingBlock{}
	}
	c := podCondition(pod, corev1.PodScheduled)
	if c == nil || c.Status != corev1.ConditionFalse || c.Reason != corev1.PodReasonUnschedulable {
		return schedulingBlock{}
	}
	block := schedulingBlock{kind: schedulingOtherRefusal, since: scheduledSince(pod, c), message: c.Message}
	switch volume := missingClaim(pod.Name, volumes, c.Message); {
	case volume != "":
		block.kind, block.volume = schedulingMissingClaim, volume
	case strings.Contains(c.Message, unboundClaims) && mountsBlockClaim(volumes):
		block.kind = schedulingUnboundClaims
	case strings.Contains(c.Message, readWriteOncePodInUse) && mountsBlockClaim(volumes):
		block.kind = schedulingClaimInUse
	case schedulerLacksCapacity(c.Message):
		block.kind = schedulingCapacity
	}
	return block
}

var schedulerCapacityReason = regexp.MustCompile(`(?:^|, )[1-9][0-9]* (?:Insufficient (?:cpu|memory|ephemeral-storage)|Too many pods)(?:, |\.(?: |$)|$)`)

func schedulerLacksCapacity(message string) bool {
	reasons, _, _ := strings.Cut(message, "preemption: ")
	if _, aggregate, ok := strings.Cut(reasons, " nodes are available: "); ok {
		reasons = aggregate
	}
	return schedulerCapacityReason.MatchString(reasons)
}

func scheduledSince(pod *corev1.Pod, condition *corev1.PodCondition) time.Time {
	if condition.LastTransitionTime.IsZero() {
		return pod.CreationTimestamp.Time
	}
	return condition.LastTransitionTime.Time
}

func (s schedulingBlock) waitingForRoom(now time.Time, boot time.Duration) bool {
	return s.kind == schedulingCapacity && now.Sub(s.since) > boot
}

func (s schedulingBlock) roomDetail(pod *corev1.Pod) string {
	return fmt.Sprintf("pod %s (uid %s) is waiting for room in the cluster (PodScheduled=False Unschedulable: %s)", pod.Name, pod.UID, s.message)
}

var missingClaimForm = regexp.MustCompile(`persistentvolumeclaim "([^"]+)" (not found|is being deleted|bound to non-existent persistentvolume)`)

func missingClaim(pod string, volumes []corev1.Volume, message string) string {
	named := missingClaimForm.FindStringSubmatch(message)
	if named == nil {
		return ""
	}
	for _, v := range volumes {
		switch {
		case v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == named[1]:
			return v.Name
		case v.Ephemeral != nil && pod+"-"+v.Name == named[1]:
			return v.Name
		}
	}
	return ""
}

const unboundClaims = "pod has unbound immediate PersistentVolumeClaims"

const readWriteOncePodInUse = "PersistentVolumeClaim with ReadWriteOncePod access mode already in-use by another pod"

func mountsBlockClaim(volumes []corev1.Volume) bool {
	return slices.ContainsFunc(volumes, func(v corev1.Volume) bool { return v.PersistentVolumeClaim != nil || v.Ephemeral != nil })
}

func (r *Runtime) blockClaims() []string {
	var claims []string
	for _, v := range r.pod.Volumes {
		if v.PersistentVolumeClaim != nil {
			claims = append(claims, v.Name)
		}
	}
	return claims
}

func podHasVolume(pod *corev1.Pod, volume string) bool {
	return slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == volume })
}

func (r *Runtime) shareRefusal(pod *corev1.Pod, name string, events []corev1.Event) *bootprobe.Outcome {
	mounted := sharesMountedSince(events)
	claims := len(r.blockClaims())
	var newest *corev1.Event
	for i := range events {
		event := &events[i]
		if event.Reason != "FailedMount" || !shareMountFailed(event.Message) || !eventTime(*event).After(mounted) ||
			(csiFailure(event.Message) && eventCount(*event) < 2) {
			continue
		}
		named := mountedVolume.FindStringSubmatch(event.Message)
		if named == nil || named[1] == providersVolume {
			continue
		}
		v, ok := r.blockVolumeNamed(named[1])
		switch {
		case ok && v.NFS == nil && v.PersistentVolumeClaim == nil:
			continue
		case !ok && (claims == 0 || podHasVolume(pod, named[1])):
			continue
		}
		if newest == nil || eventTime(*event).After(eventTime(*newest)) {
			newest = event
		}
	}
	if newest == nil {
		return nil
	}
	return r.blockVolumeRefusal(pod, name, mountedVolume.FindStringSubmatch(newest.Message)[1], newest.Message)
}

func sharesMountedSince(events []corev1.Event) time.Time {
	var since time.Time
	for _, event := range events {
		if (event.Reason == "Pulling" || event.Reason == "Pulled") && eventTime(event).After(since) {
			since = eventTime(event)
		}
	}
	return since
}

func eventCount(event corev1.Event) int32 {
	if event.Series != nil && event.Series.Count > event.Count {
		return event.Series.Count
	}
	return event.Count
}

func csiFailure(message string) bool {
	return strings.Contains(message, `" : rpc error: code = `) && !strings.Contains(message, `" : mount failed: `)
}

func eventTime(event corev1.Event) time.Time {
	switch {
	case event.Series != nil && !event.Series.LastObservedTime.IsZero():
		return event.Series.LastObservedTime.Time
	case !event.LastTimestamp.IsZero():
		return event.LastTimestamp.Time
	case !event.EventTime.IsZero():
		return event.EventTime.Time
	}
	return event.CreationTimestamp.Time
}

var retryableCSICode = regexp.MustCompile(`" : rpc error: code = (Canceled|DeadlineExceeded|Unavailable|ResourceExhausted|Aborted) `)

func shareMountFailed(message string) bool {
	if strings.Contains(message, `" : mount failed: `) {
		return true
	}
	return strings.Contains(message, `" : rpc error: code = `) && !retryableCSICode.MatchString(message)
}

func (r *Runtime) blockVolumeNamed(volume string) (corev1.Volume, bool) {
	i := slices.IndexFunc(r.pod.Volumes, func(v corev1.Volume) bool { return v.Name == volume })
	if i < 0 {
		return corev1.Volume{}, false
	}
	return r.pod.Volumes[i], true
}

func (r *Runtime) blockVolumeRefusal(pod *corev1.Pod, name, volume, message string) *bootprobe.Outcome {
	if _, ok := r.blockVolumeNamed(volume); ok || podHasVolume(pod, volume) {
		return r.volumeRefusal(name, volume, message)
	}
	claims := r.blockClaims()
	switch len(claims) {
	case 0:
		return r.volumeRefusal(name, volume, message)
	case 1:
		return r.volumeRefusal(name, claims[0], message)
	}
	refused := bootprobe.Outcome{Refusal: fmt.Errorf("the probe pod %s cannot mount PersistentVolume %q, bound to one of the claims runtime.kubernetes.pod.volumes gives volumes %s from: %s",
		name, volume, strings.Join(claims, ", "), message)}
	return &refused
}

func (r *Runtime) volumeRefusal(name, volume, message string) *bootprobe.Outcome {
	from := "which runtime.kubernetes.pod.volumes does not name"
	if i := slices.IndexFunc(r.pod.Volumes, func(v corev1.Volume) bool { return v.Name == volume }); i >= 0 {
		from = "which runtime.kubernetes.pod.volumes gives it from " + volumeSources(r.pod.Volumes[i])
	}
	refused := bootprobe.Outcome{Refusal: fmt.Errorf("the probe pod %s cannot mount volume %q, %s: %s", name, volume, from, message)}
	return &refused
}

func volumeSources(v corev1.Volume) string {
	switch {
	case v.ConfigMap != nil:
		return fmt.Sprintf("ConfigMap %q", v.ConfigMap.Name)
	case v.Secret != nil:
		return fmt.Sprintf("Secret %q", v.Secret.SecretName)
	case v.Projected != nil:
		var sources []string
		for _, source := range v.Projected.Sources {
			switch {
			case source.ConfigMap != nil:
				sources = append(sources, fmt.Sprintf("ConfigMap %q", source.ConfigMap.Name))
			case source.Secret != nil:
				sources = append(sources, fmt.Sprintf("Secret %q", source.Secret.Name))
			}
		}
		if len(sources) == 0 {
			return "a projected volume with no ConfigMap or Secret source"
		}
		return strings.Join(sources, " and ")
	case v.PersistentVolumeClaim != nil:
		return fmt.Sprintf("PersistentVolumeClaim %q", v.PersistentVolumeClaim.ClaimName)
	case v.NFS != nil:
		return fmt.Sprintf("NFS export %s:%s", v.NFS.Server, v.NFS.Path)
	}
	return "a source of another kind"
}

func (r *Runtime) unfinished(ctx context.Context, name string, uid types.UID, budget time.Duration) string {
	pod := r.storedPod(name)
	if !ownedBy(pod, uid) {
		detail := fmt.Sprintf("probe sandbox %s has no pod after %s", name, budget)
		if s, err := r.storedSandbox(name); err == nil && s != nil {
			if ready := s.condition(conditionReady); ready != nil {
				detail += fmt.Sprintf("; sandbox Ready=%s %s: %s", ready.Status, ready.Reason, ready.Message)
			}
		}
		return detail
	}
	detail := fmt.Sprintf("probe pod %s still %s after %s", name, phaseOf(pod), budget)
	if w := probeWaiting(pod); w != nil && w.Reason != "" {
		detail += fmt.Sprintf(" (container %s waiting: %s)", probeContainer, w.Reason)
	}
	detail += "; events: " + r.events(ctx, pod)
	if tail, err := r.probeLog(ctx, name); err == nil && tail != "" {
		detail += "; log tail: " + tail
	}
	return detail
}

func probeWaiting(pod *corev1.Pod) *corev1.ContainerStateWaiting {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == probeContainer && status.State.Waiting != nil {
			return status.State.Waiting
		}
	}
	return nil
}

func probeStarted(pod *corev1.Pod) bool {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == probeContainer {
			return status.State.Running != nil || status.State.Terminated != nil
		}
	}
	return false
}

func (r *Runtime) unstarted(ctx context.Context, name string, uid types.UID, budget time.Duration) string {
	pod := r.storedPod(name)
	if !ownedBy(pod, uid) {
		return fmt.Sprintf("probe pod %s did not start within %s: no pod", name, budget)
	}
	detail := fmt.Sprintf("probe pod %s did not start within %s (phase %s)", name, budget, phaseOf(pod))
	if waiting := probeWaiting(pod); waiting != nil && waiting.Reason != "" {
		detail += fmt.Sprintf(" (container %s waiting: %s)", probeContainer, waiting.Reason)
	}
	return detail
}

type probeTranscript struct {
	evidence, tail string
	incomplete     string
}

func (r *Runtime) readProbeTranscript(ctx context.Context, name string) (probeTranscript, error) {
	reading, cancel := call(ctx)
	defer cancel()
	stream, err := r.kube.CoreV1().Pods(r.namespace).GetLogs(name, &corev1.PodLogOptions{Container: probeContainer}).Stream(reading)
	if err != nil {
		return probeTranscript{}, err
	}
	defer stream.Close()
	raw, cut, readErr := redact.ReadBounded(stream, probeLogReadBytes)
	tail, _ := lastBytes(bytes.NewReader(raw), probeLogBytes)
	tail, _ = redact.Bytes(strings.TrimSpace(redact.Read(tail, cut)), probeLogBytes)
	switch {
	case readErr != nil:
		detail, _ := redact.Bytes(readErr.Error(), 512)
		return probeTranscript{tail: tail, incomplete: "probe log read interrupted: " + detail}, nil
	case cut:
		return probeTranscript{tail: tail, incomplete: fmt.Sprintf("probe log exceeds %d bytes", probeLogReadBytes)}, nil
	}
	return probeTranscript{evidence: string(raw), tail: tail}, nil
}

func (r *Runtime) probeLog(ctx context.Context, name string) (string, error) {
	reading, cancel := call(ctx)
	defer cancel()
	lines := int64(probeLogLines)
	stream, err := r.kube.CoreV1().Pods(r.namespace).GetLogs(name, &corev1.PodLogOptions{Container: probeContainer, TailLines: &lines}).Stream(reading)
	if err != nil {
		return "", err
	}
	defer stream.Close()
	text, err := lastBytes(io.LimitReader(stream, probeLogReadBytes), probeLogBytes)
	if err != nil {
		return "", err
	}
	var past [1]byte
	_, err = io.ReadFull(stream, past[:])
	return strings.TrimSpace(redact.Read(text, err != io.EOF)), nil
}

func lastBytes(r io.Reader, keep int) (string, error) {
	buf, dropped, err := tailBytes(r, keep)
	if err != nil || !dropped {
		return string(buf), err
	}
	rest, _ := dropCutHead(buf)
	return "…\n" + string(rest), nil
}

func dropCutHead(kept []byte) (rest []byte, atLine bool) {
	if newline := bytes.IndexByte(kept, '\n'); newline >= 0 {
		return kept[newline+1:], true
	}
	if end := slices.IndexFunc(kept, redact.EndsURLByte); end >= 0 {
		return kept[end+1:], false
	}
	return nil, false
}

func tailBytes(r io.Reader, keep int) ([]byte, bool, error) {
	buf := make([]byte, 0, 2*keep)
	chunk := make([]byte, keep)
	dropped := false
	for {
		n, err := io.ReadFull(r, chunk)
		buf = append(buf, chunk[:n]...)
		if len(buf) > keep {
			dropped = true
			buf = append(buf[:0], buf[len(buf)-keep:]...)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return buf, dropped, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
}

var undefinedFlag = regexp.MustCompile(`(?:unknown flag|flag provided but not defined): (-\S+)`)

func (r *Runtime) judge(name, digest string, pod *corev1.Pod, transcript probeTranscript, logErr error, p ImageProbe) bootprobe.Outcome {
	logTail := transcript.tail
	if why := kubeletFailure(pod); why != "" {
		return bootprobe.Outcome{Detail: fmt.Sprintf("pod %s Failed: %s; the kubelet ended it, not the image — log tail: %s", name, why, logTail)}
	}
	if logErr != nil {
		return apiOutcome(digest, fault.Kubernetes(fault.KubeProbePodLog, logErr), fmt.Sprintf("read probe pod %s's log", name))
	}
	if transcript.incomplete != "" {
		return bootprobe.Outcome{Detail: fmt.Sprintf("pod %s has no verdict: %s — log tail: %s", name, transcript.incomplete, logTail)}
	}
	if pod.Status.Phase == corev1.PodFailed {
		ended, exit := "", int32(0)
		for _, status := range pod.Status.ContainerStatuses {
			if t := status.State.Terminated; status.Name == probeContainer && t != nil {
				ended = fmt.Sprintf(" (container %s terminated: %s, exit code %d)", probeContainer, t.Reason, t.ExitCode)
				exit = t.ExitCode
			}
		}
		if exit == bootprobe.NoVerdictExit {
			noVerdict, _ := bootprobe.NoVerdict(logTail)
			return bootprobe.Outcome{Detail: fmt.Sprintf("pod %s exited %d with no verdict: %s — log tail: %s", name, exit, noVerdict, logTail)}
		}
		if flag := undefinedFlag.FindStringSubmatch(logTail); flag != nil {
			return imageRefusal(digest, "pod %s Failed%s: its legion CLI has no %s, a flag this daemon's probe passes: build the image from this daemon's commit — log tail: %s",
				name, ended, flag[1], logTail)
		}
		if role, why, ok := bootprobe.RoleOverlaysRefused(logTail); ok {
			return bootprobe.Outcome{Refusal: fmt.Errorf("the probe pod %s refused role %s's Oh My Pi overlays: %s; the probe pod mounts runtime.kubernetes.pod's volumes as every pod does, so the %s's Oh My Pi would not start: add the file to the ConfigMap its mount serves, or correct role_config_files.%s — log tail: %s",
				name, role, why, role, role, logTail)}
		}
		if refused := r.unreadableShares(name, pod); refused != nil {
			return *refused
		}
		return imageRefusal(digest, "pod %s Failed%s — log tail: %s", name, ended, logTail)
	}
	result, err := bootprobe.ParseResult(transcript.evidence)
	switch {
	case errors.Is(err, bootprobe.ErrMissingResult):
		return imageRefusal(digest, "pod %s Succeeded without printing %s — log tail: %s", name, bootprobe.OKPrefix, logTail)
	case errors.Is(err, bootprobe.ErrUnconfirmedContract):
		return imageRefusal(digest, "pod %s Succeeded without confirming daemon API contract %d (its legion CLI predates the check) — log tail: %s", name, p.Contract, logTail)
	case err != nil:
		return imageRefusal(digest, "pod %s Succeeded with invalid probe evidence: %v — log tail: %s", name, err, logTail)
	}
	if result.Contract != p.Contract {
		return imageRefusal(digest, "pod %s Succeeded but confirmed daemon API contract %d, this daemon requires %d — log tail: %s", name, result.Contract, p.Contract, logTail)
	}
	if mark := result.AgentModels; mark != bootprobe.AgentModelsResolved {
		if mark == "" {
			mark = "none"
		}
		return imageRefusal(digest, "pod %s Succeeded without resolving the prompt-named agents' models (its OK line's agent-models mark: %s, where the daemon's probe requires %s) — log tail: %s",
			name, mark, bootprobe.AgentModelsResolved, logTail)
	}
	if !result.ExtensionsDiscovered {
		return imageRefusal(digest, "pod %s Succeeded without the extensions=discovered mark: its legion CLI predates the discovery-on pod lane and its profile links the plugins a pod names explicitly, which a pod of this daemon would load twice — build the image from this daemon's commit — log tail: %s",
			name, logTail)
	}
	if r.probeChecksVirtualWorkspace(p) && !result.VwsdRunnable {
		return imageRefusal(digest, "pod %s Succeeded without the %s mark: its legion CLI did not confirm it can run %s, which a virtual workspace pod needs — build the image from this daemon's commit — log tail: %s",
			name, bootprobe.VwsdRunnableMark, VWSDBinary, logTail)
	}
	switch mark := result.Capabilities; mark {
	case bootprobe.CapabilitiesAll:
	case "":
		return imageRefusal(digest, "pod %s Succeeded without checking the capability list (its legion CLI predates the check): build the image from this daemon's commit — log tail: %s", name, logTail)
	default:
		return imageRefusal(digest, "pod %s Succeeded without checking the whole capability list (its OK line's capabilities mark: %s, where the daemon's probe requires %s) — log tail: %s",
			name, mark, bootprobe.CapabilitiesAll, logTail)
	}
	if result.ModelFallback == "" {
		return imageRefusal(digest, "pod %s Succeeded without reporting model-fallback — log tail: %s", name, logTail)
	}
	if r.natsUser != "" {
		switch got := result.NATSUser; got {
		case r.natsUser:
		case "":
			return imageRefusal(digest, "pod %s named no nkey user, where the pane seed the daemon hands every pod is user %s: its legion CLI predates the probe's nats-nkey-user line: build the image from this daemon's commit — log tail: %s",
				name, r.natsUser, logTail)
		default:
			got, _ = redact.Bytes(got, 512)
			return bootprobe.Outcome{Refusal: fmt.Errorf("the probe pod %s read nkey user %s through its NATS_NKEY_SEED_FILE, the providers Secret %s's NATS_NKEY_SEED, where the pane seed the daemon hands every pod is user %s: put that seed in that key — log tail: %s",
				name, got, ProvidersSecretName(r.project), r.natsUser, logTail)}
		}
	}
	version, _ := redact.Bytes(result.OmpVersion, 512)
	sessionID, resumeInCWD := result.SessionID, result.ResumeInCWD
	if r.agentSecrets != nil && r.agentSecrets.ExchangeAudience != "" && sessionID != bootprobe.OmpFlagTaken {
		return imageRefusal(digest, "%s — log tail: %s", sessionIDRefusal(name, version, sessionID), logTail)
	}
	if p.RequireResumeInCWD && resumeInCWD != bootprobe.OmpFlagTaken {
		return imageRefusal(digest, "%s — log tail: %s", resumeInCWDRefusal(name, version, resumeInCWD), logTail)
	}
	report := bootprobe.ImageReport{ModelFallback: result.ModelFallback}
	r.log.Info("sandbox runtime: the worker image passed its probe", "image", p.image, "sandbox", name,
		"daemon-api-version", result.Contract, "session-storage", result.SessionStorage, "extensions-discovered", result.ExtensionsDiscovered,
		"agent-models", result.AgentModels, "capabilities", result.Capabilities, "vwsd-runnable", result.VwsdRunnable, "model-fallback", report.ModelFallback,
		"omp-version", version, "omp-session-id", sessionID, "omp-resume-in-cwd", resumeInCWD, "log", logTail)
	return bootprobe.Outcome{Passed: true, Report: report}
}

func ompFlagEvidence(version, mark, state, flag string) string {
	knownVersion := version != "" && version != bootprobe.OmpVersionUnread
	omp := "its Oh My Pi, whose version the probe could not read,"
	if knownVersion {
		omp = "its Oh My Pi, " + version + ","
	}
	switch state {
	case bootprobe.OmpFlagAbsent:
		return omp + " does not take " + flag + " (" + mark + "=absent: its help lists no such flag)"
	case bootprobe.OmpFlagUnread:
		return "the probe could not read whether " + omp + " takes " + flag + " (" + mark + "=unread: the log tail says why)"
	case "":
		if knownVersion {
			return fmt.Sprintf("its legion CLI predates the %s mark: its OK line reports Oh My Pi %s and nothing that shows it takes %s", mark, version, flag)
		}
		return fmt.Sprintf("its legion CLI predates the %s mark and reports no Oh My Pi version, so nothing shows that its Oh My Pi takes %s", mark, flag)
	default:
		return fmt.Sprintf("its OK line for %s says %s=%s, where the daemon's probe requires %s", omp, mark, state, bootprobe.OmpFlagTaken)
	}
}

func sessionIDRefusal(name, version, flag string) string {
	return fmt.Sprintf("pod %s Succeeded, but %s; runtime.kubernetes.agent_secrets.exchange_audience is set, so the daemon starts each new Oh My Pi role of a pod that carries the exchange identity "+
		"with --session-id <id> and resumes one by its recorded file with --resume <id>, "+
		"and an Oh My Pi without the flag stops at it (unknown flag: --session-id), so no such role would start: "+
		"use a worker image built with an Oh My Pi that takes --session-id (the cybermonklabs/oh-my-pi releases from v18.18.6-sami.20261117-074351) and a legion that reports it, "+
		"or unset runtime.kubernetes.agent_secrets.exchange_audience", name, ompFlagEvidence(version, "omp-session-id", flag, "--session-id"))
}

func resumeInCWDRefusal(name, version, flag string) string {
	return fmt.Sprintf("pod %s Succeeded, but %s; this deployment runs Oh My Pi roles, and the daemon resumes each with --resume-in-cwd, "+
		"so that the session runs in its launch directory rather than in the directory it was saved in, and an Oh My Pi without the flag stops at it (unknown flag: --resume-in-cwd), so no resumed role would start: "+
		"use a worker image built with an Oh My Pi that takes --resume-in-cwd (the cybermonklabs/oh-my-pi releases from v18.18.6-sami.20261203-024609) and a legion that reports it",
		name, ompFlagEvidence(version, "omp-resume-in-cwd", flag, "--resume-in-cwd"))
}

const unreadableMounts = "reading mounts file: "

func (r *Runtime) unreadableShares(name string, pod *corev1.Pod) *bootprobe.Outcome {
	var shares []string
	for _, v := range r.pod.Volumes {
		if v.NFS != nil || v.PersistentVolumeClaim != nil {
			shares = append(shares, fmt.Sprintf("%q (%s)", v.Name, volumeSources(v)))
		}
	}
	if len(shares) == 0 {
		return nil
	}
	for _, status := range pod.Status.ContainerStatuses {
		t := status.State.Terminated
		if status.Name != probeContainer || t == nil || t.Reason != "StartError" || !strings.Contains(t.Message, unreadableMounts) {
			continue
		}
		refused := bootprobe.Outcome{Refusal: fmt.Errorf("the probe pod %s could not start its container %s over its mounts, which gVisor could not read: check the shares runtime.kubernetes.pod.volumes gives it, %s, are readable from the node: %s",
			name, probeContainer, strings.Join(shares, ", "), t.Message)}
		return &refused
	}
	return nil
}

type probeSandbox struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              probeSpec `json:"spec"`
}

type probeSpec struct {
	PodTemplate    podTemplate `json:"podTemplate"`
	OperatingMode  string      `json:"operatingMode"`
	ShutdownPolicy string      `json:"shutdownPolicy"`
	ShutdownTime   metav1.Time `json:"shutdownTime"`
}

var probeOwned = map[string]bool{bootprobe.ImageProbeRunVariable: true}

func (r *Runtime) probeChecksVirtualWorkspace(p ImageProbe) bool {
	return r.sandboxConfig.Virtual != nil && (!p.blockWork || p.image == r.image)
}

func (r *Runtime) probeOperatorEnv() []corev1.EnvVar {
	return composeEntry(r.operatorEnv(), settingsOverlays, func(operator string) string { return cmp.Or(operator, runtime.NoSettingsFile) })
}

func (r *Runtime) probeManifest(name string, p ImageProbe, shutdown time.Time) probeSandbox {
	labels := map[string]string{labelProject: r.project, labelProbe: "image"}
	providers, providersMounts := r.providers()
	command := []string{r.tools.Legion, "probe-image", "--daemon-api-version", strconv.Itoa(p.Contract), "--plugin-root", legionPlugin, "--envoy-plugin-root", envoyPlugin, "--pod-safety"}
	if p.CommandBudget > 0 {
		command = append(command, "--probe-budget", p.CommandBudget.String())
	}
	if r.mountsProviders() {
		command = append(command, "--provider-env-dir", ProvidersDir)
	}
	command = append(command, "--role-references", p.RoleReferences.Encode(), "--role-namespaces", RoleProbeDir)
	if r.testPostgres {
		command = append(command, "--test-postgres", RoleProbeDir+"/"+launcher.TestPGDirName)
	}
	if r.probeChecksVirtualWorkspace(p) {
		command = append(command, "--virtual-workspace")
	}
	for _, role := range r.launcherRoles() {
		for _, value := range runtime.RoleOverlayValues(role, r.roleConfigFiles[role], r.experimentVariants) {
			command = append(command, bootprobe.RoleConfigFilesFlag, bootprobe.RoleConfigFilesValue(string(role), value.Files))
		}
	}
	if p.blockWork {
		command = append([]string{"/bin/sh", "-ec", blockWorkProbeScript, blockWorkProbeName, workDiskSeedTool, workDiskLauncher}, command...)
	}
	container := corev1.Container{
		Name:            probeContainer,
		Image:           cmp.Or(p.image, r.image),
		Command:         command,
		Env:             slices.Concat(r.probeOperatorEnv(), r.providersPointers(), r.sessionDSNPointer(), []corev1.EnvVar{{Name: bootprobe.ImageProbeRunVariable, Value: bootprobe.ImageProbeRunBoot}}),
		VolumeMounts:    slices.Concat([]corev1.VolumeMount{{Name: roleProbeVolume, MountPath: RoleProbeDir}}, providersMounts, r.pod.VolumeMounts),
		Resources:       p.Resources,
		SecurityContext: restrictedContainer(),
	}
	kubeletLiteral(&container)
	return probeSandbox{
		TypeMeta:   metav1.TypeMeta{APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: labels},
		Spec: probeSpec{
			OperatingMode:  modeRunning,
			ShutdownPolicy: "Delete",
			ShutdownTime:   metav1.NewTime(shutdown.UTC().Truncate(time.Second)),
			PodTemplate: podTemplate{
				Metadata: podMetadata{Labels: labels, Annotations: map[string]string{doNotDisruptAnnotation: "true"}},
				Spec: corev1.PodSpec{
					RestartPolicy:                 corev1.RestartPolicyNever,
					TerminationGracePeriodSeconds: new(int64(probeTerminationGrace)),
					AutomountServiceAccountToken:  new(false),
					ServiceAccountName:            r.pod.ServiceAccount,
					EnableServiceLinks:            new(false),
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: new(true), RunAsUser: new(int64(podUser)), RunAsGroup: new(int64(podUser)), FSGroup: new(int64(podUser)),
					},
					RuntimeClassName:  new(gvisor),
					NodeSelector:      r.nodeSelector(),
					Tolerations:       r.tolerations(),
					PriorityClassName: r.scheduling.PriorityClass,
					Volumes:           slices.Concat([]corev1.Volume{{Name: roleProbeVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}, providers, r.pod.Volumes),
					Containers:        []corev1.Container{container},
				},
			},
		},
	}
}

func encodeProbe(s probeSandbox) (*unstructured.Unstructured, error) {
	object, err := k8sruntime.DefaultUnstructuredConverter.ToUnstructured(&s)
	if err != nil {
		return nil, fmt.Errorf("encode probe sandbox %s: %w", s.Name, err)
	}
	return &unstructured.Unstructured{Object: object}, nil
}
