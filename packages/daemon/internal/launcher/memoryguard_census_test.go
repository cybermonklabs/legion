package launcher

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/memoryguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type stillClock struct{ at time.Time }

func (c stillClock) Now() time.Time                     { return c.at }
func (stillClock) After(time.Duration) <-chan time.Time { return nil }

func TestAnIssuePodsLauncherRunsTheProcessCensusBesideItsGuard(t *testing.T) {
	t.Parallel()
	t.Run("an issue pod", func(t *testing.T) { issuePodCensus(t, guardSelf, guardSelf, 760) })
	t.Run("an issue pod whose launcher is the test process, as it ships", func(t *testing.T) {
		issuePodCensus(t, os.Getpid(), 0, guardSelf+1)
	})
	t.Run("the controller's pod", func(t *testing.T) {
		pod := controllerTree(t, nil)
		rig := useGuardPod(t, pod, nil)
		withLauncher(t, func(launcher *Config) {
			launcher.newCensus = func(memoryguard.CensusConfig) *memoryguard.Census {
				t.Error("the controller pod's launcher built a process census")
				return memoryguard.NewCensus(memoryguard.CensusConfig{Proc: pod.proc})
			}
		})
		m, _ := controllerManager()
		serveControllerGuard(t, m, &pidGuard{})
		rig.started()
		if m.memoryGuard == nil {
			t.Fatal("the controller's manager holds no guard")
		}
	})
}

func issuePodCensus(t *testing.T, launcher, self, first int) {
	t.Helper()
	exe := launcherExe(t)
	const omp = "/opt/omp/bin/omp"
	roleInit, shim, agent, broker, mux, gopls, goList, goVet, command, commandChild := first, first+1, first+2, first+3, first+4, first+5, first+6, first+7, first+8, first+9
	pod := newGuardPod(t)
	pod.add(guardProcess{pid: launcher, exe: exe, args: []string{"legion", "launcher"}, anon: 50 * guardMiB})
	pod.add(
		guardProcess{pid: roleInit, ppid: launcher, exe: exe, args: []string{"legion", "launcher", "role-init", "--role", "tester"}, ns: testerNamespace},
		guardProcess{pid: shim, ppid: roleInit, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}, ns: testerNamespace},
		guardProcess{pid: agent, ppid: shim, exe: omp, args: []string{omp, "--extension", "/opt/legion/pi-envoy"}, ns: testerNamespace, anon: 2 * guardGiB},
		guardProcess{pid: broker, ppid: agent, exe: omp, args: []string{omp, "__omp_worker_daemon_broker"}, ns: testerNamespace},
		guardProcess{pid: mux, ppid: broker, exe: omp, args: []string{omp, "__omp_worker_lsp_mux"}, ns: testerNamespace},
		guardProcess{pid: gopls, ppid: mux, exe: "/usr/local/bin/gopls", args: []string{"/usr/local/bin/gopls", "serve"}, ns: testerNamespace},
		guardProcess{pid: goList, ppid: gopls, exe: "/usr/local/go/bin/go", args: []string{"go", "list", "./..."}, ns: testerNamespace},
		guardProcess{pid: goVet, ppid: gopls, exe: "/usr/local/go/bin/go", args: []string{"go", "vet", "./..."}, ns: testerNamespace},
		guardProcess{pid: command, ppid: agent, exe: "/usr/bin/bash", args: []string{"bash", "-c", "make"}, ns: testerNamespace},
		guardProcess{pid: commandChild, ppid: command, exe: "/usr/bin/make", args: []string{"make"}, ns: testerNamespace},
	)
	rig := useGuardPod(t, pod, nil)
	at := time.Date(2026, 12, 19, 23, 13, 0, 0, time.UTC)
	built := 0
	withLauncher(t, func(launcher *Config) {
		launcher.newCensus = func(cfg memoryguard.CensusConfig) *memoryguard.Census {
			built++
			cfg.Proc, cfg.Clock = pod.proc, stillClock{at: at}
			return memoryguard.NewCensus(cfg)
		}
	})
	stderr := &lockedBuffer{}
	log := &roleLog{stderr: stderr}
	_, own := log.writers("tester")
	tester := &manager{role: "tester", log: log, stderr: own, child: &child{pid: roleInit}}
	ctx, cancel := context.WithCancel(context.Background())
	done := serveMemoryGuard(ctx, launcherFor(t, Config{RolesDir: t.TempDir(), selfPID: self}), []*manager{tester}, &pidGuard{})
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the memory guard's and the census's return after their context ended", done)
	})
	rig.started()
	if built != 1 {
		t.Fatalf("the issue pod's launcher built %d censuses, want one", built)
	}
	want := []string{
		`launcher: memory guard: census window=2026-12-19T23:00:00Z at=2026-12-19T23:13:00Z role=- no_role=yes count=1 largest_tree=0 previous_count=- previous_largest_tree=- elapsed=0s hour_max_elapsed=0s dropped=0 root_pid=0 root=""`,
		fmt.Sprintf(`launcher: memory guard: census window=2026-12-19T23:00:00Z at=2026-12-19T23:13:00Z role=tester no_role=no count=10 largest_tree=3 previous_count=- previous_largest_tree=- elapsed=0s hour_max_elapsed=0s dropped=0 root_pid=%d root="gopls"`, gopls),
	}
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return len(guardLines(stderr, "census ")) >= len(want) }) {
		t.Fatalf("the census wrote the lines %q, want %q; the launcher's log:\n%s", guardLines(stderr, "census "), want, stderr.String())
	}
	if got := guardLines(stderr, "census "); !slices.Equal(got, want) {
		t.Fatalf("the census wrote the lines\n%q\nwant\n%q", got, want)
	}
	if kills := rig.signal.kills(); len(kills) != 0 {
		t.Fatalf("the guard and the census ended %v at a reading below the band, want nothing; the guard's log:\n%s", kills, rig.log())
	}
}
