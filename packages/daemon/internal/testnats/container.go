// The container half of the fixture: a nats-server of a published release image, for a test of a
// release itself (StartContainer); the pool is the target's service and starts no container. The
// containers run through the Testcontainers NATS module in a helper process, Envoy's
// internal/testnats/cmd/natsimage, which owns their start, its wait, the loopback ports their
// servers bind on the Docker daemon's network, their logs and their removal. The daemon's test
// binaries start themselves again (internal/daemon's idle rig), so they link no testcontainers-go,
// whose package init each start would pay (.github/scripts/testcontainers_links.py): a test binary
// starts the helper at most once, on its first container, calls it through Go's net/rpc
// (net/rpc/jsonrpc) over its standard input and output, and closes its input at the end of Main.
// The helper removes every container it started when its input ends, also when this process is
// killed first, since its input then closes with it, and those of starts still running then.
//
// A target whose tests start a container holds the helper in its data and names its runfiles path
// in LEGION_TEST_NATS_IMAGE_HELPER. It is a requires-docker test (bazel/sh/defs.bzl): it loads the
// image of each release it starts (//bazel/images) and names the loaded tag in
// LEGION_TEST_NATS_IMAGE_<release, dots as underscores>, which the helper starts instead of the
// digest, so it runs in the sandbox. Where the helper's environment names a release's own
// nats-server binary (TESTNATS_SERVER_<release>), the helper runs that binary as a process
// instead and needs no Docker, as in the build Job of scripts/e2e/daemon-go-job.sh.

package testnats

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/rpc"
	"net/rpc/jsonrpc"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Release is the nats-server release the package's pool runs and the clustered hub runs: 2.15.4.
// The daemon refuses a server that can skip a message on a consumer filtering on a wildcard and a
// literal at the same token (envoy's natsversion.Refusal, intake.OpenConsumers), which 2.10 is, and
// the pool refuses a server older than 2.15.3 (oldestServer). The daemon's real-server grant test
// runs on it.
const Release = "2.15.4"

// imageHelperEnv names the image helper: its path in the test's runfiles, under RUNFILES_DIR, else
// TEST_SRCDIR, as Bazel sets them, or an absolute path, as the build Job of
// scripts/e2e/daemon-go-job.sh gives it.
const imageHelperEnv = "LEGION_TEST_NATS_IMAGE_HELPER"

// endTimeout bounds the wait for the image helper to remove its containers and exit once its input
// is closed.
const endTimeout = 2 * time.Minute

// ContainerServer is a nats-server container of a release that the image helper runs for this
// test binary.
type ContainerServer struct {
	release    string
	id         string
	url        string
	monitorURL string
	log        string
}

// Logs is all that the server has logged until now, as the helper writes it to its log file.
func (s *ContainerServer) Logs() (string, error) {
	text, err := os.ReadFile(s.log)
	if err != nil {
		return "", fmt.Errorf("read the log of nats-server %s: %w", s.release, err)
	}
	return string(text), nil
}

// StartContainer runs a nats-server container of release for t alone, with JetStream, its debug
// and protocol trace and its monitoring endpoint, removed when t ends. With users it admits those
// nkey users alone, each held to its permissions, and returns once the server refuses a client with
// no credential (answering); with none it admits any client and returns once its JetStream API
// answers. It returns the server, for a test that reads its log, and its client URL. It is for a
// test of a release itself (the hubs' releases); a test that needs only a server
// takes the pool's through URL or an in-process one (StartNkeyAuthorizedInProcess).
func StartContainer(t testing.TB, release string, users ...NkeyUser) (*ContainerServer, string) {
	t.Helper()
	config := ""
	if len(users) > 0 {
		config = nkeyConfig(users)
	}
	var deadline time.Time
	if timed, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		if end, bounded := timed.Deadline(); bounded {
			deadline = end.Add(-testwait.Margin)
		}
	}
	server, err := startContainer(release, config, filepath.Join(t.TempDir(), "nats-server.log"), deadline)
	if err != nil {
		t.Fatalf("start nats-server %s: %v", release, err)
	}
	t.Cleanup(func() {
		if err := server.stop(); err != nil {
			t.Errorf("remove %s's own nats-server: %v", t.Name(), err)
		}
	})
	if len(users) > 0 {
		answering(t, server.url)
	} else {
		ctx, cancel := context.WithTimeout(t.Context(), readinessTimeout)
		defer cancel()
		conn, _, err := dialReady(ctx, server.url, t.Name())
		if err != nil {
			t.Fatalf("wait for nats-server %s at %s to answer within %s: %v", release, server.url, readinessTimeout, err)
		}
		conn.Close()
	}
	armServerLeakCheck(t, func() ([]Connection, error) { return connectionsAt(server.monitorURL) })
	return server, server.url
}

// nkeyConfig is a server configuration with JetStream that admits users alone, each with its
// permissions.
func nkeyConfig(users []NkeyUser) string {
	entries := make([]string, 0, len(users))
	for _, user := range users {
		entry := fmt.Sprintf("{ nkey: %q", user.Public)
		if user.Permissions != "" {
			entry += ", permissions: " + user.Permissions
		}
		entries = append(entries, entry+" }")
	}
	return fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ %s ]\n}\n", strings.Join(entries, ", "))
}

