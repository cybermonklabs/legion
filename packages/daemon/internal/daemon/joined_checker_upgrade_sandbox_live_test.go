//go:build e2e && linux

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/ciphertest"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	joinedSandboxNamespace      = "acme"
	joinedSandboxBrokerAudience = "legion-broker-pod"
	joinedSandboxExchange       = "legion-broker-exchange"
	joinedSandboxDSNKey         = "SESSION_DSN"
	joinedSandboxWorkerPlugins  = "/home/legion/.omp/profiles/legion/plugins"
)

var joinedSandboxWorkerPaths = []string{
	"/usr",
	"/opt/chromium-launcher",
	"/opt/codegraph",
	"/opt/go",
	"/opt/language-servers",
	"/opt/legion/bin/kubectl",
	"/opt/legion/claude-code",
	"/opt/legion/claude-envoy",
	"/opt/node",
	"/opt/omp-plugins",
	joinedSandboxWorkerPlugins,
}

type installedJoinedSandboxImage struct {
	build installedJoinedBuild
	omp   string
}

type installedJoinedSandbox struct {
	t            *testing.T
	dispatch     *installedJoinedDispatch
	cluster      *issueSandboxAPI
	kubeconfig   string
	home         string
	root         string
	enter        string
	agentSecrets string
	daemonLogin  string
	workerDir    string
	workerBinary string
	workerRoot   string
	hostBun      string
	hostOMP      string
	gitRoot      string
	mu           sync.Mutex
	image        string
	images       map[string]installedJoinedSandboxImage
	pods         map[string]*installedJoinedSandboxPod
}

type installedJoinedSandboxPod struct {
	name, uid, dir string
	image          installedJoinedSandboxImage
	definition     corev1.Pod
	logs           *syncBuffer
	process        *exec.Cmd
	start          uint64
	done, stop     chan struct{}
}

type installedJoinedSandboxIdentity struct {
	pod, uid, commit string
	pid              int
	start            uint64
}

func stageInstalledJoinedWorker(t *testing.T) string {
	t.Helper()
	image := os.Getenv("LEGION_TEST_JOINED_WORKER_IMAGE")
	if image == "" {
		t.Fatal("the installed proof needs its declared Docker worker image")
	}
	root := t.TempDir()
	name := "legion-joined-worker-" + uuid.NewString()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	created, err := exec.CommandContext(ctx, "docker", "create", "--pull=never", "--network=none",
		"--cpus=1", "--memory=512m", "--name", name, image, "true").CombinedOutput()
	if err != nil {
		t.Fatalf("open the installed proof's worker image %s: %v: %s", image, err, created)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if output, err := exec.CommandContext(ctx, "docker", "rm", "-v", name).CombinedOutput(); err != nil {
			t.Errorf("remove the installed proof's worker image container: %v: %s", err, output)
		}
	}()
	for _, path := range joinedSandboxWorkerPaths {
		dest := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			t.Fatal(err)
		}
		if output, err := exec.CommandContext(ctx, "docker", "cp", name+":"+path, dest).CombinedOutput(); err != nil {
			t.Fatalf("copy %s from worker image %s: %v: %s", path, image, err, output)
		}
	}
	t.Logf("installed sandbox worker filesystem staged from %s", image)
	return root
}

