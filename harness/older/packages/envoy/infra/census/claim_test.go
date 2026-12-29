package census

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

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
			first := w.deps.clock.Now()
			name := "nats-census-read"
			if tc.scheduled {
				name = "nats-census-123"
			}
			present := true
			deleted := false
			var deletedAt, createdAt time.Time
			var options metav1.DeleteOptions
			job := batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("other-uid"), Annotations: map[string]string{"envoy-infra.sjawhar.dev/census-hold-id": tc.jobHold}}}
			if tc.ended {
				job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(first)}}
				job.Status.CompletionTime = &job.Status.Conditions[0].LastTransitionTime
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
					w.decode(r, &options)
					present = false
					deleted = true
					deletedAt = w.deps.clock.Now()
					response(out, 200, metav1.Status{Status: "Success"})
					return true
				}
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs") && createdAt.IsZero() {
					createdAt = w.deps.clock.Now()
				}
				return false
			}
			result := w.run(t)
			require.Equal(t, tc.wantDelete, deleted)
			if tc.wantDelete {
				require.NotNil(t, options.Preconditions)
				require.EqualValues(t, "other-uid", *options.Preconditions.UID)
				require.Equal(t, metav1.DeletePropagationForeground, *options.PropagationPolicy)
				require.Equal(t, first, deletedAt, "a hold caller deletes the Job before any wait")
				require.LessOrEqual(t, createdAt.Sub(deletedAt), time.Second, "a hold caller creates within one poll of the delete")
			} else {
				require.NotContains(t, w.sent(), "DELETE /apis/batch/v1/namespaces/census/jobs/"+name)
			}
			if !tc.ended && !tc.wantDelete {
				noReading(t, result, ReasonRunningCensus)
			} else {
				require.NotNil(t, result.Reading)
			}
		})
	}
}

func TestStartUIDConflictNeverForceDeletesReplacement(t *testing.T) {
	w := newStartWorld(t)
	w.req.HoldID = "own"
	var deletes []metav1.DeleteOptions
	w.hook = func(out http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs") {
			response(out, 200, batchv1.JobList{Items: []batchv1.Job{{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-read", UID: "old", Annotations: map[string]string{}}, Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(w.deps.clock.Now().Add(-time.Hour))}}}}}})
			return true
		}
		if r.Method == http.MethodDelete {
			var options metav1.DeleteOptions
			w.decode(r, &options)
			deletes = append(deletes, options)
			kubeStatus(out, 409, "Conflict")
			return true
		}
		return false
	}
	result := w.run(t)
	noReading(t, result, ReasonRunningCensus)
	require.Contains(t, result.NoReading.Message, "nats-census-read")
	require.NotEmpty(t, deletes)
	for _, options := range deletes {
		require.NotNil(t, options.Preconditions, "a delete without the UID precondition can delete a replacement")
		require.EqualValues(t, "old", *options.Preconditions.UID)
	}
	require.Zero(t, w.fixture.Effects().Jobs)
}

func TestStartSimultaneousClaimsLeaveOneJob(t *testing.T) {
	w := newStartWorld(t)
	var mu sync.Mutex
	active, maxActive, conflicts, creates := 0, 0, 0, 0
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
	w.requireNoFaults(t)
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
	for reason, want := range map[string]ReasonCode{"BackoffLimitExceeded": ReasonJobFailed, "DeadlineExceeded": ReasonJobDeadline} {
		t.Run(reason, func(t *testing.T) {
			w := newStartWorld(t)
			w.fixture.SetJobFailure(reason)
			noReading(t, w.run(t), want)
			require.Equal(t, 1, w.fixture.Effects().Deletes)
		})
	}
}

func TestStartGivesNoReadingWhereItsFinishedJobCannotBeDeleted(t *testing.T) {
	t.Parallel()
	w := newStartWorld(t)
	w.hook = func(out http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodDelete {
			return false
		}
		kubeStatus(out, http.StatusForbidden, "Forbidden")
		return true
	}
	result := w.run(t)
	noReading(t, result, ReasonCensusOutput)
	require.Equal(t, "finished census Job could not be deleted by its original UID", result.NoReading.Message)
}

func TestStartReplacementUIDIsNeitherReadNorDeleted(t *testing.T) {
	w := newStartWorld(t)
	w.hook = func(out http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs/nats-census-read") {
			endedAt := metav1.NewTime(w.deps.clock.Now())
			response(out, 200, batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{Name: "nats-census-read", UID: "replacement"},
				Status: batchv1.JobStatus{
					CompletionTime: &endedAt,
					Conditions:     []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, LastTransitionTime: endedAt}},
				},
			})
			return true
		}
		return false
	}
	result := w.run(t)
	noReading(t, result, ReasonRunningCensus)
	require.Contains(t, result.NoReading.Message, "replaced")
	require.Zero(t, w.fixture.Effects().Deletes)
	for _, request := range w.sent() {
		require.NotContains(t, request, "/log")
	}
}
