package workflow

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// putPullRequest records pr and marks its issue moved where the write is news of the pull
// request rather than the daemon reconciling what it already knew (pullRequestNews, and the rule
// in engine_dispatch.go's dispatchIssue). Every write of a pull request row in this package goes
// through it but four, named below. It is written where a pull request is opened, reopened,
// synchronized, pushed to, closed or merged, a CI settlement, a mergeability read and the end of
// its second read (conflictConfirmDone), a review, a merge forward's ask (mergeForward), its
// withdrawal (withdrawUnowed), its landing (mergeForwardLanded), its clearing
// (clearMergeForward), and a forward-merge read's record and answer (PullRequest.ForwardRead,
// readForwardMerge, forwardMergeComputed) - and a write site added later would otherwise have to
// remember the mark.
// Routing them through one function is what makes forgetting it hard rather than easy.
//
// The four exceptions write the row through the store themselves, and each says why where it
// stands. The first is the listener's duplicate of a settlement the pass already built
// (review.go's checks), which writes the fence the daemon read with record.Store.PutPullRequest and
// decides nothing: the fence is part of the judgement, so the test below would read that write as
// news, and the daemon recording what it has read of GitHub is no movement of the work. The second
// is a push onto the base branch (base_push.go's basePush), which records the commit that push left
// the base at and nothing else (record.Store.SetPullRequestBaseMoved): a base that moved is no fact
// of the pull request, so the test below names that field nowhere and this helper would mark
// nothing for it either, and the walk the write sits in touches every pull request recorded on the
// base with each row in hand already, so a second read apiece would buy nothing. The third is the
// launch a merge forward's ask was last told (record.MergeForward.SentLaunch: recordAskEnd, from
// MergeForwardAskEnded), which the daemon's outbox executor writes with
// record.Store.PutPullRequest and no engine at the delivered end of an ask's row, and which changes
// the merge forward alone, a field the test below leaves out. The fourth is GitHub's draft flag
// (writeDraft, record.Store.SetPullRequestDraft), which carries its own observation clock as its
// fence, a column PutPullRequest neither reads nor writes; the flag marks no issue moved, since
// what it changes is the review round, and the round's re-ask moves the issue where the round ends
// (recordDraft, reaskRound). A new write site that only records a read belongs with the first three;
// every write that changes what the record knows of the pull request belongs here.
//
// The moment is the engine's clock, as every other site's is: the fact is being applied now,
// whatever clock GitHub stamped it with, and the mark says when the daemon saw the issue move.
func (e *Engine) putPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	to, err := e.issueSpelling(ctx, tx, pr)
	if err != nil {
		return err
	}
	if to != "" {
		if err := e.store.MovePullRequest(ctx, tx, pr.Repo, pr.Number, to); err != nil {
			return err
		}
		pr.Repo = to
	}
	recorded, err := e.store.PullRequestRowByNumber(ctx, tx, pr.Repo, pr.Number)
	if err != nil {
		return err
	}
	// A conflict notice is of one head (record.PullRequest.ConflictNotice), and a write that moves
	// the head ends it: a head that moves away and comes back is told of its conflict afresh
	// (tellConfirmedConflict) rather than finding the old head's delivery standing. The move is
	// read here, between the head recorded and the head written, and not in classify, whose head
	// run replays its steps from an anchor at an older head. pr is passed by value, so a caller's
	// copy of a pull request this write moved still carries the old head's notice, and a later
	// write of that copy, at the new head, ends it again. The four writes that bypass this helper
	// move no head.
	if notice := pr.ConflictNotice; notice != nil && (notice.Head != pr.HeadSHA || (recorded != nil && recorded.HeadSHA != pr.HeadSHA)) {
		pr.ConflictNotice = nil
	}
	// A pull request new to the record is a new pull request of its issue, and it ends the slot
	// binding of an approval of another pull request (endsSlotBinding). A row found is this pull
	// request's own, since the row is read by its repository and number, and it ends nothing.
	// A row found under neither name of its pair is a recording: the facts intake kept for the pull
	// request apply after this fact's handlers (intake.NoteRecorded).
	recording := false
	if recorded == nil {
		other, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, pr.Repo, pr.Number)
		if err != nil {
			return err
		}
		recording = other == nil
		issue, err := e.store.Issue(ctx, tx, pr.Issue)
		if err != nil {
			return err
		}
		if issue != nil && issue.SlotBinding != nil {
			ends, err := e.endsSlotBinding(ctx, tx, *issue, pr)
			if err != nil {
				return err
			}
			if ends {
				stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
				if err != nil {
					return err
				}
				// A sibling task's pull request does not replace this slot binding's pull request:
				// only a pull request of the binding's task does, the task whose branch it is on,
				// else the task of the issue's merge, as every read of a pull request's task reads
				// it (pullRequestScopeIn). A run with no plan rows has no sibling task.
				if stored != nil {
					task, held := stored.TaskOfBranch(*issue, pr.Repo, pr.Branch)
					if !held {
						task, _ = stored.LastMerge()
					}
					ends = task == issue.SlotBinding.Task
				}
			}
			if ends {
				if err := e.endSlotBinding(ctx, tx, issue); err != nil {
					return err
				}
			}
		}
	}
	if err := e.store.PutPullRequest(ctx, tx, pr); err != nil {
		return err
	}
	if recording {
		if err := e.noteRecorded(ctx, tx, pr); err != nil {
			return err
		}
	}
	if recorded != nil && !pullRequestNews(*recorded, pr) {
		return nil
	}
	return e.store.MarkIssueMoved(ctx, tx, pr.Issue, e.now())
}

// noteRecorded tells intake that this fact recorded pr as a new row, under both names of its pair
// (intake.NoteRecorded), so the facts kept for it apply after this fact's handlers.
func (e *Engine) noteRecorded(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	return intake.NoteRecorded(ctx, tx, e.PullRequestNames(pr.Repo), pr.Number)
}

// PullRequestNames is intake's ReviewResolver's: repo and the other name of its configured rename
// pair, the names a pull request of repo can be kept under (intake.PullRequestNamesOf).
func (e *Engine) PullRequestNames(repo string) []string {
	return intake.PullRequestNamesOf(e.cfg.RepositoryRenames, repo)
}

// Logger is intake's ReviewResolver's: the engine's log, where a recording writes the give-up of a
// kept review GitHub reports gone.
func (e *Engine) Logger() *slog.Logger { return e.log }

// Project is intake's ReviewResolver's: the project this engine records pull requests for, whose
// kept reviews alone a recording reads before it applies them.
func (e *Engine) Project() string { return e.cfg.Project }

// GiveUpGoneReview is intake's ReviewResolver's: it gives up the kept review id GitHub reports gone
// through the engine's records (record.Store.GiveUpGoneKeptReview), in the recording's transaction
// tx, at the engine's clock, so the daemon's records wake the notice that counts it on commit.
func (e *Engine) GiveUpGoneReview(ctx context.Context, tx pgx.Tx, id int64, lastError string) (record.IntakeFailure, bool, error) {
	return e.store.GiveUpGoneKeptReview(ctx, tx, id, lastError, e.now())
}

// ResolveKeptReview is intake's ReviewResolver: a review kept while its pull request was not
// recorded, with the reads its webhook would have taken had the pull request been recorded made
// now, before the transaction that records the pull request applies it (Config.ResolveReview). With
// no reader configured the review is answered as it was kept.
func (e *Engine) ResolveKeptReview(ctx context.Context, review intake.PullRequestReview) (intake.PullRequestReview, error) {
	if e.cfg.ResolveReview == nil {
		return review, nil
	}
	return e.cfg.ResolveReview(ctx, review)
}

// KeptFact is intake's Keeper: a close or a merge of a pull request the record holds no row of,
// kept for the path that records it, still queues the read of the link that names it, as its
// handler does for such a pull request (closed, merged, readUnrecordedLink). Every other kept fact
// does nothing here.
func (e *Engine) KeptFact(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
	switch f := fact.(type) {
	case intake.PullRequestClosed:
		return e.readUnrecordedLink(ctx, tx, f.Repo, f.Number, "closed")
	case intake.PullRequestMerged:
		return e.readUnrecordedLink(ctx, tx, f.Repo, f.Number, "merged")
	}
	return nil
}

// endsSlotBinding compares a new pull request with the binding's approval. Different numbers
// end the binding. Equal numbers also end it if the issue still records that number in another
// repository, compared without case and under configured renames (sameRepository). With no
// recorded row of the bound number, the number alone decides, as on main.
func (e *Engine) endsSlotBinding(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) (bool, error) {
	bound := issue.SlotBinding.PullRequest
	if pr.Number != bound {
		return true, nil
	}
	repositories, err := e.store.PullRequestRepositoriesOfNumber(ctx, tx, issue.Key, bound)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(repositories, func(repo string) bool {
		return !e.sameRepository(repo, pr.Repo)
	}), nil
}

