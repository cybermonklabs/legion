package daemon

import (
	"context"
	"errors"
	"fmt"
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
	// callerIssuer is a made-up token issuer: no cluster's.
	callerIssuer = "https://container.googleapis.com/v1/projects/example/locations/example-1/clusters/example"
	// The project legion's caller record as the caller-record contract (version 3) names it,
	// written out here apart from the writer's code.
	callersNamespace = "model-gateway-callers"
	callersName      = "legion-callers"
)

// recordLabels is the record's labels as the contract gives them: these two, and no other.
func recordLabels() map[string]string {
	return map[string]string{"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": "legion"}
}

// deployedRecord is the project's record as the deployment makes it: the contract's name, namespace
// and labels, an empty callers array, and no writtenAt.
func deployedRecord() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: callersName, Namespace: callersNamespace, Labels: recordLabels()},
		Data:       map[string]string{"callers": "[]"},
	}
}

// callerEntry is one caller the test expects in the record, of callerIssuer. Its issue is empty
// for the controller.
type callerEntry struct{ uid, class, issue string }

// callersJSON is the callers value of entries as the contract gives it, written out here apart from
// the writer's code: a JSON array sorted by uid (every entry has the one issuer), and in each object
// the fields issuer, uid, class and, but for the controller, issue.
func callersJSON(entries ...callerEntry) string {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b callerEntry) int { return strings.Compare(a.uid, b.uid) })
	objects := make([]string, 0, len(sorted))
	for _, e := range sorted {
		object := `{"issuer":"` + callerIssuer + `","uid":"` + e.uid + `","class":"` + e.class + `"`
		if e.issue != "" {
			object += `,"issue":"` + e.issue + `"`
		}
		objects = append(objects, object+"}")
	}
	return "[" + strings.Join(objects, ",") + "]"
}

// recordProblems is every way held, the ConfigMaps of every namespace, differs from the project's
// record holding want: no record, or another ConfigMap beside it; labels other than the contract's
// two; data keys other than callers and writtenAt; callers other than want's; a writtenAt that is no
// RFC 3339 time in UTC, or that is earlier than since; or annotations, binary data, finalizers or
// owners, which the deployment's record does not carry. It is empty exactly when held is that
// record.
func recordProblems(held []corev1.ConfigMap, want []callerEntry, since time.Time) []string {
	var problems []string
	var found *corev1.ConfigMap
	for i := range held {
		cm := &held[i]
		if cm.Namespace == callersNamespace && cm.Name == callersName {
			found = cm
			continue
		}
		problems = append(problems, fmt.Sprintf("the ConfigMap %s/%s (labels %v, data %v) is not the project's record", cm.Namespace, cm.Name, cm.Labels, cm.Data))
	}
	if found == nil {
		problems = append(problems, "the record "+callersNamespace+"/"+callersName+" is missing")
		slices.Sort(problems)
		return problems
	}
	if !maps.Equal(found.Labels, recordLabels()) {
		problems = append(problems, fmt.Sprintf("the record carries the labels %v, want %v", found.Labels, recordLabels()))
	}
	if keys := slices.Sorted(maps.Keys(found.Data)); !slices.Equal(keys, []string{"callers", "writtenAt"}) {
		problems = append(problems, fmt.Sprintf("the record's data keys are %q, want callers and writtenAt alone", keys))
	}
	if callers, wanted := found.Data["callers"], callersJSON(want...); callers != wanted {
		problems = append(problems, fmt.Sprintf("the record's callers are %s, want %s", callers, wanted))
	}
	if writtenAt, ok := found.Data["writtenAt"]; ok {
		at, err := time.Parse(time.RFC3339, writtenAt)
		switch {
		case err != nil || at.Location() != time.UTC:
			problems = append(problems, fmt.Sprintf("the record's writtenAt %q is no RFC 3339 time in UTC (%v)", writtenAt, err))
		case at.Before(since):
			problems = append(problems, fmt.Sprintf("the record's writtenAt %s is earlier than %s, so no pass of this test wrote it", writtenAt, since.Format(time.RFC3339)))
		}
	}
	if len(found.Annotations) > 0 || len(found.BinaryData) > 0 || len(found.Finalizers) > 0 || len(found.OwnerReferences) > 0 {
		problems = append(problems, fmt.Sprintf("the record carries more than the deployment made: annotations %v, binary data %v, finalizers %v, owners %v",
			found.Annotations, found.BinaryData, found.Finalizers, found.OwnerReferences))
	}
	slices.Sort(problems)
	return problems
}

