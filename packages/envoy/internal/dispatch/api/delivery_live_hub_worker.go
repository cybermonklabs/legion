package api

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
)

// work starts the recomputes of g's dirty views and the expired ones, and keeps the freshness
// verdict on its threshold, until g ends. It starts each on a goroutine of its own and waits for
// none (runDue): each delivery view's and Legion view's recompute and each delivery view's expiry
// on the serial lane, one at a time, and each evals view's and items view's (besideSerial), which
// its expiry reads again too, up to evalsRecomputes at once. One timer, re-armed after every pass,
// wakes it at the earliest moment a view whose lane has room is due or the reconciled sources cross
// their threshold; nothing else wakes it but a mark, the end of a recompute, after which a view its
// lane held back, or a mark made during that recompute, falls due (dueAt), and a freshness
// notification, which moves the threshold (applyFreshness).
func (h *deliveryHub) work(g *hubGeneration) {
	select {
	case <-g.ctx.Done():
		return
	case <-g.ready:
	}
	var timer hubTimer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		for h.runDue(g) {
		}
		now := h.clock.Now()
		h.mu.Lock()
		h.judgeLocked(g, now)
		next, ok := h.nextWakeLocked(g, now)
		h.mu.Unlock()
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		if ok {
			timer = h.clock.At(next, func() { signal(g.wakeWork) })
		}
		select {
		case <-g.ctx.Done():
			return
		case <-g.wakeWork:
		}
	}
}

// runDue starts the recompute, or the narrowing, of the view that is due earliest among those
// whose lane has room (canStartLocked), and is false when none is or g has ended. An evals view is
// read again whatever it is due for, its expiry among them, since its expiry is the moment the
// refresher's age it states moves a step (readEvalsView), which no narrowing reads. A delivery
// view's expiry narrows the population it holds without a read (expire), unless a row its read
// left out past its window's end has joined the window by then (entered), which no narrowing
// holds: that expiry reads it again. Any other view holds no population, so its expiry reads it
// again: pr-ci's failures items view, whose list loses a job as the job's failure leaves the 24
// hours (readEvalItemsView). It sets the view computing and takes its lane's room before the lock
// is let go, so no later pass picks it, and the recompute's goroutine gives the room back and wakes
// the worker once it has ended. A view is computed by one recompute at a time, which sends its
// frames in the hold of the lock that ends it, so the deltas of one view go out in the order of its
// reads; each recompute's read takes a pool mark of its own (readContext), so the reads that run at
// once refuse each other no connection. A view that follows a leader the generation holds
// (deliveryLiveSpec.leader) is never picked: its leader's recompute answers it too (read).
func (h *deliveryHub) runDue(g *hubGeneration) bool {
	now := h.clock.Now()
	h.mu.Lock()
	var due *deliveryView
	var dueAt time.Time
	var cause string
	for _, view := range g.views {
		at, why, ok := view.dueAt()
		if ok && !at.After(now) && g.canStartLocked(view) && !g.followsLocked(view) && (due == nil || at.Before(dueAt)) {
			due, dueAt, cause = view, at, why
		}
	}
	if due == nil || g.ctx.Err() != nil {
		h.mu.Unlock()
		return false
	}
	picked := time.Now()
	evals := besideSerial(due.spec)
	narrows := cause == deliveryCauseExpiry && due.spec.classes().reads == viewReadsDelivery && !due.entered(now)
	due.computing = true
	if evals {
		g.evalsRunning++
	} else {
		g.serialBusy = true
	}
	h.mu.Unlock()
	h.running.Add(1)
	go func() {
		defer h.running.Done()
		if narrows {
			h.expire(g, due, picked)
		} else {
			h.recompute(g, due, cause, picked)
		}
		h.mu.Lock()
		if evals {
			g.evalsRunning--
		} else {
			g.serialBusy = false
		}
		h.mu.Unlock()
		signal(g.wakeWork)
	}()
	return true
}

// entered is whether a row the view's last read left out past its window's end has joined the
// window by now (deliveryPopulation.enters, a pipeline's pipelinePopulation.enters), which a
// narrowing of what that read holds cannot answer; mu is held.
func (view *deliveryView) entered(now time.Time) bool {
	enters := view.pop.enters
	if view.spec.kind == deliveryLivePipeline {
		enters = view.pipe.enters
	}
	return !enters.IsZero() && !now.Before(enters)
}

// canStartLocked is whether view's lane has room for its recompute: an evals or items view's
// (besideSerial) while fewer than evalsRecomputes of those run, any other view's while the serial
// lane runs nothing.
func (g *hubGeneration) canStartLocked(view *deliveryView) bool {
	if besideSerial(view.spec) {
		return g.evalsRunning < evalsRecomputes
	}
	return !g.serialBusy
}

// besideSerial is whether a view of spec recomputes beside the serial lane (runDue): an evals
// view, or an items view, each of which reads the eval tables in a snapshot of its own and judges
// no freshness, so the Evals tab's job lists, opened together, are not answered one after the
// other (dispatch://INFRA-2918, T33).
func besideSerial(spec deliveryLiveSpec) bool {
	reads := spec.classes().reads
	return reads == viewReadsEvals || reads == viewReadsEvalItems
}

// followsLocked is whether view is answered by the read of a leader g holds
// (deliveryLiveSpec.leader), so it never reads for itself: runDue and nextWakeLocked pass it over.
// A view that names no leader names the key "", which no view is held under.
func (g *hubGeneration) followsLocked(view *deliveryView) bool {
	return g.views[view.spec.leader] != nil
}

// followedRead is a view the recompute of its leader answers beside it, and the body derived for it
// (deliveryLiveClasses.derive), encoded by the follower's own kind.
type followedRead struct {
	view *deliveryView
	body deliveryLiveEncoded
}

// followedLocked is the views of g that follow view (deliveryLiveSpec.leader) and that no recompute
// of their own is under way for, as view's read takes its change position: the views that read
// answers beside view, whose marks it takes over with view's. A follower whose own recompute is
// under way, begun while its leader was not yet held, answers itself.
func (g *hubGeneration) followedLocked(view *deliveryView) []followedRead {
	var followed []followedRead
	for _, other := range g.views {
		if other.spec.leader == view.spec.key && !other.computing {
			followed = append(followed, followedRead{view: other})
		}
	}
	return followed
}

// holdsFollowedLocked is whether g still holds one's view as the view the read took the marks of,
// and no recompute of its own has begun for it since: the read's end answers it only then.
func (g *hubGeneration) holdsFollowedLocked(one followedRead) bool {
	return g.views[one.view.spec.key] == one.view && !one.view.computing
}

// dueAt is when the view is next due, and why: a dirty one when dirtyDue says, a clean one with an
// answer at its expiry. A view being computed is not due, so it is never recomputed twice at once:
// a mark made meanwhile falls due by dirtyDue's rules once that recompute has ended.
func (view *deliveryView) dueAt() (time.Time, string, bool) {
	if view.computing {
		return time.Time{}, "", false
	}
	if view.dirty {
		return view.dirtyDue(), view.cause, true
	}
	if view.body != nil && !view.expiry.IsZero() {
		return view.expiry, deliveryCauseExpiry, true
	}
	return time.Time{}, "", false
}

