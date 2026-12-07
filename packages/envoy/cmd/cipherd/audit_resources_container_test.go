//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The contained rigs reach a container runtime only through testcontainers-go, and only under
// the multiprocess tag: internal/textcheck's container rule reads untagged builds for a
// testcontainers import and every file for a hand-run docker. Through it they start the reader
// brokers and verifiers this file contains, read the PostgreSQL service container CI runs beside
// them (auditPGService), and run the backfill's PostgreSQL clients from that service's image.

type containedOptions struct {
	Binary           string
	Env, Files, Args []string
	Name             string
}

// containedBroker is a broker binary running in a container of the pinned PostgreSQL image under
// the reader's limits (makeContained). A serving one (startContainedBroker) carries a
// brokerProcess whose Process has no Cmd: its Output is the container's log, which
// followContainerLog copies, and its Exited closes once the container stopped and that log is
// whole. So it is signalled, stopped and killed through SignalTerm, Stop and Kill, never through
// that Process.
type containedBroker struct {
	*brokerProcess
	c       testcontainers.Container
	ctx     context.Context
	uid     string
	stop    sync.Once
	stopErr error
}
type containedRun struct {
	Exit      int
	Output    string
	OOMKilled bool
	Isolation containerIsolation
}
type containerIsolation struct {
	HostConfig json.RawMessage `json:"host_config"`
	Cgroup     auditCgroup     `json:"cgroup"`
	Mounts     json.RawMessage `json:"mounts"`
	Writable   string          `json:"writable_probe"`
	OOMKilled  bool            `json:"oom_killed"`
	Valid      bool            `json:"valid"`
	Reason     string          `json:"reason,omitempty"`
}

// containerAvailable reports whether a Docker daemon answers testcontainers here, and why not.
// testcontainers panics where it finds no daemon to ask at all, which this reads as none.
func containerAvailable() (ok bool, why string) {
	defer func() {
		if r := recover(); r != nil {
			ok, why = false, fmt.Sprintf("no Docker daemon answers: %v", r)
		}
	}()
	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		return false, "no Docker daemon answers: " + err.Error()
	}
	defer provider.Close()
	if err := provider.Health(context.Background()); err != nil {
		return false, "no Docker daemon answers: " + err.Error()
	}
	return true, ""
}

// pinnedTestpgImage is testpg.Image, the PostgreSQL image CI's service runs, which every contained
// broker runs in. It fails t unless that image is pinned by its digest.
func pinnedTestpgImage(t *testing.T) string {
	t.Helper()
	if !strings.Contains(testpg.Image, "@sha256:") {
		t.Fatal("testpg.Image is not pinned by its digest")
	}
	return testpg.Image
}

// pinnedImageVolumes answers the volumes testpg.Image declares, read once from a container of it
// that is created, inspected and removed with its volumes, never started: makeContained mounts an
// empty read-only directory over each, so no contained broker is given a writable anonymous
// volume.
var pinnedImageVolumes = sync.OnceValues(func() ([]string, error) {
	ctx := context.Background()
	probe, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{Image: testpg.Image},
	})
	defer func() { _ = testcontainers.TerminateContainer(probe) }()
	if err != nil {
		return nil, fmt.Errorf("create a container of the pinned image: %w", err)
	}
	info, err := probe.Inspect(ctx)
	if err != nil || info.Config == nil {
		return nil, fmt.Errorf("inspect a container of the pinned image: %v", err)
	}
	var volumes []string
	for volume := range info.Config.Volumes {
		volumes = append(volumes, volume)
	}
	slices.Sort(volumes)
	return volumes, nil
})

// auditPGService is the PostgreSQL service container AUDIT_PG_SERVICE_CONTAINER names, which the
// CI job runs and owns, as testcontainers reaches a container it did not start: the rigs exec into
// it, read its log, inspect its network and run its image's clients through it, and never stop or
// remove it. It is looked up once per process.
var auditPGService = sync.OnceValues(func() (service *testcontainers.DockerContainer, err error) {
	id := os.Getenv("AUDIT_PG_SERVICE_CONTAINER")
	if id == "" {
		return nil, errors.New("AUDIT_PG_SERVICE_CONTAINER is missing")
	}
	defer func() {
		if r := recover(); r != nil {
			service, err = nil, fmt.Errorf("no Docker daemon answers: %v", r)
		}
	}()
	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		return nil, fmt.Errorf("no Docker daemon answers: %w", err)
	}
	service, err = provider.ContainerFromType(context.Background(), container.Summary{ID: id})
	if err != nil {
		return nil, fmt.Errorf("read the PostgreSQL service container: %w", err)
	}
	return service, nil
})

