package sandbox

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

// A warm pod is a pod of runtime.kubernetes.sandbox.virtual.warm_pool: an issue pod of a virtual
// workspace's shape for one repository, started with no issue, whose launcher waits on the
// daemon's connection with no role's token until a new issue of that repository adopts it. Its
// Sandbox, pod template, pod and pool Secret carry labelPool with the one value poolGuest, and its
// Sandbox carries the repository, as GitHub names it, under annotationPoolRepo. It carries no tree
// or issue label until adoption adds the issue's; the issue then keeps the Sandbox, and the pool
// makes another warm pod in its place. A warm pod's own parts are its pool Secret, which holds
// the token its launcher's pool hello carries (poolSecretName, mounted as poolTokenVolume), and
// its store-token volume, a small memory volume where its launcher writes the git cache's token
// and CA at adoption, which the vws sidecar and the launcher mount (storeTokenVolume,
// storeTokenSize).
const (
	labelPool          = "legion.dev/pool"
	poolGuest          = "guest"
	annotationPoolRepo = "legion.dev/pool-repository"
	poolTokenVolume    = "pool-token"
	storeTokenVolume   = "store-token"
	storeTokenSize     = "1Mi"
)

// adoptionRecordAnnotation is, on an adopted warm pod's provisioning Secret, what the daemon sends
// its launcher at each adoption besides the secrets (adoptionRecord), so the refresh resends the
// adoption with new secrets once a token changes (pushAdoptions), a restarted daemon's included.
const adoptionRecordAnnotation = "legion.dev/adoption"

// poolIssueIndex is the Sandbox store's index of adopted warm pods by their issue label
// (poolIssueKeys), which every reader of an issue's Sandbox name asks (adoptedGuest).
const poolIssueIndex = "pool-issue"

// warmPoolInterval is how often keepWarmPool runs besides the run each adoption asks for.
const warmPoolInterval = 15 * time.Second

// poolNamePrefix starts every warm pod's Sandbox name (poolSandboxName) and no issue's or cache's.
const poolNamePrefix = "pool-"

// poolSecretName is a warm pod's pool Secret, which its Sandbox owns.
func poolSecretName(sandbox string) string { return sandbox + "-pool" }

// poolSandboxName is the Sandbox and pod name of the warm pod of repo in project with index: a DNS
// label from the project and the repository, ending in the first eight hex digits of the sha256 of
// the repository's lowercased name, as CacheSandboxName's does, so two repositories whose slugs
// coincide still get two names, and then the index. It starts with `pool-`, which no issue's or
// cache's name does, and is never parsed back: the repository is the annotation's.
func poolSandboxName(project string, repo ghrepo.Repository, index int) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repo.String())))
	suffix := "-" + hex.EncodeToString(sum[:])[:hashLength] + "-" + strconv.Itoa(index)
	return dnsName(poolNamePrefix+project+"-"+repo.Owner()+"-"+repo.Name(), maxNameLength-len(suffix)) + suffix
}

// poolGuestSpec is whether spec is a warm pod's: its launcher runs --pool. An adopted warm pod's
// pod keeps that spec for its life, as every pod keeps the spec it was made with.
func poolGuestSpec(spec corev1.PodSpec) bool {
	for _, c := range spec.Containers {
		if slices.Contains(c.Command, "--"+launcher.PoolFlag) {
			return true
		}
	}
	return false
}

func podIssue(pod *corev1.Pod) (string, bool) {
	if issue, provisioned := provisionedIssue(pod.Spec); provisioned {
		return issue, true
	}
	if issue := pod.Labels[labelIssue]; issue != "" && poolGuestSpec(pod.Spec) {
		return issue, true
	}
	return "", false
}

// poolIssueKeys indexes a Sandbox of the store under its issue label where it is an adopted warm
// pod's, and under nothing otherwise.
func poolIssueKeys(obj any) ([]string, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return nil, nil
	}
	labels := u.GetLabels()
	if labels[labelPool] != poolGuest || labels[labelIssue] == "" {
		return nil, nil
	}
	return []string{labels[labelIssue]}, nil
}

// warmPool is the runtime's state of its warm pods: the pool launchers connected to it, by Sandbox
// name; the warm pods a launch is adopting, which no keep pass deletes and no other launch takes;
// the adoptions this runtime made that the Sandbox store may not show yet; and the signal that
// runs the keep pass at once.
type warmPool struct {
	mu       sync.Mutex
	sessions map[string]*poolSession
	reserved map[string]bool
	adopted  map[string]adoptedGuestRecord
	kick     chan struct{}
}

// adoptedGuestRecord is one adoption this runtime made: the warm pod's Sandbox, by name and uid.
type adoptedGuestRecord struct {
	name string
	uid  types.UID
}

func newWarmPool() *warmPool {
	return &warmPool{sessions: map[string]*poolSession{}, reserved: map[string]bool{}, adopted: map[string]adoptedGuestRecord{}, kick: make(chan struct{}, 1)}
}

// refill asks the keep pass to run at once.
func (p *warmPool) refill() {
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

// adoptedGuest is the warm pod's Sandbox the issue whose label is issueLabel adopted: the store's
// index of adopted warm pods, or else an adoption of this runtime's whose label the store does not
// show yet, as long as the store holds that Sandbox by its uid. A record the store shows, or whose
// Sandbox is gone, is dropped.
func (r *Runtime) adoptedGuest(issueLabel string) (string, error) {
	if r.pool == nil {
		return "", nil
	}
	if r.sandboxes != nil {
		objs, err := r.sandboxes.GetIndexer().ByIndex(poolIssueIndex, issueLabel)
		if err != nil {
			return "", err
		}
		if len(objs) > 1 {
			return "", fmt.Errorf("multiple warm pods are assigned to %s: %w", issueLabel, runtime.ErrSiblingInUse)
		}
		if len(objs) == 1 {
			r.pool.mu.Lock()
			delete(r.pool.adopted, issueLabel)
			r.pool.mu.Unlock()
			return objs[0].(*unstructured.Unstructured).GetName(), nil
		}
	}
	r.pool.mu.Lock()
	record, held := r.pool.adopted[issueLabel]
	r.pool.mu.Unlock()
	if !held {
		return "", nil
	}
	if r.sandboxes != nil {
		if s, err := r.storedSandbox(record.name); err == nil && s != nil && s.UID == record.uid {
			return record.name, nil
		}
	}
	r.pool.mu.Lock()
	if r.pool.adopted[issueLabel] == record {
		delete(r.pool.adopted, issueLabel)
	}
	r.pool.mu.Unlock()
	return "", nil
}

func (r *Runtime) sandboxOf(token claim.Token) string {
	if issue, ok := token.Issue(); ok {
		if guest, err := r.adoptedGuest(labelValue(issue)); err != nil || guest != "" {
			return guest
		}
	}
	return SandboxName(token)
}

// issueSandbox is the Sandbox of issue's pod: the warm pod it adopted, or else issueSandboxName's.
func (r *Runtime) issueSandbox(issue string) (string, error) {
	name, err := issueSandboxName(r.project, issue)
	if err != nil {
		return "", err
	}
	if guest, err := r.adoptedGuest(labelValue(issue)); err != nil || guest != "" {
		return guest, err
	}
	return name, nil
}

// warmPoolSize is how many warm pods of repo the virtual block keeps, 0 for a repository it names
// no pool of.
func (r *Runtime) warmPoolSize(repo ghrepo.Repository) int {
	v := r.sandboxConfig.Virtual
	if v == nil {
		return 0
	}
	for named, size := range v.WarmPool {
		if strings.EqualFold(named, repo.String()) {
			return size
		}
	}
	return 0
}

// guestLaunch is the launch a warm pod of repo named name is built from (launch.pool): an issue
// pod's kind in the microVM with the virtual block, for repo and no issue, with every issue role,
// the free places and no plan's slot.
func (r *Runtime) guestLaunch(repo ghrepo.Repository, name string) launch {
	v := r.sandboxConfig.Virtual
	l := launch{
		spec: runtime.SpawnSpec{Repository: repo}, name: name, kind: issuePod{},
		microVM: r.sandboxConfig.MicroVM, virtual: v, roles: slices.Clone(issuePod{}.roles(r.issueRoles)), agentRoles: map[claim.Agent]claim.Role{},
		gitCacheURL: gitCacheRepository(v.GitCache, repo), gh: r.tools.GH, pool: true,
	}
	r.addFreePlaces(&l, nil)
	return l
}

// guestManifest is the Sandbox of the warm pod of repo named name, Suspended until its pool Secret
// is written (makeGuest).
func (r *Runtime) guestManifest(repo ghrepo.Repository, name string) sandbox {
	l := r.guestLaunch(repo, name)
	return sandbox{
		TypeMeta: metav1.TypeMeta{APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: r.labels(l),
			Annotations: map[string]string{annotationPoolRepo: repo.String()}},
		Spec: sandboxSpec{PodTemplate: r.podTemplate(l), OperatingMode: modeSuspended},
	}
}

func (s *sandbox) waitingGuest(project string) bool {
	t := s.Spec.PodTemplate
	if s.UID == "" || s.ResourceVersion == "" || len(s.OwnerReferences) != 0 || len(s.Spec.VolumeClaimTemplates) != 0 ||
		!waitingLabels(s.Labels, project) || !waitingLabels(t.Metadata.Labels, project) ||
		!waitingLauncher(t.Spec, s.Name) {
		return false
	}
	for key := range s.Annotations {
		if strings.HasPrefix(key, addressesAnnotation("")) {
			return false
		}
	}
	return s.namedGuest(project)
}

func (s *sandbox) namedGuest(project string) bool {
	repo, err := ghrepo.Parse("warm_pool", s.Annotations[annotationPoolRepo])
	index, indexErr := strconv.Atoi(s.Name[strings.LastIndexByte(s.Name, '-')+1:])
	return err == nil && indexErr == nil && index >= 0 && poolSandboxName(project, repo, index) == s.Name
}

func waitingLauncher(spec corev1.PodSpec, name string) bool {
	if len(spec.Containers) != 1 || spec.Containers[0].Name != runtime.IssuePodContainer || !poolGuestSpec(spec) {
		return false
	}
	command := spec.Containers[0].Command
	i := slices.Index(command, "--sandbox")
	if i < 0 || i+1 >= len(command) || command[i+1] != name {
		return false
	}
	for _, volume := range spec.Volumes {
		if volume.Name == poolTokenVolume {
			return volume.Secret != nil && volume.Secret.SecretName == poolSecretName(name)
		}
	}
	return false
}

func waitingLabels(labels map[string]string, project string) bool {
	_, issue := labels[labelIssue]
	return !issue && labels[labelProject] == project && labels[labelPool] == poolGuest &&
		labels[labelTree] == "" && labels[labelRole] == "" && labels[labelCache] == "" && labels[labelProbe] == ""
}

func (r *Runtime) fenceWarmPool(ctx context.Context) ([]*sandbox, error) {
	list, err := r.sandboxClient().List(ctx, metav1.ListOptions{
		LabelSelector: labelProject + "=" + r.project + "," + labelPool + "=" + poolGuest,
	})
	if err != nil {
		return nil, fmt.Errorf("the Sandbox store may be stale: list warm guests: %w", err)
	}
	var assigned []*sandbox
	for i := range list.Items {
		s, err := decodeSandbox(&list.Items[i])
		if err != nil {
			return nil, err
		}
		if s.Labels[labelIssue] != "" {
			assigned = append(assigned, s)
			continue
		}
		if s.DeletionTimestamp != nil {
			continue
		}
		if err := r.fenceWaitingGuest(ctx, s); err != nil {
			return nil, fmt.Errorf("fence warm pod %s: %w", s.Name, err)
		}
	}
	return assigned, nil
}

func (r *Runtime) checkIssueOwner(ctx context.Context, s *sandbox, issue string) error {
	name, err := issueSandboxName(r.project, issue)
	if err != nil {
		return err
	}
	assigned, err := r.assignedGuest(ctx, issue)
	if err != nil {
		return err
	}
	if s.Name == name {
		if assigned != nil || s.Labels[labelPool] != "" || poolGuestSpec(s.Spec.PodTemplate.Spec) {
			return runtime.ErrSiblingInUse
		}
	} else if !assigned.ownsGuest(s, issue) || assigned.mode() != s.mode() || assigned.Labels[labelTree] != s.Labels[labelTree] || assigned.Annotations[guestRebuild] != s.Annotations[guestRebuild] || s.rebuildingGuest() && (assigned.mode() != modeSuspended || assigned.Generation != s.Generation || assigned.Annotations[guestConfirmed] != s.Annotations[guestConfirmed] || assigned.Annotations[guestRebuild] != s.Annotations[guestRebuild] || assigned.Annotations[launcherImageAnnotation] != s.Annotations[launcherImageAnnotation]) {
		return runtime.ErrSiblingInUse
	}
	if s.Name != name {
		other, err := r.readSandbox(ctx, name)
		if err != nil {
			return err
		}
		if other != nil {
			return runtime.ErrSiblingInUse
		}
	}
	return nil
}

func (r *Runtime) checkFirstStart(ctx context.Context, s *sandbox, issue string, session *launcherconn.Session, mode string) (*sandbox, error) {
	if err := r.checkRoleCredential(ctx, s, session); err != nil {
		return nil, err
	}
	pod, err := r.apiPod(ctx, s.Name)
	if err != nil {
		return nil, err
	}
	current, err := r.readSandbox(ctx, s.Name)
	if err != nil {
		return nil, err
	}
	if !current.ownsGuest(s, issue) || current.mode() != modeRunning || current.Labels[labelPool] != poolGuest || current.Labels[labelProject] != r.project || current.Labels[labelTree] != s.Labels[labelTree] ||
		current.ResourceVersion == "" || current.Annotations[launcherImageAnnotation] != mode || !ownedBy(pod, s.UID) || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning ||
		string(pod.UID) != session.PodUID || pod.Labels[labelIssue] != labelValue(issue) || poolGuestSpec(pod.Spec) != poolGuestSpec(s.Spec.PodTemplate.Spec) || poolGuestSpec(pod.Spec) && pod.Labels[labelPool] != poolGuest || !r.launchers.Current(session) {
		return nil, runtime.ErrSiblingInUse
	}
	if current.Annotations[guestRebuild] != s.Annotations[guestRebuild] || current.Spec.PodTemplate.Metadata.Labels[labelProject] != s.Spec.PodTemplate.Metadata.Labels[labelProject] || poolGuestSpec(current.Spec.PodTemplate.Spec) != poolGuestSpec(pod.Spec) {
		return nil, runtime.ErrSiblingInUse
	}
	if current.issuedGuest() {
		if _, err := r.issuedSecrets(ctx, current, session.PodUID); err != nil {
			return nil, guestFailure(err)
		}
	}
	if err := r.checkIssueOwner(ctx, current, issue); err != nil {
		return nil, guestFailure(err)
	}
	if !r.launchers.Current(session) {
		return nil, runtime.ErrSiblingInUse
	}
	if err := r.releaseHolds("start the assigned guest " + s.Name); err != nil {
		return nil, err
	}
	return current, nil
}

func (r *Runtime) checkWarmOwner(s *sandbox) error {
	issue := s.Labels[labelIssue]
	name, err := r.adoptedGuest(issue)
	if err != nil {
		return err
	}
	current, err := r.storedObject(s.Name)
	if err != nil {
		return err
	}

	if name != s.Name || current == nil || current.GetUID() != s.UID ||
		!claim.KeyOfProject(r.dispatchProject, issue) || s.Spec.PodTemplate.Metadata.Labels[labelIssue] != issue {
		return fmt.Errorf("cannot confirm warm assignment of %s to %s", s.Name, issue)
	}

	return nil
}

func reservationPod(marker, project, issue string) string {
	uid, ok := strings.CutPrefix(marker, provisioningGuest)
	if key, prior, named := strings.Cut(uid, "/"); named {
		ok = ok && claim.IsIssueKey(key) && claim.KeyOfProject(project, key) && (issue == "" || key == issue)
		uid = prior
	}
	if !ok || strings.ContainsAny(uid, "/|") || strings.IndexFunc(uid, unicode.IsSpace) >= 0 || strings.IndexFunc(uid, unicode.IsControl) >= 0 {
		return ""
	}
	return uid
}

const (
	guestRebuild    = "legion.dev/guest-rebuild"
	guestConfirmed  = "legion.dev/guest-confirmed"
	suspendingGuest = provisioningGuest + "suspended/"
)

func (s *sandbox) rebuildingGuest() bool {
	_, pending := s.Annotations[guestRebuild]
	return pending && !s.issuedGuest() || s.Annotations[guestConfirmed] != "" || strings.HasPrefix(s.Annotations[launcherImageAnnotation], suspendingGuest)
}

func (s *sandbox) suspensionReceipt(marker string, generation int64) string {
	return fmt.Sprintf("%s%s/%d/%s/%s/%s", suspendingGuest, s.UID, generation, s.Labels[labelIssue], s.Labels[labelTree], marker)
}

func (s *sandbox) guestTransition(next *sandbox) bool {
	return next.UID == s.UID && next.Name == s.Name && next.Namespace == s.Namespace && next.DeletionTimestamp == nil &&
		next.ResourceVersion != "" && next.ResourceVersion != s.ResourceVersion && next.mode() == modeSuspended &&
		next.Labels[labelIssue] == s.Labels[labelIssue] && next.Labels[labelTree] == s.Labels[labelTree]
}

type guestSecrets struct {
	owner  *sandbox
	proven map[string]*corev1.Secret
}

func (s *sandbox) provisionedPod(marker, project, issue string) string {
	if uid, bound := strings.CutPrefix(marker, boundGuest); bound && (s.issuedGuest() || s.rebuildingGuest()) && !strings.ContainsAny(uid, "/|") {
		return uid
	}
	return reservationPod(marker, project, issue)
}

func (r *Runtime) guestProvision(ctx context.Context, s *sandbox, marker string, held *guestSecrets) (string, error) {
	if s.issuedGuest() {
		held = &guestSecrets{owner: s, proven: map[string]*corev1.Secret{}}
	}
	issue, tree := s.Labels[labelIssue], s.Labels[labelTree]
	roles := templateRoles(s)
	names := []string{secretName(s.Name)}
	for _, role := range append(slices.Clone(roles), lackedRoles(roles, r.sandboxRoles(s))...) {
		names = append(names, roleSecretName(s.Name, role))
	}
	var ids []string
	recorded := false
	bound, seen, rotated := 0, 0, 0
	prior := s.provisionedPod(marker, r.dispatchProject, issue)
	for i, name := range names {
		v, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSecretGet, err).Class == fault.Gone {
			continue
		}
		if err != nil {
			return "", err
		}
		if i != seen || i > len(roles) || v.Name != name || v.UID == "" || v.Namespace != s.Namespace || v.DeletionTimestamp != nil || v.Type != corev1.SecretTypeOpaque ||
			len(v.OwnerReferences) != 1 || v.OwnerReferences[0].UID != s.UID || v.OwnerReferences[0].Name != s.Name || v.OwnerReferences[0].Kind != "Sandbox" || v.OwnerReferences[0].APIVersion != sandboxGVR.GroupVersion().String() ||
			v.Labels[labelProject] != r.project || v.Labels[labelIssue] != issue || v.Labels[labelTree] != tree || v.Annotations[annotationIssue] != issue || v.ResourceVersion == "" {
			return "", runtime.ErrSiblingInUse
		}
		if held != nil {
			held.proven[name] = v
		}
		seen++
		id := string(v.UID) + "/" + v.ResourceVersion
		if update, ok := v.Annotations[guestConfirmed]; ok {
			nonce, original, ok := strings.Cut(update, "/")
			if !ok || nonce == "" || nonce != s.Annotations[guestConfirmed] || rotated != i || v.Annotations[launcherPodUIDAnnotation] != "" || v.Annotations[adoptionRecordAnnotation] != "" || original != "" && !strings.HasPrefix(original, string(v.UID)+"/") {
				return "", runtime.ErrSiblingInUse
			}
			rotated++
			id = original
			recorded = true
		}
		if uid := v.Annotations[launcherPodUIDAnnotation]; uid != "" {
			if uid != prior || i != bound+max(1, rotated) {
				return "", runtime.ErrSiblingInUse
			}
			bound++
		}
		if i == 0 {
			if len(v.Data[provisionTokenKey]) == 0 || len(v.Data[gitCacheCASecretKey]) == 0 || len(v.Data[LauncherTokenFile]) != 0 {
				return "", runtime.ErrSiblingInUse
			}
			if raw, ok := v.Annotations[adoptionRecordAnnotation]; ok {
				var a adoptionRecord
				if json.Unmarshal([]byte(raw), &a) != nil || a.Issue != issue || !strings.EqualFold(a.Repo, s.Annotations[annotationPoolRepo]) || len(a.InitArgv) == 0 {
					return "", runtime.ErrSiblingInUse
				}
				repo, err := ghrepo.Parse("warm_pool", a.Repo)
				if err != nil {
					return "", runtime.ErrSiblingInUse
				}
				workspace, err := VirtualWorkspaceDir(repo, issue)
				if err != nil || a.Workspace != workspace {
					return "", runtime.ErrSiblingInUse
				}
				recorded = true
			}
		} else {
			token, err := hex.DecodeString(string(v.Data[LauncherTokenFile]))
			if !recorded || err != nil || len(token) != 32 || v.Annotations[adoptionRecordAnnotation] != "" {
				return "", runtime.ErrSiblingInUse
			}
			if record := v.Annotations[launchedRoleAnnotation]; record != "" {
				if _, _, ok := readLaunched(record); !ok {
					return "", runtime.ErrSiblingInUse
				}
			}
		}
		if id != "" {
			ids = append(ids, name+"="+id)
		}
	}
	if s.issuedGuest() && (bound != len(roles) || held.receipt(prior) != s.Annotations[guestRebuild]) {
		return "", runtime.ErrSiblingInUse
	}
	if bound > 0 && seen != len(roles)+1 {
		return "", runtime.ErrSiblingInUse
	}
	if len(ids) == 0 {
		return marker, nil
	}
	return fmt.Sprintf("%s|%x", marker, sha256.Sum256([]byte(strings.Join(ids, "\n")))), nil
}

