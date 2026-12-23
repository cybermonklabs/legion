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

func PullRequestOpen(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, number int) (bool, error) {
	var pull githubrest.PullRequest
	if err := github.Get(ctx, fmt.Sprintf("/pulls/%d", number), &pull); err != nil {
		return false, fmt.Errorf("read pull request #%d on %s: %w", number, repo, err)
	}
	return pull.State == "open", nil
}

func CommentMarker(id string) string {
	return "\n\n<!-- legion-key: " + id + " -->"
}

func CheckComment(ctx context.Context, body string, rules *leakguard.RuleSet) error {
	if rules == nil {
		return nil
	}
	return rules.Check(ctx, "the write", leakguard.Record{Label: "the pull request's comment", Text: body})
}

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

func ClosePullRequest(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, number int) error {
	if err := github.Patch(ctx, fmt.Sprintf("/pulls/%d", number), map[string]string{"state": "closed"}, nil); err != nil {
		return fmt.Errorf("close pull request #%d on %s: %w", number, repo, err)
	}
	return nil
}
