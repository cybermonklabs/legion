package daemon

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	keptFaultToldAgainAfterAFailedWrite   = "a decision told again after a catch-up whose telling write failed"
	keptFaultDropBesideADeliveringTelling = "a drop of the root's catch-ups while a row of a kept telling is inside a publish that delivers and an unclaimed, untold copy of that telling stands"
)

type keptFaultMarkers struct {
	toldAgainAfterAFailedWrite   atomic.Int64
	dropBesideADeliveringTelling atomic.Int64
}

func (r *keptRun) markToldAgainAfterAFailedWrite(ref, tree string) {
	if r.faults.toldAgainAfterAFailedWrite.Add(1) == 1 {
		r.t.Logf("seed %d: fault marker %q reached at step %d (ref=%s tree=%s)",
			r.seed, keptFaultToldAgainAfterAFailedWrite, r.step, ref, tree)
	}
}

func (r *keptRun) markDelivering(race *keptRace, row int64) {
	if race.mode != keptDelivers {
		return
	}
	run := race.run
	race.run = func() error {
		r.delivering.Store(row)
		defer r.delivering.Store(0)
		return run()
	}
}

func (r *keptRun) markDropBesideADeliveringTelling(issue string, delivering int64) {
	if r.faults.dropBesideADeliveringTelling.Add(1) == 1 {
		r.t.Logf("seed %d: fault marker %q reached at step %d (issue=%s delivering=%d)",
			r.seed, keptFaultDropBesideADeliveringTelling, r.step, issue, delivering)
	}
}

func (s *keptForgetStore) DropCatchUps(ctx context.Context, tx pgx.Tx, issue string) ([]int64, error) {
	if s.run != nil {
		if delivering := s.run.delivering.Load(); delivering != 0 {
			if err := record.LockCatchUps(ctx, tx, issue); err != nil {
				return nil, err
			}
			var telling int64
			err := tx.QueryRow(ctx, `select coalesce((payload->>'resend_of')::bigint, id) from outbox
				where id = $1 and lease_token <> ''`, delivering).Scan(&telling)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
			var stood bool
			if err == nil {
				if err := tx.QueryRow(ctx, `select exists (select 1 from outbox copy
					where copy.kind = $1 and copy.issue = $2 and copy.payload->>'kind' = 'catch-up'
					and copy.payload->'catch_up'->'kept' is not null and copy.lease_token = '' and copy.id <> $3
					and coalesce((copy.payload->>'resend_of')::bigint, copy.id) = $4)
					and not exists (select 1 from processed_events where source = $5 and event_id = $6)`,
					string(record.OutboxKindNotice), issue, delivering, telling, record.KeptToldSource,
					record.OutboxKey(telling)).Scan(&stood); err != nil {
					return nil, err
				}
			}
			if stood {
				s.run.markDropBesideADeliveringTelling(issue, delivering)
			}
		}
	}
	return s.Store.DropCatchUps(ctx, tx, issue)
}

func (s *keptForgetStore) MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	if source == record.KeptToldSource && s.failsToldMark.CompareAndSwap(true, false) {
		if telling, _, _, ok := record.ParseOutboxKey(eventID); ok {
			s.failedTellings.Store(telling, true)
		}
		return false, errors.New("tester: the told mark's transaction did not commit")
	}
	return s.Store.MarkProcessed(ctx, tx, source, eventID)
}

type keptSeekPlan struct {
	steps []func()
	run   int64
	race  int64
	drop  *keptSoughtCatchUp
}

func (r *keptRun) faultSeekPlan() keptSeekPlan {
	switch {
	case r.seekingToldAgain():
		return r.seekToldAgain()
	case r.seekingTheDrop():
		return r.seekTheDrop()
	}
	return keptSeekPlan{}
}

func (r *keptRun) seekingToldAgain() bool {
	return r.seekToldAgainAfterAFailedWrite && r.faults.toldAgainAfterAFailedWrite.Load() == 0
}

func (r *keptRun) seekingTheDrop() bool {
	return r.seekDropBesideADeliveringTelling && r.faults.dropBesideADeliveringTelling.Load() == 0
}

func (r *keptRun) faultSeekSteps() []func() {
	return r.seekPlan.steps
}

func (r *keptRun) soughtRow(due []record.OutboxRow) int {
	return keptRowIndex(due, r.seekPlan.run)
}

func (r *keptRun) soughtRace(catchUps []record.OutboxRow) int {
	return keptRowIndex(catchUps, r.seekPlan.race)
}

