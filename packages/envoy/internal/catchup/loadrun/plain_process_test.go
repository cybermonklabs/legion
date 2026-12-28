//go:build catchupload

package loadrun

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testport"
)

const plainReady = "PLAIN_READY"

// plainServes begins the line with which a copy of the test binary names the process that serves in its place. It comes
// before the server is ready, since one that reads its whole store at the start is measured as well.
const plainServes = "PLAIN_SERVES "

// plainProcess is a server or a replica of the stand-in, a copy of this test binary that runs one
// named test. Closing its input asks it to stop.
type plainProcess struct {
	name  string
	cmd   *exec.Cmd
	input io.WriteCloser
	ended chan struct{}
	// child is the server that the copy has started in its place, and 0 where it serves itself.
	child atomic.Int64
}

func startPlainProcess(t *testing.T, name, helper, logs string, env ...string) *plainProcess {
	t.Helper()
	p, ready := launchPlainProcess(t, name, helper, logs, env...)
	see := filepath.Join(logs, name+".log")
	select {
	case <-ready:
	case <-p.ended:
		t.Fatalf("%s ended before it was ready; see %s", name, see)
	case <-time.After(10 * time.Minute):
		t.Fatalf("%s was not ready within 10 minutes; see %s", name, see)
	}
	return p
}

// launchPlainProcess starts the process and does not wait for it. started is closed once it says that it is ready.
func launchPlainProcess(t *testing.T, name, helper, logs string, env ...string) (p *plainProcess, started <-chan struct{}) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+helper+"$", "-test.count=1", "-test.timeout=0")
	cmd.Env = append(os.Environ(), env...)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.OpenFile(filepath.Join(logs, name+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	p = &plainProcess{name: name, cmd: cmd, input: input, ended: make(chan struct{})}
	ready := make(chan struct{})
	go func() {
		lines, told := bufio.NewScanner(output), false
		for lines.Scan() {
			if lines.Text() == plainReady && !told {
				told = true
				close(ready)
				continue
			}
			if child, ok := strings.CutPrefix(lines.Text(), plainServes); ok {
				p.child.Store(must(strconv.ParseInt(child, 10, 64)))
				continue
			}
			_, _ = fmt.Fprintln(log, lines.Text())
		}
		_ = cmd.Wait()
		_ = log.Close()
		close(p.ended)
	}()
	t.Cleanup(func() {
		_ = p.send(syscall.SIGCONT)
		_ = p.send(syscall.SIGKILL)
		<-p.ended
	})
	return p, ready
}

// stop asks p to end and waits for its end.
func (p *plainProcess) stop(t *testing.T) {
	t.Helper()
	// A process that is halted does not see that it is asked.
	_ = p.send(syscall.SIGCONT)
	_ = p.input.Close()
	select {
	case <-p.ended:
	case <-time.After(5 * time.Minute):
		t.Fatalf("%s had not ended 5 minutes after it was asked to", p.name)
	}
}

// pid is the process that serves. What the copy that started it uses says nothing of it.
func (p *plainProcess) pid() int {
	if child := p.child.Load(); child != 0 {
		return int(child)
	}
	return p.cmd.Process.Pid
}

// send gives signal to that process. A kill goes to the copy: the kernel ends its child with it, and the copy would wait
// on if the child alone ended.
func (p *plainProcess) send(signal syscall.Signal) error {
	if signal == syscall.SIGKILL || p.child.Load() == 0 {
		return p.cmd.Process.Signal(signal)
	}
	return syscall.Kill(p.pid(), signal)
}

func (p *plainProcess) signal(t *testing.T, signal syscall.Signal) {
	t.Helper()
	if err := p.send(signal); err != nil {
		t.Fatalf("send %v to %s: %v", signal, p.name, err)
	}
}

// usage is what the kernel says that p has used: its processor seconds and its resident bytes.
func (p *plainProcess) usage() (seconds float64, resident uint64) {
	return processUsage(p.pid())
}

func processUsage(pid int) (seconds float64, resident uint64) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0
	}
	_, after, _ := strings.Cut(string(stat), ") ")
	fields := strings.Fields(after)
	if len(fields) < 22 {
		return 0, 0
	}
	user, _ := strconv.ParseFloat(fields[11], 64)
	system, _ := strconv.ParseFloat(fields[12], 64)
	pages, _ := strconv.ParseUint(fields[21], 10, 64)
	return (user + system) / 100, pages * uint64(os.Getpagesize())
}

// plainCluster is three nats-servers, each a process of its own with a store under its own entry of
// roots, production's Go memory limit and processor count, and the sync setting sync.
type plainCluster struct {
	roots                    []string
	logs, sync               string
	client, monitor, profile []int
	// further is what a server gets into its environment beside what all have.
	further map[int][]string

	mu      sync.Mutex
	members []*plainProcess
}

