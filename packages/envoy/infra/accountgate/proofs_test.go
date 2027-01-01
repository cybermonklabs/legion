package accountgate_test

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/accountgatetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natslevel"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

// Before a deploy writes the hub's StatefulSet, both proofs go and all else of the ConfigMap stays. A
// ConfigMap that is not there holds no proof. A refusal names the ConfigMap and the rights that it needs.
func TestAccountGateCompareWithdrawsBothProofsOfAHub(t *testing.T) {
	t.Parallel()
	kube := accountgatetest.NewKube(t)
	withdraw := func() error {
		return accountgate.Withdraw(testwait.Context(t), kube.Kubeconfig, accountgatetest.Namespace, clock.Real())
	}
	standing := map[string]string{natsproof.LayoutKey: "example", natsproof.ApartKey: "example", "other": "kept"}
	kube.SetProofs(accountgatetest.Namespace, standing)
	require.NoError(t, withdraw())
	require.Equal(t, map[string]string{"other": "kept"}, kube.Proofs(accountgatetest.Namespace))

	kube.SetProofs(accountgatetest.Namespace, standing)
	for _, method := range []string{"GET", "PUT"} {
		kube.Refuse(method, "configmaps", accountgatetest.Namespace, natsproof.ProofsConfigMap, http.StatusForbidden)
		err := withdraw()
		require.ErrorContains(t, err, accountgatetest.Namespace+"/"+natsproof.ProofsConfigMap)
		require.ErrorContains(t, err, "get and update")
		kube.Refuse(method, "configmaps", accountgatetest.Namespace, natsproof.ProofsConfigMap, 0)
	}
	kube.Delete("configmaps", accountgatetest.Namespace, natsproof.ProofsConfigMap)
	require.NoError(t, withdraw())
	require.Nil(t, kube.Proofs(accountgatetest.Namespace))
}

// Another program that writes the ConfigMap at the same time does not keep the proofs there.
func TestAccountGateCompareWithdrawalOutlastsAnotherWriter(t *testing.T) {
	t.Parallel()
	kube := accountgatetest.NewKube(t)
	kube.SetProofs(accountgatetest.Namespace, map[string]string{natsproof.LayoutKey: "example", natsproof.ApartKey: "example", "other": "kept"})
	kube.RaceProofs(2)
	require.NoError(t, accountgate.Withdraw(testwait.Context(t), kube.Kubeconfig, accountgatetest.Namespace, clock.Real()))
	require.Equal(t, map[string]string{"other": "kept"}, kube.Proofs(accountgatetest.Namespace))
}

// A cluster that does not answer ends the withdrawal at its own limit, with an error that names no address.
func TestAccountGateCompareWithdrawalEndsWhereTheClusterDoesNotAnswer(t *testing.T) {
	t.Parallel()
	asked := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	kubeconfig := "apiVersion: v1\nkind: Config\ncurrent-context: example\ncontexts:\n- name: example\n  context: {cluster: example, user: example}\nclusters:\n- name: example\n  cluster: {server: " + server.URL + "}\nusers:\n- name: example\n  user: {token: example}\n"
	now := clocktest.Held()
	ended := make(chan error, 1)
	go func() {
		ended <- accountgate.Withdraw(testwait.Context(t), kubeconfig, accountgatetest.Namespace, now)
	}()
	<-asked
	now.Advance(time.Minute)
	err := <-ended
	require.ErrorContains(t, err, "within a minute")
	require.NotContains(t, err.Error(), server.Listener.Addr().(*net.TCPAddr).IP.String())
}

func (s *stack) compareAsJob(extra ...string) (code int, stdout, stderr string) {
	s.t.Helper()
	args := append([]string{"--namespace", accountgatetest.Namespace, "--statefulset", accountgatetest.StatefulSet, "--service", accountgatetest.Service}, extra...)
	var out, diagnostic bytes.Buffer
	code = accountgate.Command(testwait.Context(s.t), args, &out, &diagnostic, s.OpenAsJob)
	accountgatetest.RequireNoPrivate(s.t, out.String()+diagnostic.String())
	return code, out.String(), diagnostic.String()
}

