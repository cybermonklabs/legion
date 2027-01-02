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
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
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

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testport"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

const (
	Namespace    = "example-hub"
	StatefulSet  = "example-nats"
	Service      = "example-hub-service"
	JobNamespace = "example-census"
	JobAccount   = "example-census"
	Image        = "example.invalid/envoy@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// StoresImage is the image of the Job that makes the hub's stores, and StoresList what its
	// envoy-infra topology list prints where a Hub has nothing else set.
	StoresImage = "example.invalid/envoy-stores@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	StoresList  = `{"stores": [{"name": "EXAMPLE_KEPT", "subjects": ["example-kept.>"]}]}`

	tokenPath          = "/var/run/secrets/kubernetes.io/serviceaccount"
	natsConfAnnotation = "example.org/nats-conf"
	natsConf           = "include ./auth.conf\n"
	clientPort         = "4222"
	monitorPort        = "8222"
	commandLimit       = "1m"
	routePort          = "6222"
)

// JobPodLabels are the labels that the comparison's pod must have.
var JobPodLabels = map[string]string{"example": "label"}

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

// Hub is a hub that runs. Each server of Start and of Beside has one client, whose name holds a project and a
// machine. A client whose connection a reload closes stays away: nats-server reads what a client said in its
// CONNECT with no lock while it reloads, and another server can reload just then. BeforeJob runs as the
// comparison's Job, before its command, and can print what the Job prints. Where Readings is not 0, the command
// ends as at its limit when it begins one reading of the servers more: so a test of what never comes right
// waits for no clock. StoresList is what the image of the Job that makes the stores lists, and where it is
// empty, that image's envoy-infra fails.
type Hub struct {
	*Kube
	BeforeJob  func(job *batchv1.Job, output io.Writer)
	Readings   int
	StoresList string

	t       testing.TB
	run     func(m *member, text string)
	seed    string
	user    string
	hosts   []string
	members []*member
	jobs    int
}

type member struct {
	name   string
	server *natsserver.Server
	stop   func()
	head   string
	config string
}

// Start is a hub whose servers all run File(Accounts).
func Start(t testing.TB) *Hub {
	t.Helper()
	h := New(t)
	text := h.File(Accounts)
	h.Begin(text)
	for _, m := range h.members {
		h.connect(m)
	}
	h.SetProofs(Namespace, map[string]string{"other": "kept"})
	h.Roll(text, 0)
	return h
}

// New is a hub of which nothing exists yet.
func New(t testing.TB) *Hub {
	t.Helper()
	h := &Hub{Kube: NewKube(t), StoresList: StoresList, t: t}
	h.run = func(m *member, text string) { m.server, m.stop = testnats.StartOptions(t, h.options(m, text)) }
	h.seed, h.user = testnats.User(t)
	h.kubelet = func(ctx context.Context, job *batchv1.Job, output io.Writer) int {
		h.jobs++
		if h.BeforeJob != nil {
			h.BeforeJob(job, output)
		}
		require.Equal(t, JobNamespace, job.Namespace)
		require.Equal(t, JobPodLabels, job.Spec.Template.Labels)
		pod := job.Spec.Template.Spec
		require.Equal(t, JobAccount, pod.ServiceAccountName)
		require.Equal(t, Image, pod.Containers[0].Image)
		require.Equal(t, []string{"envoy-infra", "accounts-compare"}, pod.Containers[0].Command[:2])
		return h.Command(ctx, h.AfterTheList(ctx, pod), output, output)
	}
	return h
}

// Begin starts the servers that the StatefulSet declares, on text and with no client, and makes the
// Endpoints of their Service. Each server has its routes in the order in which a reload puts them: the
// server sorts that list in place, also while it still connects a route.
func (h *Hub) Begin(text string) {
	h.t.Helper()
	addresses := make([]corev1.EndpointAddress, len(Members))
	for i, name := range Members {
		h.hosts = append(h.hosts, testport.LoopbackIP().String())
		addresses[i] = corev1.EndpointAddress{IP: h.hosts[i], TargetRef: &corev1.ObjectReference{Kind: "Pod", Name: name}}
	}
	for i, name := range Members {
		h.start(i, name, text, h.hosts)
	}
	h.serve(addresses[:2], addresses[2:])
}

