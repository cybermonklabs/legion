package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The bounds of the merge read: one bounded pass of GETs, resumed where it stopped.
const (
	// MergeReadPassGETs is the GET attempts one pass spends, across every pending merge read of a
	// daemon (mergeReadPassCount) and in the census: a page, a deferred redirect's GET and a retry
	// each spend one. A count is one attempt, saved before it is sent: a links read against a
	// Dispatch that does not serve the issue row read sends up to three GETs for that one attempt
	// (dispatch.Client.IssueRow's fallback reads). The census's report divides its GETs by it for
	// the lower bound of the passes they took (ceil(gets/MergeReadPassGETs)).
	MergeReadPassGETs = 8
	mergeReadPass     = time.Minute
	mergeReadTurnGap  = time.Second
	// MergeReadSlotWait is when a read that found the database-wide slot held tries again. The wait
	// spends no GET and no attempt.
	MergeReadSlotWait   = time.Second
	mergeReadStageBound = 10 * time.Second
	mergeReadAttempts   = record.MergeReadMaxFailures
	mergeReadParked     = 24 * time.Hour
)

var mergeReadRetryWaits = [mergeReadAttempts - 1]time.Duration{time.Minute, 5 * time.Minute}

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

type mergeReadPassCount struct {
	mu    sync.Mutex
	start time.Time
	spent int
}

func (p *mergeReadPassCount) take(now time.Time) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.start.IsZero() || !now.Before(p.start.Add(mergeReadPass)) {
		p.start, p.spent = now, 0
	}
	if p.spent >= MergeReadPassGETs {
		return p.start.Add(mergeReadPass), false
	}
	p.spent++
	return time.Time{}, true
}

type mergeRequest struct {
	stage     string
	base      int
	candidate int
}

type mergeReadAnswer struct {
	links    []dispatch.IssueLink
	resolved string
	results  dispatch.IssueResults
	page     githubrest.Page[mergeCommitPull]
	pull     githubPullRequest
	absent   bool
}

type mergeCommitPull struct {
	Number int `json:"number"`
}

type mergeReader struct {
	dispatch dispatch.Client
	github   func(ctx context.Context, repository ghrepo.Repository) (githubrest.Client, error)
}

