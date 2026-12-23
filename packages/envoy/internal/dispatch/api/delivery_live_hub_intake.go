package api

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// intake moves g's change-log cursor and applies the relay's events, until g ends.
//
// ready closes once the change log's cursor is read; a read that fails is tried again after the
// listener's redial backoff, on the server's poll clock (Deps.PollClock). The relay subscription
// the events arrive on waits for a safe horizon (firstRelayCursor), which an event write of
// Dispatch's own database holds back for as long as it stays open, and neither the worker's
// answers nor the change log depend on it, so it is taken on a goroutine of its own (seedEvents)
// and handed to this one (applyFeed). Until it is, the hub acts on no event; the subscription's
// head is what leaves no gap: every event at or below the head was committed and is final before
// the reads that follow it (each view's recompute) run, and every event above it arrives on the
// feed. The listener's
// connection (onConnected) catches the change log up after its LISTEN for the same reason, marks
// every Legion view, which a notification lost before that LISTEN would otherwise leave stale
// until the next one came, with no bound (dirtyLegionViews), and reads the freshness row again,
// which a freshness notification lost then would leave older on every open page (readFreshness).
func (h *deliveryHub) intake(g *hubGeneration) {
	var feed relaySubscription
	var held, open bool
	defer func() {
		if held {
			feed.cancel()
		}
	}()
	polls := h.server.pollClock()
	for attempt := 1; !h.readChangeCursor(g); attempt++ {
		if polls.Sleep(g.ctx, pglisten.RedialBackoff(attempt)) != nil {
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
			feed, held, open = taken, true, true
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
				// event log): events may have gone by unapplied. Subscribe again, then recompute
				// every view, which reads what the missed events changed (applyFeed).
				open = false
				h.note(deliveryHubNote{what: "feed closed"})
				h.seedEvents(g)
				continue
			}
			h.receive(g, relayed.Event)
		}
	}
}

// seedEvents subscribes g to the relay's feed on a goroutine of its own, run on g's context, and
// hands it to the intake on g.feeds; until the intake takes it the hub acts on no event. It is
// the generation's first subscription and the one after a feed closed.
//
// The subscribe waits for the relay's first cursor when it starts a generation, which an open
// event write of this database can hold back, which is why it does not run on the intake's
// goroutine: the hub's ready, its delivery changes and its views' answers do not wait for the
// event horizon.
//
// A subscribe that fails is tried again after the listener's redial backoff, on the server's poll
// clock (Deps.PollClock). The hand over waits for the intake to take the feed (g.feeds has no
// slot) and gives up when g ends, cancelling the feed, so a feed the intake will never take leaves
// no goroutine behind for running to wait on, and no subscription the relay would keep its
// generation running for. The "feed ready" note is made as the hand-over begins. Once the hub's
// wait has stopped its count, a reseed starts no goroutine: the hub is stopping.
func (h *deliveryHub) seedEvents(g *hubGeneration) {
	h.running.Go(func() {
		polls := h.server.pollClock()
		for attempt := 1; ; attempt++ {
			feed, err := h.server.eventRelay.subscribe(g.readContext(), deliveryHubFeedBuffer)
			if err == nil {
				h.note(deliveryHubNote{what: "feed ready", eventID: feed.head})
				select {
				case g.feeds <- feed:
				case <-g.ctx.Done():
					feed.cancel()
				}
				return
			}
			if g.ctx.Err() != nil {
				return
			}
			slog.Warn("dispatch: delivery live hub could not take the live event stream's feed; retrying", "error", err)
			if polls.Sleep(g.ctx, pglisten.RedialBackoff(attempt)) != nil {
				return
			}
		}
	})
}

