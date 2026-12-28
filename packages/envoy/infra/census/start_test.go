package census

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/infra/internal/censusfixturetest"
	"github.com/sjawhar/envoy/natsholdwire"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/client-go/rest"
)

type advancingClock struct {
	clock.Clock
	fake *clocktest.Fake
}

func (c advancingClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.fake.Advance(d)
	return nil
}

type startWorld struct {
	fixture  *censusfixturetest.Fixture
	req      Request
	deps     dependencies
	hook     func(http.ResponseWriter, *http.Request) bool
	mu       sync.Mutex
	requests []string
	faults   []string
}

func newStartWorld(t *testing.T) *startWorld {
	t.Helper()
	fixture, err := censusfixturetest.New(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(fixture.Close)
	w := &startWorld{fixture: fixture}
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.requests = append(w.requests, r.Method+" "+r.URL.Path)
		w.mu.Unlock()
		if w.hook != nil && w.hook(out, r) {
			return
		}
		fixture.ServeHTTP(out, r)
	}))
	t.Cleanup(server.Close)
	client, err := kubernetes.NewForConfigAndClient(&rest.Config{Host: server.URL, QPS: -1}, fixture.Client())
	require.NoError(t, err)
	credential, err := GoogleReader(fixture.CredentialsFile, fixture.ReaderServiceAccount, fixture.BrokerAudience)
	require.NoError(t, err)
	fake := clocktest.New(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	fixture.SetClock(fake.Now)
	w.deps = dependencies{kube: client, http: fixture.Client(), clock: advancingClock{Clock: fake, fake: fake}, rule: fixtureRule()}
	w.req = Request{Kubeconfig: strings.Replace(fixture.Kubeconfig, fixture.BrokerURL, server.URL, 1), HubNamespace: "hub", CensusNamespace: "census", StatefulSetName: "hub", BrokerURL: server.URL, Credential: credential}
	fixture.SetLog(framed(fixtureBody(t)))
	return w
}
func (w *startWorld) fault(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.faults = append(w.faults, fmt.Sprintf(format, args...))
}
func (w *startWorld) decode(r *http.Request, into runtime.Object) bool {
	if err := censusfixturetest.DecodeObject(r, into); err != nil {
		w.fault("%s %s: %v", r.Method, r.URL.Path, err)
		return false
	}
	return true
}
func (w *startWorld) sent() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.requests)
}
func (w *startWorld) requireNoFaults(t *testing.T) {
	t.Helper()
	w.mu.Lock()
	faults := slices.Clone(w.faults)
	w.mu.Unlock()
	require.Empty(t, faults)
}
func (w *startWorld) run(t *testing.T) Result {
	t.Helper()
	result, err := start(t.Context(), w.req, w.deps)
	w.requireNoFaults(t)
	require.NoError(t, err)
	require.NoError(t, result.Validate())
	return result
}
func noReading(t *testing.T, result Result, code ReasonCode) {
	t.Helper()
	require.Nil(t, result.Reading)
	require.NotNil(t, result.NoReading)
	require.Equal(t, code, result.NoReading.Code)
}
func response(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func kubeStatus(w http.ResponseWriter, code int, reason string) {
	response(w, code, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: "Failure", Reason: metav1.StatusReason(reason), Code: int32(code)})
}
func layout(version string, data map[string]string) corev1.ConfigMap {
	return corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}, ObjectMeta: metav1.ObjectMeta{Name: "envoy-layout-step", Namespace: "hub", ResourceVersion: version}, Data: data}
}
func released(gen int64, age time.Duration) map[string]any {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	at := now.Add(-age).Format(time.RFC3339Nano)
	return map[string]any{"gen": gen, "phase": "released", "hold_id": "", "reason": "fixture", "updated_at": at, "updated_by": "fixture", "signed_at": at, "sig": "fixture", "now": now.Format(time.RFC3339Nano), "effective_phase": "released", "effective_reason": "", "effective_at": at}
}
func startBody(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(body)
}
func replaced(t *testing.T, text string, pairs ...string) string {
	t.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		require.Contains(t, text, pairs[i])
		text = strings.ReplaceAll(text, pairs[i], pairs[i+1])
	}
	return text
}
func censusRunPod(name, labelUID, jobName, ownerUID string) corev1.Pod {
	controller := true
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "census", UID: types.UID("pod-" + name),
			Labels:          map[string]string{"controller-uid": labelUID, "batch.kubernetes.io/controller-uid": labelUID, "job-name": jobName, "batch.kubernetes.io/job-name": jobName},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: jobName, UID: types.UID(ownerUID), Controller: &controller, BlockOwnerDeletion: &controller}},
		},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "census", Image: "fixture-census"}}},
		Status: corev1.PodStatus{Phase: corev1.PodSucceeded},
	}
}