func (r *outbox) mergeRead(ctx context.Context, row record.OutboxRow, payload record.MergeRead) error {
	if r.dispatch == nil {
		return errors.New("merge read executor has no Dispatch client")
	}
	now := r.now().UTC()
	var issue *record.Issue
	var history record.MergeHistoryRow
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, row.Issue); err != nil || issue == nil {
			return err
		}
		history, err = r.records.MergeHistoryOf(ctx, tx, row.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("read the record of %s for its merge read: %w", row.Issue, err)
	}
	if issue == nil || issue.Generation != payload.Generation {
		r.log.Info("outbox merge read finished without reading: its issue's generation moved", "row", row.ID, "issue", row.Issue,
			"generation", payload.Generation)
		return nil
	}
	recorded, err := issue.Repository()
	if err != nil {
		return fmt.Errorf("read the repository of %s for its merge read: %w", row.Issue, err)
	}
	reader := mergeReader{dispatch: r.dispatch, github: func(ctx context.Context, repository ghrepo.Repository) (githubrest.Client, error) {
		return implementClient(ctx, r.tokens, r.githubAPI, r.repositories.serving(repository))
	}}
	progress := payload.Progress
	if progress.Reserved {
		progress = mergeReadFailed(progress, errors.New("a request whose answer was never saved: the daemon stopped after it was reserved"), now, true)
		return r.saveMergeRead(ctx, row, payload, progress, now)
	}
	request, merge, done := nextMergeRequest(payload.Issue, recorded, history.Evidence, &progress)
	if done {
		if merge.Merged() {
			return r.answerMergeRead(ctx, row, payload, merge, progress, now)
		}
		return r.saveMergeRead(ctx, row, payload, progress, now)
	}
	if !progress.RetryAt.IsZero() && progress.RetryAt.After(now) {
		return wait.Until(progress.RetryAt, fmt.Sprintf("the merge read of %s tries its stage again at %s", row.Issue, progress.RetryAt.Format(time.RFC3339)))
	}
	slot, taken, err := r.pool.TakeMergeReadSlot(ctx)
	if err != nil {
		return err
	}
	if !taken {
		return wait.Until(now.Add(MergeReadSlotWait), fmt.Sprintf("the merge read of %s waits for the database's one merge read slot", row.Issue))
	}
	if next, ok := r.mergeReads.peek(now); !ok {
		slot.Release(ctx)
		return wait.Until(next, fmt.Sprintf("the merge read of %s waits for the next pass: this one spent its %d GETs", row.Issue, MergeReadPassGETs))
	}
	progress.Attempts++
	progress.Reserved = true
	reserved, err := checkpointMergeRead(ctx, slot.Transact, row, progress)
	if err != nil || !reserved {
		slot.Release(ctx)
		if err == nil {
			err = fmt.Errorf("reserve an attempt of the merge read of %s: %w", row.Issue, record.ErrOutboxLeaseLost)
		}
		return err
	}
	r.mergeReads.spend(now)
	sending, cancel := context.WithTimeout(ctx, mergeReadStageBound)
	if request.stage == mergeStageResults {
		r.log.Info("outbox merge read reads the issue's results", "row", row.ID, "issue", row.Issue)
	}
	answer, sendErr := reader.send(sending, payload.Issue, progress, request)
	cancel()
	slot.Release(ctx)
	progress.Reserved = false
	if sendErr != nil {
		progress = mergeReadFailed(progress, sendErr, now, false)
		return errors.Join(r.saveMergeRead(ctx, row, payload, progress, now), mergeReadLimit(sendErr))
	}
	progress = applyMergeAnswer(payload.Issue, recorded, progress, request, answer)
	if err := judgeCandidateBase(ctx, r.pool, r.engine, issue.Key, issue.DefaultBranch, &progress, request); err != nil {
		return fmt.Errorf("judge the base of a merge candidate of %s: %w", row.Issue, err)
	}
	if _, merge, done := nextMergeRequest(payload.Issue, recorded, history.Evidence, &progress); done && merge.Merged() {
		return r.answerMergeRead(ctx, row, payload, merge, progress, now)
	}
	return r.saveMergeRead(ctx, row, payload, progress, now)
}

func (p *mergeReadPassCount) peek(now time.Time) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.start.IsZero() || !now.Before(p.start.Add(mergeReadPass)) {
		return time.Time{}, true
	}
	if p.spent >= MergeReadPassGETs {
		return p.start.Add(mergeReadPass), false
	}
	return time.Time{}, true
}

func (p *mergeReadPassCount) spend(now time.Time) { p.take(now) }

func mergeReadLimit(err error) error {
	if after, _ := githubrest.RetryAfter(err); after > 0 {
		return err
	}
	return nil
}

func (r *outbox) answerMergeRead(ctx context.Context, row record.OutboxRow, payload record.MergeRead, merge record.Merge, progress record.MergeReadProgress, now time.Time) error {
	fact := intake.MergeRead{Issue: payload.Issue, Generation: payload.Generation, Merge: merge}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("merge-read:%s:%d:%d", row.Issue, row.ID, progress.Attempts), fact, r.handlers...); err != nil {
		applied := fmt.Errorf("apply the merge read of %s: %w", row.Issue, err)
		if saved := r.saveMergeRead(ctx, row, payload, progress, now); saved != nil && !errors.Is(saved, wait.ErrWaiting) {
			return errors.Join(applied, saved)
		}
		return applied
	}
	r.log.Info("outbox merge read found the issue's merge", "row", row.ID, "issue", row.Issue, "repo", merge.Repo, "number", merge.Number,
		"attempts", progress.Attempts)
	return nil
}

