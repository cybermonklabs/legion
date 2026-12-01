package daemon

// What the kind rig's Stage 4b tests (stage4b_kind_live_test.go, on kind_tree_rig_live_test.go's
// rig) read of a pod, and the judgements they make of what they read that need no cluster: the
// issue pod's shape (stage4bPodShape), a role's gh bundle as its namespaces list it
// (stage4bGhBundleProblems) and the open children a WAITING_ON_CHILDREN refusal names
// (stage4bRefusedChildren).

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// issuePodInit is an issue pod's one init container (internal/runtime/sandbox's initContainer).
const issuePodInit = "workspace-init"

// The names and paths an issue pod's shape is read by.
const (
	// stage4bModelsMount is where the roles container mounts the operator route's models.yml:
	// under the home mounts directory, which each role's namespaces bind back into the home.
	stage4bModelsMount = "/var/run/legion/home/.omp/profiles/legion/agent/models.yml"
	// stage4bPoolKey is the retired Legion node pool's label and taint key, which no pod selects
	// or tolerates since the pods share the cluster's general nodes.
	stage4bPoolKey = "legion.dev/pool"
)

// stage4bOwner is a lowercased GitHub login, the name of a gh bundle's directory
// (ghconfig.IsOwner): a letter or digit, then up to 38 letters, digits, hyphens and underscores.
var stage4bOwner = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,38}$`)

// stage4bHostsKey is a role Secret's key holding an owner's hosts.yml.
var stage4bHostsKey = regexp.MustCompile(`^github-hosts-([a-z0-9][a-z0-9_-]{0,38})$`)

// stage4bResources are the resources an issue pod's every container reserves.
var stage4bResources = []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourceEphemeralStorage}

// stage4bRolesContainer is pod's roles container's id and restart count, which a role's kill and
// relaunch keeps and a launcher's end changes for every role.
func stage4bRolesContainer(pod corev1.Pod) string {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == runtime.IssuePodContainer {
			return fmt.Sprintf("%s (restarts %d)", status.ContainerID, status.RestartCount)
		}
	}
	return ""
}

// stage4bConnect is the --connect pod's launcher dials, from the roles container's command.
func stage4bConnect(pod corev1.Pod) string {
	for _, container := range pod.Spec.Containers {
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
// reservation as the daemon translates the loader's settled value for the runtime (requirements).
type stage4bShape struct {
	stream, account, audience, route string
	reservation                      corev1.ResourceRequirements
}

// stage4bPodShape is every departure of pod from an issue pod's shape: the gvisor runtime class;
// the operator's ServiceAccount, no automounted token and one projected token, the model
// gateway's; the one container `roles` and the one init container workspace-init; one volume of
// the operator route's ConfigMap, whose models.yml the roles container mounts where every role's
// profile reads it; no selector or toleration of the retired Legion pool; every container
// restricted; the launcher dialling the stream it was handed; the provisioning Secret mounted in
// workspace-init alone; each role's gh volume projecting its own role Secret's gh keys, an owner's
// hosts.yml and config.yml for each owner beside the renames file, at mode 0440, mounted
// read-only under that role's directory of the roles directory alone and by no init container; no
// shared process namespace; workspace-init's clone helper `legion git-credential`; and every
// container, the init container included, reserving the issue pod's reservation, cpu and memory
// as both request and limit and ephemeral-storage as a request no greater than its limit, so the
// pod is Guaranteed and asks nothing of its placement.
func stage4bPodShape(pod corev1.Pod, want stage4bShape) []string {
	var departures []string
	depart := func(format string, args ...any) {
		departures = append(departures, "pod "+pod.Name+": "+fmt.Sprintf(format, args...))
	}
	spec := pod.Spec
	runtimeClass := ""
	if spec.RuntimeClassName != nil {
		runtimeClass = *spec.RuntimeClassName
	}
	if runtimeClass != "gvisor" {
		depart("runtime class %q, not gvisor", runtimeClass)
	}
	if spec.ServiceAccountName != want.account {
		depart("serviceAccountName %q, not the operator's %q", spec.ServiceAccountName, want.account)
	}
	if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
		depart("automountServiceAccountToken is not false")
	}
	var audiences []string
	volumes := map[string]corev1.Volume{}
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
	if names := stage4bContainerNames(spec.InitContainers); !slices.Equal(names, []string{issuePodInit}) {
		depart("init containers %q, want only %q", names, issuePodInit)
	}
	var roles corev1.Container
	if i := slices.IndexFunc(spec.Containers, func(c corev1.Container) bool { return c.Name == runtime.IssuePodContainer }); i >= 0 {
		roles = spec.Containers[i]
	}
	if len(routeVolumes) != 1 {
		depart("volumes %q of the route ConfigMap %s, want one", routeVolumes, want.route)
	} else if n := len(slices.DeleteFunc(slices.Clone(roles.VolumeMounts), func(m corev1.VolumeMount) bool {
		return m.Name != routeVolumes[0] || m.MountPath != stage4bModelsMount
	})); n != 1 {
		depart("the roles container mounts models.yml of %s at %s %d times, want once", want.route, stage4bModelsMount, n)
	}
	if value, ok := spec.NodeSelector[stage4bPoolKey]; ok {
		depart("nodeSelector %s=%s: a Legion pod selects no Legion pool", stage4bPoolKey, value)
	}
	if slices.ContainsFunc(spec.Tolerations, func(t corev1.Toleration) bool { return t.Key == stage4bPoolKey }) {
		depart("a toleration of %s: a Legion pod tolerates no Legion pool taint", stage4bPoolKey)
	}
	for _, container := range append(slices.Clone(spec.InitContainers), spec.Containers...) {
		if problem := stage4bUnrestricted(container.SecurityContext, spec.SecurityContext); problem != "" {
			depart("container %s is not restricted: %s", container.Name, problem)
		}
	}
	if got := stage4bConnect(pod); got != want.stream {
		depart("launcher dials %s, not advertise_host at %s", got, want.stream)
	}
	for _, container := range spec.InitContainers {
		for _, mount := range container.VolumeMounts {
			if container.Name != issuePodInit && mount.MountPath == sandbox.ProvisionDir {
				depart("init container %s mounts the provision volume, which workspace-init alone mounts", container.Name)
			}
			if strings.HasPrefix(mount.Name, "gh-") {
				depart("init container %s mounts %s", container.Name, mount.Name)
			}
		}
	}
	var ghMounts, wantGhMounts []string
	for _, mount := range roles.VolumeMounts {
		if mount.MountPath == sandbox.ProvisionDir {
			depart("the roles container mounts the provision volume")
		}
		if strings.HasPrefix(mount.Name, "gh-") {
			ghMounts = append(ghMounts, fmt.Sprintf("%s at %s read-only %t", mount.Name, mount.MountPath, mount.ReadOnly))
		}
	}
	for _, role := range claim.Roles {
		wantGhMounts = append(wantGhMounts, fmt.Sprintf("gh-%s at %s/%s/gh read-only true", role, sandbox.RolesDir, role))
		departures = append(departures, stage4bGhVolumeProblems(pod.Name, role, volumes)...)
	}
	sort.Strings(ghMounts)
	sort.Strings(wantGhMounts)
	if !slices.Equal(ghMounts, wantGhMounts) {
		depart("the roles container mounts gh volumes %q, want each gh-<role> alone, read-only at %s/<role>/gh", ghMounts, sandbox.RolesDir)
	}
	if spec.ShareProcessNamespace != nil && *spec.ShareProcessNamespace {
		depart("shareProcessNamespace is set")
	}
	for _, container := range spec.InitContainers {
		if container.Name != issuePodInit {
			continue
		}
		helper := "absent"
		if i := slices.Index(container.Command, "--credential-helper"); i >= 0 && i+1 < len(container.Command) {
			helper = container.Command[i+1]
		}
		if helper != workspace.GitHubCredentialHelper {
			depart("the --credential-helper of workspace-init is %s, not %s", helper, workspace.GitHubCredentialHelper)
		}
	}
	for _, container := range append(slices.Clone(spec.InitContainers), spec.Containers...) {
		departures = append(departures, stage4bReservationProblems(pod.Name, container, want.reservation)...)
	}
	if pod.Status.QOSClass != corev1.PodQOSGuaranteed {
		depart("qosClass %s, not Guaranteed", pod.Status.QOSClass)
	}
	if spec.Affinity != nil {
		depart("affinity %s: a Legion pod asks nothing of its placement beyond the operator's scheduling", stage4bJSON(spec.Affinity))
	}
	return departures
}

// stage4bJSON is v as JSON, as the API server writes it, for a departure that names a value.
func stage4bJSON(v any) string {
	encoded, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%+v", v)
	}
	return string(encoded)
}

// stage4bContainerNames is the names of containers, in order.
func stage4bContainerNames(containers []corev1.Container) []string {
	names := []string{}
	for _, container := range containers {
		names = append(names, container.Name)
	}
	return names
}

// stage4bUnrestricted is how a container's security context, read over its pod's, departs from
// Pod Security "restricted", "" when it does not: no privilege escalation, a non-root user and
// the RuntimeDefault seccomp profile, each of the last two set on the container or on the pod, and
// every capability dropped. A context that is not there sets nothing.
func stage4bUnrestricted(container *corev1.SecurityContext, pod *corev1.PodSecurityContext) string {
	if container == nil {
		container = &corev1.SecurityContext{}
	}
	if pod == nil {
		pod = &corev1.PodSecurityContext{}
	}
	nonRoot := container.RunAsNonRoot
	if nonRoot == nil {
		nonRoot = pod.RunAsNonRoot
	}
	seccomp := pod.SeccompProfile
	if container.SeccompProfile != nil {
		seccomp = container.SeccompProfile
	}
	var drop []corev1.Capability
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
	if seccomp == nil || seccomp.Type != corev1.SeccompProfileTypeRuntimeDefault {
		problems = append(problems, "the seccomp profile is not RuntimeDefault")
	}
	if !slices.Equal(drop, []corev1.Capability{"ALL"}) {
		problems = append(problems, fmt.Sprintf("capabilities drop %q, not [ALL]", drop))
	}
	return strings.Join(problems, ", ")
}

// stage4bGhVolumeProblems is each way role's gh volume among volumes, by name, departs from its
// shape in the pod named pod: gh-<role> projects the role Secret its launcher token comes from
// (launcher-<role>'s), an owner's hosts.yml and config.yml for each owner it holds beside the
// one renames file in the root and nothing else, at mode 0440.
func stage4bGhVolumeProblems(pod string, role claim.Role, volumes map[string]corev1.Volume) []string {
	gh, ok := volumes["gh-"+string(role)]
	if !ok {
		return []string{fmt.Sprintf("pod %s: no gh-%s volume", pod, role)}
	}
	var problems []string
	own := ""
	if launcher, ok := volumes["launcher-"+string(role)]; ok && launcher.Secret != nil {
		own = launcher.Secret.SecretName
	}
	secret := gh.Secret
	if secret == nil {
		secret = &corev1.SecretVolumeSource{}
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
		problems = append(problems, fmt.Sprintf("pod %s: gh-%s projects %v, not <owner>/hosts.yml and <owner>/config.yml for each owner beside renames.txt", pod, role, items))
	}
	if secret.DefaultMode == nil || *secret.DefaultMode != 0o440 {
		problems = append(problems, fmt.Sprintf("pod %s: gh-%s has no defaultMode 0440", pod, role))
	}
	return problems
}

// stage4bReservationProblems is each way container of the pod named pod departs from the issue
// pod's reservation, want: cpu, memory and ephemeral-storage each set as a request and a limit;
// cpu and memory requested as their limits; ephemeral-storage requested no more than its limit;
// and each quantity want's.
func stage4bReservationProblems(pod string, container corev1.Container, want corev1.ResourceRequirements) []string {
	requests, limits := container.Resources.Requests, container.Resources.Limits
	for _, kind := range stage4bResources {
		_, requested := requests[kind]
		_, limited := limits[kind]
		if !requested || !limited {
			return []string{fmt.Sprintf("pod %s: container %s reserves requests %s and limits %s, want cpu, memory and ephemeral-storage as both",
				pod, container.Name, stage4bJSON(requests), stage4bJSON(limits))}
		}
	}
	quantity := func(list corev1.ResourceList, kind corev1.ResourceName) string {
		held := list[kind]
		return held.String()
	}
	var problems []string
	for _, kind := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		if request := requests[kind]; request.Cmp(limits[kind]) != 0 {
			problems = append(problems, fmt.Sprintf("pod %s: container %s requests %s %q, limited to %q", pod, container.Name, kind, quantity(requests, kind), quantity(limits, kind)))
		}
	}
	if request := requests[corev1.ResourceEphemeralStorage]; request.Cmp(limits[corev1.ResourceEphemeralStorage]) > 0 {
		problems = append(problems, fmt.Sprintf("pod %s: container %s requests ephemeral-storage %q over its limit %q",
			pod, container.Name, quantity(requests, corev1.ResourceEphemeralStorage), quantity(limits, corev1.ResourceEphemeralStorage)))
	}
	if slices.ContainsFunc(stage4bResources, func(kind corev1.ResourceName) bool {
		request, limit := requests[kind], limits[kind]
		return request.Cmp(want.Requests[kind]) != 0 || limit.Cmp(want.Limits[kind]) != 0
	}) {
		problems = append(problems, fmt.Sprintf("pod %s: container %s reserves cpu %s of %s, memory %s of %s, ephemeral-storage %s of %s, not the configured issue reservation cpu %s of %s, memory %s of %s, ephemeral-storage %s of %s",
			pod, container.Name, quantity(requests, corev1.ResourceCPU), quantity(limits, corev1.ResourceCPU),
			quantity(requests, corev1.ResourceMemory), quantity(limits, corev1.ResourceMemory),
			quantity(requests, corev1.ResourceEphemeralStorage), quantity(limits, corev1.ResourceEphemeralStorage),
			quantity(want.Requests, corev1.ResourceCPU), quantity(want.Limits, corev1.ResourceCPU),
			quantity(want.Requests, corev1.ResourceMemory), quantity(want.Limits, corev1.ResourceMemory),
			quantity(want.Requests, corev1.ResourceEphemeralStorage), quantity(want.Limits, corev1.ResourceEphemeralStorage)))
	}
	return problems
}

// stage4bGhBundleProblems is each way a role's gh bundle, as its namespaces list it, departs from
// its shape: root is `ls -A` of the bundle's root and owned of owner's directory, one entry a
// line. The root holds owner's directory, the kubelet's `..data` of the whole-volume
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
// each without the Dispatch status beside it. The text may be a request body that carries the
// refusal inside a JSON string, so an escape ends the list too.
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
func stage4bShapedPod(shape stage4bShape, owners ...string) corev1.Pod {
	no, yes := false, true
	restricted := func() *corev1.SecurityContext {
		return &corev1.SecurityContext{AllowPrivilegeEscalation: &no, SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}}
	}
	runtimeClass := "gvisor"
	mode := int32(0o440)
	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "sb-issue-pod", UID: "uid-1"},
		Spec: corev1.PodSpec{
			RuntimeClassName: &runtimeClass, ServiceAccountName: shape.account, AutomountServiceAccountToken: &no,
			SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: &yes},
			Volumes: []corev1.Volume{
				{Name: "operator-route", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: shape.route}}}},
				{Name: "operator-token", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: shape.audience}}}}}},
				{Name: "provision", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "sb-issue-pod", DefaultMode: &mode}}},
			},
			InitContainers: []corev1.Container{{Name: issuePodInit,
				Command:         []string{"legion", "workspace-init", "provision", "--credential-helper", workspace.GitHubCredentialHelper},
				VolumeMounts:    []corev1.VolumeMount{{Name: "provision", MountPath: sandbox.ProvisionDir, ReadOnly: true}},
				SecurityContext: restricted(), Resources: *shape.reservation.DeepCopy()}},
			Containers: []corev1.Container{{Name: runtime.IssuePodContainer,
				Command:         []string{"legion", "launcher", "--connect", shape.stream},
				VolumeMounts:    []corev1.VolumeMount{{Name: "operator-route", MountPath: stage4bModelsMount, ReadOnly: true}},
				SecurityContext: restricted(), Resources: *shape.reservation.DeepCopy()}},
		},
		Status: corev1.PodStatus{QOSClass: corev1.PodQOSGuaranteed},
	}
	for _, role := range claim.Roles {
		secret := "sb-issue-pod-" + string(role)
		items := []corev1.KeyToPath{}
		for _, owner := range owners {
			items = append(items, corev1.KeyToPath{Key: "github-hosts-" + owner, Path: owner + "/hosts.yml"}, corev1.KeyToPath{Key: "github-config-" + owner, Path: owner + "/config.yml"})
		}
		items = append(items, corev1.KeyToPath{Key: "github-renames", Path: "renames.txt"})
		pod.Spec.Volumes = append(pod.Spec.Volumes,
			corev1.Volume{Name: "launcher-" + string(role), VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secret, DefaultMode: &mode,
				Items: []corev1.KeyToPath{{Key: "launcher-token", Path: "launcher-token"}}}}},
			corev1.Volume{Name: "gh-" + string(role), VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secret, DefaultMode: &mode, Items: items}}})
		pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts,
			corev1.VolumeMount{Name: "gh-" + string(role), MountPath: sandbox.RolesDir + "/" + string(role) + "/gh", ReadOnly: true})
	}
	return pod
}

// Each rule of the issue pod's shape refuses the pod that breaks it, naming the rule, and passes
// the pod that keeps them all, the init container's reservation and the roles container's both
// read against the configured value rather than the daemon's default.
func TestTheIssuePodShapeNamesEachDeparture(t *testing.T) {
	t.Parallel()
	reservation, err := requirements("runtime.kubernetes.resources.issue",
		config.Reservation{CPU: "750m", CPURequest: "750m", Memory: "1536Mi", MemoryRequest: "1536Mi", EphemeralStorage: "6Gi", EphemeralStorageRequest: "2Gi"})
	if err != nil {
		t.Fatal(err)
	}
	shape := stage4bShape{stream: "tcp://172.18.0.1:7001", account: "legion-worker", audience: "legion-model-gateway", route: "legion-operator-route",
		reservation: reservation}
	if departures := stage4bPodShape(stage4bShapedPod(shape, "legion-kind", "example-org"), shape); len(departures) != 0 {
		t.Fatalf("the shaped pod departs from the shape: %q", departures)
	}
	yes := true
	runc := "runc"
	for _, tc := range []struct {
		name, want string
		edit       func(*corev1.Pod)
	}{
		{"another runtime class", `runtime class "runc"`, func(p *corev1.Pod) { p.Spec.RuntimeClassName = &runc }},
		{"another account", `serviceAccountName "default"`, func(p *corev1.Pod) { p.Spec.ServiceAccountName = "default" }},
		{"an automounted token", "automountServiceAccountToken is not false", func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = &yes }},
		{"a second projected token", "projected ServiceAccount tokens", func(p *corev1.Pod) {
			p.Spec.Volumes = append(p.Spec.Volumes, p.Spec.Volumes[1])
		}},
		{"a second container", "containers [\"roles\" \"sidecar\"]", func(p *corev1.Pod) {
			p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: "sidecar"})
		}},
		{"a feed init container", "init containers [\"workspace-init\" \"workspace-fetch\"]", func(p *corev1.Pod) {
			p.Spec.InitContainers = append(p.Spec.InitContainers, corev1.Container{Name: "workspace-fetch", SecurityContext: p.Spec.InitContainers[0].SecurityContext,
				Resources: p.Spec.InitContainers[0].Resources, VolumeMounts: []corev1.VolumeMount{{Name: "provision", MountPath: sandbox.ProvisionDir}}})
		}},
		{"models.yml elsewhere", "mounts models.yml", func(p *corev1.Pod) { p.Spec.Containers[0].VolumeMounts[0].MountPath = "/home/legion/models.yml" }},
		{"the Legion pool's selector", "nodeSelector legion.dev/pool=legion", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{stage4bPoolKey: "legion"} }},
		{"the Legion pool's toleration", "a toleration of legion.dev/pool", func(p *corev1.Pod) {
			p.Spec.Tolerations = []corev1.Toleration{{Key: stage4bPoolKey}}
		}},
		{"an escalating container", "container roles is not restricted: allowPrivilegeEscalation is not false", func(p *corev1.Pod) {
			p.Spec.Containers[0].SecurityContext.AllowPrivilegeEscalation = &yes
		}},
		{"a launcher dialling the bound address", "launcher dials tcp://0.0.0.0:7001, not advertise_host at tcp://172.18.0.1:7001", func(p *corev1.Pod) {
			p.Spec.Containers[0].Command[3] = "tcp://0.0.0.0:7001"
		}},
		{"the provision volume in the roles container", "the roles container mounts the provision volume", func(p *corev1.Pod) {
			p.Spec.Containers[0].VolumeMounts = append(p.Spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: "provision", MountPath: sandbox.ProvisionDir})
		}},
		{"a gh volume of another role's Secret", `gh-tester projects Secret "sb-issue-pod-merger"`, func(p *corev1.Pod) {
			for i, volume := range p.Spec.Volumes {
				if volume.Name == "gh-tester" {
					p.Spec.Volumes[i].Secret = &corev1.SecretVolumeSource{SecretName: "sb-issue-pod-merger", DefaultMode: volume.Secret.DefaultMode, Items: volume.Secret.Items}
				}
			}
		}},
		{"a gh volume with no renames", "gh-planner projects", func(p *corev1.Pod) {
			for i, volume := range p.Spec.Volumes {
				if volume.Name == "gh-planner" {
					p.Spec.Volumes[i].Secret = &corev1.SecretVolumeSource{SecretName: volume.Secret.SecretName, DefaultMode: volume.Secret.DefaultMode,
						Items: volume.Secret.Items[:len(volume.Secret.Items)-1]}
				}
			}
		}},
		{"a writable gh mount", "the roles container mounts gh volumes", func(p *corev1.Pod) {
			p.Spec.Containers[0].VolumeMounts[len(p.Spec.Containers[0].VolumeMounts)-1].ReadOnly = false
		}},
		{"a shared process namespace", "shareProcessNamespace is set", func(p *corev1.Pod) { p.Spec.ShareProcessNamespace = &yes }},
		{"another clone helper", "the --credential-helper of workspace-init is store", func(p *corev1.Pod) { p.Spec.InitContainers[0].Command[4] = "store" }},
		{"the daemon's default reservation", "container workspace-init reserves cpu 2 of 2, memory 8Gi of 8Gi", func(p *corev1.Pod) {
			p.Spec.InitContainers[0].Resources = corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("2Gi")},
				Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("6Gi")},
			}
		}},
		{"a bursting roles container", `container roles requests cpu "750m", limited to "4"`, func(p *corev1.Pod) {
			p.Spec.Containers[0].Resources.Limits = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"),
				corev1.ResourceMemory: resource.MustParse("1536Mi"), corev1.ResourceEphemeralStorage: resource.MustParse("6Gi")}
		}},
		{"a Burstable pod", "qosClass Burstable", func(p *corev1.Pod) { p.Status.QOSClass = corev1.PodQOSBurstable }},
		{"an affinity", "affinity {}", func(p *corev1.Pod) { p.Spec.Affinity = &corev1.Affinity{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := stage4bShapedPod(shape, "legion-kind")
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