// issueSpelling is the name of its issue's own repository, as the issue's record keeps it
// (record.Issue.GitHubRepo), that pr is to be written under, where pr names that repository by the
// other name of a configured rename (issueNameOf); "" where pr is written under its own name: a
// repository no pair names, which costs no read, a name the issue's record keeps in any case, and
// a pull request of another repository, a linked one, which keeps its own name.
func (e *Engine) issueSpelling(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (string, error) {
	if _, paired := e.cfg.RepositoryRenames.Partner(pr.Repo); !paired {
		return "", nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return "", err
	}
	return e.issueNameOf(*issue, pr.Repo), nil
}

// issueNameOf is the name of issue's own repository as its record keeps it
// (record.Issue.GitHubRepo) where repo names that repository by the other name of a configured
// rename (Config.RepositoryRenames, sameRepository), and "" for every other repo: the issue's own
// name in any case, and another repository. It is the one rule of the name the record keeps a
// repository of an issue under: each row of a pull request of the issue's own repository
// (issueSpelling, putPullRequest) and each link to one (takeLinks), so a link and the row of the
// pull request it names name one repository.
func (e *Engine) issueNameOf(issue record.Issue, repo string) string {
	if strings.EqualFold(issue.GitHubRepo, repo) || !e.sameRepository(issue.GitHubRepo, repo) {
		return ""
	}
	return issue.GitHubRepo
}

// replacedPullRequest is the row a write of pull request number of repo replaces
// (record.Store.PutPullRequest, keyed by the repository and the number), whatever its issue, read
// under the name the fact carries and then under the other name of its configured pair
// (ghrepo.Under), nil for none. It reads the row whole (record.Store.PullRequestByNumber), with
// what it remembers of its settled heads.
func (e *Engine) replacedPullRequest(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	return ghrepo.Under(e.cfg.RepositoryRenames, repo, func(name string) (*record.PullRequest, error) {
		return e.store.PullRequestByNumber(ctx, tx, name, number)
	})
}

// pullRequestNews says whether the write of after over before is news of the pull request: the
// daemon's judgement of it changed (classify.JudgementChanged — its head, the head it checked,
// its failing and cancelled checks, its check runs, the commit statuses of the head it checked,
// and the settlement fence those were read from), its head run opened or closed, the pushes it is
// still holding changed, or one of the facts GitHub reports about the pull request itself
// changed: its state, the branch it merges into, the newest deciding review, GitHub's
// mergeability verdict and the merge state beside it, the head the daemon holds conflicting, and
// the merge commit.
//
// GitHub's merge state is named for the reason its mergeability is, and the two are read from
// one answer: the state says whether GitHub would merge this head now, which the tri-state
// cannot, and it is what an approval standing on the head waits for (review.go's reviewRound). A
// read that moves it is GitHub answering something other than it answered last time — a check
// the base requires that has since run, a base that has moved under the head — and the ones that
// hold an approved head are told to the architect and the reviewer. So a read that changes the
// state alone and a read that changes the verdict beside it are one kind of fact, and are marked
// alike. The base the pull request merges into is named for the same reason: a pull request
// retargeted onto another branch, and the first read to fill the base of one opened before the
// record kept one, each leave the record holding something of GitHub's it did not hold before.
//
// What it leaves out is every part of the row that is the daemon's own bookkeeping of a fact it has
// already taken: the moves a push spends as it is reconciled (record.PullRequest.Moves,
// classify.ApplyPushDropping), GitHub's clock of its last change to the pull request
// (HeadUpdatedAt), and the commit the latest push left the base at (BaseMoved), which is a fact of
// the base branch and says only which base the recorded mergeability was read against — the push
// that writes it is no news of the pull request (basePush), and the read that clears it clears a
// note the daemon left itself. A redelivered webhook, and a webhook of a push or a settlement one
// of the daemon's own passes rebuilt first, write those and nothing else; marked as movements they
// would refresh the quiet time of a tree that has not moved since its work ended, and that tree
// would never be found (record.QuietTrees). The moment of the daemon's last answering read
// (StateReadAt) is left out too: a read that only confirms what is recorded writes that field
// alone, and it says how old the daemon's knowledge of the head is, never that the pull request
// moved. Clearing it is no news on its own account either: a write that clears it is judged by what
// else it changes (record.PullRequest.StateReadAt says what stamps, clears and carries it). The
// daemon's own suites hold that line: a late push webhook is asserted to change nothing of the
// issue record (internal/daemon's lateWebhookPushDecidesNothing), and a settlement that decides
// nothing — the listener's redelivery and its settlement of a commit that is not the head while a
// head run is open, the one that closes that run among them — is asserted to move no issue
// (internal/admit's TestTheRecordKeepsWhenAnIssueLastMoved, its case of the listener's settlement
// that decides nothing). The same test holds that a merge-state read that only confirms what is
// recorded moves no issue either.
//
// Three fields are left out because they are the daemon's bookkeeping of its own reads and asks,
// not news of the pull request: the first conflicting read still waiting for its second
// (record.PullRequest.ConflictRead), the merge forward the daemon asked for (MergeForward), and
// its newest forward-merge observation and answer (ForwardRead). A read that writes or releases
// the first read writes GitHub's verdict with it, which is named above whenever it changed, and
// the confirmation writes the head the daemon holds conflicting, which is named too; the ask is
// the daemon's own act on a conflict it already recorded, its landing and a pending forward-merge
// read (readForwardMerge) ride on the synchronize or reopen that moved the head, which is named
// above, its clearing rides on a move of the issue or its leave, each a movement of its own, and a
// recorded forward-merge answer (forwardMergeComputed) and the end of a second read that decided
// nothing (workflow's conflictConfirmDone) are notes the daemon leaves itself, as clearing
// BaseMoved is.
//
// A field added to record.PullRequest later is not news to this test until it is named here. The
// direction that costs something is this one — an unnamed field that is news leaves a tree
// reading quieter than it is, which is one notice to a controller — while naming a field that is
// not news loses the stopped tree the measure exists to find.
func pullRequestNews(before, after record.PullRequest) bool {
	return classify.JudgementChanged(before, after) ||
		(before.Run == nil) != (after.Run == nil) ||
		!slices.Equal(before.Pushes, after.Pushes) ||
		before.State != after.State ||
		before.Base != after.Base ||
		before.ReviewSeen != after.ReviewSeen ||
		before.Mergeability != after.Mergeability ||
		before.MergeState != after.MergeState ||
		!classify.SameCount(before.ReviewsRequested, after.ReviewsRequested) ||
		before.HeadChecks != after.HeadChecks ||
		before.ConflictingHead != after.ConflictingHead ||
		before.MergeSHA != after.MergeSHA
}

// pullRequestOpened records the pull request a branch opened, and a reopen is the same pull
// request: it keeps its newest review, which orders every review it will have, and its pushes and
// head run, which are facts about commits. A reopen at
// another head than the recorded one - commits pushed while the pull request was closed, which no
// synchronize reports - is judged as a synchronize to that head would be
// (classify.AdvancePullRequestHead). A reopen keeps the record's merge forward too, and at a head
// its open ask was not made of records the merge landing, as that synchronize would
// (mergeForwardLanded). Where the merge of the head is still owed, it queues the ask for a launch
// it did not reach and the hold for the worker the merge keeps waiting (askAtReopen). A new generation
// deletes a pull request that is not open, and all of them with it. The pull request is the row of
// its repository and its number (record.Store.PutPullRequest), so a pull request opened from a
// branch replaces none, a merged one of an issue that waits to close on its merge among them, and
// that merge stays the record's; the row it is judged against is its own (replacedPullRequest). It
// is recorded for the task whose branch it is (record.PullRequest.Task), and the pull request of
// one task of an issue never takes the place of another's. Whether the opened lets an
// implementation move is read on that task's scope (pullRequestScope), never on the phase the
// issue's tasks derive: the implementer's completion it moves on is the task's.
//
// It is recorded only on the issue's own branch (claim.IssueBranch) or on a branch that a task of
// the issue's plan at its generation holds (record.StoredPlan.TaskOfBranch). A branch of a task's
// shape that no task holds is still the issue's (issueForBranch), but a pull request on it is no
// task's: recorded, every later event of it would find the row by its number and act on the issue
// with it, a merge closing an issue of one task while its own pull request is open. So it is
// logged and records nothing, and no later event of it finds a row.
func (e *Engine) pullRequestOpened(ctx context.Context, tx pgx.Tx, fact intake.PullRequestOpened) (intake.Result, error) {
	issue, err := e.issueForBranch(ctx, tx, fact.Repo, fact.Branch)
	if err != nil {
		return intake.Result{}, err
	}
	linked := false
	if issue == nil {
		if issue, err = e.linkingIssue(ctx, tx, fact.Repo, fact.Number); err != nil || issue == nil {
			return intake.Result{}, err
		}
		linked = true
	}
	recorded, err := e.replacedPullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if recorded != nil && recorded.Issue != issue.Key {
		e.logOnCommit(ctx, "workflow: a pull request the record holds for another issue stays with it, and its open records nothing",
			"issue", issue.Key, "recordedFor", recorded.Issue, "repo", fact.Repo, "pullRequest", fact.Number, "branch", fact.Branch)
		return intake.Result{}, nil
	}
	pr := record.PullRequest{Issue: issue.Key, Repo: fact.Repo, Number: fact.Number, Branch: fact.Branch, Base: fact.Base, HeadSHA: fact.HeadSHA,
		HeadUpdatedAt: fact.UpdatedAt, Failing: []string{}, State: record.PullRequestOpen, Linked: linked || recorded != nil && recorded.Linked}
	s, err := pullRequestScope(ctx, e.store, tx, *issue, pr)
	if err != nil {
		return intake.Result{}, err
	}
	// An opened or reopened older than the recorded pull request's clock is a late redelivery: its
	// close or a later synchronize was applied, and the late event must not undo them.
	if recorded != nil && classify.LateLifecycle(fact.UpdatedAt, recorded.HeadUpdatedAt) {
		return intake.Result{}, nil
	}
	// A new generation deletes a pull request that is not open and keeps its clock
	// (record.Store.ClearedPullRequestClock), so an opened or reopened of it no newer than that
	// clock - late, or replayed from a message the intake gave up on, however late - finds no row
	// for the fence above and would bring it back open at the head it had then. It records nothing.
	if recorded == nil {
		cleared, err := ghrepo.Under(e.cfg.RepositoryRenames, fact.Repo, func(name string) (time.Time, error) {
			return e.store.ClearedPullRequestClock(ctx, tx, name, fact.Number)
		})
		if err != nil {
			return intake.Result{}, err
		}
		if !fact.UpdatedAt.IsZero() && !cleared.IsZero() && !fact.UpdatedAt.After(cleared) {
			e.logOnCommit(ctx, "workflow: a late opened of a pull request a new generation cleared records nothing",
				"issue", issue.Key, "repo", fact.Repo, "pull_request", fact.Number, "updated_at", fact.UpdatedAt, "cleared_clock", cleared)
			return intake.Result{}, nil
		}
	}
	reopened := false
	if recorded != nil {
		// GitHub sends opened once per pull request, so an opened for one already recorded is a
		// redelivery whatever its clock; a reopen's clock is left to the fence above. GitHub never
		// reopens a merged pull request, so a reopen of one is older than the merge, which carries
		// no clock to fence it.
		if !fact.Reopened || recorded.State == record.PullRequestMerged ||
			(recorded.State == record.PullRequestOpen && !fact.UpdatedAt.After(recorded.HeadUpdatedAt)) {
			return intake.Result{}, nil
		}
		carried := classify.Reopen(*recorded, fact.HeadSHA)
		pr.Repo, pr.HeadSHA, pr.ReviewSeen = recorded.Repo, carried.HeadSHA, recorded.ReviewSeen
		pr.Pushes, pr.Moves, pr.Run, pr.SettledHeads = carried.Pushes, carried.Moves, carried.Run, carried.SettledHeads
		if notice := recorded.ConflictNotice; notice != nil && notice.Delivered && notice.Head == pr.HeadSHA {
			pr.ConflictNotice = notice
		}
		pr.BaseMoved = recorded.BaseMoved
		if pr.Base == "" {
			pr.Base = recorded.Base
		}
		pr.HeadUpdatedAt = classify.LatestClock(recorded.HeadUpdatedAt, fact.UpdatedAt)
		pr.MergeForward = recorded.MergeForward
		// A close does not end the forward-read observation. A same-head reopen keeps it;
		// readForwardMerge replaces it if the reopen observes a changed head in merging.
		pr.ForwardRead = recorded.ForwardRead
		reopened = true
	}
	if s.plan != nil {
		// Queued reads need the same branch-derived task that the store's scanner assigns.
		pr.Task, _ = s.plan.TaskOfBranch(*issue, pr.Repo, pr.Branch)
	}
	if recorded != nil {
		e.holdPrior(ctx, *recorded)
	}
	if err := e.logOpenedBeside(ctx, tx, pr); err != nil {
		return intake.Result{}, err
	}
	if err := e.putPullRequest(ctx, tx, pr); err != nil {
		return intake.Result{}, err
	}
	if fact.Draft != nil {
		var member *record.PullRequest
		if recorded != nil && recorded.State == record.PullRequestOpen {
			member = recorded
		}
		observed, err := e.recordDraft(ctx, tx, pr.Repo, pr.Number, *fact.Draft, fact.UpdatedAt, member)
		if err != nil {
			return intake.Result{}, err
		}
		pr.Draft, pr.DraftAt, pr.MergeState = observed.Draft, observed.DraftAt, observed.MergeState
	}
	if recorded == nil {
		if err := e.refuseLinkOfAnotherIssue(ctx, tx, pr); err != nil {
			return intake.Result{}, err
		}
	}
	if reopened {
		// A head pushed while closed is the merge landing a synchronize would have recorded.
		// Record it first so the reopen only requeues an ask and hold for a merge still owed. Both
		// are read on the scope of the task whose branch the pull request is on
		// (pullRequestScope), as every fact of a pull request is.
		if err := e.mergeForwardLanded(ctx, tx, s, &pr); err != nil {
			return intake.Result{}, err
		}
		if recorded.HeadSHA != pr.HeadSHA {
			if err := e.readForwardMerge(ctx, tx, s, &pr); err != nil {
				return intake.Result{}, err
			}
		}
		if err := e.askAtReopen(ctx, tx, s, pr); err != nil {
			return intake.Result{}, err
		}
	}
	if s.at() != phase.Implementing {
		// A reopen lands under whatever phase the task stands in, a reviewing round with an
		// approval standing among them, and GitHub recomputes the merge state of a pull request
		// it reopens; the read for it is asked for once, after this handler (Apply's
		// askMergeState).
		return intake.Result{}, nil
	}
	return intake.Result{}, e.ownPullRequestReady(ctx, tx, s, &pr, !fact.ForCompletion)
}

// logOpenedBeside logs, at the commit of the open of pr, one line that names pr and each other open
// pull request of its issue that the record holds on its branch in its repository
// (pullRequestRowsOnBranch), each as owner/name#number (prName): a second pull request from one
// branch replaces none (dispatch://INFRA-5910 D1, R1 of dispatch://INFRA-4091), so the record holds
// both, and this line is where the daemon's log says that the branch holds more than one. An open
// beside none logs nothing.
func (e *Engine) logOpenedBeside(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	rows, err := e.pullRequestRowsOnBranch(ctx, tx, pr.Repo, pr.Branch)
	if err != nil {
		return err
	}
	var beside []string
	for _, row := range rows {
		if row.Issue == pr.Issue && (row.Number != pr.Number || !strings.EqualFold(row.Repo, pr.Repo)) {
			beside = append(beside, prName(row.Repo, row.Number))
		}
	}
	if len(beside) > 0 {
		e.logOnCommit(ctx, "workflow: a pull request opens on a branch where another open pull request of its issue stands, and replaces none",
			"issue", pr.Issue, "branch", pr.Branch, "pullRequest", prName(pr.Repo, pr.Number), "alsoOpen", strings.Join(beside, ", "))
	}
	return nil
}

// ownPullRequestReady moves s's task, which stands in implementing, on its implementer's
// completion (heldImplementationReady) where pr is that task's own pull request (ownOfTask).
// Another pull request on the branch, and a linked pull request, move nothing
// (dispatch://INFRA-5910 decision 5).
func (e *Engine) ownPullRequestReady(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, tells bool) error {
	own, err := e.ownOfTask(ctx, tx, s, *pr)
	if err != nil || !own {
		return err
	}
	return e.heldImplementationReady(ctx, tx, s, pr, tells)
}

// ownOfTask says whether pr is the pull request of s's applicable run, or the task's
// pre-run own pull request where no run exists (scopePullRequestRow).
func (e *Engine) ownOfTask(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) (bool, error) {
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || own == nil {
		return false, err
	}
	return e.samePullRequest(*own, pr), nil
}

// pullRequestSynchronized records the pull request's new head and what the move leaves standing
// (classify.AdvancePullRequestHead). It reads no CI result: a settlement moves nothing, in any
// phase, and the roles that work the issue were told what it said when it arrived (checks,
// dispatch://INFRA-714/spec R1). In reviewing the head's arrival re-asks the round (settleRound):
// any push may change code, so an approval of the previous head does not approve the new one
// (classify.ApprovalStands), whether the push that left it is known yet or not. The push's own
// handler re-asks it again when it arrives, and a round stuck the same way at the same head is
// told once (stuckAs). A synchronize that moves nothing - a redelivery, or one carrying no head -
// changes nothing the round reads, and applies and re-asks nothing. A synchronize of a pull
// request recorded merged changes nothing either: GitHub synchronizes only an open pull request,
// so one observed after the merge is older than it, a late redelivery the merge's missing clock
// cannot fence, as a close or a reopen of a merged pull request is (closed, pullRequestOpened). A
// synchronize that moves no head because it is older than the newest applied
// (classify.LateLifecycle, by GitHub's clock alone, as the release before), or because it returned
// the branch to the recorded head, still names the push its move took, by its sender, while a head
// run is open (classify.NameMove): an arrival whose synchronize said it moved from a head the
// record never held waits for it. Late, it records that alone, and moves and sets nothing else. In
// implementing a head that arrives at the commit the implementer's held completion reports is the
// pull request that completion waited for, and a head it moves to at any other commit moves
// nothing and is told to the architect (heldImplementationReady).
//
// A synchronize rebuilt by a read also names the head and HeadUpdatedAt its lookup found
// (ReadHeadSHA and ReadHeadUpdatedAt). Both must still match here, in this transaction, or the
// synchronize applies nothing. A webhook leaves these fields empty and uses the lifecycle
// clock alone. GitHub's whole-second clock cannot distinguish a move away and back to the same
// head within the recorded second; a later read follows GitHub again.
//
// A head that moves off the one a merge forward was asked of is that merge landing, in whatever
// phase the issue stands (mergeForwardLanded, dispatch://INFRA-4374 R1): the record keeps the new
// head as the merge's, and the phase's worker is told. It is recorded before the phase's own
// handling below, which goes on as it would for any move.
func (e *Engine) pullRequestSynchronized(ctx context.Context, tx pgx.Tx, fact intake.PullRequestSynchronized) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.State == record.PullRequestMerged {
		return intake.Result{}, err
	}
	if fact.ReadHeadSHA != "" && (pr.HeadSHA != fact.ReadHeadSHA || !pr.HeadUpdatedAt.Equal(fact.ReadHeadUpdatedAt)) {
		e.logOnCommit(ctx, "workflow: the record changed after a head read looked it up; the synchronize is dropped",
			"issue", pr.Issue, "pullRequest", pr.Number, "readHead", fact.ReadHeadSHA, "readClock", fact.ReadHeadUpdatedAt,
			"head", pr.HeadSHA, "clock", pr.HeadUpdatedAt)
		return intake.Result{}, nil
	}
	prior := *pr
	named := record.Named{Before: fact.Before, SHA: fact.HeadSHA, Sender: fact.Sender, At: fact.UpdatedAt}
	if classify.LateLifecycle(fact.UpdatedAt, pr.HeadUpdatedAt) {
		if *pr = classify.NameMove(*pr, named); pr.Run == prior.Run {
			return intake.Result{}, nil
		}
		return intake.Result{}, e.putPullRequest(ctx, tx, *pr)
	}
	if fact.Base != "" {
		pr.Base = fact.Base
	}
	arrival := classify.Arrival{Before: fact.Before, Sender: fact.Sender, At: fact.UpdatedAt}
	moved := classify.MovesBy(*pr, fact.HeadSHA)
	if moved {
		*pr = classify.AdvancePullRequestHead(*pr, arrival, fact.HeadSHA)
		takeBackPushedDecision(pr)
	} else {
		*pr = classify.NameMove(*pr, named)
	}
	pr.HeadUpdatedAt = classify.LatestClock(pr.HeadUpdatedAt, fact.UpdatedAt)
	e.holdPrior(ctx, prior)
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	draftMoves := false
	if fact.Draft != nil {
		observed, _, moves, err := e.writeDraft(ctx, tx, pr.Repo, pr.Number, *fact.Draft, fact.UpdatedAt)
		if err != nil {
			return intake.Result{}, err
		}
		pr.Draft, pr.DraftAt, pr.MergeState = observed.Draft, observed.DraftAt, observed.MergeState
		draftMoves = moves
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	if moved {
		if err := e.mergeForwardLanded(ctx, tx, s, pr); err != nil {
			return intake.Result{}, err
		}
		if err := e.readForwardMerge(ctx, tx, s, pr); err != nil {
			return intake.Result{}, err
		}
	}
	switch {
	case s.reviewRoundOpen():
		// One re-ask covers both a head move and a draft flag change, including at a join.
		switch {
		case moved:
			return intake.Result{}, e.reaskRound(ctx, tx, s, pr, prior, byPush)
		case draftMoves:
			return intake.Result{}, e.reaskRound(ctx, tx, s, pr, prior, byDraft)
		}
		return intake.Result{}, nil
	case s.at() == phase.Implementing:
		return intake.Result{}, e.ownPullRequestReady(ctx, tx, s, pr, moved)
	}
	return intake.Result{}, nil
}

// push records a push to the pull request's branch (classify.ApplyPushDropping) and re-asks the
// review round (reaskRound). It records nothing for a push whose After is record.NoCommit: that is
// GitHub's deletion of the branch, which names no code. intake's decodePush makes no fact of a
// deletion, and this test holds for a Push from any other source too. It records nothing for a
// push to a pull request recorded merged either, since the merge has landed: a push after it is
// not code that merged, and once the merge named its head that head is final (merged). The limit
// is a merge that names no head, which no source sends in this release (intake's decodePullRequest
// and daemon's mergeQueueRead both name it): a push made before such a merge but delivered after
// it is not recorded, so it does not take back an approval of the head the record holds, although
// it may be the code that merged.
//
// A push to a branch that is no issue's (claim.BranchIssue) is the push of a linked pull request's
// head (intake's decodePush), and that branch can be the base of other pull requests as well: a
// linked pull request from main onto a release branch has main as its head. GitHub sends no other
// notice that their base moved, so the push is applied as the base push of that branch too
// (basePush), as it would be with no linked pull request on it, under the repository GitHub sent
// it in (intake.Push.BaseRepository), which those pull requests are recorded under.
func (e *Engine) push(ctx context.Context, tx pgx.Tx, fact intake.Push) (intake.Result, error) {
	if fact.After == record.NoCommit {
		return intake.Result{}, nil
	}
	prs, err := e.pullRequestsOnBranch(ctx, tx, fact.Repo, fact.Branch)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.settleRoundsAfter(ctx, tx, func(ctx context.Context) error {
		for at := range prs {
			if err := e.pushedTo(ctx, tx, fact, &prs[at]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return intake.Result{}, err
	}
	if _, isIssueBranch := claim.BranchIssue(fact.Branch); !isIssueBranch {
		return e.basePush(ctx, tx, intake.BasePush{Repo: fact.BaseRepository(), Branch: fact.Branch, Before: fact.Before, After: fact.After})
	}
	return intake.Result{}, nil
}

// pushedTo records fact, a push to the branch of pr, an open pull request on it, as push reads it.
func (e *Engine) pushedTo(ctx context.Context, tx pgx.Tx, fact intake.Push, pr *record.PullRequest) error {
	prior := *pr
	var dropped classify.Dropped
	*pr, dropped = classify.ApplyPushDropping(*pr, record.ClassifiedPush{SHA: fact.After, Before: fact.Before,
		ByReviewApp: e.byReviewApp(fact.Pusher), Sender: fact.Sender})
	takeBackPushedDecision(pr)
	e.holdPrior(ctx, prior)
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	for _, gone := range dropped.Waiting {
		e.warnOnCommit(ctx, "workflow: a pull request holds the most pushes waiting for a link; the oldest is let go",
			"issue", pr.Issue, "pullRequest", pr.Number, "before", gone.Before, "after", gone.SHA)
	}
	if gone := dropped.Repeat; gone != nil {
		e.warnOnCommit(ctx, "workflow: a move holds the most pushes of its two heads made again; the oldest is let go",
			"issue", pr.Issue, "pullRequest", pr.Number, "before", gone.Before, "after", gone.SHA)
	}
	if gone := dropped.Copy; gone != nil {
		e.warnOnCommit(ctx, "workflow: a pull request holds the most pushes of the same two heads on their way; the oldest after the first is let go",
			"issue", pr.Issue, "pullRequest", pr.Number, "before", gone.Before, "after", gone.SHA)
	}
	// A push changes which settlement stands for the head, and that moves nothing: a CI result
	// moves no issue, and the roles that work it were told what the settlement said when it
	// arrived (checks, dispatch://INFRA-714/spec R1). In reviewing the push can be what shows the
	// head the reviewer approved is about to be replaced, so the round is settled again.
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return err
	}
	return e.reaskRound(ctx, tx, s, pr, prior, byPush)
}

func (e *Engine) pullRequestDraft(ctx context.Context, tx pgx.Tx, fact intake.PullRequestDraft) (intake.Result, error) {
	member, err := e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	_, err = e.recordDraft(ctx, tx, fact.Repo, fact.Number, fact.Draft, fact.UpdatedAt, member)
	return intake.Result{}, err
}

// recordDraft writes GitHub's draft flag of the pull request number of repo (writeDraft) and, where
// that moves the pull request into or out of its task's review round, re-asks the round from
// member, the pull request as the round held it before the fact that carries the flag. A nil member
// is a pull request that fact first recorded open - an opened, a reopen, a new link's read - so the
// round before the fact is judged with it as a draft, which the round leaves out as it left out the
// missing row. A round judged from a state that never stood would tell a stuck round again
// (stuckAs).
func (e *Engine) recordDraft(ctx context.Context, tx pgx.Tx, repo string, number int, draft bool, at time.Time, member *record.PullRequest) (*record.PullRequest, error) {
	pr, s, moves, err := e.writeDraft(ctx, tx, repo, number, draft, at)
	if err != nil || !moves {
		return pr, err
	}
	before := *pr
	before.Draft = true
	if member != nil {
		before = *member
	}
	return pr, e.reaskRound(ctx, tx, s, pr, before, byDraft)
}

// writeDraft writes GitHub's draft flag of the pull request number of repo, observed at at, and
// says whether the change can move the review round of the pull request's task, s: the flag changed
// on a linked pull request that is not the task's own, which the round holds draft or not. A merge
// state GitHub reported while the pull request was a draft says only that it was one, so a pull
// request marked ready keeps it as unread rather than letting a stuck round be told on an answer
// GitHub no longer gives. The round then waits for a read of that pull request. A ready_for_review
// event, a reopen, a push and a branch read each ask for one on the commit of the fact that
// carried the flag (askMergeState, whose switch names those facts). A link read and a boot's read
// of the links ask for none: their facts are in no case of that switch, so the row stays unread
// until a later fact of that pull request asks - its own next event, a push, a review or a
// settlement of its head. The daemon reads the links of a running issue again
// (daemon/pull_request_link_reads.go), and GitHub sends the ready_for_review event that asks, so
// that wait is what a missed event costs, not a round that nothing can move.
func (e *Engine) writeDraft(ctx context.Context, tx pgx.Tx, repo string, number int, draft bool, at time.Time) (*record.PullRequest, TaskScope, bool, error) {
	prior, err := e.pullRequestRow(ctx, tx, repo, number)
	if err != nil || prior == nil {
		return prior, TaskScope{}, false, err
	}
	changed, err := e.store.SetPullRequestDraft(ctx, tx, prior.Repo, prior.Number, draft, at, e.now())
	if err != nil {
		return nil, TaskScope{}, false, err
	}
	pr, err := e.pullRequestRow(ctx, tx, prior.Repo, prior.Number)
	if err != nil || !changed {
		return pr, TaskScope{}, false, err
	}
	if !pr.Draft && pr.MergeState == record.MergeStateDraft {
		full, err := e.pullRequest(ctx, tx, pr.Repo, pr.Number)
		if err != nil || full == nil {
			return nil, TaskScope{}, false, err
		}
		full.MergeState = record.MergeStateUnread
		if err := e.putPullRequest(ctx, tx, *full); err != nil {
			return nil, TaskScope{}, false, err
		}
		pr.MergeState = record.MergeStateUnread
	}
	if !pr.Linked {
		return pr, TaskScope{}, false, nil
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return pr, TaskScope{}, false, err
	}
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || e.roundsOwn(own, *pr) {
		return pr, TaskScope{}, false, err
	}
	return pr, s, true, nil
}

// reaskRound re-asks the review round of s's task (settleRound) after a fact that changed one of
// its pull requests - a push, the head it left arriving, GitHub's merge state, the merge - with by
// the fact's summary. pr is the pull request as the fact left it, and prior is the pull request as
// the fact found it. A task whose review round is not open has no round to re-ask.
// Inside settleRoundsAfter, the baseline is the round as the whole batch found it
// (heldBatch.priors), so deduplication does not depend on observation order.
func (e *Engine) reaskRound(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, prior record.PullRequest, by string) error {
	if !s.reviewRoundOpen() {
		return nil
	}
	batch, _ := ctx.Value(heldRoundsKey{}).(*heldBatch)
	if batch != nil && slices.ContainsFunc(batch.rounds, func(pending heldRound) bool {
		return pending.scope.issue.Key == s.issue.Key && pending.scope.walk.Task == s.walk.Task
	}) {
		return nil
	}
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return err
	}
	found := e.withPull(pulls, prior)
	if batch != nil {
		for _, held := range batch.priors {
			found = e.withPull(found, held)
		}
	}
	before := e.reviewRound(s.roundAt(), reviewer, found)
	if batch != nil {
		batch.rounds = append(batch.rounds, heldRound{scope: s, before: before, by: by})
		return nil
	}
	_, err = e.settleRound(ctx, tx, s, reviewer, pulls, before, by)
	return err
}

// holdPrior keeps prior, a pull request as the batch of observations now running found it, for the
// baseline of the round that batch re-asks (reaskRound). The first observation of each pull request
// keeps it: a second write of the same row inside one batch is still the same batch's work. Outside
// settleRoundsAfter it keeps nothing, since each fact settles its own round.
func (e *Engine) holdPrior(ctx context.Context, prior record.PullRequest) {
	batch, _ := ctx.Value(heldRoundsKey{}).(*heldBatch)
	if batch == nil {
		return
	}
	key := keyOf(prior)
	if _, held := batch.priors[key]; held {
		return
	}
	if batch.priors == nil {
		batch.priors = map[PullRequestKey]record.PullRequest{}
	}
	batch.priors[key] = prior
}

// heldRound is a round a re-ask reached while settleRoundsAfter held settlement back: the round as
// it stood before the first observation that reached it, and that observation's summary.
type heldRound struct {
	scope  TaskScope
	before round
	by     string
}

// heldBatch is what settleRoundsAfter holds while one fact's observations are recorded: the rounds
// they reached, and each touched pull request as the batch found it (holdPrior).
type heldBatch struct {
	rounds []heldRound
	priors map[PullRequestKey]record.PullRequest
}

type heldRoundsKey struct{}

// settleRoundsAfter runs apply, which records several observations of one fact, holding back each
// round re-ask they cause, then settles each round they reached once on the record apply left. A
// round judged between two observations of one fact would judge old and new flags together, and
// once it left reviewing the later observation could no longer re-ask it. Inside an outer hold,
// that hold settles.
func (e *Engine) settleRoundsAfter(ctx context.Context, tx pgx.Tx, apply func(context.Context) error) error {
	if _, outer := ctx.Value(heldRoundsKey{}).(*heldBatch); outer {
		return apply(ctx)
	}
	batch := &heldBatch{}
	if err := apply(context.WithValue(ctx, heldRoundsKey{}, batch)); err != nil {
		return err
	}
	for _, pending := range batch.rounds {
		s, err := e.scopeAgain(ctx, tx, pending.scope)
		if err != nil {
			return err
		}
		if !s.reviewRoundOpen() {
			continue
		}
		reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		own, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		pulls, err := e.roundPullsOn(ctx, tx, s, own)
		if err != nil {
			return err
		}
		if _, err := e.settleRound(ctx, tx, s, reviewer, pulls, pending.before, pending.by); err != nil {
			return err
		}
	}
	return nil
}

// merged records the pull request merged, with its merge commit, whatever the issue's phase, and,
// where it is the issue's merge, the pull request of its task that merges, the issue's merge
// snapshot on its own row (record.Store.PutMergeSnapshot: the pull request, its final head, the
// merge commit, the base it merged into, the repository the fact names and GitHub's merged_at),
// whichever row of the table the merge then takes. Every handler of a fact of a pull request reads
// the task whose branch it is on (pullRequestScope), so the merge is taken on that task, where it
// stands (TaskScope.standsAt; closeMerged), which only the task that merges walks to merging: one
// in merging, where the merger merges and the merge is what ends that phase, and one held from
// merging, by a failed merger's claim, an escalation, its owner's stop of its task at its merge
// or the upgrade's data move, since the merge is the one fact GitHub never sends again. A merge
// before merging is the architect's to act on, as the shipped daemon routes it: it is told, and
// the merge is taken once the issue reaches merging
// (transition, through startMove). So is a merge while a parent is held from merging for its
// children, which awaits no merge (it stands at its retro): the release of that hold moves it into
// merging, which takes the merge (StartHeldRetro, through startMove). A merge into the branch of
// another issue's pull request (OtherIssueBase) records the pull request merged with that decision
// (record.PullRequest.MergedIntoIssueBase), and baseMergeStep judges it. The task's own merge into
// the branch of an issue above it is the task's merge, as one into the default branch is, though
// its production check waits for that branch's merge (stackedMergePath); where that issue's plan
// opens no pull request, the owning architect is told that only a pull request from that branch
// carries the change (tellUncarriedBase). Any other is no merge of
// the issue: it writes no merge snapshot, and tells the owning architect once
// (otherIssueBaseReason). The merge there of a pull
// request the issue links holds the issue's close no longer, as every merge of a linked pull
// request does: the review round is asked again (reaskRound) and the
// wait of the issue's merge is judged again (judgeMergeWait), and it opens no production check of
// its own, since its change reaches the default branch only through the merge of that branch. Any
// other merge there takes no merge, here or at a later move into merging (mergeClosesAtMove),
// moves no phase and settles no review round. A task's own pull request that the issue also links
// is the task's own (D2), so its merge is read as the task's merge with no link: merged into the
// branch of an issue not above it, it is a stacked merge, and the architect is told how the issue
// leaves the workflow, as for the same
// merge with no link. A merge of another pull request of the issue's set is mergedNotOwn's. In
// each case, a merge advances production checks waiting for its branch: they open when a later
// merge reaches the default branch or a base that is not another issue's branch. No merge opens a
// production check while its issue runs (dispatch://INFRA-5910 D6): the move into verifying writes
// the newest merge of the set as the snapshot, at which the close reads the checks (closeMerged,
// keepMergeOfRun), and each merge of the run opens its own check in verifying or at the leave. A
// merge that GitHub made before the issue's run began, of a pull request the
// record holds open (a row a clear kept, whose merge event GitHub delivers late) or closed (one
// whose reopen has not reached the daemon), records nothing of the pull request and is asked before
// anything is written (earlierRunChange, decision
// dispatch://INFRA-5910/comment/79bdb032-dba3-46c4-9d5d-3571b2c0bf3e): the pull request is no part
// of that run, so its row goes as a clear takes a row, and the merge itself moves nothing, opens
// no check and tells nobody. The merge is placed by GitHub's merged_at alone (fact.MergedAt): the
// head_updated_at the row holds is when GitHub last changed the pull request before the merge, a
// bound below the merge's time and not that time, so a head pushed before the run began says
// nothing of when GitHub merged it, and a merge event with no merged_at is of the run, as a close
// event with no updated_at is (earlierRunChange). A leave uses the same eligibility rule
// (madeInRun), without substituting head_updated_at for an absent merged_at; the legacy fallback
// remains for ordering merges (record.MergeMadeAt). A redelivered merge changes nothing.
//
// It records the head the merge names, as a close does (closed). A synchronize or a push of that
// head can be lost or wait behind a backlog, and after the merge nothing else moves the record's
// head: the synchronize handler drops a merged record, and the daemon's reads follow only an open
// pull request's head (daemon's followHead). It then drops the pushes the record holds, since the
// head the merge names is final and no push from it is code on its way (classify.CodeOnItsWay). A
// merge that names no head leaves the recorded head and its pushes.
//
// It then tells the architect of each open pull request that the record holds on the merged pull
// request's branch, whose issue is the daemon's own on that repository and project (tellBaseMerged,
// through ownPullRequest), that its base merged (record.BaseMergedNotice; validNoticeKinds says
// why), before the close or the pr-merged notice and in every phase, merging included. It tells
// them once for each merge: a redelivered merge finds the pull request recorded merged and tells
// nobody again.
//
// Where the merged pull request is the own one of a task that merges by itself, it then queues the
// close of each open pull request of the tasks that task needs (closeNeededPullRequests).
//
// A merge during a parent's wait on its children leaves the held start where it stands: the
// return from that wait reads the merge and keeps the path of a merged pull request, back to the
// very start it held (ReturnFromChildren, dispatch://INFRA-3320 R12).
//
// In reviewing, after the architect's notice, the merge settles the review round (settleRound):
// an approval that stands on the head the pull request merged at ends the round and moves the
// issue to its task's next step (accepting, in the default steps), since a merged pull request
// leaves the round nothing to wait on (reviewRound). A person's approval
// (record.ReviewDecision.Person) still waits for the reviewer's completion at that head first.
// Without this, an approval that came before
// the merge would hold the issue in
// reviewing: no read of the merged pull request ever comes (mergeStateOwed), and once the
// reviewer has completed no other fact settles the round. An approval of a head other than the
// one the merge names ends no round: once its reviewer has completed, the round is stuck on other
// code (stuckApprovedOtherCode), and the architect is told once.
func (e *Engine) merged(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMerged) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		return intake.Result{}, e.readUnrecordedLink(ctx, tx, fact.Repo, fact.Number, "merged")
	}
	if pr.State == record.PullRequestMerged {
		return intake.Result{}, nil
	}
	if earlier, err := e.earlierRunChange(ctx, tx, *pr, "merged", fact.MergedAt); err != nil || earlier {
		return intake.Result{}, err
	}
	prior := *pr
	if fact.HeadSHA != "" {
		if fact.HeadSHA != pr.HeadSHA {
			*pr = classify.AdvancePullRequestHead(*pr, classify.Arrival{}, fact.HeadSHA)
		}
		pr.Pushes = nil
	}
	pr.State, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, fact.MergeSHA, fact.MergedAt
	if fact.Base != "" {
		pr.Base = fact.Base
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	base, err := e.OtherIssueBase(ctx, tx, issue.DefaultBranch, pr)
	if err != nil {
		return intake.Result{}, err
	}
	pr.MergedIntoIssueBase = base != nil
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	if err := e.tellBaseMerged(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	s, err := pullRequestScope(ctx, e.store, tx, *issue, *pr)
	if err != nil {
		return intake.Result{}, err
	}
	issue = &s.issue
	own, err := e.ownOfTask(ctx, tx, s, *pr)
	if err != nil {
		return intake.Result{}, err
	}
	// A task's own pull request that the issue also links is the task's own (dispatch://INFRA-5910
	// D2): its merge is the task's merge, linked or not. Linked is read and never stored, so this
	// changes only how the handlers below read it.
	if own {
		pr.Linked = false
	}
	state := baseMergeState{Own: own}
	var event baseMergeEvent
	var ancestor *record.Issue
	if base != nil {
		members, err := e.treeMembers(ctx, tx, *issue)
		if err != nil {
			return intake.Result{}, err
		}
		for _, above := range record.Above(*issue, members) {
			state.Above = append(state.Above, above.Key)
			if above.Key == base.Issue {
				ancestor = &above
			}
		}
		event.BaseIssue = base.Issue
	}
	row, take := baseMergeStep(state, event)
	// own is read over the row written merged above, and never again: a pull request of the branch
	// that opens or reopens after this merge, onto any base, takes its place in nothing (record's
	// pickOwnRow).
	if row.AsOwn {
		pr.MergedIntoIssueBase, pr.MergedAsOwn = row.IntoIssueBase, true
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return intake.Result{}, err
		}
	}
	if take == takeTaskMerge && row.IntoIssueBase && ancestor != nil {
		if err := e.tellUncarriedBase(ctx, tx, *issue, *ancestor, pr); err != nil {
			return intake.Result{}, err
		}
	}
	taken := takenMerge(s)
	if own && s.walk.Merges {
		if err := e.closeNeededPullRequests(ctx, tx, *pr, *issue, taken.Closes); err != nil {
			return intake.Result{}, err
		}
	}
	switch take {
	case takeNoMerge:
		var path stackedCheckPath
		if issue.Phase != phase.Done && !pr.Linked {
			path, err = e.stackedMergePath(ctx, tx, pr)
			if err != nil {
				return intake.Result{}, err
			}
		}
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.PRMergedIntoBaseNotice, Role: claim.RoleArchitect,
			Reason: otherIssueBaseReason(*issue, pr, path, e.checkRole() != "")}); err != nil {
			return intake.Result{}, err
		}
		if pr.Linked {
			if err := e.reaskRound(ctx, tx, s, pr, prior, byMerge); err != nil {
				return intake.Result{}, err
			}
			if _, err := e.judgeMergeWait(ctx, tx, issue.Key, pr, fmt.Sprintf("its linked pull request %s merged into %s", prName(pr.Repo, pr.Number), pr.Base)); err != nil {
				return intake.Result{}, err
			}
		}
		return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
	case takeSetMerge:
		if err := e.mergedNotOwn(ctx, tx, s, pr, prior); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
	}
	// A merge of a task whose work merges by itself (Walk.Merges) is a merge of the issue, and the
	// last of them to come (plan.MergeStep's Last) is the merge the issue's close takes: this
	// handler writes the issue's merge snapshot for that merge alone, and closeMerged takes each
	// such merge, an earlier one ending its task alone. A merged pull request of a task another
	// task needs is no merge of the issue, and the architect is told of it below as of a merge
	// outside merging. Pull requests are keyed by repository and number, so a second pull request
	// on a branch replaces no row. A generation's clear saves deleted merge evidence in the issue's
	// snapshot (clearPullRequests); that evidence alone opens no production check. Before entry
	// into verifying, keepMergeOfRun selects the merge of the set that its checks read. The take of
	// a merge (closeMerged) fills the fields the snapshot lacks too, the whole merge where the issue
	// holds none, for a merge a release before recorded on the pull request's row alone, which the
	// move into merging and the boot's sweep (sweepMerged) take: it fills them from the merged row
	// of the task that merges (completeSnapshotFromRow), and never from a merge into another issue's
	// branch that is no merge of the issue (record.MergedIntoIssueBranch).
	if s.walk.Merges && taken.Last {
		merge := record.Merge{Number: pr.Number, Head: pr.HeadSHA, SHA: fact.MergeSHA, Base: pr.Base, Repo: fact.Repo, MergedAt: fact.MergedAt.UTC()}
		written, err := e.store.PutMergeSnapshot(ctx, tx, pr.Issue, merge)
		if err != nil {
			return intake.Result{}, err
		}
		// The issue is read again, and the scope taken again on it, on the plan the scope above
		// read (pullRequestScopeIn): the snapshot is a field of the issue's row (record.Issue.Merge),
		// which the put of the pull request may also have written, and the move below reads it on
		// the stored issue held by the scope. The write of the snapshot writes no plan row.
		fresh, err := e.store.Issue(ctx, tx, pr.Issue)
		if err != nil || fresh == nil {
			return intake.Result{}, err
		}
		if s, err = pullRequestScopeIn(*fresh, s.plan, *pr); err != nil {
			return intake.Result{}, err
		}
		issue = &s.issue
		// The merge of the issue's current pull request is its newest (PutMergeSnapshot's one case),
		// so a snapshot that refuses it and names another merge is a record this release cannot
		// judge the close on: the close would read the checks at that other merge commit. Say so
		// rather than go on.
		if !written && (issue.Merge.Number != pr.Number || issue.Merge.SHA != fact.MergeSHA) {
			return intake.Result{}, fmt.Errorf("record the merge of %s's pull request #%d at %s: the snapshot of #%d at %s refused it",
				issue.Key, pr.Number, fact.MergeSHA, issue.Merge.Number, issue.Merge.SHA)
		}
	}
	// The task that merges awaits its merge where it stands in merging, held from it included
	// (TaskScope.awaitsMerge).
	if s.awaitsMerge() {
		if _, err := e.closeMerged(ctx, tx, s, pr, pr); err != nil {
			return intake.Result{}, err
		}
	} else {
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-merged", Role: claim.RoleArchitect,
			Reason: fmt.Sprintf("pull request %s of %s merged while its task %q was in %s, not merging", prName(pr.Repo, pr.Number), issue.Key, s.Task(), s.at())}); err != nil {
			return intake.Result{}, err
		}
		if err := e.reaskRound(ctx, tx, s, pr, prior, byMerge); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
}

