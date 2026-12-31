package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var ErrLinkReadChanged = errors.New("Dispatch changed the issue's links during the read")

type linkReadConfirmation struct{}

// WithLinkReadConfirmation checks a changed link set against Dispatch while the write holds the
// link rows. If the read was stale, the transaction leaves the links with their current owner.
func WithLinkReadConfirmation(ctx context.Context, read func(context.Context, string) (intake.DispatchIssue, error)) context.Context {
	return context.WithValue(ctx, linkReadConfirmation{}, read)
}

func prName(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

func sameLink(link record.PullRequestLink) func(record.PullRequestLink) bool {
	return func(other record.PullRequestLink) bool {
		return other.Number == link.Number && strings.EqualFold(other.Repo, link.Repo)
	}
}

func (e *Engine) takeLinksAt(ctx context.Context, tx pgx.Tx, issue record.Issue, seq int64, links []intake.PullRequestLink) (bool, error) {
	claimed, err := e.store.ClaimLinksSeq(ctx, tx, issue.Key, seq)
	if err != nil || !claimed {
		return false, err
	}
	return e.takeLinks(ctx, tx, issue, seq, links)
}

// TakeReadLinks gives a recorded issue the links of a read of its Dispatch row when they differ from
// the issue's, whether or not the read moves the issue's record (R53): a level read moves no record on
// the native path, and a link that only a given-up event carried would otherwise be lost. A record
// that events have moved past the read keeps the links those events took. TakeRead, which takes the
// links of a read at the record's own sequence, claims the read's sequence the same way.
func (e *Engine) TakeReadLinks(ctx context.Context, tx pgx.Tx, read intake.DispatchIssue) error {
	if !read.LinksKnown || read.Seq <= 0 {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, read.Key)
	if err != nil || issue == nil || read.Seq < issue.LastDispatchSeq {
		return err
	}
	_, err = e.takeLinksAt(ctx, tx, *issue, read.Seq, read.Links)
	return err
}

func (e *Engine) takeLinks(ctx context.Context, tx pgx.Tx, issue record.Issue, seq int64, links []intake.PullRequestLink) (bool, error) {
	before, err := e.store.PullRequestLinksOf(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	given := e.issueLinks(issue, links)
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
	if len(removed) == 0 && len(added) == 0 {
		return false, nil
	}
	if err := e.store.ReplacePullRequestLinks(ctx, tx, issue.Key, given); err != nil {
		return false, err
	}
	if err := e.confirmLinkRead(ctx, issue, seq, given); err != nil {
		return false, err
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
	}
	for _, link := range added {
		if err := e.linkAdded(ctx, tx, issue, link); err != nil {
			return false, err
		}
	}
	return false, nil
}

func (e *Engine) issueLinks(issue record.Issue, links []intake.PullRequestLink) []record.PullRequestLink {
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
	return given
}

func (e *Engine) confirmLinkRead(ctx context.Context, issue record.Issue, seq int64, given []record.PullRequestLink) error {
	read, _ := ctx.Value(linkReadConfirmation{}).(func(context.Context, string) (intake.DispatchIssue, error))
	if read == nil || len(given) == 0 {
		return nil
	}
	current, err := read(ctx, issue.Key)
	if err != nil {
		return err
	}
	confirmed := e.issueLinks(issue, current.Links)
	if !current.LinksKnown || current.Key != issue.Key || current.Seq < seq || len(confirmed) != len(given) {
		return ErrLinkReadChanged
	}
	for _, link := range given {
		if !slices.ContainsFunc(confirmed, sameLink(link)) {
			return ErrLinkReadChanged
		}
	}
	return nil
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

func (e *Engine) linkAdded(ctx context.Context, tx pgx.Tx, issue record.Issue, link record.PullRequestLink) error {
	pr, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, link.Repo, link.Number)
	if err != nil || pr == nil {
		return err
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
	e.logOnCommit(ctx, "workflow: an issue links a pull request it left on another repository; it is read, so an end written on its row alone applies in full and a push made while it was left is followed",
		"issue", issue.Key, "pullRequest", prName(pr.Repo, pr.Number), "reopened", reopened)
	return nil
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
