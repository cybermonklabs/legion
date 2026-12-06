package api

import (
	"encoding/json"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// intake moves g's change-log cursor and applies the relay's events, until g ends.
//
// ready closes once the change log's cursor is read. The relay subscription the events arrive on
// waits for a safe horizon (firstRelayCursor), which an event write of Dispatch's own database
// holds back for as long as it stays open, and neither the worker's answers nor the change log
// depend on it, so it is taken on a goroutine of its own (seedEvents) and handed to
// this one (applyFeed). Until it is, the hub acts on no event; the subscription's head, read
// before the open P0 issues it arrives with, is what leaves no gap: every event at or below the
// head was committed and is final before the reads that follow it (those P0 issues, each view's
// recompute) run, and every event above it arrives on the feed. The listener's connection
// (onConnected) catches the change log up after its LISTEN for the same reason, marks every
// Legion view, which a notification lost before that LISTEN would otherwise leave stale until
// the next one came, with no bound (dirtyLegionViews), and reads the freshness row again, which a
// freshness notification lost then would leave older on every open page (readFreshness).
func (h *deliveryHub) intake(g *hubGeneration) {
	var feed relaySubscription
	var held, open bool
	defer func() {
		if held {
			feed.cancel()
		}
	}()
	for attempt := 1; !h.readChangeCursor(g); attempt++ {
		if !waitFor(g.ctx, pglisten.RedialBackoff(attempt)) {
			return
		}
	}
	close(g.ready)
	for {
		var events <-chan relayedEvent
		if open {
			events = feed.events
		}
		select {
		case <-g.ctx.Done():
			return
		case taken := <-g.feeds:
			// The overflowed or ended subscription is cancelled only once the new one stands, so
			// the relay's generation runs on between the two.
			if held {
				feed.cancel()
			}
			feed, held, open = taken.feed, true, true
			h.applyFeed(g, taken)
		case <-g.wakeChanges:
			h.catchUp(g)
		case <-g.connected:
			h.catchUp(g)
			h.dirtyLegionViews(g)
			h.readFreshness(g)
			h.note(deliveryHubNote{what: "connected"})
		case <-g.wakeFreshness:
			h.readFreshness(g)
		case done := <-g.barrier:
			h.catchUp(g)
			close(done)
		case relayed, more := <-events:
			if !more {
				// The feed fell its buffer behind, or the relay's generation ended (a reset of the
				// event log): events may have gone by unapplied. Subscribe again, then read the
				// open P0 issues afresh and recompute every view a missed event can have moved
				// (applyFeed).
				open = false
				h.note(deliveryHubNote{what: "feed closed"})
				h.seedEvents(g)
				continue
			}
			h.receive(g, relayed.Event)
		}
	}
}

// hubEventFeed is a relay subscription seedEvents took for the intake, with the open P0 issues as
// they stood once it had.
type hubEventFeed struct {
	feed relaySubscription
	p0   map[string]struct{}
}

// seedEvents subscribes g to the relay's feed on a goroutine of its own, run on g's context, and
// hands it to the intake on g.feeds; until the intake takes it the hub acts on no event. It is
// the generation's first subscription and the one after a feed closed.
//
// The subscribe waits for the relay's first cursor when it starts a generation, which an open
// event write of this database can hold back, which is why it does not run on the intake's
// goroutine: the hub's ready, its delivery changes and its views' answers do not wait for the
// event horizon. The open P0 issues are read after the subscription stands, so they hold every
// event at or below its head, none of which arrives on the feed.
//
// A subscribe or a read that fails is tried again after the listener's redial backoff. The hand
// over waits for the intake to take the feed (g.feeds has no slot) and gives up when g ends,
// cancelling the feed, so a feed the intake will never take leaves no goroutine behind for running
// to wait on, and no subscription the relay would keep its generation running for. The "feed
// ready" note is made as the hand-over begins.
func (h *deliveryHub) seedEvents(g *hubGeneration) {
	h.running.Add(1)
	go func() {
		defer h.running.Done()
		for attempt := 1; ; attempt++ {
			feed, err := h.server.eventRelay.subscribe(g.readContext(), deliveryHubFeedBuffer)
			var p0 map[string]struct{}
			if err == nil {
				if p0, err = delivery.OpenP0Keys(g.readContext(), h.server.deps.Store.Pool); err != nil {
					feed.cancel()
				}
			}
			if err == nil {
				h.note(deliveryHubNote{what: "feed ready", eventID: feed.head})
				select {
				case g.feeds <- hubEventFeed{feed: feed, p0: p0}:
				case <-g.ctx.Done():
					feed.cancel()
				}
				return
			}
			if g.ctx.Err() != nil {
				return
			}
			slog.Warn("dispatch: delivery live hub could not take the live event stream's feed; retrying", "error", err)
			if !waitFor(g.ctx, pglisten.RedialBackoff(attempt)) {
				return
			}
		}
	}()
}

// applyFeed takes the feed seedEvents stood up, with the open P0 issues read with it, and marks
// dirty every view an event can move (deliveryView.movedBy's rule for an event the hub did not
// see): a view computed before it read the database at a moment the hub cannot place against the
// feed's head may have missed an event at or below it, which no feed will carry. A view no event
// moves keeps its answer, as an evals view no facet narrows, an items view, a legion-read view and
// the Pipeline do: what moves it reaches the hub on the change log, a notification or its expiry,
// none of which waits for the feed. A view whose read is under way is judged by the answer that
// read installs rather than by the one it holds (heardFeed, recheckHeardLocked), since the read
// may have passed a row before an event at or below the head committed; and a view with no answer
// is marked by none of it (movedBy reads its body), since its read is still ahead or under way.
// A read that has not yet taken its change position takes it under the hub's lock after this, so
// it reads after every event at or below the head.
//
// For the same reason it drops the P0 state recorded for a recompute's read under way (p0Heard),
// so that recompute installs nothing over the set read here: its read may have missed an event of
// the gap between the two feeds, which neither carried, and the view shows the unowned P0 list,
// which an event can move, so recheckHeardLocked marks it to be read again.
func (h *deliveryHub) applyFeed(g *hubGeneration, taken hubEventFeed) {
	now := h.clock.Now()
	h.mu.Lock()
	g.p0, g.p0Heard = taken.p0, nil
	h.dirtyMovedLocked(g, hubEvent{unseen: true}, now)
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "events seeded", eventID: taken.feed.head})
}

