package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// gitHubRefreshInterval is how often refreshGitHubCredentials walks the pod store unless the
// runtime's Options set another (Options.GitHubRefreshInterval). The token source the daemon's
// bundles are built over (Options.GitHubBundles, an appauth.Manager) holds each App's lease and
// re-mints it as the lease nears its expiry, so most ticks render the hosts.yml the Secret
// already holds and write nothing; a minute keeps the time a role's gh runs on a token the
// daemon has already replaced short against an installation token's hour, at one Secret read per
// live role.
const gitHubRefreshInterval = time.Minute

// refreshGitHubCredentialsEvery runs refreshGitHubCredentials, then refreshCacheTokens, then
// readCacheHealth, every interval until ctx ends: the informers' lifetime (start), so the walk never
// reads a store nothing feeds. The walk uses the cache Secrets as they stand before that tick's
// cache refresh.
func (r *Runtime) refreshGitHubCredentialsEvery(ctx context.Context, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			r.refreshGitHubCredentials(ctx)
			r.refreshCacheTokens(ctx)
			r.readCacheHealth(ctx)
		}
	}
}

// refreshGitHubCredentials brings each live pod's slot Secrets to the current render of their
// GitHub credentials. A valid launch record supplies the role unless the stored claim is
// newer. Otherwise the slot uses the stored claim's role, or its own name if there is no
// stored holder (slotAppRole). A slot whose role names no App on the issue its Secret records
// (appauth.RoleApps.Of: a role that neither Legion, the deployment nor that issue's plan
// defines) keeps its last credential.
// The kubelet rewrites the gh files each container projects (GHConfigDir) once its Secret changes.
// The walk covers Pending and Running pods of this project that are not being deleted. It skips
// repository cache pods (refreshCacheTokens) and Secrets another Sandbox owns.
// A pod waiting to be scheduled starts its launchers from the Secret as it is then.
// The walk logs a missing default, a failed render, or a render missing the default directory.
// A Secret with an empty default belongs to a controller whose project had no GitHub owner at
// launch. It has nothing to refresh until its next pod. A conflicting write retries once on a
// fresh read.
// A refresh leaves the launcher token, annotations, default, and any keys no longer in the
// render unchanged. It never deletes a key the running pod's fixed projection may still name.
// Every live issue pod's provisioning
// Secret is brought to the implement App's current lease for the pod's own repository too
// (refreshProvisioningToken), whatever workspace-init has already done: the kubelet runs a pod's
// init containers afresh whenever it rebuilds the pod's sandbox, at any point in the pod's life (a
// relaunch that replaces the pod provisions it anew instead), and workspace-init re-reads the
// token's file before every transfer, so a pod left on its boot token, aged past the hour GitHub
// gives an installation token, could not fetch its repository again. The same Secret follows the
// repository cache's bearer token in either init layout, so a pod that starts again without a
// launch can fetch from a cache whose token changed. The walk reads the cache's own Secret, which
// the cache authorizes requests against, not cacheBearer, the runtime's last remembered copy.
// It mints the lease once per repository per tick and reads the cache Secret after the first
// boot Secret for that repository. If the latest cache read yielded a usable token and a pod's
// boot Secret holds a different one, the walk reads the cache Secret again: a launch may have
// written a newer token. When a cache token changes, each later pod that still holds the old
// one costs one more cache read. The repository is the one the pod's workspace-init names, as
// the walk listed the pod (fetchRepository), and the boot Secret records none: a launch that
// moves the pod's Sandbox to another repository while a tick runs can have that tick write the
// old repository's lease and cache token into the new boot Secret, and the next tick writes
// both keys for the new repository.
// A failed mint or an unreadable or malformed cache token is logged once per repository per
// tick, and a missing cache Secret is skipped in silence.
// Each available token is written independently of the other. The gh bundles are built once per
// App role and repository of the tick, through one memo the walk takes from the daemon's source
// (Options.GitHubBundles), so a tick over an issue pod reads its two Apps' installations and not
// each of its roles'.
func (r *Runtime) refreshGitHubCredentials(ctx context.Context) {
	// mints memoizes this tick's provisioning leases by lower-cased repository — nothing here
	// knows of a configured repository rename, which the daemon's adapter maps, so Acme/legion
	// and acme/legion are one call — and records a mint that failed as "" beside one that worked,
	// so a repository is asked, and a failure logged, at most once a tick whatever the answer. A
	// lease names the one repository its pod clones, so two repositories of one owner are two
	// mints. The walk is one goroutine, so this map and cacheReads need no lock.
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
		// A memo hit can leave the cache key alone, but it cannot supply a token to write.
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
		case apierrors.IsNotFound(err):
			err = nil
		}
		if err != nil {
			r.log.Warn("sandbox runtime: repository cache token read failed", "repo", repo.String(), "cache", cache, "err", err)
		}
		cacheReads[cache] = token
		return token
	}
	// The slot holders are read for the issues of the issue pods this tick refreshes alone, each
	// pod's exact key from its workspace-init (provisionedIssue): the controller's pod refreshes its
	// one configured role, which needs no stored holder. The pods are listed once, for that read and
	// for the walk that refreshes them.
	pods := r.pods.GetStore().List()
	var issues []string
	for _, obj := range pods {
		pod := obj.(*corev1.Pod)
		if !refreshable(pod) {
			continue
		}
		if issue, provisioned := provisionedIssue(pod.Spec); provisioned {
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
		// The pod's own repository, read once for its boot Secret's two tokens and every slot's
		// bundle (refreshGitHubCredential), is the pod's, not the slot's.
		repo, named := fetchRepository(pod)
		configuredRoles := kind.roles(r.issueRoles)
		for _, role := range builtRoles(pod.Spec) {
			if holdersErr != nil && role != claim.RoleController {
				continue
			}
			// A slot no stored claim runs in is refreshed only where its role is still configured:
			// a newly added role has no Secret in an old pod, and a dropped role's or a plan agent's
			// lease expires without another mint until a claim of it runs in the slot.
			slot := slotOf(role)
			if _, runs := holders[slotKey{sandbox: pod.Name, slot: slot}]; !runs && !slices.Contains(configuredRoles, role) {
				continue
			}
			r.refreshGitHubCredential(ctx, pod, owner.UID, slot, holders, repo, bundles)
		}
		if _, issue := kind.(issuePod); !issue || !named {
			continue
		}
		lease := provisioning(repo)
		cache := CacheSandboxName(r.project, repo)
		r.refreshProvisioningToken(ctx, pod, owner.UID, repo, lease, cache, func(bootToken string) string {
			return readCacheToken(repo, cache, bootToken)
		})
	}
}

