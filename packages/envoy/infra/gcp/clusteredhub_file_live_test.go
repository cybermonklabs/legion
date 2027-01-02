//go:build natslive

package gcp_test

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/cybermonklabs/legion/internal/testkit/testport"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

const fileHubTLSSecret = "nats-websocket-tls"

type fileHubRender struct {
	*clusteredHubRender
	template corev1.PodTemplateSpec
	accounts []string
	entry    string
}

func renderFileHub(t *testing.T, args *gcp.ClusteredNatsHubArgs) fileHubRender {
	t.Helper()
	r := fileHubRender{clusteredHubRender: renderClusteredHubArgs(t, liveHubKeys{}, args)}
	encoded, err := json.Marshal(dig(t, r.one(t, "StatefulSet", r.release), "spec", "template"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(encoded, &r.template))
	declared, err := natslayout.DeclaredGraphOf([]byte(r.settings.AuthConf))
	require.NoError(t, err)
	if r.accounts = slices.Collect(maps.Keys(declared.Accounts)); len(r.accounts) > 0 {
		r.entry, err = natslayout.FileEntryOf([]byte(r.settings.AuthConf))
		require.NoError(t, err)
	}
	return r
}

type filePod struct {
	*hubServer
	template  corev1.PodTemplateSpec
	websocket int
	local     *strings.Replacer
	mounted   map[string]map[string]string
}

func (p *filePod) container(t *testing.T, name string) corev1.Container {
	t.Helper()
	at := slices.IndexFunc(p.template.Spec.Containers, func(c corev1.Container) bool { return c.Name == name })
	require.GreaterOrEqual(t, at, 0, "the pod has the container %s", name)
	return p.template.Spec.Containers[at]
}

func (p *filePod) localArgs(container corev1.Container) []string {
	args := slices.Clone(container.Args)
	for i := range args {
		args[i] = p.local.Replace(args[i])
	}
	return args
}

func (p *filePod) mountDir(volume string) string {
	if volume == "pid" {
		return p.dir
	}
	return filepath.Join(p.dir, volume)
}

func (p *filePod) configDir(t *testing.T) string {
	t.Helper()
	mounts := p.container(t, "nats").VolumeMounts
	at := slices.IndexFunc(mounts, func(m corev1.VolumeMount) bool { return m.MountPath == "/etc/nats-config" })
	require.GreaterOrEqual(t, at, 0, "the server mounts its configuration files")
	return p.mountDir(mounts[at].Name)
}

func (p *filePod) configFiles(t *testing.T) map[string]string {
	t.Helper()
	dir := p.configDir(t)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	files := map[string]string{}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "..") {
			files[entry.Name()] = fileSHA256(t, filepath.Join(dir, entry.Name()))
		}
	}
	return files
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
	Started, Loaded, Digest string
	Names                   string
	Accounts                []string
	MaxStore                int64
}

func (p *filePod) server(t *testing.T) fileServer {
	t.Helper()
	var varz struct {
		Start     string            `json:"start"`
		Loaded    string            `json:"config_load_time"`
		Digest    string            `json:"config_digest"`
		Metadata  map[string]string `json:"metadata"`
		JetStream struct {
			Config struct {
				MaxStorage int64 `json:"max_storage"`
			} `json:"config"`
		} `json:"jetstream"`
	}
	var accountz struct {
		Accounts []string `json:"accounts"`
	}
	within(t, p.name+" to answer", func() error {
		p.restartExited(t)
		return errors.Join(p.monitorJSON("/varz", &varz), p.monitorJSON("/accountz", &accountz))
	})
	require.NotEmpty(t, varz.Start)
	require.NotEmpty(t, varz.Loaded)
	require.NotEmpty(t, varz.Digest)
	return fileServer{
		Started: varz.Start, Loaded: varz.Loaded, Digest: varz.Digest, Names: varz.Metadata[natslayout.FileEntryKey],
		Accounts: slices.Sorted(slices.Values(accountz.Accounts)), MaxStore: varz.JetStream.Config.MaxStorage,
	}
}

