package sandbox

// ghprojection.go is the GitHub projection model of a pod: what each slot's gh volume projects
// (ghProjection, ghProjectionOf), the drift check that compares it with what a pod created now
// would project (movedGhDirs, movedGhDirsOfKind, which driftedFacets asks), and the directory
// helpers both read. The refresher reads the same model (ghcredential.go's servedLayout).

import (
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)
// movedGhDirs is the owner directories of the pod's own repository (for the controller, of the
// project's live repositories) that a pod created now would project (r.gitHubDirs,
// appauth.GitHubDirs) and role's gh volume of the pod projects none of; ok is whether it lacks
// any. That volume is one Secret projection whose items are fixed when the pod is created
// (volumes), one pair of keys per directory of the launch, while the role Secret those keys come
// from gains a directory's pair the moment the daemon serves it (refreshGitHubCredentials). So a
// Secret that holds a new owner's files reaches no pod made before it: the pod's
// /var/run/legion/gh has no directory of that name, every `gh` call of its roles that would read
// the token there runs unauthenticated, and only a new pod projects it.
//
// What a pod created now would project is what a mint really produces, not what the Apps are
// installed on: an owner whose every repository GitHub refuses a lease for is left out of the
// bundle and recorded as left out (appauth's mintBundle and LeftOut), so appauth.GitHubDirs leaves
// it out of this answer too, and a pod without it is no pod to replace. Were it named here, the
// pod would be replaced at every sweep and its replacement's bundle would lack the directory
// again, for ever. A mint that answers for it again clears the record, and the pod
// is then replaced once, which is right.
//
// That record is read for the Apps this pod runs and no others: the roles of the kind the role
// belongs to (podKindFor), mapped through appauth.AppRoleFor. Each role of an issue pod projects
// its own bundle, and the set every role of it is read against is the one both Apps' bundles
// hold, so a directory either App is refused is never asked of it; the project controller's pod
// holds the review App's bundle alone, and an owner the implement App's installation does not
// reach is one its own `gh` reaches all the same, so a controller pod without that owner's
// directory has drifted and is replaced by its next launch.
//
// Owner directories alone are compared, on both sides (ghOwnerDirs). A bundle this daemon
// builds holds none but owner directories: a directory is an owner account, whose lease names
// the bundle's repositories of that owner (appauth.GitHubCredential). A pod holding a
// `<owner>/<repo>` directory was launched before that change and has drifted on that alone — the
// names ghOwnerDirs drops are the second reason below, which names the directory — since its gh
// holds a token of that one repository where the bundle of a pod created now holds its owner's
// directory, whose lease names each of the claim's repositories of that owner.
// An owner's own directory is the first reason: a pod without it holds no token of that owner
// at all.
//
// The bundle's pairs file is the third reason, and the one read by its presence alone
// (GitHubPairsKey, ghconfig.PairsFile): every bundle of this daemon holds it, empty where the
// project has no configured rename that resolves, and `legion gh` and `legion git-credential`
// route a moved repository by it. A pod created before it existed projects no item for it, and
// a projection's items are fixed for the pod's life, so that pod's wrappers would route by
// owner alone for as long as it runs and no Update could mend it. Its content is never
// compared: the kubelet rewrites a projected file in place when the Secret changes, so a pair
// configured since the launch reaches a kept pod (refreshGitHubCredential), and a pod is
// replaced for what a refresh cannot reach and for nothing else.
//
// The pod's own repository is still read from its workspace fetch (fetchRepository), and a pod
// that fetches none — the controller's — asked for with the zero Repository, since the owner
// directories a bundle holds depend on it: among them is the owner the pod writes to, which is
// the role's own and not the project's.
//
// The two pods without a Secret projection are not the same. One with no gh volume of role at
// all stays unmoved: a pod built without role (lackedRoles) has no gh of that role to move, and
// any other such pod is no pod of this runtime's making, whose holdings this runtime does not
// know. One whose gh volume is an EmptyDir was launched with no directories at all (volumes: a
// Secret projection with no items would project every key of the Secret, the launcher token among
// them), so it holds the empty set — a controller whose project had no owner yet reads every
// owner the daemon serves now as lacking, and the first owner its project gains remakes it.
// The comparison runs one way only: a directory the pod holds that the daemon no longer serves
// costs the pod a stale directory and nothing more, and must never be worth remaking a pod and
// deleting its disk for. The daemon's set comes sorted (Options.GitHubDirs), and the pod's is
// sorted here, so each is searched and named in one order.
func (r *Runtime) movedGhDirs(pod *corev1.Pod, role claim.Role) (movedAddress, bool) {
	moved, _, ok := r.movedGhDirsOfKind(pod, role)
	return moved, ok
}

