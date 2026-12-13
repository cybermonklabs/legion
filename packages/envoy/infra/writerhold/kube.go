package writerhold

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

// The clustered hub as the deployment names it (the deployment's envoy-cluster program, through
// gcp:ClusteredNatsHub): namespace envoy, the StatefulSet envoy-nats, whose pods are envoy-nats-<i>,
// and the chart's ConfigMap envoy-nats-config, which holds the configuration each pod runs.
const (
	DefaultNamespace   = "envoy"
	DefaultStatefulSet = "envoy-nats"
	DefaultConfigMap   = "envoy-nats-config"
	// MonitorPort is nats-server's HTTP monitoring port, ClientPort its client port.
	MonitorPort = 8222
	ClientPort  = 4222
)

// The start gate as the hub's pods run it (gcp's clusteredHubStartGate, startgate.Script): the init
// container start-gate, which holds a server whose store holds no data until a release names a
// recovery id; the pod's annotation that releases it, which the gate reads through a downward API
// file; and the key of the chart's ConfigMap that holds the hub's bootstrap release.
const (
	startGateContainer  = "start-gate"
	startGateRelease    = "envoy-start-gate-release"
	bootstrapReleaseKey = "bootstrap-release"
)

// Forwarder opens a local address that reaches a port of a pod, as kubectl port-forward does
// through the API server's pods/portforward subresource. The hold reaches each hub pod's monitoring
// and client ports this way alone: the hub's NetworkPolicy admits no pod to 8222, and the operator's
// Role grants port-forward to the hub's pods by name (resourceNames).
type Forwarder interface {
	// Forward opens address, host:port, which reaches port of pod in namespace until stop is
	// called.
	Forward(ctx context.Context, namespace, pod string, port int) (address string, stop func(), err error)
}

// KubeHub is the clustered hub, read through the Kubernetes API: the Host a real run takes. Its
// StatefulSet's pods are the declared servers, each reached through Forward; its ConfigMap and
// StatefulSet are their Source; each pod's claim, its volume and that volume's persistent disk,
// read through Disks, are its store; and each restart is an eviction under the hub's disruption
// budget. For the recovery mode it also reads each pod's start gate, restarts a pod by a delete
// and releases a pod's gate by its annotation (RecoveryHost).
type KubeHub struct {
	Client      kubernetes.Interface
	Namespace   string
	StatefulSet string
	ConfigMap   string
	Forward     Forwarder
	// Disks reads each claim's persistent disk id: ComputeDisks in a real run. With none, every
	// claim's read is UNKNOWN.
	Disks Disks
	// Retry is the pause between two evictions the disruption budget refused, 5 s when zero.
	Retry time.Duration
	// inCluster is true when Client and Forward are the in-cluster configuration's, the operator's
	// Job's own ServiceAccount (openOperator, operatorConfig), and false for KUBECONFIG's. The
	// source-closure proof reads only through a KubeHub that is (operatorIdentity).
	inCluster bool
}

// KubeHub is a Host whose stores are persistent disks and that runs the recovery mode's
// operations: were it no DiskHost, every hub-restore step of a real run would be UNKNOWN, and were
// it no RecoveryHost, every `hold set --recovery`.
var (
	_ Host         = KubeHub{}
	_ DiskHost     = KubeHub{}
	_ RecoveryHost = KubeHub{}
)

// KubeHub is the source-closure proof's reach of a real run's hub, under the in-cluster identity
// alone.
var _ closureHost = KubeHub{}

// Servers are the declared servers: the StatefulSet's pods by its own spec (statefulSetPods). A
// StatefulSet that cannot be read, or that declares no replica count, is UNKNOWN.
func (h KubeHub) Servers(ctx context.Context) ([]string, error) {
	set, err := h.Client.AppsV1().StatefulSets(h.Namespace).Get(ctx, h.StatefulSet, metav1.GetOptions{})
	if err != nil {
		return nil, unknownf(StepPreflight, err, "read StatefulSet %s/%s", h.Namespace, h.StatefulSet)
	}
	return statefulSetPods(set)
}

// statefulSetPods are set's pods, by the ordinals its controller gives them: replicas of them, from
// spec.ordinals.start (0 when unset). A StatefulSet that declares no replica count is UNKNOWN.
func statefulSetPods(set *appsv1.StatefulSet) ([]string, error) {
	if set.Spec.Replicas == nil || *set.Spec.Replicas < 1 {
		return nil, unknownf(StepPreflight, nil, "StatefulSet %s/%s declares no replica count", set.Namespace, set.Name)
	}
	start := int32(0)
	if set.Spec.Ordinals != nil {
		start = set.Spec.Ordinals.Start
	}
	pods := make([]string, *set.Spec.Replicas)
	for i := range pods {
		pods[i] = set.Name + "-" + strconv.Itoa(int(start)+i)
	}
	return pods, nil
}