// Command is the comparison's command with args as its Job runs it.
func (h *Hub) Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	ctx, end := context.WithCancel(ctx)
	defer end()
	h.endAfter(h.Readings, end)
	return accountgate.Command(ctx, append(args, "--timeout", commandLimit), stdout, stderr, h.OpenAsJob)
}

// AfterTheList runs the init container of the comparison's pod, which lists the stores to come, where the pod
// has one. It gives back the arguments of the comparison, which names the file of that list.
func (h *Hub) AfterTheList(ctx context.Context, pod corev1.PodSpec) (args []string) {
	h.t.Helper()
	compares := pod.Containers[0]
	args = slices.Clone(compares.Command[2:])
	if len(pod.InitContainers) == 0 {
		return args
	}
	require.Len(h.t, pod.InitContainers, 1)
	lists := pod.InitContainers[0]
	require.Equal(h.t, StoresImage, lists.Image)
	require.Equal(h.t, []corev1.VolumeMount{{Name: pod.Volumes[0].Name, MountPath: "/tmp"}}, compares.VolumeMounts)
	require.Equal(h.t, compares.VolumeMounts[0], lists.VolumeMounts[0])
	token := slices.IndexFunc(lists.VolumeMounts, func(mount corev1.VolumeMount) bool { return mount.MountPath == tokenPath })
	require.Positive(h.t, token, "Kubernetes mounts a token of the ServiceAccount into a container that mounts nothing at %s", tokenPath)
	require.Contains(h.t, pod.Volumes, corev1.Volume{Name: lists.VolumeMounts[token].Name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	tmp, image := h.t.TempDir(), h.t.TempDir()
	tool := "exit 1\n"
	if h.StoresList != "" {
		tool = "[ \"$1\" = list ] && cat <<'LIST'\n" + h.StoresList + "\nLIST\n"
	}
	require.NoError(h.t, os.WriteFile(filepath.Join(image, "topology"), []byte(tool), 0o600))
	require.NoError(h.t, os.Symlink("/bin/sh", filepath.Join(image, "envoy-infra")))
	inPod := func(words []string) []string {
		words = slices.Clone(words)
		for i := range words {
			words[i] = strings.ReplaceAll(words[i], "/tmp/", tmp+"/")
		}
		return words
	}
	command := inPod(lists.Command)
	run := exec.CommandContext(ctx, command[0], command[1:]...)
	run.Dir, run.Env = image, []string{"PATH=" + image + ":" + os.Getenv("PATH")}
	require.NoError(h.t, run.Run())
	return inPod(args)
}

// AddStream makes a stream of the account EXAMPLE_USERS, which each server holds.
func (h *Hub) AddStream(name string, subjects ...string) {
	h.t.Helper()
	h.AwaitLeader()
	testwait.Eventually(h.t, "the leader of JetStream to count each declared server as online", func() bool {
		return slices.ContainsFunc(h.members, func(m *member) bool { return len(m.server.JetStreamClusterPeers()) == len(Members) })
	})
	testnats.CreateStreamOn(h.t, h.client(), nats.StreamConfig{Name: name, Subjects: subjects, Storage: nats.MemoryStorage, Replicas: len(Members)})
}

// AddReader makes a reader of the stream EXAMPLE_READ in the account EXAMPLE_USERS, which takes example-read.>.
// It delivers to deliver, and is marked as direct, so one server alone knows it.
func (h *Hub) AddReader(name, deliver string) {
	h.t.Helper()
	h.AddStream("EXAMPLE_READ", "example-read.>")
	testnats.CreateConsumerOn(h.t, h.client(), "EXAMPLE_READ", natsserver.ConsumerConfig{
		Name: name, DeliverSubject: deliver, Direct: true, InactiveThreshold: time.Hour,
	})
}

func (h *Hub) client() *nats.Conn {
	h.t.Helper()
	client, err := nats.Connect(h.members[0].server.ClientURL(), testnats.SeedOption(h.t, h.seed))
	require.NoError(h.t, err)
	h.t.Cleanup(client.Close)
	return client
}

// OpenAsJob is the cluster as the comparison's Job sees it.
func (h *Hub) OpenAsJob() (kubernetes.Interface, error) {
	return kubeclient.Open(h.kubeconfig(jobToken))
}

// File is an auth.conf with these accounts, which names itself.
func (h *Hub) File(accounts string) string { return h.file(accounts, "") }

// FileWithRight is File(accounts) whose user may publish on subject alone.
func (h *Hub) FileWithRight(accounts, subject string) string {
	return h.file(accounts, fmt.Sprintf(", \"permissions\": {\"publish\": [%q]}", subject))
}

func (h *Hub) file(accounts, right string) string {
	h.t.Helper()
	return Named(h.t, fmt.Sprintf("accounts {\n  EXAMPLE_USERS {\n    jetstream: enabled\n    users: [{\"nkey\": %q%s}]\n  }\n%s}\n", h.user, right, accounts))
}

// WithoutAccounts is an auth.conf that declares no accounts and gives each server one entry of metadata.
func (h *Hub) WithoutAccounts(key, value string) string {
	h.t.Helper()
	return Named(h.t, fmt.Sprintf("server_metadata: {%q: %q}\nauthorization {\n  users: [{\"nkey\": %q}]\n}\n", key, value, h.user))
}

// Named is text as the auth.conf of this hub, which names itself.
func Named(t testing.TB, text string) string {
	t.Helper()
	file, err := natslayout.WithFileEntry(StatefulSet+"-config", []byte(text))
	require.NoError(t, err)
	return string(file)
}

// Digest is the input accounts of a deploy that gives the hub text.
func (h *Hub) Digest(text string) string {
	h.t.Helper()
	digest, err := natslayout.DeclaredGraphDigestOf([]byte(text))
	require.NoError(h.t, err)
	return digest
}

func (h *Hub) serve(ready, notReady []corev1.EndpointAddress) {
	h.Put(&corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: Service, Namespace: Namespace},
		Subsets: []corev1.EndpointSubset{{Addresses: ready, NotReadyAddresses: notReady}}})
}

