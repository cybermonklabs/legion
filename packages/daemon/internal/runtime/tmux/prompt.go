package tmux

import (
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

type launcherCommand struct {
	tmux          string
	socket        string
	path          string
	workspace     string
	legion        string
	streamAddress string
	bootTokenFile string
	sudo          string
	paneUser      string
}

// paneExec is the start of every pane's command, up to the name of the legion binary.
func paneExec(c launcherCommand) string {
	marker := shellprefix.Word(c.tmux) + " set-option -w -t \"$TMUX_PANE\" @legion_owner " + shellprefix.Word(c.socket) + " && "
	export := ""
	if c.path != "" {
		export = "export PATH=" + shellprefix.Word(c.path) + " && "
	}
	switchUser := ""
	if c.sudo != "" {
		switchUser = shellprefix.Word(c.sudo) + " -n -E -H -u " + shellprefix.Word(c.paneUser) + " -- "
	}
	return marker + export + "exec " + switchUser + shellprefix.Word(c.legion)
}
