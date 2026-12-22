package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// prName names a pull request with its repository, since an issue's set spans repositories.
func prName(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

// sameLink is the test of a link that names the pull request link names, the repository compared
// without case as the record compares it.
func sameLink(link record.PullRequestLink) func(record.PullRequestLink) bool {
	return func(other record.PullRequestLink) bool {
		return other.Number == link.Number && strings.EqualFold(other.Repo, link.Repo)
	}
}

// takeLinks writes links, the ones Dispatch shows, as issue's links, and answers whether the issue moved on.
func (e *Engine) takeLinks(ctx context.Context, tx pgx.Tx, issue record.Issue, links []intake.PullRequestLink, queueReads bool) (bool, error) {
	before, err := e.store.PullRequestLinksOf(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	given := make([]record.PullRequestLink, 0, len(links))
	for _, link := range links {
		written := record.PullRequestLink{Issue: issue.Key, Repo: link.Repo, Number: link.Number}
		if own := e.issueNameOf(issue, link.Repo); own != "" {
			written.Repo = own
		}
		if !slices.ContainsFunc(given, sameLink(written)) {
			given = append(given, written)
		}
	}
	var removed, added, moved []record.PullRequestLink
	for _, link := range before {
		if !slices.ContainsFunc(given, sameLink(link)) {
			removed = append(removed, link)
		}
	}
	for _, link := range given {
		if slices.ContainsFunc(before, sameLink(link)) {
			continue
		}
		added = append(added, link)
		held, err := e.store.PullRequestLinkOf(ctx, tx, link.Repo, link.Number)
		if err != nil {
			return false, err
		}
		if held != nil {
			moved = append(moved, *held)
		}
	}
	if len(removed) > 0 || len(added) > 0 {
		if err := e.store.ReplacePullRequestLinks(ctx, tx, issue.Key, given); err != nil {
			return false, err
		}
	}
	if e.cfg.LinksTaken != nil {
		e.cfg.LinksTaken(ctx, issue.Key, given)
	}
	if len(removed) == 0 && len(added) == 0 {
		return false, nil
	}
	for _, link := range removed {
		if err := e.linkRemoved(ctx, tx, issue, link); err != nil {
			return false, err
		}
	}
	for _, link := range moved {
		holder, err := e.store.Issue(ctx, tx, link.Issue)
		if err != nil {
			return false, err
		}
		if holder == nil {
			continue
		}
		if err := e.linkRemoved(ctx, tx, *holder, link); err != nil {
			return false, err
		}
		name := prName(link.Repo, link.Number)
		e.logOnCommit(ctx, "workflow: a link of an issue to a pull request moved to another issue", "from", holder.Key, "to", issue.Key, "pullRequest", name)
		if _, err := e.judgeMergeWait(ctx, tx, holder.Key, nil, fmt.Sprintf("its link of %s moved to %s", name, issue.Key)); err != nil {
			return false, err
		}
	}
	for _, link := range added {
		if err := e.linkAdded(ctx, tx, issue, link, queueReads); err != nil {
			return false, err
		}
	}
	if queueReads {
		// Decision 8: an unserved or unreadable link is read again at each change of the issue's
		// links, so installing the missing App or making the pull request readable takes effect
		// without waiting for a restart.
		for _, link := range before {
			if link.Refused.HoldsClose() && slices.ContainsFunc(given, sameLink(link)) {
				if err := e.enqueue(ctx, tx, issue.Key, record.PullRequestLinkRead{Repo: link.Repo, Number: link.Number}); err != nil {
					return false, err
				}
			}
		}
	}
	judged, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("%d of its links went and %d came", len(removed), len(added)))
	return judged.moved, err
}

// linkOf is the link of pull request number of repo, whichever issue holds it, read under the name
// a link or a fact carries and then under the other name of its configured pair (ghrepo.Under), as
// linkedRow reads the row (record.Store.PullRequestLinkOf), nil for none.
func (e *Engine) linkOf(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequestLink, error) {
	return ghrepo.Under(e.cfg.RepositoryRenames, repo, func(name string) (*record.PullRequestLink, error) {
		return e.store.PullRequestLinkOf(ctx, tx, name, number)
	})
}

// readUnrecordedLink queues the read of the link of pull request number of repo
// (record.PullRequestLinkRead, for the issue that links it, under the link's own name), whose
// event, a merge or a close without one (what), names a pull request the record holds no row of
// (merged, closed): a pull request an issue links is recorded by the read of its link, which a new
// link queues (linkAdded), and the read can ask GitHub before the merge or the close and land after
// its event, its answer then recording the pull request as it stood before. The read queued here
// asks after the event, so its answer records what GitHub holds (pullRequestLinkRead), and a merge
// is told and checked then as its event would have done, save of a link marked read with nothing
// recorded (record.PullRequestLink.ClearedRead), and of a pull request GitHub merged or closed
// before the issue's run began, whose read records no merge or close (D3, D6). A pull request
// no issue links, and a link refused as a fork's or another issue's, whose read records nothing,
// queue nothing; and so does a pull request the record holds a row of under either name of its pair
// (linkedRow) that the event's read of its issue's pull request did not take (ownPullRequest),
// since a read would apply to that row the very fact that came here, and ask again.
func (e *Engine) readUnrecordedLink(ctx context.Context, tx pgx.Tx, repo string, number int, what string) error {
	link, err := e.linkOf(ctx, tx, repo, number)
	if err != nil || link == nil || link.Refused.OutOfSet() {
		return err
	}
	row, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, repo, number)
	if err != nil || row != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a linked pull request the record holds no row of yet is reported "+what+", and its link is read again",
		"issue", link.Issue, "pullRequest", prName(link.Repo, link.Number))
	return e.enqueue(ctx, tx, link.Issue, record.PullRequestLinkRead{Repo: link.Repo, Number: link.Number})
}

