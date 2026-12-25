package daemon

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type baseRead struct {
	repo  ghrepo.Repository
	base  string
	owed  map[pullRead]baseOwed
	climb bool
	wake  chan struct{}
}

type baseOwed struct {
	head    string
	climb   bool
	climbed int
	asked   uint64
	alone   bool
	attempt int
	wait    time.Duration
	due     time.Time
	once    bool
}

func baseReadKey(repo ghrepo.Repository, base string) string {
	return strings.ToLower(repo.String()) + ":" + base
}

func (w *workflowRuntime) queueBaseIssues(issues []string) {
	for _, issue := range issues {
		w.baseIssueWake.add(issue)
	}
}

func (w *workflowRuntime) settleBaseIssues(ctx context.Context) {
	if w.baseIssueWake == nil {
		return
	}
	for {
		keys, ok := w.baseIssueWake.take(ctx)
		if !ok {
			return
		}
		if len(keys) == 0 {
			continue
		}
		waiting, err := store.ReadOnly(ctx, w.pool, "read passed or waiting tasks after a base push", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			return w.records.IssuesWithPassedOrWaitingTasks(ctx, tx, keys)
		})
		if err != nil {
			w.log.Warn("read the tasks to settle after a base push", "error", err)
			continue
		}
		for _, issue := range waiting {
			if ctx.Err() != nil {
				return
			}
			unlock := w.issueLocks.Lock(issue)
			err := store.TransactScoped(ctx, w.pool, "settle an issue after a base push", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				return w.engine.SettleIssue(ctx, tx, issue)
			})
			unlock()
			if err != nil {
				w.log.Warn("settle an issue after a base push", "issue", issue, "error", err)
			}
		}
	}
}

func (w *workflowRuntime) queueBaseMergeStates(repo, base string, reads []workflow.BaseRead) {
	repository, err := ghrepo.Parse("the pushed repository", repo)
	if err != nil {
		w.log.Warn("github: a push to a base names no repository the daemon can read; its pull requests are read at their next event",
			"repo", repo, "base", base, "reads", reads, "error", err)
		return
	}
	if w.baseWake == nil || len(reads) == 0 {
		return
	}
	requests := make([]baseRequest, len(reads))
	for i, read := range reads {
		requests[i] = baseRequest{pull: pullReadOf(read.Repo, read.Number), once: read.Once}
	}
	w.queueBaseReads(w.repositories.serving(repository), base, requests, true)
}

type baseRequest struct {
	pull pullRead
	head string
	once bool
}

func (w *workflowRuntime) queueBaseReads(repo ghrepo.Repository, base string, requests []baseRequest, climb bool) {
	if w.baseWake == nil || len(requests) == 0 {
		return
	}
	key := baseReadKey(repo, base)
	now, first := w.ladderClock().Now().UTC(), 2*w.mergeStateWait()
	starts := false
	w.mergeStateMu.Lock()
	for _, request := range requests {
		pull, head := request.pull, request.head
		var place baseOwed
		held := false
		if read := w.baseReads[key]; read != nil && w.baseReadOf[pull] == key {
			place, held = read.owed[pull], true
		}
		switch {
		case request.once:
			if !held || place.once {
				place = baseOwed{climb: true, once: true}
			}
		default:
			if place.once {
				place = baseOwed{}
			}
			if head != "" {
				place.head = head
			}
			if climb {
				place.climb, place.climbed = true, 0
			} else {
				place.attempt, place.wait, place.due = 0, first, now.Add(first)
			}
		}
		_, start := w.putLocked(repo, base, pull, place)
		starts = starts || start
	}
	w.mergeStateMu.Unlock()
	if starts {
		w.baseWake.add(key)
	}
}

func (w *workflowRuntime) putLocked(repo ghrepo.Repository, base string, pull pullRead, place baseOwed) (string, bool) {
	key := baseReadKey(repo, base)
	read, running := w.batchLocked(repo, base)
	if w.baseReadOf[pull] != key {
		w.leaveBaseLocked(pull)
	}
	w.baseAsks++
	place.asked = w.baseAsks
	read.owed[pull] = place
	w.baseReadOf[pull] = key
	if place.climb {
		read.climb = true
	}
	if running {
		nudge(read.wake)
	}
	return key, !running
}

func (w *workflowRuntime) batchLocked(repo ghrepo.Repository, base string) (*baseRead, bool) {
	if w.baseReads == nil {
		w.baseReads = map[string]*baseRead{}
	}
	if w.baseReadOf == nil {
		w.baseReadOf = map[pullRead]string{}
	}
	key := baseReadKey(repo, base)
	read, running := w.baseReads[key]
	if !running {
		read = &baseRead{repo: repo, base: base, owed: map[pullRead]baseOwed{}, wake: make(chan struct{}, 1)}
		w.baseReads[key] = read
	}
	return read, running
}

