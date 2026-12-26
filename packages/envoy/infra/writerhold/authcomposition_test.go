package writerhold

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/testexec"
)

const (
	routedBrokerNamespace = "example-broker"
	routedCipherNamespace = "example-cipher"
)

type authDeployment struct{ namespace, name string }

var (
	brokerDeployment = authDeployment{routedBrokerNamespace, "envoy-broker"}
	cipherDeployment = authDeployment{routedCipherNamespace, "cipherd"}
)

type authCluster struct {
	name        string
	url         string
	deployments []authDeployment
	grace       int64
	authLog     string

	mu       sync.Mutex
	requests []string
}

func startAuthCluster(t *testing.T, name string, deployments ...authDeployment) *authCluster {
	t.Helper()
	c := &authCluster{name: name, deployments: deployments, grace: 240}
	server := httptest.NewServer(c)
	t.Cleanup(server.Close)
	c.url = server.URL
	return c
}

func (c *authCluster) uid(d authDeployment) types.UID { return types.UID(c.name + "-" + d.name) }

func (c *authCluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.requests = append(c.requests, r.Method+" "+r.URL.Path)
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	for _, d := range c.deployments {
		prefix := "/apis/apps/v1/namespaces/" + d.namespace
		switch r.URL.Path {
		case prefix + "/deployments/" + d.name:
			_ = json.NewEncoder(w).Encode(c.deployment(d))
			return
		case prefix + "/replicasets":
			_ = json.NewEncoder(w).Encode(c.replicaSets(d))
			return
		case prefix + "/replicasets/" + d.name + "-live":
			_ = json.NewEncoder(w).Encode(c.replicaSets(d).Items[0])
			return
		case "/api/v1/namespaces/" + d.namespace + "/pods":
			_ = json.NewEncoder(w).Encode(corev1.PodList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
				Items:    []corev1.Pod{c.pod(d)},
			})
			return
		case "/api/v1/namespaces/" + d.namespace + "/pods/" + d.name + "-live-pod/log":
			_, _ = w.Write([]byte(c.authLog))
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(metav1.Status{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
		Status:   metav1.StatusFailure, Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound,
	})
}

func (c *authCluster) template() corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		TerminationGracePeriodSeconds: &c.grace,
		Containers:                    []corev1.Container{{Name: "auth", Image: "registry.example/auth@sha256:" + strings.Repeat("a", 64)}},
	}}
}

func (c *authCluster) deployment(d authDeployment) appsv1.Deployment {
	return appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Namespace: d.namespace, Name: d.name, UID: c.uid(d)},
		Spec: appsv1.DeploymentSpec{Template: c.template(), Selector: &metav1.LabelSelector{
			MatchLabels: map[string]string{"app": d.name},
		}},
	}
}

func (c *authCluster) replicaSets(d authDeployment) appsv1.ReplicaSetList {
	controller := true
	set := func(suffix string, replicas int32) appsv1.ReplicaSet {
		return appsv1.ReplicaSet{
			TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "ReplicaSet"},
			ObjectMeta: metav1.ObjectMeta{Namespace: d.namespace, Name: d.name + "-" + suffix, UID: c.uid(d) + types.UID("-"+suffix), Generation: 1,
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: d.name, UID: c.uid(d), Controller: &controller}}},
			Spec:   appsv1.ReplicaSetSpec{Template: c.template()},
			Status: appsv1.ReplicaSetStatus{Replicas: replicas},
		}
	}
	return appsv1.ReplicaSetList{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "ReplicaSetList"},
		Items:    []appsv1.ReplicaSet{set("live", 1), set("zero", 0)},
	}
}

func (c *authCluster) pod(d authDeployment) corev1.Pod {
	controller := true
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: d.namespace, Name: d.name + "-live-pod", Labels: map[string]string{"app": d.name},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: d.name + "-live",
				UID: c.uid(d) + "-live", Controller: &controller}}},
		Spec: c.template().Spec,
		Status: corev1.PodStatus{Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
}

func (c *authCluster) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

func twoReadsOf(d authDeployment) []string {
	prefix := "GET /apis/apps/v1/namespaces/" + d.namespace
	read := []string{prefix + "/deployments/" + d.name, prefix + "/replicasets"}
	return append(slices.Clone(read), read...)
}

