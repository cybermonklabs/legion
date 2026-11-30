package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The fault state that keptLongRegressionSeeds keeps seed 41 for, and that
// TestEachKeptFaultSeedReachesTheStateOfItsFault checks seed 41 reaches.
const keptFaultToldAgainAfterAFailedWrite = "a decision told again after a catch-up whose telling write failed"

// keptFaultMarkers counts each time a run of the kept-decision model reaches a guarded fault
// state. Each counter is incremented at the moment the state occurs and logged once on the first
// firing, naming the seed and the step, so a control run with that fault's fix undone prints its
// marker line before the fault fails the test.
type keptFaultMarkers struct {
	toldAgainAfterAFailedWrite atomic.Int64
}

// markToldAgainAfterAFailedWrite marks seed 41's state in keptRun.tell after earlier and excused
// are counted and before the switch decides, so it fires whether the oracle then accepts or fails.
func (r *keptRun) markToldAgainAfterAFailedWrite(ref, tree string) {
	if r.faults.toldAgainAfterAFailedWrite.Add(1) == 1 {
		r.t.Logf("seed %d: fault marker %q reached at step %d (ref=%s tree=%s)",
			r.seed, keptFaultToldAgainAfterAFailedWrite, r.step, ref, tree)
	}
}

// MarkProcessed is the record store's own, except that the told mark of one catch-up telling
// fails while the seek of seed 41's state arms it (failsToldMark): the publish reached the
// architect and the mark that records the telling did not commit (toldKept), so the notice
// executor returns that error, the lane retries the row and its retry clears the row's claim. The
// row then stands untold and unclaimed, so a drop of its tree's catch-ups deletes it and the
// foreign key releases what it claimed (record.Store.DropCatchUps). The telling is recorded as a
// failed forget records it, by the row its publish went out under, which is the row the mark's key
// names (a re-held copy's being the row it copies), so tellingFailed reads it. One mark fails per
// arming, and with the seek off nothing is armed and every mark is the store's.
func (s *keptForgetStore) MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	if source == record.KeptToldSource && s.failsToldMark.CompareAndSwap(true, false) {
		if telling, ok := record.ParseOutboxKey(eventID); ok {
			s.failedTellings.Store(telling, true)
		}
		return false, errors.New("tester: the told mark's transaction did not commit")
	}
	return s.Store.MarkProcessed(ctx, tx, source, eventID)
}

// keptSeekPlan is what the seek of a fault state takes in one step: the steps the drive may choose
// among (nil leaves the step to the generator's pick among every enabled step) and the row runRow
// then takes. The drive computes the plan once as each step begins and keeps it on the run for
// that step (keptRun.seekPlan), so every choice the step makes reads the one plan.
type keptSeekPlan struct {
	steps []func()
	run   int64
}

// faultSeekPlan is the plan of the seek this run's seed is set to (keptFaultSeeds), while the
// marker of its state has not fired; once it has, the seek takes nothing and the run goes on as
// the generator picks.
func (r *keptRun) faultSeekPlan() keptSeekPlan {
	if r.seekingToldAgain() {
		return r.seekToldAgain()
	}
	return keptSeekPlan{}
}

func (r *keptRun) seekingToldAgain() bool {
	return r.seekToldAgainAfterAFailedWrite && r.faults.toldAgainAfterAFailedWrite.Load() == 0
}

// faultSeekSteps is the steps the drive chooses among while the step's seek plan has one to take
// (enabled).
func (r *keptRun) faultSeekSteps() []func() {
	return r.seekPlan.steps
}

// soughtRow is the index in due of the row the step's seek plan has runRow take, and -1 for none.
func (r *keptRun) soughtRow(due []record.OutboxRow) int {
	return keptRowIndex(due, r.seekPlan.run)
}

func keptRowIndex(rows []record.OutboxRow, id int64) int {
	if id == 0 {
		return -1
	}
	return slices.IndexFunc(rows, func(row record.OutboxRow) bool { return row.ID == id })
}

// keptSoughtCatchUp is one catch-up of a driven tree that names kept decisions, read with its
// lease and its due moment, as a seek weighs it, and the tree whose architect it tells.
type keptSoughtCatchUp struct {
	row    record.OutboxRow
	notice record.Notice
	tree   *keptTree
}