type fileHub struct {
	reloader string
	objects  map[string]map[string]string
	pods     []*filePod
}

func startFileHub(t *testing.T, r fileHubRender, reloader string, secrets map[string]map[string]string) *fileHub {
	t.Helper()
	h := &fileHub{reloader: reloader, objects: map[string]map[string]string{}}
	maps.Copy(h.objects, secrets)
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
			h.create(t, h.pods[i], r)
		}
		return servers
	})
	for _, pod := range h.pods {
		h.watch(t, pod)
	}
	return h
}

func (h *fileHub) create(t *testing.T, pod *filePod, r fileHubRender) {
	t.Helper()
	pod.template, pod.mounted = r.template, map[string]map[string]string{}
	server := pod.container(t, "nats")
	local := []string{`"port": 8080`, fmt.Sprintf(`"host": %q, "port": %d`, pod.host, pod.websocket)}
	for _, mount := range server.VolumeMounts {
		dir := pod.mountDir(mount.Name)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		local = append(local, mount.MountPath+"/", dir+"/", strconv.Quote(mount.MountPath), strconv.Quote(dir))
	}
	pod.local = strings.NewReplacer(local...)
	h.mount(t, pod)
	pod.podArgs = r.startArgs(t, pod.configDir(t), pod.dir, pod.name, nil)
}

func (h *fileHub) watch(t *testing.T, pod *filePod) {
	t.Helper()
	if h.reloader != "" {
		pod.startReloader(t, h.reloader, pod.localArgs(pod.container(t, "reloader")))
	}
}

func (h *fileHub) writeConfigMaps(t *testing.T, r fileHubRender) {
	t.Helper()
	for _, manifest := range r.manifests {
		if manifest["kind"] == "ConfigMap" {
			h.objects[dig(t, manifest, "metadata", "name").(string)] = stringMap(t, manifest["data"])
		}
	}
}

func (h *fileHub) object(t *testing.T, name string) map[string]string {
	t.Helper()
	require.Contains(t, h.objects, name, "the object that the pod mounts is there")
	return h.objects[name]
}

func (h *fileHub) volumeFiles(t *testing.T, pod *filePod, name string) map[string]string {
	t.Helper()
	at := slices.IndexFunc(pod.template.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == name })
	if at < 0 {
		return nil
	}
	files := map[string]string{}
	switch volume := pod.template.Spec.Volumes[at]; {
	case volume.EmptyDir != nil:
	case volume.ConfigMap != nil:
		maps.Copy(files, h.object(t, volume.ConfigMap.Name))
	case volume.Secret != nil:
		maps.Copy(files, h.object(t, volume.Secret.SecretName))
	case volume.Projected != nil:
		for _, source := range volume.Projected.Sources {
			require.True(t, source.ConfigMap != nil || source.DownwardAPI != nil, "the test knows the kind of each source of the volume %s", name)
			if from := source.ConfigMap; from != nil {
				for _, item := range from.Items {
					text, held := h.object(t, from.Name)[item.Key]
					require.True(t, held, "%s holds %s", from.Name, item.Key)
					files[item.Path] = text
				}
			}
			if from := source.DownwardAPI; from != nil {
				for _, item := range from.Items {
					key := strings.TrimSuffix(strings.TrimPrefix(item.FieldRef.FieldPath, "metadata.annotations['"), "']")
					text, held := pod.template.Annotations[key]
					require.True(t, held, "the pod template has the field %s", item.FieldRef.FieldPath)
					files[item.Path] = text
				}
			}
		}
	default:
		require.Fail(t, "the test does not know this kind of volume", name)
	}
	for file, text := range files {
		files[file] = pod.local.Replace(text)
	}
	return files
}

