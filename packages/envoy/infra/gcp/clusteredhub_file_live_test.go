//go:build natslive

package gcp_test

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
)

const fileHubTLSSecret = "nats-websocket-tls"

type fileHubRender struct {
	*clusteredHubRender
	template        corev1.PodTemplateSpec
	keepsSharedData bool
}

func renderFileHub(t *testing.T, args *gcp.ClusteredNatsHubArgs) fileHubRender {
	t.Helper()
	r := fileHubRender{clusteredHubRender: renderClusteredHubArgs(t, liveHubKeys{}, args)}
	template, err := json.Marshal(dig(t, r.one(t, "StatefulSet", r.release), "spec", "template"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(template, &r.template))
	transform, err := gcp.ClusteredHubChartTransformOf(args)
	require.NoError(t, err)
	shared := hubfile.SharedConfigMapName(r.release)
	deployed := transform(t.Context(), &pulumi.ResourceTransformArgs{
		Custom: true, Type: configMapType, Name: r.release + ":" + r.namespace + "/" + shared,
		Props: pulumi.Map{"metadata": pulumi.Map{"name": pulumi.String(shared)}, "data": pulumi.Map{clusteredHubAuthConfKey: pulumi.String("")}},
	})
	require.NotNil(t, deployed)
	r.keepsSharedData = slices.Contains(deployed.Opts.IgnoreChanges, "data")
	return r
}

type filePod struct {
	*hubServer
	template  corev1.PodTemplateSpec
	websocket int
	local     *strings.Replacer
	mounted   map[string]map[string]string
}

func (p *filePod) container(name string) *corev1.Container {
	at := slices.IndexFunc(p.template.Spec.Containers, func(c corev1.Container) bool { return c.Name == name })
	if at < 0 {
		return nil
	}
	return &p.template.Spec.Containers[at]
}

func (p *filePod) localArgs(container *corev1.Container) []string {
	args := slices.Clone(container.Args)
	for i := range args {
		args[i] = p.local.Replace(args[i])
	}
	return args
}

func (p *filePod) mountDir(mount corev1.VolumeMount) string {
	if mount.Name == "pid" {
		return p.dir
	}
	return filepath.Join(p.dir, mount.Name)
}

func (p *filePod) restartExited(t *testing.T) {
	t.Helper()
	select {
	case <-p.proc.Exited:
		t.Logf("%s exited and starts again", p.name)
		p.start(t)
	default:
	}
}

type fileServer struct {
	Pid             int
	Started, Loaded string
	Names           string
	Accounts        []string
	Volume          string
	Files           map[string]string
}

func (p *filePod) read(t *testing.T) (fileServer, error) {
	t.Helper()
	var varz struct {
		Start    string            `json:"start"`
		Loaded   string            `json:"config_load_time"`
		Metadata map[string]string `json:"metadata"`
	}
	var accountz struct {
		Accounts []string `json:"accounts"`
	}
	if err := errors.Join(p.monitorJSON("/varz", &varz), p.monitorJSON("/accountz", &accountz)); err != nil {
		return fileServer{}, err
	}
	s := fileServer{
		Pid: p.proc.Cmd.Process.Pid, Started: varz.Start, Loaded: varz.Loaded,
		Names: varz.Metadata[natslayout.FileEntryKey], Accounts: slices.Sorted(slices.Values(accountz.Accounts)),
	}
	if s.Started == "" || s.Loaded == "" || len(s.Accounts) == 0 {
		return fileServer{}, fmt.Errorf("%s answers without its times or accounts", p.name)
	}
	dir := filepath.Dir(p.podArgs[slices.Index(p.podArgs, "--config")+1])
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fileServer{}, err
	}
	s.Volume, s.Files = filepath.Base(dir), map[string]string{}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "..") {
			s.Files[entry.Name()] = fileSHA256(t, filepath.Join(dir, entry.Name()))
		}
	}
	return s, nil
}

func textSHA256(text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}

type fileHub struct {
	reloader string
	objects  map[string]map[string]string
	pods     []*filePod
}