// callerRig is a gateway-class lane with a real store and Sandbox runtime over the fake API, and a
// keeper whose record lands in a fake clientset that holds the record as the deployment makes it.
// Its keeper passes at its start and then not for an hour, so a write after the start came from an
// event or a gateway-class row. The fake API refuses every delete of a Sandbox, so the runtime's
// warm pool keeper, which deletes each warm pod of a repository that has no pool, leaves the test's
// in place.
type callerRig struct {
	pool *store.Pool
	st   *store.Store
	api  *markAPI
	rt   *sandbox.Runtime
	kube *kubefake.Clientset
	w    *workflowRuntime
	logs *syncBuffer
	// since is when the rig was made, to the second: no pass of the test wrote an earlier writtenAt.
	since time.Time
}

func newCallerRig(t *testing.T, sandboxes ...map[string]any) *callerRig {
	t.Helper()
	since := time.Now().UTC().Truncate(time.Second)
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
	w := &workflowRuntime{pool: rows.pool, dispatchProject: "LEGION", projectID: "legion", log: log, bootRecord: 41, outboxSweep: time.Hour}
	w.records = projectRecords{Store: record.NewStore(), project: "LEGION", wake: w.wakeOutbox, log: log}
	return &callerRig{pool: rows.pool, st: rows.st, api: api, rt: rt, kube: kubefake.NewSimpleClientset(deployedRecord()), w: w, logs: rows.logs, since: since}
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
	keeper, err := callerrecord.New(callerrecord.Options{Writer: writer, Source: r.rt, Classes: r.st, Log: r.w.log, Every: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.w.startGatewayClassLane(t.Context(), marks, keeper); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.w.stopGatewayClassMarks)
	testwait.Eventually(t, "the keeper's first read of the record", func() bool { return r.reads() >= 1 })
}

// reads is how many times the keeper read the project's record.
func (r *callerRig) reads() int {
	var n int
	for _, action := range r.kube.Actions() {
		if get, ok := action.(k8stesting.GetAction); ok && get.GetVerb() == "get" && get.GetResource().Resource == "configmaps" &&
			get.GetNamespace() == callersNamespace && get.GetName() == callersName {
			n++
		}
	}
	return n
}

// updates is every ConfigMap the keeper sent in an update, in order.
func (r *callerRig) updates() []*corev1.ConfigMap {
	var written []*corev1.ConfigMap
	for _, action := range r.kube.Actions() {
		if update, ok := action.(k8stesting.UpdateAction); ok && update.GetVerb() == "update" && update.GetResource().Resource == "configmaps" {
			if cm, ok := update.GetObject().(*corev1.ConfigMap); ok {
				written = append(written, cm)
			}
		}
	}
	return written
}

// outsideTheGrant is each request for configmaps that the daemon's grant (get, watch and update of
// model-gateway-callers/legion-callers) does not allow, or that the keeper has no need of: anything
// but a get or an update of that one object.
func (r *callerRig) outsideTheGrant() []string {
	var outside []string
	for _, action := range r.kube.Actions() {
		if action.GetResource().Resource != "configmaps" {
			continue
		}
		var name string
		switch named := action.(type) {
		case k8stesting.GetAction:
			name = named.GetName()
		case k8stesting.UpdateAction:
			if cm, ok := named.GetObject().(*corev1.ConfigMap); ok {
				name = cm.Name
			}
		}
		if (action.GetVerb() != "get" && action.GetVerb() != "update") || action.GetNamespace() != callersNamespace || name != callersName {
			outside = append(outside, action.GetVerb()+" "+action.GetNamespace()+"/"+name)
		}
	}
	return outside
}

// held is every ConfigMap of the fake, in every namespace. It reads the fake's store, not its API,
// so the test's own reads are no action of the keeper's.
func (r *callerRig) held(t *testing.T) []corev1.ConfigMap {
	t.Helper()
	object, err := r.kube.Tracker().List(corev1.SchemeGroupVersion.WithResource("configmaps"),
		corev1.SchemeGroupVersion.WithKind("ConfigMap"), "")
	if err != nil {
		t.Fatal(err)
	}
	return object.(*corev1.ConfigMapList).Items
}

// await waits until the fake holds the project's record, and no other ConfigMap, listing exactly
// want with a writtenAt of this test. It then checks that the keeper sent no request outside the
// daemon's grant.
func (r *callerRig) await(t *testing.T, what string, want ...callerEntry) {
	t.Helper()
	var problems []string
	defer func() {
		if t.Failed() {
			t.Logf("the record's differences at the last look: %q", problems)
		}
	}()
	testwait.Eventually(t, what, func() bool {
		problems = recordProblems(r.held(t), want, r.since)
		return len(problems) == 0
	})
	if outside := r.outsideTheGrant(); len(outside) > 0 {
		t.Errorf("the keeper sent %q, want only gets and updates of %s/%s", outside, callersNamespace, callersName)
	}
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

// warnings is each line the keeper logged at WARN.
func (r *callerRig) warnings(t *testing.T) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedMessages(t, r.logs.String(), "caller records: "), func(line map[string]any) bool { return line["level"] != "WARN" })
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

func TestTheRecordAssertionFailsOnAWrongProjectLabelAnExtraOrDuplicateEntryAndNoWrittenAt(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, time.January, 2, 3, 0, 0, 0, time.UTC)
	want := []callerEntry{{"uid-pod-1", "high", "LEGION-208"}, {"uid-pod-controller", "high", ""}}
	const callers = `[{"issuer":"` + callerIssuer + `","uid":"uid-pod-1","class":"high","issue":"LEGION-208"},` +
		`{"issuer":"` + callerIssuer + `","uid":"uid-pod-controller","class":"high"}]`
	if got := callersJSON(want[1], want[0]); got != callers {
		t.Fatalf("the test's callers value is %s, want %s", got, callers)
	}
	written := func(edit func(*corev1.ConfigMap)) []corev1.ConfigMap {
		cm := deployedRecord()
		cm.Data = map[string]string{"callers": callers, "writtenAt": "2026-01-02T03:04:05Z"}
		if edit != nil {
			edit(cm)
		}
		return []corev1.ConfigMap{*cm}
	}
	if problems := recordProblems(written(nil), want, since); len(problems) != 0 {
		t.Fatalf("the exact record gives %q, want no difference", problems)
	}

	extra := `{"issuer":"` + callerIssuer + `","uid":"uid-pod-2","class":"normal","issue":"LEGION-209"},`
	duplicate := `{"issuer":"` + callerIssuer + `","uid":"uid-pod-1","class":"high","issue":"LEGION-208"},`
	perCaller := corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "legion-" + strings.Repeat("0", 32), Namespace: callersNamespace, Labels: recordLabels()},
		Data:       map[string]string{"issuer": callerIssuer, "uid": "uid-pod-1", "class": "high", "issue": "LEGION-208"},
	}
	for _, tc := range []struct {
		name string
		held []corev1.ConfigMap
	}{
		{"a wrong project label", written(func(cm *corev1.ConfigMap) { cm.Labels["legion.dev/project"] = "other" })},
		{"an extra entry", written(func(cm *corev1.ConfigMap) { cm.Data["callers"] = "[" + extra + callers[1:] })},
		{"a duplicate entry", written(func(cm *corev1.ConfigMap) { cm.Data["callers"] = "[" + duplicate + callers[1:] })},
		{"no writtenAt", written(func(cm *corev1.ConfigMap) { delete(cm.Data, "writtenAt") })},
		{"a writtenAt not in UTC", written(func(cm *corev1.ConfigMap) { cm.Data["writtenAt"] = "2026-01-02T04:04:05+01:00" })},
		{"a writtenAt earlier than the test", written(func(cm *corev1.ConfigMap) { cm.Data["writtenAt"] = "2026-01-02T02:59:59Z" })},
		{"a third data key", written(func(cm *corev1.ConfigMap) { cm.Data["issuer"] = callerIssuer })},
		{"a third label", written(func(cm *corev1.ConfigMap) { cm.Labels["example"] = "yes" })},
		{"another namespace", written(func(cm *corev1.ConfigMap) { cm.Namespace = "default" })},
		{"a per-caller ConfigMap beside the record", append(written(nil), perCaller)},
		{"the deployment's record, not yet written", []corev1.ConfigMap{*deployedRecord()}},
		{"no record", nil},
	} {
		if problems := recordProblems(tc.held, want, since); len(problems) == 0 {
			t.Errorf("%s gives no difference, want the assertion to fail", tc.name)
		}
	}
}

