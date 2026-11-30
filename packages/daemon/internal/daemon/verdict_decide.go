package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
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

// atHead is decided, the decision of target's pull request at decided.head, made over every open
// pull request at that head (pullRequestsAt). A check run belongs to a commit, not to a pull
// request, so the one legion-verdict at a head is every open pull request's there (headConclusion).
// The run's output is the head's too, whichever pull request's write makes it, so two writes of one
// head never write it two ways.
func (w *workflowRuntime) atHead(ctx context.Context, entry config.VerdictRepository, target verdictTarget, decided verdictDecision) (verdictDecision, error) {
	if decided.head == currentHead {
		return decided, nil
	}
	numbers, own, err := w.pullRequestsAt(ctx, target, decided.head)
	if err != nil {
		return verdictDecision{}, err
	}
	var at []verdictDecision
	if own {
		at = append(at, decided)
	}
	for _, number := range numbers {
		if number == target.number {
			continue
		}
		each, err := w.decideVerdict(ctx, entry, target.repository, number, decided.head)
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
// requests there (atHead), by the verdict package's rule: failure where any of them refuses it,
// since a refusal at a head beats every approval there; where any of them is a Legion head,
// success only where each such pull request's checks and review steps all passed there, and
// nothing otherwise, so a Legion pull request whose own verdict is none there leaves the head none,
// whatever another's says; at a head no Legion issue owns, success where the verdict of any of them
// stands; and nothing otherwise.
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

// pullRequestsAt is the number of each open pull request a write decides head over (atHead), and
// whether target's own pull request is one of them. The writers' sweep and a fact's write take
// them by one rule (decidedOver) from the open pull requests at head, each with whether its head
// lives in a fork. A target the sweep queued carries the ones it took from its listing
// (verdictTarget.pulls), and its write reads nothing of GitHub for it. Any other write reads
// GitHub's list of the commit's pull requests once (GET /commits/{sha}/pulls), with the implement
// App's read token. That list leaves out every fork's, so the forks at head are the outside pull
// requests the record holds there (store.OutsidePullRequestsAtTx), which every webhook sighting, a
// fork's on a legion/<KEY> branch among them (decodePullRequest in intake), every read of a pull
// request no record held (decideVerdict) and each pass of the sweep (recordSwept) record with
// whether their head is a fork's. A fork whose sighting at head was lost is one of them from the
// sweep's next pass. A target that is none of them, where there is any, is no pull request at
// head. A failed read of GitHub is a gitHubReadError.
func (w *workflowRuntime) pullRequestsAt(ctx context.Context, target verdictTarget, head string) (numbers []int, own bool, err error) {
	if target.pulls != "" {
		for _, number := range strings.Split(target.pulls, ",") {
			n, err := strconv.Atoi(number)
			if err != nil {
				return nil, false, fmt.Errorf("the writers' sweep's list of the pull requests at %s, %q: %w", head, target.pulls, err)
			}
			numbers = append(numbers, n)
		}
		return numbers, slices.Contains(numbers, target.number), nil
	}
	serving := w.repositories.serving(target.repository)
	client, err := verdictReadClient(ctx, w.tokens, w.githubAPI, serving)
	if err != nil {
		return nil, false, gitHubReadError{err: fmt.Errorf("mint the read token for %s: %w", serving, err), mint: true}
	}
	read, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	listed, err := githubrest.GetPages[githubrest.PullRequest](read, client, "/commits/"+head+"/pulls")
	if err != nil {
		return nil, false, gitHubReadError{err: fmt.Errorf("list the pull requests of %s at %s: %w", serving, head, err)}
	}
	var open []headPull
	for _, pull := range listed {
		if pull.State == "open" && pull.Head.SHA == head {
			open = append(open, headPull{number: pull.Number, fork: !pull.HeadInBase()})
		}
	}
	var sighted []store.OutsidePullRequest
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var read error
		sighted, read = store.OutsidePullRequestsAtTx(ctx, tx, target.repository, head)
		return read
	}); err != nil {
		return nil, false, err
	}
	for _, pr := range sighted {
		if pr.Fork && !slices.ContainsFunc(open, func(pull headPull) bool { return pull.number == pr.Number }) {
			open = append(open, headPull{number: pr.Number, fork: true})
		}
	}
	for _, pull := range decidedOver(open, func(pull headPull) bool { return pull.fork }) {
		numbers = append(numbers, pull.number)
	}
	return numbers, len(numbers) == 0 || slices.Contains(numbers, target.number), nil
}