func (w *workflowRuntime) leaveBaseLocked(pull pullRead) {
	key, owed := w.baseReadOf[pull]
	if !owed {
		return
	}
	delete(w.baseReadOf, pull)
	if read := w.baseReads[key]; read != nil {
		delete(read.owed, pull)
		if len(read.owed) == 0 {
			nudge(read.wake)
		}
	}
}

func (w *workflowRuntime) ownsLocked(key string, pull pullRead, asked uint64) bool {
	read := w.baseReads[key]
	return read != nil && w.baseReadOf[pull] == key && read.owed[pull].asked == asked
}

func (w *workflowRuntime) owns(key string, pull pullRead) bool {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	return w.baseReadOf[pull] == key
}

func (w *workflowRuntime) heldUnder(pull pullRead) (key string, asked uint64) {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	key = w.baseReadOf[pull]
	if read := w.baseReads[key]; read != nil {
		asked = read.owed[pull].asked
	}
	return key, asked
}

func (w *workflowRuntime) leaveBase(key string, pull pullRead, asked uint64) {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	if w.ownsLocked(key, pull, asked) {
		w.leaveBaseLocked(pull)
	}
}

func (w *workflowRuntime) moveBase(key string, pull pullRead, place baseOwed, repo ghrepo.Repository, base string) {
	w.mergeStateMu.Lock()
	destination, starts := "", false
	if w.baseWake != nil && w.ownsLocked(key, pull, place.asked) {
		destination, starts = w.putLocked(repo, base, pull, place)
	}
	w.mergeStateMu.Unlock()
	if starts {
		w.baseWake.add(destination)
	}
}

func (w *workflowRuntime) setOwed(key string, pull pullRead, asked uint64, place baseOwed) {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	if w.ownsLocked(key, pull, asked) {
		w.baseReads[key].owed[pull] = place
	}
}

func (w *workflowRuntime) readBaseMergeStates(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, callerMergeStateReads)
	if w.baseWake == nil {
		return
	}
	for {
		keys, ok := w.baseWake.take(ctx)
		if !ok {
			return
		}
		for _, key := range keys {
			go w.baseLadder(pg.Worker(ctx, pg.ClassOutbox), key)
		}
	}
}

func (w *workflowRuntime) baseLadder(ctx context.Context, key string) {
	for {
		climb, ok := w.baseLadderNext(ctx, key)
		if !ok {
			return
		}
		if climb {
			w.climbBase(ctx, key)
		}
		w.followBase(ctx, key)
	}
}

func (w *workflowRuntime) baseLadderNext(ctx context.Context, key string) (climb, ok bool) {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	read := w.baseReads[key]
	select {
	case <-read.wake:
	default:
	}
	climb, read.climb = read.climb || anyClimbing(read), false
	if ctx.Err() != nil || len(read.owed) == 0 {
		for pull := range read.owed {
			if w.baseReadOf[pull] == key {
				delete(w.baseReadOf, pull)
			}
		}
		delete(w.baseReads, key)
		return false, false
	}
	return climb, true
}

func anyClimbing(read *baseRead) bool {
	for _, place := range read.owed {
		if place.climb {
			return true
		}
	}
	return false
}

func (w *workflowRuntime) climbBase(ctx context.Context, key string) {
	for {
		w.readBase(ctx, key)
		w.mergeStateMu.Lock()
		climbing := anyClimbing(w.baseReads[key])
		w.mergeStateMu.Unlock()
		if !climbing {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-w.ladderClock().After(w.mergeStateWait()):
		}
	}
}

const (
	followReadLine = "github: a merge state read after the ladder"
	followEndLine  = "github: the merge state reads after the ladder end: the pull request is no longer open at the head they read"
)

func (w *workflowRuntime) followBase(ctx context.Context, key string) {
	for w.baseFollowWait(ctx, key) {
		w.readBase(ctx, key)
	}
}

func (w *workflowRuntime) baseFollowWait(ctx context.Context, key string) bool {
	clock := w.ladderClock()
	for {
		w.mergeStateMu.Lock()
		read := w.baseReads[key]
		stop := read.climb || len(read.owed) == 0 || anyClimbing(read)
		next := firstDue(read, clock.Now().UTC())
		w.mergeStateMu.Unlock()
		if stop {
			return false
		}
		wait := next.Sub(clock.Now())
		if wait <= 0 {
			return ctx.Err() == nil
		}
		timer := clock.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-read.wake:
			timer.Stop()
		case <-timer.C():
			return true
		}
	}
}

func firstDue(read *baseRead, now time.Time) time.Time {
	var first time.Time
	for _, place := range read.owed {
		due := place.due
		if due.IsZero() {
			due = now
		}
		if first.IsZero() || due.Before(first) {
			first = due
		}
	}
	return first
}

