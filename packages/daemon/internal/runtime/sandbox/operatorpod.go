package sandbox

import (
	"fmt"
	"maps"
	"net/netip"
	"net/url"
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
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// ImageEnv are the variables the worker image's final stage sets (packages/daemon/docker/
// worker.Dockerfile, ENV), which every container inherits, and which a pod's env therefore may not
// override: AWS_CA_BUNDLE points the AWS CLI at Debian's system root bundle (the Dockerfile's ENV
// comment says why);
// CGO_ENABLED=0 keeps cgo off by default in every process that inherits the image's environment,
// the image's gcc on PATH notwithstanding, so a role opts in per command (`CGO_ENABLED=1 go test
// -race …`) rather than a deployment for every build; COREPACK_DEFAULT_TO_LATEST=0 keeps the
// corepack shims on the pnpm and yarn their corepack ships; HOME and OMP_PROFILE place Oh My Pi's
// profile, whose models and settings the image carries and whose sessions a pod never writes,
// every session being a row in the session database; LEGION_OMP_PATH is the Oh My Pi the image
// probe proves the workers run; DO_NOT_TRACK=1 is CodeGraph's telemetry and update-check opt-out;
// CODEGRAPH_NO_WAL_DEFER=1 keeps SQLite's own checkpoint interval during a role's CodeGraph sync,
// whose write-ahead log otherwise grew past 1 GiB (INFRA-5717 R3);
// LEGION_LEAK_CHECK_TAG is the tag of the shared public leak check the daemon reads and pushes to
// the pod's launcher, which installs it once for the pod before any role starts
// (launchers.serveLeakCheck); it is the image's pin and no deployment's to move;
// PATH, which the runtime sets as well; and USER, the runtime user's name, legion, which the
// skill-scenario rig's scripts read. TestImageEnvIsWhatTheWorkerImageSets holds the list to
// the Dockerfile.
var ImageEnv = []string{"AWS_CA_BUNDLE", "CGO_ENABLED", "CODEGRAPH_NO_WAL_DEFER", "COREPACK_DEFAULT_TO_LATEST", "DO_NOT_TRACK", "HOME", "LEGION_LEAK_CHECK_TAG", "LEGION_OMP_PATH", "OMP_PROFILE", "PATH", "USER"}

type setter struct {
	who         string
	operatorMay bool
}

// PodExchange is what a deployment's pods trade at the secrets broker, which decides what of a
// pod Legion reserves (CheckPod, Runtime.specOwned): nothing, where the deployment names no
// exchange audience (NoExchange); the exchange identity, where it names one
// (runtime.kubernetes.agent_secrets.exchange_audience), whose variables (exchangeOwned), volume
// and mount path are then Legion's (ExchangeIdentity); or that identity and, under
// dispatch_token_broker, DISPATCH_TOKEN_BROKER (brokerOwned) beside it (ExchangeAndBroker).
// The loader refuses a broker without an exchange audience.
type PodExchange int

const (
	NoExchange PodExchange = iota
	ExchangeIdentity
	ExchangeAndBroker
)

// ExchangeOf is the PodExchange of a deployment that names exchangeAudience ("" for none) and sets
// dispatch_token_broker where broker is true. A broker beside no audience is NoExchange, which is
// what a pod carrying no identity to trade reserves.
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
	add(slackChannelsVariable, "Legion's runtime sets for the controller it launches, from the project's slack_channels alone", false)
	add(launcher.TestPGVariable, "Legion's runtime sets in every role of an issue pod whose deployment serves the pod's own test database (runtime.kubernetes.test_postgres), and refuses here whether or not it does, since a pod env naming another server would point every test at it", false)
	const claude = "Legion's runtime sets for a role it launches on Claude Code (worker_backends)"
	for _, pair := range claudelaunch.Environment("") {
		name, _, _ := strings.Cut(pair, "=")
		add(name, claude, false)
	}
	add(claudelaunch.SessionVariable, claude, false)
	add(runtime.SessionExclusiveVariable, "Legion's runtime sets on every launch that resumes a recorded Oh My Pi session, to hold it to that session", false)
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

// CheckPod refuses a piece of the operator's pod (runtime.kubernetes.pod) or a provider key that
// collides with what Legion puts in a pod, naming both. A variable the runtime, the image, or every
// launch sets would reach the agent's container twice, and one that places Oh My Pi's sessions
// would move them off the store Legion resumes them from; a volume name would be in the pod twice;
// a persistent_volume_claim naming one of Legion's own claims (legionClaim) would hand every pod an
// issue's workspace, an issue pod's test cluster or a repository cache;
// a mount at, under, or above a path Legion mounts, the image owns (imageOwnedPaths), or a tool
// runs from hides it or is hidden by it; and a mount at, under, or above xdgStateHome
// (/home/legion/.local/state), the path Legion reserves in the image's home directory: no role's
// agent keeps its Oh My Pi state there any more — each role has a separate state home, under the
// issue's scratch on its volume (roleStateHome), which legionMountPaths already fences through
// TreeRoot — and the image makes nothing there either, but Legion names it to the issue pod's
// workspace-init (xdgEnvironment), so an operator's mount over it is refused here, at
// `legion config check`, rather than left to surprise someone in a pod. (An operator's
// pod.VolumeMounts reaches the launcher containers and the image probe's and no init container, so
// this row speaks for the name rather than for workspace-init.) A provider key must name a
// variable nothing else in the pod sets, since the shim refuses one its own environment names
// and would replace one Oh My
// Pi's environment gains after (the pod baseline), and skips one whose `<NAME>_FILE` pointer the
// pod sets (shim.ReadProviderEnv); and it must read neither a providers secret's key nor the
// providers Secret's key that holds the session database's URL (Store.DSNSecretKey, which the
// postgres store alone has: under cloudsql-iam each pod signs in as itself, or as the service
// account it impersonates, and mounts no session key at all), which the shim would export into Oh
// My Pi's environment under the provider key's name. issueRoles are the roles of an issue pod of
// the deployment, Legion's six and each role of `roles` in any order: their own volumes and the
// controller's, whose launchers a pod of the deployment can run, the operator's may not name.
// launchSecrets are the secrets every launch's
// spec carries, by name, and providersSecrets those of them the providers Secret carries, none of
// which may be the session database's URL key. exchange is what the deployment's pods trade
// (PodExchange): only where they carry the exchange identity are its variables (exchangeOwned),
// volume and mount path Legion's, and refused; a deployment that names no exchange audience keeps
// them the operator's, as before the key existed. Only under ExchangeAndBroker, where it sets
// dispatch_token_broker, is DISPATCH_TOKEN_BROKER (brokerOwned) Legion's and refused in the same
// way. CheckPod refuses a provider key DISPATCH_TOKEN or
// DISPATCH_TOKEN_FILE whatever the exchange, since the runtime owns DISPATCH_TOKEN_FILE, the
// token's pointer. Under ExchangeAndBroker it gives the broker's own reason for the two keys: each
// role trades its pod's identity for its own Dispatch token, so the providers Secret may hold no
// shared one. The shim refuses the two keys at each start under DISPATCH_TOKEN_BROKER=1 as well
// (shim.ReadProviderEnv), as the last check. A volume named as the slot volume of an agent a plan
// can name beside its role's own, such as `state-implementer-2`, is taken here, and
// PodVolumeWarnings warns of it. configure runs it, and the daemon before its boot and for
// `legion config check`.
func CheckPod(pod Pod, issueRoles []claim.Role, providerKeys map[string]string, tools Tools, launchSecrets, providersSecrets []string, store ompsessions.Store, exchange PodExchange) error {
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
	volumes := legionVolumeNames(append(slices.Clone(issueRoles), claim.RoleController), carriesIdentity)
	for i, volume := range pod.Volumes {
		if slices.Contains(volumes, volume.Name) {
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
	owners := []struct {
		paths           []string
		owns, forbidden string
	}{
		{legionMountPaths(carriesIdentity), "Legion mounts in every pod", "one of Legion's"},
		{imageOwned, "the worker image owns", "one of the image's"},
		{[]string{xdgStateHome}, "Legion reserves in the image's home directory", "Legion's reserved state home"},
	}
	for i, mount := range pod.VolumeMounts {
		for _, owner := range owners {
			for _, owned := range owner.paths {
				if spelled, ok := throughImageLinks(mount.MountPath, owned, overlaps); ok {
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

// PodVolumeWarnings are the warnings of the operator's pod volumes (runtime.kubernetes.pod.volumes)
// named as a volume Legion gives the slot of an agent an issue's plan can name beside its role's
// own (agentSlotVolumeForm): `<prefix>-<role>-<n>`, a numbered agent's name of a role of roles,
// the role cut so that the name holds at most 32 bytes (claim.NumberedAgentName), such as
// `state-implementer-2`. The slot of such an agent, which has the agent's name, would hold a volume
// of that name beside the operator's, which Kubernetes refuses when it builds the pod, and no check
// at the daemon's boot can see the plans that come later. An operator's configuration may already
// hold such a name, so the daemon takes it with a warning, and register_plan refuses each plan
// whose agent would take it (plan.Validate, over the volume names config.Config.Deployment hands
// it). A role's own slot volume gets no warning, since CheckPod refuses it for each role a
// launcher runs, and neither does the slot volume of an agent of a role no deployment defines yet,
// such as `gh-cache` where no role is `cache`: register_plan refuses the plan that defines a role
// `cache`. roles are the roles of an issue the deployment defines, Legion's and its own.
func PodVolumeWarnings(pod Pod, roles []claim.Role) []string {
	var warnings []string
	for i, volume := range pod.Volumes {
		prefix, agent := agentSlotVolumeForm(volume.Name, roles)
		if prefix == "" {
			continue
		}
		warnings = append(warnings, fmt.Sprintf("runtime.kubernetes.pod.volumes[%d].name %s has the form %s-<slot> of a volume Legion gives each slot of a pod, and collides with the %s volume of the slot of an agent named %s wherever an issue's plan names one, and Kubernetes refuses a pod with two volumes of one name: rename the volume",
			i, volume.Name, prefix, prefix, agent))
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
