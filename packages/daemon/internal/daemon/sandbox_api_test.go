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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const sandboxNamespace = "legion"

type issueSandboxAPI struct {
	url                   string
	prefix                string
	mu                    sync.Mutex
	rv                    int64
	objects               map[string]map[string]map[string]any
	watches               map[string][]chan kubeEvent
	unexpected            []string
	pvcRequests           int
	uids                  int
	disks                 map[string]bool
	diskIDs               map[string]string
	diskCount             int
	deletes               map[string]metav1.DeleteOptions
	created               []string
	onPodReady            func(pod, uid string, roles map[string]string)
	onPodGone             func(pod string)
	onSecret              func(pod, slot string, data map[string][]byte)
	projected             map[string]string
	projectSecretsOnWrite bool
	starting              map[string]startingPod
	// evictions runs one eviction at a time; evicting names the pods one is stopping. onEvict is
	// told of an eviction as it reaches the handler, onEvictTurn once it takes its turn.
	evictions   sync.Mutex
	evicting    map[string]bool
	onEvict     func(pod string)
	onEvictTurn func(pod string)
}

type kubeEvent struct {
	Type   string         `json:"type"`
	Object map[string]any `json:"object"`
}

const launcherPodUID = "legion.dev/launcher-pod-uid"

type startingPod struct {
	uid     string
	unbound []string
}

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

func newIssueSandboxAPI(sandboxes ...map[string]any) *issueSandboxAPI {
	a := &issueSandboxAPI{objects: map[string]map[string]map[string]any{}, watches: map[string][]chan kubeEvent{},
		disks: map[string]bool{}, diskIDs: map[string]string{}, deletes: map[string]metav1.DeleteOptions{}}
	for _, r := range kubeResources {
		a.objects[r.resource] = map[string]map[string]any{}
	}
	for _, object := range sandboxes {
		name := object["metadata"].(map[string]any)["name"].(string)
		a.objects["sandboxes"][name] = object
		a.newDiskLocked(name)
	}
	return a
}

func (a *issueSandboxAPI) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(a)
	t.Cleanup(server.Close)
	a.url = server.URL
	return a.url
}

func sandboxRESTConfig(host string) *rest.Config {
	return &rest.Config{Host: host, ContentConfig: rest.ContentConfig{
		ContentType: "application/json", AcceptContentTypes: "application/json",
	}}
}

func issueSandbox(name, uid, tree, issue string) map[string]any {
	return map[string]any{
		"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
		"metadata": map[string]any{"name": name, "namespace": sandboxNamespace, "uid": uid, "resourceVersion": "1", "generation": float64(1),
			"labels": map[string]any{"legion.dev/project": "legion", "legion.dev/tree": tree, "legion.dev/issue": issue}},
		"spec": map[string]any{"operatingMode": "Running"},
	}
}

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

