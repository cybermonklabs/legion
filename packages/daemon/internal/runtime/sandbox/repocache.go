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

// A repository cache is the third kind of Sandbox the runtime makes, beside the issue pods and the
// controller's (podKind) and the image probe: one per repository of the cache set
// (Options.CacheRepositories), holding a bare clone on a volume of its own and serving it to the
// issue pods' workspace-init containers (internal/repocache). It is no claim: nothing registers on
// the worker stream for it, no claim.Token names it, and `legion state` lists it under the
// repositories. Every place that lists the project's Sandboxes tells a cache apart by its marker
// label (labelCache) before anything else, as each does the probe.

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

// check is why c is no configuration a runtime whose other pods run as pod's accounts
// (Options.Pod) can make caches with, or nil. Besides the sizes and the reservation, it holds the
// bucket's pair as config's loader does (readCacheBucket): the bucket and the cache's account set
// together or not at all, and the cache's account never the one the issue pods run as, read as
// accountDrift reads an unset account (serviceAccountOr), since the bucket's grant to that account
// would reach every issue pod, nor the controller's own account where one is named
// (Pod.ControllerServiceAccount), since the grant would then reach the controller's pod.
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

// cachePodAccount is the ServiceAccount a cache pod runs as: the cache's own
// (RepositoryCache.ServiceAccount) while its bucket is on, else the one every issue pod runs as
// (runtime.kubernetes.pod.service_account), "" for the namespace's default. It is the one reading of
// that choice: the pod template is written with it (cachePodTemplate) and a cache pod is held to it
// (reconcileCachePod), so a cache pod the template makes is never drifted.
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

// cacheRepository is the repository a cache Sandbox, pod or Secret is for: its annotationCacheRepo,
// parsed. The one way any reader learns a cache's repository; the name is never parsed back, and
// the marker label names none.
func cacheRepository(annotations map[string]string) (ghrepo.Repository, error) {
	return ghrepo.Parse(annotationCacheRepo, annotations[annotationCacheRepo])
}

// sameRepository is whether a and b are one GitHub repository, which GitHub names regardless of
// case, as CacheSandboxName does.
func sameRepository(a, b ghrepo.Repository) bool { return strings.EqualFold(a.String(), b.String()) }

// cacheLabels are every object of a cache's labels: the project and the marker, no tree, issue,
// role or probe.
func (r *Runtime) cacheLabels() map[string]string {
	return map[string]string{labelProject: r.project, labelCache: cacheMarker}
}

// cacheManifest is repo's Sandbox as it is created: Suspended, as sandboxManifest creates every
// Sandbox, so no pod starts before its Secret exists; with a headless Service of its name
// (cacheURL), which resolves to the pod only while it is Ready; owning one claim template,
// cacheVolume, of the configured size, on the issue volumes' class; carrying the cache labels and
// the repository's annotation, as its pod template does.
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

// cachePodTemplate is a cache's pod: one container, cacheContainer, running `legion workspace-init
// cache` on the runtime's image, under gVisor with the workers' pod security and the probe's
// placement (which templateMoved holds a stored template to), mounting its volume at CacheRoot and
// its Secret's two tokens read-only —
// the provisioning token, as workspace-init mounts the issue pod's (LEGION_PROVISION_TOKEN_FILE),
// and the bearer token its clients present (LEGION_REPOSITORY_CACHE_TOKEN_FILE) — with a memory
// TMPDIR for the cache's one-shot credential and a readinessProbe of GET /readyz on
// repocache.Port, which needs no token. Restarted Always. It carries no model-route volume,
// provider key, operator mount or Dispatch variable: the process reads GitHub and serves pods,
// nothing else. It runs as cachePodAccount, and while the cache's bucket is on its container is
// also told the bucket (repocache.BucketEnv), which is all the bucket changes: the argv and the
// Secret's projection are the same either way. The token automount stays off with the bucket on
// too: on GKE the cache's Google identity comes from the node's metadata server through Workload
// Identity, never from a mounted Kubernetes token. The pod carries the Cluster Autoscaler's
// safeToEvictAnnotation as "true", with the bucket on or off, where the controller's pod, and an
// issue pod while its reservation is Guaranteed, carry "false" (podTemplate): a Sandbox is no
// controller the cluster autoscaler knows, so without the annotation the autoscaler keeps every
// node a cache pod runs on (no.scale.down.node.pod.not.backed.by.controller). A move makes the
// pod again on the same volume, in the same zone; a /tar stream the move cuts fails its fetch,
// and the daemon makes that issue pod again. Karpenter's do-not-disrupt, which the cluster
// autoscaler ignores, stays "true".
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
			// OnRootMismatch, as an issue pod's: the clone on the cache's volume is the pod user's
			// already, so a restart does not wait for the kubelet to re-own every file of it.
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