func startFileHub(t *testing.T, r fileHubRender, reloader string, secrets map[string]map[string]string) *fileHub {
	t.Helper()
	h := &fileHub{reloader: reloader, objects: maps.Clone(secrets)}
	if h.objects == nil {
		h.objects = map[string]map[string]string{}
	}
	h.writeConfigMaps(t, r)
	natsServer := hubFixturePath(t, natsServerTool)
	host := testport.LoopbackIP().String()
	startHubServers(t, "the hub's three servers", host, 3, func(ports []int) []*hubServer {
		websockets := reservePortsOn(t, host, 3)
		servers := make([]*hubServer, 3)
		h.pods = make([]*filePod, 3)
		for i := range servers {
			servers[i] = &hubServer{
				name: fmt.Sprintf("%s-%d", r.release, i), dir: t.TempDir(), binary: natsServer, host: host,
				client: ports[3*i], monitor: ports[3*i+1], route: ports[3*i+2], peers: servers,
			}
			servers[i].env = []string{"SERVER_NAME=" + servers[i].name}
			h.pods[i] = &filePod{hubServer: servers[i], websocket: websockets[i]}
			h.create(t, h.pods[i], r.template)
		}
		return servers
	})
	for _, pod := range h.pods {
		h.startReloader(t, pod)
	}
	return h
}

func (h *fileHub) create(t *testing.T, pod *filePod, template corev1.PodTemplateSpec) {
	t.Helper()
	pod.template, pod.mounted = template, map[string]map[string]string{}
	server := pod.container("nats")
	require.NotNil(t, server, "the pod has a server")
	local := []string{`"port": 8080`, fmt.Sprintf(`"host": %q, "port": %d`, pod.host, pod.websocket)}
	for _, mount := range server.VolumeMounts {
		dir := pod.mountDir(mount)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		local = append(local, mount.MountPath+"/", dir+"/", strconv.Quote(mount.MountPath), strconv.Quote(dir))
	}
	pod.local = strings.NewReplacer(local...)
	pod.podArgs = pod.localArgs(server)
	require.Contains(t, pod.podArgs, "--config")
	h.mount(t, pod)
}

func (h *fileHub) startReloader(t *testing.T, pod *filePod) {
	t.Helper()
	container := pod.container("reloader")
	if h.reloader == "" || container == nil {
		return
	}
	pod.reloader = startLogged(t, pod.name+" reloader", exec.Command(h.reloader, pod.localArgs(container)...))
	pod.reloader.WaitForOutput(t, fmt.Sprintf("Live, ready to kick pid %d", pod.proc.Cmd.Process.Pid))
}

func (h *fileHub) writeConfigMaps(t *testing.T, r fileHubRender) {
	t.Helper()
	for _, manifest := range r.manifests {
		if manifest["kind"] != "ConfigMap" {
			continue
		}
		name := dig(t, manifest, "metadata", "name").(string)
		if _, held := h.objects[name]; held && r.keepsSharedData && name == hubfile.SharedConfigMapName(r.release) {
			continue
		}
		h.objects[name] = stringMap(t, manifest["data"])
	}
}

func (h *fileHub) volumeFiles(t *testing.T, pod *filePod, name string) map[string]string {
	t.Helper()
	object := func(name string) map[string]string {
		require.Contains(t, h.objects, name, "the object that the pod mounts is there")
		return h.objects[name]
	}
	at := slices.IndexFunc(pod.template.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == name })
	if at < 0 {
		return nil
	}
	files := map[string]string{}
	switch volume := pod.template.Spec.Volumes[at]; {
	case volume.ConfigMap != nil:
		maps.Copy(files, object(volume.ConfigMap.Name))
	case volume.Secret != nil:
		maps.Copy(files, object(volume.Secret.SecretName))
	case volume.Projected != nil:
		for _, source := range volume.Projected.Sources {
			if from := source.ConfigMap; from != nil {
				for _, item := range from.Items {
					files[item.Path] = object(from.Name)[item.Key]
				}
			}
			if from := source.DownwardAPI; from != nil {
				for _, item := range from.Items {
					key := strings.TrimSuffix(strings.TrimPrefix(item.FieldRef.FieldPath, "metadata.annotations['"), "']")
					files[item.Path] = pod.template.Annotations[key]
				}
			}
		}
	}
	for file, text := range files {
		files[file] = pod.local.Replace(text)
	}
	return files
}

func (h *fileHub) mount(t *testing.T, pod *filePod) {
	t.Helper()
	for _, mount := range pod.container("nats").VolumeMounts {
		files := h.volumeFiles(t, pod, mount.Name)
		if len(files) > 0 && !maps.Equal(files, pod.mounted[mount.Name]) {
			writeVolume(t, pod.mountDir(mount), files)
			pod.mounted[mount.Name] = files
		}
	}
}

