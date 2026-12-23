package sandbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/repocache"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// RepositoryCache is runtime.kubernetes.repository_cache: the volume each cache Sandbox owns, how
// often its process fetches GitHub, how long the cache of a repository the cache set no longer
// holds is kept before the sweep deletes it, the one container's reservation, and the Cloud Storage
// bucket each cache keeps its packs in with the ServiceAccount the cache pods alone run as, the one
// holding the bucket's grant. Bucket and ServiceAccount are set together or not at all: both "" is
// off, and a cache pod then runs as Options.Pod.ServiceAccount, as every issue pod does, and the
// controller's pod too where Options.Pod.ControllerServiceAccount is unset (cachePodAccount).
type RepositoryCache struct {
	Volume         resource.Quantity
	Refresh        time.Duration
	Retain         time.Duration
	Resources      corev1.ResourceRequirements
	Bucket         string
	ServiceAccount string
}

func (c RepositoryCache) check(pod Pod) error {
	switch {
	case c.Volume.Sign() <= 0:
		return fmt.Errorf("repository cache volume %s is not a positive quantity", c.Volume.String())
	case c.Refresh <= 0:
		return fmt.Errorf("repository cache refresh %s is not positive", c.Refresh)
	case c.Retain <= 0:
		return fmt.Errorf("repository cache retention %s is not positive", c.Retain)
	case (c.Bucket == "") != (c.ServiceAccount == ""):
		return fmt.Errorf("repository cache bucket %q and ServiceAccount %q are set together or not at all: the cache pods run as an account of their own only to write the bucket", c.Bucket, c.ServiceAccount)
	case c.ServiceAccount != "" && c.ServiceAccount == serviceAccountOr(pod.ServiceAccount):
		return fmt.Errorf("repository cache ServiceAccount %s is the one the issue pods run as: the bucket's grant to it would reach every issue pod", c.ServiceAccount)
	case c.ServiceAccount != "" && c.ServiceAccount == pod.ControllerServiceAccount:
		return fmt.Errorf("repository cache ServiceAccount %s is the one the controller's pod runs as: the bucket's grant to it would reach the controller's pod", c.ServiceAccount)
	}
	return checkRequirements("the repository cache", c.Resources)
}

func (r *Runtime) cachePodAccount() string {
	return cmp.Or(r.cacheConfig.ServiceAccount, r.pod.ServiceAccount)
}

// CacheStatus is a repository's cache as the runtime's stores show it: the repository, exactly as
// the cache's annotation names it; its Sandbox; its State (starting, cloning, ready, failing or
// refused), with the kubelet's Reason while it is failing and its Service's while it is refused;
// whether its pod has passed its readiness probe behind its own Service, and its address then,
// that Service's (cacheURL); once the repository has left the cache set, until when the sweep
// keeps it; and, from RepositoryCaches alone, its volume claim's name (Claim, cacheClaimName) and
// the pod's last health read: what its /healthz answered (Health), or why it could not be read
// (HealthError), both empty when it was not Ready to be read. The daemon's capability report reads
// Repo, Claim, Health's room on the volume (VolumeBytes, AvailableBytes, VolumeError, the two
// failure times) and Bytes, a nil Health counting the cache unread (daemon's supervision.caches).
type CacheStatus struct {
	Repo          ghrepo.Repository
	Sandbox       string
	State         string
	Reason        string
	Ready         bool
	Address       string
	RetainedUntil time.Time
	Claim         string
	Health        *repocache.Health
	HealthError   string
}

func cacheRepository(annotations map[string]string) (ghrepo.Repository, error) {
	return ghrepo.Parse(annotationCacheRepo, annotations[annotationCacheRepo])
}

func sameRepository(a, b ghrepo.Repository) bool { return strings.EqualFold(a.String(), b.String()) }

func (r *Runtime) cacheLabels() map[string]string {
	return map[string]string{labelProject: r.project, labelCache: cacheMarker}
}

func (r *Runtime) cacheManifest(repo ghrepo.Repository) sandbox {
	name := CacheSandboxName(r.project, repo)
	storageClass := r.storageClass
	return sandbox{
		TypeMeta: metav1.TypeMeta{APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox"},
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: r.namespace, Labels: r.cacheLabels(),
			Annotations: map[string]string{annotationCacheRepo: repo.String()},
		},
		Spec: sandboxSpec{
			PodTemplate: r.cachePodTemplate(name, repo), OperatingMode: modeSuspended, Service: new(true),
			VolumeClaimTemplates: []volumeClaimTemplate{{
				Metadata: volumeClaimMetadata{Name: cacheVolume, Labels: r.cacheLabels()},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					StorageClassName: &storageClass,
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: r.cacheConfig.Volume},
					},
				},
			}},
		},
	}
}