// cacheSecretMeta is a cache's Secret's metadata: the cache labels and annotation, and the Sandbox,
// by s's uid, as its one owner, as secretMeta gives a pod's Secret.
func (r *Runtime) cacheSecretMeta(s *sandbox, repo ghrepo.Repository) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name: cacheSecretName(s.Name), Namespace: r.namespace, Labels: r.cacheLabels(),
		Annotations: map[string]string{annotationCacheRepo: repo.String()},
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox", Name: s.Name, UID: s.UID,
		}},
	}
}

// cacheSandboxShape is why object is not a cache Sandbox this runtime builds, following its name,
// or "" when it is one: its repository annotation parses, it is labelled for no tree or issue, it
// runs one container, cacheContainer, and it owns one claim template, cacheVolume.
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

// nestedNames are the names of the list at path in object — each entry's name, or its
// metadata.name — in order; an entry with neither is "".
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

// ensureRepositoryCache is EnsureRepositoryCache answering the cache's Sandbox as the API last
// held it, which a launch checks the cache's Service against (awaitCacheService).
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

// ensureCacheSandbox is the Sandbox name, read from the API: created from cacheManifest when
// absent; refused when it is another repository's cache, is no cache Sandbox this runtime builds
// (cacheSandboxShape), or is another project's; waited out, within the boot timeout, while it is
// being deleted (the sweep retiring it), and then created afresh.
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

// writeCacheSecret brings s's Secret, cacheSecretName, to the implement App's token for repo
// (Options.Tokens) and the cache's bearer token: the one the Secret holds if it matches
// cacheBearerShape, else 32 random bytes, hex. It is left alone when it already holds both under
// the cache's labels, annotation and owner, and otherwise written through upsertSecret: created
// when absent, updated in place when s owns it, replaced when another uid owns it (a Secret an
// earlier Sandbox of the name left). The bearer token is kept for the runtime's own reads
// (cacheBearer). The issue pods' boot Secrets follow the token in the cache Secret at the next
// walk of refreshGitHubCredentials, including when a launch or the sweep makes the cache again.
// Where a CA bundle is configured (Options.GitCA) the Secret holds it under gitOriginCAKey, its
// bytes as configured now, and where none is it holds none, but for a bundle s's pod template
// still projects, which it keeps until that template is replaced (keptGitOriginCA).
//
// The token source is handed repo itself, since a configured rename resolves one repository at a
// time and only there (ProvisionTokens). The cache keeps repo as it was recorded in everything
// else: its Sandbox's name, its annotation, its volume and the `--repo` its fetch clones, so a
// cache a rename makes reachable again is the same cache, at the same address, as before.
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

// cacheBearerShape is a bearer token writeCacheSecret makes.
var cacheBearerShape = regexp.MustCompile(`^[0-9a-f]{64}$`)

// keepCacheBearer records name's bearer token as its Secret holds it.
func (r *Runtime) keepCacheBearer(name, bearer string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cacheBearers[name] = bearer
}

// cacheBearer is the bearer token of the cache Sandbox name as its Secret last held it, "" when the
// runtime has not written or read that Secret.
func (r *Runtime) cacheBearer(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cacheBearers[name]
}

// cacheURL is the address an issue pod's fetch reaches the cache Sandbox name at: its headless
// Service's name in the runtime's namespace, which resolves to the pod only while it is Ready.
func (r *Runtime) cacheURL(name string) string {
	return fmt.Sprintf("http://%s.%s.svc:%d", name, r.namespace, repocache.Port)
}

// cachePodNeedsReconcile is also used before an issue round replaces its pod, so provisioning
// cannot accept a cache only to restart it after taking down the issue's old pod.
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