func useAuthKubeconfig(t *testing.T, current string, clusters ...*authCluster) {
	t.Helper()
	named := []any{}
	contexts := []any{map[string]any{"name": "dangling", "context": map[string]any{"cluster": "absent", "user": "reader"}}}
	for _, c := range clusters {
		named = append(named, map[string]any{"name": c.name, "cluster": map[string]any{"server": c.url}})
		contexts = append(contexts, map[string]any{"name": c.name, "context": map[string]any{"cluster": c.name, "user": "reader", "namespace": "ambient-namespace"}})
	}
	config, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Config", "current-context": current, "clusters": named, "contexts": contexts,
		"users": []any{map[string]any{"name": "reader", "user": map[string]any{}}},
	})
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(file, config, 0o600))
	t.Setenv("KUBECONFIG", file)
}

func authRoute(d authDeployment, kubeContext string) string {
	return `{"deployment":"` + d.name + `","namespace":"` + d.namespace + `","context":"` + kubeContext + `"}`
}

func parsedAuthFlags(t *testing.T, services string, routes []string, extra ...string) HubFlags {
	t.Helper()
	t.Setenv(authServicesInput, services)
	o := streamsOptions{word: "update"}
	flags := flag.NewFlagSet("envoy-infra streams update", flag.ContinueOnError)
	o.register(flags)
	args := []string{"--broker-url", "https://broker.example", "--verify-keys", "AAAA", "--signing-key-secret", "projects/example/secrets/hold",
		authFloorInput, floorCommit, "--barrier-capture", "--auth-deployment", routedBrokerNamespace + "/envoy-broker"}
	for _, route := range routes {
		args = append(args, "--auth-target", route)
	}
	var stdout, stderr bytes.Buffer
	require.Equal(t, -1, o.parse(flags, append(args, extra...), &stdout, &stderr), stderr.String())
	o.authInputs = o.authReadInputs()
	return o.HubFlags
}

type recordedWaits struct {
	clock.Clock
	waits []time.Duration
}

func (c *recordedWaits) Sleep(ctx context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	return ctx.Err()
}

func TestProductionAuthBuildsUsesExplicitTargetContexts(t *testing.T) {
	d := RealDeps()
	require.NotNil(t, d.AuthBuilds, "RealDeps has no auth builds")
	hub := startAuthCluster(t, "hub", brokerDeployment, cipherDeployment)
	cipher := startAuthCluster(t, "cipher", brokerDeployment, cipherDeployment)
	ambient := startAuthCluster(t, "ambient", brokerDeployment, cipherDeployment)
	useAuthKubeconfig(t, "ambient", hub, cipher, ambient)

	h := parsedAuthFlags(t, "envoy-broker", []string{authRoute(brokerDeployment, "hub"), authRoute(cipherDeployment, "cipher")},
		pausedConsumerFloorInput, floorCommit, "--auth-placement-members", "envoy-broker,cipherd")
	reader, _, err := d.AuthBuilds(t.Context(), h, pausedConsumerFloorInput)
	require.NoError(t, err)
	waits := &recordedWaits{Clock: clock.Real()}
	reader.Clock = waits
	sets, err := reader.Read(t.Context())
	require.NoError(t, err)

	var read []types.UID
	for _, set := range sets {
		read = append(read, set.UID)
	}
	require.ElementsMatch(t, []types.UID{"hub-envoy-broker-live", "hub-envoy-broker-zero", "cipher-cipherd-live", "cipher-cipherd-zero"}, read)
	require.Equal(t, []time.Duration{270 * time.Second}, waits.waits)
	require.Equal(t, twoReadsOf(brokerDeployment), hub.seen())
	require.Equal(t, twoReadsOf(cipherDeployment), cipher.seen())
	require.Empty(t, ambient.seen())

	ordinary, _, err := d.AuthBuilds(t.Context(), h, authFloorInput)
	require.NoError(t, err)
	ordinary.Clock = waits
	ordinarySets, err := ordinary.Read(t.Context())
	require.NoError(t, err)
	require.Len(t, ordinarySets, 2)
	require.Equal(t, append(twoReadsOf(brokerDeployment), twoReadsOf(brokerDeployment)...), hub.seen())
	require.Equal(t, twoReadsOf(cipherDeployment), cipher.seen())

	hub.grace = 241
	waits.waits = nil
	_, err = ordinary.Read(t.Context())
	require.Error(t, err)
	require.Empty(t, waits.waits)
}

