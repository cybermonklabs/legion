package daemon

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The tests below run the driver as a child of this test binary (TestBootDockerOwnerChild), so a
// test can kill it with SIGKILL, and they put a fake docker that keeps state (bootDockerFake) first
// on that child's PATH, which the reaper the child starts inherits. The child makes both reaper
// pipes itself, so once it is killed no process holds the answer pipe's read end, and the reaper's
// answer fails as it would in a run.

// bootDockerChildEnv names the scenario TestBootDockerOwnerChild drives, and bootDockerJournalEnv
// the journal its reaper keeps. Both begin with LEGION_TEST_ because the package's TestMain takes
// every other LEGION_* variable out of the process (fixtureenv.Guard).
const (
	bootDockerChildEnv   = "LEGION_TEST_BOOT_DOCKER_CHILD"
	bootDockerJournalEnv = "LEGION_TEST_BOOT_DOCKER_JOURNAL"
)

// bootDockerFake is the fake docker's script, after a line that sets state to its state
// directory. It keeps a file per object, objects/<id> holding "<kind> <name>", and logs each
// invocation's arguments to log. It finds an object by its full ID or its exact name, and exits 1
// where it finds none, answering "Error response from daemon: network <ref> not found" for a
// network, as Docker 28.0.4 does, and "No such container" for a container, on its standard error;
// an inspect that finds none also prints "[]", as Docker does. A file in state switches a
// behaviour on:
//
//	hold                  a create, once it has chosen the ID and before the object exists,
//	                      writes "accepted" to the fifo accepted and reads a line from the fifo
//	                      release
//	create-fails          a create fails and creates nothing
//	create-prints-no-id   a create creates its object and prints nothing
//	start-fails           a start fails
//	rm-fails              a removal fails and leaves the object
//	version-fails         docker version fails, as with a daemon that does not answer
//	inspect-says          an inspect answers with this file on its standard error, byte for
//	                      byte but for each <ref> in it, which becomes the reference the inspect
//	                      was given, with the file inspect-prints byte for byte on its standard
//	                      output ("[]" and a newline when the file is absent), and with the
//	                      status the file inspect-exits holds (1 without it); an empty
//	                      inspect-says or inspect-prints file gives an empty stream
const bootDockerFake = `printf '%s\n' "$*" >>"$state/log"
objects=$state/objects
find_object() {
	for f in "$objects"/*; do
		[ -e "$f" ] || continue
		read -r k n <"$f"
		if [ "$k" = "$2" ] && { [ "${f##*/}" = "$1" ] || [ "$n" = "$1" ]; }; then
			printf '%s\n' "$f"
			return 0
		fi
	done
	return 1
}
create() {
	if [ -e "$state/create-fails" ]; then
		echo 'Error response from daemon: the fake refuses this create' >&2
		exit 1
	fi
	if find_object "$2" "$1" >/dev/null; then
		echo "Error response from daemon: Conflict. The $1 name \"$2\" is already in use" >&2
		exit 1
	fi
	id=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
	if [ -e "$state/hold" ]; then
		echo accepted >"$state/accepted"
		read -r go <"$state/release"
	fi
	printf '%s %s\n' "$1" "$2" >"$objects/$id"
	[ -e "$state/create-prints-no-id" ] || printf '%s\n' "$id"
	exit 0
}
remove() {
	if [ -e "$state/rm-fails" ]; then
		echo "Error response from daemon: the fake refuses to remove $2" >&2
		exit 1
	fi
	if f=$(find_object "$2" "$1"); then
		rm -f "$f"
		printf '%s\n' "$2"
		exit 0
	fi
	case $1 in
	network) echo "Error response from daemon: network $2 not found" >&2 ;;
	*) echo "Error response from daemon: No such $1: $2" >&2 ;;
	esac
	exit 1
}
case $1 in
version)
	if [ -e "$state/version-fails" ]; then
		echo 'Cannot connect to the Docker daemon at unix:///fake/docker.sock. Is the docker daemon running?' >&2
		exit 1
	fi
	echo 27.0.0-fake
	exit 0
	;;
network)
	case $2 in
	create)
		shift 2
		for name; do :; done
		create network "$name"
		;;
	rm) remove network "$3" ;;
	esac
	;;
create)
	[ "$2" = --name ] && create container "$3"
	;;
start)
	if [ -e "$state/start-fails" ]; then
		echo "Error response from daemon: the fake refuses to start $2" >&2
		exit 1
	fi
	if find_object "$2" container >/dev/null; then
		printf '%s\n' "$2"
		exit 0
	fi
	echo "Error response from daemon: No such container: $2" >&2
	exit 1
	;;
rm)
	[ "$2 $3" = '--force --volumes' ] && remove container "$4"
	;;
inspect)
	if [ "$2" = --type ]; then
		if [ -e "$state/inspect-says" ]; then
			if [ -e "$state/inspect-prints" ]; then cat "$state/inspect-prints"; else echo '[]'; fi
			sed "s/<ref>/$4/g" "$state/inspect-says" >&2
			code=1
			[ ! -e "$state/inspect-exits" ] || code=$(cat "$state/inspect-exits")
			exit "$code"
		fi
		if f=$(find_object "$4" "$3"); then
			printf '[{"Id":"%s"}]\n' "${f##*/}"
			exit 0
		fi
		echo '[]'
		case $3 in
		network) echo "Error response from daemon: network $4 not found" >&2 ;;
		*) echo "Error: No such $3: $4" >&2 ;;
		esac
		exit 1
	fi
	;;
esac
echo "the fake docker takes no command: $*" >&2
exit 2
`