func guestFailure(err error) error {
	if errors.Is(err, runtime.ErrProjectReleased) {
		return err
	}
	return errors.Join(runtime.ErrSiblingInUse, err)
}

func (r *Runtime) checkUnenrolledGuest(ctx context.Context, l launch, s *sandbox) error {
	issue := l.spec.Issue
	marker := s.Annotations[launcherImageAnnotation]
	if s.rebuildingGuest() {
		original := s.Annotations[guestRebuild]
		if s.mode() != modeSuspended || marker != s.suspensionReceipt(original, s.Generation) {
			return runtime.ErrSiblingInUse
		}
		marker, _, _ = strings.Cut(original, "|")
	}
	prior := s.provisionedPod(marker, r.dispatchProject, issue)
	if prior == "" || s.Annotations[secretsReleasedAnnotation] != "" || s.Labels[labelIssue] != issue || s.Spec.PodTemplate.Metadata.Labels[labelIssue] != issue ||
		s.Labels[labelTree] != labelValue(l.spec.Tree) || s.DeletionTimestamp != nil || s.Namespace != r.namespace ||
		serviceAccountOr(s.Spec.PodTemplate.Spec.ServiceAccountName) != serviceAccountOr(r.pod.ServiceAccount) {
		return runtime.ErrSiblingInUse
	}
	idle := *s
	idle.Labels = maps.Clone(s.Labels)
	delete(idle.Labels, labelIssue)
	delete(idle.Labels, labelTree)
	idle.Spec.PodTemplate.Metadata.Labels = maps.Clone(s.Spec.PodTemplate.Metadata.Labels)
	delete(idle.Spec.PodTemplate.Metadata.Labels, labelIssue)
	if !idle.waitingGuest(r.project) || len(templateRoles(s)) == 0 {
		return runtime.ErrSiblingInUse
	}
	if err := r.checkWarmOwner(s); err != nil {
		return err
	}
	proof, err := r.guestProvision(ctx, s, marker, nil)
	if err != nil {
		return err
	}
	if s.rebuildingGuest() && proof != s.Annotations[guestRebuild] {
		return runtime.ErrSiblingInUse
	}
	if err := r.confirmGuest(ctx, s, issue); err != nil {
		return err
	}
	cold, err := r.readSandbox(ctx, SandboxName(l.spec.Claim))
	if err != nil {
		return err
	}
	if cold != nil {
		return runtime.ErrSiblingInUse
	}
	r.mu.Lock()
	for t := range r.watch {
		if key, ok := t.Issue(); ok && key == issue {
			r.mu.Unlock()
			return runtime.ErrSiblingInUse
		}
	}
	for t := range r.sessions {
		if key, ok := t.Issue(); ok && key == issue {
			r.mu.Unlock()
			return runtime.ErrSiblingInUse
		}
	}
	r.mu.Unlock()
	for _, bound := range r.launchers.Sessions() {
		if bound.Issue == issue || bound.PodUID == prior {
			return runtime.ErrSiblingInUse
		}
	}
	return nil
}

func (r *Runtime) suspendRecreatedGuest(ctx context.Context, l launch, s *sandbox, pod *corev1.Pod) (*sandbox, error) {
	if s.issuedGuest() {
		if !r.unstartedGuest(l, s, pod) || s.Annotations[launcherImageAnnotation] != boundGuest+string(pod.UID) {
			return nil, runtime.ErrSiblingInUse
		}
		if err := r.checkUnenrolledGuest(ctx, l, s); err != nil {
			return nil, err
		}
		if err := r.checkGuestPod(ctx, s, string(pod.UID)); err != nil {
			return nil, err
		}
		return r.suspendProvenGuest(ctx, s, nil, pod.UID)
	}
	session := r.pool.session(s.Name, string(pod.UID))
	if session == nil {
		return nil, runtime.ErrSiblingInUse
	}
	if err := r.checkPoolCredential(ctx, s, session); err != nil {
		return nil, err
	}
	if err := r.checkUnenrolledGuest(ctx, l, s); err != nil {
		return nil, err
	}
	live, err := r.apiPod(ctx, s.Name)
	if err != nil {
		return nil, err
	}
	if live == nil || live.UID != pod.UID || live.Status.Phase != corev1.PodRunning || live.DeletionTimestamp != nil ||
		!slices.Equal(templateRoles(s), builtRoles(live.Spec)) {
		return nil, runtime.ErrSiblingInUse
	}
	labels := maps.Clone(live.Labels)
	if labels[labelIssue] != l.spec.Issue {
		return nil, runtime.ErrSiblingInUse
	}
	delete(labels, labelIssue)
	if !r.waitingPod(s, live, labels) || r.pool.session(s.Name, string(live.UID)) != session {
		return nil, runtime.ErrSiblingInUse
	}
	return r.suspendProvenGuest(ctx, s, session, live.UID)
}
func (r *Runtime) suspendProvenGuest(ctx context.Context, s *sandbox, session *poolSession, uid types.UID) (*sandbox, error) {
	marker := s.Annotations[launcherImageAnnotation]
	proof, err := r.guestProvision(ctx, s, marker, nil)
	if err != nil {
		return nil, err
	}
	if session != nil && r.pool.session(s.Name, string(uid)) != session {
		return nil, runtime.ErrSiblingInUse
	}
	if err := r.releaseHolds("recover assigned guest " + s.Name); err != nil {
		return nil, err
	}
	next, err := r.patch(ctx, s, jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: s.ResourceVersion},
		jsonPatchOp{Op: "test", Path: guestProgressPath(), Value: marker}, suspendedMode,
		jsonPatchOp{Op: "replace", Path: guestProgressPath(), Value: s.suspensionReceipt(proof, s.Generation+1)},
		jsonPatchOp{Op: "add", Path: "/metadata/annotations/" + labelPatchEscape.Replace(guestRebuild), Value: proof})
	if err != nil {
		return nil, err
	}
	if !s.guestTransition(next) || next.Generation != s.Generation+1 || next.Annotations[guestRebuild] != proof ||
		next.Annotations[launcherImageAnnotation] != s.suspensionReceipt(proof, next.Generation) {
		return nil, runtime.ErrSiblingInUse
	}
	return next, nil
}

