package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/callerrecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	callerIssuer     = "https://container.googleapis.com/v1/projects/example/locations/example-1/clusters/example"
	actorIssuer      = "https://issuer.legion.example"
	callersNamespace = "model-gateway-callers"
	callersName      = "legion-callers"
)

func recordLabels() map[string]string {
	return map[string]string{"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": "legion"}
}

func deployedRecord() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: callersName, Namespace: callersNamespace, Labels: recordLabels()},
		Data:       map[string]string{"callers": "[]"},
	}
}

type callerEntry struct{ uid, class, issue string }

func callersJSON(issuer string, entries ...callerEntry) string {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b callerEntry) int { return strings.Compare(a.uid, b.uid) })
	objects := make([]string, 0, len(sorted))
	for _, e := range sorted {
		object := `{"issuer":"` + issuer + `","uid":"` + e.uid + `","class":"` + e.class + `"`
		if e.issue != "" {
			object += `,"issue":"` + e.issue + `"`
		}
		objects = append(objects, object+"}")
	}
	return "[" + strings.Join(objects, ",") + "]"
}

func recordProblems(held []corev1.ConfigMap, issuer string, want []callerEntry, since time.Time) []string {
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
	if callers, wanted := found.Data["callers"], callersJSON(issuer, want...); callers != wanted {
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

type callerRig struct {
	pool   *store.Pool
	st     *store.Store
	api    *markAPI
	rt     *sandbox.Runtime
	kube   *kubefake.Clientset
	w      *workflowRuntime
	since  time.Time
	issuer string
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
	rt, err := sandbox.New(ctx, sandboxRESTConfig(api.url), issueSandboxOptions(t, rows.st, log))
	if err != nil {
		t.Fatal(err)
	}
	w := &workflowRuntime{pool: rows.pool, dispatchProject: "LEGION", projectID: "legion", log: log, bootRecord: 41, outboxSweep: time.Hour}
	w.records = projectRecords{Store: record.NewStore(), project: "LEGION", wake: w.wakeOutbox, log: log}
	return &callerRig{pool: rows.pool, st: rows.st, api: api, rt: rt, kube: kubefake.NewSimpleClientset(deployedRecord()), w: w, since: since, issuer: callerIssuer}
}

func (r *callerRig) startLane(t *testing.T, marks runtime.GatewayClassWriter) {
	t.Helper()
	writer, err := callerrecord.NewWriter(r.kube, "legion")
	if err != nil {
		t.Fatal(err)
	}
	keeper, err := callerrecord.New(callerrecord.Options{Writer: writer, Source: r.rt, Issuer: callerIssuer, Classes: r.st, Log: r.w.log, Every: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.w.startGatewayClassLane(t.Context(), marks, keeper); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.w.stopGatewayClassMarks)
	testwait.Eventually(t, "the keeper's first read of the record", func() bool { return r.reads() >= 1 })
}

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

func (r *callerRig) held(t *testing.T) []corev1.ConfigMap {
	t.Helper()
	object, err := r.kube.Tracker().List(corev1.SchemeGroupVersion.WithResource("configmaps"),
		corev1.SchemeGroupVersion.WithKind("ConfigMap"), "")
	if err != nil {
		t.Fatal(err)
	}
	return object.(*corev1.ConfigMapList).Items
}

func (r *callerRig) await(t *testing.T, what string, want ...callerEntry) {
	t.Helper()
	r.awaitBy(t, func(holds func() bool) { testwait.Eventually(t, what, holds) }, want)
}

func (r *callerRig) awaitWithin(t *testing.T, what string, bound time.Duration, want ...callerEntry) {
	t.Helper()
	r.awaitBy(t, func(holds func() bool) { testwait.WithinPolling(t, bound, testwait.Poll, what, holds) }, want)
}

func (r *callerRig) awaitBy(t *testing.T, wait func(holds func() bool), want []callerEntry) {
	t.Helper()
	var problems []string
	defer func() {
		if t.Failed() {
			t.Logf("the record's differences at the last look: %q", problems)
		}
	}()
	wait(func() bool {
		problems = recordProblems(r.held(t), r.issuer, want, r.since)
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

func plainPodSpec() map[string]any {
	return map[string]any{"containers": []any{map[string]any{"name": "launcher", "image": "ghcr.io/example/worker"}}}
}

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

func TestTheRecordAssertionFailsOnAWrongProjectLabelAnExtraOrDuplicateEntryAndNoWrittenAt(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, time.January, 2, 3, 0, 0, 0, time.UTC)
	want := []callerEntry{{"uid-pod-1", "high", "LEGION-208"}, {"uid-pod-controller", "high", ""}}
	const callers = `[{"issuer":"` + callerIssuer + `","uid":"uid-pod-1","class":"high","issue":"LEGION-208"},` +
		`{"issuer":"` + callerIssuer + `","uid":"uid-pod-controller","class":"high"}]`
	if got := callersJSON(callerIssuer, want[1], want[0]); got != callers {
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
	if problems := recordProblems(written(nil), callerIssuer, want, since); len(problems) != 0 {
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
		if problems := recordProblems(tc.held, callerIssuer, want, since); len(problems) == 0 {
			t.Errorf("%s gives no difference, want the assertion to fail", tc.name)
		}
	}
	if problems := recordProblems(written(nil), actorIssuer, want, since); len(problems) == 0 {
		t.Errorf("the record read for the issuer %s gives no difference, want the assertion to fail: its entries name %s", actorIssuer, callerIssuer)
	}
}

func TestEachRunningPodIsListedWithItsIssuesClassAndTheControllerIsHighWithNoIssue(t *testing.T) {
	t.Parallel()
	for name, withMarks := range map[string]bool{"beside the Sandbox mark": true, "with no mark writer": false} {
		t.Run(name, func(t *testing.T) {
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
			if withMarks {
				r.startLane(t, r.rt)
			} else {
				r.startLane(t, nil)
			}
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

			p2.Priority = record.P0
			r.standAt(t, p2)
			r.await(t, "LEGION-209's move to P0, through its gateway-class row, to make the same pod's entry high",
				callerEntry{"uid-pod-LEGION-208", "high", "LEGION-208"},
				callerEntry{"uid-pod-LEGION-209", "high", "LEGION-209"},
				callerEntry{"uid-pod-LEGION-210", "high", "LEGION-210"},
				callerEntry{"uid-pod-controller", "high", ""},
			)
			if label, counter := r.api.templateMark(names[p2.Key]); !withMarks && (label != "" || counter != "") {
				t.Errorf("the Sandbox's template carries the mark %q (counter %q), want none: the lane has no mark writer", label, counter)
			}
		})
	}
}

// Under runtime actors, the keeper that the daemon's own wiring makes over the real actor runtime and
// the real store lists each actor whose owner record holds its UID, named by the actor issuer of
// caller_records and that UID: a P0 issue's actor high, a P2 issue's normal, the actor of a P2 child
// of a P0 parent high, and the controller's actor high with no issue. A record reserved with no UID
// and a record whose delete the daemon intends list nothing. An issue's move to P0 makes the same
// actor's entry high, and its move back to P2 makes it normal again, each through the issue's
// gateway-class row, within half the keeper's own period, so neither move waits for the keeper's next
// periodic pass.
func TestUnderTheActorRuntimeEachBoundActorIsListedWithItsIssuesClassAndTheActorIssuer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p0, p2, child := p0Record("LEGION-208", record.P0), p0Record("LEGION-209", record.P2), p0Record("LEGION-210", record.P2)
	child.Resolved = record.Resolved{Priority: record.P0, From: "LEGION-208", Known: true}
	unbound, deleting := p0Record("LEGION-211", record.P0), p0Record("LEGION-212", record.P0)
	r := newCallerRig(t)
	r.issuer = actorIssuer
	for _, issue := range []record.Issue{p0, p2, child, unbound, deleting} {
		seedMarkRecord(t, r.pool, issue)
	}
	owners := actorOwners{st: r.st, project: "LEGION"}
	atespace, err := actors.Atespace("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	reserve := func(kind actors.OwnerKind, key, name, uid string) actors.Owner {
		t.Helper()
		reserved, _, err := owners.Reserve(ctx, actors.Owner{Atespace: atespace, Name: name, RequestID: uuid.NewString(),
			Kind: kind, Key: key, Template: "legion-issue"})
		if err != nil {
			t.Fatalf("reserve the actor %s of %s: %v", name, key, err)
		}
		if uid == "" {
			return reserved
		}
		bound, err := owners.Bind(ctx, atespace, name, uid)
		if err != nil {
			t.Fatalf("bind the actor %s of %s to %s: %v", name, key, uid, err)
		}
		return bound
	}
	reserve(actors.OwnerIssue, p0.Key, "legion-208-aaaaaaaa", "uid-actor-LEGION-208")
	reserve(actors.OwnerIssue, p2.Key, "legion-209-bbbbbbbb", "uid-actor-LEGION-209")
	reserve(actors.OwnerIssue, child.Key, "legion-210-cccccccc", "uid-actor-LEGION-210")
	reserve(actors.OwnerController, "LEGION", "legion-controller-dddddddd", "uid-actor-controller")
	reserve(actors.OwnerIssue, unbound.Key, "legion-211-eeeeeeee", "")
	meant := reserve(actors.OwnerIssue, deleting.Key, "legion-212-ffffffff", "uid-actor-LEGION-212")
	if _, err := owners.MarkDeleting(ctx, meant.UID, meant.Revision, actors.DeleteCleanup); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{Project: "LEGION", Bind: "127.0.0.1", WorkerStreamPort: 13375, WorkerStopTimeout: 45 * time.Second,
		Runtime:       config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()},
		CallerRecords: &config.CallerRecordsConfig{Issuer: actorIssuer}}
	reads, err := readActors(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := prepareActors(cfg, overrides{}, reads, quietLogger(), &plan{project: "legion"}).runtime(substrate.New(nil), r.st, nil)
	if err != nil {
		t.Fatal(err)
	}
	keeper, err := callerRecordsOf(cfg, rt, r.st, r.kube, r.w.log)
	if err != nil || keeper == nil {
		t.Fatalf("callerRecordsOf the actor runtime = keeper %v, error %v; want a keeper", keeper, err)
	}
	if err := r.w.startGatewayClassLane(ctx, nil, keeper); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.w.stopGatewayClassMarks)
	r.await(t, "an entry for each bound actor that is not being deleted: P0 high, P2 normal, a P2 child of a P0 parent high, the controller high with no issue",
		callerEntry{"uid-actor-LEGION-208", "high", "LEGION-208"},
		callerEntry{"uid-actor-LEGION-209", "normal", "LEGION-209"},
		callerEntry{"uid-actor-LEGION-210", "high", "LEGION-210"},
		callerEntry{"uid-actor-controller", "high", ""},
	)

	p2.Priority = record.P0
	r.standAt(t, p2)
	r.awaitWithin(t, "LEGION-209's move to P0, through its gateway-class row, to make the same actor's entry high", callerrecord.DefaultEvery/2,
		callerEntry{"uid-actor-LEGION-208", "high", "LEGION-208"},
		callerEntry{"uid-actor-LEGION-209", "high", "LEGION-209"},
		callerEntry{"uid-actor-LEGION-210", "high", "LEGION-210"},
		callerEntry{"uid-actor-controller", "high", ""},
	)

	p2.Priority = record.P2
	r.standAt(t, p2)
	r.awaitWithin(t, "LEGION-209's move back to P2, through its gateway-class row, to make the same actor's entry normal", callerrecord.DefaultEvery/2,
		callerEntry{"uid-actor-LEGION-208", "high", "LEGION-208"},
		callerEntry{"uid-actor-LEGION-209", "normal", "LEGION-209"},
		callerEntry{"uid-actor-LEGION-210", "high", "LEGION-210"},
		callerEntry{"uid-actor-controller", "high", ""},
	)
}

// callerRecordsClient makes the record's client for an actors daemon, as for a kubernetes daemon: the
// actor runtime tells the daemon its callers. The control is the same block under runtime tmux,
// which tells the daemon no caller and is refused.
func TestCallerRecordsClientTakesAnActorsDaemonAndRefusesATmuxDaemon(t *testing.T) {
	t.Parallel()
	kubeconfig := callerRecordsKubeconfig(t, unreachableCluster, "    token: kube-test-token\n")
	cfg := config.Config{
		Project:       "LEGION",
		Runtime:       config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()},
		CallerRecords: &config.CallerRecordsConfig{Issuer: actorIssuer, Kubeconfig: kubeconfig},
	}
	if kube, err := callerRecordsClient(cfg); kube == nil || err != nil {
		t.Errorf("callerRecordsClient of an actors daemon = a client %t, error %v; want a client and no error", kube != nil, err)
	}
	cfg.Runtime = config.Runtime{Name: "tmux", Tmux: &config.Tmux{}}
	const want = "caller_records is set, but the runtime tmux tells the daemon no caller a record can list"
	if kube, err := callerRecordsClient(cfg); kube != nil || err == nil || err.Error() != want {
		t.Errorf("control: callerRecordsClient of a tmux daemon = a client %t, error %v; want no client and the refusal %q", kube != nil, err, want)
	}
}

// The daemon tells the actor runtime the issuer of caller_records, so the runtime can warn at the
// hello of an actor whose token names another issuer. The control is the same file with no
// caller_records block, which tells the runtime no issuer.
func TestTheActorRuntimeIsToldTheCallerRecordsIssuer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		block *config.CallerRecordsConfig
		want  string
	}{
		"with caller_records":             {&config.CallerRecordsConfig{Issuer: actorIssuer}, actorIssuer},
		"control: with no caller_records": {nil, ""},
	} {
		cfg := config.Config{Project: "LEGION", Bind: "127.0.0.1", WorkerStreamPort: 13375, WorkerStopTimeout: 45 * time.Second,
			Runtime: config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()}, CallerRecords: tc.block}
		reads, err := readActors(cfg)
		if err != nil {
			t.Fatal(err)
		}
		opts := prepareActors(cfg, overrides{}, reads, quietLogger(), &plan{project: "legion"}).options(substrate.New(nil), nil, nil)
		if opts.CallerIssuer != tc.want {
			t.Errorf("%s: the actor runtime's caller issuer = %q, want %q", name, opts.CallerIssuer, tc.want)
		}
	}
}