// applyFeed takes the feed seedEvents stood up and marks every view dirty: a view computed before
// it read the database at a moment the hub cannot place against the feed's head, so it may have
// missed an event at or below it, which no feed will carry.
func (h *deliveryHub) applyFeed(g *hubGeneration, feed relaySubscription) {
	now := h.clock.Now()
	h.mu.Lock()
	h.dirtyAllLocked(g, now, deliveryMarkFeed)
	h.mu.Unlock()
	h.note(deliveryHubNote{what: "events seeded", eventID: feed.head})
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

// catchUp catches the change log up; a read that fails is tried again eventRelayRetry later, the
// event stream relay's own retry after a failed read, on a wake of the intake's own loop rather
// than a wait of its own, so the intake goes on serving its feed meanwhile.
func (h *deliveryHub) catchUp(g *hubGeneration) {
	if err := h.catchUpChanges(g); err != nil && g.ctx.Err() == nil {
		slog.Warn("dispatch: delivery live hub could not read the delivery changes; retrying", "error", err)
		time.AfterFunc(eventRelayRetry, func() { signal(g.wakeChanges) })
	}
}

// catchUpChanges reads every delivery change after the cursor, marking the views each can touch.
// Before each read it checks for a lost cursor by the log's one rule (delivery.CursorLost), on the
// hub's own clock; a lost cursor moves to the newest row and marks every view dirty.
//
// The clock is read once before each page, for the check and for the cursor's ReadAt: a page
// shorter than its limit and a move to the newest row read the log to its end and take that
// reading, and a full page moves the cursor and leaves its ReadAt where it stood
// (delivery.ChangeCursor and its Through).
func (h *deliveryHub) catchUpChanges(g *hubGeneration) error {
	ctx, pool := g.readContext(), h.server.deps.Store.Pool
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
		h.markChangesLocked(g, changes, now)
		g.change = g.change.Through(changes, deliveryLivePage, checked)
		h.mu.Unlock()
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

// applyEventLocked marks the views one event can touch: an issue write or claim the views whose
// issues or their ancestors hold the issue; an architecture import every view; and
// a session's titled write every view that shows the session under another title than the one it
// wrote under, while a write carrying no title takes no name away and marks nothing. Those are
// every writer of a field the Delivery page shows (Task 0 Step 18: route has one writer, PATCH
// /api/v1/issues/{key}, whose event is issue.updated or issue.closed). The event is the relay's,
// shared with every other subscriber, and is only read. Every issue event is applied, a quiet one
// (notify false) as surely as any other: a write that moves the priority other issues take from
// the issue it writes appends a quiet issue.updated on each of them, and that is all that tells
// the hub of their new priority (J3 of dispatch://INFRA-5793).
//
// A mark judges a view by the issues, ancestors and sessions its last answer names (none before
// its first), while a view whose read is under way (reading, set as that read took its change
// position) names its own only once the read lands: an event about an issue or a session only
// that read names marks nothing here. So an issue or session event also records on such a view
// what it touched, for recompute to check against the answer its read gives (recheckHeardLocked).
func (h *deliveryHub) applyEventLocked(g *hubGeneration, event model.Event, now time.Time) {
	var issueKey string
	if event.IssueKey != nil {
		issueKey = *event.IssueKey
	}
	switch event.Type {
	case "issue.created", "issue.updated", "issue.closed":
		// An issue event's payload is the JSON the log holds (readEventRows), the issue
		// (model.Issue) after its write.
		var issue struct {
			Key string `json:"key"`
		}
		payload, _ := event.Payload.(json.RawMessage)
		key := issueKey
		if err := json.Unmarshal(payload, &issue); err == nil && issue.Key != "" {
			key = issue.Key
		}
		h.dirtyIssueLocked(g, key, now)
	case "issue.claimed", "issue.released":
		h.dirtyIssueLocked(g, issueKey, now)
	case "architecture.synced":
		h.dirtyAllLocked(g, now, deliveryMarkEvent)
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
		title := origin.SessionTitle
		for _, view := range g.views {
			if view.showsSessionRetitled(event.Actor.ID, title) {
				h.markDirtyLocked(g, view, now, deliveryMarkEvent)
			}
			if view.reading {
				if view.heardSessions == nil {
					view.heardSessions = map[string]string{}
				}
				view.heardSessions[event.Actor.ID] = title
			}
		}
	}
}

func (h *deliveryHub) dirtyIssueLocked(g *hubGeneration, key string, now time.Time) {
	for _, view := range g.views {
		if view.showsIssue(key) {
			h.markDirtyLocked(g, view, now, deliveryMarkEvent)
		}
		if view.reading {
			if view.heardIssues == nil {
				view.heardIssues = map[string]struct{}{}
			}
			view.heardIssues[key] = struct{}{}
		}
	}
}

// recheckHeardLocked marks view dirty when an event heard since its read took its change position
// touches the answer recompute has just installed, by the rules applyEventLocked marks with, and
// clears the record.
func (h *deliveryHub) recheckHeardLocked(g *hubGeneration, view *deliveryView, now time.Time) {
	for key := range view.heardIssues {
		if view.showsIssue(key) {
			h.markDirtyLocked(g, view, now, deliveryMarkEvent)
			break
		}
	}
	for session, title := range view.heardSessions {
		if view.showsSessionRetitled(session, title) {
			h.markDirtyLocked(g, view, now, deliveryMarkEvent)
			break
		}
	}
	view.reading, view.heardIssues, view.heardSessions = false, nil, nil
}

// showsIssue is whether a write to the issue key can move the view's answer: the view's
// population, or its ancestors, names the issue. A Legion board names its own issues; a
// legion_issue view names no issue, so no issue write reaches it.
func (view *deliveryView) showsIssue(key string) bool {
	_, named := view.issues[key]
	_, ancestor := view.ancestors[key]
	return named || ancestor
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
// under way, marks nothing.
func (h *deliveryHub) markChangesLocked(g *hubGeneration, changes []delivery.Change, now time.Time) {
	for _, change := range changes {
		for _, view := range g.views {
			if change.Seq > max(view.seq, view.readingSeq) && view.touchedBy(change, now) {
				h.markDirtyLocked(g, view, now, change.Kind)
			}
		}
	}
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
	if !view.dirty {
		view.dirty, view.firstDirty, view.cause = true, now, cause
	}
	view.lastDirty = now
	if cause == deliveryCauseSubscribe {
		view.immediate, view.cause = true, cause
	}
	view.countMark(mark)
	signal(g.wakeWork)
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
// table), by the change's kind. Each kind this build declares is a delivery row, which moves only
// a view that reads the delivery rows (touchedByDeliveryRow, behind that test). A kind it declares
// none of moves no view: the log holds such rows only while a release rolls, the previous
// release's Legion kinds, which its builds still log and no view of this build reads.
func (view *deliveryView) touchedBy(change delivery.Change, now time.Time) bool {
	switch change.Kind {
	case delivery.ChangeKindPullRequest, delivery.ChangeKindRun, delivery.ChangeKindRunJob,
		delivery.ChangeKindSessionGroup, delivery.ChangeKindSettings:
		// A view that reads no delivery row moves by other things: a Legion board by a read of
		// its daemon (legion.StateChannel) or a write of one of its issues (dirtyIssueLocked),
		// and a legion_issue view by a read of its project's daemon or a write of one of its runs
		// (workflowstore.RunsChannel).
		return view.spec.classes().reads == viewReadsDelivery && view.touchedByDeliveryRow(change, now)
	default:
		return false
	}
}

// touchedByDeliveryRow is whether a change of a delivery row can move the answer of a timeline
// view. The view's window is the one its last answer resolved, a preset's end the present; a
// change whose rows carry no time at all (a pull request never merged, a job of a run not stored)
// is taken as touching it. The timeline reads no PR-checks run. A run of no kind it knows is taken
// as touching it.
func (view *deliveryView) touchedByDeliveryRow(change delivery.Change, now time.Time) bool {
	switch change.Kind {
	case delivery.ChangeKindSessionGroup, delivery.ChangeKindSettings:
		return true
	case delivery.ChangeKindPullRequest:
		// The timeline's waiting line reads merges before the window, so every merge before the
		// window's end can move it.
		_, to := view.window(now)
		before := func(t *time.Time) bool { return t != nil && t.Before(to) }
		return (change.TOld == nil && change.TNew == nil) || before(change.TOld) || before(change.TNew)
	case delivery.ChangeKindRun, delivery.ChangeKindRunJob:
		// A change of a deploy run or of one of its jobs can move the deploy
		// delivery.RecordProductionDeploys records of the run, whenever GitHub created it: a new
		// row, which the attribution step may then store as pull requests' deploy (each store
		// logs a change of its pull request, which the arm above takes), or a new deployed_at of
		// the row it holds. A deploys row logs no change of its own, so the run's change, dated by
		// the run, is all a view is told of it. Each pull request attributed to that deploy reads
		// its ship time from the row: the timeline's waiting line at the window's start holds a
		// pull request merged before the window until then, whenever its deploy's run was created.
		return change.RunKind != string(delivery.DeliveryRunKindPRChecks)
	}
	return true
}

// window is the view's window as its last answer resolved it: a custom range as named, and a
// preset from its last start (or its length before now, before its first answer) to the present.
func (view *deliveryView) window(now time.Time) (from, to time.Time) {
	switch {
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