// readChangeCursor moves the cursor to the head of the delivery change log, a read of the log to
// its end, whose ReadAt is the hub's clock as it stood before the read.
func (h *deliveryHub) readChangeCursor(g *hubGeneration) bool {
	checked := h.clock.Now()
	head, err := delivery.ChangesHead(g.readContext(), h.server.deps.Store.Pool)
	if err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live hub could not read where the change log stands; retrying", "error", err)
		}
		return false
	}
	head.ReadAt = checked
	h.mu.Lock()
	defer h.mu.Unlock()
	g.change = head
	return true
}

// catchUp catches the change log up; a read that fails is tried again a second later.
func (h *deliveryHub) catchUp(g *hubGeneration) {
	if err := h.catchUpChanges(g); err != nil && g.ctx.Err() == nil {
		slog.Warn("dispatch: delivery live hub could not read the delivery changes; retrying", "error", err)
		time.AfterFunc(time.Second, func() { signal(g.wakeChanges) })
	}
}

// catchUpChanges reads every delivery change after the cursor, marking the views each can touch.
// It first moves the change log's pending rows into the log (delivery.DrainPending): an eval or
// Legion write's change rows wait there until a drain moves them, their notification wakes this
// hub at the write's commit, and the write's own drain may not have run, its process killed
// between the two. Before each read it checks for a lost cursor by the log's one rule
// (delivery.CursorLost), on the hub's own clock; a lost cursor moves to the newest row and marks
// every view dirty.
//
// The clock is read once before each page, for the check and for the cursor's ReadAt: a page
// shorter than its limit and a move to the newest row read the log to its end and take that
// reading, and a full page moves the cursor and leaves its ReadAt where it stood
// (delivery.ChangeCursor and its Through). Where the server logs at slog's debug level, each page
// of changes read logs the positions it read, how many marks they made, and when they made them.
func (h *deliveryHub) catchUpChanges(g *hubGeneration) error {
	ctx, pool := g.readContext(), h.server.deps.Store.Pool
	if _, err := delivery.DrainPending(ctx, pool); err != nil {
		return err
	}
	for {
		h.mu.Lock()
		cursor := g.change
		h.mu.Unlock()
		checked := h.clock.Now()
		lost, err := delivery.CursorLost(ctx, pool, cursor, checked)
		if err != nil {
			return err
		}
		if lost {
			head, err := delivery.ChangesHead(ctx, pool)
			if err != nil {
				return err
			}
			head.ReadAt = checked
			now := h.clock.Now()
			h.mu.Lock()
			defer h.mu.Unlock()
			g.change = head
			g.epoch++
			h.dirtyAllLocked(g, now, deliveryMarkCursorLost)
			return nil
		}
		changes, err := delivery.ChangesSince(ctx, pool, cursor.Seq, deliveryLivePage)
		if err != nil {
			return err
		}
		now := h.clock.Now()
		h.mu.Lock()
		marks := h.markChangesLocked(g, changes, now)
		g.change = g.change.Through(changes, deliveryLivePage, checked)
		h.mu.Unlock()
		if len(changes) > 0 && slog.Default().Enabled(ctx, slog.LevelDebug) {
			slog.Debug("dispatch: delivery live hub read changes", "after", cursor.Seq, "through", changes[len(changes)-1].Seq,
				"changes", len(changes), "marks", marks, "marked_unix_us", evals.UnixMicros(now))
		}
		if len(changes) < deliveryLivePage {
			return nil
		}
	}
}

// receive applies one event of the relay's feed. The relay publishes every committed event once,
// in id order, so the hub keeps no cursor of the event log: a gap in what it receives is a feed
// that closed, which intake answers.
func (h *deliveryHub) receive(g *hubGeneration, event model.Event) {
	now := h.clock.Now()
	h.mu.Lock()
	h.applyEventLocked(g, event, now)
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "event", eventID: event.ID})
}