// Beside starts a server that runs text and that the StatefulSet does not declare, and gives back its
// name and what ends it. Either it has a route to each declared server and the Service leaves its pod
// out, or, where joined is false, the Service names its pod and no server has a route to it.
func (h *Hub) Beside(text string, joined bool) (name string, end func()) {
	h.t.Helper()
	i := len(h.members)
	name = fmt.Sprintf("%s-%d", StatefulSet, i)
	h.hosts = append(h.hosts, testport.LoopbackIP().String())
	if !joined {
		h.connect(h.start(i, name, text, h.hosts[i:]))
		served := read[corev1.Endpoints](h.Kube, "endpoints", Namespace, Service).Subsets[0]
		address := corev1.EndpointAddress{IP: h.hosts[i], TargetRef: &corev1.ObjectReference{Kind: "Pod", Name: name}}
		h.serve(append(slices.Clone(served.Addresses), address), served.NotReadyAddresses)
		return name, func() { h.Stop(i); h.Unserve(i) }
	}
	h.connect(h.start(i, name, text, h.hosts))
	testwait.Eventually(h.t, "a route between "+name+" and each declared server", func() bool {
		routes, err := h.members[i].server.Routez(nil)
		require.NoError(h.t, err)
		return !slices.ContainsFunc(Members, func(declared string) bool {
			return !slices.ContainsFunc(routes.Routes, func(route *natsserver.RouteInfo) bool { return route.RemoteName == declared })
		})
	})
	return name, func() { h.Stop(i) }
}

func (h *Hub) start(i int, name, text string, peers []string) *member {
	h.t.Helper()
	dir := h.t.TempDir()
	routes := make([]string, len(peers))
	for j, host := range peers {
		routes[j] = fmt.Sprintf("%q", "nats-route://"+net.JoinHostPort(host, routePort))
	}
	slices.Sort(routes)
	m := &member{name: name, config: filepath.Join(dir, "nats.conf"), head: fmt.Sprintf("server_name: %q\nlisten: %q\nhttp: %q\njetstream { store_dir: %q }\ncluster { name: \"example\", listen: %q, routes: [%s] }\n",
		name, net.JoinHostPort(h.hosts[i], clientPort), net.JoinHostPort(h.hosts[i], monitorPort), filepath.Join(dir, "store"), net.JoinHostPort(h.hosts[i], routePort), strings.Join(routes, ", "))}
	h.run(m, text)
	h.members = append(h.members, m)
	return m
}

