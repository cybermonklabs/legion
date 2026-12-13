package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/programfile"
)

// plantedCommand is what the planted process runs once nsenter has joined role-init's user
// namespace, and childScript the forced failure's child, run as `sh -c childScript sh <pid file>`,
// which writes its own pid first. Their sleeps differ, so a record tells the two apart by command.
var plantedCommand = []string{"sleep", "600"}

const childScript = `echo $$ >"$1"; exec /bin/sleep 1800`

// The files of a forced failure's directory (layOutFault): bin/git, the copy of this program that
// stands first on role-init's PATH; the path of the image's git it hands each call to; the marker
// of the provision's first fetch; the pid the child writes; and, for the planted launch, the hold
// the harness sets, the marker the git writes once it holds the first fetch, and the release the
// harness writes once the planted process stands in role-init's user namespace. faultFailure is the
// line the git prints when it fails the fetch.
const (
	faultRealGit = "real-git"
	faultFirst   = "first-fetch"
	faultChild   = "child-pid"
	faultHold    = "hold"
	faultReached = "reached"
	faultRelease = "release"
	faultFailure = "reviewclonereplay as git: the forced failure fails the provision's first fetch"
)

// faultRecord is what a forced failure's git left: whether it met the provision's first fetch, the
// pid its child wrote (in role-init's PID namespace), and, for the planted launch, whether the
// harness set the hold, the git held the fetch and the harness released it.
type faultRecord struct {
	FirstFetch bool   `json:"first_fetch"`
	ChildPID   string `json:"child_pid"`
	Held       bool   `json:"held"`
	Reached    bool   `json:"reached"`
	Released   bool   `json:"released"`
}

// layOutFault makes a forced failure's directory: this program copied to bin/git, the image's git
// it hands each call to, and, for the planted launch, the hold.
func layOutFault(dir, self, git string, hold bool) error {
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	body, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	if err := programfile.Write(filepath.Join(bin, "git"), os.O_TRUNC, 0o755, bytes.NewReader(body)); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, faultRealGit), []byte(git+"\n"), 0o644); err != nil {
		return err
	}
	if hold {
		return os.WriteFile(filepath.Join(dir, faultHold), nil, 0o644)
	}
	return nil
}

func readFault(dir string) *faultRecord {
	child, _ := os.ReadFile(filepath.Join(dir, faultChild))
	return &faultRecord{
		FirstFetch: exists(filepath.Join(dir, faultFirst)),
		ChildPID:   strings.TrimSpace(string(child)),
		Held:       exists(filepath.Join(dir, faultHold)),
		Reached:    exists(filepath.Join(dir, faultReached)),
		Released:   exists(filepath.Join(dir, faultRelease)),
	}
}

// plantedProcess is the process the planted launch starts in role-init's user namespace, and the
// end of the harness's wait for it.
type plantedProcess struct {
	cmd    *exec.Cmd
	done   chan struct{}
	stderr *os.File
	record plantRecord
}

