package census

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestHoldCallerClaimsAgainWhenAnotherRunAppearsAfterItsCreate(t *testing.T) {
	t.Parallel()
	const other = "nats-census-29000000"
	for _, tc := range []struct {
		name, jobHold string
		wantDelete    bool
	}{
		{"foreign hold", "foreign", true},
		{"no hold", "", true},
		{"same hold", "own", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newStartWorld(t)
			w.req.HoldID = "own"
			run := batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: other, UID: "other-uid"}}
			if tc.jobHold != "" {
				run.Annotations = map[string]string{"envoy-infra.sjawhar.dev/census-hold-id": tc.jobHold}
			}
			lists, present := 0, true
			var created []time.Time
			var holds []string
			var deletedAt, nameFree time.Time
			terminating := 0
			var deletes []string
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				jobs := strings.HasSuffix(r.URL.Path, "/jobs")
				switch {
				case r.Method == http.MethodPost && jobs:
					var job batchv1.Job
					if w.decode(r, &job) {
						holds = append(holds, job.Name+" "+job.Annotations["envoy-infra.sjawhar.dev/census-hold-id"])
					}
					created = append(created, w.deps.clock.Now())
				case r.Method == http.MethodGet && jobs:
					lists++
					if lists < 2 {
						return false
					}
					if !present {
						answer := httptest.NewRecorder()
						w.fixture.ServeHTTP(answer, r)
						var listed batchv1.JobList
						if err := json.Unmarshal(answer.Body.Bytes(), &listed); err != nil {
							w.fault("list: %v", err)
						}
						own := false
						for _, job := range listed.Items {
							if job.Name == "nats-census-read" && job.UID == "job-1" {
								own = true
								if job.DeletionTimestamp != nil {
									terminating++
								}
							}
						}
						if !own && nameFree.IsZero() {
							nameFree = w.deps.clock.Now()
						}
						response(out, answer.Code, listed)
						return true
					}
					items := []batchv1.Job{run}
					if lists == 2 {
						items = []batchv1.Job{{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-read", UID: "job-1", Annotations: map[string]string{"envoy-infra.sjawhar.dev/census-hold-id": "own"}}}, run}
					} else if !tc.wantDelete {
						present = false
					}
					response(out, 200, batchv1.JobList{Items: items})
					return true
				case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/jobs/"):
					var options metav1.DeleteOptions
					name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
					if !w.decode(r, &options) || options.Preconditions == nil || options.Preconditions.UID == nil {
						w.fault("delete of %s without a UID", name)
						return false
					}
					deletes = append(deletes, name+" "+string(*options.Preconditions.UID))
					if name != other {
						return false
					}
					if *options.Preconditions.UID != types.UID("other-uid") {
						kubeStatus(out, 409, "Conflict")
						return true
					}
					present, deletedAt = false, w.deps.clock.Now()
					response(out, 200, metav1.Status{Status: "Success"})
					return true
				}
				return false
			}
			result := w.run(t)
			require.NotNil(t, result.Reading, "the second claim gives the reading")
			require.Len(t, created, 2, "the first claim is dropped and a second one made")
			require.Equal(t, []string{"nats-census-read own", "nats-census-read own"}, holds, "each claim carries the caller's own hold")
			if !tc.wantDelete {
				require.Equal(t, []string{"nats-census-read job-1", "nats-census-read job-2"}, deletes, "a run under the caller's own hold is waited for, never deleted")
				require.GreaterOrEqual(t, created[1].Sub(created[0]), 2*time.Second, "the caller waits until its own hold's run is gone")
				return
			}
			require.Equal(t, []string{other + " other-uid", "nats-census-read job-1", "nats-census-read job-2"}, deletes, "the other run goes first, by its own UID, then the caller's own Job")
			require.Equal(t, created[0], deletedAt, "the other run is deleted at once, before any wait")
			require.Equal(t, 1, terminating, "the API server keeps the caller's own deleted Job, and so its fixed name, until its pods are gone")
			require.Equal(t, nameFree, created[1], "the caller creates in the first pass whose list no longer holds its own first Job")
			require.Equal(t, 2*pollInterval, created[1].Sub(deletedAt), "one poll sees the caller's own Job still terminating and the next sees the name free: nothing else is waited for")
		})
	}
}

func TestHoldCallerAfterItsCreateKeepsHistoryAndDeletesEveryOtherRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		others  int
		deletes []string
	}{
		{"ended history alone", 0, []string{"nats-census-read job-1"}},
		{"ended history and two other runs", 2, []string{"nats-census-1 active-1", "nats-census-2 active-2", "nats-census-read job-1", "nats-census-read job-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newStartWorld(t)
			w.req.HoldID = "own"
			ended := metav1.NewTime(w.deps.clock.Now().Add(-time.Hour))
			history := batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{Name: "nats-census-0", UID: "history", Annotations: map[string]string{"envoy-infra.sjawhar.dev/census-hold-id": "foreign"}},
				Status:     batchv1.JobStatus{CompletionTime: &ended, Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: "True", LastTransitionTime: ended}}},
			}
			others := []batchv1.Job{
				{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-1", UID: "active-1", Annotations: map[string]string{"envoy-infra.sjawhar.dev/census-hold-id": "foreign"}}},
				{ObjectMeta: metav1.ObjectMeta{Name: "nats-census-2", UID: "active-2"}},
			}[:tc.others]
			lists := 0
			gone := map[string]bool{}
			var deletes []string
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs"):
					lists++
					answer := httptest.NewRecorder()
					w.fixture.ServeHTTP(answer, r)
					var listed batchv1.JobList
					if err := json.Unmarshal(answer.Body.Bytes(), &listed); err != nil {
						w.fault("list: %v", err)
					}
					if !gone[history.Name] {
						listed.Items = append(listed.Items, history)
					}
					if lists >= 2 {
						for _, other := range others {
							if !gone[other.Name] {
								listed.Items = append(listed.Items, other)
							}
						}
					}
					response(out, answer.Code, listed)
					return true
				case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/jobs/"):
					var options metav1.DeleteOptions
					name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
					if !w.decode(r, &options) || options.Preconditions == nil || options.Preconditions.UID == nil {
						w.fault("delete of %s without a UID", name)
						return false
					}
					deletes = append(deletes, name+" "+string(*options.Preconditions.UID))
					if name == "nats-census-read" {
						return false
					}
					gone[name] = true
					response(out, 200, metav1.Status{Status: "Success"})
					return true
				}
				return false
			}
			result := w.run(t)
			require.Equal(t, tc.deletes, deletes, "every other active run goes before the caller's own Job, and an ended scheduled run is kept")
			require.NotNil(t, result.Reading, "the caller's last claim gives the reading")
		})
	}
}