type baseReading struct {
	pull pullRead
	owed baseOwed
	pr   record.PullRequest
}

func (w *workflowRuntime) readBase(ctx context.Context, key string) {
	w.mergeStateMu.Lock()
	read := w.baseReads[key]
	repo, base, owed := read.repo, read.base, maps.Clone(read.owed)
	w.mergeStateMu.Unlock()

	now := w.ladderClock().Now().UTC()
	var together, alone []baseReading
	for _, pull := range slices.SortedFunc(maps.Keys(owed), comparePullReads) {
		place := owed[pull]
		if !place.climb && place.due.After(now) {
			continue
		}
		pr, err := w.pullRequestRow(ctx, pull)
		if err != nil {
			if ctx.Err() == nil {
				w.log.Warn("github: read the record of a pull request owed a merge-state read",
					append(pullAttributes(pull, nil), "error", err)...)
			}
			w.missed(key, pull, nil, place, 0, place.alone, true)
			continue
		}
		held := pr
		if pr != nil && place.head != "" && !place.climb && pr.HeadSHA != place.head {
			pr = nil
		}
		if pr == nil || pr.State != record.PullRequestOpen {
			if !place.climb {
				w.log.Info(followEndLine, append(pullAttributes(pull, held), "head", place.head, "attempt", place.attempt+1,
					"wait", place.waitBefore(w.mergeStateWait()))...)
			}
			w.leaveBase(key, pull, place.asked)
			continue
		}
		r := baseReading{pull: pull, owed: place, pr: *pr}
		if place.alone {
			alone = append(alone, r)
		} else {
			together = append(together, r)
		}
	}
	var queries [][]baseReading
	chunk := w.chunkSize()
	for start := 0; start < len(together); start += chunk {
		queries = append(queries, together[start:min(start+chunk, len(together))])
	}
	for _, r := range alone {
		queries = append(queries, []baseReading{r})
	}
	for len(queries) > 0 && ctx.Err() == nil {
		part := queries[0]
		outcome := w.readChunk(ctx, key, repo, base, part)
		if outcome.unminted || outcome.after > 0 {
			if !outcome.failed {
				queries = queries[1:]
			}
			w.readStopped(ctx, key, queries, outcome.after)
			return
		}
		queries = queries[1:]
		switch {
		case !outcome.failed:
		case outcome.timedOut && len(part) > 1:
			singles := make([][]baseReading, 0, len(part)+len(queries))
			for _, r := range part {
				singles = append(singles, []baseReading{r})
			}
			queries = append(singles, queries...)
		default:
			for _, r := range part {
				w.sendBack(ctx, key, r, 0, len(part) == 1, true)
			}
		}
	}
}

func (w *workflowRuntime) readStopped(ctx context.Context, key string, queries [][]baseReading, after time.Duration) {
	for _, part := range queries {
		for _, r := range part {
			if w.owns(key, r.pull) {
				w.sendBack(ctx, key, r, after, r.owed.alone, true)
			}
		}
	}
}

func (w *workflowRuntime) sendBack(ctx context.Context, key string, r baseReading, after time.Duration, alone, unread bool) {
	w.readFailed(ctx, r.pr)
	w.missed(key, r.pull, &r.pr, r.owed, after, alone, unread)
}

type chunkOutcome struct {
	failed   bool
	unminted bool
	timedOut bool
	after    time.Duration
}