// reconcileCachePod makes s's pod (again) when it must be: s is Suspended (a fresh create, or one a
// failed earlier run left Suspended), s's pod template reserves other than the configuration's
// runtime.kubernetes.repository_cache.resources (templateResized: the operator changed them),
// binds the cache to another bucket or account than the configuration now does (templateRebound:
// the bucket turned on or off, or another bucket or account configured), tells the cache another
// git origin than the configuration now names (templateReoriginated: git_base_url or git_ca_file
// set, changed or removed; a renewed bundle's bytes alone reach the pod through its Secret), or
// places the pod other than cachePodTemplate places it now (templateMoved: its RuntimeClass, node
// selector or tolerations differ, as for a cache an earlier release made on the retired Legion
// pool, or after the operator changed runtime.kubernetes.scheduling's node_selector or
// tolerations; a change of its priority_class alone does not make the pod again), or the pod it
// owns runs an image other than the runtime's (imageDrift), runs as a ServiceAccount other than
// the one a cache pod runs as now (cachePodAccount, accountDrift: the account is fixed for the
// pod's life, so a cache pod reaches the new one only by being made again), or has ended
// (terminal: evicted, say). The account is the cache's own while its bucket is on, so a cache pod
// on the issue pods' account is made again then, and the configuration's
// runtime.kubernetes.pod.service_account otherwise. A pod it would replace while that pod still
// runs waits until the cache serves no stream (cacheStreams), whichever of those replaces it:
// replacing it ends every tar it is sending, which fails each fetch reading one and has the daemon
// make its issue pod again, so the replacement is left to a later sweep while a tar is sent or
// queued. It suspends s if needed, waits for the controller to confirm suspension and checks that
// the pod is gone (awaitPodGone). It then sets the pod template with the current image,
// reservation, placement, bucket, account and git origin, and sets the Sandbox Running in the same
// patch, as relaunch does. The Sandbox and its volume are kept through every replacement: a
// drifted pod costs a new pod, not a new clone. A Running Sandbox whose template reserves, binds,
// places and names the git origin as the configuration does, and whose pod is live on the right
// image under the right account or not made yet — the controller makes one — is left alone, so the
// pod a replacement makes is accepted by the next ensure. While a pod waits for its streams, its
// Secret keeps the bundle its template projects (writeCacheSecret, keptGitOriginCA).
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
	// A pod made again is refused while the project release holds every pod, before the running
	// one is suspended: the cache keeps serving, or keeps its Suspended Sandbox, for the release
	// to delete, rather than lose its pod to a replacement that can never be made.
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

// templateResized is whether s's pod template gives the cache container requirements other than
// want, quantity by quantity. It reads the template, never the pod: GKE Autopilot rewrites a pod's
// requirements at admission (an ephemeral-storage limit down to its request), so a pod need not
// match the template it was made from.
func templateResized(s *sandbox, want corev1.ResourceRequirements) bool {
	for _, c := range s.Spec.PodTemplate.Spec.Containers {
		if c.Name == cacheContainer {
			return !equality.Semantic.DeepEqual(c.Resources, want)
		}
	}
	return true
}

// templateRebound is whether s's pod template binds the cache otherwise than bucket and account,
// the configuration's bucket ("" while it is off) and the account a cache pod runs as now
// (cachePodAccount): its cache container told another bucket (repocache.BucketEnv), or one where
// the configuration names none, or none where it names one, or the template's ServiceAccount
// another account, each read as accountDrift reads one (serviceAccountOr). It reads the template,
// as templateResized does, since the template is the pod the controller makes next: a template
// written before the bucket was turned on or off would make the next pod on the old binding though
// no pod is live yet to drift, and a template written for another bucket makes a pod that runs as
// the right account and writes the wrong bucket, which no reading of the pod's account shows.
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

// templateMoved is whether s's pod template places the cache's pod other than cachePodTemplate
// places it under scheduling: a RuntimeClass other than gvisor, or a node selector or tolerations
// other than scheduling's (nodeSelector, tolerations), an absent and an empty one alike. A cache
// an earlier release made selects the retired Legion pool's label and tolerates its taint, and the
// Sandbox controller makes every later pod of the cache from that template, after a drain deletes
// the pod, say. It reads the template, never the pod: RuntimeClass admission adds the class's own
// selector and tolerations to the pod, so a pod need not match the template it was made from.
func templateMoved(s *sandbox, scheduling Scheduling) bool {
	spec := s.Spec.PodTemplate.Spec
	return spec.RuntimeClassName == nil || *spec.RuntimeClassName != gvisor ||
		!equality.Semantic.DeepEqual(spec.NodeSelector, scheduling.NodeSelector) ||
		!equality.Semantic.DeepEqual(spec.Tolerations, scheduling.Tolerations)
}