// startContainer has the image helper run a container of release, its configuration config when
// it is not empty, its log written to log, and checks that the server reports release: an image
// the helper names for one release that runs another would otherwise pass for it. deadline, zero for
// none, is when the helper gives up reaching the server it started.
func startContainer(release, config, log string, deadline time.Time) (*ContainerServer, error) {
	helper, err := imageHelperClient()
	if err != nil {
		return nil, err
	}
	var answer helperStarted
	if err := helper.Call("Helper.Start", helperStart{Release: release, Config: config, Log: log, Deadline: deadline}, &answer); err != nil {
		return nil, fmt.Errorf("start nats-server %s: %w", release, err)
	}
	server := &ContainerServer{release: release, id: answer.Container, url: answer.URL, monitorURL: answer.Monitor, log: log}
	ctx, cancel := context.WithTimeout(context.Background(), readinessTimeout)
	defer cancel()
	varz, err := readVarz(ctx, server.monitorURL)
	var reported struct {
		Version string `json:"version"`
	}
	if err == nil {
		err = json.Unmarshal(varz, &reported)
	}
	switch {
	case err != nil:
		return nil, errors.Join(fmt.Errorf("read the version of nats-server %s at %s/varz: %w", release, server.monitorURL, err), server.stop())
	case reported.Version != release:
		return nil, errors.Join(fmt.Errorf("the container started as nats-server %s reports version %q at %s/varz: the image helper names another release's image for it", release, reported.Version, server.monitorURL), server.stop())
	}
	return server, nil
}

// stop has the image helper remove the server's container.
func (s *ContainerServer) stop() error {
	helper, err := imageHelperClient()
	if err == nil {
		var removed bool
		err = helper.Call("Helper.Stop", s.id, &removed)
	}
	if err != nil {
		return fmt.Errorf("remove the container of nats-server %s at %s: %w", s.release, s.url, err)
	}
	return nil
}

// helperStart and helperStarted are Helper.Start's arguments and reply (the image helper's doc):
// net/rpc/jsonrpc matches them by field name.
type helperStart struct {
	Release  string
	Config   string
	Log      string
	Deadline time.Time
}

type helperStarted struct {
	Container string
	URL       string
	Monitor   string
}

// imageHelper is this test binary's image helper: its process and the net/rpc client over its
// pipes, started by the first container (started, err) and ended by Main (endImageHelper).
var imageHelper struct {
	mu      sync.Mutex
	started bool
	cmd     *exec.Cmd
	client  *rpc.Client
	err     error
}

// imageHelperClient is the client of this test binary's image helper, which the first call starts.
func imageHelperClient() (*rpc.Client, error) {
	imageHelper.mu.Lock()
	defer imageHelper.mu.Unlock()
	if !imageHelper.started {
		imageHelper.started = true
		imageHelper.cmd, imageHelper.client, imageHelper.err = startImageHelper()
	}
	return imageHelper.client, imageHelper.err
}

// endImageHelper closes the client, which closes the image helper's input, if this test binary
// started it, and waits within endTimeout for the helper to remove every container it still runs,
// and exit.
func endImageHelper() error {
	imageHelper.mu.Lock()
	cmd, client := imageHelper.cmd, imageHelper.client
	imageHelper.mu.Unlock()
	if client == nil {
		return nil
	}
	if err := client.Close(); err != nil {
		return fmt.Errorf("close the NATS image helper's input: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		if err != nil {
			return fmt.Errorf("the NATS image helper, removing its containers, exited: %w", err)
		}
		return nil
	case <-time.After(endTimeout):
		return fmt.Errorf("the NATS image helper did not exit within %s of its input closing", endTimeout)
	}
}

// startImageHelper starts the image helper that LEGION_TEST_NATS_IMAGE_HELPER names, its errors on
// this process's standard error, and returns a net/rpc client over its pipes.
func startImageHelper() (*exec.Cmd, *rpc.Client, error) {
	path := os.Getenv(imageHelperEnv)
	if path == "" {
		return nil, nil, fmt.Errorf("%s names no NATS image helper: a target whose tests start a nats-server container holds //packages/envoy/internal/testnats/cmd/natsimage in its data and names its runfiles path there, and one whose tests take only the pool's server names the nats_jetstream service instead (bazel/go/services.bzl)", imageHelperEnv)
	}
	if !filepath.IsAbs(path) {
		root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
		if root == "" {
			return nil, nil, fmt.Errorf("%s names %s in the test's runfiles, but neither RUNFILES_DIR nor TEST_SRCDIR is set", imageHelperEnv, path)
		}
		path = filepath.Join(root, filepath.FromSlash(path))
	}
	cmd := exec.Command(path)
	// No reaper container: the helper removes its own containers when its input ends, and the
	// reaper's image comes from Docker Hub by tag, which the test would pull unpinned.
	cmd.Env = append(os.Environ(), "TESTCONTAINERS_RYUK_DISABLED=true")
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("open the NATS image helper's input: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("open the NATS image helper's output: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("start the NATS image helper %s: %w", cmd.Path, err)
	}
	return cmd, jsonrpc.NewClient(helperPipes{stdout, stdin}), nil
}

// helperPipes is the image helper's output and input as the one connection the client uses.
// Closing it closes the helper's input, which ends it.
type helperPipes struct {
	io.Reader
	input io.WriteCloser
}

func (p helperPipes) Write(b []byte) (int, error) { return p.input.Write(b) }
func (p helperPipes) Close() error                { return p.input.Close() }
