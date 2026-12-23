//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// bootHopRoutes routes nginx's bridge source address to its own cipherd. Setup adds each
// route before the readiness poll; no request can supply or override the route with a header.
type bootHopRoutes struct {
	mu          sync.RWMutex
	handlers    map[string]http.Handler
	diagnostics *bootDiagnostics
}

func (r *bootHopRoutes) add(address string, handler http.Handler) {
	r.mu.Lock()
	r.handlers[address] = handler
	r.mu.Unlock()
}

func (r *bootHopRoutes) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	host, _, err := net.SplitHostPort(request.RemoteAddr)
	r.mu.RLock()
	handler := r.handlers[host]
	r.mu.RUnlock()
	if err != nil || handler == nil {
		r.diagnostics.record(bootDiagnostic{Component: "hop", Operation: "unroutable", Side: "harness",
			Direction: "sidecar-to-broker"}, fmt.Errorf("hop request has no sidecar source route"))
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	handler.ServeHTTP(w, request)
}

// bridge creates the case's network before its one gateway-bound hop. Their cleanup is
// registered before containers, so the hop closes after the containers and before the network.
func (b *bootInfrastructure) bridge(t *testing.T, owner *bootDockerOwner, prefix string) (networkID, gateway, hopPort string, routes *bootHopRoutes) {
	t.Helper()
	networkID, err := owner.createNetwork(bootDockerName(prefix, "network"), "--driver", "bridge")
	if err != nil {
		t.Fatalf("setup: create sidecar bridge network: %v", err)
	}
	t.Cleanup(func() {
		if output, err := exec.Command("docker", "network", "rm", networkID).CombinedOutput(); err != nil {
			t.Errorf("remove sidecar bridge network: %v: %s", err, output)
		}
	})
	output, err := exec.Command("docker", "network", "inspect", "--format", "{{range .IPAM.Config}}{{.Gateway}}{{end}}", networkID).CombinedOutput()
	if err != nil {
		t.Fatalf("setup: inspect sidecar bridge gateway: %v: %s", err, output)
	}
	gateway = strings.TrimSpace(string(output))
	if address, err := netip.ParseAddr(gateway); err != nil || !address.Is4() {
		t.Fatalf("setup: sidecar bridge gateway %q is not one IPv4 address", gateway)
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort(gateway, "0"))
	if err != nil {
		t.Fatalf("setup: listen for sidecar hop on gateway: %v", err)
	}
	routes = &bootHopRoutes{handlers: map[string]http.Handler{}, diagnostics: b.diagnostics}
	hop := httptest.NewUnstartedServer(routes)
	if err := hop.Listener.Close(); err != nil {
		_ = listener.Close()
		t.Fatalf("setup: close hop's default listener: %v", err)
	}
	hop.Listener = listener
	t.Cleanup(hop.Close)
	hop.Start()
	_, hopPort, _ = net.SplitHostPort(listener.Addr().String())
	return networkID, gateway, hopPort, routes
}

// nginx starts sidecar i in the case's Docker bridge network, with the run's CPU quota and
// worker count (BROKER_BOOT_RECOVERY_NGINX_CPU and _WORKERS) on the pinned image (_IMAGE).
// It listens with TLS on TCP port 8443 and proxies to the hop on the bridge gateway, and returns
// its container ID and TCP address. It closes each client connection after its answer
// (keepalive_timeout 0) and passes X-Forwarded-For through as the caller sent it, as the deployed
// sidecar's trusted listener does. The test's end keeps its log and removes it.
func (b *bootInfrastructure) nginx(t *testing.T, dir, work string, i int, owner *bootDockerOwner, prefix, networkID, gateway, hopPort string) (string, string) {
	t.Helper()
	cpu, workers, image := os.Getenv("BROKER_BOOT_RECOVERY_NGINX_CPU"), os.Getenv("BROKER_BOOT_RECOVERY_NGINX_WORKERS"), os.Getenv("BROKER_BOOT_RECOVERY_NGINX_IMAGE")
	if cpu == "" || workers == "" || image == "" {
		t.Fatal("setup: BROKER_BOOT_RECOVERY_NGINX_CPU, _WORKERS and _IMAGE are broker-boot-recovery.sh's to set")
	}
	config := fmt.Sprintf(`worker_processes %s;
error_log /dev/stderr warn;
pid /tmp/nginx.pid;
events {
  worker_connections 4096;
}
http {
  log_format fixture '$remote_addr [$time_local] "$request_method $uri" $status $request_time "$http_x_forwarded_for"';
  access_log /dev/stdout fixture;
  server {
    listen 8443 ssl;
    ssl_certificate /fixture/tls.crt;
    ssl_certificate_key /fixture/tls.key;
    keepalive_timeout 0;
    location / {
      proxy_pass http://%s;
      proxy_set_header Host $host;
      proxy_set_header X-Forwarded-For $http_x_forwarded_for;
      proxy_read_timeout 60s;
    }
  }
}
`, workers, net.JoinHostPort(gateway, hopPort))
	name := fmt.Sprintf("nginx-%d.conf", i)
	bootWriteFile(t, work, name, config)
	bootWriteFile(t, dir, name, config)
	container, err := owner.createContainer(bootDockerName(prefix, fmt.Sprintf("sidecar-%d", i)),
		"--network", networkID, "--cpus", cpu, "--memory", "256m", "--security-opt", "label=disable",
		"-v", work+":/fixture:ro", image, "nginx", "-c", "/fixture/"+name, "-g", "daemon off;")
	if err != nil {
		t.Fatalf("setup: create sidecar %d: %v", i, err)
	}
	t.Cleanup(func() {
		b.diagnostics.record(bootDiagnostic{Component: "sidecar", Operation: "cleanup", Side: "harness",
			Direction: "process", Sidecar: &i, Intentional: true, CleanupRequested: true}, nil)
		log, err := os.Create(filepath.Join(dir, fmt.Sprintf("nginx-%d.log", i)))
		if err == nil {
			logs := exec.Command("docker", "logs", container)
			logs.Stdout, logs.Stderr = log, log
			_ = logs.Run()
			_ = log.Close()
		}
		if output, err := exec.Command("docker", "rm", "-f", "-v", container).CombinedOutput(); err != nil {
			t.Errorf("remove sidecar %d: %v: %s", i, err, output)
		}
	})
	if err := owner.start(container); err != nil {
		t.Fatalf("setup: start sidecar %d: %v", i, err)
	}
	output, err := exec.Command("docker", "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", container).CombinedOutput()
	if err != nil {
		t.Fatalf("setup: inspect sidecar %d address: %v: %s", i, err, output)
	}
	host := strings.TrimSpace(string(output))
	if address, err := netip.ParseAddr(host); err != nil || !address.Is4() {
		t.Fatalf("setup: sidecar %d address %q is not one IPv4 address", i, host)
	}
	return container, net.JoinHostPort(host, "8443")
}