// linkedRow is the row the record holds of pull request number of repo, whatever its issue, read
// under the name a link or a fact carries and then under the other name of its configured pair
// (ghrepo.Under, renames: the engine's Config.RepositoryRenames), as a row alone
// (record.Store.PullRequestRowByNumber), nil for none. It is the one read of the row a link names,
// for the engine's own handling of a link (linkAdded, linkRemoved, takeBootLinks) and for the
// statement of which links hold a close (setHolds), so a link under one name of a pair finds the
// row the record holds under the other wherever a link's row is read.
func linkedRow(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	return ghrepo.Under(renames, repo, func(name string) (*record.PullRequest, error) {
		return store.PullRequestRowByNumber(ctx, tx, name, number)
	})
}

// linkRemoved is the removal of link, a link of issue to a pull request that Dispatch no longer
// shows, or that another issue now links in its place (dispatch://INFRA-5910 decision 18): the
// link's row has gone, or moved to that other issue (takeLinks). A pull request that no task's
// branch holds in the issue's repository leaves the issue's set with its link (D2), so its row goes
// too, whether it is open or merged: no fact of it moves the issue after. A pull request on a
// task's branch keeps its row and stays in the set, as the task's own or as another pull request of
// the task (decision 5). A production check its merge opened stays open and runs: a check is the
// issue's, not the pull request's. A link the daemon refused as a fork's or as another issue's held
// no row of the issue, and its removal deletes nothing.
func (e *Engine) linkRemoved(ctx context.Context, tx pgx.Tx, issue record.Issue, link record.PullRequestLink) error {
	pr, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, link.Repo, link.Number)
	if err != nil || pr == nil || pr.Issue != issue.Key {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	if stored.HoldsBranch(issue, pr.Repo, pr.Branch) {
		e.logOnCommit(ctx, "workflow: a removed link's pull request is on a task's branch, and stays in the issue's set",
			"issue", issue.Key, "pullRequest", prName(pr.Repo, pr.Number), "branch", pr.Branch, "state", pr.State)
		return nil
	}
	if err := e.store.DeletePullRequest(ctx, tx, pr.Repo, pr.Number); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a removed link's pull request leaves the issue's set, and its row is deleted",
		"issue", issue.Key, "pullRequest", prName(pr.Repo, pr.Number), "branch", pr.Branch, "state", pr.State)
	return nil
}

// linkAdded is link, a link of issue to a pull request that the record did not hold for issue
// before the event that names it (takeLinks), once an issue that held the link before has let it
// go (linkRemoved). A pull request the record still holds for another issue stays with that issue,
// and the link is refused (refuseLink, record.LinkRefusedOtherIssue, dispatch://INFRA-5910
// decision 8): a pull request belongs to one issue, and the issue column of its row never moves. A
// pull request the record holds for issue already, a task's, is in its set now as linked too; one
// the issue left behind on another repository is the issue's now, so it is read once the
// transaction commits (ReadMergeStateOnCommit): one whose close or merge was written on its row
// alone (writeLeftRow) stands open again first, as a return to its repository makes it
// (reopenEndsWhileLeft), so the end applies in full, and one still open has its pushes made while
// it was left behind followed, which no synchronize applied (pullRequestSynchronized finds no row
// of the issue's). One the record holds no row of is a link whose read is owed.
func (e *Engine) linkAdded(ctx context.Context, tx pgx.Tx, issue record.Issue, link record.PullRequestLink, queueRead bool) error {
	pr, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, link.Repo, link.Number)
	if err != nil {
		return err
	}
	if pr == nil {
		if queueRead {
			return e.enqueue(ctx, tx, issue.Key, record.PullRequestLinkRead{Repo: link.Repo, Number: link.Number})
		}
		return nil
	}
	if pr.Issue != issue.Key {
		return e.refuseLink(ctx, tx, issue, link, record.LinkRefusedOtherIssue, pr.Issue)
	}
	reopened, err := e.store.ReopenPullRequestEndedWhileLeft(ctx, tx, pr.Repo, pr.Number, nil)
	if err != nil {
		return err
	}
	// The links are written before this runs (takeLinks), so pr reads as linked: whether it was
	// left behind is its repository against the issue's.
	wasLeft := issue.GitHubRepo != "" && !e.sameRepository(issue.GitHubRepo, pr.Repo)
	if !reopened && !(wasLeft && pr.State == record.PullRequestOpen) {
		return nil
	}
	e.ReadMergeStateOnCommit(ctx, pr.Repo, pr.Number)
	e.logOnCommit(ctx, "workflow: an issue links a pull request it left on another repository; it is read, so an end written on its row alone applies in full and a push made while it was left is followed",
		"issue", issue.Key, "pullRequest", prName(pr.Repo, pr.Number), "reopened", reopened)
	return nil
}

// refuseLinkOfAnotherIssue refuses the link another issue holds to pr, a pull request the record
// has just recorded for its own issue as a task's (pullRequestOpened), as another issue's
// (refuseLinkAsOf): the record holds the pull request for the issue that recorded it first, and the
// link of any other issue to it takes it into no set. A link of pr's own issue, a link already
// refused, and no link refuse nothing.
func (e *Engine) refuseLinkOfAnotherIssue(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	link, err := e.linkOf(ctx, tx, pr.Repo, pr.Number)
	if err != nil || link == nil || link.Issue == pr.Issue || link.Refused != "" {
		return err
	}
	linking, err := e.store.Issue(ctx, tx, link.Issue)
	if err != nil || linking == nil {
		return err
	}
	return e.refuseLinkAsOf(ctx, tx, *linking, *link, pr.Issue)
}