func (r *Runtime) cachePodTemplate(name string, repo ghrepo.Repository) podTemplate {
	memory := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}
	container := corev1.Container{
		Name:  cacheContainer,
		Image: r.image,
		Command: []string{
			r.tools.Legion, "workspace-init", "cache", "--repo", repo.String(), "--root", CacheRoot,
			"--listen", fmt.Sprintf(":%d", repocache.Port), "--refresh", r.cacheConfig.Refresh.String(),
		},
		Env: []corev1.EnvVar{
			{Name: "PATH", Value: imagePath},
			{Name: "TMPDIR", Value: initTempDir},
			{Name: "LEGION_PROVISION_TOKEN_FILE", Value: ProvisionDir + "/" + provisionTokenKey},
			{Name: repocache.CacheTokenFileEnv, Value: ProvisionDir + "/" + cacheTokenKey},
		},
		WorkingDir: CacheRoot,
		Ports:      []corev1.ContainerPort{{Name: cacheContainer, ContainerPort: repocache.Port, Protocol: corev1.ProtocolTCP}},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler:  corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/readyz", Port: intstr.FromInt32(repocache.Port)}},
			PeriodSeconds: 10, TimeoutSeconds: 5, FailureThreshold: 3,
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: cacheVolume, MountPath: CacheRoot},
			{Name: provisionVolume, MountPath: ProvisionDir, ReadOnly: true},
			{Name: tempVolume, MountPath: initTempDir},
		},
		Resources:       r.cacheConfig.Resources,
		SecurityContext: restrictedContainer(),
	}
	if r.cacheConfig.Bucket != "" {
		container.Env = append(container.Env, corev1.EnvVar{Name: repocache.BucketEnv, Value: r.cacheConfig.Bucket})
	}
	container.Env = append(container.Env, r.gitOriginEnvironment()...)
	kubeletLiteral(&container)
	return podTemplate{
		Metadata: podMetadata{
			Labels:      r.cacheLabels(),
			Annotations: map[string]string{annotationCacheRepo: repo.String(), "karpenter.sh/do-not-disrupt": "true", safeToEvictAnnotation: "true"},
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                corev1.RestartPolicyAlways,
			AutomountServiceAccountToken: new(false),
			ServiceAccountName:           r.cachePodAccount(),
			EnableServiceLinks:           new(false),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: new(true), RunAsUser: new(int64(podUser)), RunAsGroup: new(int64(podUser)), FSGroup: new(int64(podUser)),
				FSGroupChangePolicy: new(corev1.FSGroupChangeOnRootMismatch),
			},
			RuntimeClassName:  new(gvisor),
			NodeSelector:      r.nodeSelector(),
			Tolerations:       r.tolerations(),
			PriorityClassName: r.scheduling.PriorityClass,
			Volumes: []corev1.Volume{
				{Name: cacheVolume, VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: cacheClaimName(name)},
				}},
				{Name: provisionVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
					SecretName:  cacheSecretName(name),
					Items:       r.provisionItems(),
					DefaultMode: new(int32(0o440)),
				}}},
				{Name: tempVolume, VolumeSource: memory},
			},
			Containers: []corev1.Container{container},
		},
	}
}

func (r *Runtime) cacheSecretMeta(s *sandbox, repo ghrepo.Repository) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name: cacheSecretName(s.Name), Namespace: r.namespace, Labels: r.cacheLabels(),
		Annotations: map[string]string{annotationCacheRepo: repo.String()},
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox", Name: s.Name, UID: s.UID,
		}},
	}
}

func cacheSandboxShape(object unstructured.Unstructured) string {
	if _, err := cacheRepository(object.GetAnnotations()); err != nil {
		return ": " + err.Error()
	}
	labels := object.GetLabels()
	if labels[labelIssue] != "" || labels[labelTree] != "" {
		return fmt.Sprintf(" is labelled for issue %q of tree %q, which no cache is", labels[labelIssue], labels[labelTree])
	}
	if names := nestedNames(object, "spec", "podTemplate", "spec", "containers"); !slices.Equal(names, []string{cacheContainer}) {
		return fmt.Sprintf(" runs containers %v, not the one %s", names, cacheContainer)
	}
	if names := nestedNames(object, "spec", "volumeClaimTemplates"); !slices.Equal(names, []string{cacheVolume}) {
		return fmt.Sprintf(" owns volume claim templates %v, not the one %s", names, cacheVolume)
	}
	return ""
}

func nestedNames(object unstructured.Unstructured, path ...string) []string {
	list, _, _ := unstructured.NestedSlice(object.Object, path...)
	names := make([]string, 0, len(list))
	for _, raw := range list {
		entry, _ := raw.(map[string]any)
		name, _ := entry["name"].(string)
		if name == "" {
			name, _, _ = unstructured.NestedString(entry, "metadata", "name")
		}
		names = append(names, name)
	}
	return names
}

// EnsureRepositoryCache makes repo's cache exist and run, under the pod's launch turn (lockPod on
// CacheSandboxName) so a launch and the sweep never race on one cache: the Sandbox is read and,
// absent, created Suspended (ensureCacheSandbox); its Secret brought to the current token
// (writeCacheSecret); and its pod made or replaced when it must be (reconcileCachePod). Readiness
// is not awaited: RepositoryCache reads it from the pod store, so the sweep never blocks on
// a volume being bound or an image being pulled. A cache already as it should be costs one Sandbox
// read and one Secret read.
func (r *Runtime) EnsureRepositoryCache(ctx context.Context, repo ghrepo.Repository) error {
	_, err := r.ensureRepositoryCache(ctx, repo)
	return err
}