// refreshable is whether the GitHub credential refresh walks pod: it is Pending or Running, and
// not being deleted.
func refreshable(pod *corev1.Pod) bool {
	phase := pod.Status.Phase
	return (phase == corev1.PodPending || phase == corev1.PodRunning) && pod.DeletionTimestamp == nil
}

// refreshProvisioningToken updates the provisioning Secret of pod, owned by the Sandbox with uid,
// with the implement App's lease for repo and the token held by its repository cache's Secret.
// Workspace-init reads the lease's file anew before every transfer from GitHub (workspace.Fetch),
// and the kubelet rewrites the projected files within its sync period. This keeps both tokens
// current even after the kubelet rebuilds the pod's sandbox and runs its init containers again.
// An empty lease or cache token means that its source could not supply it, so that key is left
// as it was. Only differing, known tokens are set, in one write that leaves all other keys as
// they were. Each attempt reads the pod's boot Secret first and skips a Secret another Sandbox
// owns. It writes a cache token only from a cache Secret read made after that boot Secret read
// in the same attempt, and updates at the version it read, so a launch on the same repository
// that wrote a newer token before that read leaves a token the second read agrees with, and one
// that writes after it makes the update conflict; a launch that moves the pod's Sandbox to
// another repository while the tick runs is the one exception (refreshGitHubCredentials).
// A conflicting write is retried once: the walk reads the boot Secret again, and reads the
// cache's Secret again only when the tick's read found a usable token that the boot Secret does
// not hold. Other failures are logged and tried at the next tick.
func (r *Runtime) refreshProvisioningToken(ctx context.Context, pod *corev1.Pod, uid types.UID, repo ghrepo.Repository, lease, cache string, readCacheToken func(bootToken string) string) {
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
		cacheToken := readCacheToken(bootToken)
		leaseChanged := lease != "" && string(secret.Data[provisionTokenKey]) != lease
		cacheChanged := cacheToken != "" && bootToken != cacheToken
		if !leaseChanged && !cacheChanged {
			return
		}
		if secret.Data == nil {
			secret.Data = map[string][]byte{}
		}
		if leaseChanged {
			secret.Data[provisionTokenKey] = []byte(lease)
		}
		if cacheChanged {
			secret.Data[cacheTokenKey] = []byte(cacheToken)
		}
		_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
		if err == nil {
			if leaseChanged {
				r.log.Info("sandbox runtime: provisioning token refreshed", "sandbox", pod.Name, "repo", repo.String())
			}
			if cacheChanged {
				r.log.Info("sandbox runtime: repository cache token refreshed", "sandbox", pod.Name, "repo", repo.String(), "cache", cache)
			}
			return
		}
		if !apierrors.IsConflict(err) || retried {
			failed(err)
			return
		}
	}
}