// bootDockerCase is one test's directory: the fake docker in bin, its state, and the journal the
// driver child's reaper keeps in the case directory. Nothing in it is bound by a unix socket's
// path limit, so it lives under t.TempDir.
type bootDockerCase struct {
	t       *testing.T
	bin     string
	state   string
	journal string
}

func newBootDockerCase(t *testing.T, switches ...string) *bootDockerCase {
	t.Helper()
	dir := t.TempDir()
	c := &bootDockerCase{t: t, bin: filepath.Join(dir, "bin"), state: filepath.Join(dir, "fake"),
		journal: filepath.Join(dir, "case", "docker-objects")}
	if strings.Contains(c.state, "'") {
		t.Fatalf("the fake's state directory %s holds a quote, which its script cannot carry", c.state)
	}
	for _, d := range []string{c.bin, filepath.Join(c.state, "objects"), filepath.Dir(c.journal)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nstate='" + c.state + "'\n" + bootDockerFake
	if err := execfile.Write(filepath.Join(c.bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, s := range switches {
		if err := os.WriteFile(filepath.Join(c.state, s), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// driver is the command of a driver child that drives scenario with the fake docker first on its
// PATH, and the buffer its output goes to. The child takes no database (LEGION_TEST_PG_DSN), since
// it reads none.
func (c *bootDockerCase) driver(scenario string) (*exec.Cmd, *bytes.Buffer) {
	child := exec.Command(os.Args[0], "-test.run", "^TestBootDockerOwnerChild$", "-test.count=1", "-test.v")
	child.Env = testexec.SelfEnv(os.Environ(),
		"PATH="+c.bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		bootDockerChildEnv+"="+scenario,
		bootDockerJournalEnv+"="+c.journal,
		"LEGION_TEST_PG_DSN=")
	var out bytes.Buffer
	child.Stdout, child.Stderr = &out, &out
	return child, &out
}

// run runs a driver child of scenario to its end, fails the test unless it passed, and waits for
// its reaper's exit.
func (c *bootDockerCase) run(scenario string) {
	c.t.Helper()
	child, out := c.driver(scenario)
	if err := child.Start(); err != nil {
		c.t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- child.Wait() }()
	if err := testwait.Receive(c.t, "the end of the driver child of scenario "+scenario, ended); err != nil {
		c.t.Fatalf("the driver child of scenario %s failed: %v; it said:\n%s", scenario, err, out)
	}
	c.awaitReaper()
}

// awaitReaper returns at the reaper's exit, when the kernel releases the flock the reaper holds
// on the journal's lock file. Each caller has seen the reaper ready first (the driver's start
// returned, or the fake took a create the reaper sent), so the reaper already holds that lock, and
// this blocking flock is granted at its exit and no earlier.
func (c *bootDockerCase) awaitReaper() {
	c.t.Helper()
	lock, err := os.Open(c.journal + ".lock")
	if err != nil {
		c.t.Fatal(err)
	}
	defer lock.Close()
	fd := int(lock.Fd())
	granted := make(chan error, 1)
	go func() { granted <- syscall.Flock(fd, syscall.LOCK_EX) }()
	if err := testwait.Receive(c.t, "the reaper's exit, which releases its flock on "+c.journal+".lock", granted); err != nil {
		c.t.Fatalf("flock %s.lock: %v", c.journal, err)
	}
}

// lines is the file's lines, and none for a file that does not exist.
func (c *bootDockerCase) lines(path string) []string {
	c.t.Helper()
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		c.t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
}

func (c *bootDockerCase) journalLines() []string { return c.lines(c.journal) }

func (c *bootDockerCase) logLines() []string { return c.lines(filepath.Join(c.state, "log")) }

// objects is the fake's objects that exist, each as "<id>: <kind> <name>".
func (c *bootDockerCase) objects() []string {
	c.t.Helper()
	entries, err := os.ReadDir(filepath.Join(c.state, "objects"))
	if err != nil {
		c.t.Fatal(err)
	}
	var objects []string
	for _, entry := range entries {
		body, err := os.ReadFile(filepath.Join(c.state, "objects", entry.Name()))
		if err != nil {
			c.t.Fatal(err)
		}
		objects = append(objects, entry.Name()+": "+strings.TrimSpace(string(body)))
	}
	return objects
}

// rest is what follows prefix on the one line of lines that begins with it; it fails the test when
// no line or more than one does.
func (c *bootDockerCase) rest(lines []string, prefix string) string {
	c.t.Helper()
	var found []string
	for _, line := range lines {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			found = append(found, rest)
		}
	}
	if len(found) != 1 {
		c.t.Fatalf("want one line beginning %q, found %d in:\n%s", prefix, len(found), strings.Join(lines, "\n"))
	}
	return found[0]
}

// at is the place of the first line of lines that is want; it fails the test where none is.
func (c *bootDockerCase) at(lines []string, want string) int {
	c.t.Helper()
	if index := slices.Index(lines, want); index >= 0 {
		return index
	}
	c.t.Fatalf("no line %q in:\n%s", want, strings.Join(lines, "\n"))
	return -1
}

// requireDone fails the test unless the journal's last line is done.
func (c *bootDockerCase) requireDone(journal []string) {
	c.t.Helper()
	if len(journal) == 0 || journal[len(journal)-1] != "done" {
		c.t.Fatalf("the journal does not end with done:\n%s", strings.Join(journal, "\n"))
	}
}

// requireRemoved fails the test unless journal ends with done, names no leak and nothing
// unverified, and no object of the fake exists.
func (c *bootDockerCase) requireRemoved(journal []string) {
	c.t.Helper()
	c.requireDone(journal)
	for _, line := range journal {
		if strings.HasPrefix(line, "leak ") || strings.HasPrefix(line, "unverified ") {
			c.t.Fatalf("the journal holds %q:\n%s", line, strings.Join(journal, "\n"))
		}
	}
	if objects := c.objects(); len(objects) > 0 {
		c.t.Fatalf("objects remain after the reaper exited: %v; journal:\n%s", objects, strings.Join(journal, "\n"))
	}
}

// The driver is killed with SIGKILL while the reaper's create is in flight: the fake has taken the
// create and the object does not exist yet. The reaper starts no removal until that create
// returns; it then records the ID the create printed, fails to answer the dead driver, and removes
// the object by that ID.
func TestBootDockerOwnerRemovesAHeldCreateByItsIDAfterTheDriverIsKilled(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t, "hold")
	accepted, release := filepath.Join(c.state, "accepted"), filepath.Join(c.state, "release")
	for _, fifo := range []string{accepted, release} {
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	child, out := c.driver("held")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	released := false
	t.Cleanup(func() {
		if released {
			return
		}
		// A failure before the release leaves the fake holding its create: open both fifos without
		// waiting, so that it goes on and the reaper ends.
		_ = child.Process.Kill()
		if r, err := os.OpenFile(accepted, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = r.Close()
		}
		if w, err := os.OpenFile(release, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_, _ = w.WriteString("go\n")
			_ = w.Close()
		}
	})

	acceptance := make(chan error, 1)
	go func() {
		_, err := os.ReadFile(accepted)
		acceptance <- err
	}()
	if err := testwait.Receive(t, "the fake docker's acceptance of the held create", acceptance); err != nil {
		t.Fatal(err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- child.Wait() }()
	_ = testwait.Receive(t, "the killed driver's exit", ended)
	if status, ok := child.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("the driver ended %v, not by SIGKILL; it said:\n%s", child.ProcessState, out)
	}

	for _, line := range c.logLines() {
		if strings.HasPrefix(line, "rm ") || strings.HasPrefix(line, "network rm ") {
			t.Fatalf("the reaper ran docker %s while its create was still held", line)
		}
	}
	journal := c.journalLines()
	name := c.rest(journal, "request 1 container ")
	for _, line := range journal {
		if strings.HasPrefix(line, "result 1 ") || line == "cleanup" {
			t.Fatalf("the journal holds %q while the create is still held:\n%s", line, strings.Join(journal, "\n"))
		}
	}

	freed := make(chan error, 1)
	go func() { freed <- os.WriteFile(release, []byte("go\n"), 0) }()
	if err := testwait.Receive(t, "the release of the held create", freed); err != nil {
		t.Fatal(err)
	}
	released = true
	c.awaitReaper()

	journal = c.journalLines()
	id := c.rest(journal, "result 1 id ")
	if c.at(journal, "result 1 id "+id) > c.at(journal, "answer-failed 1") {
		t.Fatalf("the reaper wrote answer-failed before the ID:\n%s", strings.Join(journal, "\n"))
	}
	c.at(journal, "remove 1 container "+id+" 0 "+id)
	c.at(journal, "verify 1 absent 1 Error: No such container: "+id)
	log := c.logLines()
	c.at(log, "rm --force --volumes "+id)
	if !strings.HasPrefix(log[0], "create --name "+name+" ") {
		t.Fatalf("the fake's first invocation is %q, not the create of %s", log[0], name)
	}
	c.requireRemoved(journal)
}

// A docker start that fails after its create succeeded leaves the reaper the container's ID, and
// the reaper removes the container by it once the driver ends without a cleanup of its own.
func TestBootDockerOwnerRemovesAContainerWhoseStartFailed(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t, "start-fails")
	c.run("start-fails")
	journal := c.journalLines()
	id := c.rest(journal, "result 1 id ")
	c.at(journal, "request 2 start "+id)
	c.at(journal, "result 2 failed 1 Error response from daemon: the fake refuses to start "+id)
	c.at(journal, "remove 1 container "+id+" 0 "+id)
	c.at(c.logLines(), "rm --force --volumes "+id)
	c.requireRemoved(journal)
}

// A create that failed and created nothing printed no ID, so the journal records it as unknown,
// not as absent: the reaper removes the exact name chosen for it, and the summary names it with
// Docker's answer to that removal.
func TestBootDockerOwnerRecordsACreateThatNeverHappenedAsUnknown(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t, "create-fails")
	c.run("create-fails")
	journal := c.journalLines()
	name := c.rest(journal, "request 1 container ")
	c.at(journal, "result 1 unknown 1 Error response from daemon: the fake refuses this create")
	gone := "Error response from daemon: No such container: " + name
	c.at(journal, "remove 1 container "+name+" 1 "+gone)
	c.at(journal, "unknown 1 container "+name+" 1 "+gone)
	c.at(c.logLines(), "rm --force --volumes "+name)
	c.requireRemoved(journal)
}

// A create that made its object but printed no ID is unknown too, and the removal of its exact
// name removes the object. Docker's "network <name> not found" names no ID the create printed, so
// the network's verification stays unverified.
func TestBootDockerOwnerRemovesAnObjectWhoseCreatePrintedNoIDByItsName(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t, "create-prints-no-id")
	c.run("no-id")
	journal := c.journalLines()
	name := c.rest(journal, "request 1 network ")
	c.at(journal, "result 1 unknown 0 ")
	c.at(journal, "remove 1 network "+name+" 0 "+name)
	c.at(journal, "unknown 1 network "+name+" 0 "+name)
	gone := "1 Error response from daemon: network " + name + " not found"
	c.at(journal, "verify 1 unverified "+gone)
	c.at(journal, "unverified 1 network "+name+" "+name+" "+gone)
	c.at(c.logLines(), "network rm "+name)
	c.requireDone(journal)
	if objects := c.objects(); len(objects) > 0 {
		t.Fatalf("objects remain after the reaper exited: %v; journal:\n%s", objects, strings.Join(journal, "\n"))
	}
}

// Objects the driver's normal cleanup already removed count as removed: the reaper's removal finds
// each gone, its verification finds each absent, and no leak is named. The fake answers for the
// missing network in Docker 28.0.4's words, "Error response from daemon: network <ID> not found",
// and for the missing container with "No such container".
func TestBootDockerOwnerCountsAnObjectNormalCleanupRemovedAsRemoved(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t)
	c.run("removed")
	journal := c.journalLines()
	network := c.rest(journal, "result 1 id ")
	id := c.rest(journal, "result 2 id ")
	gone := "Error response from daemon: No such container: " + id
	c.at(journal, "remove 2 container "+id+" 1 "+gone)
	c.at(journal, "verify 2 absent 1 Error: No such container: "+id)
	missing := "1 Error response from daemon: network " + network + " not found"
	c.at(journal, "remove 1 network "+network+" "+missing)
	c.at(journal, "verify 1 absent "+missing)
	// The driver's own removals come first in the fake's log, and the reaper's after them.
	log := c.logLines()
	for _, removal := range []string{"rm --force --volumes " + id, "network rm " + network} {
		first := c.at(log, removal)
		c.at(log[first+1:], removal)
	}
	c.requireRemoved(journal)
}

// The reaper removes the newest object first: the sampler, then the sidecar, then the network
// both containers were created on.
func TestBootDockerOwnerRemovesNewestFirst(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t)
	c.run("order")
	journal := c.journalLines()
	network := c.rest(journal, "result 1 id ")
	sidecar := c.rest(journal, "result 2 id ")
	sampler := c.rest(journal, "result 4 id ")
	if name := c.rest(journal, "request 2 container "); !strings.HasSuffix(name, "-sidecar-0") {
		t.Fatalf("request 2 created %s, not the sidecar", name)
	}
	if name := c.rest(journal, "request 4 container "); !strings.HasSuffix(name, "-sampler-0") {
		t.Fatalf("request 4 created %s, not the sampler", name)
	}
	log := c.logLines()
	samplerAt := c.at(log, "rm --force --volumes "+sampler)
	sidecarAt := c.at(log, "rm --force --volumes "+sidecar)
	networkAt := c.at(log, "network rm "+network)
	if samplerAt >= sidecarAt || sidecarAt >= networkAt {
		t.Fatalf("the reaper did not remove the sampler, then the sidecar, then the network:\n%s", strings.Join(log, "\n"))
	}
	if c.at(journal, "remove 4 container "+sampler+" 0 "+sampler) > c.at(journal, "remove 2 container "+sidecar+" 0 "+sidecar) ||
		c.at(journal, "remove 2 container "+sidecar+" 0 "+sidecar) > c.at(journal, "remove 1 network "+network+" 0 "+network) {
		t.Fatalf("the journal does not record the removals newest first:\n%s", strings.Join(journal, "\n"))
	}
	c.requireRemoved(journal)
}

