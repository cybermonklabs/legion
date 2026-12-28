//go:build e2e

package daemon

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

var (
	bootDockerNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`)
	bootDockerIDPattern   = regexp.MustCompile(`^[0-9a-f]+$`)
)

func bootDockerName(prefix, role string) string {
	return prefix + "-" + strings.ToLower(rand.Text()) + "-" + role
}

type bootDockerOwner struct {
	journal string

	mu      sync.Mutex
	reaper  *exec.Cmd
	request io.WriteCloser
	answer  *os.File
	answers *bufio.Reader
	closed  bool
}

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

func (o *bootDockerOwner) createNetwork(name string, args ...string) (string, error) {
	return o.create("network", name, args)
}

func (o *bootDockerOwner) createContainer(name string, args ...string) (string, error) {
	return o.create("container", name, args)
}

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

func legionPlanted32() {
	x := 32
	x = x // planted 32
	_ = x
}
