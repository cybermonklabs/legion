package sandbox

import (
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var ImageEnv = []string{"AWS_CA_BUNDLE", "CGO_ENABLED", "CODEGRAPH_NO_WAL_DEFER", "COREPACK_DEFAULT_TO_LATEST", "DO_NOT_TRACK", "HOME", "LEGION_LEAK_CHECK_TAG", "LEGION_OMP_PATH", "OMP_PROFILE", "PATH", "PUBLIC_LEAK_CHECK_GITLEAKS", "USER"}

type setter struct {
	who         string
	operatorMay bool
}

type PodExchange int

const (
	NoExchange PodExchange = iota
	ExchangeIdentity
	ExchangeAndBroker
)

func ExchangeOf(exchangeAudience string, broker bool) PodExchange {
	switch {
	case exchangeAudience == "":
		return NoExchange
	case broker:
		return ExchangeAndBroker
	}
	return ExchangeIdentity
}

func exchangeOf(agentSecrets *AgentSecrets, broker bool) PodExchange {
	if agentSecrets == nil {
		return NoExchange
	}
	return ExchangeOf(agentSecrets.ExchangeAudience, broker)
}

const agentDirVariable = "PI_CODING_AGENT_DIR"

func podVariables(pod Pod, launchSecrets []string, exchange PodExchange) map[string]setter {
	set := map[string]setter{}
	add := func(name, who string, operatorMay bool) {
		if _, taken := set[name]; !taken {
			set[name] = setter{who, operatorMay}
		}
	}
	for _, name := range sessionStoreVariables {
		add(name, "Legion sets to place the sessions a resume reads (runtime.kubernetes.session_store)", false)
	}
	add(ompsessions.DSNFileName, "is the name the providers volume mounts the session database's URL under (runtime.kubernetes.session_store)", false)
	add(ompdirs.ConfigRootVariable, "replaces the config root Oh My Pi keeps the agent directory and a session's path key under (Legion's runtime sets none)", false)
	add(agentDirVariable, "moves the agent directory Oh My Pi keeps a file session under (Legion's runtime sets none, and keeps every pod's sessions in the database runtime.kubernetes.session_store names)", false)
	add(launcher.TestPGVariable, "Legion's runtime sets in every role of an issue pod whose deployment serves the pod's own test database (runtime.kubernetes.test_postgres), and refuses here whether or not it does, since a pod env naming another server would point every test at it", false)
	const claude = "Legion's runtime sets for a role it launches on Claude Code (worker_backends)"
	for _, pair := range claudelaunch.Environment("") {
		name, _, _ := strings.Cut(pair, "=")
		add(name, claude, false)
	}
	add(claudelaunch.SessionVariable, claude, false)
	add(claudeRuntimeVariable, claude, false)
	for _, name := range runtime.CodexRuntimeVariables {
		add(name, "Legion's runtime sets for a role it launches on Codex (worker_backends)", false)
	}
	add(runtime.SessionExclusiveVariable, "Legion sets when assigning an ID to a fresh Oh My Pi session or resuming a recorded one", false)
	for _, name := range slices.Sorted(maps.Keys(composed)) {
		add(name, composed[name], true)
	}
	for _, name := range slices.Sorted(maps.Keys(runtimeOwned)) {
		add(name, "Legion's runtime sets in every pod", false)
	}
	for _, name := range slices.Sorted(maps.Keys(probeOwned)) {
		add(name, "Legion's runtime sets in the image probe's pod, to tell legion probe-image it is the daemon's boot run", false)
	}
	for _, name := range slices.Sorted(maps.Keys(launcherOwned)) {
		add(name, "Legion's pod launcher sets on every role it starts, to name the bytecode of the shared leak check its install built", false)
	}
	if exchange != NoExchange {
		for _, name := range slices.Sorted(maps.Keys(exchangeOwned)) {
			add(name, "Legion's runtime sets in every enrolled pod under runtime.kubernetes.agent_secrets.exchange_audience", false)
		}
	}
	if exchange == ExchangeAndBroker {
		for _, name := range slices.Sorted(maps.Keys(brokerOwned)) {
			add(name, "Legion's runtime sets in every pod that carries an exchange identity under dispatch_token_broker", false)
		}
	}
	for _, name := range ImageEnv {
		add(name, "the worker image sets (packages/daemon/docker/worker.Dockerfile ENV)", false)
	}
	for name := range (runtime.GitIdentity{}).Env() {
		add(name, "every launch sets (the git identity the role's GitHub App commits as)", false)
	}
	add(runtime.RoleIdentitiesVariable, "every launch sets (the identities of the issue's roles, which the push step reads)", false)
	add(runtime.RoleProfileVariable, "every launch sets (the role catalog the agent runs)", false)
	add(runtime.RoleTypeVariable, "the launch of a custom plan role sets (the role type that selects its skills and that the daemon uses to select prompt parts)", false)
	add(runtime.GeneratedRetroVariable, "the daemon sets only when it generates the retrospective", false)
	add(runtime.GitBaseURLVariable, "every launch sets where legion.yaml names git_base_url (the git origin's base URL, which a role's leak guard and a pod reviewer's role-init read)", false)
	add(workspace.GitOriginCAFileVariable, "every launch sets where legion.yaml names git_ca_file (the file holding the git origin's CA bundle)", false)
	for _, name := range launchSecrets {
		add(name+"_FILE", "every launch sets (the pointer to the launch secret "+name+")", false)
	}
	for _, v := range podsafety.Variables() {
		add(v.Name, "the pod baseline sets, and "+v.Reserved, false)
	}
	for name := range pod.Env {
		add(name, "runtime.kubernetes.pod.env sets", true)
	}
	return set
}

func CheckPod(pod Pod, issueRoles []claim.Role, providerKeys map[string]string, tools Tools, launchSecrets, providersSecrets []string, store ompsessions.Store, exchange PodExchange, blockWork bool) error {
	sessionDSNKey := store.DSNSecretKey()
	if slices.Contains(providersSecrets, sessionDSNKey) {
		return fmt.Errorf("runtime.kubernetes.session_dsn_secret %s is the providers Secret's key the pod mounts as the launch secret %s: name a key of its own for the session database's URL",
			sessionDSNKey, sessionDSNKey)
	}
	variables := podVariables(pod, launchSecrets, exchange)
	for _, name := range slices.Sorted(maps.Keys(pod.Env)) {
		if s := variables[name]; !s.operatorMay {
			return fmt.Errorf("runtime.kubernetes.pod.env sets %s, which %s", name, s.who)
		}
	}
	if value, set := pod.Env["DISPATCH_PUBLIC_URL"]; set && !dashboardURL(value) {
		return fmt.Errorf("runtime.kubernetes.pod.env sets DISPATCH_PUBLIC_URL to %s, which is not an http or https URL with no userinfo, a host that is a DNS name of ASCII letters, digits and hyphens, a dotted-quad IPv4 address or a bracketed IPv6 address, and any port from 1 to 65535: boot accepts only a dashboard address every agent's dispatch command reads", dashboardShown(value))
	}
	for _, role := range issueRoles {
		if !claim.IsPodSlot(claim.RoleAgentName(role)) {
			return fmt.Errorf("runtime.kubernetes role %s cannot name a physical slot: its volume names and annotation keys must end in a letter or digit", role)
		}
	}
	carriesIdentity := exchange != NoExchange
	volumes := legionVolumeNames(append(slices.Clone(issueRoles), claim.RoleController), carriesIdentity, blockWork)
	for i, volume := range pod.Volumes {
		if slices.Contains(volumes, volume.Name) {
			if volume.Name == workDiskMountVolume || volume.Name == workDiskStateVolume {
				return fmt.Errorf("runtime.kubernetes.pod.volumes[%d].name %s is reserved for Block work", i, volume.Name)
			}
			return fmt.Errorf("runtime.kubernetes.pod.volumes[%d].name %s is a volume Legion puts in every pod", i, volume.Name)
		}
		if claim := volume.PersistentVolumeClaim; claim != nil && legionClaim(claim.ClaimName) {
			return fmt.Errorf("runtime.kubernetes.pod.volumes[%d].persistent_volume_claim.name %s is a claim Legion makes for an issue's, a tree's or a repository cache's own volume: name a claim of your own", i, claim.ClaimName)
		}
	}
	imageOwned := append(imageOwnedPaths(), tools.GH, tools.Git, tools.JJ, tools.Legion)
	if tools.AgentSecrets != "" {
		imageOwned = append(imageOwned, tools.AgentSecrets)
	}
	if blockWork {
		imageOwned = append(imageOwned, workDiskLauncher, workDiskSeedTool)
	}
	owners := []struct {
		paths           []string
		owns, forbidden string
	}{
		{legionMountPaths(carriesIdentity, blockWork), "Legion mounts in every pod", "one of Legion's"},
		{imageOwned, "the worker image owns", "one of the image's"},
		{[]string{xdgStateHome}, "Legion reserves in the image's home directory", "Legion's reserved state home"},
	}
	for i, mount := range pod.VolumeMounts {
		for _, owner := range owners {
			for _, owned := range owner.paths {
				if spelled, ok := throughImageLinks(mount.MountPath, owned, overlaps); ok {
					if blockWork && owned == workDiskPath {
						return fmt.Errorf("runtime.kubernetes.pod.volume_mounts[%d].mount_path %s overlaps %s%s, which Legion reserves for Block work", i, mount.MountPath, owned, spelled)
					}
					return fmt.Errorf("runtime.kubernetes.pod.volume_mounts[%d].mount_path %s overlaps %s%s, which %s: a mount may be neither at, under, nor above %s",
						i, mount.MountPath, owned, spelled, owner.owns, owner.forbidden)
				}
			}
		}
		for _, covered := range roleNamespacePaths {
			if spelled, ok := throughImageLinks(mount.MountPath, covered, atOrAbove); ok {
				return fmt.Errorf("runtime.kubernetes.pod.volume_mounts[%d].mount_path %s is at or above %s%s, which every role's namespace in an issue pod covers with its own: mount under it instead",
					i, mount.MountPath, covered, spelled)
			}
		}
		for _, device := range roleReplacedPaths {
			if spelled, ok := throughImageLinks(mount.MountPath, device, overlaps); ok {
				return fmt.Errorf("runtime.kubernetes.pod.volume_mounts[%d].mount_path %s overlaps %s%s, which every role's namespace in an issue pod replaces with a filesystem of its own and carries no mount back onto: a mount may be neither at, under, nor above %s",
					i, mount.MountPath, device, spelled, device)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(providerKeys)) {
		if exchange == ExchangeAndBroker && (name == dispatchTokenKey || name == dispatchTokenKey+"_FILE") {
			return fmt.Errorf("provider_keys names %s, a Dispatch credential, under dispatch_token_broker: each role trades its pod's identity for its own Dispatch token, so the providers Secret may hold no shared one; remove the key", name)
		}
		if name == ompsessions.DSNFileName {
			return fmt.Errorf("provider_keys names %s, the file the providers volume mounts the session database's URL as (runtime.kubernetes.session_store): two of the volume's items would share that path", name)
		}
		shown, pointer := name, name+"_FILE"
		if redact.TokenShaped(name) {
			shown, pointer = tokenVariable, "(its name and _FILE)"
		}
		if s, set := variables[name]; set {
			return fmt.Errorf("provider_keys names %s, which %s: a provider key must name a variable nothing else in the pod sets", shown, s.who)
		}
		if s, set := variables[name+"_FILE"]; set {
			return fmt.Errorf("provider_keys names %s, whose pointer %s %s: the shim skips a key whose pointer the pod sets", shown, pointer, s.who)
		}
		if key := providerKeys[name]; slices.Contains(providersSecrets, key) {
			return fmt.Errorf("provider_keys names %s from the providers Secret's key %s, which the pod mounts as the launch secret %s: the shim would export that secret into Oh My Pi's environment as %s", shown, key, key, shown)
		}
		if key := providerKeys[name]; key == sessionDSNKey {
			return fmt.Errorf("provider_keys names %s from the providers Secret's key %s, which holds the session database's URL (runtime.kubernetes.session_dsn_secret): the shim would export that URL into Oh My Pi's environment as %s", shown, key, shown)
		}
	}
	return nil
}

// CheckProgramFile refuses a file of agent_programs that sets a variable which Legion, the worker image or
// provider_keys sets in the pod, or that names a variable other than those of RoleDirectories and the command for the
// model key. The launcher can drop or replace any other before it starts the program.
func CheckProgramFile(file shimwire.LauncherProgramFile, providerKeys map[string]string, launchSecrets []string, exchange PodExchange) error {
	taken := podVariables(Pod{}, launchSecrets, exchange)
	for name := range providerKeys {
		taken[name] = setter{who: "provider_keys names"}
	}
	variables := slices.Sorted(maps.Keys(file.Environment))
	for _, name := range append(slices.Clone(variables), file.RoleText) {
		if s, set := taken[name]; set {
			return fmt.Errorf("sets %s, which %s", name, s.who)
		}
	}
	given := append([]string{"$", "PI_CODING_AGENT_DIR", "OPERATOR_URL", "HELPER_MODELS"}, runtime.RoleDirectories...)
	if slices.Contains(launchSecrets, runtime.ClaudeModelKeyCommandSecret) {
		given = append(given, runtime.ClaudeModelKeyCommandFileVariable)
	}
	lacks := func(value string, given []string) (missing string) {
		os.Expand(value, func(name string) string {
			if !slices.Contains(given, name) {
				missing = name
			}
			return ""
		})
		return missing
	}
	for _, name := range variables {
		if missing := lacks(file.Environment[name], given); missing != "" {
			return fmt.Errorf("names $%s in %s, and a file can name only $%s", missing, name, strings.Join(given[1:], ", $"))
		}
	}
	if missing := lacks(file.Skills, append(slices.Clone(given), variables...)); missing != "" {
		return fmt.Errorf("names $%s in skills, which can name only $%s and the variables of environment", missing, strings.Join(given[1:], ", $"))
	}
	return nil
}

func PodVolumeWarnings(pod Pod, roles []claim.Role) []string {
	var warnings []string
	for i, volume := range pod.Volumes {
		prefix, agent := agentSlotVolumeForm(volume.Name, roles)
		if prefix == "" {
			continue
		}
		warnings = append(warnings, fmt.Sprintf("runtime.kubernetes.pod.volumes[%d].name %s uses the %s-<slot> form reserved for the controller and earlier issue pods; in the earlier issue-pod layout it collides with the slot of %s: rename the volume",
			i, volume.Name, prefix, agent))
	}
	return warnings
}

const tokenVariable = "a variable that holds a token's run"

func overlaps(a, b string) bool {
	return a == b || atOrAbove(a, b) || atOrAbove(b, a)
}

func atOrAbove(above, below string) bool {
	return above == below || above == "/" || strings.HasPrefix(below, above+"/")
}

func throughImageLinks(mount, guarded string, related func(mount, guarded string) bool) (spelled string, ok bool) {
	if related(mount, guarded) {
		return "", true
	}
	for _, m := range pathSpellings(mount) {
		for _, g := range pathSpellings(guarded) {
			if related(m, g) {
				return fmt.Sprintf(" (spelled %s against %s, through the worker image's directory links)", m, g), true
			}
		}
	}
	return "", false
}

func legionClaim(claim string) bool {
	for _, prefix := range []string{issueVolume + "-legion-", cacheVolume + "-legion-", "tree-legion-"} {
		if strings.HasPrefix(claim, prefix) {
			return true
		}
	}
	return strings.HasPrefix(claim, "legion-") && (strings.HasSuffix(claim, "-"+issueVolume) || strings.HasSuffix(claim, "-"+testPGVolume))
}

func dashboardShown(value string) string {
	if !strings.ContainsAny(value, "@?#") {
		return fmt.Sprintf("%+q", value)
	}
	return redact.URL(value)
}

func dashboardURL(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Opaque != "" || parsed.User != nil || natsurl.UserinfoPastHost(parsed) {
		return false
	}
	if port := parsed.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return false
		}
	}
	host := parsed.Hostname()
	if strings.HasPrefix(parsed.Host, "[") {
		address, err := netip.ParseAddr(host)
		return err == nil && address.Is6() && address.Zone() == ""
	}
	if address, err := netip.ParseAddr(host); err == nil {
		return address.Is4() && address.String() == host
	}
	return dashboardDNSName(host)
}

func dashboardDNSName(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, r := range host {
		if r > unicode.MaxASCII {
			return false
		}
	}
	labels := strings.Split(strings.ToLower(host), ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "xn--") {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	last := labels[len(labels)-1]
	return strings.Trim(last, "0123456789") != "" && !strings.HasPrefix(last, "0x")
}
