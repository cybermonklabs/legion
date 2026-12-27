package writerhold

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/portforward"
)

// The declared servers are the StatefulSet's pods by the ordinals its controller gives them: from
// spec.ordinals.start, replicas of them. A StatefulSet whose ordinals start at 3 runs envoy-nats-3
// to envoy-nats-5, and a reader that counted from 0 would read pods that do not exist and miss
// every one that does. The render reader and KubeHub.Servers each read exactly the row's names. It
// fails when either counts from 0 whatever the StatefulSet says.
func TestTheDeclaredPodsFollowTheOrdinalsStart(t *testing.T) {
	replicas := int32(3)
	for _, row := range []struct {
		name     string
		ordinals *appsv1.StatefulSetOrdinals
		want     []string
	}{
		{"no ordinals", nil, []string{"envoy-nats-0", "envoy-nats-1", "envoy-nats-2"}},
		{"ordinals from 3", &appsv1.StatefulSetOrdinals{Start: 3}, []string{"envoy-nats-3", "envoy-nats-4", "envoy-nats-5"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			set := &appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Namespace: DefaultNamespace, Name: DefaultStatefulSet},
				Spec:       appsv1.StatefulSetSpec{Replicas: &replicas, Ordinals: row.ordinals},
			}
			hub := KubeHub{Client: fake.NewClientset(set), Namespace: DefaultNamespace, StatefulSet: DefaultStatefulSet}
			pods, err := hub.Servers(t.Context())
			require.NoError(t, err)
			require.Equal(t, row.want, pods, "KubeHub.Servers")
			named, err := statefulSetPods(set)
			require.NoError(t, err)
			require.Equal(t, row.want, named, "the render reader's pods")
		})
	}
}

// A port-forward's local address is read from its forwarder's answer, one local port: an answer
// with an error is refused naming that error, and one that lists no port, or more than one, is
// refused naming how many it listed, never with a trailing "<nil>". The control is the two cases
// as one message, which ended "answered no local port: <nil>" for a list of the wrong length.
func TestAForwardThatAnswersNoOnePortSaysWhy(t *testing.T) {
	address, err := forwardedAddress("envoy", "envoy-nats-0", MonitorPort, []portforward.ForwardedPort{{Local: 40001, Remote: MonitorPort}}, nil)
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1:40001", address)

	_, err = forwardedAddress("envoy", "envoy-nats-0", MonitorPort, nil, errors.New("the listener closed"))
	require.ErrorContains(t, err, "the listener closed")
	for _, ports := range [][]portforward.ForwardedPort{nil, {{Local: 40001}, {Local: 40002}}} {
		_, err := forwardedAddress("envoy", "envoy-nats-0", MonitorPort, ports, nil)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "<nil>", "the refusal of %d ports", len(ports))
		require.Contains(t, err.Error(), "envoy/envoy-nats-0:8222")
	}
}