// refuseLinkAsOf refuses link, a link of issue to a pull request that is the issue keyed other's,
// as that issue's (refuseLink, record.LinkRefusedOtherIssue, dispatch://INFRA-5910 decision 8): a
// pull request is one issue's. The link held issue's merge while its read was owed (setHolds), and
// holds nothing once refused, so the wait of that merge is judged again (judgeMergeWait).
func (e *Engine) refuseLinkAsOf(ctx context.Context, tx pgx.Tx, issue record.Issue, link record.PullRequestLink, other string) error {
	if err := e.refuseLink(ctx, tx, issue, link, record.LinkRefusedOtherIssue, other); err != nil {
		return err
	}
	_, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its link of %s is refused as %s's", prName(link.Repo, link.Number), other))
	return err
}

// refuseLink holds link, a link of issue, refused for refusal (record.Store.SetPullRequestLinkRefused,
// dispatch://INFRA-5910 decision 8), and tells issue's architect of it once for each refusal
// (record.PullRequestLink.ToldAt, decision 10): a link already refused for refusal whose refusal
// was told tells nothing again, so a read made again at a boot repeats nothing, and a link told for
// another reason before, its read owed, is told its refusal. A refusal that takes the pull request
// into no set is told with the notice `pr-link-refused` and the way out: a fork's pull request
// (record.LinkRefusedFork, detail the repository its head is in) and another issue's
// (record.LinkRefusedOtherIssue, detail that issue's key). A link held as unserved (detail the App
// that is missing) or unreadable (detail GitHub's answer) holds the issue's close instead, since
// Legion cannot see its pull request merge (setHolds), and is told with the close's notice,
// `pr-holds-close`, with what is missing and the way out (decision 10): remove its link, or, for an
// unserved link, install the App that is missing there, and for an unreadable one, make the pull
// request readable to Legion's Apps.
func (e *Engine) refuseLink(ctx context.Context, tx pgx.Tx, issue record.Issue, link record.PullRequestLink, refusal record.LinkRefusal, detail string) error {
	if err := e.store.SetPullRequestLinkRefused(ctx, tx, link.Repo, link.Number, refusal); err != nil {
		return err
	}
	name := prName(link.Repo, link.Number)
	e.logOnCommit(ctx, "workflow: a link of an issue to a pull request is refused", "issue", issue.Key, "pullRequest", name,
		"refused", refusal, "detail", detail)
	var reason string
	kind := record.NoticeKind("pr-link-refused")
	switch refusal {
	case record.LinkRefusedFork:
		fork := "in the fork " + detail
		if detail == "" {
			fork = "in a fork GitHub no longer has"
		}
		reason = fmt.Sprintf("%s links pull request %s, whose head is %s: Legion takes no fork's pull request into an issue's pull requests, so it neither works it nor waits for it. "+
			"Remove the link; to make the change part of %s, open it from a branch of %s and link that pull request.",
			issue.Key, name, fork, issue.Key, link.Repo)
	case record.LinkRefusedOtherIssue:
		reason = fmt.Sprintf("%s links pull request %s, which Legion holds as %s's: a pull request is one issue's, so it stays %s's and is none of %s's pull requests. "+
			"Remove the link from %s.", issue.Key, name, detail, detail, issue.Key, issue.Key)
	case record.LinkRefusedUnserved:
		kind = "pr-holds-close"
		reason = fmt.Sprintf("%s links pull request %s, and Legion does not serve %s: %s. Legion cannot read the pull request or see it merge, so it holds the close of %s. "+
			"Remove its link, or install on %s the App that is missing there.", issue.Key, name, link.Repo, detail, issue.Key, link.Repo)
	case record.LinkRefusedUnreadable:
		kind = "pr-holds-close"
		reason = fmt.Sprintf("%s links pull request %s, and Legion cannot read it: %s. Legion cannot see it merge, so it holds the close of %s. "+
			"Remove its link, or make the pull request readable to Legion's Apps.", issue.Key, name, detail, issue.Key)
	default:
		return nil
	}
	if link.ToldAt != nil && link.Refused == refusal {
		return nil
	}
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: kind, Role: claim.RoleArchitect, Reason: reason}); err != nil {
		return err
	}
	told := e.now()
	return e.store.SetPullRequestLinkTold(ctx, tx, link.Repo, link.Number, &told)
}

// forkHead says whether a pull request whose head lives in head (GitHub's head.repo.full_name, ""
// once GitHub no longer has a fork) and that merges into base (the repository GitHub names it
// merges into) is a fork's: its head is no branch of base, as sameRepository compares two names
// (dispatch://INFRA-5910 D2). base is never the name a link carries, which for a repository GitHub
// renamed with no configured rename is the name it had.
func (e *Engine) forkHead(head, base string) bool { return head == "" || !e.sameRepository(head, base) }