type callerSourceRuntime struct{ *fake.Runtime }

func (callerSourceRuntime) Callers(context.Context) ([]runtime.Caller, error) {
	return []runtime.Caller{{UID: "uid-pod-controller", Controller: true}}, nil
}
func (callerSourceRuntime) WatchCallers(func()) {}

type noClasses struct{}

func (noClasses) GatewayClassesOf(context.Context, string, []string) (map[string]runtime.GatewayClass, error) {
	return nil, nil
}

func TestCallerRecordsOfMakesAKeeperOnlyForTheBlockAndACallerSourceAndWritesTheBlocksIssuer(t *testing.T) {
	t.Parallel()
	kube := kubefake.NewSimpleClientset(deployedRecord())
	source := callerSourceRuntime{fake.NewRuntime()}
	cfg := config.Config{Project: "LEGION", Runtime: config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{}}}
	keeper, err := callerRecordsOf(cfg, source, noClasses{}, kube, quietLogger())
	if err != nil || keeper != nil {
		t.Fatalf("with no caller_records block: keeper %v, error %v; want no keeper", keeper, err)
	}

	cfg.CallerRecords = &config.CallerRecordsConfig{Issuer: callerIssuer}
	if _, err := callerRecordsOf(cfg, fake.NewRuntime(), noClasses{}, kube, quietLogger()); err == nil {
		t.Fatal("with a block and a runtime that tells no caller: no error, want a refusal")
	}
	keeper, err = callerRecordsOf(cfg, source, noClasses{}, kube, quietLogger())
	if err != nil || keeper == nil {
		t.Fatalf("with the block: keeper %v, error %v; want a keeper", keeper, err)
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
	want := callersJSON(callerIssuer, callerEntry{"uid-pod-controller", "high", ""})
	testwait.Eventually(t, "the keeper to write the controller's entry of the block's issuer in model-gateway-callers/legion-callers", func() bool {
		for _, action := range kube.Actions() {
			update, ok := action.(k8stesting.UpdateAction)
			if !ok || update.GetVerb() != "update" || update.GetNamespace() != callersNamespace {
				continue
			}
			if cm, ok := update.GetObject().(*corev1.ConfigMap); ok && cm.Name == callersName && cm.Data["callers"] == want {
				return true
			}
		}
		return false
	})
}

