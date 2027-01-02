package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const gitHubRefreshInterval = time.Minute

func (r *Runtime) refreshGitHubCredentialsEvery(ctx context.Context, tick clock.Timer, interval time.Duration) {
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C():
			r.refreshGitHubCredentials(ctx)
			r.refreshCacheTokens(ctx)
			r.readCacheHealth(ctx)
			r.pushAdoptions(ctx)
			tick.Reset(interval)
		}
	}
}

func (r *Runtime) refreshGitHubCredentials(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, runtime.CredentialRefreshCaller)
	bundles := r.newGitHubBundles()
	mints := map[string]string{}
	provisioning := func(repo ghrepo.Repository) string {
		key := strings.ToLower(repo.String())
		if token, asked := mints[key]; asked {
			return token
		}
		minting, cancel := call(ctx)
		token, err := r.tokens.Token(minting, repo)
		cancel()
		if err != nil {
			r.log.Warn("sandbox runtime: provisioning token mint failed", "repo", repo.String(), "err", err)
			token = ""
		}
		mints[key] = token
		return token
	}
	cacheReads := map[string]string{}
	secrets := r.kube.CoreV1().Secrets(r.namespace)
	readCacheToken := func(repo ghrepo.Repository, cache, bootToken string) string {
		if token, read := cacheReads[cache]; read && (token == "" || token == bootToken) {
			return token
		}
		reading, cancel := call(ctx)
		secret, err := secrets.Get(reading, cacheSecretName(cache), metav1.GetOptions{})
		cancel()
		var token string
		switch {
		case err == nil:
			if bearer := secret.Data[cacheTokenKey]; cacheBearerShape.Match(bearer) {
				token = string(bearer)
			} else {
				err = errors.New("the token is not 64 lowercase hex characters")
			}
		case fault.Kubernetes(fault.KubeSecretGet, err).Class == fault.Gone:
			err = nil
		}
		if err != nil {
			r.log.Warn("sandbox runtime: repository cache token read failed", "repo", repo.String(), "cache", cache, "err", err)
		}
		cacheReads[cache] = token
		return token
	}
	var gitCacheCAOf []byte
	gitCacheRead, gitCacheLogged := false, false
	readGitCacheCA := func(boot *corev1.Secret) cacheCredentials {
		if gitCacheRead && (len(gitCacheCAOf) == 0 || bytes.Equal(boot.Data[gitCacheCASecretKey], gitCacheCAOf)) {
			return cacheCredentials{ca: gitCacheCAOf}
		}
		gitCacheRead = true
		ca, err := r.gitCacheCA(ctx)
		if err != nil && !gitCacheLogged {
			gitCacheLogged = true
			r.log.Warn("sandbox runtime: git cache CA read failed; pods on the git cache keep the CA their Secret holds", "err", err)
		}
		gitCacheCAOf = ca
		return cacheCredentials{ca: ca}
	}
	pods := r.pods.GetStore().List()
	var issues []string
	for _, obj := range pods {
		pod := obj.(*corev1.Pod)
		if !refreshable(pod) {
			continue
		}
		if issue, provisioned := podIssue(pod); provisioned {
			issues = append(issues, issue)
		}
	}
	slices.Sort(issues)
	holders, holdersErr := r.slotHolders(ctx, slices.Compact(issues))
	if holdersErr != nil {
		r.log.Warn("sandbox runtime: github credential refresh cannot read the stored claims; issue pods keep their tokens until the next tick", "err", holdersErr)
	}
	for _, obj := range pods {
		pod := obj.(*corev1.Pod)
		if !refreshable(pod) {
			continue
		}
		kind, err := podKindOf(pod.Labels)
		if err != nil {
			continue
		}
		owner := metav1.GetControllerOf(pod)
		if owner == nil {
			continue
		}
		rotate := func(v *corev1.Secret) error {
			if _, isIssue := kind.(issuePod); isIssue {
				issue, ok := podIssue(pod)
				if !ok {
					return runtime.ErrSiblingInUse
				}
				if err := r.checkColdRefresh(ctx, pod, owner.UID, issue); err != nil {
					return err
				}
			}
			if err := r.releaseHolds("refresh pod credentials"); err != nil {
				return err
			}
			_, err := secrets.Update(ctx, v, metav1.UpdateOptions{})
			return err
		}
		if strings.HasPrefix(pod.Name, poolNamePrefix) {
			reading, cancel := call(ctx)
			s, err := r.readSandbox(reading, pod.Name)
			cancel()
			if err != nil || s == nil || s.UID != owner.UID || s.rebuildingGuest() || firstAdoption(s) {
				continue
			}
			rotate = r.guestRefresh(ctx, s, pod)
			if rotate == nil {
				continue
			}
		}
		repo, named := fetchRepository(pod)
		configuredRoles := kind.roles(r.issueRoles)
		for _, role := range builtRoles(pod.Spec) {
			if holdersErr != nil && role != claim.RoleController {
				continue
			}
			slot := slotOf(role)
			if _, runs := holders[slotKey{sandbox: pod.Name, slot: slot}]; !runs && !slices.Contains(configuredRoles, role) {
				continue
			}
			r.refreshGitHubCredential(ctx, pod, owner.UID, rotate, slot, holders, repo, bundles)
		}
		if _, issue := kind.(issuePod); !issue || !named {
			continue
		}
		lease := provisioning(repo)
		if gitCacheOf(pod.Spec) != "" {
			r.refreshProvisioningToken(ctx, pod, owner.UID, rotate, repo, lease, "", readGitCacheCA)
			continue
		}
		cache := CacheSandboxName(r.project, repo)
		r.refreshProvisioningToken(ctx, pod, owner.UID, rotate, repo, lease, cache, func(boot *corev1.Secret) cacheCredentials {
			return cacheCredentials{token: readCacheToken(repo, cache, string(boot.Data[cacheTokenKey]))}
		})
	}
}

