package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type keptFateState string

const (
	keptRead   keptFateState = "read"
	keptLost   keptFateState = "taken, its answer lost"
	keptStored keptFateState = "stored"
	keptEnded  keptFateState = "ended unread"
)

type keptFate struct {
	row      int64
	sent     outboxPublish
	refs     []string
	state    keptFateState
	reason   string
	told     bool
	heard    int
	restarts int
}

type keptUnreadCounts struct {
	expired          int
	refused          int
	untold           int
	heard            int
	heardAgain       int
	restartsInTheGap int
	moved            int
	confirmedThere   int
	sentThere        int
	queuedThere      int
	readAfterStored  int
}

func (c *keptUnreadCounts) add(other keptUnreadCounts) {
	c.expired += other.expired
	c.refused += other.refused
	c.untold += other.untold
	c.heard += other.heard
	c.heardAgain += other.heardAgain
	c.restartsInTheGap += other.restartsInTheGap
	c.moved += other.moved
	c.confirmedThere += other.confirmedThere
	c.sentThere += other.sentThere
	c.queuedThere += other.queuedThere
	c.readAfterStored += other.readAfterStored
}

func (c keptUnreadCounts) String() string {
	return fmt.Sprintf("%d catch-ups expired unread, %d were refused by their recipient (%d of both before the daemon had an answer that told them), "+
		"%d ends heard, %d heard again, %d with a restart between the telling and its end, "+
		"%d decisions of an unread catch-up stood in another tree, %d of them told there and confirmed, %d sent there and not confirmed, "+
		"%d held there by a message not sent; "+
		"%d stored catch-ups read later",
		c.expired, c.refused, c.untold, c.heard, c.heardAgain, c.restartsInTheGap, c.moved, c.confirmedThere, c.sentThere,
		c.queuedThere,
		c.readAfterStored)
}

func (c keptCounts) unreached() []string {
	var none []string
	for what, count := range map[string]int{
		"a catch-up that expired unread": c.unread.expired, "a catch-up that its recipient refused": c.unread.refused,
		"an end the daemon heard twice": c.unread.heardAgain, "a restart between a telling and its end": c.unread.restartsInTheGap,
		"a send answered stored, ended or not at all": c.publishes[keptStores] + c.publishes[keptEnds] + c.publishes[keptLosesAnswer],
	} {
		if count == 0 {
			none = append(none, what)
		}
	}
	slices.Sort(none)
	return none
}

func (p *keptPublisher) settled(sent outboxPublish) (keptPublishMode, bool) {
	fate := p.fates[keptRowOfKey(sent.key)]
	if fate == nil {
		return 0, false
	}
	switch fate.state {
	case keptLost:
		return keptDelivers, true
	case keptStored:
		return keptStores, true
	case keptEnded:
		return keptEnds, true
	}
	return 0, false
}

func (p *keptPublisher) take(sent outboxPublish, mode keptPublishMode) (notify.Published, error) {
	row := keptRowOfKey(sent.key)
	fate := p.fates[row]
	if fate == nil {
		notice, ok := sent.payload.(record.Notice)
		if !ok || keptCount(notice.CatchUp.Kept) == 0 {
			return notify.Published{}, nil
		}
		fate = &keptFate{row: row, sent: sent, restarts: p.restarts}
		for _, decision := range notice.CatchUp.Kept.Decisions {
			fate.refs = append(fate.refs, decision.Ref)
		}
		p.fates[row] = fate
	}
	switch mode {
	case keptLosesAnswer:
		fate.state = keptLost
		return notify.Published{}, &notify.UndecidedError{Answer: "unavailable", Err: errors.New("tester: the answer to the send was lost")}
	case keptStores:
		fate.state = keptStored
		return notify.Published{Kept: true}, nil
	case keptEnds:
		if fate.state != keptEnded {
			fate.state, fate.reason = keptEnded, listenerwire.ReasonRecipientRefused
		}
		return notify.Published{}, &notify.EndedError{Reason: fate.reason}
	default:
		fate.state, fate.told = keptRead, true
		return notify.Published{}, nil
	}
}

