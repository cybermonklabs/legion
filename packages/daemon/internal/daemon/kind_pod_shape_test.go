package daemon

// What the kind rig's Stage 4b tests (stage4b_kind_live_test.go, on kind_tree_rig_live_test.go's
// rig) read of a pod, and the judgements they make of what they read that need no cluster: the
// issue pod's shape (stage4bPodShape), a role's gh bundle as its namespaces list it
// (stage4bGhBundleProblems) and the open children a WAITING_ON_CHILDREN refusal names
// (stage4bRefusedChildren). Each judgement is the one the deleted stage4b-sandbox-tree.sh made
// in jq or sh (shape_problems with lib/stage4b-pods.jq's reservation_problems, assert_gh_files,
// refusals_waiting). They live outside the e2e tag, beside their unit tests, so the package's
// ordinary tests hold each rule against a pod that keeps it and one that breaks it.

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// stage4bRolesDir is the roles directory of an issue pod's roles container, under which each
// role's own volumes mount, read by the gh checks and the boot token's reads.
const stage4bRolesDir = "/var/run/legion/roles"

// The names and paths an issue pod's shape is read by (shape_problems).
const (
	// stage4bModelsMount is where the roles container mounts the operator route's models.yml:
	// under the home mounts directory, which each role's namespaces bind back into the home.
	stage4bModelsMount = "/var/run/legion/home/.omp/profiles/legion/agent/models.yml"
	// stage4bProvisionDir is where workspace-init alone mounts the provisioning Secret.
	stage4bProvisionDir = "/var/run/legion/provision"
	// stage4bPoolKey is the retired Legion node pool's label and taint key, which no pod selects
	// or tolerates since the pods share the cluster's general nodes.
	stage4bPoolKey = "legion.dev/pool"
	// stage4bCredentialHelper is the git credential helper workspace-init's clone runs.
	stage4bCredentialHelper = "!legion git-credential"
	// stage4bInitContainer is an issue pod's one init container.
	stage4bInitContainer = "workspace-init"
)

// stage4bRoles is every workflow role of an issue pod, each of which holds a gh volume of its own.
var stage4bRoles = []string{"architect", "planner", "implementer", "tester", "reviewer", "merger"}

// stage4bOwner is a lowercased GitHub login, the name of a gh bundle's directory
// (ghconfig.IsOwner): a letter or digit, then up to 38 letters, digits, hyphens and underscores.
var stage4bOwner = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,38}$`)

// stage4bHostsKey is a role Secret's key holding an owner's hosts.yml.
var stage4bHostsKey = regexp.MustCompile(`^github-hosts-([a-z0-9][a-z0-9_-]{0,38})$`)

// kindPod is what the checkpoints read of a pod.
type kindPod struct {
	Metadata struct {
		Name   string            `json:"name"`
		UID    string            `json:"uid"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		NodeName                     string              `json:"nodeName"`
		RuntimeClassName             string              `json:"runtimeClassName"`
		ServiceAccountName           string              `json:"serviceAccountName"`
		AutomountServiceAccountToken *bool               `json:"automountServiceAccountToken"`
		NodeSelector                 map[string]string   `json:"nodeSelector"`
		Tolerations                  []kindToleration    `json:"tolerations"`
		Affinity                     json.RawMessage     `json:"affinity"`
		ShareProcessNamespace        *bool               `json:"shareProcessNamespace"`
		SecurityContext              kindSecurityContext `json:"securityContext"`
		Volumes                      []kindVolume        `json:"volumes"`
		Containers                   []kindContainer     `json:"containers"`
		InitContainers               []kindContainer     `json:"initContainers"`
	} `json:"spec"`
	Status struct {
		Phase             string                `json:"phase"`
		QOSClass          string                `json:"qosClass"`
		ContainerStatuses []kindContainerStatus `json:"containerStatuses"`
	} `json:"status"`
}

// kindToleration is what the checkpoints read of a pod's toleration.
type kindToleration struct {
	Key string `json:"key"`
}

// kindSecurityContext is what the checkpoints read of a pod's or a container's security context.
type kindSecurityContext struct {
	RunAsNonRoot             *bool `json:"runAsNonRoot"`
	AllowPrivilegeEscalation *bool `json:"allowPrivilegeEscalation"`
	SeccompProfile           *struct {
		Type string `json:"type"`
	} `json:"seccompProfile"`
	Capabilities *struct {
		Drop []string `json:"drop"`
	} `json:"capabilities"`
}