func refreshable(pod *corev1.Pod) bool {
	phase := pod.Status.Phase
	return (phase == corev1.PodPending || phase == corev1.PodRunning) && pod.DeletionTimestamp == nil
}

type cacheCredentials struct {
	token string
	ca    []byte
}

func (r *Runtime) refreshProvisioningToken(ctx context.Context, pod *corev1.Pod, uid types.UID, rotate func(*corev1.Secret) error, repo ghrepo.Repository, lease, cache string, readCache func(boot *corev1.Secret) cacheCredentials) {
	name := secretName(pod.Name)
	failed := func(err error) {
		r.log.Warn("sandbox runtime: provisioning token refresh failed", "sandbox", pod.Name, "repo", repo.String(), "err", err)
	}
	secrets := r.kube.CoreV1().Secrets(r.namespace)
	for retried := false; ; retried = true {
		secret, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			failed(err)
			return
		}
		if !ownedBySandbox(secret.OwnerReferences, uid) {
			return
		}
		bootToken := string(secret.Data[cacheTokenKey])
		held := readCache(secret)
		leaseChanged := lease != "" && string(secret.Data[provisionTokenKey]) != lease
		cacheChanged := held.token != "" && bootToken != held.token
		caChanged := cache == "" && len(held.ca) > 0 && !bytes.Equal(secret.Data[gitCacheCASecretKey], held.ca)
		if !leaseChanged && !cacheChanged && !caChanged {
			return
		}
		if secret.Data == nil {
			secret.Data = map[string][]byte{}
		}
		if leaseChanged {
			secret.Data[provisionTokenKey] = []byte(lease)
		}
		if cacheChanged {
			secret.Data[cacheTokenKey] = []byte(held.token)
		}
		if caChanged {
			secret.Data[gitCacheCASecretKey] = held.ca
		}
		err = rotate(secret)
		if err == nil {
			if leaseChanged {
				r.log.Info("sandbox runtime: provisioning token refreshed", "sandbox", pod.Name, "repo", repo.String())
			}
			if cacheChanged {
				r.log.Info("sandbox runtime: repository cache token refreshed", "sandbox", pod.Name, "repo", repo.String(), "cache", cache)
			}
			if caChanged {
				r.log.Info("sandbox runtime: git cache CA refreshed", "sandbox", pod.Name, "repo", repo.String(), "configmap", gitCacheClientConfigMap)
			}
			return
		}
		if !fault.Kubernetes(fault.KubeSecretUpdate, err).RecognizedTransient() || retried {
			failed(err)
			return
		}
	}
}