// takenMerge is what the merge of the own pull request of s's task does by the merge step
// (plan.MergeStep) on s's plan: a run with no plan rows has the one task, whose merge is the last.
func takenMerge(s TaskScope) plan.MergeEffects {
	if s.plan == nil {
		return plan.MergeEffects{Takes: true, Last: true}
	}
	_, effects := plan.MergeStep(s.plan.MergeState(), plan.TaskMerged{Task: s.walk.Task})
	return effects
}

// closeNeededPullRequests queues the close of each open pull request of merged's issue whose task
// is one of needs, the tasks the merged task needs (plan.MergeEffects.Closes): their work reached
// the default branch in this merge. The pull request of another task that merges, and of a task
// only another task that merges needs, stays open.
func (e *Engine) closeNeededPullRequests(ctx context.Context, tx pgx.Tx, merged record.PullRequest, issue record.Issue, needs []string) error {
	if len(needs) == 0 {
		return nil
	}
	prs, err := e.store.TaskPullRequestRows(ctx, tx, merged.Issue)
	if err != nil {
		return fmt.Errorf("read the pull requests of the tasks of %s: %w", merged.Issue, err)
	}
	var open []int
	for _, pr := range prs {
		if pr.State == record.PullRequestOpen && slices.Contains(needs, pr.Task) {
			open = append(open, pr.Number)
		}
	}
	if len(open) == 0 {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.TaskPullRequestsClose{Generation: issue.Generation, Numbers: open,
		Comment: fmt.Sprintf("Merged in #%d.", merged.Number)})
}