func startPlainCluster(t *testing.T, roots []string, logs, sync string) *plainCluster {
	t.Helper()
	c := &plainCluster{roots: roots, logs: logs, sync: sync, members: make([]*plainProcess, 3)}
	var held []net.Listener
	port := func() int {
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, listener)
		return listener.Addr().(*net.TCPAddr).Port
	}
	routes, hosts := make([]string, 3), make([]string, 3)
	cluster := make([]int, 3)
	for i := range 3 {
		c.client, c.monitor, c.profile, cluster[i] = append(c.client, port()), append(c.monitor, port()), append(c.profile, port()), port()
		address := held[len(held)-1].Addr()
		routes[i] = fmt.Sprintf("nats-route://%s", address)
		hosts[i], _, _ = net.SplitHostPort(address.String())
	}
	for _, listener := range held {
		_ = listener.Close()
	}
	for i := range 3 {
		dir := c.dir(i)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		c.writeConfig(t, i, fmt.Sprintf("cluster { name: plain, listen: \"%s:%d\", routes: [%q, %q, %q] }\n", hosts[i], cluster[i], routes[0], routes[1], routes[2]))
	}
	c.start(t)
	return c
}

func (c *plainCluster) dir(i int) string { return filepath.Join(c.roots[i], plainMember(i)) }

func plainMember(i int) string { return fmt.Sprintf("n%d", i+1) }