func (a *issueSandboxAPI) run(t *testing.T) {
	a.loop(t, a.reconcile)
}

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
	stopped := false
	stopController := func() {
		if stopped {
			return
		}
		stopped = true
		close(stop)
		testwait.Receive(t, "the controller stand-in to stop", done)
	}
	t.Cleanup(stopController)
	return stopController
}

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
		case mode == "Running" && !hasPod && !a.evicting[name]:
			uid := a.createPodLocked(name, object)
			if unbound := a.unboundLaunchersLocked(name); uid != "" && len(unbound) > 0 {
				if a.starting == nil {
					a.starting = map[string]startingPod{}
				}
				a.starting[name] = startingPod{uid: uid, unbound: unbound}
				break
			}
			todo = append(todo, work{pod: name, uid: uid, roles: a.launcherTokensLocked(name)})
		case mode != "Running" && hasPod:
			a.deleteLocked("pods", name)
			todo = append(todo, work{pod: name, gone: true})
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
			a.deleteLocked("pods", name)
			todo = append(todo, work{pod: name, gone: true})
		}
	}
	for name, pending := range a.starting {
		pod, live := a.objects["pods"][name]
		meta, _ := pod["metadata"].(map[string]any)
		if uid, _ := meta["uid"].(string); !live || uid != pending.uid {
			delete(a.starting, name)
			continue
		}
		if a.launchersBoundLocked(name, pending) {
			delete(a.starting, name)
			todo = append(todo, work{pod: name, uid: pending.uid, roles: a.launcherTokensLocked(name)})
		}
	}
	project := a.onSecret
	if project != nil && !a.projectSecretsOnWrite {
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
		if w.gone && gone != nil {
			gone(w.pod)
		}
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

func (a *issueSandboxAPI) unboundLaunchersLocked(pod string) []string {
	var unbound []string
	for name, object := range a.objects["secrets"] {
		role, ok := slotOfSecret(pod, name)
		if !ok || !ownedBySandboxNamed(object, pod) || len(secretData(object)["LAUNCHER_TOKEN"]) == 0 {
			continue
		}
		meta, _ := object["metadata"].(map[string]any)
		annotations, _ := meta["annotations"].(map[string]any)
		if bound, _ := annotations[launcherPodUID].(string); bound == "" {
			unbound = append(unbound, role)
		}
	}
	return unbound
}

func (a *issueSandboxAPI) launchersBoundLocked(pod string, pending startingPod) bool {
	for _, role := range pending.unbound {
		object, ok := a.objects["secrets"][pod+"-"+role+"-boot"]
		if !ok {
			return false
		}
		meta, _ := object["metadata"].(map[string]any)
		annotations, _ := meta["annotations"].(map[string]any)
		if bound, _ := annotations[launcherPodUID].(string); bound != pending.uid {
			return false
		}
	}
	return true
}

func slotOfSecret(pod, name string) (string, bool) {
	slot, ok := strings.CutPrefix(name, pod+"-")
	if !ok {
		return "", false
	}
	return strings.CutSuffix(slot, "-boot")
}

func ownedBySandboxNamed(object map[string]any, sandbox string) bool {
	meta, _ := object["metadata"].(map[string]any)
	refs, _ := meta["ownerReferences"].([]any)
	for _, ref := range refs {
		owner, _ := ref.(map[string]any)
		if owner["kind"] == "Sandbox" && owner["name"] == sandbox {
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
	labels := map[string]any{}
	if templateMeta, _ := template["metadata"].(map[string]any); templateMeta != nil {
		if written, _ := templateMeta["labels"].(map[string]any); written != nil {
			labels = written
		}
	}
	a.uids++
	podUID := fmt.Sprintf("%suid-pod-%d", a.prefix, a.uids)
	podSpec["nodeName"] = "ip-192-0-2-7"
	pod := map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{
			"name": name, "namespace": sandboxNamespace, "labels": labels,
			"uid": podUID, "creationTimestamp": time.Now().UTC().Format(time.RFC3339),
			"ownerReferences": []any{map[string]any{
				"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": name, "uid": uid, "controller": true,
			}},
		},
		"spec":   podSpec,
		"status": sandboxPodStatus(podSpec),
	}
	a.putLocked("pods", name, pod)
	return podUID
}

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
		status["conditions"] = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	}
	return status
}

func controllerService(name, uid string) map[string]any {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(name))
	label := map[string]any{"agents.x-k8s.io/sandbox-name-hash": fmt.Sprintf("%08x", hash.Sum32())}
	return map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": name, "namespace": sandboxNamespace, "labels": label,
			"ownerReferences": []any{map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": name, "uid": uid, "controller": true}}},
		"spec": map[string]any{"clusterIP": "None", "selector": label},
	}
}

func (a *issueSandboxAPI) putLocked(resource, name string, object map[string]any) map[string]any {
	a.rv++
	stored := kubeClone(object)
	meta, _ := stored["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		stored["metadata"] = meta
	}
	_, existed := a.objects[resource][name]
	meta["resourceVersion"] = fmt.Sprint(a.rv)
	a.objects[resource][name] = stored
	if resource == "secrets" && a.projectSecretsOnWrite && a.onSecret != nil {
		refs, _ := meta["ownerReferences"].([]any)
		for _, ref := range refs {
			owner, _ := ref.(map[string]any)
			pod, _ := owner["name"].(string)
			if slot, ok := slotOfSecret(pod, name); owner["kind"] == "Sandbox" && ok {
				a.onSecret(pod, slot, secretData(stored))
				break
			}
		}
	}
	kind := "ADDED"
	if existed {
		kind = "MODIFIED"
	}
	a.notifyLocked(resource, kubeEvent{Type: kind, Object: stored})
	return stored
}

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

func (a *issueSandboxAPI) sandbox(name string) map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.objects["sandboxes"][name]
}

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

func (a *issueSandboxAPI) pod(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.objects["pods"][name]
	return ok
}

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

func (a *issueSandboxAPI) deleted(name string) (metav1.DeleteOptions, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	options, ok := a.deletes[name]
	return options, ok
}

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

