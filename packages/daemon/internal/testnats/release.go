// The release half of the fixture. Every NATS server this package starts outside the test process
// is a process of an upstream nats-server release binary that the test binary declares: the
// package's data holds each release bazel/tools names, and its BUILD.bazel writes the runfiles path
// of each one's binary into releaseBinaries, so every test that links the package holds the
// binaries in its runfiles and in its cache key. A test binary that go build made, outside Bazel,
// declares no release and starts none: an external server (LEGION_TEST_NATS_URL) or the in-process
// pool serves it. The package never looks for a nats-server anywhere else, since a test whose
// server is no input of its key could pass on a server no rerun gets.
//
// A server listens at a loopback address of its own (testport.LoopbackIP), on ports the kernel
// picks there, which the server's log says once it listens, as the rig's nats-server does
// (internal/daemon/rig_nats_live_test.go): no port is probed and freed for another process to take
// first, and a client that another test left dialing an earlier server's address cannot reach
// this one. Its store, its configuration and its log are in a directory of its own, and it runs
// with an empty environment. On Linux the kernel kills it when the process that started it ends,
// however that ends (dieWithThisProcess), so a test binary that a -timeout panic or a kill ended
// leaves no server running.

package testnats

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testport"
)

// Release is the nats-server release the package's pool and its nkey servers run: 2.15.3, the
// clustered hub's. The daemon refuses a server that can skip a message on a consumer filtering on a
// wildcard and a literal at the same token (envoy's natsversion.Refusal, intake.OpenConsumers),
// which 2.10 is, and the pool refuses a server older than this one (oldestServer).
const Release = "2.15.3"

// VMHubRelease is nats-server 2.15.1, the release the VM hub runs and the one CI's jobs ran as
// their NATS service (.github/ci-images.yaml); bazel/nats:server runs it for a target's nats
// service.
const VMHubRelease = "2.15.1"

// SkippingRelease is nats-server 2.10.29, a server that can skip such a message (Release): the one
// test that shows the daemon refusing it starts it.
const SkippingRelease = "2.10.29"

// HubReleases are the releases the two hubs run, each with the short name its subtest takes: the VM
// hub's and the clustered hub's. The daemon's real-server grant test runs on each.
var HubReleases = []struct{ Name, Release string }{{"2.15.1", VMHubRelease}, {"hub", Release}}

// releaseBinaries is each release the package's data declares and the runfiles path of its
// nats-server, as "<release>=<path>" words separated by spaces. BUILD.bazel sets it (x_defs) from
// the package's data; a test binary that go build made holds it empty.
var releaseBinaries string

// releaseBinary is the path of nats-server release in this test binary's runfiles: declaredBinary
// of releaseBinaries.
func releaseBinary(release string) (string, error) {
	return declaredBinary(releaseBinaries, release)
}

// declaredReleases is each release of binaries, releaseBinaries' form, and its runfiles path.
func declaredReleases(binaries string) map[string]string {
	declared := map[string]string{}
	for _, word := range strings.Fields(binaries) {
		name, path, _ := strings.Cut(word, "=")
		declared[name] = path
	}
	return declared
}