// leased is whether a live lease holds the row, so no lane claims it now.
func (c keptSoughtCatchUp) leased(now time.Time) bool {
	return c.row.LeaseUntil != nil && c.row.LeaseUntil.After(now)
}

// telling is the id the telling c publishes is known by: the row it copies
// (record.Notice.ResendOf), or its own for a row that copies none.
func (c keptSoughtCatchUp) telling() int64 {
	return cmp.Or(c.notice.ResendOf, c.row.ID)
}

// soughtCatchUps is every catch-up of a driven tree that names kept decisions, in id order: the
// root's, and those of every tree a member left the root's for, whose architects are told what
// is kept for them as the root's is.
func (r *keptRun) soughtCatchUps() []keptSoughtCatchUp {
	keys := r.rootKeys()
	rows, err := r.pool.Query(r.ctx, `select id, issue, payload, lease_token, lease_until, next_at from outbox
		where issue = any($1) and kind = $2 and payload->>'kind' = 'catch-up' order by id`, keys, string(record.OutboxKindNotice))
	if err != nil {
		r.fatalf("read the catch-ups of %v for a seek: %v", keys, err)
	}
	var found []keptSoughtCatchUp
	for rows.Next() {
		row := record.OutboxRow{Kind: record.OutboxKindNotice}
		if err := rows.Scan(&row.ID, &row.Issue, &row.Payload, &row.LeaseToken, &row.LeaseUntil, &row.NextAt); err != nil {
			rows.Close()
			r.fatalf("scan a catch-up of %v for a seek: %v", keys, err)
		}
		if catchUp, ok := r.soughtCatchUp(row); ok {
			found = append(found, catchUp)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		r.fatalf("read the catch-ups of %v for a seek: %v", keys, err)
	}
	return found
}

// soughtCatchUp is row read as a catch-up of a driven tree that names kept decisions, false for
// any other row.
func (r *keptRun) soughtCatchUp(row record.OutboxRow) (keptSoughtCatchUp, bool) {
	tree := r.treeRow(row.Issue)
	if tree == nil || row.Kind != record.OutboxKindNotice {
		return keptSoughtCatchUp{}, false
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return keptSoughtCatchUp{}, false
	}
	notice, ok := payload.(record.Notice)
	if !ok || notice.CatchUp == nil || keptCount(notice.CatchUp.Kept) == 0 {
		return keptSoughtCatchUp{}, false
	}
	return keptSoughtCatchUp{row: row, notice: notice, tree: tree}, true
}

// reachesItsPublish is whether a run of the catch-up now would publish it, read as the notice
// executor reads it (deliverNotice): the row still stands under the lease it holds, a newer
// catch-up does not supersede it, its architect did not stop with its finished tree, no wake of
// that architect is to be made or awaited, no earlier notice of that architect fences it, and the
// role-wait gate allows a publish (roleWaitGate). A fenced row answers the fencing row, which a
// seek runs first (clearFence).
func (r *keptRun) reachesItsPublish(c keptSoughtCatchUp) (bool, int64) {
	issue, tree, _, err := r.runner.readNoticeTree(r.ctx, c.row, c.notice)
	if errors.Is(err, errNoticeRowGone) || errors.Is(err, errNoticeUnroutable) {
		return false, 0
	}
	if err != nil {
		r.fatalf("read the tree of catch-up row %d for a seek: %v", c.row.ID, err)
	}
	architect, err := noticeArchitect(tree.project, tree.issues, issue, c.notice, r.runner.holdsItsRole)
	if err != nil {
		return false, 0
	}
	held := r.runner.supervisedClaim(architect)
	if catchUpSuperseded(*c.notice.CatchUp, held.Claim, &issue) || stoppedWithTree(tree.root.Lingers(), held) {
		return false, 0
	}
	wake, err := r.runner.claimWakeOf(r.ctx, architect)
	if err != nil {
		r.fatalf("read the wake of %s for a seek: %v", architect, err)
	}
	if wake.resume || wake.parked {
		return false, 0
	}
	if earlier, _, _, _ := earlierNoticeFor(tree, architect, r.runner.holdsItsRole); earlier != 0 {
		return false, earlier
	}
	gate := r.runner.roleWaitGate(c.row, notify.RoleTopicPrefix+string(architect))
	if gate.ended != "" || gate.wait != nil {
		return false, 0
	}
	return true, 0
}

// keptPlanRows is the rows a lane could claim now (claimable) as one seek's plan reads them: read
// once, when the plan first asks, however many rows the plan weighs.
type keptPlanRows struct {
	run  *keptRun
	rows []record.OutboxRow
	read bool
}

func (r *keptRun) planRows() *keptPlanRows {
	return &keptPlanRows{run: r}
}

func (p *keptPlanRows) claimable() []record.OutboxRow {
	if !p.read {
		p.rows, p.read = p.run.claimable(), true
	}
	return p.rows
}

// lists is whether a lane could claim outbox row id now.
func (p *keptPlanRows) lists(id int64) bool {
	return keptRowIndex(p.claimable(), id) >= 0
}

// runsNow weighs catch-up c for a seek's run in this step. fence is the step that takes an
// earlier notice of c's architect out of its way (clearFence), set where one fences c, which the
// seek takes before anything else; reaches is whether a run of c now would publish it
// (reachesItsPublish); and runs is whether it would and a lane could claim its row now (due).
func (r *keptRun) runsNow(c keptSoughtCatchUp, due *keptPlanRows) (fence *keptSeekPlan, reaches, runs bool) {
	publishes, fencing := r.reachesItsPublish(c)
	if fencing != 0 {
		cleared := r.clearFence(fencing, due)
		return &cleared, false, false
	}
	return nil, publishes, publishes && due.lists(c.row.ID)
}

// clearFence is the step that takes the fencing notice id out of a sought catch-up's way: its run,
// once it is due (bringDue), once the forget's failure is off, so a catch-up that tells is not
// retried for a failed settle, and once the listener's standing mode lets it finish rather than
// wait for a holder, time out its receipt or fail its forward; a step switches each first. A row
// no lane could claim even when due is left to the generator.
func (r *keptRun) clearFence(id int64, due *keptPlanRows) keptSeekPlan {
	if r.records.fails.Load() {
		return keptSeekPlan{steps: []func(){r.toggleForget}}
	}
	if mode := r.publisher.standingMode(); mode == keptNoHolder || mode == keptDeliveryFailed || mode == keptReceiptTimeout {
		return keptSeekPlan{steps: []func(){r.setModeForASeek(keptDelivers)}}
	}
	if due.lists(id) {
		return keptSeekPlan{steps: []func(){r.runRow}, run: id}
	}
	var leased bool
	if err := r.pool.QueryRow(r.ctx, "select lease_until is not null and lease_until > now() from outbox where id = $1", id).Scan(&leased); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return keptSeekPlan{}
		}
		r.fatalf("read the lease of outbox row %d for a seek: %v", id, err)
	}
	if leased {
		return keptSeekPlan{}
	}
	return keptSeekPlan{steps: []func(){func() {
		r.bringDue(id)
		r.runRow()
	}}, run: id}
}

