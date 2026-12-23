package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	corev1 "k8s.io/api/core/v1"
)

// The pod's own paths. The issue's disk is the pod's own generic ephemeral volume, created with the
// pod and deleted with it; it is mounted whole at TreeRoot in workspace-init and the pod's one
// launcher container, and no session is on it — every session is a row in the session database the
// deployment names (Options.SessionStore). Workspace-init fills the clone directly on that volume
// from the repository cache and GitHub. An ephemeral issue volume is created with its pod and
// deleted with it (INFRA-80); a kept volume (runtime.kubernetes.sandbox.microvm.keep_volume) is
// carried to the issue's next pod as the last pod left it.
// LauncherDir, LauncherPrivateDir, StateDir, GHConfigDir and AgentSecretsKeyDir are where a
// launcher role's process finds its own launcher token projection, memory-backed private directory
// (where its launcher writes each generation's boot token and launch credentials), state directory,
// gh bundle and agent-secrets key directory. The controller's pod mounts them there in its one
// container, unless the session database names a writer audience (controllerPod.launcherContainer).
// An issue pod's one container runs every workflow role, so it mounts each role's under RolesDir
// (roleDir) instead, and so does the controller's pod for its one role under a writer audience
// (rolesDirLayout). Each role's namespace (`legion launcher role-init`) covers RolesDir and binds
// its own back at these paths, all but the launcher token, which no role's process sees.
// GHConfigDir is the role's gh bundle root (LEGION_GH_OWNERS_DIR): the read-only
// projection of its role Secret's gh files, one directory per entry of the role's gh bundle
// (GitHubHostsKey(dir) as <dir>/ghconfig.HostsFile, GitHubConfigKey(dir) as
// <dir>/ghconfig.ConfigFile, where a dir is a GitHub owner account, a bundle of this daemon
// holding no repository directory), with the bundle's configured renames beside them in the root
// (GitHubPairsKey as ghconfig.PairsFile) and the default owner's directory (GitHubDefaultKey)
// its GH_CONFIG_DIR, and which its gh (the image's `legion gh`) and the clone's `legion
// git-credential` helper read the token that answers for the repository a command names from —
// the owner's own directory, or, for a repository one of those renames moved, the directory of
// the owner it moved to. The helper alone also answers a fork whose owner has no directory with
// the directory of its parent's or else its source's owner, which it reads from GitHub with
// GH_CONFIG_DIR's token. The kubelet rewrites a whole-volume
// Secret projection in place when the Secret changes, and a bind of it sees the rewrite, so the
// refresher's Secret update is what the next gh runs with. CacheRoot is where a repository cache's
// pod mounts its own volume. The
// issue's scratch is `/legion/scratch` (scratchRoot) on its volume, and the roles of the issue
// share it: one temporary directory, one cache home, one data home and one bun install cache,
// `/legion/scratch/{tmp,cache,data,bun/install/cache}`, every role told the same four
// (roleEnvironment). Each agent has its own state home, `/legion/scratch/state/<agent>`
// (roleStateHome), so one agent's browser broker lock cannot block its siblings'.
// The go command's two caches are the issue's too, one pair every role of
// it is told, `/legion/go/build` and `/legion/go/mod` (goBuildCache, goModCache) under
// `/legion/go`, a top-level directory of the volume beside the workspaces, the repositories and
// uv's own (uvPythonRoot, uvCacheDir). The pod's ephemeral storage bounds none of them.
const (
	TreeRoot = "/legion"
	// SessionsSubPath is the sessions directory of a legion-v10.0.0 tree volume, which no pod
	// mounts any more: its one reader is `legion sessions import --tree-volume`, the copy of such
	// a deployment's session files into the session table (SessionOnVolume).
	SessionsSubPath    = "sessions"
	CacheRoot          = "/legion/cache"
	LauncherDir        = launcher.FixedRoot + "/" + launcher.RoleLauncherDir
	LauncherPrivateDir = launcher.FixedRoot + "/" + launcher.RolePrivateDir
	LauncherTokenFile  = launcher.LauncherTokenFile
	GHConfigDir        = launcher.FixedRoot + "/" + launcher.RoleGHDir
	ProvisionDir       = launcher.FixedRoot + "/provision"
	StateDir           = launcher.FixedRoot + "/" + launcher.RoleStateDir
	ProvidersDir       = launcher.FixedRoot + "/providers"
)

