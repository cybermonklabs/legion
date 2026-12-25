package authreplicas_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/authreplicas"
)

const (
	brokerNamespace = "example-broker"
	authNamespace   = "example-auth"
	authName        = "auth"
)

func deployment(namespace string, grace *int64) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: authName, Namespace: namespace, UID: types.UID(namespace + "-deployment")},
		Spec:       appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{TerminationGracePeriodSeconds: grace}}},
	}
}

func replicaSet(namespace, hash string, replicas int32, images ...string) *appsv1.ReplicaSet {
	controller := true
	set := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: authName + "-" + hash, Namespace: namespace, UID: types.UID(namespace + "-" + hash), Generation: 1,
			Labels:          map[string]string{appsv1.DefaultDeploymentUniqueLabelKey: hash},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: authName, UID: types.UID(namespace + "-deployment"), Controller: &controller}},
		},
		Status: appsv1.ReplicaSetStatus{Replicas: replicas},
	}
	for _, image := range images {
		set.Spec.Template.Spec.Containers = append(set.Spec.Template.Spec.Containers, corev1.Container{Name: "c", Image: image})
	}
	return set
}

func terminating(set *appsv1.ReplicaSet, pods int32) *appsv1.ReplicaSet {
	set.Status.TerminatingReplicas = &pods
	return set
}

// waited is the wait between the two reads: it runs between instead of sleeping.
type waited struct {
	clock.Clock
	between func()
	slept   []time.Duration
}

func (w *waited) Sleep(ctx context.Context, d time.Duration) error {
	w.slept = append(w.slept, d)
	if w.between != nil {
		w.between()
	}
	return ctx.Err()
}

type cluster struct {
	t      *testing.T
	client *fake.Clientset
	wait   *waited
}

func newCluster(t *testing.T, objects ...runtime.Object) *cluster {
	return &cluster{t: t, client: fake.NewClientset(objects...), wait: &waited{Clock: clock.Real()}}
}

func (c *cluster) reader(namespaces ...string) authreplicas.Reader {
	r := authreplicas.Reader{MaxGrace: 4 * time.Minute, Clock: c.wait}
	for _, namespace := range namespaces {
		r.Deployments = append(r.Deployments, authreplicas.Deployment{Client: c.client, Namespace: namespace, Name: authName})
	}
	return r
}

func (c *cluster) update(namespace, hash string, change func(*appsv1.ReplicaSet)) {
	c.t.Helper()
	sets := c.client.AppsV1().ReplicaSets(namespace)
	set, err := sets.Get(c.t.Context(), authName+"-"+hash, metav1.GetOptions{})
	require.NoError(c.t, err)
	change(set)
	_, err = sets.Update(c.t.Context(), set, metav1.UpdateOptions{})
	require.NoError(c.t, err)
}

func (c *cluster) create(set *appsv1.ReplicaSet) {
	c.t.Helper()
	_, err := c.client.AppsV1().ReplicaSets(set.Namespace).Create(c.t.Context(), set, metav1.CreateOptions{})
	require.NoError(c.t, err)
}

func (c *cluster) remove(namespace, hash string) {
	c.t.Helper()
	require.NoError(c.t, c.client.AppsV1().ReplicaSets(namespace).Delete(c.t.Context(), authName+"-"+hash, metav1.DeleteOptions{}))
}

func running(sets []authreplicas.ReplicaSet) map[string]bool {
	out := map[string]bool{}
	for _, set := range sets {
		out[set.String()] = set.Runs
	}
	return out
}

func TestTheReaderListsEveryReplicaSetOfEachDeployment(t *testing.T) {
	t.Parallel()
	stranger := replicaSet(brokerNamespace, "stranger", 3)
	stranger.OwnerReferences[0].UID = "another-deployment"
	orphan := replicaSet(brokerNamespace, "orphan", 3)
	orphan.OwnerReferences = nil
	c := newCluster(t,
		deployment(brokerNamespace, nil), replicaSet(brokerNamespace, "old", 0, "old@digest"), replicaSet(brokerNamespace, "new", 2, "new@digest", "side@digest"), stranger, orphan,
		deployment(authNamespace, nil), terminating(replicaSet(authNamespace, "leaving", 0), 1), terminating(replicaSet(authNamespace, "gone", 0), 0),
	)
	sets, err := c.reader(brokerNamespace, authNamespace).Read(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]bool{
		"example-broker/auth-old": false, "example-broker/auth-new": true,
		"example-auth/auth-leaving": true, "example-auth/auth-gone": false,
	}, running(sets))
	for _, set := range sets {
		if set.Hash == "new" {
			require.Equal(t, []string{"new@digest", "side@digest"}, set.Images)
			require.Equal(t, int64(1), set.Generation)
			require.Equal(t, "example-broker/auth", set.Deployment.String())
		}
	}
}