func (r *outbox) saveMergeRead(ctx context.Context, row record.OutboxRow, payload record.MergeRead, progress record.MergeReadProgress, now time.Time) error {
	saved, err := checkpointMergeRead(ctx, func(ctx context.Context, write func(context.Context, pgx.Tx) error) error {
		return store.Transact(ctx, r.pool, write)
	}, row, progress)
	if err != nil {
		return err
	}
	if !saved {
		return fmt.Errorf("save the merge read of %s: %w", row.Issue, record.ErrOutboxLeaseLost)
	}
	if progress.State != "" {
		r.tellMergeUnread(ctx, row, payload, progress)
	}
	switch {
	case progress.State != "":
		return wait.Until(now.Add(mergeReadParked), fmt.Sprintf("the merge read of %s is %s: %s", row.Issue, progress.State, workflow.MergeUnreadCause(progress)))
	case !progress.RetryAt.IsZero():
		return wait.Until(progress.RetryAt, fmt.Sprintf("the merge read of %s tries its %s stage again: %s", row.Issue, progress.Stage, progress.Cause))
	}
	return wait.Until(now.Add(mergeReadTurnGap), fmt.Sprintf("the merge read of %s goes on at its next turn", row.Issue))
}

func (r *outbox) tellMergeUnread(ctx context.Context, row record.OutboxRow, leased record.MergeRead, progress record.MergeReadProgress) {
	if leased.Progress.State != "" {
		return
	}
	fact := intake.MergeUnread{Issue: leased.Issue, Generation: leased.Generation, Cause: workflow.MergeUnreadCause(progress)}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("merge-unread:%s:%d:%d", row.Issue, row.ID, progress.Attempts), fact, r.handlers...); err != nil {
		r.log.Error("outbox merge read could not tell that it found no merge; the daily turn tells it", "row", row.ID, "issue", row.Issue, "error", err)
	}
}

func checkpointMergeRead(ctx context.Context, transact func(context.Context, func(context.Context, pgx.Tx) error) error, row record.OutboxRow,
	progress record.MergeReadProgress) (bool, error) {
	encoded, err := json.Marshal(progress)
	if err != nil {
		return false, err
	}
	var saved bool
	err = transact(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		saved, err = store.CheckpointMergeRead(ctx, tx, row.ID, row.LeaseToken, encoded)
		return err
	})
	return saved, err
}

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

func nextMergeRequest(issue string, recorded ghrepo.Repository, evidence record.MergeEvidence, progress *record.MergeReadProgress) (mergeRequest, record.Merge, bool) {
	if evidence.Class() == record.MergeHistoryAnswered {
		known := evidence.Merge
		if known.Head != "" && known.Base != "" || known.Number <= 0 {
			return mergeRequest{}, known, true
		}
		repo, source := known.Repo, mergeSourceRetained
		if repo == "" {
			repo = recorded.String()
		}
		if evidence.MergeOnlyCheck && !evidence.Snapshot && !evidence.MergedRow {
			source = mergeSourceProduction
		}
		addMergeCandidate(progress, repo, known.Number, source)
		at := slices.IndexFunc(progress.Candidates, func(candidate record.MergeReadCandidate) bool {
			return candidate.Number == known.Number && strings.EqualFold(candidate.Repo, repo)
		})
		if at < 0 {
			return mergeRequest{}, known, true
		}
		answer := progress.Candidates[at].Answer
		switch {
		case answer != nil && answer.Merged && answer.Names:
			return mergeRequest{}, mergeWithMetadata(known, progress.Candidates[at]), true
		case answer == nil && progress.State == "":
			progress.Stage = mergeStageMetadata
			return mergeRequest{stage: mergeStageMetadata, candidate: at}, record.Merge{}, false
		}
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
		if progress.Resolved == "" {
			progress.Stage = mergeStageLinks
			return mergeRequest{stage: mergeStageLinks}, record.Merge{}, false
		}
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
	progress.State, progress.Stage, progress.Cursor, progress.Failures, progress.Cause, progress.RetryAt = mergeStateUnread, mergeStageCandidates, "", 0, "", time.Time{}
	return mergeRequest{}, record.Merge{}, true
}

func mergeWithMetadata(known record.Merge, candidate record.MergeReadCandidate) record.Merge {
	answer := candidate.Answer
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
	return known
}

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

func judgeCandidateBase(ctx context.Context, pool *store.Pool, engine *workflow.Engine, issue, defaultBranch string,
	progress *record.MergeReadProgress, request mergeRequest) error {
	if request.stage != mergeStageCandidates && request.stage != mergeStageMetadata {
		return nil
	}
	candidate := progress.Candidates[request.candidate]
	answer := candidate.Answer
	if answer == nil || !answer.Merged || !answer.Names {
		return nil
	}
	if engine == nil {
		return errors.New("the merge read has no workflow engine to judge the base")
	}
	return store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		base, err := engine.OtherIssueBase(ctx, tx, defaultBranch, &record.PullRequest{Issue: issue, Repo: candidate.Repo, Base: answer.Base})
		if err == nil && base != nil {
			answer.Names = false
		}
		return err
	})
}

