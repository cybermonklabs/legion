package builder

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/codegraphbases"
)

const sourceBrokerProfile = "GITHUB_CODEGRAPH_BASES_READ"

func validateBrokerProfile(profile string) error {
	if profile != "" && profile != sourceBrokerProfile {
		return fmt.Errorf("builder broker credential must use %s", sourceBrokerProfile)
	}
	return nil
}

type SourceInputs struct {
	Repo          string
	RepositoryID  int64
	Commit        string
	Dir           string
	BundlePath    string
	BrokerURL     string
	BrokerProfile string
}

func sourceRepository(repo string) (string, error) {
	entry, host := strings.CutPrefix(repo, "github.com/")
	owner, name, ok := githubname.SplitEntry(entry)
	if !host || !ok || !githubname.ValidLogin(owner) || !githubname.ValidRepositoryName(name) || strings.HasSuffix(name, ".git") {
		return "", errors.New("source repository must be normalized as github.com/owner/name")
	}
	return entry, nil
}

func sourceRepositoryIdentity(repo string, id int64) (string, error) {
	entry, err := sourceRepository(repo)
	if err != nil {
		return "", err
	}
	if _, err := codegraphbases.RepositoryObjectPrefix("", repo, id); err != nil {
		return "", fmt.Errorf("source repository identity: %w", err)
	}
	return entry, nil
}

// CheckoutSource creates a depth-one checkout. For a bundle, Git needs the
// shallow boundary that the original checkout kept outside the bundle.
func CheckoutSource(ctx context.Context, in SourceInputs) error {
	_, err := checkoutSource(ctx, in, "")
	return err
}

func checkoutBranch(ctx context.Context, in SourceInputs, branch string) (string, error) {
	if branch == "" || in.Commit != "" || in.BundlePath != "" {
		return "", errors.New("a branch checkout needs a branch and no commit or source bundle")
	}
	return checkoutSource(ctx, in, branch)
}

func checkoutSource(ctx context.Context, in SourceInputs, branch string) (string, error) {
	repo, err := sourceRepositoryIdentity(in.Repo, in.RepositoryID)
	if err != nil {
		return "", err
	}
	if (branch == "" && !commitID.MatchString(in.Commit)) || !filepath.IsAbs(in.Dir) || (in.BundlePath != "" && !filepath.IsAbs(in.BundlePath)) {
		return "", errors.New("source requires a full commit, an absolute checkout path and, if supplied, an absolute bundle path")
	}
	if err := validateBrokerProfile(in.BrokerProfile); err != nil {
		return "", err
	}
	if err := os.Mkdir(in.Dir, 0700); err != nil {
		return "", fmt.Errorf("create source checkout: %w", err)
	}
	ready := false
	defer func() {
		if !ready {
			_ = os.RemoveAll(in.Dir)
		}
	}()
	private, err := os.MkdirTemp(filepath.Dir(in.Dir), ".source-identity-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(private)

	env := sourceGitEnv(private)
	protocol := "https"
	if in.BundlePath != "" {
		protocol = "file"
	}
	env = append(env, "GIT_ALLOW_PROTOCOL="+protocol)
	git := func(args ...string) (string, error) {
		return sourceGit(ctx, env, private, in.Dir, args...)
	}
	if _, err := git("init", "--quiet", "--template=", "--object-format=sha1"); err != nil {
		return "", err
	}
	if _, err := git("remote", "add", "origin", "https://"+in.Repo); err != nil {
		return "", err
	}
	if in.BundlePath != "" {
		heads, err := git("bundle", "list-heads", in.BundlePath)
		if err != nil {
			return "", err
		}
		var ref string
		for line := range strings.SplitSeq(heads, "\n") {
			if commit, name, ok := strings.Cut(line, " "); ok && commit == in.Commit {
				ref = name
				break
			}
		}
		if ref == "" {
			return "", errors.New("source bundle does not advertise the requested commit")
		}
		shallow, err := git("rev-parse", "--path-format=absolute", "--git-path", "shallow")
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(shallow, []byte(in.Commit+"\n"), 0600); err != nil {
			return "", fmt.Errorf("write bundle shallow boundary: %w", err)
		}
		if _, err := git("fetch", "--quiet", "--no-tags", "--", in.BundlePath, ref); err != nil {
			return "", err
		}
	} else {
		ref := in.Commit
		if branch != "" {
			ref = "refs/heads/" + branch
			if _, err := git("check-ref-format", ref); err != nil {
				return "", errors.New("the default branch is not a valid Git branch name")
			}
		}
		fetch := []string{"fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--depth=1", "--", "origin", ref}
		if in.BrokerURL == "" {
			if _, err := git(fetch...); err != nil {
				return "", err
			}
		} else if err := fetchWithBroker(ctx, in.BrokerURL, repo, private, in.Dir, env, fetch); err != nil {
			return "", err
		}
	}
	fetched, err := git("rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", err
	}
	want := in.Commit
	if branch != "" {
		if !commitID.MatchString(fetched) {
			return "", errors.New("the default branch fetch returned no full commit")
		}
		want = fetched
	}
	if fetched != want {
		return "", fmt.Errorf("source fetched commit %s, expected %s", fetched, want)
	}
	if _, err := git("checkout", "--quiet", "--detach", want); err != nil {
		return "", err
	}
	ready = true
	return want, nil
}

func sourceTree(ctx context.Context, dir, commit string) (string, error) {
	if !commitID.MatchString(commit) || !filepath.IsAbs(dir) {
		return "", errors.New("source tree requires a full commit and an absolute checkout path")
	}
	private, err := os.MkdirTemp(filepath.Dir(dir), ".source-tree-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(private)
	tree, err := sourceGit(ctx, sourceGitEnv(private), private, dir, "rev-parse", "--verify", commit+"^{tree}")
	if err != nil {
		return "", err
	}
	if !commitID.MatchString(tree) {
		return "", errors.New("source tree is not a full object ID")
	}
	return tree, nil
}

func sourceGitEnv(private string) []string {
	return append(builderProcessEnv(private),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ATTR_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.followRedirects", "GIT_CONFIG_VALUE_0=false",
	)
}

func sourceGit(ctx context.Context, env []string, private, dir string, args ...string) (string, error) {
	cmd := builderCommand(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env, cmd.Dir = env, private
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}

func sourceBrokerCommand(ctx context.Context, brokerURL, repo, private, reason string, env []string, command ...string) (*exec.Cmd, error) {
	broker, err := url.Parse(brokerURL)
	if err != nil || broker.Scheme != "https" || broker.Host == "" || broker.User != nil || broker.Fragment != "" || broker.RawQuery != "" || broker.ForceQuery {
		return nil, errors.New("source broker must be an HTTPS URL without credentials, a query or a fragment")
	}
	args := []string{sourceBrokerProfile, "--target", repo, "--reason", reason, "--wait", "0s", "--"}
	cmd := builderCommand(ctx, "agent-secrets", append(args, command...)...)
	cmd.Dir = private
	cmd.Env = append(env, "AGENT_SECRETS_URL="+broker.String())
	return cmd, nil
}

func fetchWithBroker(ctx context.Context, brokerURL, repo, private, checkout string, env, fetch []string) error {
	git := append([]string{"git", "-C", checkout}, fetch...)
	cmd, err := sourceBrokerCommand(ctx, brokerURL, repo, private, "Fetch the requested source revision for a CodeGraph base Job", env, git...)
	if err != nil {
		return err
	}
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("fetch source with scoped broker profile %s: %w", sourceBrokerProfile, err)
	}
	return nil
}
