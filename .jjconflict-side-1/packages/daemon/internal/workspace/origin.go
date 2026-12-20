package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/natsurl"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The names the deployment's git origin travels under, from the daemon to each process that
// reaches it: GitBaseURLVariable holds the base URL itself (the runtime's spelling, which refuses
// it as an operator's pane variable), and GitOriginCASecret is the launch secret that carries the
// CA bundle's bytes, which a runtime writes as a file behind GitOriginCAFileVariable, as it writes
// every launch secret (internal/runtime's secretfiles.go). A pod's workspace-init and repository
// cache read the same two variables, the bundle from their provision Secret's file.
const (
	GitBaseURLVariable      = runtime.GitBaseURLVariable
	GitOriginCASecret       = "LEGION_GIT_ORIGIN_CA"
	GitOriginCAFileVariable = GitOriginCASecret + "_FILE"
)

// GitOrigin is where every clone and fetch provisioning makes reaches a repository, and where a
// clone's origin remote points every later fetch and push of its roles: GitHub, or the https base
// URL the operator configures (`git_base_url`), with the CA bundle git trusts for that base alone
// (`git_ca_file`). Each process takes it from the daemon's configuration, through the variables
// above where it runs apart from the daemon. A role runs as the same uid as those processes and
// sets the environment of every git it starts, so this is the deployment's existing defence, not a
// boundary against a role (config.go, "defence"). What it holds is narrower: the bundle reaches git
// only as http.<Base>/.sslCAInfo, which git applies to the URLs under Base and to no other host.
//
// The zero GitOrigin is GitHub with git's own trust, so a deployment that sets neither key gets
// exactly the URLs, the commands and the git environment it got before either existed: URL is
// GitHubURL, trust adds no pair, and configureOrigin runs nothing on a clone that never had one.
type GitOrigin struct {
	// Base is the https base URL with no trailing slash, under which <owner>/<name> is a
	// repository (ParseGitBaseURL); "" is GitHub.
	Base string
	// CAFile is the PEM bundle git trusts for Base alone, at the path this process reads it at;
	// "" for none, and always "" where Base is.
	CAFile string
}

// ParseGitBaseURL is value as a git base URL: an https URL with a host, and with no user
// information, query or fragment, which would otherwise reach every clone's configuration and
// every command line that names a repository, no `@` after its host, where a credential holding a
// `/` written as the user lands with its head read as the host (natsurl.UserinfoPastHost), and no
// `=`, at which git's `-c <key>=<value>` would split the key http.<base>/.sslCAInfo
// (GitOrigin.CAPair); its trailing slashes are dropped. Its refusals name no key: each caller says
// where the value came from.
func ParseGitBaseURL(value string) (string, error) {
	parsed, err := url.Parse(value)
	switch {
	case err != nil || parsed.Opaque != "":
		return "", errors.New("is not a URL")
	case parsed.Scheme != "https":
		return "", errors.New("must be an https:// URL: git reaches a remote over https alone")
	case parsed.Host == "" || parsed.Hostname() == "":
		return "", errors.New("names no host")
	case parsed.User != nil:
		return "", errors.New("must not carry user information: a credential belongs in no URL")
	case natsurl.UserinfoPastHost(parsed):
		return "", errors.New("cannot be read: " + natsurl.UserinfoPastHostReason)
	case parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "":
		return "", errors.New("must not include a query string or fragment")
	}
	base := strings.TrimRight(parsed.String(), "/")
	if strings.Contains(base, "=") {
		return "", errors.New("must not hold `=`, at which git would split the configuration key that names the URL")
	}
	return base, nil
}

// GitOriginFrom is the origin lookup names: GitBaseURLVariable's base, parsed (ParseGitBaseURL),
// and GitOriginCAFileVariable's bundle. Neither set is GitHub, the zero origin. A bundle with no
// base is refused, since a CA trusted for no named host would have nothing to be scoped to, and so
// is a base that ParseGitBaseURL refuses. An empty value is no value.
func GitOriginFrom(lookup func(string) (string, bool)) (GitOrigin, error) {
	base, _ := lookup(GitBaseURLVariable)
	ca, _ := lookup(GitOriginCAFileVariable)
	if base == "" {
		if ca != "" {
			return GitOrigin{}, fmt.Errorf("%s is set and %s is not: a CA bundle is trusted for the git base URL alone", GitOriginCAFileVariable, GitBaseURLVariable)
		}
		return GitOrigin{}, nil
	}
	parsed, err := ParseGitBaseURL(base)
	if err != nil {
		return GitOrigin{}, fmt.Errorf("%s %w", GitBaseURLVariable, err)
	}
	return GitOrigin{Base: parsed, CAFile: ca}, nil
}

// IsZero is whether o is GitHub with git's own trust.
func (o GitOrigin) IsZero() bool { return o.Base == "" }

