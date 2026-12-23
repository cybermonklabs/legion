package census

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/infra/internal/censusfixture"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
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
	fixture  *censusfixture.Fixture
	req      Request
	deps     dependencies
	hook     func(http.ResponseWriter, *http.Request) bool
	mu       sync.Mutex
	requests []string
}

func newStartWorld(t *testing.T) *startWorld {
	t.Helper()
	fixture, err := censusfixture.New(t.TempDir())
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
	// client-go's token bucket runs on the wall clock, so a fifteen-minute fake wait would take minutes.
	client, err := kubernetes.NewForConfigAndClient(&rest.Config{Host: server.URL, QPS: -1}, fixture.Client())
	require.NoError(t, err)
	credential, err := GoogleReader(fixture.CredentialsFile, fixture.ReaderServiceAccount, fixture.BrokerAudience)
	require.NoError(t, err)
	fake := clocktest.New(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	w.deps = dependencies{kube: client, http: fixture.Client(), clock: advancingClock{Clock: fake, fake: fake}, rule: fixtureRule()}
	w.req = Request{Kubeconfig: strings.Replace(fixture.Kubeconfig, fixture.BrokerURL, server.URL, 1), HubNamespace: "hub", CensusNamespace: "census", StatefulSetName: "hub", BrokerURL: server.URL, Credential: credential}
	fixture.SetLog(framed(fixtureBody(t)))
	return w
}
func (w *startWorld) run(t *testing.T) Result {
	t.Helper()
	result, err := start(t.Context(), w.req, w.deps)
	require.NoError(t, err)
	require.NoError(t, result.Validate())
	return result
}
func noReading(t *testing.T, result Result, code string) {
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

func TestStartClaimsOneJobAndDeletesOnlyItsUID(t *testing.T) {
	t.Run("clones template and cleans owned UID", func(t *testing.T) {
		w := newStartWorld(t)
		w.req.HoldID = "own"
		var created batchv1.Job
		var deleted metav1.DeleteOptions
		w.hook = func(out http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs") {
				require.NoError(t, censusfixture.DecodeObject(r, &created))
			}
			if r.Method == http.MethodDelete {
				require.NoError(t, censusfixture.DecodeObject(r, &deleted))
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
	for _, condition := range []batchv1.JobConditionType{batchv1.JobComplete, batchv1.JobFailed} {
		for _, age := range []time.Duration{30 * time.Second, 3 * time.Minute} {
			t.Run(fmt.Sprintf("abandoned %s age %s", condition, age), func(t *testing.T) {
				w := newStartWorld(t)
				first := w.deps.clock.Now()
				stale := true
				var deletedAt time.Time
				w.hook = func(out http.ResponseWriter, r *http.Request) bool {
					if stale && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs") {
						response(out, 200, batchv1.JobList{Items: []batchv1.Job{{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-read", UID: "stale"}, Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: condition, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(first.Add(-age))}}}}}})
						return true
					}
					if stale && r.Method == http.MethodDelete {
						var options metav1.DeleteOptions
						require.NoError(t, censusfixture.DecodeObject(r, &options))
						require.EqualValues(t, "stale", *options.Preconditions.UID)
						require.Equal(t, metav1.DeletePropagationForeground, *options.PropagationPolicy)
						deletedAt = w.deps.clock.Now()
						stale = false
						response(out, 200, metav1.Status{Status: "Success"})
						return true
					}
					return false
				}
				require.NotNil(t, w.run(t).Reading)
				require.GreaterOrEqual(t, deletedAt.Sub(first), max(0, 2*time.Minute-age))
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
				require.NoError(t, censusfixture.DecodeObject(r, &options))
				released = append(released, string(*options.Preconditions.UID))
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
		noReading(t, result, "running_census")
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
	for _, broken := range []string{"controller label", "owner reference", "both foreign", "old named pod"} {
		t.Run(broken, func(t *testing.T) {
			w := newStartWorld(t)
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/census/pods" {
					label, owner := "job-1", "job-1"
					if broken != "owner reference" {
						label = "old"
					}
					if broken != "controller label" {
						owner = "old"
					}
					response(out, 200, map[string]any{"items": []any{map[string]any{"metadata": map[string]any{"name": "nats-census-read-old", "labels": map[string]string{"controller-uid": label}, "ownerReferences": []any{map[string]any{"kind": "Job", "uid": owner, "controller": true}}}}}})
					return true
				}
				return false
			}
			noReading(t, w.run(t), "census_output")
			for _, request := range w.requests {
				require.NotContains(t, request, "nats-census-read-old/log")
			}
		})
	}
}

func TestStartRejectsEveryUnsafeWindow(t *testing.T) {
	for _, code := range []int{404, 403, 500} {
		t.Run(fmt.Sprintf("layout HTTP %d", code), func(t *testing.T) {
			w := newStartWorld(t)
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
					kubeStatus(out, code, "Unreadable")
					return true
				}
				return false
			}
			noReading(t, w.run(t), "layout_unreadable")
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
			noReading(t, w.run(t), "layout_unreadable")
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
			noReading(t, w.run(t), "layout_hold")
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
				noReading(t, result, "layout_recent_release")
			} else {
				require.NotNil(t, result.Reading)
			}
		})
	}
	cases := []struct {
		name          string
		status        int
		before, after any
		hold, want    string
	}{
		{"released", 200, released(1, 2*time.Hour), nil, "", ""},
		{"recent released", 200, released(1, 30*time.Second), nil, "", "hold_recent_release"},
		{"generation released to released", 200, released(1, 2*time.Hour), released(2, 2*time.Hour), "", "hold_changed"},
		{"route refused", 403, map[string]string{"error": "forbidden"}, nil, "", "hold_unreadable"},
		{"route failed", 500, map[string]string{"error": "failed"}, nil, "", "hold_unreadable"},
		{"no row disabled", 404, map[string]any{"error": "no_row", "message": "absent", "hold_read": false}, nil, "", ""},
		{"no row enabled", 404, map[string]any{"error": "no_row", "message": "absent", "hold_read": true}, nil, "", "hold_unreadable"},
		{"no row legacy", 404, map[string]any{"error": "no_row", "message": "absent"}, nil, "", "hold_unreadable"},
	}
	for _, phase := range []string{"prepare", "held"} {
		for _, own := range []bool{false, true} {
			row := released(1, 2*time.Hour)
			row["phase"] = phase
			row["effective_phase"] = phase
			row["hold_id"] = "backup"
			hold, want := "", "hold_active"
			if own {
				hold = "backup"
				want = ""
			}
			cases = append(cases, struct {
				name          string
				status        int
				before, after any
				hold, want    string
			}{phase + fmt.Sprint(own), 200, row, nil, hold, want})
		}
	}
	for _, age := range []time.Duration{30 * time.Second, 70 * time.Second} {
		row := released(1, 2*time.Hour)
		row["phase"] = "held"
		row["hold_id"] = "backup"
		row["effective_reason"] = "bound"
		row["effective_at"] = wtime().Add(-age).Format(time.RFC3339Nano)
		want := ""
		if age < time.Minute {
			want = "hold_recent_release"
		}
		cases = append(cases, struct {
			name          string
			status        int
			before, after any
			hold, want    string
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
			hold, want    string
		}{mutation, 200, row, nil, "", "hold_unreadable"})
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

func TestStartJudgesEveryDeclaredServerAndGatedPod(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Reading)
		want   string
	}{
		{"missing server", func(r *Reading) { r.Servers = []ServerReading{} }, "server_missing"},
		{"missing before", func(r *Reading) { r.Servers[0].VarzBefore = nil }, "server_missing"},
		{"missing after", func(r *Reading) { r.Servers[0].VarzAfter = nil }, "server_missing"},
		{"changed server", func(r *Reading) { r.Servers[0].VarzAfter.Start = "2026-12-23T09:00:00Z" }, "server_recent_change"},
		{"recent start", func(r *Reading) {
			r.Servers[0].VarzBefore.Start = "2026-12-23T11:59:30Z"
			r.Servers[0].VarzAfter.Start = "2026-12-23T11:59:30Z"
		}, "server_recent_change"},
		{"recent reload", func(r *Reading) { r.Servers[0].VarzAfter.ConfigLoadTime = "2026-12-23T11:59:30Z" }, "server_recent_change"},
		{"closed overflow", func(r *Reading) {
			r.Servers[0].ClosedWindow = ClosedWindow{Complete: false, Since: "2026-12-23T11:59:30Z"}
		}, "closed_window"},
		{"stock build", func(r *Reading) { r.Servers[0].VarzBefore.GitCommit = ""; r.Servers[0].VarzAfter.GitCommit = "" }, "server_build"},
		{"higher upstream", func(r *Reading) {
			r.Servers[0].VarzBefore.Version = "2.99.0"
			r.Servers[0].VarzAfter.Version = "2.99.0"
		}, "server_build"},
		{"wrong commit", func(r *Reading) {
			r.Servers[0].VarzBefore.GitCommit = "bad1234"
			r.Servers[0].VarzAfter.GitCommit = "bad1234"
		}, "server_build"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newStartWorld(t)
			reading := fixtureReading(t)
			tc.change(&reading)
			body := machineBody(t, reading)
			w.fixture.SetLog(framed(body))
			result := w.run(t)
			noReading(t, result, tc.want)
			if len(reading.Servers) > 0 {
				require.True(t, result.Health["hub-2"].OK)
			}
		})
	}
	for _, variant := range []string{"plain", "sidecar", "crash loop", "passed", "uid changes", "init restarts", "nats restarts", "foreign hold", "answering stock"} {
		t.Run("gated "+variant, func(t *testing.T) {
			w := newStartWorld(t)
			w.req.HoldID = "own"
			lists := 0
			reading := fixtureReading(t)
			reading.Servers[0].VarzBefore = nil
			reading.Servers[0].VarzAfter = nil
			reading.Servers[0].ID = ""
			reading.Servers[0].Connections = []Connection{}
			if variant == "answering stock" {
				reading = fixtureReading(t)
				reading.Servers[0].VarzBefore.GitCommit = ""
				reading.Servers[0].VarzAfter.GitCommit = ""
			}
			w.fixture.SetLog(framed(machineBody(t, reading)))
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
					if lists > 1 {
						switch variant {
						case "uid changes":
							pod.UID = "replacement"
						case "init restarts":
							pod.Status.InitContainerStatuses[0].RestartCount++
						case "nats restarts":
							pod.Status.ContainerStatuses[0].RestartCount++
						}
					}
					response(out, 200, corev1.PodList{Items: []corev1.Pod{pod}})
					return true
				}
				return false
			}
			result := w.run(t)
			if variant == "plain" {
				require.NotNil(t, result.Reading)
				require.Empty(t, result.Reading.Servers)
			} else if variant == "answering stock" {
				noReading(t, result, "server_build")
			} else {
				require.Nil(t, result.Reading)
				require.NotNil(t, result.NoReading)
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
		for _, request := range w.requests {
			require.NotContains(t, request, "/namespaces/hub/pods")
		}
	})
	t.Run("two declared servers", func(t *testing.T) {
		for _, present := range []int{2, 1} {
			t.Run(fmt.Sprint(present, " present"), func(t *testing.T) {
				w := newStartWorld(t)
				w.hook = func(out http.ResponseWriter, r *http.Request) bool {
					if r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/hub/statefulsets/hub" {
						response(out, 200, json.RawMessage(`{"apiVersion":"apps/v1","kind":"StatefulSet","metadata":{"name":"hub","namespace":"hub","uid":"hub-uid"},"spec":{"replicas":2,"ordinals":{"start":2},"selector":{"matchLabels":{"app":"hub"}},"template":{"metadata":{"labels":{"app":"hub"}},"spec":{"containers":[{"name":"nats","image":"fixture-nats"}]}}}}`))
						return true
					}
					return false
				}
				reading := fixtureReading(t)
				second := reading.Servers[0]
				second.Name, second.ID = "hub-3", "SERVER3"
				reading.Servers = append(reading.Servers, second)[:present]
				w.fixture.SetLog(framed(machineBody(t, reading)))
				result := w.run(t)
				if present == 2 {
					require.NotNil(t, result.Reading)
					require.Len(t, result.Reading.Servers, 2)
				} else {
					noReading(t, result, "server_missing")
				}
			})
		}
	})
	t.Run("gated pod passed its gate by the second list", func(t *testing.T) {
		w := newStartWorld(t)
		w.req.HoldID = "own"
		reading := fixtureReading(t)
		reading.Servers[0].VarzBefore = nil
		reading.Servers[0].VarzAfter = nil
		reading.Servers[0].ID = ""
		reading.Servers[0].Connections = []Connection{}
		w.fixture.SetLog(framed(machineBody(t, reading)))
		lists := 0
		w.hook = func(out http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/configmaps/envoy-layout-step") {
				response(out, 200, layout("1", map[string]string{"hold": "own", "gated": "hub-2"}))
				return true
			}
			if r.URL.Path == "/api/v1/namespaces/hub/pods" {
				lists++
				pod := gatedPod()
				if lists > 1 {
					pod.Status.InitContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}
					pod.Status.ContainerStatuses[0].State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
				}
				response(out, 200, corev1.PodList{Items: []corev1.Pod{pod}})
				return true
			}
			return false
		}
		noReading(t, w.run(t), "server_missing")
		require.Equal(t, 2, lists)
	})
	t.Run("reloaded before collection", func(t *testing.T) {
		w := newStartWorld(t)
		reading := fixtureReading(t)
		reading.Servers[0].VarzBefore.ConfigLoadTime = "2026-12-23T11:59:30Z"
		reading.Servers[0].VarzAfter.ConfigLoadTime = "2026-12-23T11:59:30Z"
		w.fixture.SetLog(framed(machineBody(t, reading)))
		result := w.run(t)
		noReading(t, result, "server_recent_change")
		require.True(t, result.Health["hub-2"].OK)
	})
}
func machineBody(t *testing.T, r Reading) string {
	t.Helper()
	record := struct {
		SchemaVersion int             `json:"schemaVersion"`
		StartedAt     string          `json:"startedAt"`
		FinishedAt    string          `json:"finishedAt"`
		Servers       []ServerReading `json:"servers"`
		Unknown       []string        `json:"unknown"`
	}{1, r.StartedAt, r.FinishedAt, r.Servers, []string{}}
	raw, err := json.Marshal(record)
	require.NoError(t, err)
	return "census-json-v1 " + string(raw) + "\n"
}
func gatedPod() corev1.Pod {
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "hub-2", Namespace: "hub", UID: "gate-pod"}, Spec: corev1.PodSpec{InitContainers: []corev1.Container{{Name: "start-gate"}}, Containers: []corev1.Container{{Name: "nats"}}}, Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{Name: "start-gate", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}, ContainerStatuses: []corev1.ContainerStatus{{Name: "nats", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}}}}
}
