package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	legionclock "github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// open pull request whose record still owes such a read (startReadOwed) and queues a ladder again
// for each one GitHub still answers `unknown` for (readIssuesAtStart), which climbs and follows in
// turn - but for an issue in merging, for which that start read was its one read (ladderAtStart,
// classify.MergeStateReadOnce), or, where it failed, its base's batch makes that one read
// (startReadFailed), as a push to its base asks one read of it (queueBaseMergeStates,
// baseOwed.once): its head sits in GitHub's merge queue, where GitHub answers `unknown`. An issue
// can hold several pull requests, and each of these reads is of

const (
	mergeStateLadderReads = 5
	mergeStateLadderWait  = 30 * time.Second
	mergeStateFollowWaits = 20
)

func (w *workflowRuntime) queueMergeState(pull pullRead) {
	w.queueMergeStateRead(pull, nil)
}

func (w *workflowRuntime) queueMergeStateOf(pr workflow.PullRequestKey) {
	w.queueMergeState(pullReadOf(pr.Repo, pr.Number))
}

func (w *workflowRuntime) queueMergeStateFollow(follow *record.PullRequest) {
	w.queueMergeStateRead(pullReadOf(follow.Repo, follow.Number), follow)
}

func (w *workflowRuntime) queueMergeStateRead(read pullRead, follow *record.PullRequest) {
	if w.mergeStates == nil || read.number == 0 {
		return
	}
	w.mergeStateMu.Lock()
	if w.mergeStateQueued == nil {
		w.mergeStateQueued = map[pullRead]*record.PullRequest{}
	}
	if queued, ok := w.mergeStateQueued[read]; follow == nil || !ok || queued != nil {
		w.mergeStateQueued[read] = follow
	}
	w.mergeStateMu.Unlock()
	w.mergeStates.add(read)
}

func newMergeStateSet() *wakeSet[pullRead] {
	return newWakeSetBy(comparePullReads)
}

func (w *workflowRuntime) readMergeStates(ctx context.Context) {
	go w.readBaseMergeStates(ctx)
	for {
		reads, ok := w.mergeStates.take(ctx)
		if !ok {
			return
		}
		w.mergeStateMu.Lock()
		if w.mergeStateRunning == nil {
			w.mergeStateRunning = map[pullRead]*mergeStateRun{}
		}
		started := make(map[pullRead]*record.PullRequest, len(reads))
		for _, read := range reads {
			follow, queued := w.mergeStateQueued[read]
			if !queued {
				continue
			}
			delete(w.mergeStateQueued, read)
			if run, running := w.mergeStateRunning[read]; running {
				run.asked = true
				continue
			}
			w.mergeStateRunning[read] = &mergeStateRun{}
			started[read] = follow
		}
		w.mergeStateMu.Unlock()
		for _, read := range reads {
			if follow, start := started[read]; start {
				go w.mergeStateLadder(pg.Worker(ctx, pg.ClassOutbox), read, follow)
			}
		}
	}
}

type mergeStateRun struct {
	asked bool
}

func (w *workflowRuntime) mergeStateLadder(ctx context.Context, read pullRead, follow *record.PullRequest) {
	for {
		if follow == nil {
			follow = w.climbMergeState(ctx, read)
		}
		if follow != nil {
			w.followOnBase(*follow)
		}
		if w.mergeStateEnds(ctx, read) {
			return
		}
		follow = nil
	}
}

func (w *workflowRuntime) mergeStateEnds(ctx context.Context, read pullRead) bool {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	if run := w.mergeStateRunning[read]; run != nil && run.asked && ctx.Err() == nil {
		run.asked = false
		return false
	}
	delete(w.mergeStateRunning, read)
	return true
}

func (w *workflowRuntime) climbMergeState(ctx context.Context, read pullRead) *record.PullRequest {
	key, asked := w.heldUnder(read)
	var unknown *record.PullRequest
	for attempt := 1; ; attempt++ {
		state, incomplete, pr, err := w.readMergeState(ctx, read)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, errUnapplied) {
				w.log.Warn("github: the record did not take GitHub's merge state for an issue whose read was asked for; the reads of its base read it again",
					append(pullAttributes(read, pr), "head", pr.HeadSHA, "read", attempt, "answered", string(state), "error", err)...)
				return pr
			}
			handed := unknown
			if handed == nil && key == "" {
				handed = pr
			}
			w.log.Warn("read GitHub's merge state for an issue whose read was asked for; the record stands as it was until the next read",
				append(pullAttributes(read, pr), "read", attempt, "handedToBase", handed != nil, "error", err)...)
			if pr != nil {
				w.readFailed(ctx, *pr)
			}
			return handed
		}
		if attempt == 1 {
			w.leaveBase(key, read, asked)
		}
		if !incomplete {
			return nil
		}
		unknown = pr
		if attempt >= mergeStateLadderReads {
			return unknown
		}
		select {
		case <-ctx.Done():
			return nil
		case <-w.ladderClock().After(w.mergeStateWait()):
		}
	}
}