func newInstalledJoinedSandbox(t *testing.T, f *installedJoinedDispatch, a installedJoinedBuild, omp, home, worker, workerRoot string) *installedJoinedSandbox {
	t.Helper()
	root := t.TempDir()
	enter := filepath.Join(root, "pod.sh")
	if err := os.WriteFile(enter, []byte(installedJoinedPodScript), 0700); err != nil {
		t.Fatal(err)
	}
	agentSecrets := os.Getenv("LEGION_TEST_JOINED_AGENT_SECRETS")
	if agentSecrets != "" && !filepath.IsAbs(agentSecrets) {
		agentSecrets = filepath.Join(os.Getenv("TEST_SRCDIR"), agentSecrets)
	}
	if !filepath.IsAbs(agentSecrets) {
		t.Fatal("the installed sandbox needs LEGION_TEST_JOINED_AGENT_SECRETS pointing to the fixture agent-secrets executable")
	}
	workerBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	git, err = filepath.EvalSymlinks(git)
	if err != nil {
		t.Fatal(err)
	}
	gitRoot := filepath.Dir(filepath.Dir(git))
	if _, err := os.Stat(filepath.Join(gitRoot, "pkg")); err != nil {
		t.Fatalf("the installed sandbox requires the Bazel Git tool package: %v", err)
	}
	s := &installedJoinedSandbox{
		t: t, dispatch: f, cluster: newIssueSandboxAPI(), home: home, root: root, enter: enter,
		agentSecrets: agentSecrets, images: map[string]installedJoinedSandboxImage{}, pods: map[string]*installedJoinedSandboxPod{},
		workerDir: filepath.Dir(worker), workerRoot: workerRoot, workerBinary: workerBinary,
		hostBun: bun, hostOMP: os.Getenv("LEGION_TEST_OMP"), gitRoot: gitRoot,
		daemonLogin: f.broker.file("sandbox-daemon-login", f.broker.broker.MintAccountPodToken(t, ciphertest.DelegationDaemonAccount, uuid.NewString(), time.Hour)),
	}
	s.useImage(a, omp)
	server := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	s.cluster.url = server.URL
	s.kubeconfig = writeKubeconfig(t, server.URL, "test")
	provider := corev1.Secret{
		TypeMeta:   metav1.TypeMeta{Kind: "Secret", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: "legion-" + strings.ToLower(f.project) + "-providers", Namespace: joinedSandboxNamespace},
		Data:       map[string][]byte{joinedSandboxDSNKey: []byte(testdb.PlainDatabase(t, "joined_checker_sessions"))},
	}
	body, err := json.Marshal(provider)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.Client().Post(server.URL+"/api/v1/namespaces/"+joinedSandboxNamespace+"/secrets", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create the sandbox session provider Secret: HTTP %d", resp.StatusCode)
	}
	s.cluster.onPodReady = s.podReady
	s.cluster.onPodGone = s.podGone
	s.cluster.onSecret = s.project
	t.Cleanup(s.stopPods)
	s.cluster.loop(t, func() {
		s.cluster.reconcile()
		s.cluster.mu.Lock()
		defer s.cluster.mu.Unlock()
		for _, resource := range []string{"services", "pods"} {
			for name, object := range s.cluster.objects[resource] {
				s.scopeObject(resource, name, object)
			}
		}
	})
	return s
}

func (s *installedJoinedSandbox) useImage(build installedJoinedBuild, omp string) {
	s.t.Helper()
	if !filepath.IsAbs(omp) || !filepath.IsAbs(build.binary("legion")) {
		s.t.Fatal("the sandbox image needs absolute paths to the installed launcher and Oh My Pi")
	}
	digest := sha256.Sum256([]byte(build.Commit + "\n" + build.Tree))
	image := fmt.Sprintf("fixture.invalid/legion/worker@sha256:%x", digest)
	s.mu.Lock()
	s.images[image] = installedJoinedSandboxImage{build: build, omp: omp}
	s.image = image
	s.mu.Unlock()
}

func (s *installedJoinedSandbox) runtime() map[string]any {
	s.mu.Lock()
	image := s.image
	s.mu.Unlock()
	return map[string]any{"kubernetes": map[string]any{
		"namespace": joinedSandboxNamespace, "image": image, "storage_class": "fixture", "kubeconfig": s.kubeconfig,
		"session_store": "postgres", "session_dsn_secret": joinedSandboxDSNKey,
		"pod": map[string]any{"service_account": "agent", "env": map[string]string{"ENVOY_MACHINE_ID": "joined-checker"}},
		"agent_secrets": map[string]string{"url": s.dispatch.broker.broker.URL, "token_file": s.daemonLogin,
			"audience": joinedSandboxBrokerAudience, "exchange_audience": joinedSandboxExchange},
	}}
}

