//go:build natslive

package logmove

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
	"github.com/sjawhar/envoy/natsgrant"
)

func deployment(t *testing.T) *fake.Clientset {
	t.Helper()
	kube := fake.NewClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "envoy-log", Namespace: "envoy"}, Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeExternalName, ExternalName: "old", Ports: []corev1.ServicePort{{Port: 4222}}}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "envoy-listener", Namespace: "envoy"}, Spec: appsv1.DeploymentSpec{Replicas: new(int32(2))}, Status: appsv1.DeploymentStatus{Replicas: 2, ReadyReplicas: 2}},
	)
	deployments := appsv1.SchemeGroupVersion.WithResource("deployments")
	kube.PrependReactor("patch", "deployments", func(action kubetesting.Action) (bool, runtime.Object, error) {
		_, after, err := kubetesting.ObjectReaction(kube.Tracker())(action)
		if err != nil {
			return true, nil, err
		}
		is := after.(*appsv1.Deployment)
		is.Status = appsv1.DeploymentStatus{Replicas: *is.Spec.Replicas, ReadyReplicas: *is.Spec.Replicas}
		return true, is, kube.Tracker().Update(deployments, is, "envoy")
	})
	return kube
}

func TestTheNameTurnsAndTheListenerStopsAndStarts(t *testing.T) {
	t.Parallel()
	kube := deployment(t)
	c := &Cluster{Kube: kube, Namespace: "envoy", Service: "envoy-log", OldName: "old", NewName: "new", Webhooks: "envoy-listener"}
	for _, on := range []bool{true, false, false, true, true} {
		require.NoError(t, (&Cluster{Kube: kube, Namespace: "envoy", Webhooks: "envoy-listener"}).Listener(t.Context(), on))
		stands, err := kube.AppsV1().Deployments("envoy").Get(t.Context(), "envoy-listener", metav1.GetOptions{})
		require.NoError(t, err)
		require.Equal(t, map[bool]int32{true: 2, false: 0}[on], stands.Status.ReadyReplicas)
		require.Equal(t, map[bool]string{true: "", false: "2"}[on], stands.Annotations[podsNote])
	}
	for _, toNew := range []bool{true, true, false} {
		require.NoError(t, c.Name(t.Context(), toNew))
		service, err := kube.CoreV1().Services("envoy").Get(t.Context(), "envoy-log", metav1.GetOptions{})
		require.NoError(t, err)
		require.Equal(t, map[bool]string{true: "new", false: "old"}[toNew], service.Spec.ExternalName)
		require.Len(t, service.Spec.Ports, 1)
	}
}

// Once the time for it is up, the cluster answers nothing any more, and the command still says how far the pods are.
func TestAListenerThatDoesNotStartIsNamed(t *testing.T) {
	t.Parallel()
	kube := fake.NewClientset(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "envoy-listener", Namespace: "envoy"}, Spec: appsv1.DeploymentSpec{Replicas: new(int32(2))}, Status: appsv1.DeploymentStatus{Replicas: 2, ReadyReplicas: 1}})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	kube.PrependReactor("get", "deployments", func(kubetesting.Action) (bool, runtime.Object, error) { return ctx.Err() != nil, nil, ctx.Err() })
	err := (&Cluster{Kube: kube, Namespace: "envoy", Webhooks: "envoy-listener"}).Listener(ctx, true)
	require.ErrorContains(t, err, "the Deployment envoy-listener has 2 pods of which 1 are ready, and not 2")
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

// A program that comes back to the old servers is sent away again, an agent's own connection and the one the
// move reads the old stores through are left alone, and whoever else stays at the end is named.
func TestTheOldServersSendTheProgramsAway(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartClusterConfig(t, 3, `
accounts {
  $SYS { users: [{user: connection-cut, password: x}] }
  ALL { jetstream: enabled, users: [{user: anyone, password: x}, {user: dispatch, password: x}, {user: mover, password: x}, {user: "session/one", password: x}] }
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
	mover := dial(1, "mover", nats.NoReconnect())
	var mu sync.Mutex
	var said []string
	c := &Cluster{System: dial(0, "connection-cut"), Old: mover, LeaveFor: 2 * time.Second, LeaveEvery: 200 * time.Millisecond, Say: func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		said = append(said, fmt.Sprintf(format, args...))
	}}
	require.NoError(t, c.Leave(t.Context()))
	testwait.Until(t, "the program without a way back to be gone", func() (string, bool) { return gone.Status().String(), gone.IsClosed() })
	require.True(t, agent.IsConnected(), "the agent's connection")
	require.True(t, mover.IsConnected(), "the move's own connection")
	require.Greater(t, len(back), 1, "how often the program came back and was sent away again")
	require.Contains(t, said, `still on the old servers: "dispatch" with 1 connections`)
	require.NotContains(t, strings.Join(said, "\n"), "mover")
}

// The servers give no answer to a request that the login has no right to, and none reaches a login that may not
// listen. The command names the login and the right, and does not wait for an answer.
func TestARefusedRightIsNamed(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, `
accounts {
  $SYS { users: [{user: connection-cut, password: x, permissions: {publish: {deny: "$SYS.REQ.SERVER.*.KICK"}}}, {user: blind, password: x, permissions: {publish: {deny: ">"}}}] }
  ALL { jetstream: enabled, users: [{user: anyone, password: x}, {user: mover, password: x, permissions: {publish: {deny: ["$JS.API.STREAM.CREATE.>", "$JS.API.CONSUMER.MSG.NEXT.>"]}}}, {user: deaf, password: x, permissions: {subscribe: {deny: "_INBOX.>"}}}] }
}
no_auth_user: anyone
`, []string{"-js"}, true)
	dial := func(user string) *nats.Conn {
		conn, err := nats.Connect(url, nats.UserInfoHandler(func() (string, string) { return user, "x" }), nats.CustomInboxPrefix("_INBOX.move"), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		return conn
	}
	refused := func(user, right string, do func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		err := do(ctx)
		require.ErrorContains(t, err, "the servers refuse the login "+user)
		require.ErrorContains(t, err, right)
		require.NoError(t, ctx.Err(), "the command waited until its time was up")
	}
	refused("mover", `"$JS.API.STREAM.CREATE.LOG"`, func(ctx context.Context) error {
		return createStream(ctx, Conn{dial("mover")}, settings{"name": "LOG", "subjects": []string{"log"}})
	})
	refused("mover", `"$JS.API.CONSUMER.MSG.NEXT.LOG.one"`, func(ctx context.Context) error {
		_, err := Conn{dial("mover")}.Fetch(ctx, apiPrefix+"CONSUMER.MSG.NEXT.LOG.one", []byte(`{"batch":1}`), 1)
		return err
	})
	refused("deaf", "Subscription to", func(ctx context.Context) error {
		_, err := readStream(ctx, Conn{dial("deaf")}, "LOG")
		return err
	})
	dial("anyone")
	refused("connection-cut", ".KICK", (&Cluster{System: dial("connection-cut"), LeaveFor: time.Second, LeaveEvery: time.Second, Say: t.Logf}).Leave)
	refused("blind", natsgrant.HoldCensusConnz, (&Cluster{System: dial("blind"), LeaveFor: time.Second, LeaveEvery: time.Second, Say: t.Logf}).Leave)
}
