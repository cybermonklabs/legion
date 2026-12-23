package census

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/infra/internal/censusfixture"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestStartHoldClaimPreservesSameHoldAndScheduledHistory(t *testing.T) {
	for _, tc := range []struct {
		name, jobHold                string
		ended, scheduled, wantDelete bool
	}{
		{"active foreign", "foreign", false, false, true},
		{"active unheld", "", false, false, true},
		{"active same hold", "own", false, false, false},
		{"scheduled foreign", "foreign", false, true, true},
		{"scheduled same hold", "own", false, true, false},
		{"ended one off same hold", "own", true, false, true},
		{"ended scheduled", "foreign", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newStartWorld(t)
			w.req.HoldID = "own"
			name := "nats-census-read"
			if tc.scheduled {
				name = "nats-census-123"
			}
			present := true
			deleted := false
			job := batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("other-uid"), Annotations: map[string]string{"envoy-infra.sjawhar.dev/census-hold-id": tc.jobHold}}}
			if tc.ended {
				job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(w.deps.clock.Now())}}
			}
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if present && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs") {
					response(out, 200, batchv1.JobList{Items: []batchv1.Job{job}})
					if tc.ended && tc.scheduled {
						present = false
					}
					return true
				}
				if strings.HasSuffix(r.URL.Path, "/jobs/"+name) && r.Method == http.MethodDelete && present {
					var options metav1.DeleteOptions
					require.NoError(t, censusfixture.DecodeObject(r, &options))
					require.EqualValues(t, "other-uid", *options.Preconditions.UID)
					require.Equal(t, metav1.DeletePropagationForeground, *options.PropagationPolicy)
					present = false
					deleted = true
					response(out, 200, metav1.Status{Status: "Success"})
					return true
				}
				return false
			}
			result := w.run(t)
			require.Equal(t, tc.wantDelete, deleted)
			if !tc.wantDelete {
				require.NotContains(t, w.requests, "DELETE /apis/batch/v1/namespaces/census/jobs/"+name)
			}
			if !tc.ended && !tc.wantDelete {
				noReading(t, result, "running_census")
			} else {
				require.NotNil(t, result.Reading)
			}
		})
	}
}

func TestStartUIDConflictNeverForceDeletesReplacement(t *testing.T) {
	w := newStartWorld(t)
	w.req.HoldID = "own"
	deletes := 0
	w.hook = func(out http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs") {
			response(out, 200, batchv1.JobList{Items: []batchv1.Job{{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-read", UID: "old", Annotations: map[string]string{}}, Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(w.deps.clock.Now().Add(-time.Hour))}}}}}})
			return true
		}
		if r.Method == http.MethodDelete {
			deletes++
			var options metav1.DeleteOptions
			require.NoError(t, censusfixture.DecodeObject(r, &options))
			require.NotNil(t, options.Preconditions)
			require.EqualValues(t, "old", *options.Preconditions.UID)
			kubeStatus(out, 409, "Conflict")
			return true
		}
		return false
	}
	result := w.run(t)
	require.Nil(t, result.Reading)
	require.NotNil(t, result.NoReading)
	require.Greater(t, deletes, 0)
	require.Zero(t, w.fixture.Effects().Jobs)
}

func TestStartSimultaneousClaimsLeaveOneJob(t *testing.T) {
	w := newStartWorld(t)
	var mu sync.Mutex
	active, maxActive, conflicts, creates := 0, 0, 0, 0
	// The first create waits for the second, so both starters have listed no Job before either claims.
	bothCreating := make(chan struct{})
	w.hook = func(out http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs") {
			mu.Lock()
			creates++
			switch creates {
			case 1:
				mu.Unlock()
				<-bothCreating
				mu.Lock()
			case 2:
				close(bothCreating)
			}
			defer mu.Unlock()
			recorder := &statusRecorder{ResponseWriter: out, status: 200}
			w.fixture.ServeHTTP(recorder, r)
			if recorder.status == http.StatusCreated {
				active++
				maxActive = max(maxActive, active)
			} else if recorder.status == http.StatusConflict {
				conflicts++
			}
			return true
		}
		if r.Method == http.MethodDelete {
			mu.Lock()
			defer mu.Unlock()
			recorder := &statusRecorder{ResponseWriter: out, status: 200}
			w.fixture.ServeHTTP(recorder, r)
			if recorder.status == http.StatusOK {
				active--
			}
			return true
		}
		return false
	}
	var group sync.WaitGroup
	results := make([]Result, 2)
	errs := make([]error, 2)
	for i := range results {
		group.Add(1)
		go func() { defer group.Done(); results[i], errs[i] = start(t.Context(), w.req, w.deps) }()
	}
	group.Wait()
	for i := range results {
		require.NoError(t, errs[i])
		require.NoError(t, results[i].Validate())
	}
	require.Equal(t, 1, maxActive)
	require.Greater(t, conflicts, 0)
	require.Equal(t, 2, w.fixture.Effects().Jobs)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) { r.status = code; r.ResponseWriter.WriteHeader(code) }

func TestStartReportsEndedOwnJob(t *testing.T) {
	for reason, want := range map[string]string{"BackoffLimitExceeded": "job_failed", "DeadlineExceeded": "job_deadline"} {
		t.Run(reason, func(t *testing.T) {
			w := newStartWorld(t)
			w.fixture.SetJobFailure(reason)
			noReading(t, w.run(t), want)
			require.Equal(t, 1, w.fixture.Effects().Deletes)
		})
	}
}

func TestStartReplacementUIDIsNeitherReadNorDeleted(t *testing.T) {
	w := newStartWorld(t)
	w.hook = func(out http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs/nats-census-read") {
			response(out, 200, batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-read", UID: "replacement"}, Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}})
			return true
		}
		return false
	}
	result := w.run(t)
	require.Nil(t, result.Reading)
	require.NotNil(t, result.NoReading)
	require.Zero(t, w.fixture.Effects().Deletes)
	for _, request := range w.requests {
		require.NotContains(t, request, "/log")
	}
}