// RolesDir is where an issue pod's one container mounts every workflow role's own volumes, one
// directory per role (roleDir), and the role homes volume at RoleHomesDir, as the controller's pod
// does for the controller where the session database names a writer audience (rolesDirLayout).
// `legion launcher --roles-dir` reads each role's launcher token there, and `legion launcher
// role-init` covers the whole directory inside the role's namespaces and binds the role's own gh,
// private, state and agent-secrets directories back at GHConfigDir, LauncherPrivateDir, StateDir
// and AgentSecretsKeyDir, and makes the role's home overlay, temporary directories and own config
// home under its directory of RoleHomesDir. The names under it are internal/launcher's layout
// (launcher.RoleGHDir and its siblings), which both sides read.
const (
	RolesDir     = launcher.FixedRoot + "/roles"
	RoleHomesDir = RolesDir + "/" + launcher.RoleHomesDir
	// TestPGDir is where an issue pod whose deployment sets `runtime.kubernetes.test_postgres`
	// keeps the pod's own PostgreSQL for tests: its data directory and admin socket, on a volume
	// of the pod's own (testPGVolume) — a disk emptyDir, or a generic ephemeral volume of its own
	// where `runtime.kubernetes.test_postgres_disk` sizes one. It is under RolesDir, which every
	// role's namespace covers, so no role's process reaches the cluster's files — a role that
	// could write postgresql.auto.conf would have the launcher load it, outside every role
	// namespace, at the server's next start.
	TestPGDir = RolesDir + "/" + launcher.TestPGDirName
	// TestPGLogFile is where `legion launcher role-init` binds that cluster's server log, the one
	// file, read-only, in every role's namespace of such a pod, over the empty file the worker
	// image makes there; the launcher names it to every role as launcher.TestPGLogVariable. No
	// container mounts anything at it, and legionMountPaths fences it all the same, since an
	// operator's mount there would turn that bind into a refusal of every role's start.
	TestPGLogFile = launcher.FixedRoot + "/" + launcher.RoleTestPGLog
	// WorkloadIdentityDir is where a microVM issue pod whose deployment names the metadata
	// endpoint (runtime.kubernetes.sandbox.microvm.metadata) mounts, read-only, the projected
	// ServiceAccount token its launcher exchanges for a Google one (workloadIdentityTokenVolume),
	// at launcher.WorkloadIdentityTokenFile in it, the file the launcher reads under its roles
	// directory. It is under RolesDir, which every role's namespace covers, so no role's process
	// reads the token: a role that could would hold the pod's Google identity without the endpoint.
	// The controller's pod mounts the token at ControllerWorkloadIdentityDir instead where its
	// launcher runs the single-role form, which has no roles directory.
	WorkloadIdentityDir = RolesDir + "/" + launcher.WorkloadIdentityDirName
	// ControllerWorkloadIdentityDir is where the project controller's pod, run in a microVM whose
	// deployment names the metadata endpoint, mounts that same projected token, read-only, at
	// launcher.WorkloadIdentityTokenFile in it, where its launcher runs the single-role form: that
	// launcher's fixed path under launcher.FixedRoot, as WorkloadIdentityDir is the roles
	// launcher's under its roles directory (controllerPod.launcherContainer). That form has no
	// role namespaces, so its agent can read the token. That gives the agent no identity it lacks:
	// the endpoint its launcher serves it hands it access tokens of the same Workload Identity
	// principal.
	ControllerWorkloadIdentityDir = launcher.FixedRoot + "/" + launcher.WorkloadIdentityDirName
	// SessionWriterDir is where a pod whose session database names a writer audience
	// (ompsessions.Database.WriterAudience) mounts, read-only, the projected ServiceAccount token
	// of that audience (sessionWriterTokenVolume), at launcher.SessionWriterTokenFile in it: the
	// file the launcher reads under its roles directory and gives to its session proxy alone,
	// which exchanges it to impersonate the session database's service account. It is under
	// RolesDir, which every role's namespace covers, so no role's process reads the token: a role
	// that could would write every session of the project's session database.
	SessionWriterDir = RolesDir + "/" + launcher.SessionWriterDirName
	// HomeMountsDir is where an issue pod's roles container mounts every volume that belongs at
	// or under the image's home (homeMountsView), and where `legion launcher role-init` finds
	// each to bind it back at its own path under the role's home overlay.
	HomeMountsDir = launcher.HomeMountsDir
	// RoleProbeDir is where the image probe's pod mounts a disk volume of its own, as an issue
	// pod mounts its role homes volume, for `legion probe-image --role-namespaces` to run one role
	// generation's namespaces over (launcher.CheckRoleNamespaces).
	RoleProbeDir = launcher.FixedRoot + "/role-probe"
)

