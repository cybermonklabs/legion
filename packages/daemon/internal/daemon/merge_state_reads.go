package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	legionclock "github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// mergeStateLadderReads is how many times one climb of the ladder reads GitHub's merge state for a
// head GitHub answers `unknown` for, and mergeStateLadderWait how long it waits between those
// reads. GitHub computes the merge state lazily: the first read of a head it has not looked at yet
// asks it to, and answers `unknown` while it works, which is an answer about GitHub and not about
// the head. A few seconds is the usual wait, so five reads half a minute apart cover it with room
// over.
//
// Two ladders climb. A read of one pull request, for a review round or a head move on an active
// issue, climbs with reads of that pull request alone (climbMergeState, one GET /pulls/{number}
// each). A push to a base climbs with reads of every pull
// request on that base the push owes a read, in one batch: GraphQL queries that ask for those pull
// requests alone, by number, baseReadChunk to a query (climbBase, readBase), which every base of
// an installation makes one at a time, paced and held by that installation's gate (queryGate).
//
// GitHub can keep answering `unknown` after the initial climb, so ending all reads then could
// leave the record at `unknown` even after GitHub computes CONFLICTING and DIRTY. A
// climb whose fifth read still answers `unknown` is followed by more reads of the same head, each
// after a wait twice the one before, from two of the ladder's waits up to mergeStateFollowWaits of
// them - one, two, four and eight minutes, then ten minutes each - until GitHub answers a state,
// the record's head moves off the head read, or the pull request is no longer open. Those reads
// are the base's batch's (followBase): a climb of one pull request hands the pull request, as its
// last read held it, to its base (followOnBase), each pull request keeps its own ladder of waits
// there, starting from its climb or its handover, and is read once it is due and never before, in
// the same query as those due then. A pull request's reads end once GitHub answers it a state. The
// same reads follow a second read of a conflicting head whose last attempt still read no answer
// (conflict_confirm.go's conflictConfirm, queueMergeStateFollow). A request for a read that arrives
// meanwhile ends the follow's wait and starts a climb at once. The reads are held in memory, as the
// climb is: no row waits in the outbox, and a restart ends them; the daemon's start reads each
// open pull request again and queues a ladder again for each one GitHub still answers `unknown`
// for (readIssuesAtStart), which climbs and follows in turn - but for an issue in merging, for
// which that start read was its one read (ladderAtStart, classify.MergeStateReadOnce), or, where it
// failed, its base's batch makes that one read (startReadFailed), as a push to its base asks one
// read of it (queueBaseMergeStates, baseOwed.once): its head sits in GitHub's merge queue, where
// GitHub answers `unknown`. An issue can hold several pull requests, and each of these reads is of
// one pull request (pullRead, its repository and its number): its ladder, its place in its base's
// batch and its log lines, which name the issue the record holds it for. `unknown` is no answer
// about the head, so nobody is told of it, and a `blocked` answer missing part of what the round
// decides it on - `mergeable` null, no rollup of the head's checks, no count of its review requests
// (classify.MergeAnswerIncomplete) - is read again as `unknown` is. Every other answer the ladder
// gets is recorded, and what it comes to for an approved round - it ends the round, waits quietly,
// or waits and tells the architect that owns the issue and the reviewer once for that head and
// state - is classify.MergeOutcomeOf, the one place that rule is written (workflow's reviewRound,
// stuckMergeState).
//
// mergeStateLadderReads and mergeStateLadderWait have two more users, the outbox's reads of one
// pull request: the merge-queue read (merge_queue_removal.go's mergeQueueRead), which reads a pull
// request GitHub reported leaving the merge queue, and the second
// read of a head a first read found conflicting (conflict_confirm.go's conflictConfirm),
// each as this ladder reads a merge state GitHub answers `unknown`
// for. Each makes at most mergeStateLadderReads attempts, each with at most one read, and reads
// again mergeStateLadderWait (mergeStateWait) later, or after GitHub's Retry-After when that is
// longer. So a change to either number changes those reads too. mergeStateFollowWaits is the
// longest wait between two reads after a climb, and the longest a climb waits to read again after
// a read of the record that failed for an issue with a fix of its task (climbMergeState), counted
// in the ladder's waits: twenty half minutes, ten minutes. mergeStateRecordReadRetries is the most
// retries a climb makes after failed reads of the record for an issue with a fix of its task
// before it logs and gives up: eight retries (30 s, 1 m, 2 m, 4 m, 8 m, and three 10 m waits).
const (
	mergeStateLadderReads       = 5
	mergeStateLadderWait        = 30 * time.Second
	mergeStateFollowWaits       = 20
	mergeStateRecordReadRetries = 8
)

