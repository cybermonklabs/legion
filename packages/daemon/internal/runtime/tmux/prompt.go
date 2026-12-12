package tmux

import (
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// innerCommand is the Oh My Pi command the shim runs for spec. It names the model and enters
// RPC mode with the prompt file. A resume names the recorded session file, which launch resolves
// for a resume by the file and by the id alike, and `--resume-in-cwd`, so the session runs in the
// directory the pane starts it in (Runtime.workspaceDir) and not in the directory it was saved in
// while that directory still exists. The daemon's boot gate refuses a configured Oh My Pi that does
// not take the flag (internal/daemon's checkPaneResumeInCWD), so no pane is handed a flag its Oh My
// Pi does not know. The flag picks the directory alone. The model is quoted when necessary, and
// @default is bare.
func innerCommand(prefix []string, invocation string, spec runtime.SpawnSpec, promptFile string) string {
	model := spec.OhMyPiModel()
	if model != runtime.OhMyPiDefaultModel {
		model = shellprefix.Word(model)
	}
	resume := ""
	if spec.ResumeSessionFile != "" {
		resume = " --resume=" + shellprefix.Word(spec.ResumeSessionFile) + " --resume-in-cwd"
	}
	return omplaunch.WithPrefix(prefix, invocation) + " --model " + model + resume + " --mode rpc " + omplaunch.SystemPromptArgument(promptFile)
}

// shimShellCommand is the pane's shell command: PATH exported first, then a `cd` into start, the
// workspace the pane starts its agent in (Runtime.workspaceDir), then
// `legion worker-shim` dialing the daemon's stream listener with the pane's boot token file, around
// the inner command (runtime-tmux.ts:589-601). With provider keys, the shim is also pointed at the
// daemon-held directory whose files it exports into OMP's environment alone
// (`--provider-env-dir`); "" passes no such flag.
//
// PATH is exported here because it cannot ride a -e pair: tmux copies the -e pairs into a new
// pane's environment and then replaces PATH from the spawning client's own (spawn.c, "The session
// one is replaced from the client if there is one"), so a `-e PATH=…` never reaches a pane
// (LEGION-91, runtime-tmux.ts:603-618). An empty path exports nothing.
//
// The inner command is spliced in unquoted on purpose: its words are already quoted for the pane's
// shell, which word-splits them, so the shim receives OMP's argv, not one string. The pane
// marks its own window before it starts the shim: a crash after new-window created the pane but
// before the daemon received its report leaves an ownership marker the next daemon can reap.
func shimShellCommand(socket, path, start, legion, streamAddress, bootTokenFile, providerEnvDir, inner string) string {
	marker := "tmux set-option -w -t \"$TMUX_PANE\" @legion_owner " + shellprefix.Word(socket) + " && "
	export := ""
	if path != "" {
		export = "export PATH=" + shellprefix.Word(path) + " && "
	}
	providerEnv := ""
	if providerEnvDir != "" {
		providerEnv = " --provider-env-dir " + shellprefix.Word(providerEnvDir)
	}
	return marker + export + "cd " + shellprefix.Word(start) + " && " + shellprefix.Word(legion) +
		" worker-shim --connect " + shellprefix.Word(streamAddress) +
		" --boot-token-file " + shellprefix.Word(bootTokenFile) + providerEnv +
		" -- " + inner
}