func (c *plainCluster) writeConfig(t *testing.T, i int, cluster string) {
	t.Helper()
	for _, setting := range []string{"always", "2m"} {
		config := fmt.Sprintf("server_name: %s\nlisten: \"127.0.0.1:%d\"\nhttp: \"127.0.0.1:%d\"\nmax_connections: 200000\n"+
			"jetstream { store_dir: %q, max_file_store: 400GB, max_memory_store: 1GB, sync_interval: %q }\n%s",
			plainMember(i), c.client[i], c.monitor[i], c.dir(i), setting, cluster)
		if *plainCatchStops != 0 {
			config += fmt.Sprintf("\nprof_port: %d\n", c.profile[i])
		}
		if err := os.WriteFile(c.config(i, setting), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func (c *plainCluster) config(i int, sync string) string {
	return filepath.Join(c.logs, plainMember(i)+"-"+sync+".conf")
}

func (c *plainCluster) start(t *testing.T) {
	t.Helper()
	for i := range c.members {
		c.startMember(t, i)
	}
}

func (c *plainCluster) startMember(t *testing.T, i int) {
	t.Helper()
	c.takeIn(i, startPlainProcess(t, plainMember(i), "TestPlainServerProcess", c.logs, c.environment(i)...))
}

func (c *plainCluster) environment(i int) []string {
	return append([]string{"PLAIN_SERVER=" + c.config(i, c.sync), "GOMEMLIMIT=" + plainServerGoLimit, "GOMAXPROCS=" + strconv.Itoa(plainServerProcs)}, c.further[i]...)
}

func (c *plainCluster) takeIn(i int, member *plainProcess) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.members[i] = member
}

// running is each member's process, and nil for one that has ended.
func (c *plainCluster) running() []*plainProcess {
	c.mu.Lock()
	members := slices.Clone(c.members)
	c.mu.Unlock()
	for i, member := range members {
		select {
		case <-member.ended:
			members[i] = nil
		default:
		}
	}
	return members
}

// diskCount is what the kernel has counted for one disk: the writes it completed, the bytes in
// them, and the flushes of its cache, of which each synced write makes at least one unless the
// kernel joins it with another's.
type diskCount struct {
	Writes  uint64 `json:"writes"`
	Bytes   uint64 `json:"bytes"`
	Flushes uint64 `json:"flushes"`
}

// disk is the count of the disk that holds member i's store. Members that share a disk share its
// count. The kernel counts no flush for a partition, so the flushes are those of the whole disk.
func (c *plainCluster) disk(i int) diskCount {
	var stat syscall.Stat_t
	if syscall.Stat(c.dir(i), &stat) != nil {
		return diskCount{}
	}
	device, err := filepath.EvalSymlinks(fmt.Sprintf("/sys/dev/block/%d:%d", unix.Major(stat.Dev), unix.Minor(stat.Dev)))
	if err != nil {
		return diskCount{}
	}
	whole := device
	if _, err := os.Stat(filepath.Join(device, "partition")); err == nil {
		whole = filepath.Dir(device)
	}
	own := blockStat(device)
	return diskCount{Writes: own[4], Bytes: own[6] * 512, Flushes: blockStat(whole)[15]}
}

// blockStat is the numbers of the file stat of a block device, 0 for each that the kernel does not
// give.
func blockStat(device string) (numbers [17]uint64) {
	body, err := os.ReadFile(filepath.Join(device, "stat"))
	if err != nil {
		return numbers
	}
	for i, field := range strings.Fields(string(body)) {
		if i < len(numbers) {
			numbers[i], _ = strconv.ParseUint(field, 10, 64)
		}
	}
	return numbers
}

// restartAll stops the three servers and starts them on the same stores with the sync setting sync.
func (c *plainCluster) restartAll(t *testing.T, sync string) {
	t.Helper()
	for _, member := range c.members {
		member.stop(t)
	}
	c.sync = sync
	c.start(t)
}

func (c *plainCluster) urls() string {
	urls := make([]string, 3)
	for i, port := range c.client {
		urls[i] = fmt.Sprintf("nats://127.0.0.1:%d", port)
	}
	return strings.Join(urls, ",")
}

// streamFiles is the size of the files that member i keeps of the mailbox stream's messages.
func (c *plainCluster) streamFiles(i int) uint64 {
	var size uint64
	_ = filepath.WalkDir(filepath.Join(c.dir(i), "jetstream", "$G", "streams", plainMail, "msgs"), func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if info, err := entry.Info(); err == nil {
			size += uint64(info.Size())
		}
		return nil
	})
	return size
}

// TestPlainServerProcess is one nats-server of a plainCluster, and does nothing in an ordinary run.
func TestPlainServerProcess(t *testing.T) {
	path := os.Getenv("PLAIN_SERVER")
	if path == "" {
		return
	}
	nothing := func() {}
	opts, err := natsserver.ConfigureOptions(flag.NewFlagSet("nats-server", flag.ContinueOnError), []string{"-c", path}, nothing, nothing, nothing)
	if err != nil {
		t.Fatal(err)
	}
	opts.NoSigs, opts.LogFile = true, strings.TrimSuffix(path, ".conf")+".log"
	if binary := os.Getenv("PLAIN_SERVER_BINARY"); binary != "" {
		runPlainServer(t, binary, path, opts)
		return
	}
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	srv.ConfigureLogger()
	go srv.Start()
	within := 9 * time.Minute
	if given := os.Getenv("PLAIN_SERVER_WITHIN"); given != "" {
		within = must(time.ParseDuration(given))
	}
	if !srv.ReadyForConnections(within) {
		t.Fatal("the server takes no connection")
	}
	fmt.Println(plainReady)
	_, _ = io.Copy(io.Discard, os.Stdin)
	srv.Shutdown()
	srv.WaitForShutdown()
}

// plainDisk is the filesystem that holds the stores and how long one synced write of 4 KiB takes
// there before a server runs.
type plainDisk struct {
	Path       string  `json:"path"`
	Filesystem string  `json:"filesystem"`
	Device     string  `json:"device"`
	MedianMs   float64 `json:"synced_write_median_ms"`
	P99Ms      float64 `json:"synced_write_p99_ms"`
}

// runPlainServer runs binary, another build of nats-server, with the configuration at path until the standard input ends.
func runPlainServer(t *testing.T, binary, path string, opts *natsserver.Options) {
	t.Helper()
	// The kernel ends the server with the thread that started it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd := exec.Command(binary, "-c", path, "-l", opts.LogFile)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	fmt.Println(plainServes + strconv.Itoa(cmd.Process.Pid))
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for ready := false; !ready; {
		select {
		case err := <-ended:
			t.Fatalf("%s ended before it took a connection: %v", binary, err)
		case <-time.After(100 * time.Millisecond):
		}
		if nc, err := natsgo.Connect(fmt.Sprintf("nats://127.0.0.1:%d", opts.Port)); err == nil {
			nc.Close()
			ready = true
		}
	}
	fmt.Println(plainReady)
	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = cmd.Process.Signal(syscall.SIGINT)
	<-ended
}

func measureDisk(t *testing.T, root string) plainDisk {
	t.Helper()
	disk := plainDisk{Path: root}
	if mounts, err := os.ReadFile("/proc/self/mounts"); err == nil {
		longest := -1
		for line := range strings.Lines(string(mounts)) {
			fields := strings.Fields(line)
			if len(fields) > 2 && (root == fields[1] || strings.HasPrefix(root, strings.TrimSuffix(fields[1], "/")+"/")) && len(fields[1]) > longest {
				longest, disk.Device, disk.Filesystem = len(fields[1]), fields[0], fields[2]
			}
		}
	}
	if disk.Filesystem == "tmpfs" || disk.Filesystem == "ramfs" {
		t.Fatalf("%s is on %s, which is memory: the stores have to lie on a disk", root, disk.Filesystem)
	}
	file, err := os.CreateTemp(root, "disk-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close(); _ = os.Remove(file.Name()) }()
	block := make([]byte, 4096)
	took := make([]float64, 1000)
	for i := range took {
		began := time.Now()
		if _, err := file.Write(block); err != nil {
			t.Fatal(err)
		}
		if err := file.Sync(); err != nil {
			t.Fatal(err)
		}
		took[i] = float64(time.Since(began).Microseconds()) / 1000
	}
	slices.Sort(took)
	disk.MedianMs, disk.P99Ms = took[len(took)/2], took[len(took)*99/100]
	return disk
}

func encodePlain(value any) []byte { return must(json.Marshal(value)) }