// queueMergeState is what the workflow asks for when a fact of one pull request owes a read of
// GitHub's merge state for it, pull (workflow's askMergeState, the engine's Config.ReadMergeState,
// which names the pull request by its repository and number, queueMergeStateOf): a review round
// the fact leaves waiting on GitHub's answer for the head, or ended by an approval the fact did not
// move on, a recorded technical review on a confirmed conflicting head, or a head move on an active
// issue. A push to a base asks for its reads all at once instead (queueBaseMergeStates). The
// daemon's start asks for a ladder for each open pull request of an issue outside merging whose
// start read found GitHub still computing the merge state (readIssuesAtStart, ladderAtStart). It
// queues a ladder of reads for that pull request that starts with a climb (queueMergeStateRead,
// with no pull request to follow). It only records the pull request and wakes the reader, so the
// fact's own transaction waits for no GitHub call, and a second fact of the same pull request
// queued before the reader takes it is one ladder rather than two, where a fact of another pull
// request is a ladder of its own. A runtime with no reader - the API-only daemon, and a test that
// drives the ladder itself - queues nothing.
func (w *workflowRuntime) queueMergeState(pull pullRead) {
	w.queueMergeStateRead(pull, nil)
}

// queueMergeStateOf is the engine's Config.ReadMergeState: the read of GitHub's merge state a fact
// owes one pull request, which the workflow names by its repository and number (workflow's
// askMergeState), queued on that pull request's ladder (queueMergeState).
func (w *workflowRuntime) queueMergeStateOf(pr workflow.PullRequestKey, hasFix bool) {
	w.queueMergeStateRequest(pullReadOf(pr.Repo, pr.Number), nil, hasFix)
}

// queueMergeStateFollow hands follow, the pull request as the read that hands it over held it - its
// repository, its base and the head that read was made at - to the reads of its base at once
// (queueMergeStateRead, followOnBase), on a ladder of that pull request.
// It is what the second read of a conflicting head hands over once its last attempt read no
// answer, GitHub's UNKNOWN or a read that failed, and released the first read
// (conflict_confirm.go's conflictConfirm, which attach hands this): reads of its head that follow
// GitHub's merge state as the reads after a climb that ended on `unknown` do (followBase), the
// first of them after twice the ladder's wait, with no climb before them, since the second read's
// attempts were that climb. Their CONFLICTING answer is applied as every
// read's is, so it records a first conflicting read of the head and the second read starts again.
func (w *workflowRuntime) queueMergeStateFollow(follow *record.PullRequest) {
	w.queueMergeStateRead(pullReadOf(follow.Repo, follow.Number), follow)
}

// queueMergeStateRead records that read, one pull request, is owed a ladder (mergeStateQueued) and
// wakes the reader (readMergeStates): follow is the pull request the ladder hands to the reads of
// its base at once (followOnBase), as the read that hands it over held it (queueMergeStateFollow),
// and nil for a ladder that starts with a climb (queueMergeState). Each pull request has a ladder
// of its own, and what one pull request's request asks for changes nothing another's asked for.
//
// Asking for a climb leaves the pull request in its base's reads; the climb takes it out of them,
// and when, by climbMergeState's rule. The base's reads do not wait for a climb that runs: they
// read the pull request while it is theirs, and a read of the base that took it up before the climb
// took it can still apply its answer, since readChunk checks that its batch holds the pull request
// just before it applies one. So a pull request can be read by its own climb and by its base's
// reads at once. That costs a read and nothing more: the workflow records an answer only for the
// head the record holds, and drops one read before the answer the record holds (workflow's
// mergeability). A pull request whose ladder already runs takes the request as a request for a
// read, and its ladder climbs again.
//
// A climb asked for before the reader takes the pull request outranks a follow of it asked for
// beside it, in either order: the climb reads at once and follows in turn while GitHub answers
// `unknown`, and the fact that asked for it can have moved the head off the one the follow would
// read. Of two follows of one pull request, the later one's stands. A runtime with no reader records
// nothing.
// mergeStateRequest is what a pull request in mergeStateQueued asked for: follow is the pull
// request its ladder hands to the reads of its base, or nil for a climb, and hasFix says whether
// the pull request's task has a fix (workflow's askMergeState, mergeForwardAfterFix;
// readIssuesAtStart), which scopes a climb's bounded retries after a failed read of the record
// (climbMergeState).
type mergeStateRequest struct {
	follow *record.PullRequest
	hasFix bool
}

