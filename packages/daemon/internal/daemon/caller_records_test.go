package daemon

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/callerrecord"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	callerIssuer     = "https://container.googleapis.com/v1/projects/example/locations/example-1/clusters/example"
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

type callerRig struct {
	pool    *store.Pool
	st      *store.Store
	callers *listedCallers
	kube    *kubefake.Clientset
	w       *workflowRuntime
	since   time.Time
}

func newCallerRig(t *testing.T) *callerRig {
	t.Helper()
	since := time.Now().UTC().Truncate(time.Second)
	pool := isolatedOutboxPool(t)
	st, err := store.Open(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	log := quietLogger()
	w := &workflowRuntime{pool: pool, dispatchProject: "LEGION", projectID: "legion", log: log, bootRecord: 41, outboxSweep: time.Hour}
	w.records = projectRecords{Store: record.NewStore(), project: "LEGION", wake: w.wakeOutbox, log: log}
	return &callerRig{pool: pool, st: st, callers: &listedCallers{}, kube: kubefake.NewSimpleClientset(deployedRecord()), w: w, since: since}
}

// listedCallers is a runtime.CallerSource whose callers the test puts, as a runtime lists the
// callers that run now and wakes the keeper when they change.
type listedCallers struct {
	mu      sync.Mutex
	callers []runtime.Caller
	wake    func()
}

func (l *listedCallers) Callers(context.Context) ([]runtime.Caller, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.callers), nil
}

func (l *listedCallers) WatchCallers(wake func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.wake = wake
}

func (l *listedCallers) put(c runtime.Caller) {
	l.mu.Lock()
	l.callers = append(l.callers, c)
	wake := l.wake
	l.mu.Unlock()
	if wake != nil {
		wake()
	}
}

func (r *callerRig) startLane(t *testing.T) {
	t.Helper()
	writer, err := callerrecord.NewWriter(r.kube, "legion")
	if err != nil {
		t.Fatal(err)
	}
	keeper, err := callerrecord.New(callerrecord.Options{Writer: writer, Source: r.callers, Issuer: callerIssuer, Classes: r.st, Log: r.w.log, Every: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.w.startGatewayClassLane(t.Context(), keeper); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.w.stopGatewayClassLane)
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

func (r *callerRig) standAt(t *testing.T, issue record.Issue) {
	t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.w.records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase})
	}); err != nil {
		t.Fatal(err)
	}
}

// classRecord is the issue's record at priority, as the gateway-class rows read it.
func classRecord(key string, priority record.Priority) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: key, Title: "Class", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", Priority: priority}
}

// seedClassRecord writes the issue's record and takes out the gateway-class row its first write
// queued, so the test's own change is the one the lane runs.
func seedClassRecord(t *testing.T, pool *store.Pool, issue record.Issue) {
	t.Helper()
	putOutboxIssue(t, pool, record.NewStore(), issue)
	if _, err := pool.Exec(context.Background(), `delete from outbox where kind = $1`, string(record.OutboxKindGatewayClass)); err != nil {
		t.Fatalf("take out the row the record's first write queued: %v", err)
	}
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

func TestEachRunningCallerIsListedWithItsIssuesClassAndTheControllerIsHighWithNoIssue(t *testing.T) {
	t.Parallel()
	p0, p2, child := classRecord("LEGION-208", record.P0), classRecord("LEGION-209", record.P2), classRecord("LEGION-210", record.P2)
	child.Resolved = record.Resolved{Priority: record.P0, From: "LEGION-208", Known: true}
	r := newCallerRig(t)
	for _, issue := range []record.Issue{p0, p2, child} {
		seedClassRecord(t, r.pool, issue)
	}
	r.startLane(t)
	r.await(t, "the first pass to write an empty list while no caller runs")
	for _, issue := range []record.Issue{p0, p2, child} {
		r.callers.put(runtime.Caller{UID: "uid-actor-" + issue.Key, Issue: issue.Key})
	}
	r.callers.put(runtime.Caller{UID: "uid-actor-controller", Controller: true})
	r.await(t, "an entry for each running caller: P0 high, P2 normal, a P2 child of a P0 parent high, the controller high with no issue",
		callerEntry{"uid-actor-LEGION-208", "high", "LEGION-208"},
		callerEntry{"uid-actor-LEGION-209", "normal", "LEGION-209"},
		callerEntry{"uid-actor-LEGION-210", "high", "LEGION-210"},
		callerEntry{"uid-actor-controller", "high", ""},
	)

	p2.Priority = record.P0
	r.standAt(t, p2)
	r.await(t, "LEGION-209's move to P0, through its gateway-class row, to make the same caller's entry high",
		callerEntry{"uid-actor-LEGION-208", "high", "LEGION-208"},
		callerEntry{"uid-actor-LEGION-209", "high", "LEGION-209"},
		callerEntry{"uid-actor-LEGION-210", "high", "LEGION-210"},
		callerEntry{"uid-actor-controller", "high", ""},
	)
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
	cfg := config.Config{Project: "LEGION", Runtime: actorsRuntime()}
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
	want := callersJSON(callerEntry{"uid-pod-controller", "high", ""})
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
			Runtime:       actorsRuntime(),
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
