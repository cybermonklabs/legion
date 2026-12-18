package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/httpoutage"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// logReadFailure logs err, a GitHub read of the per-issue read that failed, at error level with
// attributes, then err and GitHub's HTTP status when err carries one: as limited when the answer
// was GitHub's rate limit, and as failed otherwise. It returns true for the rate limit: every
// further read on the same installation meets the same limit, and the panes share it, so the
// caller must stop the whole read there.
func (w *workflowRuntime) logReadFailure(err error, limited, failed string, attributes ...any) bool {
	attributes = append(attributes, "error", err)
	var answer *githubrest.Answer
	if errors.As(err, &answer) {
		attributes = append(attributes, "status", answer.Status)
	}
	if answer != nil && answer.RateLimited {
		w.log.Error(limited, attributes...)
		return true
	}
	w.log.Error(failed, attributes...)
	return false
}

// readEventID is the event id, under source "github", of a fact a read of GitHub builds about
// pull request number of repo: kind, the Dispatch project, the pull request, and observed, what
// the read saw - a review's id, GitHub's submitted_at, the two heads of a compare. It holds no
// read time, no boot and nothing of who made the read, so one observation is one fact however
// many reads, boots, daemons or outbox rows see it, and unapplied finds it applied before any
// transaction. The per-issue read and the outbox row that make the same read of GitHub share
// this id, which is what keeps them from applying one observation twice.
func readEventID(kind, project, repo string, number int, observed ...string) string {
	return fmt.Sprintf("%s:%s:%s#%d:%s", kind, project, repo, number, strings.Join(observed, ":"))
}

// clock is GitHub's time t as an event id spells it.
func clock(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// unapplied says whether processed_events holds no eventID under source "github"
// (intake.Applied), read with no transaction and no fact lock: a fact an earlier read, another
// boot or a webhook applied already costs that one read and no wait behind the GitHub consumer's
// facts. A failed read is logged and answered, leaving the fact to a later read, as a failed apply
// would.
func (w *workflowRuntime) unapplied(ctx context.Context, eventID string) (bool, error) {
	applied, err := intake.Applied(ctx, w.pool, "github", []string{eventID})
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("read whether a fact read from GitHub is applied; a later read applies it", "event", eventID, "error", err)
		}
		return false, err
	}
	return !applied[eventID], nil
}