// applyEventLocked marks the views one event can touch, by the rule deliveryView.movedBy holds,
// which applyFeed marks by too: an issue write or claim the views whose issues or their ancestors
// hold the issue, and every timeline and measures view when the issue is a P0 before or after it
// (the unowned P0 count each shows); an architecture import every view whose answer read the
// component model; and a session's titled write every view that shows the session under another
// title than the one it wrote under, while a write carrying no title takes no name away and marks
// nothing. A project write (project.updated, which a write of its default repository appends)
// marks no view: every view reads the published default repositories, which the refresher's
// commit moves and logs (delivery.EvalDaysWrittenByDefaults, touchedBy).
// Those are every writer of a field the Delivery page shows (Task 0 Step 18: route has one writer,
// PATCH /api/v1/issues/{key}, whose event is issue.updated or issue.closed). The event is the
// relay's, shared with every other subscriber, and is only read. Every issue event is applied, a
// quiet one (notify false) as surely as any other: a write that moves the priority other issues
// take from the issue it writes appends a quiet issue.updated on each of them, and that is all
// that tells the hub of their new priority (J3 of dispatch://INFRA-5793).
//
// A mark judges a view by the issues, ancestors and sessions its last answer names, and by the
// component model it read (none of them before its first), while a view whose read is under way
// (reading, set as that read took its change position) names its own only once the read lands:
// an event about an issue or a session only that read names, or an import of a model only that
// read reads, marks nothing here. So every event also records on such a view what it touched
// (hearLocked), for recompute to check against the answer its read gives (recheckHeardLocked).
func (h *deliveryHub) applyEventLocked(g *hubGeneration, event model.Event, now time.Time) {
	var issueKey string
	if event.IssueKey != nil {
		issueKey = *event.IssueKey
	}
	switch event.Type {
	case "issue.created", "issue.updated", "issue.closed":
		var issue issueEventP0
		// An issue event's payload is the JSON the log holds (readEventRows).
		payload, _ := event.Payload.(json.RawMessage)
		key := issueKey
		if err := json.Unmarshal(payload, &issue); err == nil && issue.Key != "" {
			key = issue.Key
		}
		_, before := g.p0[key]
		after, decided := issue.openP0()
		if !decided {
			after = before
		}
		if after {
			g.p0[key] = struct{}{}
		} else {
			delete(g.p0, key)
		}
		if decided && g.p0Heard != nil {
			g.p0Heard[key] = after
		}
		h.dirtyMovedLocked(g, hubEvent{issue: key, p0: before || after}, now)
	case "issue.claimed", "issue.released":
		// A claim carries no priority (IssueClaimEventPayload), so p0 answers for it.
		_, p0 := g.p0[issueKey]
		h.dirtyMovedLocked(g, hubEvent{issue: issueKey, p0: p0}, now)
	case "architecture.synced":
		h.dirtyMovedLocked(g, hubEvent{architecture: true}, now)
	}
	if event.Actor.Kind == "session" && event.Actor.ID != "" {
		origin := event.Actor.Origin
		if origin == nil || origin.SessionTitle == "" {
			// The name delivery.ResolveSessionTitles reads is the newest title the session
			// stamped, which a write carrying none does not take away. So such a write is no
			// retitle: it marks no view, and nothing is recorded for the session, which
			// recheckHeardLocked would replay as one.
			return
		}
		h.dirtyMovedLocked(g, hubEvent{session: event.Actor.ID, title: origin.SessionTitle}, now)
	}
}

// issueEventP0 is what the hub reads of an issue event's payload, the issue (model.Issue) cut to
// what decides whether it is an open P0. ResolvedPriority is kept raw, so a payload with no
// resolved_priority key, which a build before dispatch://INFRA-5793 writes while a release rolls,
// is told from one whose resolved_priority is null, an issue that resolves no priority at all.
type issueEventP0 struct {
	Key              string          `json:"key"`
	Status           string          `json:"status"`
	Priority         *int            `json:"priority"`
	ResolvedPriority json.RawMessage `json:"resolved_priority"`
}

// openP0 is whether the payload's issue is an open P0 after its event, and whether the payload
// decides that at all (the plan's state table "The hub's P0 set"): a done issue is none, whatever
// its priority; else its resolved_priority is 0; else, with no resolved_priority key, its own
// priority is 0 where it has one. A payload with no resolved_priority key and no own priority
// decides nothing: the issue takes a priority from above that the build which wrote it does not
// say, so the hub keeps what it knew, and an older build's edit of an issue that takes P0 from
// above does not take it out.
func (issue issueEventP0) openP0() (p0, decided bool) {
	switch {
	case issue.Status == "done":
		return false, true
	case issue.ResolvedPriority != nil:
		var resolved *int
		if err := json.Unmarshal(issue.ResolvedPriority, &resolved); err != nil {
			return false, false
		}
		return isPriorityZero(resolved), true
	case issue.Priority != nil:
		return *issue.Priority == 0, true
	default:
		return false, false
	}
}

// installP0Locked installs open, the open P0 issues a recompute's read found, as g's set, with the
// P0 state each issue event heard since that read took its change position decided applied over
// it (p0Heard): the event may have committed after the read passed its issue's row, and an
// event's state stands over the read's where both speak of one issue. Once a feed was taken during
// the read (applyFeed), p0Heard is nil and the set read with that feed stands.
func (g *hubGeneration) installP0Locked(open map[string]struct{}) {
	if g.p0Heard == nil {
		return
	}
	for key, p0 := range g.p0Heard {
		if p0 {
			open[key] = struct{}{}
		} else {
			delete(open, key)
		}
	}
	g.p0 = open
}

// hubEvent is what the hub's marks read of one of the relay's events (deliveryView.movedBy): the
// issue an issue write or claim is about, with p0 when the issue is an open P0 before or after it;
// the session a titled write was made by, with the title it wrote under; an architecture import;
// or, unseen, an event the hub did not see, one at or below the head of a feed taken after a
// view's read (applyFeed), which may be any of those.
type hubEvent struct {
	issue          string
	p0             bool
	session, title string
	architecture   bool
	unseen         bool
}

// movedBy is whether event can move the view's answer: the one rule applyEventLocked marks views
// by, recheckHeardLocked judges a read's answer by, and applyFeed marks by for the events no feed
// carried. A view is judged by the issues, ancestors and sessions its last answer names and by
// whether that answer read the component model (components), none of them before its first:
//
//   - an issue write or claim moves a view whose answer names the issue or holds it among the
//     ancestors of the issues it names, and, for an open P0 before or after it, every view that
//     shows the unowned P0 list (showsIssue);
//   - a session's titled write moves a view that shows the session under another title
//     (showsSessionRetitled);
//   - an architecture import, which rewrites a project's components, moves a view whose answer
//     read them: a population read with its labels (nameShown: a timeline, a project timeline
//     and a measures view whose query selects), and a narrowed evals view that selects by
//     priority or component (evalNarrowing.components). Nothing else a view reads holds a
//     component: the Pipeline's lead times select nothing, and an evals view no facet narrows,
//     an items view and every Legion view read no issue's components;
//   - an event the hub did not see moves a view any of those can move, one that names an issue,
//     an ancestor or a session, shows the unowned P0 list or read the component model, where it
//     holds an answer: a view with no body holds none such an event can have moved, since before
//     its first answer its read is still ahead or under way, and after a refusal
//     (viewReads.refusal) its subscribers hold no body. So an evals view no facet narrows, an
//     items view, a legion-read view, a legion_issue view and the Pipeline are moved by no event.
func (view *deliveryView) movedBy(event hubEvent) bool {
	switch {
	case event.unseen:
		return view.body != nil && (len(view.issues) > 0 || len(view.ancestors) > 0 || len(view.sessions) > 0 ||
			view.spec.classes().unownedP0 || view.components)
	case event.architecture:
		return view.components
	case event.session != "":
		return view.showsSessionRetitled(event.session, event.title)
	default:
		return view.showsIssue(event.issue, event.p0)
	}
}