// bringDue makes row id due now, as its re-hold delay or its backoff passing would
// (record.Store.ExpediteOutbox), so a seek can run it in this step.
func (r *keptRun) bringDue(id int64) {
	r.expedite(id)
	r.tracef("bring-due id=%d: its delay has passed", id)
}

// setModeForASeek is the listener switched to mode, a step togglePublisher takes at random, taken
// by a seek that needs that answer.
func (r *keptRun) setModeForASeek(mode keptPublishMode) func() {
	return func() {
		r.publisher.setMode(mode)
		r.tracef("publisher=%s (a seek's step)", mode)
	}
}

func (p *keptPublisher) standingMode() keptPublishMode {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mode
}

// toldMarked is whether the telling published under row has its told mark
// (record.KeptToldSource under record.OutboxKey).
func (r *keptRun) toldMarked(row int64) bool {
	var told bool
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		told, err = r.records.Processed(ctx, tx, record.KeptToldSource, record.OutboxKey(row))
		return err
	}); err != nil {
		r.fatalf("read the told mark of outbox row %d: %v", row, err)
	}
	return told
}

// claimsKept is whether outbox row still claims kept decisions, which its settlement hands over
// (record.Store.ReleaseKeptClaims).
func (r *keptRun) claimsKept(row int64) bool {
	var claims bool
	if err := r.pool.QueryRow(r.ctx, "select exists (select 1 from parked_decisions where claimed_by = $1)", row).Scan(&claims); err != nil {
		r.fatalf("read what outbox row %d claims: %v", row, err)
	}
	return claims
}

