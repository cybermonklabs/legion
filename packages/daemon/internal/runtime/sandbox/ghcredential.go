package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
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

// refreshGitHubCredentials brings the role Secrets of every live pod to the current render of each
// role's GitHub credential, so the gh files its container projects (GHConfigDir) carry the tokens
// the daemon holds now: the kubelet rewrites the projection in place once the Secret changes. It
// walks the pod store for the pods of this project (every launcher role holds its App's gh
// bundle, the controller's included; a repository cache's pod names no kind and holds
// none, so it is passed over, its token refreshCacheTokens') that are Pending or Running and not
// being deleted —
// a pod waiting to be scheduled starts its launchers from the Secret as it is then — and, for each
// of the kind's roles, reads the role's Secret, skips one another Sandbox owns (the pod's Sandbox
// replaced since the pod was listed), renders the credential for the pod's own repository, and
// rewrites only the directories whose hosts.yml is not the render. A Secret that records no
// default (one an older runtime wrote, whose pod the next launch replaces),
// a render that fails, or one that holds no directory for the default the Secret records is
// logged and the role keeps its last tokens until the next tick, and a Secret whose default is
// empty (a controller whose project
// had no GitHub owner when its pod started, whose gh directory is an empty one) has nothing to
// refresh until its next pod; a write that conflicts is retried once on a fresh read. Nothing
// of the Secret but the rewritten directories' gh keys changes: the launcher token, whose hash
// binds the launcher (credentialFromSecret), the default, the annotations, and the keys of a
// directory the render no longer holds, which the pod's projection may still name, stay as they
// are, so no key a running pod projects is ever deleted. Every live issue pod's provisioning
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
	for _, obj := range r.pods.GetStore().List() {
		pod := obj.(*corev1.Pod)
		kind, err := podKindOf(pod.Labels)
		if err != nil {
			continue
		}
		if phase := pod.Status.Phase; (phase != corev1.PodPending && phase != corev1.PodRunning) || pod.DeletionTimestamp != nil {
			continue
		}
		owner := metav1.GetControllerOf(pod)
		if owner == nil {
			continue
		}
		// Read the pod's own repository once, for its boot Secret's two tokens and for every
		// role's bundle (refreshGitHubCredential). It is the pod's repository, not the role's.
		// Refresh only roles both built into the pod and still configured. A newly added role has
		// no Secret in an old pod, and a dropped role's GitHub lease should expire without another
		// mint.
		repo, named := fetchRepository(pod)
		configuredRoles := kind.roles(r.issueRoles)
		for _, role := range builtRoles(pod.Spec) {
			if !slices.Contains(configuredRoles, role) {
				continue
			}
			r.refreshGitHubCredential(ctx, pod, owner.UID, role, repo, bundles)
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

// refreshGitHubCredential is one role's refresh (refreshGitHubCredentials): the role's Secret in
// the pod, owned by the Sandbox with uid, rendered for repo, the pod's own repository its caller
// read off its workspace-init once for every role of the pod.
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
// refreshed rather than refused, and neither loses nor gains what it reaches. A
// pod projecting a `<owner>/<repo>` directory, which a daemon before INFRA-2543 cut one of for
// each repository of an owner, has each of those keys filled at every refresh with the lease that
// repository routes to (ghconfig.RouteDir): no bundle of this daemon holds such a directory, yet
// that pod's wrappers still read it, and a key left as its launch wrote it would expire within
// the hour while the pod lives.
//
// Beside the leases it rewrites the bundle's configured renames where they differ
// (GitHubPairsKey, ghconfig.PairsFile): a pod the launch keeps projects the file of its
// creation, and the kubelet rewrites that file in place when the Secret changes, so a pair
// configured after the pod started reaches the wrappers in it without the pod being replaced.
// What a pod created before the file existed lacks is the projection item itself, which no
// Update can add and the drift check replaces the pod for (movedGhDirs).
//
// bundles is the walk's own memo of the bundles it has built (appauth.Bundles): the roles of a pod
// that run as one App and for one repository are one bundle, built by the first of them. The
// controller's is asked for by owner and memoised by nothing, a controller pod holding the one
// role.
func (r *Runtime) refreshGitHubCredential(ctx context.Context, pod *corev1.Pod, uid types.UID, role claim.Role, repo ghrepo.Repository, bundles *appauth.Bundles) {
	sandbox := pod.Name
	name := roleSecretName(sandbox, role)
	secrets := r.kube.CoreV1().Secrets(r.namespace)
	failed := func(err error) {
		r.log.Warn("sandbox runtime: github credential refresh failed", "sandbox", sandbox, "role", role, "err", err)
	}
	read := func() (*corev1.Secret, error) {
		return secrets.Get(ctx, name, metav1.GetOptions{})
	}
	secret, err := read()
	if err != nil {
		failed(err)
		return
	}
	if !ownedBySandbox(secret.OwnerReferences, uid) {
		return
	}
	recorded, ok := secret.Data[GitHubDefaultKey]
	if !ok {
		failed(fmt.Errorf("Secret %s records no %s", name, GitHubDefaultKey))
		return
	}
	owner := string(recorded)
	if owner == "" {
		return
	}
	minting, cancel := call(ctx)
	var bundle ghconfig.Bundle
	if role == claim.RoleController {
		bundle, err = r.controllerCredential(minting, owner)
	} else {
		bundle, err = bundles.Bundle(minting, role, repo)
	}
	cancel()
	if err != nil {
		failed(err)
		return
	}
	served := servedLayout(pod, role, repo, bundle)
	written, held := served[owner]
	if !held {
		failed(fmt.Errorf("the credential holds no directory for the Secret's default owner %s", owner))
		return
	}
	var changed []string
	for _, dir := range slices.Sorted(maps.Keys(served)) {
		if string(secret.Data[GitHubHostsKey(dir)]) != served[dir].Hosts {
			changed = append(changed, dir)
		}
	}
	// The pairs turn over with the deployment's configuration and GitHub's answers for their
	// names rather than with a lease, so they are compared on their own: a pod the launch keeps
	// projects the file it was created with, and the kubelet rewrites its content in place when
	// the Secret changes, which is how a pair configured since the pod started reaches the
	// wrappers in it.
	pairs := ghconfig.RenderPairs(bundle.Pairs)
	stalePairs := string(secret.Data[GitHubPairsKey]) != pairs
	if len(changed) == 0 && !stalePairs {
		return
	}
	for retried := false; ; retried = true {
		if secret.Data == nil {
			secret.Data = map[string][]byte{}
		}
		for _, dir := range changed {
			rendered := served[dir]
			secret.Data[GitHubHostsKey(dir)], secret.Data[GitHubConfigKey(dir)] = []byte(rendered.Hosts), []byte(rendered.Config)
		}
		secret.Data[GitHubPairsKey] = []byte(pairs)
		_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
		if err == nil {
			break
		}
		if !fault.Kubernetes(fault.KubeSecretUpdate, err).RecognizedTransient() || retried {
			failed(err)
			return
		}
		// Something else wrote the Secret since it was read — a launch binding it to its new pod
		// (bindLauncherSecrets) — so its write is kept and the changed directories' keys set over
		// a fresh read.
		if secret, err = read(); err != nil {
			failed(err)
			return
		}
		if !ownedBySandbox(secret.OwnerReferences, uid) {
			return
		}
	}
	r.log.Info("sandbox runtime: github credential refreshed", "sandbox", sandbox, "role", role, "app", written.App,
		"expiresAt", written.ExpiresAt, "dirs", changed, "renames", stalePairs)
}

// servedLayout is what the refresh writes into role's Secret of pod out of bundle, rendered for
// repo, the pod's own repository: the gh files by the directory each is written under — the
// layout that role's gh projection of the pod can read (ghProjectionOf), which a pod is served
// until its update round replaces it (movedGhDirs).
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
func servedLayout(pod *corev1.Pod, role claim.Role, repo ghrepo.Repository, bundle ghconfig.Bundle) map[string]ghconfig.Rendered {
	projected, _ := ghProjectionOf(pod, role)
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