// pullRequestLinkRead applies the daemon's read of a pull request an issue links
// (intake.PullRequestLinkReadDone, record.PullRequestLinkRead): it records the pull request the
// link names, or holds the link refused (dispatch://INFRA-5910 decisions 4 and 8). A read of a link
// the issue no longer holds, or that moved to another issue, records nothing, and so does a read of
// a link refused as a fork's or another issue's, which stays refused. A read that found no pull
// request is held refused: unserved where the daemon reads nothing in the repository
// (record.LinkRefusedUnserved), unreadable where GitHub answered 404 (record.LinkRefusedUnreadable);
// either is read again at the next boot and at the next change of the issue's links. A pull
// request whose head is in a fork, or whose fork GitHub no longer has, is refused as a fork's (D2):
// its head's repository is compared with the repository GitHub answers it merges into
// (intake.PullRequestLinkReadDone.BaseRepo), and never with the name the link carries, which for a
// repository GitHub renamed, with no configured rename, is the name it had. One the record holds
// for another issue is refused as that issue's, and so is one the record holds no row of that
// stands on a branch a task of another issue holds in that issue's repository (issueForBranch). A
// read that found the pull request takes back an unserved or unreadable refusal, and the told mark
// of the notice that told it, and records it: a pull request the record holds no row of yet as a
// new row of the issue, at the state, head, branch and base GitHub showed, and one it holds already
// through the facts a webhook of it would apply (linkReadOf), so each fence of a late or repeated
// fact holds for a read too. A new row GitHub shows merged is written as it stood before its merge,
// open at its head, and the merge then applies through the merge's own handler (linkReadOf,
// merged), so the first read of a link whose pull request GitHub merged in the run, before that
// read, records the merge, its commit and GitHub's merge time, as the merge's event would, and tells the
// architect (mergedNotOwn); the move of the issue's merge weighs that merge by that time
// (keepMergeOfRun, newestMergeOfRun), and a merge event delivered after the read finds the row
// merged and does nothing again.
//
// A pull request that GitHub merged or closed before the issue's run began is no part of that run
// (D6, earlierRunCause): the read records nothing of it, marks the link read
// (record.PullRequestLink.ClearedRead), after which the link holds nothing of the close
// (setHolds), and judges the wait of the merge again. Of a pull request the record holds no row
// of, the read a clear of the issue's generation queued (fact.Cleared, rereadLinks) is such a read
// wherever GitHub shows it merged or closed, since the clear deleted its row with the earlier run
// (D3), and so is every later read of a link so marked, the boot's and a link change's among them,
// so what the clear deleted does not come back. Any other read of a pull request the record holds
// no row of, or holds open (a row a clear kept, whose merge or close no fact brought since), is one
// where GitHub made the merge or the close before the run began, by the rule by which a leave
// counts a merge (changedInRun): the read of a link removed and added again, a new link with no
// mark, included. An open row so read goes as a clear takes a row
// (record.Store.ClearEarlierRunPullRequest), so it holds no close for ever, as it goes at the late
// event of that merge or close (earlierRunChange). An open row of the own pull request of a task
// standing at its merge never goes so: its merge or close is the task's whatever its date, and the
// read applies it as the facts of the run would (linkReadOf, and the handler's earlierRunChange
// keeps the row too). A read that finds the pull request open records it as any read does, a link
// so marked included, whose mark weighs nothing while the record holds a row of its pull request
// (setHolds) and goes at the next clear. A row the record holds merged or closed is read as every
// read reads it (linkReadOf).
func (e *Engine) pullRequestLinkRead(ctx context.Context, tx pgx.Tx, fact intake.PullRequestLinkReadDone) (intake.Result, error) {
	link, err := e.linkOf(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if link == nil || link.Issue != fact.Issue || link.Refused.OutOfSet() {
		e.logOnCommit(ctx, "workflow: the read of a pull request its issue no longer takes as linked records nothing",
			"issue", fact.Issue, "pullRequest", prName(fact.Repo, fact.Number), "link", link)
		return intake.Result{}, nil
	}
	issue, err := e.store.Issue(ctx, tx, link.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	name := prName(fact.Repo, fact.Number)
	switch {
	case fact.Unserved != "":
		return intake.Result{}, e.refuseLink(ctx, tx, *issue, *link, record.LinkRefusedUnserved, fact.Unserved)
	case fact.NotFound:
		return intake.Result{}, e.refuseLink(ctx, tx, *issue, *link, record.LinkRefusedUnreadable, "GitHub answered 404")
	case e.forkHead(fact.HeadRepo, fact.BaseRepo):
		if err := e.refuseLink(ctx, tx, *issue, *link, record.LinkRefusedFork, fact.HeadRepo); err != nil {
			return intake.Result{}, err
		}
		_, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its link of %s is refused as a fork's", name))
		return intake.Result{}, err
	}
	recorded, err := e.replacedPullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if recorded != nil && recorded.Issue != issue.Key {
		return intake.Result{}, e.refuseLinkAsOf(ctx, tx, *issue, *link, recorded.Issue)
	}
	if recorded == nil {
		owner, err := e.issueForBranch(ctx, tx, fact.BaseRepo, fact.Branch)
		if err != nil {
			return intake.Result{}, err
		}
		if owner != nil && owner.Key != issue.Key {
			return intake.Result{}, e.refuseLinkAsOf(ctx, tx, *issue, *link, owner.Key)
		}
	}
	if link.Refused != "" {
		if err := e.store.SetPullRequestLinkRefused(ctx, tx, link.Repo, link.Number, ""); err != nil {
			return intake.Result{}, err
		}
		if err := e.store.SetPullRequestLinkTold(ctx, tx, link.Repo, link.Number, nil); err != nil {
			return intake.Result{}, err
		}
	}
	earlier, err := e.earlierRunCause(ctx, tx, *issue, *link, fact, recorded)
	if err != nil {
		return intake.Result{}, err
	}
	if earlier != "" {
		if recorded != nil {
			if err := e.store.ClearEarlierRunPullRequest(ctx, tx, issue.Key, recorded.Repo, recorded.Number); err != nil {
				return intake.Result{}, err
			}
		}
		if !link.ClearedRead {
			if err := e.store.MarkPullRequestLinkClearedRead(ctx, tx, link.Repo, link.Number); err != nil {
				return intake.Result{}, err
			}
		}
		e.logOnCommit(ctx, "workflow: a read of a linked pull request that merged or closed before this run began records nothing of it",
			"issue", issue.Key, "pullRequest", name, "state", fact.State, "head", fact.HeadSHA, "cause", earlier, "rowCleared", recorded != nil)
		_, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its linked %s, %s before this run began, is read with nothing recorded", name, fact.State))
		return intake.Result{}, err
	}
	if recorded != nil {
		if link.Refused != "" && recorded.State != record.PullRequestOpen && fact.State == recorded.State {
			_, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its linked %s, held refused as %s, is read %s", name, link.Refused, recorded.State))
			return intake.Result{}, err
		}
		return e.linkReadOf(ctx, tx, fact, *recorded)
	}
	// The row keeps GitHub's own spelling of the repository where the read showed it (the head's, in
	// the repository itself), not the lowercased one Dispatch's link carries: GitHub intake hears a
	// repository only a link names by the spelling its record keeps, and NATS matches Envoy's
	// subjects case-sensitively (the daemon's heardRepositories).
	spelled := fact.Repo
	if fact.HeadRepo != "" && strings.EqualFold(fact.HeadRepo, fact.Repo) {
		spelled = fact.HeadRepo
	}
	pr := record.PullRequest{Issue: issue.Key, Repo: spelled, Number: fact.Number, Branch: fact.Branch, Base: fact.Base, HeadSHA: fact.HeadSHA,
		HeadUpdatedAt: fact.UpdatedAt, Failing: []string{}, State: fact.State}
	if fact.State == record.PullRequestMerged {
		pr.State = record.PullRequestOpen
	}
	if err := e.putPullRequest(ctx, tx, pr); err != nil {
		return intake.Result{}, err
	}
	if fact.State == record.PullRequestOpen {
		if _, err := e.recordDraft(ctx, tx, pr.Repo, pr.Number, fact.Draft, fact.UpdatedAt, nil); err != nil {
			return intake.Result{}, err
		}
	}
	e.logOnCommit(ctx, "workflow: a pull request the issue links is recorded", "issue", issue.Key, "pullRequest", prName(pr.Repo, pr.Number),
		"branch", pr.Branch, "base", pr.Base, "state", fact.State, "head", pr.HeadSHA)
	if fact.State == record.PullRequestMerged {
		return e.linkReadOf(ctx, tx, fact, pr)
	}
	_, err = e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its linked %s is read %s", name, pr.State))
	return intake.Result{}, err
}

// earlierRunCause says why fact, a read of link, a link of issue that the issue takes as linked,
// records nothing of the pull request it read, "" where the read records it as every read does
// (pullRequestLinkRead): a pull request that GitHub merged or closed before issue's run began is no
// part of that run (dispatch://INFRA-5910 D6). A pull request GitHub shows open is read as every
// read reads it, and so is one the record holds merged or closed, whose read applies what its
// facts would (linkReadOf). Of a pull request the record holds no row of, the read a clear of the
// issue's generation queued (fact.Cleared, rereadLinks) records nothing that GitHub shows merged or
// closed, since the clear deleted its row with the earlier run (D3), and so does every later read
// of a link marked read with nothing recorded (record.PullRequestLink.ClearedRead). Any other read
// of one the record holds no row of, or holds open (a row a clear kept, whose merge or close no
// fact brought since), records nothing where GitHub made the merge or the close before the run
// began, by the rule by which a leave counts a merge (changedInRun), at the time GitHub made it
// (linkReadChangedAt) and with the own the leave passes (ownOfLinkRead), unless the row is the own
// pull request of a task standing at its merge (ownOfLinkRead's atMerge), which no read clears.
func (e *Engine) earlierRunCause(ctx context.Context, tx pgx.Tx, issue record.Issue, link record.PullRequestLink,
	fact intake.PullRequestLinkReadDone, recorded *record.PullRequest) (string, error) {
	switch {
	case fact.State == record.PullRequestOpen || recorded != nil && recorded.State != record.PullRequestOpen:
		return "", nil
	case recorded == nil && fact.Cleared:
		return "the read a clear of the issue's generation queued", nil
	case recorded == nil && link.ClearedRead:
		return "a link read before with nothing recorded", nil
	}
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return "", err
	}
	own, atMerge, err := e.ownOfLinkRead(ctx, tx, issue, fact, recorded)
	if err != nil || atMerge || changedInRun(linkReadChangedAt(fact), own, issue, run) {
		return "", err
	}
	return fmt.Sprintf("GitHub %s it before the run began", fact.State), nil
}

// linkReadChangedAt is when GitHub made the change that fact, a read of a link that found its pull
// request merged or closed, found: GitHub's merge time of a merge (MergedAt), its close time of a
// close (ClosedAt), and where the fact carries neither, GitHub's updated_at, which no merge or close
// is later than, so it places the change before a run only where it is itself before the run's
// start (changedInRun); zero where the fact carries none of them. It invents no time.
func linkReadChangedAt(fact intake.PullRequestLinkReadDone) time.Time {
	at := fact.MergedAt
	if fact.State == record.PullRequestClosed {
		at = fact.ClosedAt
	}
	if at.IsZero() {
		return fact.UpdatedAt
	}
	return at
}

// ownOfLinkRead says whether the pull request fact reads, a pull request issue links, is the
// issue's own as a leave takes it (ownOfRow), and whether it is the row of the own pull request of
// a task standing at its merge (ownOfRow's atMerge). recorded is the row the record holds of it, nil
// for none; a pull request the record holds no row of is the own where it stands on the branch the
// task that merges holds in the issue's repository (record.StoredPlan.HoldsBranch, the issue's own
// branch for a run with no plan rows), where its read would record it as that task's, and it is no
// row of a task at its merge.
func (e *Engine) ownOfLinkRead(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.PullRequestLinkReadDone,
	recorded *record.PullRequest) (own, atMerge bool, err error) {
	if recorded != nil {
		return e.ownOfRow(ctx, tx, issue, *recorded)
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, false, err
	}
	pr := record.PullRequest{Issue: issue.Key, Repo: fact.Repo, Number: fact.Number, Branch: fact.Branch}
	if !stored.HoldsBranch(issue, pr.Repo, pr.Branch) {
		return false, false, nil
	}
	s, err := pullRequestScopeIn(issue, stored, pr)
	return err == nil && s.walk.Merges, false, err
}

// ownOfRow says whether pr, a row the record holds of a pull request of issue, is the issue's own
// as a leave takes it (mergesOfRun, record.Store.MergePullRequestRow) and as its merge's own
// handler does (merged): the own pull request of the task that merges, linked or not (ownOfTask, on
// the scope of its branch, pullRequestScope). atMerge says whether that task also stands at its
// merge (TaskScope.awaitsMerge, held from merging included): the row is the one merge the task
// waits for, which no earlier run's clear takes (earlierRunChange, earlierRunCause).
func (e *Engine) ownOfRow(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) (own, atMerge bool, err error) {
	s, err := pullRequestScope(ctx, e.store, tx, issue, pr)
	if err != nil || !s.walk.Merges {
		return false, false, err
	}
	own, err = e.ownOfTask(ctx, tx, s, pr)
	return own, own && s.awaitsMerge(), err
}

// linkReadOf applies fact, the read of a linked pull request the record holds as recorded, as the
// one webhook fact of GitHub's that would bring the record to what the read showed, through that
// fact's own handler, so its fences hold: a merge GitHub made (merged), with its merge commit and
// GitHub's merge time, a close without one (closed), a reopen (pullRequestOpened), or a head that
// moved while the pull request stayed open (pullRequestSynchronized). A read that shows what the
// record holds applies nothing.
func (e *Engine) linkReadOf(ctx context.Context, tx pgx.Tx, fact intake.PullRequestLinkReadDone, recorded record.PullRequest) (intake.Result, error) {
	switch {
	case fact.State == record.PullRequestMerged && recorded.State != record.PullRequestMerged:
		return e.merged(ctx, tx, intake.PullRequestMerged{Repo: recorded.Repo, Number: recorded.Number, Base: fact.Base,
			MergeSHA: fact.MergeSHA, HeadSHA: fact.HeadSHA, MergedAt: fact.MergedAt})
	case fact.State == record.PullRequestClosed && recorded.State == record.PullRequestOpen:
		return e.closed(ctx, tx, intake.PullRequestClosed{Repo: recorded.Repo, Number: recorded.Number, HeadSHA: fact.HeadSHA, UpdatedAt: fact.UpdatedAt, ClosedAt: fact.ClosedAt})
	case fact.State == record.PullRequestOpen && recorded.State == record.PullRequestClosed:
		return e.pullRequestOpened(ctx, tx, intake.PullRequestOpened{Repo: recorded.Repo, Number: recorded.Number, Branch: fact.Branch, Base: fact.Base,
			HeadSHA: fact.HeadSHA, URL: fact.URL, UpdatedAt: fact.UpdatedAt, Reopened: true, Draft: &fact.Draft})
	case fact.State == record.PullRequestOpen && recorded.State == record.PullRequestOpen && fact.HeadSHA != recorded.HeadSHA:
		return e.pullRequestSynchronized(ctx, tx, intake.PullRequestSynchronized{Repo: recorded.Repo, Number: recorded.Number, Branch: fact.Branch,
			Base: fact.Base, HeadSHA: fact.HeadSHA, UpdatedAt: fact.UpdatedAt, Draft: &fact.Draft})
	case fact.State == record.PullRequestOpen && recorded.State == record.PullRequestOpen:
		_, err := e.recordDraft(ctx, tx, recorded.Repo, recorded.Number, fact.Draft, fact.UpdatedAt, &recorded)
		return intake.Result{}, err
	}
	return intake.Result{}, nil
}

// mergedNotOwn is the merge of pr, a pull request that is not the issue's own (merged): another
// pull request on the task's branch, or a pull request the issue links that is not the task's own,
// in any repository (dispatch://INFRA-5910 decisions 5 and 9). Its issue is the issue column of its
// row (record.PullRequest.Issue), never a plan task's, and the merge moves no phase of its own. The
// architect is told (`pr-merged`). In reviewing, the round is asked again (reaskRound, on s, the
// scope pr's facts are read on), so the merge ends the review of that pull request alone. The links
// that hold the issue's merge lose one where pr is linked (setHolds), so the wait of that merge is
// judged again (judgeMergeWait), at pr's merge. It opens no production check while the issue is in
// the workflow (dispatch://INFRA-5910 D6): the move into verifying that the judge makes writes the
// merge of the set GitHub made last as the issue's merge snapshot (keepMergeOfRun,
// newestMergeOfRun), pr's or another's, whatever order the daemon heard them in, and the read in
// verifying opens the check of each merge of the run, pr's among them (openCheckAtRead,
// openChecksInVerifying). Where the issue waits in verifying already, the judge writes pr's merge
// as the snapshot where GitHub made it after the snapshot's, and the issue enters verifying again
// at it (judgeVerifyingSet); either way pr's check opens at a later read in verifying or at the
// leave, beside the checks that stand. A pull request that is neither linked nor on a branch held
// by the issue is none of its set, and its merge tells nobody.
func (e *Engine) mergedNotOwn(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, prior record.PullRequest) error {
	issue := s.issue
	if !pr.Linked && !s.plan.HoldsBranch(issue, pr.Repo, pr.Branch) {
		return nil
	}
	name := prName(pr.Repo, pr.Number)
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-merged", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("pull request %s merged while %s was in %s; it is not a task's own pull request", name, issue.Key, issue.Phase)}); err != nil {
		return err
	}
	if err := e.reaskRound(ctx, tx, s, pr, prior, byMerge); err != nil {
		return err
	}
	_, err := e.judgeMergeWait(ctx, tx, issue.Key, pr, fmt.Sprintf("pull request %s merged", name))
	return err
}

