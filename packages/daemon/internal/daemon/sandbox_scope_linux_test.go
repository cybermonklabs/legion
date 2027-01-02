package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestSandboxReleaseWaitsForTheLaunchersSurvivingDescendant(t *testing.T) {
	if address := os.Getenv("LEGION_TEST_SCOPE_LAUNCHER"); address != "" {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _, _ = io.Copy(io.Discard, os.Stdin); cancel() }()
		private := t.TempDir()
		err := launcher.Run(ctx, launcher.Config{Connect: address, Token: os.Getenv("TEST_KEY"), Sandbox: os.Getenv("TEST_POD"),
			Role: string(claim.RoleImplementer), PodUID: os.Getenv("TEST_UID"), PrivateDir: private, StateHome: private,
			GHDir: t.TempDir(), Stdout: os.Stdout, Stderr: os.Stderr, StopGrace: 100 * time.Millisecond, ReapOrphans: true})
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		return
	}
	t.Parallel()
	ctx := t.Context()
	p, pods, cluster, address, worker := sandboxWorkerLaunch(t)
	dir := filepath.Dir(worker)
	script := fmt.Sprintf(`#!/bin/sh
cd %q || exit 1
(while test -d "$PWD"; do echo x >> writes; /bin/sleep 0.02; done) </dev/null >/dev/null 2>&1 &
echo $! > descendant
while ! test -f exit; do /bin/sleep 0.02; done
exit 23
`, dir)
	if err := os.WriteFile(worker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := &syncBuffer{}
	cmd := exec.Command(exe, "-test.run=^"+t.Name()+"$")
	cmd.Stdout, cmd.Stderr = log, log
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	cluster.onPodReady = func(name, uid string, roles map[string]string) {
		if key := roles[string(claim.RoleImplementer)]; key != "" {
			cmd.Env = []string{replyOrderCopy + "=1", "HOME=" + dir, "PATH=" + os.Getenv("PATH"),
				"LEGION_TEST_SCOPE_LAUNCHER=" + address, "TEST_POD=" + name, "TEST_UID=" + uid, "TEST_KEY=" + key}
			started <- cmd.Start()
		}
	}
	cluster.run(t)
	t.Cleanup(func() {
		_ = in.Close()
		if cmd.Process != nil {
			if err := cmd.Wait(); err != nil {
				t.Errorf("launcher exit: %v", err)
			}
		}
		if t.Failed() {
			t.Logf("launcher output:\n%s\nworkflow log:\n%s", log.String(), p.logs.String())
		}
	})
	p.deliverSettled()
	if err := testwait.Receive(t, "the launcher to start", started); err != nil {
		t.Fatal(err)
	}
	row := p.launch()
	if row.ProcessLocator == nil || row.ProcessLocator.Sandbox == nil {
		t.Fatalf("worker has no recorded process: %+v", row)
	}
	loc := *row.ProcessLocator
	writes := func() int64 {
		info, err := os.Stat(filepath.Join(dir, "writes"))
		if err != nil {
			return 0
		}
		return info.Size()
	}
	testwait.Eventually(t, "the descendant to write", func() bool {
		data, err := os.ReadFile(filepath.Join(dir, "descendant"))
		return err == nil && len(data) != 0 && writes() > 0
	})
	data, err := os.ReadFile(filepath.Join(dir, "descendant"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		t.Fatalf("descendant pid %q: %v", data, err)
	}
	var open unix.Rlimit
	if err := unix.Prlimit(cmd.Process.Pid, unix.RLIMIT_NOFILE, nil, &open); err != nil {
		t.Fatal(err)
	}
	if err := unix.Prlimit(cmd.Process.Pid, unix.RLIMIT_NOFILE, &unix.Rlimit{Max: open.Max}, nil); err != nil {
		t.Fatal(err)
	}
	restore := sync.OnceFunc(func() {
		if err := unix.Prlimit(cmd.Process.Pid, unix.RLIMIT_NOFILE, &open, nil); err != nil {
			t.Errorf("restore the launcher's ability to enumerate descendants: %v", err)
		}
	})
	defer restore()
	if err := os.WriteFile(filepath.Join(dir, "exit"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launcher to report the child's exit before its sweep succeeds", func() bool {
		obs, err := pods.Probe(ctx, loc)
		return err == nil && obs.Kind == runtime.Gone && strings.Contains(obs.Detail, "code 23")
	})
	before := writes()
	if ended, err := pods.TaskScopeEnd(ctx, loc, row.ProcessGeneration); err != nil || ended {
		t.Fatalf("child exit proved closure with a live descendant: %t, %v", ended, err)
	}
	if err := pods.Stop(ctx, loc); err == nil {
		t.Error("Stop succeeded with a live descendant")
	}
	known := runtime.Known{Claim: loc.Claim, Locator: &loc}
	if err := pods.Release(ctx, known); err == nil {
		t.Error("Release succeeded with a live descendant")
	}
	testwait.Eventually(t, "the descendant still writing after the refused stop and release", func() bool { return writes() > before })
	restore()
	testwait.Eventually(t, "the exact generation's final scope proof", func() bool {
		ended, err := pods.TaskScopeEnd(ctx, loc, row.ProcessGeneration)
		return ended && err == nil
	})
	if err := unix.Kill(pid, 0); !errors.Is(err, unix.ESRCH) {
		t.Fatalf("descendant %d after scope proof: %v", pid, err)
	}
	if err := pods.Release(ctx, known); err != nil {
		t.Fatal(err)
	}
	cluster.requireServed(t)
}
