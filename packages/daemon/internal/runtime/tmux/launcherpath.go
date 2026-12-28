package tmux

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/lookpath"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/workerbin"
)

var wrappedTools = []string{"gh", "git", "jj"}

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