// URL is repository's remote at the origin: GitHubURL for the zero origin, else
// <Base>/<owner>/<name>.
func (o GitOrigin) URL(repository ghrepo.Repository) string {
	if o.Base == "" {
		return GitHubURL(repository)
	}
	return o.Base + "/" + repository.String()
}

// CAPair is the one git configuration pair that names the origin's CA bundle, and whether there is
// one: http.<Base>/.sslCAInfo, which git applies to the URLs under Base (git-config's
// http.<url>.*, matched by scheme, host, port and path prefix) and to no other. A caller passes it
// on git's command line (`-c`) or in its environment, never in a configuration file it reads.
func (o GitOrigin) CAPair() ([2]string, bool) {
	if o.Base == "" || o.CAFile == "" {
		return [2]string{}, false
	}
	return [2]string{caKey(o.Base), o.CAFile}, true
}

// caKey is the configuration key that names a CA bundle for every URL under base.
func caKey(base string) string {
	return "http." + base + "/.sslCAInfo"
}

// trust is env with the origin's CA bundle added as one more GIT_CONFIG_COUNT pair, after every
// pair env already counts, for a git that reaches the origin from provisioning: env itself, the
// same slice, where the origin names no bundle.
func (o GitOrigin) trust(env []string) []string {
	pair, ok := o.CAPair()
	if !ok {
		return env
	}
	count := 0
	for _, entry := range env {
		if value, found := strings.CutPrefix(entry, "GIT_CONFIG_COUNT="); found {
			if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
				count = parsed
			}
		}
	}
	index := strconv.Itoa(count)
	return merge(env, []string{
		"GIT_CONFIG_COUNT=" + strconv.Itoa(count+1),
		"GIT_CONFIG_KEY_" + index + "=" + pair[0],
		"GIT_CONFIG_VALUE_" + index + "=" + pair[1],
	})
}

// The files a clone keeps of the origin in its own git directory: originBaseName, the base URL the
// clone's configuration was last set for, which says what of that configuration is this setting's
// own; originCAName, the copy of the bundle that configuration names; and originGitHubName, the
// record that this setting added the clone's GitHub remote beside origin (keepGitHubRemote). Every
// role of a pod sees the issue's volume at one path, where the file workspace-init read the bundle
// from is mounted in that container alone, so the clone names its own copy.
const (
	originBaseName   = "legion-origin"
	originCAName     = "legion-origin-ca.pem"
	originGitHubName = "legion-origin-github"
)

// keptOriginCA is the copy of the origin's CA bundle the clone at cloneDir keeps, which its
// configuration names for the base (configureOrigin), and whether the clone keeps one.
func keptOriginCA(cloneDir string) (string, bool) {
	path := filepath.Join(cloneDir, ".git", originCAName)
	if _, err := os.Lstat(path); err != nil {
		return "", false
	}
	return path, true
}

// configureOrigin sets the clone at cloneDir to reach origin, so a clone made before the setting,
// or under another base, takes this one at its next provision: remote.origin.url is origin's URL
// of repository, and where origin names a bundle, a copy of it in the clone's git directory is
// named by http.<Base>/.sslCAInfo in the clone's own configuration, so each later fetch and push
// of the clone, a role's among them, trusts it for that base and no other host. Under a base, the
// clone also keeps a remote of repository on GitHub (keepGitHubRemote), from which gh takes the
// repository of a command in a workspace of the clone that names none: gh reads only remotes on
// github.com. What it removes is this setting's own and nothing else: the CA key of the base the
// clone was last set for, where that base changed or no longer names a bundle, its copy, and,
// where the setting is gone, the GitHub remote it added (dropGitHubRemote) and the base it pointed
// remote.origin.url at, which it points back at GitHub. A clone that was never set for a base (no
// originBaseName and no originGitHubName) under the zero origin runs no command and writes
// nothing.
func configureOrigin(ctx context.Context, run Runner, cloneDir string, repository ghrepo.Repository, origin GitOrigin) error {
	gitDir := filepath.Join(cloneDir, ".git")
	markerPath := filepath.Join(gitDir, originBaseName)
	previous, err := os.ReadFile(markerPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the git origin the clone was last set for: %w", err)
	}
	was := strings.TrimSpace(string(previous))
	addedGitHub, err := pathExists(filepath.Join(gitDir, originGitHubName))
	if err != nil {
		return fmt.Errorf("read whether the git origin added the clone's GitHub remote: %w", err)
	}
	if was == "" && !addedGitHub && origin.IsZero() {
		return nil
	}
	pair, trusts := origin.CAPair()
	if was != "" && (was != origin.Base || !trusts) {
		if err := unsetCloneConfig(ctx, run, cloneDir, caKey(was)); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(gitDir, originCAName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the clone's copy of the origin's CA bundle: %w", err)
		}
	}
	if origin.IsZero() {
		if err := replaceCloneConfig(ctx, run, cloneDir, [][2]string{{"remote.origin.url", GitHubURL(repository)}}); err != nil {
			return err
		}
		if err := dropGitHubRemote(ctx, run, cloneDir, addedGitHub); err != nil {
			return err
		}
		if err := os.Remove(markerPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the record of the clone's git origin: %w", err)
		}
		return nil
	}
	pairs := [][2]string{{"remote.origin.url", origin.URL(repository)}}
	if trusts {
		bundle, err := os.ReadFile(origin.CAFile)
		if err != nil {
			return OutsideVolume(fmt.Errorf("read the git origin's CA bundle %s: %w", origin.CAFile, err))
		}
		kept := filepath.Join(gitDir, originCAName)
		if err := os.WriteFile(kept, bundle, 0o644); err != nil {
			return fmt.Errorf("keep the git origin's CA bundle in the clone at %s: %w", kept, err)
		}
		pairs = append(pairs, [2]string{pair[0], kept})
	}
	if err := replaceCloneConfig(ctx, run, cloneDir, pairs); err != nil {
		return err
	}
	if err := keepGitHubRemote(ctx, run, cloneDir, repository, addedGitHub); err != nil {
		return err
	}
	if err := os.WriteFile(markerPath, []byte(origin.Base+"\n"), 0o644); err != nil {
		return fmt.Errorf("record the clone's git origin: %w", err)
	}
	return nil
}

