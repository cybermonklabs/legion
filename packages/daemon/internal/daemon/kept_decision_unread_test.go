package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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

type keptUnreadCounts map[string]int

func (c *keptUnreadCounts) add(other keptUnreadCounts) {
	for what, count := range other {
		c.note(what, count)
	}
}

func (c *keptUnreadCounts) note(what string, count int) {
	if *c == nil {
		*c = keptUnreadCounts{}
	}
	(*c)[what] += count
}

func (c keptUnreadCounts) String() string {
	var said []string
	for _, what := range slices.Sorted(maps.Keys(c)) {
		said = append(said, fmt.Sprintf("%d %s", c[what], what))
	}
	return "of the catch-ups that ended unread: " + strings.Join(said, ", ")
}

const (
	keptEndedUnread     = "ended"
	keptEndedUntold     = "ended before the daemon had an answer that told them"
	keptHeard           = "ends heard"
	keptHeardAgain      = "ends heard again"
	keptRestartInTheGap = "ends heard after a restart that followed the telling"
	keptReadAfterStored = "stored catch-ups read later"
)

func keptUnreadBy(reason, what string) string { return reason + " " + what }

func keptUnreadElsewhere(stands keptStanding, settled bool) string {
	return fmt.Sprintf("ends of a decision that is %s in another tree, the catch-up settled=%t", stands, settled)
}

func (c keptCounts) unreached() []string {
	reached := map[string]int{"sends answered stored": c.publishes[keptStores], "sends answered ended": c.publishes[keptEnds],
		"sends whose answer was lost": c.publishes[keptLosesAnswer]}
	for _, reason := range keptUnreadReasons {
		wanted := []string{keptEndedUnread, keptHeardAgain, keptRestartInTheGap}
		for _, stands := range keptStandingsElsewhere {
			wanted = append(wanted, keptUnreadElsewhere(stands, true), keptUnreadElsewhere(stands, false))
		}
		for _, what := range wanted {
			reached[keptUnreadBy(reason, what)] = c.unread[keptUnreadBy(reason, what)]
		}
	}
	return slices.DeleteFunc(slices.Sorted(maps.Keys(reached)), func(what string) bool { return reached[what] > 0 })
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
	r.endUnreadAs(fate, keptUnreadReasons[r.rng.IntN(len(keptUnreadReasons))])
}

func (r *keptRun) endUnreadAs(fate *keptFate, reason string) {
	r.publisher.mu.Lock()
	was, told := fate.state, fate.told
	fate.state, fate.reason = keptEnded, reason
	r.publisher.mu.Unlock()
	r.counts.unread.note(keptUnreadBy(reason, keptEndedUnread), 1)
	if !told {
		r.counts.unread.note(keptUnreadBy(reason, keptEndedUntold), 1)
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
	r.noteWhereTheDecisionsStand(fate)
	fate.heard++
	if err := applyKeptEnd(r.ctx, r.pool, r.runner, fmt.Sprintf("kept-end:%d:%d", fate.row, fate.heard), fate.sent, fate.reason); err != nil {
		return fmt.Errorf("row %d: %w", fate.row, err)
	}
	r.counts.unread.note(keptUnreadBy(fate.reason, keptHeard), 1)
	if fate.heard > 1 {
		r.counts.unread.note(keptUnreadBy(fate.reason, keptHeardAgain), 1)
	}
	if fate.reason == listenerwire.ReasonRecipientRefused {
		r.startLaterFor(fate)
	}
	r.tracef("hear-end row %d reason=%s time=%d last-row=%d", fate.row, fate.reason, fate.heard, r.lastRow())
	return nil
}

func applyKeptEnd(ctx context.Context, pool *store.Pool, runner *outbox, id string, sent outboxPublish, reason string) error {
	payload, err := json.Marshal(sent.payload)
	if err != nil {
		return fmt.Errorf("encode the message published under %s: %w", sent.key, err)
	}
	notice := intake.KeptNotice{ID: id, Exception: listenerwire.RoleLaneException{OriginalTopic: sent.topic, EventID: id, Reason: reason,
		PayloadSummary: sent.message, Payload: string(payload), DedupeKey: sent.key, Source: "agent"}}
	if _, err := intake.ApplyFact(pg.Worker(ctx, pg.ClassFacts), pool, intake.KeptNoticeSource, id, notice,
		storedNotices{&workflowRuntime{outbox: runner}}); err != nil {
		return fmt.Errorf("apply the stored notice of the message published under %s: %w", sent.key, err)
	}
	return nil
}

func (r *keptRun) noteWhereTheDecisionsStand(fate *keptFate) {
	if fate.heard > 0 || !fate.told {
		return
	}
	if fate.restarts < r.publisher.restarts {
		r.counts.unread.note(keptUnreadBy(fate.reason, keptRestartInTheGap), 1)
	}
	settled := !slices.ContainsFunc(r.rows(false), func(row record.OutboxRow) bool { return row.ID == fate.row })
	from := r.treeTopic(fate.sent.topic)
	for _, ref := range fate.refs {
		tree := r.treeOf(r.refIssue[ref])
		if from == nil || tree == from.key {
			continue
		}
		r.counts.unread.note(keptUnreadBy(fate.reason, keptUnreadElsewhere(r.standingOf(ref, tree, fate.row), settled)), 1)
	}
}

type keptStanding string

const (
	keptStandsUnheld    keptStanding = "held by nobody"
	keptStandsQueued    keptStanding = "named by a message that is only queued"
	keptStandsHeld      keptStanding = "held by a start that is not sent"
	keptStandsSent      keptStanding = "sent and not confirmed"
	keptStandsConfirmed keptStanding = "told and confirmed"
)

var (
	keptStandingsElsewhere = []keptStanding{keptStandsQueued, keptStandsHeld, keptStandsSent, keptStandsConfirmed}
	keptUnreadReasons      = []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused}
)

func (r *keptRun) standingOf(ref, tree string, besides int64) keptStanding {
	holder := r.holderOf(ref)
	switch {
	case slices.ContainsFunc(r.told[ref], func(telling keptTelling) bool { return telling.tree == tree }):
		if own := r.treeRow(tree); own != nil && r.awaitingConfirmation(own) && r.namesKeptDecisions(own) {
			return keptStandsSent
		}
		return keptStandsConfirmed
	case holder.claim != "":
		return keptStandsHeld
	case holder.row != 0 && holder.row != besides:
		return keptStandsQueued
	default:
		return keptStandsUnheld
	}
}

type keptHolder struct {
	kept            bool
	row             int64
	claim, delivery string
}

func (r *keptRun) holderOf(ref string) keptHolder {
	holder := keptHolder{kept: true}
	err := r.pool.QueryRow(r.ctx, `select coalesce(claimed_by, 0), coalesce(held_by_claim, ''), coalesce(held_by_delivery, '')
		from parked_decisions where ref = $1`, ref).Scan(&holder.row, &holder.claim, &holder.delivery)
	if errors.Is(err, pgx.ErrNoRows) {
		return keptHolder{}
	}
	if err != nil {
		r.fatalf("read who holds %s: %v", ref, err)
	}
	return holder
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
	r.counts.unread.note(keptReadAfterStored, 1)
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
