// Package ghbranch creates a branch on GitHub through its REST API, the way the daemon makes an
// issue's branch exist before any role of the issue pushes to it, moves that branch to the head of
// its base for the issue's next change (Reset), merges one branch into another on GitHub, the way a
// task's branch takes the work of the tasks it needs, and reads the repository's default branch,
// the base every issue's branch starts at.
package ghbranch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// Create creates branch on repo, whose REST API github calls, at the current commit of base, a
// branch name used verbatim (release/v7.1 is the ref refs/heads/release/v7.1, release#stable is
// itself and never release). A branch GitHub already has is left where it is, and Create reports
// success: GitHub answers its create with 422 "Reference already exists" and writes nothing. Every
// other answer, to the read of base or to the create, is an error naming the repository, the ref
// and GitHub's answer (a
// *githubrest.Answer, its status and body). An error the same call meets again, a 403 or a 422 of
// the create among them, is a *Refusal naming its kind (refusalKind, PermanentRefusal).
//
// The ref name passes the deployment's private-name rules before anything is sent: rules, the
// rule set the daemon compiled from the deployment's rule file at boot, run alone
// (leakguard.RuleSet.Check). A name they match, and a rule pass that could not be made to run, are
// each an error, and the base is not even read. Nil rules are a deployment that names no rule
// file, and no private-name rule runs. Either way the create reads no environment, so it depends
// on nothing but what its caller hands it, and never on a rule file its process's environment may
// point at. The check lives here rather than in the daemon that calls Create so that the
// package's contract holds for every caller: a create of this package publishes no ref name the
// rules it is handed refuse.
//
// The rule pass alone runs, and no shared public leak check: a ref name is a branch name of the
// daemon's own making, which can carry one of the deployment's private names and none of what the
// shared check reads for, a secret, customer text or private code. The write itself is one POST
// of a ref and a sha.
func Create(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch, base string, rules *leakguard.RuleSet) (err error) {
	defer func() { err = withRefusal(err) }()
	ref, err := refOf(ctx, repo, branch, rules)
	if err != nil {
		return err
	}
	var read struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := github.Get(ctx, "/git/ref/heads/"+RefPath(base), &read); err != nil {
		return fmt.Errorf("read refs/heads/%s of %s: %w", base, repo, err)
	}
	head := read.Object.SHA
	if head == "" {
		return fmt.Errorf("read refs/heads/%s of %s: %w", base, repo, errNoCommit)
	}
	return createRef(ctx, github, repo, ref, head)
}

// CreateAt is Create at commit, a full commit id, in place of the current commit of a base: it
// reads no branch, so a caller that kept the commit a branch stood at makes the branch there
// whatever that branch holds now. A branch GitHub already has is left where it is, with success,
// every other answer is an error as Create's is, and the ref name passes rules first, as Create's
// does.
func CreateAt(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch, commit string, rules *leakguard.RuleSet) (err error) {
	defer func() { err = withRefusal(err) }()
	ref, err := refOf(ctx, repo, branch, rules)
	if err != nil {
		return err
	}
	return createRef(ctx, github, repo, ref, commit)
}

// refOf is branch's ref, refs/heads/<branch>, once rules pass it (Create).
func refOf(ctx context.Context, repo ghrepo.Repository, branch string, rules *leakguard.RuleSet) (string, error) {
	ref := "refs/heads/" + branch
	if rules != nil {
		if err := rules.Check(ctx, "the write", leakguard.RefRecord(ref)); err != nil {
			return "", fmt.Errorf("create a branch of %s: %w", repo, err)
		}
	}
	return ref, nil
}

// createRef creates ref on repo at commit, and reports success where GitHub has the ref already
// (Create).
func createRef(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, ref, commit string) error {
	err := github.Post(ctx, "/git/refs", map[string]string{"ref": ref, "sha": commit}, nil)
	if err == nil {
		return nil
	}
	var answer *githubrest.Answer
	if errors.As(err, &answer) && answer.Status == http.StatusUnprocessableEntity && alreadyExists(answer.Body) {
		return nil
	}
	return fmt.Errorf("create %s on %s at %s: %w", ref, repo, commit, err)
}

// RefPath is branch as a path under any route of GitHub's REST API that takes a branch name with
// its slashes kept - /git/ref/heads/, /rules/branches/, /branches/: every character a URL path
// would read as its own syntax (`#`, `?`, `%`, and the rest url.PathEscape escapes) escaped, and
// each `/` kept, since GitHub reads a branch name's slashes as part of the name on each of those
// routes, so GitHub reads the one branch named. A `%2F` written in the name stays itself: its `%`
// is escaped with the rest, so no slash comes of it.
func RefPath(branch string) string {
	return strings.ReplaceAll(url.PathEscape(branch), "%2F", "/")
}

// DefaultBranch is repo's default branch as GitHub names it (Read's DefaultBranch).
func DefaultBranch(ctx context.Context, github githubrest.Client, repo ghrepo.Repository) (string, error) {
	info, err := Read(ctx, github, repo)
	if err != nil {
		return "", err
	}
	return info.DefaultBranch, nil
}

// Repository is a repository as GitHub names it: its own spelling of owner and name, which its
// events and the subjects Envoy publishes them on carry, and its default branch.
type Repository struct {
	Name          ghrepo.Repository
	DefaultBranch string
}

// Read is repo as GitHub names it (`full_name` and `default_branch` of `GET /repos/{owner}/{repo}`),
// read through github, the repository's REST API. An answer naming no default branch, or a
// full_name that is not owner/name, is refused by name, as is every answer other than 2xx, whose
// refusal wraps GitHub's *githubrest.Answer so a caller can tell GitHub's rate limit (RateLimited,
// with how long GitHub asks it to wait) from GitHub's verdict on the repository.
func Read(ctx context.Context, github githubrest.Client, repo ghrepo.Repository) (Repository, error) {
	var info struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := github.Get(ctx, "", &info); err != nil {
		return Repository{}, fmt.Errorf("read the default branch of %s: %w", repo, err)
	}
	if info.DefaultBranch == "" {
		return Repository{}, fmt.Errorf("read the default branch of %s: GitHub named no default branch", repo)
	}
	name, err := ghrepo.Parse("GitHub's full_name of "+repo.String(), info.FullName)
	if err != nil {
		return Repository{}, err
	}
	return Repository{Name: name, DefaultBranch: info.DefaultBranch}, nil
}

// alreadyExists says whether a 422's body is GitHub's answer to a ref it already has. GitHub answers
// other refusals of a create with 422 too, such as a malformed ref name or an unknown commit.
func alreadyExists(body string) bool {
	var refusal struct {
		Message string `json:"message"`
	}
	return json.Unmarshal([]byte(body), &refusal) == nil && refusal.Message == "Reference already exists"
}
