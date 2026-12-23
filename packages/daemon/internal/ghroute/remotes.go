package ghroute

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// Remote is one line of the working directory's git remotes that gh reads to find the
// repository of a command naming none: a URL line, a remote's fetch or push (push) URL as `git
// remote -v` prints it, or a marker line (marker), a gh-resolved setting, gh's default marker
// (`gh repo set-default`'s), as `git config --get-regexp` prints it: its key, its value
// (resolved), "base" for the remote's own repository or [HOST/]OWNER/REPO for another, and whether
// git printed a value at all (valued), which it does not for a key set with none. name is the
// remote's, for a marker line its key without `remote.` and `.gh-resolved`.
type Remote struct {
	name          string
	url           string
	push          bool
	marker        bool
	key, resolved string
	valued        bool
}

func markerLine(line string) Remote {
	key, value, valued := strings.Cut(line, " ")
	name := strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".gh-resolved")
	return Remote{name: name, marker: true, key: key, resolved: value, valued: valued}
}

func (r Remote) what() string {
	if r.marker {
		return fmt.Sprintf("remote.%s.gh-resolved %s", r.name, markerShown(r.resolved))
	}
	if owner, _, _ := r.repository(); owner == "" {
		return fmt.Sprintf("remote %q %s", r.name, redact.URLNotPrinted)
	}
	return fmt.Sprintf("remote %q (%s)", r.name, remoteShown(r.url))
}

func markerShown(value string) string {
	if value == "" || value == "base" {
		return value
	}
	if owner, name, ok := strings.Cut(value, "/"); ok && ghconfig.IsOwner(strings.ToLower(owner)) && ghrepo.IsName(strings.TrimSuffix(name, ".git")) {
		return value
	}
	return redact.URLNotPrinted
}

func remoteShown(raw string) string {
	if !strings.ContainsAny(raw, ":@?#") {
		return raw
	}
	u, err := ghParseGitURL(raw)
	if err != nil {
		return redact.URLNotPrinted
	}
	return redact.URL(u.String())
}

var ghRemoteSchemes = []string{"ssh:", "git+ssh:", "git:", "http:", "git+https:", "https:", "ftp:", "ftps:", "file:"}