// kindVolume is what the checkpoints read of a pod's volume.
type kindVolume struct {
	Name      string `json:"name"`
	ConfigMap *struct {
		Name string `json:"name"`
	} `json:"configMap"`
	Secret    *kindSecretVolume `json:"secret"`
	Projected *struct {
		Sources []struct {
			ServiceAccountToken *struct {
				Audience string `json:"audience"`
			} `json:"serviceAccountToken"`
		} `json:"sources"`
	} `json:"projected"`
}

// kindSecretVolume is what the checkpoints read of a Secret volume.
type kindSecretVolume struct {
	SecretName  string        `json:"secretName"`
	DefaultMode *int          `json:"defaultMode"`
	Items       []kindKeyPath `json:"items"`
}

// kindKeyPath is one key of a Secret volume and the path it is projected at.
type kindKeyPath struct {
	Key  string `json:"key"`
	Path string `json:"path"`
}

// kindVolumeMount is what the checkpoints read of a container's volume mount.
type kindVolumeMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mountPath"`
	ReadOnly  bool   `json:"readOnly"`
}

// kindContainerStatus is what the checkpoints read of a container's status.
type kindContainerStatus struct {
	Name         string `json:"name"`
	ContainerID  string `json:"containerID"`
	Ready        bool   `json:"ready"`
	RestartCount int    `json:"restartCount"`
}