func TestTheConfigCheckRefusesTheCallerRecordsBlockUnderTmux(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	if _, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), thisHost(), ""); err != nil {
		t.Fatalf("legion config check of the tmux file with no caller_records block answered %v, want a pass", err)
	}
	cfg.CallerRecords = &config.CallerRecordsConfig{Issuer: callerIssuer}
	const want = "caller_records is set, but the runtime tmux tells the daemon no caller"
	if _, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), thisHost(), ""); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("legion config check of the tmux file with a caller_records block answered %v, want the refusal %q", err, want)
	}
}

// testAuthProvider is an auth-provider that the test registers with client-go, so that client-go
// itself makes a client of a kubeconfig whose user names it: only callerRecordsClient's own
// refusal can refuse that user.
const testAuthProvider = "legion-caller-records-test"

var registerTestAuthProvider = sync.OnceValue(func() error {
	return rest.RegisterAuthProviderPlugin(testAuthProvider, func(string, map[string]string, rest.AuthProviderConfigPersister) (rest.AuthProvider, error) {
		return testAuthProviderPlugin{}, nil
	})
})

type testAuthProviderPlugin struct{}

func (testAuthProviderPlugin) WrapTransport(rt http.RoundTripper) http.RoundTripper { return rt }
func (testAuthProviderPlugin) Login() error                                         { return nil }