func (h *Hub) connect(m *member) {
	h.t.Helper()
	client, err := nats.Connect(m.server.ClientURL(), testnats.SeedOption(h.t, h.seed), nats.Name("example.project-7.machine-9"), nats.NoReconnect())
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
	require.NoError(h.t, testnats.ReloadOptions(h.t, m.server, h.options(m, text)))
}

// Stop ends one server, whose pod stays.
func (h *Hub) Stop(server int) { h.members[server].stop() }

// Restart starts a server that Stop ended, at its addresses of before, on text.
func (h *Hub) Restart(server int, text string) {
	h.t.Helper()
	h.run(h.members[server], text)
}

// LoseJetStream turns JetStream off in a server that runs, as the server itself does where its disk fails.
func (h *Hub) LoseJetStream(server int) {
	h.t.Helper()
	require.NoError(h.t, h.members[server].server.DisableJetStream())
}

// RestartWithoutJetStream is Restart of a server whose file turns JetStream off from then on.
func (h *Hub) RestartWithoutJetStream(server int, text string) {
	h.t.Helper()
	m := h.members[server]
	head, tail, found := strings.Cut(m.head, "jetstream {")
	require.True(h.t, found)
	_, tail, _ = strings.Cut(tail, "\n")
	m.head = head + tail
	h.Restart(server, text)
}

// RestartLoading is Restart of a server that takes long to restore the stores of accounts, of which it
// restores one after another. It returns once the server answers on its monitoring port and waits in the
// first of them. finish lets the restore go on, and returns once the server has started.
func (h *Hub) RestartLoading(server int, text string, accounts ...string) (finish func()) {
	h.t.Helper()
	streams := make([]string, len(accounts))
	for i, account := range accounts {
		dir := filepath.Join(filepath.Dir(h.members[server].config), "store", "jetstream", account, "streams", "example")
		require.NoError(h.t, os.MkdirAll(dir, 0o750))
		streams[i] = filepath.Join(dir, natsserver.JetStreamMetaFile)
		require.NoError(h.t, syscall.Mkfifo(streams[i], 0o600))
	}
	started := make(chan struct{})
	go func() {
		defer close(started)
		h.Restart(server, text)
	}()
	finish = sync.OnceFunc(func() {
		for _, stream := range streams {
			go func() {
				if file, err := os.OpenFile(stream, os.O_WRONLY, 0); err == nil {
					_ = file.Close()
				}
			}()
		}
		<-started
	})
	h.t.Cleanup(finish)
	testwait.Eventually(h.t, "the server that starts to answer on its monitoring port", func() bool { return h.answers(server, "/varz") })
	return finish
}

// Unserve takes the pod of one server out of the Service, as the end of that pod does.
func (h *Hub) Unserve(server int) {
	served := read[corev1.Endpoints](h.Kube, "endpoints", Namespace, Service).Subsets[0]
	ended := func(address corev1.EndpointAddress) bool { return address.IP == h.hosts[server] }
	h.serve(slices.DeleteFunc(served.Addresses, ended), slices.DeleteFunc(served.NotReadyAddresses, ended))
}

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

// FileConfigMap is the name of the ConfigMap that a deploy of text gives the pod template: one of its own
// where text declares accounts, and else the one that the chart renders.
func (h *Hub) FileConfigMap(text string) string {
	h.t.Helper()
	accounts, err := accountgate.AccountsOf([]byte(text))
	require.NoError(h.t, err)
	if accounts == accountgate.NoAccounts {
		return hubfile.SharedConfigMapName(StatefulSet)
	}
	name, err := hubfile.ConfigMapName(StatefulSet, []byte(text))
	require.NoError(h.t, err)
	return name
}

