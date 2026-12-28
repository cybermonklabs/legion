package tmux

import "strings"

const bootstrapWindow = "__legion_bootstrap"

const bootstrapCommand = "sleep 3600"

const ownerOption = "@legion_owner"

const shell = "/bin/sh"

type envTable struct{ session string }

var globalTable = envTable{}

func sessionTable(session string) envTable { return envTable{session: session} }

func (t envTable) flags() []string {
	if t.session == "" {
		return []string{"-g"}
	}
	return []string{"-t", t.session}
}

func (t envTable) String() string {
	if t.session == "" {
		return "global"
	}
	return "session " + t.session
}

func tmuxArgv(socket string, rest ...string) []string {
	return append([]string{"tmux", "-L", socket}, rest...)
}

func utf8Argv(socket string, rest ...string) []string {
	return append([]string{"tmux", "-u", "-L", socket}, rest...)
}

func hasSessionArgv(socket, session string) []string {
	return tmuxArgv(socket, "has-session", "-t", session)
}

func newSessionArgv(socket, session string) []string {
	rest := append([]string{"new-session", "-d", "-s", session, "-n", bootstrapWindow}, paneCommand(nil, bootstrapCommand)...)
	rest = append(append(rest, ";"), disableEnvironmentUpdates(session)...)
	return append([]string{"tmux", "-f", "/dev/null", "-L", socket}, rest...)
}

func markWindowOwnerArgv(socket, windowID, owner string) []string {
	return tmuxArgv(socket, "set-option", "-w", "-t", windowID, ownerOption, owner)
}

func newWindowArgv(socket, session, name string, pane []string) []string {
	return tmuxArgv(socket, append(
		[]string{"new-window", "-d", "-P", "-F", "#{window_id} #{pane_id} #{pane_pid}", "-t", session, "-n", name},
		pane...,
	)...)
}

func killBootstrapWindowArgv(socket, session string) []string {
	return tmuxArgv(socket, "kill-window", "-t", session+":"+bootstrapWindow)
}

func splitWindowArgv(socket, windowID string, pane []string) []string {
	return tmuxArgv(socket, append(
		[]string{"split-window", "-t", windowID, "-P", "-F", "#{pane_id} #{pane_pid}"},
		pane...,
	)...)
}

func selectLayoutArgv(socket, windowID string) []string {
	return tmuxArgv(socket, "select-layout", "-t", windowID, "tiled")
}

func listPaneArgv(socket, paneID string) []string {
	return tmuxArgv(socket, "list-panes", "-t", paneID, "-F", "#{pane_id} #{pane_pid}")
}

func killPaneArgv(socket, paneID string) []string {
	return tmuxArgv(socket, "kill-pane", "-t", paneID)
}

func killWindowArgv(socket, windowID string) []string {
	return tmuxArgv(socket, "kill-window", "-t", windowID)
}

func listOwnedWindowsArgv(socket, session string) []string {
	return utf8Argv(socket, "list-windows", "-t", session, "-F", "#{window_id}\t#{@legion_owner}\t#{window_activity}")
}

func listAllPanesArgv(socket string) []string {
	return utf8Argv(socket, "list-panes", "-a", "-F",
		"#{pane_id}\t#{window_id}\t#{@legion_owner}\t#{pane_start_command}\t#{window_activity}")
}

func showEnvironmentArgv(socket string, table envTable) []string {
	return utf8Argv(socket, append([]string{"show-environment", "-s"}, table.flags()...)...)
}

func setEnvironmentArgv(socket string, table envTable, name, value string) []string {
	return tmuxArgv(socket, append(append([]string{"set-environment"}, table.flags()...), argToken(name), argToken(value))...)
}

func unsetEnvironmentArgv(socket string, table envTable, name string) []string {
	return tmuxArgv(socket, append(append([]string{"set-environment"}, table.flags()...), "-u", argToken(name))...)
}

func argToken(word string) string {
	if strings.HasSuffix(word, ";") {
		return strings.TrimSuffix(word, ";") + `\;`
	}
	return word
}

func disableEnvironmentUpdatesArgv(socket, session string) []string {
	return tmuxArgv(socket, disableEnvironmentUpdates(session)...)
}

func disableEnvironmentUpdates(session string) []string {
	return []string{"set-option", "-t", session, "update-environment", ""}
}

func paneCommand(pairs []string, shellCommand string) []string {
	words := append(append(make([]string, 0, len(pairs)+3), pairs...), shell, "-c", shellCommand)
	for i, word := range words {
		words[i] = argToken(word)
	}
	return words
}