// The owner refuses an argument holding a newline or a NUL, a name Docker would refuse or that
// reads as hex, and a start of something that is no ID, before it writes anything to the reaper:
// the create that follows is the reaper's first request, and it runs.
func TestBootDockerOwnerRefusesWhatItsRequestsCannotCarry(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t)
	c.run("unsendable")
	journal := c.journalLines()
	var requests []string
	for _, line := range journal {
		if strings.HasPrefix(line, "request ") || strings.HasPrefix(line, "broken ") {
			requests = append(requests, line)
		}
	}
	if len(requests) != 1 || !strings.HasPrefix(requests[0], "request 1 network ") {
		t.Fatalf("want the one request of the create that follows the refusals, found %q:\n%s", requests, strings.Join(journal, "\n"))
	}
	name := c.rest(journal, "request 1 network ")
	c.at(c.logLines(), "network create --driver bridge "+name)
	c.requireRemoved(journal)
}

// A removal Docker refuses leaves the object, a container or a network, and the summary names it
// as a leak.
func TestBootDockerOwnerNamesAnObjectItCouldNotRemoveAsALeak(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, scenario string }{{"container", "leak"}, {"network", "network"}} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			c := newBootDockerCase(t, "rm-fails")
			c.run(tc.scenario)
			journal := c.journalLines()
			name := c.rest(journal, "request 1 "+tc.kind+" ")
			id := c.rest(journal, "result 1 id ")
			c.at(journal, "remove 1 "+tc.kind+" "+id+" 1 Error response from daemon: the fake refuses to remove "+id)
			c.at(journal, "verify 1 present 0 [{\"Id\":\""+id+"\"}]")
			c.at(journal, "leak 1 "+tc.kind+" "+name+" "+id)
			c.requireDone(journal)
			if objects := c.objects(); len(objects) != 1 || objects[0] != id+": "+tc.kind+" "+name {
				t.Fatalf("want the one %s the fake would not remove, found %v", tc.kind, objects)
			}
		})
	}
}