// The states of a repository cache, as legion state shows them and a failed fetch names them.
const (
	cacheStarting = "starting"
	cacheCloning  = "cloning"
	cacheReady    = "ready"
	cacheFailing  = "failing"
	cacheRefused  = "refused"
)

// sandboxNameHashLabel is the label the Agent Sandbox controller stamps on every pod and Service it
// makes for a Sandbox, and the one key a Service it makes selects by (agent-sandbox v1.0.3,
// controllers/sandbox_controller.go, sandboxLabel).
const sandboxNameHashLabel = "agents.x-k8s.io/sandbox-name-hash"

// sandboxNameHash is the controller's value of sandboxNameHashLabel for the Sandbox name: the
// name's 32-bit FNV-1a hash as eight lowercase hex digits (sandbox_controller.go, NameHash).
func sandboxNameHash(name string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return fmt.Sprintf("%08x", h.Sum32())
}

// cacheServiceRefusal is why the Service named name, as the store holds it, is not the cache
// Sandbox's with uid — "" when it is — and whether a Service of the name is made at all, or its
// store cannot be trusted. It is the Sandbox's only when the Sandbox controls it, by uid, it
// selects exactly the pods the controller stamps with the hash of the Sandbox's name
// (sandboxNameHashLabel), and it is headless with no external name: the shape the controller makes.
// The name alone proves nothing, and an issue pod's fetch presents the cache's token to whatever
// the name reaches. Anyone who may create a Service in the namespace could make one of the cache's
// name first. Without the controller's tracking label the controller refuses to adopt it and leaves
// it routing elsewhere; with that label the controller adopts it, writing its own controller
// reference and the exact selector, but keeps its type and external name, so an ExternalName
// Service whose name resolves to its maker's host passes on owner and selector alone. While the
// Services list or watch is failing (serviceFeed), the store may hold a Service that has since
// changed, so nothing in it is trusted.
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

// awaitCacheService waits until the cache Sandbox cache, as the API last held it, has its own
// Service (cacheServiceRefusal), which the controller makes beside the cache's pod, before an
// issue pod is told the cache's address and token: its fetch presents that token to whatever the
// Service's name reaches. Each refusal is logged as it changes, and the wait fails at the boot
// timeout naming the Service and the last.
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

// cacheFailures are the reasons a container waits with that make a cache failing: it is restarting
// after exits, or cannot start at all.
var cacheFailures = []string{"CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError", "RunContainerError"}

// RepositoryCache is repo's cache as the stores show it: the Sandbox named CacheSandboxName(repo)
// whose cacheRepository is repo (a name another repository's cache occupies is logged once and
// answers not found); its State — refused, naming its Service and why, while a Service of its name
// is not its own (cacheServiceRefusal), since its issue pods would hand that Service the cache's
// token; otherwise starting while the Sandbox is suspended or owns no live pod, the pod is not yet
// running, or the Service does not exist, and failing with the kubelet's reason while its container
// waits on one of cacheFailures or the pod has failed, ready once the pod's Ready condition is True
// (the readiness probe passed) and its Service is made, with its address, that Service's
// (cacheURL), and cloning otherwise — and RetainedUntil from annotationCacheUnusedAt plus the
// retention when the annotation is set. A missing or deleting Sandbox is not a cache to read.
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
		// The controller has not necessarily removed the old Ready pod yet.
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
	return !repo.IsZero() && !r.sandboxConfig.VirtualWorkspace(issue, repo.String())
}

// A replacement can reuse a kept checkout only if workspace-init completed for the same
// repository. A repository correction uses a different checkout, even on that disk.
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

// IssueRepositoryCacheWait protects pod replacement without making a slow clone block the sweep.
// A virtual workspace uses a different cache, so its replacement does not wait here.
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