// dirtyMovedLocked marks every view of g that event can move (movedBy), and records event on each
// view whose read is under way (hearLocked), whose answer recompute judges by it once that read
// lands (recheckHeardLocked).
func (h *deliveryHub) dirtyMovedLocked(g *hubGeneration, event hubEvent, now time.Time) {
	mark := deliveryMarkEvent
	if event.unseen {
		mark = deliveryMarkFeed
	}
	for _, view := range g.views {
		if view.movedBy(event) {
			h.markDirtyLocked(g, view, now, mark)
		}
		if view.reading {
			view.hearLocked(event)
		}
	}
}

// hearLocked records event on a view whose read is under way (reading): an issue with whether it
// was a P0 before or after any event heard of it, a session with the newest title it wrote under,
// and whether an architecture import was heard, or a feed taken (applyFeed).
func (view *deliveryView) hearLocked(event hubEvent) {
	switch {
	case event.unseen:
		view.heardFeed = true
	case event.architecture:
		view.heardArchitecture = true
	case event.session != "":
		if view.heardSessions == nil {
			view.heardSessions = map[string]string{}
		}
		view.heardSessions[event.session] = event.title
	default:
		if view.heardIssues == nil {
			view.heardIssues = map[string]bool{}
		}
		view.heardIssues[event.issue] = view.heardIssues[event.issue] || event.p0
	}
}

// recheckHeardLocked marks view dirty when an event heard since its read took its change position
// can move the answer recompute has just installed (movedBy), and clears the record.
func (h *deliveryHub) recheckHeardLocked(g *hubGeneration, view *deliveryView, now time.Time) {
	moved := view.heardFeed && view.movedBy(hubEvent{unseen: true}) ||
		view.heardArchitecture && view.movedBy(hubEvent{architecture: true})
	for key, p0 := range view.heardIssues {
		moved = moved || view.movedBy(hubEvent{issue: key, p0: p0})
	}
	for session, title := range view.heardSessions {
		moved = moved || view.movedBy(hubEvent{session: session, title: title})
	}
	if moved {
		h.markDirtyLocked(g, view, now, deliveryMarkEvent)
	}
	view.reading, view.heardIssues, view.heardSessions, view.heardArchitecture, view.heardFeed = false, nil, nil, false, false
}

// showsIssue is whether a write to the issue key, a P0 before or after it when p0, can move the
// view's answer: the view's population, or its ancestors, names the issue, or the view shows the
// unowned P0 list and the issue is a P0. A Legion board names its own issues and shows no P0
// list, so only the first rule reaches it; a legion_issue view names no issue, and an evals view
// no facet narrows neither names one nor shows the list, so no issue write reaches either (an
// evals view's unowned-p0 count is a stored row, whose rewrite the change log carries).
func (view *deliveryView) showsIssue(key string, p0 bool) bool {
	_, named := view.issues[key]
	_, ancestor := view.ancestors[key]
	return named || ancestor || (p0 && view.spec.classes().unownedP0)
}

// showsSessionRetitled is whether the view shows session under another title than title.
func (view *deliveryView) showsSessionRetitled(session, title string) bool {
	shown, ok := view.sessions[session]
	return ok && shown != title
}

func (h *deliveryHub) dirtyAllLocked(g *hubGeneration, now time.Time, mark string) {
	for _, view := range g.views {
		h.markDirtyLocked(g, view, now, mark)
	}
}

// markChangesLocked marks, for each change, the views it can touch (touchedBy) whose answer does
// not already hold it: a change at or before a view's last answer, or the position of the read
// under way, marks nothing. Each mark is counted by the change's kind (countMark).
//
// An eval_days change that the refresher's rewrite of a delivery settings change wrote carries the
// rewrite's mark (delivery.EvalDaysWrittenBySettingsRewrite in its RunKind, which the rewrite's
// transaction sets: evals.MarkSettingsRewrite), and marks with cause settings-rewrite; one its
// rebuild of a span or a rebuild's flip wrote carries the rebuild's
// (delivery.EvalDaysWrittenByRebuild, evals.MarkRebuild), and marks with cause rebuild; and one its
// page logs in the commit that publishes the projects' default repositories carries the
// publishing's (delivery.EvalDaysWrittenByDefaults), and marks with cause defaults. None of them
// waits for a quiet (delivery.EvalDaysImmediate, markLocked). One the refresher's page wrote
// of the days its changes name (delivery.EvalDaysWrittenByPage, evals' writePageDays) marks with
// cause change and paces the view: it waits for no quiet either, but for viewPace after the
// view's last recompute's read took its marks over (dirtyDue), since a burst of writes reaches
// the refresher's pages and the pages commit one after another. Every other change waits the
// quiet. The mark is the change's own. The rewrite, the rebuild, the publishing and the page's
// write each write what they move in one transaction, so their changes reach the log together,
// and the one recompute they make due answers them all. Each mark is one the change log made
// (markLocked with outside false), so a view the changes alone marked can take the patched read
// (fallbackOutside). It answers how many marks it made, one for each change and view.
func (h *deliveryHub) markChangesLocked(g *hubGeneration, changes []delivery.Change, now time.Time) int {
	marks := 0
	for _, change := range changes {
		cause := deliveryCauseChange
		if delivery.EvalDaysImmediate(change) {
			switch change.RunKind {
			case delivery.EvalDaysWrittenByRebuild:
				cause = deliveryCauseRebuild
			case delivery.EvalDaysWrittenByDefaults:
				cause = deliveryCauseDefaults
			default:
				cause = deliveryCauseSettingsRewrite
			}
		}
		paced := delivery.EvalDaysPaced(change)
		for _, view := range g.views {
			if change.Seq > max(view.seq, view.readingSeq) && view.touchedBy(change, now) {
				h.markLocked(g, view, now, cause, change.Kind, false)
				view.paced = view.paced || paced
				marks++
			}
		}
	}
	return marks
}

