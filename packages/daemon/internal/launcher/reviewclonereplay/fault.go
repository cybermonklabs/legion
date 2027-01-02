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

	"github.com/cybermonklabs/legion/packages/envoy/programfile"
)

var plantedCommand = []string{"sleep", "600"}

const childScript = `echo $$ >"$1"; exec /bin/sleep 1800`

const (
	faultRealGit = "real-git"
	faultFirst   = "first-fetch"
	faultChild   = "child-pid"
	faultHold    = "hold"
	faultReached = "reached"
	faultRelease = "release"
	faultFailure = "reviewclonereplay as git: the forced failure fails the provision's first fetch"
)

type faultRecord struct {
	FirstFetch bool   `json:"first_fetch"`
	ChildPID   string `json:"child_pid"`
	Held       bool   `json:"held"`
	Reached    bool   `json:"reached"`
	Released   bool   `json:"released"`
}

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

type plantedProcess struct {
	cmd    *exec.Cmd
	done   chan struct{}
	stderr *os.File
	record plantRecord
}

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
