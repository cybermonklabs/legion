package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// readMerges is the turn's read of each merge, track and window blockers.WaitedOn names.
func (w *workflowRuntime) readMerges(ctx context.Context, stored []record.BlockerMerge, windows map[string]string, issues map[string]dispatch.Issue,
	observed []intake.IssueStatus,
) ([]record.BlockerMerge, []record.BlockerTrack, []record.BlockerWindowRead) {
	if len(stored) == 0 && len(windows) == 0 {
		return nil, nil, nil
	}
	ctx = githubrate.WithCaller(ctx, callerBlockerMergeReads)
	status := make(map[string]intake.IssueStatus, len(observed))
	for _, seen := range observed {
		status[seen.Key] = seen
	}
	var merges []record.BlockerMerge
	var tracks []record.BlockerTrack
	for _, held := range stored {
		seen, listed := status[held.Issue]
		if seen.Status == "done" && !held.Done || held.TrackOnly && (!listed || seen.Seq <= held.Seq) {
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
			if held.TrackOnly {
				continue
			}
			if outside, ok := w.readOutsideTheRecord(ctx, held); ok {
				merges = append(merges, outside)
			}
			continue
		}
		merges = append(merges, w.readMerge(ctx, held, issue))
	}
	var reads []record.BlockerWindowRead
	for _, key := range slices.Sorted(maps.Keys(windows)) {
		at := windows[key]
		if seen, listed := status[key]; listed {
			at = seen.Status
		}
		reads = append(reads, w.windowRead(ctx, key, at, issues[key])...)
	}
	return merges, tracks, reads
}

// windowReadLeavingDone is the read that decides the cuts on key, which leaves done for status.
func (w *workflowRuntime) windowReadLeavingDone(ctx context.Context, key, status string) []record.BlockerWindowRead {
	return w.windowRead(ctx, key, status, dispatch.Issue{})
}

// windowRead is windowReadLeavingDone from answer, Dispatch's answer of key where one was read.
// With the merge rule off it reads nothing: no merge ends a wait, so no cut is decided.
func (w *workflowRuntime) windowRead(ctx context.Context, key, status string, answer dispatch.Issue) []record.BlockerWindowRead {
	if !w.blockerMerge || status == "" || status == "done" {
		return nil
	}
	var cuts []record.BlockerCut
	var rows []record.DispatchIssueRow
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if cuts, err = w.records.BlockerCutsOn(ctx, tx, []string{key}); err != nil || len(cuts) == 0 {
			return err
		}
		rows, err = w.records.DispatchIssuesOf(ctx, tx, []string{key})
		return err
	}); err != nil {
		w.log.Warn("the daemon could not read the cuts on a blocker that left done; a later turn reads it", "issue", key, "error", err)
		return nil
	}
	if len(cuts) == 0 {
		return nil
	}
	from := cuts[0].Seq
	for _, cut := range cuts {
		from = min(from, cut.Seq)
	}
	// The plan the read judges the window by is the one each merge read takes: the record's for a
	// blocker the daemon records (record.BlockerMerge.Planned), Dispatch's for any other
	// (record.PlannedOf), each with its repository's other name under the deployment's renames
	// (blockers.WithPartners), as the merge rule reads a merge (blockers.WithMergeRule).
	var recorded []record.BlockerPullRequest
	var planned []record.PlannedMerge
	runs := false
	for _, row := range rows {
		if row.Key == key && row.Merge != nil && row.Merge.Recorded {
			runs, planned = true, row.Merge.Planned
			for _, pull := range row.Merge.PullRequests {
				recorded = append(recorded, record.BlockerPullRequest{Repo: pull.Repo, Number: pull.Number})
			}
		}
	}
	ctx = githubrate.WithCaller(ctx, callerBlockerMergeReads)
	issue := answer
	if issue.LastSeq == 0 {
		var err error
		if issue, err = w.dispatch.IssueRow(ctx, key); err != nil {
			w.log.Warn("the daemon could not read a blocker that left done; its cuts wait for a later read", "issue", key, "error", err)
			issue = dispatch.Issue{Key: key}
		}
	}
	if !runs {
		planned = record.PlannedOf(issue)
	}
	planned = blockers.WithPartners(planned, w.renames())
	return []record.BlockerWindowRead{w.readBlockerWindow(ctx, issue, recorded, planned, from)}
}

// readBlockerWindow reads issue's event log and the history of each candidate (blockers.WindowCandidates),
// to judge the window by planned, the blocker's planned merges (record.BlockerWindowRead.Planned).
func (w *workflowRuntime) readBlockerWindow(ctx context.Context, issue dispatch.Issue, recorded []record.BlockerPullRequest, planned []record.PlannedMerge,
	from int64) record.BlockerWindowRead {
	read := record.BlockerWindowRead{Blocker: issue.Key, CurrentSeq: issue.LastSeq, CurrentKnown: issue.PullRequestsKnown, Recorded: recorded, Planned: planned}
	if issue.LastSeq == 0 {
		return read
	}
	for _, pull := range issue.PullRequests {
		read.CurrentPulls = append(read.CurrentPulls, record.BlockerPullRequest{Repo: pull.Repo, Number: pull.Number})
	}
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	events, err := w.blockerEvents(bounded, issue.Key, 0)
	cancel()
	if err != nil {
		w.log.Warn("the daemon could not read the event log of a blocker that left done; its cuts wait for a later read", "issue", issue.Key, "error", err)
		return read
	}
	read.Events = events
	if !issue.PullRequestsKnown {
		read.Complete = true
		return read
	}
	for _, candidate := range blockers.WindowCandidates(events, read.CurrentPulls, recorded, from) {
		history, answered := w.readWindowPull(ctx, candidate)
		if !answered {
			return read
		}
		read.Pulls = append(read.Pulls, history)
	}
	read.Complete = true
	return read
}