func roleDir(role claim.Role) string { return RolesDir + "/" + string(role) }

func homeMountsView(mounts []corev1.VolumeMount) []corev1.VolumeMount {
	out := slices.Clone(mounts)
	for i := range out {
		out[i].MountPath = containerHomePath(out[i].MountPath)
	}
	return out
}

func containerHomePath(path string) string {
	if path == podHome {
		return HomeMountsDir
	}
	if rest, ok := strings.CutPrefix(path, podHome+"/"); ok {
		return HomeMountsDir + "/" + rest
	}
	return path
}

// AgentSecretsKeyDir is the memory-backed directory a role's agent-secrets key and enrollment id
// live in, and AgentSecretsTokenDir where the pod's projected token for the broker's audience is
// mounted, as AgentSecretsTokenFile. The key directory is each role's own; the token is shared.
// AgentSecretsExchangeDir is where an enrolled pod's projected token for the exchange's audience
// (AgentSecrets.ExchangeAudience) is mounted, as AgentSecretsExchangeFile, beside the broker's
// token: the identity every role of the pod is told of as AGENT_SECRETS_MACHINE_TOKEN_FILE, shared
// as the broker's token is.
const (
	AgentSecretsKeyDir       = launcher.FixedRoot + "/" + launcher.RoleAgentSecretsDir
	AgentSecretsTokenDir     = launcher.FixedRoot + "/agent-secrets-token"
	AgentSecretsTokenFile    = "token"
	AgentSecretsExchangeDir  = launcher.FixedRoot + "/agent-secrets-exchange"
	AgentSecretsExchangeFile = "token"
)

const (
	ompProfileDir   = podHome + "/.omp/profiles/legion"
	ompAgentDir     = ompProfileDir + "/agent"
	ompSessionsDir  = ompAgentDir + "/sessions"
	podHome         = launcher.Home
	imagePath       = "/opt/legion/bin:/opt/omp/bin:/opt/codegraph/bin:/usr/local/bin:/usr/bin:/bin"
	defaultAgent    = "/opt/omp/bin/omp"
	claudeBun       = "/usr/local/bin/bun"
	claudePluginDir = "/opt/legion/claude-envoy"
	claudeCodePin   = "/opt/legion/claude-code"
	envoyPlugin     = "/opt/legion/pi-envoy"
	legionPlugin    = launcher.PiLegionRoot
	initTempDir     = "/tmp"
)

func imageOwnedPaths() []string {
	return []string{
		"/opt/legion", "/opt/omp", claudeBun, claudePluginDir,
		ompProfileDir + "/plugins", ompAgentDir + "/agent.db", ompAgentDir + "/models.db",
	}
}