func (r *Runtime) refreshGitHubCredential(ctx context.Context, pod *corev1.Pod, uid types.UID, rotate func(*corev1.Secret) error, slot claim.Agent, holders map[slotKey]slotHolder, repo ghrepo.Repository, bundles *appauth.Bundles) {
	key := slotKey{sandbox: pod.Name, slot: slot}
	commit := r.slotRefresh(key)
	if commit == nil {
		return
	}
	judge := func(secret *corev1.Secret) claim.Role {
		return r.slotAppRole(holders, pod.Name, slot, secret.Annotations[launchedRoleAnnotation])
	}
	_, role, err := r.writeSlotCredential(ctx, pod, uid, slot, repo, bundles, slotWrite{
		role: judge, commit: commit, holder: holders[key], rotate: rotate,
	})
	if err != nil && !errors.Is(err, errSecretNotOwned) && !errors.Is(err, errSlotLaunching) && !errors.Is(err, appauth.ErrRoleNotDefined) {
		r.log.Warn("sandbox runtime: github credential refresh failed", "sandbox", pod.Name, "slot", slot, "role", role, "err", err)
	}
}

func (r *Runtime) slotRefresh(key slotKey) func(func() error) error {
	r.launchedMu.Lock()
	fence := r.slotFences[key]
	var version uint64
	inFlight := fence != nil && fence.launches > 0
	if fence != nil {
		version = fence.version
	}
	r.launchedMu.Unlock()
	if inFlight {
		return nil
	}
	return func(update func() error) error {
		return r.refreshUpdate(key, fence, version, update)
	}
}

var (
	errSecretNotOwned = errors.New("the slot's Secret is another Sandbox's")
	errSlotLaunching  = errors.New("a launch into the slot is in flight or overtook the refresh")
)

func (r *Runtime) namesApp(ctx context.Context, issue string, role claim.Role) (bool, error) {
	_, err := r.roleApps.Of(ctx, issue, role)
	if errors.Is(err, appauth.ErrRoleNotDefined) {
		return false, nil
	}
	return err == nil, err
}

type slotFence struct {
	launches  int
	version   uint64
	updating  chan struct{}
	forgotten bool
	delivery  slotGitHubDelivery
}

type slotGitHubDelivery struct {
	podUID, launcherID string
	digests            map[string]string
}

func (r *Runtime) rememberSlotGitHub(key slotKey, session *launcherconn.Session, digests map[string]string) {
	r.launchedMu.Lock()
	defer r.launchedMu.Unlock()
	if fence := r.slotFences[key]; fence != nil {
		fence.delivery = slotGitHubDelivery{podUID: session.PodUID, launcherID: session.ID(), digests: digests}
	}
}

func (r *Runtime) slotGitHubDelivered(key slotKey, session *launcherconn.Session, digests map[string]string) bool {
	r.launchedMu.Lock()
	defer r.launchedMu.Unlock()
	fence := r.slotFences[key]
	return fence != nil && !fence.forgotten && session.ID() != "" &&
		fence.delivery.podUID == session.PodUID && fence.delivery.launcherID == session.ID() &&
		maps.Equal(fence.delivery.digests, digests)
}

func (r *Runtime) markSlotLaunch(ctx context.Context, key slotKey) (func(), error) {
	r.launchedMu.Lock()
	fence := r.slotFences[key]
	if fence == nil {
		fence = &slotFence{}
		r.slotFences[key] = fence
	}
	fence.launches++
	fence.version++
	updating := fence.updating
	r.launchedMu.Unlock()
	unmark := func() { r.endSlotLaunch(key) }
	if updating != nil {
		select {
		case <-updating:
		case <-ctx.Done():
			unmark()
			return nil, ctx.Err()
		}
	}
	return unmark, nil
}

func (r *Runtime) endSlotLaunch(key slotKey) {
	r.launchedMu.Lock()
	defer r.launchedMu.Unlock()
	fence := r.slotFences[key]
	fence.launches--
	r.dropIdleSlotFence(key, fence)
}

func (r *Runtime) forgetSlot(key slotKey) {
	r.launchedMu.Lock()
	defer r.launchedMu.Unlock()
	if fence := r.slotFences[key]; fence != nil {
		fence.forgotten = true
		r.dropIdleSlotFence(key, fence)
	}
}

