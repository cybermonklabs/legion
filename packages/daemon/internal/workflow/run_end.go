package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type runAt struct {
	issue      string
	generation uint64
	place      record.StepPlace
}

type factRuns struct {
	ends                map[runAt]StepEnd
	closed              map[string]bool
	handOffs            []handOff
	after               []afterStart
	settled             bool
	owesSlot            bool
	parentChanged       bool
	endedRuns           map[string]bool
	carried             map[string][]record.Defect
	slotStarts          []string
	backward            map[string]string
	taskPullObservation string
	listedResumeIssue   string
	listedResumeSeq     int64
	firstEventIssue     string
	firstEventSeq       int64
	observed            []intake.IssueStatus
}

type afterStart struct {
	issue string
	then  func(context.Context, pgx.Tx) error
}

func afterStarts(ctx context.Context, issue string, then func(context.Context, pgx.Tx) error) bool {
	runs, ok := ctx.Value(factRunsKey{}).(*factRuns)
	if !ok || !runs.handsOff(issue) {
		return false
	}
	runs.after = append(runs.after, afterStart{issue: issue, then: then})
	return true
}

type factRunsKey struct{}

var errOutsideFact = errors.New("a step's run is moved, closed or started outside a fact's settle (workflow.Engine.OpenFact)")

func factRunsOf(ctx context.Context) (*factRuns, error) {
	runs, ok := ctx.Value(factRunsKey{}).(*factRuns)
	if !ok {
		return nil, errOutsideFact
	}
	return runs, nil
}

func (runs *factRuns) endOf(run runAt) StepEnd {
	if end, ok := runs.ends[run]; ok {
		return end
	}
	return stepStopped
}

func (runs *factRuns) requestBack(issue, task string) {
	if runs.backward == nil {
		runs.backward = map[string]string{}
	}
	runs.backward[issue] = task
}

func (runs *factRuns) requestedBack(issue, id string) bool {
	task, ok := runs.backward[issue]
	return ok && (task == "" || task == id)
}

func (e *Engine) OpenFact(ctx context.Context) context.Context {
	if _, ok := ctx.Value(factRunsKey{}).(*factRuns); !ok {
		ctx = context.WithValue(ctx, factRunsKey{}, &factRuns{ends: map[runAt]StepEnd{}, closed: map[string]bool{}, endedRuns: map[string]bool{}})
	}
	return record.WithIssueWrites(ctx)
}

func DispatchParentChangedInFact(ctx context.Context) bool {
	runs, _ := ctx.Value(factRunsKey{}).(*factRuns)
	return runs != nil && runs.parentChanged
}

// DispatchResumeAtListedSeq reports whether the workflow took the event of key at seq, the
// sequence a listing recorded while a stop held key, as the issue's own authorized move back to
// todo: the custody write of this fact cleared the stop on it, and no handler applied an event at
// seq before. A listing can only show that todo, so admission then takes the event as it takes one
// the record has not reached, and the issue runs again once.
func DispatchResumeAtListedSeq(ctx context.Context, key string, seq int64) bool {
	runs, _ := ctx.Value(factRunsKey{}).(*factRuns)
	return runs != nil && seq > 0 && runs.listedResumeIssue == key && runs.listedResumeSeq == seq
}

// DispatchEventFirstInFact reports whether the workflow took the Dispatch event of key at seq in
// this fact as one the issue's record had not applied before it. Admission reads it to judge the
// event's evidence of the issue's tree after the workflow recorded the event's sequence.
func DispatchEventFirstInFact(ctx context.Context, key string, seq int64) bool {
	runs, _ := ctx.Value(factRunsKey{}).(*factRuns)
	return runs != nil && seq > 0 && runs.firstEventIssue == key && runs.firstEventSeq == seq
}

func markFirstEvent(ctx context.Context, key string, seq int64) {
	if runs, ok := ctx.Value(factRunsKey{}).(*factRuns); ok {
		runs.firstEventIssue, runs.firstEventSeq = key, seq
	}
}