var imageLinks = map[string]string{
	"/bin": "/usr/bin", "/lib": "/usr/lib", "/lib64": "/usr/lib64", "/sbin": "/usr/sbin",
	"/run/shm": "/dev/shm", "/var/lock": "/run/lock", "/var/run": "/run", "/var/spool/mail": "/var/mail",
}

func resolveImageLinks(p string) string {
	for resolved := false; !resolved; {
		resolved = true
		for link, target := range imageLinks {
			if p == link || strings.HasPrefix(p, link+"/") {
				p, resolved = target+p[len(link):], false
			}
		}
	}
	return p
}

func pathSpellings(p string) []string {
	links := slices.Sorted(maps.Keys(imageLinks))
	spellings := []string{p}
	for pending := []string{resolveImageLinks(p)}; len(pending) > 0; {
		s := pending[0]
		pending = pending[1:]
		if !slices.Contains(spellings, s) {
			spellings = append(spellings, s)
		}
		for _, link := range links {
			target := imageLinks[link]
			if s == target || strings.HasPrefix(s, target+"/") {
				if alias := link + s[len(target):]; !slices.Contains(spellings, alias) && !slices.Contains(pending, alias) {
					pending = append(pending, alias)
				}
			}
		}
	}
	return spellings
}

const (
	bootTokenKey      = "LEGION_BOOT_TOKEN"
	provisionTokenKey = "LEGION_PROVISION_TOKEN"
	dispatchTokenKey  = "DISPATCH_TOKEN"
	cacheTokenKey     = "LEGION_REPOSITORY_CACHE_TOKEN"
)

const envoyTokenKey = "ENVOY_TOKEN"

// The keys of a role's Secret that carry its GitHub credential beside the launcher token: each
// bundle directory's rendered hosts.yml and config.yml (ghconfig.Bundle), the bundle's
// configured renames, the deployment's trusted list and its default owner, written for every
// launcher role: every workflow role of an issue pod and the controller's. credentialFromSecret
// hashes the launcher token alone, so the refresher rewrites the gh keys without changing the
// launcher's binding.
const GitHubDefaultKey = "github-default"

// GitHubPairsKey is the role Secret's key holding the bundle's configured renames, the file the
// pod projects into its gh bundle's root (ghconfig.PairsFile): the pairs `legion gh` and `legion
// git-credential` route a request for a moved repository by. It is written for every launcher
// role, empty where the project configures no rename that resolves, so a pod of this daemon
// always projects it and the drift check can read its absence as a pod of an older one
// (movedGhDirs).
const GitHubPairsKey = "github-renames"

// PrepushRepositoriesKey is the role Secret's key holding the deployment's trusted list
// (Options.PrepushRepositories, rendered by ghconfig.RenderPrepushRepositories), the file the
// pod projects into its gh bundle's root beside the renames (ghconfig.PrepushRepositoriesFile):
// the repositories a push from the pod runs the push step for. It is written for every launcher
// role at launch, empty where the deployment trusts none, and rewritten by each refresh that finds
// it stale (writeSlotCredential). A pod created before it existed projects no item for it and so
// trusts no repository until its next pod; that is no drift (ghProjectionOf reads no such item).
const PrepushRepositoriesKey = "prepush-repositories"

const (
	githubHostsPrefix  = "github-hosts-"
	githubConfigPrefix = "github-config-"
)

func ghKeyTail(dir string) string { return strings.Replace(dir, "/", ".", 1) }

// GitHubHostsKey is the role Secret's key holding the hosts.yml of the bundle directory dir.
func GitHubHostsKey(dir string) string { return githubHostsPrefix + ghKeyTail(dir) }

// GitHubConfigKey is the role Secret's key holding the config.yml of the bundle directory dir.
func GitHubConfigKey(dir string) string { return githubConfigPrefix + ghKeyTail(dir) }