// Reach forwards port of pod (Forward), which stop closes.
func (h KubeHub) Reach(ctx context.Context, pod string, port int) (string, func(), error) {
	address, stop, err := h.Forward.Forward(ctx, h.Namespace, pod, port)
	if err != nil {
		what := strconv.Itoa(port)
		switch port {
		case MonitorPort:
			what = "monitoring"
		case ClientPort:
			what = "client"
		}
		return "", nil, fmt.Errorf("forward %s's %s port: %w", pod, what, err)
	}
	return address, stop, nil
}

// PersistentDisks are the disks behind the hub's claims (Disks), which makes KubeHub a DiskHost.
func (h KubeHub) PersistentDisks() Disks { return h.Disks }

// operatorIdentity is nil when h reaches the hub through the in-cluster configuration, the
// operator's Job's own ServiceAccount, and otherwise says that it reaches it through KUBECONFIG's:
// a person's own login is evidence of the person's, never the operator's, as with the serving
// broker's read (BrokerRoute).
func (h KubeHub) operatorIdentity() error {
	if !h.inCluster {
		return errors.New("the hub's Kubernetes client is KUBECONFIG's, not the in-cluster configuration of the operator's Job")
	}
	return nil
}

// incarnation reads pod's incarnation with the get on the hub's pods the deployment grants the
// operator: the pod's UID, and its nats container's id and restart count, which a new pod, a new
// container and a container restarted in place each change. A pod that cannot be read, or whose
// nats container is not running or reports no container id, is its error.
func (h KubeHub) incarnation(ctx context.Context, pod string) (serverIncarnation, error) {
	p, err := h.Client.CoreV1().Pods(h.Namespace).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return serverIncarnation{}, fmt.Errorf("read pod %s/%s: %w", h.Namespace, pod, err)
	}
	for _, s := range p.Status.ContainerStatuses {
		if s.Name != natsContainer {
			continue
		}
		if s.State.Running == nil || s.ContainerID == "" {
			return serverIncarnation{}, fmt.Errorf("pod %s's nats container is not running with a container id (container id %q)", pod, s.ContainerID)
		}
		return serverIncarnation{PodUID: string(p.UID), ContainerID: s.ContainerID, RestartCount: s.RestartCount}, nil
	}
	return serverIncarnation{}, fmt.Errorf("pod %s reports no status of its nats container", pod)
}

// Source reads the configuration the hub's pods run from the hub's own records: the ConfigMap the
// nats container mounts and the StatefulSet that says how each pod starts, through h.Client, the
// two gets by name the deployment grants the operator, with each pod's environment as its nats
// container declares it for that pod (resolvePodEnv). A read that fails, a StatefulSet of any shape
// but the chart's (readNatsSpec), or a ConfigMap that holds binaryData, is UNKNOWN.
func (h KubeHub) Source(ctx context.Context) (*Source, error) {
	cm, err := h.Client.CoreV1().ConfigMaps(h.Namespace).Get(ctx, h.ConfigMap, metav1.GetOptions{})
	if err != nil {
		return nil, unknownf(StepPreflight, err, "read ConfigMap %s/%s", h.Namespace, h.ConfigMap)
	}
	set, err := h.Client.AppsV1().StatefulSets(h.Namespace).Get(ctx, h.StatefulSet, metav1.GetOptions{})
	if err != nil {
		return nil, unknownf(StepPreflight, err, "read StatefulSet %s/%s", h.Namespace, h.StatefulSet)
	}
	spec, err := readNatsSpec(set, h.ConfigMap)
	if err != nil {
		return nil, err
	}
	if len(cm.BinaryData) > 0 {
		return nil, unknownf(StepPreflight, nil, "ConfigMap %s/%s holds binaryData %v, which the reader does not read", h.Namespace, h.ConfigMap, sortedKeys(cm.BinaryData))
	}
	src := &Source{
		Namespace: h.Namespace, ConfigMapName: h.ConfigMap, StatefulSetName: h.StatefulSet,
		ResourceVersion: cm.ResourceVersion, Files: cm.Data, ConfigFile: spec.configFile,
		Image: spec.image, UpdateRevision: spec.updateRevision, ClaimTemplate: spec.claimTemplate,
		Servers: make([]ServerSource, len(spec.servers)),
	}
	for i, pod := range spec.servers {
		src.Servers[i] = ServerSource{Name: pod, Env: resolvePodEnv(spec.env, pod, h.Namespace), EnvFrom: spec.envFrom}
	}
	return src, nil
}