// kindContainer is what the checkpoints read of a container.
type kindContainer struct {
	Name    string   `json:"name"`
	Command []string `json:"command"`
	Args    []string `json:"args"`
	Env     []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"env"`
	VolumeMounts    []kindVolumeMount   `json:"volumeMounts"`
	SecurityContext kindSecurityContext `json:"securityContext"`
	Resources       struct {
		Requests map[string]string `json:"requests"`
		Limits   map[string]string `json:"limits"`
	} `json:"resources"`
}

// rolesContainer is the pod's roles container's id and restart count, which a role's kill and
// relaunch keeps and a launcher's end changes for every role.
func (p kindPod) rolesContainer() string {
	for _, status := range p.Status.ContainerStatuses {
		if status.Name == runtime.IssuePodContainer {
			return fmt.Sprintf("%s (restarts %d)", status.ContainerID, status.RestartCount)
		}
	}
	return ""
}

// connect is the --connect the pod's launcher dials, from the roles container's command.
func (p kindPod) connect() string {
	for _, container := range p.Spec.Containers {
		argv := append(slices.Clone(container.Command), container.Args...)
		if i := slices.Index(argv, "--connect"); i >= 0 && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	return ""
}

// stage4bShape is what an issue pod of a run is held to beside the rules every issue pod keeps:
// the worker stream its launcher was handed when it was created, the ServiceAccount, the model
// token's audience and the ConfigMap the operator route's pod block names, and the issue pod's
// reservation as the daemon's loader settled the run's file.
type stage4bShape struct {
	stream, account, audience, route string
	reservation                      config.Reservation
}

// stage4bPodShape is every departure of pod from an issue pod's shape, as the deleted script's
// shape_problems judged one: the gvisor runtime class; the operator's ServiceAccount, no automounted
// token and one projected token, the model gateway's; the one container `roles` and the one init
// container workspace-init; one volume of the operator route's ConfigMap, whose models.yml the
// roles container mounts where every role's profile reads it; no selector or toleration of the
// retired Legion pool; every container restricted; the launcher dialling the stream it was
// handed; the provisioning Secret mounted in workspace-init alone; each role's gh volume projecting
// its own role Secret's gh keys, an owner's hosts.yml and config.yml for each owner beside the
// renames file, at mode 0440, mounted read-only under that role's directory of the roles
// directory alone and by no init container; no shared process namespace; workspace-init's clone
// helper `legion git-credential`; and every container, the init container included, reserving the
// issue pod's reservation, cpu and memory as both request and limit and ephemeral-storage as a
// request no greater than its limit, so the pod is Guaranteed and asks nothing of its placement.
func stage4bPodShape(pod kindPod, want stage4bShape) []string {
	var departures []string
	depart := func(format string, args ...any) {
		departures = append(departures, "pod "+pod.Metadata.Name+": "+fmt.Sprintf(format, args...))
	}
	spec := pod.Spec
	if spec.RuntimeClassName != "gvisor" {
		depart("runtime class %q, not gvisor", spec.RuntimeClassName)
	}
	if spec.ServiceAccountName != want.account {
		depart("serviceAccountName %q, not the operator's %q", spec.ServiceAccountName, want.account)
	}
	if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
		depart("automountServiceAccountToken is not false")
	}
	var audiences []string
	volumes := map[string]kindVolume{}
	var routeVolumes []string
	for _, volume := range spec.Volumes {
		volumes[volume.Name] = volume
		if volume.ConfigMap != nil && volume.ConfigMap.Name == want.route {
			routeVolumes = append(routeVolumes, volume.Name)
		}
		if volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			if source.ServiceAccountToken != nil {
				audiences = append(audiences, source.ServiceAccountToken.Audience)
			}
		}
	}
	if !slices.Equal(audiences, []string{want.audience}) {
		depart("projected ServiceAccount tokens for audiences %q, not the one token for the model gateway's %q", audiences, want.audience)
	}
	if names := stage4bContainerNames(spec.Containers); !slices.Equal(names, []string{runtime.IssuePodContainer}) {
		depart("containers %q, want only %q", names, runtime.IssuePodContainer)
	}
	if names := stage4bContainerNames(spec.InitContainers); !slices.Equal(names, []string{stage4bInitContainer}) {
		depart("init containers %q, want only %q", names, stage4bInitContainer)
	}
	var roles kindContainer
	if i := slices.IndexFunc(spec.Containers, func(c kindContainer) bool { return c.Name == runtime.IssuePodContainer }); i >= 0 {
		roles = spec.Containers[i]
	}
	if len(routeVolumes) != 1 {
		depart("volumes %q of the route ConfigMap %s, want one", routeVolumes, want.route)
	} else if n := len(slices.DeleteFunc(slices.Clone(roles.VolumeMounts), func(m kindVolumeMount) bool {
		return m.Name != routeVolumes[0] || m.MountPath != stage4bModelsMount
	})); n != 1 {
		depart("the roles container mounts models.yml of %s at %s %d times, want once", want.route, stage4bModelsMount, n)
	}
	if value, ok := spec.NodeSelector[stage4bPoolKey]; ok {
		depart("nodeSelector %s=%s: a Legion pod selects no Legion pool", stage4bPoolKey, value)
	}
	if slices.ContainsFunc(spec.Tolerations, func(t kindToleration) bool { return t.Key == stage4bPoolKey }) {
		depart("a toleration of %s: a Legion pod tolerates no Legion pool taint", stage4bPoolKey)
	}
	for _, container := range append(slices.Clone(spec.InitContainers), spec.Containers...) {
		if problem := stage4bUnrestricted(container.SecurityContext, spec.SecurityContext); problem != "" {
			depart("container %s is not restricted: %s", container.Name, problem)
		}
	}
	if got := pod.connect(); got != want.stream {
		depart("launcher dials %s, not advertise_host at %s", got, want.stream)
	}
	for _, container := range spec.InitContainers {
		for _, mount := range container.VolumeMounts {
			if container.Name != stage4bInitContainer && mount.MountPath == stage4bProvisionDir {
				depart("init container %s mounts the provision volume, which workspace-init alone mounts", container.Name)
			}
			if strings.HasPrefix(mount.Name, "gh-") {
				depart("init container %s mounts %s", container.Name, mount.Name)
			}
		}
	}
	var ghMounts, wantGhMounts []string
	for _, mount := range roles.VolumeMounts {
		if mount.MountPath == stage4bProvisionDir {
			depart("the roles container mounts the provision volume")
		}
		if strings.HasPrefix(mount.Name, "gh-") {
			ghMounts = append(ghMounts, fmt.Sprintf("%s at %s read-only %t", mount.Name, mount.MountPath, mount.ReadOnly))
		}
	}
	for _, role := range stage4bRoles {
		wantGhMounts = append(wantGhMounts, fmt.Sprintf("gh-%s at %s/%s/gh read-only true", role, stage4bRolesDir, role))
		departures = append(departures, stage4bGhVolumeProblems(pod.Metadata.Name, role, volumes)...)
	}
	sort.Strings(ghMounts)
	sort.Strings(wantGhMounts)
	if !slices.Equal(ghMounts, wantGhMounts) {
		depart("the roles container mounts gh volumes %q, want each gh-<role> alone, read-only at %s/<role>/gh", ghMounts, stage4bRolesDir)
	}
	if spec.ShareProcessNamespace != nil && *spec.ShareProcessNamespace {
		depart("shareProcessNamespace is set")
	}
	for _, container := range spec.InitContainers {
		if container.Name != stage4bInitContainer {
			continue
		}
		helper := "absent"
		if i := slices.Index(container.Command, "--credential-helper"); i >= 0 && i+1 < len(container.Command) {
			helper = container.Command[i+1]
		}
		if helper != stage4bCredentialHelper {
			depart("the --credential-helper of workspace-init is %s, not %s", helper, stage4bCredentialHelper)
		}
	}
	for _, container := range append(slices.Clone(spec.InitContainers), spec.Containers...) {
		departures = append(departures, stage4bReservationProblems(pod.Metadata.Name, container, want.reservation)...)
	}
	if pod.Status.QOSClass != "Guaranteed" {
		depart("qosClass %s, not Guaranteed", pod.Status.QOSClass)
	}
	if len(spec.Affinity) > 0 && string(spec.Affinity) != "null" {
		depart("affinity %s: a Legion pod asks nothing of its placement beyond the operator's scheduling", spec.Affinity)
	}
	return departures
}

// stage4bContainerNames is the names of containers, in order.
func stage4bContainerNames(containers []kindContainer) []string {
	names := []string{}
	for _, container := range containers {
		names = append(names, container.Name)
	}
	return names
}

// stage4bUnrestricted is how a container's security context, read over its pod's, departs from
// Pod Security "restricted", "" when it does not: no privilege escalation, a non-root user and
// the RuntimeDefault seccomp profile, each of the last two set on the container or on the pod, and
// every capability dropped.
func stage4bUnrestricted(container, pod kindSecurityContext) string {
	nonRoot := container.RunAsNonRoot
	if nonRoot == nil {
		nonRoot = pod.RunAsNonRoot
	}
	seccomp := pod.SeccompProfile
	if container.SeccompProfile != nil {
		seccomp = container.SeccompProfile
	}
	var drop []string
	if container.Capabilities != nil {
		drop = container.Capabilities.Drop
	}
	var problems []string
	if container.AllowPrivilegeEscalation == nil || *container.AllowPrivilegeEscalation {
		problems = append(problems, "allowPrivilegeEscalation is not false")
	}
	if nonRoot == nil || !*nonRoot {
		problems = append(problems, "runAsNonRoot is not true")
	}
	if seccomp == nil || seccomp.Type != "RuntimeDefault" {
		problems = append(problems, "the seccomp profile is not RuntimeDefault")
	}
	if !slices.Equal(drop, []string{"ALL"}) {
		problems = append(problems, fmt.Sprintf("capabilities drop %q, not [ALL]", drop))
	}
	return strings.Join(problems, ", ")
}

// stage4bGhVolumeProblems is each way role's gh volume among volumes, by name, departs from its
// shape in the pod named pod: gh-<role> projects the role Secret its launcher token comes from
// (launcher-<role>'s), an owner's hosts.yml and config.yml for each owner it holds beside the
// one renames file in the root and nothing else, at mode 0440.
func stage4bGhVolumeProblems(pod, role string, volumes map[string]kindVolume) []string {
	gh, ok := volumes["gh-"+role]
	if !ok {
		return []string{fmt.Sprintf("pod %s: no gh-%s volume", pod, role)}
	}
	var problems []string
	own := ""
	if launcher, ok := volumes["launcher-"+role]; ok && launcher.Secret != nil {
		own = launcher.Secret.SecretName
	}
	secret := gh.Secret
	if secret == nil {
		secret = &kindSecretVolume{}
	}
	if own == "" || secret.SecretName != own {
		problems = append(problems, fmt.Sprintf("pod %s: gh-%s projects Secret %q, not the role Secret %q its launcher token comes from", pod, role, secret.SecretName, own))
	}
	items := map[string]string{}
	var owners []string
	for _, item := range secret.Items {
		items[item.Key] = item.Path
		if found := stage4bHostsKey.FindStringSubmatch(item.Key); found != nil {
			owners = append(owners, found[1])
		}
	}
	want := map[string]string{"github-renames": "renames.txt"}
	for _, owner := range owners {
		want["github-hosts-"+owner] = owner + "/hosts.yml"
		want["github-config-"+owner] = owner + "/config.yml"
	}
	if len(owners) == 0 || len(secret.Items) != 2*len(owners)+1 || !maps.Equal(items, want) {
		problems = append(problems, fmt.Sprintf("pod %s: gh-%s projects %v, not <owner>/hosts.yml and <owner>/config.yml for each owner beside renames.txt", pod, role, secret.Items))
	}
	if secret.DefaultMode == nil || *secret.DefaultMode != 0o440 {
		problems = append(problems, fmt.Sprintf("pod %s: gh-%s has no defaultMode 0440", pod, role))
	}
	return problems
}

// stage4bReservationProblems is each way container of the pod named pod departs from the issue
// pod's reservation (the deleted lib/stage4b-pods.jq's reservation_problems): cpu, memory and
// ephemeral-storage each set as a request and a limit; cpu and memory requested as their limits;
// ephemeral-storage requested no more than its limit; and each value the reservation's.
func stage4bReservationProblems(pod string, container kindContainer, want config.Reservation) []string {
	requests, limits := container.Resources.Requests, container.Resources.Limits
	for _, kind := range []string{"cpu", "memory", "ephemeral-storage"} {
		if _, err := resource.ParseQuantity(requests[kind]); err != nil {
			return []string{fmt.Sprintf("pod %s: container %s reserves requests %v and limits %v, want cpu, memory and ephemeral-storage as both", pod, container.Name, requests, limits)}
		}
		if _, err := resource.ParseQuantity(limits[kind]); err != nil {
			return []string{fmt.Sprintf("pod %s: container %s reserves requests %v and limits %v, want cpu, memory and ephemeral-storage as both", pod, container.Name, requests, limits)}
		}
	}
	var problems []string
	for _, kind := range []string{"cpu", "memory"} {
		if !stage4bSameQuantity(requests[kind], limits[kind]) {
			problems = append(problems, fmt.Sprintf("pod %s: container %s requests %s %q, limited to %q", pod, container.Name, kind, requests[kind], limits[kind]))
		}
	}
	request, limit := resource.MustParse(requests["ephemeral-storage"]), resource.MustParse(limits["ephemeral-storage"])
	if request.Cmp(limit) > 0 {
		problems = append(problems, fmt.Sprintf("pod %s: container %s requests ephemeral-storage %q over its limit %q", pod, container.Name, requests["ephemeral-storage"], limits["ephemeral-storage"]))
	}
	if !stage4bSameQuantity(requests["cpu"], want.CPURequest) || !stage4bSameQuantity(limits["cpu"], want.CPU) ||
		!stage4bSameQuantity(requests["memory"], want.MemoryRequest) || !stage4bSameQuantity(limits["memory"], want.Memory) ||
		!stage4bSameQuantity(requests["ephemeral-storage"], want.EphemeralStorageRequest) || !stage4bSameQuantity(limits["ephemeral-storage"], want.EphemeralStorage) {
		problems = append(problems, fmt.Sprintf("pod %s: container %s reserves cpu %s of %s, memory %s of %s, ephemeral-storage %s of %s, not the configured issue reservation cpu %s of %s, memory %s of %s, ephemeral-storage %s of %s",
			pod, container.Name, requests["cpu"], limits["cpu"], requests["memory"], limits["memory"], requests["ephemeral-storage"], limits["ephemeral-storage"],
			want.CPURequest, want.CPU, want.MemoryRequest, want.Memory, want.EphemeralStorageRequest, want.EphemeralStorage))
	}
	return problems
}

// stage4bSameQuantity is whether two quantities are set and equal.
func stage4bSameQuantity(a, b string) bool {
	x, err1 := resource.ParseQuantity(a)
	y, err2 := resource.ParseQuantity(b)
	return err1 == nil && err2 == nil && x.Cmp(y) == 0
}

// stage4bGhBundleProblems is each way a role's gh bundle, as its namespaces list it, departs from
// its shape (assert_gh_files): root is `ls -A` of the bundle's root and owned of owner's directory,
// one entry a line. The root holds owner's directory, the kubelet's `..data` of the whole-volume
// projection the refresh rewrites in place, the renames file, and nothing else but other owners'
// directories and the kubelet's own `..` entries; owner's directory holds config.yml and hosts.yml
// and nothing else, since a bundle holds no directory for a repository.
func stage4bGhBundleProblems(owner, root, owned string) []string {
	var problems []string
	rootEntries, ownedEntries := strings.Fields(root), strings.Fields(owned)
	for _, want := range []string{owner, "..data", "renames.txt"} {
		if !slices.Contains(rootEntries, want) {
			problems = append(problems, fmt.Sprintf("the bundle's root lacks %s; it holds %q", want, rootEntries))
		}
	}
	for _, entry := range rootEntries {
		if !strings.HasPrefix(entry, "..") && entry != "renames.txt" && !stage4bOwner.MatchString(entry) {
			problems = append(problems, fmt.Sprintf("the bundle's root holds %s, which is neither an owner's directory, the renames file nor the kubelet's", entry))
		}
	}
	for _, want := range []string{"config.yml", "hosts.yml"} {
		if !slices.Contains(ownedEntries, want) {
			problems = append(problems, fmt.Sprintf("%s's directory lacks %s; it holds %q", owner, want, ownedEntries))
		}
	}
	for _, entry := range ownedEntries {
		if entry != "config.yml" && entry != "hosts.yml" {
			problems = append(problems, fmt.Sprintf("%s's directory holds %s beside its two gh files", owner, entry))
		}
	}
	return problems
}

// stage4bRefusalOpening opens the list of open children a WAITING_ON_CHILDREN refusal names
// (workflow's waitingRefusal), which no other text of the daemon carries.
const stage4bRefusalOpening = "waits in awaiting_children on these open Dispatch children of it: "

// stage4bRefusedChildren is the open children each WAITING_ON_CHILDREN refusal in text names, one
// list a refusal, each list sorted: the keys after stage4bRefusalOpening up to the sentence's end,
// each without the Dispatch status beside it, as refusals_waiting read them. The text may be a
// request body that carries the refusal inside a JSON string, so an escape ends the list too.
func stage4bRefusedChildren(text string) [][]string {
	var lists [][]string
	for {
		_, rest, found := strings.Cut(text, stage4bRefusalOpening)
		if !found {
			return lists
		}
		text = rest
		end := strings.IndexAny(rest, `."\`)
		if end < 0 {
			end = len(rest)
		}
		var keys []string
		for _, named := range strings.Split(rest[:end], ", ") {
			key, _, _ := strings.Cut(named, " (")
			keys = append(keys, strings.TrimSpace(key))
		}
		sort.Strings(keys)
		lists = append(lists, keys)
	}
}

