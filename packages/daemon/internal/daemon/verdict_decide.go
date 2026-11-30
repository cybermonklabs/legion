package daemon

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/verdict"
)

// The kinds of head a write of legion-verdict names in its log line and its run's output: a
// legion/<KEY> head or task branch, of whatever project, and a head no Legion issue owns.
const (
	headLegion  = "legion"
	headOutside = "outside"
)

// atHead is decided, the decision of pull request number at decided.head, made over every other
// open pull request at that head as well (spec R4). A check run belongs to a commit, not to a pull
// request, so the one legion-verdict at a head is every open pull request's there:
//   - failure where a refusal of any of them stands, since a refusal at a head beats every approval
//     at that head;
//   - where a Legion issue owns the head, as one of them is a legion/<KEY> head or a task branch of
//     whatever project, success only where each such pull request's checks and review steps all
//     passed there, since legion-verdict is success at such a head only then;
//   - at a head no Legion issue owns, success where the verdict of any of them stands;
//   - and nothing otherwise.
//
// GitHub lists the pull requests of a commit (GET /commits/{sha}/pulls), and only the open ones whose
// head is that commit are decided, each by decideVerdict; pulls is the write's one read of that list
// (headPulls). The run's output is the head's too, whichever pull request's write makes it, so two
// writes of one head never write it two ways.
func (w *workflowRuntime) atHead(ctx context.Context, entry config.VerdictRepository, repository ghrepo.Repository, number int, decided verdictDecision,
	pulls *headPulls) (verdictDecision, error) {
	if decided.head == currentHead {
		return decided, nil
	}
	others, err := w.openPullRequestsAt(ctx, repository, decided.head, pulls)
	if err != nil {
		return verdictDecision{}, err
	}
	at := []verdictDecision{decided}
	for _, other := range others {
		if other == number {
			continue
		}
		each, err := w.decideVerdict(ctx, entry, repository, other, decided.head)
		if err != nil {
			return verdictDecision{}, err
		}
		at = append(at, each)
	}
	return combinedAtHead(at), nil
}

// combinedAtHead is decisions, those of the open pull requests at one head, the first being the one
// asked for, as that head's one decision (atHead): headConclusion's conclusion, of a Legion head
// where any of them is one.
func combinedAtHead(decisions []verdictDecision) verdictDecision {
	combined := decisions[0]
	combined.conclusion = headConclusion(decisions)
	for _, each := range decisions {
		if each.kind == headLegion {
			combined.kind = headLegion
		}
	}
	return combined
}

// headConclusion is legion-verdict's conclusion at one head from the decisions of the open pull
// requests there (atHead). A Legion pull request whose own verdict is none there leaves the head
// none: whatever another's says, that head cannot succeed.
func headConclusion(at []verdictDecision) verdict.Conclusion {
	legion, legionPassed, outsidePassed := false, true, false
	for _, decided := range at {
		switch {
		case decided.conclusion == verdict.Failure:
			return verdict.Failure
		case decided.kind == headLegion:
			legion, legionPassed = true, legionPassed && decided.conclusion == verdict.Success
		default:
			outsidePassed = outsidePassed || decided.conclusion == verdict.Success
		}
	}
	switch {
	case legion && !legionPassed:
		return verdict.None
	case legion || outsidePassed:
		return verdict.Success
	}
	return verdict.None
}

// openPullRequestsAt is the number of each open pull request of repository whose head is head
// (pullRequestsAt).
func (w *workflowRuntime) openPullRequestsAt(ctx context.Context, repository ghrepo.Repository, head string, pulls *headPulls) ([]int, error) {
	listed, err := w.pullRequestsAt(ctx, repository, head, pulls)
	if err != nil {
		return nil, err
	}
	open := make([]int, 0, len(listed))
	for _, pull := range listed {
		open = append(open, pull.Number)
	}
	return open, nil
}

// headPulls is one write's read of the open pull requests at the head it decides, of the one
// repository it writes on (pullRequestsAt). The zero value has read nothing. A read GitHub did not
// answer is kept nowhere, and the write's next asker reads again.
type headPulls struct {
	head  string
	pulls []githubrest.PullRequest
	read  bool
}