func (s *installedJoinedSandbox) serve(w http.ResponseWriter, r *http.Request) {
	var body any
	switch {
	case r.URL.Path == "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/sandboxes.agents.x-k8s.io":
		body = map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
			"metadata": map[string]string{"name": "sandboxes.agents.x-k8s.io"},
			"spec":     map[string]any{"versions": []map[string]any{{"name": "v1beta1", "served": true}}}}
	case r.URL.Path == "/apis/apps/v1/namespaces/agent-sandbox-system/deployments/agent-sandbox-controller":
		body = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]string{"name": "agent-sandbox-controller"},
			"status": map[string]int{"availableReplicas": 1}}
	case strings.HasSuffix(r.URL.Path, "/log"):
		path := strings.TrimSuffix(r.URL.Path, "/log")
		resource, name, ok := kubePath(path)
		if !ok || resource != "pods" {
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		pod := s.pods[name]
		s.mu.Unlock()
		if pod == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, pod.logs.String())
		return
	default:
		s.cluster.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func (s *installedJoinedSandbox) scopeObject(resource, name string, object map[string]any) {
	if object == nil {
		return
	}
	meta := object["metadata"].(map[string]any)
	if meta["namespace"] != joinedSandboxNamespace {
		copy := kubeClone(object)
		if resource == "pods" {
			copy["status"] = map[string]any{"phase": string(corev1.PodPending)}
		}
		copy["metadata"].(map[string]any)["namespace"] = joinedSandboxNamespace
		s.cluster.putLocked(resource, name, copy)
	}
}

func (s *installedJoinedSandbox) podReady(name, uid string, roles map[string]string) {
	s.cluster.mu.Lock()
	s.scopeObject("pods", name, s.cluster.objects["pods"][name])
	object := kubeClone(s.cluster.objects["pods"][name])
	s.cluster.mu.Unlock()
	var definition corev1.Pod
	encoded, err := json.Marshal(object)
	if err == nil {
		err = json.Unmarshal(encoded, &definition)
	}
	if err != nil || definition.Name != name || string(definition.UID) != uid || len(definition.Spec.Containers) != 1 {
		s.t.Errorf("read the sandbox node's pod %s/%s: %v", name, uid, err)
		return
	}
	container := definition.Spec.Containers[0]
	s.mu.Lock()
	image, known := s.images[container.Image]
	if !known {
		s.mu.Unlock()
		s.t.Errorf("pod %s requested an uninstalled worker image %s", name, container.Image)
		return
	}
	before := s.pods[name]
	if before != nil {
		select {
		case <-before.stop:
		default:
			close(before.stop)
		}
	}
	if definition.Labels["legion.dev/issue"] != "" &&
		(!slices.Contains(container.Command, "launcher") || !slices.Contains(container.Command, "--roles-dir") || len(roles) == 0) {
		s.mu.Unlock()
		s.t.Errorf("pod %s started without its roles-dir launcher or projected role tokens", name)
		return
	}
	pod := &installedJoinedSandboxPod{name: name, uid: uid, dir: filepath.Join(s.root, uid), image: image, definition: definition,
		logs: &syncBuffer{}, done: make(chan struct{}), stop: make(chan struct{})}
	s.pods[name] = pod
	s.mu.Unlock()
	go func() {
		if before != nil {
			<-before.done
		}
		s.runPod(pod)
	}()
}

func (s *installedJoinedSandbox) project(name, _ string, _ map[string][]byte) {
	s.mu.Lock()
	pod := s.pods[name]
	s.mu.Unlock()
	if pod == nil {
		return
	}
	if err := s.projectVolumes(pod); err != nil {
		s.t.Errorf("refresh projected volumes for pod %s: %v", pod.name, err)
	}
}