// basePullRequestRow is the own pull request of issue key on its branch under repo, open, merged
// or closed.
func (e *Engine) basePullRequestRow(ctx context.Context, tx pgx.Tx, repo, key, branch string) (*record.PullRequest, error) {
	pr, err := e.store.PullRequestRowOnBranch(ctx, tx, key, branch)
	if err != nil || pr == nil {
		return nil, err
	}
	return e.ownPullRequest(ctx, tx, pr, repo)
}

// stackedBaseRow reads the earliest merge of branch after mergedAt. Where none is recorded, it
// reads the issue's own pull request on an issue branch, else the first row in every state.
func (e *Engine) stackedBaseRow(ctx context.Context, tx pgx.Tx, repo, branch string, mergedAt time.Time) (*record.PullRequest, error) {
	recorded, err := e.pullRequestRowsOnBranchInEveryState(ctx, tx, repo, branch)
	if err != nil {
		return nil, err
	}
	var carrier *record.PullRequest
	for at := range recorded {
		row := &recorded[at]
		if row.State != record.PullRequestMerged || !row.MergedAt.After(mergedAt) {
			continue
		}
		if carrier == nil || row.MergedAt.Before(carrier.MergedAt) {
			carrier = row
		}
	}
	if carrier != nil {
		return carrier, nil
	}
	if key, named := claim.BranchIssue(branch); named {
		own, err := e.basePullRequestRow(ctx, tx, repo, key, branch)
		if err != nil || own != nil {
			return own, err
		}
	}
	if len(recorded) == 0 {
		return nil, nil
	}
	return &recorded[0], nil
}