func (r *Runtime) dropIdleSlotFence(key slotKey, fence *slotFence) {
	if fence.launches == 0 && fence.updating == nil && (fence.forgotten || fence.version == 0 && len(fence.delivery.digests) == 0) {
		delete(r.slotFences, key)
	}
}

func (r *Runtime) refreshUpdate(key slotKey, observed *slotFence, version uint64, update func() error) error {
	r.launchedMu.Lock()
	fence := r.slotFences[key]
	if fence != observed || (fence != nil &&
		(fence.launches > 0 || fence.version != version || fence.updating != nil || fence.forgotten)) {
		r.launchedMu.Unlock()
		return errSlotLaunching
	}
	if fence == nil {
		fence = &slotFence{}
		r.slotFences[key] = fence
	}
	done := make(chan struct{})
	fence.updating = done
	r.launchedMu.Unlock()
	defer func() {
		r.launchedMu.Lock()
		fence.updating = nil
		r.dropIdleSlotFence(key, fence)
		close(done)
		r.launchedMu.Unlock()
	}()
	return update()
}

type slotCredential struct {
	owner, proofOwner, token, app string
	changed                       bool
	owners                        []string
	staged                        *corev1.Secret
	update                        bool
}

type slotWrite struct {
	recipient  *launcherconn.Session
	rotate     func(*corev1.Secret) error
	stage      bool
	role       func(*corev1.Secret) claim.Role
	holder     slotHolder
	outside    bool
	launched   *slotHolder
	repository *taskSlotRepository
	commit     func(update func() error) error
}

type taskSlotRepository struct {
	Repository     string                      `json:"repository"`
	Role           appauth.RepositoryLeaseRole `json:"role"`
	SameRepository bool                        `json:"same_repository,omitempty"`
}

func (write slotWrite) repositoryCredential(secret *corev1.Secret) (*taskSlotRepository, error) {
	if write.launched != nil {
		return write.repository, nil
	}
	_, recorded, _ := strings.Cut(secret.Annotations[launchedRoleAnnotation], "\n")
	if recorded == "" {
		return nil, nil
	}
	var scope taskSlotRepository
	if err := json.Unmarshal([]byte(recorded), &scope); err != nil {
		return nil, fmt.Errorf("read the task's repository credential scope in %s: %w", secret.Name, err)
	}
	return &scope, nil
}

func (r *Runtime) taskSlotBundle(ctx context.Context, scope *taskSlotRepository) (ghconfig.Bundle, ghrepo.Repository, error) {
	repo, err := ghrepo.Parse("the task's credential repository", scope.Repository)
	if err != nil {
		return ghconfig.Bundle{}, repo, err
	}
	if r.githubRepositoryCredential == nil {
		return ghconfig.Bundle{}, repo, fmt.Errorf("%w: no repository-only GitHub credential source for %s", appauth.ErrNarrowingRefused, repo)
	}
	bundle, err := r.githubRepositoryCredential(ctx, scope.Role, repo)
	if err == nil {
		err = bundle.Validate()
	}
	if err == nil && len(bundle.Dirs) != 1 {
		err = fmt.Errorf("%w: the task's credential bundle for %s contains more than one account", appauth.ErrNarrowingRefused, repo)
	}
	return bundle, repo, err
}

func taskSlotLayout(projected ghProjection, secret *corev1.Secret, bundle ghconfig.Bundle, repo ghrepo.Repository) map[string]ghconfig.Rendered {
	served := servedLayout(projected, repo, bundle)
	for _, dir := range projected.dirs {
		if _, held := served[dir]; !held {
			served[dir] = ghconfig.Rendered{}
		}
	}
	for key := range secret.Data {
		if dir, named := GitHubHostsDir(key); named {
			if _, held := served[dir]; !held {
				served[dir] = ghconfig.Rendered{}
			}
		}
	}
	return served
}

const launchedRoleAnnotation = "legion.dev/launched-role"

