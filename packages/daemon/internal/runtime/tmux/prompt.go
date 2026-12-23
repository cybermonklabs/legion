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
// Pi does not know. The flag picks the directory alone. A fresh launch under a session the runtime
// chose (session, non-empty only under dispatch_token_broker: newPaneIdentity) names it as
// `--session-id <session>`, a new id that resumes nothing, so the pane runs the session the launch
// registered at the secrets broker. The boot gate does not check this flag: an Oh My Pi without it
// fails at the pane's launch with its own error. The model is quoted when necessary, and @default
// is bare.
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

// shimCommand is what one pane's shell command is made of, filled in at the launch (spawn.go's
// launch): the absolute tmux the daemon resolved and the socket of its private server; the PATH
// the pane gets, "" for a pane with none; the workspace the pane starts its agent in
// (Runtime.workspaceDir); this daemon's own binary, the worker stream address its shim dials and
// the pane's boot token file; the daemon-held directory the shim exports provider keys from, ""
// for a deployment with none; the sudo and the pane user the pane switches to, both "" where
// panes run as the daemon's own user; and the inner command the shim runs, already quoted for the
// pane's shell.
type shimCommand struct {
	tmux           string
	socket         string
	path           string
	workspace      string
	legion         string
	streamAddress  string
	bootTokenFile  string
	providerEnvDir string
	sudo           string
	paneUser       string
	inner          string
}

// shimShellCommand is the pane's shell command: the window's ownership marker, the pane's PATH
// exported, and then `legion worker-shim`, which the shell execs, dialing the daemon's stream
// listener with the pane's boot token file around the inner command (runtime-tmux.ts:589-601).
// With provider keys, the shim is also pointed at the daemon-held directory whose files it
// exports into OMP's environment alone (`--provider-env-dir`); "" passes no such flag.
//
// tmux is the absolute tmux boot resolved (Options.TmuxPath, from the daemon's resolveTmux), so
// the marker runs the very tmux whose server the daemon drives, whatever the pane's own PATH
// leads with.
//
// sudo and paneUser are the sudo boot resolved and the name of the deployment's pane user
// (Options.PaneUser), and the shell then execs `<sudo> -n -E -H -u <paneUser> --` before the
// shim, so the shim, the agent and every tool they run are that user's. An empty sudo is a
// deployment whose panes run as the daemon's own user, and the command has no sudo part.
// `-n` because the daemon answers no password prompt, `-E` because the pane environment the
// daemon computed for that user is what the pane must hold (the operator's rule grants SETENV),
// and `-H` because the pane's HOME is the pane user's own. The marker stands ahead of the
// switch and runs as the daemon: only the daemon's own user reaches its private tmux server.
//
// PATH is exported here because it cannot ride a -e pair: tmux copies the -e pairs into a new
// pane's environment and then replaces PATH from the spawning client's own (spawn.c, "The session
// one is replaced from the client if there is one"), so a `-e PATH=…` never reaches a pane
// (runtime-tmux.ts:603-618). An empty path exports nothing and passes no `--path`.
// The shim is told the same PATH again, since what sets it for the pane's own process is the
// export alone, and a switch to the pane's Unix user replaces it (sudo's secure_path).
//
// The shell execs the shim rather than running it as a child, so the pane's root process is the
// shim itself: one process fewer to signal, and the pid tmux reports is the process whose command
// line names the harness (verifyPane's runsAgent, which reads the shim's own argv). Under a pane
// user that pid is sudo's, which execs the shim where it starts no PAM session and no pty, and
// whose own command line names the shim either way. The workspace rides as `--dir` in place of a
// `cd`, so the shim is what changes directory, under the pane user where there is one.
//
// The inner command is spliced in unquoted on purpose: its words are already quoted for the pane's
// shell, which word-splits them, so the shim receives OMP's argv, not one string. The pane
// marks its own window before it starts the shim: a crash after new-window created the pane but
// before the daemon received its report leaves an ownership marker the next daemon can reap.
func shimShellCommand(c shimCommand) string {
	marker := shellprefix.Word(c.tmux) + " set-option -w -t \"$TMUX_PANE\" @legion_owner " + shellprefix.Word(c.socket) + " && "
	export, pathFlag := "", ""
	if c.path != "" {
		export = "export PATH=" + shellprefix.Word(c.path) + " && "
		pathFlag = " --path " + shellprefix.Word(c.path)
	}
	switchUser := ""
	if c.sudo != "" {
		switchUser = shellprefix.Word(c.sudo) + " -n -E -H -u " + shellprefix.Word(c.paneUser) + " -- "
	}
	providerEnv := ""
	if c.providerEnvDir != "" {
		providerEnv = " --provider-env-dir " + shellprefix.Word(c.providerEnvDir)
	}
	return marker + export + "exec " + switchUser + shellprefix.Word(c.legion) +
		" worker-shim" + pathFlag + " --dir " + shellprefix.Word(c.workspace) +
		" --connect " + shellprefix.Word(c.streamAddress) +
		" --boot-token-file " + shellprefix.Word(c.bootTokenFile) + providerEnv +
		" -- " + c.inner
}