func TestProductionAuthAdaptersRefuseIncompleteRoutesBeforeAuthRequests(t *testing.T) {
	d := RealDeps()
	require.NotNil(t, d.AuthBuilds, "RealDeps has no auth builds")
	require.NotNil(t, d.BarrierDeny, "RealDeps has no barrier deny")
	broker := authRoute(brokerDeployment, "hub")
	for _, c := range []struct {
		name, services string
		routes         []string
	}{
		{"no route", "envoy-broker", nil},
		{"no context", "envoy-broker", []string{`{"deployment":"envoy-broker","namespace":"example-broker"}`}},
		{"a null context", "envoy-broker", []string{`{"deployment":"envoy-broker","namespace":"example-broker","context":null}`}},
		{"an empty context", "envoy-broker", []string{authRoute(brokerDeployment, "")}},
		{"a context the kubeconfig lacks", "envoy-broker", []string{authRoute(brokerDeployment, "elsewhere")}},
		{"a context whose cluster the kubeconfig lacks", "envoy-broker", []string{authRoute(brokerDeployment, "dangling")}},
		{"no deployment", "envoy-broker", []string{broker, `{"namespace":"example-cipher","context":"cipher"}`}},
		{"a null deployment", "envoy-broker", []string{broker, `{"deployment":null,"namespace":"example-cipher","context":"cipher"}`}},
		{"a null namespace", "envoy-broker", []string{`{"deployment":"envoy-broker","namespace":null,"context":"hub"}`}},
		{"an empty namespace", "envoy-broker", []string{`{"deployment":"envoy-broker","namespace":"","context":"hub"}`}},
		{"no JSON", "envoy-broker", []string{broker, `{"deployment":`}},
		{"no object", "envoy-broker", []string{broker, `null`}},
		{"two objects", "envoy-broker", []string{broker + broker}},
		{"an unknown field", "envoy-broker", []string{`{"deployment":"envoy-broker","namespace":"example-broker","context":"hub","cluster":"hub"}`}},
		{"a repeated route", "envoy-broker", []string{broker, authRoute(cipherDeployment, "cipher"), authRoute(cipherDeployment, "cipher")}},
		{"two routes of a deny member", "envoy-broker,cipherd", []string{broker, authRoute(cipherDeployment, "cipher"), authRoute(cipherDeployment, "hub")}},
		{"a deny member with no route", "envoy-broker,cipherd", []string{broker}},
		{"a later route with an unknown context", "envoy-broker", []string{broker, authRoute(cipherDeployment, "elsewhere")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			hub := startAuthCluster(t, "hub", brokerDeployment, cipherDeployment)
			cipher := startAuthCluster(t, "cipher", brokerDeployment, cipherDeployment)
			useAuthKubeconfig(t, "hub", hub, cipher)
			h := parsedAuthFlags(t, c.services, c.routes)
			_, _, err := d.AuthBuilds(t.Context(), h, authFloorInput)
			require.ErrorContains(t, err, "--auth-target")
			require.ErrorContains(t, d.BarrierDeny(t.Context(), h, floorCommit), "--auth-target")
			require.Empty(t, hub.seen())
			require.Empty(t, cipher.seen())
		})
	}
}

func TestProductionBarrierDenyWaitsForCipherdWithoutPodReads(t *testing.T) {
	d := RealDeps()
	require.NotNil(t, d.BarrierDeny, "RealDeps has no barrier deny")
	routes := []string{authRoute(brokerDeployment, "hub"), authRoute(cipherDeployment, "cipher")}
	for _, c := range []struct {
		name, services string
		extra          []string
	}{
		{"cipherd a deny member", "envoy-broker,cipherd", nil},
		{"cipherd the ordinary selector", "envoy-broker", []string{"--auth-deployment", routedCipherNamespace + "/cipherd"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			hub := startAuthCluster(t, "hub", brokerDeployment)
			cipher := startAuthCluster(t, "cipher", cipherDeployment)
			useAuthKubeconfig(t, "cipher", hub, cipher)
			h := parsedAuthFlags(t, c.services, routes, c.extra...)
			require.ErrorContains(t, d.BarrierDeny(t.Context(), h, floorCommit), "wait:cipherd")
			require.Empty(t, cipher.seen())
		})
	}
}