// The Job's command alone passes a right hub, and exits 1 for a server that runs another account. It reads
// no more than the Job's Role lets it, and signs in to no server.
func TestAccountGateCompareCommandReadsTheServersAndSignsInNowhere(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	before := s.Connections()
	code, stdout, stderr := s.compareAsJob()
	require.Zero(t, code, stderr)
	require.Empty(t, stderr)
	require.Contains(t, stdout, s.Digest(text))
	require.NotContains(t, s.Proofs(accountgatetest.Namespace), natsproof.LayoutKey)

	s.Give(1, strings.Replace(text, "accounts {\n", "accounts {\n  EXAMPLE_NEW {}\n", 1))
	code, stdout, stderr = s.compareAsJob()
	require.Equal(t, 1, code)
	require.Empty(t, stdout)
	for line := range strings.Lines(stderr) {
		require.True(t, strings.HasPrefix(line, "envoy-infra accounts-compare: "), line)
	}
	require.Contains(t, stderr, accountgatetest.Members[1])
	require.Contains(t, stderr, "EXAMPLE_NEW")

	code, _, stderr = s.compareAsJob("--monitor-port", "1", "--timeout", shortLimit.String())
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "did not answer")
	require.Equal(t, before, s.Connections(), "the connections that the servers have taken")
}

// The API of these tests holds the Job to its Role: it answers what that gives, and refuses any other
// object and any write. So a comparison that passes here asks for no more.
func TestAccountGateCompareJobIsHeldToItsRole(t *testing.T) {
	t.Parallel()
	s, ctx := newStack(t), testwait.Context(t)
	client, err := s.OpenAsJob()
	require.NoError(t, err)
	set, err := client.AppsV1().StatefulSets(accountgatetest.Namespace).Get(ctx, accountgatetest.StatefulSet, metav1.GetOptions{})
	require.NoError(t, err)
	_, err = client.AppsV1().StatefulSets(accountgatetest.Namespace).Update(ctx, set, metav1.UpdateOptions{})
	require.True(t, apierrors.IsForbidden(err), err)
	_, err = client.AppsV1().StatefulSets(accountgatetest.Namespace).List(ctx, metav1.ListOptions{})
	require.True(t, apierrors.IsForbidden(err), err)
	_, err = client.CoreV1().Pods(accountgatetest.Namespace).Get(ctx, accountgatetest.Members[0], metav1.GetOptions{})
	require.True(t, apierrors.IsForbidden(err), err)
	_, err = client.AppsV1().StatefulSets(accountgatetest.Namespace).Get(ctx, "another", metav1.GetOptions{})
	require.True(t, apierrors.IsForbidden(err), err)
	_, err = client.CoreV1().Endpoints(accountgatetest.Namespace).Get(ctx, "another", metav1.GetOptions{})
	require.True(t, apierrors.IsForbidden(err), err)
	_, err = client.CoreV1().ConfigMaps(accountgatetest.JobNamespace).Get(ctx, "another", metav1.GetOptions{})
	require.True(t, apierrors.IsForbidden(err), err)
	require.Len(t, s.JobRequests(), 7)
	require.Empty(t, s.Requests(), "requests that count as the deploy's")
}

// The command compares a hub that has a login level and no accounts, as a repair of it can need. An account
// that one server has beside the file is found.
func TestAccountGateCompareCommandReadsAHubWithALoginLevelAndNoAccounts(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.WithoutAccounts(natslevel.MetadataKey, "1")
	s.Roll(text, 0)
	code, stdout, stderr := s.compareAsJob()
	require.Zero(t, code, stderr)
	require.Contains(t, stdout, s.Digest(text))
	s.Give(0, text+"accounts {\n  EXAMPLE_NEW {}\n}\n")
	code, _, stderr = s.compareAsJob()
	require.Equal(t, 1, code)
	require.Contains(t, stderr, accountgatetest.Members[0])
	require.Contains(t, stderr, "EXAMPLE_NEW")
}

func TestAccountGateCompareCommandRefusesAnotherCommandLine(t *testing.T) {
	t.Parallel()
	named := []string{"--namespace", "a", "--statefulset", "b", "--service", "c"}
	for _, args := range [][]string{nil, named[:4], append(named, "word"), append(named, "--monitor-port", "0"), append(named, "--monitor-port", "x"), append(named, "--timeout", "0s"), append(named, "--other")} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, accountgate.Command(t.Context(), args, &stdout, &stderr, func() (kubernetes.Interface, error) {
			t.Error("it opened the cluster")
			return nil, nil
		}), args)
		require.Empty(t, stdout.String())
		require.Contains(t, stderr.String(), "usage: envoy-infra accounts-compare")
	}
}