func ghParseGitURL(raw string) (*url.URL, error) {
	known := slices.ContainsFunc(ghRemoteSchemes, func(scheme string) bool { return strings.HasPrefix(raw, scheme) })
	if !known && strings.Contains(raw, ":") && !strings.Contains(raw, `\`) {
		raw = "ssh://" + strings.Replace(raw, ":", "/", 1)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "git+https":
		u.Scheme = "https"
	case "git+ssh":
		u.Scheme = "ssh"
	}
	if u.Scheme == "ssh" {
		if strings.HasPrefix(u.Path, "//") {
			u.Path = strings.TrimPrefix(u.Path, "/")
		}
		u.Host = strings.TrimSuffix(u.Host, ":"+u.Port())
	}
	return u, nil
}

func (r Remote) repository() (owner, repo, why string) {
	if r.marker {
		if r.resolved == "" || r.resolved == "base" {
			return "", "", ""
		}
		owner, repo, err := repositoryTarget(r.resolved, "", false)
		if err != nil {
			return "", "", "names no github.com repository this can read"
		}
		return owner, repo, ""
	}
	u, err := ghParseGitURL(r.url)
	switch {
	case err != nil:
		return "", "", "is a URL this cannot read as gh does"
	case u.Hostname() == "":
		return "", "", ""
	case !isASCII(u.Hostname()):
		return "", "", "is a remote whose host holds a letter beyond ASCII, which gh may lower to github.com"
	case u.Scheme == "ssh" && !isGitHubHost(u.Hostname()):
		return "", "", "is an ssh remote whose host gh may read as github.com through ssh's configuration"
	case !isGitHubHost(u.Hostname()):
		return "", "", ""
	}
	parts := strings.SplitN(strings.Trim(u.Path, "/"), "/", 3)
	if owner = strings.ToLower(parts[0]); len(parts) != 2 || parts[1] == "" || !ghconfig.IsOwner(owner) || !ghrepo.IsName(strings.TrimSuffix(parts[1], ".git")) {
		return "", "", "names no OWNER/REPO whose owner is a GitHub login and whose name is a repository name"
	}
	return owner, parts[1], ""
}

func (r Remote) isPlainGitHubURL() bool {
	u, err := ghParseGitURL(r.url)
	if err != nil || u.Scheme == "ssh" || !isASCII(u.Hostname()) || strings.ToLower(strings.TrimPrefix(u.Hostname(), "www.")) != "github.com" {
		return false
	}
	owner, _, _ := r.repository()
	return owner != ""
}

func (r Remote) readsAsMarker() bool {
	_, rest, named := strings.Cut(r.key, ".")
	remote, _, _ := strings.Cut(rest, ".")
	return r.valued && named && (r.resolved != "" || remote == "origin")
}

func markedOrigin(remotes []Remote) (fetch int, ok bool) {
	var marker Remote
	markers, fetches := 0, 0
	for i, remote := range remotes {
		switch {
		case remote.marker && remote.readsAsMarker():
			markers++
			marker = remote
		case !remote.marker && !remote.push && remote.name == "origin":
			fetches++
			fetch = i
		}
	}
	return fetch, markers == 1 && marker.key == "remote.origin.gh-resolved" && marker.resolved == "base" &&
		fetches == 1 && remotes[fetch].isPlainGitHubURL()
}

var gitRemoteLine = regexp.MustCompile(`^([^\t]+)\t([^\t\n\f\r ]+) \((fetch|push)\)( \[[^\t\n\f\r ]+\])?$`)

var ghRemoteLine = regexp.MustCompile(`(.+)\s+(.+)\s+\((push|fetch)\)`)

// ReadGitRemotes is the working directory's git remotes as gh reads them, with git itself run
// under env, the environment gh runs with (cmd/legion's ghChildEnviron), so it reads the
// repository, the remotes and the configuration gh's own git reads, and no GIT_DIR, global file
// or url.<base>.insteadOf of the caller's that gh's git never sees: every fetch and push URL `git
// remote -v` prints, each with its kind, a partial clone's fetch line included (git prints the
// remote's filter after it, `(fetch) [blob:none]`), and every gh-resolved line `git config
// --get-regexp` prints (markerLine); none for a directory that is no git repository, or where no
// git runs, since gh then reads none either. A URL line is read only when it has git's shape
// (gitRemoteLine, a filter on a fetch line alone) and gh's own reading of it (ghRemoteLine) names
// the same remote, URL and kind; any other line is refused, since gh could act on a repository
// this reading never counted. Both reads run under ctx (gitLines).
func ReadGitRemotes(ctx context.Context, env []string) ([]Remote, error) {
	lines, err := gitLines(ctx, env, "remote", "-v")
	if err != nil {
		return nil, err
	}
	var remotes []Remote
	for _, line := range lines {
		git := gitRemoteLine.FindStringSubmatch(line)
		gh := ghRemoteLine.FindStringSubmatch(line)
		if git == nil || (git[3] == "push" && git[4] != "") || gh == nil ||
			strings.TrimSpace(gh[1]) != git[1] || strings.TrimSpace(gh[2]) != git[2] || gh[3] != git[3] {
			name, _, tabbed := strings.Cut(line, "\t")
			if !tabbed {
				return nil, errors.New("git remote -v printed a line with no tab, which legion gh cannot read as gh does; the line is not printed")
			}
			return nil, fmt.Errorf("git remote -v printed a line for the remote %q that legion gh cannot read as gh does (its URL or filter holds whitespace, or it has no git's shape); the line is not printed", name)
		}
		remotes = append(remotes, Remote{name: git[1], url: git[2], push: git[3] == "push"})
	}
	if lines == nil {
		return nil, nil
	}
	resolved, err := gitLines(ctx, env, "config", "--get-regexp", `^remote\..*\.gh-resolved$`)
	if err != nil {
		return nil, err
	}
	for _, line := range resolved {
		remotes = append(remotes, markerLine(line))
	}
	return remotes, nil
}

// ReadGitBranch reads the branch used by gh api to expand its branch placeholder.
func ReadGitBranch(ctx context.Context, env []string) (string, error) {
	lines, err := gitLines(ctx, env, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || len(lines) != 1 {
		return "", errors.New("cannot read the current branch")
	}
	return strings.TrimPrefix(lines[0], "refs/heads/"), nil
}

// GitReadBound is the longest `legion gh` waits for one of the git reads it makes of the
// repository before gh runs: the configuration read (cmd/legion's ghRepoGitConfigRefusal) and the
// remotes and their markers (gitLines). Each reads a few files of the repository and answers in
// milliseconds. A git that has not answered in 30 s waits on something it will not get, a
// configuration on a mount that hangs or a git wrapper that waits, and the person running `legion
// gh` gets the read's refusal, which sends nothing, rather than a call that never returns; 30 s is
// room for a loaded machine. It is a variable so that a test binary can give it its own deadline
// (programbound), and exported so that both reads take this one bound.
var GitReadBound = 30 * time.Second

func init() {
	programbound.Register(&GitReadBound)
}

func gitLines(ctx context.Context, env []string, args ...string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, programbound.Of(&GitReadBound))
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	procgroup.Configure(cmd)
	cmd.Env = append(env[:len(env):len(env)], "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil, fmt.Errorf("git %s exited, but something it started still held its output %s later, so what was read may be cut short", strings.Join(args, " "), procgroup.WaitDelayNow())
	}
	end := procgroup.Ended(err)
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return nil, nil
	case end.Ran() && strings.Contains(stderr.String(), "not a git repository"):
		return nil, nil
	case args[0] == "config" && end.ExitedWith(1):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	var lines []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	if lines == nil {
		lines = []string{}
	}
	return lines, nil
}