func (r *Runtime) outsideSlotLease(ctx context.Context, pod *corev1.Pod, secret *corev1.Secret, podRepo ghrepo.Repository, bundles *appauth.Bundles, write slotWrite, scope *taskSlotRepository) (*appauth.OutsideTaskLease, error) {
	loc := write.holder.locator
	required := scope != nil || loc != nil && loc.OutsideTask
	if loc == nil || loc.Sandbox == nil || loc.Sandbox.PodUID != string(pod.UID) || loc.Sandbox.Generation != write.holder.generation {
		if required {
			return nil, errors.New("the outside task's slot has no exact current process")
		}
		return nil, nil
	}
	generation, _, ok := readLaunched(secret.Annotations[launchedRoleAnnotation])
	if required && (!ok || generation != write.holder.generation) {
		return nil, errors.New("the outside task's credential generation differs from its slot holder")
	}
	original, err := bundles.ReadOutsideTask(ctx, *loc)
	if err != nil {
		return nil, err
	}
	if original == nil {
		if required {
			return nil, errors.New("the outside task's slot has no current original credential authority")
		}
		return nil, nil
	}
	if scope == nil || scope.SameRepository {
		if podRepo.IsZero() || !r.renames.Same(podRepo.String(), original.Repository.String()) {
			return nil, errors.New("the outside task's slot is missing its repository-only credential scope")
		}
		return original, nil
	}
	role, err := original.RepositoryRole()
	if err != nil {
		return nil, err
	}
	if !r.renames.Same(scope.Repository, original.Repository.String()) || scope.Role != role {
		return nil, errors.New("the slot's scoped credential differs from the original task's authority")
	}
	return original, nil
}

func launchedRecord(generation uint64, role claim.Role) string {
	return strconv.FormatUint(generation, 10) + "/" + string(role)
}

func readLaunched(record string) (uint64, claim.Role, bool) {
	record, _, _ = strings.Cut(record, "\n")
	at, role, ok := strings.Cut(record, "/")
	if !ok || role == "" {
		return 0, "", false
	}
	generation, err := strconv.ParseUint(at, 10, 64)
	return generation, claim.Role(role), err == nil
}