// containerExec runs argv in c as user and answers its output and exit status. The output is its
// stdout and stderr in the order the daemon received them, as a docker exec writing both to one
// pipe shows them. Its error is the daemon's refusal to run it, a stopped container's among them:
// no process ran.
func containerExec(ctx context.Context, c testcontainers.Container, user string, argv ...string) (string, int, error) {
	code, reader, err := c.Exec(ctx, argv, tcexec.WithUser(user), combinedOutput())
	if err != nil {
		return "", 0, err
	}
	out, err := io.ReadAll(reader)
	if err != nil {
		return "", 0, err
	}
	return string(out), code, nil
}

// combinedOutput reads an exec's multiplexed stream whole, stdout and stderr frames in the order
// they came, into one buffer, before Exec waits for the process's exit. testcontainers' own
// Multiplexed puts all of stdout before all of stderr instead.
func combinedOutput() tcexec.ProcessOption {
	return tcexec.ProcessOptionFunc(func(opts *tcexec.ProcessOptions) {
		if opts.Reader == nil {
			// Exec applies its options once before it attaches to the process, with no stream yet.
			return
		}
		var out bytes.Buffer
		if _, err := stdcopy.StdCopy(&out, &out, opts.Reader); err != nil {
			opts.Reader = io.MultiReader(&out, iotest.ErrReader(err))
			return
		}
		opts.Reader = &out
	})
}

// containerLog reads c's whole log as the daemon keeps it, stdout and stderr merged in the order
// the daemon received them.
func containerLog(ctx context.Context, c testcontainers.Container) (string, error) {
	rc, err := c.Logs(ctx)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	out, err := io.ReadAll(rc)
	return string(out), err
}

// containerCommand is what a capture records as the command that produced it: op on c through
// testcontainers, with op's arguments, as `docker <op>` names them.
func containerCommand(c testcontainers.Container, op string, args ...string) []string {
	return append([]string{"container", op, c.GetContainerID()}, args...)
}

func auditFixtureCapture(t *testing.T, name string, command []string, raw string, exit int) {
	t.Helper()
	if e := auditFixtureRecord(name, command, raw, exit); e != nil {
		t.Fatal(e)
	}
}

