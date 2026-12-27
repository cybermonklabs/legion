package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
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
// through it but five, named below. It is written where a pull request is opened, reopened,
// synchronized, pushed to, closed or merged, a CI settlement, a mergeability read and the end of
// its second read (conflictConfirmDone), a merge forward's ask (mergeForward), its
// withdrawal (withdrawUnowed), its landing (mergeForwardLanded), its clearing
// (clearMergeForward), and the answer to a queued pre-upgrade forward-merge read.
// Routing them through one function is what makes forgetting it hard rather than easy.
//
// The five exceptions write the row through the store themselves, and each says why where it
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
// fence. The draft flag marks no issue moved on its own; settling the round marks any resulting
// move. A close, merge or reopen of a pull request its issue left on another repository writes
// only that row. Once the issue holds the pull request again, a fresh read applies the end in full.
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
	// write of that copy, at the new head, ends it again. The five writes that bypass this helper
	// move no head.
	if notice := pr.ConflictNotice; notice != nil && (notice.Head != pr.HeadSHA || (recorded != nil && recorded.HeadSHA != pr.HeadSHA)) {
		pr.ConflictNotice = nil
	}
	// Do not let a queued comparison become current again after a head or target changes
	// and returns to its old value. Check the observation too: callers hold pr by value.
	if read := pr.ForwardRead; read != nil && (read.Head != pr.HeadSHA || read.BaseBranch != pr.Base ||
		recorded != nil && (recorded.HeadSHA != pr.HeadSHA || recorded.Base != pr.Base)) {
		pr.ForwardRead = nil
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
		if err := e.endSlotBindingForNewPullRequest(ctx, tx, pr); err != nil {
			return err
		}
	}
	if err := e.store.PutPullRequest(ctx, tx, pr); err != nil {
		return err
	}
	if recording {
		if err := intake.NoteRecorded(ctx, tx, intake.PullRequestNamesOf(e.cfg.RepositoryRenames, pr.Repo), pr.Number); err != nil {
			return err
		}
	}
	if recorded != nil && !pullRequestNews(*recorded, pr) {
		return nil
	}
	return e.store.MarkIssueMoved(ctx, tx, pr.Issue, e.now())
}

<<<<<<< HEAD
||||||| merged common ancestors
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

=======
func (e *Engine) endSlotBindingForNewPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil || issue.SlotBinding == nil {
		return err
	}
	ends, err := e.endsSlotBinding(ctx, tx, *issue, pr)
	if err != nil || !ends {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	// A sibling task's pull request does not replace the pull request in the slot binding.
	if stored != nil {
		task, held := stored.TaskOfPullRequest(*issue, pr.Repo, pr.Number, pr.Branch)
		if !held {
			task, _ = stored.MergingTask()
		}
		if task != issue.SlotBinding.Task {
			return nil
		}
	}
	return e.endSlotBinding(ctx, tx, issue)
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

>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
// the daemon's own act on a conflict it already recorded, and its landing rides on the head move.
// A forward-merge answer, a second conflict read that found no change, and clearing BaseMoved
// are bookkeeping alone.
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
//
// The reopen of a row its issue left on another repository whose close was written on the row
// alone is written so too (reopenLeftRow): open again, at the reopen's clock, and nothing more.
func (e *Engine) pullRequestOpened(ctx context.Context, tx pgx.Tx, fact intake.PullRequestOpened) (intake.Result, error) {
	recorded, err := e.replacedPullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	issue, err := e.issueForBranch(ctx, tx, fact.Repo, fact.Number, fact.Branch, recorded)
	if err != nil {
		return intake.Result{}, err
	}
	linked := false
	if issue == nil {
		if issue, err = e.linkingIssue(ctx, tx, fact.Repo, fact.Number); err != nil {
			return intake.Result{}, err
		}
		if issue == nil {
			if !fact.Reopened {
				return intake.Result{}, nil
			}
			return intake.Result{}, e.reopenLeftRow(ctx, tx, fact)
		}
		linked = true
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
		// Keep the core's approval record so the core can decide what the reopen changes.
		pr.Repo, pr.HeadSHA, pr.ReviewSeen, pr.Approval = recorded.Repo, carried.HeadSHA, recorded.ReviewSeen, recorded.Approval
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
		pr.ForwardRead = recorded.ForwardRead
		reopened = true
	}
	if s.plan != nil {
		// Queued reads need the same branch-derived task that the store's scanner assigns.
		pr.Task, _ = s.plan.TaskOfPullRequest(*issue, pr.Repo, pr.Number, pr.Branch)
	}
	if err := e.logOpenedBeside(ctx, tx, pr); err != nil {
		return intake.Result{}, err
	}
	if err := e.putPullRequest(ctx, tx, pr); err != nil {
		return intake.Result{}, err
	}
	if fact.Draft != nil {
<<<<<<< HEAD
		observed, err := e.recordDraft(ctx, tx, pr.Repo, pr.Number, *fact.Draft, fact.UpdatedAt)
||||||| merged common ancestors
		var member *record.PullRequest
		if recorded != nil && recorded.State == record.PullRequestOpen {
			member = recorded
		}
		observed, err := e.recordDraft(ctx, tx, pr.Repo, pr.Number, *fact.Draft, fact.UpdatedAt, member)
=======
		var observed *record.PullRequest
		var err error
		if s.walk.PullRequestWork {
			// The open or reopen raises the core event after recording the whole observation.
			observed, _, err = e.writeDraft(ctx, tx, pr.Repo, pr.Number, *fact.Draft, fact.UpdatedAt)
		} else {
			var member *record.PullRequest
			if recorded != nil && recorded.State == record.PullRequestOpen {
				member = recorded
			}
			observed, err = e.recordDraft(ctx, tx, pr.Repo, pr.Number, *fact.Draft, fact.UpdatedAt, member)
		}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
		if err := e.askAtReopen(ctx, tx, s, pr); err != nil {
			return intake.Result{}, err
		}
	}
	kind := "opened"
	if reopened {
		kind = "reopened"
		if s.walk.PullRequestWork && s.walk.State == record.TaskWaiting && pr.Task == s.walk.Task {
			if err := record.UpdateBoundTaskHead(ctx, tx, pr); err != nil {
				return intake.Result{}, err
			}
			if err := e.startBoundTask(ctx, tx, *issue); err != nil {
				return intake.Result{}, err
			}
			return intake.Result{}, e.observeImportedPullRequest(ctx, tx, s, fact.UpdatedAt)
		}
	}
	// A reopen at another head than the record held (the head the core last saw, a close that moved
	// it having told the core that move) hands the core the same classification as a synchronize.
	var move headMove
	if reopened && pr.HeadSHA != recorded.HeadSHA {
		move.before = recorded.HeadSHA
		move.newWork = newWorkOf(fact.Commits, move.before, pr.HeadSHA)
	}
	return intake.Result{}, e.raisePullRequest(ctx, tx, s, kind, pr, !fact.ForCompletion, move, byPush, fact.UpdatedAt)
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

<<<<<<< HEAD
// ownOfTask says whether pr is the pull request of s's applicable run, or the task's own where no
// run decides, as before its first run and at a merge bound to a pull request, which the merge
// then stands on (scopePullRequestRow).
||||||| merged common ancestors
// raisePullRequest raises the workflow core's pull_request event of an opened, a reopen, a
// synchronize, a merge or a close of pr for s's task, wherever it stands, under the key of kind's
// observation of pr at at, GitHub's clock of the fact (pullRequestEventKey), which is also the
// event's source time. The core alone decides: it moves the task on its implementer's held
// completion only where the task stands in implementing and pr is the task's own pull request, the
// one its State holds, at that completion's commit, and tells the architect of another head where
// tells. Another pull request on the branch, and a linked pull request, move nothing.
func (e *Engine) raisePullRequest(ctx context.Context, tx pgx.Tx, s TaskScope, kind string, pr record.PullRequest, tells bool, at time.Time) error {
	return pastTheSinksHold(e.coreEvents.PullRequest(ctx, tx, s.issue.Key, pullRequestEventKey(kind, pr, at), s.taskID.String(), pr, tells, at))
}

// ownOfTask says whether pr is the pull request of s's applicable run, or the task's
// pre-run own pull request where no run exists (scopePullRequestRow).
=======
// raisePullRequest raises the workflow core's pull_request event of an opened, a reopen, a
// synchronize, a merge or a close of pr for s's task, wherever it stands. An existing pull
// request uses the intake fact's identity and also checks for a reported review that can end.
// For regular tasks, the core checks for an implementer's held completion at this pull request's
// head and can tell the architect of another head when tells is set.
func (e *Engine) raisePullRequest(ctx context.Context, tx pgx.Tx, s TaskScope, kind string, pr record.PullRequest, tells bool, at time.Time) error {
	if s.walk.PullRequestWork {
		if pr.Task == s.walk.Task && pr.HeadSHA != "" {
			if err := record.UpdateBoundTaskHead(ctx, tx, pr); err != nil {
				return err
			}
		}
		return e.observeImportedPullRequest(ctx, tx, s, at)
	}
	return pastTheSinksHold(e.coreEvents.PullRequest(ctx, tx, s.issue.Key, pullRequestEventKey(kind, pr, at), s.taskID.String(), pr, tells, at))
}

// ownOfTask says whether pr is the pull request of s's applicable run, or the task's
// pre-run own pull request where no run exists (scopePullRequestRow).
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
// unless a forward merge carried it (the workflow core's approvalStands), whether the push that
// left it is known yet or not. The push's own handler re-asks it again when it arrives, and a
// round stuck the same way at the same head is told once (stuckAs). A synchronize that moves
// nothing - a redelivery, or one carrying no head - changes nothing the round reads, and applies
// and re-asks nothing. A synchronize of a pull
// request recorded merged changes nothing either: GitHub synchronizes only an open pull request,
// so one observed after the merge is older than it, a late redelivery the merge's missing clock
// cannot fence, as a close or a reopen of a merged pull request is (closed, pullRequestOpened). A
// synchronize that moves no head because it is older than the newest applied
// (classify.LateLifecycle, by GitHub's clock alone, as the release before), or because it returned
// the branch to the recorded head, still names the push its move took, by its sender, while a head
// run is open (classify.NameMove): an arrival whose synchronize said it moved from a head the
// record never held waits for it. Late, it records that alone, and moves and sets nothing else. In
// every phase the head is then the workflow core's pull_request event (raisePullRequest), which
// moves the task on only where it stands in implementing: at the commit the implementer's held
// completion reports it moves the task on, and a head it moves to at any other commit moves nothing
// and is told to the architect.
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
	} else {
		*pr = classify.NameMove(*pr, named)
	}
	pr.HeadUpdatedAt = classify.LatestClock(pr.HeadUpdatedAt, fact.UpdatedAt)
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	draftChanged := false
	if fact.Draft != nil {
		observed, changed, err := e.writeDraft(ctx, tx, pr.Repo, pr.Number, *fact.Draft, fact.UpdatedAt)
		if err != nil {
			return intake.Result{}, err
		}
		pr.Draft, pr.DraftAt, pr.MergeState = observed.Draft, observed.DraftAt, observed.MergeState
		draftChanged = changed
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	if moved {
		if err := e.mergeForwardLanded(ctx, tx, s, pr); err != nil {
			return intake.Result{}, err
		}
	}
<<<<<<< HEAD
	// The first fact that records the new head must carry the comparison; a later fact
	// would see no move and could not tell the core that any pass went stale.
	cause, move := "", headMove{}
	switch {
	case moved:
		cause, move.before = byPush, prior.HeadSHA
		move.newWork = newWorkOf(fact.Commits, move.before, pr.HeadSHA)
	case draftMoves:
		cause = coreworkflow.CauseDraft
||||||| merged common ancestors
	if s.reviewRoundOpen() {
		// One re-ask covers both a head move and a draft flag change, including at a join.
		switch {
		case moved:
			if err := e.reaskRound(ctx, tx, s, pr, prior, byPush); err != nil {
				return intake.Result{}, err
			}
		case draftMoves:
			if err := e.reaskRound(ctx, tx, s, pr, prior, byDraft); err != nil {
				return intake.Result{}, err
			}
		}
=======
	if !s.walk.PullRequestWork && s.reviewRoundOpen() {
		// One re-ask covers both a head move and a draft flag change, including at a join.
		switch {
		case moved:
			if err := e.reaskRound(ctx, tx, s, pr, prior, byPush); err != nil {
				return intake.Result{}, err
			}
		case draftChanged && pr.Linked:
			own, err := e.scopePullRequestRow(ctx, tx, s)
			if err != nil {
				return intake.Result{}, err
			}
			if e.roundsOwn(own, *pr) {
				break
			}
			if err := e.reaskRound(ctx, tx, s, pr, prior, byDraft); err != nil {
				return intake.Result{}, err
			}
		}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	}
	return intake.Result{}, e.raisePullRequest(ctx, tx, s, "synchronize", *pr, moved, move, cause, fact.UpdatedAt)
}

// A change of base alone is not a change to the code the reviewer approved.
func (e *Engine) baseEdited(ctx context.Context, tx pgx.Tx, fact intake.PullRequestBaseEdited) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.State == record.PullRequestMerged || pr.Base == fact.Base || classify.LateLifecycle(fact.UpdatedAt, pr.HeadUpdatedAt) {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: a pull request's base was edited; the record takes the new base, and the approval stands",
		"issue", pr.Issue, "pullRequest", pr.Number, "from", pr.Base, "to", fact.Base)
	pr.Base = fact.Base
	return intake.Result{}, e.putPullRequest(ctx, tx, *pr)
}

// A read is valid only for the exact move it classified.
func newWorkOf(commits *intake.HeadCommits, from, to string) bool {
	return commits == nil || commits.From != from || commits.To != to || commits.NewWork
}

// The core settles the round only after every open pull request on the branch records the push.
// A deletion names no code, in either hash format; a push after a merge cannot change what merged.
//
// A push to a branch that is no issue's (claim.BranchIssue) is the push of a linked pull request's
// head (intake's decodePush), and that branch can be the base of other pull requests as well: a
// linked pull request from main onto a release branch has main as its head. GitHub sends no other
// notice that their base moved, so the push is applied as the base push of that branch too
// (basePush), as it would be with no linked pull request on it, under the repository GitHub sent
// it in (intake.Push.BaseRepository), which those pull requests are recorded under.
func (e *Engine) push(ctx context.Context, tx pgx.Tx, fact intake.Push) (intake.Result, error) {
	if commitid.Zero(fact.After) {
		return intake.Result{}, nil
	}
	prs, err := e.pullRequestsOnBranch(ctx, tx, fact.Repo, fact.Branch)
	if err != nil {
		return intake.Result{}, err
	}
	for at := range prs {
		if err := e.pushedTo(ctx, tx, fact, &prs[at]); err != nil {
			return intake.Result{}, err
		}
	}
	for _, pr := range prs {
		s, ok, err := e.issueOfPullRequest(ctx, tx, pr)
		if err != nil {
			return intake.Result{}, err
		}
		if !ok {
			continue
		}
		if err := e.roundChanged(ctx, tx, s, "push:"+fact.Before+".."+fact.After, pr, coreworkflow.CausePush); err != nil {
			return intake.Result{}, err
		}
	}
	if _, isIssueBranch := claim.BranchIssue(fact.Branch); !isIssueBranch {
		return e.basePush(ctx, tx, intake.BasePush{Repo: fact.BaseRepository(), Branch: fact.Branch, Before: fact.Before, After: fact.After})
	}
	return intake.Result{}, nil
}

// pushedTo records fact, a push to the branch of pr, an open pull request on it, as push reads it. A
// push changes which settlement stands for the head, and that moves nothing: a CI result moves no
// issue, and the roles that work it were told what the settlement said when it arrived (checks,
// dispatch://INFRA-714/spec R1).
func (e *Engine) pushedTo(ctx context.Context, tx pgx.Tx, fact intake.Push, pr *record.PullRequest) error {
	var dropped classify.Dropped
	*pr, dropped = classify.ApplyPushDropping(*pr, record.ClassifiedPush{SHA: fact.After, Before: fact.Before,
		ByReviewApp: e.byReviewApp(fact.Pusher), Sender: fact.Sender})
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
<<<<<<< HEAD
	return nil
||||||| merged common ancestors
	// A push changes which settlement stands for the head, and that moves nothing: a CI result
	// moves no issue, and the roles that work it were told what the settlement said when it
	// arrived (checks, dispatch://INFRA-714/spec R1). In reviewing the push can be what shows the
	// head the reviewer approved is about to be replaced, so the round is settled again.
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return err
	}
	return e.reaskRound(ctx, tx, s, pr, prior, byPush)
=======
	// A push changes which settlement stands for the head, and that moves nothing: a CI result
	// moves no issue, and the roles that work it were told what the settlement said when it
	// arrived (checks, dispatch://INFRA-714/spec R1). In reviewing the push can be what shows the
	// head the reviewer approved is about to be replaced, so the round is settled again.
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return err
	}
	if s.walk.PullRequestWork {
		return e.observeImportedPullRequest(ctx, tx, s, time.Time{})
	}
	return e.reaskRound(ctx, tx, s, pr, prior, byPush)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
}

