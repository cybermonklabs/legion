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
			// tmux.ts:279, and processes.test.ts:1047's recorded argv.
			name: "has-session",
			got:  hasSessionArgv(socket, "legion-omp"),
			want: []string{"tmux", "-L", "legion-omp", "has-session", "-t", "legion-omp"},
		},
		{
			// tmux.ts:281-294 with disableEnvironmentUpdatesArgs (:170-172): one invocation, `;` as
			// its own element (tmux.test.ts:416-433, processes.test.ts:1048-1065). The bootstrap
			// window's command is the `/bin/sh -c` of a pane's (paneCommand).
			name: "new-session with update-environment emptied in the same invocation",
			got:  newSessionArgv(socket, "legion-omp"),
			want: []string{
				"tmux", "-f", "/dev/null", "-L", "legion-omp", "new-session", "-d", "-s", "legion-omp", "-n",
				"__legion_bootstrap", "/bin/sh", "-c", "sleep 3600", ";", "set-option", "-t", "legion-omp",
				"update-environment", "",
			},
		},
		{
			// tmux.ts:203-213 (window scope), processes.test.ts:1129.
			name: "window owner marker",
			got:  markWindowOwnerArgv(socket, "@42", "legion-omp"),
			want: []string{"tmux", "-L", "legion-omp", "set-option", "-w", "-t", "@42", "@legion_owner", "legion-omp"},
		},
		{
			// tmux.ts:326-338, processes.test.ts:1067-1080.
			name: "new-window",
			got:  newWindowArgv(socket, "legion-omp", "legion-42", pane),
			want: append([]string{
				"tmux", "-L", "legion-omp", "new-window", "-d", "-P", "-F",
				"#{window_id} #{pane_id} #{pane_pid}", "-t", "legion-omp", "-n", "legion-42",
			}, pane...),
		},
		{
			// tmux.ts:341-343, processes.test.ts:1128.
			name: "bootstrap window cleanup",
			got:  killBootstrapWindowArgv(socket, "legion-omp"),
			want: []string{"tmux", "-L", "legion-omp", "kill-window", "-t", "legion-omp:__legion_bootstrap"},
		},
		{
			// tmux.ts:366-377.
			name: "split-window",
			got:  splitWindowArgv(socket, "@42", pane),
			want: append([]string{
				"tmux", "-L", "legion-omp", "split-window", "-t", "@42", "-P", "-F", "#{pane_id} #{pane_pid}",
			}, pane...),
		},
		{
			// tmux.ts:382.
			name: "select-layout after a split",
			got:  selectLayoutArgv(socket, "@42"),
			want: []string{"tmux", "-L", "legion-omp", "select-layout", "-t", "@42", "tiled"},
		},
		{
			// tmux.ts:409-411 (lookupPane).
			name: "list-panes for one pane's window",
			got:  listPaneArgv(socket, "%1533"),
			want: []string{"tmux", "-L", "legion-omp", "list-panes", "-t", "%1533", "-F", "#{pane_id} #{pane_pid}"},
		},
		{
			// tmux.ts:445.
			name: "kill-pane",
			got:  killPaneArgv(socket, "%1533"),
			want: []string{"tmux", "-L", "legion-omp", "kill-pane", "-t", "%1533"},
		},
		{
			// tmux.ts:436.
			name: "kill-window",
			got:  killWindowArgv(socket, "@42"),
			want: []string{"tmux", "-L", "legion-omp", "kill-window", "-t", "@42"},
		},
		{
			// tmux.ts:466-475, plus -u.
			name: "orphan listing: owned windows",
			got:  listOwnedWindowsArgv(socket, "legion-omp"),
			want: []string{
				"tmux", "-u", "-L", "legion-omp", "list-windows", "-t", "legion-omp", "-F",
				"#{window_id}\t#{@legion_owner}\t#{window_activity}",
			},
		},
		{
			// tmux.ts:516-524, plus -u, window_activity for pane_activity.
			name: "orphan listing: every pane",
			got:  listAllPanesArgv(socket),
			want: []string{
				"tmux", "-u", "-L", "legion-omp", "list-panes", "-a", "-F",
				"#{pane_id}\t#{window_id}\t#{@legion_owner}\t#{pane_start_command}\t#{window_activity}",
			},
		},
		{
			// tmux.ts:131-132, tmux.test.ts:265, with `-u`: the dump is read for its values too.
			name: "show-environment, the global table",
			got:  showEnvironmentArgv(socket, globalTable),
			want: []string{"tmux", "-u", "-L", "legion-omp", "show-environment", "-s", "-g"},
		},
		{
			// tmux.ts:131-132, tmux.test.ts:266.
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
			// A value is a token like a name: tmux strips a trailing `;` from either (argToken).
			name: "set-environment of a value ending in ;",
			got:  setEnvironmentArgv(socket, globalTable, "ERRANDS_HOME", "/opt/errands;"),
			want: []string{"tmux", "-L", "legion-omp", "set-environment", "-g", "ERRANDS_HOME", `/opt/errands\;`},
		},
		{
			// An exported bash function reaches tmux as the one token it is, its braces, newlines,
			// quotes, `;` and `$NAME` words untouched: tmux's argv parse changes only a token's
			// trailing `;` (cmd-parse.y:1077-1083 at tags 3.4 and 3.5a).
			name: "set-environment of an exported bash function",
			got:  setEnvironmentArgv(socket, globalTable, "BASH_FUNC_rlocation%%", bazelRlocation),
			want: []string{"tmux", "-L", "legion-omp", "set-environment", "-g", "BASH_FUNC_rlocation%%", bazelRlocation},
		},
		{
			// tmux.ts:156-157, tmux.test.ts:339.
			name: "set-environment -u, the global table",
			got:  unsetEnvironmentArgv(socket, globalTable, "FOO_SECRET"),
			want: []string{"tmux", "-L", "legion-omp", "set-environment", "-g", "-u", "FOO_SECRET"},
		},
		{
			// tmux.ts:156-157, tmux.test.ts:340.
			name: "set-environment -u, the session table",
			got:  unsetEnvironmentArgv(socket, sessionTable("legion-omp"), "SSH_AUTH_SOCK"),
			want: []string{"tmux", "-L", "legion-omp", "set-environment", "-t", "legion-omp", "-u", "SSH_AUTH_SOCK"},
		},
		{
			// tmux.ts:142-147 (argToken), tmux.test.ts:348: tmux strips a trailing `;` from a token.
			name: "set-environment -u of a name ending in ;",
			got:  unsetEnvironmentArgv(socket, globalTable, "HOME;"),
			want: []string{"tmux", "-L", "legion-omp", "set-environment", "-g", "-u", `HOME\;`},
		},
		{
			// tmux.ts:170-172, tmux.test.ts:370.
			name: "update-environment emptied on an existing session",
			got:  disableEnvironmentUpdatesArgv(socket, "legion-omp"),
			want: []string{"tmux", "-L", "legion-omp", "set-option", "-t", "legion-omp", "update-environment", ""},
		},
		{
			// runtime-tmux.ts:599-600 puts the shell command in one word after the -e pairs, which
			// tmux runs through the default shell; here the shell is named, so it is `sh -c`
			// whatever the operator's SHELL is, and never a login shell.
			name: "the pane's command",
			got:  paneCommand([]string{"-e", "A=1"}, "cd /w && exec omp"),
			want: []string{"-e", "A=1", "/bin/sh", "-c", "cd /w && exec omp"},
		},
		{
			// tmux takes a word that ends in `;` as the end of new-window, so the value of a pair
			// that ends in `;` goes as tmux's literal `\;`, as does a shell command that ends in `;`.
			// A plain pair goes as it is.
			name: "the pane's command, a value ending in ;",
			got:  paneCommand([]string{"-e", "A=1", "-e", "B=x;"}, "exec omp;"),
			want: []string{"-e", "A=1", "-e", `B=x\;`, "/bin/sh", "-c", `exec omp\;`},
		},
		{
			// tmux strips the word's trailing `;`, then turns the `\` that ends what is left into
			// `;`: the value that ends in `\;` itself goes as `\\;`, which tmux reads back as `\;`.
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