func (w *workflowRuntime) queueMergeStateRead(read pullRead, follow *record.PullRequest) {
	w.queueMergeStateRequest(read, follow, false)
}

func (w *workflowRuntime) queueMergeStateRequest(read pullRead, follow *record.PullRequest, hasFix bool) {
	if w.mergeStates == nil || read.number == 0 {
		return
	}
	w.mergeStateMu.Lock()
	if w.mergeStateQueued == nil {
		w.mergeStateQueued = map[pullRead]mergeStateRequest{}
	}
	if queued, ok := w.mergeStateQueued[read]; follow == nil || !ok || queued.follow != nil {
		w.mergeStateQueued[read] = mergeStateRequest{follow: follow, hasFix: queued.hasFix || hasFix}
	} else if hasFix {
		queued.hasFix = true
		w.mergeStateQueued[read] = queued
	}
	w.mergeStateMu.Unlock()
	w.mergeStates.add(read)
}

// newMergeStateSet is the queue of the pull requests owed a ladder (workflowRuntime.mergeStates),
// taken in the order of their repositories and numbers.
func newMergeStateSet() *wakeSet[pullRead] {
	return newWakeSetBy(comparePullReads)
}

// readMergeStates runs a ladder for each pull request queueMergeStateRead queued, until ctx ends:
// each wake takes every one queued since the last one, in the order of their repositories and
// numbers, and runs its ladder on a goroutine of its own, so one pull request's waits hold up no
// other's. The ladder starts as the request asked (mergeStateQueued): with a climb, or by handing
// the pull request a second read handed over to its base. A pull request whose ladder is still
// climbing starts no second one, and is marked as asked again instead, whichever kind of ladder it
// asked for: the running ladder climbs once more when its climb ends (mergeStateLadder), so the
// fact that asked is answered by a read made after it, which a ladder already past its last read
// would not be. Dropping the request would leave the pull request standing at whatever the
// running ladder's last answer was, though the fact behind it - a check that concluded, a push, a
// review - is exactly what changes GitHub's answer.
//
// mergeStateRunning is that bookkeeping: a pull request is in it while its ladder runs
// (mergeStateRun). One a wake carries with no request standing in mergeStateQueued is skipped: its
// request was recorded while an earlier wake took it, and that wake took it up.
//
// It runs the reader of the bases' batches beside it for as long as it runs
// (readBaseMergeStates), since its ladders hand their follows to them.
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
		started := make(map[pullRead]mergeStateRequest, len(reads))
		for _, read := range reads {
			req, queued := w.mergeStateQueued[read]
			if !queued {
				continue
			}
			delete(w.mergeStateQueued, read)
			if run, running := w.mergeStateRunning[read]; running {
				run.asked = true
				run.hasFix = run.hasFix || req.hasFix
				select {
				case run.wake <- struct{}{}:
				default:
				}
				continue
			}
			w.mergeStateRunning[read] = &mergeStateRun{hasFix: req.hasFix, wake: make(chan struct{}, 1)}
			started[read] = req
		}
		w.mergeStateMu.Unlock()
		for _, read := range reads {
			if req, start := started[read]; start {
				go w.mergeStateLadder(store.ForConcurrentWorker(ctx), read, req)
			}
		}
	}
}

// mergeStateRun is one running ladder's bookkeeping (workflowRuntime.mergeStateRunning): asked is
// whether a request for a read arrived since its climb began, hasFix is whether the issue's task
// has a fix for that next climb, and wake ends a climb's wait after a failed read of the record
// for that request (climbWait). wake holds one signal at most: readMergeStates sends it without
// blocking and mergeStateEnds drains it as it takes the request up, both under mergeStateMu, so a
// request a climb answers leaves no signal behind to cut a later wait short.
type mergeStateRun struct {
	asked  bool
	hasFix bool
	wake   chan struct{}
}

