package holdtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// The minter auditor as the deployment's cluster-grants/ declares it, and writerhold's preflight
// reads it (restated because this package imports nothing of writerhold): the suspended CronJob
// minters-auditor in namespace envoy-minters-audit, whose pod runs as the ServiceAccount
// minters-auditor, and the writer hold's identity there, the ServiceAccount
// envoy-operator/envoy-operator, as the API server names its user.
const (
	MintersAuditorNamespace = "envoy-minters-audit"
	MintersAuditorCronJob   = "minters-auditor"
	MintersAuditorAccount   = "minters-auditor"
	MintersAuditorHoldUser  = "system:serviceaccount:envoy-operator:envoy-operator"
	// MintersAuditorImage is the CronJob's image, pinned by digest.
	MintersAuditorImage = "registry.example/minters-auditor@sha256:0b5e2f7a9c1d3e4f6a8b0c2d4e6f8a0b1c3d5e7f9a1b3c5d7e9f0a2b4c6d8e0f"
	// MintersAuditorNode is the node the scheduler binds the run pod to.
	MintersAuditorNode = "gk3-example-pool-1-0a1b2c3d-x7k2"
	// jobNameLabel is the label the Job controller sets on a Job's pods.
	jobNameLabel = "batch.kubernetes.io/job-name"
)

// MintersAuditorEnv is the CronJob's container environment, in its order: names of the auditor's
// entrypoint interface, with placeholder values.
var MintersAuditorEnv = []corev1.EnvVar{
	{Name: "MINTERS_AUDITOR_PROJECT", Value: "acme-example"},
	{Name: "MINTERS_AUDITOR_NAMESPACE", Value: "envoy-operator"},
	{Name: "MINTERS_AUDITOR_SERVICE_ACCOUNT", Value: "envoy-operator"},
	{Name: "MINTERS_AUDITOR_FLEET", Value: "none"},
	{Name: "MINTERS_AUDITOR_REPORT", Value: "/tmp/minters-auditor-report.json"},
	{Name: "MINTERS_AUDITOR_RBAC_ONLY_MEMBERS", Value: "[]"},
}

// The exits SetRun takes beside a code of the check's own.
const (
	// AsTheScript exits as operator-token-minters.sh does for the run's report: 1 with a finding,
	// else 2 with an unknown step, else 0.
	AsTheScript = -1
	// NeverExits is a run whose Job never finishes.
	NeverExits = -2
)

// MintersAuditorCall is one request the fake API server answered: the user it was made as, its
// verb, its resource by API group, resource and subresource, and the object's name; Refused is set
// when the Role minters-auditor-job-read does not grant it, and the fake answered 403.
type MintersAuditorCall struct {
	User, Verb, Group, Resource, Subresource, Name string
	Refused                                        bool
}

// String is the call as an RBAC rule reads it: "<verb> <group>/<resource>[/<subresource>]".
func (c MintersAuditorCall) String() string {
	resource := c.Group + "/" + c.Resource
	if c.Subresource != "" {
		resource += "/" + c.Subresource
	}
	return c.Verb + " " + resource
}

// MintersAuditorGranted are the calls the deployment's Role minters-auditor-job-read grants the
// writer hold in the namespace (its cluster-grants/mintersauditor.go, mintersAuditorJobReadRules,
// pull request #7449): list on pods, get on pods/log, get on cronjobs, create and get on jobs.
var MintersAuditorGranted = []string{"list /pods", "get /pods/log", "get batch/cronjobs", "create batch/jobs", "get batch/jobs"}