// heldLink is a link of an issue that holds the issue's close (setHolds): the link, and the row the
// record holds of the pull request it names, nil where its read is still owed or it is held refused
// as unserved or unreadable.
type heldLink struct {
	link record.PullRequestLink
	row  *record.PullRequest
}

// hold is why h holds the close, in the record's words (record.PullRequestHold): refused as
// unserved or unreadable, its read still owed (no row), or open.
func (h heldLink) hold() record.PullRequestHold {
	switch {
	case h.link.Refused == record.LinkRefusedUnserved:
		return record.PullRequestHoldUnserved
	case h.link.Refused == record.LinkRefusedUnreadable:
		return record.PullRequestHoldUnreadable
	case h.row == nil:
		return record.PullRequestHoldUnread
	}
	return record.PullRequestHoldOpen
}

// held is h as the close's predicate reads it (record.CloseFacts.PullRequests): the repository and
// number its link names, and why it holds the close.
func (h heldLink) held() record.HeldPullRequest {
	return record.HeldPullRequest{Repo: h.link.Repo, Number: h.link.Number, Hold: h.hold()}
}

// why is the clause the notice that tells a held link (tellHolds) names it with: why the link holds
// the close, and the way out of that hold (decision 10): remove its link, or have it merged, or, for
// a link held refused, give Legion what it lacks there.
func (h heldLink) why() string {
	switch h.hold() {
	case record.PullRequestHoldUnserved:
		return fmt.Sprintf("Legion does not serve %s, so it cannot read the pull request or see it merge. Remove its link, or install on %s the App that is missing there.",
			h.link.Repo, h.link.Repo)
	case record.PullRequestHoldUnreadable:
		return "GitHub does not show it to Legion, so Legion cannot see it merge. Remove its link, or make the pull request readable to Legion's Apps."
	case record.PullRequestHoldUnread:
		return "Legion has not read it from GitHub yet. Remove its link, or have it merged."
	}
	return "it is open. Remove its link, or have it merged."
}

