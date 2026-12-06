package daemon

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

// sandboxNamespace is the namespace every object of these tests' cluster lives in, the one
// runtime.kubernetes.namespace they configure.
const sandboxNamespace = "legion"

// issueSandboxAPI is the Kubernetes API this package's tests talk to: the one stand-in the
// daemon's issue closes, its carried-child cleanup, its kind-of-pod tests and the idle release
// and wake rig all reach the runtime through, because a runtime built by the daemon's own boot
// takes a *rest.Config and nothing else. It is the fake of
// packages/daemon/internal/runtime/sandbox/rig_test.go (its `rig` type, its `control` loop and
// its `createPod`) rebuilt over HTTP rather than over client-go's object trackers.
//
// The controller stand-in is opt-in. run reconciles pods and Services. runSuspensionOnly
// acknowledges Suspended Sandboxes with no pod, but changes no pods or Services. With neither,
// the API serves the daemon's requests without reconciling. Each Sandbox stands for the disk
// of the pod it would have, since an issue pod's disk is its own generic ephemeral volume
// whose claim the pod owns: only a foreground delete, which garbage collection carries
// through the pod to the claim, takes it.
//
// What it serves is the subset the runtime uses: namespaced Sandboxes, pods, Services and Secrets,
// each resource listable, watchable (with client-go's watch-list semantics: the initial
// ADDED events and the `k8s.io/initial-events-end` bookmark), readable, writable and deletable.
// Every PersistentVolumeClaim request is refused, as the restricted daemon identity's is.
//
// In full mode a Running Sandbox with no pod gets a Ready pod from its podTemplate, with the
// controller's owner reference and labels. A Suspended Sandbox's pod is deleted, and a pass
// that finds no pod reports it Suspended. A Sandbox's Service is made when it asks for one and
// removed with it. Each pod it reports Ready starts the pod's processes through onPodReady —
// in this rig, a real `legion launcher` per role.
type issueSandboxAPI struct {
	// url is the server a test served the API on (serve), empty until one did.
	url     string
	mu      sync.Mutex
	rv      int64
	objects map[string]map[string]map[string]any
	watches map[string][]chan kubeEvent
	// unexpected is every request the API did not know, which the rig fails on: a runtime asking
	// for something this stand-in does not serve is a hole in the stand-in, never a pass.
	unexpected   []string
	pvcRequests  int
	requests     []string
	beforeWrite  func(method, namespace, resource, name string)
	uids         int
	finishProbes bool
	probePending bool
	probeOutput  string
	// disks are the disks of the Sandboxes' pods, by Sandbox name, while they exist: an issue
	// pod's disk is its own generic ephemeral volume, whose claim `<pod>-issue` the pod owns, so
	// a Sandbox's arrival stands for its pod's disk and only the Sandbox's foreground delete,
	// which garbage collection carries through the pod to the claim, takes it. deletes are the
	// options each Sandbox delete was asked with, and created every Sandbox a test's daemon made.
	disks   map[string]bool
	deletes map[string]metav1.DeleteOptions
	created []string
	// onPodReady runs, off the API's lock, for every pod the controller created and reported
	// Ready, with the pod's own uid and each of its roles' launcher tokens; onPodGone for every
	// pod it deleted. Both are the rig's.
	onPodReady func(pod, uid string, roles map[string]string)
	onPodGone  func(pod string)
	// Project a slot's Secret before starting launchers and whenever its version changes.
	onSecret  func(pod, slot string, data map[string][]byte)
	projected map[string]string // pod UID and Secret name to the last projected version
	// hold, when set, holds each watch at the first event it picks until release is closed, and
	// every event behind it with it (holdWatches): a watch the API server is slow to deliver, while
	// the API already answers the write that event carries.
	hold    func(resource string, event kubeEvent) bool
	release <-chan struct{}
}

// holdWatches has every watch hold at the first event hold picks until release is closed, and
// every event behind it with it, as withHeldSandboxEvents does for internal/runtime/sandbox's rig.
func (a *issueSandboxAPI) holdWatches(release <-chan struct{}, hold func(resource string, event kubeEvent) bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hold, a.release = hold, release
}

