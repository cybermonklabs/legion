package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// readMerges is the turn's read of each blocker among stored, the merges blockers.WaitedOn names,
// each with what the store holds of it: of a blocker the daemon does not record, whether it has
// merged its work (readMerge), a done one among them where a started issue lists it with nothing
// that says whether it merged; of one it records (record.BlockerMerge.Recorded), its history and
// the pull requests Dispatch attributes to it (readTrack), and from GitHub each pull request of it
// the record holds no row of (readOutsideTheRecord). A blocker the turn first sees done is not
// read: done finishes it, and if a started issue lists it, the next turn reads it as a done one
// (record.BlockerMerge.Done). Each is read from Dispatch's answer of
// it: the turn's own single read where it made one (issues), else one read of the issue the turn
// saw in the project's listing, which names no pull request. A blocker the turn neither read singly
// nor saw listed is one Dispatch does not serve now, or one whose listing failed, and is read as the
// zero Issue, with no request: that holds the wait, as every failed read does. The mirror handler
// writes what it returns (blockers.Mirror).
func (w *workflowRuntime) readMerges(ctx context.Context, stored []record.BlockerMerge, issues map[string]dispatch.Issue,
	observed []intake.IssueStatus,
) ([]record.BlockerMerge, []record.BlockerTrack) {
	if len(stored) == 0 {
		return nil, nil
	}
	ctx = githubrate.WithCaller(ctx, callerBlockerMergeReads)
	status := make(map[string]string, len(observed))
	for _, seen := range observed {
		status[seen.Key] = seen.Status
	}
	var merges []record.BlockerMerge
	var tracks []record.BlockerTrack
	for _, held := range stored {
		seen, listed := status[held.Issue]
		if seen == "done" && !held.Done {
			continue
		}
		issue, read := issues[held.Issue]
		if !read && listed {
			var err error
			if issue, err = w.dispatch.IssueRow(ctx, held.Issue); err != nil {
				w.log.Warn("the controller tick's read of a blocker's pull requests failed; it holds its waits until the next read", "issue", held.Issue, "error", err)
			}
		}
		if held.Recorded {
			if track, ok := w.readTrack(ctx, held, issue); ok {
				tracks = append(tracks, track)
			}
			if outside, ok := w.readOutsideTheRecord(ctx, held); ok {
				merges = append(merges, outside)
			}
			continue
		}
		merges = append(merges, w.readMerge(ctx, held, issue))
	}
	return merges, tracks
}

// readOutsideTheRecord is the turn's read from GitHub of each pull request of held, a blocker the
// daemon records, that its record holds no row of (record.BlockerPullRequest.Read): one Dispatch
// attributes to the issue, or one a link names whose own read has not landed. No event of the
// daemon's keeps such a pull request current, so the turn reads it while an issue waits on the
// blocker, and its read is what says which branch a merge of it went into (blockers.workMerged).
// The read answers the merge read the store keeps of the blocker, which holds those pull requests
// alone: the record answers for every other. A blocker with none is no read.
func (w *workflowRuntime) readOutsideTheRecord(ctx context.Context, held record.BlockerMerge) (record.BlockerMerge, bool) {
	merge := record.BlockerMerge{Issue: held.Issue, ReadAt: w.clockNow(), Known: true, HistoryKnown: true}
	for _, pull := range held.PullRequests {
		if !pull.Read && pull.State != "" {
			continue
		}
		if pull.State == record.PullRequestMerged && pull.Base != "" && pull.DefaultBranch != "" && !pull.MergedAt.IsZero() {
			pull.Read = false
			merge.PullRequests = append(merge.PullRequests, pull)
		} else {
			merge.PullRequests = append(merge.PullRequests, w.readBlockerPullRequest(ctx, held, record.BlockerPullRequest{Repo: pull.Repo, Number: pull.Number}))
		}
	}
	return merge, len(merge.PullRequests) > 0
}

