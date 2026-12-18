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
// This file has no build tag, so the ordinary test build compiles it beside its tests
// (broker_boot_recovery_docker_owner_test.go), which drive it against a fake docker that keeps
// state, and the e2e build compiles it beside the driver that uses it. broker-boot-recovery.sh
// copies this file, and not those tests, into the base's tree.

import (
	"bufio"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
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
// fd 9. Docker's standard output goes to <journal>.stdout and its standard error to
// <journal>.stderr; the reaper reads <said> and an inspect's verdict from them, and removes both
// after its done line. A request that ends before its "end" line, has a header of another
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
//	                                    being the inspect of a container that answered "No such",
//	                                    or Docker 28.0.4's whole answer for a network missing by
//	                                    the ID its create printed: status 1, standard output "[]"
//	                                    and standard error "Error response from daemon: network
//	                                    <ID> not found", each compared byte for byte (cmp) with at
//	                                    most one newline after it; "No such" proves no network
//	                                    absent; unverified when docker version or the inspect
//	                                    failed otherwise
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
outf=$journal.stdout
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
holds() {
	printf '%s\n' "$2" | cmp -s - "$1" || printf '%s' "$2" | cmp -s - "$1"
}
run() {
	docker "$@" </dev/null >"$outf" 2>"$err" 3>&- 9>&-
	status=$?
	out=$(cat "$outf")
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
			case $kind:$said in container:*'No such'*) verdict=absent ;; *) verdict=unverified ;; esac
			if [ "$kind" = network ] && [ "$state" != unknown ] && [ "$status" -eq 1 ] &&
				holds "$err" "Error response from daemon: network $ref not found" && holds "$outf" '[]'; then
				verdict=absent
			fi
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
note 'done'
rm -f "$err" "$outf"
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