// OtherIssueBase returns the pull request, or a stand-in for an issue, whose branch is pr's
// non-default base and whose issue differs from pr's in the same repository: the first recorded
// pull request of another issue on that branch in every state, so a merged or closed one counts as
// an open one does, and otherwise an issue above pr's in its tree whose own branch
// (claim.IssueBranch) the base names, for which the record holds no pull request yet (an
// acceptance-only ancestor whose code lands in its children opens none). The stand-in carries that
// issue's key and no pull request number. It returns nil if the base is the default branch or
// unknown and no such pull request or ancestor is found. It is the one judge of whether a merge
// went into another issue's branch: merged records its answer on the merged pull request
// (record.PullRequest.MergedIntoIssueBase), which every later reader of that row reads, and the
// daemon's merge read asks it of each merged candidate GitHub answers.
func (e *Engine) OtherIssueBase(ctx context.Context, tx pgx.Tx, defaultBranch string, pr *record.PullRequest) (*record.PullRequest, error) {
	if pr.Base == "" || defaultBranch == "" || pr.Base == defaultBranch {
		return nil, nil
	}
	recorded, err := e.pullRequestRowsOnBranchInEveryState(ctx, tx, pr.Repo, pr.Base)
	if err != nil {
		return nil, err
	}
	for at := range recorded {
		if recorded[at].Issue != pr.Issue {
			return &recorded[at], nil
		}
	}
	ancestor, err := e.ancestorOfBase(ctx, tx, pr)
	if err != nil || ancestor == "" {
		return nil, err
	}
	return &record.PullRequest{Issue: ancestor, Repo: pr.Repo, Branch: pr.Base, Base: pr.Base}, nil
}

// ancestorOfBase is the key of the issue above pr's in its tree whose own branch
// (claim.IssueBranch) pr's base names, "" for none: an ancestor whose code lands in its children
// opens no pull request, so a merge of a child into its branch records no other issue's pull
// request there, and the tree is the one witness that the base is that ancestor's branch.
func (e *Engine) ancestorOfBase(ctx context.Context, tx pgx.Tx, pr *record.PullRequest) (string, error) {
	key, named := claim.BranchIssue(pr.Base)
	if !named || key == pr.Issue {
		return "", nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil || !e.sameRepository(issue.GitHubRepo, pr.Repo) {
		return "", err
	}
	members, err := e.treeMembers(ctx, tx, *issue)
	if err != nil {
		return "", err
	}
	for _, above := range record.Above(*issue, members) {
		if above.Key == key && e.sameRepository(above.GitHubRepo, pr.Repo) {
			return key, nil
		}
	}
	return "", nil
}

type stackedCheckPath struct {
	carrier   *record.PullRequest
	waitFor   string
	after     time.Time
	older     bool
	unordered bool
}

// stackedMergePath follows consecutive, later merges until one reaches a base that is not
// another issue's branch, or a branch still needs to merge. Strictly increasing merge times
// also stop a cycle. Every hop reads its carrier by time (stackedBaseRow).
// If the recorded merge is older or its time cannot order it after this merge, the change waits
// for that branch to merge again.
func (e *Engine) stackedMergePath(ctx context.Context, tx pgx.Tx, pr *record.PullRequest) (stackedCheckPath, error) {
	for pr.Base != "" && !pr.MergedAt.IsZero() {
		if !pr.MergedIntoIssueBase {
			return stackedCheckPath{carrier: pr}, nil
		}
		next, err := e.stackedBaseRow(ctx, tx, pr.Repo, pr.Base, pr.MergedAt)
		if err != nil {
			return stackedCheckPath{}, err
		}
		if next == nil || next.State != record.PullRequestMerged {
			return stackedCheckPath{waitFor: pr.Base, after: pr.MergedAt}, nil
		}
		if !next.MergedAt.IsZero() && next.MergedAt.Before(pr.MergedAt) {
			return stackedCheckPath{waitFor: pr.Base, after: pr.MergedAt, older: true}, nil
		}
		if !next.MergedAt.After(pr.MergedAt) {
			return stackedCheckPath{waitFor: pr.Base, after: pr.MergedAt, unordered: true}, nil
		}
		pr = next
	}
	return stackedCheckPath{}, nil
}

// rowsOnBranchInEveryState is pullRequestRowsOnBranchInEveryState without an Engine: the rows of
// repo on branch under both names of a configured rename pair (ghrepo), newest merge first among
// the merged. The carrier walk reads them, and a runner with no engine (the close read) calls it.
func rowsOnBranchInEveryState(ctx context.Context, records record.Store, renames ghrepo.Renames, tx pgx.Tx, repo, branch string) ([]record.PullRequest, error) {
	rows, err := records.PullRequestRowsOnBranch(ctx, tx, repo, branch)
	if err != nil {
		return nil, err
	}
	if partner, paired := renames.Partner(repo); paired {
		also, err := records.PullRequestRowsOnBranch(ctx, tx, partner.String(), branch)
		if err != nil {
			return nil, err
		}
		rows = append(rows, also...)
	}
	return rows, nil
}

// CarrierCandidates finds recorded merges on a path from merge's base to defaultBranch.
// GitHub ancestry, not the order of these rows, decides which candidate carries the change.
func CarrierCandidates(ctx context.Context, records record.Store, renames ghrepo.Renames, tx pgx.Tx, merge record.Merge, defaultBranch string) ([]record.PullRequest, error) {
	if merge.Repo == "" || merge.Base == "" || defaultBranch == "" {
		return nil, nil
	}
	queue := []string{merge.Base}
	seen := map[string]bool{}
	var candidates []record.PullRequest
	for len(queue) > 0 {
		branch := queue[0]
		queue = queue[1:]
		if seen[branch] {
			continue
		}
		seen[branch] = true
		rows, err := rowsOnBranchInEveryState(ctx, records, renames, tx, merge.Repo, branch)
		if err != nil {
			return nil, err
		}
		for at := range rows {
			row := rows[at]
			if row.State != record.PullRequestMerged || row.MergeSHA == "" {
				continue
			}
			if row.Base == defaultBranch {
				candidates = append(candidates, row)
			} else if row.MergedIntoIssueBase && row.Base != "" {
				queue = append(queue, row.Base)
			}
		}
	}
	slices.SortStableFunc(candidates, func(a, b record.PullRequest) int {
		return cmp.Or(a.MergedAt.Compare(b.MergedAt), cmp.Compare(a.Number, b.Number))
	})
	return candidates, nil
}

// provenCarrier is the earliest of candidates (CarrierCandidates) that a proof of proofs shows
// holds mergeSHA, nil for none. A candidate with no proof is no carrier, whatever its merge time.
func provenCarrier(renames ghrepo.Renames, mergeSHA string, candidates []record.PullRequest, proofs []record.CarrierProof) *record.PullRequest {
	for at := range candidates {
		for _, proof := range proofs {
			if proof.Proves(renames, mergeSHA, candidates[at]) {
				return &candidates[at]
			}
		}
	}
	return nil
}

// A merge only requests a fresh read: its timestamp cannot establish that it contains the change.
func (e *Engine) openStackedChecks(ctx context.Context, tx pgx.Tx, project string, merged *record.PullRequest) error {
	if merged.Branch == "" || merged.Base == "" || merged.MergedAt.IsZero() {
		return nil
	}
	waits, err := e.store.StackedCheckWaits(ctx, tx, project, merged.Repo, merged.Branch)
	if err != nil {
		return err
	}
	if other, ok := e.cfg.RepositoryRenames.Partner(merged.Repo); ok {
		also, err := e.store.StackedCheckWaits(ctx, tx, project, other.String(), merged.Branch)
		if err != nil {
			return err
		}
		waits = append(waits, also...)
	}
	for _, wait := range waits {
		issue, err := e.store.Issue(ctx, tx, wait.Issue)
		if err != nil {
			return err
		}
		if issue == nil || issue.Project != project || !e.sameRepository(issue.GitHubRepo, merged.Repo) {
			continue
		}
		if issue.Phase != phase.Verifying && (issue.Phase != phase.Done || issue.Status != record.DoneStatus) {
			continue
		}
		if err := e.askCloseRead(ctx, tx, *issue); err != nil {
			return err
		}
	}
	return nil
}

// tellBaseMerged writes one base-merged notice (record.BaseMergedNotice; validNoticeKinds says why)
// on the issue of each open pull request that the record holds on the branch of merged, a pull
// request whose merge has just been recorded: the notice names both pull requests and their
// issues, the merge commit and the branch, and reaches that issue's architect by the walk every
// notice of that issue takes. The pull requests are those the record holds open on that branch
// under the record's name of the repository, with an exact match
// (record.Store.OpenPullRequestsOnBase), as a push onto a base is read (basePush). A pull request
// whose issue is recorded on another repository is no pull request of this branch (ownPullRequest)
// and is told nothing; ownPullRequest also drops a pull request of another project's issue, since
// the daemon's store answers no issue of another project (the daemon's projectRecords). A branch
// the record holds no open pull request on tells nobody. It moves no phase, slot or hold: what the
// merged base means for the stacked work is its architect's to judge.
func (e *Engine) tellBaseMerged(ctx context.Context, tx pgx.Tx, merged record.PullRequest) error {
	stacked, err := e.store.OpenPullRequestsOnBase(ctx, tx, merged.Repo, merged.Branch)
	if err != nil {
		return err
	}
	for _, open := range stacked {
		own, err := e.ownPullRequest(ctx, tx, &open, merged.Repo)
		if err != nil {
			return err
		}
		if own == nil {
			continue
		}
		if err := e.notice(ctx, tx, own.Issue, record.Notice{Kind: record.BaseMergedNotice, Role: claim.RoleArchitect,
			Reason: fmt.Sprintf("pull request #%d of %s merged at %s, and pull request #%d of %s is still based on its branch %s",
				merged.Number, merged.Issue, merged.MergeSHA, own.Number, own.Issue, merged.Branch)}); err != nil {
			return err
		}
	}
	return nil
}

// otherIssueBaseReason tells the architect what the merge means for the default branch and
// how the issue leaves the workflow. A child's departure does not depend on the base merging. The
// merge of a pull request the issue links that is not the task's own (merged reads the task's own
// as not linked), in an issue not done yet, holds its close no longer and has the close judged
// again (merged), so its words say that instead: the change reaches the default branch only
// through the base's merge, and this merge opens no production check of its own.
func otherIssueBaseReason(issue record.Issue, pr *record.PullRequest, path stackedCheckPath, checksProduction bool) string {
	if pr.Linked && issue.Phase != phase.Done {
		reason := fmt.Sprintf("Pull request %s, which %s links, merged into `%s`. The merge of a linked pull request holds the issue's close no longer, so the close of %s is judged again. The change reaches the default branch only through the merge of `%s`, directly or through later base merges.",
			prName(pr.Repo, pr.Number), issue.Key, pr.Base, issue.Key, pr.Base)
		if checksProduction {
			reason += " This merge opens no production check of its own."
		}
		return reason
	}
	reason := fmt.Sprintf("Pull request #%d merged into `%s`. This merge closes nothing and moves no phase.", pr.Number, pr.Base)
	reason += stackedBaseMergeClause(issue.DefaultBranch, pr.Base)
	if issue.Phase == phase.Done {
		return reason + " The issue was already done before this merge. Do not write its status."
	}
	reason += stackedDefaultBranchClause(issue.DefaultBranch, path, checksProduction)
	if checksProduction {
		reason += stackedCheckClause(issue.DefaultBranch, path)
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return reason + " " + endRootWords
	}
	return reason + " " + record.EndChildRule
}

// stackedBaseMergeClause is the sentence that the change reaches defaultBranch only with the merge
// of base, directly or through later base merges. otherIssueBaseReason appends it to the reason of
// every merge notice of a pull request merged into another issue's branch
// (record.PRMergedIntoBaseNotice), whatever the phase of its issue.
func stackedBaseMergeClause(defaultBranch, base string) string {
	return fmt.Sprintf(" The change reaches the default branch `%s` only with the merge of `%s`, directly or through later base merges.", defaultBranch, base)
}

// tellUncarriedBase tells the architect that owns issue, once at the merge of its task's own pull
// request pr into the branch of ancestor, that nothing of the workflow carries that branch on where
// ancestor's stored plan opens no pull request (plansNoPullRequest), as `acceptance:owner` alone
// opens none: the issue waits in verifying for a merge into the default branch that holds its
// merge, and only a pull request from that branch makes one. Told nothing, the issue and ancestor,
// whose close waits for the issue beneath it, would wait on each other for ever. An ancestor whose
// plan opens a pull request carries the branch with its own merge, so nothing is told.
func (e *Engine) tellUncarriedBase(ctx context.Context, tx pgx.Tx, issue, ancestor record.Issue, pr *record.PullRequest) error {
	none, err := e.plansNoPullRequest(ctx, tx, ancestor)
	if err != nil || !none {
		return err
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.PRMergedIntoBaseNotice, Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("Pull request %s of %s merged into `%s`, the branch of %s, whose plan opens no pull request. "+
			"Only a pull request from `%s` into the default branch `%s` carries the change there, and no step of %s's plan opens one, "+
			"so %s's close waits until such a pull request merges.",
			prName(pr.Repo, pr.Number), issue.Key, pr.Base, ancestor.Key, pr.Base, issue.DefaultBranch, ancestor.Key, issue.Key)})
}

// plansNoPullRequest says whether the stored plan of issue's run opens no pull request: each of its
// tasks whose work merges by itself (record.StoredPlan.Merging) needs no task and has no step of
// the type implementation (Walk.opensNoPullRequest). An issue with no stored plan, or none that
// merges, is not read as one.
func (e *Engine) plansNoPullRequest(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return false, err
	}
	merging := stored.Merging()
	if len(merging) == 0 {
		return false, nil
	}
	for _, task := range stored.Tasks {
		if merging[task.Task] && (len(task.Needs) > 0 || !record.OwnersRetro(stored.Steps[task.Task])) {
			return false, nil
		}
	}
	return true, nil
}