// refreshGitHubCredential refreshes one slot's GitHub credential for the pod's repository.
// It chooses the role again on each Secret read so a conflict cannot hide a launch record.
// It cannot update the Secret during a launch or if a launch overtakes its read: even a launch
// using the same App can wait for a different token from the one this tick's bundle holds.
// The role's App is read on the issue the Secret records (annotationIssue), whose plan can define
// the role: the slot of an agent named for a role of that plan (`coder`) holds the App of its
// type there. A role that neither Legion, the deployment nor that issue's plan defines
// (appauth.ErrRoleNotDefined) is written nothing and logs nothing, so its lease expires without
// another mint; a read of the plan that fails is logged, and the slot keeps its last tokens until
// the next tick.
func (r *Runtime) refreshGitHubCredential(ctx context.Context, pod *corev1.Pod, uid types.UID, slot claim.Agent, holders map[slotKey]slotHolder, repo ghrepo.Repository, bundles *appauth.Bundles) {
	role, _, err := r.refreshSlotCredential(ctx, pod, uid, slot, holders, repo, bundles, false)
	if err != nil && !errors.Is(err, errSecretNotOwned) && !errors.Is(err, errSlotLaunching) && !errors.Is(err, appauth.ErrRoleNotDefined) {
		r.log.Warn("sandbox runtime: github credential refresh failed", "sandbox", pod.Name, "slot", slot, "role", role, "err", err)
	}
}

// refreshSlotCredential attempts one fenced slot write. A public writer requests a wait channel;
// the periodic refresher returns at once for an in-flight launch or update. Only a writer that
// actually waits allocates the launch-ended channel. A launch that overtakes the snapshot makes
// refreshUpdate refuse the write, so the public writer re-reads the pod, holders and Secret.
// A writer that waits ignores holders and reads the stored claims of its pod's issue itself.
func (r *Runtime) refreshSlotCredential(ctx context.Context, pod *corev1.Pod, uid types.UID, slot claim.Agent, holders map[slotKey]slotHolder, repo ghrepo.Repository, bundles *appauth.Bundles, wait bool) (claim.Role, <-chan struct{}, error) {
	key := slotKey{sandbox: pod.Name, slot: slot}
	r.launchedMu.Lock()
	fence := r.slotFences[key]
	var version uint64
	var blocked <-chan struct{}
	if fence != nil {
		version, blocked = fence.version, fence.updating
		if fence.launches > 0 {
			if wait && fence.ended == nil {
				fence.ended = make(chan struct{})
			}
			blocked = fence.ended
			if !wait {
				r.launchedMu.Unlock()
				return "", nil, errSlotLaunching
			}
		}
	}
	r.launchedMu.Unlock()
	if blocked != nil {
		return "", blocked, errSlotLaunching
	}
	if wait {
		var issues []string
		if issue, provisioned := provisionedIssue(pod.Spec); provisioned {
			issues = []string{issue}
		}
		var err error
		holders, err = r.slotHolders(ctx, issues)
		if err != nil {
			return "", nil, err
		}
	}
	if bundles == nil {
		bundles = r.newGitHubBundles()
	}
	_, role, err := r.writeSlotCredential(ctx, pod, uid, slot, repo, bundles, slotWrite{
		role: func(secret *corev1.Secret) claim.Role {
			return r.slotAppRole(holders, pod.Name, slot, secret.Annotations[launchedRoleAnnotation])
		},
		commit: func(update func() error) error { return r.refreshUpdate(key, fence, version, update) },
	})
	return role, nil, err
}

