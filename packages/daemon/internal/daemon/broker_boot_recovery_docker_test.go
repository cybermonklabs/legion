package daemon

// The owner of the Docker objects of one case of the broker boot recovery proof
// (TestBrokerBootRecoveryLive): the case's bridge network, its nginx sidecar containers and its
// sampler containers. The driver creates none of them itself. A reaper process creates each one
// at the driver's request, one request at a time, and removes every object it created once the
// driver ends, however the driver ends. The reaper reads its next request, or sees the end of the
// driver, only after the docker command it is running has returned, so its cleanup never starts
// while a create is still in flight, and it removes the object of a create whose driver was
// killed while that create ran.
//
// This file has no build tag, so the ordinary test build compiles it and runs its tests against a
// fake docker that keeps state; the e2e build compiles it beside the driver that uses it.

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// bootDockerReaper is the reaper's shell script, run by sh (dash on Linux) with the journal's
// path as $1. Its standard input is the request pipe, whose one writer is the driver, and its fd
// 3 is the write end of the answer pipe, whose one reader is the driver.
//
// It ignores SIGPIPE, so an answer to a driver that is gone fails with EPIPE rather than killing
// the reaper. It holds an exclusive flock on <journal>.lock on fd 9 from before its ready answer
// to its exit, so a waiter that takes the lock after the driver saw it ready is granted it at the
// reaper's exit and no earlier. It truncates the journal once it holds that lock, so the journal
// is this reaper's record alone. It answers "refused <why>" and exits 1, with nothing created,
// when it cannot open the lock file, take the lock or write the journal.
//
// The requests, each a header line, an "arg <value>" line per argument and an "end" line:
//
//	network <name>    runs docker network create <args> <name>
//	container <name>  runs docker create --name <name> <args>
//	start <id>        runs docker start <id>, with no argument
//
// Docker's standard input is /dev/null, so docker reads no request, and it gets neither fd 3 nor
// fd 9. Docker's standard error goes to <journal>.stderr, which the reaper reads <said> from and
// removes after its done line. A request that ends before its "end" line, has a header of another
// shape, a reference that is no Docker name or ID, or a start with arguments, is recorded as broken
// and runs nothing; the reaper then reads no further request. The answer to a request, one line
// on fd 3, is the text of its result line below after "result <seq> ", and the answer before the
// first request is "ready".
//
// The journal is one line per fact, in the order the reaper learned it. Each field is one word,
// but for a line's last field, <said>: the first line Docker wrote, to its standard error or else
// to its standard output, with each control character taken out. <said> may hold spaces and may
// be empty. <seq> numbers the requests from 1.
//
//	request <seq> <kind> <ref>          the request, written before its docker command runs; <kind>
//	                                    is network, container or start, <ref> the name or the ID
//	result <seq> id <id>                the create exited 0 and printed <id>, a hex ID, last
//	result <seq> unknown <status> <said>  the create printed no ID or failed: an object of its
//	                                    name may exist, and cleanup removes it by that name
//	result <seq> started                the start exited 0
//	result <seq> failed <status> <said>  the start exited <status>
//	answer-failed <seq>                 the answer to request <seq> (0: the ready answer) could not
//	                                    be written, so the driver is gone; cleanup starts
//	broken <seq>                        request <seq> was not whole or not one the reaper knows
//	cleanup                             no request comes any more
//	remove <seq> <kind> <ref> <status> <said>  the removal of the object of create <seq>, newest
//	                                    create first: docker rm --force --volumes <ref> or docker
//	                                    network rm <ref>, <ref> being its ID, or its name where
//	                                    the create was unknown
//	version <status> <said>             docker version, once, after the removals
//	verify <seq> present|absent|unverified <status> <said>  docker inspect of that object, absent
//	                                    being an inspect that answered "No such"; unverified when
//	                                    docker version or the inspect failed otherwise
//
// The summary follows, a line for each fact a reader reports, in this order:
//
//	leak <seq> <kind> <name> <ref>      the object is still present: a leak
//	unknown <seq> <kind> <name> <status> <said>  a create that printed no ID, with Docker's answer
//	                                    to the removal of its exact name; no unknown create is clean
//	unverified <seq> <kind> <name> <ref> <status> <said>  Docker answered nothing on whether the
//	                                    object exists
//	done                                the last line; a journal without it is that of a reaper
//	                                    that was killed itself
//
// The reaper exits 0 after done, whatever the summary holds. It uses no sleep, no retry and no
// prefix, label or name filter: it removes and inspects each object by the ID its create printed,
// or by the exact name chosen for it.
const bootDockerReaper = `trap '' PIPE
journal=$1
lock=$journal.lock
err=$journal.stderr
nl='
'
if ! true >>"$lock"; then
	printf 'refused cannot open %s\n' "$lock" >&3
	exit 1
fi
exec 9>>"$lock"
flock --nonblock --exclusive 9
status=$?
if [ "$status" -ne 0 ]; then
	printf 'refused flock --nonblock --exclusive %s exited %s\n' "$lock" "$status" >&3
	exit 1
fi
if ! true >"$journal"; then
	printf 'refused cannot write %s\n' "$journal" >&3
	exit 1
fi
note() {
	printf '%s\n' "$*" >>"$journal"
}
first_line() {
	first=$(head -n 1 "$err" 2>/dev/null | tr -d '[:cntrl:]')
	[ -n "$first" ] || first=$(printf '%s\n' "$1" | head -n 1 | tr -d '[:cntrl:]')
	printf '%s' "$first"
}
run() {
	out=$(docker "$@" </dev/null 2>"$err" 3>&- 9>&-)
	status=$?
	said=$(first_line "$out")
}
seq=0
objects=
if ! printf 'ready\n' 2>/dev/null >&3; then
	note 'answer-failed 0'
else
	while IFS= read -r head; do
		seq=$((seq + 1))
		set --
		whole=
		while IFS= read -r arg; do
			case $arg in
			end) whole=yes; break ;;
			'arg '*) set -- "$@" "${arg#arg }" ;;
			*) break ;;
			esac
		done
		kind=${head%% *}
		ref=${head#* }
		case $head in *' '*) ;; *) whole= ;; esac
		case $ref in '' | *[!A-Za-z0-9_.-]*) whole= ;; esac
		case $kind:$# in network:* | container:* | start:0) ;; *) whole= ;; esac
		if [ -z "$whole" ]; then
			note "broken $seq"
			break
		fi
		note "request $seq $kind $ref"
		case $kind in
		network) run network create "$@" "$ref" ;;
		container) run create --name "$ref" "$@" ;;
		start) run start "$ref" ;;
		esac
		if [ "$kind" = start ]; then
			if [ "$status" -eq 0 ]; then answer=started; else answer="failed $status $said"; fi
		else
			id=${out##*"$nl"}
			[ "$status" -eq 0 ] || id=
			case $id in *[!0-9a-f]*) id= ;; esac
			if [ -n "$id" ]; then
				objects="$seq $kind id $id $ref$nl$objects"
				answer="id $id"
			else
				objects="$seq $kind unknown $ref $ref$nl$objects"
				answer="unknown $status $said"
			fi
		fi
		note "result $seq $answer"
		if ! printf '%s\n' "$answer" 2>/dev/null >&3; then
			note "answer-failed $seq"
			break
		fi
	done
fi
note cleanup
checked=
while read -r s kind state ref name; do
	[ -n "$s" ] || continue
	if [ "$kind" = container ]; then
		run rm --force --volumes "$ref"
	else
		run network rm "$ref"
	fi
	note "remove $s $kind $ref $status $said"
	checked="$checked$s $kind $state $ref $name $status $said$nl"
done <<EOF
$objects
EOF
run version --format '{{.Server.Version}}'
version=$status
version_said=$said
note "version $version $version_said"
leaks=
unknowns=
unverified=
while read -r s kind state ref name removed removed_said; do
	[ -n "$s" ] || continue
	if [ "$version" -ne 0 ]; then
		verdict=unverified
		status=$version
		said=$version_said
	else
		run inspect --type "$kind" "$ref"
		if [ "$status" -eq 0 ]; then
			verdict=present
		else
			case $said in *'No such'*) verdict=absent ;; *) verdict=unverified ;; esac
		fi
	fi
	note "verify $s $verdict $status $said"
	case $verdict in
	present) leaks="${leaks}leak $s $kind $name $ref$nl" ;;
	unverified) unverified="${unverified}unverified $s $kind $name $ref $status $said$nl" ;;
	esac
	[ "$state" != unknown ] || unknowns="${unknowns}unknown $s $kind $name $removed $removed_said$nl"
done <<EOF
$checked
EOF
printf '%s' "$leaks$unknowns$unverified" >>"$journal"
note done
rm -f "$err"
exit 0`