func keptRowIndex(rows []record.OutboxRow, id int64) int {
	if id == 0 {
		return -1
	}
	return slices.IndexFunc(rows, func(row record.OutboxRow) bool { return row.ID == id })
}

func (r *keptRun) soughtRaceOp(row record.OutboxRow, ops []keptRaceOp) int {
	if !r.soughtRaceDelivers(row) {
		return -1
	}
	best, pick := -1, -1
	for i, op := range ops {
		if k := r.dropOpRank(r.seekPlan.drop.tree, op); k >= 0 && (best < 0 || k < best) {
			best, pick = k, i
		}
	}
	return pick
}

func (r *keptRun) soughtRaceDelivers(row record.OutboxRow) bool {
	return r.seekPlan.drop != nil && r.seekPlan.drop.row.ID == row.ID
}

func (r *keptRun) crashesForTheDrop(row record.OutboxRow) bool {
	if !r.seekingTheDrop() {
		return false
	}
	catchUp, ok := r.soughtCatchUp(row)
	return ok && catchUp.notice.Resends == 0 && r.untoldCopy(row.ID)
}

type keptSoughtCatchUp struct {
	row    record.OutboxRow
	notice record.Notice
	tree   *keptTree
}

func (c keptSoughtCatchUp) leased(now time.Time) bool {
	return c.row.LeaseUntil != nil && c.row.LeaseUntil.After(now)
}

func (c keptSoughtCatchUp) telling() int64 {
	return cmp.Or(c.notice.ResendOf, c.row.ID)
}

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

func (r *keptRun) reachesItsPublish(c keptSoughtCatchUp) (bool, int64) {
	issue, tree, _, err := r.runner.readNoticeTree(r.ctx, c.row, c.notice)
	if errors.Is(err, errNoticeRowGone) || errors.Is(err, errNoticeUnroutable) {
		return false, 0
	}
	if err != nil {
		r.fatalf("read the tree of catch-up row %d for a seek: %v", c.row.ID, err)
	}
	architect, err := noticeArchitect(tree.project, tree.issues, issue, c.notice, r.runner.ownerRuns(tree.coming))
	if err != nil {
		return false, 0
	}
	held := r.runner.supervisedClaim(architect)
	if catchUpSuperseded(*c.notice.CatchUp, held.Claim, &issue) || stoppedWithTree(tree.root.Lingers(), held) {
		return false, 0
	}
	if r.runner.claimLaunchOf(architect).parked {
		return false, 0
	}
	if earlier, _, _ := earlierNoticeFor(tree, architect, r.runner.ownerRuns(tree.coming)); earlier != 0 {
		return false, earlier
	}
	return true, 0
}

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

func (p *keptPlanRows) lists(id int64) bool {
	return keptRowIndex(p.claimable(), id) >= 0
}

func (r *keptRun) runsNow(c keptSoughtCatchUp, due *keptPlanRows) (fence *keptSeekPlan, reaches, runs bool) {
	publishes, fencing := r.reachesItsPublish(c)
	if fencing != 0 {
		cleared := r.clearFence(fencing, due)
		return &cleared, false, false
	}
	return nil, publishes, publishes && due.lists(c.row.ID)
}

func (r *keptRun) clearFence(id int64, due *keptPlanRows) keptSeekPlan {
	if r.records.fails.Load() {
		return keptSeekPlan{steps: []func(){r.toggleForget}}
	}
	if mode := r.publisher.standingMode(); mode == keptNoHolder || mode == keptDeliveryFailed {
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

func (r *keptRun) bringDue(id int64) {
	r.expedite(id)
	r.tracef("bring-due id=%d: its delay has passed", id)
}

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

func (r *keptRun) untoldCopy(row int64) bool {
	var stands bool
	if err := r.pool.QueryRow(r.ctx, `select exists (select 1 from outbox where (payload->>'resend_of')::bigint = $1 and lease_token = '')`,
		row).Scan(&stands); err != nil {
		r.fatalf("read the copies of outbox row %d: %v", row, err)
	}
	return stands && !r.toldMarked(row)
}

func (r *keptRun) claimsKept(row int64) bool {
	var claims bool
	if err := r.pool.QueryRow(r.ctx, "select exists (select 1 from parked_decisions where claimed_by = $1)", row).Scan(&claims); err != nil {
		r.fatalf("read what outbox row %d claims: %v", row, err)
	}
	return claims
}

func (r *keptRun) startRunningApplied(tree *keptTree, row int64, launch uint64) bool {
	var applied bool
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		applied, err = r.records.Processed(ctx, tx, workflow.StartCatchUpSource, workflow.StartCatchUpEvent(tree.token, row, launch))
		return err
	}); err != nil {
		r.fatalf("read whether start row %d applied its ready: %v", row, err)
	}
	return applied
}