// heldReleaseRecord picks the write of a release's record on a kept Sandbox that its Secrets are
// deleted (sandbox's secretsReleasedAnnotation), which a Sandbox's MODIFIED event carries.
func heldReleaseRecord(resource string, event kubeEvent) bool {
	meta, _ := event.Object["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	return resource == "sandboxes" && event.Type == "MODIFIED" && annotations[secretsReleased] != nil
}

// kubeEvent is one watch event: its type and the object it carries.
type kubeEvent struct {
	Type   string         `json:"type"`
	Object map[string]any `json:"object"`
}

// kubeResource is the plural resource name of one of the four kinds the API serves, and the kind
// and apiVersion its list and its bookmark carry.
type kubeResource struct{ resource, kind, apiVersion string }

var kubeResources = []kubeResource{
	{"sandboxes", "Sandbox", "agents.x-k8s.io/v1beta1"},
	{"pods", "Pod", "v1"},
	{"services", "Service", "v1"},
	{"secrets", "Secret", "v1"},
}

func kubeResourceOf(name string) (kubeResource, bool) {
	for _, r := range kubeResources {
		if r.resource == name {
			return r, true
		}
	}
	return kubeResource{}, false
}

// newIssueSandboxAPI is the API holding sandboxes, each with the disk of the pod it stands for.
// It serves nothing of itself: a caller mounts it on a server of its own, or calls serve.
func newIssueSandboxAPI(sandboxes ...map[string]any) *issueSandboxAPI {
	a := &issueSandboxAPI{objects: map[string]map[string]map[string]any{},
		watches: map[string][]chan kubeEvent{}, disks: map[string]bool{}, deletes: map[string]metav1.DeleteOptions{}}
	for _, r := range kubeResources {
		a.objects[r.resource] = map[string]map[string]any{}
	}
	for _, object := range sandboxes {
		meta := object["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		namespace, _ := meta["namespace"].(string)
		if namespace == "" {
			namespace = sandboxNamespace
			meta["namespace"] = namespace
		}
		key := kubeObjectKey(namespace, name)
		a.objects["sandboxes"][key], a.disks[key] = object, true
	}
	return a
}

// serve puts the API on a server of its own, closed with the test, and answers its URL.
func (a *issueSandboxAPI) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(a)
	t.Cleanup(server.Close)
	a.url = server.URL
	return a.url
}

// sandboxRESTConfig is how a test's runtime reaches the API served at host. The stand-in decodes
// and encodes JSON alone, and client-go's typed clients prefer protobuf for the built-in group
// unless the configuration names a content type (rest.Request.UseProtobufAsDefaultIfPreferred),
// so it names JSON for both directions: without it a Secret write arrives as protobuf and the
// stand-in answers 400.
func sandboxRESTConfig(host string) *rest.Config {
	return &rest.Config{Host: host, ContentConfig: rest.ContentConfig{
		ContentType: "application/json", AcceptContentTypes: "application/json",
	}}
}

// issueSandbox is a Running issue Sandbox of tree and issue as the API holds it, owning no volume
// claim template: its pod's disk is the pod's own.
func issueSandbox(name, uid, tree, issue string) map[string]any {
	return map[string]any{
		"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
		"metadata": map[string]any{"name": name, "namespace": sandboxNamespace, "uid": uid, "resourceVersion": "1", "generation": float64(1),
			"labels": map[string]any{"legion.dev/project": "legion", "legion.dev/tree": tree, "legion.dev/issue": issue}},
		"spec": map[string]any{"operatingMode": "Running"},
	}
}

// keptIssueSandbox is issueSandbox in mode for an issue whose microVM pod keeps its volume: the
// Sandbox owns the one `issue` claim template of that volume, labelled with the project, the issue
// and legion.dev/volume=kept and with no tree, as the sandbox runtime's issuePod.disk writes it.
// Its pod template projects the session database's URL file from the providers Secret, as the pod
// of every deployment whose sessions are in Postgres does: the runtime reads that template before
// it deletes a Sandbox that owns a volume (guardSessionVolumeReap).
func keptIssueSandbox(name, uid, tree, issue, mode string) map[string]any {
	object := issueSandbox(name, uid, tree, issue)
	spec := object["spec"].(map[string]any)
	spec["operatingMode"] = mode
	spec["volumeClaimTemplates"] = []any{map[string]any{
		"metadata": map[string]any{"name": "issue", "labels": map[string]any{
			"legion.dev/project": "legion", "legion.dev/issue": issue, "legion.dev/volume": "kept"}},
		"spec": map[string]any{"accessModes": []any{"ReadWriteOnce"}, "storageClassName": "example-microvm-rwo",
			"resources": map[string]any{"requests": map[string]any{"storage": "1Gi"}}},
	}}
	spec["podTemplate"] = map[string]any{"spec": map[string]any{"volumes": []any{map[string]any{
		"name": "providers", "secret": map[string]any{"secretName": "legion-legion-providers",
			"items": []any{map[string]any{"key": "SESSION_DSN", "path": "OMP_SESSION_SQL_DSN"}}},
	}}}}
	return object
}

// run starts the full controller stand-in until t ends.
func (a *issueSandboxAPI) run(t *testing.T) {
	a.loop(t, a.reconcile)
}

// runSuspensionOnly acknowledges suspension without creating pods. Its stop function also
// waits for the last pass, so a test can stop the controller before editing the template.
func (a *issueSandboxAPI) runSuspensionOnly(t *testing.T) func() {
	return a.loop(t, a.reportSuspensions)
}

func (a *issueSandboxAPI) loop(t *testing.T, pass func()) func() {
	t.Helper()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				pass()
			}
		}
	}()
	stopController := sync.OnceFunc(func() {
		close(stop)
		<-done
	})
	t.Cleanup(stopController)
	return stopController
}

// reportSuspensions acknowledges Suspended Sandboxes with no pod without reconciling pods or Services.
func (a *issueSandboxAPI) reportSuspensions() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for name, object := range a.objects["sandboxes"] {
		spec, _ := object["spec"].(map[string]any)
		if _, hasPod := a.objects["pods"][name]; !hasPod && spec["operatingMode"] == "Suspended" {
			a.reportSuspendedLocked(name, object)
		}
	}
}