// MintersAuditor is a fake API server of the minter auditor's namespace: it holds the CronJob
// minters-auditor, in the declared form with the API server's defaults; creates each Job a client
// posts, and at once, as the Job controller does, its one pod, from the Job's template as the API
// server's defaults and Autopilot's mutation leave it and bound to a node (the deployment's
// TestMinterAuditorPinnedFormFence's admitted controls), with the Job's label and a controller
// ownerReference to the Job's UID; answers each Job's state; lists the pods by a label selector,
// raw; and answers each pod's log with Report's bytes. It answers only the calls
// MintersAuditorGranted names, as MintersAuditorHoldUser, and refuses every other with 403 as RBAC
// does, and it records every call.
type MintersAuditor struct {
	server *httptest.Server
	report func() ([]byte, error)

	mu    sync.Mutex
	cron  batchv1.CronJob
	jobs  map[string]*fakeJob
	pods  []map[string]any
	calls []MintersAuditorCall
	// pods' and Jobs' uids count from one.
	serial int
	// change, log, exit and polls: SetPods, SetLog and SetRun.
	change func(run map[string]any) []map[string]any
	log    func(log []byte) []byte
	exit   int
	polls  int
}

type fakeJob struct {
	object map[string]any
	uid    string
	gets   int
	// exit is the run's container's exit code, or NeverExits.
	exit int
}

// NewMintersAuditor starts the fake, whose run pods' logs end with report's bytes, read at each
// get of a log (an error there answers 500), in the auditor's entrypoint's form (EntrypointLog).
// Close stops it.
func NewMintersAuditor(report func() ([]byte, error)) *MintersAuditor {
	a := &MintersAuditor{report: report, jobs: map[string]*fakeJob{}, exit: AsTheScript}
	backoff := int32(0)
	suspend := true
	timeZone := "Etc/UTC"
	automount, links := false, false
	grace := int64(30)
	a.cron = batchv1.CronJob{
		TypeMeta:   metav1.TypeMeta{APIVersion: "batch/v1", Kind: "CronJob"},
		ObjectMeta: metav1.ObjectMeta{Name: MintersAuditorCronJob, Namespace: MintersAuditorNamespace, UID: "cronjob-minters-auditor-uid"},
		Spec: batchv1.CronJobSpec{
			Suspend: &suspend, Schedule: "0 0 1 1 *", TimeZone: &timeZone, ConcurrencyPolicy: batchv1.ForbidConcurrent,
			JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{
				BackoffLimit: &backoff,
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
					ServiceAccountName:           MintersAuditorAccount,
					AutomountServiceAccountToken: &automount,
					EnableServiceLinks:           &links,
					RestartPolicy:                corev1.RestartPolicyNever,
					Containers: []corev1.Container{{
						Name: MintersAuditorAccount, Image: MintersAuditorImage, Env: slices.Clone(MintersAuditorEnv),
						// The API server's defaults of a container.
						TerminationMessagePath: "/dev/termination-log", TerminationMessagePolicy: corev1.TerminationMessageReadFile,
						ImagePullPolicy: corev1.PullIfNotPresent,
					}},
					// The API server's defaults of a pod template.
					DNSPolicy: corev1.DNSClusterFirst, SchedulerName: "default-scheduler",
					TerminationGracePeriodSeconds: &grace, SecurityContext: &corev1.PodSecurityContext{},
				}},
			}},
		},
	}
	a.server = httptest.NewServer(http.HandlerFunc(a.serve))
	return a
}

// Close stops the fake.
func (a *MintersAuditor) Close() { a.server.Close() }

// Client is a client of the fake as MintersAuditorHoldUser, by its bearer token.
func (a *MintersAuditor) Client() kubernetes.Interface {
	return a.ClientAs(MintersAuditorHoldUser)
}

// ClientAs is a client of the fake as user, in JSON, the one form the fake reads and writes (the
// generated clients prefer protobuf for built-in kinds only when the content type is left unset),
// with no client-side rate limit, so a row that reads a Job until its bound is not paced.
func (a *MintersAuditor) ClientAs(user string) kubernetes.Interface {
	client, err := kubernetes.NewForConfig(&rest.Config{Host: a.server.URL, BearerToken: user, ContentType: "application/json", QPS: 1e6, Burst: 1e6})
	if err != nil {
		panic(fmt.Sprintf("holdtest: a client of the minter auditor's fake: %v", err))
	}
	return client
}