// CheckIssueRepositoryCache is the last check under the issue pod's launch turn. An informer
// can still see the old Ready cache pod when Kubernetes has begun to delete its Sandbox.
func (r *Runtime) CheckIssueRepositoryCache(ctx context.Context, issue string, repo ghrepo.Repository) error {
	if !r.usesRepositoryCache(issue, repo) {
		return nil
	}
	ctx, cancel := call(ctx)
	defer cancel()
	// Even a retained checkout runs provisioning. It can skip Pod readiness, but not the
	// checks that avoid asking provisioning to use an invalid Sandbox or Service.
	return r.recordCacheWait(repo, r.readCurrentCache(ctx, repo, !r.reusesCheckout(issue, repo)))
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
	// The daemon's role can list Services, but cannot get them by name.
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
	// The daemon's next live-record refresh can replace the ordinary cache set.
	// Keep this request here until the cache sweep can act on it.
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

// cachePodState is the state RepositoryCache gives a cache from its pod alone, before its Service
// is read: starting while the cache's Sandbox owns no live pod (owned false, or the pod is going)
// or the pod is not yet running; failing, with the kubelet's reason, while the pod has failed or
// its container waits on one of cacheFailures; ready once the pod's Ready condition is True (the
// readiness probe passed); and cloning otherwise.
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

// cacheHealthRead is one health read of the cache whose pod was pod when the read began: what its
// /healthz answered, or why it could not be read.
type cacheHealthRead struct {
	pod    types.UID
	health *repocache.Health
	err    string
}

// readCacheHealth runs on the gh refresher's tick, after refreshCacheTokens: it asks every Ready
// cache's /healthz, each bounded by a call's budget, and keeps the answer, or why there is none,
// as that cache's last health read, which RepositoryCaches serves without asking again. It asks the
// cache's pod at its address as the store holds it, http://<pod ip>:8418, so a daemon outside the
// cluster that reaches pod addresses but resolves no cluster name reads it too, and it carries no
// credential: /healthz holds nothing secret, so a pod that took the address once the cache's pod
// was gone learns nothing, and its answer, naming another repository, is that read's failure. A
// cache that is not Ready has no read: the store already says it is not serving.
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
			// The error is the HTTP client's or the cache's own answer, which legion state
			// serves, so it is kept as any far side's error text is.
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

// cacheStreams is how many tars pod, repo's cache pod, is sending or holding in its queue, as its
// /healthz answers now, read as readCacheHealth reads it. It is 0 when there is nothing to read
// streams from: the pod has no address, its /healthz cannot be read (the read is logged), or it
// answers no streams (a cache of an earlier release, which counted none).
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

// cacheHealthOf is GET <address>/healthz through client, carrying no credential, decoded, within a
// call's budget: an error when the answer names a repository other than repo
// (workspace.CacheRepositoryHeader).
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

// cacheHealthClient reaches a cache's pod directly through cacheDial: no proxy stands between the
// daemon and a pod of its namespace.
func (r *Runtime) cacheHealthClient() *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: r.cacheDial, DisableKeepAlives: true}}
}

// storedCaches are the cache Sandboxes in the store that are not being deleted.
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

// refreshCacheTokens runs on the gh refresher's tick, after the walk of the role and boot Secrets:
// for every stored cache Sandbox whose repository parses, it brings the Secret to a fresh lease
// through writeCacheSecret. That also recreates a Secret that is gone, owned by the Sandbox's uid,
// and replaces one another uid owns, so the cache's fetches never run on an expired token and a
// lost Secret comes back within a tick. The issue pods' boot Secrets follow the token this writes
// at the next tick's walk, one tick after this pass restores a lost Secret or repairs a malformed
// token. The Sandbox is neither suspended nor replaced for a lost Secret: a pod stuck Pending on
// the missing mount starts once the kubelet retries it, and a running pod has the file re-projected
// within the kubelet's sync period. A write that fails is logged with the Sandbox's name and tried
// at the next tick.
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

// cacheSweepSet adds requests from pod replacements to the current live repository set.
// Neither a refresh of that set nor an interrupted sweep discards an unattempted request.
func (r *Runtime) cacheSweepSet() []ghrepo.Repository {
	live := r.cacheRepositories()
	cached := slices.Clip(live) // The daemon shares the live slice with other readers.
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, repo := range r.cacheRequests {
		if !slices.ContainsFunc(live, func(member ghrepo.Repository) bool { return sameRepository(member, repo) }) {
			cached = append(cached, repo)
		}
	}
	return cached
}

