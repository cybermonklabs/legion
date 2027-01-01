package tmux

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/omplaunch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func innerCommand(prefix []string, invocation string, spec runtime.SpawnSpec, session, promptFile string) string {
	model := spec.OhMyPiModel()
	if model != runtime.OhMyPiDefaultModel {
		model = shellprefix.Word(model)
	}
	named := ""
	switch {
	case spec.ResumeSessionFile != "":
		named = " --resume=" + shellprefix.Word(spec.ResumeSessionFile) + " --resume-in-cwd"
	case session != "":
		named = " --session-id " + shellprefix.Word(session)
	}
	return omplaunch.WithPrefix(prefix, invocation) + " --model " + model + named + " --mode rpc " + omplaunch.SystemPromptArgument(promptFile)
}

type shimCommand struct {
	tmux           string
	socket         string
	path           string
	workspace      string
	legion         string
	streamAddress  string
	bootTokenFile  string
	providerEnvDir string
	resumedSession string
	taskScope      bool
	sudo           string
	paneUser       string
	inner          string
}

// paneExec is the start of every pane's command, up to the name of the legion binary.
func paneExec(c shimCommand) string {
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

func shimShellCommand(c shimCommand) string {
	pathFlag := ""
	if c.path != "" {
		pathFlag = " --path " + shellprefix.Word(c.path)
	}
	providerEnv := ""
	if c.providerEnvDir != "" {
		providerEnv = " --provider-env-dir " + shellprefix.Word(c.providerEnvDir)
	}
	resumedSession := ""
	if c.resumedSession != "" {
		resumedSession = " --" + shimwire.ResumedSessionFlag + " " + shellprefix.Word(c.resumedSession)
	}
	var scope string
	if c.taskScope {
		scope = " --" + shimwire.TaskScopeFlag
	}
	return paneExec(c) +
		" worker-shim" + pathFlag + " --dir " + shellprefix.Word(c.workspace) +
		" --connect " + shellprefix.Word(c.streamAddress) +
		" --boot-token-file " + shellprefix.Word(c.bootTokenFile) + providerEnv + resumedSession + scope + " --" + shimwire.FreezeWritersFlag +
		" -- " + c.inner
}
