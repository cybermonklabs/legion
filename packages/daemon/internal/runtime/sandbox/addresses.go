package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func addressesAnnotation(role claim.Role) string {
	return "legion.dev/addresses-" + string(role)
}

type addressRecord struct {
	Generation    uint64            `json:"generation"`
	Addresses     []recordedAddress `json:"addresses"`
	DispatchToken *bool             `json:"dispatchToken,omitempty"`
	Confirmed     *confirmedLaunch  `json:"confirmed,omitempty"`
}

type confirmedLaunch struct {
	Generation uint64 `json:"generation"`
}

type recordedAddress struct {
	Variable string `json:"variable"`
	Name     string `json:"name"`
	SHA256   string `json:"sha256"`
}

func (r *Runtime) environmentAddresses(role claim.Role, enrolled bool) []handedAddress {
	addresses := slices.DeleteFunc(r.handedAddresses(enrolled), func(a handedAddress) bool { return a.name == connectFlag })
	if role == claim.RoleController {
		addresses = append(addresses,
			handedAddress{slackChannelsVariable, r.slackChannelsValue()},
			handedAddress{runtime.RoleProfileVariable, runtime.RebuiltRoleProfile})
	}
	return addresses
}

func (r *Runtime) slackChannelsValue() string {
	return strings.Join(r.controllerSlackChannels, ",")
}

func (r *Runtime) addressName(a handedAddress) string {
	switch a.name {
	case "ENVOY_NATS_URL":
		return namedNATSURLs(r.natsURLs)
	case slackChannelsVariable, runtime.RoleProfileVariable:
		if a.value == "" {
			return "(none)"
		}
		return a.value
	}
	return namedURL(a.value)
}

func addressDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func (r *Runtime) launchRecord(role claim.Role, generation uint64, enrolled, dispatchToken bool, profile string) (string, error) {
	record := addressRecord{Generation: generation, DispatchToken: &dispatchToken}
	for _, a := range r.environmentAddresses(role, enrolled) {
		if a.name == runtime.RoleProfileVariable {
			a.value = profile
		}
		record.Addresses = append(record.Addresses, recordedAddress{Variable: a.name, Name: r.addressName(a), SHA256: addressDigest(a.value)})
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return "", fmt.Errorf("encode the address record of generation %d: %w", generation, err)
	}
	return string(encoded), nil
}

func (r *Runtime) recordAddresses(ctx context.Context, s *sandbox, role claim.Role, generation uint64, enrolled, dispatchToken bool, profile string) error {
	record, err := r.launchRecord(role, generation, enrolled, dispatchToken, profile)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"uid":         string(s.UID),
		"annotations": map[string]string{addressesAnnotation(role): record},
	}})
	if err != nil {
		return err
	}
	if _, err := r.sandboxClient().Patch(ctx, s.Name, types.MergePatchType, body, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("record the addresses of %s generation %d on sandbox %s: %w", role, generation, s.Name, err)
	}
	return nil
}

var _ runtime.LaunchConfirmer = (*Runtime)(nil)

const confirmTries = 5