// readTrack is the turn's read of the history and the attributed pull requests of key, a blocker
// the daemon records, from issue, Dispatch's answer of it, and its event log (intake.BlockerReopenedAt).
// An answer that is no read of the issue gives nothing; one that lists no pull requests leaves the
// attribution unknown, and an event log that cannot be read the history. Every pull request the
// answer lists is taken, so one still open beside a merged one holds the wait. The state Dispatch
// names rides with each: it is all the daemon knows of one its record holds no row of until the
// turn reads that pull request from GitHub (readOutsideTheRecord).
func (w *workflowRuntime) readTrack(ctx context.Context, held record.BlockerMerge, issue dispatch.Issue) (record.BlockerTrack, bool) {
	key := held.Issue
	if issue.LastSeq == 0 {
		return record.BlockerTrack{}, false
	}
	track := record.BlockerTrack{Issue: key, Seq: issue.LastSeq, Status: issue.Status, AttributionKnown: issue.PullRequestsKnown}
	if issue.PullRequestsKnown {
		track.Attributed = make([]record.BlockerPullRequest, 0, len(issue.PullRequests))
		for _, pull := range issue.PullRequests {
			track.Attributed = append(track.Attributed, record.BlockerPullRequest{Repo: pull.Repo, Number: pull.Number, State: record.PullRequestState(pull.State)})
		}
	}
	var err error
	track.ReopenedAt, err = w.readBlockerHistory(ctx, held, issue)
	if err != nil {
		w.log.Warn("the controller tick could not read when a blocker it records was last reopened; it holds its waits until the next read", "issue", key, "error", err)
		track.ReopenedAt = time.Time{}
		return track, true
	}
	track.HistoryKnown = true
	return track, true
}

// readMerge is the turn's read of one blocker's merge from issue, Dispatch's answer of it, at the
// runtime's clock. Its pull requests are every pull request Dispatch attributes to the issue and
// each pull request a link of the issue names, each once, by repository without case and number.
// Each is read from GitHub (readBlockerPullRequest) unless held already shows it merged with every
// value read, which no later read can change. The issue's event log is read for its last reopen
// from done only where a pull request merged into its repository's default branch, which is the
// one case it decides.
//
// An answer that lists no pull requests of the issue (Known false) — a Dispatch release that
// serves none, or the zero Issue of a read that failed — holds the wait until the issue is done, so
// the read asks GitHub nothing more.
func (w *workflowRuntime) readMerge(ctx context.Context, held record.BlockerMerge, issue dispatch.Issue) record.BlockerMerge {
	merge := record.BlockerMerge{Issue: held.Issue, ReadAt: w.clockNow(), Seq: issue.LastSeq, Status: issue.Status}
	if merge.Known = issue.PullRequestsKnown && issue.LinksKnown; !merge.Known {
		return merge
	}
	var candidates []record.BlockerPullRequest
	add := func(repo string, number int) {
		for _, candidate := range candidates {
			if candidate.Number == number && strings.EqualFold(candidate.Repo, repo) {
				return
			}
		}
		candidates = append(candidates, record.BlockerPullRequest{Repo: repo, Number: number})
	}
	for _, pull := range issue.PullRequests {
		add(pull.Repo, pull.Number)
	}
	for _, link := range issue.Links {
		if repo, number, ok := pullRequestOfLink(link.URL); ok {
			add(repo, number)
		}
	}
	defaultMerged := false
	for _, candidate := range candidates {
		pull := heldPullRequest(held, candidate)
		if pull.State != record.PullRequestMerged || pull.Base == "" || pull.DefaultBranch == "" || pull.MergedAt.IsZero() {
			pull = w.readBlockerPullRequest(ctx, held, candidate)
		}
		merge.PullRequests = append(merge.PullRequests, pull)
		defaultMerged = defaultMerged || pull.State == record.PullRequestMerged && pull.Base != "" && pull.Base == pull.DefaultBranch
	}
	if !defaultMerged {
		return merge
	}
	var err error
	merge.ReopenedAt, err = w.readBlockerHistory(ctx, held, issue)
	if err != nil {
		w.log.Warn("the controller tick could not read when a merged blocker was last reopened; it holds its waits until the next read", "issue", held.Issue, "error", err)
		return merge
	}
	merge.HistoryKnown = true
	return merge
}