// mergeStateLadder runs read's ladder: it climbs (climbMergeState) - or, when follow names a pull
// request, hands it to its base's reads at once instead (queueMergeStateFollow) - hands the pull
// request a climb ended on `unknown` for to its base's reads (followOnBase), and climbs again for
// as long as something asked for another climb (mergeStateEnds); it leaves read unmarked as running
// when it returns.
func (w *workflowRuntime) mergeStateLadder(ctx context.Context, read pullRead, req mergeStateRequest) {
	follow, hasFix := req.follow, req.hasFix
	for {
		if follow == nil {
			follow = w.climbMergeState(ctx, read, hasFix)
		}
		if follow != nil {
			w.followOnBase(*follow)
		}
		var end bool
		end, hasFix = w.mergeStateEnds(ctx, read)
		if end {
			return
		}
		follow = nil
	}
}

// mergeStateEnds says whether read's ladder ends here, and is the one place the mark is taken off:
// it ends unless a request arrived while the climb ran and ctx is still live, and it is read under
// the lock readMergeStates marks under, so a request made during the last read is either marked
// before this reads it - and climbs - or arrives after the mark is gone and starts a ladder of its
// own. Its second answer is the fix context of that next climb.
func (w *workflowRuntime) mergeStateEnds(ctx context.Context, read pullRead) (bool, bool) {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	if run := w.mergeStateRunning[read]; run != nil && run.asked && ctx.Err() == nil {
		hasFix := run.hasFix
		run.asked = false
		select {
		case <-run.wake:
		default:
		}
		return false, hasFix
	}
	delete(w.mergeStateRunning, read)
	return true, false
}