// effectiveSlotApp is the App selected for both a pod build and a later slot write. ActsAs
// cannot change an architect slot's App until that pod's launcher is known to check its files.
func (r *Runtime) effectiveSlotApp(ctx context.Context, issue string, slot claim.Agent, podUID string, role claim.Role) (claim.Role, error) {
	if launcherOf(slot) == claim.RoleController || r.actsAs == nil {
		return role, nil
	}
	token, err := r.slotToken(issue, slot)
	if err != nil {
		return "", err
	}
	role, err = runtime.SlotRole(ctx, r.actsAs, token, role)
	if err != nil {
		return "", err
	}
	if launcherOf(slot) == claim.RoleArchitect && role != claim.RoleArchitect &&
		!r.launchers.credentialChecker(token, podUID).checksCredential() {
		role = claim.RoleArchitect
	}
	return role, nil
}

var (
	errSecretNotOwned = errors.New("the slot's Secret is another Sandbox's")
	errSlotLaunching  = errors.New("a launch into the slot is in flight or overtook the refresh")
)

// namesApp is whether role acts as an App for a claim of issue (appauth.RoleApps.Of over the
// runtime's roleApps, the reader the daemon's bundle source reads too): each of Legion's roles,
// each role the deployment defines, and each role the plan in force of issue defines, as the App
// of its type there, and no role that none of them defines (appauth.ErrRoleNotDefined). A role
// of a plan is its issue's alone, so two issues can define one name, and an issue whose plan does
// not define it gives it no App. A read of the plan that fails is the error, and no answer that
// the role names none.
func (r *Runtime) namesApp(ctx context.Context, issue string, role claim.Role) (bool, error) {
	_, err := r.roleApps.Of(ctx, issue, role)
	if errors.Is(err, appauth.ErrRoleNotDefined) {
		return false, nil
	}
	return err == nil, err
}

type slotFence struct {
	launches  int
	ended     chan struct{}
	version   uint64
	updating  chan struct{}
	forgotten bool
}

// markSlotLaunch prevents refresh writes until the returned function runs. The launch waits out
// any refresh update already on its way to the API server, then reads the Secret that update
// left. If the launch ends first, it releases the slot without writing.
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
	if fence.launches == 0 && fence.ended != nil {
		close(fence.ended)
		fence.ended = nil
	}
	r.dropIdleSlotFence(key, fence)
}

// forgetSlot drops the fence once any launch or update using it ends.
func (r *Runtime) forgetSlot(key slotKey) {
	r.launchedMu.Lock()
	defer r.launchedMu.Unlock()
	if fence := r.slotFences[key]; fence != nil {
		fence.forgotten = true
		r.dropIdleSlotFence(key, fence)
	}
}

// dropIdleSlotFence is called with launchedMu held. A refresh alone need not leave an entry.
func (r *Runtime) dropIdleSlotFence(key slotKey, fence *slotFence) {
	if fence.launches == 0 && fence.updating == nil && (fence.forgotten || fence.version == 0) {
		delete(r.slotFences, key)
	}
}

// refreshUpdate registers the update under the same lock as markSlotLaunch. Checking the version
// also catches a launch that started and ended after this refresh read the Secret. A launch that
// found its token already present may have written nothing to cause a resourceVersion conflict.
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

// slotCredential is what the slot's Secret holds after a write. An empty owner means gh acts
// as nobody.
type slotCredential struct {
	owner, token, app string
	changed           bool // the default directory's hosts.yml changed
}

type slotWrite struct {
	role     func(*corev1.Secret) claim.Role // for a refresh, which chooses on every read
	launched *slotHolder                     // nil for a refresh
	commit   func(update func() error) error
}

// launchedRoleAnnotation records which role a launch started and its claim generation.
// A new pod records only the launching slot. A kept pod changes the record with the credential.
const launchedRoleAnnotation = "legion.dev/launched-role"

func launchedRecord(generation uint64, role claim.Role) string {
	return strconv.FormatUint(generation, 10) + "/" + string(role)
}

func readLaunched(record string) (uint64, claim.Role, bool) {
	at, role, ok := strings.Cut(record, "/")
	if !ok || role == "" {
		return 0, "", false
	}
	generation, err := strconv.ParseUint(at, 10, 64)
	return generation, claim.Role(role), err == nil
}