// markDirtyLocked marks view for a recompute and wakes g's worker, counting the mark by what made
// it (countMark): a subscribe (deliveryCauseSubscribe), whose mark waits for no quiet and is the
// recompute's cause, or a change of any kind (a delivery change's kind or a deliveryMark), whose
// cause is deliveryCauseChange.
func (h *deliveryHub) markDirtyLocked(g *hubGeneration, view *deliveryView, now time.Time, mark string) {
	cause := deliveryCauseChange
	if mark == deliveryCauseSubscribe {
		cause = deliveryCauseSubscribe
	}
	h.markDirtyAsLocked(g, view, now, cause, mark)
}

// markDirtyAsLocked marks view for a recompute, for cause, and wakes g's worker, a mark that did
// not come from the change log (markLocked with outside true): an event's, a subscribe's, a Legion
// notification's, the hub's own rules', a failed read's retry's, and a follower's mark of its
// leader (markLeaderLocked). mark is what the mark is counted by (countMark).
func (h *deliveryHub) markDirtyAsLocked(g *hubGeneration, view *deliveryView, now time.Time, cause, mark string) {
	h.markLocked(g, view, now, cause, mark, true)
}

// markLocked marks view for a recompute, for cause, and wakes g's worker. Marks coalesce on the
// view whatever their cause, so one recompute answers every mark made before its read takes them
// over (deliveryHub.read). Four marks wait for no quiet (immediate): a subscribe's, whose sub
// waits for its first answer, a settings rewrite's, a rebuild's and a publishing of the defaults'
// (markChangesLocked), and a page's write of its days waits for its pace alone (paced, set by
// markChangesLocked). The quiet gathers a burst of changes into one recompute, and a rewrite, a
// rebuild or a publishing has no burst left to gather, since the refresher writes what it moves in
// one transaction, whose changes arrive in one drain. Its page has meanwhile waited for the
// refresher's pass, which shares with the recompute the 2 s R14 gives the change. A view that
// follows a leader g holds (deliveryLiveSpec.leader) is answered by that leader's read alone, so
// its mark marks the leader too (markLeaderLocked): the one read the mark asks for. mark is what
// the mark is counted by (countMark). A mark that came from anywhere but the change log (outside)
// is recorded on the view (deliveryView.outsideMark) until a read takes its marks over, since a
// patched read of a project-timeline view reads the change log's changes alone and answers no
// such mark (fallbackOutside).
func (h *deliveryHub) markLocked(g *hubGeneration, view *deliveryView, now time.Time, cause, mark string, outside bool) {
	if !view.dirty {
		view.dirty, view.firstDirty, view.cause = true, now, cause
	}
	view.lastDirty = now
	view.outsideMark = view.outsideMark || outside
	if cause == deliveryCauseSubscribe || cause == deliveryCauseSettingsRewrite || cause == deliveryCauseRebuild || cause == deliveryCauseDefaults {
		view.immediate, view.cause = true, cause
	}
	view.countMark(mark)
	signal(g.wakeWork)
	h.markLeaderLocked(g, view, now, cause, mark)
}

// markLeaderLocked marks the leader of view for a recompute, with cause and mark, where view
// follows one g holds (deliveryLiveSpec.leader), and does nothing for a view that follows none: a
// follower is never read for itself while its leader is held (runDue), so what moves it is
// answered by the leader's next read, which the mark asks for. A leader follows none, so this ends
// with it.
func (h *deliveryHub) markLeaderLocked(g *hubGeneration, view *deliveryView, now time.Time, cause, mark string) {
	if leader := g.views[view.spec.leader]; leader != nil {
		h.markDirtyAsLocked(g, leader, now, cause, mark)
	}
}

// countMark counts one mark of the view by what made it, for the recompute whose read takes the
// view's marks over (deliveryHub.read).
func (view *deliveryView) countMark(mark string) {
	if view.marks == nil {
		view.marks = map[string]int{}
	}
	view.marks[mark]++
}

