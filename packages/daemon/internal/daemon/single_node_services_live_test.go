//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

const singleNodeNATSImage = "mirror.gcr.io/library/nats:2.15.4-alpine@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523"

type singleNodeServices struct {
	source, natsURL, listenerURL, webhookURL string
	webhookSecret, envoyToken                string
	issuerURL, accountFile                   string
	js                                       nats.JetStreamContext
	listenerLog                              func(context.Context) ([]byte, error)
	stopListener                             func()
}

func startSingleNodeServices(t *testing.T, ci bool, hub *githubtest.Hub) *singleNodeServices {
	t.Helper()
	mode := os.Getenv("LEGION_E2E_SERVICES")
	if mode == "" {
		mode = "containers"
	}
	s := &singleNodeServices{webhookSecret: deliverySecret(t), envoyToken: deliverySecret(t)}
	switch mode {
	case "containers":
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) == "" {
			t.Fatalf("Docker unavailable for LEGION_E2E_SERVICES=containers: %v %s", err, strings.TrimSpace(string(out)))
		}
		s.source = singleNodeSource(t)
		s.startContainers(t, ci, hub)
	case "host":
		s.source = singleNodeSource(t)
		s.startHost(t, ci, hub)
	default:
		t.Fatalf("LEGION_E2E_SERVICES=%q, want containers or host", mode)
	}
	s.webhookURL = s.listenerURL + "/webhook/github"
	for _, endpoint := range []string{s.listenerURL, s.natsURL} {
		u, err := url.Parse(endpoint)
		if err != nil || u.Hostname() == "" {
			t.Fatalf("single-node endpoint %q has no hostname: %v", endpoint, err)
		}
		hub.AllowDirect(u.Hostname())
	}
	if err := singleNodeAwait(t.Context(), time.Minute, func(ctx context.Context) error {
		return s.listenerReady(ctx)
	}); err != nil {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		log, logErr := s.listenerLog(ctx)
		t.Fatalf("Envoy listener at %s did not serve /healthz and authenticated /v1/sessions: %v (read log: %v)\n%s", s.listenerURL, err, logErr, log)
	}
	return s
}

func singleNodeSource(t *testing.T) string {
	t.Helper()
	root := os.Getenv("LEGION_E2E_SOURCE")
	if root == "" {
		root = filepath.Join("..", "..", "..", "..")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		t.Fatalf("resolve LEGION_E2E_SOURCE: %v", err)
	}
	return root
}

func (s *singleNodeServices) listenerEnv(natsURL, host, port string, ci bool) map[string]string {
	env := map[string]string{
		"NATS_URLS": natsURL, "ENVOY_ALLOW_REMOTE_NATS": "1", "ENVOY_MACHINE_ID": "single-node-acceptance",
		"PORT": port, "ENVOY_LISTEN_HOST": host, "ENVOY_API_TOKEN": s.envoyToken,
		"ENVOY_WEBHOOKS": "github", "ENVOY_GITHUB_WEBHOOK_SECRET": s.webhookSecret, "ENVOY_VERDICT_APP_ID": "2",
		"ENVOY_PROXY_PORT": "0", "ENVOY_REVIEWER_APP_ID": "2",
		"ENVOY_OIDC_ISSUER": s.issuerURL, "ENVOY_OIDC_AUDIENCE": singleNodeIssuerAudience,
		"ENVOY_OIDC_ACCOUNTS": singleNodeDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL": singleNodeDispatchPrincipal,
	}
	if ci {
		env["ENVOY_GITHUB_CI_COPIES"] = "on"
		env["ENVOY_CI_LANE"] = "on"
	}
	return env
}