// readBlockerHistory resumes after the last complete observation. Without one, it needs the whole
// log because a missing reopen would make an older merge appear current.
func (w *workflowRuntime) readBlockerHistory(ctx context.Context, held record.BlockerMerge, issue dispatch.Issue) (time.Time, error) {
	if held.HistoryKnown && issue.LastSeq > 0 && held.Seq == issue.LastSeq {
		return held.ReopenedAt, nil
	}
	var after int64
	var status string
	var reopened time.Time
	if held.HistoryKnown && held.Status != "" && held.Seq > 0 && held.Seq < issue.LastSeq {
		after, status, reopened = held.Seq, held.Status, held.ReopenedAt
	}
	events, err := w.dispatch.EventsAfter(ctx, held.Issue, after)
	if err != nil {
		return time.Time{}, err
	}
	return intake.BlockerReopenedSince(events, issue.LastSeq, issue.Status, status, reopened)
}

// heldPullRequest is held's read of candidate, the same pull request by repository without case
// and number, or candidate alone where held holds none.
func heldPullRequest(held record.BlockerMerge, candidate record.BlockerPullRequest) record.BlockerPullRequest {
	for _, pull := range held.PullRequests {
		if pull.Number == candidate.Number && strings.EqualFold(pull.Repo, candidate.Repo) {
			return pull
		}
	}
	return candidate
}

// readBlockerPullRequest is candidate as GitHub answers it now (GET /pulls/{number}, as the
// implement App on the repository GitHub serves it under): its state, the branch it merges into,
// its merge time, and the default branch of the repository it merges into
// (defaultBranches.Named), or, where that read fails, the default branch held last read for that
// repository, which keeps the read across the daemon's restarts. A read GitHub does not answer
// leaves the state unread, which holds the wait (record.BlockerPullRequest).
func (w *workflowRuntime) readBlockerPullRequest(ctx context.Context, held record.BlockerMerge, candidate record.BlockerPullRequest) record.BlockerPullRequest {
	pull, err := w.blockerPullRequestOnGitHub(ctx, candidate)
	if err != nil {
		w.log.Warn("the controller tick could not read a blocker's pull request; it holds its waits until the next read",
			"issue", held.Issue, "repository", candidate.Repo, "pullRequest", candidate.Number, "error", err)
		return candidate
	}
	read := candidate
	read.Base = pull.Base.Ref
	switch {
	case pull.IsMerged():
		read.State = record.PullRequestMerged
		if pull.MergedAt != nil {
			read.MergedAt = pull.MergedAt.UTC()
		}
	case pull.State == "open":
		read.State = record.PullRequestOpen
	default:
		read.State = record.PullRequestClosed
	}
	base := pull.BaseRepository()
	if base == "" {
		base = candidate.Repo
	}
	if repository, err := ghrepo.Parse("the repository a blocker's pull request merges into", base); err == nil {
		if named, err := w.defaultBranches.Named(ctx, repository); err == nil {
			read.DefaultBranch = named.DefaultBranch
			return read
		}
	}
	for _, pull := range held.PullRequests {
		if pull.DefaultBranch != "" && strings.EqualFold(pull.Repo, candidate.Repo) {
			read.DefaultBranch = pull.DefaultBranch
			break
		}
	}
	return read
}

// blockerPullRequestOnGitHub reads candidate from GitHub in its own repository, bounded by
// issueRead.
func (w *workflowRuntime) blockerPullRequestOnGitHub(ctx context.Context, candidate record.BlockerPullRequest) (githubrest.PullRequest, error) {
	repository, err := ghrepo.Parse("the repository of a blocker's pull request", candidate.Repo)
	if err != nil {
		return githubrest.PullRequest{}, err
	}
	github, _, err := w.servedClient(ctx, repository)
	if err != nil {
		return githubrest.PullRequest{}, err
	}
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	var pull githubrest.PullRequest
	if err := github.Get(bounded, fmt.Sprintf("/pulls/%d", candidate.Number), &pull); err != nil {
		return githubrest.PullRequest{}, err
	}
	return pull, nil
}
