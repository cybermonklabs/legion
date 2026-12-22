package ghbranch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// OpenPullRequest opens a pull request of head, a branch of repo, against base on repo, whose REST
// API github calls, with title and body (POST /repos/{owner}/{repo}/pulls), and answers its record.
// GitHub refuses an open with 422 for two reasons, which the message of the answer's error tells
// apart (errors[].message, as the captures pull-create-exists-422 and pull-create-nocommits-422
// hold it). A head that has an open pull request already, "A pull request already exists for
// <owner>:<head>.", answers the open pull request onto base (githubrest.Client.OpenPullRequestsOn,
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
// CheckComment reads none.
func OpenPullRequest(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, head, base, title, body string, rules *leakguard.RuleSet) (githubrest.PullRequest, error) {
	failed := func(err error) error {
		return fmt.Errorf("open the pull request of %s against %s on %s: %w", head, base, repo, err)
	}
	if rules != nil {
		if err := rules.Check(ctx, "the write",
			leakguard.Record{Label: "the pull request's title", Text: title},
			leakguard.Record{Label: "the pull request's body", Text: body}); err != nil {
			return githubrest.PullRequest{}, failed(err)
		}
	}
	var opened githubrest.PullRequest
	err := github.Post(ctx, "/pulls", map[string]string{"title": title, "head": head, "base": base, "body": body}, &opened)
	if err == nil {
		return opened, nil
	}
	var answer *githubrest.Answer
	if !errors.As(err, &answer) || answer.Status != http.StatusUnprocessableEntity {
		return githubrest.PullRequest{}, failed(err)
	}
	switch refusal := pullRefusal(answer.Body); {
	case strings.HasPrefix(refusal, "A pull request already exists for "):
		open, err := github.OpenPullRequestsOn(ctx, repo.Owner(), head)
		if err != nil {
			return githubrest.PullRequest{}, failed(err)
		}
		at := slices.IndexFunc(open, func(pull githubrest.PullRequest) bool { return pull.Base.Ref == base })
		if at < 0 {
			return githubrest.PullRequest{}, failed(fmt.Errorf("GitHub answered that a pull request of %s exists and lists none open onto %s: %w", head, base, answer))
		}
		return open[at], nil
	case strings.HasPrefix(refusal, "No commits between "):
		return githubrest.PullRequest{}, failed(fmt.Errorf("GitHub holds no commit of %s that %s lacks: %w", head, base, answer))
	default:
		return githubrest.PullRequest{}, failed(err)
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

// PullRequestOpen reads pull request number of repo, whose REST API github calls (GET
// /repos/{owner}/{repo}/pulls/{number}), and answers whether GitHub shows it open. Every answer other
// than 2xx is an error naming the repository and the pull request and wrapping GitHub's
// *githubrest.Answer.
func PullRequestOpen(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, number int) (bool, error) {
	var pull githubrest.PullRequest
	if err := github.Get(ctx, fmt.Sprintf("/pulls/%d", number), &pull); err != nil {
		return false, fmt.Errorf("read pull request #%d on %s: %w", number, repo, err)
	}
	return pull.State == "open", nil
}

// CommentMarker is the hidden marker a keyed comment ends with, id being 16 lower-case hex digits
// of its key: the form `legion gh` gives an agent's keyed comment, so a read of a pull request's
// comments finds the comment by the key it was sent under (FindComment).
func CommentMarker(id string) string {
	return "\n\n<!-- legion-key: " + id + " -->"
}

// CheckComment runs the deployment's private-name rules on body alone: rules, the rule set the
// daemon compiled from the deployment's rule file at boot (leakguard.RuleSet.Check). A comment is
// published on GitHub as a pull request's body is, so a body they match, and a rule pass that could
// not be made to run, are each an error. Nil rules are a deployment that names no rule file, and no
// private-name rule runs. Either way the check reads no environment: the rules are what its caller
// hands it, never a rule file its process's environment may point at.
func CheckComment(ctx context.Context, body string, rules *leakguard.RuleSet) error {
	if rules == nil {
		return nil
	}
	return rules.Check(ctx, "the write", leakguard.Record{Label: "the pull request's comment", Text: body})
}

// PostComment writes body on pull request number of repo, whose REST API github calls, ending with
// the marker of id (CommentMarker), and answers the id GitHub gave the comment, 0 where its 2xx
// names none (POST /repos/{owner}/{repo}/issues/{number}/comments). It runs CheckComment first, as
// every write of this package runs its rules itself, and a body the rules refuse sends nothing.
// Every answer other than 2xx is an error naming the repository and the pull request and wrapping
// GitHub's *githubrest.Answer.
func PostComment(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, number int, body, id string, rules *leakguard.RuleSet) (int64, error) {
	failed := func(err error) error {
		return fmt.Errorf("comment on pull request #%d on %s: %w", number, repo, err)
	}
	if err := CheckComment(ctx, body, rules); err != nil {
		return 0, failed(err)
	}
	var comment struct {
		ID int64 `json:"id"`
	}
	if err := github.Post(ctx, fmt.Sprintf("/issues/%d/comments", number), map[string]string{"body": body + CommentMarker(id)}, &comment); err != nil {
		return 0, failed(err)
	}
	return comment.ID, nil
}

// FindComment reads every page of the comments of pull request number of repo, whose REST API
// github calls, updated since since (GET /repos/{owner}/{repo}/issues/{number}/comments?since=),
// and answers the id of the first whose body ends with the marker of id (CommentMarker), and whether
// one does. Every answer other than 2xx is an error naming the repository and the pull request and
// wrapping GitHub's *githubrest.Answer.
func FindComment(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, number int, id string, since time.Time) (int64, bool, error) {
	path := fmt.Sprintf("/issues/%d/comments?since=%s", number, url.QueryEscape(since.UTC().Format(time.RFC3339)))
	comments, err := githubrest.GetPages[struct {
		ID   int64  `json:"id"`
		Body string `json:"body"`
	}](ctx, github, path)
	if err != nil {
		return 0, false, fmt.Errorf("read the comments of pull request #%d on %s: %w", number, repo, err)
	}
	marker := CommentMarker(id)
	for _, comment := range comments {
		if strings.HasSuffix(comment.Body, marker) {
			return comment.ID, true, nil
		}
	}
	return 0, false, nil
}

// ClosePullRequest closes pull request number of repo, whose REST API github calls (PATCH
// /repos/{owner}/{repo}/pulls/{number} with the state closed). Every answer other than 2xx is an
// error naming the repository and the pull request and wrapping GitHub's *githubrest.Answer.
func ClosePullRequest(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, number int) error {
	if err := github.Patch(ctx, fmt.Sprintf("/pulls/%d", number), map[string]string{"state": "closed"}, nil); err != nil {
		return fmt.Errorf("close pull request #%d on %s: %w", number, repo, err)
	}
	return nil
}
