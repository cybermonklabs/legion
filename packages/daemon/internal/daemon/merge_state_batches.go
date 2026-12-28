package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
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
	head       string
	climb      bool
	climbed    int
	asked      uint64
	alone      bool
	attempt    int
	wait       time.Duration
	due        time.Time
	once       bool
	background bool
	first      []*baseFirstRead
}

func baseReadKey(repo ghrepo.Repository, base string) string {
	return strings.ToLower(repo.String()) + ":" + base
}

type baseFirstRead struct {
	once     sync.Once
	done     chan struct{}
	err      error
	row      record.OutboxRow
	base     string
	target   record.BaseReadTarget
	failures int
}

func (place baseOwed) finishFirstRead(err error) {
	for _, first := range place.first {
		first.finish(err)
	}
}

func (place baseOwed) pendingFirstReads() []*baseFirstRead {
	var pending []*baseFirstRead
	for _, first := range place.first {
		select {
		case <-first.done:
		default:
			pending = append(pending, first)
		}
	}
	return pending
}

func (first *baseFirstRead) finish(err error) {
	first.once.Do(func() {
		first.err = err
		close(first.done)
	})
}

func (w *workflowRuntime) readDurableBaseBatch(ctx context.Context, row record.OutboxRow, work record.BaseMergeRead) error {
	first, err := w.queueDurableBaseBatch(ctx, row, work)
	if err != nil {
		return err
	}
	if err := waitBaseFirstReads(ctx, first); err != nil || len(first) == 0 {
		return err
	}
	targets, err := w.pendingBaseTargets(ctx, row, work)
	if err == nil && len(targets) != 0 {
		first := targets[0]
		return fmt.Errorf("%w: outbox row %d still owes a base read for %s#%d", errUnapplied, row.ID, first.Repo, first.Number)
	}
	return err
}

func (w *workflowRuntime) queueDurableBaseBatch(ctx context.Context, row record.OutboxRow, work record.BaseMergeRead) ([]baseRequest, error) {
	repo, err := ghrepo.Parse("the pushed repository", work.Repo)
	if err != nil {
		return nil, err
	}
	targets, err := w.pendingBaseTargets(ctx, row, work)
	if err != nil {
		return nil, err
	}
	var requests []baseRequest
	for _, target := range targets {
		pull := pullReadOf(target.Repo, target.Number)
		requests = append(requests, baseRequest{pull: pull, once: target.Once,
			first: &baseFirstRead{done: make(chan struct{}), row: row, base: work.Branch, target: target}})
	}
	if len(requests) == 0 {
		return nil, nil
	}
	if w.baseWake == nil {
		return nil, fmt.Errorf("base mergeability read has no batch queue")
	}
	w.queueBaseReads(w.repositories.serving(repo), work.Branch, requests, true)
	return requests, nil
}

func baseTargetNeedsRead(pr *record.PullRequest, base string, fence time.Time) bool {
	return pr != nil && pr.State == record.PullRequestOpen && pr.Base == base &&
		pr.MergeReadFence.Equal(fence) && !pr.StateReadAt.After(fence)
}

func (w *workflowRuntime) pendingBaseTargets(ctx context.Context, row record.OutboxRow, work record.BaseMergeRead) ([]record.BaseReadTarget, error) {
	return store.ReadOnly(ctx, w.pool, "read pending base mergeability targets", func(ctx context.Context, tx pgx.Tx) ([]record.BaseReadTarget, error) {
		targets, err := w.records.PendingBaseReadTargets(ctx, tx, row.ID, work.Pulls)
		if err != nil {
			return nil, err
		}
		pending := targets[:0]
		for _, target := range targets {
			pr, err := w.records.PullRequestRowByNumber(ctx, tx, target.Repo, target.Number)
			if err != nil {
				return nil, err
			}
			if baseTargetNeedsRead(pr, work.Branch, target.Fence) {
				pending = append(pending, target)
			}
		}
		return pending, nil
	})
}

func waitBaseFirstReads(ctx context.Context, requests []baseRequest) error {
	var failures []error
	var longestDelay time.Duration
	for _, request := range requests {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-request.first.done:
			if request.first.err != nil {
				if delay, _ := githubrest.RetryAfter(request.first.err); delay > longestDelay {
					failures = slices.Insert(failures, 0, request.first.err)
					longestDelay = delay
				} else {
					failures = append(failures, request.first.err)
				}
			}
		}
	}
	return errors.Join(failures...)
}

