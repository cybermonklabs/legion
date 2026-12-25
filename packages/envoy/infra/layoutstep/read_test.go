package layoutstep_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/envoy/infra/layoutstep"
	"github.com/sjawhar/envoy/natslayout"
)

const layoutAnnotation = "envoy-infra.sjawhar.dev/layout-step"

type layoutAPI struct {
	cm                        *corev1.ConfigMap
	sts                       *appsv1.StatefulSet
	cmStatus, stsStatus       int
	cmMalformed, stsMalformed bool
	cmTransport, stsTransport bool
	mu                        sync.Mutex
	paths                     []string
}

func (a *layoutAPI) client(t *testing.T) kubernetes.Interface {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.paths = append(a.paths, r.Method+" "+r.URL.Path)
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			t.Errorf("unexpected Kubernetes write %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var object any
		var status int
		var malformed bool
		switch r.URL.Path {
		case "/api/v1/namespaces/hub/configmaps/envoy-layout-step":
			status, malformed = a.cmStatus, a.cmMalformed
			if a.cm != nil {
				object = a.cm
			}
		case "/apis/apps/v1/namespaces/hub/statefulsets/hub":
			status, malformed = a.stsStatus, a.stsMalformed
			if a.sts != nil {
				object = a.sts
			}
		default:
			t.Errorf("unexpected Kubernetes path %s", r.URL.Path)
			status = http.StatusNotFound
		}
		if status == 0 && object == nil {
			status = http.StatusNotFound
		}
		if status != 0 {
			w.WriteHeader(status)
			reason := metav1.StatusReason(http.StatusText(status))
			if status == http.StatusNotFound {
				reason = metav1.StatusReasonNotFound
			}
			if status == http.StatusInternalServerError {
				reason = metav1.StatusReasonInternalError
			}
			_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: "Failure", Reason: reason, Code: int32(status)})
			return
		}
		if malformed {
			_, _ = w.Write([]byte(`{"broken":`))
			return
		}
		_ = json.NewEncoder(w).Encode(object)
	}))
	t.Cleanup(s.Close)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: s.URL, WrapTransport: func(base http.RoundTripper) http.RoundTripper {
		return layoutRoundTrip(func(req *http.Request) (*http.Response, error) {
			if a.cmTransport && strings.Contains(req.URL.Path, "/configmaps/") || a.stsTransport && strings.Contains(req.URL.Path, "/statefulsets/") {
				return nil, errors.New("fixture transport refusal")
			}
			return base.RoundTrip(req)
		})
	}})
	require.NoError(t, err)
	return client
}

type layoutRoundTrip func(*http.Request) (*http.Response, error)

func (f layoutRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func layoutConfig(data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}, ObjectMeta: metav1.ObjectMeta{Name: "envoy-layout-step", Namespace: "hub", ResourceVersion: "17"}, Data: data}
}

func layoutStatefulSet(annotation string) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSet"}, ObjectMeta: metav1.ObjectMeta{Name: "hub", Namespace: "hub"}, Spec: appsv1.StatefulSetSpec{Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{layoutAnnotation: annotation}}}}}
}

