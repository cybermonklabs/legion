// Package accountgatetest is a clustered hub for the tests of the account gate: three nats-servers in
// one cluster, the Kubernetes API that holds their StatefulSet, and a kubelet that runs the comparison's
// Job in the test's process.
package accountgatetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/accountgate"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	Namespace    = "example-hub"
	StatefulSet  = "example-nats"
	Service      = "example-hub-service"
	JobNamespace = "example-census"
	JobAccount   = "example-census"
	Image        = "example.invalid/envoy@sha256:example"

	natsConfAnnotation = "example.org/nats-conf"
	monitorPort        = "8222"
	routePort          = "6222"
)

// Members are the names of the hub's servers.
var Members = []string{StatefulSet + "-0", StatefulSet + "-1", StatefulSet + "-2"}

// Private are the words of a client's name and of a crossing that no line of the gate may hold, and the port of a server's address.
var Private = []string{"project-7", "machine-9", "_INBOX", "example-reply", ":" + monitorPort}

// Accounts is what a hub's file declares: crossings of each kind, mappings and an account of its own.
const Accounts = `  EXAMPLE_A {
    exports: [
      {"accounts": ["EXAMPLE_B"], "service": "example.project-7.one"}
      {"accounts": ["EXAMPLE_B"], "stream": "_INBOX.example-reply.machine-9.>"}
    ]
    mappings: {"example.project-7.old": "example.project-7.new"}
  }
  EXAMPLE_B {
    imports: [
      {"service": {"account": "EXAMPLE_A", "subject": "example.project-7.one"}}
      {"stream": {"account": "EXAMPLE_A", "subject": "_INBOX.example-reply.machine-9.>"}}
    ]
  }
`

// Command runs the comparison as the Job's container does: args begin with the subcommand.
type Command func(ctx context.Context, args []string, stdout, stderr io.Writer, open accountgate.Opener) int

// Hub is a hub that runs. Each of its servers has one client, whose name holds a project and a machine.
type Hub struct {
	*Kube
	Limit     time.Duration
	BeforeJob func()

	t       testing.TB
	seed    string
	user    string
	hosts   []string
	members []*member
	jobs    int
}

type member struct {
	server *natsserver.Server
	stop   func()
	head   string
	config string
}

// Start is a hub whose servers all run File(Accounts). command is nil for accountgate.Command.
func Start(t testing.TB, command Command) *Hub {
	t.Helper()
	h := &Hub{Kube: NewKube(t), Limit: time.Minute, t: t}
	h.seed, h.user = testnats.User(t)
	if command == nil {
		command = func(ctx context.Context, args []string, stdout, stderr io.Writer, open accountgate.Opener) int {
			require.Equal(t, "accounts-compare", args[0])
			return accountgate.Command(ctx, args[1:], stdout, stderr, open)
		}
	}
	h.kubelet = func(ctx context.Context, job *batchv1.Job, output io.Writer) int {
		h.jobs++
		if h.BeforeJob != nil {
			h.BeforeJob()
		}
		require.Equal(t, JobNamespace, job.Namespace)
		pod := job.Spec.Template.Spec
		require.Equal(t, JobAccount, pod.ServiceAccountName)
		require.Equal(t, Image, pod.Containers[0].Image)
		require.Equal(t, "envoy-infra", pod.Containers[0].Command[0])
		args := append(slices.Clone(pod.Containers[0].Command[1:]), "--timeout", h.Limit.String())
		return command(ctx, args, output, output, h.OpenAsJob)
	}
	text := h.File(Accounts)
	addresses := make([]corev1.EndpointAddress, len(Members))
	for i, name := range Members {
		h.hosts = append(h.hosts, testport.LoopbackIP().String())
		addresses[i] = corev1.EndpointAddress{IP: h.hosts[i], TargetRef: &corev1.ObjectReference{Kind: "Pod", Name: name}}
	}
	for i := range Members {
		h.start(i, text)
	}
	h.Put(&corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: Service, Namespace: Namespace},
		Subsets: []corev1.EndpointSubset{{Addresses: addresses[:2], NotReadyAddresses: addresses[2:]}}})
	h.SetProofs(Namespace, map[string]string{"other": "kept"})
	h.Roll(text, 0)
	return h
}

// OpenAsJob is the cluster as the comparison's Job sees it.
func (h *Hub) OpenAsJob() (kubernetes.Interface, error) {
	return kubeclient.Open(h.kubeconfig(jobToken))
}

// File is an auth.conf with these accounts, which names itself.
func (h *Hub) File(accounts string) string {
	h.t.Helper()
	text := fmt.Sprintf("accounts {\n  EXAMPLE_USERS {\n    jetstream: enabled\n    users: [{\"nkey\": %q}]\n  }\n%s}\n", h.user, accounts)
	return h.Named(text)
}

// WithoutAccounts is an auth.conf that declares no accounts and gives each server one entry of metadata.
func (h *Hub) WithoutAccounts(key, value string) string {
	h.t.Helper()
	return h.Named(fmt.Sprintf("server_metadata: {%q: %q}\nauthorization {\n  users: [{\"nkey\": %q}]\n}\n", key, value, h.user))
}

// Named is text as the hub component finishes a file.
func (h *Hub) Named(text string) string {
	h.t.Helper()
	file, err := natslayout.WithFileEntry(StatefulSet+"-config", []byte(text))
	require.NoError(h.t, err)
	return string(file)
}