func (a *issueSandboxAPI) requireServed(t *testing.T) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.unexpected) > 0 {
		t.Errorf("the rig's Kubernetes API did not serve %v", a.unexpected)
	}
}

func (a *issueSandboxAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if pod, ok := evictionPath(r.URL.Path); ok && r.Method == http.MethodPost {
		a.evict(w, r, pod)
		return
	}
	resource, name, ok := kubePath(r.URL.Path)
	if !ok {
		a.unserved(w, r)
		return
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

func kubePath(path string) (resource, name string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, part := range parts {
		if part != "namespaces" || i+2 >= len(parts) {
			continue
		}
		rest := parts[i+2:]
		switch len(rest) {
		case 1:
			return rest[0], "", true
		case 2:
			return rest[0], rest[1], true
		}
		return "", "", false
	}
	return "", "", false
}

// evictionPath names the pod of a request to its Eviction subresource.
func evictionPath(path string) (pod string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, part := range parts {
		if part == "namespaces" && i+2 < len(parts) {
			if rest := parts[i+2:]; len(rest) == 3 && rest[0] == "pods" && rest[2] == "eviction" {
				return rest[1], true
			}
			return "", false
		}
	}
	return "", false
}

// evict answers an eviction as the API server and the kubelet do for a pod no disruption budget
// covers: a pod whose UID the eviction's precondition names stops its containers, then its object
// is deleted, and the controller stand-in (reconcile) makes the Sandbox's next pod from its
// template. Evictions run one at a time, and the controller makes no pod under the name while one
// stops it, so an eviction that read the old UID never stops a pod made since.
func (a *issueSandboxAPI) evict(w http.ResponseWriter, r *http.Request, name string) {
	var eviction struct {
		DeleteOptions *metav1.DeleteOptions `json:"deleteOptions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&eviction); err != nil && err != io.EOF {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	uidOf := func() (string, bool) {
		object, ok := a.objects["pods"][name]
		meta, _ := object["metadata"].(map[string]any)
		uid, _ := meta["uid"].(string)
		return uid, ok
	}
	a.mu.Lock()
	enter, turn := a.onEvict, a.onEvictTurn
	a.mu.Unlock()
	if enter != nil {
		enter(name)
	}
	a.evictions.Lock()
	defer a.evictions.Unlock()
	if turn != nil {
		turn(name)
	}
	a.mu.Lock()
	uid, ok := uidOf()
	stale := ok && eviction.DeleteOptions != nil && eviction.DeleteOptions.Preconditions != nil &&
		eviction.DeleteOptions.Preconditions.UID != nil && string(*eviction.DeleteOptions.Preconditions.UID) != uid
	if ok && !stale {
		if a.evicting == nil {
			a.evicting = map[string]bool{}
		}
		a.evicting[name] = true
	}
	gone := a.onPodGone
	a.mu.Unlock()
	switch {
	case !ok:
		kubeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound)
		return
	case stale:
		kubeStatus(w, http.StatusConflict, metav1.StatusReasonConflict)
		return
	}
	if gone != nil {
		gone(name)
	}
	a.mu.Lock()
	if now, ok := uidOf(); ok && now == uid {
		a.deleteLocked("pods", name)
	}
	delete(a.evicting, name)
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: "Success"})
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
		if kubeSelected(object, r.URL.Query().Get("labelSelector")) {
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
	a.mu.Lock()
	if _, taken := a.objects[kind.resource][name]; taken {
		a.mu.Unlock()
		kubeStatus(w, http.StatusConflict, metav1.StatusReasonAlreadyExists)
		return
	}
	a.uids++
	meta["uid"], meta["generation"] = fmt.Sprintf("%suid-%s-%d", a.prefix, kind.resource, a.uids), float64(1)
	meta["creationTimestamp"] = time.Now().UTC().Format(time.RFC3339)
	object["apiVersion"], object["kind"] = kind.apiVersion, kind.kind
	stored := a.putLocked(kind.resource, name, object)
	if kind.resource == "sandboxes" {
		a.newDiskLocked(name)
		a.created = append(a.created, name)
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
	if _, ok := a.objects[kind.resource][name]; !ok {
		a.mu.Unlock()
		kubeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound)
		return
	}
	meta, _ := object["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{"name": name}
		object["metadata"] = meta
	}
	object["apiVersion"], object["kind"] = kind.apiVersion, kind.kind
	stored := a.putLocked(kind.resource, name, object)
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(stored)
}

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
			case op.Op == "test" && strings.HasPrefix(op.Path, podTemplateMetadataPath):
				held, key, found := podTemplateMetadataAt(spec, op.Path)
				if value, ok := held[key]; !found || !ok || value != op.Value {
					http.Error(w, "stale patch: "+op.Path, http.StatusConflict)
					return
				}
			case op.Op == "test":
				http.Error(w, "stale patch: "+op.Path, http.StatusConflict)
				return
			case op.Op == "add" && strings.HasPrefix(op.Path, podTemplateMetadataPath):
				field, token, keyed := strings.Cut(strings.TrimPrefix(op.Path, podTemplateMetadataPath), "/")
				metadata := podTemplateMetadata(spec)
				held, _ := metadata[field].(map[string]any)
				switch {
				case !keyed:
					metadata[field] = op.Value
				case held == nil:
					metadata[field] = map[string]any{kubePointer(token): op.Value}
				default:
					held[kubePointer(token)] = op.Value
				}
				specPatched = true
			case op.Op == "remove" && strings.HasPrefix(op.Path, podTemplateMetadataPath):
				held, key, found := podTemplateMetadataAt(spec, op.Path)
				if _, ok := held[key]; !found || !ok {
					http.Error(w, "unexpected patch: a remove of "+op.Path+", which the template does not hold", http.StatusConflict)
					return
				}
				delete(held, key)
				specPatched = true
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

func kubePointer(token string) string {
	return strings.NewReplacer("~1", "/", "~0", "~").Replace(token)
}

const podTemplateMetadataPath = "/spec/podTemplate/metadata/"

func podTemplateMetadata(spec map[string]any) map[string]any {
	template, _ := spec["podTemplate"].(map[string]any)
	if template == nil {
		template = map[string]any{}
		spec["podTemplate"] = template
	}
	metadata, _ := template["metadata"].(map[string]any)
	if metadata == nil {
		metadata = map[string]any{}
		template["metadata"] = metadata
	}
	return metadata
}

func podTemplateMetadataAt(spec map[string]any, path string) (held map[string]any, key string, found bool) {
	field, token, keyed := strings.Cut(strings.TrimPrefix(path, podTemplateMetadataPath), "/")
	held, _ = podTemplateMetadata(spec)[field].(map[string]any)
	return held, kubePointer(token), keyed && held != nil
}

func kubeGeneration(meta map[string]any) float64 {
	generation, _ := meta["generation"].(float64)
	return generation
}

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
			delete(a.diskIDs, name)
		}
	}
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: "Success"})
}

func (a *issueSandboxAPI) watch(w http.ResponseWriter, r *http.Request, kind kubeResource) {
	selector := r.URL.Query().Get("labelSelector")
	events := make(chan kubeEvent, 256)
	a.mu.Lock()
	var initial []map[string]any
	if r.URL.Query().Get("sendInitialEvents") == "true" {
		for _, object := range a.objects[kind.resource] {
			if kubeSelected(object, selector) {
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
			if !kubeSelected(event.Object, selector) {
				continue
			}
			if !write(event) {
				return
			}
		}
	}
}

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

// The stand-in's eviction is a control of its own: an eviction whose UID precondition names a pod
// the stand-in no longer holds is refused and stops nothing, and only the eviction of the pod it
// holds stops that pod's containers and deletes it.
func TestTheSandboxAPIStandInRefusesTheEvictionOfAStalePod(t *testing.T) {
	t.Parallel()
	const pod = "legion-evicted"
	a := newIssueSandboxAPI()
	url := a.serve(t)
	var mu sync.Mutex
	var stopped []string
	a.mu.Lock()
	a.onPodGone = func(name string) {
		mu.Lock()
		defer mu.Unlock()
		stopped = append(stopped, name)
	}
	a.mu.Unlock()
	stops := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(stopped)
	}
	a.mu.Lock()
	a.putLocked("pods", pod, map[string]any{"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": pod, "namespace": sandboxNamespace, "uid": "uid-current"}})
	a.mu.Unlock()
	evict := func(uid string) int {
		t.Helper()
		code, err := postEviction(url, pod, uid)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	if code := evict("uid-stale"); code != http.StatusConflict || !a.pod(pod) || len(stops()) != 0 {
		t.Fatalf("an eviction naming the stale UID answered %d, pod kept %t, pods stopped %v; want 409, the pod kept and nothing stopped", code, a.pod(pod), stops())
	}
	if code := evict("uid-current"); code != http.StatusCreated || a.pod(pod) || !slices.Equal(stops(), []string{pod}) {
		t.Fatalf("an eviction naming the pod's UID answered %d, pod kept %t, pods stopped %v; want 201, the pod deleted and its containers stopped once", code, a.pod(pod), stops())
	}
	if code := evict("uid-current"); code != http.StatusNotFound || len(stops()) != 1 {
		t.Fatalf("an eviction of a pod already gone answered %d, pods stopped %v; want 404 and nothing stopped again", code, stops())
	}
	a.mu.Lock()
	unexpected := slices.Clone(a.unexpected)
	a.mu.Unlock()
	if len(unexpected) != 0 {
		t.Fatalf("the stand-in served %v as unexpected requests, want every eviction served", unexpected)
	}
}

func postEviction(url, pod, uid string) (int, error) {
	body := fmt.Sprintf(`{"apiVersion":"policy/v1","kind":"Eviction","metadata":{"name":%q,"namespace":%q},"deleteOptions":{"preconditions":{"uid":%q}}}`,
		pod, sandboxNamespace, uid)
	response, err := http.Post(url+"/api/v1/namespaces/"+sandboxNamespace+"/pods/"+pod+"/eviction", "application/json", strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	_ = response.Body.Close()
	return response.StatusCode, nil
}

// Two evictions of one pod that overlap stop it once. The second, which read the same UID, reaches
// the handler while the first stops the pod's containers; it takes no turn until the first ends, then
// finds the pod gone or the controller stand-in's next pod in its place, and stops nothing.
func TestTheSandboxAPIStandInsOverlappingEvictionsStopOnlyThePodTheyRead(t *testing.T) {
	t.Parallel()
	const pod = "legion-evicted"
	a := newIssueSandboxAPI(map[string]any{
		"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
		"metadata": map[string]any{"name": pod, "namespace": sandboxNamespace, "uid": "sandbox-uid"},
		"spec":     map[string]any{"podTemplate": map[string]any{"spec": map[string]any{"containers": []any{}}}},
	})
	url := a.serve(t)
	uidOf := func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		meta, _ := a.objects["pods"][pod]["metadata"].(map[string]any)
		uid, _ := meta["uid"].(string)
		return uid
	}
	var entered, turns atomic.Int32
	secondIn, secondTurn := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	stops := 0
	var first string
	overlapped, crossed := false, false
	second := make(chan int, 1)
	a.mu.Lock()
	a.onEvict = func(string) {
		if entered.Add(1) == 2 {
			close(secondIn)
		}
	}
	a.onEvictTurn = func(string) {
		if turns.Add(1) == 2 {
			close(secondTurn)
		}
	}
	a.onPodGone = func(string) {
		mu.Lock()
		stops++
		again, read := stops == 1, first
		mu.Unlock()
		if !again {
			return
		}
		go func() {
			code, err := postEviction(url, pod, read)
			if err != nil {
				code = -1
			}
			second <- code
		}()
		select {
		case <-secondIn:
		case <-time.After(10 * time.Second):
			return
		}
		took := false
		select {
		case <-secondTurn:
			took = true
		case <-time.After(500 * time.Millisecond):
		}
		mu.Lock()
		overlapped, crossed = true, took
		mu.Unlock()
	}
	a.mu.Unlock()
	a.run(t)
	testwait.Eventually(t, "the controller stand-in's first pod", func() bool { return uidOf() != "" })
	mu.Lock()
	first = uidOf()
	mu.Unlock()
	if code, err := postEviction(url, pod, first); err != nil || code != http.StatusCreated {
		t.Fatalf("the first eviction answered %d (%v), want 201", code, err)
	}
	code := testwait.Receive(t, "the overlapping second eviction", second)
	testwait.Eventually(t, "the controller stand-in's next pod", func() bool { return uidOf() != "" && uidOf() != first })
	mu.Lock()
	stopped, overlap, cross := stops, overlapped, crossed
	mu.Unlock()
	if !overlap {
		t.Fatalf("the second eviction of pod %s never reached the handler while the first stopped the pod, want the two to overlap", first)
	}
	if cross || (code != http.StatusNotFound && code != http.StatusConflict) || stopped != 1 {
		t.Fatalf("the second eviction of pod %s took its turn while the first stopped the pod: %t; it answered %d and the pod was stopped %d times, want no turn, 404 or 409 and one stop, so the next pod %s runs",
			first, cross, code, stopped, uidOf())
	}
}