func (r *Runtime) writeSlotCredential(ctx context.Context, pod *corev1.Pod, uid types.UID, slot claim.Agent, podRepo ghrepo.Repository, bundles *appauth.Bundles, write slotWrite) (slotCredential, claim.Role, error) {
	var role claim.Role
	launcher := launcherOf(slot)
	name := roleSecretName(pod.Name, launcher)
	secrets := r.kube.CoreV1().Secrets(r.namespace)
	for retried := false; ; retried = true {
		repo := podRepo
		secret, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return slotCredential{}, role, err
		}
		if !ownedBySandbox(secret.OwnerReferences, uid) {
			return slotCredential{}, role, errSecretNotOwned
		}
		if write.recipient != nil && !write.recipient.Token.IsController() && !matchesRoleSecret(write.recipient, secret) {
			return slotCredential{}, role, runtime.ErrSiblingInUse
		}
		if write.launched != nil {
			role = write.launched.role
		} else {
			role = write.role(secret)
		}
		recorded, ok := secret.Data[GitHubDefaultKey]
		if !ok {
			return slotCredential{}, role, fmt.Errorf("Secret %s records no %s", name, GitHubDefaultKey)
		}
		owner := string(recorded)
		scope, err := write.repositoryCredential(secret)
		if err != nil {
			return slotCredential{}, role, err
		}
		narrowed := scope != nil && !scope.SameRepository
		if narrowed && owner == "" {
			return slotCredential{}, role, errors.New("the slot has no default GitHub credential to replace with the task's repository credential")
		}
		if owner == "" {
			if launcher != claim.RoleController || write.launched != nil {
				return slotCredential{}, role, nil
			}
			minting, cancel := call(ctx)
			_, err = r.controllerCredential(minting, "")
			cancel()
			if errors.Is(err, runtime.ErrNoGitHubOwner) {
				err = nil
			}
			return slotCredential{}, role, err
		}
		minting, cancel := call(ctx)
		var bundle ghconfig.Bundle
		var original *appauth.OutsideTaskLease
		if write.launched == nil && launcher != claim.RoleController {
			original, err = r.outsideSlotLease(minting, pod, secret, podRepo, bundles, write, scope)
			if err != nil {
				cancel()
				return slotCredential{}, role, err
			}
		}
		if narrowed {
			bundle, repo, err = r.taskSlotBundle(minting, scope)
			owner = bundle.Default
		} else if launcher == claim.RoleController {
			bundle, err = r.controllerCredential(minting, owner)
		} else if original != nil {
			repo = original.Repository
			bundle, err = bundles.OutsideTaskBundle(minting, *original)
		} else {
			bundle, err = bundles.Bundle(minting, secret.Annotations[annotationIssue], role, repo)
		}
		cancel()
		if err != nil {
			return slotCredential{}, role, err
		}
		projected, _ := ghProjectionOf(pod, launcher)
		served := servedLayout(projected, repo, bundle)
		if narrowed {
			if !poolGuestSpec(pod.Spec) && !slices.Contains(projected.dirs, owner) {
				return slotCredential{}, role, fmt.Errorf("the slot cannot project the task's credential directory for %s", owner)
			}
			served = taskSlotLayout(projected, secret, bundle, repo)
		}
		written, ok := served[owner]
		if !ok {
			return slotCredential{}, role, fmt.Errorf("the credential holds no directory for the Secret's default owner %s", owner)
		}
		wrote := slotCredential{owner: owner, proofOwner: owner, app: written.App}
		if previousDefault := string(recorded); narrowed && slices.Contains(projected.dirs, previousDefault) {
			// Watching the old default file fences the Secret's atomic projection when a scoped
			// token previously seen at the source owner's path is still there.
			served[previousDefault] = written
			wrote.proofOwner = previousDefault
		}
		if write.launched != nil {
			wrote.token, err = ghconfig.TokenFromHosts([]byte(written.Hosts))
			if err != nil {
				return slotCredential{}, role, fmt.Errorf("the credential's %s: %w", owner, err)
			}
			if launcher != claim.RoleController {
				guest := poolGuestSpec(pod.Spec)
				for _, name := range bundle.InstallationOwners {
					if (guest || slices.Contains(projected.dirs, name)) && served[name].Hosts == bundle.Dirs[name].Hosts {
						wrote.owners = append(wrote.owners, name)
					}
				}
			}
		}
		_, heldScope, _ := strings.Cut(secret.Annotations[launchedRoleAnnotation], "\n")
		stage := write.stage
		if write.launched != nil {
			for key := range secret.Data {
				dir, ok := GitHubHostsDir(key)
				if !ok {
					continue
				}
				if _, authorized := served[dir]; !authorized {
					served[dir] = ghconfig.Rendered{}
					stage = true
				}
			}
		}
		var changed []string
		for _, dir := range slices.Sorted(maps.Keys(served)) {
			if string(secret.Data[GitHubHostsKey(dir)]) != served[dir].Hosts || string(secret.Data[GitHubConfigKey(dir)]) != served[dir].Config {
				changed = append(changed, dir)
				wrote.changed = wrote.changed || dir == wrote.proofOwner
			}
		}
		pairs := ghconfig.RenderPairs(bundle.Pairs)
		stalePairs := string(secret.Data[GitHubPairsKey]) != pairs
		staleEarlierPods := len(secret.Data[earlierPodsPrepushRepositoriesKey]) != 0
		launchRecord := ""
		if write.launched != nil {
			at, was, named := readLaunched(secret.Annotations[launchedRoleAnnotation])
			record := scope
			if record == nil && write.outside {
				record = &taskSlotRepository{SameRepository: true}
			}
			scopeRecord := ""
			if record != nil {
				encoded, err := json.Marshal(record)
				if err != nil {
					return slotCredential{}, role, err
				}
				scopeRecord = string(encoded)
			}
			if !named || was != write.launched.role || scopeRecord != heldScope ||
				record != nil && at != write.launched.generation {
				launchRecord = launchedRecord(write.launched.generation, write.launched.role)
				if scopeRecord != "" {
					// A reader that knows only generation/role sees an undefined role and
					// leaves the scoped credentials in place.
					launchRecord += "\n" + scopeRecord
				}
			}
		}
		if len(changed) == 0 && !stalePairs && !staleEarlierPods && launchRecord == "" {
			if stage {
				wrote.staged = secret
			}
			return wrote, role, nil
		}
		for _, dir := range changed {
			rendered := served[dir]
			secret.Data[GitHubHostsKey(dir)], secret.Data[GitHubConfigKey(dir)] = []byte(rendered.Hosts), []byte(rendered.Config)
		}
		secret.Data[GitHubPairsKey] = []byte(pairs)
		secret.Data[earlierPodsPrepushRepositoriesKey] = []byte{}
		if launchRecord != "" {
			if secret.Annotations == nil {
				secret.Annotations = map[string]string{}
			}
			secret.Annotations[launchedRoleAnnotation] = launchRecord
		}
		if stage {
			wrote.staged, wrote.update = secret, true
			return wrote, role, nil
		}
		err = write.commit(func() error {
			if original != nil {
				checking, cancel := call(ctx)
				err := bundles.CheckOutsideTask(checking, *write.holder.locator, *original)
				cancel()
				if err != nil {
					return err
				}
			}
			if write.rotate != nil {
				return write.rotate(secret)
			}
			_, err := secrets.Update(ctx, secret, metav1.UpdateOptions{})
			return err
		})
		if err == nil {
			if len(changed) > 0 || stalePairs || staleEarlierPods {
				message := "sandbox runtime: github credential refreshed"
				if write.launched != nil {
					message = "sandbox runtime: a launch wrote its slot's github credential"
				}
				r.log.Info(message, "sandbox", pod.Name, "slot", slot, "role", role, "app", written.App,
					"expiresAt", written.ExpiresAt, "dirs", changed, "renames", stalePairs, "earlierPodsKey", staleEarlierPods)
			}
			return wrote, role, nil
		}
		if !fault.Kubernetes(fault.KubeSecretUpdate, err).RecognizedTransient() || retried {
			return slotCredential{}, role, err
		}
	}
}

