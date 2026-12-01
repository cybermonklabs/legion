package daemon

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// The bounds of the merge read: one bounded pass of GETs, resumed where it stopped.
const (
	// mergeReadPassGETs is the GET attempts one pass spends: a page, a deferred redirect's GET and
	// a retry each spend one.
	mergeReadPassGETs = 8
	// mergeReadSlotWait is when a read that found the database-wide slot held tries again. The wait
	// spends no GET and no attempt.
	mergeReadSlotWait = time.Second
	// mergeReadStageBound is each request's deadline, the Dispatch client's own bound.
	mergeReadStageBound = 10 * time.Second
	// mergeReadAttempts is how many times a stage is tried: a third failure stays unread, with no
	// automatic fourth attempt (record.MergeReadMaxFailures).
	mergeReadAttempts = record.MergeReadMaxFailures
)

// mergeReadRetryWaits are the waits before a failed stage's second and third attempts.
var mergeReadRetryWaits = [mergeReadAttempts - 1]time.Duration{time.Minute, 5 * time.Minute}

// The stages, states and sources of a merge read, as its progress stores them
// (record.MergeReadProgress): the record's own spellings.
const (
	mergeStageLinks      = record.MergeReadStageLinks
	mergeStageResults    = record.MergeReadStageResults
	mergeStageBases      = record.MergeReadStageBases
	mergeStageCandidates = record.MergeReadStageCandidates
	mergeStageMetadata   = record.MergeReadStageMetadata

	mergeStateUnread  = record.MergeReadStateUnread
	mergeStateStopped = record.MergeReadStateStopped

	mergeSourceLink       = record.MergeReadSourceLink
	mergeSourceCleared    = record.MergeReadSourceCleared
	mergeSourceRetained   = record.MergeReadSourceRetained
	mergeSourceProduction = record.MergeReadSourceProduction
	mergeSourceResults    = record.MergeReadSourceResults
)

// mergeRequest is the one GET a merge read's turn makes: its stage, and what it reads. Base and
// Candidate index the progress's bases and candidates.
type mergeRequest struct {
	stage     string
	base      int
	candidate int
}

// mergeReadAnswer is what one GET answered: the issue's links and the repository Dispatch resolves
// the issue to, its results, a page of pull requests a commit is in, or one pull request.
type mergeReadAnswer struct {
	links    []dispatch.IssueLink
	resolved string
	results  dispatch.IssueResults
	page     githubrest.Page[mergeCommitPull]
	pull     githubPullRequest
}

// mergeCommitPull is one pull request GitHub lists for a commit (GET
// /repos/{repo}/commits/{sha}/pulls): its number is all the read takes.
type mergeCommitPull struct {
	Number int `json:"number"`
}

// mergeReader makes a merge read's requests: of Dispatch, the issue and its results, and of
// GitHub, through a client of each repository the read names. The operator's census
// (`legion merge-history-report --read-candidates`) reads through it.
type mergeReader struct {
	dispatch dispatch.Client
	github   func(ctx context.Context, repository ghrepo.Repository) (githubrest.Client, error)
}

// mergeReadFailed is progress after a failed attempt of its stage: the failure counted and its
// cause kept as the daemon stores a far side's error, the third failure stopping the read, and
// else the next attempt due a minute and then five minutes on, or later where GitHub's rate limit
// asks. An uncertain attempt, one reserved and never answered, is counted apart too. A failed
// refresh of a read that ended (unread or stopped) keeps it as it ended, its failures as they
// were and the refresh still asked, which the read's next look sends again.
func mergeReadFailed(progress record.MergeReadProgress, cause error, now time.Time, uncertain bool) record.MergeReadProgress {
	progress.Reserved = false
	if uncertain {
		progress.Uncertain++
	}
	progress.Cause = storetext.FarSideError(cause.Error())
	if progress.State != "" {
		return progress
	}
	progress.Failures++
	if progress.Failures >= mergeReadAttempts {
		progress.State, progress.RetryAt = mergeStateStopped, time.Time{}
		return progress
	}
	retry := now.Add(mergeReadRetryWaits[progress.Failures-1])
	if after, _ := githubrest.RetryAfter(cause); now.Add(after).After(retry) {
		retry = now.Add(after)
	}
	progress.RetryAt = retry
	return progress
}