func (e *Engine) SettleFact(ctx context.Context, tx pgx.Tx) error {
	runs, ok := ctx.Value(factRunsKey{}).(*factRuns)
	if !ok || runs.settled {
		return nil
	}
	runs.settled = true
	settled := map[string]bool{}
	lingered := map[string]bool{}
	for {
		var own []string
		for _, key := range slices.Concat(record.IssuesWritten(ctx), runs.named(), runs.handedOffIssues()) {
			// The pull request source wrote the issue's mirror, and Dispatch owns its advancement.
			if key != runs.taskPullObservation && !settled[key] && !slices.Contains(own, key) {
				own = append(own, key)
			}
		}
		if len(own) == 0 && !runs.closedUnread(lingered) {
			return e.giveStarts(ctx, tx, runs, "")
		}
		if err := e.settleBeside(ctx, tx, runs, own, settled, lingered); err != nil {
			return err
		}
		for _, key := range own {
			settled[key] = true
			if err := e.giveStarts(ctx, tx, runs, key); err != nil {
				return err
			}
			if err := e.coreEvents.Settle(ctx, tx, key, "settle:"+key); err != nil {
				return err
			}
			if err := e.changeAfterRunEnds(ctx, tx, runs, key); err != nil {
				return err
			}
		}
		if err := e.giveStarts(ctx, tx, runs, ""); err != nil {
			return err
		}
		for _, key := range own {
			if err := e.coreEvents.AgentAvailable(ctx, tx, key, "settle:"+key); err != nil {
				return err
			}
		}
	}
}

func (runs *factRuns) closedUnread(lingered map[string]bool) bool {
	for tree := range runs.closed {
		if !lingered[tree] {
			return true
		}
	}
	return false
}

func (e *Engine) settleBeside(ctx context.Context, tx pgx.Tx, runs *factRuns, own []string, settled, lingered map[string]bool) error {
	isOwn := func(key string) bool { return settled[key] || slices.Contains(own, key) }
	var lingering, gone []string
	for _, key := range own {
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		switch {
		case issue == nil:
			gone = append(gone, key)
		case issue.Key == issue.Tree && issue.Lingers() && !lingered[issue.Tree]:
			lingering = append(lingering, issue.Tree)
		}
	}
	for tree := range runs.closed {
		if !lingered[tree] && !slices.Contains(lingering, tree) {
			lingering = append(lingering, tree)
		}
	}
	slices.Sort(lingering)
	beside := gone
	for _, tree := range lingering {
		lingered[tree] = true
		members, err := e.store.TreeIssues(ctx, tx, tree)
		if err != nil {
			return err
		}
		for _, member := range members {
			if !isOwn(member.Key) && !slices.Contains(beside, member.Key) {
				beside = append(beside, member.Key)
			}
		}
	}
	return e.settleRuns(ctx, tx, runs, beside)
}

func (runs *factRuns) handedOffIssues() []string {
	var issues []string
	for _, h := range runs.handOffs {
		if !slices.Contains(issues, h.issue) {
			issues = append(issues, h.issue)
		}
	}
	return issues
}

func (runs *factRuns) handsOff(issue string) bool {
	return slices.ContainsFunc(runs.handOffs, func(h handOff) bool { return h.issue == issue })
}

func (runs *factRuns) handsOffAt(issue, task string, place record.TaskPlace) bool {
	return slices.ContainsFunc(runs.handOffs, func(h handOff) bool { return h.issue == issue && h.task == task && h.place == place })
}

func (e *Engine) giveStarts(ctx context.Context, tx pgx.Tx, runs *factRuns, issue string) error {
	for {
		i := slices.IndexFunc(runs.handOffs, func(h handOff) bool { return issue == "" || h.issue == issue })
		if i < 0 {
			at := slices.IndexFunc(runs.after, func(a afterStart) bool { return !runs.handsOff(a.issue) })
			if at < 0 {
				return nil
			}
			then := runs.after[at].then
			runs.after = slices.Delete(runs.after, at, at+1)
			if err := then(ctx, tx); err != nil {
				return err
			}
			continue
		}
		h := runs.handOffs[i]
		runs.handOffs = slices.Delete(runs.handOffs, i, i+1)
		if err := e.settleStart(ctx, tx, h.issue, h.task, h.place, 0, ""); err != nil {
			return err
		}
		key := fmt.Sprintf("start:%s:%s:%s/%d", h.issue, h.task, h.place.Kind, h.place.Position)
		answer, err := e.coreEvents.Start(context.WithValue(ctx, givenStartKey{}, h), tx, h.issue, key, h.task, h.place, h.begun.StartMovedBack,
			h.begun.StartReason, h.begun)
		args := []any{"issue", h.issue, "tree", h.tree, "task", h.task, "place", placeWords(h.place), "role", h.role, "agent", h.agents.name()}
		if err != nil {
			return err
		}
		switch answer {
		case record.StartWaits:
			e.logOnCommit(ctx, "workflow: a step waits for its agent", args...)
		case record.StartNothing:
			e.logOnCommit(ctx, handedStartRefusedLine, args...)
		}
	}
}