func (s *installedJoinedSandbox) projectVolumes(pod *installedJoinedSandboxPod) error {
	prefix := "system:serviceaccount:" + pod.definition.Namespace + ":"
	for _, volume := range pod.definition.Spec.Volumes {
		dir := filepath.Join(pod.dir, "volumes", volume.Name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		if secret := volume.Secret; secret != nil {
			if err := s.projectSecret(dir, secret.SecretName, secret.Items, secret.Optional != nil && *secret.Optional); err != nil {
				return err
			}
		}
		if source := volume.Projected; source != nil {
			for _, item := range source.Sources {
				if secret := item.Secret; secret != nil {
					if err := s.projectSecret(dir, secret.Name, secret.Items, secret.Optional != nil && *secret.Optional); err != nil {
						return err
					}
				}
				if token := item.ServiceAccountToken; token != nil {
					file := filepath.Join(dir, token.Path)
					if _, err := os.Stat(file); err == nil {
						continue
					} else if !errors.Is(err, os.ErrNotExist) {
						return err
					}
					account := prefix + pod.definition.Spec.ServiceAccountName
					var text string
					switch token.Audience {
					case joinedSandboxBrokerAudience:
						text = s.dispatch.broker.broker.MintAccountPodToken(s.t, account, pod.uid, time.Hour)
					case joinedSandboxExchange:
						text = s.dispatch.broker.broker.MintSubjectToken(s.t, account, pod.uid)
					default:
						return fmt.Errorf("no fixture issuer serves the audience %q", token.Audience)
					}
					if err := writeJoinedSandboxFile(file, []byte(text+"\n")); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (s *installedJoinedSandbox) projectSecret(dir, name string, items []corev1.KeyToPath, optional bool) error {
	s.cluster.mu.Lock()
	object := s.cluster.objects["secrets"][name]
	data := secretData(object)
	s.cluster.mu.Unlock()
	if object == nil && optional {
		return nil
	}
	if object == nil {
		return fmt.Errorf("Secret %s does not exist", name)
	}
	if len(items) == 0 {
		for key := range data {
			items = append(items, corev1.KeyToPath{Key: key, Path: key})
		}
	}
	for _, item := range items {
		value, found := data[item.Key]
		if !found && optional {
			continue
		}
		if !found {
			return fmt.Errorf("Secret %s has no %s", name, item.Key)
		}
		if err := writeJoinedSandboxFile(filepath.Join(dir, item.Path), value); err != nil {
			return err
		}
	}
	return nil
}

func writeJoinedSandboxFile(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return projectFile(path, body)
}

func (s *installedJoinedSandbox) runPod(pod *installedJoinedSandboxPod) {
	defer close(pod.done)
	container := pod.definition.Spec.Containers[0]
	if err := s.projectVolumes(pod); err != nil {
		s.reportExit(pod, container.Name, err)
		s.t.Errorf("project pod %s: %v", pod.name, err)
		return
	}
	for _, init := range pod.definition.Spec.InitContainers {
		cmd, err := s.container(pod, init)
		if err == nil {
			err = s.runContainer(pod, cmd, "", false)
		}
		if err != nil {
			s.t.Errorf("pod %s init %s: %v\n%s", pod.name, init.Name, err, pod.logs.String())
			s.reportExit(pod, init.Name, err)
			return
		}
	}
	cmd, err := s.container(pod, container)
	if err == nil {
		err = s.runContainer(pod, cmd, container.Name, slices.Contains(container.Command, "--roles-dir"))
	}
	select {
	case <-pod.stop:
		return
	default:
	}
	s.reportExit(pod, container.Name, err)
	if err != nil {
		s.t.Errorf("pod %s container %s: %v\n%s", pod.name, container.Name, err, pod.logs.String())
	}
}

func (s *installedJoinedSandbox) container(pod *installedJoinedSandboxPod, container corev1.Container) (*exec.Cmd, error) {
	work := filepath.Join(pod.dir, container.Name)
	if err := os.MkdirAll(work, 0700); err != nil {
		return nil, err
	}
	mounts := []string{}
	mount := func(source, target string, readOnly bool) {
		mode := "rw"
		if readOnly {
			mode = "ro"
		}
		mounts = append(mounts, source+"\t"+target+"\t"+mode)
	}
	mount(pod.image.build.binary("legion"), "/opt/legion/bin/legion", true)
	mount(s.agentSecrets, "/opt/legion/bin/agent-secrets", true)
	mount(pod.image.omp, "/opt/omp/bin/omp", true)
	for _, plugin := range []string{"pi-legion", "pi-envoy"} {
		mount(filepath.Join(filepath.Dir(pod.image.omp), plugin), "/opt/legion/"+plugin, true)
	}
	if pod.image.build.Commit != installedJoinedACommit {
		preload := filepath.Join(filepath.Dir(pod.image.omp), "pi-legion", "preload", filepath.Base(launcher.AgentPreloadModule))
		mount(preload, launcher.AgentPreloadModule, true)
	}
	mount(s.workerDir, s.workerDir, false)
	mount(s.gitRoot, "/opt/joined-git", true)
	profile := filepath.Dir(pod.image.omp)
	mount(profile, profile, true)
	for _, file := range []string{s.workerBinary, s.hostBun, s.hostOMP, s.dispatch.githubCA} {
		mount(file, file, true)
	}
	mount(s.home, launcher.Home, false)
	profileName := "joined-" + pod.image.build.Commit[:12]
	for _, path := range joinedSandboxWorkerPaths {
		target := path
		if path == joinedSandboxWorkerPlugins {
			target = filepath.Join(launcher.Home, ".omp", "profiles", profileName, "plugins")
		}
		mount(filepath.Join(s.workerRoot, path), target, true)
	}
	mountsByDepth := slices.Clone(container.VolumeMounts)
	slices.SortStableFunc(mountsByDepth, func(a, b corev1.VolumeMount) int {
		return strings.Count(a.MountPath, "/") - strings.Count(b.MountPath, "/")
	})
	for _, entry := range mountsByDepth {
		if entry.SubPathExpr != "" {
			return nil, fmt.Errorf("volume %s uses an unsupported subPathExpr", entry.Name)
		}
		source := filepath.Join(pod.dir, "volumes", entry.Name, entry.SubPath)
		if _, err := os.Stat(source); err != nil {
			return nil, fmt.Errorf("mount %s at %s: %w", entry.Name, entry.MountPath, err)
		}
		mount(source, entry.MountPath, entry.ReadOnly)
	}
	cacheName := ""
	env := map[string]string{
		"HOME": launcher.Home, "POD_UID": pod.uid, "HOSTNAME": pod.name, "LEGION_OMP_PATH": "/opt/omp/bin/omp",
		"OMP_PROFILE": profileName, "TMPDIR": "/tmp",
		"HTTPS_PROXY": s.dispatch.githubURL, "https_proxy": s.dispatch.githubURL,
		"NO_PROXY": "localhost,127.0.0.1," + s.dispatch.host, "SSL_CERT_FILE": s.dispatch.githubCA, "GIT_SSL_CAINFO": s.dispatch.githubCA,
		"GIT_ALLOW_PROTOCOL": "https:file", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
	}
	for _, entry := range container.Env {
		if entry.ValueFrom == nil {
			env[entry.Name] = strings.ReplaceAll(entry.Value, "$$", "$")
			continue
		}
		if field := entry.ValueFrom.FieldRef; field != nil {
			switch field.FieldPath {
			case "metadata.uid":
				env[entry.Name] = pod.uid
			case "metadata.name":
				env[entry.Name] = pod.name
			case "metadata.namespace":
				env[entry.Name] = pod.definition.Namespace
			default:
				return nil, fmt.Errorf("container %s requests unsupported field %q", container.Name, field.FieldPath)
			}
			continue
		}
		return nil, fmt.Errorf("container %s requests unsupported environment source for %s", container.Name, entry.Name)
	}
	basePath := env["PATH"]
	env["PATH"] = "/opt/legion/bin:/opt/joined-git/bin:/opt/codegraph/bin:" + basePath + ":/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	if env["LEGION_REPOSITORY_CACHE_URL"] != "" {
		cache, err := url.Parse(env["LEGION_REPOSITORY_CACHE_URL"])
		if err != nil {
			return nil, err
		}
		cacheName = cache.Hostname()
	}
	if strings.HasSuffix(cacheName, ".svc") {
		hosts := filepath.Join(work, "hosts")
		if err := os.WriteFile(hosts, []byte("127.0.0.1 localhost\n127.0.0.1 "+cacheName+"\n"), 0600); err != nil {
			return nil, err
		}
		mount(hosts, "/etc/hosts", true)
	}
	if err := os.WriteFile(filepath.Join(work, "mounts"), []byte(strings.Join(mounts, "\n")+"\n"), 0600); err != nil {
		return nil, err
	}
	cwd := container.WorkingDir
	if cwd == "" {
		cwd = launcher.Home
	}
	args := []string{"--user", "--map-root-user", "--mount", "--propagation", "private", "/bin/sh", s.enter, work, cwd}
	for _, arg := range slices.Concat(container.Command, container.Args) {
		args = append(args, strings.ReplaceAll(arg, "$$", "$"))
	}
	cmd := exec.Command("unshare", args...)
	cmd.Dir = s.root
	cmd.Env = fixtureenv.Home(launcher.Home)
	cmd.WaitDelay = 3 * time.Second
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Stdout, cmd.Stderr = pod.logs, pod.logs
	return cmd, nil
}

func (s *installedJoinedSandbox) runContainer(pod *installedJoinedSandboxPod, cmd *exec.Cmd, container string, keeper bool) error {
	select {
	case <-pod.stop:
		return nil
	default:
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	if keeper {
		if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
			executable, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", cmd.Process.Pid))
			if err != nil || !strings.HasSuffix(executable, "/legion") {
				return false
			}
			value, running, _ := startTicks(cmd.Process.Pid)
			if running {
				s.mu.Lock()
				pod.process, pod.start = cmd, value
				s.mu.Unlock()
			}
			return running
		}) {
			select {
			case err := <-exited:
				return fmt.Errorf("exit before starting the installed launcher: %w", err)
			default:
				_ = cmd.Process.Kill()
				<-exited
				return errors.New("the pod did not exec the installed launcher")
			}
		}
	}
	if container != "" {
		run := pod.definition.Spec.Containers[0]
		start := metav1.Now()
		s.reportStatus(pod, map[string]any{
			"phase":      string(corev1.PodRunning),
			"conditions": []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			"containerStatuses": []corev1.ContainerStatus{{
				Name: run.Name, Image: run.Image, ImageID: run.Image, Ready: true,
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: start}},
			}},
		})
	}
	select {
	case err := <-exited:
		return err
	case <-pod.stop:
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
		return nil
	}
}

func (s *installedJoinedSandbox) reportExit(pod *installedJoinedSandboxPod, container string, err error) {
	phase, status, reason := "Succeeded", 0, "Completed"
	if err != nil {
		phase, status, reason = "Failed", 1, "Error"
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			status = exit.ExitCode()
		}
	}
	main := pod.definition.Spec.Containers[0]
	statusKey := "containerStatuses"
	if container != main.Name {
		statusKey = "initContainerStatuses"
	}
	s.reportStatus(pod, map[string]any{"phase": phase, statusKey: []corev1.ContainerStatus{{
		Name: container, Image: main.Image, ImageID: main.Image,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: int32(status), Reason: reason}},
	}}})
}

