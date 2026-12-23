package launcher

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"
)

const warmUpAgentExe = "/usr/local/bin/omp"

type warmUpRole struct {
	role              string
	ns                string
	init, shim, agent int
}

func (r warmUpRole) write(pod *guardPod, exe string, agentAnon uint64) {
	pod.t.Helper()
	pod.add(
		guardProcess{pid: r.init, ppid: os.Getpid(), exe: exe, args: []string{"legion", "launcher", "role-init", "--role", r.role}, ns: r.ns},
		guardProcess{pid: r.shim, ppid: r.init, exe: exe, args: []string{"legion", "worker-shim", "--connect", "tcp://daemon"}, ns: r.ns},
		guardProcess{pid: r.agent, ppid: r.shim, exe: warmUpAgentExe, args: []string{"omp", "--mode", "rpc"}, ns: r.ns, anon: agentAnon},
	)
}

func (r warmUpRole) warmUp(pid int, anon uint64) guardProcess {
	const node = "/opt/codegraph/node"
	return guardProcess{pid: pid, ppid: r.shim, exe: node, ns: r.ns, anon: anon,
		args: []string{node, "--liftoff-only", "--disable-warning=ExperimentalWarning", "/opt/codegraph/lib/dist/bin/codegraph.js", "index"}}
}

func (r warmUpRole) git(pid, ppid int, anon uint64) guardProcess {
	return guardProcess{pid: pid, ppid: ppid, exe: "/usr/bin/git", args: []string{"git", "ls-files", "-z"}, ns: r.ns, anon: anon}
}

func (r warmUpRole) command(pid int, anon uint64) guardProcess {
	return guardProcess{pid: pid, ppid: r.agent, exe: "/usr/local/bin/bun", args: []string{"bun", "/opt/legion/dispatch.js", "read"}, ns: r.ns, anon: anon}
}

func serveIssuePodGuard(t *testing.T, pod *guardPod, roles ...warmUpRole) (*guardRig, []*manager) {
	t.Helper()
	rig := useGuardPod(t, pod, nil)
	log := &roleLog{stderr: &lockedBuffer{}}
	managers := make([]*manager, len(roles))
	for i, r := range roles {
		_, own := log.writers(r.role)
		managers[i] = &manager{role: r.role, log: log, stderr: own, child: &child{pid: r.init, agent: warmUpAgentExe}}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := serveMemoryGuard(ctx, Config{RolesDir: t.TempDir()}, managers, &pidGuard{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(cleanupBound(t)):
			t.Error("the memory guard did not return after its context ended")
		}
	})
	rig.started()
	return rig, managers
}

func readAt(rig *guardRig, reading uint64) {
	rig.t.Helper()
	rig.pod.setAnon(reading)
	rig.tick()
}

func queuedReports(managers []*manager) map[string][]int {
	queued := map[string][]int{}
	for _, m := range managers {
		for _, report := range waitingReports(m) {
			queued[m.role] = append(queued[m.role], report.PID)
		}
	}
	return queued
}

func requireNoReportOf(t *testing.T, managers []*manager, pids ...int) {
	t.Helper()
	queued := queuedReports(managers)
	for role, reported := range queued {
		for _, pid := range reported {
			if slices.Contains(pids, pid) {
				t.Fatalf("queued report pids by role: %v; role %s has warm-up pid %d, want no report for any of %v",
					queued, role, pid, pids)
			}
		}
	}
}

func requireKills(t *testing.T, rig *guardRig, what string, want ...int) {
	t.Helper()
	if got := rig.signal.kills(); !slices.Equal(got, want) {
		t.Errorf("%s the guard signalled %v, want %v; its log:\n%s", what, got, want, rig.log())
	}
}