// dirtyDue is when a dirty view falls due (dueAt): viewQuiet after its last mark or its kind's
// longest wait after its first (evalsViewMaxWait for an evals view no facet narrows, viewMaxWait
// for any other), whichever is sooner; or, where a page's write of its days marked it (paced), at
// its first mark or viewPace after its last recompute's read took its marks over (lastRead),
// whichever is later, where that is sooner; or at its first mark where a mark waits for no quiet
// (immediate); never before a failed read's retry. A mark made after a read took the marks over is
// later than that read, and viewPace is no longer than the quiet, so a burst of marks of page
// writes, and of every other change but those that wait for no quiet, recomputes the view at most
// once each viewPace; and a page write that finds the view's last read viewPace ago or more is due
// at once.
func (view *deliveryView) dirtyDue() time.Time {
	longest := viewMaxWait
	if view.spec.classes().reads == viewReadsEvals && !view.spec.narrowed {
		longest = evalsViewMaxWait
	}
	at := view.lastDirty.Add(viewQuiet)
	if latest := view.firstDirty.Add(longest); latest.Before(at) {
		at = latest
	}
	if view.paced {
		paced := view.firstDirty
		if next := view.lastRead.Add(viewPace); paced.Before(next) {
			paced = next
		}
		if paced.Before(at) {
			at = paced
		}
	}
	if view.immediate {
		at = view.firstDirty
	}
	if at.Before(view.notBefore) {
		at = view.notBefore
	}
	return at
}

// takeMarksLocked clears every mark of view at now, the moment a recompute's read holds a change
// position that answers them (deliveryHub.read), from which a page write's next mark is paced
// (dirtyDue); with them it clears whether one came from outside the change log
// (deliveryView.outsideMark), which the read has taken as it took them. mu is held.
func (view *deliveryView) takeMarksLocked(now time.Time) {
	view.dirty, view.immediate, view.paced, view.lastRead, view.outsideMark = false, false, false, now, false
}

// nextWakeLocked is the earliest moment after now a view whose lane has room is due or g's
// verdict's reconciled sources cross their threshold. A view whose lane is full is due nowhere
// until a recompute of that lane ends, which wakes the worker (runDue).
func (h *deliveryHub) nextWakeLocked(g *hubGeneration, now time.Time) (time.Time, bool) {
	var next time.Time
	consider := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	for _, view := range g.views {
		if at, _, ok := view.dueAt(); ok && g.canStartLocked(view) && !g.followsLocked(view) {
			consider(at)
		}
	}
	if g.known && g.fresh.lastReconcileAt != nil {
		if crossing := g.fresh.lastReconcileAt.Add(deliveryStaleAfter).Add(time.Nanosecond); crossing.After(now) {
			consider(crossing)
		}
	}
	return next, !next.IsZero()
}

// deliveryViewRead is one recompute's read and compute, how long each of its stages took, and
// the marks it took over from the view (deliveryView.marks), by what made them. p0 is the open P0
// issues it read (delivery.OpenP0Keys), nil for a view that shows no unowned P0 list, which reads
// none. components is whether it read the component model an architecture import rewrites
// (deliveryView.components).
type deliveryViewRead struct {
	seq               int64
	changedAt         *time.Time
	rules             *delivery.SourceRules
	pop               deliveryPopulation
	pipe              pipelinePopulation
	from, at          time.Time
	through           time.Time
	body              deliveryLiveEncoded
	expiry            time.Time
	issues, ancestors map[string]struct{}
	sessions          map[string]string
	components        bool
	p0                map[string]struct{}
	prs, runs         int
	unfetchable       int
	// ageStep is an evals read's coarse refresher age (refresherAgeStep), which its body's
	// freshness revision holds, and 0 where the body states no age.
	ageStep int
	// listTimes is where an evals view's list read records how long its steps took
	// (readProjectEvalList), nil for a recompute that times nothing (recomputeTrace).
	listTimes *evalReadTimes
	// followed is the views this read answers beside its own (deliveryLiveSpec.leader): those
	// that followed the view as the read took its change position, with each one's body derived
	// from this read's once it is encoded.
	followed []followedRead
	// times is how long each stage of the recompute took, and marks the marks it took over from
	// the view and its followers, by what made them (deliveryView.marks).
	times deliveryRecomputeTimes
	marks map[string]int
	// held, outsideMarked, epoch and dropped are what a project-timeline view of a preset window
	// held when the read took its marks over, under the lock (read): its hold (deliveryView.hold),
	// whether a mark since the last read came from outside the change log (deliveryView.outsideMark),
	// the generation's epoch, and fallbackCap where the cap dropped the hold. touchedBy is the
	// view's own deliveryView.touchedBy, the function the hub marks views with, bound to the view,
	// which the patched read asks of each change after the hold's position (F3,
	// projectTimelineChangedRuns). It is a value read sets, not a call the kind's read makes,
	// since that call would close an initialization cycle (deliveryLiveKinds names the kind's read,
	// and touchedBy reads deliveryLiveKinds through deliveryLiveSpec.classes). The patched read
	// calls it off the lock: what touchedBy reads of a project-timeline view is its spec and its
	// window (deliveryView.window, its from), which only the view's own recompute or expiry writes,
	// and one of those runs at a time (computing). readKind, fallback and hold are what the kind's
	// read answers: which read ran (readKindPatched, readKindFull), for a full read of a view that
	// held a read the case that sent it there, and the hold the read leaves, which recompute
	// installs (installHoldLocked).
	held          *projectTimelineHold
	outsideMarked bool
	epoch         int64
	dropped       string
	touchedBy     func(change delivery.Change, now time.Time) bool
	readKind      string
	fallback      string
	hold          *projectTimelineHold
}

// slowRecompute is the shortest time from a recompute's due moment to its end that the hub logs
// the recompute's times at info (recomputeTrace.slow): the 100 ms the refresher's slowPass
// (evals/refresher.go) gives a pass, a twentieth of the 2 s R14 gives a change. A pass is measured
// from its beginning, since a change that commits during it waits for all of it; a recompute is
// measured from its view's due moment, the earliest a mark could be answered, so one that began
// late, behind another on its lane, counts as one whose steps ran long. Measured from its own
// beginning it would stay at debug, and a run at info would lose the wait that names a late
// write's cause.
const slowRecompute = 100 * time.Millisecond

// recomputeTrace is what one recompute's line states (log), kept while the server logs at slog's
// info level or below, since a recompute that ended slowRecompute or more past its due moment
// logs it at info (slow) and every other at debug, so a server above info times nothing: how its
// view stood marked as it began (whether dirty, whether a mark waited for no quiet, whether a
// page's write paced it, its first and last mark since its last read, and when those made it due,
// dirtyDue, or its expiry for a clean view), when the worker picked it (runDue), how long each
// step of its read took: the change position (head), the read and compute of its body (read),
// within it an evals view's list read (list), and the encode of the body (encode), and when it
// ended, once its frames were queued to the sockets (ended).
type recomputeTrace struct {
	marked, immediate, paced bool
	firstMarked, lastMarked  time.Time
	due, picked, ended       time.Time
	head, read, encode       time.Duration
	list                     evalReadTimes
	slow                     bool
}

// newRecomputeTrace is the trace of a recompute or an expiry of view the worker picked at picked,
// nil where the server logs above slog's info level, which logs the line of no recompute; it reads
// view's marks, so mu is held.
func newRecomputeTrace(ctx context.Context, view *deliveryView, cause string, picked time.Time) *recomputeTrace {
	if !slog.Default().Enabled(ctx, slog.LevelInfo) {
		return nil
	}
	trace := &recomputeTrace{picked: picked}
	switch {
	case view.dirty:
		trace.marked, trace.immediate, trace.paced, trace.firstMarked, trace.lastMarked = true, view.immediate, view.paced, view.firstDirty, view.lastDirty
		trace.due = view.dirtyDue()
	case cause == deliveryCauseExpiry:
		trace.due = view.expiry
	}
	return trace
}

