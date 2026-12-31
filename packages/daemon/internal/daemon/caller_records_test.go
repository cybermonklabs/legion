package daemon

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/legion/daemon/internal/callerrecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	callerIssuer     = "https://container.googleapis.com/v1/projects/theorem-agent-staging/locations/us-west1/clusters/dispatch-stg"
	callersNamespace = "model-gateway-callers"
)

// callerRig is a gateway-class lane with a real store and Sandbox runtime over the fake API, and
// a keeper whose records land in a fake clientset. Its keeper passes over the records at its start
// and then not for an hour, so a record written or deleted after the start came from an event or a
// gateway-class row.
type callerRig struct {
	pool *store.Pool
	st   *store.Store
	api  *markAPI
	rt   *sandbox.Runtime
	kube *kubefake.Clientset
	w    *workflowRuntime
}

func newCallerRig(t *testing.T, held []*corev1.ConfigMap, sandboxes ...map[string]any) *callerRig {
	t.Helper()
	rows := newGatewayRowRig(t)
	log := rows.logger()
	api := newMarkAPI(t, sandboxes...)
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
	return &callerRig{pool: rows.pool, st: rows.st, api: api, rt: rt, kube: kube, w: w}
}

func (r *callerRig) start(t *testing.T) {
	t.Helper()
	writer, err := callerrecord.NewWriter(r.kube, callersNamespace, "legion")
	if err != nil {
		t.Fatal(err)
	}
	keeper, err := callerrecord.New(callerrecord.Options{Writer: writer, Source: r.rt, Classes: r.st, Log: r.w.log, ReconcileEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.w.startGatewayClassLane(t.Context(), r.rt, keeper); err != nil {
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

// records is each ConfigMap in the records namespace, by the uid its data names. It reads the fake's
// store, not its API, so the test's own reads are no list action that lists() counts as a pass.
func (r *callerRig) records(t *testing.T) map[string]*corev1.ConfigMap {
	t.Helper()
	object, err := r.kube.Tracker().List(corev1.SchemeGroupVersion.WithResource("configmaps"),
		corev1.SchemeGroupVersion.WithKind("ConfigMap"), callersNamespace)
	if err != nil {
		t.Fatal(err)
	}
	list := object.(*corev1.ConfigMapList)
	byUID := map[string]*corev1.ConfigMap{}
	for i := range list.Items {
		byUID[list.Items[i].Data["uid"]] = &list.Items[i]
	}
	return byUID
}

// holds reports whether the records are exactly want, each by the uid it names with its data.
func (r *callerRig) holds(t *testing.T, want map[string]map[string]string) bool {
	t.Helper()
	got := r.records(t)
	if len(got) != len(want) {
		return false
	}
	for uid, data := range want {
		cm, ok := got[uid]
		if !ok || !maps.Equal(cm.Data, data) {
			return false
		}
	}
	return true
}

func (r *callerRig) await(t *testing.T, what string, want map[string]map[string]string) {
	t.Helper()
	testwait.Eventually(t, what, func() bool { return r.holds(t, want) })
	for _, cm := range r.records(t) {
		if project := cm.Labels["legion.dev/project"]; project != "legion" && project != "" {
			continue
		}
		if cm.Labels["model-gateway.theorem.dev/caller-record"] != "v1" || cm.Labels["legion.dev/project"] != "legion" ||
			!strings.HasPrefix(cm.Name, "legion-") {
			t.Errorf("the record %s carries labels %v, want the record label and the project legion", cm.Name, cm.Labels)
		}
	}
}

// putPod puts the pod of a Sandbox in the fake API, as Agent Sandbox does when it starts the pod.
func (r *callerRig) putPod(name, uid, sandboxUID, phase string) {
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
		"spec":   map[string]any{"containers": []any{map[string]any{"name": "launcher", "image": "ghcr.io/example/worker"}}},
		"status": map[string]any{"phase": phase},
	})
}

func (r *callerRig) deletePod(name string) {
	r.api.issueSandboxAPI.mu.Lock()
	defer r.api.issueSandboxAPI.mu.Unlock()
	r.api.deleteLocked("pods", name)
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

func issueRecord(uid, class, issue string) map[string]string {
	return map[string]string{"issuer": callerIssuer, "uid": uid, "class": class, "issue": issue}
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
	if got := r.records(t); len(got) != 0 {
		t.Fatalf("the first pass wrote %d records with no pod running, want none", len(got))
	}
	for _, issue := range []record.Issue{p0, p2, child} {
		r.putPod(names[issue.Key], "uid-pod-"+issue.Key, "uid-sandbox-"+issue.Key, "Running")
	}
	r.putPod(controller, "uid-pod-controller", "uid-sandbox-controller", "Running")
	r.await(t, "a record for each started pod", map[string]map[string]string{
		"uid-pod-LEGION-208": issueRecord("uid-pod-LEGION-208", "high", "LEGION-208"),
		"uid-pod-LEGION-209": issueRecord("uid-pod-LEGION-209", "normal", "LEGION-209"),
		"uid-pod-LEGION-210": issueRecord("uid-pod-LEGION-210", "high", "LEGION-210"),
		"uid-pod-controller": {"issuer": callerIssuer, "uid": "uid-pod-controller", "class": "high"},
	})
}

func TestAPriorityChangeRewritesTheRecordOfTheRunningPodWithNoRestart(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-209", record.P2)
	name := issueSandboxNamed(t, issue.Key)
	r := newCallerRig(t, nil, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running")
	r.start(t)
	r.await(t, "the first pass to write the P2 pod's normal record", map[string]map[string]string{
		"uid-pod-1": issueRecord("uid-pod-1", "normal", issue.Key)})
	before := r.records(t)["uid-pod-1"].Name

	issue.Priority = record.P0
	r.standAt(t, issue)
	r.await(t, "the move to P0 to make the same pod's record high", map[string]map[string]string{
		"uid-pod-1": issueRecord("uid-pod-1", "high", issue.Key)})

	issue.Priority = record.P2
	r.standAt(t, issue)
	r.await(t, "the move back to P2 to make the record normal again", map[string]map[string]string{
		"uid-pod-1": issueRecord("uid-pod-1", "normal", issue.Key)})

	if after := r.records(t)["uid-pod-1"].Name; after != before {
		t.Errorf("the record moved from %s to %s, want the one name of the one pod", before, after)
	}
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
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running")
	r.start(t)
	r.await(t, "the first pod's record", map[string]map[string]string{"uid-pod-1": issueRecord("uid-pod-1", "high", issue.Key)})

	// The informer sees the pod of the Sandbox's name come back with another UID: the old pod's
	// record goes, and the new pod's is written.
	r.putPod(name, "uid-pod-2", "uid-sandbox-1", "Running")
	r.await(t, "the replacing pod's record alone", map[string]map[string]string{"uid-pod-2": issueRecord("uid-pod-2", "high", issue.Key)})

	// A new Sandbox of the same name: the pod that stands is the old Sandbox's, so it is no caller.
	r.api.replace(name, "uid-sandbox-2", markedSandbox(name, "uid-sandbox-2", issue.Key, "", ""))
	r.await(t, "no record while the pod belongs to a replaced Sandbox", map[string]map[string]string{})

	r.deletePod(name)
	r.putPod(name, "uid-pod-3", "uid-sandbox-2", "Running")
	r.await(t, "the new Sandbox's pod's record", map[string]map[string]string{"uid-pod-3": issueRecord("uid-pod-3", "high", issue.Key)})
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
	r.putPod(goneName, "uid-pod-208", "uid-sandbox-208", "Running")
	r.putPod(doneName, "uid-pod-209", "uid-sandbox-209", "Running")
	r.start(t)
	r.await(t, "both pods' records", map[string]map[string]string{
		"uid-pod-208": issueRecord("uid-pod-208", "high", gone.Key),
		"uid-pod-209": issueRecord("uid-pod-209", "normal", done.Key),
	})
	r.deletePod(goneName)
	r.await(t, "the deleted pod's record to go", map[string]map[string]string{
		"uid-pod-209": issueRecord("uid-pod-209", "normal", done.Key)})
	r.putPod(doneName, "uid-pod-209", "uid-sandbox-209", "Succeeded")
	r.await(t, "the finished pod's record to go", map[string]map[string]string{})
}

func TestTheFirstPassDeletesItsProjectsOrphanFixesAWrongRecordAndLeavesAnotherProjects(t *testing.T) {
	t.Parallel()
	issue := p0Record("LEGION-208", record.P0)
	name := issueSandboxNamed(t, issue.Key)
	labels := func(project string) map[string]string {
		return map[string]string{"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": project}
	}
	orphan := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: callerrecord.Name("legion", callerIssuer, "uid-pod-gone"),
		Namespace: callersNamespace, Labels: labels("legion")}, Data: issueRecord("uid-pod-gone", "high", "LEGION-7")}
	wrong := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: callerrecord.Name("legion", callerIssuer, "uid-pod-1"),
		Namespace: callersNamespace, Labels: labels("legion")}, Data: issueRecord("uid-pod-1", "normal", issue.Key)}
	theirs := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: callerrecord.Name("other", callerIssuer, "uid-pod-other"),
		Namespace: callersNamespace, Labels: labels("other")}, Data: issueRecord("uid-pod-other", "high", "OTHER-1")}
	r := newCallerRig(t, []*corev1.ConfigMap{orphan, wrong, theirs}, markedSandbox(name, "uid-sandbox-1", issue.Key, "", ""))
	seedMarkRecord(t, r.pool, issue)
	r.putPod(name, "uid-pod-1", "uid-sandbox-1", "Running")
	r.start(t)
	r.await(t, "the first pass to repair the project's records", map[string]map[string]string{
		"uid-pod-1":     issueRecord("uid-pod-1", "high", issue.Key),
		"uid-pod-other": issueRecord("uid-pod-other", "high", "OTHER-1"),
	})
	if held := r.records(t)["uid-pod-other"]; held.Name != theirs.Name || !maps.Equal(held.Labels, theirs.Labels) {
		t.Errorf("another project's record is %s with labels %v, want it as it stood", held.Name, held.Labels)
	}
}