// natsSpec is what the reader takes from the StatefulSet: how its nats container starts.
type natsSpec struct {
	servers        []string
	image          ImageRef
	configFile     string
	env            []corev1.EnvVar
	envFrom        bool
	claimTemplate  string
	updateRevision string
}

// readNatsSpec reads how the StatefulSet starts nats-server: its pods, the pinned image, the one
// configuration file it starts with and the ConfigMap that file comes from, the container's
// environment, the one claim template and the update revision. Anything but the chart's shape is
// UNKNOWN, naming it: a command, another argument or a second configuration source would make the
// render read here something other than what the pods run.
func readNatsSpec(set *appsv1.StatefulSet, configMap string) (natsSpec, error) {
	where := set.Namespace + "/" + set.Name
	servers, err := statefulSetPods(set)
	if err != nil {
		return natsSpec{}, err
	}
	spec := natsSpec{updateRevision: set.Status.UpdateRevision, servers: servers}
	if spec.updateRevision == "" {
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s reports no status.updateRevision", where)
	}
	var c *corev1.Container
	for i := range set.Spec.Template.Spec.Containers {
		if set.Spec.Template.Spec.Containers[i].Name == natsContainer {
			c = &set.Spec.Template.Spec.Containers[i]
		}
	}
	if c == nil {
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s has no container %q", where, natsContainer)
	}
	image, err := parseImageRef(c.Image)
	if err != nil {
		return natsSpec{}, err
	}
	spec.image = image
	if len(c.Command) > 0 {
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s's nats container sets a command %q; the reader reads only the image's own entrypoint with --config", where, c.Command)
	}
	configPath, ok := configFlag(c.Args)
	if !ok || !path.IsAbs(configPath) || path.Clean(configPath) != configPath {
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s's nats container starts with arguments %q, not --config <absolute file> alone", where, c.Args)
	}
	dir, file := path.Split(configPath)
	dir = path.Clean(dir)
	var volume string
	for _, m := range c.VolumeMounts {
		if path.Clean(m.MountPath) == dir {
			if m.SubPath != "" || m.SubPathExpr != "" {
				return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s mounts %s from a subPath", where, dir)
			}
			volume = m.Name
		}
	}
	var source *corev1.ConfigMapVolumeSource
	for _, v := range set.Spec.Template.Spec.Volumes {
		if v.Name == volume {
			source = v.ConfigMap
		}
	}
	switch {
	case volume == "" || source == nil:
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s's nats container reads %s from no ConfigMap volume", where, configPath)
	case source.Name != configMap:
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s's nats container reads %s from ConfigMap %s, not %s", where, configPath, source.Name, configMap)
	case len(source.Items) > 0:
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s maps ConfigMap %s's keys to other paths (items)", where, configMap)
	}
	spec.configFile = file
	spec.env = c.Env
	spec.envFrom = len(c.EnvFrom) > 0
	if n := len(set.Spec.VolumeClaimTemplates); n != 1 {
		return natsSpec{}, unknownf(StepPreflight, nil, "StatefulSet %s has %d volume claim templates, not the one JetStream claim", where, n)
	}
	spec.claimTemplate = set.Spec.VolumeClaimTemplates[0].Name
	return spec, nil
}

// configFlag is the configuration file args name, when args are one configuration flag and its
// value alone, in a spelling nats-server's flag set takes (-c, -config, --config; server/opts.go
// ConfigureOptions).
func configFlag(args []string) (string, bool) {
	flags := []string{"-c", "-config", "--config"}
	switch len(args) {
	case 1:
		for _, f := range flags {
			if value, ok := strings.CutPrefix(args[0], f+"="); ok {
				return value, value != ""
			}
		}
	case 2:
		if slices.Contains(flags, args[0]) {
			return args[1], args[1] != ""
		}
	}
	return "", false
}