func (s *singleNodeServices) provision(t *testing.T, ci bool) {
	t.Helper()
	var conn *nats.Conn
	if err := singleNodeAwait(t.Context(), 30*time.Second, func(context.Context) error {
		var err error
		conn, err = nats.Connect(s.natsURL, nats.Name(t.Name()), nats.Timeout(time.Second))
		return err
	}); err != nil {
		t.Fatalf("connect to single-node NATS: %v", err)
	}
	t.Cleanup(conn.Close)
	if err := envoybustest.Provision(conn, 1); err != nil {
		t.Fatalf("provision the Envoy copied buckets: %v", err)
	}
	var err error
	s.js, err = conn.JetStream(nats.MaxWait(3 * time.Second))
	if err != nil {
		t.Fatalf("open single-node JetStream: %v", err)
	}
	if ci {
		if err := envoybustest.ProvisionCIEvidence(s.js, 1); err != nil {
			t.Fatalf("provision ENVOY_CI_COPIES and ENVOY_CI_RECEIPTS with their Dispatch consumers: %v", err)
		}
		_, err := s.js.AddStream(&nats.StreamConfig{
			Name: "ENVOY_CI_EVENTS", Subjects: []string{"notifications.ci.>"}, Storage: nats.FileStorage,
			MaxAge: 72 * time.Hour, Duplicates: 2 * time.Minute, MaxBytes: 64 << 20, Replicas: 1,
		})
		if err != nil {
			t.Fatalf("provision ENVOY_CI_EVENTS: %v", err)
		}
	}
}

func (s *singleNodeServices) startContainers(t *testing.T, ci bool, hub *githubtest.Hub) {
	t.Helper()
	t.Setenv("TESTCONTAINERS_RYUK_DISABLED", "true")
	ctx := t.Context()
	image := singleNodeListenerImage(t, s.source, hub)
	bridge, err := network.New(ctx)
	if err != nil {
		t.Fatalf("create single-node Docker network: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := bridge.Remove(ctx); err != nil {
			t.Errorf("remove single-node Docker network: %v", err)
		}
	})
	natsImage := os.Getenv("LEGION_E2E_NATS_IMAGE")
	if natsImage == "" {
		natsImage = singleNodeNATSImage
	}
	natsContainer, err := testcontainers.Run(ctx, natsImage,
		network.WithNetwork([]string{"nats"}, bridge), singleNodeContainerLimits(1, 512),
		testcontainers.WithCmd("--name=envoy-nats", "--jetstream", "--store_dir=/data"),
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready")),
	)
	singleNodeRemoveContainer(t, natsContainer)
	if err != nil {
		t.Fatalf("start single-node NATS container: %v", err)
	}
	natsIP, gateway := singleNodeContainerAddresses(t, natsContainer, bridge.Name)
	s.natsURL = "nats://" + net.JoinHostPort(natsIP, "4222")
	s.provision(t, ci)
	if gateway == "" {
		t.Fatalf("Docker network %s has no gateway for the listener's identity issuer", bridge.Name)
	}
	s.startIdentity(t, gateway)
	listener, err := testcontainers.Run(ctx, image,
		network.WithNetwork([]string{"listener"}, bridge), singleNodeContainerLimits(2, 1024),
		testcontainers.WithEnv(s.listenerEnv("nats://nats:4222", "0.0.0.0", "9020", ci)),
	)
	singleNodeRemoveContainer(t, listener)
	if err != nil {
		t.Fatalf("start single-node listener container: %v", err)
	}
	listenerIP, _ := singleNodeContainerAddresses(t, listener, bridge.Name)
	s.listenerURL = "http://" + net.JoinHostPort(listenerIP, "9020")
	s.listenerLog = func(ctx context.Context) ([]byte, error) {
		r, err := listener.Logs(ctx)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(r)
	}
}

// Testcontainers fills PortBindings after its host-config modifier runs.
func singleNodeContainerLimits(cpus, mib int64) testcontainers.CustomizeRequestOption {
	return func(req *testcontainers.GenericContainerRequest) error {
		modify := req.HostConfigModifier
		var config *container.HostConfig
		req.HostConfigModifier = func(host *container.HostConfig) {
			if modify != nil {
				modify(host)
			}
			host.NanoCPUs = cpus * 1_000_000_000
			host.Memory = mib << 20
			config = host
		}
		req.LifecycleHooks = append(req.LifecycleHooks, testcontainers.ContainerLifecycleHooks{
			PreCreates: []testcontainers.ContainerRequestHook{func(context.Context, testcontainers.ContainerRequest) error {
				if config == nil {
					return errors.New("no Docker host config to remove the port bindings from")
				}
				config.PortBindings = nil
				config.PublishAllPorts = false
				return nil
			}},
		})
		return nil
	}
}