// nextMergeRequest is the request the read's next turn makes, or, where it needs none, whether the
// read is done and the merge that answered it (the zero Merge for a search that ended unanswered,
// which it marks unread in progress). It seeds progress with the candidates the record holds, so
// a clock moved to the issue since the last turn is read too.
//
// An issue whose evidence is ANSWERED takes no candidate read: its known merge answers it, after
// one ordinary read of its pull request where the merge lacks the base or the final head (stage
// metadata). Otherwise the stages run in order: the issue's links, its results, each merge
// commit's pull requests page by page, and each candidate. A read that is unread or stopped makes
// a request only for a links refresh.
func nextMergeRequest(issue string, recorded ghrepo.Repository, evidence record.MergeEvidence, progress *record.MergeReadProgress) (mergeRequest, record.Merge, bool) {
	if evidence.Class() == record.MergeHistoryAnswered {
		known := evidence.Merge
		if known.Head != "" && known.Base != "" || known.Number <= 0 {
			return mergeRequest{}, known, true
		}
		// The known merge's own pull request is the one candidate, kept as the row the merge was
		// known from: the production check where only it holds the merge, else the retained row.
		repo, source := known.Repo, mergeSourceRetained
		if repo == "" {
			repo = recorded.String()
		}
		if evidence.MergeOnlyCheck && !evidence.Snapshot && !evidence.MergedRow {
			source = mergeSourceProduction
		}
		addMergeCandidate(progress, repo, known.Number, source)
		progress.Stage = mergeStageMetadata
		for i, candidate := range progress.Candidates {
			if candidate.Number != known.Number || !strings.EqualFold(candidate.Repo, repo) {
				continue
			}
			if candidate.Answer != nil || progress.State == mergeStateStopped {
				return mergeRequest{}, mergeWithMetadata(known, progress), true
			}
			return mergeRequest{stage: mergeStageMetadata, candidate: i}, record.Merge{}, false
		}
		return mergeRequest{}, known, true
	}
	seedMergeCandidates(recorded, evidence, progress)
	if progress.State != "" {
		if progress.RefreshAsked() {
			return mergeRequest{stage: mergeStageLinks}, record.Merge{}, false
		}
		return mergeRequest{}, record.Merge{}, true
	}
	switch progress.Stage {
	case "", mergeStageLinks:
		progress.Stage = mergeStageLinks
		return mergeRequest{stage: mergeStageLinks}, record.Merge{}, false
	case mergeStageResults:
		return mergeRequest{stage: mergeStageResults}, record.Merge{}, false
	}
	for i, base := range progress.Bases {
		if !base.Done {
			progress.Stage = mergeStageBases
			return mergeRequest{stage: mergeStageBases, base: i}, record.Merge{}, false
		}
	}
	for i, candidate := range progress.Candidates {
		if candidate.Answer == nil {
			progress.Stage = mergeStageCandidates
			return mergeRequest{stage: mergeStageCandidates, candidate: i}, record.Merge{}, false
		}
	}
	if merge, ok := newestMerge(issue, *progress); ok {
		return mergeRequest{}, merge, true
	}
	// The search ended at its candidates: a later new link reads only what it adds.
	progress.State, progress.Stage, progress.Cursor, progress.Failures, progress.Cause, progress.RetryAt = mergeStateUnread, mergeStageCandidates, "", 0, "", time.Time{}
	return mergeRequest{}, record.Merge{}, true
}

