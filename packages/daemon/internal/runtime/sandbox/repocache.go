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
	"net/url"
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

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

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
	return r.ensureRepositoryCacheInTurn(ctx, name, repo)
}

func (r *Runtime) ensureRepositoryCacheInTurn(ctx context.Context, name string, repo ghrepo.Repository) (*sandbox, error) {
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
		if err := r.validateCacheSandbox(u, repo); err != nil {
			return nil, err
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

func (r *Runtime) validateCacheSandbox(u *unstructured.Unstructured, repo ghrepo.Repository) error {
	name := u.GetName()
	if project := u.GetLabels()[labelProject]; project != r.project {
		return fmt.Errorf("sandbox %s exists but is not project %s's (%s=%q)", name, r.project, labelProject, project)
	}
	held, err := cacheRepository(u.GetAnnotations())
	if err != nil {
		return fmt.Errorf("sandbox %s, the name of %s's cache, is no repository's cache: %w", name, repo, err)
	}
	if !sameRepository(held, repo) {
		return fmt.Errorf("sandbox %s, the name of %s's cache, is the repository cache of %s", name, repo, held)
	}
	if reason := cacheSandboxShape(*u); reason != "" {
		return fmt.Errorf("sandbox %s%s", name, reason)
	}
	return nil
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

func (r *Runtime) cachePodNeedsReconcile(s *sandbox, pod *corev1.Pod, owned bool, account string) bool {
	if s.mode() == modeSuspended || templateResized(s, r.cacheConfig.Resources) ||
		templateRebound(s, r.cacheConfig.Bucket, account) || templateMoved(s, r.scheduling) ||
		r.templateReoriginated(s) {
		return true
	}
	if !owned {
		return false
	}
	_, imageDrifted := imageDrift(pod, r.image)
	_, accountDrifted := accountDrift(pod, account)
	return imageDrifted || accountDrifted || terminal(pod)
}

func (r *Runtime) reconcileCachePod(ctx context.Context, s *sandbox, repo ghrepo.Repository) error {
	pod := r.storedPod(s.Name)
	owned := ownedBy(pod, s.UID) && pod.DeletionTimestamp == nil
	account := r.cachePodAccount()
	if !r.cachePodNeedsReconcile(s, pod, owned, account) {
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
	return cacheServiceMismatch(obj.(*corev1.Service), uid), true
}

func cacheServiceMismatch(service *corev1.Service, uid types.UID) string {
	name := service.Name
	if service.DeletionTimestamp != nil {
		return "is being deleted"
	}
	controller := metav1.GetControllerOf(service)
	switch want := map[string]string{sandboxNameHashLabel: sandboxNameHash(name)}; {
	case controller == nil:
		return "has no controller"
	case controller.Kind != "Sandbox" || controller.UID != uid:
		return fmt.Sprintf("is controlled by %s %s (%s), not the cache's Sandbox (%s)", controller.Kind, controller.Name, controller.UID, uid)
	case !maps.Equal(service.Spec.Selector, want):
		return fmt.Sprintf("selects %v, not the cache's pod alone (%v)", service.Spec.Selector, want)
	case service.Spec.ClusterIP != corev1.ClusterIPNone || service.Spec.ExternalName != "":
		kind := service.Spec.Type
		if kind == "" {
			kind = corev1.ServiceTypeClusterIP
		}
		return fmt.Sprintf("is a %s Service (clusterIP %q, externalName %q), not the headless Service the controller makes", kind, service.Spec.ClusterIP, service.Spec.ExternalName)
	}
	return ""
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

func (r *Runtime) RepositoryCache(repo ghrepo.Repository) (CacheStatus, bool) {
	status, s, _ := r.readRepositoryCache(repo)
	return status, s != nil
}

func (r *Runtime) readRepositoryCache(repo ghrepo.Repository) (CacheStatus, *sandbox, *corev1.Pod) {
	name := CacheSandboxName(r.project, repo)
	s, err := r.storedSandbox(name)
	if err != nil || s == nil || s.DeletionTimestamp != nil || s.Labels[labelCache] == "" {
		return CacheStatus{}, nil, nil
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
		return CacheStatus{}, nil, nil
	}
	status := CacheStatus{Repo: held, Sandbox: name}
	var pod *corev1.Pod
	if s.mode() == modeSuspended {
		status.State = cacheStarting
	} else {
		pod = r.storedPod(name)
		status.State, status.Reason = cachePodState(pod, ownedBy(pod, s.UID))
	}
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
	return status, s, pod
}

func (r *Runtime) usesRepositoryCache(issue string, repo ghrepo.Repository) bool {
	if repo.IsZero() {
		return false
	}
	if !r.sandboxConfig.VirtualWorkspace(issue, repo.String()) {
		return true
	}
	name, err := r.issueSandbox(issue)
	return err == nil && r.storedScopedVolume(name)
}

func (r *Runtime) reusesCheckout(issue string, repo ghrepo.Repository) bool {
	name, err := issueSandboxName(r.project, issue)
	if err != nil {
		return false
	}
	u, err := r.storedObject(name)
	if err != nil || u == nil || u.GetDeletionTimestamp() != nil || !r.keepsIssueVolume(u, r.clock.Now()) {
		return false
	}
	pod := r.storedPod(name)
	if !ownedBy(pod, u.GetUID()) || pod.DeletionTimestamp != nil {
		return false
	}
	if pod.Status.Phase != corev1.PodRunning {
		init := initContainerStatus(pod, initContainer)
		if init == nil || init.State.Terminated == nil || init.State.Terminated.ExitCode != 0 {
			return false
		}
	}
	from, named := fetchRepository(pod)
	return named && from == repo
}

func (r *Runtime) IssueRepositoryCacheWait(issue string, repo ghrepo.Repository) error {
	if !r.usesRepositoryCache(issue, repo) || r.reusesCheckout(issue, repo) {
		return nil
	}
	status, s, pod := r.readRepositoryCache(repo)
	var wait error
	switch {
	case s == nil:
		wait = fmt.Errorf("the repository cache of %s is missing or could not be read", repo)
	case !status.Ready:
		wait = fmt.Errorf("the repository cache of %s is not ready (%s)", repo, status.State)
	case r.cachePodNeedsReconcile(s, pod, true, r.cachePodAccount()):
		wait = fmt.Errorf("the repository cache of %s needs a restart", repo)
	}
	return r.recordCacheWait(repo, wait)
}

func (r *Runtime) CheckIssueRepositoryCache(ctx context.Context, issue string, repo ghrepo.Repository) error {
	if !r.usesRepositoryCache(issue, repo) {
		return nil
	}
	ctx, cancel := call(ctx)
	defer cancel()
	return r.recordCacheWait(repo, r.readCurrentCache(ctx, repo, !r.reusesCheckout(issue, repo)))
}

func (r *Runtime) checkScopedDisplacementCache(ctx context.Context, l launch, s *sandbox, pod *corev1.Pod) error {
	if !ownsScopedVolume(s) || pod == nil || pod.DeletionTimestamp != nil ||
		pod.Labels[labelWorkspace] == workspaceVirtual || beforeLaunchers(pod) {
		return nil
	}
	liveness := r.podLiveness(pod, s.UID, s.mode() == modeSuspended, true)
	if !liveness.live || liveness.stuck {
		return nil
	}
	from, named := fetchRepository(pod)
	repo := l.spec.Repository
	if !named || from == repo {
		return nil
	}
	ctx, cancel := call(ctx)
	defer cancel()
	if err := r.recordCacheWait(repo, r.readCurrentCache(ctx, repo, true)); err != nil {
		return &runtime.AwaitingPodRound{
			Pod:    r.locatorFor(l.spec.Claim, l.spec.Role, pod.UID, l.spec.Generation),
			Reason: fmt.Sprintf("pod %s keeps its checkout of %s while its replacement needs a new clone: %v", pod.Name, from, err),
		}
	}
	return nil
}

func (r *Runtime) readCurrentCache(ctx context.Context, repo ghrepo.Repository, requireReady bool) error {
	name := CacheSandboxName(r.project, repo)
	u, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read Sandbox %s for the repository cache of %s: %w", name, repo, err)
	}
	if u.GetDeletionTimestamp() != nil {
		return fmt.Errorf("sandbox %s for the repository cache of %s is being deleted", name, repo)
	}
	if err := r.validateCacheSandbox(u, repo); err != nil {
		return err
	}
	s, err := decodeSandbox(u)
	if err != nil {
		return fmt.Errorf("decode Sandbox %s for the repository cache of %s: %w", name, repo, err)
	}
	if s.mode() == modeSuspended {
		return fmt.Errorf("the repository cache of %s is suspended", repo)
	}
	pod, err := r.apiPod(ctx, name)
	if err != nil {
		return err
	}
	owned := ownedBy(pod, s.UID) && pod.DeletionTimestamp == nil
	if requireReady {
		if state, reason := cachePodState(pod, owned); state != cacheReady {
			if reason != "" {
				return fmt.Errorf("the repository cache of %s is not ready (%s): %s", repo, state, reason)
			}
			return fmt.Errorf("the repository cache of %s is not ready (%s)", repo, state)
		}
	}
	if r.cachePodNeedsReconcile(s, pod, owned, r.cachePodAccount()) {
		return fmt.Errorf("the repository cache of %s needs a restart", repo)
	}
	services, err := r.kube.CoreV1().Services(r.namespace).List(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + name})
	if err != nil {
		return fmt.Errorf("read Service %s for the repository cache of %s: %w", name, repo, err)
	}
	for i := range services.Items {
		service := &services.Items[i]
		if service.Name != name {
			continue
		}
		if why := cacheServiceMismatch(service, s.UID); why != "" {
			return fmt.Errorf("Service %s for the repository cache of %s %s", name, repo, why)
		}
		return nil
	}
	return fmt.Errorf("Service %s for the repository cache of %s does not exist", name, repo)
}

func (r *Runtime) recordCacheWait(repo ghrepo.Repository, wait error) error {
	if wait == nil {
		return nil
	}
	key := strings.ToLower(repo.String())
	r.mu.Lock()
	if r.cacheRequests == nil {
		r.cacheRequests = make(map[string]ghrepo.Repository)
	}
	r.cacheRequests[key] = repo
	r.mu.Unlock()
	return wait
}

var _ runtime.RepositoryCacheGate = (*Runtime)(nil)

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
		r.log.Warn("sandbox runtime: the repository cache's streams could not be read before its replacement", "pod", pod.Name, "repo", repo.String(), "error", err)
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

// NoteRepositoryChange tells the repository's cache pod that GitHub moved the branch, or
// changed the repository when the branch is empty, so the cache fetches without waiting
// for its backstop. The cache, which knows its default branch as of its last fetch, owes
// nothing for a push to another branch; a branch read here could be older than a rename.
// It sends no credential: the pod is reached by its IP, which a stranger may hold, and
// the notice says only that the repository moved. Each ask ends within the API timeout.
func (r *Runtime) NoteRepositoryChange(repo ghrepo.Repository, branch string) {
	status, found := r.RepositoryCache(repo)
	if !found || !status.Ready {
		return
	}
	pod := r.storedPod(status.Sandbox)
	if pod == nil || pod.Status.PodIP == "" {
		return
	}
	address := "http://" + net.JoinHostPort(pod.Status.PodIP, strconv.Itoa(repocache.Port))
	go r.askCacheFetch(address, repo, branch)
}

func (r *Runtime) askCacheFetch(address string, repo ghrepo.Repository, branch string) {
	bounded, cancel := call(context.Background())
	defer cancel()
	target := address + "/fetch"
	if branch != "" {
		target += "?branch=" + url.QueryEscape(branch)
	}
	request, err := http.NewRequestWithContext(bounded, http.MethodPost, target, nil)
	if err != nil {
		r.log.Warn("sandbox runtime: the repository cache could not be asked to fetch", "repo", repo.String(), "error", err)
		return
	}
	response, err := r.cacheHealthClient().Do(request)
	if err != nil {
		r.log.Warn("sandbox runtime: the repository cache could not be asked to fetch", "repo", repo.String(), "address", address, "error", err)
		return
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusAccepted, http.StatusNoContent:
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		// A cache image older than push notices fetches on its own timer.
	default:
		r.log.Warn("sandbox runtime: the repository cache refused to fetch", "repo", repo.String(), "address", address, "status", response.Status)
	}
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

func (r *Runtime) cacheSweepSet() []ghrepo.Repository {
	live := r.cacheRepositories()
	cached := slices.Clip(live)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, repo := range r.cacheRequests {
		if !slices.ContainsFunc(live, func(member ghrepo.Repository) bool { return sameRepository(member, repo) }) {
			cached = append(cached, repo)
		}
	}
	return cached
}

func (r *Runtime) SweepRepositoryCaches(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.cacheSweepPaused() {
		return nil
	}
	ctx = githubrate.WithCaller(ctx, runtime.OrphanSweepCaller)
	cached := r.cacheSweepSet()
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
		if ctx.Err() != nil || r.cacheSweepPaused() {
			break
		}
		w := work[start]
		start++
		if start == len(work) {
			start = 0
		}
		last = w.name
		if err := r.sweepCacheWork(ctx, w, cached); err != nil && ctx.Err() == nil {
			if w.stored != nil {
				r.log.Warn("sandbox runtime: repository cache sweep failed; tried at the next sweep", "sandbox", w.name, "err", err)
			} else {
				r.log.Warn("sandbox runtime: repository cache sweep failed", "sandbox", w.name, "repo", w.repo.String(), "err", err)
			}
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

func (r *Runtime) cacheSweepPaused() bool {
	return r.paused != nil && r.paused()
}

func (r *Runtime) sweepCacheWork(ctx context.Context, w cacheSweepWork, cached []ghrepo.Repository) error {
	if w.stored == nil && w.repo.IsZero() {
		return errors.New("ensure repository cache: no repository")
	}
	release, err := r.lockPod(ctx, w.name)
	if err != nil {
		return err
	}
	defer release()
	if r.cacheSweepPaused() {
		return nil
	}
	if w.stored != nil {
		return r.sweepStoredCacheInTurn(ctx, w.stored, cached)
	}
	_, err = r.ensureRepositoryCacheInTurn(ctx, w.name, w.repo)
	if ctx.Err() == nil {
		r.mu.Lock()
		if len(r.cacheRequests) != 0 {
			delete(r.cacheRequests, strings.ToLower(w.repo.String()))
		}
		r.mu.Unlock()
	}
	return err
}

func (r *Runtime) sweepStoredCacheInTurn(ctx context.Context, u *unstructured.Unstructured, cached []ghrepo.Repository) error {
	repo, err := cacheRepository(u.GetAnnotations())
	if err != nil {
		return fmt.Errorf("%w; kept", err)
	}
	if reason := cacheSandboxShape(*u); reason != "" {
		return fmt.Errorf("Sandbox %s%s; kept", u.GetName(), reason)
	}
	s, err := decodeSandbox(u)
	if err != nil {
		return err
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