// ConfirmLaunch is runtime.LaunchConfirmer's: it adds `"confirmed": {"generation": <g>}` to the
// address record of loc's slot, g being loc's generation, once the daemon has accepted that
// generation's ready, and only while the stored record still names g. It reads the Sandbox from
// the API server, not the informer's cache, checks the record's generation, and writes the record
// back by a JSON merge patch of that slot's annotation alone, which carries the read's uid and
// resourceVersion. The API server reads a resourceVersion in a patch as a precondition and
// refuses the patch (409) where anything changed the Sandbox since that read, so the record a
// later generation's launch patched in between (recordAddresses) is never confirmed on an earlier
// ready; a Sandbox deleted and recreated under the name holds another resourceVersion and another
// uid, so it is never written either. The write is a patch because the daemon's Role grants patch
// on Sandboxes and no update. A refusal reads the Sandbox again, up to confirmTries reads, and a
// record that names another generation by then, or none, or a Sandbox that is gone, writes nothing
// and answers runtime.ErrLaunchRecordMovedOn. The record's other fields are written back as they
// were read, a field of a later daemon's included, the rest of the Sandbox is left as it is, and
// the comparison of addresses reads none of this.
func (r *Runtime) ConfirmLaunch(ctx context.Context, loc runtime.Locator) error {
	if loc.Sandbox == nil {
		return fmt.Errorf("confirm the launch of %s: its locator names no Sandbox", loc.Claim)
	}
	slot, ok := loc.Claim.Slot()
	if !ok {
		return fmt.Errorf("confirm the launch of %s: the claim names no slot", loc.Claim)
	}
	annotation, name, generation := addressesAnnotation(launcherOf(slot)), loc.Sandbox.Name, loc.Sandbox.Generation
	ctx, cancel := call(ctx)
	defer cancel()
	for read := 1; ; read++ {
		u, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
			return fmt.Errorf("confirm %s generation %d: sandbox %s is gone: %w", loc.Claim, generation, name, runtime.ErrLaunchRecordMovedOn)
		}
		if err != nil {
			return fmt.Errorf("confirm %s generation %d: read sandbox %s: %w", loc.Claim, generation, name, err)
		}
		raw, ok := u.GetAnnotations()[annotation]
		if !ok {
			return fmt.Errorf("confirm %s generation %d: sandbox %s holds no record %s: %w", loc.Claim, generation, name, annotation, runtime.ErrLaunchRecordMovedOn)
		}
		var fields map[string]json.RawMessage
		var held addressRecord
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			return fmt.Errorf("confirm %s generation %d: the address record %s is unreadable (%v)", loc.Claim, generation, annotation, err)
		}
		if err := json.Unmarshal([]byte(raw), &held); err != nil {
			return fmt.Errorf("confirm %s generation %d: the address record %s is unreadable (%v)", loc.Claim, generation, annotation, err)
		}
		if held.Generation != generation {
			return fmt.Errorf("confirm %s generation %d: sandbox %s records generation %d: %w", loc.Claim, generation, name, held.Generation, runtime.ErrLaunchRecordMovedOn)
		}
		if held.Confirmed != nil && held.Confirmed.Generation == generation {
			return nil
		}
		confirmed, err := json.Marshal(confirmedLaunch{Generation: generation})
		if err != nil {
			return err
		}
		fields["confirmed"] = confirmed
		record, err := json.Marshal(fields)
		if err != nil {
			return fmt.Errorf("confirm %s generation %d: encode its record: %w", loc.Claim, generation, err)
		}
		body, err := json.Marshal(map[string]any{"metadata": map[string]any{
			"uid":             string(u.GetUID()),
			"resourceVersion": u.GetResourceVersion(),
			"annotations":     map[string]string{annotation: string(record)},
		}})
		if err != nil {
			return fmt.Errorf("confirm %s generation %d: encode its patch: %w", loc.Claim, generation, err)
		}
		_, err = r.sandboxClient().Patch(ctx, name, types.MergePatchType, body, metav1.PatchOptions{})
		switch {
		case fault.Kubernetes(fault.KubeSandboxUpdate, err).RecognizedTransient() && read < confirmTries:
			continue
		case err != nil:
			return fmt.Errorf("confirm %s generation %d on sandbox %s: %w", loc.Claim, generation, name, err)
		}
		return nil
	}
}

func (r *Runtime) recordedDispatchToken(record *addressRecord) bool {
	if record == nil || record.DispatchToken == nil {
		return r.dispatchURL != ""
	}
	return *record.DispatchToken
}

type movedAddress struct{ where, held, handed string }

// String is the one way an observation's detail names a moved address: `<where> <held>, now
// <handed>`.
func (m movedAddress) String() string { return m.where + " " + m.held + ", now " + m.handed }

func describeMoved(moved []movedAddress) string {
	named := make([]string, len(moved))
	for i, m := range moved {
		named[i] = m.String()
	}
	return strings.Join(named, "; ")
}

func waitsForTurn(moved []movedAddress) bool {
	return len(moved) > 0 && !slices.ContainsFunc(moved, func(m movedAddress) bool { return m.where != runtime.RoleProfileVariable })
}