// reconcile is one full pass of the controller stand-in.
func (a *issueSandboxAPI) reconcile() {
	type work struct {
		pod   string
		uid   string
		roles map[string]string
		gone  bool
	}
	type projection struct {
		pod, slot string
		data      map[string][]byte
	}
	var projections []projection
	var todo []work
	a.mu.Lock()
	for name, object := range a.objects["sandboxes"] {
		spec, _ := object["spec"].(map[string]any)
		mode, _ := spec["operatingMode"].(string)
		if mode == "" {
			mode = "Running"
		}
		_, hasPod := a.objects["pods"][name]
		if mode == "Suspended" && !hasPod {
			a.reportSuspendedLocked(name, object)
		}
		switch {
		case mode == "Running" && !hasPod:
			uid := a.createPodLocked(name, object)
			todo = append(todo, work{pod: name, uid: uid, roles: a.launcherTokensLocked(name)})
		case mode != "Running" && hasPod:
			pod := a.objects["pods"][name]
			uid, _ := pod["metadata"].(map[string]any)["uid"].(string)
			next := kubeClone(pod)
			next["metadata"].(map[string]any)["deletionTimestamp"] = time.Now().UTC().Format(time.RFC3339Nano)
			a.putLocked("pods", name, next)
			todo = append(todo, work{pod: name, uid: uid, gone: true})
		}
		if service, _ := spec["service"].(bool); service {
			if _, made := a.objects["services"][name]; !made {
				uid, _ := object["metadata"].(map[string]any)["uid"].(string)
				a.putLocked("services", name, controllerService(name, uid))
			}
		}
	}
	for name := range a.objects["services"] {
		if _, live := a.objects["sandboxes"][name]; !live {
			a.deleteLocked("services", name)
		}
	}
	for name := range a.objects["pods"] {
		if _, live := a.objects["sandboxes"][name]; !live {
			pod := a.objects["pods"][name]
			uid, _ := pod["metadata"].(map[string]any)["uid"].(string)
			next := kubeClone(pod)
			next["metadata"].(map[string]any)["deletionTimestamp"] = time.Now().UTC().Format(time.RFC3339Nano)
			a.putLocked("pods", name, next)
			todo = append(todo, work{pod: name, uid: uid, gone: true})
		}
	}
	project := a.onSecret
	if project != nil {
		projected := map[string]string{}
		for pod, object := range a.objects["pods"] {
			meta, _ := object["metadata"].(map[string]any)
			uid, _ := meta["uid"].(string)
			for name, secret := range a.objects["secrets"] {
				slot, ok := slotOfSecret(pod, name)
				if !ok || !ownedBySandboxNamed(secret, pod) {
					continue
				}
				secretMeta, _ := secret["metadata"].(map[string]any)
				version, _ := secretMeta["resourceVersion"].(string)
				key := uid + "/" + name
				projected[key] = version
				if a.projected[key] != version {
					projections = append(projections, projection{pod: pod, slot: slot, data: secretData(secret)})
				}
			}
		}
		a.projected = projected
	}
	ready := a.onPodReady
	gone := a.onPodGone
	a.mu.Unlock()
	for _, w := range todo {
		if !w.gone {
			continue
		}
		if gone != nil {
			gone(w.pod)
		}
		// Kubernetes removes a pod only after its processes have stopped. Keep the terminating
		// object visible during the real launcher's connection and transcript cleanup.
		a.mu.Lock()
		if pod := a.objects["pods"][w.pod]; pod != nil && pod["metadata"].(map[string]any)["uid"] == w.uid {
			a.deleteLocked("pods", w.pod)
		}
		a.mu.Unlock()
	}
	for _, p := range projections {
		project(p.pod, p.slot, p.data)
	}
	for _, w := range todo {
		if !w.gone && ready != nil {
			ready(w.pod, w.uid, w.roles)
		}
	}
}

// reportSuspendedLocked acknowledges the Sandbox's current generation after a pass found no pod.
func (a *issueSandboxAPI) reportSuspendedLocked(name string, object map[string]any) {
	const suspended = "Suspended"
	metadata, _ := object["metadata"].(map[string]any)
	generation := kubeGeneration(metadata)
	status, _ := object["status"].(map[string]any)
	conditions, _ := status["conditions"].([]any)
	index := len(conditions)
	var transitionTime string
	for i, entry := range conditions {
		c, _ := entry.(map[string]any)
		if c["type"] != suspended {
			continue
		}
		if c["status"] == string(metav1.ConditionTrue) {
			if c["observedGeneration"] == generation {
				return
			}
			transitionTime, _ = c["lastTransitionTime"].(string)
		}
		index = i
		break
	}
	if transitionTime == "" {
		transitionTime = time.Now().UTC().Format(time.RFC3339)
	}

	// Copy only the containers being changed. putLocked snapshots the whole object for watchers.
	updated := make([]any, max(len(conditions), index+1))
	copy(updated, conditions)
	updated[index] = map[string]any{
		"type": suspended, "status": string(metav1.ConditionTrue), "observedGeneration": generation,
		"lastTransitionTime": transitionTime, "reason": "PodTerminated",
		"message": "Pod has been terminated. Sandbox is suspended",
	}
	nextStatus := make(map[string]any, len(status)+1)
	maps.Copy(nextStatus, status)
	nextStatus["conditions"] = updated
	next := maps.Clone(object)
	next["status"] = nextStatus
	a.putLocked("sandboxes", name, next)
}

// launcherTokensLocked is every role of the pod with the launcher token the daemon wrote into its
// role Secret: the pod's own view of <roles-dir>/<role>/launcher/LAUNCHER_TOKEN.
func (a *issueSandboxAPI) launcherTokensLocked(pod string) map[string]string {
	roles := map[string]string{}
	for name, object := range a.objects["secrets"] {
		role, ok := slotOfSecret(pod, name)
		if !ok || !ownedBySandboxNamed(object, pod) {
			continue
		}
		token := secretData(object)["LAUNCHER_TOKEN"]
		if len(token) == 0 {
			continue
		}
		roles[role] = string(token)
	}
	return roles
}