const handedStartRefusedLine = "workflow: the workflow core made nothing of a start handed to it"

type givenStartKey struct{}

func SlotOwedInFact(ctx context.Context) bool {
	runs, _ := factRunsOf(ctx)
	return runs != nil && runs.owesSlot
}

func SlotOwedAccounted(ctx context.Context) {
	if runs, err := factRunsOf(ctx); err == nil {
		runs.owesSlot = false
	}
}

func noteSlotOwed(ctx context.Context) {
	if runs, err := factRunsOf(ctx); err == nil {
		runs.owesSlot = true
	}
}

func SlotStartsAtSettle(ctx context.Context) []string {
	runs, _ := factRunsOf(ctx)
	if runs == nil {
		return nil
	}
	return runs.slotStarts
}

func noteSlotStart(ctx context.Context, issue string) {
	if runs, err := factRunsOf(ctx); err == nil && runs.settled && !slices.Contains(runs.slotStarts, issue) {
		runs.slotStarts = append(runs.slotStarts, issue)
	}
}

func (runs *factRuns) named() []string {
	keys := make([]string, 0, len(runs.ends))
	for run := range runs.ends {
		keys = append(keys, run.issue)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (e *Engine) nameMoveEnd(ctx context.Context, s TaskScope, trigger TriggerKind, to stepSite, handoff record.PhaseRow) error {
	steps := standingSteps(s)
	for _, step := range steps {
		if len(steps) > 1 {
			named, err := e.endNamed(ctx, s.issue, step)
			if err != nil {
				return err
			}
			if named {
				continue
			}
		}
		if err := e.nameEnd(ctx, s.issue, step, endOfTransition(s.walk, trigger, step.at, to, handoff)); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) nameEnd(ctx context.Context, issue record.Issue, step standing, end StepEnd) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	runs.ends[runAt{issue: issue.Key, generation: issue.Generation, place: step.place}] = end
	return nil
}

func (e *Engine) endNamed(ctx context.Context, issue record.Issue, step standing) (bool, error) {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return false, err
	}
	_, ok := runs.ends[runAt{issue: issue.Key, generation: issue.Generation, place: step.place}]
	return ok, nil
}

func (e *Engine) closeLinger(ctx context.Context, tree string) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	runs.closed[tree] = true
	return nil
}

func (e *Engine) settleStart(ctx context.Context, tx pgx.Tx, issue, task string, place record.TaskPlace, entry int64, role string) error {
	key := fmt.Sprintf("settle_start:%s:%s:%s/%d", issue, task, place.Kind, place.Position)
	return e.coreEvents.SettleStart(ctx, tx, issue, key, task, place, entry, role)
}

func (e *Engine) settleRuns(ctx context.Context, tx pgx.Tx, runs *factRuns, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	issues := map[string]*record.Issue{}
	read := func(key string) (*record.Issue, error) {
		if issue, ok := issues[key]; ok {
			return issue, nil
		}
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		issues[key] = issue
		return issue, nil
	}
	var order []string
	for _, key := range keys {
		if !slices.Contains(order, key) {
			order = append(order, key)
		}
	}
	stored, err := e.store.OpenRuns(ctx, tx, order)
	if err != nil {
		return err
	}
	plans := map[runGeneration]*record.StoredPlan{}
	for _, row := range stored {
		run := runAt{issue: row.Ref.Issue(), generation: row.Ref.Generation(), place: row.Ref.Place()}
		now, err := read(run.issue)
		if err != nil {
			return err
		}
		ranPlan, err := e.planOfRun(ctx, tx, plans, run)
		if err != nil {
			return err
		}
		ended, err := e.runOver(ctx, tx, runs, run, now, ranPlan, read)
		if err != nil {
			return err
		}
		if !ended {
			continue
		}
		if err := e.endOpenRun(ctx, tx, runs, row, now, ranPlan); err != nil {
			return err
		}
	}
	return nil
}