func TestReadLayoutStepUsesLiveObjectsAndLastOutput(t *testing.T) {
	rows := []struct {
		name       string
		cm         *corev1.ConfigMap
		sts        *appsv1.StatefulSet
		hold, last string
		want       natslayout.Step
		refusal    string
	}{
		{name: "new hub", want: natslayout.StepNone},
		{name: "both absent retains last output", last: "containment", want: natslayout.StepContainment},
		{name: "both absent external none", last: "none", want: natslayout.StepNone},
		{name: "missing CM unannotated hub", sts: layoutStatefulSet(""), last: "containment", want: natslayout.StepNone},
		{name: "missing key unannotated hub", cm: layoutConfig(nil), sts: layoutStatefulSet(""), want: natslayout.StepNone},
		{name: "empty key unannotated hub", cm: layoutConfig(map[string]string{"step": ""}), sts: layoutStatefulSet(""), want: natslayout.StepNone},
		{name: "missing CM annotated hub", sts: layoutStatefulSet("containment"), refusal: "containment"},
		{name: "missing key annotated hub", cm: layoutConfig(nil), sts: layoutStatefulSet("first-hold"), refusal: "first-hold"},
		{name: "empty key annotated hub", cm: layoutConfig(map[string]string{"step": ""}), sts: layoutStatefulSet("first-hold"), refusal: "first-hold"},
		{name: "explicit none overrides annotation", cm: layoutConfig(map[string]string{"step": "none"}), sts: layoutStatefulSet("containment"), want: natslayout.StepNone},
		{name: "declared step absent hub", cm: layoutConfig(map[string]string{"step": "first-hold"}), want: natslayout.StepFirstHold},
		{name: "live step overrides annotation and last", cm: layoutConfig(map[string]string{"step": "containment"}), sts: layoutStatefulSet("first-hold"), last: "first-hold", want: natslayout.StepContainment},
		{name: "invalid CM step", cm: layoutConfig(map[string]string{"step": "private-secret-step"}), refusal: "step"},
		{name: "invalid prior step", last: "private-secret-step", refusal: "lastAppliedStep"},
		{name: "opaque own hold", cm: layoutConfig(map[string]string{"step": "containment", "hold": " opaque / hold "}), hold: " opaque / hold ", want: natslayout.StepContainment},
	}
	for _, step := range []string{"", "none", "first-hold"} {
		for _, hold := range []string{"", "foreign"} {
			rows = append(rows, struct {
				name       string
				cm         *corev1.ConfigMap
				sts        *appsv1.StatefulSet
				hold, last string
				want       natslayout.Step
				refusal    string
			}{name: fmt.Sprintf("hold before return step=%q caller=%q", step, hold), cm: layoutConfig(map[string]string{"step": step, "hold": "own-hold"}), hold: hold, last: "containment", refusal: "own-hold"})
		}
		want := natslayout.StepNone
		if step == "first-hold" {
			want = natslayout.StepFirstHold
		}
		rows = append(rows, struct {
			name       string
			cm         *corev1.ConfigMap
			sts        *appsv1.StatefulSet
			hold, last string
			want       natslayout.Step
			refusal    string
		}{name: "own hold step " + step, cm: layoutConfig(map[string]string{"step": step, "hold": "own-hold"}), hold: "own-hold", want: want})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			api := &layoutAPI{cm: row.cm, sts: row.sts}
			got, err := layoutstep.Read(t.Context(), api.client(t), "hub", "hub", row.hold, row.last)
			if row.refusal != "" {
				require.ErrorContains(t, err, row.refusal)
				return
			}
			require.NoError(t, err)
			require.Equal(t, row.want, got)
			require.ElementsMatch(t, []string{"GET /api/v1/namespaces/hub/configmaps/envoy-layout-step", "GET /apis/apps/v1/namespaces/hub/statefulsets/hub"}, api.paths)
		})
	}
	for _, resource := range []string{"ConfigMap", "StatefulSet"} {
		for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
			t.Run(fmt.Sprintf("%s status %d", resource, status), func(t *testing.T) {
				api := &layoutAPI{cm: layoutConfig(map[string]string{"step": "none"}), sts: layoutStatefulSet("")}
				if resource == "ConfigMap" {
					api.cmStatus = status
				} else {
					api.stsStatus = status
				}
				_, err := layoutstep.Read(t.Context(), api.client(t), "hub", "hub", "", "")
				require.ErrorContains(t, err, resource)
			})
		}
		t.Run(resource+" malformed response", func(t *testing.T) {
			api := &layoutAPI{cm: layoutConfig(map[string]string{"step": "none"}), sts: layoutStatefulSet("")}
			if resource == "ConfigMap" {
				api.cmMalformed = true
			} else {
				api.stsMalformed = true
			}
			_, err := layoutstep.Read(t.Context(), api.client(t), "hub", "hub", "", "")
			require.ErrorContains(t, err, resource)
		})
		t.Run(resource+" transport error", func(t *testing.T) {
			api := &layoutAPI{cm: layoutConfig(map[string]string{"step": "none"}), sts: layoutStatefulSet("")}
			if resource == "ConfigMap" {
				api.cmTransport = true
			} else {
				api.stsTransport = true
			}
			_, err := layoutstep.Read(t.Context(), api.client(t), "hub", "hub", "", "")
			require.ErrorContains(t, err, resource)
		})
	}
}

func TestObserveDecodesLayoutDataStrictly(t *testing.T) {
	for _, data := range []map[string]string{nil, {}, {"step": "", "hold": "", "releasedAt": "", "gated": ""}, {"step": "none"}} {
		api := &layoutAPI{cm: layoutConfig(data)}
		got, err := layoutstep.Observe(t.Context(), api.client(t), "hub")
		require.NoError(t, err)
		require.True(t, got.Exists)
		require.Equal(t, natslayout.StepNone, got.Step)
		require.Equal(t, data["step"] != "", got.StepSet)
		require.Empty(t, got.Hold)
		require.True(t, got.ReleasedAt.IsZero())
		require.Empty(t, got.Gated)
		require.Equal(t, "17", got.ResourceVersion)
	}
	api := &layoutAPI{}
	absent, err := layoutstep.Observe(t.Context(), api.client(t), "hub")
	require.NoError(t, err)
	require.False(t, absent.Exists)
	api = &layoutAPI{cm: layoutConfig(map[string]string{"step": "containment", "hold": " opaque / hold ", "releasedAt": "2026-12-23T12:34:56.123456789Z", "gated": "hub-10,hub-2"})}
	got, err := layoutstep.Observe(t.Context(), api.client(t), "hub")
	require.NoError(t, err)
	require.Equal(t, natslayout.StepContainment, got.Step)
	require.True(t, got.StepSet)
	require.Equal(t, " opaque / hold ", got.Hold)
	require.Equal(t, "2026-12-23T12:34:56.123456789Z", got.ReleasedAt.Format(time.RFC3339Nano))
	require.Equal(t, []string{"hub-10", "hub-2"}, got.Gated)
	for key, values := range map[string][]string{
		"releasedAt": {"2026-12-23T12:34:56", "2026-12-23T12:34:56+00:00", "2026-12-23T12:34:56+01:00", "2026-12-23T1:34:56Z", "2026-12-23T12:34:56,123Z", "2026-12-23T12:34:56.1234567890Z", "not-a-time"},
		"gated":      {"hub-1, hub-2", "hub-1,", "hub-1,,hub-2", ",hub-1", "hub-1,hub-1", "hub-2,hub-10", "hub", "Hub-1", "hub-01", "hub-*", "hub-1/other", "hub-1\nhub-2"},
		"step":       {"unknown-secret-step"},
	} {
		for _, value := range values {
			t.Run(key+"/"+strings.ReplaceAll(value, "/", "_"), func(t *testing.T) {
				api := &layoutAPI{cm: layoutConfig(map[string]string{key: value})}
				_, err := layoutstep.Observe(t.Context(), api.client(t), "hub")
				require.ErrorContains(t, err, key)
				if key == "step" {
					require.NotContains(t, err.Error(), value)
				}
			})
		}
	}
}