func slotOfSecret(pod, name string) (string, bool) {
	slot, ok := strings.CutPrefix(name, pod+"-")
	if !ok {
		return "", false
	}
	return strings.CutSuffix(slot, "-boot")
}

// A name alone can match the prefix of another Sandbox's name, such as "issue-1" and "issue-1-8".
func ownedBySandboxNamed(object map[string]any, sandbox string) bool {
	namespace, plain := kubeObjectIdentity(sandbox)
	metaNamespace, _ := object["metadata"].(map[string]any)["namespace"].(string)
	if metaNamespace != "" && metaNamespace != namespace {
		return false
	}
	meta, _ := object["metadata"].(map[string]any)
	refs, _ := meta["ownerReferences"].([]any)
	for _, ref := range refs {
		owner, _ := ref.(map[string]any)
		if owner["kind"] == "Sandbox" && owner["name"] == plain {
			return true
		}
	}
	return false
}

func secretData(secret map[string]any) map[string][]byte {
	encoded, _ := secret["data"].(map[string]any)
	data := make(map[string][]byte, len(encoded))
	for key, value := range encoded {
		text, _ := value.(string)
		if decoded, err := base64.StdEncoding.DecodeString(text); err == nil {
			data[key] = decoded
		}
	}
	return data
}

// createPodLocked makes the pod the Sandbox's podTemplate describes, Ready: the controller's own
// pod, owned by the Sandbox, carrying its labels, with every init container completed and every
// container running, as sandbox/rig_test.go's createPod and runningStatusOf build it. Its
// creationTimestamp is the one an API server stamps and serves, to the second: the runtime reads
// it as the moment an unscheduled pod began to wait when its PodScheduled condition carries no
// transition time (sandbox's observe).
func (a *issueSandboxAPI) createPodLocked(name string, sandbox map[string]any) string {
	spec, _ := sandbox["spec"].(map[string]any)
	template, _ := kubeClone(spec)["podTemplate"].(map[string]any)
	if template == nil {
		return ""
	}
	podSpec, _ := template["spec"].(map[string]any)
	if podSpec == nil {
		return ""
	}
	meta, _ := sandbox["metadata"].(map[string]any)
	uid, _ := meta["uid"].(string)
	namespace, plain := kubeObjectIdentity(name)
	labels := map[string]any{}
	if templateMeta, _ := template["metadata"].(map[string]any); templateMeta != nil {
		if written, _ := templateMeta["labels"].(map[string]any); written != nil {
			labels = written
		}
	}
	a.uids++
	podUID := fmt.Sprintf("uid-pod-%d", a.uids)
	podSpec["nodeName"] = "ip-192-0-2-7"
	pod := map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{
			"name": plain, "namespace": namespace, "labels": labels,
			"uid": podUID, "creationTimestamp": time.Now().UTC().Format(time.RFC3339),
			"ownerReferences": []any{map[string]any{
				"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": plain, "uid": uid, "controller": true,
			}},
		},
		"spec":   podSpec,
		"status": sandboxPodStatus(podSpec),
	}
	if labels["legion.dev/probe"] == "image" {
		switch {
		case a.probePending:
			delete(podSpec, "nodeName")
			pod["status"] = map[string]any{"phase": "Pending", "conditions": []any{map[string]any{"type": "PodScheduled", "status": "False", "reason": "Unschedulable", "message": "fixture pool has no capacity"}}}
		case a.finishProbes:
			pod["status"] = map[string]any{"phase": "Succeeded", "containerStatuses": []any{map[string]any{"name": "probe", "state": map[string]any{"terminated": map[string]any{"exitCode": float64(0), "reason": "Completed"}}}}}
		}
	}
	a.putLocked("pods", name, pod)
	return podUID
}

// sandboxPodStatus is a Running pod's status for spec: every init container completed and every
// container running (sandbox/rig_test.go's runningStatusOf).
func sandboxPodStatus(podSpec map[string]any) map[string]any {
	status := map[string]any{"phase": "Running"}
	var inits []any
	if containers, _ := podSpec["initContainers"].([]any); containers != nil {
		for _, c := range containers {
			container, _ := c.(map[string]any)
			name, _ := container["name"].(string)
			inits = append(inits, map[string]any{
				"name": name, "ready": false, "restartCount": float64(0), "image": container["image"], "imageID": "",
				"state": map[string]any{"terminated": map[string]any{"exitCode": float64(0), "reason": "Completed"}},
			})
		}
	}
	if inits != nil {
		status["initContainerStatuses"] = inits
	}
	var running []any
	if containers, _ := podSpec["containers"].([]any); containers != nil {
		for _, c := range containers {
			container, _ := c.(map[string]any)
			name, _ := container["name"].(string)
			running = append(running, map[string]any{
				"name": name, "ready": true, "restartCount": float64(0), "image": container["image"], "imageID": "",
				"state": map[string]any{"running": map[string]any{"startedAt": time.Now().UTC().Format(time.RFC3339)}},
			})
		}
	}
	if running != nil {
		status["containerStatuses"] = running
	}
	return status
}

// controllerService is the headless Service the Agent Sandbox controller makes for a Sandbox that
// asks for one, as outbox_issue_suspend_test.go's controllerService builds it.
func controllerService(name, uid string) map[string]any {
	namespace, plain := kubeObjectIdentity(name)
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(plain))
	label := map[string]any{"agents.x-k8s.io/sandbox-name-hash": fmt.Sprintf("%08x", hash.Sum32())}
	return map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": plain, "namespace": namespace, "labels": label,
			"ownerReferences": []any{map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": plain, "uid": uid, "controller": true}}},
		"spec": map[string]any{"clusterIP": "None", "selector": label},
	}
}