// A Docker that does not answer docker version after the removals leaves every entry unverified,
// with Docker's answer.
func TestBootDockerOwnerMarksEachEntryUnverifiedWhenDockerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t, "version-fails")
	c.run("network")
	journal := c.journalLines()
	name := c.rest(journal, "request 1 network ")
	id := c.rest(journal, "result 1 id ")
	refused := "1 Cannot connect to the Docker daemon at unix:///fake/docker.sock. Is the docker daemon running?"
	c.at(journal, "remove 1 network "+id+" 0 "+id)
	c.at(journal, "version "+refused)
	c.at(journal, "verify 1 unverified "+refused)
	c.at(journal, "unverified 1 network "+name+" "+id+" "+refused)
	c.requireDone(journal)
	for _, line := range journal {
		if strings.HasPrefix(line, "leak ") {
			t.Fatalf("the journal names a leak it could not verify: %q", line)
		}
	}
}

// The inspect of a network counts as absent only on Docker 28.0.4's whole answer for a network
// missing by the ID its create printed: status 1, "[]" on standard output and "Error response
// from daemon: network <ID> not found" on standard error, each byte for byte with at most one
// newline after it. Any other failed inspect, one that answers "No such" included, leaves the
// entry unverified, with the first line of its answer, and an inspect that exits 0 found the
// network.
func TestBootDockerOwnerCountsANetworkAbsentOnlyOnDockersWholeMissingAnswer(t *testing.T) {
	t.Parallel()
	const missing = "Error response from daemon: network <ref> not found"
	const other = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name, says, exits, verdict string
		prints                     []byte // nil leaves inspect-prints absent; an empty slice writes an empty file
	}{
		{name: "the missing answer", says: missing + "\n", verdict: "absent"},
		{name: "no newline after either stream", says: missing, prints: []byte("[]"), verdict: "absent"},
		{name: "another error", says: "Error response from daemon: page not found\n", verdict: "unverified"},
		{name: "another ID", says: "Error response from daemon: network " + other + " not found\n", verdict: "unverified"},
		{name: "an empty ID", says: "Error response from daemon: network  not found\n", verdict: "unverified"},
		{name: "no ID", says: "Error response from daemon: network not found\n", verdict: "unverified"},
		{name: "No such for a network", says: "Error: No such network: <ref>\n", verdict: "unverified"},
		{name: "empty standard output", says: missing + "\n", prints: []byte{}, verdict: "unverified"},
		{name: "empty standard error", verdict: "unverified"},
		{name: "a second line on standard error", says: missing + "\nError response from daemon: the fake says more\n", verdict: "unverified"},
		{name: "two newlines after standard error", says: missing + "\n\n", verdict: "unverified"},
		{name: "null on standard output", says: missing + "\n", prints: []byte("null\n"), verdict: "unverified"},
		{name: "a second line on standard output", says: missing + "\n", prints: []byte("[]\nnull\n"), verdict: "unverified"},
		{name: "two newlines after standard output", says: missing + "\n", prints: []byte("[]\n\n"), verdict: "unverified"},
		{name: "a NUL byte on standard error", says: missing + "\x00\n", verdict: "unverified"},
		{name: "a NUL byte on standard output", says: missing + "\n", prints: []byte("[]\x00\n"), verdict: "unverified"},
		{name: "status 2", says: missing + "\n", exits: "2", verdict: "unverified"},
		{name: "status 0", says: missing + "\n", exits: "0", verdict: "present"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newBootDockerCase(t)
			files := map[string][]byte{"inspect-says": []byte(tc.says), "inspect-prints": tc.prints}
			if tc.exits != "" {
				files["inspect-exits"] = []byte(tc.exits)
			}
			for file, body := range files {
				if body == nil {
					continue
				}
				if err := os.WriteFile(filepath.Join(c.state, file), body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			c.run("network")
			journal := c.journalLines()
			name := c.rest(journal, "request 1 network ")
			id := c.rest(journal, "result 1 id ")
			status := tc.exits
			if status == "" {
				status = "1"
			}
			// The journal uses the first stderr line, or stdout when stderr is empty.
			answer := tc.says
			if answer == "" {
				answer = "[]"
				if tc.prints != nil {
					answer = string(tc.prints)
				}
			}
			first, _, _ := strings.Cut(strings.ReplaceAll(answer, "<ref>", id), "\n")
			first = strings.ReplaceAll(first, "\x00", "")
			c.at(journal, "remove 1 network "+id+" 0 "+id)
			c.at(journal, "version 0 27.0.0-fake")
			c.at(journal, "verify 1 "+tc.verdict+" "+status+" "+first)
			switch tc.verdict {
			case "absent":
				c.requireRemoved(journal)
			case "unverified":
				c.at(journal, "unverified 1 network "+name+" "+id+" "+status+" "+first)
			case "present":
				c.at(journal, "leak 1 network "+name+" "+id)
			}
			c.requireDone(journal)
		})
	}
}

