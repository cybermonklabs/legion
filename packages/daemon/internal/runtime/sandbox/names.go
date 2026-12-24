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

const (
	TreeRoot           = "/legion"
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

const (
	RolesDir                      = launcher.FixedRoot + "/roles"
	RoleHomesDir                  = RolesDir + "/" + launcher.RoleHomesDir
	TestPGDir                     = RolesDir + "/" + launcher.TestPGDirName
	TestPGLogFile                 = launcher.FixedRoot + "/" + launcher.RoleTestPGLog
	WorkloadIdentityDir           = RolesDir + "/" + launcher.WorkloadIdentityDirName
	ControllerWorkloadIdentityDir = launcher.FixedRoot + "/" + launcher.WorkloadIdentityDirName
	SessionWriterDir              = RolesDir + "/" + launcher.SessionWriterDirName
	HomeMountsDir                 = launcher.HomeMountsDir
	RoleProbeDir                  = launcher.FixedRoot + "/role-probe"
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

const GitHubDefaultKey = "github-default"

const GitHubPairsKey = "github-renames"

const PrepushRepositoriesKey = "prepush-repositories"

const (
	githubHostsPrefix  = "github-hosts-"
	githubConfigPrefix = "github-config-"
)

func ghKeyTail(dir string) string { return strings.Replace(dir, "/", ".", 1) }

func GitHubHostsKey(dir string) string { return githubHostsPrefix + ghKeyTail(dir) }

func GitHubConfigKey(dir string) string { return githubConfigPrefix + ghKeyTail(dir) }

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

// keyedPodName is the Sandbox of a task's own pod: a Kubernetes name holds 63 characters, and a
// task's id can hold more, so the name keeps the issue's and hashes the issue and task.
func keyedPodName(t claim.Token, issue, task string) string {
	sum := sha256.Sum256([]byte(issue + "\x00" + task))
	return keyedPodPrefix(t) + hex.EncodeToString(sum[:keyedPodHashLength/2])
}

func KeyedSandbox(t claim.Token, name string) bool {
	if _, _, issue := t.Cut(); !issue || name == SandboxName(t) {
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
	token, err := issueToken(project, issue)
	if err != nil {
		return "", err
	}
	return SandboxName(token), nil
}

func issueToken(project, issue string) (claim.Token, error) {
	normalized, err := claim.ProjectToken(project)
	if err != nil {
		return "", err
	}
	return claim.NewToken(normalized, issue, claim.RoleArchitect)
}

func CacheSandboxName(project string, repo ghrepo.Repository) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repo.String())))
	return dnsName("legion-"+project+"-cache-"+repo.Owner()+"-"+repo.Name(), maxNameLength-1-hashLength) + "-" + hex.EncodeToString(sum[:])[:hashLength]
}

func cacheSecretName(sandbox string) string { return sandbox + "-token" }

func cacheClaimName(sandbox string) string { return cacheVolume + "-" + sandbox }

func issueClaimName(sandbox string) string { return issueVolume + "-" + sandbox }

func IssueClaimName(t claim.Token) string { return issueClaimName(SandboxName(t)) }

func secretName(sandbox string) string { return sandbox + "-boot" }

func roleSecretName(sandbox string, role claim.Role) string {
	return sandbox + "-" + string(role) + "-boot"
}

func roleVolume(prefix string, role claim.Role) string {
	return claim.SlotVolume(prefix, claim.Agent(role))
}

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