// gitHubRemote names the remote of the issue's repository on GitHub that a clone under a git base
// keeps beside origin (keepGitHubRemote): gh takes a command's own repository from a remote on
// github.com alone (internal/ghroute's ReadGitRemotes), so it finds that repository here, marked
// as gh's default (`remote.github.gh-resolved base`, the line `gh repo set-default` writes).
const gitHubRemote = "github"

// keepGitHubRemote keeps, in the clone at cloneDir that a base moved origin off GitHub, a remote of
// repository on GitHub (gitHubRemote): its URL, no fetch refspec, and gh's mark of it as the
// default repository, so gh, which reads only remotes on github.com, still takes the issue's
// repository from every workspace of the clone. With no fetch refspec, a bare `git fetch github`
// takes GitHub's HEAD into FETCH_HEAD alone, and `git remote add`'s wildcard refspec, by which it
// would fetch every branch, is never set. It is excluded from `git fetch --all` and `git remote
// update` (remote.<name>.skipFetchAll), which then fetch from origin alone. A remote of that name
// the clone already holds that this setting did not add (added: no originGitHubName) is a
// person's, and is left as they set it. The record is written before the remote, so a provision
// stopped between the two still owns the remote at the next one.
func keepGitHubRemote(ctx context.Context, run Runner, cloneDir string, repository ghrepo.Repository, added bool) error {
	if !added {
		held, err := holdsRemote(ctx, run, cloneDir, gitHubRemote)
		if err != nil || held {
			return err
		}
		if err := os.WriteFile(filepath.Join(cloneDir, ".git", originGitHubName), nil, 0o644); err != nil {
			return fmt.Errorf("record the GitHub remote the git origin adds to the clone: %w", err)
		}
	}
	remote := "remote." + gitHubRemote
	if err := unsetCloneConfig(ctx, run, cloneDir, remote+".fetch"); err != nil {
		return err
	}
	return replaceCloneConfig(ctx, run, cloneDir, [][2]string{
		{remote + ".url", GitHubURL(repository)},
		{remote + ".gh-resolved", "base"},
		{remote + ".skipFetchAll", "true"},
	})
}

// dropGitHubRemote removes, where added says this setting added it (keepGitHubRemote), the
// clone's GitHub remote, its whole section, and then the record of it. A remote a person added
// under that name is never touched.
func dropGitHubRemote(ctx context.Context, run Runner, cloneDir string, added bool) error {
	if !added {
		return nil
	}
	held, err := holdsRemote(ctx, run, cloneDir, gitHubRemote)
	if err != nil {
		return err
	}
	if held {
		argv := []string{"git", "--git-dir=" + filepath.Join(cloneDir, ".git"), "config", "--remove-section", "remote." + gitHubRemote}
		if _, err := RunChecked(ctx, run, argv, nil, cloneDir); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(cloneDir, ".git", originGitHubName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the record of the GitHub remote the git origin added to the clone: %w", err)
	}
	return nil
}

// holdsRemote is whether the clone at cloneDir's own configuration holds any setting of the remote
// name. git config exits 1, printing nothing, where no key matches, and any other answer but 0 is
// a failure.
func holdsRemote(ctx context.Context, run Runner, cloneDir, name string) (bool, error) {
	argv := []string{"git", "--git-dir=" + filepath.Join(cloneDir, ".git"), "config", "--local", "--get-regexp", `^remote\.` + regexp.QuoteMeta(name) + `\.`}
	result, err := runCommand(ctx, run, argv, nil, cloneDir)
	if err := answered(argv, result, err); err != nil {
		return false, err
	}
	switch result.ExitCode {
	case 0:
		return true, nil
	case 1:
		return false, nil
	}
	return false, commandFailure(argv, result)
}