func TestStartClaimsOneJobAndDeletesOnlyItsUID(t *testing.T) {
	t.Run("clones template and cleans owned UID", func(t *testing.T) {
		w := newStartWorld(t)
		w.req.HoldID = "own"
		var created batchv1.Job
		var deleted metav1.DeleteOptions
		w.hook = func(out http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs") {
				w.decode(r, &created)
			}
			if r.Method == http.MethodDelete {
				w.decode(r, &deleted)
			}
			return false
		}
		result := w.run(t)
		require.NotNil(t, result.Reading)
		require.Equal(t, "nats-census-read", created.Name)
		require.Equal(t, "nats-census", created.Labels["app"])
		require.Equal(t, "own", created.Annotations["envoy-infra.sjawhar.dev/census-hold-id"])
		require.EqualValues(t, 0, *created.Spec.BackoffLimit)
		require.EqualValues(t, 600, *created.Spec.ActiveDeadlineSeconds)
		require.Equal(t, "census-reader", created.Spec.Template.Spec.ServiceAccountName)
		require.Equal(t, "yes", created.Spec.Template.Labels["preserved"])
		require.Equal(t, []string{"literal-script"}, created.Spec.Template.Spec.Containers[0].Args)
		require.NotNil(t, deleted.Preconditions)
		require.EqualValues(t, "job-1", *deleted.Preconditions.UID)
		require.Equal(t, metav1.DeletePropagationForeground, *deleted.PropagationPolicy)
	})
	for _, row := range []struct {
		name, hold string
		want       map[string]string
	}{
		{"no caller hold drops the template's", "", map[string]string{"example.test/note": "kept"}},
		{"a caller hold replaces the template's", "own", map[string]string{"example.test/note": "kept", "envoy-infra.sjawhar.dev/census-hold-id": "own"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			w.req.HoldID = row.hold
			var created batchv1.Job
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs") {
					w.decode(r, &created)
				}
				if strings.HasSuffix(r.URL.Path, "/cronjobs/nats-census") {
					response(out, 200, batchv1.CronJob{
						TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "CronJob"}, ObjectMeta: metav1.ObjectMeta{Name: "nats-census", Namespace: "census"},
						Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{
							ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"example.test/note": "kept", "envoy-infra.sjawhar.dev/census-hold-id": "template"}},
							Spec:       batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "census", Image: "fixture-census"}}}}},
						}},
					})
					return true
				}
				return false
			}
			require.NotNil(t, w.run(t).Reading)
			require.Equal(t, row.want, created.Annotations)
		})
	}
	for _, condition := range []batchv1.JobConditionType{batchv1.JobComplete, batchv1.JobFailed} {
		for _, age := range []time.Duration{30 * time.Second, 3 * time.Minute} {
			t.Run(fmt.Sprintf("abandoned %s age %s", condition, age), func(t *testing.T) {
				w := newStartWorld(t)
				first := w.deps.clock.Now()
				w.fixture.AddJob(batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-read", UID: "stale", Labels: map[string]string{"app": "nats-census"}}}, condition, first.Add(-age))
				var deletedAt time.Time
				var options metav1.DeleteOptions
				w.hook = func(out http.ResponseWriter, r *http.Request) bool {
					if deletedAt.IsZero() && r.Method == http.MethodDelete {
						w.decode(r, &options)
						deletedAt = w.deps.clock.Now()
					}
					return false
				}
				require.NotNil(t, w.run(t).Reading)
				require.NotNil(t, options.Preconditions)
				require.EqualValues(t, "stale", *options.Preconditions.UID)
				require.Equal(t, metav1.DeletePropagationForeground, *options.PropagationPolicy)
				if age >= 2*time.Minute {
					require.Equal(t, first, deletedAt, "a Job ended more than two minutes ago is deleted at the first list")
				} else {
					require.GreaterOrEqual(t, deletedAt.Sub(first), 2*time.Minute-age, "deleted before two minutes after its condition")
					require.LessOrEqual(t, deletedAt.Sub(first), 2*time.Minute-age+time.Second, "not deleted within one poll of two minutes after its condition")
				}
			})
		}
	}
	for _, stage := range []string{"before create", "after create", "create conflict"} {
		t.Run(stage+" retakes safety observations", func(t *testing.T) {
			w := newStartWorld(t)
			lists, reads := 0, 0
			conflicted := false
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
					reads++
					version := "old"
					if conflicted || (stage == "before create" && lists > 0) || (stage == "after create" && lists > 1) {
						version = "current"
					}
					response(out, 200, layout(version, map[string]string{"step": "none"}))
					return true
				}
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs") {
					lists++
					if (stage == "before create" && lists == 1) || (stage == "after create" && lists == 2) {
						response(out, 200, batchv1.JobList{Items: []batchv1.Job{{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-scheduled", UID: "scheduled"}}}})
						return true
					}
				}
				if stage == "create conflict" && !conflicted && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs") {
					conflicted = true
					kubeStatus(out, 409, "AlreadyExists")
					return true
				}
				return false
			}
			require.NotNil(t, w.run(t).Reading)
			require.GreaterOrEqual(t, reads, 2)
		})
	}
	t.Run("scheduled run active after create releases the claim and creates again", func(t *testing.T) {
		w := newStartWorld(t)
		lists := 0
		var released []string
		w.hook = func(out http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs") {
				lists++
				if lists == 2 {
					response(out, 200, batchv1.JobList{Items: []batchv1.Job{{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-29000000", UID: "scheduled"}}}})
					return true
				}
			}
			if r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/jobs/nats-census-read") {
				var options metav1.DeleteOptions
				if w.decode(r, &options) && options.Preconditions != nil && options.Preconditions.UID != nil {
					released = append(released, string(*options.Preconditions.UID))
				}
			}
			return false
		}
		require.NotNil(t, w.run(t).Reading)
		require.Equal(t, []string{"job-1", "job-2"}, released, "the first claim must be released while the scheduled run is active, and the reading must come from a second claim")
	})
	t.Run("active job reaches overall bound", func(t *testing.T) {
		w := newStartWorld(t)
		w.hook = func(out http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs") {
				response(out, 200, batchv1.JobList{Items: []batchv1.Job{{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-read", UID: "running"}}}})
				return true
			}
			return false
		}
		result := w.run(t)
		noReading(t, result, ReasonRunningCensus)
		require.Contains(t, result.NoReading.Message, "nats-census-read")
		require.Zero(t, w.fixture.Effects().Jobs)
	})
	t.Run("cancellation never returns a reading", func(t *testing.T) {
		w := newStartWorld(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		result, err := start(ctx, w.req, w.deps)
		require.Nil(t, result.Reading)
		require.Error(t, err)
	})
}

func TestStartRefusesContradictoryNoUserIdentity(t *testing.T) {
	for _, row := range []struct {
		name, state, authorized, reason string
		read                            bool
	}{
		{"anonymous open", "open", "", "", true},
		{"authorized open misclassified as no-user", "open", "daemon/real", "", false},
		{"anonymous closed", "closed", "", "Client Closed", true},
		{"authorized closed misclassified as no-user", "closed", "daemon/real", "Client Closed", false},
		{"closed authentication failure without identity", "closed", "", "Authentication Failure", true},
		{"open authentication failure without identity", "open", "", "Authentication Failure", false},
		{"closed authentication failure with client-chosen identity", "closed", "arbitrary client-chosen name", "Authentication Failure", true},
		{"open authentication failure with client-chosen identity", "open", "arbitrary client-chosen name", "Authentication Failure", false},
		{"closed authentication timeout without identity", "closed", "", "Authentication Timeout", true},
		{"open authentication timeout without identity", "open", "", "Authentication Timeout", false},
		{"closed authentication timeout with client-chosen identity", "closed", "arbitrary client-chosen name", "Authentication Timeout", true},
		{"open authentication timeout with client-chosen identity", "open", "arbitrary client-chosen name", "Authentication Timeout", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			w.req.DropKinds = []string{"daemon"}
			connection := Connection{
				CID: "123", State: row.state, AuthorizedUser: row.authorized, Class: ClassNoUser,
				Lang: "go", Type: "client", Start: "2026-12-23T11:00:00Z", Reason: row.reason,
			}
			if row.state == "closed" {
				connection.Stop = "2026-12-23T11:59:59Z"
			}
			connections, err := json.Marshal([]Connection{connection})
			require.NoError(t, err)
			require.NoError(t, w.fixture.SetConnectionsJSON(connections))
			w.fixture.SetLog("")
			result := w.run(t)
			require.Equal(t, censusfixturetest.Effects{Jobs: 1, Mints: 2, HoldReads: 2, Deletes: 1}, w.fixture.Effects())
			if row.read {
				require.NotNil(t, result.Reading)
				require.Len(t, result.Reading.Servers, 1)
				require.Equal(t, []Connection{connection}, result.Reading.Servers[0].Connections)
				return
			}
			noReading(t, result, ReasonCensusOutput)
			for _, fact := range []string{"hub-2", "123", "inconsistent authorized identity"} {
				require.Contains(t, result.NoReading.Message, fact)
			}
		})
	}
}

func TestStartSelectsPodsByControllerUID(t *testing.T) {
	for _, row := range []struct {
		name string
		keys []string
		read bool
	}{
		{"current and legacy label", nil, true},
		{"current label alone", []string{"batch.kubernetes.io/controller-uid"}, true},
		{"legacy label alone, as before Kubernetes 1.27", []string{"controller-uid"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			if row.keys != nil {
				w.fixture.SetControllerUIDLabels(row.keys...)
			}
			result := w.run(t)
			if row.read {
				require.NotNil(t, result.Reading)
				require.Equal(t, "SERVER2", result.Reading.Servers[0].ID)
				return
			}
			noReading(t, result, ReasonCensusOutput)
			require.Equal(t, "no pod is controlled by the claimed census Job UID", result.NoReading.Message)
			for _, request := range w.sent() {
				require.NotContains(t, request, "/log")
			}
		})
	}
	for _, row := range []struct {
		name string
		pod  corev1.Pod
	}{
		{"another run's label on a pod this Job owns", censusRunPod("nats-census-read-old", "old", "nats-census-read", "job-1")},
		{"this Job's label on a pod another run owns", censusRunPod("nats-census-read-old", "job-1", "nats-census-read", "old")},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			w.fixture.AddPod(row.pod, framed(replaced(t, fixtureBody(t), `"id":"SERVER2"`, `"id":"OLDSERVER"`)))
			result := w.run(t)
			require.NotNil(t, result.Reading)
			require.Equal(t, "SERVER2", result.Reading.Servers[0].ID)
			require.NotContains(t, w.sent(), "GET /api/v1/namespaces/census/pods/"+row.pod.Name+"/log")
		})
	}
}

func TestStartRefusesAPodReplacedBeforeItsLogIsRead(t *testing.T) {
	for _, row := range []struct{ name, replacedAt string }{
		{"same pod throughout", ""},
		{"replaced after the pod list", "list"},
		{"replaced while its log is read", "log"},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			replacement := framed(replaced(t, fixtureBody(t), `"id":"SERVER2"`, `"id":"OLDSERVER"`))
			logs := 0
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if row.replacedAt == "list" && r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/census/pods" {
					w.fixture.ServeHTTP(out, r)
					w.fixture.ReplacePods("job-1", replacement)
					return true
				}
				if strings.HasSuffix(r.URL.Path, "/log") {
					logs++
					if row.replacedAt == "log" {
						w.fixture.ReplacePods("job-1", replacement)
					}
				}
				return false
			}
			result := w.run(t)
			require.Equal(t, 1, w.fixture.Effects().Deletes, "the starter deletes its own Job by its UID")
			if row.replacedAt == "" {
				require.NotNil(t, result.Reading)
				require.Equal(t, "SERVER2", result.Reading.Servers[0].ID)
				return
			}
			noReading(t, result, ReasonCensusOutput)
			require.Contains(t, result.NoReading.Message, "replaced")
			if row.replacedAt == "list" {
				require.Zero(t, logs, "the replacement's log is never read")
			}
		})
	}
}