// resolvePodEnv is the nats container's environment as pod sees it, in the container's order:
// a literal value with Kubernetes' $(NAME) references to earlier entries expanded, and the
// fieldRefs metadata.name and metadata.namespace, are known; every other source is named, and so
// is a value that expands an entry of such a source. A later entry of a name replaces an earlier,
// as the kubelet does.
func resolvePodEnv(env []corev1.EnvVar, pod, namespace string) map[string]EnvValue {
	out := map[string]EnvValue{}
	for _, e := range env {
		switch from := e.ValueFrom; {
		case from == nil:
			out[e.Name] = expandEnv(e.Value, out)
		case from.FieldRef != nil && from.FieldRef.FieldPath == "metadata.name":
			out[e.Name] = EnvValue{Value: pod, Known: true}
		case from.FieldRef != nil && from.FieldRef.FieldPath == "metadata.namespace":
			out[e.Name] = EnvValue{Value: namespace, Known: true}
		case from.FieldRef != nil:
			out[e.Name] = EnvValue{Source: "fieldRef " + from.FieldRef.FieldPath}
		case from.SecretKeyRef != nil:
			out[e.Name] = EnvValue{Source: "secretKeyRef " + from.SecretKeyRef.Name + "/" + from.SecretKeyRef.Key}
		case from.ConfigMapKeyRef != nil:
			out[e.Name] = EnvValue{Source: "configMapKeyRef " + from.ConfigMapKeyRef.Name + "/" + from.ConfigMapKeyRef.Key}
		case from.ResourceFieldRef != nil:
			out[e.Name] = EnvValue{Source: "resourceFieldRef " + from.ResourceFieldRef.Resource}
		default:
			out[e.Name] = EnvValue{Source: "a valueFrom the reader does not read"}
		}
	}
	return out
}

// expandEnv expands value as the kubelet expands an env value (Kubernetes'
// third_party/forked/golang/expansion): $$ is a literal $, $(NAME) is NAME's value when an earlier
// entry declares it and stays as written otherwise, and any other $ is literal. A reference to an
// entry whose value the reader cannot know makes this one unknown too, naming it.
func expandEnv(value string, earlier map[string]EnvValue) EnvValue {
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '$' || i+1 == len(value) {
			b.WriteByte(value[i])
			continue
		}
		switch next := value[i+1]; {
		case next == '$':
			b.WriteByte('$')
			i++
		case next == '(':
			end := strings.IndexByte(value[i+2:], ')')
			if end < 0 {
				b.WriteString(value[i:])
				return EnvValue{Value: b.String(), Known: true}
			}
			name := value[i+2 : i+2+end]
			ref, ok := earlier[name]
			switch {
			case !ok:
				b.WriteString("$(" + name + ")")
			case !ref.Known:
				return EnvValue{Source: "$(" + name + ") of " + ref.Source}
			default:
				b.WriteString(ref.Value)
			}
			i += 2 + end
		default:
			b.WriteByte('$')
		}
	}
	return EnvValue{Value: b.String(), Known: true}
}

// Store reads pod's claim's binding through its volume to the disk's id, with the gets on
// persistentvolumeclaims and on persistentvolumes the deployment grants the operator, and the disk
// through Disks. A read that fails is UNKNOWN of step. A claim bound to no volume, a volume bound
// to another claim, or one that is not a GKE persistent disk is returned as unbound, a finding the
// caller names: at step 1 it is UNKNOWN, at the proof a refusal.
func (h KubeHub) Store(ctx context.Context, r *Render, pod, step string) (ClaimBinding, string, error) {
	claim := r.Claim(pod)
	pvc, err := h.Client.CoreV1().PersistentVolumeClaims(h.Namespace).Get(ctx, claim, metav1.GetOptions{})
	if err != nil {
		return ClaimBinding{}, "", unknownf(step, err, "read PersistentVolumeClaim %s/%s", h.Namespace, claim)
	}
	b := ClaimBinding{Claim: claim, Volume: pvc.Spec.VolumeName}
	if b.Volume == "" || pvc.Status.Phase != corev1.ClaimBound {
		return b, fmt.Sprintf("claim %s/%s is bound to no volume (phase %q)", h.Namespace, claim, pvc.Status.Phase), nil
	}
	pv, err := h.Client.CoreV1().PersistentVolumes().Get(ctx, b.Volume, metav1.GetOptions{})
	if err != nil {
		return ClaimBinding{}, "", unknownf(step, err, "read PersistentVolume %s", b.Volume)
	}
	if ref := pv.Spec.ClaimRef; ref == nil || ref.Namespace != h.Namespace || ref.Name != claim {
		return b, fmt.Sprintf("volume %s of claim %s/%s is bound to another claim (%v)", b.Volume, h.Namespace, claim, pv.Spec.ClaimRef), nil
	}
	csi := pv.Spec.CSI
	if csi == nil || csi.Driver != pdDriver {
		return b, fmt.Sprintf("volume %s of claim %s/%s is not a %s volume", b.Volume, h.Namespace, claim, pdDriver), nil
	}
	disk, ok := parseVolumeHandle(csi.VolumeHandle)
	if !ok {
		return b, fmt.Sprintf("volume %s's handle %q names no persistent disk", b.Volume, csi.VolumeHandle), nil
	}
	if h.Disks == nil {
		return ClaimBinding{}, "", unknownf(step, nil, "read disk %s of volume %s: the hub reads no disks", disk, b.Volume)
	}
	id, err := h.Disks.DiskID(ctx, disk)
	if err != nil {
		return ClaimBinding{}, "", unknownf(step, err, "read disk %s of volume %s", disk, b.Volume)
	}
	b.Disk, b.DiskID = disk, strconv.FormatUint(id, 10)
	return b, "", nil
}

