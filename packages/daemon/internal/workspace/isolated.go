package workspace

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The isolated save: the push the pod's launcher makes once every role's process has stopped, with
// a credential minted for that save alone. The clone's whole configuration is a role's to write,
// and a credential helper, a hook, a proxy or a URL rewrite in it would run with the token, or send
// the push and the token somewhere else. So the push reads none of it: it runs from a bare
// repository of the save's own (IsolatedOrigin), whose objects come from the clone through
// objects/info/alternates and nothing else does, to origin's URL as the daemon names it rather than
// a remote's name the clone's configuration could rewrite, with a global configuration file of the
// save's own and no system file (IsolatedGitEnv). CheckCloneConfig is a second line in front of
// that push: a clone whose own configuration names any such key is refused, by the key, before
// anything is pushed.

// IsolatedOrigin reaches origin at URL from Repo, a bare repository of the save's own that reads
// the clone's objects (objects/info/alternates) and no other part of the clone. Run runs one git
// command in the isolated environment (IsolatedGitEnv), Git being the git binary's path.
type IsolatedOrigin struct {
	Run       func(args ...string) (string, error)
	Git, Repo string
	URL       string
}

// OpenIsolatedOrigin makes repo, a bare repository of the save's own, whose objects are the
// clone's at cloneGitDir (objects/info/alternates naming the clone's object store), and answers
// the origin it pushes to url from. repo must not exist yet: a repository the save did not make
// could hold configuration of someone else's.
func OpenIsolatedOrigin(run func(args ...string) (string, error), git, repo, cloneGitDir, url string) (IsolatedOrigin, error) {
	if !filepath.IsAbs(repo) || !filepath.IsAbs(cloneGitDir) {
		return IsolatedOrigin{}, fmt.Errorf("the isolated save's repository %q and the clone's git directory %q must be absolute paths", repo, cloneGitDir)
	}
	if url == "" {
		return IsolatedOrigin{}, fmt.Errorf("the isolated save names no URL of origin")
	}
	if _, err := os.Lstat(repo); err == nil {
		return IsolatedOrigin{}, fmt.Errorf("the isolated save's repository %s already exists", repo)
	}
	if _, err := run(git, "init", "--bare", "--quiet", repo); err != nil {
		return IsolatedOrigin{}, fmt.Errorf("make the isolated save's repository: %w", err)
	}
	alternates := filepath.Join(repo, "objects", "info", "alternates")
	if err := os.WriteFile(alternates, []byte(filepath.Join(cloneGitDir, "objects")+"\n"), 0o600); err != nil {
		return IsolatedOrigin{}, fmt.Errorf("point the isolated save's repository at the clone's objects: %w", err)
	}
	return IsolatedOrigin{Run: run, Git: git, Repo: repo, URL: url}, nil
}

func (o IsolatedOrigin) SavedRefs(issue string) (map[string]string, error) {
	listed, err := o.Run(o.Git, "--git-dir="+o.Repo, "ls-remote", o.URL, SavedRef(issue, "")+"*")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, line := range OutputLines(listed) {
		if commit, ref, ok := strings.Cut(line, "\t"); ok {
			refs[ref] = commit
		}
	}
	return refs, nil
}

func (o IsolatedOrigin) Push(copies []SavedCopy) error {
	_, err := o.Run(append([]string{o.Git, "--git-dir=" + o.Repo, "push", "--quiet", "--no-verify", o.URL}, pushSpecs(copies)...)...)
	return err
}

// IsolatedGitEnv is the whole environment of the isolated save's git: path for PATH; home, a
// directory of the save's own, for every place git reads a configuration or a state from; global,
// a file of the save's own, as the one global configuration (GIT_CONFIG_GLOBAL), and no system file
// at all (GIT_CONFIG_NOSYSTEM); no prompt; and, set from the environment where every configuration
// file is read before it, no credential helper, no askpass program and, for a token, the header
// that carries it to GitHub as a basic credential (GIT_CONFIG_COUNT). No variable of the caller's
// reaches git, and the token reaches no file and no command line.
func IsolatedGitEnv(path, home, global, token string) []string {
	settings := [][2]string{{"credential.helper", ""}, {"core.askPass", ""}}
	if token != "" {
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		settings = append(settings, [2]string{"http.extraHeader", "Authorization: Basic " + basic})
	}
	env := []string{
		"PATH=" + path,
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"GIT_CONFIG_GLOBAL=" + global,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_GRAFT_FILE=" + filepath.Join(home, "no-grafts"),
		fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(settings)),
	}
	for i, setting := range settings {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, setting[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, setting[1]))
	}
	return env
}

// reachingKeys are the keys of a clone's own configuration that CheckCloneConfig refuses, each a
// pattern over git's lower-cased key name: a credential helper or any credential setting, a rewrite
// of a URL, a proxy, a hooks directory, a program git runs (a file monitor, a pager, an ssh
// command), a protocol allowed past git's defaults, the server-side settings of an upload or a
// receive, and an include, which would bring any of them in from another file.
var reachingKeys = []*regexp.Regexp{
	regexp.MustCompile(`^credential\.`),
	regexp.MustCompile(`^url\..*\.(push)?insteadof$`),
	regexp.MustCompile(`^core\..*proxy$`),
	regexp.MustCompile(`^http\..*proxy$`),
	regexp.MustCompile(`\.hookspath$`),
	regexp.MustCompile(`^core\.(fsmonitor|pager|sshcommand|askpass|editor)$`),
	regexp.MustCompile(`^protocol\.(.*\.)?allow$`),
	regexp.MustCompile(`^uploadpack\.`),
	regexp.MustCompile(`^receive\.`),
	regexp.MustCompile(`^include\.`),
	regexp.MustCompile(`^includeif\.`),
}

// CheckCloneConfig refuses a save from a clone whose own configuration — config and, where the
// clone keeps one, config.worktree, in its git directory cloneGitDir — names a key that could reach
// a push (reachingKeys), naming each key it found. It reads the files as text through git with the
// isolated environment run runs in, following no include. The isolated push reads none of that
// configuration; this is the check in front of it, and it fails closed: a configuration it cannot
// read is refused too.
func CheckCloneConfig(run func(args ...string) (string, error), git, cloneGitDir string) error {
	var found []string
	for _, name := range []string{"config", "config.worktree"} {
		file := filepath.Join(cloneGitDir, name)
		if _, err := os.Lstat(file); err != nil {
			if os.IsNotExist(err) && name != "config" {
				continue
			}
			return fmt.Errorf("the clone's configuration %s cannot be read, so the save is refused: %w", file, err)
		}
		listed, err := run(git, "config", "--file", file, "--no-includes", "--name-only", "--list")
		if err != nil {
			return fmt.Errorf("the clone's configuration %s cannot be read, so the save is refused: %w", file, err)
		}
		for _, key := range OutputLines(listed) {
			key = strings.ToLower(key)
			if slices.ContainsFunc(reachingKeys, func(pattern *regexp.Regexp) bool { return pattern.MatchString(key) }) && !slices.Contains(found, key) {
				found = append(found, key)
			}
		}
	}
	if len(found) > 0 {
		return fmt.Errorf("the clone's own configuration names %s, which could reach a push, so the save is refused and the pod kept: remove it from the clone's configuration, then save again",
			strings.Join(found, ", "))
	}
	return nil
}
