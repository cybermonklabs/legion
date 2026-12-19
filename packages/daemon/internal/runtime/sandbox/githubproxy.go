package sandbox

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A slot whose GitHub the deployment puts behind the secrets broker's proxy
// (runtime.kubernetes.agent_secrets.github) reaches GitHub through its own forwarder, `legion
// forwarder` (internal/githubproxy), which its shim starts with the generation: the forwarder asks
// the broker, with the slot's own key, for an hour's grant of the slot's secret names, writes each
// account's placeholder into a gh bundle under the generation's private directory, and carries
// the role's CONNECTs to GitHub's hosts to the broker's proxy port. The daemon mints no App token
// for such a slot and writes none into its pod; the role's environment names the forwarder in
// HTTPS_PROXY and https_proxy, and the bundle in LEGION_GH_OWNERS_DIR and GH_CONFIG_DIR.

// gitHubForwarderFile is the file of a generation's private directory holding the forwarder's
// flags as a JSON list, which the start command writes (launcherCommand) and the shim's
// --github-forwarder names.
const gitHubForwarderFile = "github-forwarder.json"

// forwarderPortBase is the loopback port before the first slot's forwarder's, and forwarderPortEnd
// the first port no forwarder takes. Every slot of an issue pod shares the pod's network namespace,
// and its slots run at once (each role's, each plan agent's, a parallel task's `implementer-2`), so
// the forwarder of each slot listens on a port of its own: forwarderPortBase plus one plus the
// slot's place among the pod's slots, in the order its launcher's command names them (builtRoles).
// That order is fixed for the pod's life, so every generation of a slot, and no other slot, takes
// the same port; the controller's pod, whose one slot is the controller's, has its own network
// namespace. The ports are below every range the kernel takes a connection's source port from, so
// no outgoing connection of the pod can hold one before the forwarder binds it: a gVisor pod's
// netstack starts its range at 16000 (gVisor's pkg/tcpip/ports firstEphemeral), Linux's default
// range is 32768-60999, and the load test takes 14000-15999 just under a gVisor pod's range
// (packages/envoy/loadtest/common.sh). A pod whose slot behind the proxy would take a port from
// forwarderPortEnd up is refused before it is built (gitHubBundles).
const (
	forwarderPortBase = 12800
	forwarderPortEnd  = 14000
)

// forwarderPort is the port of the forwarder of slot in a pod whose slots are slots, in its
// launcher's order (builtRoles), and whether it is below forwarderPortEnd. A slot slots does not
// hold yet takes the place after the last: prepare measures the start frame before issueSlots adds
// the launch's own slot, and any port below forwarderPortEnd is as long as another.
func forwarderPort(slots []claim.Role, slot claim.Role) (int, bool) {
	place := slices.Index(slots, slot)
	if place < 0 {
		place = len(slots)
	}
	port := forwarderPortBase + 1 + place
	return port, port < forwarderPortEnd
}

// forwarderAddress is the loopback address the forwarder of slot listens on in a pod whose slots
// are slots (forwarderPort), which the slot's HTTPS_PROXY names.
func forwarderAddress(slots []claim.Role, slot claim.Role) string {
	port, _ := forwarderPort(slots, slot)
	return "127.0.0.1:" + strconv.Itoa(port)
}

// proxyOwned are the proxy variables the runtime sets for a slot behind the broker's proxy
// (ghAgentEnv), which a launch spec may not set where the deployment puts any role there
// (specOwned).
var proxyOwned = map[string]bool{"HTTPS_PROXY": true, "https_proxy": true}

// withProxyOwned is owned and proxyOwned together, built once per owned set.
func withProxyOwned(owned map[string]bool) map[string]bool {
	names := maps.Clone(owned)
	maps.Copy(names, proxyOwned)
	return names
}

// runtimeOwnedComposedOrProxy, runtimeOwnedComposedExchangeOrProxy and
// runtimeOwnedComposedExchangeBrokerOrProxy are runtimeOwnedOrComposed,
// runtimeOwnedComposedOrExchange and runtimeOwnedComposedExchangeOrBroker with proxyOwned, what a
// launch spec may not set where the deployment puts any role's GitHub behind the proxy
// (specOwned).
var (
	runtimeOwnedComposedOrProxy               = withProxyOwned(runtimeOwnedOrComposed)
	runtimeOwnedComposedExchangeOrProxy       = withProxyOwned(runtimeOwnedComposedOrExchange)
	runtimeOwnedComposedExchangeBrokerOrProxy = withProxyOwned(runtimeOwnedComposedExchangeOrBroker)
)

// slotRole is the role whose entry of AgentSecrets.GitHub decides slot: the slot's own name where
// it is a role a launcher of the runtime runs (launcherRoles: Legion's six, each role the
// deployment defines, then the controller), and the role a numbered agent's slot is named for
// (claim.NumberedAgentRole: `implementer-2`'s `implementer`). A plan agent of any other name is
// named by no key the configuration can hold, so ok is false. The decision is the slot's and not
// the role its claim is on now: the slot's gh volume, fixed for the pod's life, is what holds or
// leaves out an App's tokens, and a claim keeps its slot across the roles its steps are on.
func (r *Runtime) slotRole(slot claim.Role) (claim.Role, bool) {
	if slices.Contains(r.launcherRoles(), slot) {
		return slot, true
	}
	return claim.NumberedAgentRole(string(slot), r.issueRoles)
}

