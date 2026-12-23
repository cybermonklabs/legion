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

func (r *Runtime) paneLaunchPath() string {
	return launchPath(cmp.Or(r.operatorEnv["PATH"], r.paneEnv["PATH"]), workerbin.LauncherDir(r.stateDir))
}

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

func spokenList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}