// climbMergeState reads GitHub's merge state for read's pull request, the open pull request read
// names, until GitHub answers with one the round can decide on, at most mergeStateLadderReads
// times, mergeStateLadderWait apart.
// GitHub's `unknown` says it is still computing the state, and a `blocked` answer missing part of
// what the round decides it on - mergeability not computed, no rollup of the head's checks, no
// count of its review requests (classify.MergeAnswerIncomplete) - is no more of an answer, so the
// climb asks again for each; every other answer, the read finding no open pull request among
// them, is an answer, and the climb ends on it and answers nil. Below, `unknown` stands for both.
// After the last `unknown` it ends too, and answers the pull request that read was made of, as
// readMergeState holds it, which the ladder then hands to its base's reads (followOnBase) with no
// read of the record between the two. A read that fails - the record's read, or GitHub's, which
// answers 403 for up to an hour once the implement App's REST budget is spent - ends the climb as
// well. After an `unknown` it answers the pull request the last `unknown` was read of, so the head
// goes to its base's reads as after the last read, and they read it until GitHub answers it a
// state, as they keep a pull request whose read fails owed (readBase): a failed read says nothing
// of the head, and GitHub has already answered that it is still computing it.
// A read that fails before any `unknown` answers the pull request the record holds, on its own
// base, when no base's reads hold the pull request yet, so those reads read it until GitHub
// answers: a round that waits quietly on the head has no event coming that would read it again.
// Where a base's reads already hold the pull request it answers nil, and they read it on their own
// ladder. A read that fails on the record's read answers nil, as there is no pull request to hand.
// A read GitHub answered whose answer the record did not take (errUnapplied: the database failed
// the write) ends the climb and answers that read's pull request, whatever GitHub answered, so its
// base's reads read it again on its ladder: the record still holds what it held before, and nothing
// else would read the head again until its next event.
//
// The one case is a read of the record that fails before any `unknown` while no base's reads hold
// pull request, for a task with a fix (hasFix): there is no pull request to hand, and
// nobody else owes the head a read. The climb keeps the read it owes and makes it again up to
// mergeStateRecordReadRetries times: it logs each failure and waits, the ladder's wait after the
// first failure and twice the one before after each failure that follows it, up to
// mergeStateFollowWaits of the ladder's waits (climbWait). After mergeStateRecordReadRetries
// retries, the next failed read of the record logs that the retry bound was reached and ends the
// climb with nil. A request for a read of the issue ends the wait, before it or during it, and the
// climb answers nil, so the ladder climbs again at once (mergeStateEnds): once the database is
// back, the read the request asked for is not held behind the rest of a wait of up to
// mergeStateFollowWaits of the ladder's. ctx's end ends the wait and the ladder. Such a failed
// read is none of the climb's mergeStateLadderReads reads. For an issue with no fix of its task,
// a failed read of the record ends the climb with nil, since there is no pull request to hand.
// The climb takes the pull request out of its base's reads once: after its first read, when GitHub
// answered and the record took the answer, or the record held no open pull request to read, and
// only under the request the base held the pull request under when the climb began (leaveBase). It
// does not take it out when it is asked, or before that read: a first read that fails has nothing
// to hand back, and a pull request its base followed would then be read by nobody until its next
// event. A request put in while the first read ran - a push to the base,
// whose own read reads the head after that push, where the first read may have read it before -
// stands.
func (w *workflowRuntime) climbMergeState(ctx context.Context, read pullRead, hasFix bool) *record.PullRequest {
	key, asked := w.heldUnder(read)
	var unknown *record.PullRequest
	var backoff time.Duration
	var recordFailures int
	for attempt := 1; ; {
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
			// A read that fails before any `unknown` hands the record's pull request to its base's
			// reads when no base holds it yet: nothing else would read the head until its next
			// event, and a round that waits quietly on it has none coming.
			// A base that already holds it reads it on its own ladder.
			handed := unknown
			if handed == nil && key == "" {
				if pr == nil && hasFix {
					if recordFailures < mergeStateRecordReadRetries {
						// The record's read failed for an issue with a fix of its task, so there
						// is no pull request to hand and no base reads the issue: retry up to
						// mergeStateRecordReadRetries times.
						recordFailures++
						backoff = min(max(2*backoff, w.mergeStateWait()), mergeStateFollowWaits*w.mergeStateWait())
						w.log.Warn("read GitHub's merge state for an issue whose read was asked for; the record's read failed, and the read is made again after the wait",
							append(pullAttributes(read, nil), "read", attempt, "retry", recordFailures, "bound", mergeStateRecordReadRetries, "wait", backoff, "error", err)...)
						if !w.climbWait(ctx, read, backoff) {
							return nil
						}
						continue
					}
					w.log.Warn("read GitHub's merge state for an issue whose read was asked for; the record's read failed at the retry bound, and the record stands as it was until the next read",
						append(pullAttributes(read, nil), "read", attempt, "retries", recordFailures, "bound", mergeStateRecordReadRetries, "error", err)...)
					return nil
				}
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
		attempt++
		select {
		case <-ctx.Done():
			return nil
		case <-w.ladderClock().After(w.mergeStateWait()):
		}
	}
}

// climbWait waits wait before a climb makes again the read of the record that failed
// (climbMergeState), and says whether to make that read: false once a request for a read of the
// pull request has arrived, before the wait or during it, since the ladder then climbs at once
// (mergeStateEnds), and false when ctx ends.
func (w *workflowRuntime) climbWait(ctx context.Context, read pullRead, wait time.Duration) bool {
	w.mergeStateMu.Lock()
	run := w.mergeStateRunning[read]
	asked := run != nil && run.asked
	var wake chan struct{}
	if run != nil {
		wake = run.wake
	}
	w.mergeStateMu.Unlock()
	if asked {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-wake:
		return false
	case <-w.ladderClock().After(wait):
		return true
	}
}

// followOnBase hands pr, the pull request as the read before it held it - a climb whose last read
// GitHub answered `unknown` for, a second read of a conflict that read no answer, or a start read
// that failed - to the reads of the base it is on (queueBaseReads, as a follow), under its own
// repository and number, so a follow of one pull request replaces no follow of another's: those
// reads read its head again on the follow's waits, in one query with every other pull request of
// that base GitHub still answers `unknown` for, until GitHub answers a state.
// It reads no record of its own, since the read before it has just read one: a failed read
// here would leave the head unread until its next event, where the base's reads keep a pull request
// whose record read fails owed and read it at its next turn (readBase). Their first read of it
// checks the record, and ends the follow on its end line once the record no longer holds the pull
// request open at that head.
func (w *workflowRuntime) followOnBase(pr record.PullRequest) {
	repository, err := w.baseRepository(pr)
	if err != nil {
		w.log.Warn("github: hand a head GitHub answers unknown for to the reads of its base; nothing reads it again until its next event",
			"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "head", pr.HeadSHA, "error", err)
		return
	}
	w.queueBaseReads(repository, pr.Base, []baseRequest{{pull: pullReadOf(pr.Repo, pr.Number), head: pr.HeadSHA}}, false)
}

// readOnceOnBase puts pr, an open pull request of an issue in merging, in the batch of the base it
// is on as one read (baseOwed.once), as a push to that base asks it for an issue in merging
// (queueBaseMergeStates): the start read of an issue in merging was to be its one read, and it
// failed (startReadFailed). Like followOnBase it reads no record of its own.
func (w *workflowRuntime) readOnceOnBase(pr record.PullRequest) {
	repository, err := w.baseRepository(pr)
	if err != nil {
		w.log.Warn("github: hand the one read of a merging head whose start read failed to the reads of its base; nothing reads it again until its next event",
			"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "head", pr.HeadSHA, "error", err)
		return
	}
	w.queueBaseReads(repository, pr.Base, []baseRequest{{pull: pullReadOf(pr.Repo, pr.Number), once: true}}, true)
}

// baseRepository returns the serving repository for a pull request with a named base.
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

// followed is pr, the record's pull request as a read of GitHub took it up, as the reads of its
// base follow it (followOnBase): at the head the record held, which is the head that read was made
// at, and on the base GitHub's answer pull names, which that read's apply records too - or on the
// record's own base when GitHub named none, as a read that failed names none.
func followed(pr record.PullRequest, pull githubPullRequest) record.PullRequest {
	if pull.Base.Ref != "" {
		pr.Base = pull.Base.Ref
	}
	return pr
}

// mergeStateWait is how long the ladder waits between reads of a head GitHub is still computing
// the merge state of, the unit the reads after it (followBase) and a climb's reads again after a
// read of the record that failed (climbMergeState) wait in, and how long the outbox's merge-queue
// read and second conflict read wait before they read again (mergeQueueRead, conflictConfirm,
// which attach hands this wait): mergeStateLadderWait, which a test shortens through the runtime's
// own field.
func (w *workflowRuntime) mergeStateWait() time.Duration {
	if w.mergeStateRetry > 0 {
		return w.mergeStateRetry
	}
	return mergeStateLadderWait
}

// ladderClock is the runtime-owned clock for the merge-state ladders, the real clock when none is
// set. REST and GraphQL ladder answers share its timestamps because the workflow drops an answer
// older than the one it holds: a fake-clock answer must not be dropped for its distance from real
// time. readIssuePullRequest keeps its real timestamp unless a whole GraphQL answer replaces both
// answer and timestamp. readMergeState uses the ladder clock. HTTP and token contexts, GraphQL
// elapsed-time measurement and timeout classification, installation pacing and rate-limit holds
// stay real: those bounds and waits are GitHub's, not the ladders'.
func (w *workflowRuntime) ladderClock() legionclock.Clock {
	if w.mergeStateClock == nil {
		return legionclock.Real()
	}
	return w.mergeStateClock
}

// errUnapplied marks a read GitHub answered whose answer the record did not take: the fact that
// carries it failed (applyMergeability), as a write the database fails fails it. The record holds
// what it held before the read, so the pull request is owed a read still.
var errUnapplied = errors.New("the record did not take GitHub's answer")

// readMergeState reads the pull request of read from GitHub and records a merge or applies its
// mergeability answer, as the per-issue read does. It answers the applied merge state, whether
// that answer needs another read (answerIncomplete), and the record after following GitHub's
// open head, with the base GitHub answered for (followed). The pull request is looked up by its
// repository and number. No recorded open pull request, or a successfully recorded merge,
// answers record.MergeStateUnread, complete, and no pull request, so no climb or follow remains.
// An answer whose apply failed returns the pull request and an error that is errUnapplied,
// leaving it owed a read.
//
// A merged answer records GitHub's merge and ends the read. Otherwise the read follows an open
// newer head first, behind followHead's lifecycle and transaction fences. The mergeability fact
// names the head GitHub answered for, which the engine records only while the record still holds
// it: a webhook or another read can move it while this read waits.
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
		// The pull request the record holds, on the base it records, so a climb whose first read
		// fails can hand the head to its base's reads (climbMergeState).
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
	if pull.Merged {
		if err := w.recordReadMerge(ctx, current, pull, "merged:"+w.mergeabilityEventID(current, answeredAt)); err != nil {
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

// pullAttributes are the attributes of a log line of read's pull request: its repository and number,
// and the issue the record holds it for where the line has pr, the record's row of it.
func pullAttributes(read pullRead, pr *record.PullRequest) []any {
	attributes := []any{"repo", read.repo, "pullRequest", read.number}
	if pr != nil {
		attributes = append(attributes, "issue", pr.Issue)
	}
	return attributes
}
