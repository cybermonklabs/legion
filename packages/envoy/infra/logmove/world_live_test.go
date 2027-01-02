//go:build natslive

package logmove

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	kubetesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheNameTurnsAndTheListenerStopsAndStarts(t *testing.T) {
	t.Parallel()
	kube := fake.NewClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "envoy-log", Namespace: "envoy"}, Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeExternalName, ExternalName: "old", Ports: []corev1.ServicePort{{Port: 4222}}}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "envoy-listener", Namespace: "envoy"}, Status: appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 1}},
	)
	deployments := appsv1.SchemeGroupVersion.WithResource("deployments")
	kube.PrependReactor("patch", "deployments", func(action kubetesting.Action) (bool, runtime.Object, error) {
		patch := action.(kubetesting.PatchAction)
		require.Equal(t, "scale", patch.GetSubresource())
		pods := int32(1)
		if string(patch.GetPatch()) == `{"spec":{"replicas":0}}` {
			pods = 0
		} else {
			require.JSONEq(t, `{"spec":{"replicas":1}}`, string(patch.GetPatch()))
		}
		after := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "envoy-listener", Namespace: "envoy"}, Status: appsv1.DeploymentStatus{Replicas: pods, ReadyReplicas: pods}}
		return true, after, kube.Tracker().Update(deployments, after, "envoy")
	})
	c := &Cluster{Kube: kube, Namespace: "envoy", Service: "envoy-log", OldName: "old", NewName: "new", Webhooks: "envoy-listener", Pods: 1}
	pods := func() int32 {
		stands, err := kube.AppsV1().Deployments("envoy").Get(t.Context(), "envoy-listener", metav1.GetOptions{})
		require.NoError(t, err)
		return stands.Status.ReadyReplicas
	}
	for _, on := range []bool{false, false, true, true} {
		require.NoError(t, c.Listener(t.Context(), on))
		require.Equal(t, on, pods() == 1)
	}
	for _, toNew := range []bool{true, true, false} {
		require.NoError(t, c.Name(t.Context(), toNew))
		service, err := kube.CoreV1().Services("envoy").Get(t.Context(), "envoy-log", metav1.GetOptions{})
		require.NoError(t, err)
		require.Equal(t, map[bool]string{true: "new", false: "old"}[toNew], service.Spec.ExternalName)
		require.Len(t, service.Spec.Ports, 1)
	}
}

func TestAServerThatIsNotHealthyHoldsTheSwitch(t *testing.T) {
	t.Parallel()
	ill := false
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if ill {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(page.Close)
	c := &Cluster{Health: []string{page.URL}}
	require.NoError(t, c.Healthy(t.Context()))
	ill = true
	require.ErrorContains(t, c.Healthy(t.Context()), "503")
}

// A program that comes back to the old servers is sent away again, an agent's own connection is left alone,
// and whoever stays at the end is named.
func TestTheOldServersSendTheProgramsAway(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartClusterConfig(t, 3, `
accounts {
  $SYS { users: [{user: connection-cut, password: x}] }
  ALL { users: [{user: anyone, password: x}, {user: dispatch, password: x}, {user: "session/one", password: x}] }
}
no_auth_user: anyone
`)
	dial := func(server int, user string, options ...nats.Option) *nats.Conn {
		conn, err := nats.Connect(cluster.Servers[server].URL(), append(options, nats.UserInfo(user, "x"))...)
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		return conn
	}
	back := make(chan struct{}, 100)
	dial(1, "dispatch", nats.MaxReconnects(-1), nats.ReconnectWait(20*time.Millisecond), nats.ReconnectHandler(func(*nats.Conn) { back <- struct{}{} }))
	gone := dial(2, "dispatch", nats.NoReconnect())
	agent := dial(2, "session/one", nats.NoReconnect())
	var mu sync.Mutex
	var said []string
	c := &Cluster{System: dial(0, "connection-cut"), LeaveFor: 2 * time.Second, LeaveEvery: 200 * time.Millisecond, Say: func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		said = append(said, fmt.Sprintf(format, args...))
	}}
	require.NoError(t, c.Leave(t.Context()))
	testwait.Until(t, "the program without a way back to be gone", func() (string, bool) { return gone.Status().String(), gone.IsClosed() })
	require.True(t, agent.IsConnected(), "the agent's connection")
	require.Greater(t, len(back), 1, "how often the program came back and was sent away again")
	require.Contains(t, said, `still on the old servers: "dispatch" with 1 connections`)
}