func writeVolume(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	const data, next = "..data", "..data_tmp"
	before, err := os.Readlink(filepath.Join(dir, data))
	if !errors.Is(err, os.ErrNotExist) {
		require.NoError(t, err)
	}
	payload, err := os.MkdirTemp(dir, "..payload-")
	require.NoError(t, err)
	for name, text := range files {
		require.NoError(t, os.WriteFile(filepath.Join(payload, name), []byte(text), 0o600))
	}
	require.NoError(t, os.Symlink(filepath.Base(payload), filepath.Join(dir, next)))
	require.NoError(t, os.Rename(filepath.Join(dir, next), filepath.Join(dir, data)))
	for name := range files {
		if err := os.Symlink(path.Join(data, name), filepath.Join(dir, name)); !errors.Is(err, os.ErrExist) {
			require.NoError(t, err)
		}
	}
	if before == "" {
		return
	}
	held, err := os.ReadDir(filepath.Join(dir, before))
	require.NoError(t, err)
	for _, file := range held {
		if _, stays := files[file.Name()]; !stays {
			require.NoError(t, os.Remove(filepath.Join(dir, file.Name())))
		}
	}
	require.NoError(t, os.RemoveAll(filepath.Join(dir, before)))
}

func (h *fileHub) deploy(t *testing.T, r fileHubRender, partition int) {
	t.Helper()
	h.writeConfigMaps(t, r)
	for _, pod := range slices.Backward(h.pods[partition:]) {
		if reflect.DeepEqual(pod.template, r.template) {
			continue
		}
		if pod.reloader != nil {
			pod.reloader.Terminate(t)
			pod.reloader.WaitExit(t, "SIGTERM before the pod's server stops")
			pod.reloader = nil
		}
		pod.proc.Terminate(t)
		pod.proc.WaitExit(t, "SIGTERM")
		h.create(t, pod, r.template)
		pod.start(t)
		h.startReloader(t, pod)
	}
	for _, pod := range h.pods {
		h.mount(t, pod)
	}
}

func (h *fileHub) servers(t *testing.T) []fileServer {
	t.Helper()
	servers := make([]fileServer, len(h.pods))
	for i, pod := range h.pods {
		within(t, pod.name+" to answer", func() (err error) {
			pod.restartExited(t)
			servers[i], err = pod.read(t)
			return err
		})
	}
	return servers
}

func (h *fileHub) serversAfterReload(t *testing.T, before []fileServer) []fileServer {
	t.Helper()
	after := before
	testwait.HeldBeforeGiveUp(t, func() bool {
		after = h.servers(t)
		return !slices.ContainsFunc(after, func(now fileServer) bool {
			return slices.ContainsFunc(before, func(then fileServer) bool { return now.Loaded == then.Loaded })
		})
	})
	return after
}

func (h *fileHub) present(t *testing.T, only *tls.Config) error {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	var last error
	testwait.HeldBeforeGiveUp(t, func() bool {
		for _, pod := range h.pods {
			pod.restartExited(t)
			var conn net.Conn
			if conn, last = (&tls.Dialer{Config: only}).DialContext(ctx, "tcp", net.JoinHostPort(pod.host, strconv.Itoa(pod.websocket))); last != nil {
				last = fmt.Errorf("%s: %w", pod.name, last)
				return false
			}
			_ = conn.Close()
		}
		return true
	})
	return last
}

func fileHubCertificate(t *testing.T) (map[string]string, *tls.Config) {
	t.Helper()
	dir, only := gcp.WebsocketTLS(t)
	files := map[string]string{}
	for _, name := range []string{"tls.crt", "tls.key"} {
		text, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		files[name] = string(text)
	}
	return files, only
}