type runGeneration struct {
	issue      string
	generation uint64
}

func (e *Engine) planOfRun(ctx context.Context, tx pgx.Tx, plans map[runGeneration]*record.StoredPlan, run runAt) (*record.StoredPlan, error) {
	key := runGeneration{run.issue, run.generation}
	if stored, ok := plans[key]; ok {
		return stored, nil
	}
	stored, err := e.store.Plan(ctx, tx, run.issue, run.generation)
	if err != nil {
		return nil, err
	}
	plans[key] = stored
	return stored, nil
}

func (e *Engine) EndRun(ctx context.Context, tx pgx.Tx, issue record.Issue, row record.Run) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	ranPlan, err := e.planOfRun(ctx, tx, map[runGeneration]*record.StoredPlan{}, runAt{issue: issue.Key, generation: row.Ref.Generation()})
	if err != nil {
		return err
	}
	if err := e.endOpenRun(ctx, tx, runs, row, &issue, ranPlan); err != nil {
		return err
	}
	if stopped, ok := ctx.Value(stoppedRunKey{}).(stoppedRun); !ok || stopped != (stoppedRun{issue: issue.Key, place: row.Ref.Place()}) {
		runs.endedRuns[issue.Key] = true
	}
	return nil
}

type stoppedRun struct {
	issue string
	place record.StepPlace
}

type stoppedRunKey struct{}

func (e *Engine) changeAfterRunEnds(ctx context.Context, tx pgx.Tx, runs *factRuns, key string) error {
	if !runs.endedRuns[key] {
		return nil
	}
	delete(runs.endedRuns, key)
	return nil
}

func (e *Engine) endStoppedRun(ctx context.Context, tx pgx.Tx, s TaskScope, step standing) error {
	place := step.place.TaskPlace()
	ctx = context.WithValue(ctx, stoppedRunKey{}, stoppedRun{issue: s.issue.Key, place: place.StepPlace(s.taskID.String())})
	return e.settleStart(ctx, tx, s.issue.Key, s.taskID.String(), place, 0, "")
}

func (e *Engine) endOpenRun(ctx context.Context, tx pgx.Tx, runs *factRuns, row record.Run, now *record.Issue, ranPlan *record.StoredPlan) error {
	place := row.Ref.Place()
	run := runAt{issue: row.Ref.Issue(), generation: row.Ref.Generation(), place: place}
	stood := record.Issue{Key: run.issue}
	if now != nil {
		stood = *now
	}
	stood.Generation = run.generation
	ran, onPlan := scopeOrNoPlan(stood, ranPlan, place.Task)
	var ranAt phase.Phase
	var onWalk bool
	if onPlan {
		ranAt, onWalk = phaseAt(ran.walk, place)
	}
	if !onWalk {
		return e.endOffWalk(ctx, tx, row, runs.endOf(run))
	}
	return e.endStep(ctx, tx, row, ran.issue, ran.walk, placeNamed(place.TaskPlace(), ranAt), runs.endOf(run))
}

const offWalkEndedLine = "workflow: a run on no step of the walk of its run is ended"

func (e *Engine) endOffWalk(ctx context.Context, tx pgx.Tx, row record.Run, end StepEnd) error {
	place := row.Ref.Place()
	if row.Kept.ID == "" {
		return fmt.Errorf("end the off-walk run of %s %s/%s/%d: its open start row holds no kept record", row.Ref.Issue(), place.Task, place.Kind, place.Place)
	}
	ended, err := e.endRun(ctx, tx, row, end, func(record.Run) record.StepRecord { return row.Kept })
	if err != nil || !ended {
		return err
	}
	e.logOnCommit(ctx, offWalkEndedLine, "issue", row.Ref.Issue(), "generation", row.Ref.Generation(),
		"task", place.Task, "kind", place.Kind, "place", place.Place, "result", end.Result,
		"reason", "no step of the walk of its run holds its place: the plan rows that named its step are gone")
	return nil
}