// putLocked writes a copy of object as resource's name at a fresh resourceVersion and tells every
// watcher. The copy is what is stored and what the watchers carry, and nothing writes it again, so
// a watcher encoding an event never reads a map another request is editing.
func (a *issueSandboxAPI) putLocked(resource, name string, object map[string]any) map[string]any {
	a.rv++
	stored := kubeClone(object)
	meta, _ := stored["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		stored["metadata"] = meta
	}
	namespace, plain := kubeObjectIdentity(name)
	if explicit, _ := meta["namespace"].(string); explicit != "" {
		namespace = explicit
	}
	meta["name"], meta["namespace"] = plain, namespace
	name = kubeObjectKey(namespace, plain)
	_, existed := a.objects[resource][name]
	meta["resourceVersion"] = fmt.Sprint(a.rv)
	a.objects[resource][name] = stored
	kind := "ADDED"
	if existed {
		kind = "MODIFIED"
	}
	a.notifyLocked(resource, kubeEvent{Type: kind, Object: stored})
	return stored
}

// kubeClone is a deep copy of a decoded JSON object.
func kubeClone(object map[string]any) map[string]any {
	if object == nil {
		return nil
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return map[string]any{}
	}
	var copied map[string]any
	if err := json.Unmarshal(encoded, &copied); err != nil {
		return map[string]any{}
	}
	return copied
}

// deleteLocked removes resource's name and tells every watcher.
func (a *issueSandboxAPI) deleteLocked(resource, name string) {
	object, ok := a.objects[resource][name]
	if !ok {
		return
	}
	a.rv++
	delete(a.objects[resource], name)
	a.notifyLocked(resource, kubeEvent{Type: "DELETED", Object: object})
}

func (a *issueSandboxAPI) notifyLocked(resource string, event kubeEvent) {
	for _, watch := range a.watches[resource] {
		select {
		case watch <- event:
		default:
		}
	}
}

// sandbox is the Sandbox named name as the API holds it, or nil.
func (a *issueSandboxAPI) sandbox(name string) map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.objects["sandboxes"][name]
}

// editTemplateMetadata applies edit to the metadata of the pod template the Sandbox name stores and
// stores the Sandbox again, as a daemon of another release wrote that template; the Sandbox keeps
// its operatingMode. runSandboxAgain edits the template's spec.
func (a *issueSandboxAPI) editTemplateMetadata(t *testing.T, name string, edit func(metadata map[string]any)) {
	t.Helper()
	held := a.sandbox(name)
	if held == nil {
		t.Fatalf("the API holds no Sandbox %s whose template to edit", name)
	}
	object := kubeClone(held)
	spec, _ := object["spec"].(map[string]any)
	template, _ := spec["podTemplate"].(map[string]any)
	if template == nil {
		t.Fatalf("the Sandbox %s holds no pod template, so no launch wrote one", name)
	}
	metadata, _ := template["metadata"].(map[string]any)
	if metadata == nil {
		metadata = map[string]any{}
		template["metadata"] = metadata
	}
	edit(metadata)
	a.mu.Lock()
	a.putLocked("sandboxes", name, object)
	a.mu.Unlock()
}

// pod is whether a pod of name exists.
func (a *issueSandboxAPI) pod(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.objects["pods"][name]
	return ok
}

// controllerSandboxPodOf is the pod of name as the API holds it, decoded, with the shape its
// Sandbox's template records; false while the API holds no such pod. A stored object is never
// written again (putLocked), so it is encoded under the lock and decoded outside it.
func (a *issueSandboxAPI) controllerSandboxPodOf(name string) (controllerSandboxPodSeen, bool) {
	a.mu.Lock()
	object, ok := a.objects["pods"][name]
	var shape string
	if s := a.objects["sandboxes"][name]; s != nil {
		spec, _ := s["spec"].(map[string]any)
		template, _ := spec["podTemplate"].(map[string]any)
		meta, _ := template["metadata"].(map[string]any)
		annotations, _ := meta["annotations"].(map[string]any)
		shape, _ = annotations[controllerSandboxShapeKey].(string)
	}
	var encoded []byte
	var err error
	if ok {
		encoded, err = json.Marshal(object)
	}
	a.mu.Unlock()
	if !ok || err != nil {
		return controllerSandboxPodSeen{}, false
	}
	var pod corev1.Pod
	if err := json.Unmarshal(encoded, &pod); err != nil {
		return controllerSandboxPodSeen{}, false
	}
	return controllerSandboxPodSeen{uid: string(pod.UID), pod: pod, shape: shape}, true
}

// mode is the Sandbox's operatingMode, "deleted" once the API no longer holds it.
func (a *issueSandboxAPI) mode(name string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	object, ok := a.objects["sandboxes"][name]
	if !ok {
		return "deleted"
	}
	spec, _ := object["spec"].(map[string]any)
	mode, _ := spec["operatingMode"].(string)
	if mode == "" {
		return "Running"
	}
	return mode
}

// label is the Sandbox's label key, "" once the API no longer has it.
func (a *issueSandboxAPI) label(name, key string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	object, ok := a.objects["sandboxes"][name]
	if !ok {
		return ""
	}
	labels, _ := object["metadata"].(map[string]any)["labels"].(map[string]any)
	value, _ := labels[key].(string)
	return value
}

