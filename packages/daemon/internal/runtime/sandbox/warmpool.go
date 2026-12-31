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

// podIssue is the exact key of the issue pod serves: the key its workspace-init provisions
// (provisionedIssue), or, for a warm pod an issue adopted, its issue label, which adoption writes
// only for a key a label value holds whole (adopts).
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
func (r *Runtime) adoptedGuest(issueLabel string) (string, bool) {
	if r.pool == nil {
		return "", false
	}
	if r.sandboxes != nil {
		if objs, err := r.sandboxes.GetIndexer().ByIndex(poolIssueIndex, issueLabel); err == nil && len(objs) > 0 {
			names := make([]string, 0, len(objs))
			for _, obj := range objs {
				names = append(names, obj.(*unstructured.Unstructured).GetName())
			}
			slices.Sort(names)
			r.pool.mu.Lock()
			delete(r.pool.adopted, issueLabel)
			r.pool.mu.Unlock()
			return names[0], true
		}
	}
	r.pool.mu.Lock()
	record, held := r.pool.adopted[issueLabel]
	r.pool.mu.Unlock()
	if !held {
		return "", false
	}
	if r.sandboxes != nil {
		if s, err := r.storedSandbox(record.name); err == nil && s != nil && s.UID == record.uid {
			return record.name, true
		}
	}
	r.pool.mu.Lock()
	if r.pool.adopted[issueLabel] == record {
		delete(r.pool.adopted, issueLabel)
	}
	r.pool.mu.Unlock()
	return "", false
}