func (w *workflowRuntime) followOnBase(pr record.PullRequest) {
	repository, err := w.baseRepository(pr)
	if err != nil {
		w.log.Warn("github: hand a head GitHub answers unknown for to the reads of its base; nothing reads it again until its next event",
			"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "head", pr.HeadSHA, "error", err)
		return
	}
	w.queueBaseReads(repository, pr.Base, []baseRequest{{pull: pullReadOf(pr.Repo, pr.Number), head: pr.HeadSHA}}, false)
}

func (w *workflowRuntime) readOnceOnBase(pr record.PullRequest) {
	repository, err := w.baseRepository(pr)
	if err != nil {
		w.log.Warn("github: hand the one read of a merging head whose start read failed to the reads of its base; nothing reads it again until its next event",
			"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "head", pr.HeadSHA, "error", err)
		return
	}
	w.queueBaseReads(repository, pr.Base, []baseRequest{{pull: pullReadOf(pr.Repo, pr.Number), once: true}}, true)
}

func (w *workflowRuntime) baseRepository(pr record.PullRequest) (ghrepo.Repository, error) {
	repository, err := ghrepo.Parse("the pull request's repository", pr.Repo)
	if err != nil {
		return ghrepo.Repository{}, err
	}
	if pr.Base == "" {
		return ghrepo.Repository{}, fmt.Errorf("neither the record nor GitHub names a base of pull request #%d", pr.Number)
	}
	return w.repositories.serving(repository), nil
}

func followed(pr record.PullRequest, pull githubPullRequest) record.PullRequest {
	if pull.Base.Ref != "" {
		pr.Base = pull.Base.Ref
	}
	return pr
}

func (w *workflowRuntime) mergeStateWait() time.Duration {
	if w.mergeStateRetry > 0 {
		return w.mergeStateRetry
	}
	return mergeStateLadderWait
}

func (w *workflowRuntime) ladderClock() legionclock.Clock {
	if w.mergeStateClock == nil {
		return legionclock.Real()
	}
	return w.mergeStateClock
}

var errUnapplied = errors.New("the record did not take GitHub's answer")

func (w *workflowRuntime) readMergeState(ctx context.Context, read pullRead) (record.MergeState, bool, *record.PullRequest, error) {
	ctx = githubrate.WithCaller(ctx, callerMergeStateReads)
	recorded, err := w.pullRequestRow(ctx, read)
	if err != nil {
		return record.MergeStateUnread, false, nil, err
	}
	if recorded == nil || recorded.State != record.PullRequestOpen {
		return record.MergeStateUnread, false, nil, nil
	}
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	github, pull, err := w.readPullRequest(bounded, *recorded)
	answeredAt := w.ladderClock().Now().UTC()
	cancel()
	if err != nil {
		return record.MergeStateUnread, false, recorded, fmt.Errorf("read pull request %s#%d and its merge state: %w", recorded.Repo, recorded.Number, err)
	}
	current, readAt := *recorded, answeredAt
	if !pull.Merged {
		current, err = w.followHead(ctx, github, *recorded, pull)
		if err != nil {
			w.log.Warn("follow the head GitHub shows for a merge-state read; this read judges it at the recorded head",
				"repo", recorded.Repo, "pullRequest", recorded.Number, "issue", recorded.Issue, "error", err)
		}
		pull, readAt = w.readMergeabilityAnswer(ctx, current, pull, readAt)
	}
	if ended, err := w.recordReadEnd(ctx, current, pull, answeredAt); ended {
		if err != nil {
			return record.MergeStateUnread, false, &current, fmt.Errorf("%w: %w", errUnapplied, err)
		}
		return record.MergeStateUnread, false, nil, nil
	}
	pr := followed(current, pull)
	fact, err := w.applyMergeabilityAnswer(ctx, github, current, pull, readAt, w.mergeabilityEventID(current, answeredAt))
	if err != nil {
		return fact.MergeState, answerIncomplete(fact), &pr, fmt.Errorf("%w: %w", errUnapplied, err)
	}
	return fact.MergeState, answerIncomplete(fact), &pr, nil
}

func pullAttributes(read pullRead, pr *record.PullRequest) []any {
	attributes := []any{"repo", read.repo, "pullRequest", read.number}
	if pr != nil {
		attributes = append(attributes, "issue", pr.Issue)
	}
	return attributes
}