// movedGhDirsOfKind is movedGhDirs with the kind of drift each of its three reasons is: the two
// layouts from before contract 152 break (runtime.DriftGhRepositoryDir, runtime.DriftGhNoPairs),
// since the pod's wrappers answer a moved repository with the wrong token and its pushes fail, and
// an owner the daemon newly serves and the pod lacks drains (runtime.DriftGhOwner), since every
// repository the pod already works keeps its token.
//
// A slot the deployment puts behind the broker's proxy (proxiesGitHubIn of a pod built now) is read
// for its App's tokens alone: one whose gh volume still projects a hosts directory was built
// before, and drains (runtime.DriftGhProxy), since its role keeps working on the tokens the
// refresher keeps current until the pod is replaced; one whose volume projects none, the
// deployment's trusted list alone, was built behind the proxy and holds no directory to compare.
func (r *Runtime) movedGhDirsOfKind(pod *corev1.Pod, role claim.Role) (movedAddress, runtime.DriftKind, bool) {
	name := roleVolume(claim.SlotVolumeGH, role)
	projected, found := ghProjectionOf(pod, role)
	if !found {
		return movedAddress{}, "", false
	}
	if r.proxiesGitHubIn(nil, role) {
		if len(projected.dirs) > 0 {
			return movedAddress{where: name + " projects the role's App tokens", held: ghDirsName(ghOwnerDirs(projected.dirs)),
				handed: "no token: the role's forwarder's placeholders (runtime.kubernetes.agent_secrets.github)"}, runtime.DriftGhProxy, true
		}
		return movedAddress{}, "", false
	}
	held := projected.dirs
	slices.Sort(held)
	owned := ghOwnerDirs(held)
	// A `<owner>/<repo>` directory is no bundle of this daemon's: the pod was launched by one
	// that still cut a directory per repository, and its token reaches that repository where
	// the owner's own directory of a bundle built now names each of the claim's repositories of
	// that owner. The names ghOwnerDirs drops are exactly those.
	if repositories := slices.DeleteFunc(slices.Clone(held), func(dir string) bool { return !strings.Contains(dir, "/") }); len(repositories) > 0 {
		return movedAddress{where: name + " holds a repository directory", held: ghDirsName(repositories),
			handed: "the owner directories alone"}, runtime.DriftGhRepositoryDir, true
	}
	// A pod launched with no directory at all projects no Secret and so no pairs file either,
	// and a launch now would hand it the same empty directory: it is compared for its owner
	// directories alone, below. So is a slot built behind the proxy that the deployment no longer
	// puts there, whose projection holds the trusted list alone and so no directory to route.
	if projected.secret && !projected.pairs && len(held) > 0 {
		return movedAddress{where: name + " holds no " + ghconfig.PairsFile, held: ghDirsName(owned),
			handed: "the same directories beside the configured renames the wrappers route by"}, runtime.DriftGhNoPairs, true
	}
	repo, _ := fetchRepository(pod)
	apps, err := podAppRoles(r.roleApps.Deployed, podKindFor(role).roles(r.issueRoles))
	if err != nil {
		// No pod reaches this: a kind's roles are Legion's and the keys of the runtime's
		// roleApps.Deployed (issueRolesOf), each of which AppRoleFor answers. Were one to, the error
		// would be the daemon's own and not the pod's, read alike for every pod of the kind, so it
		// moves no pod.
		return movedAddress{}, "", false
	}
	served := ghOwnerDirs(r.gitHubDirs(repo, apps))
	lacking := slices.ContainsFunc(served, func(dir string) bool {
		_, found := slices.BinarySearch(owned, dir)
		return !found
	})
	if !lacking {
		return movedAddress{}, "", false
	}
	return movedAddress{where: name, held: ghDirsName(owned), handed: ghDirsName(served)}, runtime.DriftGhOwner, true
}