func (r *Runtime) finishGuestSuspension(ctx context.Context, l *launch, s *sandbox) (*sandbox, error) {
	current, err := r.launchRead(ctx, s)
	if err != nil {
		return nil, err
	}
	marker := s.Annotations[guestRebuild]
	observed := current.condition(conditionSuspended)
	if marker == "" || current.Annotations[guestRebuild] != marker || current.Annotations[launcherImageAnnotation] != s.Annotations[launcherImageAnnotation] ||
		current.mode() != modeSuspended || current.Generation != s.Generation || observed == nil || observed.Status != metav1.ConditionTrue {
		return nil, runtime.ErrSiblingInUse
	}
	if err := r.checkUnenrolledGuest(ctx, *l, current); err != nil {
		return nil, err
	}
	if pod, err := r.apiPod(ctx, s.Name); err != nil {
		return nil, err
	} else if pod != nil {
		return nil, runtime.ErrSiblingInUse
	}
	if err := r.releaseHolds("rebuild assigned guest " + s.Name); err != nil {
		return nil, err
	}
	confirmed := current.Annotations[guestConfirmed]
	if confirmed == "" {
		confirmed = rand.Text()
		next, err := r.patch(ctx, current, jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: current.ResourceVersion},
			jsonPatchOp{Op: "test", Path: "/metadata/annotations/" + labelPatchEscape.Replace(guestRebuild), Value: marker},
			jsonPatchOp{Op: "add", Path: "/metadata/annotations/" + labelPatchEscape.Replace(guestConfirmed), Value: confirmed})
		if err != nil {
			return nil, err
		}
		if !current.guestTransition(next) || next.Generation != current.Generation || next.Annotations[guestRebuild] != marker || next.Annotations[guestConfirmed] != confirmed || next.Annotations[launcherImageAnnotation] != current.Annotations[launcherImageAnnotation] {
			return nil, runtime.ErrSiblingInUse
		}
		current = next
	}
	if !slices.Equal(l.roles, templateRoles(current)) {
		return nil, runtime.ErrSiblingInUse
	}
	l.guestSecrets = &guestSecrets{owner: current, proven: map[string]*corev1.Secret{}}
	original, _, _ := strings.Cut(marker, "|")
	proof, err := r.guestProvision(ctx, current, original, l.guestSecrets)
	if err != nil {
		return nil, err
	}
	if proof != marker {
		return nil, runtime.ErrSiblingInUse
	}
	if err := r.releaseHolds("provision assigned guest " + s.Name); err != nil {
		return nil, err
	}
	return current, nil
}

func (r *Runtime) waitingPod(s *sandbox, pod *corev1.Pod, labels map[string]string) bool {
	owner := metav1.GetControllerOf(pod)
	_, drift := accountDrift(pod, r.pod.ServiceAccount)
	return !drift && pod.UID != "" && pod.Name == s.Name && pod.Namespace == s.Namespace && owner != nil && owner.UID == s.UID && owner.Name == s.Name && owner.Kind == "Sandbox" && waitingLabels(labels, r.project) && waitingLauncher(pod.Spec, s.Name)
}

func (r *Runtime) fenceWaitingGuest(ctx context.Context, s *sandbox) error {
	if s.Namespace != r.namespace || !s.waitingGuest(r.project) ||
		serviceAccountOr(s.Spec.PodTemplate.Spec.ServiceAccountName) != serviceAccountOr(r.pod.ServiceAccount) {
		return fmt.Errorf("cannot confirm the waiting guest's identity")
	}
	pod, err := r.kube.CoreV1().Pods(r.namespace).Get(ctx, s.Name, metav1.GetOptions{})
	if err != nil {
		if fault.Kubernetes(fault.KubePodGet, err).Class != fault.Gone {
			return err
		}
		pod = nil
	}
	if pod != nil && !r.waitingPod(s, pod, pod.Labels) {
		return fmt.Errorf("cannot confirm the waiting guest's pod")
	}
	const fence = "legion.dev/pool-fence"
	change := jsonPatchOp{Op: "add", Path: "/metadata/annotations/" + labelPatchEscape.Replace(fence), Value: "1"}
	if _, set := s.Annotations[fence]; set {
		change = jsonPatchOp{Op: "remove", Path: change.Path}
	}
	if marker, reserved := s.Annotations[launcherImageAnnotation]; reserved {
		if reservationPod(marker, r.dispatchProject, "") == "" {
			return fmt.Errorf("cannot confirm the pending reservation")
		}
		change = jsonPatchOp{Op: "remove", Path: guestProgressPath()}
	}
	updated, err := r.patch(ctx, s, jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: s.ResourceVersion}, change)
	if err != nil {
		return err
	}
	if updated.UID != s.UID || updated.ResourceVersion == "" || updated.ResourceVersion == s.ResourceVersion {
		return fmt.Errorf("the guest's version did not advance")
	}
	return nil
}

// keepWarmPoolEvery runs keepWarmPool every interval, and at once whenever an adoption asks for it
// (warmPool.refill), until ctx ends.
func (r *Runtime) keepWarmPoolEvery(ctx context.Context, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		r.keepWarmPool(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-r.pool.kick:
		}
	}
}

// storedGuests are the warm pods no issue has adopted that the Sandbox store holds and that are
// not being deleted.
func (r *Runtime) storedGuests() []*sandbox {
	var guests []*sandbox
	for _, obj := range r.sandboxes.GetStore().List() {
		u := obj.(*unstructured.Unstructured)
		labels := u.GetLabels()
		if labels[labelPool] != poolGuest || labels[labelIssue] != "" || u.GetDeletionTimestamp() != nil {
			continue
		}
		s, err := decodeSandbox(u)
		if err != nil {
			continue
		}
		guests = append(guests, s)
	}
	slices.SortFunc(guests, func(a, b *sandbox) int { return strings.Compare(a.Name, b.Name) })
	return guests
}

// keepWarmPool brings the warm pods no issue has adopted to the virtual block's warm_pool: it
// deletes each whose repository the block keeps no pool of, that a make which did not finish left
// Suspended (makeGuest), whose template is not the one a warm pod of its repository is built from
// now (an image or a setting changed since), whose pod has ended, or that is one more than its
// repository's count, and then makes one with a free name for each its repository lacks. A warm
// pod a launch is adopting is neither counted nor deleted. Each failure is logged, and the next
// pass tries again: a warm pod holds no issue's data, so nothing is lost by deleting one, and an
// issue that finds none ready gets a pod of its own. Passes never overlap (keepWarmPoolEvery), so
// no pass sees another's make half done.
func (r *Runtime) keepWarmPool(ctx context.Context) {
	if !r.synced() {
		return
	}
	type pool struct {
		repo ghrepo.Repository
		size int
		held []*sandbox
	}
	pools := map[string]*pool{}
	if v := r.sandboxConfig.Virtual; v != nil {
		for named, size := range v.WarmPool {
			repo, err := ghrepo.Parse("warm_pool", named)
			if err != nil {
				continue
			}
			pools[strings.ToLower(named)] = &pool{repo: repo, size: size}
		}
	}
	// A warm pod a launch is adopting, or one this runtime adopted whose label the store does not
	// show yet, is no longer the pool's: it is neither counted, so its replacement is made at once,
	// nor deleted.
	r.pool.mu.Lock()
	reserved := maps.Clone(r.pool.reserved)
	for _, record := range r.pool.adopted {
		reserved[record.name] = true
	}
	r.pool.mu.Unlock()
	for _, s := range r.storedGuests() {
		if reserved[s.Name] {
			continue
		}
		p := pools[strings.ToLower(s.Annotations[annotationPoolRepo])]
		var stale string
		switch {
		case p == nil:
			stale = "its repository has no warm pool"
		case s.mode() != modeRunning:
			stale = "a make that did not finish left it Suspended"
		case !sameBuiltTemplate(r.guestManifest(p.repo, s.Name).Spec.PodTemplate, s.Spec.PodTemplate):
			stale = "its template is not the one a warm pod is built from now"
		case r.guestEnded(s):
			stale = "its pod has ended"
		case len(p.held) >= p.size:
			stale = "its repository's warm pool is full"
		}
		if stale != "" {
			r.deleteGuest(ctx, s, stale)
			continue
		}
		p.held = append(p.held, s)
	}
	// The names this pass makes, which the store may not show yet when the next make picks one.
	taken := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(pools)) {
		p := pools[key]
		for missing := p.size - len(p.held); missing > 0; missing-- {
			if err := r.makeGuest(ctx, p.repo, taken); err != nil {
				r.log.Warn("sandbox runtime: a warm pod could not be made; the next pass tries again", "repo", p.repo.String(), "err", err)
				break
			}
		}
	}
}

// maxPoolIndex bounds the index sequence makeGuest tries names from: a pool of any size the loader
// takes finds a free name long before it, and a store that refuses every name fails the make.
const maxPoolIndex = 1000

// guestEnded is whether the warm pod s's pod has ended: Failed or Succeeded, which a pod whose
// restart policy is Always reaches only once Kubernetes gave it up.
func (r *Runtime) guestEnded(s *sandbox) bool {
	pod := r.storedPod(s.Name)
	return ownedBy(pod, s.UID) && terminal(pod)
}

// deleteGuest deletes the warm pod s no issue has adopted, fenced to the object read, so a warm pod
// an adoption labelled since is kept, and forgets its pool launcher's credential.
func (r *Runtime) deleteGuest(ctx context.Context, s *sandbox, why string) {
	uid, version := s.UID, s.ResourceVersion
	deleting, cancel := call(ctx)
	defer cancel()
	err := r.sandboxClient().Delete(deleting, s.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &version}})
	if err != nil && fault.Kubernetes(fault.KubeSandboxDelete, err).Class != fault.Gone {
		r.log.Warn("sandbox runtime: a warm pod could not be deleted; the next pass tries again", "sandbox", s.Name, "why", why, "err", err)
		return
	}
	r.launcherAuth.forget(poolSecretName(s.Name))
	r.log.Info("sandbox runtime: deleted a warm pod", "sandbox", s.Name, "why", why)
}

// makeGuest makes one warm pod of repo under the first name of its index sequence that the stores
// hold no Sandbox and no pod of and taken does not name, and adds that name to taken: its Sandbox,
// Suspended, then its pool Secret with a fresh token, then the Running mode that starts its pod. A
// name whose pod is still there, as the pod of a deleted warm pod is while it terminates, is
// passed over: Agent Sandbox makes no pod for a Sandbox whose pod name another pod still holds, so
// a warm pod made under it would not start until that pod had gone. A Sandbox a later step's
// failure left Suspended is deleted by the next pass, which makes another.
func (r *Runtime) makeGuest(ctx context.Context, repo ghrepo.Repository, taken map[string]bool) error {
	name := ""
	for index := 0; index < maxPoolIndex && name == ""; index++ {
		candidate := poolSandboxName(r.project, repo, index)
		if stored, err := r.storedObject(candidate); err == nil && stored == nil && r.storedPod(candidate) == nil && !taken[candidate] {
			name = candidate
		}
	}
	if name == "" {
		return fmt.Errorf("no free warm pod name among the first %d of %s", maxPoolIndex, repo)
	}
	taken[name] = true
	object, err := encodeSandbox(r.guestManifest(repo, name))
	if err != nil {
		return err
	}
	creating, cancel := call(ctx)
	defer cancel()
	created, err := r.sandboxClient().Create(creating, object, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create warm pod %s: %w", name, err)
	}
	s, err := decodeSandbox(created)
	if err != nil {
		return err
	}
	token, err := launcherToken()
	if err != nil {
		return err
	}
	if err := r.upsertSecret(creating, corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: poolSecretName(name), Namespace: r.namespace, Labels: map[string]string{labelProject: r.project, labelPool: poolGuest},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox", Name: name, UID: s.UID}},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{LauncherTokenFile: []byte(token)},
	}); err != nil {
		return fmt.Errorf("write warm pod %s's pool Secret: %w", name, err)
	}
	// No annotation is named: a merge patch's null annotations would remove the repository's.
	if _, err := r.mergePatch(creating, s, modeRunning, map[string]*string{}, false); err != nil {
		return fmt.Errorf("start warm pod %s: %w", name, err)
	}
	r.log.Info("sandbox runtime: made a warm pod", "sandbox", name, "repo", repo.String())
	return nil
}

func (r *Runtime) cancelPendingGuest(ctx context.Context, issue string, ready []*sandbox) error {
	checking, cancel := call(ctx)
	defer cancel()
	list, err := r.sandboxClient().List(checking, metav1.ListOptions{
		LabelSelector: labelProject + "=" + r.project + "," + labelPool + "=" + poolGuest + ",!" + labelIssue,
	})
	if err != nil {
		return fmt.Errorf("check pending warm assignments for %s: %w", issue, err)
	}
	for i := range list.Items {
		item := &list.Items[i]
		mode := item.GetAnnotations()[launcherImageAnnotation]
		if !strings.HasPrefix(mode, provisioningGuest+issue+"/") {
			continue
		}
		s, err := decodeSandbox(item)
		if err != nil {
			return err
		}
		cleared, err := r.patch(checking, s,
			jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: s.ResourceVersion},
			jsonPatchOp{Op: "remove", Path: guestProgressPath()})
		if err != nil {
			return fmt.Errorf("cancel pending warm assignment of %s: %w", s.Name, err)
		}
		for i, guest := range ready {
			if guest.UID == s.UID && guest.ResourceVersion == s.ResourceVersion {
				ready[i] = cleared
			}
		}
	}
	return nil
}

func (r *Runtime) assignedGuest(ctx context.Context, issue string) (*sandbox, error) {
	reading, cancel := call(ctx)
	defer cancel()
	list, err := r.sandboxClient().List(reading, metav1.ListOptions{
		LabelSelector: labelProject + "=" + r.project + "," + labelPool + "=" + poolGuest + "," + labelIssue + "=" + labelValue(issue),
	})
	if err != nil {
		return nil, fmt.Errorf("check the warm pod assigned to %s: %w", issue, err)
	}
	switch len(list.Items) {
	case 0:
		return nil, nil
	case 1:
		return decodeSandbox(&list.Items[0])
	default:
		return nil, fmt.Errorf("multiple warm pods are assigned to %s: %w", issue, runtime.ErrSiblingInUse)
	}
}

func (current *sandbox) ownsGuest(s *sandbox, issue string) bool {
	if current == nil || current.Name != s.Name || current.UID == "" || current.UID != s.UID || current.DeletionTimestamp != nil {
		return false
	}
	t := current.Spec.PodTemplate
	return current.Labels[labelIssue] == labelValue(issue) && t.Metadata.Labels[labelIssue] == labelValue(issue) &&
		(!poolGuestSpec(t.Spec) || t.Metadata.Labels[labelPool] == poolGuest)
}

func (r *Runtime) confirmGuest(ctx context.Context, s *sandbox, issue string) error {
	if s.Labels[labelPool] != poolGuest {
		if poolGuestSpec(s.Spec.PodTemplate.Spec) || strings.HasPrefix(s.Name, poolNamePrefix) {
			return runtime.ErrSiblingInUse
		}
		return nil
	}
	assigned, err := r.assignedGuest(ctx, issue)
	if err != nil {
		return err
	}
	if !assigned.ownsGuest(s, issue) {
		return fmt.Errorf("cannot confirm the warm pod assigned to %s: %w", issue, runtime.ErrSiblingInUse)
	}
	return nil
}

