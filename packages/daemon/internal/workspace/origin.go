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

	"github.com/cybermonklabs/legion/packages/envoy/natsurl"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const (
	GitBaseURLVariable      = runtime.GitBaseURLVariable
	GitOriginCASecret       = "LEGION_GIT_ORIGIN_CA"
	GitOriginCAFileVariable = GitOriginCASecret + "_FILE"
)

type GitOrigin struct {
	Base   string
	CAFile string
}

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

func (o GitOrigin) IsZero() bool { return o.Base == "" }

func (o GitOrigin) URL(repository ghrepo.Repository) string {
	if o.Base == "" {
		return GitHubURL(repository)
	}
	return o.Base + "/" + repository.String()
}

func (o GitOrigin) CAPair() ([2]string, bool) {
	if o.Base == "" || o.CAFile == "" {
		return [2]string{}, false
	}
	return [2]string{caKey(o.Base), o.CAFile}, true
}

func caKey(base string) string {
	return "http." + base + "/.sslCAInfo"
}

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

const (
	originBaseName   = "legion-origin"
	originCAName     = "legion-origin-ca.pem"
	originGitHubName = "legion-origin-github"
)

func keptOriginCA(cloneDir string) (string, bool) {
	path := filepath.Join(cloneDir, ".git", originCAName)
	if _, err := os.Lstat(path); err != nil {
		return "", false
	}
	return path, true
}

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

const gitHubRemote = "github"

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