func TestEachRunningPodIsListedWithItsIssuesClassAndTheControllerIsHighWithNoIssue(t *testing.T) {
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
	r := newCallerRig(t, sandboxes...)
	for _, issue := range []record.Issue{p0, p2, child} {
		seedMarkRecord(t, r.pool, issue)
	}
	r.start(t)
	r.await(t, "the first pass to write an empty list while no pod runs")
	for _, issue := range []record.Issue{p0, p2, child} {
		r.putPod(names[issue.Key], "uid-pod-"+issue.Key, "uid-sandbox-"+issue.Key, "Running", issuePodSpec(issue.Key))
	}
	r.putPod(controller, "uid-pod-controller", "uid-sandbox-controller", "Running", plainPodSpec())
	r.await(t, "an entry for each running pod: P0 high, P2 normal, a P2 child of a P0 parent high, the controller high with no issue",
		callerEntry{"uid-pod-LEGION-208", "high", "LEGION-208"},
		callerEntry{"uid-pod-LEGION-209", "normal", "LEGION-209"},
		callerEntry{"uid-pod-LEGION-210", "high", "LEGION-210"},
		callerEntry{"uid-pod-controller", "high", ""},
	)
}

func TestAPriorityChangeRewritesTheSamePodsEntryWithNoRestart(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-209", record.P2)
	name := issueSandboxNamed(t, issue.Key)
	r := newCallerRig(t, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.start(t)
	r.await(t, "the P2 pod's normal entry", callerEntry{"uid-pod-1", "normal", issue.Key})

	issue.Priority = record.P0
	r.standAt(t, issue)
	r.await(t, "the move to P0 to make the same pod's entry high", callerEntry{"uid-pod-1", "high", issue.Key})

	issue.Priority = record.P2
	r.standAt(t, issue)
	r.await(t, "the move back to P2 to make the same pod's entry normal again", callerEntry{"uid-pod-1", "normal", issue.Key})
}

func TestAReplacedPodLeavesOnlyTheEntryOfTheNewUID(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-208", record.P0)
	name := issueSandboxNamed(t, issue.Key)
	r := newCallerRig(t, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.start(t)
	r.await(t, "the first pod's entry", callerEntry{"uid-pod-1", "high", issue.Key})

	// The informer sees the pod of the Sandbox's name come back with another UID.
	r.putPod(name, "uid-pod-2", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.await(t, "the replacing pod's entry alone", callerEntry{"uid-pod-2", "high", issue.Key})

	// A new Sandbox of the same name: the pod that stands is the old Sandbox's, so it is no caller.
	r.api.replace(name, "uid-sandbox-2", markedSandbox(name, "uid-sandbox-2", issue.Key, "", ""))
	r.await(t, "no entry while the pod belongs to a replaced Sandbox")

	r.deletePod(name)
	r.putPod(name, "uid-pod-3", "uid-sandbox-2", "Running", issuePodSpec(issue.Key))
	r.await(t, "the new Sandbox's pod's entry alone", callerEntry{"uid-pod-3", "high", issue.Key})
}

func TestADeletedOrFinishedPodHasNoEntry(t *testing.T) {
	t.Parallel()
	gone, done := p0Record("LEGION-208", record.P0), p0Record("LEGION-209", record.P2)
	goneName, doneName := issueSandboxNamed(t, gone.Key), issueSandboxNamed(t, done.Key)
	r := newCallerRig(t, markedSandbox(goneName, "uid-sandbox-208", gone.Key, "", ""),
		markedSandbox(doneName, "uid-sandbox-209", done.Key, "", ""))
	seedMarkRecord(t, r.pool, gone)
	seedMarkRecord(t, r.pool, done)
	r.putPod(goneName, "uid-pod-208", "uid-sandbox-208", "Running", issuePodSpec(gone.Key))
	r.putPod(doneName, "uid-pod-209", "uid-sandbox-209", "Running", issuePodSpec(done.Key))
	r.start(t)
	r.await(t, "both pods' entries",
		callerEntry{"uid-pod-208", "high", gone.Key},
		callerEntry{"uid-pod-209", "normal", done.Key},
	)
	r.deletePod(goneName)
	r.await(t, "the deleted pod's entry to go", callerEntry{"uid-pod-209", "normal", done.Key})
	r.putPod(doneName, "uid-pod-209", "uid-sandbox-209", "Succeeded", issuePodSpec(done.Key))
	r.await(t, "the finished pod's entry to go")
}

func TestARelabelledSandboxsPodKeepsTheEntryOfItsOwnIssue(t *testing.T) {
	t.Parallel()
	own, other := p0Record("LEGION-209", record.P2), p0Record("LEGION-208", record.P0)
	name := issueSandboxNamed(t, own.Key)
	r := newCallerRig(t, markedSandbox(name, "uid-sandbox-209", own.Key, "", ""))
	seedMarkRecord(t, r.pool, own)
	seedMarkRecord(t, r.pool, other)
	r.putPod(name, "uid-pod-209", "uid-sandbox-209", "Running", issuePodSpec(own.Key))
	r.start(t)
	normal := callerEntry{"uid-pod-209", "normal", own.Key}
	r.await(t, "the P2 pod's normal entry", normal)

	// The Sandbox's label now names the P0 issue, while the pod started for LEGION-209 runs on.
	before := len(r.updates())
	r.setLabel("sandboxes", name, "legion.dev/issue", other.Key)
	testwait.Eventually(t, "a pass that the relabel woke", func() bool { return len(r.updates()) > before })
	r.await(t, "the relabelled Sandbox's pod to keep the normal entry of its own issue", normal)

	own.Priority = record.P0
	r.standAt(t, own)
	r.await(t, "LEGION-209's move to P0 to make its own pod's entry high", callerEntry{"uid-pod-209", "high", own.Key})
	for _, cm := range r.updates() {
		if strings.Contains(cm.Data["callers"], other.Key) {
			t.Errorf("the keeper wrote the callers %s, want every write to name the pod's own issue %s and never %s", cm.Data["callers"], own.Key, other.Key)
		}
	}
}

func TestAnAdoptedWarmPodIsListedWithItsIssueAndNoProbeCacheOrWaitingWarmPodIs(t *testing.T) {
	t.Parallel()
	adopting, probed, cached := p0Record("LEGION-211", record.P0), p0Record("LEGION-212", record.P0), p0Record("LEGION-213", record.P0)
	const warm, waiting, probe, cache = "pool-legion-acme-widgets-0", "pool-legion-acme-widgets-1", "legion-probe-test", "legion-cache-test"
	r := newCallerRig(t,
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
	r.await(t, "no entry before an adoption")

	// An adoption labels the warm pod's Sandbox with the issue, and then its pod.
	r.setLabel("sandboxes", warm, "legion.dev/issue", adopting.Key)
	r.setLabel("pods", warm, "legion.dev/issue", adopting.Key)
	r.await(t, "the adopted warm pod's entry, of its issue and its own UID", callerEntry{"uid-pod-warm", "high", adopting.Key})

	// A class change of the adopted issue reaches the warm pod's entry.
	adopting.Priority = record.P2
	r.standAt(t, adopting)
	r.await(t, "LEGION-211's move to P2 to make the warm pod's entry normal", callerEntry{"uid-pod-warm", "normal", adopting.Key})

	for _, cm := range r.updates() {
		for _, uid := range []string{"uid-pod-waiting", "uid-pod-probe", "uid-pod-cache"} {
			if strings.Contains(cm.Data["callers"], uid) {
				t.Errorf("the keeper wrote the callers %s, want no entry of %s: it serves no issue", cm.Data["callers"], uid)
			}
		}
	}
}

func TestTheLaneWithNoMarkWriterStillWritesTheRecord(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-209", record.P2)
	name := issueSandboxNamed(t, issue.Key)
	r := newCallerRig(t, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.startLane(t, nil)
	r.await(t, "the first pass to write the P2 pod's normal entry", callerEntry{"uid-pod-1", "normal", issue.Key})

	issue.Priority = record.P0
	r.standAt(t, issue)
	r.await(t, "the move to P0 to make the entry high with no mark writer", callerEntry{"uid-pod-1", "high", issue.Key})
	if label, counter := r.api.templateMark(name); label != "" || counter != "" {
		t.Errorf("the Sandbox's template carries the mark %q (counter %q), want none: the lane has no mark writer", label, counter)
	}
}

func TestWithoutTheGrantTheKeeperWarnsOnceAndWritesNothing(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-208", record.P0)
	name := issueSandboxNamed(t, issue.Key)
	r := newCallerRig(t, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	r.kube.PrependReactor("get", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		get, ok := action.(k8stesting.GetAction)
		if !ok || get.GetNamespace() != callersNamespace || get.GetName() != callersName {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(corev1.Resource("configmaps"), callersName, errors.New("no grant in the test"))
	})
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.start(t)
	testwait.Eventually(t, "the keeper's warning that the record is not deployed", func() bool { return len(r.warnings(t)) >= 1 })
	if warning := r.warnings(t)[0]; warning["namespace"] != callersNamespace || warning["name"] != callersName || warning["project"] != "legion" {
		t.Errorf("the warning is %v, want it to name the project legion and the record %s/%s", warning, callersNamespace, callersName)
	}

	// A pod that starts while the record is not deployed adds no warning and no write.
	r.putPod(name, "uid-pod-2", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	testwait.Eventually(t, "the runtime to see the new pod", func() bool {
		callers, err := r.rt.Callers(context.Background())
		return err == nil && len(callers) == 1 && callers[0].UID == "uid-pod-2"
	})
	// testwait.Holds returns as soon as its condition is true, so the condition is the fault: a
	// second warning or a write within the window.
	if testwait.Holds(time.Second, 50*time.Millisecond, func() bool { return len(r.warnings(t)) != 1 || len(r.updates()) != 0 }) {
		t.Fatalf("the keeper logged %v and sent %d updates while the record is not deployed, want one warning and no update", r.warnings(t), len(r.updates()))
	}
	if n := r.reads(); n != 1 {
		t.Errorf("the keeper read the record %d times, want once: it tries again a period later", n)
	}
	if held := r.held(t); len(held) != 1 || !maps.Equal(held[0].Data, map[string]string{"callers": "[]"}) {
		t.Errorf("the fake holds %v, want the deployment's record alone, as the deployment made it", held)
	}
}

func TestAPassBesideASandboxThatDoesNotDecodeWritesTheOthersEntriesAndNamesIt(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-208", record.P0)
	name := issueSandboxNamed(t, issue.Key)
	undecodable := issueSandbox("legion-undecodable-test", "uid-sandbox-bad", "LEGION-7", "LEGION-7")
	undecodable["spec"] = map[string]any{"operatingMode": float64(7)}
	r := newCallerRig(t, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""), undecodable)
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running", issuePodSpec(issue.Key))
	r.start(t)
	r.await(t, "the running pod's entry beside the Sandbox that does not decode", callerEntry{"uid-pod-1", "high", issue.Key})
	testwait.Eventually(t, "the keeper's warning that names the Sandbox it could not read", func() bool {
		return slices.ContainsFunc(r.warnings(t), func(line map[string]any) bool {
			return strings.Contains(fmt.Sprint(line["errors"]), "legion-undecodable-test")
		})
	})
}

// callerSourceRuntime is a runtime that tells the daemon its callers, and runs none.
type callerSourceRuntime struct{ *fake.Runtime }

func (callerSourceRuntime) Callers(context.Context) ([]runtime.Caller, error) { return nil, nil }
func (callerSourceRuntime) WatchCallers(func())                               {}

type noClasses struct{}

func (noClasses) GatewayClassesOf(context.Context, string, []string) (map[string]runtime.GatewayClass, error) {
	return nil, nil
}

func TestCallerRecordsOfMakesAKeeperOnlyForTheBlockAndACallerSource(t *testing.T) {
	t.Parallel()
	kube := kubefake.NewSimpleClientset(deployedRecord())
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
	testwait.Eventually(t, "the keeper to write the empty list of the project LEGION in model-gateway-callers/legion-callers", func() bool {
		for _, action := range kube.Actions() {
			update, ok := action.(k8stesting.UpdateAction)
			if !ok || update.GetVerb() != "update" || update.GetNamespace() != callersNamespace {
				continue
			}
			if cm, ok := update.GetObject().(*corev1.ConfigMap); ok && cm.Name == callersName && cm.Data["callers"] == "[]" {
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