func (w *workflowRuntime) readChunk(ctx context.Context, key string, repo ghrepo.Repository, base string, part []baseReading) chunkOutcome {
	numbers := make([]int, len(part))
	for i, r := range part {
		numbers[i] = r.pr.Number
	}
	got, err := w.queryChunk(ctx, repo, numbers, "")
	if got.unminted {
		w.log.Warn("github: mint the implement App token to read the merge state of pull requests on a base; they are read again",
			"repo", repo.String(), "base", base, "asked", numbers, "error", err)
		return chunkOutcome{failed: true, unminted: true}
	}
	if err != nil {
		after, _ := githubrest.RetryAfter(err)
		w.log.Warn("github: read the merge state of the open pull requests on a base whose reads were asked for; their records stand as they were, and they are read again",
			"repo", repo.String(), "base", base, "asked", numbers, "timedOut", got.timedOut, "retryAfter", after, "error", err)
		return chunkOutcome{failed: true, timedOut: got.timedOut, after: after}
	}
	nextReadAt := got.readAt
	if got.contextRetryAfter > 0 {
		nextReadAt = w.ladderClock().Now().UTC()
	}
	w.log.Info("github: read the merge state of pull requests on a base by number", "repo", repo.String(), "base", base,
		"asked", len(numbers), "answered", len(got.answers))
	for _, r := range part {
		if !w.owns(key, r.pull) {
			continue
		}
		answer, ok := got.answers[r.pr.Number]
		if !ok {
			w.log.Warn("github: GitHub answered nothing for a pull request owed a merge-state read",
				"issue", r.pr.Issue, "repo", repo.String(), "pullRequest", r.pr.Number, "error", got.unanswered[r.pr.Number])
			w.sendBack(ctx, key, r, got.contextRetryAfter, r.owed.alone, false)
			continue
		}
		if ended, err := w.recordReadEnd(ctx, r.pr, answer, got.readAt); ended {
			if err != nil {
				what := "close"
				if answer.Merged {
					what = "merge"
				}
				w.log.Warn("github: record the "+what+" read from a base's batch; the pull request is read again",
					"issue", r.pr.Issue, "repo", r.pr.Repo, "pullRequest", r.pr.Number, "error", err)
				w.missed(key, r.pull, &r.pr, r.owed, 0, false, true)
			} else {
				w.leaveBase(key, r.pull, r.owed.asked)
			}
			continue
		}
		current, err := w.followHead(ctx, got.github, r.pr, answer)
		if err != nil {
			w.log.Warn("follow the head GitHub shows for a base's batch; this read judges it at the recorded head",
				"repo", r.pr.Repo, "pullRequest", r.pr.Number, "issue", r.pr.Issue, "error", err)
		}
		r.pr = current
		fact, err := w.applyMergeabilityAnswer(ctx, r.pr, answer, got.readAt, w.mergeabilityEventID(r.pr, got.readAt))
		state := fact.MergeState
		if err != nil {
			if ctx.Err() == nil {
				w.log.Warn("github: the record did not take GitHub's merge state for a pull request owed a merge-state read",
					"issue", r.pr.Issue, "head", r.pr.HeadSHA, "repo", repo.String(), "pullRequest", r.pr.Number, "answered", string(state), "error", err)
			}
			w.missed(key, r.pull, &r.pr, r.owed, got.contextRetryAfter, false, false)
			continue
		}
		next := w.nextPlace(r.owed, r.pr.HeadSHA, nextReadAt, got.contextRetryAfter)
		next.alone = false
		if !r.owed.climb {
			w.log.Info(followReadLine, "issue", r.pr.Issue, "head", r.pr.HeadSHA, "attempt", next.attempt, "wait", r.owed.waitBefore(w.mergeStateWait()),
				"answered", string(state))
		}
		switch {
		case r.owed.once || answer.State != "open" || !answerIncomplete(fact):
			w.leaveBase(key, r.pull, r.owed.asked)
		case answer.Base.Ref != "" && answer.Base.Ref != base:
			w.log.Info("github: GitHub holds a pull request owed a merge-state read on another base; its reads go on there",
				"issue", r.pr.Issue, "repo", repo.String(), "base", base, "now", answer.Base.Ref)
			w.moveBase(key, r.pull, next, repo, answer.Base.Ref)
		default:
			w.setOwed(key, r.pull, r.owed.asked, next)
		}
	}
	return chunkOutcome{unminted: got.contextMintFailed, after: got.contextRetryAfter}
}

func (place baseOwed) waitBefore(unit time.Duration) time.Duration {
	if place.wait <= 0 {
		return 2 * unit
	}
	return place.wait
}

func (w *workflowRuntime) nextPlace(place baseOwed, head string, at time.Time, after time.Duration) baseOwed {
	unit := w.mergeStateWait()
	if head != "" {
		place.head = head
	}
	if place.climb {
		if place.climbed++; place.climbed < mergeStateLadderReads {
			return place
		}
		place.climb, place.climbed = false, 0
		place.attempt, place.wait = 0, 2*unit
	} else {
		place.attempt, place.wait = place.attempt+1, min(2*place.waitBefore(unit), mergeStateFollowWaits*unit)
	}
	place.due = at.Add(max(place.wait, after))
	return place
}

func (w *workflowRuntime) missed(key string, pull pullRead, pr *record.PullRequest, place baseOwed, after time.Duration, alone, keep bool) {
	if place.once && !keep {
		w.log.Warn(onceMissedLine, pullAttributes(pull, pr)...)
		w.leaveBase(key, pull, place.asked)
		return
	}
	next := w.nextPlace(place, "", w.ladderClock().Now().UTC(), after)
	next.alone = alone
	if !place.climb {
		w.log.Warn(followReadLine, append(pullAttributes(pull, pr), "head", place.head, "attempt", next.attempt,
			"wait", place.waitBefore(w.mergeStateWait()), "answered", "no answer")...)
	}
	w.setOwed(key, pull, place.asked, next)
}

const onceMissedLine = "end the one merge-state read without applying an answer; the record stands as it was until the next read"
