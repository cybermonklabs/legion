package tmux

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

// tmuxOwnGlobals are the variables tmux itself writes into a server's global table when it starts
// (PWD from its cwd, SHLVL=0), whatever its client carried: present on a server this daemon forked,
// so never "left by an earlier daemon" (runtime-tmux.ts:36-39).
var tmuxOwnGlobals = map[string]bool{"PWD": true, "SHLVL": true}

// ScrubServerEnvironment settles the private server's two environment tables on the pane
// environment, and returns the names it removed outright, sorted (runtime-tmux.ts:772-834). The
// server outlives the daemon, and each table reaches every pane opened afterwards beneath its -e
// pairs: the global table holds whatever environment the server was forked with — an earlier
// daemon's, or an operator's — and the session table whatever tmux's default `update-environment`
// copied from each attaching client (SSH_AUTH_SOCK, DISPLAY, …). So a server this daemon did not
// fork can carry a name the pane environment no longer holds, a name it never had, and a value
// this daemon has since changed, and each would reach a pane as the daemon's own.
//
// What it does to each table:
//
//   - From both it removes every name outside the pane environment.
//   - In the global table it sets each pane-environment name that is missing, or whose value is
//     not the daemon's current one, so the whole pane environment is there as this daemon holds
//     it.
//   - From the session table it removes each kept name whose value differs, so the global table's
//     value — the daemon's own — is what a pane inherits. A session value outranks the global one,
//     so leaving it would hide the value just set.
//
// The session's `update-environment` is emptied before its table is read, so an attach landing in
// between cannot slip a copy in behind the read. Entries come from `show-environment -s` read
// whole and as a UTF-8 client (parseShellEnvironment, showEnvironmentArgv), so a multi-line value
// is never mistaken for names and no value is read with its control characters rendered away.
// Each value reaches tmux's argv, where every process of the host can read it; the pane
// environment holds no credential-shaped name and no value carrying a URL with a password
// (PaneEnvironment), which is the rule an operator's `-e` pairs already pass.
//
// After the changes each table is read again and this refuses, naming names only and never a
// value, when a pane-environment name is missing or holds another value, or a removed name is
// still there — the guard on the unset side's argv tokenizing (a name ending in `;` travels as
// `\;`, argvToken).
//
// A server with no daemon session still has its global table scrubbed; no server at all is
// nothing to scrub. Panes already open keep their environment. Boot runs this once, before any
// pane opens.
func (r *Runtime) ScrubServerEnvironment(ctx context.Context) ([]string, error) {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()

	removed := map[string]bool{}
	globals, present, err := r.environmentEntries(ctx, globalTable)
	if err != nil {
		return nil, err
	}
	if !present {
		return []string{}, nil
	}
	if err := r.settleGlobalTable(ctx, globals, removed); err != nil {
		return nil, err
	}
	session := sessionTable(r.socket)
	res, err := r.run(ctx, disableEnvironmentUpdatesArgv(r.socket, r.socket))
	if err != nil {
		return nil, err
	}
	switch {
	case res.exitCode == 0:
		entries, present, err := r.environmentEntries(ctx, session)
		if err != nil {
			return nil, err
		}
		if present {
			if err := r.settleSessionTable(ctx, session, entries, removed); err != nil {
				return nil, err
			}
		}
	case !targetAbsent(res):
		return nil, fmt.Errorf("tmux set-option -t %s update-environment ''%s", r.socket, failed(res))
	}
	out := make([]string, 0, len(removed))
	for name := range removed {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

// settleGlobalTable removes from the global table every name outside the pane environment and
// tmux's own globals, sets every pane-environment name the table does not already hold at the
// daemon's current value, and then checks that the table is exactly the two together.
func (r *Runtime) settleGlobalTable(ctx context.Context, entries []envEntry, removed map[string]bool) error {
	held := make(map[string]string, len(entries))
	var dropped []string
	for _, entry := range entries {
		if _, carried := r.paneEnv[entry.name]; !carried && !tmuxOwnGlobals[entry.name] {
			if err := r.unsetEnvironment(ctx, globalTable, entry.name); err != nil {
				return err
			}
			dropped = append(dropped, entry.name)
			removed[entry.name] = true
			continue
		}
		held[entry.name] = entry.value
	}
	changed := len(dropped)
	for _, name := range slices.Sorted(maps.Keys(r.paneEnv)) {
		if value, there := held[name]; there && value == r.paneEnv[name] {
			continue
		}
		if err := r.setEnvironment(ctx, globalTable, name, r.paneEnv[name]); err != nil {
			return err
		}
		changed++
	}
	if changed == 0 {
		return nil
	}
	return r.checkTable(ctx, globalTable, dropped)
}

// settleSessionTable removes from the session table every name outside the pane environment and
// every kept name whose value is not the daemon's, so that what a pane inherits from that table
// is the global table's value and nothing else, and then checks the table.
func (r *Runtime) settleSessionTable(ctx context.Context, table envTable, entries []envEntry, removed map[string]bool) error {
	var dropped []string
	for _, entry := range entries {
		want, carried := r.paneEnv[entry.name]
		outside := !carried && !tmuxOwnGlobals[entry.name]
		// A kept name whose value is not the daemon's hides the one the global table now holds,
		// since a session entry outranks the global one; both go.
		stale := carried && entry.value != want
		if !outside && !stale {
			continue
		}
		if err := r.unsetEnvironment(ctx, table, entry.name); err != nil {
			return err
		}
		if outside {
			removed[entry.name] = true
		}
		dropped = append(dropped, entry.name)
	}
	if len(dropped) == 0 {
		return nil
	}
	return r.checkTable(ctx, table, dropped)
}

// checkTable reads table again and refuses unless every name dropped from it is gone and every
// pane-environment name it still holds is at the daemon's own value. It names names, never a
// value. The global table is also held to carrying every pane-environment name, since it ends as
// that environment and tmux's own globals exactly.
func (r *Runtime) checkTable(ctx context.Context, table envTable, dropped []string) error {
	after, _, err := r.environmentEntries(ctx, table)
	if err != nil {
		return err
	}
	held := make(map[string]string, len(after))
	for _, entry := range after {
		held[entry.name] = entry.value
	}
	var missing, differing, lingering []string
	for _, name := range slices.Sorted(maps.Keys(r.paneEnv)) {
		value, there := held[name]
		switch {
		case !there && table == globalTable:
			missing = append(missing, name)
		case there && value != r.paneEnv[name]:
			differing = append(differing, name)
		}
	}
	for _, name := range dropped {
		if _, there := held[name]; there {
			lingering = append(lingering, name)
		}
	}
	if len(missing) == 0 && len(differing) == 0 && len(lingering) == 0 {
		return nil
	}
	message := fmt.Sprintf("tmux %s environment scrub did not land as intended", table)
	if len(missing) > 0 {
		message += "; pane-environment name(s) now missing: " + strings.Join(missing, ", ")
	}
	if len(differing) > 0 {
		message += "; name(s) holding a value that is not the daemon's: " + strings.Join(differing, ", ")
	}
	if len(lingering) > 0 {
		message += "; removed name(s) still present: " + strings.Join(lingering, ", ")
	}
	return fmt.Errorf("%s", message)
}

// setEnvironment gives name the daemon's own value in table. A failure names the command and the
// variable, never the value, which is what the daemon was started with.
func (r *Runtime) setEnvironment(ctx context.Context, table envTable, name, value string) error {
	res, err := r.run(ctx, setEnvironmentArgv(r.socket, table, name, value))
	if err != nil {
		return err
	}
	if res.exitCode != 0 {
		return fmt.Errorf("tmux set-environment %s %s%s", strings.Join(table.flags(), " "), name, failed(res))
	}
	return nil
}

// unsetEnvironment removes name from table outright, so no pane opened afterwards inherits it.
func (r *Runtime) unsetEnvironment(ctx context.Context, table envTable, name string) error {
	res, err := r.run(ctx, unsetEnvironmentArgv(r.socket, table, name))
	if err != nil {
		return err
	}
	if res.exitCode != 0 {
		return fmt.Errorf("tmux set-environment %s -u %s%s", strings.Join(table.flags(), " "), name, failed(res))
	}
	return nil
}

// environmentEntries is the entries of one table, each with its value — present=false when there
// is nothing to read: no server on the socket, or no such session. A failure carries tmux's
// stderr, never its stdout, which is the value dump (tmux.ts:122-140).
func (r *Runtime) environmentEntries(ctx context.Context, table envTable) (entries []envEntry, present bool, err error) {
	res, err := r.run(ctx, showEnvironmentArgv(r.socket, table))
	if err != nil {
		return nil, false, err
	}
	if res.exitCode != 0 {
		if targetAbsent(res) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("tmux show-environment -s %s%s",
			strings.Join(table.flags(), " "), failed(res))
	}
	entries, err = parseShellEnvironment(res.stdout, table)
	return entries, true, err
}
