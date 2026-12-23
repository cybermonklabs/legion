//go:build natslive

package testnats

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/go-connections/nat"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testport"
)

const imageClientPort nat.Port = "4222/tcp"

const imageConfigPath = "/etc/nats/nats-server.conf"

const imageStartTries = 5

// StartImageConfig runs image as a NATS test container whose whole configuration is config, at
// /etc/nats/nats-server.conf, with the arguments -c /etc/nats/nats-server.conf and then serverArgs
// (so -js for JetStream), removed when the test ends (even when its start fails). It returns the
// container with its client URL once the server answers a client with no credential (awaitAuth):
// with anonymous false, by refusing it; with anonymous true, by admitting it, as a configuration
// naming a no_auth_user makes it. Both official image variants take arguments that start with a
// flag as nats-server's own. Its address is startImage's.
func StartImageConfig(t testing.TB, image, config string, serverArgs []string, anonymous bool) (*tcnats.NATSContainer, string) {
	t.Helper()
	ctr, uri := startImage(t, image, config, serverArgs)
	awaitAuth(t, uri, anonymous)
	return ctr, uri
}

// StartImageReady runs the container StartImageConfig runs, on config, and returns it with its
// client URL once nats-server logs that it is ready, with no client's wait: for a configuration
// that admits no probe from outside (an auth callout holds a client with no credential, and a
// task's configuration may name no user the probe could be). nats-server 2.15.1 and 2.15.3 log
// that line once its client listener is open, and Docker publishes the port before the server
// starts. Such a test starts the container on its final configuration rather than stop it and
// start it again on another: Docker publishes the client port again at each start, and while the
// container is stopped another process can take that port, so the start is refused, "address
// already in use".
// options go after the start's own (startImageAt): a volume mount, say, for a store a later
// container of the same test reads again.
func StartImageReady(t testing.TB, image, config string, serverArgs []string, options ...testcontainers.ContainerCustomizer) (*tcnats.NATSContainer, string) {
	t.Helper()
	return startImage(t, image, config, serverArgs, options...)
}

const imageStoreDir = "/data"

// ImageStore is a Docker volume of t's own, removed when t ends, as the options that make an image
// server keep its JetStream store there (StartImageReady's options). A test that changes a
// server's configuration over the same store stops the first container and starts a fresh one on
// the same store, on a fresh address, rather than start the stopped one again (StartImageReady says
// why).
func ImageStore(t testing.TB) []testcontainers.ContainerCustomizer {
	t.Helper()
	name := "testnats-store-" + rand.Text()
	t.Cleanup(func() {
		provider, err := testcontainers.NewDockerProvider()
		if err != nil {
			t.Errorf("remove the store volume %s: %v", name, err)
			return
		}
		defer func() {
			if err := provider.Close(); err != nil {
				t.Errorf("close the Docker provider that removes the store volume %s: %v", name, err)
			}
		}()
		if err := provider.Client().VolumeRemove(context.Background(), name, true); err != nil {
			t.Errorf("remove the store volume %s: %v", name, err)
		}
	})
	return []testcontainers.ContainerCustomizer{
		testcontainers.WithMounts(testcontainers.VolumeMount(name, imageStoreDir)),
		testcontainers.WithCmdArgs("-sd", imageStoreDir),
	}
}

func startImage(t testing.TB, image, config string, serverArgs []string, options ...testcontainers.ContainerCustomizer) (*tcnats.NATSContainer, string) {
	t.Helper()
	local, err := localDaemon(context.Background())
	if err != nil {
		t.Fatalf("find where the Docker daemon publishes a container's ports: %v", err)
	}
	publishOn := testport.LoopbackPorts
	if !local {
		publishOn = func(n int) (string, []int, error) { return "", make([]int, n), nil }
	}
	var refused []string
	before := func() string {
		if len(refused) == 0 {
			return ""
		}
		return "\nafter Docker refused, as in use:\n" + strings.Join(refused, "\n")
	}
	for range imageStartTries {
		host, ports, err := publishOn(1)
		if err != nil {
			t.Fatalf("choose a loopback port to publish NATS on: %v%s", err, before())
		}
		address := "Docker's default binding"
		if host != "" {
			address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
		}
		ctr, err := startImageAt(image, config, serverArgs, host, ports[0], left(t), options)
		if testport.AddressInUse(err) {
			refused = append(refused, fmt.Sprintf("%s: %v", address, errors.Join(err, testcontainers.TerminateContainer(ctr))))
			continue
		}
		testcontainers.CleanupContainer(t, ctr)
		if err != nil {
			t.Fatalf("start NATS on %s at %s: %v%s", image, address, err, before())
		}
		return ctr, ImageURL(t, ctr)
	}
	t.Fatalf("start NATS on %s: Docker refused every one of %d published addresses as in use:\n%s", image, imageStartTries, strings.Join(refused, "\n"))
	return nil, ""
}

func startImageAt(image, config string, serverArgs []string, host string, port int, ready time.Duration, options []testcontainers.ContainerCustomizer) (*tcnats.NATSContainer, error) {
	return tcnats.Run(context.Background(), image, append([]testcontainers.ContainerCustomizer{
		testcontainers.WithCmd(append([]string{"-c", imageConfigPath}, serverArgs...)...),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader:            strings.NewReader(config),
			ContainerFilePath: imageConfigPath,
			FileMode:          0o644,
		}),
		testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
			hostConfig.NanoCPUs = 1_000_000_000
			hostConfig.Memory = 512 << 20
			if host == "" {
				return
			}
			if hostConfig.PortBindings == nil {
				hostConfig.PortBindings = nat.PortMap{}
			}
			hostConfig.PortBindings[imageClientPort] = []nat.PortBinding{{HostIP: host, HostPort: strconv.Itoa(port)}}
		}),
		testcontainers.WithWaitStrategyAndDeadline(ready, wait.ForLog("Server is ready").WithStartupTimeout(ready)),
	}, options...)...)
}

func localDaemon(ctx context.Context) (local bool, err error) {
	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, provider.Close()) }()
	host, err := provider.DaemonHost(ctx)
	if err != nil {
		return false, err
	}
	return localDaemonHost(host), nil
}

func localDaemonHost(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// ImageServer is the part of the container StartImageConfig returns that ImageURL reads.
type ImageServer interface {
	Inspect(context.Context) (*container.InspectResponse, error)
	Host(context.Context) (string, error)
}

// ImageURL is the client URL of an image server StartImageConfig started: its client port, as
// Docker published it, on the server's loopback address (startImage), or at the Docker daemon's
// host where the port took Docker's default binding of every address.
func ImageURL(t testing.TB, ctr ImageServer) string {
	t.Helper()
	ctx := context.Background()
	info, err := ctr.Inspect(ctx)
	if err != nil {
		t.Fatalf("inspect the NATS container: %v", err)
	}
	if info.NetworkSettings == nil || len(info.NetworkSettings.Ports[imageClientPort]) == 0 {
		t.Fatalf("the NATS container publishes no %s", imageClientPort)
	}
	binding := info.NetworkSettings.Ports[imageClientPort][0]
	host := binding.HostIP
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		if host, err = ctr.Host(ctx); err != nil {
			t.Fatalf("read the Docker daemon's host: %v", err)
		}
	}
	return "nats://" + net.JoinHostPort(host, binding.HostPort)
}