func TestStartReadsAJobWhoseTemplateSetsATTL(t *testing.T) {
	for _, row := range []struct {
		name string
		ttl  *int32
	}{
		{"template without a TTL", nil},
		{"template TTL of 0", new(int32)},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			if row.ttl != nil {
				w.fixture.SetCronJobTTL(*row.ttl)
			}
			result := w.run(t)
			require.NotNil(t, result.Reading)
			require.Equal(t, "SERVER2", result.Reading.Servers[0].ID)
			require.Equal(t, 1, w.fixture.Effects().Deletes, "the starter deletes its own Job by its UID")
		})
	}
}

func TestStartReadsTheNewRunsPodBesideAnEndedRunsPod(t *testing.T) {
	for _, name := range []string{"nats-census-read-22222", "nats-census-read-zzzzz"} {
		t.Run(name, func(t *testing.T) {
			w := newStartWorld(t)
			w.fixture.AddPod(censusRunPod(name, "ended-run", "nats-census-read", "ended-run"), framed(replaced(t, fixtureBody(t), `"id":"SERVER2"`, `"id":"OLDSERVER"`)))
			result := w.run(t)
			require.NotNil(t, result.Reading)
			require.Len(t, result.Reading.Servers, 1)
			require.Equal(t, "SERVER2", result.Reading.Servers[0].ID)
			require.NotContains(t, w.sent(), "GET /api/v1/namespaces/census/pods/"+name+"/log")
			left, err := w.deps.kube.CoreV1().Pods("census").List(t.Context(), metav1.ListOptions{LabelSelector: "job-name=nats-census-read"})
			require.NoError(t, err)
			require.Len(t, left.Items, 1)
			require.Equal(t, name, left.Items[0].Name)
		})
	}
}

