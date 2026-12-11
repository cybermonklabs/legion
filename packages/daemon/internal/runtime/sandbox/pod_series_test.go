package sandbox

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestPodSeriesRecordsEachStageAndRegistrationOnce(t *testing.T) {
	t.Parallel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	s := podSeries{reg: reg}
	base := time.Now().Add(-time.Minute)
	s.created("pod", "", base)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod", UID: types.UID("uid")}, Status: corev1.PodStatus{Conditions: []corev1.PodCondition{
		{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(base.Add(10*time.Second))},
		{Type: corev1.ContainersReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(base.Add(20*time.Second))},
	}}}
	s.observePod(pod)
	s.observePod(pod)
	s.beginRoleStart("uid", claim.Token("claim"), "create", base)(true)
	s.registered("uid", claim.Token("claim"), base.Add(30*time.Second))
	s.registered("uid", claim.Token("claim"), base.Add(31*time.Second))
	w := httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, want := range []string{
		`legion_pod_start_stage_seconds_count{project="TEST",stage="scheduled"} 1`,
		`legion_pod_start_stage_seconds_sum{project="TEST",stage="scheduled"} 10`,
		`legion_pod_starts_total{outcome="started",project="TEST"} 1`,
		`legion_pod_first_registration_seconds_sum{project="TEST"} 30`,
		`legion_role_start_seconds_sum{kind="create",project="TEST"} 30`,
	} {
		if !strings.Contains(w.Body.String(), want) { t.Errorf("missing %s", want) }
	}
}

func TestRoleRegistrationWaitsForStartWrite(t *testing.T) {
	t.Parallel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	s := podSeries{reg: reg}
	now := time.Now()
	finish := s.beginRoleStart("uid", claim.Token("claim"), "start", now)
	s.registered("uid", claim.Token("claim"), now.Add(time.Second))
	finish(false)
	w := httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(w.Body.String(), `legion_role_start_seconds_count{kind="start",project="TEST"} 0`) {
		t.Fatal("failed write recorded a registration")
	}
	finish = s.beginRoleStart("uid", claim.Token("claim"), "start", now)
	s.registered("uid", claim.Token("claim"), now.Add(2*time.Second))
	finish(true)
	w = httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(w.Body.String(), `legion_role_start_seconds_sum{kind="start",project="TEST"} 2`) {
		t.Fatal("successful write lost fast registration")
	}
}