// declaredBinary is the path of nats-server release, as binaries declares it, in the test's
// runfiles, under RUNFILES_DIR, else TEST_SRCDIR, as Bazel sets them. A release binaries does not
// declare, and a declared one whose file is not there, is an error naming what binaries declares.
func declaredBinary(binaries, release string) (string, error) {
	declared := declaredReleases(binaries)
	path, ok := declared[release]
	switch {
	case !ok && len(declared) == 0:
		return "", fmt.Errorf("nats-server %s is not declared to this test binary, which declares no release: run the test with bazel test, whose build of internal/testnats holds the releases bazel/tools names", release)
	case !ok:
		return "", fmt.Errorf("nats-server %s is not declared to this test binary, which declares %s (bazel/tools, through internal/testnats's data)", release, strings.Join(slices.Sorted(maps.Keys(declared)), ", "))
	}
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if root == "" {
		return "", fmt.Errorf("nats-server %s is declared at %s in the test's runfiles, but neither RUNFILES_DIR nor TEST_SRCDIR is set", release, path)
	}
	binary := filepath.Join(root, filepath.FromSlash(path))
	info, err := os.Stat(binary)
	if err != nil {
		return "", fmt.Errorf("nats-server %s, declared at %s in the test's runfiles: %w", release, path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("nats-server %s, declared at %s in the test's runfiles, is no executable file (%s)", release, path, info.Mode())
	}
	return binary, nil
}

const (
	// readyLine is the line nats-server logs when its Start returns, which is after its client and
	// monitoring listeners accept connections and after it logged where each listens (server.go,
	// Start: `defer s.Noticef("Server is ready")`, in v2.10 and v2.15). startupTimeout bounds the
	// wait for it.
	readyLine      = "Server is ready"
	startupTimeout = 60 * time.Second

	// keptLines is how many of its last lines a server's failure carries.
	keptLines = 20
)

// clientListening and monitorListening read where the server listens out of the lines it logs
// when each listener is up: its address and the port the kernel picked (server.go, AcceptLoop and
// startMonitoring, which log the listener's own port).
var (
	clientListening  = regexp.MustCompile(`Listening for client connections on (\S+)`)
	monitorListening = regexp.MustCompile(`Starting http monitor on (\S+)`)
)

// ReleaseServer is a nats-server process of a declared release that this package started. The test
// or the Main that started it stops it.
type ReleaseServer struct {
	release    string
	cmd        *exec.Cmd
	dir        string
	ownsDir    bool
	log        string
	url        string
	monitorURL string

	// exited is closed once the process has exited, and waited is what its Wait answered.
	exited chan struct{}
	waited error
}

// Logs is all that the server has logged until now: its standard output and its standard error,
// as one text. nats-server logs to its standard error.
func (s *ReleaseServer) Logs() (string, error) {
	text, err := os.ReadFile(s.log)
	if err != nil {
		return "", fmt.Errorf("read the log of nats-server %s: %w", s.release, err)
	}
	return string(text), nil
}

// startRelease runs nats-server release with dir as its directory: removed when it stops if
// ownsDir, and left to the test that gave it otherwise (t.TempDir). config, when it is not empty,
// is the server's whole configuration file. startBinary says how it runs.
func startRelease(release, dir string, ownsDir bool, config string) (*ReleaseServer, error) {
	binary, err := releaseBinary(release)
	if err != nil {
		if ownsDir {
			err = errors.Join(err, os.RemoveAll(dir))
		}
		return nil, err
	}
	return startBinary(release, binary, dir, ownsDir, config)
}

// startBinary runs binary, nats-server release, with JetStream, its debug and protocol trace (-DV)
// and its monitoring endpoint, at an address testport.LoopbackIP picks and on ports the kernel
// picks there, with its store, its configuration and its log in dir. It returns once the server is
// ready (awaitReady). A server that never got ready is ended before startBinary returns, and dir
// removed if ownsDir.
func startBinary(release, binary, dir string, ownsDir bool, config string) (*ReleaseServer, error) {
	s := &ReleaseServer{release: release, dir: dir, ownsDir: ownsDir, log: filepath.Join(dir, "nats-server.log"), exited: make(chan struct{})}
	args := []string{"-DV", "-js", "-sd", filepath.Join(dir, "jetstream"), "-a", testport.LoopbackIP().String(), "-p", "-1", "-m", "-1"}
	if config != "" {
		path := filepath.Join(dir, "nats-server.conf")
		if err := os.WriteFile(path, []byte(config), 0o644); err != nil {
			return nil, errors.Join(fmt.Errorf("write the configuration of nats-server %s: %w", release, err), s.removeDir())
		}
		args = append(args, "-c", path)
	}
	log, err := os.OpenFile(s.log, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open the log of nats-server %s: %w", release, err), s.removeDir())
	}
	s.cmd = exec.Command(binary, args...)
	s.cmd.Env = []string{}
	s.cmd.Stdout, s.cmd.Stderr = log, log
	dieWithThisProcess(s.cmd)
	err = s.cmd.Start()
	// The server holds its own descriptor of the log from here; this one is no longer needed.
	log.Close()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("start nats-server %s: %w", release, err), s.removeDir())
	}
	go func() {
		s.waited = s.cmd.Wait()
		close(s.exited)
	}()
	if err := s.awaitReady(); err != nil {
		s.end()
		return nil, errors.Join(err, s.removeDir())
	}
	return s, nil
}