// end records the recompute's end: ended as the wall clock reads it, and whether the recompute is
// slow, by now, the hub's clock at that end, which is the clock its due moment is read from. A
// recompute with no due moment is not slow.
func (trace *recomputeTrace) end(now time.Time) {
	trace.ended = time.Now()
	trace.slow = !trace.due.IsZero() && now.Sub(trace.due) >= slowRecompute
}

// log writes the recompute's line, at info where the recompute is slow and at debug otherwise: its
// view (its kind, an evals view's kind of eval, page offset and whether a facet narrows it, an
// items view's eval and order, and its preset's days) and the lane it ran on (runDue: evals,
// beside the serial lane, for an evals or items view, or serial for every other view), the cause,
// the change position it read, how many frames it sent and whether its read failed; which read a
// project-timeline view's recompute ran (read: patched or full, "" for every other view and for an
// expiry's narrowing) and, for a full read of a view that held a read, the case that sent it there
// (fallback, fallbackEpoch to fallbackEarlier and fallbackCap); how the view stood marked; and
// when it was due, picked, began and ended, each moment in Unix microseconds, 0 for none, and each
// step's time in milliseconds. So the lines of a stretch at info name each recompute that ran
// slow, and at debug every recompute each lane ran in it, with what ran between a view's due
// moment and its beginning.
func (trace *recomputeTrace) log(spec deliveryLiveSpec, cause string, seq int64, sent int, failed bool, began time.Time, read, fallback string) {
	level := slog.LevelDebug
	if trace.slow {
		level = slog.LevelInfo
	}
	ctx := context.Background()
	if !slog.Default().Enabled(ctx, level) {
		return
	}
	lane := "serial"
	if besideSerial(spec) {
		lane = "evals"
	}
	slog.Log(ctx, level, "dispatch: delivery live hub timed a recompute",
		"view", spec.kind, "evals_kind", spec.query.Get("kind"), "offset", spec.query.Get("offset"), "narrowed", spec.narrowed,
		"slug", spec.slug, "sort", spec.query.Get("sort"),
		"preset", spec.preset, "lane", lane, "cause", cause, "seq", seq, "sent", sent, "failed", failed, "read", read, "fallback", fallback,
		"marked", trace.marked, "immediate", trace.immediate, "paced", trace.paced, "first_marked_unix_us", evals.UnixMicros(trace.firstMarked),
		"last_marked_unix_us", evals.UnixMicros(trace.lastMarked), "due_unix_us", evals.UnixMicros(trace.due),
		"picked_unix_us", evals.UnixMicros(trace.picked),
		"began_unix_us", evals.UnixMicros(began), "head_ms", evals.Milliseconds(trace.head), "read_ms", evals.Milliseconds(trace.read),
		"snapshot_ms", evals.Milliseconds(trace.list.snapshot), "fold_ms", evals.Milliseconds(trace.list.fold), "freshness_ms", evals.Milliseconds(trace.list.freshness),
		"encode_ms", evals.Milliseconds(trace.encode), "ended_unix_us", evals.UnixMicros(trace.ended))
}

// recompute answers one dirty view from a fresh read: the newest change position first, which
// takes over every mark made until then (read), so a change committed during the read lands past
// it and marks the view again; then, for a view that shows the unowned P0 list, the open P0
// issues, which it installs as the generation's set with what the events heard since the
// position decided applied over them (installP0Locked); then the GET route's population read, the
// ancestors of the issues it names, and the pure compute. It sends each sub the delta against
// what it holds (a snapshot to a sub with none), or the refusal its read answered
// (viewReads.refusal) to a sub not yet told. A project-timeline view of a preset window also
// installs the read it left for its next patched read (installHoldLocked), and drops it on a
// refusal. Its note and its log line name the read that ran (deliveryViewRead.readKind) and the
// fallback case of a full read of a view that held one. Where the server logs at slog's info
// level or below, it times how long each step took, and when the worker picked it (picked, runDue;
// recomputeTrace).
func (h *deliveryHub) recompute(g *hubGeneration, view *deliveryView, cause string, picked time.Time) {
	started := time.Now()
	h.mu.Lock()
	trace := newRecomputeTrace(g.ctx, view, cause, picked)
	spec, epoch, heard := view.spec, g.epoch, g.heard
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "recompute begin", view: spec.key, cause: cause})

	read, err := h.read(g, view, spec, epoch, trace)
	h.note(deliveryHubNote{what: "recompute read", view: spec.key, cause: cause, through: read.seq, read: read.readKind, fallback: read.fallback})

	now := h.clock.Now()
	classes := spec.classes()
	code, message, refused := classes.reads.refusal(err)
	h.mu.Lock()
	view.computing, view.readingSeq = false, 0
	for _, one := range read.followed {
		if !one.view.computing {
			one.view.readingSeq = 0
		}
	}
	if classes.unownedP0 {
		// The open P0 issues the read found stand whatever its later reads answered, with what
		// the events heard since its position decided over them; their record ends here either
		// way. Only a view that shows the unowned P0 list keeps the record (read), and those run
		// on the serial lane one at a time (runDue), so an evals view's recompute that ends
		// meanwhile leaves it alone.
		if read.p0 != nil {
			g.installP0Locked(read.p0)
		}
		g.p0Heard = nil
	}
	sent := 0
	switch {
	case g.views[spec.key] != view:
		// Every sub left while it read, and the generation stopped if they were the last. The views
		// that followed it are left without the leader whose read took their marks over: each is
		// marked again, to read alone, or to be answered by the leader a later subscribe made.
		for _, one := range read.followed {
			if g.holdsFollowedLocked(one) {
				h.markDirtyAsLocked(g, one.view, now, cause, deliveryMarkRetry)
			}
		}
	case refused:
		// Each follower is told what its leader is, the follower first, as it is sent a body.
		for _, one := range read.followed {
			if g.holdsFollowedLocked(one) {
				sent += one.view.refuseLocked(read.seq, code, message)
			}
		}
		sent += view.refuseLocked(read.seq, code, message)
		g.dropHoldLocked(view)
		view.capped = false
	case err != nil:
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live recompute failed; retrying", "view", spec.kind, "error", err)
		}
		// A read that failed past its position took the marks over, its followers' with them, and
		// each is marked again here; one that failed before it took over nothing, and the view is
		// still dirty from them.
		view.retryLocked(now, cause)
		for _, one := range read.followed {
			if g.holdsFollowedLocked(one) {
				one.view.retryLocked(now, cause)
			}
		}
	default:
		if g.epoch != epoch {
			// The change log was reset while it read, so its position names nothing in the new
			// one, and no change of the new log was recorded at it.
			read.seq, read.changedAt = 0, nil
		}
		sent = h.installFollowedLocked(g, &read)
		view.rules, view.pop, view.pipe, view.readFrom = read.rules, read.pop, read.pipe, read.from
		view.body, view.seq, view.changedAt = &read.body, read.seq, read.changedAt
		view.from, view.at, view.expiry, view.through = read.from, read.at, read.expiry, read.through
		view.issues, view.ancestors, view.sessions, view.components = read.issues, read.ancestors, read.sessions, read.components
		h.installHoldLocked(g, view, &read, epoch)
		sending := time.Now()
		sent += h.sendLocked(g, view)
		read.times.diff = time.Since(sending)
		if classes.reads != viewReadsDelivery {
			// A view that reads no delivery row holds no delivery rules, so it judges no
			// freshness: the verdict stays the one the delivery views' own reads set.
			break
		}
		if !g.known {
			// The first verdict is set silently from the read's rules, whose body was just sent.
			// The verdict's errors are cut as a notification cuts them (heardRules), while the body
			// keeps the whole text, so a frame and a notification name one text. The sources'
			// rows heard since the recompute began (heard) are kept in place of the read's, which
			// may be older: the notifications, in commit order, and the read after each LISTEN
			// reach the newest rows without it (readFreshness). The kept rows are judged against
			// the read's, so the subs the body answered are sent their verdict.
			kept := g.fresh
			g.fresh = deliveryFreshnessHeard{unfetchable: read.unfetchable}
			g.fresh.heardRules(read.rules)
			g.sent, g.known = g.verdictLocked(now), true
			if g.heard != heard {
				for key, source := range kept.sources {
					if held, ok := g.fresh.sources[key]; ok && held.Project == source.Project {
						held.LastEventAt, held.LastReconcileAt, held.LastError = source.LastEventAt, source.LastReconcileAt, source.LastError
						g.fresh.sources[key] = held
					}
				}
				g.fresh.combine()
				h.judgeLocked(g, now)
			}
		} else {
			g.fresh.unfetchable = read.unfetchable
			g.fresh.heardRules(read.rules)
			h.judgeLocked(g, now)
		}
	}
	// What the events heard since the read took its position touched is checked against the
	// answer it installed, or the last one when it installed none (recheckHeardLocked), and the
	// record is cleared.
	h.recheckHeardLocked(g, view, now)
	if g.views[spec.key] == view && view.dirty {
		// A view that follows a leader now held, and is dirty, is answered by that leader's read
		// alone (runDue), as one that read for itself before the leader was held can be: the
		// leader is marked for it.
		h.markLeaderLocked(g, view, now, view.cause, deliveryMarkRetry)
	}
	subscribers := len(view.subs)
	h.mu.Unlock()
	if trace != nil {
		trace.end(h.clock.Now())
	}
	h.finishRecompute(spec, cause, started, read.prs, read.runs, subscribers, sent, read.times, read.marks, read.readKind, read.fallback)
	if trace != nil {
		trace.log(spec, cause, read.seq, sent, err != nil, started, read.readKind, read.fallback)
	}
}

