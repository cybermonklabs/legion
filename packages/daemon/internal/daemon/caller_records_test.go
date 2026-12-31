package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/callerrecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// callerIssuer is a synthetic token issuer: no cluster's.
	callerIssuer = "https://issuer.example/clusters/test"
	// callersNamespace is the records' fixed namespace, as the contract names it.
	callersNamespace = "model-gateway-callers"
)

// callerRecord is one record as the caller-record contract (version 1) defines it, written out here
// apart from the writer's code: the test computes its name and lists its labels and data itself.
type callerRecord struct {
	project, uid, class, issue string
}

// name is the contract's name of the record: the project, a dash, and the first 32 hex characters
// of the sha256 of the issuer, a newline and the UID.
func (c callerRecord) name() string {
	sum := sha256.Sum256([]byte(callerIssuer + "\n" + c.uid))
	return c.project + "-" + hex.EncodeToString(sum[:])[:32]
}

func (c callerRecord) configMap() *corev1.ConfigMap {
	data := map[string]string{"issuer": callerIssuer, "uid": c.uid, "class": c.class}
	if c.issue != "" {
		data["issue"] = c.issue
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: c.name(), Namespace: callersNamespace,
			Labels: map[string]string{"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": c.project}},
		Data: data,
	}
}

// recordProblems is every way the held ConfigMaps differ from want, in every namespace: a record
// missing, one not wanted, two that name one caller, or one whose namespace, labels or data differ
// from the contract's or that carries annotations, binary data, finalizers or owners. It is empty
// exactly when held is want.
func recordProblems(held []corev1.ConfigMap, want []callerRecord) []string {
	var problems []string
	expected := map[string]*corev1.ConfigMap{}
	for _, rec := range want {
		cm := rec.configMap()
		expected[cm.Namespace+"/"+cm.Name] = cm
	}
	seen := map[string]bool{}
	callers := map[string]int{}
	for i := range held {
		cm := &held[i]
		key := cm.Namespace + "/" + cm.Name
		seen[key] = true
		callers[cm.Data["issuer"]+"\n"+cm.Data["uid"]]++
		wanted, ok := expected[key]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("the record %s (labels %v, data %v) is not wanted", key, cm.Labels, cm.Data))
			continue
		case !maps.Equal(cm.Labels, wanted.Labels):
			problems = append(problems, fmt.Sprintf("the record %s carries the labels %v, want %v", key, cm.Labels, wanted.Labels))
		case !maps.Equal(cm.Data, wanted.Data):
			problems = append(problems, fmt.Sprintf("the record %s holds %v, want %v", key, cm.Data, wanted.Data))
		}
		if len(cm.Annotations) > 0 || len(cm.BinaryData) > 0 || len(cm.Finalizers) > 0 || len(cm.OwnerReferences) > 0 {
			problems = append(problems, fmt.Sprintf("the record %s carries more than its labels and data: annotations %v, binary data %v, finalizers %v, owners %v",
				key, cm.Annotations, cm.BinaryData, cm.Finalizers, cm.OwnerReferences))
		}
	}
	for key := range expected {
		if !seen[key] {
			problems = append(problems, "the record "+key+" is missing")
		}
	}
	for caller, n := range callers {
		if n > 1 {
			problems = append(problems, fmt.Sprintf("%d records name the caller %q", n, caller))
		}
	}
	slices.Sort(problems)
	return problems
}

// callerRig is a gateway-class lane with a real store and Sandbox runtime over the fake API, and a
// keeper whose records land in a fake clientset. Its keeper passes over the records at its start
// and then not for an hour, so a record written or deleted after the start came from an event or a
// gateway-class row. The fake API refuses every delete of a Sandbox, so the runtime's warm pool
// keeper, which deletes each warm pod of a repository that has no pool, leaves the test's in place.
type callerRig struct {
	pool *store.Pool
	st   *store.Store
	api  *markAPI
	rt   *sandbox.Runtime
	kube *kubefake.Clientset
	w    *workflowRuntime
	logs *syncBuffer
}

func newCallerRig(t *testing.T, held []*corev1.ConfigMap, sandboxes ...map[string]any) *callerRig {
	t.Helper()
	rows := newGatewayRowRig(t)
	log := rows.logger()
	api := &markAPI{issueSandboxAPI: newIssueSandboxAPI(sandboxes...)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if resource, _, _ := kubePath(req.URL.Path); req.Method == http.MethodDelete && resource == "sandboxes" {
			kubeStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden)
			return
		}
		api.serve(w, req)
	}))
	t.Cleanup(server.Close)
	api.url, api.issueSandboxAPI.url = server.URL, server.URL
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	opts := issueSandboxOptions(t, rows.st, log)
	opts.CallerIssuer = callerIssuer
	rt, err := sandbox.New(ctx, sandboxRESTConfig(api.url), opts)
	if err != nil {
		t.Fatal(err)
	}
	kube := kubefake.NewSimpleClientset()
	for _, cm := range held {
		if err := kube.Tracker().Add(cm); err != nil {
			t.Fatal(err)
		}
	}
	w := &workflowRuntime{pool: rows.pool, dispatchProject: "LEGION", projectID: "legion", log: log, bootRecord: 41, outboxSweep: time.Hour}
	w.records = projectRecords{Store: record.NewStore(), project: "LEGION", wake: w.wakeOutbox, log: log}
	return &callerRig{pool: rows.pool, st: rows.st, api: api, rt: rt, kube: kube, w: w, logs: rows.logs}
}