// uid is the Sandbox's uid, "" once the API no longer has it.
func (a *issueSandboxAPI) uid(name string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	object, ok := a.objects["sandboxes"][name]
	if !ok {
		return ""
	}
	uid, _ := object["metadata"].(map[string]any)["uid"].(string)
	return uid
}

// disk is whether the disk of the Sandbox's pod, the claim that pod owns, still exists.
func (a *issueSandboxAPI) disk(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.disks[name]
}

// deleted is the options of the Sandbox's delete, and whether one was requested.
func (a *issueSandboxAPI) deleted(name string) (metav1.DeleteOptions, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	options, ok := a.deletes[name]
	return options, ok
}

// initEnv is the environment variable names of the Sandbox's workspace-init container, from the
// pod template the daemon's Running patch wrote; nil when the Sandbox has no template.
func (a *issueSandboxAPI) initEnv(name string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	object, ok := a.objects["sandboxes"][name]
	if !ok {
		return nil
	}
	template, _ := object["spec"].(map[string]any)["podTemplate"].(map[string]any)
	if template == nil {
		return nil
	}
	containers, _ := template["spec"].(map[string]any)["initContainers"].([]any)
	var names []string
	for _, c := range containers {
		container := c.(map[string]any)
		if container["name"] != "workspace-init" {
			continue
		}
		env, _ := container["env"].([]any)
		for _, e := range env {
			variable, _ := e.(map[string]any)
			name, _ := variable["name"].(string)
			names = append(names, name)
		}
	}
	return names
}

// requireServed fails the test naming every request the API did not know.
func (a *issueSandboxAPI) requireServed(t *testing.T) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.unexpected) > 0 {
		t.Errorf("the rig's Kubernetes API did not serve %v", a.unexpected)
	}
}

func (a *issueSandboxAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/log") {
		namespace, resource, name, ok := kubePath(strings.TrimSuffix(r.URL.Path, "/log"))
		a.mu.Lock()
		_, present := a.objects["pods"][kubeObjectKey(namespace, name)]
		output := a.probeOutput
		a.requests = append(a.requests, r.Method+" "+r.URL.Path)
		a.mu.Unlock()
		if ok && resource == "pods" && present && output != "" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, output)
			return
		}
		a.unserved(w, r)
		return
	}
	namespace, resource, name, ok := kubePath(r.URL.Path)
	if !ok {
		a.unserved(w, r)
		return
	}
	a.mu.Lock()
	a.requests = append(a.requests, r.Method+" "+r.URL.Path)
	a.mu.Unlock()
	if name != "" {
		name = kubeObjectKey(namespace, name)
	}
	if resource == "persistentvolumeclaims" {
		a.mu.Lock()
		a.pvcRequests++
		a.mu.Unlock()
		kubeStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden)
		return
	}
	kind, known := kubeResourceOf(resource)
	if !known {
		a.unserved(w, r)
		return
	}
	if r.URL.Query().Get("watch") == "true" {
		a.watch(w, r, kind)
		return
	}
	switch {
	case r.Method == http.MethodGet && name == "":
		a.list(w, r, kind)
	case r.Method == http.MethodGet:
		a.get(w, kind, name)
	case r.Method == http.MethodPost && name == "":
		a.create(w, r, kind)
	case r.Method == http.MethodPut:
		a.replace(w, r, kind, name)
	case r.Method == http.MethodPatch:
		a.patch(w, r, kind, name)
	case r.Method == http.MethodDelete:
		a.remove(w, r, kind, name)
	default:
		a.unserved(w, r)
	}
}

func (a *issueSandboxAPI) unserved(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.unexpected = append(a.unexpected, r.Method+" "+r.URL.Path)
	a.mu.Unlock()
	kubeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound)
}

// kubePath is the resource and object name of a namespaced Kubernetes path, for the two API roots
// the runtime uses: /api/v1/namespaces/<ns>/<resource>[/<name>] and
// /apis/<group>/<version>/namespaces/<ns>/<resource>[/<name>].
func kubePath(path string) (namespace, resource, name string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, part := range parts {
		if part != "namespaces" || i+2 >= len(parts) {
			continue
		}
		rest := parts[i+2:]
		switch len(rest) {
		case 1:
			return parts[i+1], rest[0], "", true
		case 2:
			return parts[i+1], rest[0], rest[1], true
		}
		return "", "", "", false
	}
	return "", "", "", false
}

func kubeObjectKey(namespace, name string) string {
	if namespace == "" || namespace == sandboxNamespace {
		return name
	}
	return namespace + "/" + name
}

func kubeObjectIdentity(key string) (namespace, name string) {
	if namespace, name, ok := strings.Cut(key, "/"); ok {
		return namespace, name
	}
	return sandboxNamespace, key
}

func kubeRequestSelects(r *http.Request, object map[string]any) bool {
	namespace, _, _, ok := kubePath(r.URL.Path)
	meta, _ := object["metadata"].(map[string]any)
	return ok && meta["namespace"] == namespace
}

func kubeStatus(w http.ResponseWriter, code int, reason metav1.StatusReason) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status: "Failure", Reason: reason, Code: int32(code)})
}

func (a *issueSandboxAPI) list(w http.ResponseWriter, r *http.Request, kind kubeResource) {
	a.mu.Lock()
	items := []any{}
	for _, object := range a.objects[kind.resource] {
		if kubeRequestSelects(r, object) && kubeSelected(object, r.URL.Query().Get("labelSelector")) {
			items = append(items, object)
		}
	}
	rv := fmt.Sprint(a.rv)
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"apiVersion": kind.apiVersion, "kind": kind.kind + "List",
		"metadata": map[string]any{"resourceVersion": rv}, "items": items,
	})
}