// A container's failed inspect cannot prove absence with a network's missing-object answer.
func TestBootDockerOwnerKeepsAContainerUnverifiedOnANetworkMissingAnswer(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t)
	if err := os.WriteFile(filepath.Join(c.state, "inspect-says"),
		[]byte("Error response from daemon: network <ref> not found\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.run("leak")
	journal := c.journalLines()
	name := c.rest(journal, "request 1 container ")
	id := c.rest(journal, "result 1 id ")
	answer := "1 Error response from daemon: network " + id + " not found"
	c.at(journal, "remove 1 container "+id+" 0 "+id)
	c.at(journal, "verify 1 unverified "+answer)
	c.at(journal, "unverified 1 container "+name+" "+id+" "+answer)
	c.requireDone(journal)
}

// TestBootDockerOwnerChild is the driver child of the tests above, and runs only when a parent
// starts this binary again with bootDockerChildEnv naming its scenario. A scenario that ends
// without close ends as a driver that a failure ends: its process exits, the kernel closes the
// reaper's request pipe, and the reaper cleans up on its own.
func TestBootDockerOwnerChild(t *testing.T) {
	t.Parallel()
	scenario := os.Getenv(bootDockerChildEnv)
	if scenario == "" {
		t.Skip(bootDockerChildEnv + " is not set: this test is the driver child of the TestBootDockerOwner tests")
	}
	owner, err := startBootDockerOwner(os.Getenv(bootDockerJournalEnv))
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "k9-boot"
	sampler := []string{"--cpus", "0.1", "--memory", "64m", "busybox:fake", "sleep", "infinity"}
	switch scenario {
	case "held":
		_, err := owner.createContainer(bootDockerName(prefix, "sampler-0"), sampler...)
		t.Fatalf("the held create returned (%v) before the parent killed this driver", err)
	case "start-fails", "leak":
		id, err := owner.createContainer(bootDockerName(prefix, "sampler-0"), sampler...)
		if err != nil {
			t.Fatal(err)
		}
		if scenario == "start-fails" {
			if err := owner.start(id); err == nil || !strings.Contains(err.Error(), "the fake refuses to start") {
				t.Fatalf("start under a fake that fails it answered %v", err)
			}
		}
	case "create-fails":
		if _, err := owner.createContainer(bootDockerName(prefix, "sidecar-0"), sampler...); err == nil || !strings.Contains(err.Error(), "is unknown") {
			t.Fatalf("a create that failed answered %v, not an unknown create", err)
		}
	case "no-id":
		if _, err := owner.createNetwork(bootDockerName(prefix, "network"), "--driver", "bridge"); err == nil || !strings.Contains(err.Error(), "is unknown") {
			t.Fatalf("a create that printed no ID answered %v, not an unknown create", err)
		}
		if err := owner.close(); err != nil {
			t.Fatal(err)
		}
	case "removed":
		network := bootDockerName(prefix, "network")
		networkID, err := owner.createNetwork(network, "--driver", "bridge")
		if err != nil {
			t.Fatal(err)
		}
		id, err := owner.createContainer(bootDockerName(prefix, "sidecar-0"), append([]string{"--network", network}, sampler...)...)
		if err != nil {
			t.Fatal(err)
		}
		for _, removal := range [][]string{{"rm", "--force", "--volumes", id}, {"network", "rm", networkID}} {
			if out, err := exec.Command("docker", removal...).CombinedOutput(); err != nil {
				t.Fatalf("docker %s: %v: %s", strings.Join(removal, " "), err, out)
			}
		}
		if err := owner.close(); err != nil {
			t.Fatal(err)
		}
	case "order":
		network := bootDockerName(prefix, "network")
		if _, err := owner.createNetwork(network, "--driver", "bridge"); err != nil {
			t.Fatal(err)
		}
		for _, role := range []string{"sidecar-0", "sampler-0"} {
			id, err := owner.createContainer(bootDockerName(prefix, role), append([]string{"--network", network}, sampler...)...)
			if err != nil {
				t.Fatal(err)
			}
			if err := owner.start(id); err != nil {
				t.Fatal(err)
			}
		}
	case "unsendable":
		for _, args := range [][]string{{"--label", "a\nb"}, {"--label", "a\x00b"}} {
			if _, err := owner.createNetwork(bootDockerName(prefix, "network"), args...); err == nil {
				t.Errorf("the create with the arguments %q was sent", args)
			}
		}
		for _, name := range []string{"bad\nname", "bad name", "-network", "0123abcdef"} {
			if _, err := owner.createContainer(name, sampler...); err == nil {
				t.Errorf("the create of the name %q was sent", name)
			}
		}
		if err := owner.start("k9\nstart"); err == nil {
			t.Error("the start of something that is no ID was sent")
		}
		if _, err := owner.createNetwork(bootDockerName(prefix, "network"), "--driver", "bridge"); err != nil {
			t.Fatal(err)
		}
		if err := owner.close(); err != nil {
			t.Fatal(err)
		}
	case "network":
		if _, err := owner.createNetwork(bootDockerName(prefix, "network"), "--driver", "bridge"); err != nil {
			t.Fatal(err)
		}
		if err := owner.close(); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("no scenario %q", scenario)
	}
}