// named is how a text names h, a link that holds the issue's close, beside the pull requests it
// names: a step's text, whose step does not work it (pullRequestPart), and the notice that hands
// the architect its acceptance, which names no head of it (acceptancePart): as owner/name#number,
// linked on the issue, with that it holds the close, and why. The way out of the hold is the
// architect's notice's (why).
func (h heldLink) named() string {
	var holds string
	switch h.hold() {
	case record.PullRequestHoldUnserved:
		holds = fmt.Sprintf("it holds the issue's close, since Legion does not serve %s", h.link.Repo)
	case record.PullRequestHoldUnreadable:
		holds = "it holds the issue's close, since GitHub does not show it to Legion"
	case record.PullRequestHoldUnread:
		holds = "it holds the issue's close, since Legion has not read it from GitHub yet"
	default:
		holds = "it holds the issue's close while it is open"
	}
	return fmt.Sprintf("%s (linked on the issue; %s)", prName(h.link.Repo, h.link.Number), holds)
}

// runNamesPullRequest says whether named, the pull requests the runs of an owner's plan name
// (record.Store.PlanRunPullRequests), holds pull request number of repo, same saying whether two
// names are one repository.
func runNamesPullRequest(named []record.RunPullRequest, same func(a, b string) bool, repo string, number int) bool {
	return slices.ContainsFunc(named, func(pr record.RunPullRequest) bool {
		return pr.Number == number && same(pr.Repo, repo)
	})
}

