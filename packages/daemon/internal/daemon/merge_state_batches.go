package daemon

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// baseRead is one base's batch of merge-state reads (workflowRuntime.baseReads): the repository
// as GitHub serves it and the base branch; owed, each pull request on that base owed a read, by
// the pull request itself (pullRead, baseOwed), since an issue can hold several pull requests and
// one pull request's place in the batch is no other's; climb, whether a request for a climb
// arrived since the ladder last took one up (baseLadderNext); and wake, which tells a follow's wait
// that the batch changed, so that it checks again whether a climb was asked, nothing is owed any
// more, or a read falls due sooner (baseFollowWait). A wake is no request: a wait that finds none
// of those goes on waiting. A baseRead stands in baseReads from the request that starts its ladder
// until that ladder ends, so a base has one ladder at a time, and the ladder ends only once nothing
// is owed: every owed pull request was answered a state, closed, moved its head off the one its
// reads follow, or left for another ladder. GitHub's rate limit and the pace of the queries are the
// installation's, not the base's (queryGate).
type baseRead struct {
	repo  ghrepo.Repository
	base  string
	owed  map[pullRead]baseOwed
	climb bool
	wake  chan struct{}
}

// baseOwed is one pull request's place in its base's batch: head, the head its reads follow, ""
// until a read found GitHub answering `unknown` for it; climb, whether it is in a climb, which a
// request for one puts it in and which reads the head the record holds whatever head the follow
// reads, so a push to the base that arrives while the pull request is followed keeps the follow and
// adds its own reads; climbed, the climb's reads of it so far, up to mergeStateLadderReads; asked,
// the number of the request that last put it there (workflowRuntime.baseAsks, never reused), so a
// read that took the pull request up before a later request changes nothing that request put;
// alone, whether a query that asked for it alone failed, which has it asked for alone until GitHub
// answers it, so a pull request GitHub cannot answer in time costs no other its read; and its own
// ladder of reads after its climb or its handover:
// attempt, the reads on that ladder so far, wait, the wait before the
// next one, and due, when that one is due. A pull request is read on its ladder no sooner than it
// is due, and a climb of other pull requests leaves its ladder as it is. once is a place owed one
// read rather than a climb: a push to the base of an issue in merging
// (classify.MergeStateReadOnce), whose head sits in GitHub's merge queue, where GitHub answers
// `unknown` while it is queued, or the start read of such an issue, which failed and so read
// nothing (startReadFailed). It is in a climb, so the batch reads it at its next read. After that
// read it leaves the batch whatever it came to - a state, a `blocked` answer missing part of what
// the round decides it on (answerIncomplete), an answer the record did not take, or an answer that
// left it out (readChunk, missed) - except GitHub's `unknown`, after which it is a follow of the
// head that read was made at, its first read two of the ladder's waits on: GitHub can compute a
// conflict on that head afterwards, and no event of the pull request would read it. So a queued
// head costs its one read and then a follow read one, two, four and eight minutes on and every ten
// minutes after, until GitHub answers a state, its head moves or it merges or closes; a push to the
// base while it is followed starts no climb and adds at most the one read that answers it
// (queueBaseReads). A failed query, a rate limit, or a token the implement App could not mint
// leaves that read owed. The place goes on along its climb and then its ladder until a query of
// the batch is answered (missed). A climb or a follow outranks it (queueBaseReads).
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

// baseReadKey is the key of base of repo among the runtime's base reads: GitHub compares names
// without case, and a branch name holds no colon.
func baseReadKey(repo ghrepo.Repository, base string) string {
	return strings.ToLower(repo.String()) + ":" + base
}

// queueBaseMergeStates is what the workflow asks for on the commit of a push to base of repo
// (workflow's basePush, the engine's Config.ReadBaseMergeStates): a read of GitHub's merge state
// for each of reads, the pull requests on that base the push owes a read, each named by its
// repository and number (pullRead), which a push onto the base can turn behind or conflicting with
// it while GitHub sends no event of the pull request itself. Two
// pull requests of one issue on the base are two reads, whichever repository they are of. They are
// read in one batch, a climb of the base's reads (queueBaseReads): GraphQL queries of baseReadChunk
// pull requests each, asked for by number, rather than one GET /pulls/{number} of each. A read
// marked Once, an issue in merging, is owed one read rather than a climb (baseOwed.once,
// classify.MergeStateReadOnce). It only records the pull requests and wakes the reader, so the
// push's own transaction waits for no GitHub call, and a runtime with no reader queues nothing. A
// pull request the record holds no row of by the time the batch reads it leaves the batch unread
// (readBase).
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