func (r *callerRig) start(t *testing.T) {
	t.Helper()
	r.startLane(t, r.rt)
}

// startLane runs the gateway-class lane with marks as its mark writer, nil for none, and the keeper.
func (r *callerRig) startLane(t *testing.T, marks runtime.GatewayClassWriter) {
	t.Helper()
	writer, err := callerrecord.NewWriter(r.kube, "legion")
	if err != nil {
		t.Fatal(err)
	}
	keeper, err := callerrecord.New(callerrecord.Options{Writer: writer, Source: r.rt, Classes: r.st, Log: r.w.log, ReconcileEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.w.startGatewayClassLane(t.Context(), marks, keeper); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.w.stopGatewayClassMarks)
	testwait.Eventually(t, "the keeper's first pass over the records", func() bool { return r.lists() >= 1 })
}

func (r *callerRig) lists() int {
	var n int
	for _, action := range r.kube.Actions() {
		if action.GetVerb() == "list" && action.GetResource().Resource == "configmaps" {
			n++
		}
	}
	return n
}

// reads is how many times the keeper read the record of that name, as a settle of the record's
// caller does before it writes.
func (r *callerRig) reads(name string) int {
	var n int
	for _, action := range r.kube.Actions() {
		if get, ok := action.(k8stesting.GetAction); ok && get.GetVerb() == "get" && get.GetResource().Resource == "configmaps" && get.GetName() == name {
			n++
		}
	}
	return n
}

// writes is every ConfigMap the keeper sent in a create or an update, in order.
func (r *callerRig) writes() []*corev1.ConfigMap {
	var written []*corev1.ConfigMap
	for _, action := range r.kube.Actions() {
		if action.GetResource().Resource != "configmaps" || (action.GetVerb() != "create" && action.GetVerb() != "update") {
			continue
		}
		if carried, ok := action.(interface{ GetObject() k8sruntime.Object }); ok {
			if cm, ok := carried.GetObject().(*corev1.ConfigMap); ok {
				written = append(written, cm)
			}
		}
	}
	return written
}

// held is every ConfigMap of the fake, in every namespace. It reads the fake's store, not its API,
// so the test's own reads are no list action that lists() counts as a pass.
func (r *callerRig) held(t *testing.T) []corev1.ConfigMap {
	t.Helper()
	object, err := r.kube.Tracker().List(corev1.SchemeGroupVersion.WithResource("configmaps"),
		corev1.SchemeGroupVersion.WithKind("ConfigMap"), "")
	if err != nil {
		t.Fatal(err)
	}
	return object.(*corev1.ConfigMapList).Items
}

// await waits until the held ConfigMaps are exactly want.
func (r *callerRig) await(t *testing.T, what string, want ...callerRecord) {
	t.Helper()
	var problems []string
	defer func() {
		if t.Failed() {
			t.Logf("the records' differences at the last look: %q", problems)
		}
	}()
	testwait.Eventually(t, what, func() bool {
		problems = recordProblems(r.held(t), want)
		return len(problems) == 0
	})
}

func issuePodSpec(issue string) map[string]any {
	return map[string]any{
		"initContainers": []any{map[string]any{"name": "workspace-init", "image": "ghcr.io/example/worker",
			"command": []any{"legion-workspace-init", "--issue", issue}}},
		"containers": []any{map[string]any{"name": "launcher", "image": "ghcr.io/example/worker"}},
	}
}

// warmPodSpec is a warm pod's spec: its launcher waits in the pool, and no workspace-init names an
// issue.
func warmPodSpec() map[string]any {
	return map[string]any{"containers": []any{map[string]any{"name": "launcher", "image": "ghcr.io/example/worker",
		"command": []any{"legion-launcher", "--pool"}}}}
}

func plainPodSpec() map[string]any {
	return map[string]any{"containers": []any{map[string]any{"name": "launcher", "image": "ghcr.io/example/worker"}}}
}

// putPod puts the pod of a Sandbox in the fake API, as Agent Sandbox does when it starts the pod.
func (r *callerRig) putPod(name, uid, sandboxUID, phase string, spec map[string]any) {
	r.api.issueSandboxAPI.mu.Lock()
	defer r.api.issueSandboxAPI.mu.Unlock()
	r.api.putLocked("pods", name, map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{
			"name": name, "namespace": sandboxNamespace, "uid": uid,
			"labels": map[string]any{"legion.dev/project": "legion", "legion.dev/sandbox": name},
			"ownerReferences": []any{map[string]any{
				"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": name, "uid": sandboxUID, "controller": true,
			}},
		},
		"spec":   spec,
		"status": map[string]any{"phase": phase},
	})
}

