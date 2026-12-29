package leakguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
)

const PushNamesReceivePackVar = "LEGION_PUSH_NAMES_RECEIVE_PACK"

const execPathVar = "GIT_EXEC_PATH"

func (g *Guard) StaysLocal(ctx context.Context, dir, url string) bool {
	if !localURL(url) || !g.writesOnlyToItsURL(ctx, dir, url) {
		return false
	}
	names, err := g.remoteNames(ctx, dir)
	if err != nil {
		return false
	}
	for _, name := range names {
		if !g.remoteStaysLocal(ctx, dir, name) {
			return false
		}
	}
	return true
}

func (g *Guard) writesOnlyToItsURL(ctx context.Context, dir, url string) bool {
	base := g.base()
	if !g.receivesAtItsURL(ctx, dir, url, base) {
		return false
	}
	config, err := g.pushConfiguration(ctx, dir)
	if err != nil {
		return false
	}
	if !knowsEveryInput(base, config) {
		return false
	}
	return true
}

func (g *Guard) receivesAtItsURL(ctx context.Context, dir, url string, base []string) bool {
	if _, marked := lookup(base, PushNamesReceivePackVar); marked || strings.Contains(url, "::") {
		return false
	}
	return g.ownExecPath(ctx, dir, base)
}

func localURL(url string) bool {
	if strings.Contains(url, "::") {
		return false
	}
	for _, prefix := range []string{"/", "./", "../", "file:///"} {
		if strings.HasPrefix(url, prefix) {
			return true
		}
	}
	return false
}

func (g *Guard) ownExecPath(ctx context.Context, dir string, base []string) bool {
	named, set := lookup(base, execPathVar)
	if !set {
		return true
	}
	named = filepath.Clean(named)
	searchPath := strings.Join(slices.DeleteFunc(filepath.SplitList(value(base, "PATH")), func(entry string) bool {
		return filepath.Clean(entry) == named
	}), string(os.PathListSeparator))
	git, ok := lookpath.On(searchPath, "git")
	if !ok {
		return false
	}
	var stderr bytes.Buffer
	status, out, err := g.run(ctx, child{
		argv:    []string{git, "--exec-path"},
		dir:     dir,
		env:     []string{"PATH=" + searchPath},
		inherit: withoutExecPath,
		stderr:  &stderr,
	})
	if err != nil || status != 0 {
		return false
	}
	own, ok := strings.CutSuffix(out, "\n")
	return ok && own != "" && !strings.Contains(own, "\n") && filepath.Clean(own) == named
}

func withoutExecPath([]string) func(name, value string) bool {
	return func(name, _ string) bool { return name != execPathVar }
}

func (g *Guard) remoteNames(ctx context.Context, dir string) ([]string, error) {
	out, err := g.git(ctx, dir, "remote")
	if err != nil {
		return nil, err
	}
	names := remoteNameList(out)
	paths, err := g.git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "remotes", "--git-path", "branches")
	if err != nil {
		return nil, err
	}
	legacy := strings.Split(strings.TrimSuffix(paths, "\n"), "\n")
	if len(legacy) != 2 {
		return nil, fmt.Errorf("git rev-parse printed %q, want the remotes and the branches directories", paths)
	}
	for _, path := range legacy {
		entries, err := os.ReadDir(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				names = append(names, entry.Name())
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

func remoteNameList(out string) []string {
	return strings.FieldsFunc(out, func(r rune) bool { return r == '\n' })
}

func (g *Guard) remoteStaysLocal(ctx context.Context, dir, name string) bool {
	urls := 0
	for _, args := range [][]string{
		{"remote", "get-url", "--all", "--", name},
		{"remote", "get-url", "--push", "--all", "--", name},
	} {
		out, err := g.git(ctx, dir, args...)
		if err != nil {
			return false
		}
		for line := range strings.Lines(out) {
			if !localURL(strings.TrimSuffix(line, "\n")) {
				return false
			}
			urls++
		}
	}
	return urls > 0
}

func knowsEveryInput(env []string, config string) bool {
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "GIT_") && !knownGitName(name) {
			return false
		}
	}
	for entry := range strings.SplitSeq(config, "\x00") {
		name, _, _ := strings.Cut(entry, "\n")
		key, subsectioned, ok := keyParts(name)
		if !ok || !strings.EqualFold(key.section, "remote") {
			continue
		}
		if !subsectioned || key.subsection == "" || !slices.Contains(knownRemoteKeys, key.variable) {
			return false
		}
	}
	return true
}

type configKey struct{ section, subsection, variable string }

func keyParts(key string) (parts configKey, subsectioned, ok bool) {
	section, rest, found := strings.Cut(key, ".")
	if !found {
		return configKey{}, false, false
	}
	last := strings.LastIndexByte(rest, '.')
	if last < 0 {
		return configKey{section: section, variable: rest}, false, true
	}
	return configKey{section: section, subsection: rest[:last], variable: rest[last+1:]}, true, true
}

func knownGitName(name string) bool {
	for _, known := range knownGitNames {
		if prefix, ok := strings.CutSuffix(known, "*"); ok {
			if strings.HasPrefix(name, prefix) {
				return true
			}
		} else if prefix, ok := strings.CutSuffix(known, "<n>"); ok {
			if digits, ok := strings.CutPrefix(name, prefix); ok && digits != "" && strings.Trim(digits, "0123456789") == "" {
				return true
			}
		} else if name == known {
			return true
		}
	}
	return false
}

var knownGitNames = []string{
	"GIT_DIR", "GIT_WORK_TREE",
	"GIT_EXEC_PATH",
	"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_<n>", "GIT_CONFIG_VALUE_<n>",
	"GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_SYSTEM",
	"GIT_PREFIX",
	"GIT_AUTHOR_*", "GIT_COMMITTER_*",
	"GIT_EDITOR", "GIT_SEQUENCE_EDITOR", "GIT_PAGER", "GIT_TERMINAL_PROMPT",
	"GIT_TRACE*",
	"GIT_ALLOW_PROTOCOL",
	"GIT_SSH_COMMAND", "GIT_SSH",
	"GIT_SSL_NO_VERIFY",
}

var knownRemoteKeys = []string{
	"url", "fetch",
	"pushurl", "push",
	"tagopt",
	"gh-resolved",
	"promisor", "partialclonefilter",
}