func (a *issueSandboxAPI) get(w http.ResponseWriter, kind kubeResource, name string) {
	a.mu.Lock()
	object, ok := a.objects[kind.resource][name]
	a.mu.Unlock()
	if !ok {
		kubeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(object)
}

func (a *issueSandboxAPI) create(w http.ResponseWriter, r *http.Request, kind kubeResource) {
	var object map[string]any
	if err := json.NewDecoder(r.Body).Decode(&object); err != nil {
		a.mu.Lock()
		a.unexpected = append(a.unexpected, fmt.Sprintf("POST %s (%s): %v", r.URL.Path, r.Header.Get("Content-Type"), err))
		a.mu.Unlock()
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	meta, _ := object["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	namespace, _, _, _ := kubePath(r.URL.Path)
	meta["namespace"] = namespace
	name = kubeObjectKey(namespace, name)
	a.mu.Lock()
	before := a.beforeWrite
	a.mu.Unlock()
	if before != nil {
		before(r.Method, namespace, kind.resource, meta["name"].(string))
	}
	a.mu.Lock()
	if _, taken := a.objects[kind.resource][name]; taken {
		a.mu.Unlock()
		kubeStatus(w, http.StatusConflict, metav1.StatusReasonAlreadyExists)
		return
	}
	a.uids++
	meta["uid"], meta["generation"] = fmt.Sprintf("uid-%s-%d", kind.resource, a.uids), float64(1)
	meta["creationTimestamp"] = time.Now().UTC().Format(time.RFC3339)
	object["apiVersion"], object["kind"] = kind.apiVersion, kind.kind
	stored := a.putLocked(kind.resource, name, object)
	if kind.resource == "sandboxes" {
		a.disks[name], a.created = true, append(a.created, name)
		// The controller makes the headless Service of a Sandbox that asks for one as soon as the
		// Sandbox arrives, so a test that runs no controller loop still sees it.
		if spec, _ := stored["spec"].(map[string]any); spec["service"] == true {
			if _, made := a.objects["services"][name]; !made {
				uid, _ := stored["metadata"].(map[string]any)["uid"].(string)
				a.putLocked("services", name, controllerService(name, uid))
			}
		}
	}
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(stored)
}

func (a *issueSandboxAPI) replace(w http.ResponseWriter, r *http.Request, kind kubeResource, name string) {
	var object map[string]any
	if err := json.NewDecoder(r.Body).Decode(&object); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	before := a.beforeWrite
	a.mu.Unlock()
	if before != nil {
		namespace, plain := kubeObjectIdentity(name)
		before(r.Method, namespace, kind.resource, plain)
	}
	a.mu.Lock()
	if _, ok := a.objects[kind.resource][name]; !ok {
		a.mu.Unlock()
		kubeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound)
		return
	}
	meta, _ := object["metadata"].(map[string]any)
	if meta == nil {
		namespace, plain := kubeObjectIdentity(name)
		meta = map[string]any{"name": plain, "namespace": namespace}
		object["metadata"] = meta
	}
	object["apiVersion"], object["kind"] = kind.apiVersion, kind.kind
	stored := a.putLocked(kind.resource, name, object)
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(stored)
}

// patch applies the runtime's JSON patch (a Sandbox's operatingMode and labels, each with its
// `test` preconditions) or a JSON merge patch (a role's address record, a suspension naming a
// displaced pod), as outbox_issue_suspend_test.go's stand-in does.
// Only a changed Sandbox spec bumps its generation, once per patch.
func (a *issueSandboxAPI) patch(w http.ResponseWriter, r *http.Request, kind kubeResource, name string) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	held, ok := a.objects[kind.resource][name]
	if !ok {
		kubeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound)
		return
	}
	object := kubeClone(held)
	meta, _ := object["metadata"].(map[string]any)
	var specPatched bool
	if strings.HasPrefix(strings.TrimSpace(string(body)), "{") {
		var merge map[string]any
		if err := json.Unmarshal(body, &merge); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, specPatched = merge["spec"]
		kubeMerge(object, merge)
	} else {
		var ops []struct {
			Op    string `json:"op"`
			Path  string `json:"path"`
			Value any    `json:"value"`
		}
		if err := json.Unmarshal(body, &ops); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		spec, _ := object["spec"].(map[string]any)
		for _, op := range ops {
			switch {
			case op.Op == "test" && op.Path == "/metadata/uid" && op.Value == meta["uid"]:
			case op.Op == "test" && op.Path == "/metadata/resourceVersion" && op.Value == meta["resourceVersion"]:
			case op.Op == "test":
				http.Error(w, "stale patch: "+op.Path, http.StatusConflict)
				return
			case op.Op == "add" && strings.HasPrefix(op.Path, "/spec/"):
				spec[kubePointer(strings.TrimPrefix(op.Path, "/spec/"))] = op.Value
				specPatched = true
			case op.Op == "add" && strings.HasPrefix(op.Path, "/metadata/labels/"):
				labels, _ := meta["labels"].(map[string]any)
				if labels == nil {
					labels = map[string]any{}
					meta["labels"] = labels
				}
				labels[kubePointer(strings.TrimPrefix(op.Path, "/metadata/labels/"))] = op.Value
			case op.Op == "add" && strings.HasPrefix(op.Path, "/metadata/annotations/"):
				annotations, _ := meta["annotations"].(map[string]any)
				if annotations == nil {
					annotations = map[string]any{}
					meta["annotations"] = annotations
				}
				annotations[kubePointer(strings.TrimPrefix(op.Path, "/metadata/annotations/"))] = op.Value
			default:
				http.Error(w, "unexpected patch "+op.Op+" "+op.Path, http.StatusConflict)
				return
			}
		}
	}
	if kind.resource == "sandboxes" {
		heldMeta, _ := held["metadata"].(map[string]any)
		if specPatched && !reflect.DeepEqual(held["spec"], object["spec"]) {
			meta["generation"] = kubeGeneration(heldMeta) + 1
		} else if generation, ok := heldMeta["generation"]; ok {
			meta["generation"] = generation
		} else {
			delete(meta, "generation")
		}
	}
	stored := a.putLocked(kind.resource, name, object)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(stored)
}