// startRunningApplied is whether the start row of tree has applied the ready a start applies
// when it finds the architect running (the outbox's start, "start-running"), which a later run of
// that row applies no second time (intake.ApplyFact marks it processed).
func (r *keptRun) startRunningApplied(tree *keptTree, row int64) bool {
	var applied bool
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		applied, err = r.records.Processed(ctx, tx, "outbox", fmt.Sprintf("start-running:%s:%d", tree.token, row))
		return err
	}); err != nil {
		r.fatalf("read whether start row %d applied its ready: %v", row, err)
	}
	return applied
}

// launchComing is whether the tree's architect claim has a launch coming up that has not said it
// is ready, so the ready step (ready) makes it ready and its ready fact (readyFact) is the next
// one the workflow is told.
func (r *keptRun) launchComing(tree *keptTree) bool {
	return r.readyEnabled(tree) && !supervise.SaidReady(r.claimState(tree))
}

// seekToldAgain steers seed 41's run to its state: a decision told again after a catch-up whose
// telling write failed. The telling write is the told mark, written after the publish and before
// the forget (toldKept). A catch-up R of a driven tree that names kept decisions and would publish
// is run (runRow) with the listener delivering and its told mark failing (failsToldMark), while its
// tree has an architect to hear it. R is retried untold and unclaimed, and the seek holds it back
// (holdBack) until a drop of its tree's catch-ups comes, which the seek takes as soon as one is
// enabled (dropStep): the drop deletes R, so the foreign key releases the decisions it claimed and
// the fresh catch-up names them (workflow.QueueCatchUp). That fresh catch-up is then run, with the
// forget's failure off and the listener delivering, which tells the architect a decision a second
// time. A tree with a failed telling waiting for its drop has no other catch-up armed.
func (r *keptRun) seekToldAgain() keptSeekPlan {
	catchUps := r.soughtCatchUps()
	now := time.Now()
	due := r.planRows()
	waiting := map[string]bool{}
	for _, c := range catchUps {
		telling := c.telling()
		if !r.records.tellingFailed(telling) || r.toldMarked(telling) {
			continue
		}
		if drop, coming := r.dropStep(c.tree, due); coming {
			return drop
		}
		waiting[c.tree.key] = true
	}
	for _, c := range catchUps {
		if !r.namesWhatAFailedTellingTold(c) || c.leased(now) {
			continue
		}
		fence, _, runs := r.runsNow(c, due)
		if fence != nil {
			return *fence
		}
		if !runs {
			continue
		}
		if r.records.fails.Load() {
			return keptSeekPlan{steps: []func(){r.toggleForget}}
		}
		if r.publisher.standingMode() != keptDelivers {
			return keptSeekPlan{steps: []func(){r.setModeForASeek(keptDelivers)}}
		}
		return keptSeekPlan{steps: []func(){r.runRow}, run: c.row.ID}
	}
	for _, c := range catchUps {
		telling := c.telling()
		if waiting[c.tree.key] || r.records.tellingFailed(telling) || r.toldMarked(telling) || c.leased(now) || !r.architectToHear(c.tree.key) {
			continue
		}
		fence, _, runs := r.runsNow(c, due)
		if fence != nil {
			return *fence
		}
		if !runs {
			continue
		}
		if r.publisher.standingMode() != keptDelivers {
			return keptSeekPlan{steps: []func(){r.setModeForASeek(keptDelivers)}}
		}
		id := c.row.ID
		return keptSeekPlan{steps: []func(){func() {
			r.records.failsToldMark.Store(true)
			defer r.records.failsToldMark.Store(false)
			r.tracef("the told mark of the next catch-up telling fails (the seek of %q)", keptFaultToldAgainAfterAFailedWrite)
			r.runRow()
			if r.records.tellingFailed(telling) && !r.toldMarked(telling) {
				r.holdBack(id)
			}
		}}, run: id}
	}
	return keptSeekPlan{}
}