func TestAReplicaSetThatHadAPodAtEitherReadRuns(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]struct{ first, second appsv1.ReplicaSetStatus }{
		"a pod at the first read alone":           {first: appsv1.ReplicaSetStatus{Replicas: 1}},
		"a pod at the second read alone":          {second: appsv1.ReplicaSetStatus{Replicas: 1}},
		"a terminating pod at the first read":     {first: appsv1.ReplicaSetStatus{TerminatingReplicas: new(int32(1))}},
		"a terminating pod at the second read":    {second: appsv1.ReplicaSetStatus{TerminatingReplicas: new(int32(1))}},
		"terminating pods, zero where not served": {first: appsv1.ReplicaSetStatus{TerminatingReplicas: new(int32(2))}, second: appsv1.ReplicaSetStatus{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			set := replicaSet(authNamespace, "one", 0)
			set.Status = status.first
			c := newCluster(t, deployment(authNamespace, nil), set)
			c.wait.between = func() { c.update(authNamespace, "one", func(set *appsv1.ReplicaSet) { set.Status = status.second }) }
			sets, err := c.reader(authNamespace).Read(t.Context())
			require.NoError(t, err)
			require.Equal(t, map[string]bool{"example-auth/auth-one": true}, running(sets))
		})
	}
}

func TestTheReaderRefusesTwoReadsThatDiffer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		between func(c *cluster)
		names   string
	}{
		{"a ReplicaSet with no pod made", func(c *cluster) { c.create(replicaSet(authNamespace, "made", 0)) }, "example-auth/auth-made"},
		{"a ReplicaSet with no pod deleted", func(c *cluster) { c.remove(authNamespace, "idle") }, "example-auth/auth-idle"},
		{"a ReplicaSet with no pod scaled and back", func(c *cluster) {
			c.update(authNamespace, "idle", func(set *appsv1.ReplicaSet) { set.Generation += 2 })
		}, "example-auth/auth-idle"},
		{"a running ReplicaSet's spec changed", func(c *cluster) {
			c.update(authNamespace, "live", func(set *appsv1.ReplicaSet) { set.Generation++ })
		}, "example-auth/auth-live"},
		{"a ReplicaSet made again under its name", func(c *cluster) {
			c.remove(authNamespace, "idle")
			again := replicaSet(authNamespace, "idle", 0)
			again.UID = "made-again"
			c.create(again)
		}, "example-auth/auth-idle"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t, deployment(authNamespace, nil), replicaSet(authNamespace, "live", 1), replicaSet(authNamespace, "idle", 0))
			c.wait.between = func() { row.between(c) }
			sets, err := c.reader(authNamespace).Read(t.Context())
			require.ErrorContains(t, err, row.names, "read as %+v", sets)
		})
	}
}

func TestTheReaderWaitsOutTheLongestGraceBetweenItsReads(t *testing.T) {
	t.Parallel()
	graced := func(namespace, hash string, grace int64) *appsv1.ReplicaSet {
		set := replicaSet(namespace, hash, 0)
		set.Spec.Template.Spec.TerminationGracePeriodSeconds = &grace
		return set
	}
	for _, row := range []struct {
		name    string
		objects []runtime.Object
		want    time.Duration
	}{
		{"the default grace", []runtime.Object{deployment(brokerNamespace, nil), replicaSet(brokerNamespace, "one", 1), deployment(authNamespace, nil), replicaSet(authNamespace, "one", 1)}, time.Minute},
		{"a Deployment's template", []runtime.Object{deployment(brokerNamespace, new(int64(90))), replicaSet(brokerNamespace, "one", 1), deployment(authNamespace, nil), replicaSet(authNamespace, "one", 1)}, 2 * time.Minute},
		{"a ReplicaSet with no pod", []runtime.Object{deployment(brokerNamespace, nil), replicaSet(brokerNamespace, "one", 1), deployment(authNamespace, nil), graced(authNamespace, "one", 240)}, 270 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newCluster(t, row.objects...)
			_, err := c.reader(brokerNamespace, authNamespace).Read(t.Context())
			require.NoError(t, err)
			require.Equal(t, []time.Duration{row.want}, c.wait.slept)
		})
	}

	c := newCluster(t, deployment(authNamespace, nil), graced(authNamespace, "one", 241))
	_, err := c.reader(authNamespace).Read(t.Context())
	require.Error(t, err, "a grace longer than the caller counted was waited out")
	require.Empty(t, c.wait.slept)
}

func TestTheReaderRefusesWhatItCannotList(t *testing.T) {
	t.Parallel()
	c := newCluster(t, deployment(brokerNamespace, nil), deployment(authNamespace, nil), replicaSet(authNamespace, "one", 1))
	for name, reader := range map[string]authreplicas.Reader{
		"no Deployment named":             c.reader(),
		"an absent Deployment":            c.reader(authNamespace, "example-absent"),
		"a Deployment with no ReplicaSet": c.reader(authNamespace, brokerNamespace),
	} {
		_, err := reader.Read(t.Context())
		require.Error(t, err, name)
	}
	ctx, cancel := context.WithCancel(t.Context())
	c.wait.between = cancel
	_, err := c.reader(authNamespace).Read(ctx)
	require.ErrorIs(t, err, context.Canceled, "a wait cut short was read as a whole one")
}