// pullRequestsAt is each open pull request of repository whose head is head, as GitHub lists the
// pull requests of that commit with the implement App's read token (GET /commits/{sha}/pulls), read
// once in the write pulls is of. Its failure is a gitHubReadError.
func (w *workflowRuntime) pullRequestsAt(ctx context.Context, repository ghrepo.Repository, head string, pulls *headPulls) ([]githubrest.PullRequest, error) {
	if pulls.read && pulls.head == head {
		return pulls.pulls, nil
	}
	serving := w.repositories.serving(repository)
	client, err := verdictReadClient(ctx, w.tokens, w.githubAPI, serving)
	if err != nil {
		return nil, gitHubReadError{fmt.Errorf("mint the read token for %s: %w", serving, err)}
	}
	read, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	listed, err := githubrest.GetPages[githubrest.PullRequest](read, client, "/commits/"+head+"/pulls")
	if err != nil {
		return nil, gitHubReadError{fmt.Errorf("list the pull requests of %s at %s: %w", serving, head, err)}
	}
	var open []githubrest.PullRequest
	for _, pull := range listed {
		if pull.State == "open" && pull.Head.SHA == head {
			open = append(open, pull)
		}
	}
	pulls.head, pulls.pulls, pulls.read = head, open, true
	return open, nil
}

// verdictReadClient is the client for repository's REST API on the implement App's read token for
// that repository's owner account, which the writer of legion-verdict reads pull requests with: it
// reads, and writes only with its own verdict token (writeDecided).
func verdictReadClient(ctx context.Context, tokens appauth.Tokens, githubAPI string, repository ghrepo.Repository) (githubrest.Client, error) {
	lease, err := tokens.ReadToken(ctx, appauth.Implement, repository.Owner())
	if err != nil {
		return githubrest.Client{}, err
	}
	return githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(githubAPI, repository)}, nil
}

// verdictDecision is what decideVerdict decided of a head: the head, legion-verdict's conclusion
// there, and the kind of head (headLegion, headOutside).
type verdictDecision struct {
	head       string
	conclusion verdict.Conclusion
	kind       string
}

// currentHead, as decideVerdict's head, asks it to decide the pull request at the head it stands at
// now, which a merge group's write does (writeMergeGroup): the group's event names the pull request
// and its own commit, not the head.
const currentHead = ""

// decideVerdict decides head of pull request number of repository, entry being the repository's
// verdict entry, or, for currentHead, the head the pull request stands at now: the record's, or the
// one GitHub shows. A pull request the project's records hold is a Legion head of the issue that
// owns it, decided from the checks of its task and the verdicts of its review steps at the head,
// and the reviews delivered there (legionInputs). A legion/<KEY> head of another project's issue is
// a Legion head no verdict stands at: this daemon holds no step of that issue (otherProjectsHead).
// Every other pull request is an outside one, decided from its reviews and, where the entry takes
// them, its side reviewer's verdict (outsideInputs). A pull request no record holds yet - one
// opened before the daemon heard its repository - is read from GitHub once (GET /pulls/{number}):
// one GitHub shows closed merges nothing and has no verdict; a legion/<KEY> head holds no verdict
// here, of this project's issue since no record holds it and of another project's as above; and
// any other is recorded as an outside pull request at the head GitHub shows and decided as one.
func (w *workflowRuntime) decideVerdict(ctx context.Context, entry config.VerdictRepository, repository ghrepo.Repository, number int, head string) (verdictDecision, error) {
	if other := w.verdicts.otherIssue(repository.String(), number); other != "" {
		return w.otherProjectsHead(repository, number, other, head), nil
	}
	decided, known, err := w.decideRecorded(ctx, entry, repository, number, head)
	if err != nil || known {
		return decided, err
	}
	pull, err := w.readVerdictPullRequest(ctx, repository, number)
	if err != nil {
		return verdictDecision{}, err
	}
	if head == currentHead {
		head = pull.Head.SHA
	}
	if pull.State != "open" {
		return verdictDecision{head: head, kind: headOutside}, nil
	}
	if key, issueBranch := claim.BranchIssue(pull.Head.Ref); issueBranch {
		if !claim.KeyOfProject(w.dispatchProject, key) {
			return w.otherProjectsHead(repository, number, key, head), nil
		}
		// A head of this project's issue that no record holds has no verdict here.
		return verdictDecision{head: head, kind: headLegion}, nil
	}
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := store.RecordOutsidePullRequestTx(ctx, tx, store.OutsidePullRequest{Repository: repository, Number: number,
			Head: pull.Head.SHA, UpdatedAt: pull.UpdatedAt, RecordedAt: w.clockNow().UTC()}); err != nil {
			return err
		}
		in, err := outsideInputs(ctx, tx, entry, repository, number, head)
		decided = verdictDecision{head: head, conclusion: verdict.Decide(in), kind: headOutside}
		return err
	})
	return decided, err
}