// holdBack keeps outbox row id out of every step of the drive: its next attempt moves an hour
// out, which no step reaches, as a lane's backoff keeps a failed row waiting (record.RetryBackoff)
// where the run's compressed retry leaves it due at once (retryRow). A drop of its issue's
// catch-ups deletes it, and quiesce brings it due if one never came (runLeftoverRow).
func (r *keptRun) holdBack(id int64) {
	if _, err := r.pool.Exec(r.ctx, "update outbox set next_at = $2 where id = $1 and lease_token = ''", id, time.Now().UTC().Add(time.Hour)); err != nil {
		r.fatalf("hold outbox row %d back: %v", id, err)
	}
	r.tracef("hold-back id=%d: it waits for the drop of its tree's catch-ups", id)
}

// dropStep is the step that drops tree's queued catch-ups now, or brings that drop one step
// nearer, and whether there is one: the ready fact of tree's architect, when its launch has said it
// is ready and the workflow has not been told (readyFact); that launch's ready, when it has not
// said it yet (ready); or the run of an architect start of tree that drops them (droppingStart).
func (r *keptRun) dropStep(tree *keptTree, due *keptPlanRows) (keptSeekPlan, bool) {
	if _, _, enabled := r.readyFactEnabled(tree); enabled {
		return keptSeekPlan{steps: []func(){func() { r.readyFact(tree) }}}, true
	}
	if r.launchComing(tree) {
		return keptSeekPlan{steps: []func(){func() { r.ready(tree) }}}, true
	}
	if start := r.droppingStart(tree, due); start != 0 {
		return keptSeekPlan{steps: []func(){r.runRow}, run: start}, true
	}
	return keptSeekPlan{}, false
}

// droppingStart is the claimable architect start of tree whose run drops tree's queued catch-ups
// (startDropRank), the first of the best rank, and 0 for none.
func (r *keptRun) droppingStart(tree *keptTree, due *keptPlanRows) int64 {
	best, pick := -1, int64(0)
	for _, row := range due.claimable() {
		if k := r.startDropRank(tree, row); k >= 0 && (best < 0 || k < best) {
			best, pick = k, row.ID
		}
	}
	return pick
}

// namesWhatAFailedTellingTold is whether the catch-up names a decision the architect of its tree
// was told by another catch-up whose telling write failed. Its own telling, which a run of the row
// or of a copy of it publishes again under the same key, is not another.
func (r *keptRun) namesWhatAFailedTellingTold(c keptSoughtCatchUp) bool {
	own := c.telling()
	for _, decision := range c.notice.CatchUp.Kept.Decisions {
		for _, telling := range r.told[decision.Ref] {
			if telling.tree == c.tree.key && !telling.prompt && telling.row != own && r.records.tellingFailed(telling.row) {
				return true
			}
		}
	}
	return false
}

// startDropRank ranks an architect start of tree by whether its run drops tree's queued
// catch-ups: first one of tree's generation whose run finds the architect said it is ready and
// applies that ready itself (the outbox's start, "start-running"), which it reaches only when it
// has no task to give or the claim holds none already (a second is refused), and only once
// (startRunningApplied); then one of an earlier generation than tree's, which the outbox finishes
// without acting, whose settlement hands what it still claims (claimsKept) to a fresh catch-up
// unless the claim took its task (the outbox's settleKept, workflow.Engine.HandOverKept); and -1 for any
// other row.
func (r *keptRun) startDropRank(tree *keptTree, row record.OutboxRow) int {
	request, ok := keptArchitectStart(tree, row)
	if !ok {
		return -1
	}
	held := r.runner.supervisedClaim(tree.token).Claim
	generation := r.storedGeneration(tree.key)
	if request.Generation == generation && supervise.SaidReady(held.State) && (request.Task == "" || held.Pending == nil) &&
		!r.startRunningApplied(tree, row.ID) {
		return 0
	}
	if request.Generation < generation && r.claimsKept(row.ID) && !slices.Contains(held.DeliveredRows, row.ID) {
		return 1
	}
	return -1
}

// keptArchitectStart is the request of row when row is a start of tree's architect that is not for
// news alone (record.SuperviseRequest.News), and false for any other row.
func keptArchitectStart(tree *keptTree, row record.OutboxRow) (record.SuperviseRequest, bool) {
	if row.Issue != tree.key || row.Kind != record.OutboxKindSupervise {
		return record.SuperviseRequest{}, false
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return record.SuperviseRequest{}, false
	}
	request, ok := payload.(record.SuperviseRequest)
	if !ok || request.Op != "start" || request.News || request.Role != claim.RoleArchitect {
		return record.SuperviseRequest{}, false
	}
	return request, true
}