// refuseLocked tells each sub of view not yet told that its read answered the refusal code and
// message state, at seq, and leaves the view holding no body; it answers how many it told.
func (view *deliveryView) refuseLocked(seq int64, code, message string) int {
	view.body, view.expiry, view.seq = nil, time.Time{}, seq
	told := 0
	for sub := range view.subs {
		if !sub.told {
			sub.conn.Send(liveRefusal(sub.id, code, message))
			sub.told = true
			told++
		}
	}
	return told
}

// retryLocked marks view again after a read of it failed past its change position, which took its
// marks over, and holds its next read back deliveryLiveRetry. The mark is no change log's: it is
// recorded as an outside mark (deliveryView.outsideMark), so the retry is a full read.
func (view *deliveryView) retryLocked(now time.Time, cause string) {
	if !view.dirty {
		view.dirty, view.firstDirty, view.cause = true, now, cause
	}
	view.lastDirty, view.notBefore, view.outsideMark = now, now.Add(deliveryLiveRetry), true
	view.countMark(deliveryMarkRetry)
}

// installFollowedLocked installs on each view that followed the view whose read this is, and that g
// still holds with no recompute of its own begun (holdsFollowedLocked), the body derived for it
// from that read, at the position the leader's answer takes (read.seq and read.changedAt as
// recompute leaves them), and sends its subs; it answers how many frames it sent. A follower has
// no expiry: its body states nothing that moves with the clock. recompute calls it before it
// installs and sends the leader's own, so a page subscribed to both is sent the follower's frame
// first.
func (h *deliveryHub) installFollowedLocked(g *hubGeneration, read *deliveryViewRead) int {
	sent := 0
	for index := range read.followed {
		one := &read.followed[index]
		if !g.holdsFollowedLocked(*one) {
			continue
		}
		follower := one.view
		follower.body, follower.seq, follower.changedAt = &one.body, read.seq, read.changedAt
		follower.from, follower.at, follower.expiry, follower.through = read.from, read.at, time.Time{}, read.through
		sent += h.sendLocked(g, follower)
	}
	return sent
}

// read is recompute's read and compute, outside the hub's lock, on g's context. Once it holds the
// newest change position it takes over the view's marks, under the lock: every change, event and
// subscribe that marked the view until then was committed before the reads that follow, which
// answer it, so it clears dirty, and from there a change at or before the position marks nothing
// (readingSeq) while what the intake hears about the view is kept for recompute to judge the
// read's answer by (reading, recheckHeardLocked). A reset of the change log since the recompute
// began leaves dirty set: the position may name the old log, so the marks are taken over only
// while the generation stands at the epoch the recompute read. With the marks it takes the hold
// of a project-timeline view and whether a mark of the view came from outside the change log
// (deliveryViewRead.held, outsideMarked), which its patched read judges, and the view's own
// touchedBy (deliveryViewRead.touchedBy), by which the patched read judges each change (F3).
// Where trace is not nil, it records there how long each step took.
//
// The views that follow this one (deliveryLiveSpec.leader) are answered by this read: the
// ones no recompute of their own is under way for are taken as the position is, in the hold of the
// lock that takes this view's marks over, so their marks are taken over with its and a read of
// theirs would answer nothing this one does not. Once this view's body is encoded each one's is
// derived from it (deliveryLiveClasses.derive) and encoded by its own kind, and recompute installs
// them with this one's. A body that cannot be derived or encoded fails the whole read, which is
// read again.
//
// A view that shows the unowned P0 list then reads the open P0 issues (delivery.OpenP0Keys), which
// recompute installs as the generation's set, so an issue whose priority, or that of an issue
// above it, a write moved with no event the hub heard (direct SQL, or a process of a build before
// dispatch://INFRA-5793 while a release rolls) is in the set or out of it from the next fresh read
// of such a view on, as it is on that view's unowned P0 list. From the position on, the P0 state
// each issue event decides is recorded (p0Heard) and applied over what the read finds, since the
// read may have passed an issue's row before its event committed. A view that shows no such list
// reads none: the set decides the marks of those views alone (showsIssue).
func (h *deliveryHub) read(g *hubGeneration, view *deliveryView, spec deliveryLiveSpec, epoch int64, trace *recomputeTrace) (deliveryViewRead, error) {
	ctx, pool := g.readContext(), h.server.deps.Store.Pool
	classes := spec.classes()
	var read deliveryViewRead
	var began time.Time
	if trace != nil {
		began = time.Now()
	}
	started := time.Now()
	head, err := delivery.ChangesHead(ctx, pool)
	read.times.read = time.Since(started)
	if err != nil {
		return read, err
	}
	if trace != nil {
		trace.head = time.Since(began)
		read.listTimes = &trace.list
	}
	read.seq, read.changedAt = head.Seq, head.At
	h.note(deliveryHubNote{what: "recompute position", view: spec.key, through: read.seq})
	taken := h.clock.Now()
	h.mu.Lock()
	view.readingSeq, view.reading = read.seq, true
	// What a patched read of a project-timeline view needs of the view is taken with its marks,
	// before they are cleared: its hold, whether a mark came from outside the change log, the
	// epoch it is read at, and the view's touchedBy, which F3 asks whether each change marks it.
	read.held, read.outsideMarked, read.epoch, read.touchedBy = view.hold, view.outsideMark, g.epoch, view.touchedBy
	if view.hold == nil && view.capped {
		read.dropped = fallbackCap
	}
	if g.epoch == epoch {
		// The log has not been reset since the recompute began, so the position names the log the
		// marks were made against and the reads that follow answer them. A reset leaves them:
		// the position may name the old log, and the reset's own mark recomputes the view again.
		view.takeMarksLocked(taken)
		read.marks, view.marks = view.marks, nil
	}
	read.followed = g.followedLocked(view)
	for _, one := range read.followed {
		// The follower is answered by this read as the view is: a change at or before the position
		// marks it no more than it marks the view, and the marks made before it are this read's.
		one.view.readingSeq = read.seq
		if g.epoch == epoch {
			one.view.takeMarksLocked(taken)
			for mark, count := range one.view.marks {
				if read.marks == nil {
					read.marks = map[string]int{}
				}
				read.marks[mark] += count
			}
			one.view.marks = nil
		}
	}
	if classes.unownedP0 {
		g.p0Heard = map[string]bool{}
	}
	h.mu.Unlock()
	now := h.clock.Now()
	if trace != nil {
		began = time.Now()
	}
	if classes.unownedP0 {
		started = time.Now()
		read.p0, err = delivery.OpenP0Keys(ctx, pool)
		read.times.read += time.Since(started)
		if err != nil {
			return read, err
		}
	}
	// The kind's read times its own compute (deliveryLiveClasses.read), and the rest of its call
	// is its reads; the hub's lock and note between the position and the call time as neither.
	started = time.Now()
	body, err := classes.read(h, ctx, spec, now, &read)
	read.times.read += time.Since(started) - read.times.compute
	if err != nil {
		return read, err
	}
	if trace != nil {
		trace.read = time.Since(began)
		began = time.Now()
	}
	started = time.Now()
	var revision time.Duration
	read.body, revision, err = encodeDeliveryBody(spec.kind, body)
	read.times.revision = revision
	if err == nil && read.ageStep > 0 {
		read.body.foldRefresherAgeStep(read.ageStep)
	}
	for index := 0; err == nil && index < len(read.followed); index++ {
		follower := read.followed[index].view.spec
		var followed time.Duration
		read.followed[index].body, followed, err = encodeDeliveryBody(follower.kind, follower.classes().derive(follower, body))
		read.times.revision += followed
	}
	read.times.encode = time.Since(started) - read.times.revision
	if trace != nil {
		trace.encode = time.Since(began)
	}
	return read, err
}