// stackedDefaultBranchClause gives the facts that the check clause does not say.
func stackedDefaultBranchClause(defaultBranch string, path stackedCheckPath, checksProduction bool) string {
	switch {
	case path.carrier != nil && !checksProduction:
		return fmt.Sprintf(" The change reached `%s` through pull request #%d's merge.", path.carrier.Base, path.carrier.Number)
	case path.older:
		return fmt.Sprintf(" The change will not reach the default branch `%s` through the recorded merge of `%s`: that branch merged before it received the change.",
			defaultBranch, path.waitFor)
	case path.unordered:
		return fmt.Sprintf(" Legion does not count the recorded merge of `%s` as carrying the change to the default branch `%s`: Legion cannot tell whether its recorded merge came before or after this merge (both merged in the same second or no merge time was recorded).",
			path.waitFor, defaultBranch)
	case path.waitFor != "" && !checksProduction:
		return fmt.Sprintf(" A later merge of `%s` can carry the change to the default branch `%s`, directly or through later base merges.", path.waitFor, defaultBranch)
	case path.carrier == nil && path.waitFor == "":
		return fmt.Sprintf(" Legion cannot confirm that this change reaches the default branch `%s` through the recorded merges.", defaultBranch)
	}
	return ""
}

func stackedCheckClause(defaultBranch string, path stackedCheckPath) string {
	switch {
	case path.carrier != nil:
		return fmt.Sprintf(" The production check uses pull request #%d's merge into `%s`.", path.carrier.Number, path.carrier.Base)
	case path.older || path.unordered:
		return fmt.Sprintf(" The production check waits for a later merge of `%s` that reaches `%s` or a branch not recorded for another issue's pull request, directly or through later base merges.", path.waitFor, defaultBranch)
	case path.waitFor != "":
		return fmt.Sprintf(" The production check waits for `%s` to merge into `%s` or a branch not recorded for another issue's pull request, directly or through later base merges.", path.waitFor, defaultBranch)
	default:
		return ""
	}
}

// closeMerged takes the merge of s's task, the task that merges (Walk.Merges), which awaits it in
// merging (or is held from merging, a hold the move clears: a failed merger's claim, an
// escalation, a stopped task's or the upgrade's data move's), on its merged pull request pr, the
// issue's merge. Only that task walks a merge (plan.Line), so a pull request of a task another
// task needs never reaches it: that task never stands in merging.
//
// Its take (takeMerge) is the one function where the two conditions of a merged issue's move meet
// (dispatch://INFRA-5910 D4 and dispatch://INFRA-5580; the second change to land puts them
// together), in this order. First the set's: while a pull request of the issue's set holds the
// close (setHolds: a linked one still open, one whose read is still owed, or one whose repository
// the daemon does not serve or cannot read), the merge moves the issue nowhere. It stays in
// merging, its merger working those pull requests, the architect is told of each once (tellHolds),
// and the holds are answered. The merge or close of the last pull request that holds it judges it
// again (judgeMergeWait), which calls this function at that merge (applied) or at none. Then the
// checks': with nothing of the set holding it, the merge makes the move into verifying, where the
// close waits for the checks of the issue's goal and for the issues beneath it. The move writes
// first, as the issue's merge snapshot, the merge of the set at which that close reads the checks
// (newestMergeOfRun, keepMergeOfRun: the newest by GitHub's merge time of the merges GitHub made
// in the run, a linked one included, applied breaking a tie, D6), so the stored wait and each read
// of the checks are of that merge. The read in verifying opens a production check of that merge and
// one of each other merge of the run (openCheckAtRead, openChecksInVerifying). No fact
// records a merge that GitHub's own time places before the run, neither the read of a link
// (earlierRunCause) nor a merge event (earlierRunChange), and a change of no known time counts in
// the run; the start a run's first phase, or its retro step where the record holds no row of the
// run, writes is one at which each merge of the set the record holds then counts, which the run
// counted while it had no start (runStart), the issue's own among them.
// So a merge in hand that counts for no leave (madeInRun) is a merged row a release before this
// one wrote (main records every merge, an own merge GitHub made while the run had no start among
// them, and writes the start at the first phase, after it, and this release cannot tell that merge
// from one GitHub made before the run's re-entry), with a known merged_at before the run's start.
// A merge with no merged_at counts directly, without the snapshot fallback. An issue that runs at
// the release keeps its work and its phase (dispatch://INFRA-5910 D10; decisions
// dispatch://INFRA-5910/comment/a846b6dc-2461-4a95-8b68-654e77f96dc4 and
// dispatch://INFRA-5910/comment/43272276-9769-4e4d-8951-a7841325e1ee), so main's rule decides there,
// by the rule every leave reads: the merge the issue's snapshot names, where the record holds its
// row merged (mergesOfRun, heldSnapshotMerge), which is the merge main recorded and so pr;
// and where no snapshot names one, a row a release before the snapshot wrote, pr itself.
// The move into verifying is on that merge, so the read of its checks there opens its check, and
// a leave from verifying before that read opens it, as on main.
//
// In a tree that has not left the workflow the move is the table's: the merge's row into verifying,
// where the close waits for anything, which is every merge, since no read of the checks made before
// it counts (enterVerifying), and its row into done where it waits for nothing (transition). The
// issues beneath it are a term of what the close waits for (record.CloseFacts.Beneath, which reads
// record.OpenBeneath), so it waits for them in verifying and holds no slot there; a child that
// waits in verifying is among them, though it holds neither the sign-off nor a parent's hold
// before its retro, which read record.WorkBeneath. A merge is the one fact GitHub never sends
// again, so one that lands after the tree left the workflow, where no transition runs, still stands
// the member in verifying: it writes what the move would that such a tree allows — the task done at
// its merge, the issue's own state, the status testing, the stored wait, its document's row and the
// first read — and tells nobody child-closed, since the member has not closed. It retires nobody
// and suspends nothing: the root's leave suspended the tree already (suspendTree), and the tree's
// close, where the root is done, closes its claims (closeTree). Its next change, if one comes,
// waits until the tree runs again (D10), and its close on its checks comes from the judge, as in a
// running tree (judgeClose). The set holds the move in a tree that left the workflow as in a
// running one. The boot's sweep takes a migrated issue's merge the same way (sweepMerged). Until
// this process's boot has taken the links of the running issues (AwaitBoot), the merge moves the
// issue nowhere either: it waits in merging, and the boot's sweep takes it.
// Its callers never pass a merge into another issue's branch that is no merge of the issue
// (record.MergedIntoIssueBranch): the issue stays where
// it stands. The take itself is takeMerge's, which the owning architect's done on a child held
// with its task stopped also makes (stoppedMergeVerifies): such a child does not await its merge,
// so its merge moved it nowhere.
func (e *Engine) closeMerged(ctx context.Context, tx pgx.Tx, s TaskScope, pr, applied *record.PullRequest) ([]heldLink, error) {
	// A task held from merging still awaits its merge (TaskScope.awaitsMerge), and the move goes
	// on from merging itself, so every row takeMerge writes reads one shape.
	if !s.awaitsMerge() {
		return nil, nil
	}
	return e.takeMerge(ctx, tx, s, pr, applied)
}

// takeMerge takes the merge pr of s, whose task stands at its merge, as closeMerged says. A merge
// that is not the last of the issue (plan.MergeStep) ends its task alone (endEarlierMerge). The
// last takes the holds of its set, the wait for this process's boot, the merge the close reads,
// and the move into verifying or done; it first completes an incomplete merge snapshot from pr
// (completeSnapshotFromRow), so every reading of the close at this merge reads the merge the close
// will read.
func (e *Engine) takeMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr, applied *record.PullRequest) ([]heldLink, error) {
	// Only the task in hand leaves its hold here: the task stands at its merge, which a hold from
	// merging keeps and stoppedMergeVerifies sets on the walk, and the move below writes the move to
	// verifying or done, which ends the hold on the task's row (moveTask, record.Store.MoveTask), its
	// reason and any unknown origin with it.
	s.walk.State, s.walk.HoldReason, s.walk.HoldOriginUnknown = record.TaskRunning, "", false
	if !takenMerge(s).Last {
		return nil, e.endEarlierMerge(ctx, tx, s, pr)
	}
	if err := e.completeSnapshotFromRow(ctx, tx, &s.issue, pr); err != nil {
		return nil, err
	}
	treeLeft, err := record.TreeLeft(ctx, e.store, tx, s.issue.Tree)
	if err != nil {
		return nil, err
	}
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, s.issue.Key)
	if err != nil {
		return nil, err
	}
	if len(holds) > 0 {
		e.logOnCommit(ctx, "workflow: a merged issue's close waits for the pull requests of its set that hold it", "issue", s.issue.Key,
			"tree", s.issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "holds", len(holds), "treeLeft", treeLeft)
		return holds, e.tellHolds(ctx, tx, s.issue, holds)
	}
	waits, err := e.awaitsBoot(ctx, tx)
	if err != nil {
		return nil, err
	}
	if waits {
		e.logOnCommit(ctx, "workflow: a merged issue waits in merging until the boot has taken the links of the running issues", "issue", s.issue.Key,
			"tree", s.issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "treeLeft", treeLeft)
		return nil, nil
	}
	merge, err := e.newestMergeOfRun(ctx, tx, s.issue, applied)
	if err != nil {
		return nil, err
	}
	if merge == nil {
		e.logOnCommit(ctx, "workflow: no merge of the issue's run counts and its snapshot names none the record holds merged, so the merge applied moves the issue as main does (D10)",
			"issue", s.issue.Key, "tree", s.issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "mergedAt", pr.MergedAt)
		merge = pr
	}
	if _, err := e.keepMergeOfRun(ctx, tx, &s.issue, *merge); err != nil {
		return nil, err
	}
	if !treeLeft {
		return nil, e.transition(ctx, tx, s, TriggerPullRequestMerged, record.TaskPlace{}, record.PhaseRow{}, pr, "")
	}
	w := s.walk
	now := e.now()
	ended, err := e.mergedEntry(ctx, tx, &s, pr, now)
	if err != nil {
		return nil, err
	}
	// Choose the row from the whole issue entering verifying with no hold, as storeEnteredWait
	// reads it after the move's write. Read from this entry's time, so no read made before the
	// merge counts (D4).
	entering := s.issue
	entering.Phase, entering.Hold = phase.Verifying, nil
	chosen, err := e.closeWaitFrom(ctx, tx, entering, now)
	if err != nil {
		return nil, err
	}
	row, ok := w.row(phase.Merging, TriggerPullRequestMerged, record.TaskPlace{}, Snapshot{Phase: phase.Merging, CloseWaits: !chosen.wait.Done()})
	if !ok {
		return nil, nil
	}
	// The move out of merging ends the slot binding of its approval (enterVerifying ends it on the
	// table's move, and leave on a move to done): verifying holds no slot (record.MainRule), and a
	// binding left live there would mark a start in retro, an implementer's phase while the issue
	// waits, for a slot no pass gives.
	if err := e.endSlotBinding(ctx, tx, &s.issue); err != nil {
		return nil, err
	}
	status := PhaseStatus(row.To)
	if err := e.status(ctx, tx, s.issue, status, ""); err != nil {
		return nil, err
	}
	// The merge ends the merge step, passed, where it is still open, as in a parked tree
	// (runOverByStanding): no transition runs in a tree that left the workflow, so this move names
	// that end itself, as a move of the table does (nameMoveEnd). The task is done at the merge,
	// the merge row's own place (Row.ToPlace, TableOf), whether the member waits in verifying or
	// closes.
	if err := e.nameMoveEnd(ctx, s, TriggerPullRequestMerged, placeNamed(row.ToPlace, row.To), record.PhaseRow{}); err != nil {
		return nil, err
	}
	if err := e.moveTask(ctx, tx, &s, row.To, row.ToPlace, record.TaskDone); err != nil {
		return nil, err
	}
	if status != "" {
		s.issue.Status = status
	}
	// The issue is written where its tasks put it (putScope): its task that merges done at its
	// merge, and the issue in verifying over that done (derivedStanding). Its wait is then read on
	// the issue as written, and stored (storeEnteredWait).
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return nil, err
	}
	issue, view, err := e.storeEnteredWait(ctx, tx, &s, ended, now)
	if err != nil {
		return nil, err
	}
	e.logOnCommit(ctx, "workflow: a member of a tree that left the workflow waits in verifying at its merge", "issue", issue.Key, "tree", issue.Tree, "pullRequest", pr.Number, "status", issue.Status)
	return nil, e.waitEntered(ctx, tx, issue, view, pr)
}

// endEarlierMerge ends s's task done at its merge, where the merge pr is not the last the issue's
// close takes (plan.MergeStep): the issue goes on where its other tasks put it, with no read of
// its set's holds, no merge snapshot and no entry into verifying, so no check opens while the
// issue runs. A slot binding of that task's approval ends with it. In a running tree the move is
// the table's merge row into done (transition); a tree that left the workflow, where no transition
// runs, writes the same move of the task.
func (e *Engine) endEarlierMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	if binding := s.issue.SlotBinding; binding != nil && binding.Task == s.walk.Task {
		if err := e.endSlotBinding(ctx, tx, &s.issue); err != nil {
			return err
		}
	}
	left, err := record.TreeLeft(ctx, e.store, tx, s.issue.Tree)
	if err != nil {
		return err
	}
	if !left {
		return e.transition(ctx, tx, s, TriggerPullRequestMerged, record.TaskPlace{}, record.PhaseRow{}, pr, "")
	}
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	if err := e.nameMoveEnd(ctx, s, TriggerPullRequestMerged, placeNamed(merge, phase.Done), record.PhaseRow{}); err != nil {
		return err
	}
	if err := e.moveTask(ctx, tx, &s, phase.Done, merge, record.TaskDone); err != nil {
		return err
	}
	_, err = e.putScope(ctx, tx, &s)
	return err
}