// plant waits for the forced failure's git to hold the provision's first fetch, then starts one
// process in role-init's user namespace alone, keeping the container's PID namespace, which
// role-init's kill(-1) does not reach: `nsenter --user=/proc/<role-init>/ns/user
// --preserve-credentials sleep 600`. It releases the fetch once that process stands in role's
// namespace, or once it gives up, so the provision then fails with the process running. ended is
// role-init's end.
func plant(fault string, roleInit int, role nsID, ended <-chan struct{}) *plantedProcess {
	p := &plantedProcess{}
	defer func() { _ = os.WriteFile(filepath.Join(fault, faultRelease), nil, 0o644) }()
	timeout := time.After(plantWait)
	for !exists(filepath.Join(fault, faultReached)) {
		select {
		case <-ended:
			p.record.Error = "role-init ended before its provision's first fetch"
			return p
		case <-timeout:
			p.record.Error = fmt.Sprintf("the provision reached no first fetch within %s", plantWait)
			return p
		case <-time.After(10 * time.Millisecond):
		}
	}
	p.record.Reached = true
	nsenter, err := exec.LookPath("nsenter")
	if err != nil {
		p.record.Error = err.Error()
		return p
	}
	p.record.Argv = append([]string{nsenter, "--user=/proc/" + strconv.Itoa(roleInit) + "/ns/user", "--preserve-credentials"}, plantedCommand...)
	if p.stderr, err = os.Create(filepath.Join(fault, "planted.stderr")); err != nil {
		p.record.Error = err.Error()
		return p
	}
	cmd := exec.Command(p.record.Argv[0], p.record.Argv[1:]...)
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		p.record.Error = fmt.Sprintf("start nsenter: %v", err)
		return p
	}
	p.cmd, p.done, p.record.Started = cmd, make(chan struct{}), true
	go func() { _ = cmd.Wait(); close(p.done) }()
	link := "/proc/" + strconv.Itoa(cmd.Process.Pid) + "/ns/user"
	until := time.After(joinWait)
	for {
		if id, err := nsOfPath(link); err == nil && id == role {
			p.record.Joined = true
			return p
		}
		select {
		case <-p.done:
			said, _ := os.ReadFile(p.stderr.Name())
			p.record.Error = fmt.Sprintf("nsenter ended before it stood in role-init's user namespace: %s", strings.TrimSpace(string(said)))
			return p
		case <-until:
			p.record.Error = fmt.Sprintf("the planted process did not stand in role-init's user namespace within %s", joinWait)
			return p
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// end reaps the planted process once the rule's kill has ended it. Where the rule did not find it,
// the harness ends it by the pid it kept, and says so: the launch's checks fail then, since the
// rule did not report it.
func (p *plantedProcess) end() {
	if p.cmd != nil {
		select {
		case <-p.done:
		case <-time.After(settleWait):
			p.record.KilledByKeptPID = true
			_ = p.cmd.Process.Kill()
			<-p.done
		}
	}
	if p.stderr != nil {
		_ = p.stderr.Close()
	}
}

// faultGit is this program run as the forced failure's git (the package comment): it hands every
// call to the image's git by exec, so the git runs as this process with its arguments, streams and
// environment, but the provision's first fetch, the call that first makes faultFirst. There it
// starts its child (startChild); where the harness set the hold, it says it reached the fetch and
// waits for the harness's release; and it fails the fetch, printing faultFailure. Its own failures
// exit 2 with a line that names them.
func faultGit() {
	refuse := func(what string, err error) {
		fmt.Fprintf(os.Stderr, "reviewclonereplay as git: %s: %v\n", what, err)
		os.Exit(2)
	}
	self, err := os.Executable()
	if err != nil {
		refuse("find this program", err)
	}
	dir := filepath.Dir(filepath.Dir(self))
	recorded, err := os.ReadFile(filepath.Join(dir, faultRealGit))
	if err != nil {
		refuse("read the image's git", err)
	}
	git := strings.TrimSpace(string(recorded))
	if slices.Contains(os.Args[1:], "fetch") {
		first, err := os.OpenFile(filepath.Join(dir, faultFirst), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		switch {
		case errors.Is(err, fs.ErrExist):
		case err != nil:
			refuse("record the provision's first fetch", err)
		default:
			_ = first.Close()
			if err := startChild(filepath.Join(dir, faultChild)); err != nil {
				refuse("start its child", err)
			}
			if exists(filepath.Join(dir, faultHold)) {
				_ = os.WriteFile(filepath.Join(dir, faultReached), nil, 0o644)
				for until := time.Now().Add(holdWait); !exists(filepath.Join(dir, faultRelease)) && time.Now().Before(until); {
					time.Sleep(10 * time.Millisecond)
				}
			}
			fmt.Fprintln(os.Stderr, faultFailure)
			os.Exit(1)
		}
	}
	err = syscall.Exec(git, append([]string{git}, os.Args[1:]...), os.Environ())
	refuse("run "+git, err)
}

// startChild starts the forced failure's child (childScript) in a session of its own, beyond every
// process group the provision's runner ends, in /, with /dev/null for its standard streams, so it
// holds none of the pipes the runner reads this process through, and answers once the child has
// written its pid in pidFile.
func startChild(pidFile string) error {
	child := exec.Command("/bin/sh", "-c", childScript, "sh", pidFile)
	child.Dir = "/"
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		return err
	}
	until := time.Now().Add(childWait)
	for {
		if written, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(written), "\n") {
			return nil
		}
		if time.Now().After(until) {
			return fmt.Errorf("it wrote no pid in %s within %s", pidFile, childWait)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