func (s *installedJoinedSandbox) reportStatus(pod *installedJoinedSandboxPod, status map[string]any) {
	s.cluster.mu.Lock()
	defer s.cluster.mu.Unlock()
	object := kubeClone(s.cluster.objects["pods"][pod.name])
	if object == nil || object["metadata"].(map[string]any)["uid"] != pod.uid {
		return
	}
	object["status"] = status
	s.cluster.putLocked("pods", pod.name, object)
}

func (s *installedJoinedSandbox) podGone(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pod := s.pods[name]; pod != nil {
		select {
		case <-pod.stop:
		default:
			close(pod.stop)
		}
	}
}

func (s *installedJoinedSandbox) stopPods() {
	s.mu.Lock()
	pods := make([]*installedJoinedSandboxPod, 0, len(s.pods))
	for _, pod := range s.pods {
		pods = append(pods, pod)
		select {
		case <-pod.stop:
		default:
			close(pod.stop)
		}
	}
	s.mu.Unlock()
	for _, pod := range pods {
		<-pod.done
		if s.t.Failed() {
			s.t.Logf("sandbox pod %s/%s wrote:\n%s", pod.name, pod.uid, pod.logs.String())
		}
	}
}

func (s *installedJoinedSandbox) launcherIdentity() installedJoinedSandboxIdentity {
	t := s.t
	t.Helper()
	var identity installedJoinedSandboxIdentity
	var tree string
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, pod := range s.pods {
			if !strings.EqualFold(pod.definition.Labels["legion.dev/issue"], s.dispatch.issue) || pod.process == nil {
				continue
			}
			identity = installedJoinedSandboxIdentity{pod: pod.name, uid: pod.uid, pid: pod.process.Process.Pid, start: pod.start, commit: pod.image.build.Commit}
			tree = pod.image.build.Tree
			return true
		}
		return false
	}) {
		t.Fatal("the fixture issue has no installed launcher process")
	}
	s.cluster.mu.Lock()
	object := s.cluster.objects["pods"][identity.pod]
	metadata, _ := object["metadata"].(map[string]any)
	uid, _ := metadata["uid"].(string)
	s.cluster.mu.Unlock()
	if uid != identity.uid {
		t.Fatalf("the Kubernetes pod UID changed from %q to %q", identity.uid, uid)
	}
	start, live, err := startTicks(identity.pid)
	if err != nil || !live || start != identity.start {
		t.Fatalf("the installed launcher PID %d lost its start time %d: %d live=%t error=%v", identity.pid, identity.start, start, live, err)
	}
	verifyInstalledJoinedTree(t, filepath.Join("/proc", strconv.Itoa(identity.pid), "exe"), tree)
	return identity
}

