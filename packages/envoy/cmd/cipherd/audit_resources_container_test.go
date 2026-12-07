//go:build multiprocess

package main

//ci:reads packages/envoy/internal/testpg/testpg.go pinnedTestpgImage reads the pinned PostgreSQL image, the contained brokers' runtime image, from its source

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

type containedOptions struct {
	Binary           string
	Env, Files, Args []string
	Name             string
}
type containedBroker struct {
	*brokerProcess
	Container string
	uid       string
	stop      sync.Once
	stopErr   error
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

func containerAvailable() (bool, string) {
	if _, e := exec.LookPath("docker"); e != nil {
		return false, "docker executable unavailable"
	}
	if e := exec.Command("docker", "version", "--format", "{{.Server.Version}}").Run(); e != nil {
		return false, "Docker daemon unavailable"
	}
	return true, ""
}
func pinnedTestpgImage(t *testing.T) string {
	t.Helper()
	f, e := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", "internal", "testpg", "testpg.go"), nil, 0)
	if e != nil {
		t.Fatal(e)
	}
	if lit, ok := cmdtest.ConstExpr(f, "Image").(*ast.BasicLit); ok {
		image, e := strconv.Unquote(lit.Value)
		if e == nil && strings.Contains(image, "@sha256:") {
			return image
		}
	}
	t.Fatal("testpg.Image is not a pinned literal image")
	return ""
}
func auditDocker(t *testing.T, args ...string) (string, int) {
	t.Helper()
	out, code, e := auditDockerRun(args...)
	if e != nil {
		t.Fatal(e)
	}
	return out, code
}

// auditDockerRun is auditDocker for a goroutine other than the test's: a docker that does not
// start is its error, never a failed t.
func auditDockerRun(args ...string) (string, int, error) {
	cmd := exec.Command("docker", args...)
	b, e := cmd.CombinedOutput()
	if e != nil && cmd.ProcessState == nil {
		return "", 0, fmt.Errorf("start docker %s: %v", args[0], e)
	}
	return string(b), cmd.ProcessState.ExitCode(), nil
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
	p := auditCaptureProvenance{Command: command, At: time.Now().UTC().Format(time.RFC3339Nano), Exit: exit, SHA256: hex.EncodeToString(sum[:]), File: name}
	meta, e := json.Marshal(p)
	if e != nil {
		return e
	}
	return os.WriteFile(filepath.Join(dir, name+".capture.json"), append(meta, '\n'), 0600)
}
func makeContained(t *testing.T, o containedOptions) *containedBroker {
	t.Helper()
	if !filepath.IsAbs(o.Binary) {
		t.Fatal("contained broker binary must be absolute")
	}
	image := pinnedTestpgImage(t)
	raw, code := auditDocker(t, "image", "inspect", "--format", "{{json .Config.Volumes}}", image)
	if code != 0 {
		t.Fatalf("inspect pinned runtime image: exit %d", code)
	}
	var volumes map[string]json.RawMessage
	if e := json.Unmarshal([]byte(raw), &volumes); e != nil {
		t.Fatal(e)
	}
	uid := strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
	if os.Getuid() == 0 {
		uid = "65534:65534"
	}
	name := "audit-reader-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if o.Name != "" {
		name += "-" + o.Name
	}
	args := []string{"create", "--name", name, "--network", "host", "--memory=1g", "--memory-swap=1g", "--cpus=0.5", "--user", uid, "--read-only", "--ipc=none", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--entrypoint", "/audit/broker", "--mount", "type=bind,src=" + o.Binary + ",dst=/audit/broker,readonly"}
	for _, file := range o.Files {
		if !filepath.IsAbs(file) {
			t.Fatal("container fixture mount must be absolute")
		}
		args = append(args, "--mount", "type=bind,src="+file+",dst="+file+",readonly")
	}
	for volume := range volumes {
		empty, e := os.MkdirTemp(os.Getenv("TMPDIR"), "audit-volume-")
		if e != nil {
			t.Fatal(e)
		}
		if e = os.Chmod(empty, 0755); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = os.Remove(empty) })
		args = append(args, "--mount", "type=bind,src="+empty+",dst="+volume+",readonly")
	}
	for _, env := range o.Env {
		if !strings.HasPrefix(env, "BROKER_") && !strings.HasPrefix(env, "KUBERNETES_SERVICE_HOST=") && !strings.HasPrefix(env, "GCE_METADATA_HOST=") && !strings.HasPrefix(env, "AUDIT_RESOURCE_PG_ADDR=") {
			t.Fatalf("unexpected non-synthetic broker environment name %s", strings.SplitN(env, "=", 2)[0])
		}
		args = append(args, "--env", env)
	}
	args = append(args, image)
	args = append(args, o.Args...)
	if _, code := auditDocker(t, args...); code != 0 {
		t.Fatalf("create isolated broker container: exit %d", code)
	}
	b := &containedBroker{Container: name, uid: uid}
	t.Cleanup(func() { _, _ = auditDocker(t, "rm", "--force", "--volumes", name) })
	if _, code := auditDocker(t, "start", name); code != 0 {
		t.Fatalf("start isolated broker container: exit %d", code)
	}
	return b
}
func startContainedBroker(t *testing.T, o containedOptions) *containedBroker {
	t.Helper()
	if len(o.Args) != 0 {
		t.Fatal("serving container takes no subcommand")
	}
	b := makeContained(t, o)
	cmd := exec.Command("docker", "logs", "--follow", b.Container)
	b.brokerProcess = &brokerProcess{Process: cmdtest.Start(t, "isolated broker logs", cmd)}
	t.Cleanup(func() { _ = b.Stop(t) })
	b.AwaitListening(t)
	return b
}