func TestStartOwnJobThatNeverEndsFailsAtTheBound(t *testing.T) {
	w := newStartWorld(t)
	w.fixture.SetJobRunning()
	first := w.deps.clock.Now()
	result := w.run(t)
	noReading(t, result, ReasonRunningCensus)
	require.Contains(t, result.NoReading.Message, "nats-census-read")
	require.Equal(t, 15*time.Minute, w.deps.clock.Now().Sub(first))
	require.Equal(t, 1, w.fixture.Effects().Jobs)
	for _, request := range w.sent() {
		require.NotContains(t, request, "/log")
	}
}

func outlastTheBound(fake *clocktest.Fake, r *http.Request) {
	fake.Advance(readBound)
	<-r.Context().Done()
}

func TestStartBoundInsideABrokerCallAnswersRunningCensus(t *testing.T) {
	for _, row := range []struct {
		name      string
		scheduled bool
		blocked   int
		want      ReasonCode
		names     string
	}{
		{"broker answers every read", false, 0, "", ""},
		{"broker answers after waiting on a scheduled run", true, 0, "", ""},
		{"read after the own Job ended", false, 2, ReasonRunningCensus, "nats-census-read"},
		{"read after waiting on a scheduled run", true, 1, ReasonRunningCensus, "nats-census-29000000"},
		{"read before any census Job was seen", false, 1, ReasonReadFailed, "fifteen-minute bound"},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			fake := w.deps.clock.(advancingClock).fake
			lists, reads := 0, 0
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if row.scheduled && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs") {
					lists++
					if lists == 1 {
						response(out, 200, batchv1.JobList{Items: []batchv1.Job{{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-29000000", UID: "scheduled", Labels: map[string]string{"app": "nats-census"}}}}})
						return true
					}
				}
				if r.URL.Path == "/v1/nats-hold" {
					reads++
					if reads == row.blocked {
						outlastTheBound(fake, r)
						return true
					}
				}
				return false
			}
			result := w.run(t)
			if row.want == "" {
				require.NotNil(t, result.Reading)
				require.Equal(t, "SERVER2", result.Reading.Servers[0].ID)
				require.Equal(t, 2, reads)
				return
			}
			noReading(t, result, row.want)
			require.Contains(t, result.NoReading.Message, row.names)
			require.Equal(t, row.blocked, reads)
		})
	}
}

type afterDeleteClient struct {
	kubernetes.Interface
	after func()
}

func (c afterDeleteClient) BatchV1() batchclient.BatchV1Interface {
	return afterDeleteBatch{BatchV1Interface: c.Interface.BatchV1(), after: c.after}
}

type afterDeleteBatch struct {
	batchclient.BatchV1Interface
	after func()
}

func (c afterDeleteBatch) Jobs(namespace string) batchclient.JobInterface {
	return afterDeleteJobs{JobInterface: c.BatchV1Interface.Jobs(namespace), after: c.after}
}

type afterDeleteJobs struct {
	batchclient.JobInterface
	after func()
}

func (c afterDeleteJobs) Delete(ctx context.Context, name string, options metav1.DeleteOptions) error {
	err := c.JobInterface.Delete(ctx, name, options)
	if err == nil {
		c.after()
	}
	return err
}

func TestStartRefusesSuccessAfterCleanupOutlivesItsContext(t *testing.T) {
	for _, row := range []struct {
		name      string
		elapsed   time.Duration
		cancelled bool
		bounded   bool
	}{
		{"cleanup finishes just before the bound", readBound - time.Nanosecond, false, false},
		{"cleanup finishes at the bound", readBound, false, true},
		{"cleanup finishes after the bound", readBound + time.Nanosecond, false, true},
		{"parent remains active after cleanup", 0, false, false},
		{"parent cancels after cleanup", 0, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fake := w.deps.clock.(advancingClock).fake
			deletes := 0
			w.deps.kube = afterDeleteClient{Interface: w.deps.kube, after: func() {
				deletes++
				fake.Advance(row.elapsed)
				if row.cancelled {
					cancel()
				}
			}}
			result, err := start(ctx, w.req, w.deps)
			w.requireNoFaults(t)
			require.Equal(t, 1, deletes)
			require.Equal(t, censusfixturetest.Effects{Jobs: 1, Mints: 2, HoldReads: 2, Deletes: 1}, w.fixture.Effects())
			if row.cancelled {
				require.ErrorIs(t, err, errCancelled)
				require.Nil(t, result.Reading)
				require.Nil(t, result.NoReading)
				return
			}
			require.NoError(t, err)
			require.NoError(t, result.Validate())
			if row.bounded {
				noReading(t, result, ReasonRunningCensus)
				require.Contains(t, result.NoReading.Message, "fifteen-minute bound")
				require.Contains(t, result.NoReading.Message, "nats-census-read")
				return
			}
			require.NotNil(t, result.Reading)
			require.Equal(t, "SERVER2", result.Reading.Servers[0].ID)
		})
	}
}