// GitHubHostsDir is the bundle directory a role Secret's key names the hosts.yml of, and whether
// key is such a key at all: GitHubHostsKey read backwards, the first dot of the tail turned back
// into the slash ghKeyTail wrote, so a pod's gh projection can be read as the directories it
// holds (movedGhDirs). One key of the pair names each directory, the config one naming the same,
// so the hosts keys alone answer the whole set.
func GitHubHostsDir(key string) (dir string, ok bool) {
	tail, ok := strings.CutPrefix(key, githubHostsPrefix)
	if !ok {
		return "", false
	}
	return strings.Replace(tail, ".", "/", 1), true
}

const (
	labelProject = "legion.dev/project"
	labelTree    = "legion.dev/tree"
	labelIssue   = "legion.dev/issue"
	labelRole    = "legion.dev/role"
)

const labelSandbox = "legion.dev/sandbox"

const (
	labelGatewayClass = "legion.dev/gateway-class"
	gatewayClassHigh  = "high"
)

const gatewayClassSeqAnnotation = "legion.dev/gateway-class-seq"

const (
	labelVolume = "legion.dev/volume"
	volumeKept  = "kept"
)

const (
	labelWorkspace   = "legion.dev/workspace"
	workspaceVirtual = "virtual"
)

// The parts of a pod that mounts a virtual workspace: the vws sidecar, which runs lattice's vwsd
// at the path agent-infra's worker images copy it to; the shared volume VWSRoot, where vwsd
// mounts each workspace (VirtualWorkspaceDir) and serves its sockets under vwsRunDir; the raw
// block device it formats for the workspace's record of changes and its object cache; and the
// git cache's CA, which the sidecar reads at vwsGitCacheCAFile (vwsd's --git-cache-ca-file).
const (
	vwsContainer      = "vws"
	vwsVolume         = "vws"
	vwsDiskVolume     = "vws-disk"
	vwsGitCacheVolume = "git-cache-ca"
	VWSRoot           = "/vws"
	vwsRunDir         = VWSRoot + "/run"
	vwsDiskDevice     = "/dev/vws-disk"
	vwsdBinary        = "/opt/lattice/bin/vwsd"
	vwsGitCacheCADir  = "/etc/git-cache"
	vwsGitCacheCAFile = vwsGitCacheCADir + "/" + gitCacheCAKey
)

const (
	gitCacheClientConfigMap = "git-cache-client"
	gitCacheCAKey           = "ca.crt"
	gitCacheCASecretKey     = "LEGION_GIT_CACHE_CA"
)

const volumeResetAnnotation = "legion.dev/volume-reset"

const secretsReleasedAnnotation = "legion.dev/secrets-released"

const issueVolume = "issue"

const (
	labelCache                 = "legion.dev/cache"
	cacheMarker                = "true"
	annotationCacheRepo        = "legion.dev/cache-repo"
	annotationCacheUnusedAt    = "legion.dev/cache-unused-at"
	annotationCacheOldUnusedAt = "legion.dev/cache-unmapped-at"
	cacheVolume                = "cache"
	cacheContainer             = "cache"
)

const maxNameLength = 63

// SandboxName is the shared Sandbox and pod name for an issue, or for the project controller.
// Keyed session pods use keyedPodName. Process generations live in each locator.
// The claim's issue part ends in digits, so it cannot name the project controller's pod.
func SandboxName(t claim.Token) string {
	pod := string(t)
	if issue, _, ok := t.Cut(); ok {
		pod = issue
	}
	return dnsName(pod, maxNameLength)
}

const keyedPodHashLength = 24

func keyedPodPrefix(t claim.Token) string {
	return dnsName(SandboxName(t), maxNameLength-len("-pod-")-keyedPodHashLength) + "-pod-"
}

func keyedPodName(t claim.Token, key string) string {
	sum := sha256.Sum256([]byte(key))
	return keyedPodPrefix(t) + hex.EncodeToString(sum[:keyedPodHashLength/2])
}