func (r *callerRig) deletePod(name string) {
	r.api.issueSandboxAPI.mu.Lock()
	defer r.api.issueSandboxAPI.mu.Unlock()
	r.api.deleteLocked("pods", name)
}

// setLabel writes a label of the named object, as an adoption or a relabel does.
func (r *callerRig) setLabel(resource, name, key, value string) {
	r.api.issueSandboxAPI.mu.Lock()
	defer r.api.issueSandboxAPI.mu.Unlock()
	object := kubeClone(r.api.objects[resource][name])
	object["metadata"].(map[string]any)["labels"].(map[string]any)[key] = value
	r.api.putLocked(resource, name, object)
}

// standAt writes issue through the daemon's records, as an admission or a Dispatch change does: a
// change of the issue's class queues its gateway-class row and wakes the lane.
func (r *callerRig) standAt(t *testing.T, issue record.Issue) {
	t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.w.records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase})
	}); err != nil {
		t.Fatal(err)
	}
}

func issueSandboxNamed(t *testing.T, key string) string {
	t.Helper()
	return sandbox.SandboxName(mustClaimToken(t, key, claim.RoleImplementer))
}

func controllerSandboxNamed() string {
	return sandbox.SandboxName(claim.ControllerToken("legion"))
}

// warmSandbox is a warm pod's Sandbox that no issue adopted: the pool's label and no issue.
func warmSandbox(name, uid string) map[string]any {
	return map[string]any{
		"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
		"metadata": map[string]any{"name": name, "namespace": sandboxNamespace, "uid": uid, "resourceVersion": "1", "generation": float64(1),
			"labels":      map[string]any{"legion.dev/project": "legion", "legion.dev/pool": "guest"},
			"annotations": map[string]any{"legion.dev/pool-repository": "acme/widgets"}},
		"spec": map[string]any{"operatingMode": "Running"},
	}
}

// labelledSandbox is an issue's Sandbox with one label more.
func labelledSandbox(name, uid, issue, key, value string) map[string]any {
	object := issueSandbox(name, uid, issue, issue)
	object["metadata"].(map[string]any)["labels"].(map[string]any)[key] = value
	return object
}

func TestTheRecordAssertionFailsOnADuplicateAndOnAWrongProjectLabel(t *testing.T) {
	t.Parallel()
	want := []callerRecord{{project: "legion", uid: "uid-pod-1", class: "high", issue: "LEGION-208"}}
	// The test's name rule against a vector computed apart from Go:
	// printf 'https://issuer.example/clusters/test\nuid-pod-1' | sha256sum
	if got := want[0].name(); got != "legion-ec38d8c73c876be9659690f139548be2" {
		t.Fatalf("the test's record name is %s, want legion-ec38d8c73c876be9659690f139548be2", got)
	}
	exact := []corev1.ConfigMap{*want[0].configMap()}
	if problems := recordProblems(exact, want); len(problems) != 0 {
		t.Fatalf("the exact record set gives %q, want no difference", problems)
	}

	duplicate := *want[0].configMap()
	duplicate.Name = "legion-" + strings.Repeat("0", 32)
	wrongProject := *want[0].configMap()
	wrongProject.Labels = map[string]string{"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": "other"}
	wrongClass := *want[0].configMap()
	wrongClass.Data = map[string]string{"issuer": callerIssuer, "uid": "uid-pod-1", "class": "normal", "issue": "LEGION-208"}
	annotated := *want[0].configMap()
	annotated.Annotations = map[string]string{"example": "yes"}
	elsewhere := *want[0].configMap()
	elsewhere.Namespace = "default"
	for name, held := range map[string][]corev1.ConfigMap{
		"a duplicate of the record under another name": {exact[0], duplicate},
		"a record of the wrong project label":          {wrongProject},
		"no record":                                    nil,
		"a record of the wrong class":                  {wrongClass},
		"a record with an annotation":                  {annotated},
		"the record in another namespace":              {elsewhere},
	} {
		if problems := recordProblems(held, want); len(problems) == 0 {
			t.Errorf("%s gives no difference, want the assertion to fail", name)
		}
	}
}