func (w *workflowRuntime) finishBaseReadTarget(ctx context.Context, reading baseReading, outcome record.BaseReadOutcome, readAt time.Time, apply func(context.Context, *record.PullRequest) error) (bool, error) {
	applied := false
	err := store.TransactScoped(ctx, w.pool, "apply a leased base mergeability read", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		applied = false
		pr, err := w.records.PullRequestRowByNumber(ctx, tx, reading.pr.Repo, reading.pr.Number)
		if err != nil {
			return err
		}
		owned, current := false, false
		for _, first := range reading.owed.first {
			eligible := pr != nil && pr.State == record.PullRequestOpen && pr.Issue == reading.pr.Issue &&
				pr.Base == first.base && pr.MergeReadFence.Equal(first.target.Fence)
			if eligible && outcome == record.BaseReadUnanswered {
				eligible = !pr.StateReadAt.After(first.target.Fence)
			}
			if eligible && !readAt.IsZero() {
				eligible = readAt.After(first.target.Fence) && !readAt.Before(pr.StateReadAt)
			}
			observed := outcome
			if !eligible {
				observed = record.BaseReadSuperseded
			}
			changed, err := w.records.CompleteBaseReadTarget(ctx, tx, first.row, first.target, observed)
			if err != nil {
				return err
			}
			owned = owned || changed
			current = current || changed && eligible
		}
		if !owned {
			return record.ErrOutboxLeaseLost
		}
		if !current {
			return nil
		}
		applied = true
		if err := apply(ctx, pr); err != nil || outcome != record.BaseReadAnswered {
			return err
		}
		result, err := w.records.PullRequestRowByNumber(ctx, tx, pr.Repo, pr.Number)
		if err == nil && baseTargetNeedsRead(result, pr.Base, pr.MergeReadFence) {
			return fmt.Errorf("%w: %s#%d still owes a base read", errUnapplied, pr.Repo, pr.Number)
		}
		return err
	})
	return applied && err == nil, err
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
	pull  pullRead
	head  string
	once  bool
	first *baseFirstRead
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
		destinationRepo, destinationBase := repo, base
		heldKey := w.baseReadOf[pull]
		read := w.baseReads[heldKey]
		var place baseOwed
		var firstReads []*baseFirstRead
		var held bool
		if read != nil {
			current := read.owed[pull]
			firstReads = current.pendingFirstReads()
			held = heldKey == key || len(firstReads) != 0
			if held {
				place = current
			}
			if heldKey != key && slices.ContainsFunc(firstReads, func(first *baseFirstRead) bool {
				return baseReadKey(read.repo, first.base) == key
			}) {
				if request.first == nil && (head == "" || head == current.head) && (!current.once || request.once) {
					current.background = true
					read.owed[pull] = current
					continue
				}
				destinationRepo, destinationBase = read.repo, read.base
			}
		}
		background := request.first == nil || held && (place.background || len(firstReads) == 0)
		if request.first != nil {
			firstReads = append(firstReads, request.first)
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
		place.first = firstReads
		place.background = background
		_, start := w.putLocked(destinationRepo, destinationBase, pull, place)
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
		w.removeBaseLocked(pull)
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
	w.removeBaseLocked(pull).finishFirstRead(nil)
}