// Digest is the input accounts of a deploy that gives the hub text.
func (h *Hub) Digest(text string) string {
	h.t.Helper()
	digest, err := natslayout.DeclaredGraphDigestOf([]byte(text))
	require.NoError(h.t, err)
	return digest
}

func (h *Hub) start(i int, text string) {
	h.t.Helper()
	dir := h.t.TempDir()
	routes := make([]string, len(h.hosts))
	for j, host := range h.hosts {
		routes[j] = fmt.Sprintf("%q", "nats-route://"+net.JoinHostPort(host, routePort))
	}
	m := &member{config: filepath.Join(dir, "nats.conf"), head: fmt.Sprintf("server_name: %q\nlisten: %q\nhttp: %q\njetstream { store_dir: %q }\ncluster { name: \"example\", listen: %q, routes: [%s] }\n",
		Members[i], net.JoinHostPort(h.hosts[i], "-1"), net.JoinHostPort(h.hosts[i], monitorPort), filepath.Join(dir, "store"), net.JoinHostPort(h.hosts[i], routePort), strings.Join(routes, ", "))}
	m.server, m.stop = testnats.StartOptions(h.t, h.options(m, text))
	h.members = append(h.members, m)
	client, err := nats.Connect(m.server.ClientURL(), testnats.SeedOption(h.t, h.seed), nats.Name("example.project-7.machine-9"), nats.MaxReconnects(0))
	require.NoError(h.t, err)
	h.t.Cleanup(client.Close)
}

func (h *Hub) options(m *member, text string) *natsserver.Options {
	h.t.Helper()
	require.NoError(h.t, os.WriteFile(m.config, []byte(m.head+text), 0o600))
	options, err := natsserver.ProcessConfigFile(m.config)
	require.NoError(h.t, err)
	options.NoSigs = true
	return options
}

// Give makes one server run text, whatever its pod mounts.
func (h *Hub) Give(server int, text string) {
	h.t.Helper()
	m := h.members[server]
	require.NoError(h.t, m.server.ReloadOptions(h.options(m, text)))
}

// Stop ends one server, whose pod stays.
func (h *Hub) Stop(server int) { h.members[server].stop() }

// Connections is how many client connections each server has taken since it started.
func (h *Hub) Connections() []uint64 {
	h.t.Helper()
	taken := make([]uint64, len(h.members))
	for i, m := range h.members {
		state, err := m.server.Varz(nil)
		require.NoError(h.t, err)
		taken[i] = state.TotalConnections
	}
	return taken
}

func revisionOf(text string) string {
	hash := sha256.Sum256([]byte(text))
	return hex.EncodeToString(hash[:5])
}

// Write gives the StatefulSet the pod template that mounts text. No pod has it yet.
func (h *Hub) Write(text string) {
	h.t.Helper()
	file := hubfile.ConfigMapName(StatefulSet, []byte(text))
	h.Put(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: file, Namespace: Namespace}, Immutable: new(true), Data: map[string]string{"auth.conf": text}})
	set := h.set()
	if set == nil {
		set = &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: StatefulSet, Namespace: Namespace}, Spec: appsv1.StatefulSetSpec{Replicas: new(int32(len(Members)))}}
	}
	set.Generation++
	set.Spec.Template = corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{natsConfAnnotation: "include ./auth.conf\n"}}, Spec: corev1.PodSpec{Volumes: []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
		{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: file}, Items: []corev1.KeyToPath{{Key: "auth.conf", Path: "auth.conf"}}}},
		{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{{Path: "nats.conf", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.annotations['" + natsConfAnnotation + "']"}}}}},
	}}}}}}}
	set.Status = appsv1.StatefulSetStatus{ObservedGeneration: set.Generation, Replicas: int32(len(Members)), UpdateRevision: revisionOf(text)}
	h.Put(set)
}

func (h *Hub) set() *appsv1.StatefulSet {
	return read[appsv1.StatefulSet](h.Kube, "statefulsets", Namespace, StatefulSet)
}

// ChangeSet changes the hub's StatefulSet as another program than the one under test does.
func (h *Hub) ChangeSet(change func(*appsv1.StatefulSet)) {
	set := h.set()
	change(set)
	h.Put(set)
}

// Take makes one server start with the pod template of now, whose text is text.
func (h *Hub) Take(server int, text string) {
	h.t.Helper()
	require.Equal(h.t, revisionOf(text), h.set().Status.UpdateRevision, "the template of now")
	h.Give(server, text)
	h.Put(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: Members[server], Namespace: Namespace, Labels: map[string]string{appsv1.ControllerRevisionHashLabelKey: revisionOf(text)}}})
}

// Roll is a deploy that gives the hub text and waits until each server from partition on has it.
func (h *Hub) Roll(text string, partition int) {
	h.t.Helper()
	h.Write(text)
	for i := len(Members) - 1; i >= partition; i-- {
		h.Take(i, text)
	}
}

// SetProof writes a key of natsproof.ProofsConfigMap, or takes it out where value is "".
func (h *Hub) SetProof(key, value string) {
	held := h.Proofs(Namespace)
	held[key] = value
	if value == "" {
		delete(held, key)
	}
	h.SetProofs(Namespace, held)
}

// Jobs is how many Jobs of the comparison have run since the last call.
func (h *Hub) Jobs() int {
	jobs := h.jobs
	h.jobs = 0
	return jobs
}

// RequireNoPrivate refuses a text that holds a word of Private.
func RequireNoPrivate(t testing.TB, text string) {
	t.Helper()
	for _, word := range Private {
		require.False(t, strings.Contains(text, word), "%q in: %s", word, text)
	}
}
