package roleservice_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/roleservice"
)

const (
	scalePath = "/apis/apps/v1/namespaces/envoy/deployments/envoy-role-service/scale"
	ceiling   = time.Minute
	apart     = ceiling + roleservice.Margin
)

// api is an API server as the held command's Role leaves it: it serves the get and the merge patch
// of one Deployment's scale, and refuses every other request, the scale's update among them. It
// takes a patch only at the resource version it holds, as the API server does.
type api struct {
	mu      sync.Mutex
	scale   *autoscalingv1.Scale
	version int
	// refuse answers a request of method in place of the API's own answer.
	refuse map[string]*apierrors.StatusError
	// beforePatch runs before a patch is judged, as another client's write between a get and the
	// patch does.
	beforePatch func()
	requests    []string
}

func deployments() schema.GroupResource {
	return schema.GroupResource{Group: "apps", Resource: "deployments"}
}

func (a *api) set(change func(*autoscalingv1.Scale)) {
	a.version++
	change(a.scale)
	a.scale.ResourceVersion = "v" + string(rune('0'+a.version))
}

func (a *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.requests = append(a.requests, r.Method)
	answer := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	fail := func(err *apierrors.StatusError) { answer(int(err.ErrStatus.Code), err.ErrStatus) }
	switch refused := a.refuse[r.Method]; {
	case refused != nil:
		fail(refused)
	case r.URL.Path != scalePath || r.Method != http.MethodGet && r.Method != http.MethodPatch:
		fail(apierrors.NewForbidden(deployments(), roleservice.Deployment, errors.New(r.Method+" of "+r.URL.Path+" is not granted")))
	case a.scale == nil:
		fail(apierrors.NewNotFound(deployments(), roleservice.Deployment))
	case r.Method == http.MethodGet:
		answer(http.StatusOK, a.scale)
	default:
		if a.beforePatch != nil {
			a.beforePatch()
		}
		var patch struct {
			Metadata struct {
				ResourceVersion string `json:"resourceVersion"`
			} `json:"metadata"`
			Spec struct {
				Replicas *int32 `json:"replicas"`
			} `json:"spec"`
		}
		body := json.NewDecoder(r.Body)
		body.DisallowUnknownFields()
		if err := body.Decode(&patch); err != nil || patch.Spec.Replicas == nil || r.Header.Get("Content-Type") != "application/merge-patch+json" {
			fail(apierrors.NewBadRequest("no merge patch of spec.replicas alone"))
			return
		}
		if held := patch.Metadata.ResourceVersion; held != "" && held != a.scale.ResourceVersion {
			fail(apierrors.NewConflict(deployments(), roleservice.Deployment, errors.New("the object has been modified")))
			return
		}
		a.set(func(scale *autoscalingv1.Scale) { scale.Spec.Replicas = *patch.Spec.Replicas })
		answer(http.StatusOK, a.scale)
	}
}

// stepped is a clock that a sleep moves on at once, running each after it.
type stepped struct {
	clock.Clock
	now  time.Time
	each func(now time.Time)
}

func (s *stepped) Now() time.Time { return s.now }

func (s *stepped) Sleep(ctx context.Context, d time.Duration) error {
	s.now = s.now.Add(d)
	if s.each != nil {
		s.each(s.now)
	}
	return ctx.Err()
}

type rig struct {
	api   *api
	clock *stepped
	scale roleservice.Scale
	// recorded are the readings the stop journaled, with the requests the API had by then.
	recorded []roleservice.Reading
	before   []string
}

var began = time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

// newRig is a role service of replicas pods, whose pods are gone from its status at once after a
// scale to none; a negative count is a stack that does not render it.
func newRig(t *testing.T, replicas int32) *rig {
	t.Helper()
	r := &rig{api: &api{refuse: map[string]*apierrors.StatusError{}}, clock: &stepped{Clock: clock.Real(), now: began}}
	if replicas >= 0 {
		r.api.scale = &autoscalingv1.Scale{
			TypeMeta:   metav1.TypeMeta{APIVersion: "autoscaling/v1", Kind: "Scale"},
			ObjectMeta: metav1.ObjectMeta{Name: roleservice.Deployment, Namespace: roleservice.Namespace},
			Spec:       autoscalingv1.ScaleSpec{Replicas: replicas},
		}
		r.api.set(func(scale *autoscalingv1.Scale) { scale.Status.Replicas = replicas })
	}
	server := httptest.NewServer(r.api)
	t.Cleanup(server.Close)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL, QPS: -1})
	require.NoError(t, err)
	r.scale = roleservice.Scale{Client: client, GraceCeiling: ceiling, Clock: r.clock}
	return r
}