// awaitReady waits, within startupTimeout, for the server to log readyLine, reads its client and
// monitoring addresses from the lines that say where each listens, and holds the version its /varz
// reports to the release it was started as: a binary declared for one release that ran another
// would otherwise pass for it. A server that exits first, or is not ready in time, is an error that
// carries the last lines it logged.
func (s *ReleaseServer) awaitReady() error {
	deadline := time.Now().Add(startupTimeout)
	for {
		exited := false
		select {
		case <-s.exited:
			exited = true
		default:
		}
		text, err := s.Logs()
		if err != nil {
			return err
		}
		switch {
		case strings.Contains(text, readyLine):
			return s.listening(text)
		case exited:
			return fmt.Errorf("nats-server %s exited before it was ready (%v); its last lines:\n%s", s.release, s.waited, lastLines(text))
		case time.Now().After(deadline):
			return fmt.Errorf("nats-server %s logged no line containing %q within %s; its last lines:\n%s", s.release, readyLine, startupTimeout, lastLines(text))
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// listening reads the server's two addresses out of text, its log once it is ready, and checks the
// version its /varz reports.
func (s *ReleaseServer) listening(text string) error {
	client, monitor := clientListening.FindStringSubmatch(text), monitorListening.FindStringSubmatch(text)
	if client == nil || monitor == nil {
		return fmt.Errorf("nats-server %s is ready but logged no line matching %q and %q; its last lines:\n%s", s.release, clientListening, monitorListening, lastLines(text))
	}
	s.url, s.monitorURL = "nats://"+client[1], "http://"+monitor[1]
	ctx, cancel := context.WithTimeout(context.Background(), readinessTimeout)
	defer cancel()
	varz, err := readVarz(ctx, s.monitorURL)
	if err != nil {
		return fmt.Errorf("read the version of nats-server %s: %w", s.release, err)
	}
	var reported struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(varz, &reported); err != nil {
		return fmt.Errorf("decode the version of nats-server %s from its /varz: %w", s.release, err)
	}
	if reported.Version != s.release {
		return fmt.Errorf("the binary declared as nats-server %s reports version %q at %s/varz: bazel/tools names another release's binary for it", s.release, reported.Version, s.monitorURL)
	}
	return nil
}

// end kills the server unless it has exited, and waits for its exit. It answers how the server
// exited when it exited on its own first, and nil when end killed it.
func (s *ReleaseServer) end() error {
	select {
	case <-s.exited:
		text, _ := s.Logs()
		return fmt.Errorf("nats-server %s at %s exited before it was stopped (%v); its last lines:\n%s", s.release, s.url, s.waited, lastLines(text))
	default:
	}
	if err := s.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("kill nats-server %s at %s: %w", s.release, s.url, err)
	}
	<-s.exited
	return nil
}

// removeDir removes the server's directory when the package made it.
func (s *ReleaseServer) removeDir() error {
	if !s.ownsDir {
		return nil
	}
	if err := os.RemoveAll(s.dir); err != nil {
		return fmt.Errorf("remove the directory of nats-server %s: %w", s.release, err)
	}
	return nil
}

// stop ends the server and removes its directory when the package made it. A server that had
// exited on its own is an error naming how it exited: the test holding it lost it before its end.
func (s *ReleaseServer) stop() error {
	return errors.Join(s.end(), s.removeDir())
}

// lastLines is the last keptLines lines of text.
func lastLines(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-keptLines):], "\n")
}