// unreachableCluster is the lines of a kubeconfig cluster whose https server no request reaches.
const unreachableCluster = "    server: https://127.0.0.1:1\n"

// unreachableHTTPCluster is the lines of a kubeconfig cluster whose http server no request
// reaches. For an http server, client-go leaves the user's exec and auth-provider blocks and its
// credentials out of the rest.Config, and makes a client that sends no credentials.
const unreachableHTTPCluster = "    server: http://127.0.0.1:1\n"

// callerRecordsKubeconfig writes a kubeconfig whose one cluster has the lines cluster, indented
// under `cluster:`, and whose one user has the lines user, indented under `user:`, and returns its
// path. The path has a directory named command-tests, so a test that requires a refusal not to say
// "command" must read the refusal after the path, as it would under TMPDIR=/tmp/command-tests.
func callerRecordsKubeconfig(t *testing.T, cluster, user string) string {
	t.Helper()
	body := "apiVersion: v1\nkind: Config\n" +
		"clusters:\n- name: test\n  cluster:\n" + cluster +
		"users:\n- name: test\n  user:\n" + user +
		"contexts:\n- name: test\n  context:\n    cluster: test\n    user: test\n" +
		"current-context: test\n"
	dir := filepath.Join(t.TempDir(), "command-tests")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("make the kubeconfig's directory: %v", err)
	}
	path := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write the kubeconfig: %v", err)
	}
	return path
}