// touchedBy is whether a delivery change can move the view's answer (plan v4 Task 7 Step 7's
// table), by the change's kind: a write of the stored facts, of an eval's rows or of a filing is
// answered by its own arm, and every other kind is a delivery row, which moves only a view that
// reads the delivery rows (touchedByDeliveryRow, behind that test) and pr-ci's items views
// (touchedByItemsRun).
//
// The rows the named kinds write are rows no delivery view reads, but for three: the timeline, the
// measures and the Pipeline read the current versions of the evals that judge or rank their
// figures (deliveryLiveClasses.evalVersions), and the timeline and the measures fold the failure
// measures' day rows (deliveryLiveClasses.evalDays), so a version of one of those evals, or a
// write of those rows, marks them here; and they answer under the rules recorded with the day
// rows, which the refresher's commit that brings the rows to the settings moves.
//
// A change of the delivery settings marks no evals or items view. Such a view reads the settings
// and the day rows together: the source repositories recorded with the rows choose the rows of the
// evals that read them (evals.DeployReposIn, evals.DeployRepoOf), the one setting the list read
// takes, and the judged names are what the refresher built each repository's rows under. A
// recompute at the settings change would answer the new settings over rows the refresher has not
// rewritten yet, a state the inputs never had where one save moves a source's repository and a
// judged name together. The refresher's commit that brings the rows to the settings marks what it
// moved: its rewrite's eval_days changes, one of each eval whose rows moved under that eval's
// project, mark the evals views of the projects whose rows moved and the items views of those
// evals, and, where the recorded source repositories moved (one gained or lost), the commit that
// records them logs one eval_days change of no eval (delivery.SettingsApplied), which marks every
// evals and items view. Each marks at once (markChangesLocked). A change that moves no row and no
// source repository moves nothing an evals or items view reads, and marks none.
//
// A delivery view answers under the same recorded rules (readDeliveryRules, evals.BuiltSettingsIn),
// so a page shows the state the Evals tab shows: the change of a project's settings marks every
// one (touchedByDeliveryRow), since the settings hold the freshness it states and every setting the
// record does not keep, and its recompute answers the old rule still; the commit that records the
// new rules marks every one again, at once, through each change it logs, all of which carry the
// rewrite's mark (delivery.EvalDaysWrittenBySettingsRewrite): the rules recorded
// (delivery.SettingsRecorded), the settings applied, and each eval_days change of its rewrite.
func (view *deliveryView) touchedBy(change delivery.Change, now time.Time) bool {
	switch change.Kind {
	case delivery.ChangeKindIssueFacts:
		// One issue's stored Legion facts, which the Legion board is the one reader of
		// (legionfacts.ReadOpen and legionfacts.ReadShownClosed). The board's reads take the rows
		// of every open issue and of the issues it shows, every issue of each tree a card stands
		// in among them, so a row of an issue the board names nowhere yet - a new member of a shown
		// tree, the first row of an issue, a row a build's whole read writes - moves its answer as
		// a row of an issue it does name does: the change marks the board of its project, which
		// the trigger carries in the change's repo (migration 20261117100002), and a closed row of
		// a tree the board does not show is recomputed into the same body and sends nothing. No
		// other kind of view reads a facts row, so every delivery view is left: a build's whole
		// read rewrites every row of a project whose values or writer moved, and a timeline,
		// measures or pipeline answer cannot move when one does.
		return view.spec.kind == legionBoardView && view.spec.project == change.Repo
	case delivery.ChangeKindEvalReadings, delivery.ChangeKindEvalVersions, delivery.ChangeKindEvalDays:
		// One eval's readings, a new version of its definition, or its day rows: what the evals
		// view of the eval's project reads (readEvalList), and the items view of that eval
		// (readEvalItems), whose rows its readings and day rows are and whose definition names its
		// series and its min_n. The change's repo holds that project and its ref the eval
		// (migrations 20261117100012 to 20261117100014).
		//
		// Of the evals views of that project, a reading or a day row marks those whose answer can
		// hold the eval (listsChanged): a view of one kind lists the evals of that kind alone, and a
		// write of one of them moves no other eval's values, so a job write, which the refresher
		// folds into the delivery and CI evals' rows, recomputes no Legion view, and a Legion fact
		// no delivery or CI view. A version marks every one of them, since it can register an eval,
		// list it or move it to another kind.
		//
		// No other kind marks an evals view. A computed eval's value moves when the refresher
		// rewrites its day rows, after its input's own change (a pull request, a run, a stored
		// fact, a filing, the settings row) was logged: a view woken by the input would read the
		// rows before the rewrite, and the eval_days change of the rewrite is what wakes it. The
		// eval_days change of no eval is the refresher's word that the rows stand at the delivery
		// settings under source repositories that moved (delivery.SettingsApplied), which every
		// evals and items view reads, whatever its project.
		//
		// Every eval_days change that carries the settings rewrite's mark, that word, the word that
		// the rules are recorded (delivery.SettingsRecorded) and each change of the rewrite's rows,
		// is logged by a commit that records the rules the rows stand built under, which every
		// delivery view answers under: it marks every view that reads the delivery rows.
		//
		// A new version of an eval a delivery view reads (its definition or one of its series)
		// marks every view of that kind too, and readings mark none: the timeline's and the
		// measures' KPIs and the Pipeline's lead-time cards are judged by the targets of the
		// delivery evals, and the Pipeline ranks its slowest jobs by the min_n of pr-ci's job
		// series, each of the project whose deploy source reads the deploy repository, a source
		// that names no repository reading its project's published default
		// (evals.Store.DeployRepoEvals), which a register write sets and a project's seed first
		// writes. Which project that is, no view holds, so the version in any project marks it,
		// and a recompute that reads the same evals sends nothing. The refresher's commit that
		// moves that project (delivery.JudgingMoved) marks every such view too; a person's write
		// of a default repository marks none until it does. Other day rows mark a delivery view
		// only where its answer folds them: the timeline's and the measures' failure measures are
		// the three failure evals' day rows of the delivery-on project
		// (evals.Store.DeploymentFailures), which no view names either, so a write of them in any
		// project marks those views.
		//
		// A project timeline counts a row no issue attributes for the project whose published
		// default repository holds it, and a deploy that ships nothing for the project whose deploy
		// source reads its repository under the published defaults (evals.Attribution). The
		// refresher's commit that publishes the defaults logs each project whose default it moved,
		// which marks that project's timeline views, and each deploy repository whose judging
		// project (the one whose source reads it) it moved, which marks every timeline view, since
		// the change names the repository and not the projects it moved between
		// (delivery.EvalDaysWrittenByDefaults). It answers under the recorded rules as every
		// delivery view does, so the settings rewrite's changes mark it too.
		switch view.spec.classes().reads {
		case viewReadsEvals:
			return delivery.SettingsApplied(change) || view.spec.project == change.Repo && view.listsChanged(change)
		case viewReadsEvalItems:
			return change.Ref == evals.EvalID(view.spec.project, view.spec.slug) || delivery.SettingsApplied(change)
		}
		if change.Kind == delivery.ChangeKindEvalDays && change.RunKind == delivery.EvalDaysWrittenBySettingsRewrite {
			return view.spec.classes().reads == viewReadsDelivery
		}
		if view.spec.kind == deliveryLiveProjectTimeline {
			return change.RunKind == delivery.EvalDaysWrittenByDefaults && (change.Repo == view.spec.project || delivery.JudgingMoved(change))
		}
		if delivery.JudgingMoved(change) {
			return len(view.spec.classes().evalVersions) > 0
		}
		named := func(slug string) bool { return change.Ref == evals.EvalID(change.Repo, slug) }
		switch change.Kind {
		case delivery.ChangeKindEvalVersions:
			return slices.ContainsFunc(view.spec.classes().evalVersions, named)
		case delivery.ChangeKindEvalDays:
			return slices.ContainsFunc(view.spec.classes().evalDays, named)
		}
		return false
	case delivery.ChangeKindIssueFilings:
		// One filing of a Legion session. No view reads a filing: the refresher does, and
		// rewrites the day's Legion rows, whose eval_days change marks the evals view; the
		// Legion board reads the stored facts (legionfacts.ReadOpen and legionfacts.ReadShownClosed)
		// and the daemon's state; and the delivery views read the delivery rows alone.
		return false
	case delivery.ChangeKindProductionEvents:
		// One write of the record of deploys and failed changes (dispatch://INFRA-978). No view
		// reads the record: the refresher does, and rewrites the three failure evals' day rows of
		// each project the row counts for, whose eval_days change marks that project's evals view
		// and every view that folds those rows: the timeline and the measures (above).
		return false
	default:
		// A delivery row. A view that reads none moves by other things: a Legion board by a read
		// of its daemon (legion.StateChannel) or a write of one of its issues (deliveryView.movedBy),
		// a legion_issue view by a read of its project's daemon or a write of one of its runs
		// (workflowstore.RunsChannel), and an evals view by the eval kinds above; an items view
		// reads pr-ci's runs and their jobs themselves besides (touchedByItemsRun), and a narrowed
		// evals view the pull requests and deploy runs its evals that count pull requests are built
		// from when it is read (deliveryLiveSpec.narrowed), which a delivery row's change marks as
		// it marks a measures view (touchedByDeliveryRow), so it is answered within R14's 2 s.
		switch view.spec.classes().reads {
		case viewReadsDelivery:
			return view.touchedByDeliveryRow(change, now)
		case viewReadsEvalItems:
			return view.touchedByItemsRun(change, now)
		case viewReadsEvals:
			return view.spec.narrowed && view.touchedByDeliveryRow(change, now)
		}
		return false
	}
}