// SetPods sets what the namespace holds for each Job created from now on: change is given the run's
// one pod, as the Job controller, the API server's defaults, Autopilot's mutation and the scheduler
// leave it, and returns the pods listed under the Job's label, the run's changed or not, and others
// beside it. Nil keeps the run's pod alone.
func (a *MintersAuditor) SetPods(change func(run map[string]any) []map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.change = change
}

// SetRun sets how each Job created from now on runs: after polls gets that answer it active, its
// pod's container terminates with exit (AsTheScript, the default, as the check would for the
// report) and the Job is Complete on 0 and Failed, as the CronJob's backoffLimit of 0 leaves it, on
// any other code; with NeverExits the container runs and the Job never finishes.
func (a *MintersAuditor) SetRun(exit, polls int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.exit, a.polls = exit, polls
}

// SetLog sets a change of each run pod's log, given the log as the entrypoint writes it; nil keeps
// it.
func (a *MintersAuditor) SetLog(change func(log []byte) []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log = change
}

// scriptExit is the exit operator-token-minters.sh ends with for report: 1 with a finding, else 2
// with an unknown step, else 0, and 0 for a report that does not decode.
func scriptExit(report []byte) int {
	var r struct {
		Findings []any `json:"findings"`
		Unknown  []any `json:"unknown"`
	}
	switch {
	case json.Unmarshal(report, &r) != nil:
		return 0
	case len(r.Findings) > 0:
		return 1
	case len(r.Unknown) > 0:
		return 2
	}
	return 0
}

// EntrypointLog is the run pod's log as the auditor's entrypoint writes it for report
// (cybermonklabs/legion#5667, operator-token-minters/entrypoint.sh): the check's own lines, a PASS,
// a FINDING for each finding and an UNKNOWN for each unknown step, then the report as jq prints it,
// indented by two spaces; a report that is no JSON follows the lines as it is.
func EntrypointLog(report []byte) []byte {
	var r struct {
		Findings []struct{ Principal, Right string }
		Unknown  []struct{ Step, Reason string }
	}
	_ = json.Unmarshal(report, &r)
	var log bytes.Buffer
	log.WriteString("PASS permission names: every permission name asked is in the role that grants it\n")
	for _, f := range r.Findings {
		fmt.Fprintf(&log, "FINDING %s: %s\n", f.Principal, f.Right)
	}
	for _, u := range r.Unknown {
		fmt.Fprintf(&log, "UNKNOWN %s: %s\n", u.Step, u.Reason)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, report, "", "  "); err != nil {
		log.Write(report)
		return log.Bytes()
	}
	log.Write(pretty.Bytes())
	log.WriteString("\n")
	return log.Bytes()
}

// CronJob is the CronJob the fake holds.
func (a *MintersAuditor) CronJob() batchv1.CronJob {
	a.mu.Lock()
	defer a.mu.Unlock()
	return *a.cron.DeepCopy()
}

// Job is the Job name as its client posted it, with the uid the fake gave it, and whether there is
// one.
func (a *MintersAuditor) Job(name string) (map[string]any, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	j, ok := a.jobs[name]
	if !ok {
		return nil, false
	}
	return deepCopy(j.object), true
}

// Calls are the calls the fake answered, in order.
func (a *MintersAuditor) Calls() []MintersAuditorCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

func (a *MintersAuditor) serve(w http.ResponseWriter, r *http.Request) {
	call, namespace, ok := parseCall(r)
	call.User = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	call.Refused = !ok || namespace != MintersAuditorNamespace || call.User != MintersAuditorHoldUser || !slices.Contains(MintersAuditorGranted, call.String())
	a.mu.Lock()
	a.calls = append(a.calls, call)
	a.mu.Unlock()
	if call.Refused {
		status(w, http.StatusForbidden, "Forbidden", fmt.Sprintf("%s cannot %s in the namespace %s", call.User, call, namespace))
		return
	}
	switch call.String() {
	case "get batch/cronjobs":
		a.getCronJob(w, call.Name)
	case "create batch/jobs":
		a.createJob(w, r)
	case "get batch/jobs":
		a.getJob(w, call.Name)
	case "list /pods":
		a.listPods(w, r.URL.Query().Get("labelSelector"))
	case "get /pods/log":
		a.podLog(w, call.Name)
	}
}