// SweepRepositoryCaches judges each stored repository cache separately from claim
// reconciliation. Its cache set includes the repositories of the project's live issue records,
// launches since the last record read, and pod replacements waiting for their cache.
// A replacement request lasts until the sweep attempts to ensure its cache.
// For each stored cache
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
		cached = r.cacheSweepSet()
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
	// Within a Sandbox name, judge its stored marks before ensuring the cache.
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
		err := r.EnsureRepositoryCache(ctx, w.repo)
		if ctx.Err() == nil {
			// Even on an ordinary failure, the attempt consumes this request. A replacement
			// still waiting will request it again; an abandoned replacement needs no retries.
			r.mu.Lock()
			if len(r.cacheRequests) != 0 {
				delete(r.cacheRequests, strings.ToLower(w.repo.String()))
			}
			r.mu.Unlock()
			if err != nil {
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

// projectPaused is the project's pause flag (Options.Paused): the open pause and true while the
// project is paused, and 0 and false for a runtime handed no flag.
func (r *Runtime) projectPaused() (int64, bool) {
	if r.paused == nil {
		return 0, false
	}
	return r.paused()
}

// sweepCache is the judgement of one stored cache Sandbox, u. While the project stands paused
// under pause, every cache is retirePausedCache's. While it runs, the cache is judged against
// cached, the cache set, with one of four outcomes. In the set, a cache that carries
// annotationCacheUnusedAt loses it. Outside the set, a cache with no mark is marked with now; one
// whose mark is not a time is logged and kept; and one whose mark is a time is retired once now
// minus that mark reaches the retention, and kept until then. A cache an earlier release marked
// under annotationCacheOldUnusedAt is judged by sweepOldMarkedCache instead, under the same lock.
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

// retirePausedCache is sweepCache's judgement of s, repo's cache, while the project stands paused
// under pause: it is deleted whatever marks it carries and however much of its retention is left
// (deleteFenced, in the foreground, so its volume and Secret go with it), logged with the
// repository and the pause. Two readers a launch that passed the pause's gate just before the pause
// can leave keep it to a later sweep, the first sweep that finds neither: an issue pod of repo that
// has not finished setting up and is not stuck before it starts (settingUpFrom), whose
// workspace-init waits for the cache and then fills the clone from it, so it would wait out its
// whole cache wait for a cache that is gone; and a pod of the cache still sending or queueing a
// tar, as reconcileCachePod keeps a pod it would replace, since deleting it would end the tar and
// fail that fill.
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

// settingUpFrom is the name of a pod of the store that still sets up from repo's cache, and whether
// there is one: a pod whose workspace-init names repo (fetchRepository), which only an issue pod's
// does, that has not finished setting up (settingUp), and that its node has not left unstarted past
// its start bound (neverStarted, against the bound a launch reads for its Sandbox, startBoundFor).
// A pod so stuck runs no workspace-init, and while the project is paused no launch replaces it, so
// it would otherwise keep the cache for the whole pause. Of several, it names the first by name.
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

// sweepOldMarkedCache is sweepCache's judgement of s, a cache an earlier release marked under
// annotationCacheOldUnusedAt with the value old, held telling whether the cache set holds its
// repository, repo. It is the pass that takes that annotation off, which INFRA-4401's A4 requires
// of the first sweep that judges the cache: each of its writes is markUnused's patch, which
// removes the annotation, or the cache's deletion. In the set, the cache loses both marks. Outside
// it, the cache's first mark is the earlier of its marks that parse as a time, old and its
// annotationCacheUnusedAt, and the cache is retired once now minus that mark reaches the
// retention; a cache kept has that mark written under annotationCacheUnusedAt (markUnused with that
// mark's time, never now), so it retires one retention after its first mark, and one none of whose
// marks parses is marked with now and logged as a warning naming each value, so it is kept one
// retention and not retired at once. Each outcome has one INFO line naming the cache, its
// repository, the old annotation's value and what the pass did: cleared it in the set, marked the
// cache at its first mark, retired it, or marked it with now. dispatch://INFRA-3532's pull request
// deletes it, with the one `if` of sweepCache that calls it.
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
	// first is the cache's first mark, the earlier of its marks that parse as a time; err is nil
	// once one does.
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

// markUnused sets s's annotationCacheUnusedAt to stamp, or removes it when stamp is nil, and
// removes annotationCacheOldUnusedAt either way, in one JSON merge patch carrying s's uid, so a
// Sandbox replaced in between is never written.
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