func (r *keptRun) launchComing(tree *keptTree) bool {
	return r.readyEnabled(tree) && !supervise.SaidReady(r.claimState(tree))
}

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

func (r *keptRun) holdBack(id int64) {
	if _, err := r.pool.Exec(r.ctx, "update outbox set next_at = $2 where id = $1 and lease_token = ''", id, time.Now().UTC().Add(time.Hour)); err != nil {
		r.fatalf("hold outbox row %d back: %v", id, err)
	}
	r.tracef("hold-back id=%d: it waits for the drop of its tree's catch-ups", id)
}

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

func (r *keptRun) droppingStart(tree *keptTree, due *keptPlanRows) int64 {
	best, pick := -1, int64(0)
	for _, row := range due.claimable() {
		if k := r.startDropRank(tree, row); k >= 0 && (best < 0 || k < best) {
			best, pick = k, row.ID
		}
	}
	return pick
}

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

func (r *keptRun) seekTheDrop() keptSeekPlan {
	now := time.Now()
	due := r.planRows()
	if armed, ok := r.armedDrop(); ok {
		plan := keptSeekPlan{drop: &armed}
		if r.crashed[armed.row.ID].until.After(now) {
			plan.steps = []func(){r.toggleForget, r.togglePublisher, r.toggleLaunch}
			return plan
		}
		if r.records.fails.Load() {
			plan.steps = []func(){r.toggleForget}
			return plan
		}
		reaches, _ := r.reachesItsPublish(armed)
		if !reaches || !due.lists(armed.row.ID) || !r.dropRaceable(armed, due) {
			return plan
		}
		plan.steps, plan.race = []func(){r.raceRow}, armed.row.ID
		return plan
	}
	for _, c := range r.soughtCatchUps() {
		if c.notice.Resends != 0 || c.leased(now) || r.copiesOf(c.row.ID) != 0 || !r.architectToHear(c.tree.key) {
			continue
		}
		fence, _, runs := r.runsNow(c, due)
		if fence != nil {
			return *fence
		}
		if !runs {
			continue
		}
		if !r.dropRaceable(c, due) {
			if tree := c.tree; r.launchComing(tree) && r.runner.supervisedClaim(tree.token).Claim.Generation == c.notice.CatchUp.Launch {
				return keptSeekPlan{steps: []func(){func() { r.ready(tree) }}}
			}
			continue
		}
		if r.publisher.standingMode() != keptEarlierTimeout {
			return keptSeekPlan{steps: []func(){r.setModeForASeek(keptEarlierTimeout)}}
		}
		return keptSeekPlan{steps: []func(){r.runRow}, run: c.row.ID}
	}
	return keptSeekPlan{}
}

func (r *keptRun) armedDrop() (keptSoughtCatchUp, bool) {
	for _, c := range r.soughtCatchUps() {
		if crash, crashed := r.crashed[c.row.ID]; crashed && crash.token == c.row.LeaseToken && c.notice.Resends == 0 && r.untoldCopy(c.row.ID) {
			return c, true
		}
	}
	return keptSoughtCatchUp{}, false
}

func (r *keptRun) dropRaceable(c keptSoughtCatchUp, due *keptPlanRows) bool {
	return slices.ContainsFunc(r.raceOps(c.row.ID, due.claimable()), func(op keptRaceOp) bool { return r.dropOpRank(c.tree, op) >= 0 })
}

func (r *keptRun) dropOpRank(tree *keptTree, op keptRaceOp) int {
	switch op.kind {
	case "ready":
		if op.tree == tree {
			return 0
		}
	case "row":
		if k := r.startDropRank(tree, op.row); k >= 0 {
			return 1 + k
		}
	}
	return -1
}

func (r *keptRun) startDropRank(tree *keptTree, row record.OutboxRow) int {
	request, ok := keptArchitectStart(tree, row)
	if !ok {
		return -1
	}
	held := r.runner.supervisedClaim(tree.token).Claim
	generation := r.storedGeneration(tree.key)
	if request.Generation == generation && supervise.SaidReady(held.State) && (request.Task == "" || held.Pending == nil) &&
		!r.startRunningApplied(tree, row.ID, held.Generation) {
		return 0
	}
	if request.Generation < generation && r.claimsKept(row.ID) && !slices.Contains(held.DeliveredRows, row.ID) {
		return 1
	}
	return -1
}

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