func (h *fileHub) mount(t *testing.T, pod *filePod) {
	t.Helper()
	for _, mount := range pod.container(t, "nats").VolumeMounts {
		files := h.volumeFiles(t, pod, mount.Name)
		if len(files) > 0 && !maps.Equal(files, pod.mounted[mount.Name]) {
			writeVolume(t, pod.mountDir(mount.Name), files)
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
	if before != "" {
		require.NoError(t, os.RemoveAll(filepath.Join(dir, before)))
	}
}

func (h *fileHub) deploy(t *testing.T, r fileHubRender, partition int) {
	t.Helper()
	h.writeConfigMaps(t, r)
	for _, pod := range h.pods {
		h.mount(t, pod)
	}
	for _, pod := range slices.Backward(h.pods[partition:]) {
		if reflect.DeepEqual(pod.template, r.template) {
			continue
		}
		pod.stop(t)
		h.create(t, pod, r)
		pod.start(t)
		h.watch(t, pod)
	}
}

func (h *fileHub) servers(t *testing.T) []fileServer {
	t.Helper()
	servers := make([]fileServer, len(h.pods))
	for i, pod := range h.pods {
		servers[i] = pod.server(t)
	}
	return servers
}

var reloadedFor = regexp.MustCompile(`signal to reload changes from: \[(.*)\]`)

func (h *fileHub) requireReload(t *testing.T, before []fileServer, changed ...string) {
	t.Helper()
	after := testwait.Until(t, "each server to reload", func() ([]fileServer, bool) {
		now := h.servers(t)
		for i := range now {
			if now[i].Loaded == before[i].Loaded {
				return now, false
			}
		}
		return now, true
	})
	for i := range after {
		if slices.Contains(changed, clusteredHubAuthConfKey) {
			require.NotEqual(t, before[i].Digest, after[i].Digest, "server %d loads the changed file", i)
			after[i].Digest = before[i].Digest
		}
		after[i].Loaded = before[i].Loaded
	}
	require.Equal(t, before, after, "no server restarts for it, and each keeps the name of its file, its accounts, its store and all else that its files set")
	for i, pod := range h.pods {
		for _, signal := range reloadedFor.FindAllStringSubmatch(pod.reloader.Output.String(), -1) {
			for _, file := range strings.Fields(signal[1]) {
				require.Contains(t, changed, filepath.Base(file), "server %d reloads for no other file", i)
			}
		}
	}
}

func (h *fileHub) requireRuns(t *testing.T, i int, r fileHubRender) {
	t.Helper()
	pod := h.pods[i]
	server := pod.server(t)
	accounts := slices.DeleteFunc(server.Accounts, func(name string) bool {
		return name == natslayout.SystemAccount || name == natslayout.GlobalAccount
	})
	require.ElementsMatch(t, r.accounts, accounts, "server %d has the accounts of its file, and no other beside NATS's own two", i)
	require.Equal(t, r.entry, server.Names, "server %d reports the name of its file, or none where the file has no accounts", i)
	require.Equal(t, int64(r.settings.MaxFileStoreGb)<<30, server.MaxStore, "server %d runs the nats.conf of its file", i)
	text, err := os.ReadFile(filepath.Join(pod.configDir(t), clusteredHubAuthConfKey))
	require.NoError(t, err)
	require.True(t, bytes.Equal([]byte(r.settings.AuthConf), text), "server %d has each byte of its file", i)
}

func (h *fileHub) requirePresent(t *testing.T, what string, only *tls.Config) {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	for _, pod := range h.pods {
		within(t, pod.name+" to present "+what, func() error {
			pod.restartExited(t)
			conn, err := (&tls.Dialer{Config: only}).DialContext(ctx, "tcp", net.JoinHostPort(pod.host, strconv.Itoa(pod.websocket)))
			if err != nil {
				return err
			}
			return conn.Close()
		})
	}
}

func withOtherFile(args *gcp.ClusteredNatsHubArgs) *gcp.ClusteredNatsHubArgs {
	operator := args.Users[1].Permissions
	operator.Publish.Allow = append(slices.Clone(operator.Publish.Allow), "example.more")
	return args
}

func fileHubsWithAccounts(t *testing.T, websocket *gcp.ClusteredHubWebsocketArgs) (a, b fileHubRender) {
	t.Helper()
	argsA, argsB := hubWithAccounts(), withOtherFile(hubWithAccounts())
	argsA.MaxFileStoreGb, argsB.MaxFileStoreGb = pulumi.IntRef(4), pulumi.IntRef(5)
	argsA.Websocket, argsB.Websocket = websocket, websocket
	a, b = renderFileHub(t, argsA), renderFileHub(t, argsB)
	require.NotEmpty(t, a.accounts)
	require.NotEqual(t, a.entry, b.entry)
	return a, b
}

// TestHubFileReload changes the file of a hub without accounts in the ConfigMap that its three servers
// mount. Each server's own reloader brings the change in, and no server restarts for it. A server that reloads
// reports a new load time also where it read what it had, and a new digest only where its configuration changed.
func TestHubFileReload(t *testing.T) {
	t.Parallel()
	first, changed := renderFileHub(t, accountLayoutArgs()), renderFileHub(t, withOtherFile(accountLayoutArgs()))
	require.NotEqual(t, first.settings.AuthConf, changed.settings.AuthConf)
	h := startFileHub(t, first, hubFixturePath(t, reloaderTool), nil)
	before := h.servers(t)

	h.deploy(t, changed, 0)
	h.requireReload(t, before, clusteredHubAuthConfKey)
	for i := range h.pods {
		h.requireRuns(t, i, changed)
	}
}

// TestHubFileAccounts holds the roll of a hub from one file with accounts to another after one server. That
// server runs the new file, and the two others still have theirs: each of the three that is killed starts
// again on its store with the file and the accounts that it had, and with no other. No reloader runs, so a
// server that lost its file shows that at its next start.
func TestHubFileAccounts(t *testing.T) {
	t.Parallel()
	a, b := fileHubsWithAccounts(t, nil)
	h := startFileHub(t, a, "", nil)
	files := make([]map[string]string, len(h.pods))
	for i, pod := range h.pods {
		files[i] = pod.configFiles(t)
	}
	h.deploy(t, b, 2)
	h.requireRuns(t, 2, b)
	files[2] = h.pods[2].configFiles(t)

	for i, file := range []fileHubRender{a, a, b} {
		h.pods[i].kill(t)
		require.NoError(t, h.pods[i].tryStart(t), "server %d starts again", i)
		h.requireRuns(t, i, file)
		require.Equal(t, files[i], h.pods[i].configFiles(t), "server %d has the configuration files that it had, and no other", i)
	}
}

// TestHubFileCertificate holds the roll of a hub from one file with accounts to another after one server,
// and then renews the certificate of the WebSocket listener in the Secret that the three servers mount.
// Each server's reloader brings the renewed certificate in with no restart. The server then reads all of its
// files again, so each of the two that the roll has not reached would show now that the roll changed its file.
// A reloader handles changes in their order and logs the file of each reload, so its log shows by then that the
// roll made none.
func TestHubFileCertificate(t *testing.T) {
	t.Parallel()
	old, onlyOld := websocketTLSSecret(t)
	renewed, onlyRenewed := websocketTLSSecret(t)
	a, b := fileHubsWithAccounts(t, &gcp.ClusteredHubWebsocketArgs{Hostname: "nats.internal.example", TLSSecretName: fileHubTLSSecret})
	h := startFileHub(t, a, hubFixturePath(t, reloaderTool), map[string]map[string]string{fileHubTLSSecret: old})
	h.requirePresent(t, "the first certificate", onlyOld)
	first := h.servers(t)
	h.deploy(t, b, 2)
	h.requireRuns(t, 2, b)
	before := h.servers(t)
	require.Equal(t, first[:2], before[:2], "a server that the roll has not reached neither restarts nor reloads")

	h.objects[fileHubTLSSecret] = renewed
	for _, pod := range h.pods {
		h.mount(t, pod)
	}
	h.requirePresent(t, "the renewed certificate", onlyRenewed)
	h.requireReload(t, before, "tls.crt", "tls.key")
}