type issueReader func(key string) (*record.Issue, error)

func (e *Engine) runOver(ctx context.Context, tx pgx.Tx, runs *factRuns, run runAt, now *record.Issue, stored *record.StoredPlan,
	read issueReader) (bool, error) {
	if now == nil {
		return true, nil
	}
	over, err := e.runOverByStanding(ctx, tx, runs, run, *now, stored, read)
	if err != nil || !over || run.place.Kind != record.PlaceRetro {
		return over, err
	}
	retro, err := e.store.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: run.issue, Generation: run.generation, Task: run.place.Task})
	if err != nil {
		return false, err
	}
	return retro == nil || !retro.Open(), nil
}

func (e *Engine) runOverByStanding(ctx context.Context, tx pgx.Tx, runs *factRuns, run runAt, now record.Issue, stored *record.StoredPlan,
	read issueReader) (bool, error) {
	if now.Generation != run.generation {
		return true, nil
	}
	s, onPlan := scopeOrNoPlan(now, stored, run.place.Task)
	if !onPlan {
		return true, nil
	}
	if !slices.ContainsFunc(standingSteps(s), func(step standing) bool { return step.place == run.place }) {
		return true, nil
	}
	root := &now
	if now.Tree != now.Key {
		var err error
		if root, err = read(now.Tree); err != nil {
			return false, err
		}
	}
	if root == nil || !root.Lingers() {
		return false, nil
	}
	if now.StoppedBy == "" {
		spared, err := e.store.SparedThroughLinger(ctx, tx, *root)
		if err != nil || spared[now.Key] {
			return false, err
		}
	}
	if !s.awaitsMerge() {
		return true, nil
	}
	canLand, err := e.mergeCanLand(ctx, tx, runs, s.issue, *root)
	return !canLand, err
}

func (e *Engine) uncountedRunOpen(ctx context.Context, tx pgx.Tx, runs *factRuns, s TaskScope, read issueReader) (runAt, bool, error) {
	issue := s.issue
	step, ok := standingStep(s)
	if !ok {
		return runAt{}, false, nil
	}
	run := runAt{issue: issue.Key, generation: issue.Generation, place: step.place}
	over, err := e.runOver(ctx, tx, runs, run, &issue, s.plan, read)
	if err != nil || over {
		return run, false, err
	}
	operator, err := record.OperatorHoldsTree(ctx, e.store, tx, issue)
	if err != nil || operator {
		return run, false, err
	}
	started, err := e.generationStarted(ctx, tx, issue, read)
	return run, started, err
}

func (e *Engine) generationStarted(ctx context.Context, tx pgx.Tx, issue record.Issue, read issueReader) (bool, error) {
	root := &issue
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		var err error
		if root, err = read(issue.Tree); err != nil || root == nil {
			return true, err
		}
	}
	lifecycle, gate, err := record.RootFacts(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil {
		return false, err
	}
	slots, err := e.store.Slots(ctx, tx)
	if err != nil {
		return false, err
	}
	holds := slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == root.Key })
	return !record.AwaitsPromotion(*root, lifecycle, gate, holds), nil
}

func (e *Engine) mergeCanLand(ctx context.Context, tx pgx.Tx, runs *factRuns, member, root record.Issue) (bool, error) {
	if record.Lingering(root, e.now()) && !runs.closed[root.Tree] {
		return true, nil
	}
	toLand, err := e.mergeToLand(ctx, tx, member)
	if err != nil || toLand {
		return toLand, err
	}
	handover, err := e.store.Handover(ctx, tx, member.Key)
	if err != nil {
		return false, err
	}
	return handover != nil && handover.Tree == root.Tree && handover.Generation == root.Generation, nil
}

func phaseAt(w Walk, place record.StepPlace) (phase.Phase, bool) {
	at := func(stands record.TaskPlace, p phase.Phase) bool {
		s, ok := placeOnWalk(w, placeNamed(stands, p))
		return ok && s.place == place
	}
	for i, p := range w.Line {
		if at(placeAt(w.Line, i), p) {
			return p, true
		}
	}
	if retro, ok := w.PlaceOf(phase.Retro); ok && w.RetroBesideMerge && at(retro, phase.Retro) {
		return phase.Retro, true
	}
	return "", false
}