func TestStartFirstDeleteBoundNamesTheObservedJob(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("first delete blocked=%t", blocked), func(t *testing.T) {
			w := newStartWorld(t)
			w.req.HoldID = "own"
			const observed = "nats-census-29000000"
			w.fixture.AddJob(batchv1.Job{ObjectMeta: metav1.ObjectMeta{
				Name: observed, UID: "foreign-uid", Labels: map[string]string{"app": "nats-census"},
				Annotations: map[string]string{holdAnnotation: "foreign"},
			}}, "", w.deps.clock.Now())
			fake := w.deps.clock.(advancingClock).fake
			var options metav1.DeleteOptions
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/jobs/"+observed) {
					w.decode(r, &options)
					if blocked {
						outlastTheBound(fake, r)
						return true
					}
				}
				return false
			}
			result := w.run(t)
			require.NotNil(t, options.Preconditions)
			require.NotNil(t, options.Preconditions.UID)
			require.EqualValues(t, "foreign-uid", *options.Preconditions.UID)
			require.NotNil(t, options.PropagationPolicy)
			require.Equal(t, metav1.DeletePropagationForeground, *options.PropagationPolicy)
			if !blocked {
				require.NotNil(t, result.Reading)
				require.Equal(t, "SERVER2", result.Reading.Servers[0].ID)
				require.Equal(t, 1, w.fixture.Effects().Jobs)
				return
			}
			noReading(t, result, ReasonRunningCensus)
			require.Contains(t, result.NoReading.Message, "fifteen-minute bound")
			require.Contains(t, result.NoReading.Message, observed)
			require.Zero(t, w.fixture.Effects().Jobs)
		})
	}
}

func TestStartBoundInsideAKubernetesCallAnswersRunningCensus(t *testing.T) {
	for _, row := range []struct {
		name, blocked string
		want          ReasonCode
		names         string
	}{
		{"every call answers", "", "", ""},
		{"own pod's log read", "/log", ReasonRunningCensus, "nats-census-read"},
		{"first census Job list", "/jobs", ReasonReadFailed, "fifteen-minute bound"},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			fake := w.deps.clock.(advancingClock).fake
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if row.blocked != "" && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, row.blocked) {
					outlastTheBound(fake, r)
					return true
				}
				return false
			}
			result := w.run(t)
			if row.want == "" {
				require.NotNil(t, result.Reading)
				return
			}
			noReading(t, result, row.want)
			require.Contains(t, result.NoReading.Message, row.names)
		})
	}
}

func TestStartRejectsEveryUnsafeWindow(t *testing.T) {
	for code, reason := range map[int]string{404: "NotFound", 403: "Forbidden", 500: "InternalError"} {
		t.Run(fmt.Sprintf("layout HTTP %d", code), func(t *testing.T) {
			w := newStartWorld(t)
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
					kubeStatus(out, code, reason)
					return true
				}
				return false
			}
			noReading(t, w.run(t), ReasonLayoutUnreadable)
		})
	}
	for _, data := range []map[string]string{{"releasedAt": "2026-12-23T11:00:00"}, {"releasedAt": "2026-12-23T11:00:00+00:00"}, {"releasedAt": "bad"}, {"gated": "hub-2, hub-3"}, {"gated": "hub-2,"}, {"gated": "hub-2,hub-2"}, {"gated": "hub-3,hub-2"}, {"gated": "bad/name"}, {"step": "unknown"}} {
		t.Run(fmt.Sprint(data), func(t *testing.T) {
			w := newStartWorld(t)
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
					response(out, 200, layout("1", data))
					return true
				}
				return false
			}
			noReading(t, w.run(t), ReasonLayoutUnreadable)
		})
	}
	for _, read := range []int{1, 2} {
		t.Run(fmt.Sprintf("foreign layout hold read %d", read), func(t *testing.T) {
			w := newStartWorld(t)
			reads := 0
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
					reads++
					data := map[string]string{"step": "none"}
					if reads == read {
						data["hold"] = "foreign"
					}
					response(out, 200, layout("1", data))
					return true
				}
				return false
			}
			noReading(t, w.run(t), ReasonLayoutHold)
		})
	}
	for _, age := range []time.Duration{30 * time.Second, 60 * time.Second, 70 * time.Second} {
		t.Run("layout release "+age.String(), func(t *testing.T) {
			w := newStartWorld(t)
			at := w.deps.clock.Now().Add(-age).Format(time.RFC3339Nano)
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
					response(out, 200, layout("1", map[string]string{"releasedAt": at}))
					return true
				}
				return false
			}
			result := w.run(t)
			if age < time.Minute {
				noReading(t, result, ReasonLayoutRecentRelease)
			} else {
				require.NotNil(t, result.Reading)
			}
		})
	}
	cases := []struct {
		name          string
		status        int
		before, after any
		hold          string
		want          ReasonCode
	}{
		{"released", 200, released(1, 2*time.Hour), nil, "", ""},
		{"recent released", 200, released(1, 30*time.Second), nil, "", ReasonHoldRecentRelease},
		{"generation released to released", 200, released(1, 2*time.Hour), released(2, 2*time.Hour), "", ReasonHoldChanged},
		{"route refused", 403, map[string]string{"error": "forbidden"}, nil, "", ReasonHoldUnreadable},
		{"route failed", 500, map[string]string{"error": "failed"}, nil, "", ReasonHoldUnreadable},
		{"no row disabled", 404, map[string]any{"error": "no_row", "message": "absent", "hold_read": false}, nil, "", ""},
		{"no row enabled", 404, map[string]any{"error": "no_row", "message": "absent", "hold_read": true}, nil, "", ReasonHoldUnreadable},
		{"no row legacy", 404, map[string]any{"error": "no_row", "message": "absent"}, nil, "", ReasonHoldUnreadable},
	}
	for _, phase := range []string{"prepare", "held"} {
		for _, own := range []bool{false, true} {
			row := released(1, 2*time.Hour)
			row["phase"] = phase
			row["effective_phase"] = phase
			row["hold_id"] = "backup"
			hold, want := "", ReasonHoldActive
			if own {
				hold = "backup"
				want = ""
			}
			cases = append(cases, struct {
				name          string
				status        int
				before, after any
				hold          string
				want          ReasonCode
			}{phase + fmt.Sprint(own), 200, row, nil, hold, want})
		}
	}
	for _, age := range []time.Duration{30 * time.Second, 70 * time.Second} {
		row := released(1, 2*time.Hour)
		row["phase"] = "held"
		row["hold_id"] = "backup"
		row["effective_reason"] = "bound"
		row["effective_at"] = wtime().Add(-age).Format(time.RFC3339Nano)
		var want ReasonCode
		if age < time.Minute {
			want = ReasonHoldRecentRelease
		}
		cases = append(cases, struct {
			name          string
			status        int
			before, after any
			hold          string
			want          ReasonCode
		}{"bound " + age.String(), 200, row, nil, "", want})
	}
	for _, mutation := range []string{"missing now", "future updated", "invalid effective", "missing signed field"} {
		row := released(1, 2*time.Hour)
		switch mutation {
		case "missing now":
			delete(row, "now")
		case "future updated":
			row["updated_at"] = "2026-12-23T12:01:00Z"
		case "invalid effective":
			row["effective_reason"] = "bound"
		case "missing signed field":
			delete(row, "sig")
		}
		cases = append(cases, struct {
			name          string
			status        int
			before, after any
			hold          string
			want          ReasonCode
		}{mutation, 200, row, nil, "", ReasonHoldUnreadable})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newStartWorld(t)
			w.req.HoldID = tc.hold
			reads := 0
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/v1/nats-hold" {
					reads++
					v := tc.before
					if reads > 1 && tc.after != nil {
						v = tc.after
					}
					if tc.status == http.StatusOK || tc.status == http.StatusNotFound {
						out.Header().Set(natsholdwire.SnapshotHeader, natsholdwire.SnapshotVersion)
					}
					response(out, tc.status, v)
					return true
				}
				return false
			}
			result := w.run(t)
			if tc.want == "" {
				require.NotNil(t, result.Reading)
			} else {
				noReading(t, result, tc.want)
			}
		})
	}
}
func wtime() time.Time { return time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC) }