func singleNodeContainerAddresses(t *testing.T, ctr testcontainers.Container, network string) (ip, gateway string) {
	t.Helper()
	info, err := ctr.Inspect(t.Context())
	if err != nil {
		t.Fatalf("inspect container %s: %v", ctr.GetContainerID(), err)
	}
	if info.NetworkSettings != nil {
		if endpoint := info.NetworkSettings.Networks[network]; endpoint != nil && endpoint.IPAddress.IsValid() {
			if endpoint.Gateway.IsValid() {
				gateway = endpoint.Gateway.String()
			}
			return endpoint.IPAddress.String(), gateway
		}
	}
	t.Fatalf("container %s has no IP on Docker network %s", ctr.GetContainerID(), network)
	return "", ""
}

func singleNodeRemoveContainer(t *testing.T, ctr testcontainers.Container) {
	t.Helper()
	if ctr == nil {
		return
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := ctr.Terminate(ctx); err != nil {
			t.Errorf("terminate single-node container %s: %v", ctr.GetContainerID(), err)
		}
		out, err := exec.CommandContext(ctx, "docker", "container", "ls", "--all", "--quiet", "--filter", "id="+ctr.GetContainerID()).CombinedOutput()
		if err != nil || len(strings.TrimSpace(string(out))) != 0 {
			t.Errorf("Docker did not confirm removal of container %s: %v %s", ctr.GetContainerID(), err, out)
		}
	})
}

func singleNodeListenerImage(t *testing.T, source string, hub *githubtest.Hub) string {
	t.Helper()
	if image := os.Getenv("LEGION_E2E_ENVOY_IMAGE"); image != "" {
		return image
	}
	dockerfile := filepath.Join(source, "packages", "envoy", "docker", "Dockerfile")
	commit, err := exec.CommandContext(t.Context(), "git", "-C", source, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("read listener image source revision: %v", err)
	}
	status, err := exec.CommandContext(t.Context(), "git", "-C", source, "status", "--porcelain").Output()
	if err != nil || len(status) != 0 {
		t.Fatalf("listener image requires a clean LEGION_E2E_SOURCE at %s: %v", source, err)
	}
	revision := strings.TrimSpace(string(commit))
	image := "legion-sna-envoy:" + revision
	inspect := func() ([]byte, error) {
		return exec.CommandContext(t.Context(), "docker", "image", "inspect", "--format", `{{index .Config.Labels "org.opencontainers.image.revision"}}`, image).CombinedOutput()
	}
	label, err := inspect()
	if err != nil {
		log := filepath.Join(t.TempDir(), "envoy-image.log")
		file, err := os.Create(log)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "docker", "build", "-f", dockerfile, "--build-arg", "LEGION_COMMIT="+revision, "-t", image, source)
		// The docker client talks only to its daemon; the build's layers run in the daemon,
		// outside the Hub guard. A proxy here could only misroute a tcp DOCKER_HOST.
		cmd.Stdout, cmd.Stderr = file, file
		if err := errors.Join(cmd.Run(), file.Close()); err != nil {
			out, _ := os.ReadFile(log)
			t.Fatalf("build Envoy listener image %s: %v\n%s", image, err, out)
		}
		label, err = inspect()
		if err != nil {
			t.Fatalf("read built listener image label: %v %s", err, label)
		}
	}
	if strings.TrimSpace(string(label)) != revision {
		t.Fatalf("Envoy listener image %s has revision label %q, want %s", image, label, revision)
	}
	return image
}