func TestProductionBarrierDenyUsesTheOrdinaryRoutesHubContext(t *testing.T) {
	for _, c := range []struct {
		name, family string
		readsHub     bool
	}{
		{"the barrier is denied", barrierFamily, true},
		{"the barrier is not denied", noticeFamily, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			hub := startAuthCluster(t, "hub", brokerDeployment)
			hub.authLog = familyLine(c.family)
			ambient := startAuthCluster(t, "ambient", brokerDeployment)
			useAuthKubeconfig(t, "ambient", hub, ambient)
			bin := t.TempDir()
			calls := filepath.Join(bin, "calls")
			require.NoError(t, testexec.WriteFile(filepath.Join(bin, "kubectl"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$AUTH_KUBECTL_CALLS\"\nexit 1\n"), 0o700))
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("AUTH_KUBECTL_CALLS", calls)
			h := parsedAuthFlags(t, "envoy-broker", []string{authRoute(brokerDeployment, "hub")},
				"--kube-namespace", "example-hub")

			err := RealDeps().BarrierDeny(t.Context(), h, floorCommit)
			require.Error(t, err)
			recorded, readErr := os.ReadFile(calls)
			if c.readsHub {
				require.NoError(t, readErr)
				require.Equal(t, "--context hub --namespace example-hub config view --minify --output json\n", string(recorded))
			} else {
				require.True(t, os.IsNotExist(readErr), "kubectl ran without a denied barrier: %s", recorded)
			}
			require.Contains(t, hub.seen(), "GET /api/v1/namespaces/example-broker/pods/envoy-broker-live-pod/log")
			require.Empty(t, ambient.seen())
		})
	}
}

func TestAuthRoutesKeepDenyOnlyAndPlacementMembershipSeparate(t *testing.T) {
	hub := startAuthCluster(t, "staging", brokerDeployment)
	production := startAuthCluster(t, "production", brokerDeployment, cipherDeployment)
	useAuthKubeconfig(t, "production", hub, production)
	h := HubFlags{AuthTargets: []string{authRoute(brokerDeployment, "staging")}, AuthServices: "envoy-broker"}
	denies, err := h.resolveAuthRoutes(authServicesInput)
	require.NoError(t, err)
	deployments := denies.deployments(authServicesInput)
	require.Len(t, deployments, 1)
	_, err = deployments[0].Client.AppsV1().Deployments(deployments[0].Namespace).Get(t.Context(), deployments[0].Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, []string{"GET /apis/apps/v1/namespaces/example-broker/deployments/envoy-broker"}, hub.seen())
	require.Empty(t, production.seen())

	h.AuthTargets = append(h.AuthTargets, authRoute(cipherDeployment, "production"))
	_, err = h.resolveAuthRoutes(authServicesInput)
	require.Error(t, err)
	h.AuthPlacementMembers = "envoy-broker,cipherd"
	_, err = h.resolveAuthRoutes(authServicesInput, pausedConsumerFloorInput)
	require.NoError(t, err)
	h.AuthTargets = h.AuthTargets[:1]
	_, err = h.resolveAuthRoutes(authServicesInput, pausedConsumerFloorInput)
	require.Error(t, err)
	h.AuthPlacementMembers = ""
	_, err = h.resolveAuthRoutes(authServicesInput, pausedConsumerFloorInput)
	require.Error(t, err)
	require.Empty(t, production.seen())
}

func TestAuthRoutesRefuseTwoPlacementRoutesForOneExpectedMember(t *testing.T) {
	hub := startAuthCluster(t, "hub", brokerDeployment, cipherDeployment)
	cipher := startAuthCluster(t, "cipher", cipherDeployment)
	useAuthKubeconfig(t, "hub", hub, cipher)
	h := HubFlags{
		AuthTargets: []string{authRoute(brokerDeployment, "hub"), authRoute(cipherDeployment, "cipher"), authRoute(cipherDeployment, "hub")},
		AuthServices: "envoy-broker", AuthPlacementMembers: "envoy-broker,cipherd",
	}
	_, err := h.resolveAuthRoutes(authServicesInput, pausedConsumerFloorInput)
	require.ErrorContains(t, err, "cipherd")
	require.Empty(t, hub.seen())
	require.Empty(t, cipher.seen())
}
