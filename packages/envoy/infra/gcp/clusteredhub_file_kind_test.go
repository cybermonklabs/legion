//go:build hubkind

package gcp_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

const (
	kindNamespace = "envoy"
	kindHubName   = "envoy-nats"
	kindShared    = "envoy-nats-config"
	kindListener  = "nats.internal.example"
	kindTLSSecret = "nats-websocket-tls"
	kindRoll      = 6 * time.Minute
	kindAttempt   = 20 * time.Second
	kubeletSync   = 100 * time.Second
)

type kindServer struct {
	Pod, Container  string
	Volumes         []string
	AuthConf        string
	NatsConf        string
	Names           string
	Started, Loaded string
	Accounts        []string
}

type kindHub struct {
	*hubStack
	text, kubeconfig string
	client           kubernetes.Interface
	files            map[string]hubfile.File
}

func requiredEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	require.NotEmpty(t, value, "scripts/e2e/hub-file-restart-kind.sh sets %s", name)
	return value
}

func newKindHub(t *testing.T) *kindHub {
	t.Helper()
	path := requiredEnv(t, "HUB_KIND_KUBECONFIG")
	text, err := os.ReadFile(path)
	require.NoError(t, err)
	client, err := kubeclient.Open(string(text))
	require.NoError(t, err)
	return &kindHub{hubStack: newHubStackOn(t, string(text)), text: string(text), kubeconfig: path, client: client, files: map[string]hubfile.File{}}
}

func (h *kindHub) args(args *gcp.ClusteredNatsHubArgs) *gcp.ClusteredNatsHubArgs {
	args.NatsImage = requiredEnv(h.t, "HUB_KIND_NATS_IMAGE")
	args.ReloaderImage = requiredEnv(h.t, "HUB_KIND_RELOADER_IMAGE")
	args.ExporterImage = requiredEnv(h.t, "HUB_KIND_EXPORTER_IMAGE")
	args.NatsCpu, args.NatsMemory = pulumi.StringRef("150m"), pulumi.StringRef("512Mi")
	args.DiskSizeGb, args.StorageClassName = pulumi.IntRef(10), pulumi.StringRef("standard")
	if args.MaxFileStoreGb == nil {
		args.MaxFileStoreGb = pulumi.IntRef(4)
	}
	return args
}

func hubVolumes(pod corev1.PodSpec) []string {
	var names []string
	for _, volume := range pod.Volumes {
		if volume.Name == "config" || volume.Name == hubfile.OwnVolume {
			names = append(names, volume.Name)
		}
	}
	return names
}

func volumeOf(file hubfile.File) []string {
	if file.ConfigMap == kindShared {
		return []string{"config"}
	}
	return []string{hubfile.OwnVolume}
}

func (h *kindHub) deploy(t *testing.T, name string, partition int, args *gcp.ClusteredNatsHubArgs) hubfile.File {
	t.Helper()
	h.partition = partition
	settings := h.apply(h.args(args))
	now, err := hubfile.Now(t.Context(), h.client, kindNamespace, kindHubName)
	require.NoError(t, err)
	require.Equal(t, settings.AuthConf, now.AuthConf)
	hub, err := h.client.AppsV1().StatefulSets(kindNamespace).Get(t.Context(), kindHubName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, volumeOf(now), hubVolumes(hub.Spec.Template.Spec), "the volume of the file before is gone")
	if first, seen := h.files[name]; seen {
		require.Equal(t, first, now, "the file %s is the same each time", name)
	}
	h.files[name] = now
	return now
}

func (h *kindHub) kubectl(t *testing.T, args ...string) (string, error) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "kubectl", append([]string{"--kubeconfig", h.kubeconfig, "--namespace", kindNamespace}, args...)...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("kubectl %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return string(output), nil
}