func (r *Runtime) ensureRepositoryCache(ctx context.Context, repo ghrepo.Repository) (*sandbox, error) {
	if repo.IsZero() {
		return nil, errors.New("ensure repository cache: no repository")
	}
	name := CacheSandboxName(r.project, repo)
	release, err := r.lockPod(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("ensure the repository cache of %s: take its pod's turn: %w", repo, err)
	}
	defer release()
	s, err := r.ensureCacheSandbox(ctx, name, repo)
	if err != nil {
		return nil, fmt.Errorf("ensure the repository cache of %s: %w", repo, err)
	}
	if err := r.writeCacheSecret(ctx, s, repo); err != nil {
		return nil, fmt.Errorf("ensure the repository cache of %s: write its token: %w", repo, err)
	}
	if err := r.reconcileCachePod(ctx, s, repo); err != nil {
		return nil, fmt.Errorf("ensure the repository cache of %s: %w", repo, err)
	}
	return s, nil
}

func (r *Runtime) ensureCacheSandbox(ctx context.Context, name string, repo ghrepo.Repository) (*sandbox, error) {
	deadline := r.clock.Now().Add(r.bootTimeout)
	for {
		u, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
			if err := r.releaseHolds("create sandbox " + name + ", the repository cache of " + repo.String()); err != nil {
				return nil, err
			}
			manifest, err := encodeSandbox(r.cacheManifest(repo))
			if err != nil {
				return nil, err
			}
			created, err := r.sandboxClient().Create(ctx, manifest, metav1.CreateOptions{})
			if fault.Kubernetes(fault.KubeSandboxCreate, err).RecognizedTransient() && r.clock.Now().Before(deadline) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("create sandbox %s: %w", name, err)
			}
			return decodeSandbox(created)
		}
		if err != nil {
			return nil, fmt.Errorf("read sandbox %s: %w", name, err)
		}
		if project := u.GetLabels()[labelProject]; project != r.project {
			return nil, fmt.Errorf("sandbox %s exists but is not project %s's (%s=%q)", name, r.project, labelProject, project)
		}
		held, err := cacheRepository(u.GetAnnotations())
		if err != nil {
			return nil, fmt.Errorf("sandbox %s, the name of %s's cache, is no repository's cache: %w", name, repo, err)
		}
		if !sameRepository(held, repo) {
			return nil, fmt.Errorf("sandbox %s, the name of %s's cache, is the repository cache of %s", name, repo, held)
		}
		if reason := cacheSandboxShape(*u); reason != "" {
			return nil, fmt.Errorf("sandbox %s%s", name, reason)
		}
		if u.GetDeletionTimestamp() == nil {
			return decodeSandbox(u)
		}
		uid := u.GetUID()
		gone := func(ctx context.Context) (bool, error) {
			current, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
			if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
				return true, nil
			}
			return err == nil && current.GetUID() != uid, err
		}
		if err := r.await(ctx, deadline.Sub(r.clock.Now()), fmt.Sprintf("sandbox %s (uid %s) to be deleted", name, uid), gone); err != nil {
			return nil, err
		}
	}
}

func (r *Runtime) writeCacheSecret(ctx context.Context, s *sandbox, repo ghrepo.Repository) error {
	minting, cancel := call(ctx)
	token, err := r.tokens.Token(minting, repo)
	cancel()
	if err != nil {
		return fmt.Errorf("mint the token for %s: %w", repo, err)
	}
	existing, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, cacheSecretName(s.Name), metav1.GetOptions{})
	if err != nil && fault.Kubernetes(fault.KubeSecretGet, err).Class != fault.Gone {
		return err
	}
	bearer := ""
	if err == nil {
		bearer = string(existing.Data[cacheTokenKey])
	}
	if !cacheBearerShape.MatchString(bearer) {
		random := make([]byte, 32)
		if _, err := rand.Read(random); err != nil {
			return fmt.Errorf("make the repository cache's bearer token: %w", err)
		}
		bearer = hex.EncodeToString(random)
	}
	data := r.provisionData(token, bearer)
	if err == nil {
		data = keptGitOriginCA(data, s, existing)
	}
	want := corev1.Secret{ObjectMeta: r.cacheSecretMeta(s, repo), Type: corev1.SecretTypeOpaque, Data: data}
	if err == nil && ownedBySandbox(existing.OwnerReferences, s.UID) && len(existing.OwnerReferences) == 1 &&
		maps.EqualFunc(existing.Data, want.Data, func(a, b []byte) bool { return string(a) == string(b) }) &&
		maps.Equal(existing.Labels, want.Labels) && existing.Annotations[annotationCacheRepo] == repo.String() {
		r.keepCacheBearer(s.Name, bearer)
		return nil
	}
	if err := r.upsertSecret(ctx, want); err != nil {
		return err
	}
	r.keepCacheBearer(s.Name, bearer)
	return nil
}

var cacheBearerShape = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (r *Runtime) keepCacheBearer(name, bearer string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cacheBearers[name] = bearer
}

func (r *Runtime) cacheBearer(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cacheBearers[name]
}

func (r *Runtime) cacheURL(name string) string {
	return fmt.Sprintf("http://%s.%s.svc:%d", name, r.namespace, repocache.Port)
}