// execArgs is the docker argv Exec runs: script through sh -c as the reader's own user.
func (b *containedBroker) execArgs(script string) []string {
	return []string{"exec", "--user", b.uid, b.Container, "sh", "-c", script}
}
func (b *containedBroker) Exec(t *testing.T, script string) (string, int) {
	t.Helper()
	return auditDocker(t, b.execArgs(script)...)
}

// execCapture runs script as Exec does and keeps its first output as capture file name, recorded
// under the docker command that actually ran.
func (b *containedBroker) execCapture(t *testing.T, name, script string) (string, int) {
	t.Helper()
	raw, code := b.Exec(t, script)
	auditFixtureCapture(t, name, append([]string{"docker"}, b.execArgs(script)...), raw, code)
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
	// An OOM-killed reader has exited, so the reads below of its live cgroup fail. Its OOM is read
	// first, so that every later early return still reports it.
	oom, _ := auditDocker(t, "inspect", "--format", "{{.State.OOMKilled}}", b.Container)
	result.OOMKilled = strings.TrimSpace(oom) == "true"
	host, code := auditDocker(t, "inspect", "--format", "{{json .HostConfig}}", b.Container)
	auditFixtureCapture(t, "docker-inspect-hostconfig.json", []string{"docker", "inspect", "--format", "{{json .HostConfig}}", b.Container}, host, code)
	if code != 0 {
		result.Reason = "container inspect failed"
		return result
	}
	result.HostConfig = json.RawMessage(host)
	var h struct {
		Memory, MemorySwap, NanoCpus int64
		ReadonlyRootfs               bool
		IpcMode, NetworkMode         string
		Tmpfs                        map[string]string
	}
	if e := json.Unmarshal([]byte(host), &h); e != nil {
		result.Reason = "HostConfig does not parse"
		return result
	}
	mounts, code := auditDocker(t, "inspect", "--format", "{{json .Mounts}}", b.Container)
	auditFixtureCapture(t, "docker-inspect-mounts.json", []string{"docker", "inspect", "--format", "{{json .Mounts}}", b.Container}, mounts, code)
	result.Mounts = json.RawMessage(mounts)
	var ms []struct {
		Destination string
		RW          bool
	}
	if e := json.Unmarshal([]byte(mounts), &ms); e != nil {
		result.Reason = "mounts do not parse"
		return result
	}
	for _, m := range ms {
		if m.RW {
			result.Reason = "writable declared mount"
			return result
		}
	}
	cg, code := b.execCapture(t, "cgroup-limits.txt", "cat /sys/fs/cgroup/memory.max /sys/fs/cgroup/memory.swap.max /sys/fs/cgroup/cpu.max")
	var e error
	result.Cgroup, e = parseAuditCgroup(cg)
	if code != 0 || e != nil {
		result.Reason = "cgroup v2 limits unavailable"
		return result
	}
	// The fixture UID must not create a regular file on root, tmp, or the IPC filesystem.
	probe, code := b.execCapture(t, "container-writable-probe.txt", `for d in / /tmp /var/tmp /dev/shm; do if touch "$d/audit-spool-probe" 2>/dev/null; then printf 'writable:%s\n' "$d"; rm "$d/audit-spool-probe"; fi; done`)
	result.Writable = probe
	c := result.Cgroup
	result.Valid = h.Memory == 1<<30 && h.MemorySwap == 1<<30 && h.NanoCpus == 500000000 && h.ReadonlyRootfs && h.IpcMode == "none" && h.NetworkMode == "host" && len(h.Tmpfs) == 0 && c.Memory == 1<<30 && c.Swap == 0 && c.CPUQuota*2 == c.CPUPeriod && probe == "" && !result.OOMKilled
	if !result.Valid {
		result.Reason = "effective container isolation differs from the declared fixture"
	}
	return result
}

