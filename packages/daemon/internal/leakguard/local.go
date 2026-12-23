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

// PushNamesReceivePackVar is the environment variable the pod's git wrapper
// (packages/daemon/docker/git) exports to 1 before it runs the real git for a push whose command
// line can name its own receive-pack program: any argument after the subcommand matching `--<P>` or
// `--<P>=<value>` where `<P>` is a non-empty prefix of `receive-pack` or of `exec`. git hands its
// environment to the pre-push hook, where Guard.writesOnlyToItsURL reads the variable being set —
// with any value, empty included — as a push that can write somewhere other than its URL: one
// Guard.StaysLocal does not clear as local. The wrapper never unsets it, so a caller that sets it
// by hand changes only that: the push is not cleared.
const PushNamesReceivePackVar = "LEGION_PUSH_NAMES_RECEIVE_PACK"

const execPathVar = "GIT_EXEC_PATH"

// StaysLocal is whether the push git hands the pre-push hook — to url, from the repository git runs
// the hook in, which dir and the guard's environment name together (a GIT_DIR there names it from
// any directory, as `jj git push` does) — can only write to a path on this machine, so that the
// hook clears it with no check: it copies bytes that are already on this machine's disk, and a
// later push of them to a host goes through the hook again. It answers true only when every one of
// these holds, and false when any read it makes fails, so a push it cannot read is guarded:
//
//   - url begins with `/`, `./`, `../` or `file:///` and holds no `::` (localURL), an allowlist
//     rather than a parse that looks for a host: the scp-like `git@github.com:o/n` holds no `://`,
//     `<transport>::<address>` runs a remote helper, and git 2.47.3 pushed to
//     `file://localhost/<path>` and `file://otherhost/<path>` as local paths, which stay guarded
//     because no push needs them (git-push(1), "GIT URLS"; measured by dispatch://INFRA-3309's
//     architect on 2026-11-13).
//   - The push can write only to url (writesOnlyToItsURL): the guard's environment carries no
//     mark of the git wrapper's, git's exec path is its own, and every GIT_ name of that
//     environment and every key of the configuration's section remote is one the guard knows
//     (knowsEveryInput), which leaves out a remote's own receive-pack program and remote helper,
//     and every key of that section with no remote's name or an empty one.
//   - Every remote of the repository has a URL, and each URL `git remote get-url --all` and `git
//     remote get-url --push --all` print for it is one localURL takes. Those print the URL after
//     url.<base>.insteadOf, pushInsteadOf and remote.<name>.pushurl, which is the URL git hands
//     the hook (measured by dispatch://INFRA-3309's architect), so a local URL a rewrite sends to a
//     host reads as that host. This is the shared check's own rule for a checkout, made narrower:
//     its hook sweep leaves with no hook a checkout whose every remote is a local repository, and
//     this keeps guarded a checkout that also has a remote at any host, GitHub's or another.
//     The remotes are the names `git remote` prints and the files under the repository's legacy
//     remotes and branches directories (remoteNames).
//
// Its git reads after ownExecPath's go through Guard.git in dir, with the package's pins and the
// guard's environment, but for the read of the configuration (Guard.pushConfiguration), which takes
// GIT_CONFIG out of that environment. It resolves no shared check and reads no commit.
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
	names := strings.Fields(out)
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