// stage4bShapedPod is an issue pod that keeps every rule of stage4bPodShape under shape, its
// roles each holding the gh bundle of owners.
func stage4bShapedPod(t *testing.T, shape stage4bShape, owners ...string) kindPod {
	t.Helper()
	restricted := `{"allowPrivilegeEscalation": false, "seccompProfile": {"type": "RuntimeDefault"}, "capabilities": {"drop": ["ALL"]}}`
	resources := fmt.Sprintf(`{"requests": {"cpu": %q, "memory": %q, "ephemeral-storage": %q}, "limits": {"cpu": %q, "memory": %q, "ephemeral-storage": %q}}`,
		shape.reservation.CPURequest, shape.reservation.MemoryRequest, shape.reservation.EphemeralStorageRequest,
		shape.reservation.CPU, shape.reservation.Memory, shape.reservation.EphemeralStorage)
	body := fmt.Sprintf(`{
  "metadata": {"name": "sb-issue-pod", "uid": "uid-1"},
  "spec": {
    "runtimeClassName": "gvisor", "serviceAccountName": %[1]q, "automountServiceAccountToken": false,
    "securityContext": {"runAsNonRoot": true},
    "volumes": [
      {"name": "operator-route", "configMap": {"name": %[2]q}},
      {"name": "operator-token", "projected": {"sources": [{"serviceAccountToken": {"audience": %[3]q}}]}},
      {"name": "provision", "secret": {"secretName": "sb-issue-pod", "defaultMode": 288}}
    ],
    "initContainers": [{"name": "workspace-init", "command": ["legion", "workspace-init", "provision", "--credential-helper", %[4]q],
      "volumeMounts": [{"name": "provision", "mountPath": %[5]q, "readOnly": true}], "securityContext": %[6]s, "resources": %[7]s}],
    "containers": [{"name": "roles", "command": ["legion", "launcher", "--connect", %[8]q],
      "volumeMounts": [{"name": "operator-route", "mountPath": %[9]q, "readOnly": true}], "securityContext": %[6]s, "resources": %[7]s}]
  },
  "status": {"qosClass": "Guaranteed"}
}`, shape.account, shape.route, shape.audience, stage4bCredentialHelper, stage4bProvisionDir, restricted, resources, shape.stream, stage4bModelsMount)
	var pod kindPod
	if err := json.Unmarshal([]byte(body), &pod); err != nil {
		t.Fatalf("decode the shaped pod: %v", err)
	}
	mode := 0o440
	for _, role := range stage4bRoles {
		secret := "sb-issue-pod-" + role
		items := []kindKeyPath{}
		for _, owner := range owners {
			items = append(items, kindKeyPath{Key: "github-hosts-" + owner, Path: owner + "/hosts.yml"}, kindKeyPath{Key: "github-config-" + owner, Path: owner + "/config.yml"})
		}
		items = append(items, kindKeyPath{Key: "github-renames", Path: "renames.txt"})
		pod.Spec.Volumes = append(pod.Spec.Volumes,
			kindVolume{Name: "launcher-" + role, Secret: &kindSecretVolume{SecretName: secret, DefaultMode: &mode, Items: []kindKeyPath{{Key: "launcher-token", Path: "launcher-token"}}}},
			kindVolume{Name: "gh-" + role, Secret: &kindSecretVolume{SecretName: secret, DefaultMode: &mode, Items: items}})
		pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts,
			kindVolumeMount{Name: "gh-" + role, MountPath: stage4bRolesDir + "/" + role + "/gh", ReadOnly: true})
	}
	return pod
}