func (s *installedJoinedSandbox) roleAuthority(uid, slot string) (keyDir, subjectFile string) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, pod := range s.pods {
		if pod.uid != uid {
			continue
		}
		container := pod.definition.Spec.Containers[0]
		for _, mount := range container.VolumeMounts {
			dir := filepath.Join(pod.dir, "volumes", mount.Name, mount.SubPath)
			if mount.MountPath == filepath.Join(launcher.FixedRoot, "roles", launcher.RoleBrokerKeysDir) {
				keyDir = filepath.Join(dir, slot)
			}
			for _, volume := range pod.definition.Spec.Volumes {
				if volume.Name != mount.Name || volume.Projected == nil {
					continue
				}
				for _, source := range volume.Projected.Sources {
					if token := source.ServiceAccountToken; token != nil && token.Audience == joinedSandboxExchange {
						subjectFile = filepath.Join(dir, token.Path)
					}
				}
			}
		}
		break
	}
	if keyDir == "" || subjectFile == "" {
		s.t.Fatalf("pod %q has no mounted key and exchange token for slot %q", uid, slot)
	}
	return keyDir, subjectFile
}

const installedJoinedPodScript = `#!/bin/sh
set -eu
pod=$1
cwd=$2
shift 2
root=$pod/root
mkdir -p "$root"
LIBMOUNT_FORCE_MOUNT2=always
export LIBMOUNT_FORCE_MOUNT2
mount -t tmpfs -o mode=0755 tmpfs "$root"
mkdir -p "$root/.node" "$root/tmp" "$root/run" "$root/var/tmp" "$root/opt/legion/bin"
chmod 1777 "$root/tmp" "$root/var/tmp"
for directory in dev proc sys etc; do
  mkdir -p "$root/$directory"
  mount --rbind "/$directory" "$root/$directory"
done
for link in bin sbin lib lib64; do
  ln -s "usr/$link" "$root/$link"
done
ln -s ../run "$root/var/run"
for source in /opt/* /opt/legion/* /opt/legion/bin/*; do
  case "$source" in
    /opt/omp|/opt/legion|/opt/legion/bin|/opt/legion/pi-legion|/opt/legion/pi-envoy|/opt/legion/bin/legion|/opt/legion/bin/agent-secrets) continue ;;
  esac
  if [ -d "$source" ]; then
    mkdir -p "$root$source"
    mount --rbind "$source" "$root$source"
  elif [ -f "$source" ]; then
    : > "$root$source"
    mount --bind "$source" "$root$source"
  fi
done
tab=$(printf '\t')
while IFS="$tab" read -r source target mode; do
  if [ -d "$source" ]; then
    mkdir -p "$root$target"
  elif [ ! -e "$root$target" ]; then
    mkdir -p "$root${target%/*}"
    : > "$root$target"
  fi
  mount --bind "$source" "$root$target"
  if [ "$mode" = ro ]; then
    mount -o remount,bind,ro "$root$target"
  fi
done < "$pod/mounts"
cd "$root"
pivot_root . .node
cd /
umount -l /.node
cd "$cwd"
unset LIBMOUNT_FORCE_MOUNT2
exec unshare --user --map-user=1000 --map-group=1000 -- "$@"
`