// auditFixtureRecord is auditFixtureCapture for a goroutine other than the test's, answering
// what kept the capture from being kept.
func auditFixtureRecord(name string, command []string, raw string, exit int) error {
	base := filepath.Dir(os.Getenv(auditEvidenceFileEnv))
	if base == "." || base == "" {
		return errors.New("capture needs AUDIT_EVIDENCE_FILE")
	}
	dir := filepath.Join(base, "captures")
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	// O_EXCL preserves the first actual observation of each parsed shape. Later observations remain
	// in the scenario records, but cannot silently replace the parser's first real fixture.
	f, e := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	if _, e = f.WriteString(raw); e != nil {
		_ = f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	sum := sha256.Sum256([]byte(raw))
	meta := auditCaptureJSON(auditCaptureProvenance{Command: command, At: time.Now().UTC().Format(time.RFC3339Nano), Exit: exit, SHA256: hex.EncodeToString(sum[:]), File: name})
	return os.WriteFile(filepath.Join(dir, name+".capture.json"), meta, 0600)
}

// makeContained starts o.Binary as the only process of a container of the pinned image, under
// the limits every measured reader runs with: the host network, 1 GiB of memory and no swap, half
// a CPU, a non-root user, a read-only root, no IPC namespace of its own, no capability, no new
// privilege, no tmpfs, and nothing writable mounted. The binary, o.Files and an empty directory
// over each of the image's volumes are bind mounts, all read-only. Its stop signal is SIGKILL,
// which Kill sends as a crash would; SignalTerm and Stop send SIGTERM from inside. The container
// is removed with its volumes when t ends.
func makeContained(t *testing.T, o containedOptions) *containedBroker {
	t.Helper()
	if !filepath.IsAbs(o.Binary) {
		t.Fatal("contained broker binary must be absolute")
	}
	image := pinnedTestpgImage(t)
	volumes, err := pinnedImageVolumes()
	if err != nil {
		t.Fatalf("inspect the pinned runtime image: %v", err)
	}
	uid := strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
	if os.Getuid() == 0 {
		uid = "65534:65534"
	}
	name := "audit-reader-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if o.Name != "" {
		name += "-" + o.Name
	}
	mounts := []mount.Mount{{Type: mount.TypeBind, Source: o.Binary, Target: "/audit/broker", ReadOnly: true}}
	for _, file := range o.Files {
		if !filepath.IsAbs(file) {
			t.Fatal("container fixture mount must be absolute")
		}
		mounts = append(mounts, mount.Mount{Type: mount.TypeBind, Source: file, Target: file, ReadOnly: true})
	}
	for _, volume := range volumes {
		empty, e := os.MkdirTemp(os.Getenv("TMPDIR"), "audit-volume-")
		if e != nil {
			t.Fatal(e)
		}
		if e = os.Chmod(empty, 0755); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = os.Remove(empty) })
		mounts = append(mounts, mount.Mount{Type: mount.TypeBind, Source: empty, Target: volume, ReadOnly: true})
	}
	for _, env := range o.Env {
		if !strings.HasPrefix(env, "BROKER_") && !strings.HasPrefix(env, "KUBERNETES_SERVICE_HOST=") && !strings.HasPrefix(env, "GCE_METADATA_HOST=") && !strings.HasPrefix(env, "AUDIT_RESOURCE_PG_ADDR=") {
			t.Fatalf("unexpected non-synthetic broker environment name %s", strings.SplitN(env, "=", 2)[0])
		}
	}
	// The context outlives every cleanup registered after it, Stop's among them.
	ctx := testwait.Context(t)
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:      image,
			Name:       name,
			Entrypoint: []string{"/audit/broker"},
			Cmd:        o.Args,
			// The environment is the list itself, in its order, as docker run's --env flags give it.
			ConfigModifier: func(config *container.Config) {
				config.User = uid
				config.Env = o.Env
				config.StopSignal = "SIGKILL"
			},
			HostConfigModifier: func(host *container.HostConfig) {
				host.NetworkMode = "host"
				host.Memory, host.MemorySwap, host.NanoCPUs = 1<<30, 1<<30, 500_000_000
				host.ReadonlyRootfs = true
				host.IpcMode = "none"
				host.CapDrop = []string{"ALL"}
				host.SecurityOpt = []string{"no-new-privileges"}
				host.Mounts = mounts
			},
		},
		Started: true,
	})
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start isolated broker container: %v", err)
	}
	return &containedBroker{c: c, ctx: ctx, uid: uid}
}

// followPoll is how often followContainerLog rereads a serving container's state and log.
const followPoll = 100 * time.Millisecond