func (r *Runtime) reconcileCachePod(ctx context.Context, s *sandbox, repo ghrepo.Repository) error {
	pod := r.storedPod(s.Name)
	owned := ownedBy(pod, s.UID) && pod.DeletionTimestamp == nil
	account := r.cachePodAccount()
	_, imageDrifted := imageDrift(pod, r.image)
	_, accountDrifted := accountDrift(pod, account)
	drifted := imageDrifted || accountDrifted
	retemplated := templateResized(s, r.cacheConfig.Resources) || templateRebound(s, r.cacheConfig.Bucket, account) || templateMoved(s, r.scheduling) ||
		r.templateReoriginated(s)
	if s.mode() != modeSuspended && !retemplated && (!owned || (!drifted && !terminal(pod))) {
		return nil
	}
	if s.mode() != modeSuspended && owned && !terminal(pod) {
		if streams := r.cacheStreams(ctx, pod, repo); streams > 0 {
			r.log.Info("sandbox runtime: repository cache pod is replaced once it serves no stream", "sandbox", s.Name, "repo", repo.String(), "streams", streams)
			return nil
		}
	}
	if err := r.releaseHolds("start sandbox " + s.Name + "'s repository cache pod"); err != nil {
		return err
	}
	if s.mode() != modeSuspended {
		suspended, err := r.suspend(ctx, s)
		if err != nil {
			return fmt.Errorf("suspend sandbox %s: %w", s.Name, err)
		}
		s = suspended
	}
	if _, err := r.awaitPodGone(ctx, s, true); err != nil {
		return fmt.Errorf("wait out sandbox %s's pod: %w", s.Name, err)
	}
	if err := r.releaseHolds("set sandbox " + s.Name + " running"); err != nil {
		return err
	}
	if _, err := r.patch(ctx, s,
		jsonPatchOp{Op: "add", Path: "/spec/podTemplate", Value: r.cachePodTemplate(s.Name, repo)},
		jsonPatchOp{Op: "add", Path: "/spec/operatingMode", Value: modeRunning},
	); err != nil {
		return fmt.Errorf("set sandbox %s running: %w", s.Name, err)
	}
	r.log.Info("sandbox runtime: repository cache pod started", "sandbox", s.Name, "repo", repo.String(), "image", r.image,
		"serviceAccount", serviceAccountOr(account), "bucket", r.cacheConfig.Bucket)
	return nil
}

func templateResized(s *sandbox, want corev1.ResourceRequirements) bool {
	for _, c := range s.Spec.PodTemplate.Spec.Containers {
		if c.Name == cacheContainer {
			return !equality.Semantic.DeepEqual(c.Resources, want)
		}
	}
	return true
}

func templateRebound(s *sandbox, bucket, account string) bool {
	spec := s.Spec.PodTemplate.Spec
	if serviceAccountOr(spec.ServiceAccountName) != serviceAccountOr(account) {
		return true
	}
	for _, c := range spec.Containers {
		if c.Name != cacheContainer {
			continue
		}
		told := ""
		for _, e := range c.Env {
			if e.Name == repocache.BucketEnv {
				told = e.Value
			}
		}
		return told != bucket
	}
	return true
}

func templateMoved(s *sandbox, scheduling Scheduling) bool {
	spec := s.Spec.PodTemplate.Spec
	return spec.RuntimeClassName == nil || *spec.RuntimeClassName != gvisor ||
		!equality.Semantic.DeepEqual(spec.NodeSelector, scheduling.NodeSelector) ||
		!equality.Semantic.DeepEqual(spec.Tolerations, scheduling.Tolerations)
}

const (
	cacheStarting = "starting"
	cacheCloning  = "cloning"
	cacheReady    = "ready"
	cacheFailing  = "failing"
	cacheRefused  = "refused"
)

const sandboxNameHashLabel = "agents.x-k8s.io/sandbox-name-hash"

func sandboxNameHash(name string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return fmt.Sprintf("%08x", h.Sum32())
}

func (r *Runtime) cacheServiceRefusal(name string, uid types.UID) (string, bool) {
	if err := r.serviceFeed.check(); err != nil {
		return "cannot be checked: " + err.Error(), true
	}
	obj, ok, err := r.services.GetStore().GetByKey(r.namespace + "/" + name)
	if err != nil || !ok {
		return "", false
	}
	service := obj.(*corev1.Service)
	controller := metav1.GetControllerOf(service)
	switch want := map[string]string{sandboxNameHashLabel: sandboxNameHash(name)}; {
	case controller == nil:
		return "has no controller", true
	case controller.Kind != "Sandbox" || controller.UID != uid:
		return fmt.Sprintf("is controlled by %s %s (%s), not the cache's Sandbox (%s)", controller.Kind, controller.Name, controller.UID, uid), true
	case !maps.Equal(service.Spec.Selector, want):
		return fmt.Sprintf("selects %v, not the cache's pod alone (%v)", service.Spec.Selector, want), true
	case service.Spec.ClusterIP != corev1.ClusterIPNone || service.Spec.ExternalName != "":
		kind := service.Spec.Type
		if kind == "" {
			kind = corev1.ServiceTypeClusterIP
		}
		return fmt.Sprintf("is a %s Service (clusterIP %q, externalName %q), not the headless Service the controller makes", kind, service.Spec.ClusterIP, service.Spec.ExternalName), true
	}
	return "", true
}

