package tmux

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

var tmuxOwnGlobals = map[string]bool{"PWD": true, "SHLVL": true}

func (r *Runtime) ScrubServerEnvironment(ctx context.Context) ([]string, error) {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()

	removed := map[string]bool{}
	globals, present, err := r.environmentTable(ctx, globalTable)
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
		contents, present, err := r.environmentTable(ctx, session)
		if err != nil {
			return nil, err
		}
		if present {
			if err := r.settleSessionTable(ctx, session, contents, removed); err != nil {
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

func (r *Runtime) settleGlobalTable(ctx context.Context, contents envTableContents, removed map[string]bool) error {
	held := make(map[string]string, len(contents.entries))
	var dropped []string
	for _, entry := range contents.entries {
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

func (r *Runtime) settleSessionTable(ctx context.Context, table envTable, contents envTableContents, removed map[string]bool) error {
	var dropped []string
	for _, entry := range contents.entries {
		want, carried := r.paneEnv[entry.name]
		outside := !carried && !tmuxOwnGlobals[entry.name]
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
	cleared := 0
	for _, name := range contents.markers {
		if _, carried := r.paneEnv[name]; !carried {
			continue
		}
		if err := r.unsetEnvironment(ctx, table, name); err != nil {
			return err
		}
		cleared++
	}
	if len(dropped)+cleared == 0 {
		return nil
	}
	return r.checkTable(ctx, table, dropped)
}

func (r *Runtime) checkTable(ctx context.Context, table envTable, dropped []string) error {
	after, _, err := r.environmentTable(ctx, table)
	if err != nil {
		return err
	}
	held := make(map[string]string, len(after.entries))
	for _, entry := range after.entries {
		held[entry.name] = entry.value
	}
	var missing, differing, lingering, marked []string
	for _, name := range slices.Sorted(maps.Keys(r.paneEnv)) {
		value, there := held[name]
		switch {
		case !there && table == globalTable:
			missing = append(missing, name)
		case there && value != r.paneEnv[name]:
			differing = append(differing, name)
		}
	}
	for _, name := range after.markers {
		if _, carried := r.paneEnv[name]; carried {
			marked = append(marked, name)
		}
	}
	for _, name := range dropped {
		if _, there := held[name]; there {
			lingering = append(lingering, name)
		}
	}
	if len(missing) == 0 && len(differing) == 0 && len(lingering) == 0 && len(marked) == 0 {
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
	if len(marked) > 0 {
		message += "; pane-environment name(s) still marked unset for new panes: " + strings.Join(marked, ", ")
	}
	return fmt.Errorf("%s", message)
}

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

func (r *Runtime) environmentTable(ctx context.Context, table envTable) (contents envTableContents, present bool, err error) {
	res, err := r.run(ctx, showEnvironmentArgv(r.socket, table))
	if err != nil {
		return envTableContents{}, false, err
	}
	if res.exitCode != 0 {
		if targetAbsent(res) {
			return envTableContents{}, false, nil
		}
		return envTableContents{}, false, fmt.Errorf("tmux show-environment -s %s%s",
			strings.Join(table.flags(), " "), failed(res))
	}
	contents, err = parseShellEnvironment(res.stdout, table)
	return contents, true, err
}