// readyGuests are the warm pods of repo an issue may adopt now, in name order: no issue has
// adopted one, no launch is adopting one, its Sandbox is Running, its pod is the Sandbox's own,
// running and not being deleted, and its pool launcher is connected to this daemon from that pod.
func (r *Runtime) readyGuests(repo ghrepo.Repository) []*sandbox {
	var ready []*sandbox
	for _, s := range r.storedGuests() {
		if !strings.EqualFold(s.Annotations[annotationPoolRepo], repo.String()) || s.mode() != modeRunning {
			continue
		}
		pod := r.storedPod(s.Name)
		if !ownedBy(pod, s.UID) || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
			continue
		}
		if pod.Labels[r.sandboxConfig.Virtual.MetadataDenialLabel] != metadataDenied {
			continue
		}
		if r.pool.session(s.Name, string(pod.UID)) == nil {
			continue
		}
		ready = append(ready, s)
	}
	return ready
}

func (r *Runtime) adoptGuest(ctx context.Context, l *launch) (func(), error) {
	v := r.sandboxConfig.Virtual
	if _, issue := l.kind.(issuePod); !issue || l.name != SandboxName(l.spec.Claim) ||
		len(l.spec.Issue) > maxNameLength || v == nil || len(v.WarmPool) == 0 {
		return nil, nil
	}
	if s, err := r.storedSandbox(l.name); err != nil || s != nil {
		return nil, err
	}
	reading, cancel := call(ctx)
	_, err := r.sandboxClient().Get(reading, l.name, metav1.GetOptions{})
	cancel()
	switch failure := fault.Kubernetes(fault.KubeSandboxGet, err); {
	case err == nil:
		return nil, nil
	case failure.Class != fault.Gone:
		return nil, err
	}
	if err := r.refuseLeftTree(ctx, *l); err != nil {
		return nil, err
	}
	ready := r.readyGuests(l.spec.Repository)
	if err := r.cancelPendingGuest(ctx, l.spec.Issue, ready); err != nil {
		return nil, err
	}
	prior, err := r.assignedGuest(ctx, l.spec.Issue)
	if err != nil {
		return nil, err
	}
	if prior != nil {
		release, err := r.lockPod(ctx, prior.Name)
		if err != nil {
			return nil, err
		}
		r.rememberGuest(l, prior)
		return release, nil
	}
	if r.warmPoolSize(l.spec.Repository) == 0 || l.runsCodex() || l.virtual == nil || l.microVM == nil ||
		l.spec.KeepIssueVolume || !slices.Equal(l.roles, r.guestLaunch(l.spec.Repository, l.name).roles) {
		return nil, nil
	}
	for _, guest := range ready {
		r.pool.mu.Lock()
		taken := r.pool.reserved[guest.Name]
		r.pool.reserved[guest.Name] = true
		r.pool.mu.Unlock()
		if taken {
			continue
		}
		release, err := r.lockPod(ctx, guest.Name)
		if err != nil {
			r.pool.unreserve(guest.Name)
			return nil, err
		}
		labelled, err := r.labelGuest(ctx, guest, l.spec.Issue)
		if err != nil {
			current, readErr := r.readSandbox(ctx, guest.Name)
			assigned := current != nil && current.Labels[labelIssue] == labelValue(l.spec.Issue)
			if readErr != nil || !assigned || current.UID != guest.UID {
				release()
				r.pool.unreserve(guest.Name)
				pending := labelled != nil && current != nil && current.UID == labelled.UID && current.ResourceVersion == labelled.ResourceVersion
				if readErr == nil && !assigned && !pending && fault.Kubernetes(fault.KubeSandboxPatch, err).RecognizedTransient() {
					continue
				}
				return nil, errors.Join(err, readErr)
			}
			labelled = current
		}
		r.rememberGuest(l, labelled)
		r.log.Info("sandbox runtime: an issue adopted a warm pod", "issue", l.spec.Issue, "sandbox", labelled.Name, "claim", l.spec.Claim)
		r.pool.unreserve(guest.Name)
		return release, nil
	}
	return nil, nil
}

func (r *Runtime) rememberGuest(l *launch, guest *sandbox) {
	r.pool.mu.Lock()
	r.pool.adopted[labelValue(l.spec.Issue)] = adoptedGuestRecord{name: guest.Name, uid: guest.UID}
	r.pool.mu.Unlock()
	l.name = guest.Name
	r.pool.refill()
}

func (p *warmPool) unreserve(name string) {
	p.mu.Lock()
	delete(p.reserved, name)
	p.mu.Unlock()
}

func (r *Runtime) settleRefusedAdoption(ctx context.Context, l launch, refused error) {
	ctx = context.WithoutCancel(ctx)
	u, err := r.strandedGuest(ctx, l.name, labelValue(l.spec.Issue), "")
	if err != nil {
		r.log.Warn("sandbox runtime: could not read a warm pod whose adopting launch was refused; the issue's next launch takes it",
			"sandbox", l.name, "issue", l.spec.Issue, "refused", refused, "err", err)
	}
	if u == nil {
		return
	}
	guest, err := decodeSandbox(u)
	if err != nil {
		r.log.Warn("sandbox runtime: could not decode a warm pod whose adopting launch was refused", "sandbox", l.name, "issue", l.spec.Issue, "err", err)
		return
	}
	home, err := r.store.IssueSandboxHome(ctx, r.project, l.spec.Issue)
	why := "its issue is in no tree"
	if err == nil && home != "" {
		patching, cancel := call(ctx)
		_, err = r.patch(patching, guest, treeLabelOps(guest, home)...)
		cancel()
		if err == nil {
			r.log.Info("sandbox runtime: labelled a warm pod whose adopting launch was refused for the tree its issue is in",
				"sandbox", guest.Name, "uid", guest.UID, "issue", l.spec.Issue, "tree", home, "refused", refused)
			return
		}
		why = fmt.Sprintf("its label for tree %s was refused: %v", home, err)
		if u, err = r.strandedGuest(ctx, l.name, labelValue(l.spec.Issue), guest.UID); err != nil || u == nil {
			if err != nil {
				r.log.Warn("sandbox runtime: could not read again a warm pod whose label for its issue's tree was refused",
					"sandbox", guest.Name, "uid", guest.UID, "issue", l.spec.Issue, "err", err)
			}
			return
		}
	} else if err != nil {
		why = fmt.Sprintf("its issue's tree could not be read: %v", err)
	}
	if err := r.deleteSandbox(ctx, u); err != nil {
		r.log.Warn("sandbox runtime: could not delete a warm pod whose adopting launch was refused",
			"sandbox", guest.Name, "uid", guest.UID, "issue", l.spec.Issue, "why", why, "err", err)
		return
	}
	r.forgetAdoption(labelValue(l.spec.Issue), guest.UID)
	r.log.Info("sandbox runtime: deleted a warm pod whose adopting launch was refused",
		"sandbox", guest.Name, "uid", guest.UID, "issue", l.spec.Issue, "why", why, "refused", refused)
}

// strandedGuest reads again the warm pod named name that the issue whose label is issueLabel adopted, and answers
// it while it is still that warm pod with no tree's label (and of uid, where uid is set), and nil otherwise.
func (r *Runtime) strandedGuest(ctx context.Context, name, issueLabel string, uid types.UID) (*unstructured.Unstructured, error) {
	reading, cancel := call(ctx)
	defer cancel()
	u, err := r.sandboxClient().Get(reading, name, metav1.GetOptions{})
	if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	labels := u.GetLabels()
	if uid != "" && u.GetUID() != uid || u.GetDeletionTimestamp() != nil ||
		labels[labelPool] != poolGuest || labels[labelIssue] != issueLabel || labels[labelTree] != "" {
		return nil, nil
	}
	return u, nil
}

// forgetAdoption drops the pool's record that the issue whose label is issueLabel adopted the warm pod of uid.
func (r *Runtime) forgetAdoption(issueLabel string, uid types.UID) {
	if r.pool == nil {
		return
	}
	r.pool.mu.Lock()
	if r.pool.adopted[issueLabel].uid == uid {
		delete(r.pool.adopted, issueLabel)
	}
	r.pool.mu.Unlock()
}

// settleStrandedGuest deletes warm pod u, which an issue adopted and whose launch neither labelled it with a tree
// (ensureSandbox) nor settled it (settleRefusedAdoption): that launch's read or delete of it failed, or the daemon
// ended first. A launch that holds the warm pod's turn settles it itself, so it is left to that launch. It holds no
// data of the issue: no role ran in it before a launch labels it with a tree. It is deleted, not labelled for the
// tree the issue is in: a warm pod whose adoption patch landed while its answer was lost carries the issue's label
// beside the Sandbox the launch went on to, and a label would keep an empty Sandbox there for a later launch.
func (r *Runtime) settleStrandedGuest(ctx context.Context, u *unstructured.Unstructured) error {
	name, issue := u.GetName(), u.GetLabels()[labelIssue]
	if !claim.IsIssueKey(issue) {
		return fmt.Errorf("reconcile orphans: warm pod %s names no issue (label %s=%q); kept", name, labelIssue, issue)
	}
	release, taken := r.tryLockPod(name)
	if !taken {
		return nil
	}
	defer release()
	current, err := r.strandedGuest(ctx, name, issue, u.GetUID())
	if err != nil || current == nil {
		if err != nil {
			return fmt.Errorf("reconcile orphans: read the warm pod %s that issue %s adopted: %w", name, issue, err)
		}
		return nil
	}
	if err := r.deleteSandbox(ctx, current); err != nil {
		return fmt.Errorf("reconcile orphans: delete the warm pod %s that issue %s adopted and no launch labelled: %w", name, issue, err)
	}
	r.forgetAdoption(issue, current.GetUID())
	r.log.Info("sandbox runtime: deleted a warm pod its issue adopted, which no launch labelled", "sandbox", name, "uid", current.GetUID(),
		"issue", issue)
	return nil
}

const (
	provisioningGuest = "provisioning/"
	boundGuest        = "bound/"
)

func firstAdoption(s *sandbox) bool {
	mode := s.Annotations[launcherImageAnnotation]
	return strings.HasPrefix(mode, provisioningGuest) || strings.HasPrefix(mode, boundGuest)
}

func guestProgressPath() string {
	return "/metadata/annotations/" + labelPatchEscape.Replace(launcherImageAnnotation)
}

// adoptionLabelOps are the operations of the one JSON patch of a warm pod's Sandbox at its
// adoption, after its uid's test (Runtime.patch): a test that it is still the object the adoption
// read, then the issue's label on the Sandbox and on its pod template, from which Agent Sandbox's
// controller labels any pod it makes again. No other field changes, so the patch is one the
// namespace's admission policy of the issue label admits from this daemon alone.
func adoptionLabelOps(resourceVersion, issue string) []jsonPatchOp {
	return []jsonPatchOp{
		{Op: "test", Path: "/metadata/resourceVersion", Value: resourceVersion},
		{Op: "add", Path: labelPatchPath(labelIssue), Value: labelValue(issue)},
		{Op: "add", Path: "/spec/podTemplate/metadata/labels/" + labelPatchEscape.Replace(labelIssue), Value: labelValue(issue)},
	}
}

// adoptionPodOps are the operations of the one JSON patch of a warm pod's running pod at its
// adoption: a test of the pod's uid, so a pod made again in between is never written, then the
// issue's label. No other field changes.
func adoptionPodOps(uid types.UID, issue string) []jsonPatchOp {
	return []jsonPatchOp{
		{Op: "test", Path: "/metadata/uid", Value: string(uid)},
		{Op: "add", Path: labelPatchPath(labelIssue), Value: labelValue(issue)},
	}
}

func (r *Runtime) labelGuest(ctx context.Context, guest *sandbox, issue string) (*sandbox, error) {
	pod := r.storedPod(guest.Name)
	if !ownedBy(pod, guest.UID) {
		return nil, fmt.Errorf("warm pod %s has no pod of its own", guest.Name)
	}
	patching, cancel := call(ctx)
	defer cancel()
	if err := r.releaseHolds("reserve the warm pod"); err != nil {
		return nil, err
	}
	reserved, err := r.patch(patching, guest,
		jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: guest.ResourceVersion},
		jsonPatchOp{Op: "add", Path: guestProgressPath(), Value: provisioningGuest + issue + "/" + string(pod.UID)})
	if err != nil {
		return nil, fmt.Errorf("reserve warm pod %s: %w", guest.Name, err)
	}
	if err := r.releaseHolds("assign the warm pod"); err != nil {
		return reserved, err
	}
	labelled, err := r.patch(patching, reserved, adoptionLabelOps(reserved.ResourceVersion, issue)...)
	if err != nil {
		return reserved, fmt.Errorf("label warm pod %s for %s: %w", guest.Name, issue, err)
	}
	return labelled, nil
}

// labelGuestPod writes issue's label on the warm pod's running pod (adoptionPodOps).
func (r *Runtime) labelGuestPod(ctx context.Context, pod *corev1.Pod, issue string) error {
	body, err := json.Marshal(adoptionPodOps(pod.UID, issue))
	if err != nil {
		return err
	}
	if _, err := r.kube.CoreV1().Pods(r.namespace).Patch(ctx, pod.Name, types.JSONPatchType, body, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("label warm pod %s's pod %s for %s: %w", pod.Name, pod.UID, issue, err)
	}
	return nil
}

func provisioningFor(mode, uid, issue string) bool {
	return mode == provisioningGuest+uid || mode == provisioningGuest+issue+"/"+uid
}

func (r *Runtime) unstartedGuest(l launch, s *sandbox, pod *corev1.Pod) bool {
	uid, issue := string(pod.UID), labelValue(l.spec.Issue)
	mode := s.Annotations[launcherImageAnnotation]
	provision := provisioningFor(mode, uid, issue)
	if uid == "" || !ownedBy(pod, s.UID) || pod.DeletionTimestamp != nil || s.Labels[labelPool] != poolGuest ||
		s.Labels[labelIssue] != issue || s.Spec.PodTemplate.Metadata.Labels[labelIssue] != issue ||
		(!provision && mode != boundGuest+uid) ||
		(pod.Labels[labelIssue] != issue && !(provision && pod.Labels[labelIssue] == "")) {
		return false
	}
	for key := range s.Annotations {
		if strings.HasPrefix(key, addressesAnnotation("")) {
			return false
		}
	}
	roles := builtRoles(pod.Spec)
	if len(roles) == 0 || !slices.Equal(roles, templateRoles(s)) {
		return false
	}
	for _, role := range roles {
		token, err := l.kind.claimToken(l.spec.Project, l.spec.Issue, claim.Agent(role))
		if err != nil {
			return false
		}
		if state, connected := r.launchers.State(token, uid); connected && (state.Child != nil || state.LastStart != nil || state.LastExit != nil) {
			return false
		}
	}
	return true
}

