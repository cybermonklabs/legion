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

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type keptFateState string

const (
	keptRead     keptFateState = "read"
	keptLost     keptFateState = "taken, its answer lost"
	keptStored   keptFateState = "stored"
	keptTimedOut keptFateState = "taken, its receipt timed out"
	keptEnded    keptFateState = "ended unread"
)

type keptFate struct {
	row          int64
	sent         outboxPublish
	refs         []string
	state        keptFateState
	reason       string
	told         bool
	heard        int
	heardAt      int64
	gaveBack     []string
	timedOutLate bool
	taken        int
	restarts     int
}

type keptUntoldRead struct {
	row  int64
	tree string
	step int
	was  keptFateState
}

type keptTally map[string]int

func (c *keptTally) add(other keptTally) {
	for what, count := range other {
		c.note(what, count)
	}
}

func (c *keptTally) note(what string, count int) {
	if *c == nil {
		*c = keptTally{}
	}
	(*c)[what] += count
}

func (c keptTally) String() string {
	var said []string
	for _, what := range slices.Sorted(maps.Keys(c)) {
		said = append(said, fmt.Sprintf("%d %s", c[what], what))
	}
	return strings.Join(said, ", ")
}

const (
	keptEndedUnread     = "ended"
	keptEndedUntold     = "ended before the daemon had an answer that told them"
	keptHeard           = "ends heard"
	keptHeardAgain      = "ends heard again"
	keptRestartInTheGap = "ends heard after a restart that followed the telling"
	keptToldAgainFirst  = "ends heard again once what the first end gave back was told again"
	keptRowWaits        = "ends heard while the catch-up waits for its next send"
	keptCopyWaits       = "ends heard while a copy waits for its send"
	keptTimedOutLate    = "ended catch-ups that a receipt timeout read late asked to send again"
	keptTimedOutInTime  = "ended catch-ups that a receipt timeout read late asked to send again while their launch stood"
	keptReplacedRead    = "replaced catch-ups whose answer was lost, read"
	keptReplacedEnded   = "replaced catch-ups whose answer was lost, ended unread"

	keptReadBesideStored  = "of an earlier message that Envoy stored"
	keptReadBesideLost    = "of an earlier message whose answer was lost"
	keptReadTakenBack     = "of a start's task that the machine took back and sent again"
	keptReadAfterFailure  = "after a telling whose write failed"
	keptReadInTheTreeLeft = "by the architect of a tree that the issue left"
	keptReadAgainThere    = "after another one by the architect of a tree that the issue left"
)

var (
	keptUntoldReads   = map[keptFateState]string{keptStored: keptReadBesideStored, keptLost: keptReadBesideLost}
	keptFurtherCauses = []string{keptReadBesideStored, keptReadBesideLost, keptReadTakenBack, keptReadAfterFailure}
)

func keptUnreadBy(reason, what string) string { return reason + " " + what }

func keptUnreadElsewhere(stands keptStanding, settled bool) string {
	return fmt.Sprintf("ends of a decision that is %s in another tree, the catch-up settled=%t", stands, settled)
}

func (c keptCounts) unreached() []string {
	reached := map[string]int{"sends answered stored": c.publishes[keptStores], "sends answered ended": c.publishes[keptEnds],
		"sends whose answer was lost": c.publishes[keptLosesAnswer]}
	for _, cause := range append(slices.Clone(keptFurtherCauses), keptReadInTheTreeLeft, keptReadAgainThere) {
		reached["further reads "+cause] = c.reads[cause]
	}
	for _, what := range []string{keptTimedOutInTime, keptReplacedRead, keptReplacedEnded} {
		reached[what] = c.unread[what]
	}
	for _, reason := range keptUnreadReasons {
		wanted := []string{keptEndedUnread, keptHeardAgain, keptRestartInTheGap, keptToldAgainFirst, keptRowWaits, keptCopyWaits}
		for _, stands := range keptStandingsElsewhere {
			wanted = append(wanted, keptUnreadElsewhere(stands, true), keptUnreadElsewhere(stands, false))
		}
		for _, what := range wanted {
			reached[keptUnreadBy(reason, what)] = c.unread[keptUnreadBy(reason, what)]
		}
	}
	return neverCounted(reached)
}

func (c keptCounts) movesNotMade() []string {
	return neverCounted(map[string]int{"members handed over in the seeds": c.handovers, "children orphaned in the seeds": c.orphans,
		"queued roots adopted in the seeds": c.adoptions})
}

func neverCounted(counts map[string]int) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(counts)), func(what string) bool { return counts[what] > 0 })
}