func (r *Runtime) launchCredential(ctx context.Context, pod *corev1.Pod, l *launch, session *launcherconn.Session, stage bool, deadline time.Time) (*shimwire.LauncherGitHubCredential, slotCredential, func(), error) {
	spec, slot := l.spec, l.slot()
	release, err := r.markSlotLaunch(ctx, slotKey{sandbox: pod.Name, slot: slot})
	if err != nil {
		return nil, slotCredential{}, func() {}, fmt.Errorf("wait out the refresh of its slot's github credential: %w", err)
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil {
		return nil, slotCredential{}, release, fmt.Errorf("write its slot's github credential: pod %s names no Sandbox that owns it", pod.Name)
	}
	repo, _ := fetchRepository(pod)
	var scope *taskSlotRepository
	if role := spec.TaskRepositoryCredential; role != nil {
		if !session.CredentialWait {
			return nil, slotCredential{}, release, errors.New("the launcher cannot wait for the task's repository credential")
		}
		scope = &taskSlotRepository{
			Repository: spec.Repository.String(),
			Role:       appauth.RepositoryLeaseRole{App: appauth.AppRole(role.App), Profile: role.Profile},
		}
	}
	wrote, _, err := r.writeSlotCredential(ctx, pod, owner.UID, slot, repo, r.newGitHubBundles(), slotWrite{
		launched:   &slotHolder{role: spec.Role, generation: spec.Generation},
		outside:    spec.TaskScope,
		repository: scope,
		commit:     func(update func() error) error { return update() },
		recipient:  session,
		stage:      stage,
	})
	if err != nil {
		return nil, slotCredential{}, release, fmt.Errorf("prepare its slot's github credential: %w", err)
	}
	if scope != nil {
		l.gitHubDefault = wrote.owner
	}
	if wrote.owner == "" || !session.CredentialWait {
		return nil, wrote, release, nil
	}
	if wrote.changed {
		r.log.Info("sandbox runtime: the start waits for its slot's gh files to hold its credential",
			"claim", spec.Claim, "slot", slot, "app", wrote.app, "generation", spec.Generation)
	}
	return &shimwire.LauncherGitHubCredential{
		HostsFile:   wrote.proofOwner + "/" + ghconfig.HostsFile,
		TokenDigest: shimwire.GitHubTokenDigest(wrote.token),
		WaitMs:      int(max(deadline.Sub(r.clock.Now()), time.Millisecond).Milliseconds()),
	}, wrote, release, nil
}

func (r *Runtime) preparedGitHubFiles(pod *corev1.Pod, slot claim.Agent, session *launcherconn.Session, credential *shimwire.LauncherGitHubCredential, held slotCredential, guest, afterStop bool) (*shimwire.LauncherGitHubFiles, error) {
	if credential == nil {
		if held.owner != "" {
			return nil, errors.New("the launcher cannot confirm the slot's GitHub access")
		}
		return nil, nil
	}
	if held.staged == nil {
		return nil, errors.New("the replacement has no GitHub file inventory")
	}
	role := launcherOf(slot)
	layout, _ := ghProjectionOf(pod, role)
	items := layout.items
	var pool *poolSession
	if guest {
		pool = r.pool.session(pod.Name, string(pod.UID))
		if pool == nil {
			return nil, errors.New("the warm pod's pool launcher cannot deliver the replacement's GitHub files")
		}
		items = adoptedGitHubItems(held.staged)
	}
	files := secretGitHubFiles(held.staged, items)
	if len(files) != len(items) || files[credential.HostsFile] == "" {
		return nil, errors.New("the staged Secret does not contain the slot's complete GitHub file inventory")
	}
	digests := shimwire.GitHubFileDigests(files)
	if !session.GitHubFileHandoff {
		key := slotKey{sandbox: pod.Name, slot: slot}
		delivered := layout.shared && r.slotGitHubDelivered(key, session, digests) ||
			pool != nil && pool.gitHubDelivered(role, digests)
		if held.update || !delivered {
			return nil, errors.New("the older launcher cannot verify or receive the changed GitHub files")
		}
		return nil, nil
	}
	credential.AfterStop, credential.FileDigests = afterStop, digests
	credential.DirectDelivery = afterStop && layout.shared
	if credential.DirectDelivery {
		return &shimwire.LauncherGitHubFiles{Files: files}, nil
	}
	return nil, nil
}

func (r *Runtime) controllerDefaultUnserved(ctx context.Context, pod *corev1.Pod, l launch) (bool, error) {
	slot := l.slot()
	if launcherOf(slot) != claim.RoleController || l.gitHubDefault == "" {
		return false, nil
	}
	minting, cancel := call(ctx)
	bundle, err := r.controllerCredential(minting, l.gitHubDefault)
	cancel()
	switch {
	case errors.Is(err, runtime.ErrNoGitHubOwner), errors.Is(err, appauth.ErrDefaultOwnerNotInstalled):
		return true, nil
	case err != nil:
		return false, err
	}
	repo, _ := fetchRepository(pod)
	projected, _ := ghProjectionOf(pod, launcherOf(slot))
	_, served := servedLayout(projected, repo, bundle)[l.gitHubDefault]
	return !served, nil
}

type slotKey struct {
	sandbox string
	slot    claim.Agent
}

type slotHolder struct {
	role       claim.Role
	generation uint64
	locator    *runtime.Locator
}

func (r *Runtime) slotHolders(ctx context.Context, issues []string) (map[slotKey]slotHolder, error) {
	if len(issues) == 0 {
		return map[slotKey]slotHolder{}, nil
	}
	claims, err := r.store.IssuesClaims(ctx, r.project, issues)
	if err != nil {
		return nil, err
	}
	holders := make(map[slotKey]slotHolder, len(claims))
	for _, c := range claims {
		if slot, ok := c.Token.Slot(); ok && c.Role != "" {
			holders[slotKey{sandbox: r.sandboxOf(c.Token), slot: slot}] = slotHolder{role: c.Role, generation: c.Generation, locator: c.Locator}
		}
	}
	return holders, nil
}

func (r *Runtime) slotAppRole(holders map[slotKey]slotHolder, sandbox string, slot claim.Agent, launched string) claim.Role {
	holder, held := holders[slotKey{sandbox: sandbox, slot: slot}]
	if generation, role, ok := readLaunched(launched); ok && (!held || generation >= holder.generation) {
		return role
	}
	if held {
		return holder.role
	}
	return launcherOf(slot)
}

func servedLayout(projected ghProjection, repo ghrepo.Repository, bundle ghconfig.Bundle) map[string]ghconfig.Rendered {
	layout := bundle
	if projected.secret && !projected.pairs {
		layout = bundle.RoutedByOwner(repo)
	}
	served := maps.Clone(layout.Dirs)
	for _, dir := range projected.dirs {
		owner, name, nested := strings.Cut(dir, "/")
		if !nested {
			continue
		}
		routed, _, _ := ghconfig.RouteDir(bundle.Pairs, owner, name)
		if lease, held := bundle.Dirs[routed]; held {
			served[dir] = lease
		}
	}
	return served
}