// mergeWithMetadata is known, the merge an ANSWERED issue's record holds, with the fields its one
// metadata read answered where the record lacks them; it is known as it is where no read answered.
func mergeWithMetadata(known record.Merge, progress *record.MergeReadProgress) record.Merge {
	for _, candidate := range progress.Candidates {
		answer := candidate.Answer
		if answer == nil || candidate.Number != known.Number || !answer.Merged {
			continue
		}
		if known.Head == "" {
			known.Head = answer.Head
		}
		if known.Base == "" {
			known.Base = answer.Base
		}
		if known.SHA == "" {
			known.SHA = answer.SHA
		}
		if known.MergedAt.IsZero() {
			known.MergedAt = answer.MergedAt
		}
		if known.Repo == "" {
			known.Repo = candidate.Repo
		}
	}
	return known
}

// seedMergeCandidates adds to progress the candidates the record holds of the issue, each once:
// its cleared clocks, its retained pull request, and its production check's pull request, or that
// check's merge commit as a base where the check names pull request 0, which proves no merge. A
// row that names no repository is of the issue's own.
func seedMergeCandidates(recorded ghrepo.Repository, evidence record.MergeEvidence, progress *record.MergeReadProgress) {
	repoOf := func(repo string) string {
		if repo == "" {
			return recorded.String()
		}
		return repo
	}
	for _, clock := range evidence.Clocks {
		addMergeCandidate(progress, repoOf(clock.Repo), clock.Number, mergeSourceCleared)
	}
	if pr := evidence.PullRequest; pr != nil {
		addMergeCandidate(progress, repoOf(pr.Repo), pr.Number, mergeSourceRetained)
	}
	if check := evidence.Check; check != nil {
		if check.Number > 0 {
			addMergeCandidate(progress, repoOf(check.Repo), check.Number, mergeSourceProduction)
		} else if check.MergeSHA != "" {
			addMergeBase(progress, repoOf(check.Repo), check.MergeSHA, mergeSourceProduction)
		}
	}
}

// addMergeCandidate adds the pull request repo#number to progress's candidates unless it holds it
// already, by repository without case and number, and answers whether it added it.
func addMergeCandidate(progress *record.MergeReadProgress, repo string, number int, source string) bool {
	if number <= 0 || repo == "" {
		return false
	}
	for _, held := range progress.Candidates {
		if held.Number == number && strings.EqualFold(held.Repo, repo) {
			return false
		}
	}
	progress.Candidates = append(progress.Candidates, record.MergeReadCandidate{Repo: repo, Number: number, Source: source})
	return true
}

// addMergeBase adds the merge commit repo@sha to progress's bases unless it holds it already, by
// repository without case and commit.
func addMergeBase(progress *record.MergeReadProgress, repo, sha, source string) {
	if sha == "" || repo == "" {
		return
	}
	for _, held := range progress.Bases {
		if strings.EqualFold(held.SHA, sha) && strings.EqualFold(held.Repo, repo) {
			return
		}
	}
	progress.Bases = append(progress.Bases, record.MergeReadBase{Repo: repo, SHA: sha, Source: source})
}

// newestMerge is the merge of the newest merged candidate that may answer for issue
// (MergeReadAnswer.Names), by GitHub's merged_at and then the higher number, and whether one did.
func newestMerge(issue string, progress record.MergeReadProgress) (record.Merge, bool) {
	var newest record.Merge
	for _, candidate := range progress.Candidates {
		answer := candidate.Answer
		if answer == nil || !answer.Merged || !answer.Names {
			continue
		}
		merge := record.Merge{Number: candidate.Number, Head: answer.Head, SHA: answer.SHA, Base: answer.Base, Repo: candidate.Repo, MergedAt: answer.MergedAt}
		if !newest.Merged() || merge.MergedAt.After(newest.MergedAt) || merge.MergedAt.Equal(newest.MergedAt) && merge.Number > newest.Number {
			newest = merge
		}
	}
	return newest, newest.Merged()
}