func (r *Runtime) movedEnvironment(s *sandbox, pod *corev1.Pod, role claim.Role, generation uint64) (moved []movedAddress, dispatchToken bool, err error) {
	raw, ok := s.Annotations[addressesAnnotation(role)]
	if !ok {
		return nil, r.recordedDispatchToken(nil), nil
	}
	var record addressRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return nil, r.recordedDispatchToken(nil), fmt.Errorf("the address record %s is unreadable (%v)", addressesAnnotation(role), err)
	}
	if record.Generation != generation {
		return nil, r.recordedDispatchToken(nil), nil
	}
	for _, a := range r.environmentAddresses(role, r.enrollsIn(&pod.Spec, role)) {
		i := slices.IndexFunc(record.Addresses, func(held recordedAddress) bool { return held.Variable == a.name })
		switch {
		case i < 0 && a.name == runtime.RoleProfileVariable:
			moved = append(moved, movedAddress{a.name, runtime.LegacyRoleProfile, r.addressName(a)})
		case i < 0:
			moved = append(moved, movedAddress{a.name, "(unrecorded)", r.addressName(a)})
		case record.Addresses[i].SHA256 != addressDigest(a.value):
			moved = append(moved, movedAddress{a.name, record.Addresses[i].Name, r.addressName(a)})
		}
	}
	return moved, r.recordedDispatchToken(&record), nil
}

func (r *Runtime) movedStream(pod *corev1.Pod, container string) (movedAddress, bool) {
	i := slices.IndexFunc(pod.Spec.Containers, func(c corev1.Container) bool { return c.Name == container })
	if i < 0 {
		return movedAddress{}, false
	}
	command := pod.Spec.Containers[i].Command
	held, ok := flagValue(command, connectFlag)
	if !ok {
		return movedAddress{}, false
	}
	if handed := kubeletEscape(r.streamURL); held != handed {
		return movedAddress{connectFlag, namedURL(held), namedURL(handed)}, true
	}
	return movedAddress{}, false
}

func earlierLayout(names []string) bool {
	return len(names) == len(claim.Roles) &&
		!slices.ContainsFunc(claim.Roles, func(role claim.Role) bool { return !slices.Contains(names, string(role)) })
}

func legionContainers(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		role := claim.Role(name)
		return name != runtime.IssuePodContainer && role != claim.RoleController && !slices.Contains(claim.Roles, role)
	})
}

func movedLayout(pod *corev1.Pod) (movedAddress, bool) {
	names := make([]string, len(pod.Spec.Containers))
	for i, c := range pod.Spec.Containers {
		names[i] = c.Name
	}
	names = legionContainers(names)
	if !earlierLayout(names) {
		return movedAddress{}, false
	}
	return movedAddress{"the pod's containers", strings.Join(names, ", "), runtime.IssuePodContainer}, true
}

func flagValue(command []string, flag string) (string, bool) {
	i := slices.Index(command, flag)
	if i < 0 || i+1 >= len(command) {
		return "", false
	}
	return command[i+1], true
}

func (r *Runtime) movedEnrollment(pod *corev1.Pod, role claim.Role, lacked bool) (movedAddress, bool) {
	broker := r.agentSecrets
	if broker == nil {
		return movedAddress{}, false
	}
	want, keyDir := brokerTokenProjection(broker), roleVolume(claim.SlotVolumeAgentSecretsKey, role)
	var held *corev1.ServiceAccountTokenProjection
	hasKeyDir := false
	for _, volume := range pod.Spec.Volumes {
		switch {
		case volume.Name == agentSecretsTokenVolume && volume.Projected != nil:
			for _, source := range volume.Projected.Sources {
				if token := source.ServiceAccountToken; token != nil && (held == nil || sameTokenProjection(token, want)) {
					held = token
				}
			}
		case volume.Name == keyDir:
			hasKeyDir = true
		}
	}
	keyDirMissing := !hasKeyDir && !lacked
	if sameTokenProjection(held, want) && !keyDirMissing {
		return movedAddress{}, false
	}
	heldName := enrollmentName(held)
	if held != nil && keyDirMissing {
		heldName += " without " + keyDir
	}
	return movedAddress{agentSecretsTokenVolume, heldName, enrollmentName(want)}, true
}