// closed records the pull request closed unmerged, which a re-admitted generation drops, and tells
// the architect, whose decision it is whether the work is reopened, reassigned, or cancelled, as the
// shipped daemon routes it. It records the head the close carries, which every synchronize before
// it left, and keeps the close's clock when it is the later one, so a reopen or a synchronize older
// than the close, redelivered late, changes nothing. A close that finds the pull request already
// closed records its head and clock too. When it is newer than the record, it is a second close
// whose reopen has not been delivered yet, and the architect is told; at the record's clock or with
// no clock it is a redelivery, and it tells the architect nothing more. A close of a merged pull
// request changes nothing: GitHub never closes one, so the close is older than the merge, which
// carries no clock to fence it. The phase the notice names is the one the task whose branch the
// pull request is on stands in (issueOfPullRequest), not the one the issue's tasks derive.
//
// A close that GitHub made before the issue's run began, of a pull request the record holds open (a
// row a clear kept, whose close event GitHub delivers late), records nothing of the pull request
// and is asked before anything is written, after the fences of a merged row and of a late clock
// (earlierRunChange, decision dispatch://INFRA-5910/comment/79bdb032-dba3-46c4-9d5d-3571b2c0bf3e):
// the pull request is no part of that run, so its row goes as a clear takes a row, and the close
// itself moves nothing and tells nobody. The stored clock and the lateness fence take the close's
// updated_at. The close's own moment, its closed_at where the fact carries one (a read's) and else
// its updated_at (a webhook's), places it before the run (the link read places its close the same
// way, linkReadChangedAt) and says whether it repeats the close the record holds. A close with no
// clock is of the run.
//
// The close of another task's pull request after the own pull request of a task that merges by
// itself and needs it has merged is the close that merge queued, which Legion makes itself
// (closeNeededPullRequests, closingMerge): no close without a merge, so it tells nobody and reads
// no branch (closedAfterMerge).
func (e *Engine) closed(ctx context.Context, tx pgx.Tx, fact intake.PullRequestClosed) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		return intake.Result{}, e.readUnrecordedLink(ctx, tx, fact.Repo, fact.Number, "closed")
	}
	if pr.State == record.PullRequestMerged || classify.LateLifecycle(fact.UpdatedAt, pr.HeadUpdatedAt) {
		return intake.Result{}, nil
	}
	if pr.State == record.PullRequestOpen {
		if earlier, err := e.earlierRunChange(ctx, tx, *pr, "closed", cmp.Or(fact.ClosedAt, fact.UpdatedAt)); err != nil || earlier {
			return intake.Result{}, err
		}
	}
	repeated := classify.RepeatedClose(*pr, cmp.Or(fact.ClosedAt, fact.UpdatedAt))
	if fact.HeadSHA != "" && fact.HeadSHA != pr.HeadSHA {
		*pr = classify.AdvancePullRequestHead(*pr, classify.Arrival{}, fact.HeadSHA)
	}
	pr.State = record.PullRequestClosed
	pr.HeadUpdatedAt = classify.LatestClock(pr.HeadUpdatedAt, fact.UpdatedAt)
	if err := e.putPullRequest(ctx, tx, *pr); err != nil || repeated {
		return intake.Result{}, err
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	issue := s.issue
	others, held, err := e.openOthers(ctx, tx, issue, *pr)
	if err != nil {
		return intake.Result{}, err
	}
	merging, err := e.closingMerge(ctx, tx, s, *pr)
	if err != nil {
		return intake.Result{}, err
	}
	if merging != nil {
		return intake.Result{}, e.closedAfterMerge(ctx, tx, issue, *pr, *merging, held)
	}
	if held {
		return intake.Result{}, e.tellOthersOpen(ctx, tx, s, prName(pr.Repo, pr.Number), others)
	}
	return intake.Result{}, e.queueBranchRead(ctx, tx, s, *pr)
}

// closingMerge is the merged own pull request of a task that merges by itself whose merge queued
// the close of closed (closeNeededPullRequests): a task of s's plan, the plan closed's issue runs,
// that needs closed's task (plan.MergeEffects.Closes), its own pull request read on its scope
// (scopePullRequestRow). Another task that merges by itself is no such task, whatever the issue's
// last merge names, and nor is closed's own task, whose merge closes no pull request of its own.
// Nil where closed is no task's, or no such task's own pull request but closed itself has merged.
func (e *Engine) closingMerge(ctx context.Context, tx pgx.Tx, s TaskScope, closed record.PullRequest) (*record.PullRequest, error) {
	if closed.Task == "" || s.plan == nil {
		return nil, nil
	}
	state := s.plan.MergeState()
	for _, task := range state.Merging() {
		if _, merge := plan.MergeStep(state, plan.TaskMerged{Task: task}); task == closed.Task || !slices.Contains(merge.Closes, closed.Task) {
			continue
		}
		merging, ok := scopeOn(s.issue, s.plan, task)
		if !ok {
			continue
		}
		merging, err := scopeWithRun(ctx, e.store, tx, merging)
		if err != nil {
			return nil, err
		}
		own, err := e.scopePullRequestRow(ctx, tx, merging)
		if err != nil {
			return nil, err
		}
		if own != nil && own.State == record.PullRequestMerged && !e.samePullRequest(*own, closed) {
			return own, nil
		}
	}
	return nil, nil
}

// closedAfterMerge applies the close of closed, the pull request of another task of issue's plan,
// after merging, the own pull request of the task that merges, merged (closingMerge): the work
// closed holds merged in merging. It tells nobody of it and queues no read of the task branches,
// which decide a close without a merge. Where no other open pull request of the set holds the
// issue's close (held, openOthers), the wait of the issue's merge is judged again, as the last close
// without a merge judges it (lastClosed): a pull request the issue links holds that wait while it
// is open.
func (e *Engine) closedAfterMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, closed, merging record.PullRequest, held bool) error {
	name := prName(closed.Repo, closed.Number)
	e.logOnCommit(ctx, "workflow: the pull request of another task closed after the merge of the task that merges; the work it holds merged there, so the close tells nobody",
		"issue", issue.Key, "pullRequest", name, "task", closed.Task, "merged", prName(merging.Repo, merging.Number), "held", held)
	if held {
		return nil
	}
	_, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("the pull request %s of task %q closed after its work merged in %s",
		name, closed.Task, prName(merging.Repo, merging.Number)))
	return err
}

// earlierRunChange applies to pr, a pull request whose merge or close (what: "merged" or "closed")
// GitHub made at made, the rule of a pull request that GitHub merged or closed before the run of
// its issue began, which is no part of that run (dispatch://INFRA-5910 D6, decision
// dispatch://INFRA-5910/comment/79bdb032-dba3-46c4-9d5d-3571b2c0bf3e). made is GitHub's own time of
// the change as its event carries it: a merge's merged_at, and a close's closed_at where the fact
// carries one (a daemon read's or a link read's), else its updated_at; zero where the event carries
// none. A change of no known time is of the run, since nothing says it is older than the run, so
// where made is zero this applies nothing: a merge event with no merged_at counts in the run,
// whatever the record holds of when GitHub last changed the pull request (head_updated_at), which is
// a bound below the merge's time and not that time.
// The handlers of that merge and that close (merged, closed) ask it before they write anything: the
// close of a row the record holds open, a row a clear kept, whose close no fact brought since, whose
// event GitHub delivers late; the merge of a row the record holds open, such a row, or closed, one
// whose reopen has not reached the daemon, so that no merge the record holds is one GitHub's own
// time places before the run. Where the change is before the run began, by the one rule by which a
// leave counts a merge and the read of a link places a change (changedInRun, with the own the leave
// passes, ownOfRow), the fact records nothing of the pull request, as the read of its link records
// nothing of it (pullRequestLinkRead, earlierRunCause): its row goes as a clear takes a row
// (record.Store.ClearEarlierRunPullRequest), so no reader of a merged or closed row meets it, not
// the leave, not StepFinished, not pickOwnRow, and where the issue links it, its link is marked
// read with nothing recorded (record.PullRequestLink.ClearedRead), so no later read of the link
// records that change either, and the wait of the issue's merge is judged again (judgeMergeWait),
// since a link whose row stood open held the close. The change itself moves nothing, opens no check
// and tells nobody: no `pr-merged`, no base-merged notice and no close notice. It answers whether it
// applied; a merged row, a change of no known time, and a pull request whose issue the record does
// not hold, are the handler's as before.
func (e *Engine) earlierRunChange(ctx context.Context, tx pgx.Tx, pr record.PullRequest, what string, made time.Time) (bool, error) {
	if pr.State == record.PullRequestMerged || made.IsZero() {
		return false, nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return false, err
	}
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	own, err := e.ownOfRow(ctx, tx, *issue, pr)
	if err != nil || changedInRun(made, own, *issue, run) {
		return false, err
	}
	if err := e.store.ClearEarlierRunPullRequest(ctx, tx, issue.Key, pr.Repo, pr.Number); err != nil {
		return false, err
	}
	name := prName(pr.Repo, pr.Number)
	began := "its run has no start recorded and stands in " + string(issue.Phase)
	if run != nil {
		began = "its run began at " + run.StartedAt.UTC().Format(time.RFC3339)
	}
	e.logOnCommit(ctx, "workflow: a merge or a close GitHub made before the issue's run began records nothing of the pull request",
		"issue", issue.Key, "pullRequest", name, "cause", fmt.Sprintf("GitHub %s it at %s, before %s", what, made.UTC().Format(time.RFC3339), began),
		"own", own, "linked", pr.Linked)
	if !pr.Linked {
		return true, nil
	}
	if err := e.store.MarkPullRequestLinkClearedRead(ctx, tx, pr.Repo, pr.Number); err != nil {
		return false, err
	}
	_, err = e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its linked %s, %s before this run began, is recorded no more", name, what))
	return true, err
}

// tellOthersOpen tells the architect of s's issue that the pull request named closed, of its set,
// was closed without a merge while others, the pull requests of the set still open (openOthers),
// stand open, one of them at least holding the close: a notice of its own kind,
// `pr-closed-others-open`, which names each of them, and the one thing that close does.
// s names the closed pull request's task and its standing phase.
func (e *Engine) tellOthersOpen(ctx context.Context, tx pgx.Tx, s TaskScope, closed string, others []string) error {
	issue := s.issue
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-closed-others-open", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s of %s was closed without a merge while its task %q was in %s. These pull requests of %s are still open: %s. "+
			"So nothing of %s moves, and a pull request left closed holds nothing of its close.",
			closed, issue.Key, s.Task(), s.at(), issue.Key, strings.Join(others, ", "), issue.Key)})
}

// queueBranchRead queues, in the transaction of the close of closed, the last open pull request of
// s's issue's set that held its close (openOthers), closed without a merge, the daemon's read of the
// open pull requests on each branch a task of the issue holds (record.PullRequestBranchRead, at the
// issue's generation, of the branches taskBranches names), and decides nothing of the close: the
// read's end decides it (pullRequestBranchRead). An issue with no branch to read decides at once
// (lastClosed), naming s's task and its standing phase.
func (e *Engine) queueBranchRead(ctx context.Context, tx pgx.Tx, s TaskScope, closed record.PullRequest) error {
	issue := s.issue
	branches, err := e.taskBranches(ctx, tx, issue)
	if err != nil {
		return err
	}
	name := prName(closed.Repo, closed.Number)
	if len(branches) == 0 {
		return e.lastClosed(ctx, tx, s, name)
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.PullRequestBranchRead{Generation: issue.Generation, Repo: closed.Repo, Number: closed.Number,
		Branches: branches}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the last open pull request of an issue closed without a merge; the daemon reads the branches of its tasks on GitHub before it decides the close",
		"issue", issue.Key, "pullRequest", name, "branches", strings.Join(branches, ", "))
	return nil
}

