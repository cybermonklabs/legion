package sandbox

import (
	"bufio"
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

const (
	labelPool          = "legion.dev/pool"
	poolGuest          = "guest"
	annotationPoolRepo = "legion.dev/pool-repository"
	poolTokenVolume    = "pool-token"
	storeTokenVolume   = "store-token"
	storeTokenSize     = "1Mi"
)

const adoptionRecordAnnotation = "legion.dev/adoption"

const poolIssueIndex = "pool-issue"

const warmPoolInterval = 15 * time.Second

const poolNamePrefix = "pool-"

func poolSecretName(sandbox string) string { return sandbox + "-pool" }

func poolSandboxName(project string, repo ghrepo.Repository, index int) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repo.String())))
	suffix := "-" + hex.EncodeToString(sum[:])[:hashLength] + "-" + strconv.Itoa(index)
	return dnsName(poolNamePrefix+project+"-"+repo.Owner()+"-"+repo.Name(), maxNameLength-len(suffix)) + suffix
}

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

type warmPool struct {
	mu       sync.Mutex
	sessions map[string]*poolSession
	reserved map[string]bool
	adopted  map[string]adoptedGuestRecord
	kick     chan struct{}
}

type adoptedGuestRecord struct {
	name string
	uid  types.UID
}

func newWarmPool() *warmPool {
	return &warmPool{sessions: map[string]*poolSession{}, reserved: map[string]bool{}, adopted: map[string]adoptedGuestRecord{}, kick: make(chan struct{}, 1)}
}

func (p *warmPool) refill() {
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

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

func (r *Runtime) sandboxOf(token claim.Token) string {
	if issue, ok := token.Issue(); ok {
		if guest, adopted := r.adoptedGuest(labelValue(issue)); adopted {
			return guest
		}
	}
	return SandboxName(token)
}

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

func (r *Runtime) guestLaunch(repo ghrepo.Repository, name string) launch {
	v := r.sandboxConfig.Virtual
	return launch{
		spec: runtime.SpawnSpec{Repository: repo}, name: name, kind: issuePod{},
		microVM: r.sandboxConfig.MicroVM, virtual: v, roles: issuePod{}.roles(r.issueRoles),
		gitCacheURL: gitCacheRepository(v.GitCache, repo), gh: r.tools.GH, pool: true,
	}
}

func (r *Runtime) guestManifest(repo ghrepo.Repository, name string) sandbox {
	l := r.guestLaunch(repo, name)
	return sandbox{
		TypeMeta: metav1.TypeMeta{APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: r.namespace, Labels: r.labels(l),
			Annotations: map[string]string{annotationPoolRepo: repo.String()}},
		Spec: sandboxSpec{PodTemplate: r.podTemplate(l), OperatingMode: modeSuspended},
	}
}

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

const maxPoolIndex = 1000

func (r *Runtime) guestEnded(s *sandbox) bool {
	pod := r.storedPod(s.Name)
	return ownedBy(pod, s.UID) && terminal(pod)
}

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
	if _, err := r.mergePatch(creating, s, modeRunning, map[string]*string{}); err != nil {
		return fmt.Errorf("start warm pod %s: %w", name, err)
	}
	r.log.Info("sandbox runtime: made a warm pod", "sandbox", name, "repo", repo.String())
	return nil
}

func (r *Runtime) adopts(l launch) bool {
	_, issue := l.kind.(issuePod)
	return issue && l.virtual != nil && l.microVM != nil && !l.keepsVolume() && r.warmPoolSize(l.spec.Repository) > 0 &&
		len(l.spec.Issue) <= maxNameLength && l.name == SandboxName(l.spec.Claim) &&
		slices.Equal(l.roles, issuePod{}.roles(r.issueRoles))
}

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
		if r.pool.session(s.Name, string(pod.UID)) == nil {
			continue
		}
		ready = append(ready, s)
	}
	return ready
}

func (r *Runtime) adoptGuest(ctx context.Context, l *launch) (func(), error) {
	if !r.adopts(*l) {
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

func (p *warmPool) unreserve(name string) {
	p.mu.Lock()
	delete(p.reserved, name)
	p.mu.Unlock()
}

func adoptionLabelOps(resourceVersion, issue string) []jsonPatchOp {
	return []jsonPatchOp{
		{Op: "test", Path: "/metadata/resourceVersion", Value: resourceVersion},
		{Op: "add", Path: labelPatchPath(labelIssue), Value: labelValue(issue)},
		{Op: "add", Path: "/spec/podTemplate/metadata/labels/" + labelPatchEscape.Replace(labelIssue), Value: labelValue(issue)},
	}
}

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
	labelled, err := r.patch(patching, guest, adoptionLabelOps(guest.ResourceVersion, issue)...)
	if err != nil {
		return nil, fmt.Errorf("label warm pod %s for %s: %w", guest.Name, issue, err)
	}
	if err := r.labelGuestPod(patching, pod, issue); err != nil {
		return nil, err
	}
	return labelled, nil
}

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

type adoptionRecord struct {
	Issue         string   `json:"issue"`
	Repo          string   `json:"repo"`
	DefaultBranch string   `json:"defaultBranch"`
	Workspace     string   `json:"workspace"`
	InitArgv      []string `json:"initArgv"`
	InitEnv       []string `json:"initEnv"`
}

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

const (
	poolStoreTokenDir = RolesDir + "/" + launcher.StoreTokenDirName
	poolInitTempDir   = RolesDir + "/" + launcher.WorkspaceInitTempDirName
)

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

func (r *Runtime) adoptionFrame(ctx context.Context, s *sandbox, pod *corev1.Pod) (shimwire.LauncherAdopt, error) {
	secrets := r.kube.CoreV1().Secrets(r.namespace)
	read := func(name string) (*corev1.Secret, error) {
		reading, cancel := call(ctx)
		defer cancel()
		secret, err := secrets.Get(reading, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		if !ownedBySandbox(secret.OwnerReferences, s.UID) {
			return nil, fmt.Errorf("read %s: it is not owned by Sandbox %s", name, s.Name)
		}
		return secret, nil
	}
	boot, err := read(secretName(s.Name))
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
		secret, err := read(roleSecretName(s.Name, role))
		if err != nil {
			return shimwire.LauncherAdopt{}, err
		}
		files := shimwire.LauncherAdoptRole{LauncherToken: string(secret.Data[LauncherTokenFile]), GH: map[string]string{}}
		var dirs []string
		for key := range secret.Data {
			if dir, ok := GitHubHostsDir(key); ok {
				dirs = append(dirs, dir)
			}
		}
		slices.Sort(dirs)
		for _, item := range ghItemsOf(dirs) {
			if value, ok := secret.Data[item.Key]; ok {
				files.GH[item.Path] = string(value)
			}
		}
		frame.Roles[string(role)] = files
	}
	return frame, nil
}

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
}

func frameDigest(frame shimwire.LauncherAdopt) ([sha256.Size]byte, error) {
	frame.ID = ""
	encoded, err := json.Marshal(frame)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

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
	took    [sha256.Size]byte
	sending sync.Mutex
}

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

func (s *poolSession) tookDigest(digest [sha256.Size]byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.took == digest
}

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

func poolIssueIndexers() cache.Indexers {
	return cache.Indexers{poolIssueIndex: poolIssueKeys}
}