// TestHubFileReload changes the file of a hub without accounts in the ConfigMap that its three servers
// mount, and each server's own reloader brings the change in with no restart. The deploy that brings the
// first accounts is then held after one server. It changes no file of the other two, and the same
// reloaders do nothing to them.
func TestHubFileReload(t *testing.T) {
	t.Parallel()
	changed := accountLayoutArgs()
	operator := changed.Users[1].Permissions
	operator.Publish.Allow = append(operator.Publish.Allow, "example.more")
	flat, more, accounts := renderFileHub(t, accountLayoutArgs()), renderFileHub(t, changed), renderFileHub(t, hubWithAccounts())
	require.NotEqual(t, flat.authConf, more.authConf)
	h := startFileHub(t, flat, hubFixturePath(t, reloaderTool), nil)
	first := h.servers(t)
	for i, server := range first {
		require.Empty(t, server.Names, "server %d reports no name of a file without accounts", i)
	}

	began := time.Now()
	h.deploy(t, more, 0)
	reloaded := h.serversAfterReload(t, first)
	took := time.Since(began)
	for i, server := range reloaded {
		require.NotEqual(t, first[i].Loaded, server.Loaded, "server %d reloads the file", i)
		require.Equal(t, first[i].Pid, server.Pid, "server %d does not restart for it", i)
		require.Equal(t, first[i].Started, server.Started, "server %d does not restart for it", i)
		require.Empty(t, server.Names, "server %d reports no name of a file without accounts", i)
		require.Equal(t, textSHA256(more.authConf), server.Files[clusteredHubAuthConfKey])
	}

	h.deploy(t, accounts, 2)
	testwait.Span(t, 2*time.Second+3*took, "a reloader that does nothing says nothing, and one that acts does so at a change or at its second look at the files, one second later")
	after := h.servers(t)
	require.Equal(t, textSHA256(accounts.authConf), after[2].Files[clusteredHubAuthConfKey], "the deploy brings its file to one server")
	require.Equal(t, reloaded[:2], after[:2], "a server whose file does not change neither restarts nor reloads")
}

// TestHubFileAccounts holds the first roll of a hub to a file with accounts after one server. That server
// has the file's accounts and names the file, and each of the three that is killed starts again on its
// store with the file, the name and the accounts that it had.
func TestHubFileAccounts(t *testing.T) {
	t.Parallel()
	flat, accounts := renderFileHub(t, accountLayoutArgs()), renderFileHub(t, hubWithAccounts())
	h := startFileHub(t, flat, "", nil)
	h.deploy(t, accounts, 2)
	before := h.servers(t)
	rolled := before[2]
	require.NotEqual(t, before[0].Accounts, rolled.Accounts, "the file brings accounts")
	declared, err := natslayout.DeclaredGraphOf([]byte(accounts.authConf))
	require.NoError(t, err)
	require.NotEmpty(t, declared.Accounts)
	require.Subset(t, rolled.Accounts, slices.Collect(maps.Keys(declared.Accounts)), "the server has each account of its file")
	require.Equal(t, hubfile.OwnVolume, rolled.Volume)
	require.Equal(t, textSHA256(accounts.authConf), rolled.Files[clusteredHubAuthConfKey])
	entry, err := natslayout.FileEntryOf([]byte(accounts.authConf))
	require.NoError(t, err)
	require.Equal(t, entry, rolled.Names, "the server reports the name of its file")

	for i, pod := range h.pods {
		pod.kill(t)
		require.NoError(t, pod.tryStart(t), "server %d starts again", i)
		after := h.servers(t)[i]
		require.NotEqual(t, before[i].Pid, after.Pid, "server %d is another process", i)
		require.NotEqual(t, before[i].Started, after.Started, "server %d is a new start", i)
		after.Pid, after.Started, after.Loaded = before[i].Pid, before[i].Started, before[i].Loaded
		require.Equal(t, before[i], after, "server %d keeps its file, its name and its accounts", i)
	}
}

// TestHubFileCertificate renews the certificate of a hub's WebSocket listener in the Secret that its three
// servers mount. Each server's reloader watches the files that the chart names to it, and brings the
// renewed certificate in with no restart.
func TestHubFileCertificate(t *testing.T) {
	t.Parallel()
	args := hubWithAccounts()
	args.Websocket = &gcp.ClusteredHubWebsocketArgs{Hostname: "nats.internal.example", TLSSecretName: fileHubTLSSecret}
	first, onlyFirst := fileHubCertificate(t)
	renewed, onlyRenewed := fileHubCertificate(t)
	h := startFileHub(t, renderFileHub(t, args), hubFixturePath(t, reloaderTool), map[string]map[string]string{fileHubTLSSecret: first})
	require.NoError(t, h.present(t, onlyFirst), "each server presents the first certificate")
	before := h.servers(t)

	h.objects[fileHubTLSSecret] = renewed
	for _, pod := range h.pods {
		h.mount(t, pod)
	}
	assert.NoError(t, h.present(t, onlyRenewed), "each server presents the renewed certificate")
	after := h.servers(t)
	for i := range after {
		assert.NotEqual(t, before[i].Loaded, after[i].Loaded, "server %d reloads for it", i)
		after[i].Loaded = before[i].Loaded
	}
	require.Equal(t, before, after, "no server restarts for it, and each keeps its file and its accounts")
}