// taskBranches is each branch a task of issue's plan at its generation holds in the issue's
// repository (record.StoredPlan.HoldsBranch), in name order, each once: the issue's own branch for
// an issue with no plan rows. It is none for an issue whose record names no GitHub repository.
func (e *Engine) taskBranches(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]string, error) {
	if issue.GitHubRepo == "" {
		return nil, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	candidates := []string{claim.IssueBranch(issue.Key)}
	if stored != nil {
		candidates = candidates[:0]
		for _, task := range stored.Tasks {
			candidates = append(candidates, task.BranchOf(issue.Key))
		}
	}
	var branches []string
	for _, branch := range candidates {
		if !slices.Contains(branches, branch) && stored.HoldsBranch(issue, issue.GitHubRepo, branch) {
			branches = append(branches, branch)
		}
	}
	slices.Sort(branches)
	return branches, nil
}

// pullRequestBranchRead applies the end of the daemon's read of the branches of an issue's tasks,
// which the close of the last open pull request of its set that held its close queued
// (intake.PullRequestBranchReadDone, record.PullRequestBranchRead; dispatch://INFRA-5910 D5, R2 of
// dispatch://INFRA-4091). Each pull request the read found open is recorded first, as its opened
// would record it (pullRequestOpened), a reopen where the record holds it closed, and a round those
// opens re-ask is settled once all of them are recorded (settleRoundsAfter).
// If any open pull request holds the close (openOthers), the architect gets `pr-closed-others-open`, no
// `pr-closed-unmerged` is sent, and nothing moves; otherwise lastClosed decides the close.
func (e *Engine) pullRequestBranchRead(ctx context.Context, tx pgx.Tx, fact intake.PullRequestBranchReadDone) (intake.Result, error) {
	if err := e.settleRoundsAfter(ctx, tx, func(ctx context.Context) error {
		for _, opened := range fact.Open {
			recorded, err := e.pullRequestRow(ctx, tx, opened.Repo, opened.Number)
			if err != nil {
				return err
			}
			opened.Reopened = recorded != nil && recorded.State == record.PullRequestClosed
			if _, err := e.pullRequestOpened(ctx, tx, opened); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return intake.Result{}, err
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	closed, err := e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	var why string
	switch {
	case issue.Generation != fact.Generation:
		why = fmt.Sprintf("the issue stands at generation %d, and the read was queued at generation %d", issue.Generation, fact.Generation)
	case !InWorkflow(*issue):
		why = "the issue has left the workflow"
	case closed == nil || closed.Issue != issue.Key || closed.State != record.PullRequestClosed:
		why = "the record no longer holds the pull request closed for the issue"
	}
	if why != "" {
		e.logOnCommit(ctx, "workflow: the read of the branches of an issue's tasks ended after the issue moved on; it decides nothing",
			"issue", fact.Issue, "pullRequest", prName(fact.Repo, fact.Number), "why", why)
		return intake.Result{}, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	s, err := pullRequestScopeIn(*issue, stored, *closed)
	if err != nil {
		return intake.Result{}, err
	}
	name := prName(closed.Repo, closed.Number)
	others, held, err := e.openOthers(ctx, tx, *issue, *closed)
	if err != nil {
		return intake.Result{}, err
	}
	if held {
		return intake.Result{}, e.tellOthersOpen(ctx, tx, s, name, others)
	}
	if fact.Unread != "" {
		e.logOnCommit(ctx, "workflow: the read of a branch of an issue's tasks failed; the close of its last open pull request is decided as if that branch held none open",
			"issue", issue.Key, "pullRequest", name, "unread", fact.Unread)
	}
	return intake.Result{}, e.lastClosed(ctx, tx, s, name)
}

// lastClosed decides the close of the pull request named closed, the last open one of s's issue's
// set that held its merge, closed without a merge, where no pull request that holds it is open
// (dispatch://INFRA-5910 D5, decisions 9 and 12): the wait of the issue's merge is judged again
// (judgeMergeWait), since another pull request merged may move the issue's merge on at this close,
// into verifying, where the close waits for the checks of its goal and the issues beneath it, which
// the move tells the architect (close-waits). Where no merge of the issue's task is in hand, the
// architect gets `pr-closed-unmerged`. A merge in hand that waits for this process's boot
// (judgedMerge.waits) is told nothing either: the boot's sweep moves the issue as this close would.
// s names the closed pull request's task and its standing phase, which the notice names.
func (e *Engine) lastClosed(ctx context.Context, tx pgx.Tx, s TaskScope, closed string) error {
	issue := s.issue
	judged, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its last open pull request %s closed without a merge", closed))
	if err != nil || judged.moved || judged.waits || len(judged.holds) > 0 {
		return err
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-closed-unmerged", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("pull request %s of %s closed without merging while its task %q was in %s", closed, issue.Key, s.Task(), s.at())})
}

// openOthers is each pull request of issue's set other than closed that is still open, as
// owner/name#number, closed being one of the set that has just closed: each open pull request of
// the set (pullRequestSet), in its order, and then each link that holds the issue's close with no
// open row (setHolds). held says whether one of them holds the close (dispatch://INFRA-5910 D4,
// D5): a link with no open row does, and an open one does where holdsOpen says so. An open pull
// request of a task that the issue does not link and that is not the task's own is named, and holds
// nothing.
func (e *Engine) openOthers(ctx context.Context, tx pgx.Tx, issue record.Issue, closed record.PullRequest) (others []string, held bool, err error) {
	set, err := e.pullRequestSet(ctx, tx, issue.Key)
	if err != nil {
		return nil, false, err
	}
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return nil, false, err
	}
	for _, pr := range set {
		if pr.State != record.PullRequestOpen || (pr.Number == closed.Number && strings.EqualFold(pr.Repo, closed.Repo)) {
			continue
		}
		others = append(others, prName(pr.Repo, pr.Number))
		if !held {
			if held, err = e.holdsOpen(ctx, tx, issue, holds, pr); err != nil {
				return nil, false, err
			}
		}
	}
	for _, hold := range holds {
		switch {
		case hold.row != nil:
			continue
		case hold.link.Refused != "":
			others = append(others, prName(hold.link.Repo, hold.link.Number)+" (Legion cannot read it)")
		default:
			others = append(others, prName(hold.link.Repo, hold.link.Number)+" (Legion has not read it yet)")
		}
		held = true
	}
	return others, held, nil
}

// holdsOpen says whether pr, an open pull request of issue's set, holds the issue's close
// (dispatch://INFRA-5910 D4, D5): it is a link of holds, the links that hold the close (setHolds),
// or it is the own pull request of its task (ownOfTask, open and so not merged). Another open
// pull request on the task's branch onto another base that the issue does not link holds nothing.
func (e *Engine) holdsOpen(ctx context.Context, tx pgx.Tx, issue record.Issue, holds []heldLink, pr record.PullRequest) (bool, error) {
	if slices.ContainsFunc(holds, func(held heldLink) bool { return held.row != nil && e.samePullRequest(*held.row, pr) }) {
		return true, nil
	}
	s, err := pullRequestScope(ctx, e.store, tx, issue, pr)
	if err != nil {
		return false, err
	}
	return e.ownOfTask(ctx, tx, s, pr)
}

// dequeued writes the daemon's one read of a pull request that GitHub reports left the merge
// queue (intake.PullRequestDequeued, record.MergeQueueRead), while the issue stands in merging at
// the head the event names (MergingAt). A removal GitHub gives the reason intake.DequeuedByMerge
// for is the merge itself, so it writes no read and the merger is told nothing. GitHub sends that
// removal once it has recorded the merge, so it reports the merge (intake.PullRequestDequeued.Merge),
// which is applied here as the pull request's closed applies it (merged); whichever of the two comes
// second finds the pull request merged, or the issue out of merging, and changes nothing. A removal
// by the merge that reports none leaves the merge to the closed, and a closed that never arrives is
// applied by the read of the base that the merge's own push asks for (basePush), by Dispatch's
// redelivery sweep, or by the daemon's per-issue read at its next start. Any other reason, or none
// from a listener that relays none, writes the read.
func (e *Engine) dequeued(ctx context.Context, tx pgx.Tx, fact intake.PullRequestDequeued) (intake.Result, error) {
	pr, err := e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil {
		return intake.Result{}, err
	}
	read := record.MergeQueueRead{Repo: pr.Repo, Number: fact.Number, Head: fact.HeadSHA}
	issue, _, why, err := MergingAt(ctx, e.store, tx, pr.Issue, read.RepoOf, read.Number, read.Head)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if why != "" {
		e.logOnCommit(ctx, "workflow: a pull request left the merge queue where its issue does not merge at that head; nothing is read",
			"issue", issue.Key, "pullRequest", fact.Number, "head", fact.HeadSHA, "why", why)
		return intake.Result{}, nil
	}
	if fact.Reason == intake.DequeuedByMerge {
		if fact.Merge != nil {
			e.logOnCommit(ctx, "workflow: a pull request in merging left the merge queue by its merge, which the event reports; the merge is applied, and nothing is read",
				"issue", issue.Key, "pullRequest", fact.Number, "head", fact.HeadSHA, "mergeCommit", fact.Merge.MergeSHA)
			return e.merged(ctx, tx, *fact.Merge)
		}
		e.logOnCommit(ctx, "workflow: a pull request in merging left the merge queue by its merge; nothing is read, and its closed applies the merge",
			"issue", issue.Key, "pullRequest", fact.Number, "head", fact.HeadSHA)
		return intake.Result{}, nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, read); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: a pull request in merging left the merge queue; the daemon reads it from GitHub once",
		"issue", issue.Key, "pullRequest", fact.Number, "head", fact.HeadSHA)
	return intake.Result{}, nil
}

// mergeQueueReadDone writes the message that tells the issue's merger its pull request left the
// merge queue (record.MergeQueueRemoval), once the daemon's read of the pull request found no
// merge (intake.MergeQueueReadDone).
func (e *Engine) mergeQueueReadDone(ctx context.Context, tx pgx.Tx, fact intake.MergeQueueReadDone) (intake.Result, error) {
	removal := record.MergeQueueRemoval{Repo: fact.Repo, Number: fact.Number, Head: fact.Head, Unread: fact.Unread}
	issue, _, why, err := MergingAt(ctx, e.store, tx, fact.Issue, removal.RepoOf, removal.Number, removal.Head)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if why != "" {
		e.logOnCommit(ctx, "workflow: the merge-queue read finished after the issue left merging at that head; the merger is not told",
			"issue", issue.Key, "pullRequest", fact.Number, "head", fact.Head, "unread", fact.Unread, "why", why)
		return intake.Result{}, nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, removal); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the merger is owed word that its pull request left the merge queue",
		"issue", issue.Key, "pullRequest", fact.Number, "head", fact.Head, "unread", fact.Unread)
	return intake.Result{}, nil
}

// MergingAt reads in tx what the merging rule judges issue key by: the issue, whether its tree has
// left the workflow (record.TreeLeft) and the pull request whose merge is judged. That pull request
// is read on the task repo#number is of (pullRequestScope: the task whose branch it is on, else the
// task the issue's merge names, as for a linked pull request or one the record does not hold for
// the issue): that task's own pull request, the one its run names where its place has a run, ended
// or not, and its own by the record's ranking where it has none (scopePullRequestRowIn), and where
// that is not repo#number, repo#number itself where the issue links it. So the removal of one
// task's pull request from the merge queue is judged on that task, whatever another task that
// merges by itself stands at. repoOf names the repository of the pull request number names, given
// the issue's own (record.Issue.GitHubRepo): the RepoOf of the merge-queue row its caller writes or
// runs (record.MergeQueueRead.RepoOf, MergeQueueRemoval.RepoOf). It returns the issue and that pull
// request, with why the workflow no longer works that task's merging phase at head of pull request
// number (leftMergingAt), "" while it does. An issue the record does not hold is a nil issue, no
// pull request and no reason. The facts that write the read and the merger's message (dequeued,
// mergeQueueReadDone) and the daemon's outbox rows that read the pull request and deliver the
// message read the issue through this one read, so all four judge it from the same records. It is
// exported for those outbox rows (the daemon's mergingAt). The pull request is its row alone: no
// caller writes it back, and none reads what it remembers of its settled heads.
func MergingAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, repoOf func(issueRepo string) string, number int, head string) (*record.Issue, *record.PullRequest, string, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, nil, "", err
	}
	treeLeft, err := record.TreeLeft(ctx, store, tx, issue.Tree)
	if err != nil {
		return nil, nil, "", err
	}
	repo := repoOf(issue.GitHubRepo)
	named, err := store.PullRequestRowByNumber(ctx, tx, repo, number)
	if err != nil {
		return nil, nil, "", err
	}
	if named == nil || named.Issue != key {
		named = &record.PullRequest{Issue: key, Repo: repo, Number: number}
	}
	s, err := pullRequestScope(ctx, store, tx, *issue, *named)
	if err != nil {
		return nil, nil, "", err
	}
	pr, err := scopePullRequestRowIn(ctx, store, tx, s)
	if err != nil {
		return nil, nil, "", err
	}
	if !namesPullRequest(pr, repo, number) && named.Linked {
		pr = named
	}
	return issue, pr, leftMergingAt(s, treeLeft, pr, repo, number, head), nil
}

// leftMergingAt says why the workflow no longer works the merging phase of s's task at head of pull
// request number of repo, or "" while it does.
func leftMergingAt(s TaskScope, treeLeft bool, pr *record.PullRequest, repo string, number int, head string) string {
	switch at := s.at(); {
	case at != phase.Merging:
		return fmt.Sprintf("the pull request's task stands in %s, not merging", at)
	case record.OutOfWorkflow(s.issue.Status):
		return fmt.Sprintf("the issue is out of the workflow at status %s", s.issue.Status)
	case treeLeft:
		return "the issue's tree left the workflow"
	case pr == nil:
		return "the record holds no pull request for the pull request's task"
	case !namesPullRequest(pr, repo, number):
		return fmt.Sprintf("the record holds pull request %s for the pull request's task", prName(pr.Repo, pr.Number))
	case pr.State != record.PullRequestOpen:
		return fmt.Sprintf("the pull request is %s", pr.State)
	case pr.HeadSHA != head:
		return fmt.Sprintf("the record holds the pull request at %s", pr.HeadSHA)
	}
	return ""
}

// namesPullRequest says whether pr is number of repo, the repository compared without case.
func namesPullRequest(pr *record.PullRequest, repo string, number int) bool {
	return pr != nil && pr.Number == number && strings.EqualFold(pr.Repo, repo)
}

// GitHub is read before this fact is applied, so the task or its handoff may have changed.
// An applicable run's recorded pull request, including none, remains authoritative.
// Only the absence of an applicable run permits the task-level lookup; the issue's merge
// lookup is reserved for scopes without a task row.
func (e *Engine) pullRequestMissing(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMissing) (intake.Result, error) {
	s, ok, err := e.issueOfPullRequest(ctx, tx, record.PullRequest{Issue: fact.Issue, Repo: fact.Repo, Branch: fact.Branch})
	if err != nil || !ok || s.at() != phase.Implementing {
		return intake.Result{}, err
	}
	issue := s.issue
	row, err := e.phaseRowOn(ctx, tx, issue, s.walk, claim.RoleImplementer)
	if err != nil || row.HandoffCommit != fact.HandoffCommit {
		return intake.Result{}, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || record.LetsImplementationMove(pr) {
		return intake.Result{}, err
	}
	worker, err := e.taskWorkerOf(ctx, tx, s, claim.RoleImplementer)
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s's implementer completed at %s, and GitHub shows no open pull request on %s %s, so %s stays in implementing. "+
			"Tell its implementer (envoy_publish to `%s%s`) to open the pull request from %s; the daemon records it and moves %s to the next step of its task once it is open at %s. "+
			"When the work should not go on, decide %s's phase as for a pull request closed without merging.",
			issue.Key, fact.HandoffCommit, fact.Repo, fact.Branch, issue.Key, notify.RoleTopicPrefix, worker, fact.Branch, issue.Key, fact.HandoffCommit, issue.Key)})
}

// tellPullRequestAtAnotherHead tells issue's architect, under pullRequestMissing's kind, that the
// completion its implementer's row holds waits on a pull request at its own commit while pr, the
// pull request the record holds open for the issue, stands at another head: the issue stays in
// implementing (heldImplementationReady, and handoff's hold of a completion applied with GitHub
// unread). The reason names both heads and the topic of this task's recorded implementer, and
// says what moves the task on in a way the `legion` tool takes, which
// holds an implementing round's record to the commit the workspace stands on, `@-`, and that
// commit to the branch at origin: where the pull request's head holds the completion's commit,
// the implementer stands on that head and completes there; where the completion's commit is newer,
// GitHub did not move the pull request onto the push, and the implementer carries it with an empty
// commit of its own, pushes it and completes there. Its jj commands run in the working copy of the
// task the pull request's branch is of (Engine.WorkingCopyArg): the issue's for its own branch, and
// the task's own, as its task text names it, for a branch of its own.
func (e *Engine) tellPullRequestAtAnotherHead(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr record.PullRequest) error {
	issue := s.issue
	worker, err := e.taskWorkerOf(ctx, tx, s, claim.RoleImplementer)
	if err != nil {
		return err
	}
	working := e.WorkingCopyArg(issue, pr.Branch)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s's implementer completed at %s, and its pull request #%d on %s %s is open at %s as the daemon records it, so %s stays in implementing: the daemon moves it on only on a pull request at the commit the completion reports. "+
			"Tell its implementer (envoy_publish to `%s%s`): if %s holds %s, to stand on it (`jj -R %s git fetch`, then `jj -R %s new %s@origin`), write its handoff record with `head` set to %s and complete again; "+
			"if %s is newer, GitHub did not move the pull request onto the push, so to carry it with an empty commit of its own (`jj -R %s new --no-edit --insert-after @- -m '%s: carry the pull request to the pushed commit'`), push it, and complete at that new `@-` with a handoff record that names it. "+
			"The daemon moves %s to the next step of its task once the pull request's head is the commit its completion reports. "+
			"When the work should not go on, decide %s's phase as for a pull request closed without merging.",
			issue.Key, row.HandoffCommit, pr.Number, pr.Repo, pr.Branch, pr.HeadSHA, issue.Key, notify.RoleTopicPrefix, worker,
			pr.HeadSHA, row.HandoffCommit, working, working, pr.Branch, pr.HeadSHA, row.HandoffCommit, working, issue.Key, issue.Key, issue.Key)})
}