// headPull is an open pull request at a head as pullRequestsAt takes it: its number, and whether
// its head lives in a fork.
type headPull struct {
	number int
	fork   bool
}

// decidedOver is the pull requests a head is decided over, of open, every open pull request at
// that head, fork telling whether one's head lives in a fork: those whose head lives in the
// repository, and where there is none, every one of them, each a fork's. The writers' sweep
// (sweepRepository) and a fact's write (pullRequestsAt) both take a head's pull requests by it, so
// a fork's pull request at the head of a pull request of the repository's own branch decides
// nothing there, and where only forks stand at a head, every one of them decides it, in either
// path.
func decidedOver[P any](open []P, fork func(P) bool) []P {
	own := slices.DeleteFunc(slices.Clone(open), fork)
	if len(own) == 0 {
		return open
	}
	return own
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
// there, the kind of head (headLegion, headOutside), and whether the pull request's head lives in a
// fork, as the record holds it or GitHub shows it. A Legion issue's pull request is the
// repository's own (decodePullRequest in intake records none other).
type verdictDecision struct {
	head       string
	conclusion verdict.Conclusion
	kind       string
	fork       bool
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
// opened before the daemon heard its repository, or one whose sighting was lost - is read from
// GitHub once (GET
// /pulls/{number}): one GitHub shows closed merges nothing and has no verdict; a Legion head
// (claim.LegionHead) holds no verdict here, of this project's issue since no record holds it and of
// another project's as above; and any other is recorded as an outside pull request at the head
// GitHub shows and decided as one.
func (w *workflowRuntime) decideVerdict(ctx context.Context, entry config.VerdictRepository, repository ghrepo.Repository, number int, head string) (verdictDecision, error) {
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
		return verdictDecision{head: head, kind: headOutside, fork: !pull.HeadInBase()}, nil
	}
	if key, legion := claim.LegionHead(pull.Head.Ref, pull.HeadInBase()); legion {
		if !claim.KeyOfProject(w.dispatchProject, key) {
			return w.otherProjectsHead(repository, number, key, head), nil
		}
		// A head of this project's issue that no record holds has no verdict here.
		return verdictDecision{head: head, kind: headLegion}, nil
	}
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := store.RecordOutsidePullRequestTx(ctx, tx, store.OutsidePullRequest{Repository: repository, Number: number,
			Head: pull.Head.SHA, Fork: !pull.HeadInBase(), UpdatedAt: pull.UpdatedAt, RecordedAt: w.clockNow().UTC()}); err != nil {
			return err
		}
		in, err := outsideInputs(ctx, tx, entry, repository, number, head)
		decided = verdictDecision{head: head, conclusion: verdict.Decide(in), kind: headOutside, fork: !pull.HeadInBase()}
		return err
	})
	return decided, err
}