// decideRecorded is decideVerdict's decision of head of pull request number of repository from what
// the project's records and the verdict tables hold alone, and whether they hold the pull request:
// a Legion issue's pull request, one on another project's issue that the records hold
// (otherProjectsHead), or an outside one. A pull request they do not hold is no decision; its caller
// reads it from GitHub (decideVerdict) or from its own listing (decideListed).
func (w *workflowRuntime) decideRecorded(ctx context.Context, entry config.VerdictRepository, repository ghrepo.Repository, number int, head string) (verdictDecision, bool, error) {
	var decided verdictDecision
	known, other := false, ""
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := ghrepo.Under(w.renames(), repository.String(), func(name string) (*record.PullRequest, error) {
			return w.records.PullRequestByNumber(ctx, tx, name, number)
		})
		if err != nil {
			return err
		}
		if pr != nil {
			known = true
			if head == currentHead {
				head = pr.HeadSHA
			}
			issue, err := w.records.Issue(ctx, tx, pr.Issue)
			if err != nil || issue == nil {
				other = pr.Issue
				return err
			}
			in, err := w.legionInputs(ctx, tx, entry, *issue, *pr, head)
			decided = verdictDecision{head: head, conclusion: verdict.Decide(in), kind: headLegion}
			return err
		}
		outside, found, err := store.OutsidePullRequestTx(ctx, tx, repository, number)
		if err != nil || !found {
			return err
		}
		known = true
		if head == currentHead {
			head = outside.Head
		}
		in, err := outsideInputs(ctx, tx, entry, repository, number, head)
		decided = verdictDecision{head: head, conclusion: verdict.Decide(in), kind: headOutside}
		return err
	}); err != nil {
		return decided, false, err
	}
	if other != "" {
		return w.otherProjectsHead(repository, number, other, head), true, nil
	}
	return decided, known, nil
}

// decideListed decides the head the writers' sweep listed pull at, from the record alone: a pull
// request the record does not hold is one on an issue branch, since the sweep records each listed
// pull request on a branch that is no issue's before it decides (recordSwept), and an issue branch
// that no record holds is a Legion head no verdict stands at here, as decideVerdict decides one it
// reads from GitHub. So the sweep's decisions read nothing of GitHub.
func (w *workflowRuntime) decideListed(ctx context.Context, entry config.VerdictRepository, repository ghrepo.Repository, pull sweptPullRequest) (verdictDecision, error) {
	if other := w.verdicts.otherIssue(repository.String(), pull.Number); other != "" {
		return w.otherProjectsHead(repository, pull.Number, other, pull.HeadRefOid), nil
	}
	decided, known, err := w.decideRecorded(ctx, entry, repository, pull.Number, pull.HeadRefOid)
	if err != nil || known {
		return decided, err
	}
	kind := headOutside
	if _, issueBranch := claim.BranchIssue(pull.HeadRefName); issueBranch {
		kind = headLegion
	}
	return verdictDecision{head: pull.HeadRefOid, kind: kind}, nil
}