// writeSlotCredential updates the slot's projected gh files and, for a launch, its role record
// in one Secret update. It keeps the launcher token and any keys the fixed projection still
// names. A conflict retries once, deciding the role and render again on the fresh Secret. The
// bundle is asked for on the issue the Secret records (annotationIssue), whose plan can define the
// role and then decides its App (appauth.RoleApps.Of).
//
// A workflow role's credential is rendered for that repository, and not for the Secret's
// recorded default, which names an owner and so could never name a repository: the repository
// is what the bundle's default is routed by (ghconfig.RouteDir). A pod the previous daemon
// created carries no repository in its Secret and needs none, since its workspace-init's --repo
// names it, so its refresh keeps working and no live issue is stopped. An owner directory the pod
// lacks is what opens an update round (movedGhDirs), and this refresh writes the tokens of the
// directories the pod does project (servedLayout), whatever else a bundle built now would hold.
//
// The controller's is fetched by owner instead (Options.ControllerCredential), the one its
// Secret records: it works no repository, so a bundle asked for by repository would take its
// default from the first owner the project serves, sorted, which a project that gained an owner
// sorting before the recorded one moves away from the directory the controller's GH_CONFIG_DIR
// names. Asked for by the recorded owner, the bundle's default is that directory, the one a
// mint may not leave out (appauth's mintBundle), so a lease GitHub refuses for it fails the
// refresh naming the owner and the reason. Its launch asks for no owner, so the default the
// Secret records is the launch's own.
//
// The Secret's recorded default names the directory the pod's GH_CONFIG_DIR was fixed at, and
// the render must hold that directory: one that does not is refused rather than written, since
// the role would go on reading a directory nothing refreshes. The render's own default is not
// compared with it. A workflow role's default is the directory its repository routes to by the
// pairs that resolve now (appauth's bundleDirs), and a pair starts or stops resolving when the
// daemon starts or stops serving one of its two names (GitHub's answer of whether both role Apps
// are installed on it), so a change of that answer moves the default of every bundle built after
// it: once GitHub no longer answers that both Apps are installed on the old name, the default
// moves from the `from` owner's directory to the `to` owner's. The directories a bundle holds do
// not move with it and the pod projects the pairs file, so nothing opens an update round
// (movedGhDirs), and a refresh that refused the moved default would stop for the rest of the pod's
// life, every token in it expiring within the hour.
//
// What the pod keeps by this is routing by repository: `legion gh` and `legion git-credential`
// route each request by the repository it names, or by the one the working directory's git
// remotes name, over the pairs this refresh writes beside the leases. What it does not gain is
// the new default. A pod launched before that change keeps the directory its launch
// recorded as its GH_CONFIG_DIR for as long as it lives, a later launch into the same pod
// included, since that launch takes the default from this Secret (launcherBound), and only the
// pod a launch replaces it with is fixed at the directory the repository routes to now. So a
// command that names no repository and runs outside the worktree, where no git remote names
// one, is answered from the old default's directory (cmd/legion's runGh), with the lease that
// directory holds: the old owner's own where the App is installed on that owner, which does not
// reach the repository the pair moved.
//
// What it writes is the layout the pod's own gh projection can read (servedLayout), which a pod
// is served until its update round replaces it: the projection is fixed for the pod's life, and
// a layout the pod cannot read would cost it more than any drift does. A pod projecting the
// pairs file reads the bundle as it is built now. One projecting none was launched before the
// bundle carried one, and its wrappers route by owner alone, so it is served the layout it was
// launched with: each configured pair's `from` owner's directory holding the `to` owner's lease.
// Its Secret records the repository's own owner, whose directory that layout holds, so it is
// refreshed rather than refused, and neither loses nor gains what it reaches. An older daemon
// created a `<owner>/<repo>` directory for each repository of an owner. A pod projecting one
// of those directories has its keys filled at every refresh with the lease that the repository
// routes to (ghconfig.RouteDir). No bundle of this daemon holds such a directory, yet that pod's
// wrappers still read it, and a key left as its launch wrote it would expire within the hour
// while the pod lives.
//
// Beside the leases it rewrites the bundle's configured renames where they differ
// (GitHubPairsKey, ghconfig.PairsFile): a pod the launch keeps projects the file of its
// creation, and the kubelet rewrites that file in place when the Secret changes, so a pair
// configured after the pod started reaches the wrappers in it without the pod being replaced.
// What a pod created before the file existed lacks is the projection item itself, which no
// Update can add and the drift check replaces the pod for (movedGhDirs). The deployment's trusted
// list (PrepushRepositoriesKey, ghconfig.PrepushRepositoriesFile) is rewritten the same way where
// it differs, so a daemon restarted under another list reaches every kept pod that projects it;
// a pod that projects none reads none until its next pod, and no drift replaces it for that.
//
// bundles is the tick's memo for a refresh and r.newGitHubBundles() for a launch. Slots of one
// App and repository share a bundle within that memo. The controller's bundle is fetched by
// owner outside the memo.
func (r *Runtime) writeSlotCredential(ctx context.Context, pod *corev1.Pod, uid types.UID, slot claim.Agent, repo ghrepo.Repository, bundles *appauth.Bundles, write slotWrite) (slotCredential, claim.Role, error) {
	var role claim.Role
	launcher := launcherOf(slot)
	name := roleSecretName(pod.Name, launcher)
	secrets := r.kube.CoreV1().Secrets(r.namespace)
	for retried := false; ; retried = true {
		secret, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return slotCredential{}, role, err
		}
		if !ownedBySandbox(secret.OwnerReferences, uid) {
			return slotCredential{}, role, errSecretNotOwned
		}
		if write.launched != nil {
			role = write.launched.role
		} else {
			role = write.role(secret)
		}
		role, err = r.effectiveSlotApp(ctx, secret.Annotations[annotationIssue], slot, string(pod.UID), role)
		if err != nil {
			return slotCredential{}, role, err
		}
		bundle, served, err := r.slotBundle(ctx, pod, slot, secret, role, repo, bundles)
		if err != nil {
			return slotCredential{}, role, err
		}
		owner := string(secret.Data[GitHubDefaultKey])
		if owner == "" {
			return slotCredential{}, role, nil
		}
		written := served[owner]
		wrote := slotCredential{owner: owner, app: written.App}
		if write.launched != nil {
			wrote.token, err = ghconfig.TokenFromHosts([]byte(written.Hosts))
			if err != nil {
				return slotCredential{}, role, fmt.Errorf("the credential's %s: %w", owner, err)
			}
		}
		var changed []string
		for _, dir := range slices.Sorted(maps.Keys(served)) {
			if string(secret.Data[GitHubHostsKey(dir)]) != served[dir].Hosts {
				changed = append(changed, dir)
				wrote.changed = wrote.changed || dir == owner
			}
		}
		pairs := ghconfig.RenderPairs(bundle.Pairs)
		stalePairs := string(secret.Data[GitHubPairsKey]) != pairs
		stalePrepush := string(secret.Data[PrepushRepositoriesKey]) != r.prepushRepositories
		// A record of the same role stays with the generation that took it. For a later
		// generation, the refresher then falls back to the stored role, which is the same.
		record := false
		if write.launched != nil {
			_, was, ok := readLaunched(secret.Annotations[launchedRoleAnnotation])
			record = !ok || was != write.launched.role
		}
		if len(changed) == 0 && !stalePairs && !stalePrepush && !record {
			return wrote, role, nil
		}
		for _, dir := range changed {
			rendered := served[dir]
			secret.Data[GitHubHostsKey(dir)], secret.Data[GitHubConfigKey(dir)] = []byte(rendered.Hosts), []byte(rendered.Config)
		}
		secret.Data[GitHubPairsKey] = []byte(pairs)
		secret.Data[PrepushRepositoriesKey] = []byte(r.prepushRepositories)
		if record {
			if secret.Annotations == nil {
				secret.Annotations = map[string]string{}
			}
			secret.Annotations[launchedRoleAnnotation] = launchedRecord(write.launched.generation, write.launched.role)
		}
		err = write.commit(func() error {
			_, err := secrets.Update(ctx, secret, metav1.UpdateOptions{})
			return err
		})
		if err == nil {
			if len(changed) > 0 || stalePairs || stalePrepush {
				message := "sandbox runtime: github credential refreshed"
				if write.launched != nil {
					message = "sandbox runtime: a launch wrote its slot's github credential"
				}
				r.log.Info(message, "sandbox", pod.Name, "slot", slot, "role", role, "app", written.App,
					"expiresAt", written.ExpiresAt, "dirs", changed, "renames", stalePairs, "prepushRepositories", stalePrepush)
			}
			return wrote, role, nil
		}
		if !apierrors.IsConflict(err) || retried {
			return slotCredential{}, role, err
		}
	}
}