// send makes request's one GET: Dispatch's read of the issue or of its results, one page of the
// pull requests GitHub lists for a merge commit (from its first page or the cursor progress saved,
// a deferred redirect included), or GitHub's read of one pull request.
func (m mergeReader) send(ctx context.Context, issue string, progress record.MergeReadProgress, request mergeRequest) (mergeReadAnswer, error) {
	switch request.stage {
	case mergeStageLinks:
		read, err := m.dispatch.GetIssue(ctx, issue)
		if err != nil {
			return mergeReadAnswer{}, fmt.Errorf("read the links of %s: %w", issue, err)
		}
		return mergeReadAnswer{links: read.Links, resolved: read.ResolvedRepo}, nil
	case mergeStageResults:
		results, err := m.dispatch.IssueResults(ctx, issue)
		if err != nil {
			return mergeReadAnswer{}, fmt.Errorf("read the results of %s: %w", issue, err)
		}
		return mergeReadAnswer{results: results}, nil
	case mergeStageBases:
		base := progress.Bases[request.base]
		repository, err := ghrepo.Parse("the merge commit's repository", base.Repo)
		if err != nil {
			return mergeReadAnswer{}, err
		}
		github, err := m.github(ctx, repository)
		if err != nil {
			return mergeReadAnswer{}, fmt.Errorf("mint the implement App token for %s: %w", repository.Owner(), err)
		}
		path := progress.Cursor
		if path == "" {
			path = "/commits/" + url.PathEscape(base.SHA) + "/pulls"
		}
		page, err := githubrest.GetPage[mergeCommitPull](ctx, github, path)
		if err != nil {
			return mergeReadAnswer{}, fmt.Errorf("read the pull requests of %s@%s: %w", base.Repo, base.SHA, err)
		}
		if page.Next != "" && page.Next == progress.Cursor || page.Redirect != "" && page.Redirect == progress.Cursor {
			return mergeReadAnswer{}, fmt.Errorf("read the pull requests of %s@%s: GitHub named the page it answered as the next one, %s", base.Repo, base.SHA, progress.Cursor)
		}
		return mergeReadAnswer{page: page}, nil
	default:
		// A candidate's read, or an ANSWERED issue's one read of its known merge's pull request
		// (stage metadata), which nextMergeRequest kept as a candidate too.
		candidate := progress.Candidates[request.candidate]
		repository, err := ghrepo.Parse("the pull request's repository", candidate.Repo)
		if err != nil {
			return mergeReadAnswer{}, err
		}
		github, err := m.github(ctx, repository)
		if err != nil {
			return mergeReadAnswer{}, fmt.Errorf("mint the implement App token for %s: %w", repository.Owner(), err)
		}
		var pull githubPullRequest
		if err := github.Get(ctx, fmt.Sprintf("/pulls/%d", candidate.Number), &pull); err != nil {
			return mergeReadAnswer{}, fmt.Errorf("read %s#%d: %w", candidate.Repo, candidate.Number, err)
		}
		return mergeReadAnswer{pull: pull}, nil
	}
}