func (r *keptRun) fatesWhere(holds func(*keptFate) bool) []*keptFate {
	r.publisher.mu.Lock()
	defer r.publisher.mu.Unlock()
	var found []*keptFate
	for _, row := range slices.Sorted(maps.Keys(r.publisher.fates)) {
		if fate := r.publisher.fates[row]; holds(fate) {
			found = append(found, fate)
		}
	}
	return found
}

func (r *keptRun) mayEndUnread() []*keptFate {
	return r.fatesWhere(func(fate *keptFate) bool { return fate.state != keptEnded && !fate.readForGood() })
}

func (f *keptFate) readForGood() bool { return f.state == keptRead && !f.told }

func (r *keptRun) unheardEnds() []*keptFate {
	return r.fatesWhere(func(fate *keptFate) bool { return fate.state == keptEnded && fate.heard < 2 })
}

func (r *keptRun) storedUnread() []*keptFate {
	return r.fatesWhere(func(fate *keptFate) bool { return fate.state == keptStored })
}

func (r *keptRun) unreadSteps() []func() {
	if !r.unreadEnds {
		return nil
	}
	var steps []func()
	if ending := r.mayEndUnread(); len(ending) > 0 {
		steps = append(steps, func() { r.endUnread(ending[r.rng.IntN(len(ending))]) })
	}
	if ends := r.unheardEnds(); len(ends) > 0 {
		steps = append(steps, func() { r.hearEnd(ends[r.rng.IntN(len(ends))]) })
	}
	if stored := r.storedUnread(); len(stored) > 0 {
		steps = append(steps, func() { r.readStored(stored[r.rng.IntN(len(stored))]) })
	}
	return steps
}

func (r *keptRun) endUnread(fate *keptFate) {
	r.endUnreadAs(fate, []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused}[r.rng.IntN(2)])
}

func (r *keptRun) endUnreadAs(fate *keptFate, reason string) {
	r.publisher.mu.Lock()
	was, told := fate.state, fate.told
	fate.state, fate.reason = keptEnded, reason
	r.publisher.mu.Unlock()
	if reason == listenerwire.ReasonExpired {
		r.counts.unread.expired++
	} else {
		r.counts.unread.refused++
	}
	if !told {
		r.counts.unread.untold++
	}
	for _, ref := range fate.refs {
		r.takeBack(ref, fate.row)
	}
	r.tracef("end-unread row %d reason=%s was=%q told=%t names=%v", fate.row, reason, was, told, fate.refs)
}

func (r *keptRun) takeBack(ref string, row int64) {
	before := len(r.told[ref])
	r.told[ref] = slices.DeleteFunc(r.told[ref], func(telling keptTelling) bool { return !telling.prompt && telling.row == row })
	if len(r.told[ref]) == before {
		return
	}
	if slices.ContainsFunc(r.told[ref], func(telling keptTelling) bool { return telling.tree == r.owedTree[ref] }) {
		return
	}
	r.owedTree[ref] = r.treeOf(r.refIssue[ref])
	r.nobodyRead[ref] = true
}

func (r *keptRun) hearEnd(fate *keptFate) {
	if err := r.hearEndErr(fate); err != nil {
		r.fatalf("%v", err)
	}
}

func (r *keptRun) hearEndErr(fate *keptFate) error {
	payload, err := json.Marshal(fate.sent.payload)
	if err != nil {
		return fmt.Errorf("encode the catch-up of row %d: %w", fate.row, err)
	}
	r.noteWhereTheDecisionsStand(fate)
	fate.heard++
	id := fmt.Sprintf("kept-end:%d:%d", fate.row, fate.heard)
	if _, err := intake.ApplyFact(pg.Worker(r.ctx, pg.ClassFacts), r.pool, intake.KeptNoticeSource, id, intake.KeptNotice{ID: id,
		Exception: listenerwire.RoleLaneException{OriginalTopic: fate.sent.topic, EventID: id, Reason: fate.reason, PayloadSummary: fate.sent.message,
			Payload: string(payload), DedupeKey: fate.sent.key, Source: "agent"}}, storedNotices{&workflowRuntime{outbox: r.runner}}); err != nil {
		return fmt.Errorf("apply the stored notice that ended row %d: %w", fate.row, err)
	}
	r.counts.unread.heard++
	if fate.heard > 1 {
		r.counts.unread.heardAgain++
	}
	if fate.reason == listenerwire.ReasonRecipientRefused {
		r.startLaterFor(fate)
	}
	r.tracef("hear-end row %d reason=%s time=%d last-row=%d", fate.row, fate.reason, fate.heard, r.lastRow())
	return nil
}