func (h *kindHub) server(t *testing.T, i int) (kindServer, error) {
	t.Helper()
	name := fmt.Sprintf("%s-%d", kindHubName, i)
	pod, err := h.client.CoreV1().Pods(kindNamespace).Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		return kindServer{}, err
	}
	ready := slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
	if !ready || pod.DeletionTimestamp != nil {
		return kindServer{}, fmt.Errorf("%s is not ready: %s", name, pod.Status.Phase)
	}
	s := kindServer{Pod: string(pod.UID), Volumes: hubVolumes(pod.Spec)}
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == "nats" {
			s.Container = status.ContainerID
		}
	}
	const parted = "\n=====\n"
	output, err := h.kubectl(t, "exec", name, "--container", "nats", "--", "sh", "-c",
		`cd /etc/nats-config && cat auth.conf && printf '\n=====\n' && cat nats.conf && printf '\n=====\n' && wget -qO- http://127.0.0.1:8222/varz && printf '\n=====\n' && wget -qO- http://127.0.0.1:8222/accountz`)
	if err != nil {
		return kindServer{}, err
	}
	parts := strings.Split(output, parted)
	if len(parts) != 4 {
		return kindServer{}, fmt.Errorf("%s gave %d parts", name, len(parts))
	}
	var varz struct {
		Start    string            `json:"start"`
		Loaded   string            `json:"config_load_time"`
		Metadata map[string]string `json:"metadata"`
	}
	var accountz struct {
		Accounts []string `json:"accounts"`
	}
	if err := errors.Join(json.Unmarshal([]byte(parts[2]), &varz), json.Unmarshal([]byte(parts[3]), &accountz)); err != nil {
		return kindServer{}, err
	}
	s.AuthConf, s.NatsConf, s.Names = parts[0], parts[1], varz.Metadata[natslayout.FileEntryKey]
	s.Started, s.Loaded, s.Accounts = varz.Start, varz.Loaded, slices.Sorted(slices.Values(accountz.Accounts))
	if s.Started == "" || s.Loaded == "" || len(s.Accounts) == 0 {
		return kindServer{}, fmt.Errorf("%s answers without its times or accounts", name)
	}
	return s, nil
}

func (h *kindHub) servers(t *testing.T, names ...string) [3]kindServer {
	t.Helper()
	require.Len(t, names, 3)
	var servers [3]kindServer
	var found map[string]hubfile.File
	var last error
	testwait.WithinPolling(t, kindRoll, 2*time.Second, fmt.Sprintf("the servers to run %q", names), func() bool {
		last = nil
		for i, name := range names {
			var err error
			if servers[i], err = h.server(t, i); err != nil {
				last = err
				break
			}
			want := h.files[name]
			entry := ""
			if want.ConfigMap != kindShared {
				if entry, err = natslayout.FileEntryOf([]byte(want.AuthConf)); err != nil {
					last = err
					break
				}
			}
			if !slices.Equal(servers[i].Volumes, volumeOf(want)) || servers[i].AuthConf != want.AuthConf || servers[i].NatsConf != want.NatsConf || servers[i].Names != entry {
				last = fmt.Errorf("server %d runs %q and not %s", i, servers[i].Names, name)
				break
			}
		}
		if last == nil {
			found, last = hubfile.OfPods(t.Context(), h.client, kindNamespace, kindHubName)
		}
		if last != nil {
			t.Logf("not yet: %v", last)
		}
		return last == nil
	})
	want := map[string]hubfile.File{}
	for i, name := range names {
		want[fmt.Sprintf("%s-%d", kindHubName, i)] = h.files[name]
	}
	require.Equal(t, want, found)
	return servers
}

func (h *kindHub) shared(t *testing.T) map[string]string {
	t.Helper()
	held, err := h.client.CoreV1().ConfigMaps(kindNamespace).Get(t.Context(), kindShared, metav1.GetOptions{})
	require.NoError(t, err)
	return held.Data
}

func (h *kindHub) settled(t *testing.T, names ...string) [3]kindServer {
	t.Helper()
	testwait.Pause(kubeletSync)
	return h.servers(t, names...)
}