func TestEachStartedPodGetsACallerRecordOfItsIssuesClassAndTheControllerAHighOneWithNoIssue(t *testing.T) {
	t.Parallel()
	p0, p2, child := p0Record("LEGION-208", record.P0), p0Record("LEGION-209", record.P2), p0Record("LEGION-210", record.P2)
	child.Resolved = record.Resolved{Priority: record.P0, From: "LEGION-208", Known: true}
	names := map[string]string{}
	var sandboxes []map[string]any
	for _, issue := range []record.Issue{p0, p2, child} {
		names[issue.Key] = issueSandboxNamed(t, issue.Key)
		sandboxes = append(sandboxes, markedSandbox(names[issue.Key], "uid-sandbox-"+issue.Key, issue.Key, "", ""))
	}
	controller := controllerSandboxNamed()
	sandboxes = append(sandboxes, issueSandbox(controller, "uid-sandbox-controller", "", ""))
	r := newCallerRig(t, nil, sandboxes...)
	for _, issue := range []record.Issue{p0, p2, child} {
		seedMarkRecord(t, r.pool, issue)
	}
	r.start(t)
	r.await(t, "no record with no pod running")
	for _, issue := range []record.Issue{p0, p2, child} {
		r.putPod(names[issue.Key], "uid-pod-"+issue.Key, "uid-sandbox-"+issue.Key, "Running", issuePodSpec(issue.Key))
	}
	r.putPod(controller, "uid-pod-controller", "uid-sandbox-controller", "Running", plainPodSpec())
	r.await(t, "a record for each started pod",
		callerRecord{"legion", "uid-pod-LEGION-208", "high", "LEGION-208"},
		callerRecord{"legion", "uid-pod-LEGION-209", "normal", "LEGION-209"},
		callerRecord{"legion", "uid-pod-LEGION-210", "high", "LEGION-210"},
		callerRecord{"legion", "uid-pod-controller", "high", ""},
	)
}