// readLegionBoardView is a Legion board's read: the project's own daemon state as the Legion
// intake recorded it, and its stored facts closed at now, the moment the body is answered as of.
// It reads no delivery settings — its own are the project's Legion setting, and a deployment that
// configured one and not the other still shows the board. A project that does not exist is
// loadProject's refusal, as GET /api/v1/projects/{key}/legion/board answers it.
func (h *deliveryHub) readLegionBoardView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	if _, err := h.server.loadProject(ctx, h.server.deps.Store.Pool, spec.project); err != nil {
		return nil, err
	}
	board, err := h.server.readLegionBoard(ctx, spec.project, now)
	if err != nil {
		return nil, err
	}
	computing := time.Now()
	// Every issue the daemon reports, so an event about one marks the view (deliveryView.movedBy); a
	// stored facts row moves it through the issue_facts change kind (touchedBy) instead, and the
	// board shows no session, so it names none.
	read.issues = board.issueKeys()
	body := legionBoardCompute(board, now)
	read.times.compute = time.Since(computing)
	read.times.board = board.times
	return body, nil
}

// readLegionIssueView is a legion_issue view's read: GET /api/v1/issues/{key}/legion's body, through
// the route's own readLegionIssue, so the view and the route answer one body. A key Dispatch holds
// no issue of is that function's *apiError, NOT_FOUND in the route's words, which the hub refuses
// the view's subscribers with once (viewReads.refusal). A project that names no daemon is the body
// whose configured is false and never an error, so this view, unlike the board, is never refused
// LEGION_NOT_CONFIGURED. It names no issue in read.issues: no Dispatch event moves the body, which
// only its project's notifications and its issue's runs move (dirtyLegionProject, dirtyLegionIssue).
// It times no compute: the route's read builds the body inside its one transaction, so the whole
// of it is the recompute's read stage.
func (h *deliveryHub) readLegionIssueView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	answer, err := h.server.readLegionIssue(ctx, spec.issue)
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// readLegionReadView is a legion-read view's read: GET /api/v1/projects/{key}/legion/read's body,
// through the route's own readLegionRead, so the view and the route answer one body, the board's
// header's read. A project that does not exist is loadProject's refusal, and one that names no
// daemon legion.ErrNoSettings, LEGION_NOT_CONFIGURED, each as the route answers it
// (viewReads.refusal). It names no issue in read.issues: no Dispatch event moves the body, which
// only its project's notifications move (dirtyLegionProject).
func (h *deliveryHub) readLegionReadView(ctx context.Context, spec deliveryLiveSpec, _ time.Time, _ *deliveryViewRead) (any, error) {
	if _, err := h.server.loadProject(ctx, h.server.deps.Store.Pool, spec.project); err != nil {
		return nil, err
	}
	answer, err := h.server.readLegionRead(ctx, spec.project)
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// readEvalsView is an evals view's read: the list read of GET /api/v1/projects/{key}/evals, through
// the function the route answers with (readProjectEvalList), from the query the route would be
// sent (evalsQuery). So the body is the route's for the same query, byte for byte. A project no
// row holds is loadProject's errProjectNotFound, which the view refuses as the route answers it
// (viewReads.refusal, live_frames.go): its subscribers are told so once, with that refusal's code
// and message, and stay open, since the project's creation seeds its evals and the change rows of
// those versions mark the view, whose next read answers it.
//
// It reads no delivery settings: what moves its rows is a write of its project's readings,
// versions or day rows, each of which the change log carries (touchedBy), a reading or a day row
// only where its eval is one the answer lists (listsChanged). A window is whole UTC days, which
// move at midnight, and the refresher's pass at midnight writes every project's rows of the new
// day, its unowned-p0 row at least, whatever its inputs (evals' walkDaily), whose change of a day
// at or past the end of the days the answer folded (through, which the read records) marks the
// view whatever evals it lists. The refresher's age the body states moves with the clock, which no
// change carries: the read keeps its step (refresherAgeStep) in the freshness revision, and the
// view expires when the age reaches the next step, when runDue reads it again, so its pages hold an
// age at most one step behind while no write moves it, a refresher that stopped among them. A body
// that states no age, where no pass has run, sets no expiry. A narrowed view
// (deliveryLiveSpec.narrowed) builds its evals that count pull requests from the delivery rows
// themselves, so a change of one marks it too (touchedByDeliveryRow), and it names, as a timeline
// does (nameShown), each issue those pull requests name, with the ancestors of each, and each
// session with the title it shows, whose write can move what a facet selects; one that selects by
// priority or component reads the component model too (evalNarrowing.components), which an
// architecture import moves. An unnarrowed view names no issue and no session, and reads no
// component.
func (h *deliveryHub) readEvalsView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	answer, err := h.readEvalList(ctx, spec, spec.evalsQuery(now), now, read)
	if err != nil {
		return nil, err
	}
	if seconds := answer.Freshness.RefresherAgeSeconds; seconds != nil {
		age := time.Duration(*seconds) * time.Second
		step, next := refresherAgeStep(age)
		read.ageStep = step
		if next > 0 {
			read.expiry = now.Add(next - age)
		}
	}
	return answer, nil
}