func (h *kindHub) replacePod(t *testing.T, i int, before kindServer) {
	t.Helper()
	name := fmt.Sprintf("%s-%d", kindHubName, i)
	require.NoError(t, h.client.CoreV1().Pods(kindNamespace).Delete(t.Context(), name, metav1.DeleteOptions{}))
	testwait.WithinPolling(t, kindRoll, time.Second, "another pod "+name, func() bool {
		after, err := h.server(t, i)
		return err == nil && after.Pod != before.Pod
	})
}

func (h *kindHub) killContainer(t *testing.T, i int, before kindServer) {
	t.Helper()
	name := fmt.Sprintf("%s-%d", kindHubName, i)
	_, _ = h.kubectl(t, "exec", name, "--container", "nats", "--", "sh", "-c", "kill -9 $(pidof nats-server)")
	testwait.WithinPolling(t, kindRoll, time.Second, "the container of "+name+" to start again", func() bool {
		after, err := h.server(t, i)
		return err == nil && after.Container != before.Container
	})
}

func (h *kindHub) compared(t *testing.T, name string) {
	t.Helper()
	digest, err := natslayout.DeclaredGraphDigestOf([]byte(h.files[name].AuthConf))
	require.NoError(t, err)
	_, err = h.client.CoreV1().ConfigMaps(kindNamespace).Create(t.Context(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: natsproof.ProofsConfigMap}, Data: map[string]string{natsproof.LayoutKey: digest},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
}

func kindCertificate(t *testing.T) (map[string][]byte, *tls.Config) {
	t.Helper()
	dir, only := gcp.WebsocketTLS(t)
	files := map[string][]byte{}
	for _, name := range []string{"tls.crt", "tls.key"} {
		text, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		files[name] = text
	}
	return files, only
}

func (h *kindHub) presents(t *testing.T, i int, only *tls.Config) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), kindAttempt)
	defer cancel()
	forward := exec.CommandContext(ctx, "kubectl", "--kubeconfig", h.kubeconfig, "--namespace", kindNamespace,
		"port-forward", "--address", "127.0.0.1", fmt.Sprintf("pod/%s-%d", kindHubName, i), ":8080")
	var said bytes.Buffer
	forward.Stderr = &said
	output, err := forward.StdoutPipe()
	if err != nil {
		return err
	}
	if err := forward.Start(); err != nil {
		return err
	}
	ended := sync.OnceValue(func() string {
		cancel()
		_ = forward.Wait()
		return said.String()
	})
	defer ended()
	var port int
	if _, err := fmt.Fscanf(output, "Forwarding from 127.0.0.1:%d", &port); err != nil {
		return fmt.Errorf("kubectl port-forward: %w: %s", err, ended())
	}
	conn, err := (&tls.Dialer{Config: only}).DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return fmt.Errorf("%w: kubectl port-forward: %s", err, ended())
	}
	return conn.Close()
}

