package tmux

import (
	"reflect"
	"testing"
)

// Every argv the runtime hands tmux, against the argv the shipped TypeScript builds for the same
// step — the shipped file and line on each row. Where the Go runtime departs from the shipped set
// it is on purpose, and said here: the two orphan listings add `-u` (so their tab separators
// survive a daemon whose environment carries no UTF-8 locale) and read `window_activity` for a pane
// (tmux 3.7c has no `pane_activity`: it expands to nothing); a pane's command is `/bin/sh -c <shell
// command>` rather than one word tmux hands to the default shell, the bootstrap window's
// `sleep 3600` among them, so no startup file of a user shell runs; and the session is not marked
// with @legion_owner (tmux.ts:298) — a window's `#{@legion_owner}` falls back to its session's, so
// that marker made a human's window in the session read as the daemon's
// (TestRealTmuxReconcileOrphans). The rows of a pane's command whose words end in `;` cite no
// shipped line: they hold argToken's rule for every word of that command.
func TestArgvMatchesTheShippedStrings(t *testing.T) {
	t.Parallel()
	const socket = "legion-omp"
	pane := []string{"-e", "LEGION_TREE=LEGION-42", "/bin/sh", "-c", "cd /w && exec omp"}
	for _, tc := range []struct {
		name string
		got  []string
		want []string
	}{
		{
			name: "has-session",
			got:  hasSessionArgv(socket, "legion-omp"),
			want: []string{"tmux", "-L", "legion-omp", "has-session", "-t", "legion-omp"},
		},
		{
			name: "new-session with update-environment emptied in the same invocation",
			got:  newSessionArgv(socket, "legion-omp"),
			want: []string{
				"tmux", "-f", "/dev/null", "-L", "legion-omp", "new-session", "-d", "-s", "legion-omp", "-n",
				"__legion_bootstrap", "/bin/sh", "-c", "sleep 3600", ";", "set-option", "-t", "legion-omp",
				"update-environment", "",
			},
		},
		{
			name: "window owner marker",
			got:  markWindowOwnerArgv(socket, "@42", "legion-omp"),
			want: []string{"tmux", "-L", "legion-omp", "set-option", "-w", "-t", "@42", "@legion_owner", "legion-omp"},
		},
		{
			name: "new-window",
			got:  newWindowArgv(socket, "legion-omp", "legion-42", pane),
			want: append([]string{
				"tmux", "-L", "legion-omp", "new-window", "-d", "-P", "-F",
				"#{window_id} #{pane_id} #{pane_pid}", "-t", "legion-omp", "-n", "legion-42",
			}, pane...),
		},
		{
			name: "bootstrap window cleanup",
			got:  killBootstrapWindowArgv(socket, "legion-omp"),
			want: []string{"tmux", "-L", "legion-omp", "kill-window", "-t", "legion-omp:__legion_bootstrap"},
		},
		{
			name: "split-window",
			got:  splitWindowArgv(socket, "@42", pane),
			want: append([]string{
				"tmux", "-L", "legion-omp", "split-window", "-t", "@42", "-P", "-F", "#{pane_id} #{pane_pid}",
			}, pane...),
		},
		{
			name: "select-layout after a split",
			got:  selectLayoutArgv(socket, "@42"),
			want: []string{"tmux", "-L", "legion-omp", "select-layout", "-t", "@42", "tiled"},
		},
		{
			name: "list-panes for one pane's window",
			got:  listPaneArgv(socket, "%1533"),
			want: []string{"tmux", "-L", "legion-omp", "list-panes", "-t", "%1533", "-F", "#{pane_id} #{pane_pid}"},
		},
		{
			name: "kill-pane",
			got:  killPaneArgv(socket, "%1533"),
			want: []string{"tmux", "-L", "legion-omp", "kill-pane", "-t", "%1533"},
		},
		{
			name: "kill-window",
			got:  killWindowArgv(socket, "@42"),
			want: []string{"tmux", "-L", "legion-omp", "kill-window", "-t", "@42"},
		},
		{
			name: "orphan listing: owned windows",
			got:  listOwnedWindowsArgv(socket, "legion-omp"),
			want: []string{
				"tmux", "-u", "-L", "legion-omp", "list-windows", "-t", "legion-omp", "-F",
				"#{window_id}\t#{@legion_owner}\t#{window_activity}",
			},
		},
		{
			name: "orphan listing: every pane",
			got:  listAllPanesArgv(socket),
			want: []string{
				"tmux", "-u", "-L", "legion-omp", "list-panes", "-a", "-F",
				"#{pane_id}\t#{window_id}\t#{@legion_owner}\t#{pane_start_command}\t#{window_activity}",
			},
		},
		{
			name: "show-environment, the global table",
			got:  showEnvironmentArgv(socket, globalTable),
			want: []string{"tmux", "-u", "-L", "legion-omp", "show-environment", "-s", "-g"},
		},
		{
			name: "show-environment, the session table",
			got:  showEnvironmentArgv(socket, sessionTable("legion-omp")),
			want: []string{"tmux", "-u", "-L", "legion-omp", "show-environment", "-s", "-t", "legion-omp"},
		},
		{
			name: "set-environment of the daemon's own value, the global table",
			got:  setEnvironmentArgv(socket, globalTable, "ERRANDS_HOME", "/opt/errands"),
			want: []string{"tmux", "-L", "legion-omp", "set-environment", "-g", "ERRANDS_HOME", "/opt/errands"},
		},
		{
			name: "set-environment of a value ending in ;",
			got:  setEnvironmentArgv(socket, globalTable, "ERRANDS_HOME", "/opt/errands;"),
			want: []string{"tmux", "-L", "legion-omp", "set-environment", "-g", "ERRANDS_HOME", `/opt/errands\;`},
		},
		{
			name: "set-environment of an exported bash function",
			got:  setEnvironmentArgv(socket, globalTable, "BASH_FUNC_rlocation%%", bazelRlocation),
			want: []string{"tmux", "-L", "legion-omp", "set-environment", "-g", "BASH_FUNC_rlocation%%", bazelRlocation},
		},
		{
			name: "set-environment -u, the global table",
			got:  unsetEnvironmentArgv(socket, globalTable, "FOO_SECRET"),
			want: []string{"tmux", "-L", "legion-omp", "set-environment", "-g", "-u", "FOO_SECRET"},
		},
		{
			name: "set-environment -u, the session table",
			got:  unsetEnvironmentArgv(socket, sessionTable("legion-omp"), "SSH_AUTH_SOCK"),
			want: []string{"tmux", "-L", "legion-omp", "set-environment", "-t", "legion-omp", "-u", "SSH_AUTH_SOCK"},
		},
		{
			name: "set-environment -u of a name ending in ;",
			got:  unsetEnvironmentArgv(socket, globalTable, "HOME;"),
			want: []string{"tmux", "-L", "legion-omp", "set-environment", "-g", "-u", `HOME\;`},
		},
		{
			name: "update-environment emptied on an existing session",
			got:  disableEnvironmentUpdatesArgv(socket, "legion-omp"),
			want: []string{"tmux", "-L", "legion-omp", "set-option", "-t", "legion-omp", "update-environment", ""},
		},
		{
			name: "the pane's command",
			got:  paneCommand([]string{"-e", "A=1"}, "cd /w && exec omp"),
			want: []string{"-e", "A=1", "/bin/sh", "-c", "cd /w && exec omp"},
		},
		{
			name: "the pane's command, a value ending in ;",
			got:  paneCommand([]string{"-e", "A=1", "-e", "B=x;"}, "exec omp;"),
			want: []string{"-e", "A=1", "-e", `B=x\;`, "/bin/sh", "-c", `exec omp\;`},
		},
		{
			name: "the pane's command, a value ending in \\;",
			got:  paneCommand([]string{"-e", `B=a\;`}, "exec omp"),
			want: []string{"-e", `B=a\\;`, "/bin/sh", "-c", "exec omp"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !reflect.DeepEqual(tc.got, tc.want) {
				t.Errorf("argv =\n%q\nwant\n%q", tc.got, tc.want)
			}
		})
	}
}
