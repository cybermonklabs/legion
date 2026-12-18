// Package ghbranch creates a branch on GitHub through its REST API, the way the daemon makes an
// issue's branch exist before any role of the issue pushes to it, moves that branch to the head of
// its base for the issue's next change (Reset), merges one branch into another on GitHub, the way a
// task's branch takes the work of the tasks it needs, opens the pull request of a task whose plan
// gives it no implementation step, comments on and closes the pull request of a task the plan
// removed or of each other task at the merge (pull.go), and reads the repository's default branch,
// the base every issue's branch starts at.
package ghbranch

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/oauth2call"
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
// the create among them, is a *Refusal naming its kind (refusalKind, PermanentRefusal). The base is
// the repository's default branch as GitHub's answer named it (Read), which the daemon records, so
// the error and the read's own name print it only in a branch's shape (githubrest.ShownBranch); the
// read asks for it as it came.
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
	shown := githubrest.ShownBranch(base)
	if err := github.Get(ctx, "/git/ref/heads/"+githubrest.RefPath(base), "/git/ref/heads/"+shown, &read); err != nil {
		return fmt.Errorf("read refs/heads/%s of %s: %w", shown, repo, err)
	}
	head := read.Object.SHA
	if head == "" {
		return fmt.Errorf("read refs/heads/%s of %s: %w", shown, repo, errNoCommit)
	}
	return createRef(ctx, github, repo, ref, head)
}

// CreateAt is Create at commit, a full commit id, in place of the current commit of a base: it
// reads no branch, so a caller that kept the commit a branch stood at makes the branch there
// whatever that branch holds now. A branch GitHub already has is left where it is, with success,
// every other answer is an error as Create's is, an empty commit is an error before anything is
// sent, and the ref name passes rules first, as Create's does.
func CreateAt(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch, commit string, rules *leakguard.RuleSet) (err error) {
	defer func() { err = withRefusal(err) }()
	ref, err := refOf(ctx, repo, branch, rules)
	if err != nil {
		return err
	}
	if commit == "" {
		return fmt.Errorf("create %s on %s: %w", ref, repo, errNoCommit)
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
	err := github.Post(ctx, "/git/refs", "", map[string]string{"ref": ref, "sha": commit}, nil)
	if err == nil {
		return nil
	}
	var answer *githubrest.Answer
	if errors.As(err, &answer) && answer.Status == http.StatusUnprocessableEntity && alreadyExists(answer) {
		return nil
	}
	// The commit is GitHub's words where a base's read named it, or those of whatever answers in
	// its place, so the refusal names it only as a commit's sha (githubrest.ShownSHA).
	return fmt.Errorf("create %s on %s at %s: %w", ref, repo, githubrest.ShownSHA(commit), err)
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
// with how long GitHub asks it to wait) from GitHub's verdict on the repository. The full_name is
// GitHub's words, or those of whatever answers in its place, so its refusal names the field and the
// repository asked for, and nothing the answer wrote there.
func Read(ctx context.Context, github githubrest.Client, repo ghrepo.Repository) (Repository, error) {
	var info struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := github.Get(ctx, "", "", &info); err != nil {
		return Repository{}, fmt.Errorf("read the default branch of %s: %w", repo, err)
	}
	if info.DefaultBranch == "" {
		return Repository{}, fmt.Errorf("read the default branch of %s: GitHub named no default branch", repo)
	}
	name, err := ghrepo.Parse("GitHub's full_name of "+repo.String(), info.FullName)
	if err != nil {
		return Repository{}, fmt.Errorf("read the default branch of %s: GitHub's full_name of it is not an owner/name GitHub allows", repo)
	}
	return Repository{Name: name, DefaultBranch: info.DefaultBranch}, nil
}

// alreadyExists says whether a 422 is GitHub's answer to a ref it already has, decided on GitHub's
// message as it came (oauth2call.GitHubRefusal, decoded from the answer): the rule's reading of the
// body, which the answer prints, is not readable whole beside the documentation URL GitHub sends.
// GitHub answers other refusals of a create with 422 too, such as a malformed ref name or an
// unknown commit.
func alreadyExists(answer *githubrest.Answer) bool {
	var refusal oauth2call.GitHubRefusal
	return answer.Decode(&refusal) == nil && refusal.Message.Equal("Reference already exists")
}