// baseRequest is one pull request a request puts in the batch of its base's reads (queueBaseReads):
// the head its reads follow, "" where the request names none, and whether it is owed one read rather
// than a climb (baseOwed.once), which only a climb's request asks.
type baseRequest struct {
	pull pullRead
	head string
	once bool
}

// queueBaseReads puts each requested pull request in the batch for base of repo, removing it from
// any other batch.
// It asks that batch's ladder for a climb or a follow. A follow starts the head's own ladder,
// then, its first read two of the ladder's waits on, whatever the other owed pull requests' ladders
// stand at (baseOwed). A climb asked for a pull request the batch already follows keeps the head it
// follows. A ladder that is not running starts (readBaseMergeStates); one that is is woken under
// the lock it reads its requests under, so it takes up a climb at once and a follow when it falls
// due. It only records and wakes (putLocked).
//
// A request owed one read (baseRequest.once), asked for with a climb, is owed one read instead
// (baseOwed.once). A climb or a follow outranks one read, in either order: each reads the head as
// that read would, and goes on reading it while GitHub answers `unknown` or another answer the
// readers read again (answerIncomplete). So a climb or a follow asked for a pull request owed one
// read makes it a climb or a follow, and one read asked for a pull request the batch already climbs
// or follows leaves it as it stands, under a new request, so that a read already in flight, made
// before the request, does not take it out of the batch, and a read made after the request
// answers it (leaveBase, setOwed).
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
				// The one read it was owed is this request's to make now, as a climb or a follow.
				place = baseOwed{}
			}
			if head != "" {
				place.head = head
			}
			if climb {
				// A climb asked again starts again: the fact that asked is answered by reads made
				// after it.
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

// putLocked puts pull, one pull request, in the batch of base of repo at place, out of any other
// batch it was in, under a new request (workflowRuntime.baseAsks), which place then names, and asks
// the batch's ladder for a climb when place is in one. A ladder that runs is woken; one that does
// not is to be started, which putLocked answers with the batch's key, and which the caller does
// once it has let the lock go (baseWake.add). Under mergeStateMu, so that each caller
// (queueBaseReads, moveBase) makes its own check and this placement in one step.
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

// batchLocked is the batch of base of repo, made when none stands, and whether one stood, which is
// whether its ladder is already running. Under mergeStateMu.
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

// leaveBaseLocked takes pull out of the batch it is owed a read in, if any, under mergeStateMu:
// another batch takes it (putLocked), or the request that put it there is no longer owed a read
// (leaveBase). A batch left with no pull request is woken, so its follow ends rather than wait to
// read nothing.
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

// ownsLocked says whether key's batch still holds pull under the request asked, under
// mergeStateMu.
func (w *workflowRuntime) ownsLocked(key string, pull pullRead, asked uint64) bool {
	read := w.baseReads[key]
	return read != nil && w.baseReadOf[pull] == key && read.owed[pull].asked == asked
}

// owns says whether key's batch still holds pull at all: a read that took it up applies no answer
// of it once a climb of its own has taken it, or another batch has.
func (w *workflowRuntime) owns(key string, pull pullRead) bool {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	return w.baseReadOf[pull] == key
}

// heldUnder is the batch that holds pull and the number of the request it holds it under, "" and
// 0 when no batch does: what a climb notes as it begins, and later hands leaveBase, which takes the
// pull request out only while that request stands (climbMergeState).
func (w *workflowRuntime) heldUnder(pull pullRead) (key string, asked uint64) {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	key = w.baseReadOf[pull]
	if read := w.baseReads[key]; read != nil {
		asked = read.owed[pull].asked
	}
	return key, asked
}

// leaveBase takes pull out of key's batch when the request that put it there was asked, the one a
// read took it up under: GitHub answered it a state, the record or GitHub no longer holds it open
// at the head its reads follow, or a climb of its own reads it now (climbMergeState). A later
// request stands.
func (w *workflowRuntime) leaveBase(key string, pull pullRead, asked uint64) {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	if w.ownsLocked(key, pull, asked) {
		w.leaveBaseLocked(pull)
	}
}

// moveBase moves pull from key's batch to the batch of base of repo at place, its own ladder with
// it, when the request that put it in key's was place.asked: GitHub's read of the pull request
// names that base now, so its reads go on there. The check and the move are one step under
// mergeStateMu: a newer request for the pull request - a climb of its own, or the head that climb
// handed over to a batch - either lands before it, and the move does nothing, or after it, and
// stands. So no move decided on an older read puts back a head a newer one replaced.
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

// setOwed sets pull's place in key's batch to place, when the request that put it there was
// asked. A later request stands.
func (w *workflowRuntime) setOwed(key string, pull pullRead, asked uint64, place baseOwed) {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	if w.ownsLocked(key, pull, asked) {
		w.baseReads[key].owed[pull] = place
	}
}

// readBaseMergeStates runs a ladder for each base queueBaseReads started one for, until ctx ends,
// each on a goroutine of its own, so one base's waits hold up no other's. Every GitHub call a
// ladder makes counts as callerMergeStateReads', as the per-issue ladder's do (readMergeState).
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
			go w.baseLadder(store.ForConcurrentWorker(ctx), key)
		}
	}
}