func (p *keptPublisher) settled(sent outboxPublish, mode keptPublishMode) (keptPublishMode, bool) {
	fate := p.fates[keptRowOfKey(sent.key)]
	if fate == nil {
		return 0, false
	}
	switch fate.state {
	case keptRead:
		return keptDelivers, mode >= keptListenerModes
	case keptLost:
		return keptDelivers, true
	case keptStored:
		return keptStores, true
	case keptEnded:
		return keptEnds, true
	}
	return 0, false
}

func (p *keptPublisher) fateOf(sent outboxPublish) *keptFate {
	row := keptRowOfKey(sent.key)
	if fate := p.fates[row]; fate != nil {
		return fate
	}
	notice, ok := sent.payload.(record.Notice)
	if !ok || keptCount(notice.CatchUp.Kept) == 0 {
		return nil
	}
	fate := &keptFate{row: row, sent: sent, restarts: p.restarts}
	for _, decision := range notice.CatchUp.Kept.Decisions {
		fate.refs = append(fate.refs, decision.Ref)
	}
	p.fates[row] = fate
	return fate
}

func (p *keptPublisher) timesOut(sent outboxPublish) {
	if fate := p.fateOf(sent); fate != nil && fate.state == "" {
		fate.state = keptTimedOut
	}
}

func (p *keptPublisher) noteSendAfterAnEnd(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if fate := p.fates[keptRowOfKey(key)]; fate != nil && fate.heard > 0 {
		p.pastEnd = append(p.pastEnd, key)
	}
}

func (p *keptPublisher) sentAfterAnEnd() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.pastEnd)
}