// decideRecorded is decideVerdict's decision of head of pull request number of repository from what
// the project's records and the verdict tables hold alone, and whether they hold the pull request:
// a Legion issue's pull request, one on another project's issue that the records hold
// (otherProjectsHead), or an outside one, which holds no verdict once the record holds it closed,
// as one GitHub shows closed holds none (decideVerdict). A pull request they do not hold is no
// decision; its caller reads it from GitHub (decideVerdict) or from its own listing (decideListed).
func (w *workflowRuntime) decideRecorded(ctx context.Context, entry config.VerdictRepository, repository ghrepo.Repository, number int, head string) (verdictDecision, bool, error) {
	var decided verdictDecision
	known, other := false, ""
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := ghrepo.Under(w.repositories.renames, repository.String(), func(name string) (*record.PullRequest, error) {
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
		decided = verdictDecision{head: head, kind: headOutside, fork: outside.Fork}
		if outside.Closed {
			return nil
		}
		in, err := outsideInputs(ctx, tx, entry, repository, number, head)
		decided.conclusion = verdict.Decide(in)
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
// request the record does not hold is a Legion head (claim.LegionHead), since the sweep records each
// other listed pull request before it decides (recordSwept), and a Legion head that no record holds
// has no verdict here, as decideVerdict decides one it reads from GitHub. So the sweep's decisions
// read nothing of GitHub.
func (w *workflowRuntime) decideListed(ctx context.Context, entry config.VerdictRepository, repository ghrepo.Repository, pull sweptPullRequest) (verdictDecision, error) {
	decided, known, err := w.decideRecorded(ctx, entry, repository, pull.Number, pull.HeadRefOid)
	if err != nil || known {
		return decided, err
	}
	kind := headOutside
	if _, legion := claim.LegionHead(pull.HeadRefName, !pull.IsCrossRepository); legion {
		kind = headLegion
	}
	return verdictDecision{head: pull.HeadRefOid, kind: kind, fork: pull.IsCrossRepository}, nil
}

// otherProjectsHead is the decision of head of pull request number of repository, whose head branch
// is issue's, another project's: a Legion head where no verdict stands, since this daemon holds no
// step of that issue, so the writer writes no success there and failure over each run and status of
// the App it did not write. It is logged once per pull request.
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
// whose request for changes refuses a Legion head as a person's does. Each is read at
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
			if found {
				read.Verdict = verdict.Word(given.Verdict)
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
// head (store.Verdict).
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
		if found && current && named.Session == given.Session {
			in.Side = verdict.Word(given.Verdict)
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
// whatever access GitHub gives it.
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
		return githubrest.PullRequest{}, gitHubReadError{err: fmt.Errorf("mint the read token for %s: %w", serving, err), mint: true}
	}
	read, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	var pull githubrest.PullRequest
	if err := client.Get(read, "/pulls/"+strconv.Itoa(number), &pull); err != nil {
		return githubrest.PullRequest{}, gitHubReadError{err: fmt.Errorf("read pull request %s#%d: %w", serving, number, err)}
	}
	return pull, nil
}

// readSidePullRequest is the side-review routes' read of pull request number of repository
// (api.Options.ReadPullRequest): the writer's own read (readVerdictPullRequest), on the
// installation of the owner GitHub serves the repository under. It makes no call while GitHub's
// rate limit of the core budget, met by the writer or its sweep, stands on that owner
// (verdictWriter.limitLeft), and answers an intake.RetryLater naming the wait left; a limit GitHub
// answers it with is held there, and a 401 drops the implement App's leases there, as a write's
// are. A token it could not mint is an api.PullRequestMintError.
func (w *workflowRuntime) readSidePullRequest(ctx context.Context, repository ghrepo.Repository, number int) (githubrest.PullRequest, error) {
	owner := w.verdictOwner(repository)
	if left := w.verdicts.limitLeft(owner, githubrest.BudgetCore); left > 0 {
		return githubrest.PullRequest{}, &intake.RetryLater{After: left,
			Err: fmt.Errorf("read pull request %s#%d: GitHub's rate limit stands on %s for another %s, so the read was not made", repository, number, owner, left)}
	}
	pull, err := w.readVerdictPullRequest(ctx, repository, number)
	var read gitHubReadError
	if errors.As(err, &read) && read.mint {
		return githubrest.PullRequest{}, api.PullRequestMintError{Err: read.err}
	}
	if w.heldVerdictLimit(owner, err, "repository", repository.String(), "pull_request", number) == 0 && err != nil {
		w.forgetRefusedLease(repository, err)
	}
	return pull, err
}

// gitHubReadError is the failure of a read of GitHub's that a decision of a head needs beside the
// record: the open pull requests at the head (pullRequestsAt), or a pull request no record holds
// (readVerdictPullRequest), mint being whether the read token could not be minted. A head's write
// that cannot read the other pull requests there keeps its own failure where the record holds its
// head as the repository's own, since that needs none of them (decideHead); a failure of the store
// is none of these, and fails the write, which the writers' sweep makes again.
type gitHubReadError struct {
	err  error
	mint bool
}

func (e gitHubReadError) Error() string { return e.err.Error() }
func (e gitHubReadError) Unwrap() error { return e.err }

// gitHubReadFailed is whether err is, or wraps, a gitHubReadError.
func gitHubReadFailed(err error) bool {
	var read gitHubReadError
	return errors.As(err, &read)
}

// noteOtherProject logs, once per pull request, that its head is another project's issue branch,
// where no verdict stands since this daemon holds no step of that issue (otherProjectsHead).
func (w *workflowRuntime) noteOtherProject(repository string, number int, issue string) {
	if w.verdicts.markForeign(repository, number) {
		w.log.Info(otherProjectsHead, "repository", repository, "pull_request", number, "issue", issue, "project", w.dispatchProject)
	}
}