// ChartValues is the hash of what a deploy of text gives the hub's chart, empty where text declares no accounts.
func (h *Hub) ChartValues(text string) string {
	h.t.Helper()
	if h.FileConfigMap(text) == hubfile.SharedConfigMapName(StatefulSet) {
		return ""
	}
	hash := sha256.Sum256([]byte("the chart's values of " + text))
	return hex.EncodeToString(hash[:])
}

// Write gives the StatefulSet the pod template that mounts text. No pod has it yet.
func (h *Hub) Write(text string) {
	h.t.Helper()
	file := h.FileConfigMap(text)
	own := file != hubfile.SharedConfigMapName(StatefulSet)
	data := map[string]string{"auth.conf": text}
	if !own {
		data["nats.conf"] = natsConf
	}
	h.Put(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: file, Namespace: Namespace}, Immutable: new(own), Data: data})
	set, before := h.set(), revisionOf(text)
	if set != nil {
		before = set.Status.CurrentRevision
	} else {
		set = &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: StatefulSet, Namespace: Namespace}, Spec: appsv1.StatefulSetSpec{Replicas: new(int32(len(Members)))}}
	}
	set.Generation++
	if own {
		set.Annotations = map[string]string{accountgate.ChartValuesAnnotation: h.ChartValues(text)}
	}
	set.Spec.Template = corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{natsConfAnnotation: natsConf}}, Spec: corev1.PodSpec{Volumes: []corev1.Volume{{Name: hubfile.OwnVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
		{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: file}, Items: []corev1.KeyToPath{{Key: "auth.conf", Path: "auth.conf"}}}},
		{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{{Path: "nats.conf", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.annotations['" + natsConfAnnotation + "']"}}}}},
	}}}}}}}
	if !own {
		set.Spec.Template.Spec.Volumes = []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: file}}}}}
	}
	set.Status = appsv1.StatefulSetStatus{ObservedGeneration: set.Generation, Replicas: int32(len(Members)), CurrentRevision: before, UpdateRevision: revisionOf(text)}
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

// Take makes one server start with the pod template of now, whose text is text. After the last one the
// StatefulSet's roll has ended.
func (h *Hub) Take(server int, text string) {
	h.t.Helper()
	require.Equal(h.t, revisionOf(text), h.set().Status.UpdateRevision, "the template of now")
	h.Give(server, text)
	h.Put(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: Members[server], Namespace: Namespace, Labels: map[string]string{appsv1.ControllerRevisionHashLabelKey: revisionOf(text)}}})
	for _, name := range Members {
		if pod := read[corev1.Pod](h.Kube, "pods", Namespace, name); pod == nil || pod.Labels[appsv1.ControllerRevisionHashLabelKey] != revisionOf(text) {
			return
		}
	}
	h.ChangeSet(func(set *appsv1.StatefulSet) { set.Status.CurrentRevision = set.Status.UpdateRevision })
}

// Roll is a deploy that gives the hub text and waits until each server from partition on has it.
func (h *Hub) Roll(text string, partition int) {
	h.t.Helper()
	h.Write(text)
	for i := len(Members) - 1; i >= partition; i-- {
		h.Take(i, text)
	}
}

// StoresJob is the Job that makes the hub's stores, in another namespace than the hub's.
func StoresJob(hash string) *accountgate.StoresJob {
	return &accountgate.StoresJob{Namespace: "example-makes-stores", Name: "example-stores", Image: StoresImage, Hash: hash}
}

// MakeStores puts the Job of stores into the cluster, or replaces it. Where ended is "", it still runs.
func (h *Hub) MakeStores(stores *accountgate.StoresJob, ended batchv1.JobConditionType) {
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: stores.Name, Namespace: stores.Namespace}}
	job.Spec.Template.Annotations = map[string]string{accountgate.StoresHashAnnotation: stores.Hash}
	if ended != "" {
		job.Status.Conditions = []batchv1.JobCondition{{Type: ended, Status: corev1.ConditionTrue}}
	}
	h.Put(job)
}

// SetProof writes a key of natsproof.ProofsConfigMap, or takes it out where value is "". The mark of the
// last run stays.
func (h *Hub) SetProof(key, value string) {
	held := read[corev1.ConfigMap](h.Kube, "configmaps", Namespace, natsproof.ProofsConfigMap).Data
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