// kubePointer is one JSON Pointer token with its escapes undone.
func kubePointer(token string) string {
	return strings.NewReplacer("~1", "/", "~0", "~").Replace(token)
}

func kubeGeneration(meta map[string]any) float64 {
	generation, _ := meta["generation"].(float64)
	return generation
}

// kubeMerge applies a JSON merge patch to object: a null value removes its key, as the API server
// applies one (RFC 7386).
func kubeMerge(object, patch map[string]any) {
	for key, value := range patch {
		if value == nil {
			delete(object, key)
			continue
		}
		nested, isObject := value.(map[string]any)
		if !isObject {
			object[key] = value
			continue
		}
		target, ok := object[key].(map[string]any)
		if !ok {
			target = map[string]any{}
			object[key] = target
		}
		kubeMerge(target, nested)
	}
}

func (a *issueSandboxAPI) remove(w http.ResponseWriter, r *http.Request, kind kubeResource, name string) {
	var options metav1.DeleteOptions
	if err := json.NewDecoder(r.Body).Decode(&options); err != nil && err != io.EOF {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	object, ok := a.objects[kind.resource][name]
	if !ok {
		a.mu.Unlock()
		kubeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound)
		return
	}
	meta, _ := object["metadata"].(map[string]any)
	if p := options.Preconditions; p != nil &&
		(p.UID != nil && string(*p.UID) != meta["uid"] || p.ResourceVersion != nil && *p.ResourceVersion != meta["resourceVersion"]) {
		a.mu.Unlock()
		kubeStatus(w, http.StatusConflict, metav1.StatusReasonConflict)
		return
	}
	a.deleteLocked(kind.resource, name)
	if kind.resource == "sandboxes" {
		a.deletes[name] = options
		if options.PropagationPolicy != nil && *options.PropagationPolicy == metav1.DeletePropagationForeground {
			delete(a.disks, name)
		}
	}
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: "Success"})
}

// watch streams resource's events until the request's context ends. A watch that asks for the
// initial events (client-go's watch-list) gets an ADDED for every object it selects and then the
// `k8s.io/initial-events-end` bookmark, which is what tells the informer its store is complete.
func (a *issueSandboxAPI) watch(w http.ResponseWriter, r *http.Request, kind kubeResource) {
	selector := r.URL.Query().Get("labelSelector")
	events := make(chan kubeEvent, 256)
	a.mu.Lock()
	var initial []map[string]any
	if r.URL.Query().Get("sendInitialEvents") == "true" {
		for _, object := range a.objects[kind.resource] {
			if kubeRequestSelects(r, object) && kubeSelected(object, selector) {
				initial = append(initial, object)
			}
		}
	}
	rv := fmt.Sprint(a.rv)
	a.watches[kind.resource] = append(a.watches[kind.resource], events)
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		kept := a.watches[kind.resource][:0]
		for _, watch := range a.watches[kind.resource] {
			if watch != events {
				kept = append(kept, watch)
			}
		}
		a.watches[kind.resource] = kept
		a.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	encoder := json.NewEncoder(w)
	flusher, _ := w.(http.Flusher)
	write := func(event kubeEvent) bool {
		if err := encoder.Encode(event); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}
	if r.URL.Query().Get("sendInitialEvents") == "true" {
		for _, object := range initial {
			if !write(kubeEvent{Type: "ADDED", Object: object}) {
				return
			}
		}
		if !write(kubeEvent{Type: "BOOKMARK", Object: map[string]any{
			"apiVersion": kind.apiVersion, "kind": kind.kind,
			"metadata": map[string]any{"resourceVersion": rv, "annotations": map[string]any{"k8s.io/initial-events-end": "true"}},
		}}) {
			return
		}
	} else if flusher != nil {
		flusher.Flush()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case event := <-events:
			if !kubeRequestSelects(r, event.Object) || !kubeSelected(event.Object, selector) {
				continue
			}
			a.mu.Lock()
			hold, release := a.hold, a.release
			a.mu.Unlock()
			if hold != nil && hold(kind.resource, event) {
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			if !write(event) {
				return
			}
		}
	}
}

// kubeSelected is whether object's labels hold every `key=value` term of selector, an empty
// selector selecting every object (outbox_issue_suspend_test.go's selected).
func kubeSelected(object map[string]any, selector string) bool {
	meta, _ := object["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	for _, term := range strings.Split(selector, ",") {
		if term == "" {
			continue
		}
		key, value, _ := strings.Cut(term, "=")
		if labels[key] != value {
			return false
		}
	}
	return true
}