// Verify reads pod's running process from the hub's own records, with the gets the deployment
// grants the operator (the ConfigMap, the StatefulSet and the pod), and returns each finding where
// it does not run r: the ConfigMap's resourceVersion or content changed since step 1; the
// StatefulSet's status.updateRevision changed since step 1, or the pod's controller-revision-hash
// is not it, so the pod does not run the checked template (its args and env sources); the pod's
// nats container's imageID is not the pinned digest. A read that fails, or a pod with no running
// nats image yet, is UNKNOWN.
func (h KubeHub) Verify(ctx context.Context, r *Render, pod string) ([]string, error) {
	var f []string
	cm, err := h.Client.CoreV1().ConfigMaps(r.Namespace).Get(ctx, r.ConfigMapName, metav1.GetOptions{})
	if err != nil {
		return nil, unknownf(StepProof, err, "read ConfigMap %s/%s", r.Namespace, r.ConfigMapName)
	}
	if cm.ResourceVersion != r.ResourceVersion {
		f = append(f, fmt.Sprintf("ConfigMap %s/%s is at resourceVersion %s, not step 1's %s", r.Namespace, r.ConfigMapName, cm.ResourceVersion, r.ResourceVersion))
	}
	if !maps.Equal(cm.Data, r.Files) || len(cm.BinaryData) > 0 {
		f = append(f, fmt.Sprintf("ConfigMap %s/%s no longer holds the checked render", r.Namespace, r.ConfigMapName))
	}
	set, err := h.Client.AppsV1().StatefulSets(r.Namespace).Get(ctx, r.StatefulSetName, metav1.GetOptions{})
	if err != nil {
		return nil, unknownf(StepProof, err, "read StatefulSet %s/%s", r.Namespace, r.StatefulSetName)
	}
	if set.Status.UpdateRevision != r.UpdateRevision {
		f = append(f, fmt.Sprintf("StatefulSet %s/%s's update revision is %s, not step 1's %s", r.Namespace, r.StatefulSetName, set.Status.UpdateRevision, r.UpdateRevision))
	}
	p, err := h.Client.CoreV1().Pods(r.Namespace).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return nil, unknownf(StepProof, err, "read pod %s/%s", r.Namespace, pod)
	}
	if revision := p.Labels[appsv1.ControllerRevisionHashLabelKey]; revision != set.Status.UpdateRevision {
		f = append(f, fmt.Sprintf("pod %s runs revision %q, not StatefulSet %s's update revision %s", pod, revision, r.StatefulSetName, set.Status.UpdateRevision))
	}
	digest, err := runningDigest(p)
	if err != nil {
		return nil, err
	}
	if digest != r.Image.Digest {
		f = append(f, fmt.Sprintf("pod %s runs image %s, not the pinned %s", pod, digest, r.Image.Reference))
	}
	return f, nil
}

// runningDigest is the digest of the image pod's nats container runs, from its
// status.containerStatuses[].imageID (<repository>@sha256:<hex>, which a docker runtime prefixes
// with docker-pullable://). A pod whose nats container has not started, or whose imageID names no
// sha256 repository digest, is UNKNOWN.
func runningDigest(p *corev1.Pod) (string, error) {
	for _, s := range p.Status.ContainerStatuses {
		if s.Name != natsContainer {
			continue
		}
		digest, ok := repositoryDigest(s.ImageID)
		if !ok {
			return "", unknownf(StepProof, nil, "pod %s's nats container reports imageID %q, which names no sha256 repository digest", p.Name, s.ImageID)
		}
		return digest, nil
	}
	return "", unknownf(StepProof, nil, "pod %s reports no status of its nats container", p.Name)
}

// repositoryDigest is the sha256 digest a container status's imageID names after its last "@"
// (<repository>@sha256:<hex>, which a docker runtime prefixes with docker-pullable://), and
// whether it names one.
func repositoryDigest(imageID string) (string, bool) {
	at := strings.LastIndex(imageID, "@")
	if at < 0 || !imageDigest.MatchString(imageID[at+1:]) {
		return "", false
	}
	return imageID[at+1:], true
}