// baseLadder runs key's batch ladder: a climb while a pull request is in one (climbBase), and the
// reads that follow each owed pull request on its own ladder (followBase), for as long as anything
// is owed (baseLadderNext).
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

// baseLadderNext takes up a climb key's batch was asked for, and says whether to climb - one was
// asked, or a pull request is still in one - and whether the ladder goes on. It ends the ladder -
// takes the batch out of baseReads - only when nothing is owed or ctx has ended: an owed pull
// request is read until it is answered or leaves, and no wake, timely or late, ends its reads. It
// is read under the lock queueBaseReads records under, so a request is either taken up by this
// ladder or starts a ladder of its own.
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

// anyClimbing says whether a pull request read owes is in a climb. Under mergeStateMu.
func anyClimbing(read *baseRead) bool {
	for _, place := range read.owed {
		if place.climb {
			return true
		}
	}
	return false
}

// climbBase reads key's batch, mergeStateLadderWait apart, while a pull request it owes is in a
// climb, as climbMergeState reads one pull request: each pull request in a climb is read up to
// mergeStateLadderReads times, until GitHub answers it a state, and then, still `unknown` or never
// answered, goes on to its own ladder of reads, the first of them two of the ladder's waits after
// its climb's last read (nextPlace). A read that fails counts as a read that answered nothing:
// every owed pull request stays owed, those requested while it ran among them. The same reads take
// the other owed pull requests already due on their ladders, and no others. Whether a pull request
// is still in a climb is read under the lock queueBaseReads records under, so a climb asked while
// the read ran is read at the next step.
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

// The lines the reads after a climb log (followBase): one for each pull request each read answers
// or fails for, with its wait (readChunk, missed), and one for each pull request whose reads end
// because the record no longer holds it open at the head they read (readBase).
const (
	followReadLine = "github: a merge state read after the ladder"
	followEndLine  = "github: the merge state reads after the ladder end: the pull request is no longer open at the head they read"
)

// followBase reads the pull requests key's batch owes again, each on its own ladder:
// GitHub can keep answering `unknown` after a climb ends, and further reads are needed to record
// the state it computes later. A pull request's first read after its climb, or after it was handed
// over, falls due two of the ladder's waits (mergeStateWait, which a test shortens) on, and each next one
// twice as long after the one before, up to mergeStateFollowWaits of them; it is read once it is
// due and never before, in the same query as the others due then, later when the installation's
// gate holds or paces it (queryGate). Each read is logged with its wait and what GitHub answered
// (readBase), and applied as every read's is, so a CONFLICTING answer goes through the two
// conflict-confirmation reads as any read's does.
//
// A pull request's reads end when GitHub answers it a state, or when the record no longer holds
// it open at the head they follow, which is logged. The follow returns when a climb is asked or
// nothing is owed any more, before a wait or during it (baseFollowWait), since the ladder then
// climbs or ends (baseLadderNext), and when ctx ends. A read that fails is logged and followed by
// the next wait, since the record follows GitHub only while something reads it. It is held in
// memory, and a restart ends it; the daemon's start read queues a ladder for a head GitHub still
// answers `unknown` for (readIssuesAtStart), which climbs and follows in turn.
func (w *workflowRuntime) followBase(ctx context.Context, key string) {
	for w.baseFollowWait(ctx, key) {
		w.readBase(ctx, key)
	}
}

// baseFollowWait waits for the first owed pull request of key's batch to fall due, and says whether
// to read: false once a climb is asked of the batch, a pull request is in one, or nothing is owed
// in it, before the wait or during it, and false when ctx ends. A wake only has it look again: at a
// climb asked, at nothing owed, and at a pull request handed over that falls due sooner. A wake
// that arrives after the request it was sent for was taken up leaves it waiting for the same read.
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

// firstDue is the soonest moment an owed pull request of read on its ladder falls due, now for
// one with no due time yet. Under mergeStateMu, with nothing in a climb.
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