// githubPullRequest is one pull request as GitHub answers GET /pulls/{number} and lists it in
// GET /pulls: its number, state (open or closed), page, body, base branch and the base commit the
// answer names (`base.sha`, which the mergeability fact carries for the log of the read,
// intake.PullRequestMergeability.BaseSHA), the base repository as GitHub names it now
// (baseRepository), head branch and commit, when it last changed, its
// nullable, lazily computed `mergeable`, which the list leaves out, and `mergeable_state`,
// GitHub's own merge state for the head, which the list leaves out too. ClosedAt is the close time;
// Merged, MergeCommitSHA and MergedAt name GitHub's merge and when it happened. The authoritative
// readers record it at GitHub's actual head and base, including when a whole GraphQL answer
// replaces an earlier open REST answer. GitHub answers a merged pull request `closed`, so State
// alone cannot tell a merge from an unmerged close. The list leaves Merged out, and only the read
// of one pull request names it. RequestedReviewers
// and RequestedTeams are the review requests GitHub holds open on the pull request, each one
// person, App or team asked for a review not given yet (reviewsRequested); a list GitHub left out
// or answered null decodes to nil. batch is set on a whole GraphQL answer (graphQLPull), from
// a base's batch or the query that replaces a REST answer. It counts review requests and reads
// the head's rollup in that same answer, so neither is rebuilt into the REST lists.
// The base branch is GitHub's words, read as it came and as the rule reads it (githubText): the
// record keeps it and the base's rules are read for it as it came, and the line of that read
// names it as the rule reads it (readBaseRules).
type githubPullRequest struct {
	Number  int             `json:"number"`
	State   string          `json:"state"`
	HTMLURL string          `json:"html_url"`
	Body    string          `json:"body"`
	Base    pullRequestBase `json:"base"`
	Head    struct {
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

// batchRead is what a base's GraphQL batch read of a pull request beside its merge state: the
// count of its open review requests, nil where GitHub answered none, and its head's rollup.
type batchRead struct {
	reviews *int
	checks  record.HeadChecks
}

// reviewsRequested is how many review requests GitHub holds open on the pull request, people and
// Apps and teams alike, which the record keeps beside the merge state
// (record.PullRequest.ReviewsRequested): the batch's own count, or the two REST lists counted, and
// nil where the answer held neither list, which the round reads as no count at all.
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

// baseRepository is the repository the pull request merges into as GitHub names it now
// (base.repo.full_name), whatever name the read asked under: GitHub answers a read made under a
// repository's earlier name with the repository it renamed it to. "" where the answer names none.
// The base's GraphQL batch carries the same repository through baseRepository.nameWithOwner
// (graphQLPull).
func (p githubPullRequest) baseRepository() string {
	if p.Base.Repo == nil {
		return ""
	}
	return p.Base.Repo.FullName
}

// pullRequestBase is a pull request's base as GitHub answers it: the branch, GitHub's words
// (githubText), the base commit the answer names and the base repository (baseRepository).
type pullRequestBase struct {
	Ref  githubText       `json:"ref"`
	SHA  string           `json:"sha"`
	Repo *githubrest.Repo `json:"repo"`
}

// mergeability is the pull request's `mergeable` as the mergeability fact reads it: null
// is record.MergeabilityUnknown, GitHub not having computed it yet; true is
// record.MergeabilityMergeable; false is record.MergeabilityConflicting, a head that conflicts
// with its base, which a second read confirms before the workflow decides whether to merge the
// base forward (workflow's mergeability), and which the read carries the base's rules for
// (applyMergeability).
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

// mergeState is the pull request's `mergeable_state` as the record keeps it: GitHub's own merge
// state for the head, in GitHub's spelling, which is what an approval standing on that head
// waits for (workflow's reviewRound).
// An answer with no `mergeable_state` at all - a list entry, which leaves it out - is
// record.MergeStateUnread, since the read found none, and a spelling outside the eight GitHub
// documents is record.MergeStateUnknown, the one state that already means "GitHub has not said
// this head can be merged": the record's values are then exactly the set the state view and the
// contract name, and an unrecognised state is never read as one the issue may advance on
// (record.MergeState.Mergeable).
func (p githubPullRequest) mergeState() record.MergeState {
	switch state := record.MergeState(p.MergeableState); state {
	case record.MergeStateUnread, record.MergeStateClean, record.MergeStateUnstable, record.MergeStateHasHooks,
		record.MergeStateBlocked, record.MergeStateDirty, record.MergeStateBehind, record.MergeStateDraft:
		return state
	default:
		return record.MergeStateUnknown
	}
}

// readPullRequest reads pr from one GET /pulls/{number}: the base the mergeability is recorded
// against, that mergeability itself, and the head and its clock followHead compares with the
// record, in the single read they share. It also returns the githubrest.Client its own token mint
// built, so the per-issue read's further reads of the same pull request reuse it rather than
// minting a second token.
//
// The read is conditional (githubrest.Client.ETags, the runtime's etags): it carries the ETag of
// GitHub's last answer for the same pull request, and GitHub's 304, which costs the installation's
// rate limit nothing, answers that same pull request again. The caller applies it as the answer it
// is, so a 304 leaves the record holding what it held and only moves the time it was read
// (applyMergeabilityAnswer). The client it returns sends its further reads whole.
//
// The read is made of the repository GitHub serves the recorded one under (repositories.serving),
// as every GitHub call the daemon makes for a recorded tree is: a record keeps the name it was
// written under until this release's one-time rename pass writes a pair's `to` over it
// (renamePass), and after a transfer GitHub holds the repository under the other name, on the
// other owner's installation. Read under the recorded name, this would mint on the installation
// the repository has left and address a repository GitHub no longer answers for.
func (w *workflowRuntime) readPullRequest(ctx context.Context, pr record.PullRequest) (githubrest.Client, githubPullRequest, error) {
	recorded, err := ghrepo.Parse("the pull request's repository", pr.Repo)
	if err != nil {
		return githubrest.Client{}, githubPullRequest{}, err
	}
	github, _, err := w.servedClient(ctx, recorded)
	if err != nil {
		return githubrest.Client{}, githubPullRequest{}, err
	}
	var pull githubPullRequest
	if err := github.WithETags(w.etags).Get(ctx, fmt.Sprintf("/pulls/%d", pr.Number), "", &pull); err != nil {
		return githubrest.Client{}, githubPullRequest{}, err
	}
	return github, pull, nil
}

// firstMessageKeepBound is three hours and five minutes: the longest Envoy keeps a role message for
// a holder that has not come (bus.KeptRoleWindowMax in packages/envoy, the most a sender's keep_for
// can ask), which Dispatch's keeps of one event reach too (roleholder.MaxRoleKeeps keeps of
// roleholder.KeptRoleWindow), and five minutes more for the half-minute reads of the expiry notices
// between Dispatch's keeps. Envoy's packages are a module the daemon does not import, so the value
// is written again here, as pods.RetroWakeWindow writes the hour. It is the bound INFRA-8837 set on
// a first message's wait (dispatch://INFRA-8837/comment/2ff81cad-ef53-4fe5-b2a9-c8807245236b), and
// the bound of a reviewer launch's wait for a new assignment of a pull request GitHub answers at
// another head than the one assigned (readReviewBase): one bound for the reviewer's waits, so no
// second number drifts from it.
const firstMessageKeepBound = 3*time.Hour + 5*time.Minute

// readReviewBase is the base tip a reviewer's launch reads its diff from (runtime.SpawnSpec's
// ReviewBase), taken from the same GET /pulls/{number} answer as the head, which must be the head
// the record holds (pr.HeadSHA). A record whose head is no full commit ID, an answer for another
// pull request, an answer that names no full base commit ID, and an answer GitHub would give again
// are refusals the launch fails on. GitHub's trouble (githubTrouble) is a wait instead
// (supervise.ErrLaunchWaits), for which the launch is tried again, charged nothing. An answer that
// names another head than the record's is a wait for the issue's own pull request, since GitHub or
// the record has not caught up with a push yet and intake records the push. For a pull request an
// architect assigned (assigned), which nothing but the architect's next assignment updates, it is a
// wait for that assignment, which each try reads again, while the launch is younger than
// firstMessageKeepBound from raised, when it was raised (supervise.Claim.OwedStartSince); past it,
// or where the claim records no raise, it is a refusal the launch budget charges. Either names the
// head GitHub answers and the architect's fix, an assignment of that head (assign_review), which
// the architect's notice of the claim's failure carries; the refusal ends with
// reviewround.MovedHeadFix, and it is a supervise.AssignedHeadMoved, so a launch whose budget it
// spends fails under supervise.CauseAssignedHeadMoved, the one failure the route that records the
// assignment retries (api's reviewAssign): the fix needs no other step.
func (w *workflowRuntime) readReviewBase(ctx context.Context, pr record.PullRequest, assigned bool, raised time.Time) (string, error) {
	if !reviewround.IsHead(pr.HeadSHA) {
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
	if !reviewround.IsHead(pull.Base.SHA) {
		return "", fmt.Errorf("pull request #%d has no full base commit ID", pr.Number)
	}
	return pull.Base.SHA, nil
}

// githubTrouble is whether err, a GitHub call that failed, failed for GitHub's own trouble rather
// than for GitHub's answer, as appauth.TransientError draws the line: a token mint appauth calls
// transient (appTransient), a request that got no answer (a transport failure), or an answer that
// is an outage (httpoutage.Is: a 5xx, a 408 or a 429) or a rate limit.
func githubTrouble(err error) bool {
	var answer *githubrest.Answer
	if errors.As(err, &answer) {
		return answer.RateLimited || httpoutage.Is(answer.Status)
	}
	var transport *url.Error
	return appTransient(err) || errors.As(err, &transport)
}

// etagBytes bounds the answer bodies the runtime keeps for its conditional reads (etags): about a
// thousand pull requests of the size GitHub usually answers, and every base's rules beside them.
const etagBytes = 16 << 20

// implementClient is the client for repository's REST API on the implement App's installation
// token naming that repository alone: the App every read of an issue's own repository is made as,
// the per-issue reads' and the outbox rows' alike. The mint failure is returned bare, so each
// caller says in its own words what it was minting the token for. Its Scope (implementScope)
// names that App, its write permissions and the owner, which the conditional reads key what they
// keep by (githubrest.Client.Scope), each beside the repository's own path.
func implementClient(ctx context.Context, tokens appauth.Tokens, githubAPI string, repository ghrepo.Repository) (githubrest.Client, error) {
	lease, err := tokens.Token(ctx, appauth.Implement, repository.Owner(), []string{repository.Name()})
	if err != nil {
		return githubrest.Client{}, err
	}
	return githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(githubAPI, repository), Scope: implementScope(repository)}, nil
}

// servedClient is the implement App's client (implementClient) of the repository GitHub serves
// recorded under (repositories.serving), and that repository, which every GitHub call the daemon
// makes of a recorded or a linked repository addresses. A failed mint names the owner it was for.
func (w *workflowRuntime) servedClient(ctx context.Context, recorded ghrepo.Repository) (githubrest.Client, ghrepo.Repository, error) {
	repository := w.repositories.serving(recorded)
	github, err := implementClient(ctx, w.tokens, w.githubAPI, repository)
	if err != nil {
		return githubrest.Client{}, repository, fmt.Errorf("mint the implement App token for %s: %w", repository.Owner(), err)
	}
	return github, repository, nil
}

// githubAnswered says whether err carries GitHub's answer of status (a *githubrest.Answer).
func githubAnswered(err error, status int) bool {
	var answer *githubrest.Answer
	return errors.As(err, &answer) && answer.Status == status
}

// implementScope is the Scope of the implement App's client of repository (implementClient): the
// App, its write permissions and repository's owner, with no secret, so it is known before a token
// is minted, as the installation's GraphQL gate is found by it (queryChunk).
func implementScope(repository ghrepo.Repository) string {
	return "implement write " + strings.ToLower(repository.Owner())
}