func sandboxNameForClaim(t claim.Token, name string) bool {
	if name == SandboxName(t) {
		return true
	}
	if _, _, issue := t.Cut(); !issue {
		return false
	}
	suffix, ok := strings.CutPrefix(name, keyedPodPrefix(t))
	return ok && len(suffix) == keyedPodHashLength && strings.IndexFunc(suffix, func(c rune) bool {
		return (c < '0' || c > '9') && (c < 'a' || c > 'f')
	}) < 0
}

func (r *Runtime) launcherRoles() []claim.Role {
	return append(slices.Clone(r.issueRoles), claim.RoleController)
}

func issueSandboxName(project, issue string) (string, error) {
	normalized, err := claim.ProjectToken(project)
	if err != nil {
		return "", err
	}
	token, err := claim.NewToken(normalized, issue, claim.RoleArchitect)
	if err != nil {
		return "", err
	}
	return SandboxName(token), nil
}

// CacheSandboxName is the Sandbox and pod name of repo's cache in project: a DNS label derived from
// the project and the repository, always ending in a dash and the first eight hex digits of the
// sha256 of the repository's lowercased name, so two repositories whose slugs coincide
// (acme/widgets-x and acme-widgets/x) still get two names; at most 63 characters. It is never
// parsed back: the repository is the annotation's (cacheRepository).
func CacheSandboxName(project string, repo ghrepo.Repository) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repo.String())))
	return dnsName("legion-"+project+"-cache-"+repo.Owner()+"-"+repo.Name(), maxNameLength-1-hashLength) + "-" + hex.EncodeToString(sum[:])[:hashLength]
}

func cacheSecretName(sandbox string) string { return sandbox + "-token" }

func cacheClaimName(sandbox string) string { return cacheVolume + "-" + sandbox }

func issueClaimName(sandbox string) string { return issueVolume + "-" + sandbox }

// IssueClaimName is the volume claim that the Agent Sandbox controller makes from a Sandbox's
// `issue` template, by the name it gives that claim: the project controller's claim, and the kept
// volume of an issue whose microVM pod keeps its volume (issuePod.disk). Every other issue's
// Sandbox owns no template and so no claim of this name: its pod's disk is an ephemeral volume
// that the pod owns. The token is cut to the Sandbox's name as SandboxName cuts it.
func IssueClaimName(t claim.Token) string { return issueClaimName(SandboxName(t)) }

func secretName(sandbox string) string { return sandbox + "-boot" }

func roleSecretName(sandbox string, role claim.Role) string {
	return sandbox + "-" + string(role) + "-boot"
}

func roleVolume(prefix string, role claim.Role) string {
	return claim.SlotVolume(prefix, claim.Agent(role))
}

// ProvidersSecretName is the Secret the operator keeps the provider keys in, the TypeScript
// runtime's legion-<project>-providers (k8s-manifests.ts, providersSecretName), project being the
// project token (claim.ProjectToken: lowercase letters and digits). Every pod mounts from it exactly
// the keys provider_keys names.
func ProvidersSecretName(project string) string { return "legion-" + project + "-providers" }

var (
	notDNS     = regexp.MustCompile(`[^a-z0-9-]`)
	dashes     = regexp.MustCompile(`-+`)
	hashLength = 8
)

func dnsName(value string, max int) string {
	slug := strings.Trim(dashes.ReplaceAllString(notDNS.ReplaceAllString(strings.ToLower(value), "-"), "-"), "-")
	if len(slug) <= max {
		return slug
	}
	sum := sha256.Sum256([]byte(value))
	return slug[:max-1-hashLength] + "-" + hex.EncodeToString(sum[:])[:hashLength]
}

func labelValue(key string) string {
	if len(key) <= maxNameLength {
		return key
	}
	return dnsName(key, maxNameLength)
}

func generationDir(generation uint64) string {
	return LauncherPrivateDir + "/" + shimwire.GenerationDir(generation)
}

const claudeMCPFile = "claude-mcp.json"

func systemPromptPath(generation uint64) string {
	return generationDir(generation) + "/" + runtime.SystemPromptFile
}
