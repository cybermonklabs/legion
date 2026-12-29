package census

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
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
			run := scheduledRun(other, "other-uid", tc.jobHold)
			lists, terminating := 0, 0
			var created []time.Time
			var holds, deletes []string
			var deletedAt, nameFree time.Time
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
					switch {
					case lists == 1:
						return false
					case lists == 2:
						w.fixture.AddJob(run, "", w.deps.clock.Now())
					case lists == 5 && !tc.wantDelete:
						w.fixture.AddJob(run, batchv1.JobComplete, w.deps.clock.Now())
					}
					listed := w.answerJobs(out, r)
					own := slices.IndexFunc(listed, func(job batchv1.Job) bool { return job.UID == "job-1" })
					if own < 0 && nameFree.IsZero() {
						nameFree = w.deps.clock.Now()
					}
					if own >= 0 && listed[own].DeletionTimestamp != nil {
						terminating++
					}
					return true
				case r.Method == http.MethodDelete:
					deleted := w.deletedJob(r)
					deletes = append(deletes, deleted)
					if deleted == other+" other-uid" {
						deletedAt = w.deps.clock.Now()
					}
				}
				return false
			}
			result := w.run(t)
			require.NotNil(t, result.Reading, "the second claim gives the reading")
			require.Len(t, created, 2, "the first claim is dropped and a second one made")
			require.Equal(t, []string{"nats-census-read own", "nats-census-read own"}, holds, "each claim carries the caller's own hold")
			if !tc.wantDelete {
				require.Equal(t, []string{"nats-census-read job-1", "nats-census-read job-2"}, deletes, "a run under the caller's own hold is waited for, never deleted")
				require.GreaterOrEqual(t, created[1].Sub(created[0]), 3*time.Second, "the caller waits until its own hold's run is gone")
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
			w.fixture.AddJob(scheduledRun("nats-census-0", "history", "foreign"), batchv1.JobComplete, w.deps.clock.Now().Add(-time.Hour))
			others := []batchv1.Job{scheduledRun("nats-census-1", "active-1", "foreign"), scheduledRun("nats-census-2", "active-2", "")}[:tc.others]
			lists := 0
			var deletes []string
			w.hook = func(_ http.ResponseWriter, r *http.Request) bool {
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs"):
					if lists++; lists == 2 {
						for _, other := range others {
							w.fixture.AddJob(other, "", w.deps.clock.Now())
						}
					}
				case r.Method == http.MethodDelete:
					deletes = append(deletes, w.deletedJob(r))
				}
				return false
			}
			result := w.run(t)
			require.Equal(t, tc.deletes, deletes, "every other active run goes before the caller's own Job, and an ended scheduled run is kept")
			require.NotNil(t, result.Reading, "the caller's last claim gives the reading")
		})
	}
}

func scheduledRun(name string, uid types.UID, hold string) batchv1.Job {
	run := batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, UID: uid, Labels: map[string]string{"app": "nats-census"}}}
	if hold != "" {
		run.Annotations = map[string]string{"envoy-infra.sjawhar.dev/census-hold-id": hold}
	}
	return run
}

func (w *startWorld) answerJobs(out http.ResponseWriter, r *http.Request) []batchv1.Job {
	answer := httptest.NewRecorder()
	w.fixture.ServeHTTP(answer, r)
	var listed batchv1.JobList
	if err := json.Unmarshal(answer.Body.Bytes(), &listed); err != nil {
		w.fault("list: %v", err)
	}
	response(out, answer.Code, listed)
	return listed.Items
}

func (w *startWorld) deletedJob(r *http.Request) string {
	var options metav1.DeleteOptions
	name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	if !w.decode(r, &options) || options.Preconditions == nil || options.Preconditions.UID == nil {
		w.fault("delete of %s without a UID", name)
		return name
	}
	return name + " " + string(*options.Preconditions.UID)
}

func TestCallerWithoutAHoldWaitsForAnotherRunAndDeletesNone(t *testing.T) {
	t.Parallel()
	const other = "nats-census-29000000"
	for _, tc := range []struct {
		name        string
		from, until int
		claims      []int
	}{
		{"running before its create", 1, 3, []int{3}},
		{"running only after its create", 2, 5, []int{1, 5}},
		{"ended before its create", 1, 1, []int{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newStartWorld(t)
			run, began := scheduledRun(other, "other-uid", "foreign"), w.deps.clock.Now().Add(-10*time.Minute)
			lists := 0
			var claims []int
			var deletes []string
			w.hook = func(_ http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodDelete {
					deletes = append(deletes, w.deletedJob(r))
				}
				if !strings.HasSuffix(r.URL.Path, "/jobs") {
					return false
				}
				if r.Method == http.MethodPost {
					claims = append(claims, lists)
					return false
				}
				lists++
				if lists == tc.from {
					w.fixture.AddJob(run, "", began)
				}
				if lists == tc.until {
					w.fixture.AddJob(run, batchv1.JobComplete, began)
				}
				return false
			}
			require.NotNil(t, w.run(t).Reading)
			require.Equal(t, tc.claims, claims, "the caller claims only after a list in which no other run is active")
			require.Equal(t, []string{"nats-census-read job-1", "nats-census-read job-2"}[:len(tc.claims)], deletes, "the caller deletes each of its own Jobs by its UID, and no other run's")
			w.requireNoJobLeft(t)
		})
	}
}