// otherProjectsHead is the decision of head of pull request number of repository, whose head branch
// is issue's, another project's: a Legion head where no verdict stands, since this daemon holds no
// step of that issue (spec R4), so the writer writes no success there and failure over each run and
// status of the App it did not write (R19). It is logged once per pull request.
func (w *workflowRuntime) otherProjectsHead(repository ghrepo.Repository, number int, issue, head string) verdictDecision {
	w.noteOtherProject(repository.String(), number, issue)
	return verdictDecision{head: head, kind: headLegion}
}

// legionInputs is what the record holds of head of issue's pull request pr: the steps of the task
// its run walks (workflow.Engine.VerdictSteps), by their type; for each review step, the newest
// verdict of its agent at the head (store.StepVerdictTx, the workflow's recordStepVerdict); the
// states Dispatch published of the task's checks at the head (record.HeadStates), which each must
// read yes there whatever steps the plan names, and which every testing step reads; and every
// review of the pull request delivered by webhook (store.VerdictReview), with entry's ci_reviewer,
// whose request for changes refuses a Legion head as a person's does (spec R4). Each is read at
// head alone, so a pass at an earlier commit counts at no later head, and nothing reads a maker of a
// commit.
func (w *workflowRuntime) legionInputs(ctx context.Context, tx pgx.Tx, entry config.VerdictRepository, issue record.Issue, pr record.PullRequest, head string) (verdict.Inputs, error) {
	repository, err := ghrepo.Parse("the repository of "+issue.Key+"'s pull request", pr.Repo)
	if err != nil {
		return verdict.Inputs{}, err
	}
	steps, err := w.engine.VerdictSteps(ctx, tx, issue)
	if err != nil {
		return verdict.Inputs{}, err
	}
	in := verdict.Inputs{Head: head, Legion: true, Steps: make([]verdict.Step, 0, len(steps)), CIReviewer: entry.CIReviewer}
	for _, step := range steps {
		read := verdict.Step{Type: step.Type}
		if step.Type == planwords.TypeReview {
			given, found, err := store.StepVerdictTx(ctx, tx, repository, pr.Number, head, step.Place.Task, step.Place.Place)
			if err != nil {
				return verdict.Inputs{}, err
			}
			if found && given.Issue == issue.Key {
				read.Verdict = given.Verdict
			}
		}
		in.Steps = append(in.Steps, read)
	}
	held, err := w.records.HeadStates(ctx, tx, issue.Key, pr.Repo, head)
	if err != nil {
		return verdict.Inputs{}, err
	}
	in.Checks = checksAt(held)
	in.Reviews, err = reviewsOf(ctx, tx, repository, pr.Number)
	return in, err
}

// checksAt is each check of the head's set and the state the daemon holds of it there, "" for
// none, in the set's order: nil where no set is held at the head.
func checksAt(held record.HeadStates) []verdict.Check {
	if held.Checks == nil {
		return nil
	}
	checks := make([]verdict.Check, 0, len(held.Checks))
	for _, check := range held.Checks {
		checks = append(checks, verdict.Check{Name: check, State: held.States[check].State})
	}
	return checks
}

// outsideInputs is what the daemon records of head of an outside pull request: its reviews, and,
// where entry takes side reviews, the verdict the controller relayed from its side reviewer at the
// head (a store.Verdict of no issue).
func outsideInputs(ctx context.Context, tx pgx.Tx, entry config.VerdictRepository, repository ghrepo.Repository, number int, head string) (verdict.Inputs, error) {
	in := verdict.Inputs{Head: head, CIReviewer: entry.CIReviewer, SideReviews: entry.SideReviews}
	if entry.SideReviews {
		given, found, err := store.VerdictTx(ctx, tx, repository, number, head)
		if err != nil {
			return verdict.Inputs{}, err
		}
		// A side verdict stands only while its session is the reviewer the controller names at the
		// head now: a later naming of another session withdraws it.
		named, current, err := store.SideReviewerTx(ctx, tx, repository, number, head)
		if err != nil {
			return verdict.Inputs{}, err
		}
		if found && given.Issue == "" && current && named.Session == given.Session {
			in.Side = given.Verdict
		}
	}
	var err error
	in.Reviews, err = reviewsOf(ctx, tx, repository, number)
	return in, err
}