// readEvalList is the list read of GET /api/v1/projects/{key}/evals for query at now, through the
// function the route answers with (readProjectEvalList), and what the view whose read it is records
// of it: through, the end of the days the answer folded (the later of its window's and its compare
// range's), and, for a narrowed query, the issues, sessions and components its rows name, with the
// ancestors of each issue. An evals view and an evals-layout view that reads alone read it alike.
func (h *deliveryHub) readEvalList(ctx context.Context, spec deliveryLiveSpec, query url.Values, now time.Time, read *deliveryViewRead) (evalListResponse, error) {
	answer, narrowing, err := h.server.readProjectEvalList(ctx, query, spec.project, now, read.listTimes)
	if err != nil {
		return evalListResponse{}, err
	}
	read.through = answer.Window.To
	if answer.Compare != nil && answer.Compare.To.After(read.through) {
		read.through = answer.Compare.To
	}
	if narrowing != nil && narrowing.issues != nil {
		read.issues, read.sessions, read.components = narrowing.issues, narrowing.sessions, narrowing.components
		if read.ancestors, err = delivery.IssueAncestors(ctx, h.server.deps.Store.Pool, slices.Sorted(maps.Keys(read.issues)), parentDepthCap); err != nil {
			return evalListResponse{}, err
		}
	}
	return answer, nil
}

// readEvalsLayoutView is an evals-layout view's read when no evals view of its query is held to
// answer it (deliveryLiveSpec.leader): the list read of its own query but its `card`
// (readEvalList), cut down by the function the route answers with (evalLayoutOf). So the body is
// the route's for the same query, byte for byte, as an evals view's is, and the layout of an evals
// view's own read (deriveEvalsLayoutView) is its body. It states no age, so it has no expiry, and
// it is never narrowed, so it names no issue and no session.
func (h *deliveryHub) readEvalsLayoutView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	query := spec.evalsQuery(now)
	query.Del(evalLayoutCardKey)
	answer, err := h.readEvalList(ctx, spec, query, now, read)
	if err != nil {
		return nil, err
	}
	return evalLayoutOf(answer, spec.query[evalLayoutCardKey]), nil
}

// deriveEvalsLayoutView is an evals-layout view's body from the body its leader's read answered,
// the evals view's list read of the same query (deliveryLiveClasses.derive): the layout of it for
// the view's cards, by the function the route and the view's own read answer with.
func deriveEvalsLayoutView(spec deliveryLiveSpec, leader any) any {
	return evalLayoutOf(leader.(evalListResponse), spec.query[evalLayoutCardKey])
}

// readEvalItemsView is an items view's read: the items read of
// GET /api/v1/projects/{key}/evals/{slug}/items, through the function the route answers with
// (readProjectEvalItems), from the query the route would be sent (evalsQuery). So the body is the
// route's for the same query, byte for byte. A project or an eval no row holds is the route's
// PROJECT_NOT_FOUND or EVAL_NOT_FOUND, which the view refuses as the route answers it
// (viewReads.refusal): its subscribers are told so once and stay open, and the version change of
// the eval's registration marks the view, whose next read answers it.
//
// It names no issue and no session, and reads the settings its rows stand built under in the items
// read's own snapshot: what moves it is a write of its eval's readings, versions or day rows and,
// for pr-ci's run and job rows, a change of a pull-request checks run of its ranges, each of which
// the change log carries (touchedBy). The lists the clock moves are those of a preset, whose range
// ends at now. pr-ci's failures (sort=failures) counts the jobs that failed in the 24 hours before
// the range's end: a preset failures view expires by the Pipeline's failing-jobs rule
// (failingJobsNextExpiry) over the runs the window's list was read from, of every deploy
// repository it reads. A preset's read is entering (evalItemsRequest), so it also expires when the
// first row it left out past its window's end joins the window (evalItemsAnswer.enters): a run of
// the failures list completed past the end, or a reading measured at or after it, of a bounded
// read (buckets) or a page of readings, each stored before the read and so marking the view no
// more; and when the oldest reading such a read holds leaves the window's start
// (evalItemsAnswer.leaves), which no write marks either, as a failures view drops a job whose
// failures leave the 24 hours. The soonest of these is its expiry, which reads it again (runDue).
// Every other items view sets no expiry.
func (h *deliveryHub) readEvalItemsView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	answer, err := h.server.readProjectEvalItems(ctx, spec.evalsQuery(now), spec.project, spec.slug, spec.preset > 0)
	if err != nil {
		return nil, err
	}
	if spec.preset > 0 && spec.query.Get("sort") == evalSortFailures {
		read.expiry = failingJobsNextExpiry(answer.failing, now)
	}
	for _, moves := range []time.Time{answer.enters, answer.leaves} {
		if moves.After(now) && (read.expiry.IsZero() || moves.Before(read.expiry)) {
			read.expiry = moves
		}
	}
	return answer.body, nil
}

// readPipelineView is a pipeline view's read: the delivery rules the stored day rows stand built
// under (readDeliveryRules) and the runs, jobs and merges of the seven days ending on its at, or on
// the present for a view that names none, with the min_n its slowest jobs are ranked by, through
// the GET route's own read and compute (readPipelinePopulation, deliveryPipelineCompute), so the
// view ranks them as the route does. A view of the present reads its days through the midnight
// after its today, so it also finds the earliest row it left out past that midnight
// (readDeliveryEntry): the days are read whole, so the row joins them at the midnight its day
// becomes the view's today (pipelinePopulation.enters), always one of its expiries
// (failingJobsNextExpiry), and that expiry reads it again (deliveryView.entered).
func (h *deliveryHub) readPipelineView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	pool := h.server.deps.Store.Pool
	var err error
	if read.rules, err = readDeliveryRules(ctx, pool); err != nil {
		return nil, err
	}
	read.at = now
	if spec.at != nil {
		read.at = *spec.at
	}
	if read.pipe, err = h.server.readPipelinePopulation(ctx, read.rules, read.at); err != nil {
		return nil, err
	}
	computing := time.Now()
	body := deliveryPipelineCompute(read.rules, read.pipe, read.at, now)
	if spec.at == nil {
		_, end := pipelineShownDays(read.at)
		first, err := readDeliveryEntry(ctx, pool, read.rules, end, true)
		if err != nil {
			return nil, err
		}
		if first != nil {
			read.pipe.enters = measures.Midnight(*first)
		}
		read.expiry = failingJobsNextExpiry(read.pipe.checks.Runs, now)
	}
	read.from = measures.WindowStart(read.at)
	read.prs, read.runs = len(read.pipe.leadTimes.prs), len(read.pipe.checks.Runs)+len(read.pipe.deploys.Runs)
	read.unfetchable = read.pipe.leadTimes.unfetchable
	read.times.compute = time.Since(computing)
	return body, nil
}

// readDeliveryView is a timeline or measures view's read: the delivery rules the stored day rows
// stand built under (readDeliveryRules), the population of its window and facets, and, where that
// population is labeled, the ancestors of every issue it names. A preset's read also finds when the
// earliest row it left out past its window's end, the present, joins the window
// (readPresetEntry), which its expiry reads it again at (nextExpiry).
func (h *deliveryHub) readDeliveryView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {
	var err error
	if read.rules, err = readDeliveryRules(ctx, h.server.deps.Store.Pool); err != nil {
		return nil, err
	}
	from, to := spec.window(now)
	if read.pop, err = h.server.readDeliveryPopulation(ctx, read.rules, from, to, spec.query, spec.kind == deliveryLiveTimeline); err != nil {
		return nil, err
	}
	if err := h.finishPopulationRead(ctx, spec, now, from, to, read); err != nil {
		return nil, err
	}
	computing := time.Now()
	body := deliveryLiveCompute(spec, read.rules, read.pop, from, to, now)
	read.times.compute = time.Since(computing)
	return body, nil
}