// parseCall reads r as the API server does: /api/v1/namespaces/<ns>/<resource>[/<name>[/<sub>]]
// or /apis/<group>/<version>/namespaces/<ns>/<resource>[/<name>[/<sub>]], its verb by its method
// and whether it names an object. A path of no namespaced resource is not ok.
func parseCall(r *http.Request) (MintersAuditorCall, string, bool) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	var call MintersAuditorCall
	switch {
	case len(parts) >= 2 && parts[0] == "api":
		parts = parts[2:]
	case len(parts) >= 3 && parts[0] == "apis":
		call.Group, parts = parts[1], parts[3:]
	default:
		return call, "", false
	}
	if len(parts) < 3 || parts[0] != "namespaces" {
		return call, "", false
	}
	namespace := parts[1]
	call.Resource = parts[2]
	if len(parts) > 3 {
		call.Name = parts[3]
	}
	if len(parts) > 4 {
		call.Subresource = parts[4]
	}
	switch r.Method {
	case http.MethodGet:
		call.Verb = "get"
		if call.Name == "" {
			call.Verb = "list"
			if r.URL.Query().Get("watch") == "true" {
				call.Verb = "watch"
			}
		}
	case http.MethodPost:
		call.Verb = "create"
	case http.MethodPut:
		call.Verb = "update"
	case http.MethodPatch:
		call.Verb = "patch"
	case http.MethodDelete:
		call.Verb = "delete"
	default:
		return call, namespace, false
	}
	return call, namespace, true
}

func (a *MintersAuditor) getCronJob(w http.ResponseWriter, name string) {
	if name != MintersAuditorCronJob {
		status(w, http.StatusNotFound, "NotFound", fmt.Sprintf("cronjobs.batch %q not found", name))
		return
	}
	reply(w, http.StatusOK, a.CronJob())
}