func (r *Runtime) awaitCacheService(ctx context.Context, repo ghrepo.Repository, cache *sandbox) error {
	name := cache.Name
	why := "is not made yet"
	err := r.await(ctx, r.bootTimeout, "the repository cache's Service "+name, func(context.Context) (bool, error) {
		refusal, made := r.cacheServiceRefusal(name, cache.UID)
		if made && refusal == "" {
			return true, nil
		}
		if made && refusal != why {
			why = refusal
			r.log.Warn("sandbox runtime: the repository cache's Service is not the cache's", "service", name, "repo", repo.String(), "why", refusal)
		}
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("the repository cache's Service %s %s: %w", name, why, err)
	}
	return nil
}

var cacheFailures = []string{"CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError", "RunContainerError"}

// RepositoryCache is repo's cache as the stores show it: the Sandbox named CacheSandboxName(repo)
// whose cacheRepository is repo (a name another repository's cache occupies is logged once and
// answers not found); its State — refused, naming its Service and why, while a Service of its name
// is not its own (cacheServiceRefusal), since its issue pods would hand that Service the cache's
// token; otherwise starting while the Sandbox owns no live pod, the pod is not yet running, or the
// controller has made no Service for it yet, failing with the kubelet's reason while its container
// waits on one of cacheFailures or the pod has failed, ready once the pod's Ready condition is True
// (the readiness probe passed) and its Service is made, with its address, that Service's
// (cacheURL), and cloning otherwise — and RetainedUntil from annotationCacheUnusedAt plus the
// retention when the annotation is set. Not found when no Sandbox of the name is stored.
func (r *Runtime) RepositoryCache(repo ghrepo.Repository) (CacheStatus, bool) {
	name := CacheSandboxName(r.project, repo)
	s, err := r.storedSandbox(name)
	if err != nil || s == nil || s.Labels[labelCache] == "" {
		return CacheStatus{}, false
	}
	held, err := cacheRepository(s.Annotations)
	if err != nil || !sameRepository(held, repo) {
		r.mu.Lock()
		first := !r.occupiedCaches[name]
		r.occupiedCaches[name] = true
		r.mu.Unlock()
		if first {
			r.log.Warn("sandbox runtime: the name of a repository's cache is held by another", "sandbox", name, "repo", repo.String(), "held", s.Annotations[annotationCacheRepo])
		}
		return CacheStatus{}, false
	}
	status := CacheStatus{Repo: held, Sandbox: name}
	pod := r.storedPod(name)
	status.State, status.Reason = cachePodState(pod, ownedBy(pod, s.UID))
	if status.State == cacheReady {
		status.Ready, status.Address = true, r.cacheURL(name)
	}
	switch refusal, made := r.cacheServiceRefusal(name, s.UID); {
	case refusal != "":
		status.State, status.Reason, status.Ready, status.Address = cacheRefused, "its Service "+name+" "+refusal, false, ""
	case !made && status.State == cacheReady:
		status.State, status.Ready, status.Address = cacheStarting, false, ""
	}
	if at, err := time.Parse(time.RFC3339, s.Annotations[annotationCacheUnusedAt]); err == nil {
		status.RetainedUntil = at.Add(r.cacheConfig.Retain)
	}
	return status, true
}

func cachePodState(pod *corev1.Pod, owned bool) (state, reason string) {
	if !owned || pod.DeletionTimestamp != nil {
		return cacheStarting, ""
	}
	if pod.Status.Phase == corev1.PodFailed {
		return cacheFailing, fmt.Sprintf("pod %s Failed: %s %s", pod.Name, pod.Status.Reason, pod.Status.Message)
	}
	ready := podCondition(pod, corev1.PodReady)
	container := containerStatus(pod, cacheContainer)
	switch {
	case ready != nil && ready.Status == corev1.ConditionTrue:
		return cacheReady, ""
	case container != nil && container.State.Waiting != nil && slices.Contains(cacheFailures, container.State.Waiting.Reason):
		return cacheFailing, fmt.Sprintf("container %s %s: %s (restarted %d times)", cacheContainer, container.State.Waiting.Reason, container.State.Waiting.Message, container.RestartCount)
	case pod.Status.Phase == corev1.PodRunning:
		return cacheCloning, ""
	}
	return cacheStarting, ""
}

// RepositoryCaches is every cache the stores hold whose repository parses, sorted by repository,
// each as RepositoryCache answers it with its volume claim's name, as the controller names the
// claim it makes from the Sandbox's template (cacheClaimName), and the last health read
// (readCacheHealth) of the pod it owns now, none when that read was of another: what `legion
// state` shows of the caches, and what the daemon's capability report reads of their room.
func (r *Runtime) RepositoryCaches() []CacheStatus {
	var caches []CacheStatus
	for _, u := range r.storedCaches() {
		repo, err := cacheRepository(u.GetAnnotations())
		if err != nil {
			continue
		}
		status, found := r.RepositoryCache(repo)
		if !found {
			continue
		}
		status.Claim = cacheClaimName(status.Sandbox)
		r.mu.Lock()
		read, held := r.cacheHealth[status.Sandbox]
		r.mu.Unlock()
		if pod := r.storedPod(status.Sandbox); held && pod != nil && pod.UID == read.pod {
			status.Health, status.HealthError = read.health, read.err
		}
		caches = append(caches, status)
	}
	slices.SortFunc(caches, func(a, b CacheStatus) int {
		return strings.Compare(strings.ToLower(a.Repo.String()), strings.ToLower(b.Repo.String()))
	})
	return caches
}

type cacheHealthRead struct {
	pod    types.UID
	health *repocache.Health
	err    string
}

func (r *Runtime) readCacheHealth(ctx context.Context) {
	reads := map[string]cacheHealthRead{}
	client := r.cacheHealthClient()
	for _, u := range r.storedCaches() {
		repo, err := cacheRepository(u.GetAnnotations())
		if err != nil {
			continue
		}
		status, found := r.RepositoryCache(repo)
		if !found || !status.Ready {
			continue
		}
		pod := r.storedPod(status.Sandbox)
		if pod == nil || pod.Status.PodIP == "" {
			continue
		}
		read := cacheHealthRead{pod: pod.UID}
		address := "http://" + net.JoinHostPort(pod.Status.PodIP, strconv.Itoa(repocache.Port))
		health, err := cacheHealthOf(ctx, client, address, repo)
		if err != nil {
			read.err = storetext.FarSideError(err.Error())
		} else {
			read.health = &health
		}
		reads[status.Sandbox] = read
	}
	r.mu.Lock()
	r.cacheHealth = reads
	r.mu.Unlock()
}

func (r *Runtime) cacheStreams(ctx context.Context, pod *corev1.Pod, repo ghrepo.Repository) int {
	if pod.Status.PodIP == "" {
		return 0
	}
	address := "http://" + net.JoinHostPort(pod.Status.PodIP, strconv.Itoa(repocache.Port))
	health, err := cacheHealthOf(ctx, r.cacheHealthClient(), address, repo)
	if err != nil {
		r.log.Warn("sandbox runtime: the repository cache's streams could not be read before its replacement or its deletion", "pod", pod.Name, "repo", repo.String(), "error", err)
		return 0
	}
	if health.Streams == nil {
		return 0
	}
	return *health.Streams
}

func cacheHealthOf(ctx context.Context, client *http.Client, address string, repo ghrepo.Repository) (repocache.Health, error) {
	bounded, cancel := call(ctx)
	defer cancel()
	request, err := http.NewRequestWithContext(bounded, http.MethodGet, address+"/healthz", nil)
	if err != nil {
		return repocache.Health{}, err
	}
	response, err := client.Do(request)
	if err != nil {
		return repocache.Health{}, err
	}
	defer response.Body.Close()
	if named := response.Header.Get(workspace.CacheRepositoryHeader); !strings.EqualFold(named, repo.String()) {
		return repocache.Health{}, fmt.Errorf("GET %s/healthz answered %s naming the repository %q, not %s", address, response.Status, named, repo)
	}
	var health repocache.Health
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		return repocache.Health{}, fmt.Errorf("GET %s/healthz answered %s with a body that is not the cache's health: %w", address, response.Status, err)
	}
	return health, nil
}