// Restart is one pod's eviction through the Eviction API (policy/v1, never a delete, which ignores
// the disruption budget), with its UID as the precondition, sent again every Retry while the
// budget refuses it (429); then the old pod's exit is recorded as it goes, and the new pod, another
// UID, is awaited Ready, all within ctx, the pod's limit. A pod past its limit is UNKNOWN, with the
// row still held.
func (h KubeHub) Restart(ctx context.Context, pod string, limit time.Duration) (Exit, error) {
	pods := h.Client.CoreV1().Pods(h.Namespace)
	old, err := pods.Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return Exit{}, unknownf(StepRestart, err, "read pod %s before its eviction", pod)
	}
	// The watch starts before the eviction, so the old pod's last status is seen as it goes.
	watcher, err := pods.Watch(ctx, metav1.ListOptions{
		FieldSelector:   fields.OneTermEqualSelector("metadata.name", pod).String(),
		ResourceVersion: old.ResourceVersion,
	})
	if err != nil {
		return Exit{}, unknownf(StepRestart, err, "watch pod %s", pod)
	}
	defer watcher.Stop()
	if err := h.evict(ctx, pod, old.UID, limit); err != nil {
		return Exit{}, err
	}
	exit, err := awaitGone(ctx, watcher, pods, old, limit)
	if err != nil {
		return Exit{}, err
	}
	if err := awaitReplacement(ctx, pods, pod, old.UID, limit, true); err != nil {
		return Exit{}, err
	}
	return exit, nil
}

// evictRetry is the pause between two evictions the disruption budget refused.
const evictRetry = 5 * time.Second

// evict sends pod's eviction until it is accepted, again every Retry while the disruption budget
// refuses it, and UNKNOWN once ctx, the pod's limit, ends.
func (h KubeHub) evict(ctx context.Context, pod string, uid types.UID, limit time.Duration) error {
	retry := h.Retry
	if retry == 0 {
		retry = evictRetry
	}
	evictions := h.Client.PolicyV1().Evictions(h.Namespace)
	for {
		err := evictions.Evict(ctx, &policyv1.Eviction{
			ObjectMeta:    metav1.ObjectMeta{Name: pod, Namespace: h.Namespace},
			DeleteOptions: &metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}},
		})
		switch {
		case err == nil:
			return nil
		case apierrors.IsTooManyRequests(err):
			select {
			case <-ctx.Done():
				return unknownf(StepRestart, err, "the disruption budget refused pod %s's eviction until its limit, %s; the row stays held", pod, limit)
			case <-time.After(retry):
			}
		case ctx.Err() != nil:
			return unknownf(StepRestart, err, "pod %s was not evicted within its limit, %s; the row stays held", pod, limit)
		default:
			return unknownf(StepRestart, err, "evict pod %s", pod)
		}
	}
}

// awaitGone waits for the old pod to be gone, from the watch, or from a read of the pod when the
// watch misses it, and returns its exit from the last status seen.
func awaitGone(ctx context.Context, watcher watch.Interface, pods podReader, old *corev1.Pod, limit time.Duration) (Exit, error) {
	last := old
	events := watcher.ResultChan()
	tick := time.NewTicker(4 * restartPoll)
	defer tick.Stop()
	take := func(event watch.Event) bool {
		seen, ok := event.Object.(*corev1.Pod)
		if !ok || seen.UID != old.UID {
			return false
		}
		last = seen
		return event.Type == watch.Deleted
	}
	for {
		select {
		case <-ctx.Done():
			return Exit{}, unknownf(StepRestart, ctx.Err(), "pod %s (UID %s) was not gone within its limit, %s; the row stays held", old.Name, old.UID, limit)
		case event, open := <-events:
			if !open {
				events = nil
				continue
			}
			if take(event) {
				return exitOf(old, last), nil
			}
		case <-tick.C:
			current, err := pods.Get(ctx, old.Name, metav1.GetOptions{})
			if err == nil && current.UID == old.UID {
				continue
			}
			if err != nil && !apierrors.IsNotFound(err) {
				continue
			}
			// Gone: the events the watch already holds may carry the old pod's last status.
			for drained := false; !drained && events != nil; {
				select {
				case event, open := <-events:
					if !open {
						drained = true
					} else if take(event) {
						drained = true
					}
				default:
					drained = true
				}
			}
			return exitOf(old, last), nil
		}
	}
}

// podReader is the pod read the restart needs, of one namespace.
type podReader interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Pod, error)
}

// exitOf is the nats container's exit as last shows it: its terminated state, or a
// lastState.terminated other than the one old showed before the eviction.
func exitOf(old, last *corev1.Pod) Exit {
	var before *corev1.ContainerStateTerminated
	for _, status := range old.Status.ContainerStatuses {
		if status.Name == natsContainer {
			before = status.LastTerminationState.Terminated
		}
	}
	for _, status := range last.Status.ContainerStatuses {
		if status.Name != natsContainer {
			continue
		}
		terminated := status.State.Terminated
		if terminated == nil && status.LastTerminationState.Terminated != nil &&
			(before == nil || !status.LastTerminationState.Terminated.FinishedAt.Equal(&before.FinishedAt)) {
			terminated = status.LastTerminationState.Terminated
		}
		if terminated != nil {
			return Exit{Seen: true, Code: terminated.ExitCode, Signal: terminated.Signal, Reason: terminated.Reason}
		}
	}
	return Exit{}
}