func (w *workflowRuntime) removeBaseLocked(pull pullRead) baseOwed {
	key, owed := w.baseReadOf[pull]
	if !owed {
		return baseOwed{}
	}
	delete(w.baseReadOf, pull)
	read := w.baseReads[key]
	if read == nil {
		return baseOwed{}
	}
	place := read.owed[pull]
	delete(read.owed, pull)
	if len(read.owed) == 0 {
		nudge(read.wake)
	}
	return place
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

func (w *workflowRuntime) moveBase(key string, r baseReading, place baseOwed, repo ghrepo.Repository, base string) {
	w.mergeStateMu.Lock()
	var from, destination string
	var starts bool
	if w.baseWake != nil && w.ownsLocked(key, r.pull, place.asked) {
		read := w.baseReads[key]
		from = read.base
		place.background = place.background || read.owed[r.pull].background
		destination, starts = w.putLocked(repo, base, r.pull, place)
	}
	w.mergeStateMu.Unlock()
	if destination != "" {
		w.log.Info("github: GitHub holds a pull request owed a merge-state read on another base; its reads go on there",
			"issue", r.pr.Issue, "repo", repo.String(), "base", from, "now", base)
	}
	if starts {
		w.baseWake.add(destination)
	}
}

func (w *workflowRuntime) setOwed(key string, pull pullRead, asked uint64, place baseOwed) {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	if w.ownsLocked(key, pull, asked) {
		place.background = place.background || w.baseReads[key].owed[pull].background
		w.baseReads[key].owed[pull] = place
	}
}

func (w *workflowRuntime) retireLeasedBaseRead(key string, r baseReading, err error, after time.Duration) {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	owns := w.ownsLocked(key, r.pull, r.owed.asked)
	if err == nil || owns {
		r.owed.finishFirstRead(err)
	}
	if !owns {
		return
	}
	read := w.baseReads[key]
	place := read.owed[r.pull]
	if !place.background {
		w.leaveBaseLocked(r.pull)
		return
	}
	place.head = ""
	read.owed[r.pull] = w.nextPlace(place, "", w.ladderClock().Now().UTC(), after)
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
			read.owed[pull].finishFirstRead(ctx.Err())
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
		if len(place.first) != 0 {
			place.first = place.pendingFirstReads()
			if len(place.first) == 0 && !place.background {
				w.leaveBase(key, pull, place.asked)
				continue
			}
		}
		pr, err := w.pullRequestRow(ctx, pull)
		if err != nil {
			if ctx.Err() == nil {
				w.log.Warn("github: read the record of a pull request owed a merge-state read",
					append(pullAttributes(pull, nil), "error", err)...)
			}
			if pending, retry := w.failBaseFirstReads(key, pull, place, err); retry {
				w.missed(key, pull, nil, pending, 0, place.alone, true)
			}
			continue
		}
		held := pr
		if pr != nil && len(place.first) == 0 && place.head != "" && !place.climb && pr.HeadSHA != place.head {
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
			w.readStopped(ctx, key, queries, outcome.err, outcome.after)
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
				w.sendBack(ctx, key, r, outcome.err, 0, len(part) == 1, true)
			}
		}
	}
}

func (w *workflowRuntime) readStopped(ctx context.Context, key string, queries [][]baseReading, cause error, after time.Duration) {
	for _, part := range queries {
		for _, r := range part {
			if w.owns(key, r.pull) {
				w.sendBack(ctx, key, r, cause, after, r.owed.alone, true)
			}
		}
	}
}

func (w *workflowRuntime) sendBack(ctx context.Context, key string, r baseReading, cause error, after time.Duration, alone, unread bool) {
	pending, retry := w.failBaseFirstReads(key, r.pull, r.owed, cause)
	if len(r.owed.first) == 0 {
		w.readFailed(ctx, r.pr)
	} else if after > 0 && retry && len(pending.first) > 0 {
		r.owed = pending
		if err := w.reaskLeasedBaseRead(ctx, r); err != nil && ctx.Err() == nil {
			w.log.Warn("github: ask the review round again after a failed leased base read",
				"issue", r.pr.Issue, "repo", r.pr.Repo, "pullRequest", r.pr.Number, "error", err)
		}
	}
	if retry {
		w.missed(key, r.pull, &r.pr, pending, after, alone, unread)
	}
}

func (w *workflowRuntime) reaskLeasedBaseRead(ctx context.Context, reading baseReading) error {
	return store.TransactScoped(ctx, w.pool, "reask the review round after a failed leased base read", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		pr, err := w.records.PullRequestRowByNumber(ctx, tx, reading.pr.Repo, reading.pr.Number)
		if err != nil || pr == nil || pr.Issue != reading.pr.Issue || pr.HeadSHA != reading.pr.HeadSHA {
			return err
		}
		for _, first := range reading.owed.first {
			if !baseTargetNeedsRead(pr, first.base, first.target.Fence) {
				continue
			}
			held, err := w.records.LockPendingBaseReadTarget(ctx, tx, first.row, first.target)
			if err != nil {
				return err
			}
			if held {
				return w.recordUnreadMergeState(ctx, *pr)
			}
		}
		return nil
	})
}