// A steady warm-up must end before short commands that start as the reading reaches the mark.
// Two band readings make the warm-up old to the stay. A command starts before the band's last
// reading and two more start after it. At the mark, below the urgent share, the warm-up and its
// git must receive the first two signals in that reading.
//
//nolint:paralleltest // it writes the package variable containerInit (useContainerInit), which every launcher reads to tell whether it is the container's first process.
func TestIssuePodMemoryGuardEndsTheCodeGraphWarmUpBeforeNewCommands(t *testing.T) {
	exe := launcherExe(t)
	architect := warmUpRole{role: "architect", ns: testerNamespace, init: 1000, shim: 1001, agent: 1002}
	const warmUp, warmUpGit = 1003, 1004
	commands := []int{1010, 1011, 1012}
	pod := newGuardPod(t)
	pod.addLauncher(exe, 50*guardMiB)
	architect.write(pod, exe, 1800*guardMiB)
	pod.add(architect.warmUp(warmUp, 900*guardMiB), architect.git(warmUpGit, warmUp, 60*guardMiB))
	pod.setAnon(2800 * guardMiB)
	rig, _ := serveIssuePodGuard(t, pod, architect)
	pod.add(architect.command(commands[0], 90*guardMiB))
	readAt(rig, 2900*guardMiB)
	requireKills(t, rig, "in the band,")
	pod.add(architect.command(commands[1], 86*guardMiB), architect.command(commands[2], 91*guardMiB))
	readAt(rig, 3100*guardMiB)

	kills := rig.signal.kills()
	if len(kills) == 0 || kills[0] != warmUp {
		first := "no process"
		if len(kills) > 0 {
			first = fmt.Sprintf("pid %d", kills[0])
			if slices.Contains(commands, kills[0]) {
				first += ", a command the agent started"
			}
		}
		t.Fatalf("at the reading at the mark the guard's first signal is %s, want the warm-up %d, then its git %d at the same reading, and no command %v; it signalled %v; its log:\n%s",
			first, warmUp, warmUpGit, commands, kills, rig.log())
	}
	requireKills(t, rig, "at the reading at the mark", warmUp, warmUpGit)
	readAt(rig, 2300*guardMiB)
	requireKills(t, rig, "once the warm-up's end has taken the pod below the band,", warmUp, warmUpGit)
}