func (r *Runtime) cacheHealthClient() *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: r.cacheDial, DisableKeepAlives: true}}
}

func (r *Runtime) storedCaches() []*unstructured.Unstructured {
	var caches []*unstructured.Unstructured
	for _, obj := range r.sandboxes.GetStore().List() {
		u := obj.(*unstructured.Unstructured)
		if isStoredCache(u) {
			caches = append(caches, u)
		}
	}
	slices.SortFunc(caches, func(a, b *unstructured.Unstructured) int { return strings.Compare(a.GetName(), b.GetName()) })
	return caches
}

func isStoredCache(u *unstructured.Unstructured) bool {
	return u.GetLabels()[labelCache] != "" && u.GetDeletionTimestamp() == nil
}

func (r *Runtime) refreshCacheTokens(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, runtime.CredentialRefreshCaller)
	for _, u := range r.storedCaches() {
		repo, err := cacheRepository(u.GetAnnotations())
		if err != nil {
			continue
		}
		s, err := decodeSandbox(u)
		if err != nil {
			r.log.Warn("sandbox runtime: repository cache token refresh failed", "sandbox", u.GetName(), "err", err)
			continue
		}
		if err := r.writeCacheSecret(ctx, s, repo); err != nil {
			r.log.Warn("sandbox runtime: repository cache token refresh failed", "sandbox", s.Name, "repo", repo.String(), "err", err)
		}
	}
}

type cacheSweepWork struct {
	name   string
	stored *unstructured.Unstructured
	repo   ghrepo.Repository
}