// mergeLinkSet is the linked work an issue's merge can act on. A run can name a link explicitly,
// or the only task that merges can use an unnamed link when it has no implementation step or
// own pull request. The default workflow counts its links without an owner plan's selection.
type mergeLinkSet struct {
	named        []record.RunPullRequest
	planned      bool
	linkOnlyTask string
}

func (links mergeLinkSet) includes(repo string, number int, task string, same func(a, b string) bool) bool {
	return !links.planned || links.linkOnlyTask != "" && task == "" || runNamesPullRequest(links.named, same, repo, number)
}

// mergeLinksOf reads that set once. The plan, if supplied, is the issue's current plan.
func mergeLinksOf(ctx context.Context, store record.Store, tx pgx.Tx, issue string, plan *record.StoredPlan) (mergeLinkSet, error) {
	named, planned, err := store.PlanRunPullRequests(ctx, tx, issue)
	links := mergeLinkSet{named: named, planned: planned}
	if err != nil || !planned && plan == nil {
		return links, err
	}
	if plan == nil {
		plans, err := store.PlansOf(ctx, tx, []string{issue})
		if err != nil {
			return mergeLinkSet{}, err
		}
		plan = plans[issue]
	}
	merging := plan.MergingTasks()
	if len(merging) != 1 || plan.Implements(merging[0]) {
		return links, nil
	}
	task, _ := plan.TaskOf(merging[0])
	// The run's selection still excludes other unnamed links even if its row is missing.
	selected, _, err := store.LatestRunPullRequest(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceMerge})
	if err != nil || selected != nil {
		return links, err
	}
	own, err := store.MergePullRequestRow(ctx, tx, issue, task.Task)
	if err == nil && own == nil {
		links.linkOnlyTask = task.Task
	}
	return links, err
}