// Each rule of the issue pod's shape refuses the pod that breaks it, naming the rule, and passes
// the pod that keeps them all, the init container's reservation and the roles container's both
// read against the configured value rather than the daemon's default.
func TestTheIssuePodShapeNamesEachDeparture(t *testing.T) {
	t.Parallel()
	shape := stage4bShape{stream: "tcp://172.18.0.1:7001", account: "legion-worker", audience: "legion-model-gateway", route: "legion-operator-route",
		reservation: config.Reservation{CPU: "750m", CPURequest: "750m", Memory: "1536Mi", MemoryRequest: "1536Mi", EphemeralStorage: "6Gi", EphemeralStorageRequest: "2Gi"}}
	if departures := stage4bPodShape(stage4bShapedPod(t, shape, "legion-kind", "example-org"), shape); len(departures) != 0 {
		t.Fatalf("the shaped pod departs from the shape: %q", departures)
	}
	yes := true
	for _, tc := range []struct {
		name, want string
		edit       func(*kindPod)
	}{
		{"another runtime class", `runtime class "runc"`, func(p *kindPod) { p.Spec.RuntimeClassName = "runc" }},
		{"another account", `serviceAccountName "default"`, func(p *kindPod) { p.Spec.ServiceAccountName = "default" }},
		{"an automounted token", "automountServiceAccountToken is not false", func(p *kindPod) { p.Spec.AutomountServiceAccountToken = &yes }},
		{"a second projected token", "projected ServiceAccount tokens", func(p *kindPod) {
			p.Spec.Volumes = append(p.Spec.Volumes, p.Spec.Volumes[1])
		}},
		{"a second container", "containers [\"roles\" \"sidecar\"]", func(p *kindPod) {
			p.Spec.Containers = append(p.Spec.Containers, kindContainer{Name: "sidecar"})
		}},
		{"a feed init container", "init containers [\"workspace-init\" \"workspace-fetch\"]", func(p *kindPod) {
			p.Spec.InitContainers = append(p.Spec.InitContainers, kindContainer{Name: "workspace-fetch", SecurityContext: p.Spec.InitContainers[0].SecurityContext,
				Resources: p.Spec.InitContainers[0].Resources, VolumeMounts: []kindVolumeMount{{Name: "provision", MountPath: stage4bProvisionDir}}})
		}},
		{"models.yml elsewhere", "mounts models.yml", func(p *kindPod) { p.Spec.Containers[0].VolumeMounts[0].MountPath = "/home/legion/models.yml" }},
		{"the Legion pool's selector", "nodeSelector legion.dev/pool=legion", func(p *kindPod) { p.Spec.NodeSelector = map[string]string{stage4bPoolKey: "legion"} }},
		{"the Legion pool's toleration", "a toleration of legion.dev/pool", func(p *kindPod) {
			p.Spec.Tolerations = []kindToleration{{Key: stage4bPoolKey}}
		}},
		{"an escalating container", "container roles is not restricted: allowPrivilegeEscalation is not false", func(p *kindPod) {
			p.Spec.Containers[0].SecurityContext.AllowPrivilegeEscalation = &yes
		}},
		{"a launcher dialling the bound address", "launcher dials tcp://0.0.0.0:7001, not advertise_host at tcp://172.18.0.1:7001", func(p *kindPod) {
			p.Spec.Containers[0].Command[3] = "tcp://0.0.0.0:7001"
		}},
		{"the provision volume in the roles container", "the roles container mounts the provision volume", func(p *kindPod) {
			p.Spec.Containers[0].VolumeMounts = append(p.Spec.Containers[0].VolumeMounts, kindVolumeMount{Name: "provision", MountPath: stage4bProvisionDir})
		}},
		{"a gh volume of another role's Secret", `gh-tester projects Secret "sb-issue-pod-merger"`, func(p *kindPod) {
			for i, volume := range p.Spec.Volumes {
				if volume.Name == "gh-tester" {
					p.Spec.Volumes[i].Secret = &kindSecretVolume{SecretName: "sb-issue-pod-merger", DefaultMode: volume.Secret.DefaultMode, Items: volume.Secret.Items}
				}
			}
		}},
		{"a gh volume with no renames", "gh-planner projects", func(p *kindPod) {
			for i, volume := range p.Spec.Volumes {
				if volume.Name == "gh-planner" {
					p.Spec.Volumes[i].Secret = &kindSecretVolume{SecretName: volume.Secret.SecretName, DefaultMode: volume.Secret.DefaultMode,
						Items: volume.Secret.Items[:len(volume.Secret.Items)-1]}
				}
			}
		}},
		{"a writable gh mount", "the roles container mounts gh volumes", func(p *kindPod) {
			p.Spec.Containers[0].VolumeMounts[len(p.Spec.Containers[0].VolumeMounts)-1].ReadOnly = false
		}},
		{"a shared process namespace", "shareProcessNamespace is set", func(p *kindPod) { p.Spec.ShareProcessNamespace = &yes }},
		{"another clone helper", "the --credential-helper of workspace-init is store", func(p *kindPod) { p.Spec.InitContainers[0].Command[4] = "store" }},
		{"the daemon's default reservation", "container workspace-init reserves cpu 2 of 2, memory 8Gi of 8Gi", func(p *kindPod) {
			p.Spec.InitContainers[0].Resources.Requests = map[string]string{"cpu": "2", "memory": "8Gi", "ephemeral-storage": "2Gi"}
			p.Spec.InitContainers[0].Resources.Limits = map[string]string{"cpu": "2", "memory": "8Gi", "ephemeral-storage": "6Gi"}
		}},
		{"a bursting roles container", `container roles requests cpu "750m", limited to "4"`, func(p *kindPod) {
			p.Spec.Containers[0].Resources.Limits = map[string]string{"cpu": "4", "memory": "1536Mi", "ephemeral-storage": "6Gi"}
		}},
		{"a Burstable pod", "qosClass Burstable", func(p *kindPod) { p.Status.QOSClass = "Burstable" }},
		{"an affinity", "affinity {}", func(p *kindPod) { p.Spec.Affinity = json.RawMessage(`{}`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := stage4bShapedPod(t, shape, "legion-kind")
			tc.edit(&pod)
			if verdict := strings.Join(stage4bPodShape(pod, shape), "; "); !strings.Contains(verdict, tc.want) {
				t.Fatalf("the shape answered %q, want a departure naming %q", verdict, tc.want)
			}
		})
	}
}

// A role's gh bundle passes with its owner's directory, the kubelet's entries, the renames file
// and another owner's directory at its root and the two gh files in the owner's directory, and is
// refused for each entry missing or out of place.
func TestTheGhBundleListingNamesEachDeparture(t *testing.T) {
	t.Parallel()
	root := "..2026_11_29_04_00_00.1\n..data\nexample-org\nlegion-kind\nrenames.txt"
	if problems := stage4bGhBundleProblems("legion-kind", root, "config.yml\nhosts.yml"); len(problems) != 0 {
		t.Fatalf("the bundle departs from its shape: %q", problems)
	}
	for _, tc := range []struct {
		name, root, owned, want string
	}{
		{"no owner directory", "..data\nrenames.txt", "config.yml\nhosts.yml", "lacks legion-kind"},
		{"a subPath mount", "legion-kind\nrenames.txt", "config.yml\nhosts.yml", "lacks ..data"},
		{"no renames", "..data\nlegion-kind", "config.yml\nhosts.yml", "lacks renames.txt"},
		{"a stranger at the root", root + "\ntoken.txt", "config.yml\nhosts.yml", "holds token.txt"},
		{"no hosts.yml", root, "config.yml", "lacks hosts.yml"},
		{"a repository directory", root, "config.yml\nhosts.yml\ntree", "holds tree beside its two gh files"},
	} {
		if verdict := strings.Join(stage4bGhBundleProblems("legion-kind", tc.root, tc.owned), "; "); !strings.Contains(verdict, tc.want) {
			t.Errorf("%s: the bundle check answered %q, want %q", tc.name, verdict, tc.want)
		}
	}
}

// Each WAITING_ON_CHILDREN refusal in a request body is read as the keys it names, without their
// statuses, sorted, whether the body quotes it raw or inside a JSON string.
func TestARefusalNamesItsOpenChildren(t *testing.T) {
	t.Parallel()
	refusal := "SB1-1 waits in awaiting_children on these open Dispatch children of it: SB1-3 (todo), SB1-2 (in_progress). It stands in no phase that sign_off acts on"
	quoted, err := json.Marshal(map[string]string{"text": "WAITING_ON_CHILDREN: " + refusal})
	if err != nil {
		t.Fatal(err)
	}
	body := string(quoted) + " then SB1-1 waits in awaiting_children on these open Dispatch children of it: SB1-3 (todo)\""
	got := stage4bRefusedChildren(body)
	if want := [][]string{{"SB1-2", "SB1-3"}, {"SB1-3"}}; !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("the refusals name %q, want %q", got, want)
	}
	if got := stage4bRefusedChildren("SB1-1 is in awaiting_children, holding the start of accepting"); len(got) != 0 {
		t.Fatalf("a notice names %q as a refusal, want none", got)
	}
}