func (s *singleNodeServices) startHost(t *testing.T, ci bool, hub *githubtest.Hub) {
	t.Helper()
	natsBin := os.Getenv("LEGION_E2E_NATS_BIN")
	if natsBin == "" {
		s.natsURL = os.Getenv("LEGION_TEST_NATS_URL")
		if s.natsURL == "" {
			t.Fatal("single-node host services UNKNOWN: set LEGION_E2E_NATS_BIN or LEGION_TEST_NATS_URL")
		}
	} else {
		port := singleNodeFreePort(t)
		s.natsURL = "nats://127.0.0.1:" + port
		cmd := exec.Command(natsBin, "-js", "-a", "127.0.0.1", "-p", port, "-sd", t.TempDir())
		cmd.Env = append(fixtureenv.Isolated(t.TempDir()), hub.Env()...)
		startSingleNodeProcess(t, "nats", cmd)
	}
	s.provision(t, ci)
	s.startIdentity(t, "127.0.0.1")
	port := singleNodeFreePort(t)
	cmd := exec.Command(singleNodeEnvoyBinary(t, s.source, "listener", hub))
	cmd.Env = append(fixtureenv.Isolated(t.TempDir()), hub.Env()...)
	for key, value := range s.listenerEnv(s.natsURL, "127.0.0.1", port, ci) {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	s.listenerLog, s.stopListener = startSingleNodeProcess(t, "listener", cmd)
	s.listenerURL = "http://127.0.0.1:" + port
}

func singleNodeEnvoyBinary(t *testing.T, source, name string, hub *githubtest.Hub) string {
	t.Helper()
	command := "./cmd/" + name
	if os.Getenv("LEGION_TEST_BUILD_BAZEL") == "1" && os.Getenv("LEGION_E2E_SOURCE") == "" {
		return testbuild.EnvoyBinary(t, command)
	}
	path := filepath.Join(t.TempDir(), name)
	args := []string{"build", "-o", path}
	if name == "dispatch" {
		args = append(args, "-tags", "testhooks")
	}
	cmd := exec.CommandContext(t.Context(), "go", append(args, command)...)
	cmd.Dir = filepath.Join(source, "packages", "envoy")
	// The guard also forwards requests to the Go module proxy, which uses a public CA.
	cmd.Env = append(os.Environ(), hub.Env()...)
	cmd.Env = append(cmd.Env, "SSL_CERT_DIR=/etc/ssl/certs:/etc/pki/tls/certs", "ALL_PROXY=", "all_proxy=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s from %s: %v\n%s", name, source, err, out)
	}
	return path
}

func singleNodeFreePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return strconv.Itoa(port)
}

func startSingleNodeProcess(t *testing.T, name string, cmd *exec.Cmd) (func(context.Context) ([]byte, error), func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".log")
	log, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		t.Fatalf("start single-node %s: %v", name, err)
	}
	type processExit struct{ wait, close error }
	done := make(chan processExit, 1)
	go func() { done <- processExit{cmd.Wait(), log.Close()} }()
	stop := sync.OnceFunc(func() {
		select {
		case exit := <-done:
			t.Errorf("single-node %s exited before teardown (wait: %v, log: %v)", name, exit.wait, exit.close)
			return
		default:
		}
		signalErr := cmd.Process.Signal(syscall.SIGTERM)
		if signalErr != nil {
			t.Errorf("signal single-node %s: %v", name, signalErr)
		}
		select {
		case exit := <-done:
			if name != "listener" {
				if err := errors.Join(exit.wait, exit.close); err != nil {
					t.Errorf("single-node %s process exit: %v", name, err)
				}
				return
			}
			// The listener exits 1 after an ordered shutdown.
			data, readErr := os.ReadFile(path)
			var status *exec.ExitError
			complete := bytes.Contains(data, []byte(`"msg":"envoy-listener shutdown complete"`))
			if signalErr != nil || exit.close != nil || readErr != nil ||
				!errors.As(exit.wait, &status) || status.ExitCode() != 1 || !complete {
				t.Errorf("single-node listener did not complete shutdown (wait: %v, log: %v, completion line: %t)", exit.wait, errors.Join(exit.close, readErr), complete)
			} else {
				t.Log("single-node listener recorded shutdown completion and exited 1 after SIGTERM")
			}
		case <-time.After(45 * time.Second):
			killErr := cmd.Process.Kill()
			exit := <-done
			t.Errorf("single-node %s did not exit after SIGTERM: %v", name, errors.Join(killErr, exit.wait, exit.close))
		}
	})
	t.Cleanup(stop)
	return func(context.Context) ([]byte, error) { return os.ReadFile(path) }, stop
}

func (s *singleNodeServices) listenerReady(ctx context.Context) error {
	client := &http.Client{Transport: &http.Transport{}, Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	for _, path := range []string{"/healthz", "/v1/sessions"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.listenerURL+path, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+s.envoyToken)
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("%s returned %s", path, res.Status)
		}
	}
	return nil
}

func singleNodeAwait(parent context.Context, limit time.Duration, read func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := read(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last read: %w)", context.Cause(ctx), err)
		case <-ticker.C:
		}
	}
}