func TestAPriorityChangeRewritesTheRecordOfTheRunningPodWithNoRestart(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-209", record.P2)
	name := issueSandboxNamed(t, issue.Key)
	r := newCallerRig(t, nil, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.start(t)
	r.await(t, "the first pass to write the P2 pod's normal record", callerRecord{"legion", "uid-pod-1", "normal", issue.Key})

	issue.Priority = record.P0
	r.standAt(t, issue)
	r.await(t, "the move to P0 to make the same pod's record high", callerRecord{"legion", "uid-pod-1", "high", issue.Key})

	issue.Priority = record.P2
	r.standAt(t, issue)
	r.await(t, "the move back to P2 to make the record normal again", callerRecord{"legion", "uid-pod-1", "normal", issue.Key})

	if r.lists() != 1 {
		t.Errorf("the keeper listed the records %d times, want only its first pass: the lane's rows made the changes", r.lists())
	}
}

func TestAReplacedPodsRecordIsDeletedAndThePodOfTheCurrentSandboxGetsItsOwn(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-208", record.P0)
	name := issueSandboxNamed(t, issue.Key)
	r := newCallerRig(t, nil, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.start(t)
	r.await(t, "the first pod's record", callerRecord{"legion", "uid-pod-1", "high", issue.Key})

	// The informer sees the pod of the Sandbox's name come back with another UID: the old pod's
	// record goes, and the new pod's is written.
	r.putPod(name, "uid-pod-2", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.await(t, "the replacing pod's record alone", callerRecord{"legion", "uid-pod-2", "high", issue.Key})

	// A new Sandbox of the same name: the pod that stands is the old Sandbox's, so it is no caller.
	r.api.replace(name, "uid-sandbox-2", markedSandbox(name, "uid-sandbox-2", issue.Key, "", ""))
	r.await(t, "no record while the pod belongs to a replaced Sandbox")

	r.deletePod(name)
	r.putPod(name, "uid-pod-3", "uid-sandbox-2", "Running", issuePodSpec(issue.Key))
	r.await(t, "the new Sandbox's pod's record", callerRecord{"legion", "uid-pod-3", "high", issue.Key})
	if r.lists() != 1 {
		t.Errorf("the keeper listed the records %d times, want only its first pass: the pod events made the changes", r.lists())
	}
}

func TestADeletedOrFinishedPodsRecordIsDeleted(t *testing.T) {
	t.Parallel()
	gone, done := p0Record("LEGION-208", record.P0), p0Record("LEGION-209", record.P2)
	goneName, doneName := issueSandboxNamed(t, gone.Key), issueSandboxNamed(t, done.Key)
	r := newCallerRig(t, nil, markedSandbox(goneName, "uid-sandbox-208", gone.Key, "", ""),
		markedSandbox(doneName, "uid-sandbox-209", done.Key, "", ""))
	seedMarkRecord(t, r.pool, gone)
	seedMarkRecord(t, r.pool, done)
	r.putPod(goneName, "uid-pod-208", "uid-sandbox-208", "Running", issuePodSpec(gone.Key))
	r.putPod(doneName, "uid-pod-209", "uid-sandbox-209", "Running", issuePodSpec(done.Key))
	r.start(t)
	r.await(t, "both pods' records",
		callerRecord{"legion", "uid-pod-208", "high", gone.Key},
		callerRecord{"legion", "uid-pod-209", "normal", done.Key},
	)
	r.deletePod(goneName)
	r.await(t, "the deleted pod's record to go", callerRecord{"legion", "uid-pod-209", "normal", done.Key})
	r.putPod(doneName, "uid-pod-209", "uid-sandbox-209", "Succeeded", issuePodSpec(done.Key))
	r.await(t, "the finished pod's record to go")
}

func TestTheFirstPassDeletesItsProjectsOrphanFixesAWrongRecordAndLeavesAnotherProjects(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-208", record.P0)
	name := issueSandboxNamed(t, issue.Key)
	orphan := callerRecord{"legion", "uid-pod-gone", "high", "LEGION-7"}
	wrong := callerRecord{"legion", "uid-pod-1", "normal", issue.Key}
	theirs := callerRecord{"other", "uid-pod-other", "high", "OTHER-1"}
	r := newCallerRig(t, []*corev1.ConfigMap{orphan.configMap(), wrong.configMap(), theirs.configMap()},
		markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.start(t)
	r.await(t, "the first pass to repair the project's records and leave the other project's as it stood",
		callerRecord{"legion", "uid-pod-1", "high", issue.Key}, theirs)
}

func TestARelabelledSandboxsPodKeepsTheRecordOfItsOwnIssue(t *testing.T) {
	t.Parallel()
	own, other := p0Record("LEGION-209", record.P2), p0Record("LEGION-208", record.P0)
	name := issueSandboxNamed(t, own.Key)
	r := newCallerRig(t, nil, markedSandbox(name, "uid-sandbox-209", own.Key, "", ""))
	seedMarkRecord(t, r.pool, own)
	seedMarkRecord(t, r.pool, other)
	r.putPod(name, "uid-pod-209", "uid-sandbox-209", "Running", issuePodSpec(own.Key))
	r.start(t)
	normal := callerRecord{"legion", "uid-pod-209", "normal", own.Key}
	r.await(t, "the P2 pod's normal record", normal)

	// The Sandbox's label now names the P0 issue, while the pod started for LEGION-209 runs on.
	before := r.reads(normal.name())
	r.setLabel("sandboxes", name, "legion.dev/issue", other.Key)
	testwait.Eventually(t, "the keeper to settle the relabelled Sandbox's caller", func() bool { return r.reads(normal.name()) > before })

	own.Priority = record.P0
	r.standAt(t, own)
	r.await(t, "LEGION-209's move to P0 to make its own pod's record high", callerRecord{"legion", "uid-pod-209", "high", own.Key})
	for _, cm := range r.writes() {
		if cm.Data["issue"] != own.Key {
			t.Errorf("the keeper wrote %s holding %v, want every write to name the pod's own issue %s", cm.Name, cm.Data, own.Key)
		}
	}
}

func TestAnAdoptedWarmPodGetsTheRecordOfItsIssueAndNoProbeCacheOrWaitingWarmPodGetsOne(t *testing.T) {
	t.Parallel()
	adopting, probed, cached := p0Record("LEGION-211", record.P0), p0Record("LEGION-212", record.P0), p0Record("LEGION-213", record.P0)
	const warm, waiting, probe, cache = "pool-legion-acme-widgets-0", "pool-legion-acme-widgets-1", "legion-probe-test", "legion-cache-test"
	r := newCallerRig(t, nil,
		warmSandbox(warm, "uid-sandbox-warm"),
		warmSandbox(waiting, "uid-sandbox-waiting"),
		labelledSandbox(probe, "uid-sandbox-probe", probed.Key, "legion.dev/probe", "true"),
		labelledSandbox(cache, "uid-sandbox-cache", cached.Key, "legion.dev/cache", "true"),
	)
	for _, issue := range []record.Issue{adopting, probed, cached} {
		seedMarkRecord(t, r.pool, issue)
	}
	r.putPod(warm, "uid-pod-warm", "uid-sandbox-warm", "Running", warmPodSpec())
	r.putPod(waiting, "uid-pod-waiting", "uid-sandbox-waiting", "Running", warmPodSpec())
	// The probe's and the cache's pods are shaped as issue pods, so their Sandboxes' labels alone set
	// them apart.
	r.putPod(probe, "uid-pod-probe", "uid-sandbox-probe", "Running", issuePodSpec(probed.Key))
	r.putPod(cache, "uid-pod-cache", "uid-sandbox-cache", "Running", issuePodSpec(cached.Key))
	r.start(t)
	r.await(t, "no record before an adoption")

	// An adoption labels the warm pod's Sandbox with the issue, and then its pod.
	r.setLabel("sandboxes", warm, "legion.dev/issue", adopting.Key)
	r.setLabel("pods", warm, "legion.dev/issue", adopting.Key)
	adopted := callerRecord{"legion", "uid-pod-warm", "high", adopting.Key}
	r.await(t, "the adopted warm pod's record, of the project legion and the pod's UID", adopted)

	// The gateway-class lane finds the adopted issue's caller in the warm pod.
	adopting.Priority = record.P2
	r.standAt(t, adopting)
	r.await(t, "LEGION-211's move to P2 to make the warm pod's record normal", callerRecord{"legion", "uid-pod-warm", "normal", adopting.Key})

	var wrote []string
	for _, cm := range r.writes() {
		wrote = append(wrote, cm.Data["uid"])
	}
	if !slices.Contains(wrote, "uid-pod-warm") {
		t.Fatalf("the writes name %v, want the adopted warm pod's among them", wrote)
	}
	for _, uid := range []string{"uid-pod-waiting", "uid-pod-probe", "uid-pod-cache"} {
		if slices.Contains(wrote, uid) {
			t.Errorf("the keeper wrote a record of %s, want none: it serves no issue", uid)
		}
	}
}

func TestTheBootSweepDeletesTheRecordOfAPodDemotedWhileTheSettingWasRemoved(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-208", record.P0)
	name := issueSandboxNamed(t, issue.Key)
	theirs := callerRecord{"other", "uid-pod-other", "high", "OTHER-1"}
	r := newCallerRig(t, []*corev1.ConfigMap{theirs.configMap()}, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.start(t)
	high := callerRecord{"legion", "uid-pod-1", "high", issue.Key}
	r.await(t, "the P0 pod's high record", high, theirs)

	// The setting is removed: the daemon runs no keeper, and the issue goes P2 while its pod runs on.
	r.w.stopGatewayClassMarks()
	issue.Priority = record.P2
	r.standAt(t, issue)
	if problems := recordProblems(r.held(t), []callerRecord{high, theirs}); len(problems) != 0 {
		t.Fatalf("with no keeper the records changed: %q", problems)
	}

	done := sweepCallerRecordsAtBoot(context.Background(), config.Config{Project: "LEGION"}, r.rt,
		func() (kubernetes.Interface, error) { return r.kube, nil }, r.w.log)
	if done == nil {
		t.Fatal("the boot ran no sweep with caller_records unset")
	}
	testwait.Receive(t, "the boot's sweep", done)
	r.await(t, "the sweep to delete the project's record and leave the other project's", theirs)
	if c, running, err := r.rt.CallerAt(context.Background(), name); err != nil || !running || c.UID != "uid-pod-1" {
		t.Fatalf("the caller at %s is %+v, %v, %v; want the same pod uid-pod-1 still running", name, c, running, err)
	}
	swept := loggedMessages(t, r.logs.String(), sweptLine)
	if len(swept) != 1 || swept[0]["deleted"] != float64(1) {
		t.Fatalf("the sweep logged %v, want one line that deleted 1 record", swept)
	}
}

func TestTheLaneWithNoMarkWriterStillKeepsTheRecords(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-209", record.P2)
	name := issueSandboxNamed(t, issue.Key)
	r := newCallerRig(t, nil, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.startLane(t, nil)
	r.await(t, "the first pass to write the P2 pod's normal record", callerRecord{"legion", "uid-pod-1", "normal", issue.Key})

	issue.Priority = record.P0
	r.standAt(t, issue)
	r.await(t, "the move to P0 to make the record high with no mark writer", callerRecord{"legion", "uid-pod-1", "high", issue.Key})
	if label, counter := r.api.templateMark(name); label != "" || counter != "" {
		t.Errorf("the Sandbox's template carries the mark %q (counter %q), want none: the lane has no mark writer", label, counter)
	}
}

func TestWithoutTheGrantTheLaneWritesNoRecordAndWarnsOnce(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-208", record.P0)
	name := issueSandboxNamed(t, issue.Key)
	r := newCallerRig(t, nil, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	r.kube.PrependReactor("*", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("configmaps"), "", errors.New("no grant in the test"))
	})
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.start(t)
	warnings := func() []map[string]any {
		return slices.DeleteFunc(loggedMessages(t, r.logs.String(), "caller records: "), func(line map[string]any) bool { return line["level"] != "WARN" })
	}
	testwait.Eventually(t, "the keeper's warning that the records are not deployed", func() bool { return len(warnings()) >= 1 })

	// A pod that starts while the records are not deployed adds no warning and no write.
	r.putPod(name, "uid-pod-2", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	testwait.Eventually(t, "the runtime to see the new pod", func() bool {
		c, running, err := r.rt.CallerAt(context.Background(), name)
		return err == nil && running && c.UID == "uid-pod-2"
	})
	// testwait.Holds returns as soon as its condition is true, so the condition is the fault: a
	// second warning or a write within the window.
	if testwait.Holds(time.Second, 50*time.Millisecond, func() bool { return len(warnings()) != 1 || len(r.writes()) != 0 }) {
		t.Fatalf("the keeper logged %v and wrote %d records while the records are not deployed, want one warning and no write", warnings(), len(r.writes()))
	}
	if n := r.lists(); n != 1 {
		t.Errorf("the keeper listed the records %d times, want once: it tries again an interval later", n)
	}
}

func TestAPassBesideASandboxThatDoesNotDecodeWritesTheOthersRecordsAndDeletesNone(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-208", record.P0)
	name := issueSandboxNamed(t, issue.Key)
	undecodable := issueSandbox("legion-undecodable-test", "uid-sandbox-bad", "LEGION-7", "LEGION-7")
	undecodable["spec"] = map[string]any{"operatingMode": float64(7)}
	orphan := callerRecord{"legion", "uid-pod-gone", "high", "LEGION-7"}
	r := newCallerRig(t, []*corev1.ConfigMap{orphan.configMap()}, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""), undecodable)
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.start(t)
	testwait.Eventually(t, "the first pass to end with its failure logged", func() bool {
		return slices.ContainsFunc(loggedMessages(t, r.logs.String(), "caller records: "), func(line map[string]any) bool {
			return line["level"] == "WARN" && strings.Contains(fmt.Sprint(line["errors"]), "legion-undecodable-test")
		})
	})
	if problems := recordProblems(r.held(t), []callerRecord{{"legion", "uid-pod-1", "high", issue.Key}, orphan}); len(problems) != 0 {
		t.Fatalf("after the pass that could not read every Sandbox: %q; want the running pod's record written and the orphan kept", problems)
	}
	for _, action := range r.kube.Actions() {
		if action.GetVerb() == "delete" {
			t.Errorf("the pass deleted %v, want no delete while a Sandbox's caller is unknown", action)
		}
	}
}

// callerSourceRuntime is a runtime that tells the daemon its callers, and runs none.
type callerSourceRuntime struct{ *fake.Runtime }

func (callerSourceRuntime) CallerPlace(runtime.GatewayClassTarget) (string, error) { return "", nil }
func (callerSourceRuntime) CallerAt(context.Context, string) (runtime.Caller, bool, error) {
	return runtime.Caller{}, false, nil
}
func (callerSourceRuntime) Callers(context.Context) ([]runtime.Caller, error) { return nil, nil }
func (callerSourceRuntime) WatchCallers(func(runtime.CallerEvent))            {}

type noClasses struct{}

func (noClasses) GatewayClass(context.Context, string, string) (runtime.GatewayClass, error) {
	return runtime.GatewayClass{}, nil
}

func (noClasses) GatewayClassesOf(context.Context, string, []string) (map[string]runtime.GatewayClass, error) {
	return nil, nil
}

func TestCallerRecordsOfMakesAKeeperOnlyForTheBlockAndACallerSource(t *testing.T) {
	t.Parallel()
	kube := kubefake.NewSimpleClientset()
	var asked []config.CallerRecordsConfig
	client := func(block config.CallerRecordsConfig) (kubernetes.Interface, error) {
		asked = append(asked, block)
		return kube, nil
	}
	source := callerSourceRuntime{fake.NewRuntime()}
	cfg := config.Config{Project: "LEGION", Runtime: config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{}}}
	keeper, err := callerRecordsOf(cfg, source, noClasses{}, client, quietLogger())
	if err != nil || keeper != nil || len(asked) != 0 {
		t.Fatalf("with no caller_records block: keeper %v, error %v, %d clients made; want no keeper and no client", keeper, err, len(asked))
	}

	block := config.CallerRecordsConfig{Issuer: callerIssuer}
	cfg.CallerRecords = &block
	if _, err := callerRecordsOf(cfg, fake.NewRuntime(), noClasses{}, client, quietLogger()); err == nil || len(asked) != 0 {
		t.Fatalf("with a block and a runtime that tells no caller: error %v, %d clients made; want an error before any client", err, len(asked))
	}
	keeper, err = callerRecordsOf(cfg, source, noClasses{}, client, quietLogger())
	if err != nil || keeper == nil || !slices.Equal(asked, []config.CallerRecordsConfig{block}) {
		t.Fatalf("with the block: keeper %v, error %v, clients made for %v; want a keeper of one client for the block", keeper, err, asked)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		keeper.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	testwait.Eventually(t, "the keeper to list the project's records in model-gateway-callers", func() bool {
		for _, action := range kube.Actions() {
			list, ok := action.(k8stesting.ListAction)
			if ok && list.GetVerb() == "list" && list.GetNamespace() == callersNamespace &&
				list.GetListRestrictions().Labels.String() == "legion.dev/project=legion,model-gateway.theorem.dev/caller-record=v1" {
				return true
			}
		}
		return false
	})
}

func TestTheRecordsClientRunsAtFiftyASecondWithABurstOfAHundredAndBoundsEachRequest(t *testing.T) {
	t.Parallel()
	for name, reach := range map[string]struct{ kubeconfig, context string }{
		"the kubeconfig's current context": {writeKubeconfig(t, "https://127.0.0.1:1", "test"), ""},
		"a named context":                  {writeKubeconfig(t, "https://127.0.0.1:1", ""), "test"},
	} {
		rc, err := callerRecordsRESTConfig(reach.kubeconfig, reach.context)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if rc.QPS != 50 || rc.Burst != 100 || rc.Timeout != 30*time.Second {
			t.Errorf("%s: the records client runs at %v a second, a burst of %d and a bound of %s; want 50, 100 and 30s", name, rc.QPS, rc.Burst, rc.Timeout)
		}
	}
}

func TestTheSandboxRuntimeTakesTheCallerIssuerFromTheTopLevelBlock(t *testing.T) {
	t.Parallel()
	cfg := kubernetesConfig(t, "https://127.0.0.1:1")
	opts, err := sandboxOptions(cfg, *cfg.Runtime.Kubernetes, "test", sandbox.DispatchCredential{}, lookup(nil), quietLogger())
	if err != nil || opts.CallerIssuer != "" {
		t.Fatalf("with no caller_records block: issuer %q, error %v; want none", opts.CallerIssuer, err)
	}
	cfg.CallerRecords = &config.CallerRecordsConfig{Issuer: callerIssuer}
	opts, err = sandboxOptions(cfg, *cfg.Runtime.Kubernetes, "test", sandbox.DispatchCredential{}, lookup(nil), quietLogger())
	if err != nil || opts.CallerIssuer != callerIssuer {
		t.Fatalf("with the block: issuer %q, error %v; want %s", opts.CallerIssuer, err, callerIssuer)
	}
}

func TestTheBootSweepRunsOnlyWithTheSettingUnsetAndLogsOneLineForEachOutcome(t *testing.T) {
	t.Parallel()
	source := callerSourceRuntime{fake.NewRuntime()}
	sweep := func(t *testing.T, cfg config.Config, rt runtime.Runtime, client func() (kubernetes.Interface, error)) (bool, []map[string]any) {
		t.Helper()
		logs := &syncBuffer{}
		done := sweepCallerRecordsAtBoot(context.Background(), cfg, rt, client, slog.New(slog.NewJSONHandler(logs, nil)))
		if done == nil {
			return false, nil
		}
		testwait.Receive(t, "the boot's sweep", done)
		return true, loggedMessages(t, logs.String(), "caller records: ")
	}
	unset := config.Config{Project: "LEGION"}

	t.Run("the setting present or a runtime of no callers makes no client", func(t *testing.T) {
		made := 0
		client := func() (kubernetes.Interface, error) {
			made++
			return kubefake.NewSimpleClientset(), nil
		}
		set := config.Config{Project: "LEGION", CallerRecords: &config.CallerRecordsConfig{Issuer: callerIssuer}}
		if ran, _ := sweep(t, set, source, client); ran || made != 0 {
			t.Fatalf("with caller_records set: swept %v with %d clients, want no sweep", ran, made)
		}
		if ran, _ := sweep(t, unset, fake.NewRuntime(), client); ran || made != 0 {
			t.Fatalf("with a runtime of no callers: swept %v with %d clients, want no sweep", ran, made)
		}
	})

	t.Run("it deletes the project's records alone and logs the count", func(t *testing.T) {
		mine := []callerRecord{{"legion", "uid-pod-1", "high", "LEGION-208"}, {"legion", "uid-pod-controller", "high", ""}}
		theirs := callerRecord{"other", "uid-pod-other", "high", "OTHER-1"}
		kube := kubefake.NewSimpleClientset(mine[0].configMap(), mine[1].configMap(), theirs.configMap())
		ran, lines := sweep(t, unset, source, func() (kubernetes.Interface, error) { return kube, nil })
		if !ran || len(lines) != 1 || lines[0]["msg"] != sweptLine || lines[0]["level"] != "INFO" || lines[0]["deleted"] != float64(2) {
			t.Fatalf("swept %v and logged %v, want one Info line that deleted 2", ran, lines)
		}
		object, err := kube.Tracker().List(corev1.SchemeGroupVersion.WithResource("configmaps"), corev1.SchemeGroupVersion.WithKind("ConfigMap"), "")
		if err != nil {
			t.Fatal(err)
		}
		if problems := recordProblems(object.(*corev1.ConfigMapList).Items, []callerRecord{theirs}); len(problems) != 0 {
			t.Fatalf("after the sweep: %q", problems)
		}
	})

	t.Run("no record logs nothing", func(t *testing.T) {
		kube := kubefake.NewSimpleClientset()
		if ran, lines := sweep(t, unset, source, func() (kubernetes.Interface, error) { return kube, nil }); !ran || len(lines) != 0 {
			t.Fatalf("swept %v and logged %v, want a sweep and no line", ran, lines)
		}
	})

	t.Run("a refused list logs one line and tries no more", func(t *testing.T) {
		kube := kubefake.NewSimpleClientset()
		kube.PrependReactor("list", "configmaps", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
			return true, nil, apierrors.NewForbidden(corev1.Resource("configmaps"), "", errors.New("no grant in the test"))
		})
		ran, lines := sweep(t, unset, source, func() (kubernetes.Interface, error) { return kube, nil })
		if !ran || len(lines) != 1 || lines[0]["msg"] != sweepUndeployedLine || lines[0]["level"] != "INFO" {
			t.Fatalf("swept %v and logged %v, want one Info line that the records are not deployed", ran, lines)
		}
		if n := len(kube.Actions()); n != 1 {
			t.Fatalf("the sweep made %d requests, want its one list", n)
		}
	})

	t.Run("no client logs one line", func(t *testing.T) {
		ran, lines := sweep(t, unset, source, func() (kubernetes.Interface, error) { return nil, errors.New("no in-cluster credentials in the test") })
		if !ran || len(lines) != 1 || lines[0]["msg"] != sweepUnreachedLine || lines[0]["level"] != "INFO" {
			t.Fatalf("swept %v and logged %v, want one Info line that the records were not reached", ran, lines)
		}
	})
}