func (r *keptRun) noteWhereTheDecisionsStand(fate *keptFate) {
	if fate.heard > 0 || !fate.told {
		return
	}
	if fate.restarts < r.publisher.restarts {
		r.counts.unread.restartsInTheGap++
	}
	from := r.treeTopic(fate.sent.topic)
	for _, ref := range fate.refs {
		tree := r.treeOf(r.refIssue[ref])
		if from == nil || tree == from.key {
			continue
		}
		r.counts.unread.moved++
		switch r.standingOf(ref, tree, fate.row) {
		case keptConfirmed:
			r.counts.unread.confirmedThere++
		case keptSent:
			r.counts.unread.sentThere++
		case keptQueuedUnsent:
			r.counts.unread.queuedThere++
		}
	}
}

type keptStanding string

const (
	keptUnheld       keptStanding = "held by no message of its tree"
	keptQueuedUnsent keptStanding = "queued and not sent"
	keptSent         keptStanding = "sent and not confirmed"
	keptConfirmed    keptStanding = "told and confirmed"
)

func (r *keptRun) standingOf(ref, tree string, besides int64) keptStanding {
	if slices.ContainsFunc(r.told[ref], func(telling keptTelling) bool { return telling.tree == tree }) {
		if own := r.treeRow(tree); own != nil && r.awaitingConfirmation(own) && r.namesKeptDecisions(own) {
			return keptSent
		}
		return keptConfirmed
	}
	if row := r.keptRowOf(ref); row != "" && row != fmt.Sprintf(keptRowForm, besides, "", "") && row != fmt.Sprintf(keptRowForm, 0, "", "") {
		return keptQueuedUnsent
	}
	return keptUnheld
}

const keptRowForm = "claimed by row %d, held by %q for %q"

func (r *keptRun) keptRowOf(ref string) string {
	var row int64
	var claimer, delivery string
	err := r.pool.QueryRow(r.ctx, `select coalesce(claimed_by, 0), coalesce(held_by_claim, ''), coalesce(held_by_delivery, '')
		from parked_decisions where ref = $1`, ref).Scan(&row, &claimer, &delivery)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		r.fatalf("read who holds %s: %v", ref, err)
	}
	return fmt.Sprintf(keptRowForm, row, claimer, delivery)
}

func (r *keptRun) startLaterFor(fate *keptFate) {
	trees := []*keptTree{r.treeTopic(fate.sent.topic)}
	for _, ref := range fate.refs {
		trees = append(trees, r.treeRow(r.treeOf(r.refIssue[ref])))
	}
	for _, tree := range trees {
		if tree != nil {
			r.noteRefusal(tree)
		}
	}
}

func (r *keptRun) readStored(fate *keptFate) {
	r.publisher.mu.Lock()
	fate.state = keptRead
	r.publisher.mu.Unlock()
	r.counts.unread.readAfterStored++
	r.startLaterFor(fate)
	r.tracef("read-stored row %d: the suspended architect came back and read it, and the daemon hears nothing of it", fate.row)
}

func (r *keptRun) endWhatIsStored() bool {
	for _, fate := range r.storedUnread() {
		r.endUnread(fate)
	}
	ends := r.fatesWhere(func(fate *keptFate) bool { return fate.state == keptEnded && fate.heard == 0 })
	for _, fate := range ends {
		r.hearEnd(fate)
	}
	return len(ends) > 0
}