// ghProjection is what one role's gh volume of a pod projects, read off its items, which are
// fixed for the pod's life: dirs, the bundle directories they name (GitHubHostsDir), in the order
// they come, pairs, whether they hold the bundle's pairs file (GitHubPairsKey), and secret,
// whether the volume is a Secret projection at all — not one of a pod launched with no directory,
// whose gh volume is an empty directory projecting nothing. The drift check reads it (movedGhDirs)
// and so does the refresher, which serves a pod the layout it names (servedLayout).
type ghProjection struct {
	dirs          []string
	pairs, secret bool
}

// ghProjectionOf is what role's gh volume of pod projects, and whether pod has such a volume at
// all: one with none is a pod built without role, or no pod of this runtime's making. It reads the
// volume, never its mount, so it reads the controller's pod in either of its layouts: the
// single-role form mounts the volume at GHConfigDir and the roles-dir form under the controller's
// directory of RolesDir.
func ghProjectionOf(pod *corev1.Pod, role claim.Role) (ghProjection, bool) {
	name := roleVolume(claim.SlotVolumeGH, role)
	at := slices.IndexFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == name })
	if at < 0 {
		return ghProjection{}, false
	}
	source := pod.Spec.Volumes[at].Secret
	if source == nil {
		return ghProjection{}, true
	}
	projected := ghProjection{secret: true}
	for _, item := range source.Items {
		if item.Key == GitHubPairsKey {
			projected.pairs = true
		}
		if dir, ok := GitHubHostsDir(item.Key); ok {
			projected.dirs = append(projected.dirs, dir)
		}
	}
	return projected, true
}

// podAppRoles are the GitHub Apps a pod whose roles are roles holds a bundle of under a deployment
// that defines the roles of deployed, each named once (appauth.AppRoleFor over deployed): both of
// them for an issue pod, whose roles run as one or the other, and the review App alone for the
// project controller's. A role of an issue's plan adds no App to its pod: it acts as one of the
// two. It is what the record of the directories a mint found GitHub refuses is read for
// (movedGhDirs, appauth.LeftOut). A role of the pod that acts as no App is AppRoleFor's error.
func podAppRoles(deployed appauth.DeploymentApps, roles []claim.Role) ([]appauth.AppRole, error) {
	apps := make([]appauth.AppRole, 0, len(appauth.Roles))
	for _, role := range roles {
		app, err := appauth.AppRoleFor(role, deployed, appauth.Planned{})
		if err != nil {
			return nil, err
		}
		if !slices.Contains(apps, app) {
			apps = append(apps, app)
		}
	}
	return apps, nil
}

// PodAppRoles is podAppRoles of the pod role runs in (podKindFor) under a deployment that defines
// deployed: both Apps for a workflow role, whose issue pod runs roles of both, each projecting
// its own bundle (gitHubBundles, volumes), and the review App alone for the project controller;
// an issue pod's roles are Legion's and each role of deployed (issueRolesOf), each acting as its
// App. A caller that says which owners a role's token reaches in a pod of this runtime reads them
// for these Apps together (internal/daemon's plan.appOwners), as the drift check does
// (movedGhDirs). A role of the pod that acts as no App is AppRoleFor's error.
func PodAppRoles(role claim.Role, deployed appauth.DeploymentApps) ([]appauth.AppRole, error) {
	return podAppRoles(deployed, podKindFor(role).roles(issueRolesOf(deployed)))
}

// ghOwnerDirs is the owner directories of a gh directory set, in the order they come: the names
// holding no slash, where a repository's directory a pod launched before bundles held owner
// directories alone projects is `<owner>/<repo>`. It is what movedGhDirs compares, a repository
// directory a pod lacks being no address of its own.
func ghOwnerDirs(dirs []string) []string {
	owners := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if !strings.Contains(dir, "/") {
			owners = append(owners, dir)
		}
	}
	return owners
}

// ghDirsName names a set of gh directories as one string, each name in order; "(unset)" for none,
// and no credential in any of it.
func ghDirsName(dirs []string) string {
	if len(dirs) == 0 {
		return "(unset)"
	}
	return strings.Join(dirs, " ")
}