// listsChanged reports whether change, an eval change of the view's project, can move the answer
// of an evals view. A version can register an eval, list one or move it to another kind, and a
// change of no eval is the publishing of the project's defaults, so each moves it whatever it
// lists. A reading or a day row moves it where the view holds no answer yet, or a read of it is
// under way (reading), whose answer can list what the one it holds does not; where the change
// spans a day at or past the end of the days the answer folded (through), as the refresher's write
// of a new day does when a preset's window moves onto it; where it spans no day at all; and else
// where its eval is one the answer lists. A page of the list holds its evals by project and slug,
// whatever their values, so a write of one eval's rows moves no page it is not on.
func (view *deliveryView) listsChanged(change delivery.Change) bool {
	if change.Kind == delivery.ChangeKindEvalVersions || change.Ref == "" || view.body == nil || view.reading {
		return true
	}
	if change.TOld == nil && change.TNew == nil {
		return true
	}
	for _, at := range []*time.Time{change.TOld, change.TNew} {
		if at != nil && !at.Before(view.through) {
			return true
		}
	}
	_, listed := view.body.revs.Items["items"][change.Ref]
	return listed
}

// touchedByItemsRun is whether a change of a delivery row can move the answer of an items view:
// pr-ci's run and job rows are read from the pull-request checks runs and their jobs themselves
// (runItemRows, jobItemRows, failingJobRows), not only from the day rows the refresher rewrites
// after them, so a change of such a run or of one of its jobs marks a view of pr-ci that keeps
// either kind of row where the change's time, the run's start or its head commit's time where that
// is later (migration 0100), falls on a day of one of the view's ranges as it reads them at now,
// and where the change carries no time. The other evals' delivery rows (a delivery eval's pull
// requests and deploys, a deploy card's runs) mark nothing here: what a change of one moves in
// them moves the day rows the refresher rewrites after it, whose eval_days change marks the view.
func (view *deliveryView) touchedByItemsRun(change delivery.Change, now time.Time) bool {
	if change.Kind != delivery.ChangeKindRun && change.Kind != delivery.ChangeKindRunJob ||
		change.RunKind != string(delivery.DeliveryRunKindPRChecks) || view.spec.slug != evals.SlugPRCI {
		return false
	}
	scope := view.itemsRunScopeAt(now)
	if scope.every {
		return true
	}
	if len(scope.ranges) == 0 {
		return false
	}
	times := changeTimes(change)
	return len(times) == 0 || slices.ContainsFunc(times, func(t time.Time) bool {
		return slices.ContainsFunc(scope.ranges, func(r evals.Range) bool { return !t.Before(r.From) && t.Before(r.To) })
	})
}

// itemsRunScope is what an items view's query reads at a moment that a change of a pull-request
// checks run can move (touchedByItemsRun): the days of each range it reads (evalItemsRequest's
// itemRanges) where it keeps run or job rows, none where it keeps neither, and every day where its
// query does not parse.
type itemsRunScope struct {
	at     time.Time
	every  bool
	ranges []evals.Range
}

