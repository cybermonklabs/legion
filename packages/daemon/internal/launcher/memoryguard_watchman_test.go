package launcher

import (
	"os"
	"testing"
)

// The pod's watchman is the launcher's own, and the guard spares it as it spares every process the
// launcher holds: its init, watchman itself and the commands the init runs for its first snapshot,
// the children the init starts itself. It does not spare what watchman starts. A trigger, which any
// client of watchman's socket registers, is a command watchman runs for a role whenever a file
// changes, the role's work in all but its parent, and a role's command is endable wherever it runs.
// Nor does it spare a process such a command left running when it ended, which in a gVisor pod
// passes to the init, the first process of its PID namespace, as a direct child of its own. A
// process the launcher holds with every process under it, the test database's script, stays spared
// with what it starts.
func TestMemoryGuardSparesThePodsWatchmanAndNotWhatATriggerRuns(t *testing.T) {
	t.Parallel()
	exe := launcherExe(t)
	launcher := os.Getpid()
	const helper, watchman, snapshot, client, trigger, triggerChild, adopted, script, scriptChild = 910, 911, 912, 913, 914, 915, 916, 917, 918
	pod := newGuardPod(t)
	pod.addLauncher(exe, 0)
	pod.add(
		guardProcess{pid: helper, ppid: launcher, exe: exe, args: []string{"legion", "launcher", WatchmanSubcommand, "--workspace", "/legion/workspaces/acme/widgets/legion-208"}, ns: "pid:[4026532900]"},
		guardProcess{pid: watchman, ppid: helper, exe: "/usr/local/bin/watchman", args: []string{"watchman", "--foreground"}, ns: "pid:[4026532900]", anon: 400 * guardMiB},
		guardProcess{pid: snapshot, ppid: helper, exe: "/usr/local/bin/jj", args: []string{"jj", "log", "-r", "@"}, ns: "pid:[4026532900]"},
		guardProcess{pid: client, ppid: helper, exe: "/usr/local/bin/watchman", args: []string{"watchman", "--no-spawn", "watch-project", "/legion/workspaces/acme/widgets/legion-208"}, ns: "pid:[4026532900]"},
		guardProcess{pid: trigger, ppid: watchman, exe: "/usr/bin/bash", args: []string{"bash", "-c", "go test ./..."}, ns: "pid:[4026532900]"},
		guardProcess{pid: triggerChild, ppid: trigger, exe: "/tmp/go-build1/b001/launcher.test", args: []string{"launcher.test"}, ns: "pid:[4026532900]", anon: 3 * guardGiB},
		guardProcess{pid: adopted, ppid: helper, exe: "/usr/bin/python3", args: []string{"python3", "-m", "http.server"}, ns: "pid:[4026532900]", anon: 2 * guardGiB},
		guardProcess{pid: script, ppid: launcher, exe: "/usr/bin/dash", args: []string{"/bin/sh", "/usr/local/bin/legion-testpg", "ensure"}},
		guardProcess{pid: scriptChild, ppid: script, exe: "/usr/lib/postgresql/18/bin/pg_ctl", args: []string{"pg_ctl", "start"}},
	)
	classifier := newPodClassifier(t.TempDir(), nil, &pidGuard{pids: map[int]bool{helper: true, script: true}, server: map[int]bool{helper: true}})
	classes := classifier.classify(scanTable(t, pod))
	for _, tc := range []struct {
		pid       int
		protected bool
		what      string
	}{
		{helper, true, "the watchman's init, which the launcher holds"},
		{watchman, true, "watchman, the init's child"},
		{snapshot, true, "the first snapshot's jj, the init's child"},
		{client, true, "the watch's watchman client, the init's child"},
		{trigger, false, "a command a trigger runs, watchman's child"},
		{triggerChild, false, "what that command runs"},
		{adopted, false, "a process a trigger's command left running, which the init adopted"},
		{script, true, "the test database's script, which the launcher holds with what it starts"},
		{scriptChild, true, "the script's child"},
	} {
		if got := classes[tc.pid].Protected; got != tc.protected {
			t.Errorf("%s (pid %d): protected = %v, want %v", tc.what, tc.pid, got, tc.protected)
		}
	}
}