// readWindowPull is candidate's history as GitHub answers it, and false where a later read may answer.
func (w *workflowRuntime) readWindowPull(ctx context.Context, candidate record.BlockerPullRequest) (record.BlockerPRHistory, bool) {
	history := record.BlockerPRHistory{Repo: candidate.Repo, Number: candidate.Number}
	refused := func(err error) (record.BlockerPRHistory, bool) {
		if errors.Is(err, appauth.ErrNotInstalled) || githubAnswered(err, http.StatusNotFound) {
			history.Unreadable = true
			return history, true
		}
		w.log.Warn("the daemon could not read a pull request of a blocker that left done; its cuts wait for a later read",
			"repository", candidate.Repo, "pullRequest", candidate.Number, "error", err)
		return history, false
	}
	repository, err := ghrepo.Parse("the repository of a blocker's pull request", candidate.Repo)
	if err != nil {
		history.Unreadable = true
		return history, true
	}
	client, _, err := w.servedClient(ctx, repository)
	if err != nil {
		return refused(err)
	}
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	var pull githubrest.PullRequest
	if err := client.Get(bounded, fmt.Sprintf("/pulls/%d", candidate.Number), &pull); err != nil {
		return refused(err)
	}
	if history.Events, err = blockerPages[record.BlockerPREvent](bounded, client, fmt.Sprintf("/issues/%d/events?per_page=100", candidate.Number)); err != nil {
		return refused(err)
	}
	history.CreatedAt, history.Base, history.Branch, history.HeadRepo = pull.CreatedAt.UTC(), pull.Base.Ref, pull.Head.Ref, pull.HeadRepository()
	if !pull.IsMerged() {
		return history, true
	}
	if pull.MergedAt != nil {
		history.MergedAt = pull.MergedAt.UTC()
	}
	base := pull.BaseRepository()
	if base == "" {
		base = candidate.Repo
	}
	target, err := ghrepo.Parse("the repository a blocker's pull request merged into", base)
	if err != nil {
		history.Unreadable = true
		return history, true
	}
	named, err := w.defaultBranches.Named(bounded, target)
	if err != nil {
		return refused(err)
	}
	history.DefaultBranch = named.DefaultBranch
	return history, true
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
// runtime's clock. Its planned merges are those of the plan Dispatch serves of the issue, in the
// repository Dispatch resolves it to (record.PlannedOf), none known where it serves none. Its pull
// requests are every pull request Dispatch attributes to the issue and each pull request a link of
// the issue names, each once, by repository without case and number. Each is read from GitHub
// (readBlockerPullRequest)
// unless held already shows it merged with every value read, which no later read can change; its
// head branch counts among those values only where the plan is known, the one case it decides (a
// read an earlier release held names none). The issue's event log is read for its last reopen from
// done only where a pull request merged into its repository's default branch, which is the one case it decides.
//
// An answer that lists no pull requests of the issue (Known false) — a Dispatch release that
// serves none, or the zero Issue of a read that failed — holds the wait until the issue is done, so
// the read asks GitHub nothing more.
func (w *workflowRuntime) readMerge(ctx context.Context, held record.BlockerMerge, issue dispatch.Issue) record.BlockerMerge {
	merge := record.BlockerMerge{Issue: held.Issue, ReadAt: w.clockNow(), Seq: issue.LastSeq, Status: issue.Status, Planned: record.PlannedOf(issue)}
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
		if pull.State != record.PullRequestMerged || merge.Planned != nil && pull.Branch == "" || pull.Base == "" || pull.DefaultBranch == "" || pull.MergedAt.IsZero() {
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
	events, err := w.blockerEvents(ctx, held.Issue, after)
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
// implement App on the repository GitHub serves it under): its state, the branch it merges from and
// the repository that branch lives in (head.repo.full_name), the branch it merges into, its merge
// time, and the default branch of the repository it merges into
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
	read.Branch, read.HeadRepo, read.Base = pull.Head.Ref, pull.HeadRepository(), pull.Base.Ref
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

// blockerReadPages bounds the pages one read of a blocker's history takes, from Dispatch's event
// log (a page holds at most 200 events) and from GitHub's events of a pull request (100 to a page)
// alike, beside the time bound of issueRead. A longer history is no read: the wait, or the cuts,
// that read decides holds for a later read rather than reading without end.
const blockerReadPages = 20

// blockerEvents is the event log of key after sequence after, oldest first, as
// dispatch.Client.EventsAfter reads it, a page at a time, up to blockerReadPages pages.
func (w *workflowRuntime) blockerEvents(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	var events []json.RawMessage
	for range blockerReadPages {
		page, err := w.dispatch.EventsPage(ctx, key, after)
		if err != nil {
			return nil, err
		}
		events = append(events, page.Events...)
		if !page.More {
			return events, nil
		}
		after = page.Last
	}
	return nil, fmt.Errorf("the event log of %s after sequence %d is longer than %d pages", key, after, blockerReadPages)
}

// blockerPages is every item of the list GitHub answers at path, as githubrest.GetPages reads it,
// up to blockerReadPages GETs, a redirect's GET among them.
func blockerPages[T any](ctx context.Context, client githubrest.Client, path string) ([]T, error) {
	var items []T
	target := path
	for range blockerReadPages {
		page, err := githubrest.GetPage[T](ctx, client, target)
		if err != nil {
			return nil, err
		}
		if page.Redirect != "" {
			target = page.Redirect
			continue
		}
		items = append(items, page.Items...)
		if target = page.Next; target == "" {
			return items, nil
		}
	}
	return nil, fmt.Errorf("GET %s: more than %d pages", path, blockerReadPages)
}