// setHolds reads the merge-relevant links that are open, unread, or refused.
func setHolds(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, issue string) ([]heldLink, error) {
	links, err := store.PullRequestLinksOf(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	if len(links) == 0 {
		return nil, nil
	}
	relevant, err := mergeLinksOf(ctx, store, tx, issue, nil)
	if err != nil {
		return nil, err
	}
	var holds []heldLink
	for _, link := range links {
		if !relevant.includes(link.Repo, link.Number, "", renames.Same) {
			continue
		}
		switch {
		case link.Refused.OutOfSet():
			continue
		case link.Refused.HoldsClose():
			holds = append(holds, heldLink{link: link})
			continue
		}
		row, err := linkedRow(ctx, store, renames, tx, link.Repo, link.Number)
		if err != nil {
			return nil, err
		}
		if row != nil && row.Task != "" && !relevant.includes(link.Repo, link.Number, row.Task, renames.Same) {
			continue
		}
		switch {
		case row == nil && link.ClearedRead:
		case row == nil || openLinkRowHoldsClose(issue, row.Issue, row.State):
			holds = append(holds, heldLink{link: link, row: row})
		}
	}
	return holds, nil
}

func openLinkRowHoldsClose(issue, rowIssue string, state record.PullRequestState) bool {
	return rowIssue == issue && state == record.PullRequestOpen
}

// OpenLinkedHolds reads the recorded-open part of setHolds for the controller's overdue merges.
// A missing or refused row names no pull request a merger can report.
func (e *Engine) OpenLinkedHolds(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]*record.LinkedPullRequestRow, error) {
	rows, err := record.LinkedPullRequestRows(ctx, tx, issues, e.cfg.RepositoryRenames)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	open := make(map[string][]*record.LinkedPullRequestRow)
	for i := range rows {
		pr := &rows[i]
		if openLinkRowHoldsClose(pr.LinkIssue, pr.Issue, pr.State) {
			open[pr.LinkIssue] = append(open[pr.LinkIssue], pr)
		}
	}
	return open, nil
}

// scopedPulls is the linked pull requests of an issue beside its own pull request (issuePullRequests):
// scoped are the open linked pull requests worked by the issue's roles, and holding are the links
// that hold the issue's close with no open row (unread, unserved or unreadable).
type scopedPulls struct {
	scoped  []record.PullRequest
	holding []heldLink
}

// issuePullRequests keeps drafts beside the task's own pull request: their open rows still hold
// the close and must stay visible in the task text, even though reviewRound does not judge them.
func (e *Engine) issuePullRequests(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) (scopedPulls, error) {
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return scopedPulls{}, err
	}
	var pulls scopedPulls
	for _, held := range holds {
		switch {
		case held.row != nil && own != nil && e.samePullRequest(*held.row, *own):
		case held.row != nil:
			pulls.scoped = append(pulls.scoped, *held.row)
		default:
			pulls.holding = append(pulls.holding, held)
		}
	}
	return pulls, nil
}

// tellHolds tells issue's architect of each link of holds, the links that hold its close (setHolds),
// that no notice named yet (record.PullRequestLink.ToldAt, dispatch://INFRA-5910 decision 10), in
// one `pr-holds-close` that names each such pull request as owner/name#number, why it holds the
// close and the way out of the hold (heldLink.why), and marks each link it named told, so no later
// pass names it again: the architect's explicit take of a merge in hand (takeMerge), the workflow
// core's tell_close_holds (TellCloseHolds), at a child's leave and at each boot, and the judge of
// the close in verifying (judgeCloseNoting) call it while the close waits, and the architect hears
// each link once. A new generation clears the marks (record.Store.ClearGeneration). Holds whose
// links were all named tell nothing.
func (e *Engine) tellHolds(ctx context.Context, tx pgx.Tx, issue record.Issue, holds []heldLink) error {
	var untold []heldLink
	for _, held := range holds {
		if held.link.ToldAt == nil {
			untold = append(untold, held)
		}
	}
	if len(untold) == 0 {
		return nil
	}
	var reason strings.Builder
	for at, held := range untold {
		if at > 0 {
			reason.WriteString(" ")
		}
		fmt.Fprintf(&reason, "%s holds the close of %s, which links it: %s", prName(held.link.Repo, held.link.Number), issue.Key, held.why())
	}
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-holds-close", Role: claim.RoleArchitect, Reason: reason.String()}); err != nil {
		return err
	}
	told := e.now()
	for _, held := range untold {
		if err := e.store.SetPullRequestLinkTold(ctx, tx, held.link.Repo, held.link.Number, &told); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, "workflow: the architect is told the pull requests that hold an issue's close", "issue", issue.Key, "holds", len(untold))
	return nil
}
