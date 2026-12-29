package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/httpoutage"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/reviewround"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func readEventID(kind, project, repo string, number int, observed ...string) string {
	return fmt.Sprintf("%s:%s:%s#%d:%s", kind, project, repo, number, strings.Join(observed, ":"))
}

type githubPullRequest struct {
	Number  int    `json:"number"`
	State   string `json:"state"`
	HTMLURL string `json:"html_url"`
	Body    string `json:"body"`
	Base    struct {
		Ref  string           `json:"ref"`
		SHA  string           `json:"sha"`
		Repo *githubrest.Repo `json:"repo"`
	} `json:"base"`
	Head struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	UpdatedAt          time.Time  `json:"updated_at"`
	ClosedAt           time.Time  `json:"closed_at"`
	Mergeable          *bool      `json:"mergeable"`
	MergeableState     string     `json:"mergeable_state"`
	Merged             bool       `json:"merged"`
	MergeCommitSHA     string     `json:"merge_commit_sha"`
	MergedAt           time.Time  `json:"merged_at"`
	RequestedReviewers []struct{} `json:"requested_reviewers"`
	RequestedTeams     []struct{} `json:"requested_teams"`
	batch              *batchRead
}

type batchRead struct {
	reviews *int
	checks  record.HeadChecks
}

func (p githubPullRequest) reviewsRequested() *int {
	if p.batch != nil {
		return p.batch.reviews
	}
	if p.RequestedReviewers == nil && p.RequestedTeams == nil {
		return nil
	}
	count := len(p.RequestedReviewers) + len(p.RequestedTeams)
	return &count
}

func (p githubPullRequest) baseRepository() string {
	if p.Base.Repo == nil {
		return ""
	}
	return p.Base.Repo.FullName
}

func (p githubPullRequest) mergeability() record.Mergeability {
	switch {
	case p.Mergeable == nil:
		return record.MergeabilityUnknown
	case *p.Mergeable:
		return record.MergeabilityMergeable
	default:
		return record.MergeabilityConflicting
	}
}

func (p githubPullRequest) mergeState() record.MergeState {
	switch state := record.MergeState(p.MergeableState); state {
	case record.MergeStateUnread, record.MergeStateClean, record.MergeStateUnstable, record.MergeStateHasHooks,
		record.MergeStateBlocked, record.MergeStateDirty, record.MergeStateBehind, record.MergeStateDraft:
		return state
	default:
		return record.MergeStateUnknown
	}
}

func (w *workflowRuntime) readPullRequest(ctx context.Context, pr record.PullRequest) (githubrest.Client, githubPullRequest, error) {
	return w.readPullRequestWithETags(ctx, pr, w.etags)
}

func (w *workflowRuntime) readPullRequestWithETags(ctx context.Context, pr record.PullRequest, etags *githubrest.ETags) (githubrest.Client, githubPullRequest, error) {
	recorded, err := ghrepo.Parse("the pull request's repository", pr.Repo)
	if err != nil {
		return githubrest.Client{}, githubPullRequest{}, err
	}
	github, _, err := w.servedClient(ctx, recorded)
	if err != nil {
		return githubrest.Client{}, githubPullRequest{}, err
	}
	var pull githubPullRequest
	if err := github.WithETags(etags).Get(ctx, fmt.Sprintf("/pulls/%d", pr.Number), &pull); err != nil {
		return githubrest.Client{}, githubPullRequest{}, err
	}
	return github, pull, nil
}

const firstMessageKeepBound = 3*time.Hour + 5*time.Minute

func (w *workflowRuntime) readReviewBase(ctx context.Context, pr record.PullRequest, assigned bool, raised time.Time) (string, error) {
	if !commitid.Valid(pr.HeadSHA) {
		return "", fmt.Errorf("pull request #%d records no full head commit ID, %q", pr.Number, pr.HeadSHA)
	}
	_, pull, err := w.readPullRequest(ctx, pr)
	if err != nil {
		if githubTrouble(err) {
			return "", fmt.Errorf("read pull request #%d: %w: %w", pr.Number, err, supervise.ErrLaunchWaits)
		}
		return "", fmt.Errorf("read pull request #%d: %w", pr.Number, err)
	}
	if pull.Number != pr.Number {
		return "", fmt.Errorf("GitHub answered pull request #%d for pull request #%d", pull.Number, pr.Number)
	}
	switch {
	case pull.Head.SHA != pr.HeadSHA && assigned:
		moved := fmt.Sprintf("GitHub answers %s#%d at head %q, not at %s, the head its architect assigned this reviewer", pr.Repo, pr.Number, pull.Head.SHA, pr.HeadSHA)
		if ends := raised.Add(firstMessageKeepBound); !raised.IsZero() && w.clockNow().Before(ends) {
			return "", fmt.Errorf("%s; the launch waits until %s for its architect to assign the head GitHub answers (assign_review): %w",
				moved, ends.UTC().Format(time.RFC3339), supervise.ErrLaunchWaits)
		}
		return "", &supervise.AssignedHeadMoved{Refusal: fmt.Sprintf("%s, and no new assignment came within %s of the launch, so the reviewer does not launch: %s",
			moved, firstMessageKeepBound, reviewround.MovedHeadFix)}
	case pull.Head.SHA != pr.HeadSHA:
		return "", fmt.Errorf("GitHub answers pull request #%d at head %q, and the record holds %s: %w", pr.Number, pull.Head.SHA, pr.HeadSHA, supervise.ErrLaunchWaits)
	}
	if !commitid.Valid(pull.Base.SHA) {
		return "", fmt.Errorf("pull request #%d has no full base commit ID", pr.Number)
	}
	return pull.Base.SHA, nil
}

func githubTrouble(err error) bool {
	var answer *githubrest.Answer
	if errors.As(err, &answer) {
		return answer.RateLimited || httpoutage.Is(answer.Status)
	}
	var transport *url.Error
	return appTransient(err) || errors.As(err, &transport)
}

const etagBytes = 16 << 20

func implementClient(ctx context.Context, tokens appauth.Tokens, githubAPI string, repository ghrepo.Repository) (githubrest.Client, error) {
	lease, err := tokens.Token(ctx, appauth.Implement, repository.Owner())
	if err != nil {
		return githubrest.Client{}, err
	}
	return githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(githubAPI, repository), Scope: implementScope(repository)}, nil
}

func (w *workflowRuntime) servedClient(ctx context.Context, recorded ghrepo.Repository) (githubrest.Client, ghrepo.Repository, error) {
	repository := w.repositories.serving(recorded)
	github, err := implementClient(ctx, w.tokens, w.githubAPI, repository)
	if err != nil {
		return githubrest.Client{}, repository, fmt.Errorf("mint the implement App token for %s: %w", repository.Owner(), err)
	}
	return github, repository, nil
}

func githubAnswered(err error, status int) bool {
	var answer *githubrest.Answer
	return errors.As(err, &answer) && answer.Status == status
}

func implementScope(repository ghrepo.Repository) string {
	return "implement write " + strings.ToLower(repository.Owner())
}