// TestHubFileOnKubernetes takes one hub of three servers through the first file with accounts and the ones
// after it, on a real Kubernetes. scripts/e2e/hub-file-restart-kind.sh makes the cluster and runs it.
func TestHubFileOnKubernetes(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	h := newKindHub(t)
	step := func(name string, run func(t *testing.T)) {
		began := time.Now()
		if !t.Run(name, func(t *testing.T) {
			h.t = t
			run(t)
		}) {
			t.FailNow()
		}
		t.Logf("%s: %s", name, time.Since(began).Round(time.Second))
	}
	flat := func() *gcp.ClusteredNatsHubArgs { return flatHub("example.more") }
	fileA := func() *gcp.ClusteredNatsHubArgs { return accountsHub("example.a") }
	fileB := func() *gcp.ClusteredNatsHubArgs {
		args := accountsHub("example.b")
		args.MaxFileStoreGb = pulumi.IntRef(5)
		return args
	}
	dropped := func(args *gcp.ClusteredNatsHubArgs) *gcp.ClusteredNatsHubArgs {
		args.DropSharedAuthConf = true
		return args
	}
	var before [3]kindServer
	var old map[string]string

	step("a hub without accounts reloads a changed file", func(t *testing.T) {
		h.deploy(t, "first", 0, flatHub())
		first := h.servers(t, "first", "first", "first")
		h.deploy(t, "flat", 0, flat())
		h.servers(t, "flat", "flat", "flat")
		before = h.settled(t, "flat", "flat", "flat")
		for i := range before {
			require.NotEqual(t, first[i].Loaded, before[i].Loaded, "server %d reloads the file", i)
			require.Equal(t, first[i].Pod, before[i].Pod)
			require.Equal(t, first[i].Started, before[i].Started)
		}
		old = h.shared(t)
		require.Equal(t, h.files["flat"].AuthConf, old["auth.conf"])
	})

	step("the first roll is held after one server", func(t *testing.T) {
		h.deploy(t, "a", 2, fileA())
		h.servers(t, "flat", "flat", "a")
		after := h.settled(t, "flat", "flat", "a")
		require.NotEqual(t, after[0].Accounts, after[2].Accounts, "the file brings accounts")
		require.Equal(t, before[:2], after[:2], "a held server neither restarts nor reloads, and keeps its accounts")
		require.Equal(t, old, h.shared(t), "the old place is as it was")
		held, err := h.client.AppsV1().StatefulSets(kindNamespace).Get(t.Context(), kindHubName, metav1.GetOptions{})
		require.NoError(t, err)
		h.compared(t, "a")
		h.refused(h.args(dropped(fileA())), "dropSharedAuthConf", "2 of 3 servers do not have the StatefulSet's pod template of now")
		require.NoError(t, h.client.CoreV1().ConfigMaps(kindNamespace).Delete(t.Context(), natsproof.ProofsConfigMap, metav1.DeleteOptions{}))
		h.refused(h.args(dropped(fileA())), "dropSharedAuthConf", "has no key layout")
		again, err := h.client.AppsV1().StatefulSets(kindNamespace).Get(t.Context(), kindHubName, metav1.GetOptions{})
		require.NoError(t, err)
		require.Equal(t, held.Generation, again.Generation)
		require.Equal(t, old, h.shared(t))
	})

	restarts := func(t *testing.T, names ...string) [3]kindServer {
		t.Helper()
		now := h.servers(t, names...)
		for i := range now {
			h.killContainer(t, i, now[i])
			killed := h.servers(t, names...)
			require.Equal(t, now[i].Pod, killed[i].Pod)
			require.NotEqual(t, now[i].Container, killed[i].Container)
			h.replacePod(t, i, now[i])
			now = h.servers(t, names...)
		}
		return now
	}
	step("each server that restarts in the held first roll keeps its file", func(t *testing.T) {
		before = restarts(t, "flat", "flat", "a")
	})

	step("the way back from the middle of the first roll", func(t *testing.T) {
		h.deploy(t, "flat", 0, flat())
		after := h.settled(t, "flat", "flat", "flat")
		require.Equal(t, before[:2], after[:2], "a server that never left the file does not restart")
		require.Equal(t, old, h.shared(t))
	})

	step("the first roll", func(t *testing.T) {
		h.deploy(t, "a", 0, fileA())
		before = h.servers(t, "a", "a", "a")
		require.Equal(t, old, h.shared(t))
	})

	step("the old place loses the file after the comparison", func(t *testing.T) {
		h.refused(h.args(dropped(fileA())), "dropSharedAuthConf", "has no key layout")
		h.compared(t, "a")
		h.deploy(t, "a", 0, dropped(fileA()))
		require.Equal(t, []string{"nats.conf"}, slices.Collect(maps.Keys(h.shared(t))))
		require.Equal(t, before, h.settled(t, "a", "a", "a"), "no server restarts for it")
		h.replacePod(t, 1, before[1])
		before = h.servers(t, "a", "a", "a")
	})

	step("a later roll is held after one server", func(t *testing.T) {
		h.deploy(t, "b", 2, dropped(fileB()))
		require.NotEqual(t, h.files["a"].NatsConf, h.files["b"].NatsConf)
		h.servers(t, "a", "a", "b")
		after := h.settled(t, "a", "a", "b")
		require.Equal(t, before[:2], after[:2])
		before = restarts(t, "a", "a", "b")
	})

	step("the way back from the middle of a later roll", func(t *testing.T) {
		h.deploy(t, "a", 0, dropped(fileA()))
		after := h.servers(t, "a", "a", "a")
		require.Equal(t, before[:2], after[:2], "a server that never left the file does not restart")
	})

	step("a held roll is let go", func(t *testing.T) {
		h.deploy(t, "b", 2, dropped(fileB()))
		held := h.servers(t, "a", "a", "b")
		h.deploy(t, "b", 0, dropped(fileB()))
		after := h.servers(t, "b", "b", "b")
		require.Equal(t, held[2], after[2], "the server that has the file does not restart")
	})

	step("back to a file whose object is gone, and forward again", func(t *testing.T) {
		require.NoError(t, h.client.CoreV1().ConfigMaps(kindNamespace).Delete(t.Context(), h.files["a"].ConfigMap, metav1.DeleteOptions{}))
		h.deploy(t, "a", 0, dropped(fileA()))
		h.servers(t, "a", "a", "a")
		h.deploy(t, "b", 0, dropped(fileB()))
		h.servers(t, "b", "b", "b")
		require.NotContains(t, h.shared(t), "auth.conf")
	})

	step("a renewed certificate reaches each server by the reloader", func(t *testing.T) {
		first, onlyFirst := kindCertificate(t)
		renewed, onlyRenewed := kindCertificate(t)
		secrets := h.client.CoreV1().Secrets(kindNamespace)
		held, err := secrets.Create(t.Context(), &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: kindTLSSecret}, Type: corev1.SecretTypeTLS, Data: first,
		}, metav1.CreateOptions{})
		require.NoError(t, err)
		args := fileB()
		args.Websocket = &gcp.ClusteredHubWebsocketArgs{Hostname: kindListener, TLSSecretName: kindTLSSecret}
		h.deploy(t, "listener", 0, dropped(args))
		before := h.servers(t, "listener", "listener", "listener")
		present := func(what string, only *tls.Config) {
			for i := range before {
				testwait.WithinPolling(t, kindRoll, 2*time.Second, fmt.Sprintf("server %d to present %s", i, what), func() bool {
					err := h.presents(t, i, only)
					if err != nil {
						t.Logf("not yet: server %d: %v", i, err)
					}
					return err == nil
				})
			}
		}
		present("the first certificate", onlyFirst)
		held.Data = renewed
		_, err = secrets.Update(t.Context(), held, metav1.UpdateOptions{})
		require.NoError(t, err)
		present("the renewed certificate", onlyRenewed)
		after := h.servers(t, "listener", "listener", "listener")
		for i := range after {
			require.NotEqual(t, before[i].Loaded, after[i].Loaded, "server %d reloads for it", i)
			after[i].Loaded = before[i].Loaded
		}
		require.Equal(t, before, after, "no server restarts for it, and each keeps its file and its accounts")
	})

	step("the way back to a file without accounts", func(t *testing.T) {
		h.deploy(t, "flat", 0, flat())
		h.servers(t, "flat", "flat", "flat")
		require.Equal(t, old, h.shared(t))
	})

	step("a new hub that began with accounts goes back before anything updates it", func(t *testing.T) {
		const namespace = "envoy-new"
		_, err := h.client.CoreV1().Namespaces().Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}, metav1.CreateOptions{})
		require.NoError(t, err)
		created := newHubStackOn(t, h.text)
		for _, args := range []*gcp.ClusteredNatsHubArgs{fileA(), flat()} {
			args = h.args(args)
			args.Namespace = namespace
			settings := created.apply(args)
			now, err := hubfile.Now(t.Context(), h.client, namespace, kindHubName)
			require.NoError(t, err)
			require.Equal(t, settings.AuthConf, now.AuthConf)
			hub, err := h.client.AppsV1().StatefulSets(namespace).Get(t.Context(), kindHubName, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, volumeOf(now), hubVolumes(hub.Spec.Template.Spec))
		}
	})
}