// TestCallerRecordsClientRefusesAnExecUserAndAnAuthProviderUserAndTakesATokenUser refuses each
// user for an https and for an http server. For the http server, client-go itself makes a client of
// both users, so only a refusal that reads the user from the kubeconfig file refuses them.
func TestCallerRecordsClientRefusesAnExecUserAndAnAuthProviderUserAndTakesATokenUser(t *testing.T) {
	t.Parallel()
	if err := registerTestAuthProvider(); err != nil {
		t.Fatalf("register the auth-provider %s: %v", testAuthProvider, err)
	}
	clientOf := func(kubeconfig string) (kubernetes.Interface, error) {
		return callerRecordsClient(config.Config{
			Project:       "LEGION",
			Runtime:       config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{}},
			CallerRecords: &config.CallerRecordsConfig{Issuer: callerIssuer, Kubeconfig: kubeconfig},
		})
	}
	command := filepath.Join(t.TempDir(), "credential")
	// The auth-provider refusal must give the auth-provider reason, not the exec user's reason about
	// a credential command, so its explanation after the kubeconfig path must not say "command".
	for _, refused := range []struct{ name, user, says, because, never string }{
		{"exec", "    exec:\n" +
			"      apiVersion: client.authentication.k8s.io/v1\n" +
			"      command: " + strconv.Quote(command) + "\n" +
			"      interactiveMode: Never\n", "its user is an exec user",
			"client-go does not end that command when a request ends", ""},
		{"auth-provider", "    auth-provider:\n      name: " + testAuthProvider + "\n", "its user is an auth-provider user (" + testAuthProvider + ")",
			"client-go does not make an auth-provider plugin end its work when a request ends", "command"},
	} {
		for _, server := range []struct{ scheme, cluster string }{{"https", unreachableCluster}, {"http", unreachableHTTPCluster}} {
			kubeconfig := callerRecordsKubeconfig(t, server.cluster, refused.user)
			kube, err := clientOf(kubeconfig)
			head := "caller_records.kubeconfig " + kubeconfig + ": "
			explanation, named := "", false
			if err != nil {
				explanation, named = strings.CutPrefix(err.Error(), head)
			}
			if kube != nil || !named || !strings.HasPrefix(explanation, refused.says) || !strings.Contains(explanation, refused.because) ||
				(refused.never != "" && strings.Contains(explanation, refused.never)) {
				t.Errorf("callerRecordsClient of a kubeconfig whose %s server has a user with an %s block = a client %t, error %v; "+
					"want no client and a refusal that starts %q, then says %q and does not say %q",
					server.scheme, refused.name, kube != nil, err, head+refused.says, refused.because, refused.never)
			}
		}
	}

	kube, err := clientOf(callerRecordsKubeconfig(t, unreachableCluster, "    token: kube-test-token\n"))
	if kube == nil || err != nil {
		t.Errorf("callerRecordsClient of the same kubeconfig whose user has a token = a client %t, error %v; want a client and no error", kube != nil, err)
	}
}