// awaitReplacement waits for pod to be back as a new pod, another UID than old, and, with ready,
// Ready (the eviction's wait). The recovery mode's delete waits for the new pod alone (ready
// false): a server restarted while the hub has no meta leader fails the chart's /healthz startup
// probe, so its pod is not Ready until the gated servers are released.
func awaitReplacement(ctx context.Context, pods podReader, pod string, old types.UID, limit time.Duration, ready bool) error {
	var last error
	for {
		current, err := pods.Get(ctx, pod, metav1.GetOptions{})
		switch {
		case err != nil:
			last = err
		case current.UID == old:
			last = fmt.Errorf("pod %s is still its old UID %s", pod, old)
		case ready && !podReady(current):
			last = fmt.Errorf("pod %s (UID %s) is not Ready", pod, current.UID)
		default:
			return nil
		}
		select {
		case <-ctx.Done():
			if !ready {
				return unknownf(StepRestart, last, "pod %s was not made again within its limit, %s; the row stays held", pod, limit)
			}
			return unknownf(StepRestart, last, "pod %s did not come back Ready within its limit, %s; the row stays held", pod, limit)
		case <-time.After(restartPoll):
		}
	}
}

func podReady(pod *corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

// GateState reads pod's start gate from the pod's own record, with the get on the hub's pods the
// deployment grants the operator: whether its init container start-gate runs now, and the release
// its envoy-start-gate-release annotation holds; and, from the hub's ConfigMap, the bootstrap
// release its bootstrap-release key holds, which passes every server's gate. A pod or a ConfigMap
// it cannot read is its error.
func (h KubeHub) GateState(ctx context.Context, pod string) (GateState, error) {
	p, err := h.Client.CoreV1().Pods(h.Namespace).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return GateState{}, fmt.Errorf("read pod %s/%s: %w", h.Namespace, pod, err)
	}
	cm, err := h.Client.CoreV1().ConfigMaps(h.Namespace).Get(ctx, h.ConfigMap, metav1.GetOptions{})
	if err != nil {
		return GateState{}, fmt.Errorf("read ConfigMap %s/%s: %w", h.Namespace, h.ConfigMap, err)
	}
	state := GateState{
		Release:   p.Annotations[startGateRelease],
		Bootstrap: cm.Data[bootstrapReleaseKey],
		Found:     fmt.Sprintf("pod %s (UID %s, phase %s) reports no init container %s", pod, p.UID, p.Status.Phase, startGateContainer),
	}
	for _, status := range p.Status.InitContainerStatuses {
		if status.Name != startGateContainer {
			continue
		}
		what := "has not started"
		switch {
		case status.State.Running != nil:
			state.Running = true
			what = "has run since " + status.State.Running.StartedAt.UTC().Format(time.RFC3339)
		case status.State.Terminated != nil:
			what = fmt.Sprintf("ended with exit %d", status.State.Terminated.ExitCode)
		case status.State.Waiting != nil && status.State.Waiting.Reason != "":
			what = "has not started (" + status.State.Waiting.Reason + ")"
		}
		state.Found = fmt.Sprintf("pod %s (UID %s, phase %s): its init container %s %s", pod, p.UID, p.Status.Phase, startGateContainer, what)
	}
	return state, nil
}

// DeletePod is the recovery mode's restart of one pod: a delete, with its UID as the precondition,
// never an eviction, since the disruption budget of a hub that lost its quorum admits none. The
// old pod's exit is recorded as it goes, and the new pod, another UID, is awaited as an object the
// StatefulSet made again, all within ctx, the pod's limit. It does not wait for the new pod to be
// Ready: a server restarted while the hub has no meta leader fails the chart's /healthz startup
// probe until the gated servers are released, so the hold reads the new nats-server's /varz
// instead. A pod past its limit is UNKNOWN, with the row still held.
func (h KubeHub) DeletePod(ctx context.Context, pod string, limit time.Duration) (Exit, error) {
	pods := h.Client.CoreV1().Pods(h.Namespace)
	old, err := pods.Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return Exit{}, unknownf(StepRestart, err, "read pod %s before its delete", pod)
	}
	// The watch starts before the delete, so the old pod's last status is seen as it goes.
	watcher, err := pods.Watch(ctx, metav1.ListOptions{
		FieldSelector:   fields.OneTermEqualSelector("metadata.name", pod).String(),
		ResourceVersion: old.ResourceVersion,
	})
	if err != nil {
		return Exit{}, unknownf(StepRestart, err, "watch pod %s", pod)
	}
	defer watcher.Stop()
	if err := pods.Delete(ctx, pod, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &old.UID}}); err != nil {
		return Exit{}, unknownf(StepRestart, err, "delete pod %s (UID %s); the row stays held", pod, old.UID)
	}
	exit, err := awaitGone(ctx, watcher, pods, old, limit)
	if err != nil {
		return Exit{}, err
	}
	if err := awaitReplacement(ctx, pods, pod, old.UID, limit, false); err != nil {
		return Exit{}, err
	}
	return exit, nil
}