// sampler starts a reader in sidecar i's network namespace after all sidecars were created,
// so normal cleanup and the reaper remove every sampler before any sidecar.
func (b *bootInfrastructure) sampler(t *testing.T, i int, owner *bootDockerOwner, prefix, container string) {
	t.Helper()
	image := os.Getenv("BROKER_BOOT_RECOVERY_NGINX_IMAGE")
	sampler, err := owner.createContainer(bootDockerName(prefix, fmt.Sprintf("sampler-%d", i)),
		"--network", "container:"+container, "--cpus", "0.1", "--memory", "64m", "--interactive", "--entrypoint", "cat", image)
	if err != nil {
		t.Fatalf("setup: create sidecar %d sampler: %v", i, err)
	}
	t.Cleanup(func() {
		if output, err := exec.Command("docker", "rm", "-f", "-v", sampler).CombinedOutput(); err != nil {
			t.Errorf("remove sidecar %d sampler: %v: %s", i, err, output)
		}
	})
	if err := owner.start(sampler); err != nil {
		t.Fatalf("setup: start sidecar %d sampler: %v", i, err)
	}
	b.samplers = append(b.samplers, sampler)
}

// bootOriginGuard keeps the origin's port bound, but no measured caller should reach it.
// Each accepted connection is evidence that a caller bypassed the direct sidecar dialer.
type bootOriginGuard struct {
	front       net.Listener
	diagnostics *bootDiagnostics
	closing     atomic.Bool
	closeOnce   sync.Once
	drained     chan struct{}
}

func newBootOriginGuard(front net.Listener, diagnostics *bootDiagnostics) *bootOriginGuard {
	g := &bootOriginGuard{front: front, diagnostics: diagnostics, drained: make(chan struct{})}
	go func() {
		defer close(g.drained)
		g.accept()
	}()
	return g
}

func (g *bootOriginGuard) accept() {
	for {
		connection, err := g.front.Accept()
		if err != nil {
			intentional := g.closing.Load() && errors.Is(err, net.ErrClosed)
			g.diagnostics.record(bootDiagnostic{Component: "origin-guard", Operation: "accept", Side: "harness",
				Direction: "caller-to-origin", Intentional: intentional}, err)
			if !intentional {
				g.diagnostics.drainFailed()
			}
			return
		}
		g.diagnostics.bypassed()
		g.diagnostics.record(bootDiagnostic{Component: "origin-guard", Operation: "bypass", Side: "harness",
			Direction: "caller-to-origin", RemoteTCPPort: bootTCPPort(connection.RemoteAddr())}, nil)
		_ = connection.Close()
	}
}

func (g *bootOriginGuard) closeAndWait(ctx context.Context) bool {
	g.closeOnce.Do(func() {
		g.closing.Store(true)
		if err := g.front.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			g.diagnostics.drainFailed()
		}
	})
	select {
	case <-g.drained:
		return true
	case <-ctx.Done():
		g.diagnostics.drainFailed()
		return false
	}
}
