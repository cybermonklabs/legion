// The container half of the fixture: a nats-server of a published release image, for a test of a
// release itself (StartContainer) and for the pool of a target that names no nats_jetstream service
// (newServer). The containers run through the Testcontainers NATS module in a helper process,
// Envoy's internal/testnats/cmd/natsimage, which owns their start, its wait, their published ports,
// their logs and their removal. The daemon's test binaries start themselves again (internal/daemon's
// idle rig), so they link no testcontainers-go, whose package init each start would pay
// (.github/scripts/testcontainers_links.py): a test binary starts the helper at most once, on its
// first container, talks to it over its standard input and output, and closes its input at the end
// of Main. The helper removes every container it started when its input ends, also when this
// process is killed first, since its input then closes with it.
//
// A target whose tests start a container holds the helper in its data and names its runfiles path
// in LEGION_TEST_NATS_IMAGE_HELPER; it runs outside the sandbox, which keeps the Docker socket out.

package testnats

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Release is the nats-server release the package's pool runs: 2.15.3, the clustered hub's. The
// daemon refuses a server that can skip a message on a consumer filtering on a wildcard and a
// literal at the same token (envoy's natsversion.Refusal, intake.OpenConsumers), which 2.10 is, and
// the pool refuses a server older than this one (oldestServer).
const Release = "2.15.3"

// VMHubRelease is nats-server 2.15.1, the release the VM hub runs.
const VMHubRelease = "2.15.1"

// SkippingRelease is nats-server 2.10.29, a server that can skip such a message (Release): the one
// test that shows the daemon refusing it starts it.
const SkippingRelease = "2.10.29"

// HubReleases are the releases the two hubs run, each with the short name its subtest takes: the VM
// hub's and the clustered hub's. The daemon's real-server grant test runs on each.
var HubReleases = []struct{ Name, Release string }{{"2.15.1", VMHubRelease}, {"hub", Release}}