// createJob creates the posted Job and, as the Job controller does, its one pod.
func (a *MintersAuditor) createJob(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	var job map[string]any
	if err == nil {
		err = json.Unmarshal(body, &job)
	}
	if err != nil {
		status(w, http.StatusBadRequest, "BadRequest", "the Job does not decode: "+err.Error())
		return
	}
	meta, _ := job["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	a.mu.Lock()
	defer a.mu.Unlock()
	if name == "" {
		status(w, http.StatusUnprocessableEntity, "Invalid", "the Job names no name")
		return
	}
	if _, exists := a.jobs[name]; exists {
		status(w, http.StatusConflict, "AlreadyExists", fmt.Sprintf("jobs.batch %q already exists", name))
		return
	}
	a.serial++
	uid := fmt.Sprintf("job-%s-uid-%d", name, a.serial)
	meta["uid"] = uid
	meta["namespace"] = MintersAuditorNamespace
	meta["creationTimestamp"] = time.Now().UTC().Format(time.RFC3339)
	exit := a.exit
	if exit == AsTheScript {
		exit = 0
		if report, err := a.report(); err == nil {
			exit = scriptExit(report)
		}
	}
	a.jobs[name] = &fakeJob{object: job, uid: uid, exit: exit}
	run := a.runPod(job, name, uid, exit)
	pods := []map[string]any{run}
	if a.change != nil {
		pods = a.change(run)
	}
	a.pods = append(a.pods, pods...)
	reply(w, http.StatusCreated, a.jobWithStatus(a.jobs[name], false))
}

// runPod is the Job's one pod as the Job controller makes it from the Job's template, then as the
// API server's defaults and Autopilot's mutation leave it, then bound to MintersAuditorNode.
func (a *MintersAuditor) runPod(job map[string]any, name, uid string, exit int) map[string]any {
	spec, _ := deepCopy(job)["spec"].(map[string]any)
	template, _ := spec["template"].(map[string]any)
	podSpec, _ := template["spec"].(map[string]any)
	if podSpec == nil {
		podSpec = map[string]any{}
	}
	setDefault := func(obj map[string]any, key string, value any) {
		if _, ok := obj[key]; !ok {
			obj[key] = value
		}
	}
	// The API server's defaults and admissions.
	setDefault(podSpec, "dnsPolicy", "ClusterFirst")
	setDefault(podSpec, "schedulerName", "default-scheduler")
	setDefault(podSpec, "terminationGracePeriodSeconds", 30.0)
	podSpec["priority"] = 0.0
	podSpec["preemptionPolicy"] = "PreemptLowerPriority"
	if account, ok := podSpec["serviceAccountName"]; ok {
		podSpec["serviceAccount"] = account
	}
	podSpec["tolerations"] = []any{
		map[string]any{"key": "node.kubernetes.io/not-ready", "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": 300.0},
		map[string]any{"key": "node.kubernetes.io/unreachable", "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": 300.0},
	}
	// Autopilot's mutation.
	podSpec["securityContext"] = map[string]any{"seccompProfile": map[string]any{"type": "RuntimeDefault"}}
	podSpec["tolerations"] = append(podSpec["tolerations"].([]any),
		map[string]any{"key": "kubernetes.io/arch", "operator": "Equal", "value": "amd64", "effect": "NoSchedule"})
	podSpec["nodeSelector"] = map[string]any{"cloud.google.com/compute-class": "Balanced"}
	podSpec["affinity"] = map[string]any{"nodeAffinity": map[string]any{}}
	containers, _ := podSpec["containers"].([]any)
	for _, c := range containers {
		container, ok := c.(map[string]any)
		if !ok {
			continue
		}
		setDefault(container, "terminationMessagePath", "/dev/termination-log")
		setDefault(container, "terminationMessagePolicy", "File")
		setDefault(container, "imagePullPolicy", "IfNotPresent")
		amounts := func() map[string]any {
			return map[string]any{"cpu": "500m", "memory": "2Gi", "ephemeral-storage": "1Gi"}
		}
		container["resources"] = map[string]any{"requests": amounts(), "limits": amounts()}
		container["securityContext"] = map[string]any{"capabilities": map[string]any{"drop": []any{"NET_RAW"}}, "allowPrivilegeEscalation": false}
		container["stdin"] = false
		container["tty"] = false
	}
	// The scheduler's binding.
	podSpec["nodeName"] = MintersAuditorNode
	a.serial++
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": map[string]any{
			"name":      fmt.Sprintf("%s-%05d", name, a.serial),
			"namespace": MintersAuditorNamespace,
			"uid":       fmt.Sprintf("pod-%s-uid-%d", name, a.serial),
			"labels": map[string]any{
				jobNameLabel: name, "job-name": name,
				"batch.kubernetes.io/controller-uid": uid, "controller-uid": uid,
			},
			"ownerReferences": []any{map[string]any{
				"apiVersion": "batch/v1", "kind": "Job", "name": name, "uid": uid,
				"controller": true, "blockOwnerDeletion": true,
			}},
		},
		"spec":   podSpec,
		"status": podStatus(podSpec, exit),
	}
}

// podStatus is the status of a run pod of spec whose container exits with exit, or still runs with
// NeverExits.
func podStatus(spec map[string]any, exit int) map[string]any {
	containers, _ := spec["containers"].([]any)
	container, _ := containers[0].(map[string]any)
	state := map[string]any{"running": map[string]any{"startedAt": "2026-11-21T01:20:00Z"}}
	phase := "Running"
	if exit != NeverExits {
		reason, phase2 := "Completed", "Succeeded"
		if exit != 0 {
			reason, phase2 = "Error", "Failed"
		}
		state = map[string]any{"terminated": map[string]any{"exitCode": float64(exit), "reason": reason,
			"startedAt": "2026-11-21T01:20:00Z", "finishedAt": "2026-11-21T01:25:00Z"}}
		phase = phase2
	}
	return map[string]any{"phase": phase, "containerStatuses": []any{map[string]any{
		"name": container["name"], "image": container["image"], "ready": false, "restartCount": 0.0, "state": state,
	}}}
}