const (
	varzBeforeText = `"varzBefore":{"version":"2.15.4","gitCommit":"abc1234","now":"2026-12-23T11:59:58Z","start":"2026-12-23T10:00:00Z","configLoadTime":"2026-12-23T10:00:00Z","configDigest":"sha256:fixture"}`
	varzAfterText  = `"varzAfter":{"version":"2.15.4","gitCommit":"abc1234","now":"2026-12-23T12:00:00Z","start":"2026-12-23T10:00:00Z","configLoadTime":"2026-12-23T10:00:00Z","configDigest":"sha256:fixture"}`
)

func declaredServers(replicas int) func(http.ResponseWriter, *http.Request) bool {
	return func(out http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/hub/statefulsets/hub" {
			response(out, 200, json.RawMessage(fmt.Sprintf(`{"apiVersion":"apps/v1","kind":"StatefulSet","metadata":{"name":"hub","namespace":"hub","uid":"hub-uid"},"spec":{"replicas":%d,"ordinals":{"start":2},"selector":{"matchLabels":{"app":"hub"}},"template":{"metadata":{"labels":{"app":"hub"}},"spec":{"containers":[{"name":"nats","image":"fixture-nats"}]}}}}`, replicas)))
			return true
		}
		return false
	}
}

func TestStartJudgesEveryDeclaredServerAndGatedPod(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		edits      []string
		want       ReasonCode
		message    string
	}{
		{"missing server", "start-no-server.txt", nil, ReasonServerMissing, ""},
		{"missing before", "", []string{varzBeforeText, `"varzBefore":null`}, ReasonServerMissing, ""},
		{"missing after", "", []string{varzAfterText, `"varzAfter":null`}, ReasonServerMissing, ""},
		{"changed server", "", []string{`"now":"2026-12-23T12:00:00Z","start":"2026-12-23T10:00:00Z"`, `"now":"2026-12-23T12:00:00Z","start":"2026-12-23T09:00:00Z"`}, ReasonServerRecentChange, ""},
		{"recent start", "", []string{`"start":"2026-12-23T10:00:00Z"`, `"start":"2026-12-23T11:59:30Z"`}, ReasonServerRecentChange, ""},
		{"reloaded during collection", "", []string{`"configLoadTime":"2026-12-23T10:00:00Z","configDigest":"sha256:fixture"},"healthz"`, `"configLoadTime":"2026-12-23T11:59:30Z","configDigest":"sha256:fixture"},"healthz"`}, ReasonServerRecentChange, ""},
		{"closed overflow", "", []string{`"closedWindow":{"complete":true,"since":"2026-12-23T10:00:00Z"}`, `"closedWindow":{"complete":false,"since":"2026-12-23T11:59:30Z"}`}, ReasonClosedWindow, ""},
		{"stock build", "", []string{`"gitCommit":"abc1234"`, `"gitCommit":""`}, ReasonServerBuild, ""},
		{"higher upstream", "", []string{`"version":"2.15.4"`, `"version":"2.99.0"`}, ReasonServerBuild, ""},
		{"wrong commit", "", []string{`"gitCommit":"abc1234"`, `"gitCommit":"bad1234"`}, ReasonServerBuild, ""},
		{"old closed row with no readable stop", "", []string{`"stop":"2026-12-23T11:55:00Z"`, `"stop":"unreadable"`}, ReasonCensusOutput, "closed connection carries an invalid stop time"},
		{"old closed row whose user is not its sign-in", "", []string{`"kind":"","user":"dispatch"`, `"kind":"","user":"other"`}, ReasonCensusOutput, "server hub-2 connection 4 has inconsistent authorized identity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newStartWorld(t)
			body := fixtureBody(t)
			if tc.file != "" {
				body = startBody(t, tc.file)
			}
			w.fixture.SetLog(framed(replaced(t, body, tc.edits...)))
			result := w.run(t)
			noReading(t, result, tc.want)
			require.Contains(t, result.NoReading.Message, tc.message)
			if tc.file == "" {
				require.True(t, result.Health["hub-2"].OK)
			}
		})
	}
	for _, variant := range []string{"plain", "sidecar", "crash loop", "passed", "foreign hold", "answering stock"} {
		t.Run("gated "+variant, func(t *testing.T) {
			w := newStartWorld(t)
			w.req.HoldID = "own"
			lists := 0
			body := startBody(t, "start-silent-server.txt")
			if variant == "answering stock" {
				body = replaced(t, fixtureBody(t), `"gitCommit":"abc1234"`, `"gitCommit":""`)
			}
			w.fixture.SetLog(framed(body))
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
					hold := "own"
					if variant == "foreign hold" {
						hold = ""
					}
					response(out, 200, layout("1", map[string]string{"hold": hold, "gated": "hub-2"}))
					return true
				}
				if r.URL.Path == "/api/v1/namespaces/hub/pods" {
					lists++
					pod := gatedPod()
					if variant == "sidecar" {
						always := corev1.ContainerRestartPolicyAlways
						pod.Spec.InitContainers[0].RestartPolicy = &always
					}
					if variant == "crash loop" {
						pod.Status.ContainerStatuses[0].State.Waiting.Reason = "CrashLoopBackOff"
					}
					if variant == "passed" {
						pod.Status.InitContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}
					}
					response(out, 200, corev1.PodList{Items: []corev1.Pod{pod}})
					return true
				}
				return false
			}
			result := w.run(t)
			switch variant {
			case "plain":
				require.NotNil(t, result.Reading)
				require.Empty(t, result.Reading.Servers)
			case "answering stock":
				noReading(t, result, ReasonServerBuild)
			default:
				noReading(t, result, ReasonServerMissing)
				require.Contains(t, result.NoReading.Message, "hub-2")
			}
			if variant == "foreign hold" {
				require.Zero(t, lists)
			} else {
				require.Equal(t, 2, lists)
			}
		})
	}
	t.Run("no hold never lists hub pods", func(t *testing.T) {
		w := newStartWorld(t)
		require.NotNil(t, w.run(t).Reading)
		for _, request := range w.sent() {
			require.NotContains(t, request, "/namespaces/hub/pods")
		}
	})
	t.Run("two declared servers", func(t *testing.T) {
		for _, row := range []struct {
			name, file, hold string
			want             ReasonCode
			message          string
		}{
			{"both answer", "start-two-servers.txt", "", "", ""},
			{"second absent", "", "", ReasonServerMissing, "census omitted a declared StatefulSet server"},
			{"second silent without a hold", "start-second-server-silent.txt", "", ReasonServerMissing, "declared server hub-3 has missing varz"},
			{"first gated and second stock", "start-gated-first-stock-second.txt", "own", ReasonServerBuild, "server hub-3 build 2.15.4"},
		} {
			t.Run(row.name, func(t *testing.T) {
				w := newStartWorld(t)
				w.req.HoldID = row.hold
				lists := 0
				w.hook = func(out http.ResponseWriter, r *http.Request) bool {
					if row.hold != "" && strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
						response(out, 200, layout("1", map[string]string{"hold": row.hold, "gated": "hub-2"}))
						return true
					}
					if r.URL.Path == "/api/v1/namespaces/hub/pods" {
						lists++
						running := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "hub-3", Namespace: "hub", UID: "running-pod"}, Spec: corev1.PodSpec{InitContainers: []corev1.Container{{Name: "start-gate"}}, Containers: []corev1.Container{{Name: "nats"}}}, Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{Name: "start-gate", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}}}, ContainerStatuses: []corev1.ContainerStatus{{Name: "nats", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}}
						response(out, 200, corev1.PodList{Items: []corev1.Pod{gatedPod(), running}})
						return true
					}
					return declaredServers(2)(out, r)
				}
				body := fixtureBody(t)
				if row.file != "" {
					body = startBody(t, row.file)
				}
				w.fixture.SetLog(framed(body))
				result := w.run(t)
				if row.want == "" {
					require.NotNil(t, result.Reading)
					require.Len(t, result.Reading.Servers, 2)
					require.Equal(t, []string{"SERVER2", "SERVER3"}, []string{result.Reading.Servers[0].ID, result.Reading.Servers[1].ID})
					return
				}
				noReading(t, result, row.want)
				require.Contains(t, result.NoReading.Message, row.message)
				if row.hold != "" {
					require.Equal(t, 2, lists)
				}
			})
		}
	})
	for _, row := range []struct {
		name, commit string
		want         ReasonCode
	}{
		{"two gated servers beside a marked build", "abc1234", ""},
		{"two gated servers beside a stock build", "", ReasonServerBuild},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			w.req.HoldID = "own"
			lists := 0
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
					response(out, 200, layout("1", map[string]string{"hold": "own", "gated": "hub-2,hub-3"}))
					return true
				}
				if r.URL.Path == "/api/v1/namespaces/hub/pods" {
					lists++
					second := gatedPod()
					second.Name, second.UID = "hub-3", "second-gate-pod"
					response(out, 200, corev1.PodList{Items: []corev1.Pod{gatedPod(), second}})
					return true
				}
				return declaredServers(3)(out, r)
			}
			silent := `"varzBefore":null,"varzAfter":null,"healthz":{"ok":false,"message":"connection refused"},"closedWindow":{"complete":false,"since":""},"connections":[]},`
			w.fixture.SetLog(framed(replaced(t, startBody(t, "start-gated-first-stock-second.txt"),
				`{"name":"hub-3","id":"SERVER3",`, `{"name":"hub-3","id":"",`+silent+`{"name":"hub-4","id":"SERVER4",`,
				`"gitCommit":""`, `"gitCommit":"`+row.commit+`"`,
				"servers=2", "servers=3")))
			result := w.run(t)
			require.Equal(t, 2, lists)
			if row.want != "" {
				noReading(t, result, row.want)
				require.Contains(t, result.NoReading.Message, "server hub-4 build 2.15.4")
				return
			}
			require.NotNil(t, result.Reading, "%+v", result.NoReading)
			require.Len(t, result.Reading.Servers, 1)
			require.Equal(t, "hub-4", result.Reading.Servers[0].Name)
		})
	}
	for _, row := range []struct {
		name, loaded string
		want         ReasonCode
	}{
		{"reloaded an hour before collection", "2026-12-23T11:00:00Z", ""},
		{"reloaded thirty seconds before collection", "2026-12-23T11:59:30Z", ReasonServerRecentChange},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			w.fixture.SetLog(framed(replaced(t, fixtureBody(t), `"configLoadTime":"2026-12-23T10:00:00Z"`, `"configLoadTime":"`+row.loaded+`"`)))
			result := w.run(t)
			if row.want == "" {
				require.NotNil(t, result.Reading)
				return
			}
			noReading(t, result, row.want)
			require.Equal(t, "server hub-2 started or reloaded inside the guarded interval", result.NoReading.Message)
			require.True(t, result.Health["hub-2"].OK)
		})
	}
}