// itemsRunScopeAt is the view's itemsRunScope at now, read from its query once for each moment.
func (view *deliveryView) itemsRunScopeAt(now time.Time) itemsRunScope {
	if view.itemsRuns != nil && view.itemsRuns.at.Equal(now) {
		return *view.itemsRuns
	}
	scope := itemsRunScope{at: now}
	request, err := parseEvalItemsQuery(view.spec.evalsQuery(now))
	switch {
	case err != nil:
		// The view's query was read as the route reads it when it was subscribed
		// (parseEvalItemsLiveView), and only a preset's window moves with now, so this is no
		// view the hub holds; its read would refuse it all the same.
		scope.every = true
	case request.keeps(evalRowRun) || request.keeps(evalRowJob):
		for _, rng := range request.itemRanges() {
			scope.ranges = append(scope.ranges, rng.days)
		}
	}
	view.itemsRuns = &scope
	return scope
}

// changeTimes is the times change carries, its old and its new, each where it is set.
func changeTimes(change delivery.Change) []time.Time {
	var times []time.Time
	for _, t := range []*time.Time{change.TOld, change.TNew} {
		if t != nil {
			times = append(times, *t)
		}
	}
	return times
}

// touchedByDeliveryRow is whether a change of a delivery row can move the answer of a view that
// reads the delivery rows. The view's window is the one its last answer resolved, a preset's end
// the present; a change whose rows carry no time at all (a pull request never merged, a job of a
// run not stored) is taken as touching timeline and measures views. Pipeline lead times read only
// merged pull requests (ListPullRequestsInWindow), so an unmerged pull request cannot move a
// Pipeline view. A narrowed evals view (deliveryLiveSpec.narrowed) builds its evals that count
// pull requests from the pull requests merged on the days of its window and compare range and
// the deploy runs that ship them, and is marked as a measures view is, up to the end of the later
// of its two ranges' days (evalsEnd). A kind no arm names is taken as touching every such view.
func (view *deliveryView) touchedByDeliveryRow(change delivery.Change, now time.Time) bool {
	times := changeTimes(change)
	from, to := view.window(now)
	some := func(in func(time.Time) bool) bool { return slices.ContainsFunc(times, in) }
	atOrAfterFrom := func(t time.Time) bool { return !t.Before(from) }
	switch change.Kind {
	case delivery.ChangeKindSessionGroup:
		return true
	case delivery.ChangeKindSettings:
		// A narrowed evals view builds its rows under the settings the stored rows stand built
		// under, as its stored evals read them (evals.BuiltSettingsIn), so the refresher's word
		// that the rows stand at the settings marks it (touchedBy), and the save does not.
		return view.spec.kind != evalsView
	case delivery.ChangeKindPullRequest:
		switch view.spec.kind {
		case deliveryLiveTimeline, deliveryLiveMeasures, deliveryLiveProjectTimeline, evalsView:
			// The timeline's waiting line reads merges before the window, and the measures'
			// deploys_with_prs counts a deploy of the window that ships a pull request merged before
			// it (delivery.Deploys.ShippedBy), which also decides the projects a project timeline's
			// deploy counts for, so every merge before the window's end can move any of them.
			if view.spec.kind == evalsView {
				to = view.spec.evalsEnd(now, to)
			}
			return len(times) == 0 || some(func(t time.Time) bool { return t.Before(to) })
		default:
			return some(atOrAfterFrom)
		}
	case delivery.ChangeKindRun, delivery.ChangeKindRunJob:
		switch change.RunKind {
		case string(delivery.DeliveryRunKindPRChecks):
			return view.spec.kind == deliveryLivePipeline && (len(times) == 0 || some(atOrAfterFrom))
		case string(delivery.DeliveryRunKindDeploy):
			switch view.spec.kind {
			case deliveryLiveTimeline, deliveryLiveMeasures, deliveryLiveProjectTimeline, evalsView:
				// The timeline's waiting line at the window's start reads deploy runs of any age,
				// and the measures' deploys_with_prs reads the runs created before the window too:
				// a run of any age whose production job lands late can ship a pull request a deploy
				// of the window shipped first until then (pop.windowShipped), and so move the
				// project a project timeline's deploy counts for, or the deploy a narrowed evals
				// view's lead times to production time a pull request to.
				return true
			default:
				return len(times) == 0 || some(atOrAfterFrom)
			}
		}
	}
	return true
}

// evalsEnd is the end of the days an evals view reads at now, the later of its window's and its
// compare range's (parseEvalRanges, the midnight after each range's last day), or to where its
// query names no compare range ending later; its query was read as the route reads it when it was
// subscribed (parseEvalsLiveView), so it parses.
func (spec deliveryLiveSpec) evalsEnd(now, to time.Time) time.Time {
	ranges, err := parseEvalRanges(spec.evalsQuery(now))
	if err != nil {
		return to
	}
	for _, days := range []*evals.Range{&ranges.window, ranges.compare} {
		if days != nil && days.To.After(to) {
			to = days.To
		}
	}
	return to
}

// window is the view's window as its last answer resolved it: a custom range as named, a preset
// from its last start (or its length before now, before its first answer) to the present, and a
// pipeline view from the first shown day of its pinned at or of its last answer's.
func (view *deliveryView) window(now time.Time) (from, to time.Time) {
	switch {
	case view.spec.kind == deliveryLivePipeline:
		at := now
		if view.spec.at != nil {
			at = *view.spec.at
		} else if !view.at.IsZero() {
			at = view.at
		}
		return measures.WindowStart(at), time.Time{}
	case view.spec.preset > 0:
		if view.from.IsZero() {
			return now.Add(-view.spec.days()), now
		}
		return view.from, now
	default:
		return view.spec.from, view.spec.to
	}
}

// days is a preset's length.
func (spec deliveryLiveSpec) days() time.Duration {
	return time.Duration(spec.preset) * 24 * time.Hour
}