func TestWithNoCallerRecordsBlockTheDaemonReachesNoRecordsCluster(t *testing.T) {
	t.Parallel()
	r := newCallerRig(t, nil)
	var asked []config.CallerRecordsConfig
	client := func(block config.CallerRecordsConfig) (kubernetes.Interface, error) {
		asked = append(asked, block)
		return r.kube, nil
	}
	cfg := config.Config{Project: "LEGION", Runtime: config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{}}}
	keeper, err := callerRecordsOf(cfg, r.rt, r.st, client, quietLogger())
	if err != nil || keeper != nil || len(asked) != 0 {
		t.Fatalf("with no caller_records block: keeper %v, error %v, %d clients made; want no keeper and no client", keeper, err, len(asked))
	}

	block := config.CallerRecordsConfig{Namespace: callersNamespace, Issuer: callerIssuer}
	cfg.Runtime.Kubernetes.CallerRecords = &block
	if _, err := callerRecordsOf(cfg, fake.NewRuntime(), r.st, client, quietLogger()); err == nil || len(asked) != 0 {
		t.Fatalf("with a block and a runtime that tells no caller: error %v, %d clients made; want an error before any client", err, len(asked))
	}
	keeper, err = callerRecordsOf(cfg, r.rt, r.st, client, quietLogger())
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
	testwait.Eventually(t, "the configured keeper to list the project's records in the block's namespace", func() bool {
		for _, action := range r.kube.Actions() {
			if action.GetVerb() == "list" && action.GetNamespace() == callersNamespace {
				return true
			}
		}
		return false
	})
}