// gitHubSecrets are the secret names the forwarder of slot asks the broker for: the deployment's
// entry for the slot's role (slotRole), none where it names none or enrolls no pod.
func (r *Runtime) gitHubSecrets(slot claim.Role) []string {
	if r.agentSecrets == nil {
		return nil
	}
	role, ok := r.slotRole(slot)
	if !ok {
		return nil
	}
	return r.agentSecrets.GitHub[role]
}

// proxiesGitHubIn is the one decision whether a generation started now in slot of a pod reaches
// GitHub through its forwarder: the generation holds the broker (enrollsIn), whose key the
// forwarder asks with; the deployment names secrets for the slot's role (gitHubSecrets); and the
// pod's gh volume of the slot projects no hosts directory of its Secret (ghProjectionOf), which is
// how a pod built with the slot behind the proxy, whose gh volume projects the deployment's trusted
// list alone (volumes), is told from one built with its App's tokens. A nil pod is a launch that
// builds the pod itself, which carries the configuration as it now reads. A slot in a kept pod
// built with its App's tokens is started as that pod was built, its tokens refreshed, until the pod
// is replaced (movedGhDirsOfKind, runtime.DriftGhProxy).
func (r *Runtime) proxiesGitHubIn(pod *corev1.PodSpec, slot claim.Role) bool {
	if !r.enrollsIn(pod, slot) || len(r.gitHubSecrets(slot)) == 0 {
		return false
	}
	if pod == nil {
		return true
	}
	projected, found := ghProjectionOf(&corev1.Pod{Spec: *pod}, slot)
	return found && len(projected.dirs) == 0
}

// proxiesGitHub is this launch's reading of that decision: of the live pod it keeps, as the launch
// read that pod's stored template when it began (keptPod.proxied), or of the pod it builds itself.
func (l launch) proxiesGitHub() bool {
	if l.kept != nil {
		return l.kept.proxied
	}
	return l.proxied
}

// forwarderListen is the loopback address l's forwarder listens on: its slot's in the pod l keeps,
// as that pod was built (keptPod.forwarder), or in the pod l builds (l.roles).
func (l launch) forwarderListen() string {
	if l.kept != nil {
		return l.kept.forwarder
	}
	return forwarderAddress(l.roles, launcherOf(l.slot()))
}

// gitHubProxyDir is the gh bundle a generation's forwarder writes, under the generation's own
// private directory, which the launcher makes before the shim starts and removes when the
// generation ends: no placeholder of a grant outlives the generation that asked for it.
func gitHubProxyDir(generation uint64) string {
	return generationDir(generation) + "/gh"
}

// proxyRoute is where a slot behind the proxy is routed, decided once in prepare: the account
// directory GH_CONFIG_DIR names and the configured renames its forwarder's bundle routes by, both
// by the rule the App-token bundle routes by (Options.GitHubRoute, appauth.Route), so a role
// routes one repository alike whichever bundle it reads. The directory is the one the issue's
// repository routes to and, for the controller, which works no repository, the first owner the
// daemon serves its pod's App (Options.GitHubDirs), "" where it serves none. It mints nothing.
func (r *Runtime) proxyRoute(spec runtime.SpawnSpec) (string, []ghrepo.Rename) {
	dir, pairs := r.gitHubRoute(spec.Repository)
	if spec.Role == claim.RoleController {
		dir = ""
		apps, err := podAppRoles(r.roleApps.Deployed, controllerPod{}.roles(r.issueRoles))
		if owners := ghOwnerDirs(r.gitHubDirs(ghrepo.Repository{}, apps)); err == nil && len(owners) > 0 {
			dir = slices.Min(owners)
		}
	}
	return dir, pairs
}

// forwarderFlags are the flags l's forwarder is started with (`legion forwarder`): its slot, its
// loopback address, the slot's secret names, a reason naming the slot and its issue (the grant's
// audit row names it), the hosts the broker's GitHub kind binds, the bundle it writes, the
// directory GH_CONFIG_DIR names and the renames (proxyRoute).
func (r *Runtime) forwarderFlags(l launch) []string {
	slot := launcherOf(l.slot())
	reason := fmt.Sprintf("GitHub access of the %s of %s, through its forwarder", slot, l.spec.Issue)
	if slot == claim.RoleController {
		reason = fmt.Sprintf("GitHub access of project %s's controller, through its forwarder", l.spec.Project)
	}
	flags := []string{"--role", string(slot), "--listen", l.forwarderListen()}
	for _, name := range r.gitHubSecrets(slot) {
		flags = append(flags, "--secret", name)
	}
	flags = append(flags, "--reason", reason)
	for _, host := range r.agentSecrets.GitHubHosts {
		flags = append(flags, "--github-host", host)
	}
	flags = append(flags, "--gh-dir", gitHubProxyDir(l.spec.Generation))
	if l.proxyDefault != "" {
		flags = append(flags, "--default-owner", l.proxyDefault)
	}
	for _, pair := range l.proxyPairs {
		flags = append(flags, "--rename", pair.From.String()+"="+pair.To.String())
	}
	return flags
}

// forwarderFile is forwarderFlags as the file the shim reads them from.
func (r *Runtime) forwarderFile(l launch) string {
	encoded, err := json.Marshal(r.forwarderFlags(l))
	if err != nil {
		panic(err) // a list of strings always encodes
	}
	return string(encoded)
}

// proxiesAnyGitHub is whether the deployment puts any role's GitHub behind the broker's proxy.
func (r *Runtime) proxiesAnyGitHub() bool {
	return r.agentSecrets != nil && len(r.agentSecrets.GitHub) > 0
}