func ownHoldGatedWorld(t *testing.T, list func(n int, out http.ResponseWriter) bool) (*startWorld, *int) {
	t.Helper()
	w := newStartWorld(t)
	w.req.HoldID = "own"
	w.fixture.SetLog(framed(startBody(t, "start-silent-server.txt")))
	lists := 0
	w.hook = func(out http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
			response(out, 200, layout("1", map[string]string{"hold": "own", "gated": "hub-2"}))
			return true
		}
		if r.URL.Path == "/api/v1/namespaces/hub/pods" {
			lists++
			return list(lists, out)
		}
		return false
	}
	return w, &lists
}

func TestStartFailedPodListIsReadFailed(t *testing.T) {
	for _, row := range []struct {
		name    string
		failing int
	}{
		{"both lists answer", 0},
		{"first list fails", 1},
		{"second list fails", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			w, lists := ownHoldGatedWorld(t, func(n int, out http.ResponseWriter) bool {
				if n == row.failing {
					kubeStatus(out, 500, "InternalError")
				} else {
					response(out, 200, corev1.PodList{Items: []corev1.Pod{gatedPod()}})
				}
				return true
			})
			result := w.run(t)
			if row.failing == 0 {
				require.NotNil(t, result.Reading)
				require.Empty(t, result.Reading.Servers)
				require.Equal(t, 2, *lists)
				return
			}
			noReading(t, result, ReasonReadFailed)
			require.Equal(t, "cannot list the hub pods for the own-hold gate", result.NoReading.Message)
			require.Equal(t, row.failing, *lists)
		})
	}
}