// state reports what a serving reader's container is known to be doing, whatever stopped it. It
// asks docker nothing while the reader's `docker logs --follow` stream is still open; once that
// stream ended, docker inspect says whether the container stopped (resourceReaderStateOf).
func (b *containedBroker) state(t *testing.T) resourceReaderState {
	t.Helper()
	select {
	case <-b.Exited:
	default:
		return readerRunning
	}
	running, code := auditDocker(t, "inspect", "--format", "{{.State.Running}}", b.Container)
	return resourceReaderStateOf(true, code, running)
}
func (b *containedBroker) Stop(t *testing.T) error {
	t.Helper()
	b.stop.Do(func() {
		_, code := auditDocker(t, "stop", "--time", "90", b.Container)
		if code != 0 {
			b.stopErr = fmt.Errorf("docker stop exited %d", code)
		}
	})
	return b.stopErr
}
func runContained(t *testing.T, o containedOptions) containedRun {
	t.Helper()
	b := makeContained(t, o)
	result := containedRun{}
	wait, code := auditDocker(t, "wait", b.Container)
	result.Exit = -1
	if code == 0 {
		result.Exit, _ = strconv.Atoi(strings.TrimSpace(wait))
	}
	result.Output, _ = auditDocker(t, "logs", b.Container)
	state, _ := auditDocker(t, "inspect", "--format", "{{json .State}}", b.Container)
	var st struct{ OOMKilled bool }
	_ = json.Unmarshal([]byte(state), &st)
	result.OOMKilled = st.OOMKilled
	// The process has exited, so /proc and cgroup reads are no longer meaningful. Inspect the
	// immutable launch constraints and mounts; the serving-reader proof records live cgroups.
	raw, _ := auditDocker(t, "inspect", "--format", "{{json .HostConfig}}", b.Container)
	result.Isolation.HostConfig = json.RawMessage(raw)
	result.Isolation.OOMKilled = st.OOMKilled
	var h struct {
		Memory, MemorySwap, NanoCpus int64
		ReadonlyRootfs               bool
		IpcMode                      string
	}
	_ = json.Unmarshal([]byte(raw), &h)
	result.Isolation.Valid = h.Memory == 1<<30 && h.MemorySwap == 1<<30 && h.NanoCpus == 500000000 && h.ReadonlyRootfs && h.IpcMode == "none" && !st.OOMKilled
	return result
}