func (r *Runtime) completeAdoption(ctx context.Context, l *launch, s *sandbox, pod *corev1.Pod) error {
	if err := r.releaseHolds("complete the warm assignment"); err != nil {
		return err
	}
	uid, mode := string(pod.UID), s.Annotations[launcherImageAnnotation]
	provision, bound := provisioningFor(mode, uid, l.spec.Issue), mode == boundGuest+uid
	if s.Labels[labelIssue] != labelValue(l.spec.Issue) || (firstAdoption(s) && !provision && !bound) || r.pool.session(s.Name, uid) == nil {
		return fmt.Errorf("cannot confirm the assigned warm pod's launcher: %w", runtime.ErrSiblingInUse)
	}
	if pod.Labels[labelIssue] != labelValue(l.spec.Issue) {
		if !provision {
			return fmt.Errorf("the serving warm pod no longer names the same issue: %w", runtime.ErrSiblingInUse)
		}
		patching, cancel := call(ctx)
		err := r.labelGuestPod(patching, pod, l.spec.Issue)
		cancel()
		if err != nil {
			return err
		}
	}
	unbound, err := r.launcherBound(ctx, s, pod, l)
	if err != nil {
		return err
	}
	if !provision {
		if _, connected := r.launchers.State(l.spec.Claim, uid); unbound != "" || !bound && !connected {
			return fmt.Errorf("cannot confirm the serving warm pod's launcher bindings: %w", runtime.ErrSiblingInUse)
		}
		frame, err := r.adoptionFrame(ctx, s, pod)
		if err != nil {
			return fmt.Errorf("read the serving warm pod's adoption: %w: %w", err, runtime.ErrSiblingInUse)
		}
		frame.ID = "check" // The pool assigns an ID only when sending.
		if frame.Issue != l.spec.Issue || frame.Validate() != nil {
			return fmt.Errorf("cannot confirm the serving warm pod's adoption: %w", runtime.ErrSiblingInUse)
		}
		if bound {
			if err := r.checkIssueOwner(ctx, s, l.spec.Issue); err != nil {
				return guestFailure(err)
			}
			return r.pushAdoption(ctx, s, pod)
		}
		return nil
	}
	if unbound != "" {
		if err := r.checkGuestPod(ctx, s, uid); err != nil {
			return err
		}
		if err := l.kind.provision(ctx, r, l, s); err != nil {
			return err
		}
		if err := r.recordAdoption(ctx, s, *l); err != nil {
			return err
		}
		if err := r.writeLauncherSecrets(ctx, s, l); err != nil {
			return fmt.Errorf("write its launcher secrets: %w", err)
		}
	}
	held, err := r.issuedSecrets(ctx, s, uid)
	if err != nil {
		return guestFailure(err)
	}
	if unbound != "" {
		if err := r.bindProvenLauncherSecrets(ctx, s, l.roles, uid, held); err != nil {
			return fmt.Errorf("bind its role launchers to the warm pod: %w", err)
		}
	}
	if _, _, err := r.settleLaunchMark(ctx, *l, s); err != nil {
		return fmt.Errorf("settle its gateway-class mark: %w", err)
	}
	currentSet, err := r.issuedSecrets(ctx, s, uid)
	if err != nil {
		return guestFailure(err)
	}
	if held.receipt(uid) == "" || held.receipt(uid) != currentSet.receipt(uid) {
		return runtime.ErrSiblingInUse
	}
	if err := r.checkGuestPod(ctx, s, uid); err != nil {
		return err
	}
	current, err := r.patch(ctx, s, jsonPatchOp{Op: "test", Path: guestProgressPath(), Value: mode}, jsonPatchOp{Op: "replace", Path: guestProgressPath(), Value: boundGuest + uid}, jsonPatchOp{Op: "add", Path: "/metadata/annotations/" + labelPatchEscape.Replace(guestRebuild), Value: held.receipt(uid)})
	if err != nil {
		return fmt.Errorf("record the warm pod's bindings before delivery: %w", err)
	}
	*s = *current
	if err := r.checkIssueOwner(ctx, s, l.spec.Issue); err != nil {
		return guestFailure(err)
	}
	return r.pushAdoption(ctx, s, pod)
}

// adoptionRecord is what an adoption tells a warm pod's launcher beside the secrets: the issue,
// its repository and default branch, its workspace, and the workspace provision the launcher runs
// as its child, the command and environment workspace-init would run with in an issue pod of the
// same launch, each path in the container's view of the warm pod (poolInitEnv).
type adoptionRecord struct {
	Issue         string   `json:"issue"`
	Repo          string   `json:"repo"`
	DefaultBranch string   `json:"defaultBranch"`
	Workspace     string   `json:"workspace"`
	InitArgv      []string `json:"initArgv"`
	InitEnv       []string `json:"initEnv"`
}

// adoptionRecordOf is l's adoptionRecord.
func (r *Runtime) adoptionRecordOf(l launch) (adoptionRecord, error) {
	workspace, err := VirtualWorkspaceDir(l.spec.Repository, l.spec.Issue)
	if err != nil {
		return adoptionRecord{}, err
	}
	issueLaunch := l
	issueLaunch.pool = false
	var init *corev1.Container
	for _, c := range issueLaunch.kind.initContainers(r, issueLaunch) {
		if c.Name == initContainer {
			init = &c
		}
	}
	if init == nil {
		return adoptionRecord{}, errors.New("an issue pod of this launch runs no workspace-init")
	}
	return adoptionRecord{
		Issue: l.spec.Issue, Repo: l.spec.Repository.String(), DefaultBranch: l.spec.DefaultBranch, Workspace: workspace,
		InitArgv: slices.Clone(init.Command), InitEnv: poolInitEnv(init.Env),
	}, nil
}

// The warm pod's roles container's view of the paths workspace-init is told in an issue pod: the
// store-token volume in place of the provisioning Secret's directory, and its own memory TMPDIR
// for the init container's, with workspace-init's caches under it; the shared config home under
// launcher.HomeMountsDir, where the roles container mounts it (homeMountsView).
const (
	poolStoreTokenDir = RolesDir + "/" + launcher.StoreTokenDirName
	poolInitTempDir   = RolesDir + "/" + launcher.WorkspaceInitTempDirName
)

// poolInitEnv is env, workspace-init's environment in an issue pod, as the warm pod's launcher
// passes it to the workspace provision it runs, `NAME=value` each: every path under ProvisionDir
// moved into the store-token volume, TMPDIR to the provision's own memory volume, the config home
// to the roles container's view of the shared one, and the cache, data and state homes under the
// provision's memory volume.
func poolInitEnv(env []corev1.EnvVar) []string {
	moved := make([]string, 0, len(env))
	for _, e := range env {
		value := e.Value
		switch e.Name {
		case "TMPDIR":
			value = poolInitTempDir
		case "XDG_CONFIG_HOME":
			value = containerHomePath(xdgConfigHome)
		case "XDG_CACHE_HOME":
			value = poolInitTempDir + "/cache"
		case "XDG_DATA_HOME":
			value = poolInitTempDir + "/data"
		case "XDG_STATE_HOME":
			value = poolInitTempDir + "/state"
		default:
			if rest, ok := strings.CutPrefix(value, ProvisionDir+"/"); ok {
				value = poolStoreTokenDir + "/" + rest
			}
		}
		moved = append(moved, e.Name+"="+value)
	}
	return moved
}

// recordAdoption writes l's adoptionRecord on the adopted warm pod's provisioning Secret, which
// the launch has just written (issuePod.provision).
func (r *Runtime) recordAdoption(ctx context.Context, s *sandbox, l launch) error {
	record, err := r.adoptionRecordOf(l)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	secrets := r.kube.CoreV1().Secrets(r.namespace)
	for retried := false; ; retried = true {
		secret, err := secrets.Get(ctx, secretName(s.Name), metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("record the adoption of %s: %w", s.Name, err)
		}
		if secret.Annotations == nil {
			secret.Annotations = map[string]string{}
		}
		if err := r.releaseHolds("record the warm adoption"); err != nil {
			return err
		}
		secret.Annotations[adoptionRecordAnnotation] = string(encoded)
		_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
		if err == nil || !fault.Kubernetes(fault.KubeSecretUpdate, err).RecognizedTransient() || retried {
			if err != nil {
				return fmt.Errorf("record the adoption of %s: %w", s.Name, err)
			}
			return nil
		}
	}
}

// adoptionFrame is the adoption of the warm pod s, whose pod is pod, as its Secrets hold it now:
// the adoption record and the store-token files from its provisioning Secret, the git cache's CA
// at both of the names the vws sidecar and workspace-init read, and each role's launcher token and
// gh files from its role Secret, each gh file at the path the issue pod's gh volume projects it to
// (ghItemsOf). Only the roles the pod runs are read, and only Secrets s owns.
func (r *Runtime) adoptionFrame(ctx context.Context, s *sandbox, pod *corev1.Pod) (shimwire.LauncherAdopt, error) {
	boot, record, err := r.adoptionOf(ctx, s)
	if err != nil {
		return shimwire.LauncherAdopt{}, err
	}
	if labelValue(record.Issue) != s.Labels[labelIssue] {
		return shimwire.LauncherAdopt{}, fmt.Errorf("adoption no longer names the assigned issue: %w", runtime.ErrSiblingInUse)
	}
	frame := shimwire.LauncherAdopt{
		Issue: record.Issue, Repo: record.Repo, DefaultBranch: record.DefaultBranch, Workspace: record.Workspace,
		InitArgv: record.InitArgv, InitEnv: record.InitEnv, Provision: map[string]string{}, Roles: map[string]shimwire.LauncherAdoptRole{},
	}
	for _, item := range r.virtualProvisionItems() {
		if value, ok := boot.Data[item.Key]; ok {
			frame.Provision[item.Path] = string(value)
		}
	}
	if ca, ok := boot.Data[gitCacheCASecretKey]; ok {
		frame.Provision[gitCacheCAKey] = string(ca)
	}
	for _, role := range builtRoles(pod.Spec) {
		secret, err := r.adoptionSecret(ctx, s.Name, s.UID, roleSecretName(s.Name, role))
		if err != nil {
			return shimwire.LauncherAdopt{}, err
		}
		if secret.Annotations[launcherPodUIDAnnotation] != string(pod.UID) {
			return shimwire.LauncherAdopt{}, fmt.Errorf("the %s launcher is not bound to the adopted pod: %w", role, runtime.ErrSiblingInUse)
		}
		frame.Roles[string(role)] = shimwire.LauncherAdoptRole{
			LauncherToken: string(secret.Data[LauncherTokenFile]), GH: secretGitHubFiles(secret, adoptedGitHubItems(secret)),
		}
	}
	return frame, nil
}

func (r *Runtime) adoptionOf(ctx context.Context, s *sandbox) (*corev1.Secret, adoptionRecord, error) {
	boot, err := r.adoptionSecret(ctx, s.Name, s.UID, secretName(s.Name))
	if err != nil {
		return nil, adoptionRecord{}, err
	}
	var record adoptionRecord
	if err := json.Unmarshal([]byte(boot.Annotations[adoptionRecordAnnotation]), &record); err != nil {
		return nil, adoptionRecord{}, fmt.Errorf("read the adoption record of %s: %w", s.Name, err)
	}
	return boot, record, nil
}

func (r *Runtime) checkoutRepository(ctx context.Context, s *sandbox, pod *corev1.Pod) (ghrepo.Repository, bool, error) {
	if !poolGuestSpec(pod.Spec) {
		repo, named := fetchRepository(pod)
		return repo, named, nil
	}
	_, record, err := r.adoptionOf(ctx, s)
	if err != nil {
		return ghrepo.Repository{}, false, err
	}
	repo, err := ghrepo.Parse("the repository of its adoption", record.Repo)
	return repo, err == nil, err
}