// applyMergeAnswer is progress once request's GET answered with answer: the stage's answer kept and
// the read moved to what comes next. The links add each pull request they name in the issue's own
// repository as a candidate (linkOfIssue); the results add each merge commit a check is compared
// with as a base, and each merged pull request basis as a candidate; a page adds each pull request
// it lists and saves where the next page is; a pull request's read is that candidate's answer.
//
// A links read answers every refresh asked when its turn began (RefreshesRead): one asked while it
// runs stays asked. A links refresh of a read that ended (unread or stopped) is new input only
// where it adds a candidate, or where the stage that stopped was the links read itself, which it
// now answered. Then the read goes on at the stage it ended at, its failures counted from zero.
// Otherwise the read stays as it ended: unchanged links reset no failed stage and replay no
// completed read.
func applyMergeAnswer(issue string, recorded ghrepo.Repository, progress record.MergeReadProgress, request mergeRequest, answer mergeReadAnswer) record.MergeReadProgress {
	ended := progress.State != ""
	if !ended {
		progress.Failures, progress.Cause, progress.RetryAt = 0, "", time.Time{}
	}
	switch request.stage {
	case mergeStageLinks:
		progress.RefreshesRead = progress.Refreshes
		progress.Links = nil
		added := false
		for _, link := range answer.links {
			progress.Links = append(progress.Links, link.URL)
			if repo, number, ok := pullRequestOfLink(link.URL); ok && linkOfIssue(repo, recorded, answer.resolved) && addMergeCandidate(&progress, repo, number, mergeSourceLink) {
				added = true
			}
		}
		linksStage := progress.Stage == "" || progress.Stage == mergeStageLinks
		if ended && !added && !linksStage {
			return progress
		}
		if ended {
			progress.State, progress.Failures, progress.Cause, progress.RetryAt = "", 0, "", time.Time{}
		}
		if linksStage {
			progress.Stage = mergeStageResults
		}
	case mergeStageResults:
		for _, check := range answer.results.Checks {
			for _, basis := range check.ComparedWith {
				repo := basis.Repo
				if repo == "" {
					repo = recorded.String()
				}
				addMergeBase(&progress, repo, basis.MergeCommit, mergeSourceResults)
				if basis.Kind == dispatch.CheckBasisPullRequest && basis.Merged && basis.PullRequest != nil {
					addMergeCandidate(&progress, repo, *basis.PullRequest, mergeSourceResults)
				}
			}
		}
		progress.Stage = mergeStageBases
	case mergeStageBases:
		base := &progress.Bases[request.base]
		for _, pull := range answer.page.Items {
			addMergeCandidate(&progress, base.Repo, pull.Number, base.Source)
		}
		switch {
		case answer.page.Redirect != "":
			progress.Cursor = answer.page.Redirect
		case answer.page.Next != "":
			progress.Cursor = answer.page.Next
		default:
			base.Done, progress.Cursor = true, ""
		}
	case mergeStageMetadata:
		progress.Candidates[request.candidate].Answer = mergeAnswerOf(issue, answer.pull)
		progress.MetadataReads++
	default:
		progress.Candidates[request.candidate].Answer = mergeAnswerOf(issue, answer.pull)
	}
	return progress
}

// mergeAnswerOf is GitHub's read of one pull request as a candidate's answer: whether it merged,
// whether it may answer for issue, its final head, merge commit, base and merged_at. A pull
// request whose branch names another issue (claim.BranchIssue) never answers: one record held its
// number for both, and the other issue's merge starts nothing here. The read guesses no candidate
// from a branch's name: every candidate came from the issue's own rows, links or results.
func mergeAnswerOf(issue string, pull githubPullRequest) *record.MergeReadAnswer {
	names := true
	if key, ok := claim.BranchIssue(pull.Head.Ref); ok {
		names = strings.EqualFold(key, issue)
	}
	return &record.MergeReadAnswer{Merged: pull.Merged, Names: names, Head: pull.Head.SHA, SHA: pull.MergeCommitSHA, Base: pull.Base.Ref,
		MergedAt: pull.MergedAt.UTC()}
}

// pullRequestOfLink is the repository and number of the GitHub pull request link names
// (https://github.com/{owner}/{repo}/pull/{number}, any further path or fragment aside), and
// whether it names one.
func pullRequestOfLink(link string) (string, int, bool) {
	parsed, err := url.Parse(link)
	if err != nil || !strings.EqualFold(parsed.Hostname(), "github.com") {
		return "", 0, false
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "pull" {
		return "", 0, false
	}
	number, err := strconv.Atoi(parts[3])
	if err != nil || number <= 0 {
		return "", 0, false
	}
	repository, err := ghrepo.Parse("the link's repository", parts[0]+"/"+parts[1])
	if err != nil {
		return "", 0, false
	}
	return repository.String(), number, true
}

// linkOfIssue says whether a pull request a link on the issue names in repo may be the issue's
// merge: repo is the repository the record holds the issue on, or the one Dispatch resolves the
// issue to (resolved). Whoever can edit the issue's links can name any pull request, and one of
// another repository names no merge of this issue, so the read never asks GitHub for it.
func linkOfIssue(repo string, recorded ghrepo.Repository, resolved string) bool {
	return strings.EqualFold(repo, recorded.String()) || resolved != "" && strings.EqualFold(repo, resolved)
}