func (w *workflowRuntime) failBaseFirstReads(key string, pull pullRead, attempted baseOwed, cause error) (baseOwed, bool) {
	if cause == nil || len(attempted.first) == 0 {
		return attempted, true
	}
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	if !w.ownsLocked(key, pull, attempted.asked) {
		return baseOwed{}, false
	}
	read := w.baseReads[key]
	live := read.owed[pull]
	var exhausted []*baseFirstRead
	for _, first := range live.first {
		if slices.Contains(attempted.first, first) {
			first.failures++
			if first.failures == mergeStateLadderReads {
				exhausted = append(exhausted, first)
			}
		}
	}
	if len(exhausted) == 0 {
		return attempted, true
	}
	live.first = slices.DeleteFunc(slices.Clone(live.first), func(first *baseFirstRead) bool {
		return slices.Contains(exhausted, first)
	})
	read.owed[pull] = live
	keep := len(live.first) > 0 || live.background
	if !keep {
		w.leaveBaseLocked(pull)
	}
	for _, first := range exhausted {
		first.finish(cause)
	}
	return live, keep
}

type chunkOutcome struct {
	failed   bool
	unminted bool
	timedOut bool
	after    time.Duration
	err      error
}

func (w *workflowRuntime) readChunk(ctx context.Context, key string, repo ghrepo.Repository, base string, part []baseReading) chunkOutcome {
	numbers := make([]int, len(part))
	for i, r := range part {
		numbers[i] = r.pr.Number
	}
	got, err := w.queryChunk(ctx, repo, numbers, "")
	after, _ := githubrest.RetryAfter(err)
	if got.unminted {
		w.log.Warn("github: mint the implement App token to read the merge state of pull requests on a base; they are read again",
			"repo", repo.String(), "base", base, "asked", numbers, "error", err)
		return chunkOutcome{failed: true, unminted: true, after: after, err: err}
	}
	if err != nil {
		w.log.Warn("github: read the merge state of the open pull requests on a base whose reads were asked for; their records stand as they were, and they are read again",
			"repo", repo.String(), "base", base, "asked", numbers, "timedOut", got.timedOut, "retryAfter", after, "error", err)
		return chunkOutcome{failed: true, timedOut: got.timedOut, after: after, err: err}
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
			if len(r.owed.first) != 0 {
				w.finishUnansweredBaseRead(ctx, key, r, got.contextRetryAfter, "")
				continue
			}
			w.sendBack(ctx, key, r, nil, got.contextRetryAfter, r.owed.alone, false)
			continue
		}
		var fact intake.PullRequestMergeability
		if len(r.owed.first) != 0 {
			applied, observed, err := w.takeLeasedBaseAnswer(ctx, r, got.github, answer, got.readAt)
			if errors.Is(err, errWrongBaseReadHead) && !r.owed.once {
				switch {
				case base == r.pr.Base && answer.Base.Ref != "" && answer.Base.Ref != base:
					next := w.nextPlace(r.owed, r.pr.HeadSHA, nextReadAt, got.contextRetryAfter)
					next.first = r.owed.first
					w.moveBase(key, r, next, repo, answer.Base.Ref)
					continue
				case base != r.pr.Base:
					w.finishUnansweredBaseRead(ctx, key, r, got.contextRetryAfter, storetext.Text(answer.Head.SHA))
					continue
				}
			}
			if err != nil || !applied {
				w.retireLeasedBaseRead(key, r, err, got.contextRetryAfter)
				continue
			}
			r.owed.finishFirstRead(nil)
			if answer.Merged || answer.State == "closed" {
				w.leaveBase(key, r.pull, r.owed.asked)
				continue
			}
			fact = observed
			r.pr.HeadSHA = fact.HeadSHA
		} else {
			if ended, err := w.recordReadEnd(ctx, r.pr, answer, got.readAt); ended {
				r.owed.finishFirstRead(err)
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
			fact, err = w.applyMergeabilityAnswer(ctx, r.pr, answer, got.readAt, w.mergeabilityEventID(r.pr, got.readAt))
			state := fact.MergeState
			if err != nil {
				if ctx.Err() == nil {
					w.log.Warn("github: the record did not take GitHub's merge state for a pull request owed a merge-state read",
						"issue", r.pr.Issue, "head", r.pr.HeadSHA, "repo", repo.String(), "pullRequest", r.pr.Number, "answered", string(state), "error", err)
				}
				w.missed(key, r.pull, &r.pr, r.owed, got.contextRetryAfter, false, false)
				continue
			}
		}
		next := w.nextPlace(r.owed, r.pr.HeadSHA, nextReadAt, got.contextRetryAfter)
		state := fact.MergeState
		next.alone = false
		if !r.owed.climb {
			w.log.Info(followReadLine, "issue", r.pr.Issue, "head", r.pr.HeadSHA, "attempt", next.attempt, "wait", r.owed.waitBefore(w.mergeStateWait()),
				"answered", string(state))
		}
		switch {
		case r.owed.once || answer.State != "open" || !answerIncomplete(fact):
			w.leaveBase(key, r.pull, r.owed.asked)
		case answer.Base.Ref != "" && answer.Base.Ref != base && (fact.HeadSHA == r.pr.HeadSHA || base == r.pr.Base):
			w.moveBase(key, r, next, repo, answer.Base.Ref)
		default:
			w.setOwed(key, r.pull, r.owed.asked, next)
		}
	}
	return chunkOutcome{unminted: got.contextMintFailed, after: got.contextRetryAfter, err: got.contextErr}
}