// imageHelperEnv names the image helper's path in the test's runfiles, under RUNFILES_DIR, else
// TEST_SRCDIR, as Bazel sets them.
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
// test of a release itself (the hubs' releases, SkippingRelease); a test that needs only a server
// takes the pool's through URL or an in-process one (StartNkeyAuthorizedInProcess).
func StartContainer(t testing.TB, release string, users ...NkeyUser) (*ContainerServer, string) {
	t.Helper()
	config := ""
	if len(users) > 0 {
		config = nkeyConfig(users)
	}
	server, err := startContainer(release, config, filepath.Join(t.TempDir(), "nats-server.log"))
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
// the helper names for one release that runs another would otherwise pass for it.
func startContainer(release, config, log string) (*ContainerServer, error) {
	helper, err := imageHelperProcess()
	if err != nil {
		return nil, err
	}
	answer, err := helper.call(helperRequest{Start: &helperStart{Release: release, Config: config, Log: log}})
	if err != nil {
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
	helper, err := imageHelperProcess()
	if err == nil {
		_, err = helper.call(helperRequest{Stop: s.id})
	}
	if err != nil {
		return fmt.Errorf("remove the container of nats-server %s at %s: %w", s.release, s.url, err)
	}
	return nil
}

// helperRequest, helperStart and helperReply are the image helper's protocol (its command's doc).
type helperRequest struct {
	ID    int64        `json:"id"`
	Start *helperStart `json:"start,omitempty"`
	Stop  string       `json:"stop,omitempty"`
}

type helperStart struct {
	Release string `json:"release"`
	Config  string `json:"config,omitempty"`
	Log     string `json:"log"`
}

type helperReply struct {
	ID        int64  `json:"id"`
	Container string `json:"container"`
	URL       string `json:"url"`
	Monitor   string `json:"monitor"`
	Error     string `json:"error"`
}

// imageHelper is this test binary's image helper, started by the first container (started, err)
// and ended by Main (endImageHelper).
var imageHelper struct {
	mu      sync.Mutex
	started bool
	process *helperProcess
	err     error
}

// imageHelperProcess is this test binary's image helper, which the first call starts.
func imageHelperProcess() (*helperProcess, error) {
	imageHelper.mu.Lock()
	defer imageHelper.mu.Unlock()
	if !imageHelper.started {
		imageHelper.started = true
		imageHelper.process, imageHelper.err = startImageHelper()
	}
	return imageHelper.process, imageHelper.err
}

// endImageHelper closes the image helper's input, if this test binary started it, and waits within
// endTimeout for it to remove its containers and exit.
func endImageHelper() error {
	imageHelper.mu.Lock()
	process := imageHelper.process
	imageHelper.mu.Unlock()
	if process == nil {
		return nil
	}
	if err := process.stdin.Close(); err != nil {
		return fmt.Errorf("close the NATS image helper's input: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- process.cmd.Wait() }()
	select {
	case err := <-exited:
		if err != nil {
			return fmt.Errorf("the NATS image helper, ending, removed its containers and exited: %w", err)
		}
		return nil
	case <-time.After(endTimeout):
		return fmt.Errorf("the NATS image helper did not exit within %s of its input closing", endTimeout)
	}
}

// helperProcess is a running image helper: its command, its input, and the replies it owes.
type helperProcess struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser

	mu      sync.Mutex
	next    int64
	pending map[int64]chan helperReply
	ended   chan struct{}
	endErr  error
}

// startImageHelper starts the image helper that LEGION_TEST_NATS_IMAGE_HELPER names, its errors on
// this process's standard error.
func startImageHelper() (*helperProcess, error) {
	path := os.Getenv(imageHelperEnv)
	if path == "" {
		return nil, fmt.Errorf("%s names no NATS image helper: a target whose tests start a nats-server container holds //packages/envoy/internal/testnats/cmd/natsimage in its data and names its runfiles path there, and one whose tests take only the pool's server names the nats_jetstream service instead (bazel/go/services.bzl)", imageHelperEnv)
	}
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if root == "" {
		return nil, fmt.Errorf("%s names %s in the test's runfiles, but neither RUNFILES_DIR nor TEST_SRCDIR is set", imageHelperEnv, path)
	}
	cmd := exec.Command(filepath.Join(root, filepath.FromSlash(path)))
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open the NATS image helper's input: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("open the NATS image helper's output: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start the NATS image helper %s: %w", cmd.Path, err)
	}
	process := &helperProcess{cmd: cmd, stdin: stdin, pending: map[int64]chan helperReply{}, ended: make(chan struct{})}
	go process.read(stdout)
	return process, nil
}

// read hands each reply on stdout to the request it answers, until stdout ends.
func (p *helperProcess) read(stdout io.Reader) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		var answer helperReply
		if err := json.Unmarshal(scanner.Bytes(), &answer); err != nil {
			p.end(fmt.Errorf("read the NATS image helper's reply %q: %w", scanner.Text(), err))
			return
		}
		p.mu.Lock()
		waiting, ok := p.pending[answer.ID]
		delete(p.pending, answer.ID)
		p.mu.Unlock()
		if ok {
			waiting <- answer
		}
	}
	p.end(errors.Join(errors.New("the NATS image helper closed its output"), scanner.Err()))
}

// end records why the helper can answer nothing more, once.
func (p *helperProcess) end(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.ended:
	default:
		p.endErr = err
		close(p.ended)
	}
}

// call sends r and waits for its reply, answering the reply's error as an error.
func (p *helperProcess) call(r helperRequest) (helperReply, error) {
	waiting := make(chan helperReply, 1)
	p.mu.Lock()
	p.next++
	r.ID = p.next
	p.pending[r.ID] = waiting
	line, err := json.Marshal(r)
	if err == nil {
		_, err = p.stdin.Write(append(line, '\n'))
	}
	if err != nil {
		delete(p.pending, r.ID)
	}
	p.mu.Unlock()
	if err != nil {
		return helperReply{}, fmt.Errorf("send the NATS image helper a request: %w", err)
	}
	select {
	case answer := <-waiting:
		if answer.Error != "" {
			return answer, errors.New(answer.Error)
		}
		return answer, nil
	case <-p.ended:
		p.mu.Lock()
		defer p.mu.Unlock()
		return helperReply{}, p.endErr
	}
}