// SweepRepositoryCaches judges each stored repository cache separately from claim
// reconciliation. The cache set (Options.CacheRepositories) is the repositories of the project's
// live issue records and of the launches since the daemon last read them. For each stored cache
// Sandbox: a repository that does not parse, or a shape this runtime does not build, is logged
// and kept, as sweep keeps a Sandbox it cannot judge (the next boot's census refuses it by name);
// a repository the set holds has its cache's annotationCacheUnusedAt and
// annotationCacheOldUnusedAt removed; one the set does not — no live record and no launch since
// the last read names it — is marked with now once, kept while now minus the mark is under the
// retention, and deleted after it (deleteFenced, in the foreground, so its volume and Secret go
// with it), logged with the repository and how long it was kept. A cache an earlier release
// marked under annotationCacheOldUnusedAt loses that annotation at the first pass that judges it
// (sweepOldMarkedCache), in the set or not. Outside the set it keeps the time of its first mark,
// the earlier of its marks that parse as a time: it is retired at that pass when that mark is one
// retention old or more, and otherwise has that time written under annotationCacheUnusedAt in the
// patch that removes the old annotation, so it retires one retention after its first mark; one
// none of whose marks parses is marked with now in that patch, with a warning naming each value,
// and kept one retention. For each repository in the set the pass also ensures its cache:
// it creates one that is missing and replaces a drifted or dead pod. The daemon schedules this pass
// after boot reconciliation and periodically thereafter. While the project is paused
// (Options.Paused) it reads no cache set, ensures none, and retires every stored cache it can
// judge, its marks and its retention aside, once no launch begun before the pause still reads
// it (retirePausedCache). The first pass after resume makes the set's caches again. Each cache
// runs under its launch turn, fenced to the Sandbox as the store held it. Individual cache
// failures are logged and retried on later passes. If the pass runs out of time, the next
// starts after the Sandbox it last attempted and wraps around, so that Sandbox cannot hold
// later ones back every time.
func (r *Runtime) SweepRepositoryCaches(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = githubrate.WithCaller(ctx, runtime.OrphanSweepCaller)
	pause, paused := r.projectPaused()
	var cached []ghrepo.Repository
	if !paused {
		cached = r.cacheRepositories()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	work := make([]cacheSweepWork, 0, 2*len(cached))
	for _, obj := range r.sandboxes.GetStore().List() {
		if u := obj.(*unstructured.Unstructured); isStoredCache(u) {
			work = append(work, cacheSweepWork{name: u.GetName(), stored: u})
		}
	}
	for _, repo := range cached {
		work = append(work, cacheSweepWork{name: CacheSandboxName(r.project, repo), repo: repo})
	}
	slices.SortStableFunc(work, func(a, b cacheSweepWork) int { return strings.Compare(a.name, b.name) })

	r.mu.Lock()
	after := r.cacheSweepAfter
	r.mu.Unlock()
	start := 0
	if after != "" {
		if next := slices.IndexFunc(work, func(w cacheSweepWork) bool { return w.name > after }); next >= 0 {
			start = next
		}
	}
	var last string
	for range work {
		if ctx.Err() != nil {
			break
		}
		w := work[start]
		start++
		if start == len(work) {
			start = 0
		}
		last = w.name
		if w.stored != nil {
			if err := r.sweepCache(ctx, w.stored, cached, pause, paused); err != nil && ctx.Err() == nil {
				r.log.Warn("sandbox runtime: repository cache sweep failed; tried at the next sweep", "sandbox", w.name, "err", err)
			}
			continue
		}
		if err := r.EnsureRepositoryCache(ctx, w.repo); err != nil && ctx.Err() == nil {
			r.log.Warn("sandbox runtime: repository cache sweep failed; tried at the next sweep", "sandbox", w.name, "repo", w.repo.String(), "err", err)
		}
	}
	err := ctx.Err()
	if err == context.DeadlineExceeded && last != "" {
		r.mu.Lock()
		r.cacheSweepAfter = last
		r.mu.Unlock()
		return fmt.Errorf("repository cache pass ran out of time; last attempted Sandbox %s: %w", last, err)
	}
	return err
}

func (r *Runtime) projectPaused() (int64, bool) {
	if r.paused == nil {
		return 0, false
	}
	return r.paused()
}

func (r *Runtime) sweepCache(ctx context.Context, u *unstructured.Unstructured, cached []ghrepo.Repository, pause int64, paused bool) error {
	repo, err := cacheRepository(u.GetAnnotations())
	if err != nil {
		return fmt.Errorf("%w; kept", err)
	}
	if reason := cacheSandboxShape(*u); reason != "" {
		return fmt.Errorf("Sandbox %s%s; kept", u.GetName(), reason)
	}
	release, err := r.lockPod(ctx, u.GetName())
	if err != nil {
		return err
	}
	defer release()
	s, err := decodeSandbox(u)
	if err != nil {
		return err
	}
	if paused {
		return r.retirePausedCache(ctx, s, repo, pause)
	}
	held := slices.ContainsFunc(cached, func(m ghrepo.Repository) bool { return sameRepository(m, repo) })
	if old, markedBefore := s.Annotations[annotationCacheOldUnusedAt]; markedBefore {
		return r.sweepOldMarkedCache(ctx, s, repo, held, old)
	}
	marked := s.Annotations[annotationCacheUnusedAt]
	if held {
		if marked != "" {
			if _, err := r.markUnused(ctx, s, nil); err != nil {
				return err
			}
			r.log.Info("sandbox runtime: repository cache back in the cache set; its marks cleared, kept", "sandbox", s.Name, "repo", repo.String())
		}
		return nil
	}
	now := r.now()
	if marked == "" {
		stamp := now.UTC().Format(time.RFC3339)
		if _, err := r.markUnused(ctx, s, &stamp); err != nil {
			return err
		}
		r.log.Info("sandbox runtime: repository cache no longer in the cache set; kept for its retention",
			"sandbox", s.Name, "repo", repo.String(), "retain", r.cacheConfig.Retain.String())
		return nil
	}
	at, err := time.Parse(time.RFC3339, marked)
	if err != nil {
		return fmt.Errorf("%s is %q, not a time: %w; kept", annotationCacheUnusedAt, marked, err)
	}
	kept := now.Sub(at)
	if kept < r.cacheConfig.Retain {
		return nil
	}
	return r.deleteFenced(ctx, s, "sandbox runtime: retired a repository cache no longer in the cache set",
		"repo", repo.String(), "kept", kept.Truncate(time.Second).String())
}

func (r *Runtime) retirePausedCache(ctx context.Context, s *sandbox, repo ghrepo.Repository, pause int64) error {
	if pod, setting := r.settingUpFrom(repo); setting {
		r.log.Info("sandbox runtime: repository cache of a paused project is retired once no issue pod sets up from it",
			"sandbox", s.Name, "repo", repo.String(), "pause", pause, "pod", pod)
		return nil
	}
	if pod := r.storedPod(s.Name); ownedBy(pod, s.UID) && pod.DeletionTimestamp == nil && !terminal(pod) {
		if streams := r.cacheStreams(ctx, pod, repo); streams > 0 {
			r.log.Info("sandbox runtime: repository cache of a paused project is retired once it serves no stream",
				"sandbox", s.Name, "repo", repo.String(), "pause", pause, "streams", streams)
			return nil
		}
	}
	return r.deleteFenced(ctx, s, "sandbox runtime: retired a repository cache while the project is paused",
		"repo", repo.String(), "pause", pause)
}

func (r *Runtime) settingUpFrom(repo ghrepo.Repository) (string, bool) {
	now := r.now()
	var names []string
	for _, obj := range r.pods.GetStore().List() {
		pod := obj.(*corev1.Pod)
		if fetched, named := fetchRepository(pod); !named || !sameRepository(fetched, repo) || !settingUp(pod) {
			continue
		}
		u, err := r.storedObject(pod.Name)
		keptVolume := err == nil && u != nil && storedOwnsKeptVolume(u)
		if _, _, stuck := neverStarted(pod, now, r.startBoundFor(keptVolume)); stuck {
			continue
		}
		names = append(names, pod.Name)
	}
	if len(names) == 0 {
		return "", false
	}
	return slices.Min(names), true
}

func (r *Runtime) sweepOldMarkedCache(ctx context.Context, s *sandbox, repo ghrepo.Repository, held bool, old string) error {
	if held {
		if _, err := r.markUnused(ctx, s, nil); err != nil {
			return err
		}
		r.log.Info("sandbox runtime: repository cache back in the cache set; its marks cleared, kept",
			"sandbox", s.Name, "repo", repo.String(), annotationCacheOldUnusedAt, old)
		return nil
	}
	marked := s.Annotations[annotationCacheUnusedAt]
	now := r.now()
	first := marked
	at, err := time.Parse(time.RFC3339, first)
	if oldAt, oldErr := time.Parse(time.RFC3339, old); oldErr == nil && (err != nil || oldAt.Before(at)) {
		first, at, err = old, oldAt, nil
	}
	if err == nil {
		if kept := now.Sub(at); kept >= r.cacheConfig.Retain {
			return r.deleteFenced(ctx, s, "sandbox runtime: retired a repository cache no longer in the cache set",
				"repo", repo.String(), "kept", kept.Truncate(time.Second).String(), annotationCacheOldUnusedAt, old)
		}
		if _, err := r.markUnused(ctx, s, &first); err != nil {
			return err
		}
		r.log.Info("sandbox runtime: repository cache marked at its first mark, its old annotation removed; kept for the rest of its retention",
			"sandbox", s.Name, "repo", repo.String(), annotationCacheOldUnusedAt, old, annotationCacheUnusedAt, first, "retain", r.cacheConfig.Retain.String())
		return nil
	}
	stamp := now.UTC().Format(time.RFC3339)
	if _, err := r.markUnused(ctx, s, &stamp); err != nil {
		return err
	}
	values := []any{"sandbox", s.Name, "repo", repo.String(), annotationCacheOldUnusedAt, old}
	if marked != "" {
		values = append(values, annotationCacheUnusedAt, marked)
	}
	r.log.Warn("sandbox runtime: repository cache carries no mark that is a time; marked with this sweep's time, its old annotation removed", values...)
	r.log.Info("sandbox runtime: repository cache no longer in the cache set; kept for its retention",
		"sandbox", s.Name, "repo", repo.String(), "retain", r.cacheConfig.Retain.String(), annotationCacheOldUnusedAt, old)
	return nil
}

func (r *Runtime) markUnused(ctx context.Context, s *sandbox, stamp *string) (*sandbox, error) {
	body, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"uid": string(s.UID), "annotations": map[string]*string{annotationCacheUnusedAt: stamp, annotationCacheOldUnusedAt: nil}},
	})
	if err != nil {
		return nil, err
	}
	u, err := r.sandboxClient().Patch(ctx, s.Name, types.MergePatchType, body, metav1.PatchOptions{})
	if err != nil {
		return nil, fmt.Errorf("annotate sandbox %s: %w", s.Name, err)
	}
	return decodeSandbox(u)
}