type actorCallerMarks struct {
	*timedMarks
	callers runtime.CallerSource
}

func (m actorCallerMarks) Callers(ctx context.Context) ([]runtime.Caller, error) {
	return m.callers.Callers(ctx)
}

func (m actorCallerMarks) WatchCallers(wake func()) { m.callers.WatchCallers(wake) }

// A priority change that a fake Dispatch serves reaches an actor's entry of the caller record through
// the booted daemon's own intake. The intake records the issue with the record writer of
// internal/record, the writer queues the issue's gateway-class row, and that row wakes the keeper. The
// record's callers come from the real actor runtime over the daemon's store, and each actor's owner
// record is reserved and bound once the intake has recorded its issue. An issue at P2 becomes P0 in
// Dispatch, and its actor's entry turns high. The parent of a P2 child becomes P0, Dispatch gives the
// child P0 from it, and the child's actor's entry turns high. The issue goes back to P2, and its
// actor's entry turns normal. Each entry must change within half the keeper's own period, after a
// gateway-class row of its issue that was queued after the Dispatch event, and within markBound of
// that row.
func TestADispatchPriorityChangeReachesAnActorsCallerRecordEntryThroughTheIntake(t *testing.T) {
	t.Parallel()
	r := newMarkBoot(t)
	r.board.rootWorkflows = true
	project := r.cfg.Project
	issue, parent, child := project+"-1", project+"-7", project+"-13"
	records, cluster := newRecordServer(t, strings.ToLower(project)+"-callers")
	r.cfg.CallerRecords = &config.CallerRecordsConfig{Issuer: actorIssuer,
		Kubeconfig: callerRecordsKubeconfig(t, cluster, "    token: caller-records-test-token\n")}
	actorsCfg := config.Config{Project: project, Bind: "127.0.0.1", WorkerStreamPort: 13376, WorkerStopTimeout: 45 * time.Second,
		Runtime: config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()}, CallerRecords: r.cfg.CallerRecords}
	reads, err := readActors(actorsCfg)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := prepareActors(actorsCfg, overrides{}, reads, quietLogger(), &plan{project: r.project}).runtime(substrate.New(nil), r.st, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.o.runtime = fakeRuntime(actorCallerMarks{timedMarks: r.rt, callers: rt}, &built{}).runtime
	r.boot()

	owners := actorOwners{st: r.st, project: project}
	atespace, err := actors.Atespace(project)
	if err != nil {
		t.Fatal(err)
	}
	bindActor := func(key string) {
		t.Helper()
		name := strings.ToLower(key) + "-aaaaaaaa"
		if _, _, err := owners.Reserve(context.Background(), actors.Owner{Atespace: atespace, Name: name, RequestID: uuid.NewString(),
			Kind: actors.OwnerIssue, Key: key, Template: "legion-issue"}); err != nil {
			t.Fatalf("reserve the actor of %s: %v", key, err)
		}
		if _, err := owners.Bind(context.Background(), atespace, name, "uid-actor-"+key); err != nil {
			t.Fatalf("bind the actor of %s: %v", key, err)
		}
	}
	await := func(what, key string, since time.Time, class string) {
		t.Helper()
		uid := "uid-actor-" + key
		var last string
		defer func() {
			if t.Failed() {
				t.Logf("the record's last callers: %s", last)
			}
		}()
		var seenAt time.Time
		testwait.WithinPolling(t, callerrecord.DefaultEvery/2, testwait.Poll, what, func() bool {
			_, _, updates, _ := records.seen()
			if len(updates) == 0 {
				return false
			}
			last = updates[len(updates)-1].Data["callers"]
			var entries []struct{ Issuer, UID, Class, Issue string }
			if json.Unmarshal([]byte(last), &entries) != nil {
				return false
			}
			for _, entry := range entries {
				if entry.UID == uid && entry.Issuer == actorIssuer && entry.Class == class && entry.Issue == key {
					seenAt = time.Now()
					return true
				}
			}
			return false
		})
		queued := r.rowQueued(key, seenAt)
		if !queued.After(since) {
			t.Fatalf("%s: the last gateway-class row of %s before its entry turned %s was queued at %s, before the Dispatch event at %s", what, key, class, queued, since)
		}
		if took := seenAt.Sub(queued); took > markBound {
			t.Fatalf("%s: %s's entry turned %s %s after its gateway-class row, want within %s", what, key, class, took, markBound)
		}
	}

	r.handOver(issue, &liveDispatchPriority{own: new(2), resolved: new(2)})
	r.requireResolved(issue, "P2", "P2")
	bindActor(issue)
	since := time.Now()
	r.event(issue, 3, &liveDispatchPriority{own: new(0), resolved: new(0)}, "priority", "resolved_priority")
	r.requireResolved(issue, "P0", "P0")
	await(issue+"'s move to P0 in Dispatch to turn its actor's entry high", issue, since, "high")

	r.handOver(parent, &liveDispatchPriority{own: new(2), resolved: new(2)})
	r.board.place(child, "todo", parent, false)
	r.event(child, 2, &liveDispatchPriority{own: new(2), resolved: new(2), from: parent}, "status")
	r.waitRecorded(child)
	r.requireResolved(child, "P2", "P2")
	bindActor(child)
	since = time.Now()
	r.event(parent, 3, &liveDispatchPriority{own: new(0), resolved: new(0)}, "priority", "resolved_priority")
	r.event(child, 3, &liveDispatchPriority{own: new(2), resolved: new(0), from: parent}, "resolved_priority")
	r.requireResolved(child, "P2", "P0")
	await(child+"'s P0 from its parent "+parent+" to turn its actor's entry high", child, since, "high")

	since = time.Now()
	r.event(issue, 4, &liveDispatchPriority{own: new(2), resolved: new(2)}, "priority", "resolved_priority")
	r.requireResolved(issue, "P2", "P2")
	await(issue+"'s move back to P2 in Dispatch to turn its actor's entry normal", issue, since, "normal")
}