func TestStartGatePassedBetweenListsIsGateChanged(t *testing.T) {
	for _, row := range []struct {
		name   string
		second func(pod corev1.Pod) []corev1.Pod
	}{
		{"held at both lists", func(pod corev1.Pod) []corev1.Pod { return []corev1.Pod{pod} }},
		{"passed its gate", func(pod corev1.Pod) []corev1.Pod {
			pod.Status.InitContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}
			pod.Status.ContainerStatuses[0].State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
			return []corev1.Pod{pod}
		}},
		{"start-gate restarted", func(pod corev1.Pod) []corev1.Pod {
			pod.Status.InitContainerStatuses[0].RestartCount++
			return []corev1.Pod{pod}
		}},
		{"nats restarted", func(pod corev1.Pod) []corev1.Pod {
			pod.Status.ContainerStatuses[0].RestartCount++
			return []corev1.Pod{pod}
		}},
		{"replaced", func(pod corev1.Pod) []corev1.Pod {
			pod.UID = "replacement"
			return []corev1.Pod{pod}
		}},
		{"gone", func(corev1.Pod) []corev1.Pod { return nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			w, lists := ownHoldGatedWorld(t, func(n int, out http.ResponseWriter) bool {
				pods := []corev1.Pod{gatedPod()}
				if n > 1 {
					pods = row.second(gatedPod())
				}
				response(out, 200, corev1.PodList{Items: pods})
				return true
			})
			result := w.run(t)
			require.Equal(t, 2, *lists)
			if row.name == "held at both lists" {
				require.NotNil(t, result.Reading)
				require.Empty(t, result.Reading.Servers)
				return
			}
			noReading(t, result, ReasonGateChanged)
			require.Equal(t, "own-hold gated server hub-2 passed, restarted or was replaced between the two pod lists", result.NoReading.Message)
		})
	}
}
func gatedPod() corev1.Pod {
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "hub-2", Namespace: "hub", UID: "gate-pod"}, Spec: corev1.PodSpec{InitContainers: []corev1.Container{{Name: "start-gate"}}, Containers: []corev1.Container{{Name: "nats"}}}, Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{Name: "start-gate", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}, ContainerStatuses: []corev1.ContainerStatus{{Name: "nats", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}}}}
}