// slotBundle bounds the mint and selects only directories this pod can read. An empty recorded
// owner is legitimate only for a controller launched without a GitHub owner, and mints nothing.
func (r *Runtime) slotBundle(ctx context.Context, pod *corev1.Pod, slot claim.Agent, secret *corev1.Secret, role claim.Role, repo ghrepo.Repository, bundles *appauth.Bundles) (ghconfig.Bundle, map[string]ghconfig.Rendered, error) {
	recorded, ok := secret.Data[GitHubDefaultKey]
	if !ok {
		return ghconfig.Bundle{}, nil, fmt.Errorf("Secret %s records no %s", secret.Name, GitHubDefaultKey)
	}
	owner := string(recorded)
	if owner == "" {
		if launcherOf(slot) == claim.RoleController {
			return ghconfig.Bundle{}, nil, nil
		}
		return ghconfig.Bundle{}, nil, fmt.Errorf("Secret %s records no default GitHub owner for its tree slot", secret.Name)
	}
	minting, cancel := call(ctx)
	defer cancel()
	var bundle ghconfig.Bundle
	var err error
	if launcherOf(slot) == claim.RoleController {
		bundle, err = r.controllerCredential(minting, owner)
	} else {
		bundle, err = bundles.Bundle(minting, secret.Annotations[annotationIssue], role, repo)
	}
	if err != nil {
		return ghconfig.Bundle{}, nil, err
	}
	served := servedLayout(pod, slot, repo, bundle)
	if _, ok := served[owner]; !ok {
		return ghconfig.Bundle{}, nil, fmt.Errorf("the credential holds no directory for the Secret's default owner %s", owner)
	}
	return bundle, served, nil
}