func adoptedGitHubItems(secret *corev1.Secret) []corev1.KeyToPath {
	var dirs []string
	for key := range secret.Data {
		if dir, ok := GitHubHostsDir(key); ok {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	return ghItemsOf(dirs)
}

func (r *Runtime) adoptionSecret(ctx context.Context, sandbox string, uid types.UID, name string) (*corev1.Secret, error) {
	reading, cancel := call(ctx)
	defer cancel()
	secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(reading, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	if !ownedBySandbox(secret.OwnerReferences, uid) {
		return nil, fmt.Errorf("read %s: it is not owned by Sandbox %s", name, sandbox)
	}
	return secret, nil
}

func secretGitHubFiles(secret *corev1.Secret, items []corev1.KeyToPath) map[string]string {
	files := make(map[string]string, len(items))
	for _, item := range items {
		if value, ok := secret.Data[item.Key]; ok {
			files[item.Path] = string(value)
		}
	}
	return files
}

// pushAdoption sends the warm pod s's pool launcher, connected from pod, the adoption as its
// Secrets hold it now (adoptionFrame), and waits for its answer, which comes once the files are
// written and, at the first adoption, the workspace provisioned. A refusal is an error naming
// what the launcher said.
func (r *Runtime) pushAdoption(ctx context.Context, s *sandbox, pod *corev1.Pod) error {
	return r.adoptCurrentSecrets(ctx, s, pod, false, nil, 0)
}

func (r *Runtime) checkPoolCredential(ctx context.Context, s *sandbox, session *poolSession) error {
	pool, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, poolSecretName(s.Name), metav1.GetOptions{})
	if err != nil {
		return err
	}
	current, err := credentialOf(pool, s)
	if err != nil || subtle.ConstantTimeCompare(current.hash[:], session.credential[:]) != 1 || !waitingLabels(pool.Labels, r.project) || pool.DeletionTimestamp != nil {
		return runtime.ErrSiblingInUse
	}
	return nil
}

func (r *Runtime) roleSession(issue string, role claim.Role) (*launcherconn.Session, error) {
	project, err := claim.ProjectToken(r.project)
	if err != nil {
		return nil, err
	}
	token, err := (issuePod{}).claimToken(project, issue, claim.Agent(role))
	if err != nil {
		return nil, err
	}
	return r.launchers.SessionFor(token), nil
}

func (r *Runtime) checkPoolRoles(ctx context.Context, s *sandbox, pod *corev1.Pod, frame shimwire.LauncherAdopt, launching *launcherconn.Session, retired uint64, renewing bool) error {
	var serving []*guestChild
	for _, role := range builtRoles(pod.Spec) {
		current, err := r.adoptionSecret(ctx, s.Name, s.UID, roleSecretName(s.Name, role))
		if err != nil {
			return err
		}
		files, ok := frame.Roles[string(role)]
		if !ok || current.DeletionTimestamp != nil || current.Annotations[annotationIssue] != frame.Issue || current.Annotations[launcherPodUIDAnnotation] != string(pod.UID) ||
			files.LauncherToken == "" || subtle.ConstantTimeCompare([]byte(files.LauncherToken), current.Data[LauncherTokenFile]) != 1 || !maps.Equal(files.GH, secretGitHubFiles(current, adoptedGitHubItems(current))) {
			return runtime.ErrSiblingInUse
		}
		session, err := r.roleSession(s.Labels[labelIssue], role)
		if err != nil {
			return err
		}
		if session == nil || session.PodUID != string(pod.UID) {
			if s.Annotations[addressesAnnotation(role)] != "" {
				return runtime.ErrSiblingInUse
			}
			continue
		}
		if !matchesRoleSecret(session, current) || !r.launchers.Current(session) {
			return runtime.ErrSiblingInUse
		}
		state, attached := r.launchers.State(session.Token, session.PodUID)
		if !attached {
			return runtime.ErrSiblingInUse
		}
		if state.Child != nil && session != launching {
			child := r.servingChild(ctx, s, pod, session)
			if child == nil {
				return runtime.ErrSiblingInUse
			}
			serving = append(serving, child)
		}
	}
	if len(serving) == 0 {
		if renewing {
			return runtime.ErrSiblingInUse
		}
		if err := r.checkGuestPod(ctx, s, string(pod.UID)); err != nil {
			return err
		}
	}
	for _, child := range serving {
		if err := r.checkGuestPodFor(ctx, s, string(pod.UID), child); err != nil {
			return err
		}
	}
	if launching != nil {
		if err := r.checkHandoff(launching, retired); err != nil {
			return err
		}
	}
	for _, child := range serving {
		if !child.live() {
			return runtime.ErrSiblingInUse
		}
	}
	return nil
}

func (r *Runtime) refreshServingRoles(ctx context.Context, s *sandbox, pod *corev1.Pod) error {
	var failed error
	for _, role := range builtRoles(pod.Spec) {
		session, err := r.roleSession(s.Labels[labelIssue], role)
		if err != nil || session == nil {
			continue
		}
		child := r.servingChild(ctx, s, pod, session)
		if child == nil {
			continue
		}
		if err := r.deliverSlotGitHub(ctx, pod, session, s, child); err != nil {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

func (r *Runtime) adoptCurrentSecrets(ctx context.Context, s *sandbox, pod *corev1.Pod, onlyChanged bool, launching *launcherconn.Session, retired uint64) error {
	session := r.pool.session(s.Name, string(pod.UID))
	if session == nil {
		return fmt.Errorf("warm pod %s's pool launcher is not connected from its pod %s", s.Name, pod.UID)
	}
	var separate bool
	result, err := session.adopt(ctx, onlyChanged, func() (shimwire.LauncherAdopt, error) {
		frame, err := r.adoptionFrame(ctx, s, pod)
		if err != nil {
			return frame, err
		}
		if s.issuedGuest() {
			if _, err := r.issuedSecrets(ctx, s, session.podUID); err != nil {
				return frame, guestFailure(err)
			}
		}
		if err := r.checkPoolCredential(ctx, s, session); err != nil {
			return frame, err
		}
		if err := r.checkPoolRoles(ctx, s, pod, frame, launching, retired, onlyChanged); err != nil {
			separate = onlyChanged && !s.issuedGuest()
			return frame, err
		}
		if r.pool.session(s.Name, session.podUID) != session {
			return frame, runtime.ErrSiblingInUse
		}
		return frame, r.releaseHolds("deliver the assigned pod credentials")
	})
	if err != nil {
		if separate {
			session.mu.Lock()
			session.took, session.gitHub = [sha256.Size]byte{}, nil
			session.mu.Unlock()
			err = errors.Join(err, r.refreshServingRoles(ctx, s, pod))
		}
		return fmt.Errorf("adopt warm pod %s: %w", s.Name, err)
	}
	if !result.OK {
		return fmt.Errorf("warm pod %s's launcher refused its adoption: %s", s.Name, result.Error)
	}
	return nil
}

// pushAdoptions sends each adopted warm pod's pool launcher connected to this daemon the adoption
// again, where its Secrets changed since the last adoption it took (adoptionFrame's digest): the
// refresh writes a role's gh files and the git cache's token into those Secrets, which a warm pod
// projects none of. A pod whose Secrets cannot be read, or whose launcher refuses, is logged and
// tried again at the next refresh.
func (r *Runtime) pushAdoptions(ctx context.Context) {
	r.pool.mu.Lock()
	sessions := make([]*poolSession, 0, len(r.pool.sessions))
	for _, session := range r.pool.sessions {
		sessions = append(sessions, session)
	}
	r.pool.mu.Unlock()
	for _, session := range sessions {
		s, err := r.storedSandbox(session.name)
		if err == nil && s != nil && s.issuedGuest() {
			s, err = r.readSandbox(ctx, session.name)
		}
		if err != nil || s == nil || s.Labels[labelIssue] == "" || firstAdoption(s) {
			continue
		}
		pod := r.storedPod(s.Name)
		if !ownedBy(pod, s.UID) || string(pod.UID) != session.podUID {
			continue
		}
		sending, cancel := context.WithTimeout(ctx, apiTimeout)
		err = r.refreshAdoption(sending, s, pod)
		cancel()
		if err != nil && !errors.Is(err, errSlotLaunching) {
			r.log.Warn("sandbox runtime: an adopted warm pod's launcher was not sent its refreshed secrets", "sandbox", s.Name, "err", err)
		}
	}
	r.refreshSlotGitHub(ctx)
}

func (r *Runtime) refreshAdoption(ctx context.Context, s *sandbox, pod *corev1.Pod) error {
	unlock, ok := r.tryLockPod(s.Name)
	if !ok {
		return errSlotLaunching
	}
	defer unlock()
	send := func() error { return r.adoptCurrentSecrets(ctx, s, pod, true, nil, 0) }
	for _, role := range builtRoles(pod.Spec) {
		commit := r.slotRefresh(slotKey{sandbox: pod.Name, slot: slotOf(role)})
		if commit == nil {
			return errSlotLaunching
		}
		next := send
		send = func() error { return commit(next) }
	}
	return send()
}

func (r *Runtime) refreshSlotGitHub(ctx context.Context) {
	for _, session := range r.launchers.Sessions() {
		if session.Issue == "" {
			continue
		}
		pod := r.storedPod(r.sandboxOf(session.Token))
		if pod == nil || string(pod.UID) != session.PodUID || !refreshable(pod) {
			continue
		}
		slot, ok := session.Token.Slot()
		if !ok || slotSecretProjection(pod, launcherOf(slot)) == nil {
			continue
		}
		if state, connected := r.launchers.State(session.Token, session.PodUID); !connected || state.Child == nil {
			continue
		}
		commit := r.slotRefresh(slotKey{sandbox: pod.Name, slot: slot})
		if commit == nil {
			continue
		}
		sending, cancel := call(ctx)
		err := commit(func() error { return r.pushSlotGitHub(sending, pod, session, nil) })
		cancel()
		if err != nil && !errors.Is(err, errSlotLaunching) {
			r.log.Warn("sandbox runtime: the running slot did not receive its refreshed credentials", "sandbox", pod.Name, "slot", slot, "err", err)
		}
	}
}

func (r *Runtime) pushSlotGitHub(ctx context.Context, pod *corev1.Pod, session *launcherconn.Session, s *sandbox) error {
	owner := metav1.GetControllerOf(pod)
	if owner == nil {
		return fmt.Errorf("pod %s has no owning Sandbox", pod.Name)
	}
	launching := s != nil
	var child *guestChild
	if !launching {
		unlock, ok := r.tryLockPod(pod.Name)
		if !ok {
			return errSlotLaunching
		}
		defer unlock()
		current, err := r.readSandbox(ctx, pod.Name)
		if err != nil {
			return err
		}
		if current == nil || current.UID != owner.UID {
			return runtime.ErrSiblingInUse
		}
		s = current
		child = r.servingChild(ctx, s, pod, session)
		if child == nil {
			return runtime.ErrSiblingInUse
		}
	}
	return r.deliverSlotGitHub(ctx, pod, session, s, child)
}

func (r *Runtime) deliverSlotGitHub(ctx context.Context, pod *corev1.Pod, session *launcherconn.Session, s *sandbox, child *guestChild) error {
	agent, _ := session.Token.Slot()
	slot := launcherOf(agent)
	launching := child == nil
	name := roleSecretName(pod.Name, slot)
	secret, err := r.adoptionSecret(ctx, pod.Name, s.UID, name)
	if err != nil {
		return err
	}
	projected, _ := ghProjectionOf(pod, slot)
	items := projected.items
	if poolGuestSpec(pod.Spec) {
		items = adoptedGitHubItems(secret)
	}
	frame := shimwire.LauncherRefreshGitHub{ID: rand.Text(), GH: secretGitHubFiles(secret, items)}
	key := slotKey{sandbox: pod.Name, slot: agent}
	if s != nil && s.issuedGuest() {
		g, err := r.issuedSecrets(ctx, s, session.PodUID)
		if err != nil {
			return guestFailure(err)
		}
		if !g.matches(secret) {
			return runtime.ErrSiblingInUse
		}
	}
	if !session.Token.IsController() && !matchesRoleSecret(session, secret) {
		return runtime.ErrSiblingInUse
	}
	if launching {
		if err := r.checkLaunchDelivery(ctx, s, session); err != nil {
			return err
		}
		if err := r.checkHandoff(session, 0); err != nil {
			return err
		}
	} else {
		if err := r.checkGuestPodFor(ctx, s, session.PodUID, child); err != nil {
			return err
		}
	}
	r.rememberSlotGitHub(key, session, nil)
	answer, _, err := r.launchers.RequestSession(ctx, session, frame, frame.ID)
	if err != nil {
		return err
	}
	result, ok := answer.(shimwire.LauncherRefreshGitHubResult)
	if !ok {
		return fmt.Errorf("the slot's launcher answered its credential update with %T", answer)
	}
	if !result.OK {
		return fmt.Errorf("the slot's launcher refused its credential update: %s", result.Error)
	}
	r.rememberSlotGitHub(key, session, shimwire.GitHubFileDigests(frame.GH))
	return nil
}

// frameDigest is the SHA-256 of frame's JSON with no id: two adoptions of the same files are one.
func frameDigest(frame shimwire.LauncherAdopt) ([sha256.Size]byte, error) {
	frame.ID = ""
	encoded, err := json.Marshal(frame)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

// poolSession is one warm pod's pool launcher connection: authenticated by the pod's pool token
// from the pod the Sandbox owns now (poolHello), it carries the daemon's adoptions and the
// launcher's answers.
type poolSession struct {
	pool       *warmPool
	name       string
	podUID     string
	id         string
	credential [sha256.Size]byte

	mu      sync.Mutex
	conn    net.Conn
	write   *shimwire.Writer
	waiters map[string]chan shimwire.LauncherAdoptResult
	closed  bool
	// took is the digest of the last adoption the launcher answered OK on this connection.
	took    [sha256.Size]byte
	gitHub  map[string]map[string]string
	sending chan struct{}
}

// session is the pool launcher connected from the pod podUID of the warm pod name, nil for none.
func (p *warmPool) session(name, podUID string) *poolSession {
	p.mu.Lock()
	defer p.mu.Unlock()
	session := p.sessions[name]
	if session == nil || session.podUID != podUID {
		return nil
	}
	session.mu.Lock()
	ready := !session.closed && session.write != nil
	session.mu.Unlock()
	if !ready {
		return nil
	}
	return session
}

// accept registers a pool launcher's authenticated connection from the warm pod name; the newest
// replaces any earlier one, which is closed so its waiters fail.
func (p *warmPool) accept(name string, hello shimwire.LauncherHello) *poolSession {
	session := &poolSession{pool: p, name: name, podUID: hello.PodUID, id: hello.LauncherID, credential: sha256.Sum256([]byte(hello.Token)), waiters: map[string]chan shimwire.LauncherAdoptResult{}, sending: make(chan struct{}, 1)}
	p.mu.Lock()
	old := p.sessions[name]
	p.sessions[name] = session
	p.mu.Unlock()
	if old != nil {
		old.close()
	}
	return session
}

// ServeLauncher reads the launcher's answers until the connection ends; any other frame ends it.
func (s *poolSession) ServeLauncher(conn net.Conn, reader *bufio.Reader, writer *shimwire.Writer) {
	s.mu.Lock()
	s.conn, s.write = conn, writer
	closed := s.closed
	s.mu.Unlock()
	defer s.close()
	if closed {
		return
	}
	frames := shimwire.NewReader(reader)
	for {
		line, err := frames.ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return
		}
		result, ok := frame.(shimwire.LauncherAdoptResult)
		if !ok {
			return
		}
		s.mu.Lock()
		waiter := s.waiters[result.ID]
		delete(s.waiters, result.ID)
		s.mu.Unlock()
		if waiter != nil {
			waiter <- result
			close(waiter)
		}
	}
}

func (s *poolSession) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	for _, waiter := range s.waiters {
		close(waiter)
	}
	s.waiters = nil
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	s.pool.mu.Lock()
	if s.pool.sessions[s.name] == s {
		delete(s.pool.sessions, s.name)
	}
	s.pool.mu.Unlock()
}

// tookDigest is whether the launcher's last OK answer on this connection was to an adoption of
// digest.
func (s *poolSession) tookDigest(digest [sha256.Size]byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.took == digest
}

func (s *poolSession) gitHubDelivered(role claim.Role, digests map[string]string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && maps.Equal(s.gitHub[string(role)], digests)
}

// adopt sends frame under a fresh id and waits for the launcher's answer, until ctx ends or the
// connection does.
func (s *poolSession) adopt(ctx context.Context, onlyChanged bool, read func() (shimwire.LauncherAdopt, error)) (shimwire.LauncherAdoptResult, error) {
	select {
	case s.sending <- struct{}{}:
		defer func() { <-s.sending }()
	case <-ctx.Done():
		return shimwire.LauncherAdoptResult{}, ctx.Err()
	}
	frame, err := read()
	if err != nil {
		return shimwire.LauncherAdoptResult{}, err
	}
	id, err := launcherToken()
	if err != nil {
		return shimwire.LauncherAdoptResult{}, err
	}
	frame.ID = id[:16]
	digest, err := frameDigest(frame)
	if err != nil {
		return shimwire.LauncherAdoptResult{}, err
	}
	if onlyChanged && s.tookDigest(digest) {
		return shimwire.LauncherAdoptResult{OK: true}, nil
	}
	waiter := make(chan shimwire.LauncherAdoptResult, 1)
	s.mu.Lock()
	if s.closed || s.write == nil {
		s.mu.Unlock()
		return shimwire.LauncherAdoptResult{}, errors.New("the pool launcher's connection is closed")
	}
	s.took, s.gitHub = [sha256.Size]byte{}, nil
	s.waiters[frame.ID] = waiter
	write := s.write
	s.mu.Unlock()
	if err := write.WriteFrameContext(ctx, frame); err != nil {
		s.close()
		return shimwire.LauncherAdoptResult{}, fmt.Errorf("send launcher_adopt: %w", err)
	}
	select {
	case result, ok := <-waiter:
		if !ok {
			return shimwire.LauncherAdoptResult{}, errors.New("the pool launcher's connection closed before its answer")
		}
		if result.OK {
			installed := make(map[string]map[string]string, len(frame.Roles))
			for role, files := range frame.Roles {
				installed[role] = shimwire.GitHubFileDigests(files.GH)
			}
			s.mu.Lock()
			s.took = digest
			s.gitHub = installed
			s.mu.Unlock()
		}
		return result, nil
	case <-ctx.Done():
		s.mu.Lock()
		if s.waiters != nil {
			delete(s.waiters, frame.ID)
		}
		s.mu.Unlock()
		return shimwire.LauncherAdoptResult{}, ctx.Err()
	}
}

// poolHello authenticates a pool launcher's hello (shimwire.LauncherHello.Pool): the Sandbox it
// names is one of this project's warm pods, the pod it names is that Sandbox's own now, and its
// token is the one the warm pod's pool Secret holds, read once and held as a launcher Secret's is
// (secretCredential). It is accepted with an acknowledgement that hands the launcher nothing,
// since a warm pod's launcher runs no guard or trimmer of its own before its adoption.
func (r *Runtime) poolHello(hello shimwire.LauncherHello) (stream.LauncherHandler, shimwire.LauncherHelloAck, string) {
	view, err := r.view(hello.Sandbox)
	if err != nil || view.sandbox == nil || view.pod == nil || string(view.pod.UID) != hello.PodUID {
		return nil, shimwire.LauncherHelloAck{}, "pool launcher pod is not the current controller-owned pod"
	}
	if view.sandbox.Labels[labelPool] != poolGuest {
		return nil, shimwire.LauncherHelloAck{}, "pool launcher sandbox is no warm pod"
	}
	ctx, cancel := context.WithTimeout(context.Background(), apiTimeout)
	defer cancel()
	credential, err := r.secretCredential(ctx, view.sandbox, poolSecretName(view.sandbox.Name))
	if err != nil {
		return nil, shimwire.LauncherHelloAck{}, "pool launcher credential is unavailable"
	}
	hash := sha256.Sum256([]byte(hello.Token))
	if subtle.ConstantTimeCompare(credential.hash[:], hash[:]) != 1 {
		return nil, shimwire.LauncherHelloAck{}, "pool launcher token is not current"
	}
	return r.pool.accept(view.sandbox.Name, hello), shimwire.LauncherHelloAck{}, ""
}

// poolIssueIndexers are the Sandbox informer's indexers: poolIssueIndex alone. They are given at
// the informer's construction, since an index added to a store built with none panics in
// client-go's AddIndexers.
func poolIssueIndexers() cache.Indexers {
	return cache.Indexers{poolIssueIndex: poolIssueKeys}
}

func (r *Runtime) writeLaunchSecret(ctx context.Context, l *launch, want corev1.Secret) error {
	if err := r.releaseHolds("write launch credentials"); err != nil {
		return err
	}
	if l.guestSecrets == nil {
		return r.upsertSecret(ctx, want)
	}
	if err := r.releaseHolds("write the new role credentials"); err != nil {
		return err
	}
	secrets := r.kube.CoreV1().Secrets(r.namespace)
	owner := l.guestSecrets.owner
	if err := r.checkIssueOwner(ctx, owner, l.spec.Issue); err != nil {
		return guestFailure(err)
	}
	prior := l.guestSecrets.proven[want.Name]
	stamp := owner.Annotations[guestConfirmed] + "/"
	if prior != nil {
		if previous := prior.Annotations[guestConfirmed]; previous != "" {
			stamp = previous
		} else {
			stamp += string(prior.UID) + "/" + prior.ResourceVersion
		}
	}
	want.Annotations[guestConfirmed] = stamp
	var written *corev1.Secret
	var err error
	if prior == nil {
		if err := r.releaseHolds("create the assigned guest credentials"); err != nil {
			return err
		}
		written, err = secrets.Create(ctx, &want, metav1.CreateOptions{})
	} else {
		current, e := secrets.Get(ctx, want.Name, metav1.GetOptions{})
		if e != nil {
			return e
		}
		if !l.guestSecrets.matches(current) {
			return runtime.ErrSiblingInUse
		}
		prior = prior.DeepCopy()
		prior.Labels, prior.Data = want.Labels, want.Data
		delete(prior.Annotations, launcherPodUIDAnnotation)
		delete(prior.Annotations, adoptionRecordAnnotation)
		maps.Copy(prior.Annotations, want.Annotations)
		if err := r.releaseHolds("renew the assigned guest credentials"); err != nil {
			return err
		}
		written, err = secrets.Update(ctx, prior, metav1.UpdateOptions{})
	}
	if err != nil {
		return err
	}
	if written.UID == "" || written.Annotations[guestConfirmed] != stamp || prior != nil && prior.UID != written.UID {
		return runtime.ErrSiblingInUse
	}
	l.guestSecrets.proven[want.Name] = written
	return nil
}

func (g *guestSecrets) matches(current *corev1.Secret) bool {
	expected := g.proven[current.Name]
	return expected != nil && current.UID == expected.UID && current.ResourceVersion == expected.ResourceVersion && current.DeletionTimestamp == nil && current.Annotations[launcherPodUIDAnnotation] == expected.Annotations[launcherPodUIDAnnotation]
}
func (r *Runtime) checkGuestProvision(ctx context.Context, s *sandbox, l launch) error {
	if proof := l.guestSecrets.receipt(""); !s.rebuildingGuest() && (proof == "" || proof != s.Annotations[guestRebuild]) {
		return runtime.ErrSiblingInUse
	}
	for name := range l.guestSecrets.proven {
		current, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if !l.guestSecrets.matches(current) || current.Annotations[launcherPodUIDAnnotation] != "" {
			return runtime.ErrSiblingInUse
		}
	}
	if err := r.checkIssueOwner(ctx, s, l.spec.Issue); err != nil {
		return err
	}
	return r.releaseHolds("complete guest provisioning")
}

const issuedGuest = "issued/"

func (s *sandbox) issuedGuest() bool {
	return strings.HasPrefix(s.Annotations[guestRebuild], issuedGuest)
}

func (g *guestSecrets) receipt(podUID string) string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(g.proven)) {
		v := g.proven[name]
		if v == nil || v.ResourceVersion == "" || v.UID == "" || v.DeletionTimestamp != nil {
			return ""
		}
		version := v.ResourceVersion
		if podUID == "" && v.Annotations[launcherPodUIDAnnotation] != "" {
			before, ok := strings.CutPrefix(v.Annotations[guestRebuild], v.Annotations[launcherPodUIDAnnotation]+"/")
			if !ok || before == "" {
				return ""
			}
			version = before
		}
		fmt.Fprintf(h, "%s=%s/%s\n", name, v.UID, version)
		if err := json.NewEncoder(h).Encode(v.Data); err != nil {
			return ""
		}
	}
	return fmt.Sprintf("%s%s/%x", issuedGuest, podUID, h.Sum(nil))
}

func (r *Runtime) issuedSecrets(ctx context.Context, s *sandbox, uid string) (*guestSecrets, error) {
	g, err := r.readGuestSecrets(ctx, s, uid)
	if err != nil {
		return nil, err
	}
	marker := s.Annotations[guestRebuild]
	if strings.HasPrefix(marker, issuedGuest+"/") {
		uid = ""
	}
	if marker != "" && marker != g.receipt(uid) {
		return nil, runtime.ErrSiblingInUse
	}
	return g, nil
}

func (r *Runtime) readGuestSecrets(ctx context.Context, s *sandbox, uid string) (*guestSecrets, error) {
	marker := s.Annotations[guestRebuild]
	pending := strings.HasPrefix(marker, issuedGuest+"/")
	g := &guestSecrets{owner: s, proven: map[string]*corev1.Secret{}}
	names := []string{secretName(s.Name)}
	for _, role := range templateRoles(s) {
		names = append(names, roleSecretName(s.Name, role))
	}
	unbound := false
	for i, name := range names {
		v, err := r.adoptionSecret(ctx, s.Name, s.UID, name)
		if err != nil {
			return nil, err
		}
		binding := v.Annotations[launcherPodUIDAnnotation]
		if v.Name != name || v.Annotations[annotationIssue] != s.Labels[labelIssue] || v.DeletionTimestamp != nil || v.UID == "" || v.ResourceVersion == "" {
			return nil, runtime.ErrSiblingInUse
		}
		if i == 0 {
			if binding != "" {
				return nil, runtime.ErrSiblingInUse
			}
		} else if binding == "" {
			if !pending && !(marker == "" && provisioningFor(s.Annotations[launcherImageAnnotation], uid, s.Labels[labelIssue])) {
				return nil, runtime.ErrSiblingInUse
			}
			unbound = true
		} else if unbound || binding != uid {
			return nil, runtime.ErrSiblingInUse
		}
		g.proven[name] = v
	}
	if len(names) == 1 {
		return nil, runtime.ErrSiblingInUse
	}
	return g, nil
}

const guestRotation = "legion.dev/guest-rotation"

func (g *guestSecrets) rotationProof(v *corev1.Secret, nonce string) string {
	candidate := v.DeepCopy()
	candidate.ResourceVersion = nonce
	delete(candidate.Annotations, guestRotation)
	next := guestSecrets{proven: maps.Clone(g.proven)}
	next.proven[v.Name] = candidate
	h := sha256.New()
	fmt.Fprintln(h, next.receipt(nonce))
	if err := json.NewEncoder(h).Encode([]any{v.Name, v.Labels, candidate.Annotations, v.OwnerReferences, v.Type, v.Immutable}); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (r *Runtime) replaceGuestReceipt(ctx context.Context, s *sandbox, marker string) (*sandbox, error) {
	path := "/metadata/annotations/" + labelPatchEscape.Replace(guestRebuild)
	return r.patch(ctx, s, jsonPatchOp{Op: "test", Path: path, Value: s.Annotations[guestRebuild]}, jsonPatchOp{Op: "replace", Path: path, Value: marker})
}

func (r *Runtime) rotateGuestSecret(ctx context.Context, s *sandbox, uid string, want *corev1.Secret, valid func() bool) (*sandbox, error) {
	g, err := r.issuedSecrets(ctx, s, uid)
	if err != nil {
		return nil, err
	}
	if !g.matches(want) || uid == "" || !strings.HasPrefix(s.Annotations[guestRebuild], issuedGuest+uid+"/") {
		return nil, runtime.ErrSiblingInUse
	}
	nonce := rand.Text()
	pending := strings.Join([]string{s.Annotations[guestRebuild], want.Name, nonce, g.rotationProof(g.proven[want.Name], nonce), g.rotationProof(want, nonce)}, "|")
	if err := r.checkGuestPod(ctx, s, uid); err != nil {
		return nil, err
	}
	if !valid() {
		return nil, runtime.ErrSiblingInUse
	}
	s, err = r.replaceGuestReceipt(ctx, s, pending)
	if err != nil {
		return nil, err
	}
	return r.finishGuestRotation(ctx, s, uid, want, valid)
}

func (r *Runtime) finishGuestRotation(ctx context.Context, s *sandbox, uid string, want *corev1.Secret, valid func() bool) (*sandbox, error) {
	marker := s.Annotations[guestRebuild]
	if !strings.Contains(marker, "|") {
		return s, nil
	}
	parts := strings.Split(marker, "|")
	if len(parts) != 5 || uid == "" || !strings.HasPrefix(parts[0], issuedGuest+uid+"/") || parts[2] == "" {
		return nil, runtime.ErrSiblingInUse
	}
	name, nonce := parts[1], parts[2]
	g, err := r.readGuestSecrets(ctx, s, uid)
	if err != nil {
		return nil, err
	}
	v := g.proven[name]
	if v == nil {
		return nil, runtime.ErrSiblingInUse
	}
	if g.receipt(uid) == parts[0] {
		if g.rotationProof(v, nonce) != parts[3] {
			return nil, runtime.ErrSiblingInUse
		}
		if want != nil {
			if want.Name != name || !g.matches(want) || g.rotationProof(want, nonce) != parts[4] {
				return nil, runtime.ErrSiblingInUse
			}
			v = want
		}
		if err := r.checkGuestPod(ctx, s, uid); err != nil {
			return nil, err
		}
		if !valid() {
			return nil, runtime.ErrSiblingInUse
		}
		v = v.DeepCopy()
		v.Annotations[guestRotation] = nonce + "/apply"
		if want == nil {
			v.Annotations[guestRotation] = nonce + "/fence"
		}
		if _, err = r.kube.CoreV1().Secrets(r.namespace).Update(ctx, v, metav1.UpdateOptions{}); err != nil {
			return nil, err
		}
		g, err = r.readGuestSecrets(ctx, s, uid)
		if err != nil {
			return nil, err
		}
		v = g.proven[name]
	}
	if v == nil {
		return nil, runtime.ErrSiblingInUse
	}
	proof := g.rotationProof(v, nonce)
	next := g.receipt(uid)
	applied := v.Annotations[guestRotation] == nonce+"/apply" && proof == parts[4]
	fenced := want == nil && v.Annotations[guestRotation] == nonce+"/fence" && proof == parts[3]
	if next == "" || next == parts[0] || !applied && !fenced {
		return nil, runtime.ErrSiblingInUse
	}
	if err := r.checkGuestPod(ctx, s, uid); err != nil {
		return nil, err
	}
	if !valid() {
		return nil, runtime.ErrSiblingInUse
	}
	return r.replaceGuestReceipt(ctx, s, next)
}

func (r *Runtime) checkGuestPod(ctx context.Context, s *sandbox, uid string) error {
	return r.checkGuestPodFor(ctx, s, uid, nil)
}

func (r *Runtime) checkGuestPodFor(ctx context.Context, s *sandbox, uid string, child *guestChild) error {
	if err := r.releaseHolds("deliver the assigned pod credentials"); err != nil {
		return err
	}
	if child != nil {
		if err := r.checkRoleCredential(ctx, s, child.session); err != nil {
			return err
		}
	}
	if s.Labels[labelPool] != poolGuest {
		if strings.HasPrefix(s.Name, poolNamePrefix) {
			return runtime.ErrSiblingInUse
		}
		if child == nil {
			return nil
		}
		if err := r.checkColdPod(ctx, s, uid, child.session.Issue, child); err != nil {
			return err
		}
		if !child.live() {
			return launcherconn.ErrLauncherUnsent
		}
		return r.releaseHolds("refresh the running role")
	}
	pod, err := r.apiPod(ctx, s.Name)
	if err != nil {
		return err
	}
	issue := s.Labels[labelIssue]
	if !ownedBy(pod, s.UID) || string(pod.UID) != uid || pod.DeletionTimestamp != nil || terminal(pod) || pod.Labels[labelIssue] != issue || poolGuestSpec(pod.Spec) != poolGuestSpec(s.Spec.PodTemplate.Spec) || poolGuestSpec(pod.Spec) && pod.Labels[labelPool] != poolGuest {
		return runtime.ErrSiblingInUse
	}
	current, err := r.readSandbox(ctx, s.Name)
	if err != nil {
		return err
	}
	if !current.ownsGuest(s, issue) || current.mode() != modeRunning || current.Labels[labelTree] != s.Labels[labelTree] || current.Labels[labelPool] != poolGuest || current.Labels[labelProject] != r.project || current.Annotations[guestRebuild] != s.Annotations[guestRebuild] || current.Annotations[secretsReleasedAnnotation] != "" || poolGuestSpec(pod.Spec) != poolGuestSpec(current.Spec.PodTemplate.Spec) {
		return runtime.ErrSiblingInUse
	}
	if child != nil && (pod.Status.Phase != corev1.PodRunning || current.rebuildingGuest() || firstAdoption(current) ||
		!slices.Contains(templateRoles(current), child.role) || current.Annotations[addressesAnnotation(child.role)] != child.address) {
		return runtime.ErrSiblingInUse
	}
	if err := r.checkIssueOwner(ctx, current, issue); err != nil {
		return guestFailure(err)
	}
	if child != nil && !child.live() {
		return runtime.ErrSiblingInUse
	}
	return r.releaseHolds("deliver the assigned pod credentials")
}

func (r *Runtime) bindIssuedGuest(ctx context.Context, s *sandbox, pod *corev1.Pod, g *guestSecrets) (*sandbox, error) {
	uid := string(pod.UID)
	if uid == "" || g.receipt("") != s.Annotations[guestRebuild] || !slices.Equal(templateRoles(s), builtRoles(pod.Spec)) {
		return nil, runtime.ErrSiblingInUse
	}
	if err := r.checkGuestPod(ctx, s, uid); err != nil {
		return nil, err
	}
	if err := r.bindProvenLauncherSecrets(ctx, s, templateRoles(s), uid, g); err != nil {
		return nil, err
	}
	receipt := g.receipt(uid)
	if receipt == "" {
		return nil, runtime.ErrSiblingInUse
	}
	if err := r.checkGuestPod(ctx, s, uid); err != nil {
		return nil, err
	}
	path := "/metadata/annotations/" + labelPatchEscape.Replace(guestRebuild)
	return r.patch(ctx, s, jsonPatchOp{Op: "test", Path: path, Value: s.Annotations[guestRebuild]}, jsonPatchOp{Op: "replace", Path: path, Value: receipt})
}

func (r *Runtime) resumeIssuedGuest(ctx context.Context, l launch, s *sandbox, pod *corev1.Pod) (*sandbox, *corev1.Pod, error) {
	if err := r.releaseHolds("resume the assigned guest"); err != nil {
		return nil, nil, err
	}
	if s.Labels[labelPool] != poolGuest || s.Labels[labelTree] != labelValue(l.spec.Tree) || !slices.Equal(l.roles, templateRoles(s)) || s.Annotations[secretsReleasedAnnotation] != "" || s.Annotations[guestConfirmed] != "" {
		return nil, nil, runtime.ErrSiblingInUse
	}
	uid := ""
	if pod != nil {
		uid = string(pod.UID)
	}
	s, err := r.finishGuestRotation(ctx, s, uid, nil, func() bool { return true })
	if err != nil {
		return nil, nil, err
	}
	g, err := r.issuedSecrets(ctx, s, uid)
	if err != nil {
		return nil, nil, err
	}
	if strings.HasPrefix(s.Annotations[guestRebuild], issuedGuest+"/") {
		if poolGuestSpec(s.Spec.PodTemplate.Spec) || s.Annotations[launcherImageAnnotation] != "" {
			return nil, nil, runtime.ErrSiblingInUse
		}
		if s.mode() == modeSuspended {
			if pod != nil {
				return nil, nil, runtime.ErrSiblingInUse
			}
			last, want, err := r.settleLaunchMark(ctx, l, s)
			if err != nil {
				return nil, nil, err
			}
			l.guestSecrets = g
			if err := r.checkGuestProvision(ctx, last, l); err != nil {
				return nil, nil, err
			}
			s, err = r.setLaunchRunning(ctx, l, last, want)
			if err != nil {
				return nil, nil, err
			}
		}
		if s.mode() != modeRunning {
			return nil, nil, runtime.ErrSiblingInUse
		}
		pod, err = r.awaitNewPod(ctx, s, nil)
		if err != nil {
			return nil, nil, err
		}
		s, err = r.bindIssuedGuest(ctx, s, pod, g)
		if err != nil {
			return nil, nil, err
		}
	} else if err := r.checkGuestPod(ctx, s, uid); err != nil {
		return nil, nil, err
	}
	return s, pod, nil
}

func (r *Runtime) clearIssuedGuest(ctx context.Context, s *sandbox, checks ...jsonPatchOp) error {
	path := "/metadata/annotations/" + labelPatchEscape.Replace(guestRebuild)
	_, err := r.patch(ctx, s, append(checks, jsonPatchOp{Op: "test", Path: path, Value: s.Annotations[guestRebuild]}, jsonPatchOp{Op: "remove", Path: path})...)
	return err
}

type guestChild struct {
	role       claim.Role
	session    *launcherconn.Session
	generation uint64
	address    string
	legacy     bool
}

func (c *guestChild) live() bool {
	session := c.session
	state, attached := session.CurrentState()
	if !attached || state.Child == nil || state.Child.PID <= 0 || state.Child.Generation != c.generation {
		return false
	}
	if state.LastExit != nil && state.LastExit.Generation >= c.generation {
		return false
	}
	return !c.legacy || ordinaryStartReceipt(state.LastStart, c.generation)
}

func matchesRoleSecret(session *launcherconn.Session, v *corev1.Secret) bool {
	credential := credentialFromSecret(v)
	return v.DeletionTimestamp == nil && len(v.Data[LauncherTokenFile]) > 0 && credential.issue == session.Issue &&
		credential.podUID == session.PodUID && session.MatchesCredential(credential.hash)
}

func (r *Runtime) servingChild(ctx context.Context, s *sandbox, pod *corev1.Pod, target *launcherconn.Session) *guestChild {
	uid := string(pod.UID)
	issue := s.Labels[labelIssue]
	if !strings.HasPrefix(s.Name, poolNamePrefix) {
		if target == nil || s.Labels[labelPool] != "" || labelValue(target.Issue) != issue || s.Name != SandboxName(target.Token) {
			return nil
		}
		issue = target.Issue
	} else if s.Labels[labelPool] != poolGuest {
		return nil
	}
	if uid == "" || issue == "" || s.rebuildingGuest() ||
		firstAdoption(s) || s.issuedGuest() && !strings.HasPrefix(s.Annotations[guestRebuild], issuedGuest+uid+"/") ||
		pod.Status.Phase != corev1.PodRunning || s.Annotations[secretsReleasedAnnotation] != "" {
		return nil
	}
	for _, role := range templateRoles(s) {
		session, err := r.roleSession(issue, role)
		if err != nil {
			return nil
		}
		if session == nil || session.PodUID != uid || session.Issue != issue || target != nil && target != session {
			continue
		}
		child := r.servingRole(ctx, s, role, session)
		if child != nil && (target != nil || r.checkRoleCredential(ctx, s, session) == nil) {
			return child
		}
	}
	return nil
}

func (r *Runtime) guestRefresh(ctx context.Context, s *sandbox, pod *corev1.Pod) func(*corev1.Secret) error {
	uid := string(pod.UID)
	unlock, ok := r.tryLockPod(s.Name)
	if !ok {
		return nil
	}
	defer unlock()
	child := r.servingChild(ctx, s, pod, nil)
	if child == nil {
		return nil
	}
	if s.issuedGuest() {
		current, err := r.finishGuestRotation(ctx, s, uid, nil, child.live)
		if err != nil {
			return nil
		}
		s = current
		if _, err := r.issuedSecrets(ctx, s, uid); err != nil || r.checkGuestPodFor(ctx, s, uid, child) != nil {
			return nil
		}
		check := jsonPatchOp{Op: "test", Path: "/metadata/annotations/" + labelPatchEscape.Replace(addressesAnnotation(child.role)), Value: child.address}
		if r.clearIssuedGuest(ctx, s, check) == nil {
			cleared := *s
			cleared.Annotations = maps.Clone(s.Annotations)
			delete(cleared.Annotations, guestRebuild)
			s = &cleared
		}
	}
	return func(v *corev1.Secret) error {
		unlock, ok := r.tryLockPod(pod.Name)
		if !ok {
			return errSlotLaunching
		}
		defer unlock()
		if s.issuedGuest() {
			current, err := r.readSandbox(ctx, pod.Name)
			if err != nil {
				return err
			}
			if !current.ownsGuest(s, child.session.Issue) || current.Labels[labelPool] != poolGuest ||
				current.Labels[labelTree] != s.Labels[labelTree] || current.Annotations[guestRebuild] != s.Annotations[guestRebuild] ||
				current.Annotations[addressesAnnotation(child.role)] != child.address || !child.live() {
				return runtime.ErrSiblingInUse
			}
			next, err := r.rotateGuestSecret(ctx, current, uid, v, child.live)
			if err == nil {
				s = next
			}
			return err
		}
		binding := uid
		if v.Name == secretName(s.Name) {
			binding = ""
		}
		if v.UID == "" || v.ResourceVersion == "" || v.DeletionTimestamp != nil ||
			v.Annotations[annotationIssue] != child.session.Issue || v.Annotations[launcherPodUIDAnnotation] != binding {
			return runtime.ErrSiblingInUse
		}
		refresh, cancel := call(ctx)
		defer cancel()
		if err := r.checkGuestPodFor(refresh, s, uid, child); err != nil {
			return err
		}
		_, err := r.kube.CoreV1().Secrets(r.namespace).Update(refresh, v, metav1.UpdateOptions{})
		return err
	}
}

func (r *Runtime) checkColdRefresh(ctx context.Context, pod *corev1.Pod, owner types.UID, issue string) error {
	s, err := r.storedSandbox(pod.Name)
	if err != nil {
		return err
	}
	if s == nil || s.UID != owner || s.Labels[labelIssue] != labelValue(issue) || s.Labels[labelPool] != "" {
		return runtime.ErrSiblingInUse
	}
	reading, cancel := call(ctx)
	defer cancel()
	return r.checkColdPod(reading, s, string(pod.UID), issue, nil)
}

func (r *Runtime) checkColdPod(ctx context.Context, s *sandbox, uid, issue string, child *guestChild) error {
	pod, err := r.apiPod(ctx, s.Name)
	if err != nil {
		return err
	}
	current, err := r.readSandbox(ctx, s.Name)
	if err != nil {
		return err
	}
	if !current.ownsGuest(s, issue) || current.mode() != modeRunning || current.Labels[labelTree] != s.Labels[labelTree] ||
		current.Labels[labelProject] != r.project || current.Annotations[secretsReleasedAnnotation] != "" || !ownedBy(pod, s.UID) ||
		string(pod.UID) != uid || pod.DeletionTimestamp != nil || terminal(pod) || pod.Labels[labelIssue] != labelValue(issue) {
		return runtime.ErrSiblingInUse
	}
	if child != nil && (pod.Status.Phase != corev1.PodRunning || current.Labels[labelPool] != "" || current.rebuildingGuest() || firstAdoption(current) ||
		!slices.Contains(templateRoles(current), child.role) || current.Annotations[addressesAnnotation(child.role)] != child.address) {
		return runtime.ErrSiblingInUse
	}
	if len(issue) <= maxNameLength {
		return r.checkIssueOwner(ctx, current, issue)
	}
	return nil
}

func (r *Runtime) checkRoleCredential(ctx context.Context, s *sandbox, session *launcherconn.Session) error {
	if session.Token.IsController() {
		return nil
	}
	agent, ok := session.Token.Slot()
	if !ok || session.Issue == "" || s.Labels[labelIssue] != labelValue(session.Issue) {
		return runtime.ErrSiblingInUse
	}
	v, err := r.adoptionSecret(ctx, s.Name, s.UID, roleSecretName(s.Name, launcherOf(agent)))
	if err != nil {
		return err
	}
	if !matchesRoleSecret(session, v) {
		return runtime.ErrSiblingInUse
	}
	if !r.launchers.Current(session) {
		return launcherconn.ErrLauncherUnsent
	}
	return nil
}

func (r *Runtime) checkHandoff(session *launcherconn.Session, retired uint64) error {
	state, ok := r.launchers.State(session.Token, session.PodUID)
	if !ok || !r.launchers.Current(session) {
		return launcherconn.ErrLauncherUnsent
	}
	if state.Child != nil || retired != 0 && (state.LastExit == nil || state.LastExit.Generation != retired) {
		return runtime.ErrSiblingInUse
	}
	return nil
}

func (r *Runtime) checkLaunchState(session *launcherconn.Session, previous *shimwire.LauncherStop) error {
	if previous == nil {
		return r.checkHandoff(session, 0)
	}
	state, ok := r.launchers.State(session.Token, session.PodUID)
	if !ok || !r.launchers.Current(session) {
		return launcherconn.ErrLauncherUnsent
	}
	if state.Child == nil || state.Child.Generation != previous.Generation || state.LastExit != nil && state.LastExit.Generation >= previous.Generation {
		return runtime.ErrSiblingInUse
	}
	return nil
}

func (r *Runtime) checkLaunchDelivery(ctx context.Context, s *sandbox, session *launcherconn.Session) error {
	if err := r.checkRoleCredential(ctx, s, session); err != nil {
		return err
	}
	if err := r.releaseHolds("deliver the assigned role"); err != nil {
		return err
	}
	if s.Labels[labelIssue] != "" {
		if s.Labels[labelPool] == poolGuest {
			if err := r.checkGuestPod(ctx, s, session.PodUID); err != nil {
				return err
			}
		} else {
			if err := r.checkColdPod(ctx, s, session.PodUID, session.Issue, nil); err != nil {
				return err
			}
		}
	}
	if !r.launchers.Current(session) {
		return launcherconn.ErrLauncherUnsent
	}
	return r.releaseHolds("deliver the assigned role")
}
