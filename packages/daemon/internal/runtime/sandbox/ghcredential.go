package sandbox

import (
	"context"
	"crypto/rand"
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

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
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
// A Secret with an empty default belongs to a controller launched while its App reached no owner,
// or, under the narrowed-github-credentials window, while its project's live repositories were of
// none. Its gh volume is empty for the pod's life, so there is nothing to write, but its refresh
// still mints the controller's bundle (writeSlotCredential), so the owners a mint reaches are
// recorded and the pod's next launch replaces it (movedGhDirs). A conflicting write retries once
// on a fresh read.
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
		case fault.Kubernetes(fault.KubeSecretGet, err).Class == fault.Gone:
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
		if !fault.Kubernetes(fault.KubeSecretUpdate, err).RecognizedTransient() || retried {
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
// the next tick. The owner's slot, the architect slot of an issue's pod, holds the App of the role
// the daemon's rule names (ownerSlotRole) rather than the one its launch or claim names, so the App
// the daemon wrote for a step stays through it; the update lands only while the rule still names
// that role, so a tick that read the rule before a newer act wrote the slot writes nothing.
func (r *Runtime) refreshGitHubCredential(ctx context.Context, pod *corev1.Pod, uid types.UID, slot claim.Agent, holders map[slotKey]slotHolder, repo ghrepo.Repository, bundles *appauth.Bundles) {
	key := slotKey{sandbox: pod.Name, slot: slot}
	r.launchedMu.Lock()
	fence := r.slotFences[key]
	var version uint64
	inFlight := fence != nil && fence.launches > 0
	if fence != nil {
		version = fence.version
	}
	r.launchedMu.Unlock()
	if inFlight {
		return
	}
	issue, _ := provisionedIssue(pod.Spec)
	owned, owner, err := r.ownerSlotRole(ctx, issue, slot)
	if err != nil {
		r.log.Warn("sandbox runtime: github credential refresh cannot read the owner's slot role; the slot keeps its tokens until the next tick",
			"sandbox", pod.Name, "slot", slot, "err", err)
		return
	}
	judge := func(secret *corev1.Secret) claim.Role {
		if owner {
			return owned
		}
		return r.slotAppRole(holders, pod.Name, slot, secret.Annotations[launchedRoleAnnotation])
	}
	commit := func(update func() error) error {
		return r.refreshUpdate(key, fence, version, func() error {
			if owner {
				now, _, err := r.ownerSlotRole(ctx, issue, slot)
				if err != nil {
					return err
				}
				if now != owned {
					return errSlotRoleMoved
				}
			}
			return update()
		})
	}
	_, role, err := r.writeSlotCredential(ctx, pod, uid, slot, repo, bundles, slotWrite{role: judge, commit: commit})
	if err != nil && !errors.Is(err, errSecretNotOwned) && !errors.Is(err, errSlotLaunching) && !errors.Is(err, errSlotRoleMoved) &&
		!errors.Is(err, appauth.ErrRoleNotDefined) {
		r.log.Warn("sandbox runtime: github credential refresh failed", "sandbox", pod.Name, "slot", slot, "role", role, "err", err)
	}
}

var (
	errSecretNotOwned = errors.New("the slot's Secret is another Sandbox's")
	errSlotLaunching  = errors.New("a launch into the slot is in flight or overtook the refresh")
	errSlotRoleMoved  = errors.New("the rule of the owner's slot named another role before the refresh landed")
)

// ownerSlotRole is the role whose App the slot of issue's pod holds by the daemon's rule
// (Options.SlotAppRole), and true, where slot is the architect's, whose claim is that issue's owner;
// false for every other slot, and for every slot where no rule is set, whose App is that of the role
// its launch or stored claim names. The App is still read for the role it answers, on the issue
// whose plan can define it (appauth.RoleApps.Of).
func (r *Runtime) ownerSlotRole(ctx context.Context, issue string, slot claim.Agent) (claim.Role, bool, error) {
	if r.ownerApp == nil || issue == "" || slot != claim.Agent(claim.RoleArchitect) {
		return "", false, nil
	}
	token, err := claim.NewToken(r.project, issue, claim.RoleArchitect)
	if err != nil {
		return "", false, nil
	}
	return r.ownerApp(ctx, token)
}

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
	// app is the role whose App a launch writes where the rule of the owner's slot names one
	// (ownerSlotRole); "" writes the launched role's.
	app    claim.Role
	commit func(update func() error) error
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
		switch {
		case write.launched != nil && write.app != "":
			role = write.app
		case write.launched != nil:
			role = write.launched.role
		default:
			role = write.role(secret)
		}
		recorded, ok := secret.Data[GitHubDefaultKey]
		if !ok {
			return slotCredential{}, role, fmt.Errorf("Secret %s records no %s", name, GitHubDefaultKey)
		}
		owner := string(recorded)
		if owner == "" {
			if launcher != claim.RoleController || write.launched != nil {
				return slotCredential{}, role, nil
			}
			// The controller's gh volume is empty and has nothing to refresh, but a bundle with no
			// default records the owners its App reaches once its mint succeeds
			// (appauth.ControllerCredential), and the drift read then finds the pod lacking them.
			// An App installed on no owner is no failure: a later refresh asks again.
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
		if launcher == claim.RoleController {
			bundle, err = r.controllerCredential(minting, owner)
		} else {
			bundle, err = bundles.Bundle(minting, secret.Annotations[annotationIssue], role, repo)
		}
		cancel()
		if err != nil {
			return slotCredential{}, role, err
		}
		served := servedLayout(pod, slot, repo, bundle)
		written, ok := served[owner]
		// A controller's launch replaces a pod whose default the bundle lacks before it gets here
		// (controllerDefaultUnserved): only a bundle that changed between the two reads is refused
		// here, and the next launch replaces the pod.
		if !ok {
			return slotCredential{}, role, fmt.Errorf("the credential holds no directory for the Secret's default owner %s", owner)
		}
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
		if !fault.Kubernetes(fault.KubeSecretUpdate, err).RecognizedTransient() || retried {
			return slotCredential{}, role, err
		}
	}
}

// writeLaunchCredential prepares the credential for a kept pod's start. The caller releases
// the fence after the start is answered, including on errors. Only a launcher that advertised
// the wait gets a digest, bounded by the time left before the termination grace. The owner's slot
// is written the App of the role the daemon's rule names (ownerSlotRole), read under the slot's
// fence, so a relaunch mid-step starts on the App of that step; the launch record keeps the role
// the launch runs as.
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
	app, _, err := r.ownerSlotRole(ctx, spec.Issue, slot)
	if err != nil {
		return nil, release, fmt.Errorf("write its slot's github credential: %w", err)
	}
	wrote, _, err := r.writeSlotCredential(ctx, pod, owner.UID, slot, repo, r.newGitHubBundles(), slotWrite{
		launched: &slotHolder{role: spec.Role, generation: spec.Generation},
		app:      app,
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

// SlotHoldsCredential checks the App projected into one running incarnation, not merely the
// Secret the Kubernetes API has accepted. A late reply from a replaced launcher cannot pass.
func (r *Runtime) SlotHoldsCredential(ctx context.Context, loc runtime.Locator, role claim.Role) error {
	if r.newGitHubBundles == nil {
		return nil
	}
	at := loc.Sandbox
	pod, session, slot, err := r.liveCredentialSlot(loc)
	if err != nil {
		return err
	}
	sandboxOwner := metav1.GetControllerOf(pod)
	if sandboxOwner == nil {
		return errSecretNotOwned
	}
	reading, cancel := call(ctx)
	secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(reading, roleSecretName(pod.Name, launcherOf(slot)), metav1.GetOptions{})
	cancel()
	if err != nil {
		return err
	}
	if !ownedBySandbox(secret.OwnerReferences, sandboxOwner.UID) {
		return errSecretNotOwned
	}
	owner := string(secret.Data[GitHubDefaultKey])
	repo, _ := fetchRepository(pod)
	minting, cancel := call(ctx)
	bundle, err := r.newGitHubBundles().Bundle(minting, session.issue, role, repo)
	cancel()
	if err != nil {
		return err
	}
	want, served := servedLayout(pod, slot, repo, bundle)[owner]
	if !served {
		return fmt.Errorf("the credential has no directory for the slot's default owner")
	}
	if string(secret.Data[GitHubHostsKey(owner)]) != want.Hosts {
		return runtime.ErrSlotCredentialPending
	}
	token, err := ghconfig.TokenFromHosts([]byte(want.Hosts))
	if err != nil {
		return err
	}
	check := shimwire.LauncherCredentialCheck{ID: rand.Text(), Generation: at.Generation,
		HostsFile: owner + "/" + ghconfig.HostsFile, TokenDigest: shimwire.GitHubTokenDigest(token)}
	asking, cancel := call(ctx)
	answer, _, err := r.launchers.requestSession(asking, session, check, check.ID)
	cancel()
	if err != nil {
		return fmt.Errorf("%w: %w", runtime.ErrSlotCredentialPending, err)
	}
	result, ok := answer.(shimwire.LauncherCredentialCheckResult)
	if !ok {
		return fmt.Errorf("the projection check answered with %T", answer)
	}
	if result.Error != "" {
		return fmt.Errorf("the launcher's projection check failed: %s", result.Error)
	}
	if !result.OK {
		return runtime.ErrSlotCredentialPending
	}
	return nil
}

func (r *Runtime) WriteSlotCredential(ctx context.Context, loc runtime.Locator, role claim.Role, stands func(context.Context) (bool, error)) error {
	if r.newGitHubBundles == nil {
		return nil
	}
	pod, session, slot, err := r.liveCredentialSlot(loc)
	if err != nil {
		return err
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil {
		return errSecretNotOwned
	}
	key := slotKey{sandbox: pod.Name, slot: slot}
	r.launchedMu.Lock()
	fence := r.slotFences[key]
	var version uint64
	if fence != nil {
		version = fence.version
	}
	r.launchedMu.Unlock()
	repo, _ := fetchRepository(pod)
	_, _, err = r.writeSlotCredential(ctx, pod, owner.UID, slot, repo, r.newGitHubBundles(), slotWrite{
		role: func(*corev1.Secret) claim.Role { return role },
		commit: func(update func() error) error {
			return r.refreshUpdate(key, fence, version, func() error {
				if !r.liveCredentialChild(session, loc) {
					return runtime.ErrSlotCredentialPending
				}
				if stands != nil {
					valid, err := stands(ctx)
					if err != nil {
						return err
					}
					if !valid {
						return runtime.ErrSlotCredentialPending
					}
				}
				return update()
			})
		},
	})
	if errors.Is(err, errSlotLaunching) {
		return runtime.ErrSlotCredentialPending
	}
	return err
}

func (r *Runtime) liveCredentialSlot(loc runtime.Locator) (*corev1.Pod, *launcherSession, claim.Agent, error) {
	at := loc.Sandbox
	slot, valid := loc.Claim.Slot()
	if !valid || at == nil || at.Namespace != r.namespace || at.Name != SandboxName(loc.Claim) {
		return nil, nil, "", fmt.Errorf("the GitHub credential request needs the claim's sandbox locator")
	}
	pod := r.storedPod(at.Name)
	if pod == nil || string(pod.UID) != at.PodUID {
		return nil, nil, "", runtime.ErrSlotCredentialPending
	}
	r.launchers.mu.Lock()
	session := r.launchers.sessions[loc.Claim]
	r.launchers.mu.Unlock()
	if session == nil || session.podUID != at.PodUID || !r.liveCredentialChild(session, loc) {
		return nil, nil, "", runtime.ErrSlotCredentialPending
	}
	if !session.credentialCheck {
		return nil, nil, "", runtime.ErrAwaitsPodUpdate
	}
	return pod, session, slot, nil
}

func (r *Runtime) liveCredentialChild(session *launcherSession, loc runtime.Locator) bool {
	r.launchers.mu.Lock()
	current := r.launchers.sessions[loc.Claim]
	r.launchers.mu.Unlock()
	if current != session {
		return false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return !session.closed && session.state.Child != nil && session.state.Child.Generation == loc.Sandbox.Generation
}

// controllerDefaultUnserved is whether a launch that would keep the controller's pod must replace
// it: the controller's bundle no longer holds, in the layout the pod projects (servedLayout), the
// directory of the default owner the pod's Secret records (l.gitHubDefault, which launcherBound
// read). writeSlotCredential refuses a launch's start on such a default, since GH_CONFIG_DIR would
// name a directory nothing refreshes, and only writeLauncherSecrets writes the default, before a
// pod a launch makes. So a kept pod on such a default would refuse every launch until the launch
// budget ran out: the review App left the default's owner, or every owner, while the pod lived, as
// when Agent Sandbox makes the pod again from the same Secret after an eviction. A bundle refused
// for such a default (appauth.ErrDefaultOwnerNotInstalled, which a named default also gets from an
// App installed on no owner, or runtime.ErrNoGitHubOwner) is read the same way. Any other failure
// to read the bundle is returned, as the launch's own write would return it. A pod that is no
// controller's, or whose Secret records no default, is never replaced for this.
//
// The bundle is asked for again by the launch's write, under the slot's fence: the leases are the
// token source's cached ones (appauth.Manager), so the second ask costs only its read of the
// owners the review App is installed on.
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
	_, served := servedLayout(pod, slot, repo, bundle)[l.gitHubDefault]
	return !served, nil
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
