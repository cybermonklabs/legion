package ghbranch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// OpenPullRequest opens a pull request of head, a branch of repo, against base on repo, whose REST
// API github calls, with title and body (POST /repos/{owner}/{repo}/pulls), and answers its number.
// GitHub refuses an open with 422 for two reasons, which the message of the answer's error tells
// apart (errors[].message, as the captures pull-create-exists-422 and pull-create-nocommits-422
// hold it). A head that has an open pull request already, "A pull request already exists for
// <owner>:<head>.", answers the number of the open one onto base (githubrest.Client.OpenPullRequestsOn,
// which lists every open pull request of the branch, each onto a base of its own), so an open made
// again opens none. A head that holds no commit base lacks, "No commits between <base>
// and <head>", is an error that says so; every other answer is an error too, each naming the
// repository and both branches and wrapping GitHub's *githubrest.Answer.
//
// The title and the body are published on GitHub as a comment is, so each passes the deployment's
// private-name rules first: rules, the rule set the daemon compiled from the deployment's rule file
// at boot, run alone (leakguard.RuleSet.Check). A text they match, and a rule pass that could not
// be made to run, are each an error, and nothing is sent. Nil rules are a deployment that names no
// rule file, and no private-name rule runs. Either way the open reads no environment, as
// ClosePullRequest reads none.
func OpenPullRequest(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, head, base, title, body string, rules *leakguard.RuleSet) (int, error) {
	failed := func(err error) error {
		return fmt.Errorf("open the pull request of %s against %s on %s: %w", head, base, repo, err)
	}
	if rules != nil {
		if err := rules.Check(ctx, "the write",
			leakguard.Record{Label: "the pull request's title", Text: title},
			leakguard.Record{Label: "the pull request's body", Text: body}); err != nil {
			return 0, failed(err)
		}
	}
	var opened githubrest.PullRequest
	err := github.Post(ctx, "/pulls", map[string]string{"title": title, "head": head, "base": base, "body": body}, &opened)
	if err == nil {
		return opened.Number, nil
	}
	var answer *githubrest.Answer
	if !errors.As(err, &answer) || answer.Status != http.StatusUnprocessableEntity {
		return 0, failed(err)
	}
	switch refusal := pullRefusal(answer.Body); {
	case strings.HasPrefix(refusal, "A pull request already exists for "):
		open, err := github.OpenPullRequestsOn(ctx, repo.Owner(), head)
		if err != nil {
			return 0, failed(err)
		}
		at := slices.IndexFunc(open, func(pull githubrest.PullRequest) bool { return pull.Base.Ref == base })
		if at < 0 {
			return 0, failed(fmt.Errorf("GitHub answered that a pull request of %s exists and lists none open onto %s: %w", head, base, answer))
		}
		return open[at].Number, nil
	case strings.HasPrefix(refusal, "No commits between "):
		return 0, failed(fmt.Errorf("GitHub holds no commit of %s that %s lacks: %w", head, base, answer))
	default:
		return 0, failed(err)
	}
}

// pullRefusal is the message of the first error of GitHub's 422 to the open of a pull request
// (errors[].message), "" where body holds none.
func pullRefusal(body string) string {
	var refused struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal([]byte(body), &refused) != nil || len(refused.Errors) == 0 {
		return ""
	}
	return refused.Errors[0].Message
}

// ClosePullRequest closes pull request number of repo, whose REST API github calls, with comment
// written on it first (POST /repos/{owner}/{repo}/issues/{number}/comments, then PATCH
// /repos/{owner}/{repo}/pulls/{number} with the state closed), and answers whether it closed it. A
// pull request GitHub shows closed already, merged or not, is left as it is, with no comment, so a
// close made again writes nothing. Every answer other than 2xx is an error naming the repository and
// the pull request and wrapping GitHub's *githubrest.Answer.
//
// The comment is published on GitHub as a pull request's body is, so it passes the deployment's
// private-name rules first: rules, the rule set the daemon compiled from the deployment's rule file
// at boot, run alone (leakguard.RuleSet.Check). A comment they match, and a rule pass that could
// not be made to run, are each an error, and nothing is sent. Nil rules are a deployment that names
// no rule file, and no private-name rule runs. Either way the close reads no environment: the rules
// are what its caller hands it, never a rule file its process's environment may point at.
func ClosePullRequest(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, number int, comment string, rules *leakguard.RuleSet) (bool, error) {
	failed := func(err error) error {
		return fmt.Errorf("close pull request #%d on %s: %w", number, repo, err)
	}
	if rules != nil {
		if err := rules.Check(ctx, "the write", leakguard.Record{Label: "the pull request's comment", Text: comment}); err != nil {
			return false, failed(err)
		}
	}
	var pull githubrest.PullRequest
	if err := github.Get(ctx, fmt.Sprintf("/pulls/%d", number), &pull); err != nil {
		return false, failed(err)
	}
	if pull.State != "open" {
		return false, nil
	}
	if err := github.Post(ctx, fmt.Sprintf("/issues/%d/comments", number), map[string]string{"body": comment}, nil); err != nil {
		return false, failed(err)
	}
	if err := github.Patch(ctx, fmt.Sprintf("/pulls/%d", number), map[string]string{"state": "closed"}, nil); err != nil {
		return false, failed(err)
	}
	return true, nil
}

// SetPullRequestBase moves the pull request numbered number on repo, whose REST API github calls,
// onto base (PATCH /repos/{owner}/{repo}/pulls/{number} with the base), and answers whether it moved
// it. A pull request GitHub shows closed or merged, or on base already, is left as it is, so a move
// made again writes nothing. Every answer other than 2xx is an error naming the repository, the pull
// request and base, and wrapping GitHub's *githubrest.Answer.
func SetPullRequestBase(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, number int, base string) (bool, error) {
	failed := func(err error) error {
		return fmt.Errorf("move pull request #%d on %s onto %s: %w", number, repo, base, err)
	}
	var pull githubrest.PullRequest
	if err := github.Get(ctx, fmt.Sprintf("/pulls/%d", number), &pull); err != nil {
		return false, failed(err)
	}
	if pull.State != "open" || pull.Base.Ref == base {
		return false, nil
	}
	if err := github.Patch(ctx, fmt.Sprintf("/pulls/%d", number), map[string]string{"base": base}, nil); err != nil {
		return false, failed(err)
	}
	return true, nil
}