// bootDockerNamePattern is Docker's rule for a container name, which this owner also holds a
// network's name to; bootDockerIDPattern is a Docker ID as the reaper records one.
var (
	bootDockerNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`)
	bootDockerIDPattern   = regexp.MustCompile(`^[0-9a-f]+$`)
)

// bootDockerName is the name of one Docker object of a case: prefix, 128 random bits and more
// from crypto/rand (rand.Text's 26 base32 characters, lower-cased), and role, such as network,
// sidecar-0 or sampler-1. The driver chooses it before the create, so the reaper can remove the
// object by it where the create printed no ID. The random part makes it the name of no other
// object, and its dashes, which lie outside hex, keep it from reading as any object's ID or ID
// prefix. prefix must begin with a letter or digit, and prefix and role must hold only Docker's
// name characters; the owner's creates refuse a name that does not.
func bootDockerName(prefix, role string) string {
	return prefix + "-" + strings.ToLower(rand.Text()) + "-" + role
}

// bootDockerOwner is the driver's side of the reaper (bootDockerReaper). Its methods send one
// request each and wait for the reaper's answer; mu keeps one request in flight.
type bootDockerOwner struct {
	journal string

	mu      sync.Mutex
	reaper  *exec.Cmd
	request io.WriteCloser
	answer  *os.File
	answers *bufio.Reader
	closed  bool
}

// startBootDockerOwner starts the reaper that keeps journal, before the driver's first create, and
// returns once the reaper holds the journal's lock and answered ready. The reaper runs in a
// process group of its own, so a signal to the driver's group (an interrupt at a terminal,
// timeout(1) at its bound) leaves it running. Its standard input is a pipe whose only writer is
// this process, so the kernel closes the pipe when this process ends, however it ends. Its answers
// come on a second pipe, whose write end is its fd 3; this process closes its own copy of that end
// once the reaper has started, and keeps only the read end, so the reaper's answer fails with EPIPE
// once this process is gone. Its standard output and error go nowhere: a reaper that held the
// driver's output would keep go test waiting for it.
func startBootDockerOwner(journal string) (*bootDockerOwner, error) {
	reaper := exec.Command("sh", "-c", bootDockerReaper, "sh", journal)
	reaper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	request, err := reaper.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("make the request pipe of the reaper of %s: %w", journal, err)
	}
	answer, answerEnd, err := os.Pipe()
	if err != nil {
		_ = request.Close()
		return nil, fmt.Errorf("make the answer pipe of the reaper of %s: %w", journal, err)
	}
	reaper.ExtraFiles = []*os.File{answerEnd}
	err = reaper.Start()
	_ = answerEnd.Close()
	if err != nil {
		_ = request.Close()
		_ = answer.Close()
		return nil, fmt.Errorf("start the reaper of %s: %w", journal, err)
	}
	o := &bootDockerOwner{journal: journal, reaper: reaper, request: request, answer: answer, answers: bufio.NewReader(answer)}
	ready, readErr := o.answers.ReadString('\n')
	if ready == "ready\n" {
		return o, nil
	}
	_ = request.Close()
	waitErr := reaper.Wait()
	_ = answer.Close()
	return nil, fmt.Errorf("the reaper of %s did not start: it answered %q (read: %v) and exited (%v)", journal, ready, readErr, waitErr)
}

// createNetwork has the reaper run docker network create args name, and returns the network's ID.
func (o *bootDockerOwner) createNetwork(name string, args ...string) (string, error) {
	return o.create("network", name, args)
}

// createContainer has the reaper run docker create --name name args, args ending with the image
// and its command, and returns the container's ID. The container does not run until start.
func (o *bootDockerOwner) createContainer(name string, args ...string) (string, error) {
	return o.create("container", name, args)
}

// create asks for one create of kind. A create that printed no ID is unknown: an object of that
// name may exist, and the reaper removes it by its name at cleanup.
func (o *bootDockerOwner) create(kind, name string, args []string) (string, error) {
	if !bootDockerNamePattern.MatchString(name) || bootDockerIDPattern.MatchString(name) {
		return "", fmt.Errorf("create %s %q: the name must match %s and hold a character outside hex, so it is no object's ID or ID prefix; nothing was sent", kind, name, bootDockerNamePattern)
	}
	answer, err := o.ask(kind, name, args)
	if err != nil {
		return "", err
	}
	if id, ok := strings.CutPrefix(answer, "id "); ok && bootDockerIDPattern.MatchString(id) {
		return id, nil
	}
	if rest, ok := strings.CutPrefix(answer, "unknown "); ok {
		status, said, _ := strings.Cut(rest, " ")
		return "", fmt.Errorf("the create of %s %s is unknown: docker printed no ID and exited %s: %s; the reaper removes it by its name", kind, name, status, said)
	}
	return "", fmt.Errorf("the reaper answered the create of %s %s with %q", kind, name, answer)
}

// start has the reaper run docker start id, for a container that createContainer created, so a
// start that fails still leaves the reaper the container's ID to remove.
func (o *bootDockerOwner) start(id string) error {
	if !bootDockerIDPattern.MatchString(id) {
		return fmt.Errorf("start %q: not a Docker ID; nothing was sent", id)
	}
	answer, err := o.ask("start", id, nil)
	if err != nil {
		return err
	}
	if answer == "started" {
		return nil
	}
	if rest, ok := strings.CutPrefix(answer, "failed "); ok {
		status, said, _ := strings.Cut(rest, " ")
		return fmt.Errorf("docker start %s exited %s: %s", id, status, said)
	}
	return fmt.Errorf("the reaper answered docker start %s with %q", id, answer)
}

// ask sends the request kind ref with args, and returns the reaper's answer line. It refuses an
// argument the line protocol cannot carry, a newline or a NUL, before it writes anything, so the
// reaper never reads half a request from a live driver.
func (o *bootDockerOwner) ask(kind, ref string, args []string) (string, error) {
	var request strings.Builder
	request.WriteString(kind + " " + ref + "\n")
	for _, arg := range args {
		if strings.ContainsAny(arg, "\n\x00") {
			return "", fmt.Errorf("%s %s: the argument %q holds a newline or a NUL, which the reaper's requests cannot carry; nothing was sent", kind, ref, arg)
		}
		request.WriteString("arg " + arg + "\n")
	}
	request.WriteString("end\n")
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return "", fmt.Errorf("%s %s: the owner of %s is closed; nothing was sent", kind, ref, o.journal)
	}
	if _, err := io.WriteString(o.request, request.String()); err != nil {
		return "", fmt.Errorf("send %s %s to the reaper of %s: %w", kind, ref, o.journal, err)
	}
	answer, err := o.answers.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("the reaper of %s ended before it answered %s %s: %w", o.journal, kind, ref, err)
	}
	return strings.TrimSuffix(answer, "\n"), nil
}

// close closes the request pipe and waits for the reaper to exit, after its removals, its
// verification and the summary it writes into the journal. The journal, not the error, says
// whether an object leaked: the error says only that the reaper itself failed.
func (o *bootDockerOwner) close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return nil
	}
	o.closed = true
	_ = o.request.Close()
	err := o.reaper.Wait()
	_ = o.answer.Close()
	if err != nil {
		return fmt.Errorf("the reaper of %s: %w", o.journal, err)
	}
	return nil
}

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
// invocation's arguments to log. It finds an object by its full ID or its exact name, and answers
// "No such <kind>" with exit 1 where it finds none. A file in state switches a behaviour on:
//
//	hold                  a create, once it has chosen the ID and before the object exists,
//	                      writes "accepted" to the fifo accepted and reads a line from the fifo
//	                      release
//	create-fails          a create fails and creates nothing
//	create-prints-no-id   a create creates its object and prints nothing
//	start-fails           a start fails
//	rm-fails              a removal fails and leaves the object
//	version-fails         docker version fails, as with a daemon that does not answer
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
	echo "Error response from daemon: No such $1: $2" >&2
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
		if f=$(find_object "$4" "$3"); then
			printf '[{"Id":"%s"}]\n' "${f##*/}"
			exit 0
		fi
		echo '[]'
		echo "Error: No such $3: $4" >&2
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
	child.Env = append(os.Environ(),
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
	for i, line := range lines {
		if line == want {
			return i
		}
	}
	c.t.Fatalf("no line %q in:\n%s", want, strings.Join(lines, "\n"))
	return -1
}

// requireClean fails the test unless journal ends with done, names no leak and nothing
// unverified, and no object of the fake exists.
func (c *bootDockerCase) requireClean(journal []string) {
	c.t.Helper()
	if len(journal) == 0 || journal[len(journal)-1] != "done" {
		c.t.Fatalf("the journal does not end with done:\n%s", strings.Join(journal, "\n"))
	}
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
	c.requireClean(journal)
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
	c.requireClean(journal)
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
	c.requireClean(journal)
}

// A create that made its object but printed no ID is unknown too, and the removal of its exact
// name removes the object.
func TestBootDockerOwnerRemovesAnObjectWhoseCreatePrintedNoIDByItsName(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t, "create-prints-no-id")
	c.run("no-id")
	journal := c.journalLines()
	name := c.rest(journal, "request 1 network ")
	c.at(journal, "result 1 unknown 0 ")
	c.at(journal, "remove 1 network "+name+" 0 "+name)
	c.at(journal, "unknown 1 network "+name+" 0 "+name)
	c.at(c.logLines(), "network rm "+name)
	c.requireClean(journal)
}

// An object the driver's normal cleanup already removed counts as removed: the reaper's removal
// finds it gone, its verification finds it absent, and no leak is named.
func TestBootDockerOwnerCountsAnObjectNormalCleanupRemovedAsRemoved(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t)
	c.run("removed")
	journal := c.journalLines()
	id := c.rest(journal, "result 1 id ")
	gone := "Error response from daemon: No such container: " + id
	c.at(journal, "remove 1 container "+id+" 1 "+gone)
	c.at(journal, "verify 1 absent 1 Error: No such container: "+id)
	// The driver's own removal comes first in the fake's log, and the reaper's after it.
	log := c.logLines()
	first := c.at(log, "rm --force --volumes "+id)
	c.at(log[first+1:], "rm --force --volumes "+id)
	c.requireClean(journal)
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
	c.requireClean(journal)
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
	c.requireClean(journal)
}

// A removal Docker refuses leaves the object, and the summary names it as a leak.
func TestBootDockerOwnerNamesAnObjectItCouldNotRemoveAsALeak(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t, "rm-fails")
	c.run("leak")
	journal := c.journalLines()
	name := c.rest(journal, "request 1 container ")
	id := c.rest(journal, "result 1 id ")
	c.at(journal, "remove 1 container "+id+" 1 Error response from daemon: the fake refuses to remove "+id)
	c.at(journal, "verify 1 present 0 [{\"Id\":\""+id+"\"}]")
	c.at(journal, "leak 1 container "+name+" "+id)
	if journal[len(journal)-1] != "done" {
		t.Fatalf("the journal does not end with done:\n%s", strings.Join(journal, "\n"))
	}
	if objects := c.objects(); len(objects) != 1 || objects[0] != id+": container "+name {
		t.Fatalf("want the one container the fake would not remove, found %v", objects)
	}
}

// A Docker that does not answer docker version after the removals leaves every entry unverified,
// with Docker's answer.
func TestBootDockerOwnerMarksEachEntryUnverifiedWhenDockerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	c := newBootDockerCase(t, "version-fails")
	c.run("unverified")
	journal := c.journalLines()
	name := c.rest(journal, "request 1 network ")
	id := c.rest(journal, "result 1 id ")
	refused := "1 Cannot connect to the Docker daemon at unix:///fake/docker.sock. Is the docker daemon running?"
	c.at(journal, "remove 1 network "+id+" 0 "+id)
	c.at(journal, "version "+refused)
	c.at(journal, "verify 1 unverified "+refused)
	c.at(journal, "unverified 1 network "+name+" "+id+" "+refused)
	if journal[len(journal)-1] != "done" {
		t.Fatalf("the journal does not end with done:\n%s", strings.Join(journal, "\n"))
	}
	for _, line := range journal {
		if strings.HasPrefix(line, "leak ") {
			t.Fatalf("the journal names a leak it could not verify: %q", line)
		}
	}
}

// Each name holds 26 random base32 characters, 130 bits, between its prefix and its role, and is a
// name Docker takes.
func TestBootDockerNameHoldsRandomBitsAndLettersOutsideHex(t *testing.T) {
	t.Parallel()
	random := regexp.MustCompile(`^k9-boot-([a-z2-7]{26})-sidecar-0$`)
	seen := map[string]bool{}
	for range 64 {
		name := bootDockerName("k9-boot", "sidecar-0")
		match := random.FindStringSubmatch(name)
		if match == nil || !bootDockerNamePattern.MatchString(name) || bootDockerIDPattern.MatchString(name) {
			t.Fatalf("the name %q is not the prefix, 26 lower-case base32 characters and the role, or Docker would refuse it", name)
		}
		if seen[match[1]] {
			t.Fatalf("the random part %s came twice", match[1])
		}
		seen[match[1]] = true
	}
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
	sampler := []string{"--cpus", "0.25", "--memory", "64m", "busybox:fake", "sleep", "infinity"}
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
		id, err := owner.createContainer(bootDockerName(prefix, "sidecar-0"), sampler...)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("docker", "rm", "--force", "--volumes", id).CombinedOutput(); err != nil {
			t.Fatalf("docker rm %s: %v: %s", id, err, out)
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
	case "unverified":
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