// ReleaseGate releases pod's start gate with recoveryID: a merge patch that sets the pod's
// envoy-start-gate-release annotation, as `kubectl annotate pod <pod>
// envoy-start-gate-release=<recovery id> --overwrite` does. The kubelet writes the annotation into
// the gate's downward API file at its next sync, and the gate passes then; ReleaseGate does not
// wait for it.
func (h KubeHub) ReleaseGate(ctx context.Context, pod, recoveryID string) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{startGateRelease: recoveryID}}})
	if err != nil {
		return err
	}
	if _, err := h.Client.CoreV1().Pods(h.Namespace).Patch(ctx, pod, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("annotate pod %s/%s with %s: %w", h.Namespace, pod, startGateRelease, err)
	}
	return nil
}

// APIForwarder is the Forwarder of the API server config names: kubectl port-forward's own path,
// a WebSocket tunnel with SPDY as the fallback (client-go's tools/portforward), on a local port the
// kernel picks on 127.0.0.1.
type APIForwarder struct {
	Config *rest.Config
}

// forwardReady bounds how long a forward may take to listen.
const forwardReady = 30 * time.Second

func (f APIForwarder) Forward(ctx context.Context, namespace, pod string, port int) (string, func(), error) {
	if f.Config == nil {
		return "", nil, errors.New("the forwarder has no API server configuration")
	}
	target, err := url.Parse(f.Config.Host)
	if err != nil {
		return "", nil, fmt.Errorf("the API server address %q: %w", f.Config.Host, err)
	}
	target.Path = fmt.Sprintf("/api/v1/namespaces/%s/pods/%s/portforward", url.PathEscape(namespace), url.PathEscape(pod))
	transport, upgrader, err := spdy.RoundTripperFor(f.Config)
	if err != nil {
		return "", nil, err
	}
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, target)
	tunnel, err := portforward.NewSPDYOverWebsocketDialer(target, f.Config)
	if err != nil {
		return "", nil, err
	}
	dialer = portforward.NewFallbackDialer(tunnel, dialer, func(err error) bool {
		return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
	})
	stopCh, ready := make(chan struct{}), make(chan struct{})
	forwarder, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"}, []string{"0:" + strconv.Itoa(port)}, stopCh, ready, io.Discard, io.Discard)
	if err != nil {
		return "", nil, err
	}
	failed := make(chan error, 1)
	go func() { failed <- forwarder.ForwardPorts() }()
	stop := func() { close(stopCh) }
	select {
	case <-ready:
	case err := <-failed:
		return "", nil, fmt.Errorf("port-forward to %s/%s:%d: %w", namespace, pod, port, err)
	case <-time.After(forwardReady):
		stop()
		return "", nil, fmt.Errorf("port-forward to %s/%s:%d did not listen within %s", namespace, pod, port, forwardReady)
	case <-ctx.Done():
		stop()
		return "", nil, ctx.Err()
	}
	ports, err := forwarder.GetPorts()
	address, err := forwardedAddress(namespace, pod, port, ports, err)
	if err != nil {
		stop()
		return "", nil, err
	}
	return address, stop, nil
}

// forwardedAddress is the local address of a port-forward to namespace/pod:port, from the
// forwarder's GetPorts answer: its one local port on 127.0.0.1. An answer with an error is that
// error; one that lists no port, or more than one, names how many it listed.
func forwardedAddress(namespace, pod string, port int, ports []portforward.ForwardedPort, err error) (string, error) {
	switch {
	case err != nil:
		return "", fmt.Errorf("port-forward to %s/%s:%d answered no local port: %w", namespace, pod, port, err)
	case len(ports) != 1:
		return "", fmt.Errorf("port-forward to %s/%s:%d answered %d local ports, not one", namespace, pod, port, len(ports))
	}
	return "127.0.0.1:" + strconv.Itoa(int(ports[0].Local)), nil
}