// finishPopulationRead records on read what a delivery view's read of its population over
// [from, to) shows (nameShown), its start and its counts, and, for a preset, when the earliest row
// it left out past to, the present, joins the window (readPresetEntry), which its expiry reads it
// again at (nextExpiry).
func (h *deliveryHub) finishPopulationRead(ctx context.Context, spec deliveryLiveSpec, now, from, to time.Time, read *deliveryViewRead) error {
	if err := h.nameShown(ctx, read); err != nil {
		return err
	}
	if spec.preset > 0 {
		var err error
		if read.pop.enters, err = readPresetEntry(ctx, h.server.deps.Store.Pool, read.rules, to); err != nil {
			return err
		}
		read.expiry = nextExpiry(read.pop, spec.days(), now)
	}
	read.from = from
	read.prs, read.runs = len(read.pop.prs), len(read.pop.applyRuns)+len(read.pop.windowRuns)
	read.unfetchable = read.pop.unfetchable
	return nil
}

// nameShown records on read what its population shows that an event can move: each issue its pull
// requests and waiting entries name, with the ancestors of each, each session they name with the
// title it shows (deliveryPopulation.named), and whether it read the component model, which the
// labels hold (readDeliveryLabels: the components of the issues it names and of their projects),
// so an architecture import moves it. A population read without its labels (a measures view
// selecting nothing) shows no fact of the issues its pull requests name, no session by its title
// and no component, so no write of those issues, of their ancestors or of a session's title, and
// no import, moves its answer: it records none of them, and so reads no ancestors. The one issue
// fact it shows, the unowned P0 list, moves with a P0's write, which showsIssue's p0 rule marks
// every view showing that list for.
func (h *deliveryHub) nameShown(ctx context.Context, read *deliveryViewRead) error {
	if read.pop.labeled() {
		read.issues, read.sessions = read.pop.named()
		read.components = true
	} else {
		read.issues, read.sessions = map[string]struct{}{}, map[string]string{}
	}
	var err error
	read.ancestors, err = delivery.IssueAncestors(ctx, h.server.deps.Store.Pool, slices.Sorted(maps.Keys(read.issues)), parentDepthCap)
	return err
}

// expire answers a view whose preset window, or whose pipeline day, moved past something it holds,
// reading nothing: the compute over the population as last read, narrowed to the window now, with
// the rules that read held. The population and its read's start stay as read, and the next expiry
// comes from the narrowed population. Where the server logs at slog's info level or below, it
// times itself as a recompute does (recomputeTrace), its compute as the read and its encode, so
// the serial lane's every run has its line at debug, and at info where it ran slow.
func (h *deliveryHub) expire(g *hubGeneration, view *deliveryView, picked time.Time) {
	started := time.Now()
	h.mu.Lock()
	trace := newRecomputeTrace(g.ctx, view, deliveryCauseExpiry, picked)
	spec, rules, pop, pipe, seq := view.spec, view.rules, view.pop, view.pipe, view.seq
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "recompute begin", view: spec.key, cause: deliveryCauseExpiry})
	var began time.Time
	if trace != nil {
		began = time.Now()
	}

	now := h.clock.Now()
	var times deliveryRecomputeTimes
	computing := time.Now()
	var body any
	var from, at, expiry time.Time
	var prs, runs int
	if spec.kind == deliveryLivePipeline {
		at = now
		narrowed := pipe.narrowedTo(rules, at)
		body = deliveryPipelineCompute(rules, narrowed, at, now)
		expiry = failingJobsNextExpiry(narrowed.checks.Runs, now)
		from = measures.WindowStart(at)
		prs, runs = len(narrowed.leadTimes.prs), len(narrowed.checks.Runs)+len(narrowed.deploys.Runs)
	} else {
		from = now.Add(-spec.days())
		narrowed := pop.narrowedTo(rules, from)
		body = deliveryLiveCompute(spec, rules, narrowed, from, now, now)
		expiry = nextExpiry(narrowed, spec.days(), now)
		prs, runs = len(narrowed.prs), len(narrowed.applyRuns)+len(narrowed.windowRuns)
	}
	times.compute = time.Since(computing)
	if trace != nil {
		trace.read = time.Since(began)
		began = time.Now()
	}
	encoding := time.Now()
	encoded, revision, err := encodeDeliveryBody(spec.kind, body)
	times.encode, times.revision = time.Since(encoding)-revision, revision
	if trace != nil {
		trace.encode = time.Since(began)
	}

	h.mu.Lock()
	view.computing = false
	sent := 0
	switch {
	case g.views[spec.key] != view:
	case err != nil:
		slog.Error("dispatch: delivery live expiry could not encode its body", "view", spec.kind, "error", err)
		view.expiry = time.Time{}
	default:
		view.body, view.from, view.at, view.expiry = &encoded, from, at, expiry
		sending := time.Now()
		sent = h.sendLocked(g, view)
		times.diff = time.Since(sending)
	}
	subscribers := len(view.subs)
	h.mu.Unlock()
	if trace != nil {
		trace.end(h.clock.Now())
	}
	h.finishRecompute(spec, deliveryCauseExpiry, started, prs, runs, subscribers, sent, times, map[string]int{deliveryCauseExpiry: 1}, "", "")
	if trace != nil {
		trace.log(spec, deliveryCauseExpiry, seq, sent, err != nil, started, "", "")
	}
}

// deliveryRecomputeTimes is how long each stage of one recompute took, which its log line
// carries (finishRecompute), so a run whose recomputes slowed says which stage the time went to:
//
//   - read, the database reads: the change position, the open P0 issues of a view that shows the
//     unowned P0 list, and the kind's own reads, with what the kind does between them (the
//     board's placing of its cards, the closing of its facts at now);
//   - compute, the body built from what was read, and what the hub keeps of it beside the body
//     (the issues an event marks the view by, the next expiry);
//   - encode, the body's JSON encoding and its reading back into the list items, map entries,
//     counts and fields a delta sends (encodeDeliveryBody), but for their revisions; for a Legion
//     board, its issues entries' own encodings and the body written from them and the rest
//     (legionBoardResponse's encodedMap, composeDeliveryBody), of which only the rest is read back;
//   - revision, the revisions of those (deliveryLiveRevision, deliveryLiveRevisionWithout, and a
//     Legion board's own of its issues map, legionBoardResponse's mapRevisions), the timeline's
//     maps and lists among them;
//   - diff, the send to every subscriber of its snapshot or of its delta against the revisions
//     it holds (sendLocked), each built and queued on its connection.
//
// board is the parts of a Legion board's read, inside the read stage (legionBoardReadTimes),
// and 0 for every other kind.
//
// A stage the recompute did not run is 0: an expiry reads nothing, a failed read encodes nothing,
// and a refused or failed read sends no subscriber a body. The hub's lock and its test notes are
// in no stage, so the stages sum to a little less than the recompute's elapsed time.
type deliveryRecomputeTimes struct {
	read, compute, encode, revision, diff time.Duration
	board                                 legionBoardReadTimes
}