// baseReading is one owed pull request a read of its base's batch reads: its place in the batch and
// the pull request the record holds open, whose issue its log lines name.
type baseReading struct {
	pull pullRead
	owed baseOwed
	pr   record.PullRequest
}

// readBase reads key's batch once: each owed pull request in a climb, and each other one due on its
// ladder, none before it is due.
//
// It first reads the record of each owed pull request, by its repository and number. One whose
// record no longer holds it open, or holds it at another head than the one its reads follow with no
// climb asked since, leaves the batch unread, logged as the end of its reads when it was on its
// ladder. One whose record read fails stays owed and is read at its next turn.
//
// It then asks GitHub's GraphQL API for the rest by number, one query at a time from one queue:
// each one a query that asked for it alone failed for in a query of its own, until GitHub answers
// it, and the others baseReadChunk to a query (queryChunk), and applies each query's answers as
// they come, so one query that fails costs the others nothing (readChunk). A query of several that
// ran out of GitHub's time (queryTimedOut) puts each of its pull requests at the front of the
// queue, one to a query, and one that fails alone is asked for alone from then on; any other
// failed query - a 5xx GitHub answers at once, a refusal, no answer - is a read that answered
// nothing, and its pull requests go on along their ladders. A rate limit stops the read where it
// stands: the gate holds every query of the installation as long as GitHub asks (queryGate), and
// the pull requests no query answered go on along their ladders, due no sooner than the limit
// ends. So does a token the implement App could not mint for a query, since no query after it
// could be made either.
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

// readStopped sends back each pull request of queries that key's batch still holds (sendBack)
// after the read stopped before a query answered it: a rate limit, due no sooner than after on,
// or a token the implement App could not mint, after zero. No query read them, so one owed one
// read keeps it (missed).
func (w *workflowRuntime) readStopped(ctx context.Context, key string, queries [][]baseReading, after time.Duration) {
	for _, part := range queries {
		for _, r := range part {
			if w.owns(key, r.pull) {
				w.sendBack(ctx, key, r, after, r.owed.alone, true)
			}
		}
	}
}

// sendBack is the one way a base's read sends back a pull request it read no answer for: it goes
// on along its ladder, due no sooner than after on, read alone or in a batch as alone says, and its
// round is asked again (readFailed), once, so a run of null `mergeable` reads is told at the time
// bound though no read answers and a failure that repeats asks no round twice. unread is true
// when no GitHub read of the pull request was made (readBase, readStopped). A successful query
// that leaves out the pull request spends its one read (missed).
func (w *workflowRuntime) sendBack(ctx context.Context, key string, r baseReading, after time.Duration, alone, unread bool) {
	w.readFailed(ctx, r.pr)
	w.missed(key, r.pull, &r.pr, r.owed, after, alone, unread)
}

// chunkOutcome is what one query of a batch came to when it answered nothing: failed, it failed;
// unminted, it was never sent, since the implement App's token could not be minted for it;
// timedOut, it ran out of GitHub's time (queryTimedOut); and after, the wait a rate limit asked,
// zero for none.
type chunkOutcome struct {
	failed   bool
	unminted bool
	timedOut bool
	after    time.Duration
}