func (e *Engine) pullRequestDraft(ctx context.Context, tx pgx.Tx, fact intake.PullRequestDraft) (intake.Result, error) {
	_, err := e.recordDraft(ctx, tx, fact.Repo, fact.Number, fact.Draft, fact.UpdatedAt)
	return intake.Result{}, err
}

<<<<<<< HEAD
// recordDraft hands the change to the core only if it can change which pull requests the round reads.
func (e *Engine) recordDraft(ctx context.Context, tx pgx.Tx, repo string, number int, draft bool, at time.Time) (*record.PullRequest, error) {
	pr, s, moves, err := e.writeDraft(ctx, tx, repo, number, draft, at)
	if err != nil || !moves {
||||||| merged common ancestors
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
=======
// recordDraft records the flag and rechecks existing pull request work in the core. A regular
// round is re-asked only if a linked pull request entered or left it. member is the prior row; a
// nil member was not in the round, so the baseline treats it as a linked draft.
func (e *Engine) recordDraft(ctx context.Context, tx pgx.Tx, repo string, number int, draft bool, at time.Time, member *record.PullRequest) (*record.PullRequest, error) {
	pr, changed, err := e.writeDraft(ctx, tx, repo, number, draft, at)
	if err != nil || !changed || !pr.Linked && (member == nil || pr.Task == "") {
		return pr, err
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return pr, err
	}
	if s.walk.PullRequestWork {
		return pr, e.observeImportedPullRequest(ctx, tx, s, at)
	}
	if !pr.Linked {
		return pr, nil
	}
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || e.roundsOwn(own, *pr) {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
		return pr, err
	}
	return pr, e.raisePullRequest(ctx, tx, s, "draft", *pr, false, headMove{}, coreworkflow.CauseDraft, at)
}

<<<<<<< HEAD
// writeDraft writes GitHub's draft flag of the pull request number of repo, observed at at, and
// says whether the change can move the review round of the pull request's task, s: the flag changed
// on a linked pull request a run of the plan names that is not the task's own. A merge
// state GitHub reported while the pull request was a draft says only that it was one, so a pull
// request marked ready keeps it as unread rather than letting a stuck round be told on an answer
||||||| merged common ancestors
// writeDraft writes GitHub's draft flag of the pull request number of repo, observed at at, and
// says whether the change can move the review round of the pull request's task, s: the flag changed
// on a linked pull request that is not the task's own, which the round holds draft or not. A merge
// state GitHub reported while the pull request was a draft says only that it was one, so a pull
// request marked ready keeps it as unread rather than letting a stuck round be told on an answer
=======
// writeDraft records GitHub's draft flag and reports whether it changed. A merge state GitHub
// reported while the pull request was a draft says only that it was one, so a pull request marked
// ready clears that state rather than letting a round be told it is stuck on an answer
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
// GitHub no longer gives. The round then waits for a read of that pull request. A ready_for_review
// event, a reopen, a push and a branch read each ask for one on the commit of the fact that
// carried the flag (askMergeState, whose switch names those facts). A link read and a boot's read
// of the links ask for none: their facts are in no case of that switch, so the row stays unread
// until a later fact of that pull request asks - its own next event, a push, a review or a
// settlement of its head. The daemon reads the links of a running issue again
// (daemon/pull_request_link_reads.go), and GitHub sends the ready_for_review event that asks, so
// that wait is what a missed event costs, not a round that nothing can move.
func (e *Engine) writeDraft(ctx context.Context, tx pgx.Tx, repo string, number int, draft bool, at time.Time) (*record.PullRequest, bool, error) {
	prior, err := e.pullRequestRow(ctx, tx, repo, number)
	if err != nil || prior == nil {
		return prior, false, err
	}
	changed, err := e.store.SetPullRequestDraft(ctx, tx, prior.Repo, prior.Number, draft, at, e.now())
	if err != nil {
		return nil, false, err
	}
	pr, err := e.pullRequestRow(ctx, tx, prior.Repo, prior.Number)
	if err != nil || pr == nil || !changed {
		return pr, false, err
	}
	if !pr.Draft && pr.MergeState == record.MergeStateDraft {
		full, err := e.pullRequest(ctx, tx, pr.Repo, pr.Number)
		if err != nil || full == nil {
			return nil, false, err
		}
		full.MergeState = record.MergeStateUnread
		if err := e.putPullRequest(ctx, tx, *full); err != nil {
			return nil, false, err
		}
		pr.MergeState = record.MergeStateUnread
	}
<<<<<<< HEAD
	if !pr.Linked || !pr.Named {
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
||||||| merged common ancestors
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
=======
	return pr, true, nil
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
}

<<<<<<< HEAD
// headMove gives the core the prior head so it can apply the move against its previous state.
type headMove struct {
	before  string
	newWork bool
}

// raisePullRequest hands the workflow core the change of pr that one fact made (the widened
// pull_request event, INFRA-3570 S3) for s's task, with by, the fact's summary, as its cause, tells
// as the implementing gate reads it, move where the fact moved pr's head (headMove), under the key of
// kind's observation of pr at at (pullRequestEventKey): the core alone moves the task, settles the
// review round and the approval. Inside settleRoundsAfter the event is held back, once for each task
// and pull request, and raised on the record the whole batch left, with tells and new work where any
// observation of the batch carried them, and the head before the first observation that moved one.
// A core that holds the issue for its plan's unrecorded needs applies nothing, and the fact goes on
// (pastTheSinksHold): the record keeps the rows the fact wrote, and the next load reads them again.
func (e *Engine) raisePullRequest(ctx context.Context, tx pgx.Tx, s TaskScope, kind string, pr record.PullRequest, tells bool, move headMove, by string, at time.Time) error {
	if held, ok := ctx.Value(heldRaisesKey{}).(*heldRaises); ok {
		for i, r := range held.raises {
			if r.scope.issue.Key == s.issue.Key && r.scope.taskID == s.taskID && r.repo == pr.Repo && r.number == pr.Number {
				held.raises[i].tells = r.tells || tells
				held.raises[i].move.newWork = r.move.newWork || move.newWork
				if r.move.before == "" {
					held.raises[i].move.before = move.before
				}
				// The merge is terminal; its event keeps GitHub's merge clock even in a batch.
				if kind == "merged" {
					held.raises[i].kind, held.raises[i].by, held.raises[i].at = kind, by, at
				} else if r.kind != "merged" && raiseRank(by) > raiseRank(r.by) {
					held.raises[i].by = by
				}
				return nil
			}
||||||| merged common ancestors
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
=======
// reaskRound re-asks a regular task's legacy review round (settleRound) after a fact that changed
// one of its pull requests, with by the fact's summary. pr is the pull request as the fact left
// it, and prior is the pull request as the fact found it. A task whose review round is not open
// has no round to re-ask. Imported work goes to the core instead.
// Inside settleRoundsAfter, the baseline is the round as the whole batch found it
// (heldBatch.priors), so deduplication does not depend on observation order.
func (e *Engine) reaskRound(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, prior record.PullRequest, by string) error {
	if s.walk.PullRequestWork || !s.reviewRoundOpen() {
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
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
		}
		held.raises = append(held.raises, heldRaise{scope: s, kind: kind, repo: pr.Repo, number: pr.Number, tells: tells, move: move, by: by, at: at})
		return nil
	}
	return pastTheSinksHold(e.coreEvents.PullRequest(ctx, tx, s.issue.Key, pullRequestEventKey(kind, pr, at), s.taskID.String(), pr, tells, move.before, move.newWork, by, at))
}

// Round-only causes rank lowest so a batch cannot hide a head move from the implementing gate.
func raiseRank(by string) int {
	if coreworkflow.RoundOnly(by) {
		return 0
	}
	if by == "" {
		return 1
	}
	return 2
}

// heldRaise is a pull_request event of the workflow core that settleRoundsAfter held back: the
// scope of the task it is for, the pull request it names, and the first observation's kind,
// summary and clock, with tells if any observation of the batch told, and the batch's head move.
type heldRaise struct {
	scope      TaskScope
	kind, repo string
	number     int
	tells      bool
	move       headMove
	by         string
	at         time.Time
}

<<<<<<< HEAD
// heldRaises is what settleRoundsAfter holds while one fact's observations are recorded.
type heldRaises struct {
	raises []heldRaise
	after  []func(context.Context) error
||||||| merged common ancestors
// heldBatch is what settleRoundsAfter holds while one fact's observations are recorded: the rounds
// they reached, and each touched pull request as the batch found it (holdPrior).
type heldBatch struct {
	rounds []heldRound
	priors map[PullRequestKey]record.PullRequest
=======
type importedObservation struct {
	scope TaskScope
	at    time.Time
}

// heldBatch keeps the rounds one fact reaches while recording several observations. Regular
// rounds need the earlier pull request rows for notice deduplication; the core reads the final
// records once per imported task.
type heldBatch struct {
	rounds   []heldRound
	priors   map[PullRequestKey]record.PullRequest
	imported []importedObservation
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
}

type heldRaisesKey struct{}

// settleRoundsAfter runs apply, which records several observations of one fact, holding back each
// pull_request event of the workflow core they cause (raisePullRequest), then raises each once on
// the record apply left, the pull request read again: a round settled between two observations of
// one fact would judge old and new flags together. Inside an outer hold, that hold raises.
func (e *Engine) settleRoundsAfter(ctx context.Context, tx pgx.Tx, apply func(context.Context) error) error {
	if _, outer := ctx.Value(heldRaisesKey{}).(*heldRaises); outer {
		return apply(ctx)
	}
	held := &heldRaises{}
	if err := apply(context.WithValue(ctx, heldRaisesKey{}, held)); err != nil {
		return err
	}
	for _, r := range held.raises {
		pr, err := e.pullRequest(ctx, tx, r.repo, r.number)
		if err != nil {
			return err
		}
		if pr == nil {
			continue
		}
		if err := pastTheSinksHold(e.coreEvents.PullRequest(ctx, tx, r.scope.issue.Key, pullRequestEventKey(r.kind, *pr, r.at), r.scope.taskID.String(),
			*pr, r.tells, r.move.before, r.move.newWork, r.by, r.at)); err != nil {
			return err
		}
	}
	for _, after := range held.after {
		if err := after(ctx); err != nil {
			return err
		}
	}
	for _, pending := range batch.imported {
		if err := e.observeImportedPullRequest(ctx, tx, pending.scope, pending.at); err != nil {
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
// merging, which takes the merge (StartHeldRetro, through startMove). A merge into another Legion
// issue's branch (OtherIssueBase) is no merge of the issue: it records the pull
// request merged with that decision (record.PullRequest.MergedIntoIssueBase), writes no merge
// snapshot, and tells the owning architect once (otherIssueBaseReason). The merge there of a pull
// request the issue links holds the issue's close no longer, as every merge of a linked pull
// request does: the review round settles and the issue's merge wait is judged again
// (judgeMergeWait). It opens no production check of its own, since its change reaches the default
// branch only through the merge of that branch. Any
// other merge there takes no merge, here or at a later move into merging (mergeClosesAtMove),
// moves no phase and settles no review round. A task's own pull request that the issue also links
// is the task's own (D2), so its merge is read as the task's merge with no link: merged there, it
// is a stacked merge, and the architect is told how the issue leaves the workflow, as for the same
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
// no check and tells nobody. The merge of the own pull request of a task standing at its merge is a
// merge whatever its date (earlierRunChange never clears that row): it is recorded and the task's
// merge is taken, as a merge of the run is. The merge is placed by GitHub's merged_at alone
// (fact.MergedAt): the head_updated_at the row holds is when GitHub last changed the pull request
// before the merge, a bound below the merge's time and not that time, so a head pushed before the
// run began says nothing of when GitHub merged it, and a merge event with no merged_at is of the
// run, as a close event with no updated_at is (earlierRunChange). A leave uses the same eligibility
// rule (madeInRun), without substituting head_updated_at for an absent merged_at; the legacy
// fallback remains for ordering merges (record.MergeMadeAt). A redelivered merge changes nothing.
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
// It then queues the close of each other open pull request of the issue's tasks where the merged
// pull request is the one of the task that merges and merged into no other issue's branch
// (closeOtherTaskPullRequests).
//
// A merge during a parent's wait on its children leaves the held start where it stands: the
// return from that wait reads the merge and keeps the path of a merged pull request, back to the
// very start it held (ReturnFromChildren, dispatch://INFRA-3320 R12).
//
// The merge can be the last fact a review round needs. It settles only a completion-backed
// approval that stands on the merged head. There will be no merge-state read after the merge.
func (e *Engine) merged(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMerged) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		left, err := e.writeLeftRow(ctx, tx, fact.Repo, fact.Number, func(left *record.PullRequest) bool {
			if left.State == record.PullRequestMerged {
				return false
			}
			markMerged(left, fact)
			return true
		})
		if err != nil || left {
			return intake.Result{}, err
		}
		return intake.Result{}, e.readUnrecordedLink(ctx, tx, fact.Repo, fact.Number, "merged")
	}
	if pr.State == record.PullRequestMerged {
		return intake.Result{}, nil
	}
	if earlier, err := e.earlierRunChange(ctx, tx, *pr, "merged", fact.MergedAt); err != nil || earlier {
		return intake.Result{}, err
	}
	var move headMove
	if fact.HeadSHA != "" {
		if fact.HeadSHA != pr.HeadSHA {
			move = headMove{before: pr.HeadSHA, newWork: newWorkOf(fact.Commits, pr.HeadSHA, fact.HeadSHA)}
			*pr = classify.AdvancePullRequestHead(*pr, classify.Arrival{}, fact.HeadSHA)
		}
		pr.Pushes = nil
	}
	markMerged(pr, fact)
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
	if err := e.closeOtherTaskPullRequests(ctx, tx, *pr, *issue); err != nil {
		return intake.Result{}, err
	}
	if err := e.tellBaseMerged(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	if pr.Linked && !pr.Named {
		// The first read can resolve an unread link without adding a merge of the run.
		if _, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, "its linked pull request is not on a branch the plan names"); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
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
	// The merge of the task's own pull request, and not into another issue's branch, is the task's
	// own merge, and its row records so (record.PullRequest.MergedAsOwn). own is read here, over the
	// row written merged above, and never again: a pull request of the branch that opens or reopens
	// after this merge, onto any base, takes its place in nothing (record's pickOwnRow).
	if own && !pr.MergedIntoIssueBase {
		pr.MergedAsOwn = true
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return intake.Result{}, err
		}
	}
	if pr.MergedIntoIssueBase {
		// The path is read for an issue done before this merge too, whose carried close
		// (closeOtherTasksOnceCarried below) needs it; its notice reads none of it
		// (otherIssueBaseReason returns before the path for a done issue).
		var path stackedCheckPath
		if !pr.Linked {
			path, err = e.stackedMergePath(ctx, tx, pr)
			if err != nil {
				return intake.Result{}, err
			}
		}
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.PRMergedIntoBaseNotice, Role: claim.RoleArchitect,
			Reason: otherIssueBaseReason(*issue, pr, path, e.checkRole() != "")}); err != nil {
			return intake.Result{}, err
		}
		// A carrier recorded before this merge's own event (out of order) carries it now; a later
		// carrier's merge finds it (closeOtherTasksCarriedBy, from openStackedChecks).
		if err := e.closeOtherTasksOnceCarried(ctx, tx, *issue, pr.Branch, path); err != nil {
			return intake.Result{}, err
		}
<<<<<<< HEAD
		if err := e.raiseMergedPullRequest(ctx, tx, s, *pr, move); err != nil {
			return intake.Result{}, err
		}
		if pr.Linked {
||||||| merged common ancestors
		if pr.Linked {
			if err := e.reaskRound(ctx, tx, s, pr, prior, byMerge); err != nil {
				return intake.Result{}, err
			}
=======
		// The task's own pull request re-asks its round as at any merge of it, where the merge
		// goes into a join branch: record.StoredPlan.BaseOf gives a task with two or more needs
		// that is not the task that merges its join branch as its base. Without the re-ask, an
		// approval that came before the merge holds the task in reviewing (merged's comment).
		if pr.Linked || own {
			if err := e.reaskRound(ctx, tx, s, pr, prior, byMerge); err != nil {
				return intake.Result{}, err
			}
		}
		if pr.Linked {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			if _, err := e.judgeMergeWait(ctx, tx, issue.Key, pr, fmt.Sprintf("its linked pull request %s merged into %s", prName(pr.Repo, pr.Number), pr.Base)); err != nil {
				return intake.Result{}, err
			}
		}
		return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
	}
	if !own {
		if err := e.mergedNotOwn(ctx, tx, s, pr, move); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
	}
	// The task's own pull request merged while its issue is held for its plan's tasks that no task
	// needs, the task at its merge (record.SinksHold): the merge is that task's alone, and the issue
	// stays held for the version its architect registers (takeHeldTaskMerge). The merged branch
	// still ends the stacked-check wait of another issue whose own pull request merged into it, as
	// every other path of this handler ends with (openStackedChecks): that wait is no part of this
	// issue's hold, and nothing else opens it.
	if _, held := record.SinksHold(*issue, s.plan); held && s.walk.Place.Kind == record.PlaceMerge {
		if err := e.takeHeldTaskMerge(ctx, tx, s, *pr); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
	}
	// The issue's merge is the pull request of its task that merges (Walk.Merges: the task of a run
	// with no plan rows, the one task of a plan of one, and the one task no task needs), which the
	// scope reads (pullRequestScope). This handler writes the issue's merge snapshot only for the
	// merge of that task, and takes only that merge (closeMerged): a merged pull request of a task
	// another task needs is no merge of the issue, and the architect is told of it below as of a
	// merge outside merging. Pull requests are keyed by repository and number, so a second pull
	// request on a branch replaces no row. A generation's clear saves deleted merge evidence in
	// the issue's snapshot (clearPullRequests); that evidence alone opens no production check.
	// Before entry into verifying, keepMergeOfRun selects the merge of the set that its checks
	// read. The take of a merge (closeMerged) fills the fields the snapshot lacks too, the whole
	// merge where the issue holds none, for a merge a release before recorded on the pull request's
	// row alone, which the move into merging and the boot's sweep (sweepMerged) take: it fills them
	// from the merged row of the task that merges (completeSnapshotFromRow), and never from a row
	// that merged into another issue's branch (record.PullRequest.MergedIntoIssueBase).
	if s.walk.Merges {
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
	awaitsMerge := s.awaitsMerge()
	if !awaitsMerge {
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-merged", Role: claim.RoleArchitect,
			Reason: fmt.Sprintf("pull request %s of %s merged while its task %q was in %s, not merging", prName(pr.Repo, pr.Number), issue.Key, s.Task(), s.at())}); err != nil {
			return intake.Result{}, err
		}
	}
	if err := e.raiseMergedPullRequest(ctx, tx, s, *pr, move); err != nil {
		return intake.Result{}, err
	}
	if awaitsMerge {
		if _, batched := ctx.Value(heldRaisesKey{}).(*heldRaises); !batched {
			s, err = e.scopeAgain(ctx, tx, s)
			if err != nil {
				return intake.Result{}, err
			}
		}
		if _, err := e.closeMerged(ctx, tx, s, pr, pr); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, e.openStackedChecks(ctx, tx, issue.Project, pr)
}

// raiseMergedPullRequest hands the core one observation at GitHub's merge time, once the merged
// row, any own merge snapshot and any architect notice are recorded. The same event reaches the
// implementing gate and the review round; neither needs a second observation of the merge.
func (e *Engine) raiseMergedPullRequest(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest, move headMove) error {
	return e.raisePullRequest(ctx, tx, s, "merged", pr, false, move, byMerge, pr.MergedAt)
}

// markMerged is the only write that makes a record merged. It discards the record's conflict
// evidence, and the notice that tells of it, because a completed merge has nothing left to block,
// confirm or tell.
func markMerged(pr *record.PullRequest, fact intake.PullRequestMerged) {
	pr.State, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, fact.MergeSHA, fact.MergedAt
	pr.ConflictingHead, pr.ConflictRead, pr.ConflictNotice = "", nil, nil
}

// closeOtherTaskPullRequests queues the close of each other open pull request of merged's issue
// that a task of its plan holds. Only the pull request of the task that merges closes the others:
// the one that task's run names where its place has one, ended or not, and before it the one the
// record ranks (record.Store.MergeRunPullRequestRow); pull requests that no current task holds are
// left as they are. The close GitHub reports for each is no close without a merge, and tells
// nobody (closed, closedAfterMerge). A merge into another issue's branch
// (record.PullRequest.MergedIntoIssueBase) closes none at its own merge: the work of the other
// tasks has not reached the issue's base. It closes them once a later merge carries it to a branch
// that is not another issue's (closeOtherTasksOnceCarried).
func (e *Engine) closeOtherTaskPullRequests(ctx context.Context, tx pgx.Tx, merged record.PullRequest, issue record.Issue) error {
	if merged.MergedIntoIssueBase {
		return nil
	}
	own, err := e.store.MergeRunPullRequestRow(ctx, tx, merged.Issue)
	if err != nil {
		return fmt.Errorf("read the merge pull request of %s: %w", merged.Issue, err)
	}
	if own == nil || own.Number != merged.Number || !e.sameRepository(own.Repo, merged.Repo) {
		return nil
	}
	return e.queueOtherTaskCloses(ctx, tx, merged, issue)
}

// stackedMergeOfRun is the own pull request of the task that merges of issue
// (record.Store.MergeRunPullRequestRow), where it merged into another issue's branch
// (record.PullRequest.MergedIntoIssueBase) from branch: the stacked merge whose carrier closes the
// other tasks' pull requests (closeOtherTasksOnceCarried). nil for any other.
func (e *Engine) stackedMergeOfRun(ctx context.Context, tx pgx.Tx, issue, branch string) (*record.PullRequest, error) {
	own, err := e.store.MergeRunPullRequestRow(ctx, tx, issue)
	if err != nil {
		return nil, fmt.Errorf("read the merge pull request of %s: %w", issue, err)
	}
	if own == nil || own.State != record.PullRequestMerged || !own.MergedIntoIssueBase || own.Branch != branch {
		return nil, nil
	}
	return own, nil
}

// closeOtherTasksOnceCarried queues the close of the other tasks' open pull requests of issue, as
// closeOtherTaskPullRequests does at a merge into the issue's base, where the stacked merge of its
// task that merges, from branch (stackedMergeOfRun), has a carrier (stackedCheckPath.carrier): a
// later merge took the change to a branch that is not another issue's. merged (closed's
// closingMerge) then reads the close GitHub reports as Legion's own. A path with no carrier yet, or
// a stranded one, queues none. It runs where a carrier is found, none of them by a stacked check
// wait: at the carrier's merge (closeOtherTasksCarriedBy), at the stacked merge itself where its
// carrier's merge was recorded first (merged), and at the issue's close (openChecksIfMerged), so a
// row may be queued twice; the row closes only the pull requests GitHub still shows open (the
// daemon's closeTaskPullRequests).
func (e *Engine) closeOtherTasksOnceCarried(ctx context.Context, tx pgx.Tx, issue record.Issue, branch string, path stackedCheckPath) error {
	if path.carrier == nil {
		return nil
	}
	own, err := e.stackedMergeOfRun(ctx, tx, issue.Key, branch)
	if err != nil || own == nil {
		return err
	}
	return e.queueOtherTaskCloses(ctx, tx, *own, issue)
}

// queueOtherTaskCloses queues one task_pull_requests_close row for the open pull requests of the
// other tasks of merged's issue, merged being the own pull request of its task that merges, with
// the comment `Merged in #<n>.`.
func (e *Engine) queueOtherTaskCloses(ctx context.Context, tx pgx.Tx, merged record.PullRequest, issue record.Issue) error {
	prs, err := e.store.TaskPullRequestRows(ctx, tx, merged.Issue)
	if err != nil {
		return fmt.Errorf("read the pull requests of the tasks of %s: %w", merged.Issue, err)
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	var open []int
	for _, pr := range prs {
		if pr.State == record.PullRequestOpen && pr.Task != "" && !stored.NamesPullRequest(issue, pr.Repo, pr.Number) &&
			(pr.Number != merged.Number || !e.sameRepository(pr.Repo, merged.Repo)) {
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

// stackedBaseRow reads the earliest merge of branch after mergedAt. Where none is recorded, it reads
// the issue's own pull request on an issue branch, else the first row in every state. Each read
// passes over a merged row with no base, which no live merge carries from (openStackedChecks), so
// a walk waits on branch rather than end there.
func (e *Engine) stackedBaseRow(ctx context.Context, tx pgx.Tx, repo, branch string, mergedAt time.Time) (*record.PullRequest, error) {
	recorded, err := e.pullRequestRowsOnBranchInEveryState(ctx, tx, repo, branch)
	if err != nil {
		return nil, err
	}
	var carrier *record.PullRequest
	for at := range recorded {
		row := &recorded[at]
		if row.State != record.PullRequestMerged || row.Base == "" || !row.MergedAt.After(mergedAt) {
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
		if err != nil {
			return nil, err
		}
		if own != nil && !mergedWithNoBase(own) {
			return own, nil
		}
	}
	for at := range recorded {
		if !mergedWithNoBase(&recorded[at]) {
			return &recorded[at], nil
		}
	}
	return nil, nil
}

func mergedWithNoBase(pr *record.PullRequest) bool {
	return pr.State == record.PullRequestMerged && pr.Base == ""
}

// laterMergeOf is the earliest recorded merge of branch in repo after after, passing over merges of
// branch into its own join branch, nil for none. Such a merge leaves the change on branch, so it
// carries nothing on, however its time orders against branch's other merges. It passes over a
// merged row with no base too, which no live merge carries from (openStackedChecks).
func (e *Engine) laterMergeOf(ctx context.Context, tx pgx.Tx, repo, branch string, after time.Time) (*record.PullRequest, error) {
	recorded, err := e.pullRequestRowsOnBranchInEveryState(ctx, tx, repo, branch)
	if err != nil {
		return nil, err
	}
	var next *record.PullRequest
	for at := range recorded {
		row := &recorded[at]
		if row.State != record.PullRequestMerged || row.Base == "" || !row.MergedAt.After(after) || row.Base != branch && claim.JoinedBranch(row.Base) == branch {
			continue
		}
		if next == nil || row.MergedAt.Before(next.MergedAt) {
			next = row
		}
	}
	return next, nil
}

// IssueBase is a branch, not the issue's base, that a pull request merged into (OtherIssueBase):
// the issue whose branch it is (pr's own issue for a join branch of its own key), and the first
// pull request the record holds of another issue on it in every state, nil where it holds none, as
// for a parent that has opened no pull request yet or for any join branch.
type IssueBase struct {
	Issue       string
	PullRequest *record.PullRequest
}

// OtherIssueBase judges whether pr's base holds no merge of pr's issue: another Legion issue's
// branch, or any join branch. The issue's own base is defaultBranch, the issue's default branch
// (record.Issue.DefaultBranch), where Legion creates every issue's branch (record.IssueBranch),
// and a merge into it is the issue's. Any other base is another issue's branch where the record
// holds a pull request of another issue on it in the same repository, regardless of state and of
// how the branch is spelled, so a merged or closed one counts as an open one does (the first in
// every state, IssueBase.PullRequest); or, with no such pull request, where its name is a branch
// Legion makes for an issue (claim.MadeBranchIssue: the issue's own branch, a task's branch, or the
// join branch of either) that names an issue other than pr's, whether or not that issue has a pull
// request yet and whether or not the record holds it: not closing keeps the work of the other tasks
// and tells the architect, where closing would lose it. A join branch of pr's own issue holds no
// merge of it either (claim.JoinedBranch): the daemon merges a join branch into the branch it was
// made of only when that task joins its needs, before anything merges into the join, so the change
// is not on the issue's base (stackedMergePath). A base of any other name, a Legion branch of pr's
// own issue that is no join branch or no Legion branch, holds the issue's merge. It returns nil
// where either branch name is unknown. It is the one judge of whether a merge holds no merge of the
// issue: merged records its answer on the merged pull request
// (record.PullRequest.MergedIntoIssueBase), which every later reader of that row reads, and the
// daemon's merge read asks it of each merged candidate GitHub answers.
func (e *Engine) OtherIssueBase(ctx context.Context, tx pgx.Tx, defaultBranch string, pr *record.PullRequest) (*IssueBase, error) {
	if pr.Base == "" || defaultBranch == "" || pr.Base == defaultBranch {
		return nil, nil
	}
	recorded, err := e.pullRequestRowsOnBranchInEveryState(ctx, tx, pr.Repo, pr.Base)
	if err != nil {
		return nil, err
	}
	for at := range recorded {
		if recorded[at].Issue != pr.Issue {
			return &IssueBase{Issue: recorded[at].Issue, PullRequest: &recorded[at]}, nil
		}
	}
	if key, named := claim.MadeBranchIssue(pr.Base); named && (key != pr.Issue || claim.JoinedBranch(pr.Base) != pr.Base) {
		return &IssueBase{Issue: key}, nil
	}
	return nil, nil
}

type stackedCheckPath struct {
	carrier   *record.PullRequest
	waitFor   string
	after     time.Time
	older     bool
	unordered bool
	// stranded is the merged pull request of the path whose base is a join branch
	// (claim.JoinedBranch) made of a branch other than its own head, where its change stays
	// (stackedJoinClause): no carrier and no wait.
	stranded *record.PullRequest
}

// stackedMergePath follows consecutive later merges, each read by time (stackedBaseRow), until one
// reaches a base that is not another issue's branch, or a branch still needs to merge. Strictly
// increasing merge times also stop a cycle. A recorded merge that is older, or whose time cannot
// order it after this one, leaves the change waiting for that branch to merge again. A merge of a
// head into its own join branch (claim.JoinBranchSuffix) leaves the change on the head, so the path
// goes on from the head's first merge after the change reached it (laterMergeOf), as a live merge of
// the head carries it whatever its time against the join's (openStackedChecks); until one is
// recorded, the path waits for the head from when the change reached it. A merge into any other join
// branch ends the path with neither a carrier nor a wait
// (stackedCheckPath.stranded): nothing Legion records merges the join into its branch again unless
// the task's join row runs again (a retry, a repair or a later join; daemon's
// TestAMergeIntoAJoinBranchAfterItsFoldStaysOnTheJoin), so no merge Legion records is known to hold
// the change, and no production check waits for one.
func (e *Engine) stackedMergePath(ctx context.Context, tx pgx.Tx, pr *record.PullRequest) (stackedCheckPath, error) {
	var reached time.Time
	for pr.Base != "" && !pr.MergedAt.IsZero() {
		if !pr.MergedIntoIssueBase {
			return stackedCheckPath{carrier: pr}, nil
		}
		if joined := claim.JoinedBranch(pr.Base); joined != pr.Base {
			if joined != pr.Branch {
				return stackedCheckPath{stranded: pr}, nil
			}
			if reached.IsZero() {
				reached = pr.MergedAt
			}
			next, err := e.laterMergeOf(ctx, tx, pr.Repo, pr.Branch, reached)
			if err != nil {
				return stackedCheckPath{}, err
			}
			if next == nil {
				return stackedCheckPath{waitFor: pr.Branch, after: reached}, nil
			}
			pr = next
			continue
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
		reached, pr = pr.MergedAt, next
	}
	return stackedCheckPath{}, nil
}

// openStackedChecks advances the closes waiting for a branch that merged's merge may carry
// (stackedBasesCarriedBy). A wait on the branch that merged is carried by that merge: an
// intermediate merge can move the wait to another branch; a merge with no other issue's branch as
// its base spends it, and so does a merge into a join branch (stackedCheckPath.stranded), which
// also tells the waiting issue's architect that the change is on the join branch
// (strandedNotice). A wait on the branch of another task of the issue, for the merge of the
// issue's task that merges into its default branch, is carried only where GitHub shows the change
// in that merge (readStackedCarry, LEGION 2026-12-21 00:27Z). Each wait is moved or spent on the
// row that holds it (StackedCheckWait.Branch), the issue's merged pull request, and on no other
// task's. A merge first queues the close of the other tasks' pull requests of each stacked merge it
// carries on (closeOtherTasksCarriedBy), which reads no wait.
func (e *Engine) openStackedChecks(ctx context.Context, tx pgx.Tx, project string, merged *record.PullRequest) error {
	if merged.Branch == "" || merged.Base == "" || merged.MergedAt.IsZero() {
		return nil
	}
	if err := e.closeOtherTasksCarriedBy(ctx, tx, merged); err != nil {
		return err
	}
	bases, err := e.stackedBasesCarriedBy(ctx, tx, merged)
	if err != nil {
		return err
	}
	for _, base := range bases {
		waits, err := e.stackedCheckWaitsOn(ctx, tx, project, merged.Repo, base)
		if err != nil {
			return err
		}
		for _, wait := range waits {
			if !merged.MergedAt.After(wait.After) {
				continue
			}
			issue, err := e.store.Issue(ctx, tx, wait.Issue)
			if err != nil {
				return err
			}
			if !e.checkCanOpen(issue, project, merged.Repo) {
				continue
			}
			if wait.Base != merged.Branch {
				if err := e.readStackedCarry(ctx, tx, *issue, wait, merged); err != nil {
					return err
				}
				continue
			}
			if err := e.carryWait(ctx, tx, *issue, wait, merged); err != nil {
				return err
			}
		}
	}
	return nil
}

// stackedCheckWaitsOn is every stacked check wait of project on base in repo, under the
// repository's configured rename too (record.Store.StackedCheckWaits).
func (e *Engine) stackedCheckWaitsOn(ctx context.Context, tx pgx.Tx, project, repo, base string) ([]record.StackedCheckWait, error) {
	repos := []string{repo}
	if other, ok := e.cfg.RepositoryRenames.Partner(repo); ok {
		repos = append(repos, other.String())
	}
	var waits []record.StackedCheckWait
	for _, repo := range repos {
		on, err := e.store.StackedCheckWaits(ctx, tx, project, repo, base)
		if err != nil {
			return nil, err
		}
		waits = appendWaits(waits, on)
	}
	return waits, nil
}

// appendWaits appends each wait of more that waits does not hold yet. The record writes a wait on
// every merged row of its branch (record.Store.SetStackedCheckWait), so a branch merged twice holds
// one wait on two rows, and each would be carried, read and told again.
func appendWaits(waits, more []record.StackedCheckWait) []record.StackedCheckWait {
	for _, wait := range more {
		if !slices.ContainsFunc(waits, func(held record.StackedCheckWait) bool {
			return held.Issue == wait.Issue && held.Branch == wait.Branch && held.Base == wait.Base && held.After.Equal(wait.After)
		}) {
			waits = append(waits, wait)
		}
	}
	return waits
}

func (e *Engine) checkCanOpen(issue *record.Issue, project, repo string) bool {
	return issue != nil && issue.Project == project && StackedWaitsCanOpen(*issue) && e.sameRepository(issue.GitHubRepo, repo)
}

// StackedWaitsCanOpen distinguishes a close from a park, which also leaves the phase at done.
// It checks the issue, not whether any particular wait still stands.
func StackedWaitsCanOpen(issue record.Issue) bool {
	return issue.Phase == phase.Done && issue.Status == record.DoneStatus
}

// carryWait moves or spends issue's wait at the merge of merged, a merge of the branch it waits
// on or one GitHub showed holding its change (stackedCarryRead): along merged's stacked path
// (stackedMergePath) to the branch a later merge carries it from, or into the production check of
// the merge that carries it to a branch that is not another issue's; a path into a join branch
// spends it and tells the architect (strandedNotice). A path that waits for merged's own branch
// from merged's own merge, a merge into the join made of that branch, leaves the wait as it stands:
// the change has been on that branch since the merge the wait's time records, and a read already
// queued for the wait still finds it (stackedCarryRead). Any other path that waits, a hop onto
// another branch or back onto merged's, moves the wait there and asks for its read where the merge
// that may carry that branch was already applied (carryIfAlreadyMerged): GitHub can deliver the
// hop's event after that merge's.
func (e *Engine) carryWait(ctx context.Context, tx pgx.Tx, issue record.Issue, wait record.StackedCheckWait, merged *record.PullRequest) error {
	path, err := e.stackedMergePath(ctx, tx, merged)
	if err != nil {
		return err
	}
	if path.stranded != nil {
		if err := e.store.SetStackedCheckWait(ctx, tx, wait.Issue, wait.Branch, "", time.Time{}); err != nil {
			return err
		}
		return e.strandedNotice(ctx, tx, issue, wait.Branch, path.stranded)
	}
	if path.carrier == nil && (path.waitFor == "" || path.waitFor == merged.Branch && path.after.Equal(merged.MergedAt)) {
		return nil
	}
	wait.Base, wait.After = path.waitFor, path.after
	if err := e.store.SetStackedCheckWait(ctx, tx, wait.Issue, wait.Branch, wait.Base, wait.After); err != nil {
		return err
	}
	if path.carrier == nil {
		return e.carryIfAlreadyMerged(ctx, tx, issue, wait)
	}
	wake := false
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		if wake, err = record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil {
			return err
		}
	}
	return e.openCheck(ctx, tx, issue, e.carriedMerge(issue, *path.carrier), wake)
}

// carryIfAlreadyMerged asks the stacked carry read again where the merge of the merging task of
// base's issue into that issue's default branch came before the wait stood on base, or its read
// ended while issue was not done: neither is replayed when the wait becomes eligible. A read whose
// answer left the wait standing is asked again as well, since the record keeps no answered read; the
// same answer opens nothing and tells the architect again. A merge of base itself asks no read;
// each caller has carried the wait along base's recorded merges first (stackedMergePath,
// laterMergeOf).
func (e *Engine) carryIfAlreadyMerged(ctx context.Context, tx pgx.Tx, issue record.Issue, wait record.StackedCheckWait) error {
	base := wait.Base
	key, ok := claim.BranchIssue(base)
	if !ok {
		return nil
	}
	owner, err := e.store.Issue(ctx, tx, key)
	if err != nil || owner == nil {
		return err
	}
	merged, err := e.store.MergeRunPullRequestRow(ctx, tx, key)
	if err != nil || merged == nil || merged.State != record.PullRequestMerged || merged.MergedIntoIssueBase ||
		merged.Base != owner.DefaultBranch || merged.Branch == base || !merged.MergedAt.After(wait.After) ||
		!e.sameRepository(issue.GitHubRepo, merged.Repo) {
		return err
	}
	bases, err := e.stackedBasesCarriedBy(ctx, tx, merged)
	if err != nil || !slices.Contains(bases, base) {
		return err
	}
	return e.readStackedCarry(ctx, tx, issue, wait, merged)
}

// carryStandingWaits carries the stacked waits issue still holds at a keep that returns it to done
// (closedHistoryMove): no merge carried them while issue was not done (openStackedChecks reads only
// issues closed as done), so each is carried from the first later merge of its base, or asks the
// read where none is recorded. As at a live merge, only a wait on a pull request of issue's
// repository, under its configured rename too, is read: a merge there holds nothing of a pull request
// issue had in a repository it has since moved from.
func (e *Engine) carryStandingWaits(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	repos := []string{issue.GitHubRepo}
	if other, ok := e.cfg.RepositoryRenames.Partner(issue.GitHubRepo); ok {
		repos = append(repos, other.String())
	}
	var waits []record.StackedCheckWait
	for _, repo := range repos {
		of, err := e.store.StackedCheckWaitsOf(ctx, tx, issue.Key, repo)
		if err != nil {
			return err
		}
		waits = appendWaits(waits, of)
	}
	for _, wait := range waits {
		next, err := e.laterMergeOf(ctx, tx, issue.GitHubRepo, wait.Base, wait.After)
		if err != nil {
			return err
		}
		if next == nil {
			err = e.carryIfAlreadyMerged(ctx, tx, issue, wait)
		} else {
			err = e.carryWait(ctx, tx, issue, wait, next)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// stackedBasesCarriedBy is each branch whose stacked check waits merged's merge may carry:
// merged's own branch, and, where merged is the pull request of its issue's task that merges and
// merged into the issue's default branch, the branch of each other task in the plan of the
// issue's generation (record.Store.Plan, record.StoredPlan.MergingTask, TaskOfBranch and
// record.PlanTask.BranchOf), each branch once. The task that merges starts from the work of the
// tasks it needs, so its merge into the default branch can carry a change merged into one of
// their branches; whether it does is GitHub's to show (readStackedCarry). A merge into a branch
// that holds no merge of the issue carries nothing of its plan's other branches.
func (e *Engine) stackedBasesCarriedBy(ctx context.Context, tx pgx.Tx, merged *record.PullRequest) ([]string, error) {
	bases := []string{merged.Branch}
	if merged.MergedIntoIssueBase || merged.Issue == "" {
		return bases, nil
	}
	issue, err := e.store.Issue(ctx, tx, merged.Issue)
	if err != nil || issue == nil || merged.Base != issue.DefaultBranch {
		return bases, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return bases, err
	}
	merging, ok := stored.MergingTask()
	if !ok {
		return bases, nil
	}
	if task, holds := stored.TaskOfBranch(*issue, merged.Repo, merged.Branch); !holds || task != merging {
		return bases, nil
	}
	seen := map[string]bool{merged.Branch: true}
	for _, task := range stored.Tasks {
		if branch := task.BranchOf(issue.Key); !seen[branch] {
			seen[branch] = true
			bases = append(bases, branch)
		}
	}
	return bases, nil
}

// readStackedCarry queues GitHub's compare of the waiting merge's commit (waitingMergeCommit) with
// merged's head at its merge (record.StackedCarryRead), whose fact decides whether merged's merge
// into the default branch carries issue's wait on wait.Base, a branch of another task of merged's
// issue (stackedCarryRead). It compares with the head, not the merge commit: the merge into the
// default branch puts that head's tree there whether GitHub made a merge commit or a squash commit,
// and a squash commit descends from no commit of the branch.
func (e *Engine) readStackedCarry(ctx context.Context, tx pgx.Tx, issue record.Issue, wait record.StackedCheckWait, merged *record.PullRequest) error {
	base := wait.Base
	commit, why, err := e.waitingMergeCommit(ctx, tx, merged.Repo, wait)
	if err != nil {
		return err
	}
	switch {
	case commit == "":
		return e.tellUnshownCarry(ctx, tx, issue, wait, merged.Repo, merged.Number, why)
	case merged.HeadSHA == "":
		return e.tellUnshownCarry(ctx, tx, issue, wait, merged.Repo, merged.Number,
			fmt.Sprintf("the record holds no head of %s at its merge, so there is nothing to compare", prName(merged.Repo, merged.Number)))
	}
	read := record.StackedCarryRead{Repo: merged.Repo, Branch: wait.Branch, Base: base, After: wait.After,
		Commit: commit, Number: merged.Number, Head: merged.HeadSHA}
	// The same read still waiting to run, which a keep can meet (carryStandingWaits), answers this
	// one: a second would compare the same commits again for a fact that changes nothing.
	if waiting, err := e.store.StackedCarryReadWaiting(ctx, tx, issue.Key, read); err != nil || waiting {
		return err
	}
	e.logOnCommit(ctx, "workflow: a stacked check waits on a branch of another task; GitHub is asked whether the head of the task that merges holds its change",
		"issue", issue.Key, "base", base, "commit", commit, "pullRequest", merged.Number, "head", merged.HeadSHA)
	return e.enqueue(ctx, tx, issue.Key, read)
}

// waitingMergeCommit is the merge commit at which the change wait waits for stands on wait.Base, and,
// where it answers none, why. It is the merge commit of the waiting change's own merge into base,
// the merged pull request of wait.Issue on wait.Branch whose base is base and whose merge time is
// the wait's. Otherwise, for a wait a hop brought to base (stackedMergePath), back onto it too, it
// is that of the newest merge into base the record holds at or before the wait's time, which holds
// the change. Either answers none where the merges it reads hold distinct merge commits, or one
// with none recorded, since Legion cannot tell which commit holds the change; an older merge's
// commit need not hold it. Both read record.Store.StackedMergesOnBase, under the repository's
// configured rename too.
func (e *Engine) waitingMergeCommit(ctx context.Context, tx pgx.Tx, repo string, wait record.StackedCheckWait) (string, string, error) {
	base := wait.Base
	repos := []string{repo}
	if other, ok := e.cfg.RepositoryRenames.Partner(repo); ok {
		repos = append(repos, other.String())
	}
	var merges []record.PullRequest
	for _, repo := range repos {
		on, err := e.store.StackedMergesOnBase(ctx, tx, repo, base)
		if err != nil {
			return "", "", err
		}
		merges = append(merges, on...)
	}
	var ownCommit string
	owned, ambiguous := false, false
	for _, merge := range merges {
		if merge.Issue != wait.Issue || merge.Branch != wait.Branch || !merge.MergedAt.Equal(wait.After) {
			continue
		}
		switch {
		case merge.MergeSHA == "" || owned && merge.MergeSHA != ownCommit:
			ambiguous = true
		case !owned:
			ownCommit = merge.MergeSHA
		}
		owned = true
	}
	switch {
	case ambiguous:
		return "", fmt.Sprintf("the record holds no one merge commit of %s's merge into `%s` at %s, so there is nothing to compare",
			wait.Issue, base, wait.After.UTC().Format(time.RFC3339)), nil
	case owned:
		return ownCommit, "", nil
	}
	var newest time.Time
	var commits []string
	unrecorded := false
	for _, merge := range merges {
		if merge.MergedAt.IsZero() || merge.MergedAt.After(wait.After) || merge.MergedAt.Before(newest) {
			continue
		}
		if merge.MergedAt.After(newest) {
			newest, commits, unrecorded = merge.MergedAt, nil, false
		}
		switch {
		case merge.MergeSHA == "":
			unrecorded = true
		case !slices.Contains(commits, merge.MergeSHA):
			commits = append(commits, merge.MergeSHA)
		}
	}
	switch {
	case newest.IsZero():
		return "", fmt.Sprintf("the record holds no merge into `%s` at or before %s, so there is nothing to compare", base, wait.After.UTC().Format(time.RFC3339)), nil
	case unrecorded:
		return "", fmt.Sprintf("the record holds a merge into `%s` at %s with no merge commit, so there is nothing to compare", base, newest.UTC().Format(time.RFC3339)), nil
	case len(commits) > 1:
		return "", fmt.Sprintf("the record holds more than one merge into `%s` at %s, so Legion cannot tell which holds the change", base, newest.UTC().Format(time.RFC3339)), nil
	}
	return commits[0], "", nil
}

// stackedCarryRead applies GitHub's answer to a stacked carry read (intake.StackedCarryReadDone,
// record.StackedCarryRead). It decides nothing where the issue is no longer a done issue whose
// check a merge in that repository can open, or its wait no longer stands as the read was queued
// (a merge moved or spent it since). Where the waiting merge's commit is the head of the pull
// request that merged into the default branch, or an ancestor of it (ahead or identical), that
// merge carries the wait (carryWait), which opens the check on it. Any other answer, a read that
// failed, and a pull request the record no longer holds merged at that head leave the wait standing
// for a later merge of its base and tell the architect (tellUnshownCarry).
func (e *Engine) stackedCarryRead(ctx context.Context, tx pgx.Tx, fact intake.StackedCarryReadDone) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil || !e.checkCanOpen(issue, issue.Project, fact.Repo) {
		e.logOnCommit(ctx, "workflow: a stacked carry read is of an issue whose check no merge can open now; it changes nothing",
			"issue", fact.Issue, "base", fact.Base, "pullRequest", fact.Number)
		return intake.Result{}, nil
	}
	waits, err := e.stackedCheckWaitsOn(ctx, tx, issue.Project, fact.Repo, fact.Base)
	if err != nil {
		return intake.Result{}, err
	}
	at := slices.IndexFunc(waits, func(wait record.StackedCheckWait) bool {
		return wait.Issue == fact.Issue && wait.Branch == fact.Branch && wait.After.Equal(fact.After)
	})
	if at < 0 {
		e.logOnCommit(ctx, "workflow: a stacked carry read found the wait it was asked for moved or spent; it changes nothing",
			"issue", fact.Issue, "base", fact.Base, "after", fact.After, "pullRequest", fact.Number)
		return intake.Result{}, nil
	}
	wait := waits[at]
	carrier, err := e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	var why string
	switch {
	case fact.Unread != "":
		why = "the read of GitHub's compare of " + fact.Commit + " with " + fact.Head + " failed: " + fact.Unread
	case fact.Status != "ahead" && fact.Status != "identical":
		why = fmt.Sprintf("GitHub's compare of %s, the merge on `%s` the check waits from, with %s, the head of %s at its merge, is %q", fact.Commit, fact.Base, fact.Head,
			prName(fact.Repo, fact.Number), fact.Status)
	case carrier == nil || carrier.State != record.PullRequestMerged || carrier.HeadSHA != fact.Head:
		why = fmt.Sprintf("the record no longer holds %s merged at the head %s", prName(fact.Repo, fact.Number), fact.Head)
	default:
		e.logOnCommit(ctx, "workflow: GitHub shows the head of the task that merges holding a stacked change; its merge carries the wait",
			"issue", fact.Issue, "base", fact.Base, "commit", fact.Commit, "pullRequest", fact.Number, "status", fact.Status)
		return intake.Result{}, e.carryWait(ctx, tx, *issue, wait, carrier)
	}
	return intake.Result{}, e.tellUnshownCarry(ctx, tx, *issue, wait, fact.Repo, fact.Number, why)
}

// tellUnshownCarry answers a stacked carry read that does not show the merge of pull request number
// of repo holding the change issue's wait on wait.Base waits for. The wait stands: a later merge of
// wait.Base can still carry the change (openStackedChecks), and spending it here would leave that
// merge nothing to carry.
func (e *Engine) tellUnshownCarry(ctx context.Context, tx pgx.Tx, issue record.Issue, wait record.StackedCheckWait, repo string, number int, why string) error {
	path := stackedCheckPath{waitFor: wait.Base}
	reason := fmt.Sprintf("The change of %s's pull request on `%s` waits on `%s`, and the merge of pull request %s into the default branch `%s` is not shown to hold it: %s.",
		issue.Key, wait.Branch, wait.Base, prName(repo, number), issue.DefaultBranch, why) + stackedDefaultBranchClause(issue.DefaultBranch, path, e.checkRole() != "")
	if e.checkRole() != "" {
		reason += stackedCheckClause(issue.DefaultBranch, path)
	}
	e.logOnCommit(ctx, "workflow: the merge of the task that merges is not shown to hold a stacked change; the check still waits on its branch",
		"issue", issue.Key, "branch", wait.Branch, "base", wait.Base, "pullRequest", number, "why", why)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.PRMergedIntoBaseNotice, Role: claim.RoleArchitect, Reason: reason})
}

// closeOtherTasksCarriedBy queues, at the merge of merged into a branch that is not another
// issue's (a carrier), the close of the other tasks' open pull requests of each issue whose task
// that merges merged into another issue's branch that merged's merge carries on: a merge into
// merged's branch, or, through later bases, into the branch of such a merge
// (record.Store.StackedMergesOnBase, walked down from merged's branch, each branch once), whose
// stacked path's carrier is merged (stackedMergePath, closeOtherTasksOnceCarried). It reads no
// stacked check wait, so it closes them whether or not the project checks production and whether
// or not the issue is done. A merge into another issue's branch carries nothing on.
func (e *Engine) closeOtherTasksCarriedBy(ctx context.Context, tx pgx.Tx, merged *record.PullRequest) error {
	if merged.MergedIntoIssueBase {
		return nil
	}
	repos := []string{merged.Repo}
	if other, ok := e.cfg.RepositoryRenames.Partner(merged.Repo); ok {
		repos = append(repos, other.String())
	}
	seen := map[string]bool{merged.Branch: true}
	for frontier := []string{merged.Branch}; len(frontier) > 0; {
		base := frontier[0]
		frontier = frontier[1:]
		for _, repo := range repos {
			stacked, err := e.store.StackedMergesOnBase(ctx, tx, repo, base)
			if err != nil {
				return err
			}
			for at := range stacked {
				pr := &stacked[at]
				if !seen[pr.Branch] {
					seen[pr.Branch] = true
					frontier = append(frontier, pr.Branch)
				}
				path, err := e.stackedMergePath(ctx, tx, pr)
				if err != nil {
					return err
				}
				if path.carrier == nil || !e.samePullRequest(*path.carrier, *merged) {
					continue
				}
				issue, err := e.store.Issue(ctx, tx, pr.Issue)
				if err != nil {
					return err
				}
				if issue == nil {
					continue
				}
				if err := e.closeOtherTasksOnceCarried(ctx, tx, *issue, pr.Branch, path); err != nil {
					return err
				}
			}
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
// through the base's merge, and this merge opens no production check of its own. A merge into a
// join branch, the issue's own, a task's or another issue's, says where the change is in place of
// the base's merge: on the join branch (stackedJoinClause), or, for a join made of the pull
// request's own head, on that head, which reaches the default branch only with its own later merge
// (stackedMergePath). Its change is on no base of the issue, so it ends with joinMergeWords in
// place of the words that end the issue.
func otherIssueBaseReason(issue record.Issue, pr *record.PullRequest, path stackedCheckPath, checksProduction bool) string {
<<<<<<< HEAD
	join := claim.JoinedBranch(pr.Base) != pr.Base
	if pr.Linked && pr.Named && issue.Phase != phase.Done {
||||||| merged common ancestors
	join := claim.JoinedBranch(pr.Base) != pr.Base
	if pr.Linked && issue.Phase != phase.Done {
=======
	joined := claim.JoinedBranch(pr.Base)
	join := joined != pr.Base
	where := func() string {
		switch {
		case join && joined == pr.Branch:
			return stackedBaseMergeClause(issue.DefaultBranch, pr.Branch)
		case join:
			return stackedJoinClause(issue.DefaultBranch, pr)
		}
		return ""
	}
	if pr.Linked && issue.Phase != phase.Done {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
		reason := fmt.Sprintf("Pull request %s, which %s links, merged into `%s`. The merge of a linked pull request holds the issue's close no longer, so the close of %s is judged again.",
			prName(pr.Repo, pr.Number), issue.Key, pr.Base, issue.Key)
		if join {
			reason += where()
		} else {
			reason += fmt.Sprintf(" The change reaches the default branch only through the merge of `%s`, directly or through later base merges.", pr.Base)
		}
		if checksProduction {
			reason += " This merge opens no production check of its own."
		}
		return reason
	}
	reason := fmt.Sprintf("Pull request #%d merged into `%s`. This merge closes nothing and moves no phase.", pr.Number, pr.Base)
	if join {
		reason += where()
	} else {
		reason += stackedBaseMergeClause(issue.DefaultBranch, pr.Base)
	}
	if issue.Phase == phase.Done {
		return reason + " The issue was already done before this merge. Do not write its status."
	}
	if !join || joined == pr.Branch && path.stranded != nil {
		reason += stackedDefaultBranchClause(issue.DefaultBranch, path, checksProduction)
	}
	if checksProduction {
		reason += stackedCheckClause(issue.DefaultBranch, path)
	}
	return reason + " " + mergeEndingOf(pr.Base, claim.IsTreeRoot(issue.Key, issue.Tree)).words()
}

// stackedBaseMergeClause is the sentence that the change reaches defaultBranch only with the merge
// of base, directly or through later base merges. otherIssueBaseReason appends it to the reason of
// every merge notice of a pull request merged into another issue's branch
// (record.PRMergedIntoBaseNotice), whatever the phase of its issue, but a join branch's.
func stackedBaseMergeClause(defaultBranch, base string) string {
	return fmt.Sprintf(" The change reaches the default branch `%s` only with the merge of `%s`, directly or through later base merges.", defaultBranch, base)
}

// stackedJoinClause is the sentence that the change of stranded, merged into a join branch made of
// a branch other than its own head, is on that join branch (stackedMergePath): nothing Legion
// records merges the join into the branch it was made of again unless the task's join row runs
// again (a retry, a repair or a later join), so Legion counts no merge it records as carrying the
// change on.
func stackedJoinClause(defaultBranch string, stranded *record.PullRequest) string {
	joined := claim.JoinedBranch(stranded.Base)
	return fmt.Sprintf(" The change is on `%s`, the join branch of `%s`, which %s merged into, and nothing Legion records merges the join into `%s` again unless the task's join row runs again (a retry, a repair or a later join), so Legion counts no merge it records as carrying the change to `%s` or to the default branch `%s`.",
		stranded.Base, joined, prName(stranded.Repo, stranded.Number), joined, joined, defaultBranch)
}

// stackedDefaultBranchClause gives the facts that the check clause does not say. A path that a
// later merge into a join branch strands says so (stackedJoinClause); a merge into a join branch
// itself says so in its own words (otherIssueBaseReason).
func stackedDefaultBranchClause(defaultBranch string, path stackedCheckPath, checksProduction bool) string {
	switch {
	case path.stranded != nil:
		return stackedJoinClause(defaultBranch, path.stranded)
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

// strandedCheckWords is the check clause of a path a join branch strands: nothing to open or
// wait for.
const strandedCheckWords = " No production check opens or waits for this change."

func stackedCheckClause(defaultBranch string, path stackedCheckPath) string {
	switch {
	case path.stranded != nil:
		return strandedCheckWords
	case path.carrier != nil:
		return fmt.Sprintf(" The production check uses pull request #%d's merge into `%s`.", path.carrier.Number, path.carrier.Base)
	case path.older || path.unordered:
		return fmt.Sprintf(" The production check waits for a later merge of `%s` that reaches `%s` or a branch that is not another issue's, directly or through later base merges.", path.waitFor, defaultBranch)
	case path.waitFor != "":
		return fmt.Sprintf(" The production check waits for `%s` to merge into `%s` or a branch that is not another issue's, directly or through later base merges.", path.waitFor, defaultBranch)
	default:
		return ""
	}
}

// strandedNotice tells issue's architect, in a pr-merged-into-base notice, that the change of its
// pull request on branch went on with the merge of stranded into a join branch, where it is
// (stackedJoinClause): a path the issue's merge notice could not yet say, found at its
// close (openChecksIfMerged) or at a merge its check waited for (openStackedChecks).
func (e *Engine) strandedNotice(ctx context.Context, tx pgx.Tx, issue record.Issue, branch string, stranded *record.PullRequest) error {
	reason := fmt.Sprintf("The change of %s's pull request on `%s` went on with the merge of pull request %s into `%s`.",
		issue.Key, branch, prName(stranded.Repo, stranded.Number), stranded.Base) + stackedJoinClause(issue.DefaultBranch, stranded)
	if e.checkRole() != "" {
		reason += strandedCheckWords
	}
	e.logOnCommit(ctx, "workflow: a stacked change is on a join branch, so no production check opens or waits for it",
		"issue", issue.Key, "branch", branch, "pullRequest", stranded.Number, "joinBranch", stranded.Base)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.PRMergedIntoBaseNotice, Role: claim.RoleArchitect, Reason: reason})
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
// In a tree that does not linger the move is the table's: the merge's row into verifying, where
// the close waits for anything, which is every merge, since no read of the checks made before it
// counts (enterVerifying), and its row into done where it waits for nothing (transition). The
// issues beneath it are a term of what the close waits for (record.CloseFacts.Beneath, which reads
// record.OpenBeneath), so it waits for them in verifying and holds no slot there; a child that
// waits in verifying is among them, though it holds neither the sign-off nor a parent's hold
// before its retro, which read record.WorkBeneath. A merge is the one fact GitHub never sends
// again, so one that lands while the tree lingers, where no transition runs, still stands the
// member in verifying: it writes what the move would that a lingering tree allows — the task done
// at its merge, the issue's own state, the status testing, the stored wait, its document's row
// and the first read — and tells nobody child-closed, since the member has not closed. It retires
// nobody and suspends nothing: the linger's own rows already did. Its next change, if one comes,
// waits while the root lingers, until a re-admission or a request on the root clears the linger
// (D10, startChangeIfDue; a request that waits for its merge read clears it only when the read
// answers), and its close on its checks comes from the judge, as in a running tree
// (judgeClose). The set holds the move in a lingering tree as in a running one.
// The boot's sweep takes a migrated issue's merge the same way
// (sweepMerged). Until this process's boot has taken the links of the running issues (AwaitBoot),
// the merge moves the issue nowhere either: it waits in merging, and the boot's sweep takes it.
// Its callers never pass a merge recorded as one into another issue's branch
// (record.PullRequest.MergedIntoIssueBase): that merge is no merge of the issue, which stays where
// it stands. The take itself is takeMerge's, which the owning architect's done on a child held
// with its task stopped also makes (stoppedMergeVerifies): such a child does not await its merge,
// so its merge moved it nowhere.
func (e *Engine) closeMerged(ctx context.Context, tx pgx.Tx, s TaskScope, pr, applied *record.PullRequest) ([]heldLink, error) {
	// A task held from merging still awaits its merge (TaskScope.awaitsMerge), and the move goes
	// on from merging itself, so every row takeMerge writes reads one shape.
	if !s.awaitsMerge() {
		return nil, nil
	}
	if held, ok := ctx.Value(heldRaisesKey{}).(*heldRaises); ok {
		// A merge in the batch can owe reruns. Wait until the core has seen the batch.
		held.after = append(held.after, func(ctx context.Context) error {
			current, err := e.scopeAgain(ctx, tx, s)
			if err != nil {
				return err
			}
			_, err = e.closeMerged(ctx, tx, current, pr, applied)
			return err
		})
		return nil, nil
	}
	if s.plan != nil {
		if task, ok := s.plan.TaskOf(s.walk.Task); ok && len(task.Reruns) != 0 {
			return nil, nil
		}
	}
	return e.takeMerge(ctx, tx, s, pr, applied)
}

// takeMerge takes the merge pr of s, whose task stands at its merge, as closeMerged says: the holds
// of its set, the wait for this process's boot, the merge the close reads, and the move into
// verifying or done. It first completes an incomplete merge snapshot from pr
// (completeSnapshotFromRow), so every reading of the close at this merge reads the merge the close
// will read.
func (e *Engine) takeMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr, applied *record.PullRequest) ([]heldLink, error) {
	// Only the task in hand leaves its hold here: the task stands at its merge, which a hold from
	// merging keeps and stoppedMergeVerifies sets on the walk, and the move below writes the move to
	// verifying or done, which ends the hold on the task's row (moveTask, record.Store.MoveTask), its
	// reason and any unknown origin with it.
	s.walk.State, s.walk.HoldReason, s.walk.HoldOriginUnknown = record.TaskRunning, "", false
	if err := e.completeSnapshotFromRow(ctx, tx, &s.issue, pr); err != nil {
		return nil, err
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree)
	if err != nil {
		return nil, err
	}
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, s.issue.Key)
	if err != nil {
		return nil, err
	}
	if len(holds) > 0 {
		e.logOnCommit(ctx, "workflow: a merged issue's close waits for the pull requests of its set that hold it", "issue", s.issue.Key,
			"tree", s.issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "holds", len(holds), "lingers", lingers)
		return holds, e.tellHolds(ctx, tx, s.issue, holds)
	}
	waits, err := e.awaitsBoot(ctx, tx)
	if err != nil {
		return nil, err
	}
	if waits {
		e.logOnCommit(ctx, "workflow: a merged issue waits in merging until the boot has taken the links of the running issues", "issue", s.issue.Key,
			"tree", s.issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "lingers", lingers)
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
	if !lingers {
		return nil, e.transition(ctx, tx, s, TriggerPullRequestMerged, record.TaskPlace{}, record.PhaseRow{}, pr, "")
	}
	w := s.walk
	now := e.now()
	ended, err := e.mergedEntry(ctx, tx, &s, pr, now)
	if err != nil {
		return nil, err
	}
	chosen, err := e.closeWaitFrom(ctx, tx, s.issue, now)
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
	// The merge ends the merge step the linger left open, passed: no transition runs in a lingering
	// tree, so this move names that end itself, as a move of the table does (nameMoveEnd). The task
	// is done at the merge, the merge row's own place (Row.ToPlace, TableOf), whether the member
	// waits in verifying or closes.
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
	e.logOnCommit(ctx, "workflow: a lingering tree's member waits in verifying at its merge", "issue", issue.Key, "tree", issue.Tree, "pullRequest", pr.Number, "status", issue.Status)
	return nil, e.waitEntered(ctx, tx, issue, view, pr)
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
// clock is of the run. The close of the own pull request of a task standing at its merge is a close
// whatever its date (earlierRunChange never clears that row): it keeps the row closed and tells the
// architect, as a close of the run does.
//
// The close of another task's pull request after the own pull request of the task that merges has
// merged, into no other issue's branch, is the close that merge queued, which Legion makes itself
// (closeOtherTaskPullRequests, closingMerge): no close without a merge, so it tells nobody and
// reads no branch (closedAfterMerge).
//
// The close of a row its issue left on another repository is written to that row alone
// (writeLeftRow): closed, with the close's clock where it is the later one, and nothing more.
func (e *Engine) closed(ctx context.Context, tx pgx.Tx, fact intake.PullRequestClosed) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		left, err := e.writeLeftRow(ctx, tx, fact.Repo, fact.Number, func(left *record.PullRequest) bool {
			if left.State != record.PullRequestOpen || classify.LateLifecycle(fact.UpdatedAt, left.HeadUpdatedAt) {
				return false
			}
			left.State, left.HeadUpdatedAt = record.PullRequestClosed, classify.LatestClock(left.HeadUpdatedAt, fact.UpdatedAt)
			return true
		})
		if err != nil || left {
			return intake.Result{}, err
		}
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
	priorHead := pr.HeadSHA
	moved := fact.HeadSHA != "" && fact.HeadSHA != priorHead
	if moved {
		*pr = classify.AdvancePullRequestHead(*pr, classify.Arrival{}, fact.HeadSHA)
	}
	pr.State = record.PullRequestClosed
	pr.HeadUpdatedAt = classify.LatestClock(pr.HeadUpdatedAt, fact.UpdatedAt)
	if err := e.putPullRequest(ctx, tx, *pr); err != nil || repeated && !moved {
		return intake.Result{}, err
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	// A repeated lifecycle observation can still supply a different head. The approval must
	// see that move even when the architect has already been told the pull request closed.
	var move headMove
	cause := ""
	if moved {
		move.before, cause = priorHead, byClose
		move.newWork = newWorkOf(fact.Commits, move.before, pr.HeadSHA)
	}
	if err := e.raisePullRequest(ctx, tx, s, "closed", *pr, false, move, cause, cmp.Or(fact.ClosedAt, fact.UpdatedAt)); err != nil {
		return intake.Result{}, err
	}
	if repeated {
		return intake.Result{}, nil
	}
	if pr.Linked && !pr.Named {
		_, err := e.judgeMergeWait(ctx, tx, s.issue.Key, nil, "its linked pull request is not on a branch the plan names")
		return intake.Result{}, err
	}
	issue := s.issue
	others, held, err := e.openOthers(ctx, tx, issue, *pr)
	if err != nil {
		return intake.Result{}, err
	}
	merging, err := e.closingMerge(ctx, tx, *pr)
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

// writeLeftRow writes GitHub's close or merge of pull request number of repo to the row its issue
// left on another repository (leftRow), and to that row alone: end moves the row to the state
// GitHub ended it in, or answers false for an end the row already holds or one older than its
// clock. It tells nobody, moves no phase, settles no round and marks no issue moved, since the pull
// request is none of its issue's (record.HoldsPullRequest) and its end is no news of the issue's work; the
// row's write keeps its own bookkeeping (record.Store.PutPullRequest), which names it on no run,
// since no open run's branch is in a repository its issue left. It keeps the row from standing open
// after GitHub ended it: a launch of the issue names each row it left open on a repository it left
// (the daemon's RepositoryCorrection), and the daemon's start reads each such row of an issue in
// the workflow while it is open.
//
// It marks the row (record.Store.MarkPullRequestEndedWhileLeft): whatever the end's clock, and
// whenever the consumer applied it, an end written here did nothing for its issue, so a correction
// that brings the issue back to the row's repository, however many repositories it worked on
// between, or the issue's link of the pull request, sets the row open again and reads it, and the
// end applies in full (reopenEndsWhileLeft, linkAdded). GitHub's reopen of the row clears the mark
// (reopenLeftRow). An end the workflow applied in full while the pull request was its issue's
// carries no mark, so nothing applies it twice. It answers whether the record holds such a row.
func (e *Engine) writeLeftRow(ctx context.Context, tx pgx.Tx, repo string, number int, end func(left *record.PullRequest) bool) (bool, error) {
	left, issue, err := e.leftRow(ctx, tx, repo, number)
	if err != nil || left == nil {
		return false, err
	}
	if !end(left) {
		return true, nil
	}
	e.logOnCommit(ctx, "workflow: GitHub ended a pull request its issue left on another repository; the record writes the end on that row alone and tells nobody",
		"issue", left.Issue, "issueRepo", issue.Repo, "pullRequest", prName(left.Repo, left.Number), "state", left.State)
	if err := e.store.PutPullRequest(ctx, tx, *left); err != nil {
		return true, err
	}
	return true, e.store.MarkPullRequestEndedWhileLeft(ctx, tx, left.Repo, left.Number)
}

// reopenLeftRow writes GitHub's reopen of pull request number of repo, which its issue left on
// another repository (leftRow), where the workflow wrote the close it undoes on the row alone
// (writeLeftRow, which marked it): the row stands open again at the reopen's clock, its mark
// cleared (record.Store.ReopenPullRequestEndedWhileLeft), and the reopen tells nobody, as the close
// told nobody. A reopen of a row still open moves only its clock, where the reopen is the later:
// GitHub can redeliver an older close after the reopen that undid it, and that close, older than
// the clock, then changes nothing (closed), so the row stays open as GitHub holds it. A row closed
// in full while it was its issue's carries no mark and stays closed: a return to the row's
// repository reads only open rows, so the start's read of the issue's task branches
// (taskBranchesUnrecorded) finds such a reopened pull request. A merged row stays merged, since
// GitHub never reopens a merge, and a reopen older than the close the row holds changes nothing.
func (e *Engine) reopenLeftRow(ctx context.Context, tx pgx.Tx, fact intake.PullRequestOpened) error {
	left, issue, err := e.leftRow(ctx, tx, fact.Repo, fact.Number)
	if err != nil || left == nil {
		return err
	}
	switch left.State {
	case record.PullRequestOpen:
		if !fact.UpdatedAt.After(left.HeadUpdatedAt) {
			return nil
		}
		left.HeadUpdatedAt = fact.UpdatedAt
		return e.store.PutPullRequest(ctx, tx, *left)
	case record.PullRequestClosed:
	default:
		return nil
	}
	var at *time.Time
	if !fact.UpdatedAt.IsZero() {
		at = &fact.UpdatedAt
	}
	reopened, err := e.store.ReopenPullRequestEndedWhileLeft(ctx, tx, left.Repo, left.Number, at)
	if err != nil || !reopened {
		return err
	}
	e.logOnCommit(ctx, "workflow: GitHub reopened a pull request its issue left on another repository, whose close the record wrote on that row alone; it stands open again and tells nobody",
		"issue", left.Issue, "issueRepo", issue.Repo, "pullRequest", prName(left.Repo, left.Number))
	return nil
}

// closingMerge is the own pull request of the task that merges of closed's issue, merged, whose
// merge queued the close of closed, the pull request of another task of the plan
// (closeOtherTaskPullRequests reads the same row, record.Store.MergeRunPullRequestRow): nil where
// closed is no task's, belongs to the merging task itself, or that pull request has not merged. A
// merge into another issue's branch (record.PullRequest.MergedIntoIssueBase) is the closing merge
// only once a later merge carries it to a branch that is not another issue's
// (stackedCheckPath.carrier), which queues the close (closeOtherTasksOnceCarried); before that, or
// on a stranded path, it queues none.
func (e *Engine) closingMerge(ctx context.Context, tx pgx.Tx, closed record.PullRequest) (*record.PullRequest, error) {
	if closed.Task == "" {
		return nil, nil
	}
	own, err := e.store.MergeRunPullRequestRow(ctx, tx, closed.Issue)
	if err != nil || own == nil || own.State != record.PullRequestMerged || own.Task == closed.Task ||
		e.samePullRequest(*own, closed) {
		return nil, err
	}
	if own.MergedIntoIssueBase {
		path, err := e.stackedMergePath(ctx, tx, own)
		if err != nil || path.carrier == nil {
			return nil, err
		}
	}
	return own, nil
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
// the leave, not PhaseFinished, not pickOwnRow, and where the issue links it, its link is marked
// read with nothing recorded (record.PullRequestLink.ClearedRead), so no later read of the link
// records that change either, and the wait of the issue's merge is judged again (judgeMergeWait),
// since a link whose row stood open held the close. The change itself moves nothing, opens no check
// and tells nobody: no `pr-merged`, no base-merged notice and no close notice. It answers whether it
// applied; a merged row, a change of no known time, and a pull request whose issue the record does
// not hold, are the handler's as before.
//
// It never clears the own pull request of a task standing at its merge (ownOfRow's atMerge: the own
// of the task that merges, which awaits its merge, held from merging included): such a row is the
// one merge that task waits for, and with it gone nothing
// moves the task again, no merger is owed a turn and nobody is told. Its merge or close is the task's
// whatever its date, and its handler takes it as it takes a change of the run: a close keeps the row
// closed and tells the architect (`pr-closed-others-open`, or `pr-closed-unmerged` at the end of the
// branch read or at once), and a merge keeps the row merged and takes the task's merge (closeMerged).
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
	own, atMerge, err := e.ownOfRow(ctx, tx, *issue, pr)
	if err != nil || atMerge || changedInRun(made, own, *issue, run) {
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
	logRemoval := func(message string, reads int, extra ...any) {
		e.logOnCommit(ctx, message, append([]any{
			"issue", issue.Key, "pullRequest", fact.Number, "head", fact.HeadSHA,
			"reason", fact.Reason, "merging_at_head", why == "", "merge_queue_reads", reads,
		}, extra...)...)
	}
	if why != "" {
		logRemoval("workflow: a pull request left the merge queue where its issue does not merge at that head; nothing is read", 0, "why", why)
		return intake.Result{}, nil
	}
	if fact.Reason == intake.DequeuedByMerge {
		if fact.Merge != nil {
			logRemoval("workflow: a pull request in merging left the merge queue by its merge, which the event reports; the merge is applied, and nothing is read", 0, "mergeCommit", fact.Merge.MergeSHA)
			return e.merged(ctx, tx, *fact.Merge)
		}
		logRemoval("workflow: a pull request in merging left the merge queue by its merge; nothing is read, and its closed applies the merge", 0)
		return intake.Result{}, nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, read); err != nil {
		return intake.Result{}, err
	}
	logRemoval("workflow: a pull request in merging left the merge queue; the daemon reads it from GitHub once", 1)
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

// MergingAt reads in tx what the merging rule judges issue key by: the issue, whether its tree
// lingers (record.TreeLingers) and the pull request whose merge is judged: the pull request of its
// merge, the task that merges, which the merger merges and the merge queue holds, the one the
// merger's run names where that task's place has a run, ended or not, and the one the record ranks
// where it has none (record.Store.MergeRunPullRequestRow), and where that is not repo#number, a
// linked pull request of the issue (PullRequestRowByNumber). repoOf names the repository of the
// pull request number names, given the issue's own (record.Issue.GitHubRepo): the RepoOf of the
// merge-queue row its caller writes or runs (record.MergeQueueRead.RepoOf,
// MergeQueueRemoval.RepoOf). It returns the issue and that pull request, with why the workflow no
// longer works the issue's merging phase at head of pull request number (leftMergingAt), "" while
// it does. An issue the record does not hold is a nil issue, no pull request and no reason. The
// facts that write the read and the merger's message (dequeued, mergeQueueReadDone) and the
// daemon's outbox rows that read the pull request and deliver the message read the issue through
// this one read, so all four judge it from the same records. It is exported for those outbox rows
// (the daemon's mergingAt). The pull request is its row alone: no caller writes it back, and none
// reads what it remembers of its settled heads.
func MergingAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, repoOf func(issueRepo string) string, number int, head string) (*record.Issue, *record.PullRequest, string, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, nil, "", err
	}
	lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree)
	if err != nil {
		return nil, nil, "", err
	}
	repo := repoOf(issue.GitHubRepo)
	names := func(pr *record.PullRequest) bool {
		return pr != nil && pr.Number == number && strings.EqualFold(pr.Repo, repo)
	}
	pr, err := store.MergeRunPullRequestRow(ctx, tx, key)
	if err != nil {
		return nil, nil, "", err
	}
	if !names(pr) {
		linked, err := store.PullRequestRowByNumber(ctx, tx, repo, number)
		if err != nil {
			return nil, nil, "", err
		}
		if linked != nil && linked.Issue == key && linked.Linked && linked.Named {
			pr = linked
		}
	}
	return issue, pr, leftMergingAt(*issue, lingers, pr, repo, number, head), nil
}

// leftMergingAt says why the workflow no longer works issue's merging phase at head of pull
// request number of repo, or "" while it does.
func leftMergingAt(issue record.Issue, lingers bool, pr *record.PullRequest, repo string, number int, head string) string {
	switch {
	case issue.Phase != phase.Merging:
		return fmt.Sprintf("the issue stands in %s, not merging", issue.Phase)
	case record.OutOfWorkflow(issue.Status):
		return fmt.Sprintf("the issue is out of the workflow at status %s", issue.Status)
	case lingers:
		return "the issue's tree lingers or has closed"
	case pr == nil:
		return "the record holds no pull request for the issue"
	case pr.Number != number || !strings.EqualFold(pr.Repo, repo):
		return fmt.Sprintf("the record holds pull request %s for the issue", prName(pr.Repo, pr.Number))
	case pr.State != record.PullRequestOpen:
		return fmt.Sprintf("the pull request is %s", pr.State)
	case pr.HeadSHA != head:
		return fmt.Sprintf("the record holds the pull request at %s", pr.HeadSHA)
	}
	return ""
}

// GitHub is read before this fact is applied, so the task or its handoff may have changed.
// An applicable run's recorded pull request, including none, remains authoritative.
// Only the absence of an applicable run permits the task-level lookup; the issue's merge
// lookup is reserved for scopes without a task row.
func (e *Engine) pullRequestMissing(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMissing) (intake.Result, error) {
	s, ok, err := e.issueOfPullRequest(ctx, tx, record.PullRequest{Issue: fact.Issue, Repo: fact.Repo, Branch: fact.Branch})
	if err != nil || !ok {
		return intake.Result{}, err
	}
	role, waits := implementationRole(s)
	if !waits {
		return intake.Result{}, nil
	}
	issue := s.issue
	row, err := e.phaseRowOn(ctx, tx, issue, s.walk, role)
	// A failed step returns its work rather than waiting for a pull request.
	if err != nil || row.HandoffCommit != fact.HandoffCommit || role != claim.RoleImplementer && row.Verdict != "pass" {
		return intake.Result{}, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || record.LetsImplementationMove(pr) {
		return intake.Result{}, err
	}
	worker, err := e.taskWorkerOf(ctx, tx, s, role)
	if err != nil {
		return intake.Result{}, err
	}
	var reason string
	if role == claim.RoleImplementer {
		reason = fmt.Sprintf("%s's implementer completed at %s, and GitHub shows no open pull request on %s %s, so %s stays in implementing. "+
			"Tell its implementer (envoy_publish to `%s%s`) to open the pull request from %s; the daemon records it and moves %s to the next step of its task once it is open at %s. "+
			"When the work should not go on, decide %s's phase as for a pull request closed without merging.",
			issue.Key, fact.HandoffCommit, fact.Repo, fact.Branch, issue.Key, notify.RoleTopicPrefix, worker, fact.Branch, issue.Key, fact.HandoffCommit, issue.Key)
	} else {
		reason = fmt.Sprintf("Task %s of %s stays at its %s step: the %s passed at %s, and GitHub shows no open pull request on %s %s. "+
			"Tell the %s (envoy_publish to `%s%s`) to open the task's pull request from %s; the daemon records it and moves the task to its next step once it is open at %s. "+
			"When the work should not go on, decide %s's phase as for a pull request closed without merging.",
			s.walk.Task, issue.Key, role, role, fact.HandoffCommit, fact.Repo, fact.Branch, role, notify.RoleTopicPrefix, worker, fact.Branch, fact.HandoffCommit, issue.Key)
	}
	return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: reason})
}

// implementationRole is the role whose pass s's task waits on for the task's own pull request
// where the task stands: the implementer in implementing, or the role of a step of the type
// implementation; false anywhere else.
func implementationRole(s TaskScope) (claim.Role, bool) {
	switch s.at() {
	case phase.Implementing:
		return claim.RoleImplementer, true
	case phase.Step:
		step, found := s.walk.stepAt(s.walk.Place)
		return claim.Role(step.Role), found && step.Type == plan.TypeImplementation
	}
	return "", false
}