// finishRecompute records one recompute's shared log line and test observation. The line carries
// the recompute's elapsed time, its counts and then the time of each of its stages
// (deliveryRecomputeTimes) as read_ms, compute_ms, encode_ms, revision_ms and diff_ms. The stages
// come after every other field, since legionbench's drive reads the line only up to elapsed_ms
// (recomputeLine), and they keep a tenth of a millisecond where elapsed_ms is whole: a stage that
// ran, a delta for one subscriber or the whole compute of a small view, is routinely under a
// millisecond, and a whole number would log it 0, as a stage that did not run is.
//
// After the stages come the parts of the read stage, to a tenth of a millisecond each, as
// read_cards_ms, read_priority_ms, read_facts_ms, read_grow_ms, read_open_ms, read_open_grow_ms,
// read_cursor_ms and read_wait_ms (a Legion board's, legionBoardReadTimes, 0.0 for every other
// kind and for a board read that did not reach them), and read_other_ms, the read stage less a
// board's cards, priority, facts and grow: the change position, the project's own read
// (loadProject), the read of the open rows or of the cursor where either outlasts the two card
// reads beside it (readRecorded and readIssues, of which cards counts the longer), and the whole
// of any other kind's reads. read_open_ms, read_open_grow_ms, read_cursor_ms and read_wait_ms lie
// inside the other parts rather than beside them. Then comes marks, every mark of the view the
// recompute took over (recomputeMarks), and expiry:1 for an expiry's, which answers no mark. Last,
// where a project-timeline view's recompute ran a read, comes read, which read ran
// (readKindPatched or readKindFull), and, for a full read of a view that held a read, fallback, the
// case that sent it there; the note names both too.
func (h *deliveryHub) finishRecompute(spec deliveryLiveSpec, cause string, started time.Time, prs, runs, subscribers, sent int, times deliveryRecomputeTimes, marks map[string]int, read, fallback string) {
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	board := times.board
	other := times.read - board.cards - board.priority - board.facts - board.grow
	line := fmt.Sprintf("dispatch: delivery live recompute view=%s cause=%s elapsed_ms=%d prs=%d runs=%d subscribers=%d sent=%d read_ms=%.1f compute_ms=%.1f encode_ms=%.1f revision_ms=%.1f diff_ms=%.1f read_cards_ms=%.1f read_priority_ms=%.1f read_facts_ms=%.1f read_grow_ms=%.1f read_open_ms=%.1f read_open_grow_ms=%.1f read_cursor_ms=%.1f read_wait_ms=%.1f read_other_ms=%.1f marks=%s",
		spec.kind, cause, time.Since(started).Milliseconds(), prs, runs, subscribers, sent,
		ms(times.read), ms(times.compute), ms(times.encode), ms(times.revision), ms(times.diff),
		ms(board.cards), ms(board.priority), ms(board.facts), ms(board.grow), ms(board.open), ms(board.openGrow), ms(board.cursor), ms(board.wait), ms(other),
		recomputeMarks(marks))
	if read != "" {
		line += " read=" + read
		if fallback != "" {
			line += " fallback=" + fallback
		}
	}
	log.Print(line)
	h.note(deliveryHubNote{what: "recompute end", view: spec.key, cause: cause, sent: sent, read: read, fallback: fallback})
}

// installHoldLocked makes the hold a project-timeline view's read leaves (read.hold) the view's,
// in place of the one it held, which the read answered from or replaced; a read that leaves none, a
// view of a custom window's, leaves it holding none. The hold is dropped, and the view's next read
// is the full read (fallbackCap), where the generation's holds together with it would pass the
// hub's cap (heldCap, projectTimelineHeldCap), and where the log was reset while it read (the
// epoch the recompute began at is not the generation's), since its position names nothing in the
// new log. mu is held.
func (h *deliveryHub) installHoldLocked(g *hubGeneration, view *deliveryView, read *deliveryViewRead, epoch int64) {
	g.dropHoldLocked(view)
	view.capped = false
	hold := read.hold
	if hold == nil || g.epoch != epoch || read.epoch != epoch {
		return
	}
	if g.heldBytes+hold.bytes > h.heldCap {
		view.capped = true
		slog.Warn("dispatch: delivery live hub dropped a project-timeline view's held read, which would pass the cap on what the views hold",
			"view", view.spec.key, "view_bytes", hold.bytes, "held_bytes", g.heldBytes, "cap_bytes", h.heldCap)
		return
	}
	view.hold, view.holdBytes = hold, hold.bytes
	g.heldBytes += hold.bytes
}

// dropHoldLocked takes the hold off view and its bytes off the generation's count. mu is held.
func (g *hubGeneration) dropHoldLocked(view *deliveryView) {
	g.heldBytes -= view.holdBytes
	view.hold, view.holdBytes = nil, 0
}

// recomputeMarks is the marks field of a recompute's line: each kind of mark it took over, by
// kind in order, with how many of it, as kind:n joined by commas, and none where it took over
// none (a read that failed before its change position, or ran across a reset of the change log,
// leaves the view's marks to the recompute after it).
func recomputeMarks(marks map[string]int) string {
	if len(marks) == 0 {
		return "none"
	}
	var field []byte
	for _, kind := range slices.Sorted(maps.Keys(marks)) {
		if len(field) > 0 {
			field = append(field, ',')
		}
		field = append(append(field, kind...), ':')
		field = strconv.AppendInt(field, int64(marks[kind]), 10)
	}
	return string(field)
}

// deliveryLiveCompute is a timeline's, a measures' or a project timeline's body for [from, to),
// from a population read for that window or narrowed to it, each source repository's runs judged
// by its own rule of rules: a project timeline's population is its project's
// (projectTimelinePopulation), cut to the view's limit from its newest row.
func deliveryLiveCompute(spec deliveryLiveSpec, rules *delivery.SourceRules, pop deliveryPopulation, from, to, now time.Time) any {
	switch spec.kind {
	case deliveryLiveTimeline:
		return deliveryTimelineCompute(rules, pop, from, to, now)
	case deliveryLiveProjectTimeline:
		return projectTimelineCompute(rules, pop, from, to, spec.projectTimelineLimit(), 0)
	}
	return deliveryMeasuresCompute(rules, pop, from, to, now)
}

// sendLocked answers every sub of view from its body, and counts the frames it sent.
func (h *deliveryHub) sendLocked(g *hubGeneration, view *deliveryView) int {
	sent := 0
	for sub := range view.subs {
		if h.answerLocked(g, sub) {
			sent++
		}
	}
	return sent
}

// answerLocked sends sub what it needs to hold its view's body (answerBodyLocked) and, after its
// first answer, the verdict the generation knows, when it knows one (Subscribe). It reports
// whether it sent sub a snapshot or a delta.
func (h *deliveryHub) answerLocked(g *hubGeneration, sub *deliverySub) bool {
	sent := h.answerBodyLocked(sub)
	if sub.needsVerdict {
		sub.needsVerdict = false
		if g.known {
			sub.conn.Send(g.freshnessFrameLocked(g.sent))
		}
	}
	return sent
}

// answerBodyLocked sends sub the snapshot, when it holds none, or the delta against its
// revisions, when anything differs.
func (h *deliveryHub) answerBodyLocked(sub *deliverySub) bool {
	view := sub.view
	sub.told = false
	if sub.needsSnapshot {
		sub.conn.Send(view.body.snapshot(sub.id, view.seq, view.changedAt))
		sub.revs, sub.needsSnapshot = view.body.revs, false
		return true
	}
	delta, changed := diffDeliveryBody(*view.body, sub.revs)
	if !changed {
		return false
	}
	delta.Sub, delta.Seq, delta.ChangedAt = sub.id, strconv.FormatInt(view.seq, 10), view.changedAt
	sub.conn.Send(delta)
	sub.revs = view.body.revs
	return true
}