// secretProjectionBound is the least a launch into a pod it keeps gives its launcher to see the
// slot credential the launch wrote (writeLaunchCredential) in the slot's gh files, whatever the
// launch's start bound has left (relaunch). The kubelet rewrites a Secret volume's files at the
// pod's next sync, and Kubernetes documents the delay from the Secret's update to the new files as
// up to the kubelet's sync period plus the propagation of its Secret cache: syncFrequency, one
// minute by default, and the cache's watch, its default change detection
// (configMapAndSecretChangeDetectionStrategy). The kubelet's pod workers schedule each periodic
// sync up to half a sync period late at random (pod_workers.go, workerResyncIntervalJitterFactor),
// so a default kubelet takes up to 90 s and the watch's delay; two minutes leaves 30 s of that for
// the watch and the volume's remount. A cluster whose kubelets sync less often, or read Secrets
// through a cache with a time to live, can take longer than this bound.
const secretProjectionBound = 2 * time.Minute

// writeLaunchCredential prepares the credential for a kept pod's start. The caller releases
// the fence after the start is answered, including on errors. Only a launcher that advertised
// the wait gets a digest, bounded by the time left before the termination grace; relaunch
// lengthens that bound to secretProjectionBound where less is left.
func (r *Runtime) writeLaunchCredential(ctx context.Context, pod *corev1.Pod, l launch, credentialWait bool, deadline time.Time) (*shimwire.LauncherGitHubCredential, func(), error) {
	spec, slot := l.spec, l.slot()
	release, err := r.markSlotLaunch(ctx, slotKey{sandbox: pod.Name, slot: slot})
	if err != nil {
		return nil, func() {}, fmt.Errorf("wait out the refresh of its slot's github credential: %w", err)
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil {
		return nil, release, fmt.Errorf("write its slot's github credential: pod %s names no Sandbox that owns it", pod.Name)
	}
	repo, _ := fetchRepository(pod)
	wrote, _, err := r.writeSlotCredential(ctx, pod, owner.UID, slot, repo, r.newGitHubBundles(), slotWrite{
		launched: &slotHolder{role: spec.Role, generation: spec.Generation},
		commit:   func(update func() error) error { return update() },
	})
	if err != nil {
		return nil, release, fmt.Errorf("write its slot's github credential: %w", err)
	}
	if wrote.owner == "" || !credentialWait {
		return nil, release, nil
	}
	if wrote.changed {
		r.log.Info("sandbox runtime: the start waits for its slot's gh files to hold its credential",
			"claim", spec.Claim, "slot", slot, "app", wrote.app, "generation", spec.Generation)
	}
	return &shimwire.LauncherGitHubCredential{
		HostsFile:   wrote.owner + "/" + ghconfig.HostsFile,
		TokenDigest: shimwire.GitHubTokenDigest(wrote.token),
		WaitMs:      int(max(deadline.Sub(r.clock.Now()), time.Millisecond).Milliseconds()),
	}, release, nil
}

// slotAppChanges is whether a launch of spec into pod, a pod it keeps, would start its claim's slot
// as another App than the slot's gh files may hold. It reads the slot's Secret and writes nothing;
// relaunch asks it only of a launcher that does not wait for a start's credential.
//
// It asks the runtime's ActsAs once, for the claim (runtime.Acting, the ask runtime.SlotRole
// answers from). A claim ActsAs gives a role answers false, with no other read: one rule judges
// every write of its slot, the launch's among them (effectiveSlotApp), whatever role the claim is
// launched for and whatever role the slot's Secret records, so no role of the slot names another
// App for it. For any other claim, the App of the role the launch's process runs as, spec's, is
// compared with that of the slot's own name, the role a slot of a pod the release before built ran
// as, and that of the role the slot's last launch recorded on its Secret (launchedRoleAnnotation),
// where it records one (appauth.RoleApps.Of). A role that acts as no App the deployment or the plan
// of the claim's issue defines is another App.
//
// A failed ask, a failed read of a role's App (the plan of the claim's issue, which
// appauth.RoleApps.Of reads for a role that is none of Legion's) or a failed read of the Secret is
// an error the launch retries; only a role that acts as no App (appauth.ErrRoleNotDefined) is read
// as another App. A failed read is never a slot read as starting another App: that answer ends the
// launch for the pod's update round (runtime.ErrAwaitsPodUpdate), which a read that failed for a
// moment must not cost.
func (r *Runtime) slotAppChanges(ctx context.Context, pod *corev1.Pod, spec runtime.SpawnSpec) (bool, error) {
	_, acts, err := runtime.Acting(ctx, r.actsAs, spec.Claim)
	if err != nil || acts {
		return false, err
	}
	app, err := r.roleApps.Of(ctx, spec.Issue, spec.Role)
	if err != nil {
		return false, err
	}
	slot, _ := spec.Claim.Slot()
	secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, roleSecretName(pod.Name, launcherOf(slot)), metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	held := []claim.Role{launcherOf(slot)}
	if _, launched, ok := readLaunched(secret.Annotations[launchedRoleAnnotation]); ok {
		held = append(held, launched)
	}
	for _, role := range held {
		was, err := r.roleApps.Of(ctx, spec.Issue, role)
		if errors.Is(err, appauth.ErrRoleNotDefined) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if was != app {
			return true, nil
		}
	}
	return false, nil
}

type slotKey struct {
	sandbox string
	slot    claim.Agent
}

type slotHolder struct {
	role       claim.Role
	generation uint64
}

// slotHolders reads the stored claims of issues once, in any state (a retired holder's stored role
// and generation still decide its slot's credential), and indexes them by Sandbox name and slot.
// No issue named reads nothing.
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
			holders[slotKey{sandbox: SandboxName(c.Token), slot: slot}] = slotHolder{role: c.Role, generation: c.Generation}
		}
	}
	return holders, nil
}