func (r *rig) stop(t *testing.T) error {
	t.Helper()
	return r.scale.Stop(t.Context(), func(_ context.Context, reading roleservice.Reading) error {
		r.recorded = append(r.recorded, reading)
		r.api.mu.Lock()
		defer r.api.mu.Unlock()
		r.before = append([]string{}, r.api.requests...)
		return nil
	})
}

// pods sets the pods that the status counts after each sleep.
func (r *rig) pods(count func(now time.Time) int32) {
	r.clock.each = func(now time.Time) {
		r.api.mu.Lock()
		defer r.api.mu.Unlock()
		r.api.set(func(scale *autoscalingv1.Scale) { scale.Status.Replicas = count(now) })
	}
}

func (r *rig) counts(t *testing.T) (spec, status int32) {
	t.Helper()
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	require.NotNil(t, r.api.scale)
	return r.api.scale.Spec.Replicas, r.api.scale.Status.Replicas
}

// A stop reads the scale, has the count it found journaled before it changes anything, scales the
// Deployment to none and ends once the scale counts no pod at two reads the grace ceiling and a
// margin apart, since the scale counts no pod that is still terminating. It sends gets and patches
// alone, to an API that refuses the scale's update.
//
// Controls: a stop by the scale's update, as kubectl's own scaling makes; one that journals after the
// patch; one that ends at its first read of none.
func TestAStopEndsOnceNoPodCanStillRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, 3)
	scale, err := r.scale.Client.AppsV1().Deployments(roleservice.Namespace).GetScale(t.Context(), roleservice.Deployment, metav1.GetOptions{})
	require.NoError(t, err)
	_, err = r.scale.Client.AppsV1().Deployments(roleservice.Namespace).UpdateScale(t.Context(), roleservice.Deployment, scale, metav1.UpdateOptions{})
	require.True(t, apierrors.IsForbidden(err), "setup: the API takes an update of the scale: %v", err)
	r.api.requests = nil

	gone := began.Add(20 * time.Second)
	r.pods(func(now time.Time) int32 {
		if now.Before(gone) {
			return 2
		}
		return 0
	})
	require.NoError(t, r.stop(t))
	require.Equal(t, []roleservice.Reading{{Replicas: 3}}, r.recorded)
	require.Equal(t, []string{http.MethodGet}, r.before, "the stop changed the scale before the count was journaled")
	spec, _ := r.counts(t)
	require.Zero(t, spec)
	require.False(t, r.clock.now.Before(gone.Add(apart)), "the stop ended %s after the last pod left the count", r.clock.now.Sub(gone))
	require.Subset(t, []string{http.MethodGet, http.MethodPatch}, r.api.requests)
	require.Contains(t, r.api.requests, http.MethodPatch)
}

// A read that counts a pod again, or a scale that another client raised, is no stopped role service:
// the first starts the two reads over, and the second ends the stop.
//
// Controls: a stop that counts two reads of none that are not one after the other; one that reads
// the status alone.
func TestAStopStartsItsTwoReadsOver(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	back := began.Add(apart)
	r.pods(func(now time.Time) int32 {
		if now.Equal(back) {
			return 1
		}
		return 0
	})
	r.api.scale.Status.Replicas = 0
	require.NoError(t, r.stop(t))
	require.False(t, r.clock.now.Before(back.Add(apart)), "the stop counted a read from before a pod was back")

	r = newRig(t, 2)
	r.api.scale.Status.Replicas = 0
	r.clock.each = func(time.Time) {
		r.api.mu.Lock()
		defer r.api.mu.Unlock()
		r.api.set(func(scale *autoscalingv1.Scale) { scale.Spec.Replicas = 2 })
	}
	require.ErrorContains(t, r.stop(t), "scaled to 2")
}

// A stop whose pods stay ends within three times the ceiling and the margin of its patch, naming
// how many it counts, so the caller keeps writers held.
//
// Control: a stop that waits on.
func TestAStopGivesUpOnPodsThatStay(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	r.pods(func(time.Time) int32 { return 1 })
	require.ErrorContains(t, r.stop(t), "1 pod")
	require.LessOrEqual(t, r.clock.now.Sub(began), 3*apart)
}