func (p *keptPublisher) take(sent outboxPublish, mode keptPublishMode) (notify.Published, error) {
	fate := p.fateOf(sent)
	if fate == nil {
		return notify.Published{}, nil
	}
	if fate.state != keptEnded {
		fate.sent = sent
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
	if late := r.endsNotTimedOut(); len(late) > 0 {
		steps = append(steps, func() { r.timeOutLate(late[r.rng.IntN(len(late))]) })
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
	if was == keptLost && r.isReplaced(fate) {
		r.counts.unread.note(keptReplacedEnded, 1)
	}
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
	heard, before := fate.heard+1, r.holdersOf(fate.refs)
	waits, copies := r.waitsForItsSend(fate.row), r.copiesOf(fate.row)
	if err := applyKeptEnd(r.ctx, r.pool, r.runner, fmt.Sprintf("kept-end:%d:%d", fate.row, heard), fate.sent, fate.reason); err != nil {
		return fmt.Errorf("row %d: %w", fate.row, err)
	}
	r.publisher.mu.Lock()
	fate.heard, fate.heardAt = heard, r.lastRow()
	r.publisher.mu.Unlock()
	if err := r.judgeEnd(fate, before, r.holdersOf(fate.refs)); err != nil {
		return err
	}
	r.counts.unread.note(keptUnreadBy(fate.reason, keptHeard), 1)
	switch {
	case heard > 1:
		r.counts.unread.note(keptUnreadBy(fate.reason, keptHeardAgain), 1)
	case copies > 0:
		r.counts.unread.note(keptUnreadBy(fate.reason, keptCopyWaits), 1)
	case waits:
		r.counts.unread.note(keptUnreadBy(fate.reason, keptRowWaits), 1)
	}
	if fate.reason == listenerwire.ReasonRecipientRefused {
		r.startLaterFor(fate)
	}
	r.tracef("hear-end row %d reason=%s time=%d last-row=%d", fate.row, fate.reason, fate.heard, r.lastRow())
	return nil
}

func (r *keptRun) judgeEnd(fate *keptFate, before, after map[string]keptHolder) error {
	toldAgain := false
	for _, ref := range fate.refs {
		was, now := before[ref], after[ref]
		if was.claim != "" && (now.claim != was.claim || now.delivery != was.delivery) {
			return fmt.Errorf("row %d: the end took %s from the start that holds it: %+v, then %+v", fate.row, ref, was, now)
		}
		if fate.heard == 1 {
			if !was.kept && now.kept {
				fate.gaveBack = append(fate.gaveBack, ref)
			}
			continue
		}
		if !was.kept && now.kept {
			return fmt.Errorf("row %d: its end, heard again, gave %s back a second time", fate.row, ref)
		}
		toldAgain = toldAgain || !was.kept && slices.Contains(fate.gaveBack, ref)
	}
	if toldAgain {
		r.counts.unread.note(keptUnreadBy(fate.reason, keptToldAgainFirst), 1)
	}
	return nil
}

func (r *keptRun) holdersOf(refs []string) map[string]keptHolder {
	holders := make(map[string]keptHolder, len(refs))
	for _, ref := range refs {
		holders[ref] = r.holderOf(ref)
	}
	return holders
}

func (r *keptRun) waitsForItsSend(row int64) bool {
	var waits bool
	if err := r.pool.QueryRow(r.ctx, "select exists (select 1 from outbox where id = $1)", row).Scan(&waits); err != nil {
		r.fatalf("read whether outbox row %d waits: %v", row, err)
	}
	return waits
}

func (r *keptRun) heldAfterEachEnd() {
	if sent := r.publisher.sentAfterAnEnd(); len(sent) > 0 {
		r.fatalf("the catch-up published under %s went out after the daemon heard that nobody read it", sent[0])
	}
	ended := map[int64]int64{}
	for _, fate := range r.fatesWhere(func(fate *keptFate) bool { return fate.heard > 0 }) {
		ended[fate.row] = fate.heardAt
	}
	if len(ended) == 0 {
		return
	}
	rows, err := r.pool.Query(r.ctx, "select id, (payload->>'resend_of')::bigint from outbox where (payload->>'resend_of')::bigint = any($1)",
		slices.Collect(maps.Keys(ended)))
	if err != nil {
		r.fatalf("read the copies of the catch-ups that ended unread: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, original int64
		if err := rows.Scan(&id, &original); err != nil {
			r.fatalf("scan a copy of a catch-up that ended unread: %v", err)
		}
		if id > ended[original] {
			r.fatalf("outbox row %d copies the catch-up of row %d, which the daemon had heard that nobody read", id, original)
		}
	}
	if err := rows.Err(); err != nil {
		r.fatalf("read the copies of the catch-ups that ended unread: %v", err)
	}
}

func (r *keptRun) heldAtEachTake() {
	for _, fate := range r.fatesWhere(func(fate *keptFate) bool { return fate.taken == 0 && keptUntoldReads[fate.state] != "" }) {
		fate.taken = r.step
		tree := r.treeTopic(fate.sent.topic)
		for _, ref := range r.refsRead(fate) {
			for _, telling := range r.told[ref] {
				if tree != nil && telling.tree == tree.key && telling.step < r.step && (telling.prompt || !r.records.tellingFailed(telling.row)) {
					r.fatalf("the catch-up of row %d names %s, which the daemon had recorded as told at step %d by %s", fate.row, ref, telling.step, telling.how)
				}
			}
		}
	}
}

func (r *keptRun) refsRead(fate *keptFate) []string {
	notice, ok := fate.sent.payload.(record.Notice)
	if !ok || notice.CatchUp == nil {
		return nil
	}
	return r.refsIn(notice.CatchUp.Decided)
}

func (r *keptRun) readsOf(ref, current string) (byTheCurrent, byOthers int) {
	count := func(tree *keptTree, reads int) {
		if tree != nil && tree.key == current {
			byTheCurrent += reads
			return
		}
		byOthers += reads
	}
	for _, fate := range r.fatesWhere(func(fate *keptFate) bool { return fate.state == keptRead && slices.Contains(r.refsRead(fate), ref) }) {
		count(r.treeTopic(fate.sent.topic), 1)
	}
	for _, tree := range r.roots {
		type reading struct {
			delivery string
			returns  int
		}
		tasks := map[reading]bool{}
		for at, prompt := range tree.conn.Prompts() {
			if !strings.Contains(prompt.Message, ref) {
				continue
			}
			returns := 0
			for _, sentBefore := range r.takenBack[prompt.DeliveryID] {
				if at >= sentBefore {
					returns++
				}
			}
			tasks[reading{prompt.DeliveryID, returns}] = true
		}
		count(tree, len(tasks))
	}
	return byTheCurrent, byOthers
}

func (r *keptRun) heldReads(ref, current string, further, formerly []string) {
	for _, read := range r.untold[ref] {
		if slices.ContainsFunc(r.told[ref], func(telling keptTelling) bool { return !telling.prompt && telling.row == read.row }) {
			r.fatalf("%s was read twice in the catch-up of row %d and its copies", ref, read.row)
		}
	}
	byTheCurrent, byOthers := r.readsOf(ref, current)
	if byTheCurrent != 1+len(further) || byOthers != len(formerly) {
		r.fatalf("%s was read %d times by the architect of %s, want once and %d times more (%s), and %d times by the architect of a tree that its issue left, want %d (%s)",
			ref, byTheCurrent, current, len(further), keptElsewhere(further), byOthers, len(formerly), keptElsewhere(formerly))
	}
	for _, cause := range further {
		r.counts.reads.note(cause, 1)
	}
	for at := range formerly {
		cause := keptReadInTheTreeLeft
		if at > 0 {
			cause = keptReadAgainThere
		}
		r.counts.reads.note(cause, 1)
	}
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
	was := fate.state
	fate.state = keptRead
	r.publisher.mu.Unlock()
	if r.recordedTold(fate.row) {
		r.fatalf("the daemon recorded the catch-up of row %d as told, whose send was %s", fate.row, was)
	}
	if was == keptLost {
		r.counts.unread.note(keptReplacedRead, 1)
	}
	reader := ""
	if tree := r.treeTopic(fate.sent.topic); tree != nil {
		reader = tree.key
	}
	for _, ref := range r.refsRead(fate) {
		r.untold[ref] = append(r.untold[ref], keptUntoldRead{row: fate.row, tree: reader, step: r.step, was: was})
	}
	r.startLaterFor(fate)
	r.tracef("read-stored row %d, %s: the suspended architect came back and read it, and the daemon hears nothing of it", fate.row, was)
}

func (r *keptRun) recordedTold(row int64) bool {
	var told bool
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		told, err = r.records.Processed(ctx, tx, record.KeptToldSource, record.OutboxKey(row))
		return err
	}); err != nil {
		r.fatalf("read whether the catch-up of row %d is recorded as told: %v", row, err)
	}
	return told
}

func (r *keptRun) replaced(states ...keptFateState) []*keptFate {
	return slices.DeleteFunc(r.fatesWhere(func(fate *keptFate) bool { return slices.Contains(states, fate.state) }), func(fate *keptFate) bool {
		return !r.isReplaced(fate)
	})
}

func (r *keptRun) settleWhatIsLeft() bool {
	return r.endWhatIsStored() || r.hearEnds(1) || r.timeOutEachEndLate()
}

func (r *keptRun) endWhatIsStored() bool {
	for _, fate := range r.storedUnread() {
		r.endUnread(fate)
	}
	for _, fate := range r.replaced(keptTimedOut) {
		r.endUnread(fate)
	}
	lost := r.replaced(keptLost)
	for _, fate := range lost {
		if r.rng.IntN(2) == 0 {
			r.readStored(fate)
			continue
		}
		r.endUnread(fate)
	}
	return r.hearEnds(0) || len(lost) > 0
}

func (r *keptRun) hearEnds(heard int) bool {
	ends := r.fatesWhere(func(fate *keptFate) bool { return fate.state == keptEnded && fate.heard == heard })
	for _, fate := range ends {
		r.hearEnd(fate)
	}
	return len(ends) > 0
}

func (r *keptRun) timeOutEachEndLate() bool {
	late := r.endsNotTimedOut()
	for _, fate := range late {
		r.timeOutLate(fate)
	}
	return len(late) > 0
}

func (r *keptRun) endsNotTimedOut() []*keptFate {
	return r.fatesWhere(func(fate *keptFate) bool { return fate.state == keptEnded && fate.heard > 0 && !fate.timedOutLate })
}

func (r *keptRun) timeOutLate(fate *keptFate) {
	fate.timedOutLate = true
	r.counts.unread.note(keptTimedOutLate, 1)
	if r.isOfTheLaunchThatStands(fate) {
		r.counts.unread.note(keptTimedOutInTime, 1)
	}
	_, issue, named := parseNoticeSummary(fate.sent.message)
	if !named {
		r.fatalf("the message %q of the catch-up of row %d names no issue", fate.sent.message, fate.row)
	}
	notice, architect := fate.sent.payload.(record.Notice), claim.Token(strings.TrimPrefix(fate.sent.topic, notify.RoleTopicPrefix))
	row := mustOutboxRow(r.t, issue, notice, r.runner.now())
	row.ID = fate.row
	if err := r.runner.noticeAnswered(r.ctx, row, notice, treeSnapshot{}, architect, fate.sent.key, notify.Published{},
		confirmedAnswer(notify.ReasonReceiptTimeout, "")); err != nil {
		r.fatalf("answer the send of the catch-up of row %d with a receipt timeout read late: %v", fate.row, err)
	}
	r.tracef("time-out-late row %d last-row=%d", fate.row, r.lastRow())
	r.heldAfterEachEnd()
}

func (r *keptRun) isOfTheLaunchThatStands(fate *keptFate) bool {
	tree := r.treeTopic(fate.sent.topic)
	notice, ok := fate.sent.payload.(record.Notice)
	if tree == nil || !ok || notice.CatchUp == nil {
		return false
	}
	machine, found := r.sup.Machine(tree.token)
	if !found {
		return false
	}
	held := machine.View()
	return holdsRole(held) && !catchUpSuperseded(*notice.CatchUp, held.Claim, r.issueRecord(tree.key))
}