// sandboxOf is the Sandbox of token's claim: the warm pod its issue adopted (adoptedGuest), or
// else the issue's own Sandbox, SandboxName's.
func (r *Runtime) sandboxOf(token claim.Token) string {
	if issue, ok := token.Issue(); ok {
		if guest, adopted := r.adoptedGuest(labelValue(issue)); adopted {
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
	if guest, adopted := r.adoptedGuest(labelValue(issue)); adopted {
		return guest, nil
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
// pod's kind in the microVM with the virtual block, for repo and no issue, with every issue role
// and no plan's slot.
func (r *Runtime) guestLaunch(repo ghrepo.Repository, name string) launch {
	v := r.sandboxConfig.Virtual
	return launch{
		spec: runtime.SpawnSpec{Repository: repo}, name: name, kind: issuePod{},
		microVM: r.sandboxConfig.MicroVM, virtual: v, roles: issuePod{}.roles(r.issueRoles),
		gitCacheURL: gitCacheRepository(v.GitCache, repo), gh: r.tools.GH, pool: true,
	}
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
	if _, err := r.mergePatch(creating, s, modeRunning, map[string]*string{}); err != nil {
		return fmt.Errorf("start warm pod %s: %w", name, err)
	}
	r.log.Info("sandbox runtime: made a warm pod", "sandbox", name, "repo", repo.String())
	return nil
}

// adopts is whether launch l takes a warm pod rather than making its issue's own: an issue pod of
// a virtual workspace in a microVM that keeps no volume (a kept volume is the issue's Sandbox's
// own claim, which a warm pod's Sandbox does not own), of a repository the virtual block keeps a
// warm pool of, for a key a label value holds whole (podIssue reads the key back from the label),
// whose pod has exactly the roles a warm pod is built with (a plan that adds a slot needs a pod
// built with it), and whose issue has adopted no warm pod yet (launch.name is its own Sandbox's).
func (r *Runtime) adopts(l launch) bool {
	_, issue := l.kind.(issuePod)
	return issue && l.virtual != nil && l.microVM != nil && !l.spec.KeepIssueVolume && r.warmPoolSize(l.spec.Repository) > 0 &&
		len(l.spec.Issue) <= maxNameLength && l.name == SandboxName(l.spec.Claim) &&
		slices.Equal(l.roles, issuePod{}.roles(r.issueRoles))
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

// adoptGuest has launch l take a warm pod where it adopts one (adopts) and the issue has no
// Sandbox of its own's name: it reserves a ready warm pod (readyGuests), takes its launch turn and
// labels it for the issue (labelGuest), and points l at it. It answers the release of that launch
// turn, which the launch holds to its end, or nil where l takes no warm pod: none was ready, or
// each one tried was changed since the store read it, and the launch makes the issue's own pod. The
// pool makes another warm pod in the adopted one's place (warmPool.refill). The adoption's other
// half, the secrets and the launcher's adoption, is completeAdoption's, which every launch into an
// adopted warm pod's live pod runs. A launch of a tree its issue left is refused before it takes
// a warm pod (refuseLeftTree), so no warm pod is labelled for it and the pool makes none in its place;
// one the issue's move refuses after the adoption leaves the warm pod to settleRefusedAdoption.
func (r *Runtime) adoptGuest(ctx context.Context, l *launch) (func(), error) {
	if l.runsCodex() || !r.adopts(*l) {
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
	for _, guest := range r.readyGuests(l.spec.Repository) {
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
			release()
			r.pool.unreserve(guest.Name)
			if fault.Kubernetes(fault.KubeSandboxPatch, err).RecognizedTransient() {
				continue
			}
			return nil, err
		}
		r.pool.mu.Lock()
		r.pool.adopted[labelValue(l.spec.Issue)] = adoptedGuestRecord{name: labelled.Name, uid: labelled.UID}
		delete(r.pool.reserved, guest.Name)
		r.pool.mu.Unlock()
		r.pool.refill()
		r.log.Info("sandbox runtime: an issue adopted a warm pod", "issue", l.spec.Issue, "sandbox", labelled.Name, "claim", l.spec.Claim)
		l.name = labelled.Name
		return release, nil
	}
	return nil, nil
}

// unreserve gives back a warm pod a launch reserved and did not adopt.
func (p *warmPool) unreserve(name string) {
	p.mu.Lock()
	delete(p.reserved, name)
	p.mu.Unlock()
}

// settleRefusedAdoption settles the warm pod a launch adopted where the launch failed before it ran there: it labels
// the warm pod with the tree its issue is in. A failed label follows ensureSandbox's rule, which the issue's next
// launch keeps too: a label the API server refuses deletes the warm pod, as no launch can use it; a label that did not
// land keeps it, and the issue's next launch labels it and runs there, or the orphan sweep deletes it
// (settleStrandedGuest). A warm pod whose issue is in no tree, or whose issue's tree could not be read, is deleted:
// no role ran in it, so it holds no data of the issue.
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
		if !patchRefused(err) {
			r.log.Warn("sandbox runtime: the label of a warm pod whose adopting launch was refused did not land; the issue's next launch labels it, or the orphan sweep deletes it",
				"sandbox", guest.Name, "uid", guest.UID, "issue", l.spec.Issue, "tree", home, "refused", refused, "err", err)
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
// beside the Sandbox the launch went on to, and a label would keep an empty Sandbox there for a later launch. The
// delete is asked for at the warm pod's uid and version and not waited out, as the sweep's other deletes are not: the
// sweep handles Sandboxes one after another, so a warm pod the API server is slow to delete would hold back every
// Sandbox after it, and the sweep's end, up to the boot timeout. The sweep's list skips a warm pod being deleted.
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
	if err := r.requestSandboxDelete(ctx, current); err != nil {
		return fmt.Errorf("reconcile orphans: delete the warm pod %s that issue %s adopted and no launch labelled: %w", name, issue, err)
	}
	r.forgetAdoption(issue, current.GetUID())
	r.log.Info("sandbox runtime: asked for the delete of a warm pod its issue adopted, which no launch labelled", "sandbox", name, "uid", current.GetUID(),
		"issue", issue)
	return nil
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

// labelGuest labels the warm pod guest for issue: its Sandbox and pod template in one patch,
// fenced to the object the store read, then its running pod. It answers the Sandbox as the patch
// left it. A Sandbox changed since the read refuses the patch, which the caller reads as a warm pod
// another writer took.
func (r *Runtime) labelGuest(ctx context.Context, guest *sandbox, issue string) (*sandbox, error) {
	pod := r.storedPod(guest.Name)
	if !ownedBy(pod, guest.UID) {
		return nil, fmt.Errorf("warm pod %s has no pod of its own", guest.Name)
	}
	patching, cancel := call(ctx)
	defer cancel()
	labelled, err := r.patch(patching, guest, adoptionLabelOps(guest.ResourceVersion, issue)...)
	if err != nil {
		return nil, fmt.Errorf("label warm pod %s for %s: %w", guest.Name, issue, err)
	}
	if err := r.labelGuestPod(patching, pod, issue); err != nil {
		return nil, err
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

// completeAdoption is what every launch into the live pod of an adopted warm pod does before it
// waits for its role's launcher: the issue's label on the pod, where the adoption that labelled
// the Sandbox did not land it; the pod's provisioning Secret and every role's Secret, as a launch
// that makes an issue pod writes them (issuePod.provision, writeLauncherSecrets), bound to the pod,
// where they are not yet; the gateway-class mark the issue's record asks for on the warm pod's
// template, which Agent Sandbox copies onto the pod, as a launch that builds its pod settles it
// (settleLaunchMark), since a warm pod is built before any issue's record is read; and then the
// adoption sent to the pod's pool launcher with the secrets as they stand (pushAdoption), which
// the launcher answers once its workspace is provisioned. The launcher writes nothing of another
// issue's (warm pods are adopted once), so each launch sends it again freely: that is how a role's
// gh files reach the pod after the launch rewrote its Secret.
func (r *Runtime) completeAdoption(ctx context.Context, l *launch, s *sandbox, pod *corev1.Pod) error {
	if pod.Labels[labelIssue] != labelValue(l.spec.Issue) {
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
	if unbound != "" {
		if err := l.kind.provision(ctx, r, l, s); err != nil {
			return err
		}
		if err := r.recordAdoption(ctx, s, *l); err != nil {
			return err
		}
		if err := r.writeLauncherSecrets(ctx, s, l); err != nil {
			return fmt.Errorf("write its launcher secrets: %w", err)
		}
		if err := r.bindLauncherSecrets(ctx, s, l.roles, string(pod.UID)); err != nil {
			return fmt.Errorf("bind its role launchers to the warm pod: %w", err)
		}
	}
	if _, _, err := r.settleLaunchMark(ctx, *l, s); err != nil {
		return fmt.Errorf("settle its gateway-class mark: %w", err)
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
	boot, err := r.adoptionSecret(ctx, s.Name, s.UID, secretName(s.Name))
	if err != nil {
		return shimwire.LauncherAdopt{}, err
	}
	var record adoptionRecord
	if err := json.Unmarshal([]byte(boot.Annotations[adoptionRecordAnnotation]), &record); err != nil {
		return shimwire.LauncherAdopt{}, fmt.Errorf("read the adoption record of %s: %w", s.Name, err)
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
		var dirs []string
		for key := range secret.Data {
			if dir, ok := GitHubHostsDir(key); ok {
				dirs = append(dirs, dir)
			}
		}
		slices.Sort(dirs)
		frame.Roles[string(role)] = shimwire.LauncherAdoptRole{
			LauncherToken: string(secret.Data[LauncherTokenFile]), GH: secretGitHubFiles(secret, ghItemsOf(dirs)),
		}
	}
	return frame, nil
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
	frame, err := r.adoptionFrame(ctx, s, pod)
	if err != nil {
		return err
	}
	session := r.pool.session(s.Name, string(pod.UID))
	if session == nil {
		return fmt.Errorf("warm pod %s's pool launcher is not connected from its pod %s", s.Name, pod.UID)
	}
	result, err := session.adopt(ctx, frame)
	if err != nil {
		return fmt.Errorf("adopt warm pod %s: %w", s.Name, err)
	}
	if !result.OK {
		return fmt.Errorf("warm pod %s's launcher refused its adoption for %s: %s", s.Name, frame.Issue, result.Error)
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
		if err != nil || s == nil || s.Labels[labelIssue] == "" {
			continue
		}
		pod := r.storedPod(s.Name)
		if !ownedBy(pod, s.UID) || string(pod.UID) != session.podUID {
			continue
		}
		frame, err := r.adoptionFrame(ctx, s, pod)
		if err != nil {
			r.log.Warn("sandbox runtime: an adopted warm pod's secrets could not be read for its launcher", "sandbox", s.Name, "err", err)
			continue
		}
		digest, err := frameDigest(frame)
		if err != nil || session.tookDigest(digest) {
			continue
		}
		sending, cancel := context.WithTimeout(ctx, apiTimeout)
		result, err := session.adopt(sending, frame)
		cancel()
		switch {
		case err != nil:
			r.log.Warn("sandbox runtime: an adopted warm pod's launcher was not sent its refreshed secrets", "sandbox", s.Name, "err", err)
		case !result.OK:
			r.log.Warn("sandbox runtime: an adopted warm pod's launcher refused its refreshed secrets", "sandbox", s.Name, "reason", result.Error)
		}
	}
	r.refreshSlotGitHub(ctx)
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
		err := commit(func() error { return r.pushSlotGitHub(sending, pod, session) })
		cancel()
		if err != nil && !errors.Is(err, errSlotLaunching) {
			r.log.Warn("sandbox runtime: the running slot did not receive its refreshed credentials", "sandbox", pod.Name, "slot", slot, "err", err)
		}
	}
}

func (r *Runtime) pushSlotGitHub(ctx context.Context, pod *corev1.Pod, session *launcherconn.Session) error {
	agent, _ := session.Token.Slot()
	slot := launcherOf(agent)
	owner := metav1.GetControllerOf(pod)
	if owner == nil {
		return fmt.Errorf("pod %s has no owning Sandbox", pod.Name)
	}
	name := roleSecretName(pod.Name, slot)
	secret, err := r.adoptionSecret(ctx, pod.Name, owner.UID, name)
	if err != nil {
		return err
	}
	projected, _ := ghProjectionOf(pod, slot)
	frame := shimwire.LauncherRefreshGitHub{ID: rand.Text(), GH: secretGitHubFiles(secret, ghItemsOf(projected.dirs))}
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
	pool   *warmPool
	name   string
	podUID string
	id     string

	mu      sync.Mutex
	conn    net.Conn
	write   *shimwire.Writer
	waiters map[string]chan shimwire.LauncherAdoptResult
	closed  bool
	// took is the digest of the last adoption the launcher answered OK on this connection.
	took [sha256.Size]byte
	// sending serializes adoptions on the connection: the launcher answers them one at a time.
	sending sync.Mutex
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
	closed := session.closed
	session.mu.Unlock()
	if closed {
		return nil
	}
	return session
}

// accept registers a pool launcher's authenticated connection from the warm pod name; the newest
// replaces any earlier one, which is closed so its waiters fail.
func (p *warmPool) accept(name string, hello shimwire.LauncherHello) *poolSession {
	session := &poolSession{pool: p, name: name, podUID: hello.PodUID, id: hello.LauncherID, waiters: map[string]chan shimwire.LauncherAdoptResult{}}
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

// adopt sends frame under a fresh id and waits for the launcher's answer, until ctx ends or the
// connection does.
func (s *poolSession) adopt(ctx context.Context, frame shimwire.LauncherAdopt) (shimwire.LauncherAdoptResult, error) {
	s.sending.Lock()
	defer s.sending.Unlock()
	id, err := launcherToken()
	if err != nil {
		return shimwire.LauncherAdoptResult{}, err
	}
	frame.ID = id[:16]
	digest, err := frameDigest(frame)
	if err != nil {
		return shimwire.LauncherAdoptResult{}, err
	}
	waiter := make(chan shimwire.LauncherAdoptResult, 1)
	s.mu.Lock()
	if s.closed || s.write == nil {
		s.mu.Unlock()
		return shimwire.LauncherAdoptResult{}, errors.New("the pool launcher's connection is closed")
	}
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
			s.mu.Lock()
			s.took = digest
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