func (w *workflowRuntime) finishUnansweredBaseRead(ctx context.Context, key string, r baseReading, after time.Duration, wrongHead string) {
	applied, err := w.finishBaseReadTarget(ctx, r, record.BaseReadUnanswered, time.Time{}, func(ctx context.Context, pr *record.PullRequest) error {
		if wrongHead != "" && pr.HeadSHA == wrongHead {
			return errUnapplied
		}
		return w.recordUnreadMergeState(ctx, *pr)
	})
	if err != nil || !applied {
		w.retireLeasedBaseRead(key, r, err, after)
		return
	}
	r.owed.finishFirstRead(nil)
	w.missed(key, r.pull, &r.pr, r.owed, after, r.owed.alone, false)
}

var errWrongBaseReadHead = errors.New("the leased base read answered for another head")

func (w *workflowRuntime) takeLeasedBaseAnswer(ctx context.Context, reading baseReading, github githubrest.Client, answer githubPullRequest, at time.Time) (bool, intake.PullRequestMergeability, error) {
	prepared := reading.pr
	var follow func(context.Context) (record.PullRequest, error)
	var err error
	if !answer.Merged && answer.State == "open" {
		prepared, follow, err = w.prepareReadHead(ctx, github, reading.pr, answer)
		if err != nil {
			return false, intake.PullRequestMergeability{}, err
		}
	}
	var fact intake.PullRequestMergeability
	readAt := at
	if answer.Merged || answer.State == "closed" {
		readAt = time.Time{}
	}
	applied, err := w.finishBaseReadTarget(ctx, reading, record.BaseReadAnswered, readAt, func(ctx context.Context, pr *record.PullRequest) error {
		if ended, err := w.recordReadEnd(ctx, *pr, answer, at); ended || err != nil {
			return err
		}
		current := *pr
		if follow != nil && pr.HeadSHA == prepared.HeadSHA && pr.HeadUpdatedAt.Equal(prepared.HeadUpdatedAt) {
			current, err = follow(ctx)
			if err != nil {
				return err
			}
		}
		if head := storetext.Text(answer.Head.SHA); head != "" && head != current.HeadSHA {
			return errWrongBaseReadHead
		}
		fact, err = w.applyMergeabilityAnswer(ctx, current, answer, at, w.mergeabilityEventID(current, at))
		return err
	})
	return applied, fact, err
}

func (place baseOwed) waitBefore(unit time.Duration) time.Duration {
	if place.wait <= 0 {
		return 2 * unit
	}
	return place.wait
}

func (w *workflowRuntime) nextPlace(place baseOwed, head string, at time.Time, after time.Duration) baseOwed {
	unit := w.mergeStateWait()
	place.first = nil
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
	if keep {
		next.first = place.first
	}
	next.alone = alone
	if !place.climb {
		w.log.Warn(followReadLine, append(pullAttributes(pull, pr), "head", place.head, "attempt", next.attempt,
			"wait", place.waitBefore(w.mergeStateWait()), "answered", "no answer")...)
	}
	w.setOwed(key, pull, place.asked, next)
}

const onceMissedLine = "end the one merge-state read without applying an answer; the record stands as it was until the next read"
