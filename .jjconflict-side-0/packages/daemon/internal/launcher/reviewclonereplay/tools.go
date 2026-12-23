package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/launcher"
)

// tools are the image's compiled git and jj, as role-init takes them (launcher.CompiledOnPath).
type tools struct{ git, jj string }

func imageTools() (tools, error) {
	t := tools{git: launcher.CompiledOnPath("git"), jj: launcher.CompiledOnPath("jj")}
	if t.git == "" || t.jj == "" {
		return tools{}, fmt.Errorf("PATH (%s) holds no compiled git or no compiled jj: git %q, jj %q", os.Getenv("PATH"), t.git, t.jj)
	}
	return t, nil
}

// path is role-init's PATH in a launch that forces no failure, and that of the harness's reads of
// the review clone after a launch: the directories of the image's compiled git and jj first, then
// /usr/bin and /bin.
func (t tools) path() string { return searchPath(filepath.Dir(t.git), filepath.Dir(t.jj)) }

// statePath is the PATH of every git and jj the state step runs: the directory of the image's
// compiled git first, then /usr/bin and /bin, and no directory of jj's, which the step runs by its
// path.
func (t tools) statePath() string { return searchPath(filepath.Dir(t.git)) }

// searchPath is a PATH of first, then /usr/bin and /bin, each directory once.
func searchPath(first ...string) string {
	var dirs []string
	for _, dir := range append(first, "/usr/bin", "/bin") {
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

// harnessEnv is the environment of the harness's own git and jj: PATH, a scenario-owned home
// with jj's configuration, state and cache directories, and an empty JJ_CONFIG file.
// It reads no global or system Git configuration, allows only file transport, and supplies
// the fixture's author and committer identity.
func harnessEnv(path, home string) []string {
	return []string{
		"PATH=" + path, "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file",
		"GIT_AUTHOR_NAME=reviewclonereplay", "GIT_AUTHOR_EMAIL=reviewclonereplay@example.invalid",
		"GIT_COMMITTER_NAME=reviewclonereplay", "GIT_COMMITTER_EMAIL=reviewclonereplay@example.invalid",
		"JJ_USER=reviewclonereplay", "JJ_EMAIL=reviewclonereplay@example.invalid",
		"JJ_CONFIG=" + filepath.Join(home, "jj-config.toml"),
	}
}

// inspectEnv is env for a git that reads what a clone holds alone: it fetches nothing the clone
// lacks from its promisor remote, so a read of a commit the clone lacks answers that it lacks it.
func inspectEnv(env []string) []string { return append(slices.Clone(env), "GIT_NO_LAZY_FETCH=1") }

// provisionEnv preserves the clone-era fixture's Git configuration independently of production:
// no global or system configuration, the four pack limits, no fsmonitor, hooks or automatic
// maintenance, and file transport alone. GIT_NO_LAZY_FETCH stays unset so the legacy refresh
// fetch can fetch missing objects lazily.
func provisionEnv() []string {
	pairs := [...][2]string{
		{"core.packedGitWindowSize", "32m"},
		{"core.packedGitLimit", "256m"},
		{"pack.windowMemory", "64m"},
		{"core.deltaBaseCacheLimit", "64m"},
		{"core.fsmonitor", "false"},
		{"core.hooksPath", "/dev/null"},
		{"gc.auto", "0"},
		{"maintenance.auto", "false"},
	}
	env := make([]string, 0, 4+2*len(pairs))
	env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT="+strconv.Itoa(len(pairs)))
	for i, pair := range pairs {
		index := strconv.Itoa(i)
		env = append(env, "GIT_CONFIG_KEY_"+index+"="+pair[0], "GIT_CONFIG_VALUE_"+index+"="+pair[1])
	}
	return append(env, "GIT_ALLOW_PROTOCOL=file")
}

// run runs argv in dir under env and answers its standard output, trimmed. A failure names the
// command, its directory and everything it printed.
func run(env []string, dir string, argv ...string) (string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s in %s: %w: %s", strings.Join(argv, " "), dir, err, strings.TrimSpace(stdout.String()+stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// steps runs one step after another and keeps the first failure: once a step has failed, every
// later one does nothing and a command answers "".
type steps struct {
	env []string
	err error
}

func (s *steps) run(dir string, argv ...string) string { return s.runIn(s.env, dir, argv...) }

// runIn is run under env in place of the steps' own.
func (s *steps) runIn(env []string, dir string, argv ...string) string {
	if s.err != nil {
		return ""
	}
	out, err := run(env, dir, argv...)
	s.err = err
	return out
}

func (s *steps) do(what string, step func() error) {
	if s.err != nil {
		return
	}
	if err := step(); err != nil {
		s.err = fmt.Errorf("%s: %w", what, err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// keepEnds is text, or its first and last outputKept bytes where it is longer than twice that.
func keepEnds(text string) string {
	if len(text) <= 2*outputKept {
		return text
	}
	return text[:outputKept] + "\n… (" + strconv.Itoa(len(text)-2*outputKept) + " bytes left out; the log holds them) …\n" + text[len(text)-outputKept:]
}

// copyTree copies from to to with `cp -a`, which keeps every mode, link and time.
func copyTree(from, to string) error {
	if out, err := exec.Command("cp", "-a", from, to).CombinedOutput(); err != nil {
		return fmt.Errorf("cp -a %s %s: %w: %s", from, to, err, strings.TrimSpace(string(out)))
	}
	return nil
}