// readChunk asks GitHub for part, owed pull requests of key's batch on base of repo, in one query
// (queryChunk), applies each answer, and has each pull request leave the batch, move to another
// base's batch or go on along its climb or its ladder:
//
// A merged or closed answer records GitHub's observation and leaves the batch without following a
// head or applying mergeability. A failed merge or close apply keeps its place, a one-read place
// included (missed with keep). An open answer follows a newer head, then goes through
// applyMergeabilityAnswer; its CONFLICTING answer reads the base's rules. The fact is stamped when
// its query was answered, so an older answer is dropped (workflow's mergeability). A pull request a
// climb of its own, or another batch, took while the query ran has no answer applied. An open pull
// request answered a decidable state leaves the batch. One answered `unknown` on another base moves
// to that base's batch (moveBase); one answered `unknown` here goes on along its climb or its
// ladder. A one-read place answered `unknown` goes on as a follow of the head read, here or on that
// other base, its first read two of the ladder's waits on, and one answered anything else leaves.
// An unanswered pull request, or one whose mergeability apply failed, goes on too, except that a
// one-read place leaves after such an answer.
//
// A query that failed has none of part touched, and its outcome says how it failed, which its
// caller acts on (readBase).
func (w *workflowRuntime) readChunk(ctx context.Context, key string, repo ghrepo.Repository, base string, part []baseReading) chunkOutcome {
	numbers := make([]int, len(part))
	for i, r := range part {
		numbers[i] = r.pr.Number
	}
	got, err := w.queryChunk(ctx, repo, numbers)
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
	w.log.Info("github: read the merge state of pull requests on a base by number", "repo", repo.String(), "base", base,
		"asked", len(numbers), "answered", len(got.answers))
	for _, r := range part {
		if !w.owns(key, r.pull) {
			continue
		}
		node, ok := got.answers[r.pr.Number]
		if !ok {
			w.log.Warn("github: GitHub answered nothing for a pull request owed a merge-state read",
				"issue", r.pr.Issue, "repo", repo.String(), "pullRequest", r.pr.Number, "error", got.unanswered[r.pr.Number])
			w.sendBack(ctx, key, r, 0, r.owed.alone, false)
			continue
		}
		answer := node.githubPullRequest()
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
		fact, err := w.applyMergeabilityAnswer(ctx, got.github, r.pr, answer, got.readAt, w.mergeabilityEventID(r.pr, got.readAt))
		state := fact.MergeState
		if err != nil {
			if ctx.Err() == nil {
				w.log.Warn("github: the record did not take GitHub's merge state for a pull request owed a merge-state read",
					"issue", r.pr.Issue, "head", r.pr.HeadSHA, "repo", repo.String(), "pullRequest", r.pr.Number, "answered", string(state), "error", err)
			}
			w.missed(key, r.pull, &r.pr, r.owed, 0, false, false)
			continue
		}
		next := w.nextPlace(r.owed, r.pr.HeadSHA, got.readAt, 0)
		next.alone = false
		if !r.owed.climb {
			w.log.Info(followReadLine, "issue", r.pr.Issue, "head", r.pr.HeadSHA, "attempt", next.attempt, "wait", r.owed.waitBefore(w.mergeStateWait()),
				"answered", string(state))
		}
		if r.owed.once {
			// A merging head gets no climb: its one read's `unknown` starts its follow as a head
			// handed over does (queueBaseReads).
			first := 2 * w.mergeStateWait()
			next = baseOwed{head: r.pr.HeadSHA, asked: r.owed.asked, wait: first, due: got.readAt.Add(first)}
		}
		switch {
		// An answer the round can decide on ends the pull request's reads; `unknown`, and a
		// `blocked` answer missing part of what the round decides it on, keep them (answerIncomplete).
		// A pull request owed one read (baseOwed.once) leaves after it on any answer but `unknown`:
		// GitHub can compute a conflict on that head afterwards, and no event of the pull request
		// would read it.
		case answer.State != "open" || !answerIncomplete(fact) || (r.owed.once && state != record.MergeStateUnknown):
			w.leaveBase(key, r.pull, r.owed.asked)
		case answer.Base.Ref != "" && answer.Base.Ref != base:
			w.log.Info("github: GitHub holds a pull request owed a merge-state read on another base; its reads go on there",
				"issue", r.pr.Issue, "repo", repo.String(), "base", base, "now", answer.Base.Ref)
			w.moveBase(key, r.pull, next, repo, answer.Base.Ref)
		default:
			w.setOwed(key, r.pull, r.owed.asked, next)
		}
	}
	return chunkOutcome{}
}

// waitBefore is the wait the read of place now made on its ladder followed: its ladder's wait, two
// of unit for a pull request read before its ladder had one.
func (place baseOwed) waitBefore(unit time.Duration) time.Duration {
	if place.wait <= 0 {
		return 2 * unit
	}
	return place.wait
}

// nextPlace is place after a read of it at at that left it owed, the head it follows being head: in
// a climb, one more of the climb's reads, and after its mergeStateLadderReads-th a ladder of its
// own, its first read two of the ladder's waits on; on its ladder, that ladder's next step, twice
// the wait before, up to mergeStateFollowWaits of the ladder's waits; and either way due no sooner
// than after, a rate limit's wait.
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

// missed has pull's place in key's batch go on along its climb or its ladder after a read that
// answered nothing for it, or whose answer the record did not take, asked for alone from then on
// when alone says so, and logs that read when it was on its ladder, naming the issue of pr, the
// record's row of the pull request, where the caller read one. A place owed one read
// (baseOwed.once) leaves the batch instead, logged: that read was its one, and the record stands as
// it was until the pull request's next read. When keep is true, the place keeps its one read and
// goes on along its climb or its ladder: no GitHub read was made, or GitHub answered and the record
// did not take the answer (a failed merge or close apply), so the pull request is owed the read
// still.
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

// onceMissedLine is the line of a pull request owed one read (baseOwed.once) that leaves the batch
// with no answer applied because GitHub's answer left it out or the record did not take it.
const onceMissedLine = "end the one merge-state read without applying an answer; the record stands as it was until the next read"