// followContainerLog copies c's log into output as the daemon keeps it, rereading it every
// followPoll and adding what is new, and closes exited once c has stopped, its state or log cannot
// be read, or ctx ends. Each pass reads the state before the log, so the log read after a state
// that says stopped is the whole log, as `docker logs --follow` has it once it ends.
func followContainerLog(ctx context.Context, c testcontainers.Container, output io.Writer, exited chan<- struct{}) {
	defer close(exited)
	ticker := time.NewTicker(followPoll)
	defer ticker.Stop()
	copied := 0
	for {
		state, err := c.State(ctx)
		if err != nil {
			return
		}
		log, err := containerLog(ctx, c)
		if err != nil {
			return
		}
		if len(log) > copied {
			_, _ = io.WriteString(output, log[copied:])
			copied = len(log)
		}
		if !state.Running {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func startContainedBroker(t *testing.T, o containedOptions) *containedBroker {
	t.Helper()
	if len(o.Args) != 0 {
		t.Fatal("serving container takes no subcommand")
	}
	b := makeContained(t, o)
	output, exited := &cmdtest.LockedBuffer{}, make(chan struct{})
	follow, stopFollowing := context.WithCancel(b.ctx)
	go followContainerLog(follow, b.c, output, exited)
	t.Cleanup(func() { stopFollowing(); <-exited })
	b.brokerProcess = &brokerProcess{Process: &cmdtest.Process{Output: output, Exited: exited}}
	t.Cleanup(func() { _ = b.Stop(t) })
	b.AwaitListening(t)
	return b
}

// Exec runs script through sh -c in b's container as the reader's own user. A daemon that
// refuses to run it, as it refuses for a stopped container, answers its refusal as the output and
// -1 as the status: no process ran.
func (b *containedBroker) Exec(t *testing.T, script string) (string, int) {
	t.Helper()
	out, code, err := containerExec(b.ctx, b.c, b.uid, "sh", "-c", script)
	if err != nil {
		return err.Error(), -1
	}
	return out, code
}

// execCapture runs script as Exec does and keeps its first output as capture file name, recorded
// under the exec that actually ran.
func (b *containedBroker) execCapture(t *testing.T, name, script string) (string, int) {
	t.Helper()
	raw, code := b.Exec(t, script)
	auditFixtureCapture(t, name, containerCommand(b.c, "exec", "--user", b.uid, "sh", "-c", script), raw, code)
	return raw, code
}
func (b *containedBroker) ClearRefs(t *testing.T) (bool, string) {
	t.Helper()
	raw, code := b.execCapture(t, "clear-refs-write-linux.txt", "echo 5 > /proc/1/clear_refs; printf 'reset=%s\\n' \"$?\"")
	return code == 0 && parseAuditClearRefs(raw), raw
}
func (b *containedBroker) Status(t *testing.T) (procStatus, string) {
	t.Helper()
	raw, code := b.execCapture(t, "proc-status-linux.txt", "cat /proc/1/status")
	p, e := parseAuditProcStatus(raw)
	if code != 0 || e != nil {
		p.Has = map[string]bool{}
	}
	return p, raw
}
func (b *containedBroker) Isolation(t *testing.T) containerIsolation {
	t.Helper()
	var result containerIsolation
	info, err := b.c.Inspect(b.ctx)
	if err != nil || info.HostConfig == nil {
		result.Reason = "container inspect failed"
		return result
	}
	// An OOM-killed reader has exited, so the reads below of its live cgroup fail. Its OOM is read
	// with the launch it ran under, so that every later early return still reports it.
	result.OOMKilled = info.State != nil && info.State.OOMKilled
	host, err := json.Marshal(info.HostConfig)
	if err != nil {
		result.Reason = "HostConfig does not encode"
		return result
	}
	auditFixtureCapture(t, "docker-inspect-hostconfig.json", containerCommand(b.c, "inspect", ".HostConfig"), string(host)+"\n", 0)
	result.HostConfig = host
	mounts, err := json.Marshal(info.Mounts)
	if err != nil {
		result.Reason = "mounts do not encode"
		return result
	}
	auditFixtureCapture(t, "docker-inspect-mounts.json", containerCommand(b.c, "inspect", ".Mounts"), string(mounts)+"\n", 0)
	result.Mounts = mounts
	for _, m := range info.Mounts {
		if m.RW {
			result.Reason = "writable declared mount"
			return result
		}
	}
	cg, code := b.execCapture(t, "cgroup-limits.txt", "cat /sys/fs/cgroup/memory.max /sys/fs/cgroup/memory.swap.max /sys/fs/cgroup/cpu.max")
	result.Cgroup, err = parseAuditCgroup(cg)
	if code != 0 || err != nil {
		result.Reason = "cgroup v2 limits unavailable"
		return result
	}
	// The fixture UID must not create a regular file on root, tmp, or the IPC filesystem.
	probe, _ := b.execCapture(t, "container-writable-probe.txt", `for d in / /tmp /var/tmp /dev/shm; do if touch "$d/audit-spool-probe" 2>/dev/null; then printf 'writable:%s\n' "$d"; rm "$d/audit-spool-probe"; fi; done`)
	result.Writable = probe
	h, c := info.HostConfig, result.Cgroup
	result.Valid = h.Memory == 1<<30 && h.MemorySwap == 1<<30 && h.NanoCPUs == 500000000 && h.ReadonlyRootfs && h.IpcMode == "none" && h.NetworkMode == "host" && len(h.Tmpfs) == 0 && c.Memory == 1<<30 && c.Swap == 0 && c.CPUQuota*2 == c.CPUPeriod && probe == "" && !result.OOMKilled
	if !result.Valid {
		result.Reason = "effective container isolation differs from the declared fixture"
	}
	return result
}

// state reports what a serving reader's container is known to be doing, whatever stopped it. It
// asks the daemon nothing while the reader's log is still being followed; once that ended, the
// container's inspected state says whether it stopped (resourceReaderStateOf).
func (b *containedBroker) state(t *testing.T) resourceReaderState {
	t.Helper()
	select {
	case <-b.Exited:
	default:
		return readerRunning
	}
	state, err := b.c.State(b.ctx)
	if err != nil {
		return resourceReaderStateOf(true, 1, err.Error())
	}
	return resourceReaderStateOf(true, 0, strconv.FormatBool(state.Running))
}

// SignalTerm sends b's broker SIGTERM, as a deploy's stop sends it, and answers the status of the
// kill that sent it, -1 when the daemon ran none. The broker is its container's process 1 and the
// container's stop signal is SIGKILL (makeContained), so SIGTERM goes from inside, as the
// reader's own user.
func (b *containedBroker) SignalTerm(t *testing.T) int {
	t.Helper()
	_, code := b.Exec(t, "kill -TERM 1")
	return code
}

// Stop asks b's broker to stop with SIGTERM and kills it if its container has not stopped within
// stopGrace, as `docker stop --time 90` does; a container that already stopped is left stopped.
// Its error is the daemon's, when the kill could not be sent.
func (b *containedBroker) Stop(t *testing.T) error {
	t.Helper()
	b.stop.Do(func() {
		if b.SignalTerm(t) == 0 {
			select {
			case <-b.Exited:
				return
			case <-time.After(stopGrace):
			}
		}
		b.stopErr = b.kill()
	})
	return b.stopErr
}

// Kill ends b's broker as a crash ends it, with its container's stop signal, SIGKILL, and nothing
// before it, failing t unless the daemon stopped the container.
func (b *containedBroker) Kill(t *testing.T) {
	t.Helper()
	if err := b.kill(); err != nil {
		t.Fatal("kill the owned export container: ", err)
	}
}

// kill stops b's container at once with its stop signal, SIGKILL, and returns once it stopped.
func (b *containedBroker) kill() error {
	now := time.Duration(0)
	return b.c.Stop(b.ctx, &now)
}

func runContained(t *testing.T, o containedOptions) containedRun {
	t.Helper()
	b := makeContained(t, o)
	result := containedRun{Exit: -1}
	var exited *container.State
	testwait.Until(t, "the contained "+o.Name+" process to exit", func() (string, bool) {
		state, err := b.c.State(b.ctx)
		if err != nil {
			return err.Error(), true
		}
		exited = state
		return state.Status, !state.Running
	})
	if exited != nil {
		result.Exit = exited.ExitCode
	}
	result.Output, _ = containerLog(b.ctx, b.c)
	// The process has exited, so /proc and cgroup reads are no longer meaningful. Inspect the
	// immutable launch constraints and mounts; the serving-reader proof records live cgroups.
	info, err := b.c.Inspect(b.ctx)
	if err != nil || info.HostConfig == nil {
		return result
	}
	result.OOMKilled = info.State != nil && info.State.OOMKilled
	result.Isolation.OOMKilled = result.OOMKilled
	result.Isolation.HostConfig, _ = json.Marshal(info.HostConfig)
	h := info.HostConfig
	result.Isolation.Valid = h.Memory == 1<<30 && h.MemorySwap == 1<<30 && h.NanoCPUs == 500000000 && h.ReadonlyRootfs && h.IpcMode == "none" && !result.OOMKilled
	return result
}