func (m mergeReader) send(ctx context.Context, issue string, progress record.MergeReadProgress, request mergeRequest) (mergeReadAnswer, error) {
	switch request.stage {
	case mergeStageLinks:
		read, err := m.dispatch.IssueRow(ctx, issue)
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
			var refused *githubrest.Answer
			if request.stage == mergeStageMetadata && errors.As(err, &refused) && refused.Status == http.StatusNotFound {
				return mergeReadAnswer{absent: true}, nil
			}
			return mergeReadAnswer{}, fmt.Errorf("read %s#%d: %w", candidate.Repo, candidate.Number, err)
		}
		return mergeReadAnswer{pull: pull}, nil
	}
}

func applyMergeAnswer(issue string, recorded ghrepo.Repository, progress record.MergeReadProgress, request mergeRequest, answer mergeReadAnswer) record.MergeReadProgress {
	ended := progress.State != ""
	if !ended {
		progress.Failures, progress.Cause, progress.RetryAt = 0, "", time.Time{}
	}
	switch request.stage {
	case mergeStageLinks:
		progress.RefreshesRead = progress.Refreshes
		progress.Resolved = answer.resolved
		if progress.Resolved == "" {
			progress.Resolved = recorded.String()
		}
		added := false
		for _, link := range answer.links {
			if repo, number, ok := pullRequestOfLink(link.URL); ok && linkOfIssue(repo, recorded, progress.Resolved) &&
				addMergeCandidate(&progress, repo, number, mergeSourceLink) {
				added = true
			}
		}
		linksStage := progress.Stage == "" || progress.Stage == mergeStageLinks
		stoppedMetadata := progress.State == mergeStateStopped && progress.Stage == mergeStageMetadata
		if ended && !added && !linksStage && !stoppedMetadata {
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
				if !linkOfIssue(repo, recorded, progress.Resolved) {
					continue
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
		read := mergeAnswerOf(issue, answer.pull)
		if answer.absent {
			read = &record.MergeReadAnswer{}
		}
		progress.Candidates[request.candidate].Answer = read
		progress.MetadataReads++
	default:
		progress.Candidates[request.candidate].Answer = mergeAnswerOf(issue, answer.pull)
	}
	return progress
}

func mergeAnswerOf(issue string, pull githubPullRequest) *record.MergeReadAnswer {
	names := true
	if key, ok := claim.BranchIssue(pull.Head.Ref); ok {
		names = strings.EqualFold(key, issue)
	}
	return &record.MergeReadAnswer{Merged: pull.Merged, Names: names, Head: pull.Head.SHA, SHA: pull.MergeCommitSHA, Base: pull.Base.Ref,
		MergedAt: pull.MergedAt.UTC()}
}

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

func linkOfIssue(repo string, recorded ghrepo.Repository, resolved string) bool {
	return strings.EqualFold(repo, recorded.String()) || resolved != "" && strings.EqualFold(repo, resolved)
}