// reviewsOf is every review of the pull request the daemon recorded, in the order it recorded them,
// as a verdict reads them: each with GitHub's id and submission time, by which verdict.Decide takes
// each author's last. Its author is a person where GitHub gave it write access and it is no App's
// bot (isBotLogin): an App's token is one an agent can hold, so a bot's review is no person's
// whatever access GitHub gives it (spec R4).
func reviewsOf(ctx context.Context, tx pgx.Tx, repository ghrepo.Repository, number int) ([]verdict.Review, error) {
	recorded, err := store.VerdictReviewsTx(ctx, tx, repository, number)
	if err != nil {
		return nil, err
	}
	reviews := make([]verdict.Review, 0, len(recorded))
	for _, r := range recorded {
		reviews = append(reviews, verdict.Review{Head: r.Head, Author: r.Author, Person: r.AuthorCanWrite && !isBotLogin(r.Author), State: r.State,
			GitHubID: r.GitHubID, SubmittedAt: r.SubmittedAt})
	}
	return reviews, nil
}

// isBotLogin is whether login is an App's bot account, as GitHub spells one in REST and in a
// webhook: its slug and then `[bot]`. GitHub gives an account of type Bot no other spelling.
func isBotLogin(login string) bool {
	return strings.HasSuffix(strings.ToLower(login), "[bot]")
}

// readVerdictPullRequest reads pull request number of repository from GitHub with the implement
// App's read token (GET /pulls/{number}). Its failure is a gitHubReadError.
func (w *workflowRuntime) readVerdictPullRequest(ctx context.Context, repository ghrepo.Repository, number int) (githubrest.PullRequest, error) {
	serving := w.repositories.serving(repository)
	client, err := verdictReadClient(ctx, w.tokens, w.githubAPI, serving)
	if err != nil {
		return githubrest.PullRequest{}, gitHubReadError{fmt.Errorf("mint the read token for %s: %w", serving, err)}
	}
	read, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	var pull githubrest.PullRequest
	if err := client.Get(read, "/pulls/"+strconv.Itoa(number), &pull); err != nil {
		return githubrest.PullRequest{}, gitHubReadError{fmt.Errorf("read pull request %s#%d: %w", serving, number, err)}
	}
	return pull, nil
}

// gitHubReadError is the failure of a read of GitHub's that a decision of a head needs beside the
// record: the open pull requests at the head (pullRequestsAt), or a pull request no record holds
// (readVerdictPullRequest). A head's write that cannot read the other pull requests there keeps its
// own failure, since that needs none of them (decideHead); a failure of the store is none of these,
// and fails the write, which the writers' sweep makes again.
type gitHubReadError struct{ err error }

func (e gitHubReadError) Error() string { return e.err.Error() }
func (e gitHubReadError) Unwrap() error { return e.err }

// gitHubReadFailed is whether err is, or wraps, a gitHubReadError.
func gitHubReadFailed(err error) bool {
	var read gitHubReadError
	return errors.As(err, &read)
}

// renames is the deployment's repository renames, none for a runtime a test builds with no
// repositories.
func (w *workflowRuntime) renames() ghrepo.Renames {
	if w.repositories == nil {
		return ghrepo.Renames{}
	}
	return w.repositories.renames
}

// noteOtherProject logs, once per pull request, that its head is another project's issue branch,
// where no verdict stands since this daemon holds no step of that issue (otherProjectsHead), and
// keeps that issue for the pull request, so the next decision of it reads nothing.
func (w *workflowRuntime) noteOtherProject(repository string, number int, issue string) {
	if w.verdicts.markForeign(repository, number, issue) {
		w.log.Info(otherProjectsHead, "repository", repository, "pull_request", number, "issue", issue, "project", w.dispatchProject)
	}
}