func enrollmentName(token *corev1.ServiceAccountTokenProjection) string {
	if token == nil {
		return "(unset)"
	}
	expiry := "(unset)"
	if token.ExpirationSeconds != nil {
		expiry = strconv.FormatInt(*token.ExpirationSeconds, 10) + "s"
	}
	return "audience=" + token.Audience + " expiry=" + expiry + " path=" + token.Path
}

func sameTokenProjection(held, want *corev1.ServiceAccountTokenProjection) bool {
	return held != nil && held.Audience == want.Audience && held.Path == want.Path &&
		held.ExpirationSeconds != nil && *held.ExpirationSeconds == *want.ExpirationSeconds
}

func (r *Runtime) movedExchangeIdentity(pod *corev1.Pod, role claim.Role) (movedAddress, bool) {
	if !r.exchangeIn() {
		return movedAddress{}, false
	}
	broker := r.agentSecrets
	want := exchangeTokenProjection(broker)
	held := heldExchangeToken(pod.Spec, want)
	if sameTokenProjection(held, want) {
		return movedAddress{}, false
	}
	return movedAddress{agentSecretsExchangeVolume, enrollmentName(held), enrollmentName(want)}, true
}

func heldExchangeToken(pod corev1.PodSpec, want *corev1.ServiceAccountTokenProjection) *corev1.ServiceAccountTokenProjection {
	var held *corev1.ServiceAccountTokenProjection
	for _, volume := range pod.Volumes {
		if volume.Name != agentSecretsExchangeVolume || volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			if token := source.ServiceAccountToken; token != nil && (held == nil || sameTokenProjection(token, want)) {
				held = token
			}
		}
	}
	return held
}

func carriesExchangeIdentity(pod corev1.PodSpec, broker *AgentSecrets) bool {
	held := heldExchangeToken(pod, exchangeTokenProjection(broker))
	return held != nil && held.Audience == broker.ExchangeAudience && held.Path == AgentSecretsExchangeFile
}

func (r *Runtime) movedInPod(pod *corev1.Pod, role claim.Role) []movedAddress {
	var moved []movedAddress
	if layout, ok := movedLayout(pod); ok {
		moved = append(moved, layout)
	}
	if stream, ok := r.movedStream(pod, podContainer(role)); ok {
		moved = append(moved, stream)
	}
	if !roundCovers(podKindFor(role)) {
		moved = append(moved, r.driftedInPod(pod, role)...)
	}
	return moved
}

func (r *Runtime) driftedInPod(pod *corev1.Pod, role claim.Role) []movedAddress {
	facets := r.driftedFacets(pod, role, false)
	if len(facets) == 0 {
		return nil
	}
	moved := make([]movedAddress, len(facets))
	for i, facet := range facets {
		moved[i] = facet.moved
	}
	return moved
}

type driftedFacet struct {
	kind  runtime.DriftKind
	moved movedAddress
}

func (r *Runtime) driftedFacets(pod *corev1.Pod, role claim.Role, lacked bool) []driftedFacet {
	var facets []driftedFacet
	if overlays, ok := r.movedRoleOverlays(pod.Spec, role); ok {
		facets = append(facets, driftedFacet{runtime.DriftRoleOverlays, overlays})
	}
	if enrollment, ok := r.movedEnrollment(pod, role, lacked); ok {
		facets = append(facets, driftedFacet{runtime.DriftEnrollment, enrollment})
	}
	if exchange, ok := r.movedExchangeIdentity(pod, role); ok {
		kind := runtime.DriftExchangeIdentityServed
		if !lacked && r.awaitsPodRound(r.tradesIn(&pod.Spec, role)) {
			kind = runtime.DriftExchangeIdentity
		}
		facets = append(facets, driftedFacet{kind, exchange})
	}
	if store, ok := r.movedSessionStore(pod); ok {
		facets = append(facets, driftedFacet{runtime.DriftSessionStore, store})
	}
	if dirs, kind, ok := r.movedGhDirsOfKind(pod, role); ok {
		facets = append(facets, driftedFacet{kind, dirs})
	}
	return facets
}

func (r *Runtime) movedGhDirs(pod *corev1.Pod, role claim.Role) (movedAddress, bool) {
	moved, _, ok := r.movedGhDirsOfKind(pod, role)
	return moved, ok
}

