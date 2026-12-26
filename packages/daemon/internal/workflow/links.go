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

func prName(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

func sameLink(link record.PullRequestLink) func(record.PullRequestLink) bool {
	return func(other record.PullRequestLink) bool {
		return other.Number == link.Number && strings.EqualFold(other.Repo, link.Repo)
	}
}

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

func (e *Engine) linkOf(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequestLink, error) {
	return ghrepo.Under(e.cfg.RepositoryRenames, repo, func(name string) (*record.PullRequestLink, error) {
		return e.store.PullRequestLinkOf(ctx, tx, name, number)
	})
}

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

func linkedRow(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	return ghrepo.Under(renames, repo, func(name string) (*record.PullRequest, error) {
		return store.PullRequestRowByNumber(ctx, tx, name, number)
	})
}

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
	wasLeft := issue.GitHubRepo != "" && !e.sameRepository(issue.GitHubRepo, pr.Repo)
	if !reopened && !(wasLeft && pr.State == record.PullRequestOpen) {
		return nil
	}
	if err := e.store.MarkPullRequestMergeStateUnread(ctx, tx, pr.Repo, pr.Number); err != nil {
		return err
	}
	e.ReadMergeStateOnCommit(ctx, pr.Repo, pr.Number)
	e.logOnCommit(ctx, "workflow: an issue links a pull request it left on another repository; it is read, so an end written on its row alone applies in full and a push made while it was left is followed",
		"issue", issue.Key, "pullRequest", prName(pr.Repo, pr.Number), "reopened", reopened)
	return nil
}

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

func (e *Engine) refuseLinkAsOf(ctx context.Context, tx pgx.Tx, issue record.Issue, link record.PullRequestLink, other string) error {
	if err := e.refuseLink(ctx, tx, issue, link, record.LinkRefusedOtherIssue, other); err != nil {
		return err
	}
	_, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its link of %s is refused as %s's", prName(link.Repo, link.Number), other))
	return err
}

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

func (e *Engine) forkHead(head, base string) bool { return head == "" || !e.sameRepository(head, base) }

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
	spelled := fact.Repo
	if fact.HeadRepo != "" && strings.EqualFold(fact.HeadRepo, fact.Repo) {
		spelled = fact.HeadRepo
	}
	rowRepo := spelled
	if recorded != nil {
		rowRepo = recorded.Repo
	} else if own := e.issueNameOf(*issue, spelled); own != "" {
		rowRepo = own
	}
	if err := e.store.ObserveLinkedPullRequestIdentity(ctx, tx, issue.Key, rowRepo, fact.Number, fact.GitHubID); err != nil {
		return intake.Result{}, err
	}
	if !strings.EqualFold(link.Repo, rowRepo) {
		if err := e.store.ObserveLinkedPullRequestIdentity(ctx, tx, issue.Key, link.Repo, fact.Number, fact.GitHubID); err != nil {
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

func (e *Engine) ownOfRow(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) (own, atMerge bool, err error) {
	s, err := pullRequestScope(ctx, e.store, tx, issue, pr)
	if err != nil || !s.walk.Merges {
		return false, false, err
	}
	own, err = e.ownOfTask(ctx, tx, s, pr)
	return own, own && s.awaitsMerge(), err
}

func (e *Engine) linkReadOf(ctx context.Context, tx pgx.Tx, fact intake.PullRequestLinkReadDone, recorded record.PullRequest) (intake.Result, error) {
	switch {
	case fact.State == record.PullRequestMerged && recorded.State != record.PullRequestMerged:
		return e.merged(ctx, tx, intake.PullRequestMerged{Repo: recorded.Repo, Number: recorded.Number, GitHubID: fact.GitHubID, Base: fact.Base,
			MergeSHA: fact.MergeSHA, HeadSHA: fact.HeadSHA, MergedAt: fact.MergedAt})
	case fact.State == record.PullRequestClosed && recorded.State == record.PullRequestOpen:
		return e.closed(ctx, tx, intake.PullRequestClosed{Repo: recorded.Repo, Number: recorded.Number, HeadSHA: fact.HeadSHA, UpdatedAt: fact.UpdatedAt, ClosedAt: fact.ClosedAt})
	case fact.State == record.PullRequestOpen && recorded.State == record.PullRequestClosed:
		return e.pullRequestOpened(ctx, tx, intake.PullRequestOpened{Repo: recorded.Repo, Number: recorded.Number, Branch: fact.Branch, Base: fact.Base,
			HeadSHA: fact.HeadSHA, URL: fact.URL, UpdatedAt: fact.UpdatedAt, Reopened: true, Draft: &fact.Draft})
	case fact.State == record.PullRequestOpen && recorded.State == record.PullRequestOpen && fact.HeadSHA != recorded.HeadSHA:
		return e.pullRequestSynchronized(ctx, tx, intake.PullRequestSynchronized{Repo: recorded.Repo, Number: recorded.Number, Branch: fact.Branch,
			Base: fact.Base, HeadSHA: fact.HeadSHA, UpdatedAt: fact.UpdatedAt, Draft: &fact.Draft}, false)
	case fact.State == record.PullRequestOpen && recorded.State == record.PullRequestOpen:
		_, err := e.recordDraft(ctx, tx, recorded.Repo, recorded.Number, fact.Draft, fact.UpdatedAt, &recorded)
		return intake.Result{}, err
	}
	return intake.Result{}, nil
}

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

type heldLink struct {
	link record.PullRequestLink
	row  *record.PullRequest
}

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

func (h heldLink) held() record.HeldPullRequest {
	return record.HeldPullRequest{Repo: h.link.Repo, Number: h.link.Number, Hold: h.hold()}
}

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

func setHolds(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, issue string) ([]heldLink, error) {
	links, err := store.PullRequestLinksOf(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	var holds []heldLink
	for _, link := range links {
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

type scopedPulls struct {
	scoped  []record.PullRequest
	holding []heldLink
}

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