func (a *MintersAuditor) getJob(w http.ResponseWriter, name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	j, ok := a.jobs[name]
	if !ok {
		status(w, http.StatusNotFound, "NotFound", fmt.Sprintf("jobs.batch %q not found", name))
		return
	}
	j.gets++
	reply(w, http.StatusOK, a.jobWithStatus(j, j.gets > a.polls && j.exit != NeverExits))
}

// jobWithStatus is j with its state: active until finished, then Complete after its container's
// exit 0 and Failed after any other.
func (a *MintersAuditor) jobWithStatus(j *fakeJob, finished bool) map[string]any {
	job := deepCopy(j.object)
	state := map[string]any{"active": 1.0}
	switch {
	case finished && j.exit == 0:
		state = map[string]any{"succeeded": 1.0, "conditions": []any{
			map[string]any{"type": "SuccessCriteriaMet", "status": "True"},
			map[string]any{"type": "Complete", "status": "True"},
		}}
	case finished:
		state = map[string]any{"failed": 1.0, "conditions": []any{
			map[string]any{"type": "FailureTarget", "status": "True", "reason": "BackoffLimitExceeded", "message": "Job has reached the specified backoff limit"},
			map[string]any{"type": "Failed", "status": "True", "reason": "BackoffLimitExceeded", "message": "Job has reached the specified backoff limit"},
		}}
	}
	job["status"] = state
	return job
}

// listPods lists the pods whose labels hold selector's one key=value.
func (a *MintersAuditor) listPods(w http.ResponseWriter, selector string) {
	key, value, ok := strings.Cut(selector, "=")
	if !ok || strings.Contains(selector, ",") {
		status(w, http.StatusBadRequest, "BadRequest", "the fake reads one key=value selector, not "+selector)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	items := []any{}
	for _, pod := range a.pods {
		meta, _ := pod["metadata"].(map[string]any)
		labels, _ := meta["labels"].(map[string]any)
		if labels[key] == value {
			items = append(items, deepCopy(pod))
		}
	}
	reply(w, http.StatusOK, map[string]any{"apiVersion": "v1", "kind": "PodList", "metadata": map[string]any{"resourceVersion": "1"}, "items": items})
}

func (a *MintersAuditor) podLog(w http.ResponseWriter, name string) {
	a.mu.Lock()
	found := slices.ContainsFunc(a.pods, func(pod map[string]any) bool {
		meta, _ := pod["metadata"].(map[string]any)
		return meta["name"] == name
	})
	a.mu.Unlock()
	if !found {
		status(w, http.StatusNotFound, "NotFound", fmt.Sprintf("pods %q not found", name))
		return
	}
	report, err := a.report()
	if err != nil {
		status(w, http.StatusInternalServerError, "InternalError", "the log cannot be read: "+err.Error())
		return
	}
	log := EntrypointLog(report)
	a.mu.Lock()
	change := a.log
	a.mu.Unlock()
	if change != nil {
		log = change(log)
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write(log)
}

// reply writes v as the JSON body of a response of code.
func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// status writes a metav1.Status failure, as the API server answers one.
func status(w http.ResponseWriter, code int, reason, message string) {
	reply(w, code, metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure, Reason: metav1.StatusReason(reason), Message: message, Code: int32(code),
	})
}

// deepCopy is v copied through JSON.
func deepCopy(v map[string]any) map[string]any {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("holdtest: copy a JSON object: %v", err))
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		panic(fmt.Sprintf("holdtest: copy a JSON object: %v", err))
	}
	return out
}
