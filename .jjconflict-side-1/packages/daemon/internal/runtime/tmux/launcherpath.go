package tmux

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
)

// wrappedTools are the three programs the daemon writes a wrapper for into its launcher directory
// (workerbin.Install): a pane's gh is `legion gh`, which hands the real gh the GitHub App token of
// the repository's owner, and its git and its jj are `legion git --after` and `legion jj --after`,
// which add the session trailers and run the push through the leak guard. One of the three found
// on PATH before that directory answers in their place.
var wrappedTools = []string{"gh", "git", "jj"}

// CheckLauncherFirst refuses a PATH that is not led by the daemon's launcher directory under the
// state directory stateDir (workerbin.LauncherDir), the one the daemon's own boot and
// `legion config check` hold both the daemon's PATH and `runtime.tmux.pane_env`'s to. It names
// the directory when the PATH does not hold it at all, and otherwise the entry that leads instead,
// with every directory before the launcher directory that holds a gh, a git or a jj, since those
// are the programs a pane would run in place of the wrappers.
//
// First, and not merely present: a launch prefix that runs `mise x` keeps only the first entry of
// the pane's PATH ahead of the directories mise prepends (omplaunch.keepPathHead), so a gh, git or
// jj in a mise directory would precede the wrappers; and PI_SHELL_PREFIX covers the agent's bash
// tool alone, so a Claude Code pane and Oh My Pi's own plugins read PATH itself.
//
// It reads paths and stats nothing inside the launcher directory: the first boot of a deployment
// runs this check before workerbin.Install has written a single wrapper there, and a daemon whose
// PATH is right must start and write them rather than refuse. The directories before it are
// stated, for the reason's text alone.
func CheckLauncherFirst(path, stateDir string) error {
	launcher := workerbin.LauncherDir(stateDir)
	entries := filepath.SplitList(path)
	at := slices.IndexFunc(entries, func(entry string) bool { return filepath.Clean(entry) == launcher })
	switch {
	case at < 0:
		return fmt.Errorf("does not hold the daemon's launcher directory %s, which must be its first entry: every pane's gh, git and jj are the wrappers the daemon writes there, and an agent finds them on PATH; lead this PATH with %s (docs/deployment.md, \"What a pane's gh, git and jj are\")", launcher, launcher)
	case at > 0:
		return fmt.Errorf("leads with %s, not the daemon's launcher directory %s%s: every pane's gh, git and jj are the wrappers the daemon writes there, and an agent finds them on PATH; lead this PATH with %s (docs/deployment.md, \"What a pane's gh, git and jj are\")",
			entries[0], launcher, shadowingTheWrappers(entries[:at]), launcher)
	}
	return nil
}

// launchPath is the PATH a launch's pane exports and tells its shim (shimShellCommand): the
// launcher directory first, then the pane's own PATH — panePath, the operator's
// `runtime.tmux.pane_env` PATH where they set one and the daemon's own as the pane environment
// carries it where they set none — with the launcher directory removed so it leads once.
//
// The launcher directory always leads, so a pane's gh, git and jj stay the wrappers that directory
// holds and nothing an operator adds answers first (CheckLauncherFirst, which boot holds the
// daemon's PATH and `pane_env`'s to). Every other entry of panePath keeps its place, duplicates
// and all.
func launchPath(panePath, launcher string) string {
	dirs := filepath.SplitList(panePath)
	entries := append(make([]string, 0, 1+len(dirs)), launcher)
	for _, dir := range dirs {
		if filepath.Clean(dir) != launcher {
			entries = append(entries, dir)
		}
	}
	return strings.Join(entries, string(filepath.ListSeparator))
}

// paneLaunchPath is the PATH r's launches give their panes (launchPath): the launcher directory
// under r's state directory first, then the pane's own PATH, which is the operator's
// `runtime.tmux.pane_env` PATH where they set one and the daemon's own as the pane environment
// carries it where they set none.
func (r *Runtime) paneLaunchPath() string {
	return launchPath(cmp.Or(r.operatorEnv["PATH"], r.paneEnv["PATH"]), workerbin.LauncherDir(r.stateDir))
}

// shadowingTheWrappers is the parenthesis the refusal carries when a directory before the launcher
// directory holds a gh, a git or a jj: that directory and what it holds, each of them a program a
// pane would run in place of the wrapper. It is empty when none of the entries holds one, which is
// still a refusal — the next installation in such a directory would be answered first.
//
// Each entry is read as the resolver that answers a pane's own tool reads it (lookpath.On, one
// entry at a time): an executable file wins, and a relative entry is passed over and never
// stated, since what it names is the directory the daemon happens to run in, which is nothing
// this refusal can tell an operator about.
func shadowingTheWrappers(before []string) string {
	var said []string
	for _, dir := range before {
		var holds []string
		for _, tool := range wrappedTools {
			if _, found := lookpath.On(dir, tool); found {
				holds = append(holds, "a "+tool)
			}
		}
		if len(holds) > 0 {
			said = append(said, dir+" holds "+spokenList(holds))
		}
	}
	if len(said) == 0 {
		return ""
	}
	return " (" + strings.Join(said, "; ") + ")"
}

// spokenList is words as a sentence names them: `a gh`, `a gh and a git`, `a gh, a git and a jj`.
func spokenList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}