// On a stack that renders no role service the stop journals that answer and ends, and needs no
// ceiling, since none is rendered there yet.
//
// Control: a stop that asks for the ceiling first.
func TestAStopWithNoRoleServiceIsJournaledAsThat(t *testing.T) {
	t.Parallel()
	r := newRig(t, -1)
	r.scale.GraceCeiling = 0
	require.NoError(t, r.stop(t))
	require.Equal(t, []roleservice.Reading{{Absent: true}}, r.recorded)
	require.Equal(t, []string{http.MethodGet}, r.api.requests)
	require.Equal(t, began, r.clock.now, "the stop waited for no pod")
}

// A stop that cannot go on changes nothing: without the ceiling, once it finds the Deployment; on a
// get the API refuses; and where the count is not journaled. A stop that finds the Deployment at none
// already sends no patch, and waits its two reads out all the same.
//
// Control: a refused get read as no role service.
func TestAStopChangesNothingItCannotRestore(t *testing.T) {
	t.Parallel()
	r := newRig(t, 3)
	r.scale.GraceCeiling = 0
	require.ErrorIs(t, r.stop(t), roleservice.ErrNoGraceCeiling)
	require.Empty(t, r.recorded)
	require.Equal(t, []string{http.MethodGet}, r.api.requests)

	r = newRig(t, 3)
	r.api.refuse[http.MethodGet] = apierrors.NewForbidden(deployments(), roleservice.Deployment, errors.New("not granted"))
	err := r.stop(t)
	require.True(t, apierrors.IsForbidden(err), "%v", err)
	require.Empty(t, r.recorded)
	require.Equal(t, []string{http.MethodGet}, r.api.requests)

	r = newRig(t, 3)
	unwritten := errors.New("the journal was not written")
	require.ErrorIs(t, r.scale.Stop(t.Context(), func(context.Context, roleservice.Reading) error { return unwritten }), unwritten)
	require.Equal(t, []string{http.MethodGet}, r.api.requests)

	r = newRig(t, 0)
	require.NoError(t, r.stop(t))
	require.Equal(t, []roleservice.Reading{{}}, r.recorded)
	require.NotContains(t, r.api.requests, http.MethodPatch)
	require.False(t, r.clock.now.Before(began.Add(apart)))
}

// A start scales the Deployment to the count it is given, by the same get and patch, and sends no
// patch to one that holds that count. One it cannot make is an error, a Deployment that is gone
// among them.
//
// Control: a start by the scale's update.
func TestAStartScalesToTheGivenCount(t *testing.T) {
	t.Parallel()
	r := newRig(t, 0)
	require.NoError(t, r.scale.Start(t.Context(), 3))
	spec, _ := r.counts(t)
	require.EqualValues(t, 3, spec)
	require.Equal(t, []string{http.MethodGet, http.MethodPatch}, r.api.requests)
	require.NoError(t, r.scale.Start(t.Context(), 3))
	require.Equal(t, []string{http.MethodGet, http.MethodPatch, http.MethodGet}, r.api.requests)

	err := newRig(t, -1).scale.Start(t.Context(), 3)
	require.True(t, apierrors.IsNotFound(err), "%v", err)
	r = newRig(t, 0)
	r.api.refuse[http.MethodPatch] = apierrors.NewForbidden(deployments(), roleservice.Deployment, errors.New("not granted"))
	err = r.scale.Start(t.Context(), 3)
	require.True(t, apierrors.IsForbidden(err), "%v", err)
}

// A scale that another client writes between the get and the patch is not overwritten: the stop and
// the start each lose that race, answer the API's conflict and leave the other's count, which the
// journaled one does not name.
//
// Control: a patch that carries no resource version.
func TestALostRaceOverwritesNothing(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(*rig) error{
		"a stop":  func(r *rig) error { return r.stop(t) },
		"a start": func(r *rig) error { return r.scale.Start(t.Context(), 1) },
	} {
		r := newRig(t, 3)
		r.api.beforePatch = func() { r.api.set(func(scale *autoscalingv1.Scale) { scale.Spec.Replicas = 5 }) }
		err := run(r)
		require.True(t, apierrors.IsConflict(err), "%s: %v", name, err)
		spec, _ := r.counts(t)
		require.EqualValues(t, 5, spec, name)
		require.Equal(t, []string{http.MethodGet, http.MethodPatch}, r.api.requests, name)
	}
}