// slotAppRole uses a valid launch record unless the stored claim is newer. A later record,
// or a record without a stored holder, can belong to a launch after the tick read the claims.
// An earlier record can belong to a process replaced by a daemon that writes no record.
// Without a usable record, use the stored role or, if no claim holds the slot, its own name.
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

// servedLayout is what a write puts into a slot's Secret out of bundle, rendered for repo.
// It uses the layout that slot's gh projection can read (ghProjectionOf), which remains fixed
// until an update round replaces the pod (movedGhDirs).
//
// A projection holding the pairs file reads bundle as it is built. One holding none routes by
// owner alone, so it is handed bundle routed by owner (ghconfig.Bundle.RoutedByOwner): each
// configured pair's `from` owner's directory holding the `to` owner's lease, as the daemon that
// launched it chose. Every `<owner>/<repo>` directory a
// projection names, which a daemon before INFRA-2543 cut, is filled with the lease that
// repository routes to (ghconfig.RouteDir, the rule `legion gh` and `legion git-credential`
// route by): the owner's own for every repository but one a configured pair moved, which is
// filled with the lease of the owner it moved to, the installation that holds it now. That lease
// reaches at least the repository the directory was cut for, and is refreshed as the pod's
// other directories are, where the key left as its launch wrote it would expire within the hour
// while the pod still reads it. A directory whose lease the bundle does not hold is not written,
// and keeps what it holds, as any directory the render no longer holds does.
func servedLayout(pod *corev1.Pod, slot claim.Agent, repo ghrepo.Repository, bundle ghconfig.Bundle) map[string]ghconfig.Rendered {
	projected, _ := ghProjectionOf(pod, launcherOf(slot))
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