// No role's manager queues a report of the end of a process of a CodeGraph warm-up set, whatever
// rule ended it, so the daemon tells no role of an end it did not cause; the guard still signals
// each one, and a command's end beside it is reported as before.
//
//nolint:paralleltest // it writes the package variable containerInit (useContainerInit), which every launcher reads to tell whether it is the container's first process.
func TestIssuePodMemoryGuardSuppressesWarmUpReports(t *testing.T) {
	exe := launcherExe(t)

	t.Run("warm-up", func(t *testing.T) {
		tester := warmUpRole{role: "tester", ns: testerNamespace, init: 1100, shim: 1101, agent: 1102}
		const warmUp, warmUpGit = 1103, 1104
		pod := newGuardPod(t)
		pod.addLauncher(exe, 50*guardMiB)
		tester.write(pod, exe, 1500*guardMiB)
		pod.add(tester.warmUp(warmUp, 1500*guardMiB), tester.git(warmUpGit, warmUp, 500*guardMiB))
		pod.setAnon(2800 * guardMiB)
		rig, managers := serveIssuePodGuard(t, pod, tester)
		readAt(rig, 2900*guardMiB)
		readAt(rig, 3300*guardMiB)
		if kills := rig.signal.kills(); len(kills) == 0 || kills[0] != warmUp {
			t.Fatalf("at the reading at the mark the guard signalled %v, want the warm-up %d first; its log:\n%s", kills, warmUp, rig.log())
		}
		requireNoReportOf(t, managers, warmUp, warmUpGit)
		requireKills(t, rig, "at the reading at the mark,", warmUp, warmUpGit)
	})

	t.Run("urgent second set", func(t *testing.T) {
		tester := warmUpRole{role: "tester", ns: testerNamespace, init: 1200, shim: 1201, agent: 1202}
		reviewer := warmUpRole{role: "reviewer", ns: reviewerNamespace, init: 1210, shim: 1211, agent: 1212}
		const testerWarmUp, testerGit, reviewerWarmUp, reviewerGit = 1203, 1204, 1213, 1214
		pod := newGuardPod(t)
		pod.addLauncher(exe, 50*guardMiB)
		tester.write(pod, exe, 1200*guardMiB)
		reviewer.write(pod, exe, 600*guardMiB)
		pod.add(tester.warmUp(testerWarmUp, 800*guardMiB), tester.git(testerGit, testerWarmUp, 300*guardMiB),
			reviewer.warmUp(reviewerWarmUp, 300*guardMiB), reviewer.git(reviewerGit, reviewerWarmUp, 150*guardMiB))
		pod.setAnon(2800 * guardMiB)
		rig, managers := serveIssuePodGuard(t, pod, tester, reviewer)
		pod.add(reviewer.git(reviewerGit, reviewerWarmUp, 170*guardMiB))
		readAt(rig, 2900*guardMiB)
		pod.add(reviewer.git(reviewerGit, reviewerWarmUp, 190*guardMiB))
		readAt(rig, 3700*guardMiB)
		requireKills(t, rig, "at the reading at the urgent share", testerWarmUp, testerGit, reviewerGit)
		requireNoReportOf(t, managers, testerWarmUp, testerGit, reviewerWarmUp, reviewerGit)
	})

	t.Run("below-floor ordinary selection", func(t *testing.T) {
		tester := warmUpRole{role: "tester", ns: testerNamespace, init: 1300, shim: 1301, agent: 1302}
		const warmUp, command = 1303, 1310
		pod := newGuardPod(t)
		pod.addLauncher(exe, 50*guardMiB)
		tester.write(pod, exe, 2000*guardMiB)
		pod.add(tester.warmUp(warmUp, 300*guardMiB), tester.command(command, 200*guardMiB))
		pod.setAnon(2800 * guardMiB)
		rig, managers := serveIssuePodGuard(t, pod, tester)
		readAt(rig, 2900*guardMiB)
		readAt(rig, 3100*guardMiB)
		requireKills(t, rig, "at the reading at the mark", warmUp)
		requireNoReportOf(t, managers, warmUp)
	})

	t.Run("unmarked command beside", func(t *testing.T) {
		tester := warmUpRole{role: "tester", ns: testerNamespace, init: 1400, shim: 1401, agent: 1402}
		const warmUp, command = 1403, 1410
		pod := newGuardPod(t)
		pod.addLauncher(exe, 50*guardMiB)
		tester.write(pod, exe, 1500*guardMiB)
		pod.add(tester.warmUp(warmUp, 700*guardMiB), tester.command(command, 200*guardMiB))
		pod.setAnon(2800 * guardMiB)
		rig, managers := serveIssuePodGuard(t, pod, tester)
		pod.add(tester.command(command, 220*guardMiB))
		readAt(rig, 2900*guardMiB)
		pod.add(tester.command(command, 240*guardMiB))
		readAt(rig, 3700*guardMiB)
		requireKills(t, rig, "at the reading at the urgent share", warmUp, command)
		if queued := queuedReports(managers); !slices.Equal(queued["tester"], []int{command}) || len(queued) != 1 {
			t.Errorf("the managers hold the reports of %v, by role, want the tester's of its command %d alone and none of the warm-up %d", queued, command, warmUp)
		}
	})

	t.Run("outlives its warm-up", func(t *testing.T) {
		tester := warmUpRole{role: "tester", ns: testerNamespace, init: 1500, shim: 1501, agent: 1502}
		const warmUp, warmUpGit, grower, command = 1503, 1504, 1510, 1511
		pod := newGuardPod(t)
		pod.addLauncher(exe, 50*guardMiB)
		tester.write(pod, exe, 1500*guardMiB)
		git := tester.git(warmUpGit, warmUp, 250*guardMiB)
		pod.add(tester.warmUp(warmUp, 100*guardMiB), git, tester.command(grower, 200*guardMiB), tester.command(command, 200*guardMiB))
		pod.setAnon(2800 * guardMiB)
		rig, managers := serveIssuePodGuard(t, pod, tester)
		pod.add(tester.warmUp(warmUp, 110*guardMiB), tester.command(grower, 230*guardMiB))
		readAt(rig, 2900*guardMiB)
		pod.add(tester.warmUp(warmUp, 120*guardMiB), tester.command(grower, 260*guardMiB))
		readAt(rig, 3700*guardMiB)
		if kills := rig.signal.kills(); !slices.Equal(kills, []int{grower, warmUp}) {
			t.Fatalf("at the reading at the urgent share the guard signalled %v, want the command %d, the most grown, and the warm-up %d alone beside it; its log:\n%s",
				kills, grower, warmUp, rig.log())
		}
		git.ppid = tester.init
		pod.add(git)
		readAt(rig, 3400*guardMiB)
		requireKills(t, rig, "at the next reading, fallen and at the mark,", grower, warmUp, warmUpGit)
		if queued := queuedReports(managers); !slices.Equal(queued["tester"], []int{grower}) || len(queued) != 1 {
			t.Errorf("the managers hold the reports of %v, by role, want the tester's of its command %d alone: none of the warm-up %d and none of its git %d, which outlived it",
				queued, grower, warmUp, warmUpGit)
		}
	})
}