func (r *Runtime) movedGhDirsOfKind(pod *corev1.Pod, role claim.Role) (movedAddress, runtime.DriftKind, bool) {
	name := roleVolume(claim.SlotVolumeGH, role)
	projected, found := ghProjectionOf(pod, role)
	if !found {
		return movedAddress{}, "", false
	}
	held := projected.dirs
	slices.Sort(held)
	owned := ghOwnerDirs(held)
	if repositories := slices.DeleteFunc(slices.Clone(held), func(dir string) bool { return !strings.Contains(dir, "/") }); len(repositories) > 0 {
		return movedAddress{where: name + " holds a repository directory", held: ghDirsName(repositories),
			handed: "the owner directories alone"}, runtime.DriftGhRepositoryDir, true
	}
	if projected.secret && !projected.pairs {
		return movedAddress{where: name + " holds no " + ghconfig.PairsFile, held: ghDirsName(owned),
			handed: "the same directories beside the configured renames the wrappers route by"}, runtime.DriftGhNoPairs, true
	}
	repo, _ := fetchRepository(pod)
	apps, err := podAppRoles(r.roleApps.Deployed, podKindFor(role).roles(r.issueRoles))
	if err != nil {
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

func (r *Runtime) narrowedGhOwners(ctx context.Context, pod *corev1.Pod, uid types.UID, role claim.Role,
	holders func() (map[slotKey]slotHolder, error)) (movedAddress, bool, error) {
	projected, found := ghProjectionOf(pod, role)
	if !found || (projected.secret && !projected.pairs) ||
		slices.ContainsFunc(projected.dirs, func(dir string) bool { return strings.Contains(dir, "/") }) {
		return movedAddress{}, false, nil
	}
	held := slices.Clone(projected.dirs)
	slices.Sort(held)
	owned := ghOwnerDirs(held)
	slot := slotOf(role)
	reading, cancel := call(ctx)
	secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(reading, roleSecretName(pod.Name, launcherOf(slot)), metav1.GetOptions{})
	cancel()
	switch {
	case err != nil && fault.Kubernetes(fault.KubeSecretGet, err).Class == fault.Gone:
		return movedAddress{}, false, nil
	case err != nil:
		return movedAddress{}, false, fmt.Errorf("read the %s slot's Secret: %w", slot, err)
	case !ownedBySandbox(secret.OwnerReferences, uid):
		return movedAddress{}, false, nil
	}
	stored, err := holders()
	if err != nil {
		return movedAddress{}, false, fmt.Errorf("read the stored claims of the %s slot's issue: %w", slot, err)
	}
	current := r.slotAppRole(stored, pod.Name, slot, secret.Annotations[launchedRoleAnnotation])
	app, err := r.roleApps.Of(ctx, secret.Annotations[annotationIssue], current)
	if errors.Is(err, appauth.ErrRoleNotDefined) {
		return movedAddress{}, false, nil
	}
	if err != nil {
		return movedAddress{}, false, fmt.Errorf("read the App of the %s slot's role %s: %w", slot, current, err)
	}
	repo, _ := fetchRepository(pod)
	served := ghOwnerDirs(r.gitHubDirs(repo, []appauth.AppRole{app}))
	lacking := slices.ContainsFunc(served, func(dir string) bool {
		_, found := slices.BinarySearch(owned, dir)
		return !found
	})
	if !lacking {
		return movedAddress{}, false, nil
	}
	return movedAddress{where: roleVolume(claim.SlotVolumeGH, role) + " of a pod made under narrowed-github-credentials, for the " + string(app) + " App,",
		held: ghDirsName(owned), handed: ghDirsName(served)}, true, nil
}

type ghProjection struct {
	dirs          []string
	pairs, secret bool
}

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

func ghOwnerDirs(dirs []string) []string {
	owners := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if !strings.Contains(dir, "/") {
			owners = append(owners, dir)
		}
	}
	return owners
}

func ghDirsName(dirs []string) string {
	if len(dirs) == 0 {
		return "(unset)"
	}
	return strings.Join(dirs, " ")
}

func (r *Runtime) movedRoleOverlays(pod corev1.PodSpec, role claim.Role) (movedAddress, bool) {
	if len(r.roleConfigFiles) == 0 && len(r.variantFiles) == 0 {
		return movedAddress{}, false
	}
	seen, ok := roleMounts(pod, role)
	if !ok {
		return movedAddress{}, false
	}
	for _, named := range r.launcherRoles() {
		if podContainer(named) != podContainer(role) {
			continue
		}
		for _, file := range r.roleConfigFiles[named] {
			if held, want, moved := r.movedOverlay(seen, pod.Volumes, file); moved {
				return movedAddress{where: "role_config_files." + string(named) + " " + file, held: held, handed: want}, true
			}
		}
	}
	if role != claim.RoleController {
		for _, variant := range r.experimentVariants {
			for _, file := range variant.ConfigFiles {
				if held, want, moved := r.movedOverlay(seen, pod.Volumes, file); moved {
					return movedAddress{where: armOverlaysField(variant) + " " + file, held: held, handed: want}, true
				}
			}
		}
	}
	return movedAddress{}, false
}

const memoryOverlayField = "memory.config_files"

func carriesEnrollment(pod corev1.PodSpec, role claim.Role) bool {
	token, key := false, false
	for _, volume := range pod.Volumes {
		switch volume.Name {
		case agentSecretsTokenVolume:
			token = volume.Projected != nil
		case roleVolume(claim.SlotVolumeAgentSecretsKey, role):
			key = true
		}
	}
	return token && key
}

func roleMounts(pod corev1.PodSpec, role claim.Role) ([]corev1.VolumeMount, bool) {
	container := slices.IndexFunc(pod.Containers, func(c corev1.Container) bool { return c.Name == podContainer(role) })
	if container < 0 {
		return nil, false
	}
	seen := make([]corev1.VolumeMount, len(pod.Containers[container].VolumeMounts))
	for i, m := range pod.Containers[container].VolumeMounts {
		m.MountPath = roleViewPath(m.MountPath)
		seen[i] = m
	}
	return seen, true
}

func (r *Runtime) movedOverlay(seen []corev1.VolumeMount, volumes []corev1.Volume, file string) (held, want string, moved bool) {
	holder := holderMount(r.pod.VolumeMounts, file)
	if holder == nil {
		return "", "", false
	}
	want = volumeFillName(r.pod.Volumes, holder.Name)
	held = "(unset)"
	if in := holderMount(seen, file); in != nil && in.Name == holder.Name && in.SubPath == holder.SubPath && in.MountPath == holder.MountPath {
		held = volumeFillName(volumes, holder.Name)
	}
	return held, want, held != want
}

func roleViewPath(path string) string {
	if path == HomeMountsDir {
		return podHome
	}
	if rest, ok := strings.CutPrefix(path, HomeMountsDir+"/"); ok {
		return podHome + "/" + rest
	}
	return path
}

func holderMount(mounts []corev1.VolumeMount, file string) *corev1.VolumeMount {
	var holder *corev1.VolumeMount
	for i, mount := range mounts {
		if file != mount.MountPath && !strings.HasPrefix(file, mount.MountPath+"/") {
			continue
		}
		if holder == nil || len(mount.MountPath) > len(holder.MountPath) {
			holder = &mounts[i]
		}
	}
	return holder
}

type overlayHold int

const (
	overlayUnseen overlayHold = iota
	overlayHeld
	overlayAbsent
	overlayImageFile
	overlayMountedSince
)

type overlayAnswer struct {
	hold   overlayHold
	volume string
}

func (r *Runtime) overlayHolding(seen []corev1.VolumeMount, volumes []corev1.Volume, file string) overlayAnswer {
	file = path.Clean(file)
	mount := holderMount(seen, file)
	if mount == nil {
		if holderMount(r.pod.VolumeMounts, file) == nil {
			return overlayAnswer{hold: overlayImageFile}
		}
		return overlayAnswer{hold: overlayMountedSince}
	}
	answer := overlayAnswer{volume: mount.Name}
	at := slices.IndexFunc(volumes, func(v corev1.Volume) bool { return v.Name == mount.Name })
	if at < 0 || mount.SubPathExpr != "" {
		return answer
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(file, mount.MountPath), "/")
	answer.hold = volumeHolds(volumes[at].VolumeSource, path.Clean(path.Join(mount.SubPath, rest)))
	return answer
}

func volumeHolds(source corev1.VolumeSource, at string) overlayHold {
	var hostPath corev1.HostPathType
	if source.HostPath != nil && source.HostPath.Type != nil {
		hostPath = *source.HostPath.Type
	}
	hostFile := source.HostPath != nil && (hostPath == corev1.HostPathFile || hostPath == corev1.HostPathFileOrCreate)
	if at == "." {
		switch {
		case hostFile:
			return overlayHeld
		case source.HostPath != nil && hostPath == corev1.HostPathUnset:
			return overlayUnseen
		}
		return overlayAbsent
	}
	switch {
	case source.ConfigMap != nil:
		return itemsHold(source.ConfigMap.Items, source.ConfigMap.Optional, at)
	case source.Secret != nil:
		return itemsHold(source.Secret.Items, source.Secret.Optional, at)
	case source.Projected != nil:
		return projectionHolds(source.Projected.Sources, at)
	case source.DownwardAPI != nil && downwardItemAt(source.DownwardAPI.Items, at):
		return overlayHeld
	case hostFile:
		return overlayAbsent
	}
	return overlayUnseen
}

func itemsHold(items []corev1.KeyToPath, optional *bool, at string) overlayHold {
	if len(items) == 0 {
		return overlayUnseen
	}
	if !slices.ContainsFunc(items, func(item corev1.KeyToPath) bool { return path.Clean(item.Path) == at }) {
		return overlayAbsent
	}
	if optional != nil && *optional {
		return overlayUnseen
	}
	return overlayHeld
}

func downwardItemAt(items []corev1.DownwardAPIVolumeFile, at string) bool {
	return slices.ContainsFunc(items, func(item corev1.DownwardAPIVolumeFile) bool { return path.Clean(item.Path) == at })
}

func projectionHolds(sources []corev1.VolumeProjection, at string) overlayHold {
	hold := overlayAbsent
	for _, source := range sources {
		switch sourceHolds(source, at) {
		case overlayHeld:
			return overlayHeld
		case overlayUnseen:
			hold = overlayUnseen
		}
	}
	return hold
}

func sourceHolds(source corev1.VolumeProjection, at string) overlayHold {
	writes := func(paths ...string) bool {
		return slices.ContainsFunc(paths, func(p string) bool { return p != "" && path.Clean(p) == at })
	}
	switch {
	case source.ConfigMap != nil:
		return itemsHold(source.ConfigMap.Items, source.ConfigMap.Optional, at)
	case source.Secret != nil:
		return itemsHold(source.Secret.Items, source.Secret.Optional, at)
	case source.ServiceAccountToken != nil && writes(source.ServiceAccountToken.Path),
		source.ClusterTrustBundle != nil && writes(source.ClusterTrustBundle.Path),
		source.DownwardAPI != nil && downwardItemAt(source.DownwardAPI.Items, at):
		return overlayHeld
	case source.ServiceAccountToken != nil, source.ClusterTrustBundle != nil, source.DownwardAPI != nil:
		return overlayAbsent
	case source.PodCertificate != nil:
		if writes(source.PodCertificate.CredentialBundlePath, source.PodCertificate.KeyPath, source.PodCertificate.CertificateChainPath) {
			return overlayUnseen
		}
		return overlayAbsent
	}
	return overlayUnseen
}

func (a overlayAnswer) told(inRecord bool) (told bool, why string) {
	switch a.hold {
	case overlayHeld, overlayImageFile:
		return true, ""
	case overlayAbsent:
		return false, "volume " + a.volume + " projects no item at it"
	case overlayMountedSince:
		why = "no mount of the pod holds it, while the configuration mounts it"
	default:
		why = "the daemon cannot see it and the pod's record does not hold it"
	}
	if inRecord {
		return true, ""
	}
	return false, why
}

func volumeFillName(volumes []corev1.Volume, name string) string {
	at := slices.IndexFunc(volumes, func(v corev1.Volume) bool { return v.Name == name })
	if at < 0 {
		return "(unset)"
	}
	items := func(list []corev1.KeyToPath) string {
		var kept []string
		for _, item := range list {
			kept = append(kept, item.Key+"="+item.Path)
		}
		return "[" + strings.Join(kept, ",") + "]"
	}
	v := volumes[at]
	switch {
	case v.ConfigMap != nil:
		return "volume " + name + " from ConfigMap " + v.ConfigMap.Name + " items " + items(v.ConfigMap.Items)
	case v.Secret != nil:
		return "volume " + name + " from Secret " + v.Secret.SecretName + " items " + items(v.Secret.Items)
	case v.Projected != nil:
		var sources []string
		for _, source := range v.Projected.Sources {
			switch {
			case source.ConfigMap != nil:
				sources = append(sources, "ConfigMap "+source.ConfigMap.Name+" items "+items(source.ConfigMap.Items))
			case source.Secret != nil:
				sources = append(sources, "Secret "+source.Secret.Name+" items "+items(source.Secret.Items))
			}
		}
		return "volume " + name + " projecting " + strings.Join(sources, " and ")
	case v.PersistentVolumeClaim != nil:
		return "volume " + name + " from claim " + v.PersistentVolumeClaim.ClaimName
	case v.NFS != nil:
		return "volume " + name + " from NFS " + v.NFS.Server + ":" + v.NFS.Path
	}
	return "volume " + name
}

func (r *Runtime) movedSessionStore(pod *corev1.Pod) (movedAddress, bool) {
	proxy := r.sessionProxyFlags()
	for i, value := range proxy {
		proxy[i] = kubeletEscape(value)
	}
	held := sessionStoreInPod(&pod.Spec)
	handed := sessionStoreName(r.sessionStore.Kind, r.sessionStore.DSNSecretKey(), proxy)
	if held == handed {
		return movedAddress{}, false
	}
	return movedAddress{where: "the session store", held: held, handed: handed}, true
}

func sessionStoreInPod(spec *corev1.PodSpec) string {
	return sessionStoreName(heldSessionStore(*spec))
}

func heldSessionStore(pod corev1.PodSpec) (ompsessions.StoreKind, string, []string) {
	for _, volume := range pod.Volumes {
		if volume.Name != providersVolume || volume.Secret == nil {
			continue
		}
		for _, item := range volume.Secret.Items {
			if item.Path == ompsessions.DSNFileName {
				return ompsessions.StorePostgres, item.Key, nil
			}
		}
	}
	for _, container := range pod.Containers {
		if proxy := sessionProxyFlagsIn(container.Command); proxy != nil {
			return ompsessions.StoreCloudSQLIAM, "", proxy
		}
	}
	return ompsessions.StoreVolume, "", nil
}

func sessionProxyFlagsIn(command []string) []string {
	proxy := make([]string, 0, 2*len(sessionProxyFlagNames)+4)
	for _, flag := range sessionProxyFlagNames {
		value, ok := flagValue(command, flag)
		if !ok {
			return nil
		}
		proxy = append(proxy, flag, value)
	}
	for _, flag := range [...]string{sessionProxyAccountFlag, sessionWriterAudienceFlag} {
		if value, ok := flagValue(command, flag); ok {
			proxy = append(proxy, flag, value)
		}
	}
	return proxy
}

func sessionStoreName(kind ompsessions.StoreKind, dsnSecret string, proxy []string) string {
	switch kind {
	case ompsessions.StorePostgres:
		return string(kind) + " key=" + dsnSecret
	case ompsessions.StoreCloudSQLIAM:
		return string(kind) + " " + strings.Join(proxy, " ")
	default:
		return string(ompsessions.StoreVolume)
	}
}

func namedURL(address string) string {
	if address == "" {
		return "(unset)"
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "xxxxx"
	}
	if u.User != nil || natsurl.UserinfoPastHost(u) {
		return u.Scheme + "://" + redact.URLWithCredentials
	}
	return u.Scheme + "://" + u.Host
}

func namedNATSURLs(urls []string) string {
	if len(urls) == 0 {
		return "(unset)"
	}
	named := make([]string, len(urls))
	for i, raw := range urls {
		named[i] = namedURL(raw)
	}
	return strings.Join(named, ",")
}
