package workflow

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/steprecord"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

type FactReads map[record.LaunchKey]record.LaunchRead

type FactPendingFinals map[record.LaunchKey]bool

type FactAgents func(context.Context) ([]claim.Token, error)

// FactTotals gives an event observations at Boundary and lets it register for
// later observations. A nil observation asks it to check for that launch's
// final totals when they are kept.
type FactTotals struct {
	Boundary      time.Time
	Snapshot      func() (FactReads, FactPendingFinals)
	ReadingLaunch func(claim.Token) uint64
	AfterRead     func(record.LaunchKey, func(context.Context, *record.LaunchRead))
}

type appliedFact struct {
	fact     intake.Fact
	pool     store.TxPool
	totals   *FactTotals
	boundary time.Time
}

type appliedFactKey struct{}

func withAppliedFact(ctx context.Context, fact intake.Fact, pool store.TxPool, totals *FactTotals, boundary time.Time) context.Context {
	return context.WithValue(ctx, appliedFactKey{}, appliedFact{fact: fact, pool: pool, totals: totals, boundary: boundary})
}

func appliedFactOf(ctx context.Context) (appliedFact, bool) {
	applied, ok := ctx.Value(appliedFactKey{}).(appliedFact)
	return applied, ok
}

var _ intake.Reader = (*Engine)(nil)

func (e *Engine) ReadFact(ctx context.Context, pool store.TxPool, fact intake.Fact) context.Context {
	boundary := e.now()
	switch fact.(type) {
	case intake.ChildArchitectStopped, intake.ClaimLaunched, intake.DispatchCheckState:
		return withAppliedFact(ctx, fact, pool, nil, boundary)
	}
	issue, named := intake.IssueOf(fact)
	if !named || e.cfg.ReadTotals == nil {
		return withAppliedFact(ctx, fact, pool, nil, boundary)
	}
	sample := e.cfg.ReadTotals(issue, func(ctx context.Context) ([]claim.Token, error) {
		return store.ReadOnly(ctx, pool, "read the agents of the steps a fact can start or end", func(ctx context.Context, tx pgx.Tx) ([]claim.Token, error) {
			agents, err := e.store.StepAgentClaims(ctx, tx, issue)
			if err != nil {
				return nil, err
			}
			return withoutTaskWorkers(ctx, tx, agents)
		})
	})
	if sample != nil && !sample.Boundary.IsZero() {
		boundary = sample.Boundary
	}
	return withAppliedFact(ctx, fact, pool, sample, boundary)
}

// withoutTaskWorkers drops the workers whose model the task launch record carries: a claim that
// holds a task launch and no open step run. The supervisor records such a worker's model on its
// launch from the worker's own answer (supervise.TaskModelAnswer), so no fact waits on its shim.
func withoutTaskWorkers(ctx context.Context, tx pgx.Tx, agents []claim.Token) ([]claim.Token, error) {
	if len(agents) == 0 {
		return agents, nil
	}
	names := make([]string, len(agents))
	for i, agent := range agents {
		names[i] = string(agent)
	}
	rows, err := tx.Query(ctx, `select distinct l.claim_token from task_agent_launches l
		where l.claim_token = any($1::text[])
		  and not exists (select 1 from step_starts s where s.claim = l.claim_token and s.run = 'open')`, names)
	if err != nil {
		return nil, err
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(agents, func(agent claim.Token) bool { return slices.Contains(held, string(agent)) }), nil
}

func factTotals(ctx context.Context) (FactReads, FactPendingFinals) {
	applied, _ := appliedFactOf(ctx)
	if applied.totals == nil || applied.totals.Snapshot == nil {
		return nil, nil
	}
	return applied.totals.Snapshot()
}

func (e *Engine) afterModelRead(ctx context.Context, ref record.StepRef, id string, key record.LaunchKey,
	save func(context.Context, pgx.Tx, *record.LaunchRead) (bool, error),
) {
	applied, _ := appliedFactOf(ctx)
	if applied.totals == nil || applied.totals.AfterRead == nil {
		return
	}
	pg.OnCommit(ctx, func() {
		applied.totals.AfterRead(key, func(ctx context.Context, sample *record.LaunchRead) {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			scope := treelock.ForIssues(ref.Issue())
			var settle bool
			err := store.TransactScoped(ctx, applied.pool, "keep a step's model observation", scope, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				settle, err = save(ctx, tx, sample)
				return err
			})
			if err != nil {
				e.log.Warn("workflow: a step's model observation was not kept", "claim", key.Claim, "generation", key.Generation, "error", err)
				return
			}
			if settle {
				err = store.TransactScoped(ctx, applied.pool, "count a step's kept model observations", scope, func(ctx context.Context, tx pgx.Tx) error {
					count, found, err := e.store.LateCountOfRun(ctx, tx, e.cfg.Project, ref, id, key.Claim)
					if err != nil || !found {
						return err
					}
					return e.SettleLateCount(ctx, tx, count)
				})
				if err != nil {
					e.log.Warn("workflow: a step's kept observations could not be counted", "step", id, "error", err)
				}
			}
		})
	})
}

func usedRead(reads FactReads, key record.LaunchKey) *record.LaunchRead {
	read, ok := reads[key]
	if !ok {
		return nil
	}
	return &read
}

func sampledLaunchAt(reads FactReads, agent claim.Token, boundary time.Time) uint64 {
	var generation uint64
	for key, read := range reads {
		if key.Claim == agent && !read.StableSince.IsZero() &&
			!boundary.Before(read.StableSince) && !boundary.After(read.At) {
			generation = max(generation, key.Generation)
		}
	}
	return generation
}

func (e *Engine) keepStartTotals(ctx context.Context, tx pgx.Tx, ref record.StepRef, start *record.StepRecord) error {
	agent := claim.Token(start.Agent)
	if agent == "" || e.cfg.ReadTotals == nil {
		return nil
	}
	launches, err := e.store.AgentLaunchNow(ctx, tx, agent)
	if err != nil {
		return err
	}
	applied, _ := appliedFactOf(ctx)
	if launches.Live && applied.totals != nil {
		prior, err := e.store.LatestModelEndBoundary(ctx, tx, ref.Issue(), agent)
		if err != nil {
			return err
		}
		if applied.boundary.Before(prior) {
			return e.store.KeepStartTotals(ctx, tx, ref, launches.StartTotals(nil))
		}
	}
	key := record.LaunchKey{Claim: agent, Generation: launches.Generation}
	var used *record.LaunchRead
	var pending FactPendingFinals
	if launches.Live {
		var reads FactReads
		reads, pending = factTotals(ctx)
		used = usedRead(reads, key)
	}
	began := launches.StartTotals(used)
	if used == nil && began.Live && !pending[key] && applied.totals != nil && applied.totals.AfterRead != nil {
		if err := e.store.KeepPendingStartTotals(ctx, tx, ref, began, applied.boundary); err != nil {
			return err
		}
		log := stepRead{step: start.ID, issue: ref.Issue(), place: ref.Place(), startedAt: *start.StartedAt, side: "start", key: key}
		e.afterModelRead(ctx, ref, log.step, key, func(ctx context.Context, tx pgx.Tx, read *record.LaunchRead) (bool, error) {
			sampled := began
			sampled.Read = read
			kept, err := record.KeepStartRead(ctx, tx, ref, key.Claim, sampled, applied.boundary)
			if err != nil || !kept {
				return false, err
			}
			if read != nil {
				log.read = *read
				e.logUsedRead(ctx, log)
			}
			return e.keepLateStart(ctx, tx, ref, log.step, key, read)
		})
		return nil
	}
	if err := e.store.KeepStartTotals(ctx, tx, ref, began); err != nil {
		return err
	}
	if used == nil {
		return nil
	}
	e.logUsedRead(ctx, stepRead{step: start.ID, issue: ref.Issue(), place: ref.Place(), startedAt: *start.StartedAt, side: "start", key: key, read: *used})
	return nil
}

type launchSpan struct {
	setModel              string
	start, end            *shimwire.Totals
	liveTotalsUnavailable bool
}

type spanRead struct {
	key   record.LaunchKey
	read  record.LaunchRead
	final bool
}

func readFollows(start, end record.LaunchRead) bool {
	return end.Totals.Read > start.Totals.Read ||
		end.Totals.Read == start.Totals.Read && start.At.Equal(end.At) && reflect.DeepEqual(start.Totals, end.Totals)
}

func stepSpans(agent claim.Token, began record.StartTotals, now record.AgentLaunches, starting bool, reads FactReads, pending FactPendingFinals, boundary time.Time) (spans []launchSpan, used []spanRead, awaits []record.AwaitedEnd) {
	var generations []uint64
	if began.Live {
		generations = append(generations, began.Generation)
	}
	for _, launch := range now.Launches {
		if launch.Generation >= began.FromZero && launch.Generation <= now.Generation && !slices.Contains(generations, launch.Generation) {
			generations = append(generations, launch.Generation)
		}
	}
	if (now.Live || starting) && now.Generation >= began.FromZero && !slices.Contains(generations, now.Generation) {
		generations = append(generations, now.Generation)
	}
	for _, generation := range generations {
		key := record.LaunchKey{Claim: agent, Generation: generation}
		launch := now.At(generation)
		var span launchSpan
		if began.Live && generation == began.Generation {
			if began.Read != nil {
				span.start = &began.Read.Totals
			}
		} else {
			span.start = &shimwire.Totals{}
		}
		var end *record.LaunchRead
		final := false
		liveNow := now.Live && generation == now.Generation
		end = usedRead(reads, key)
		if end != nil && began.Live && generation == began.Generation && began.Read != nil && !readFollows(*began.Read, *end) {
			end = nil
		}
		hasFinal := launch != nil && launch.Final != nil
		if (end == nil || !liveNow) && hasFinal && launch.Final.FinalCovers(boundary) {
			end, final = launch.Final, true
		}
		var endTotals *shimwire.Totals
		if end != nil {
			endTotals = &end.Totals
			used = append(used, spanRead{key: key, read: *end, final: final})
		}
		if endTotals != nil && (final || generation >= now.Generation) {
			span.end = endTotals
		} else if !hasFinal && ((!liveNow && !(starting && generation == now.Generation)) || (liveNow && pending[key])) {
			awaits = append(awaits, record.AwaitedEnd{Span: len(spans), Generation: generation})
		}
		known := []*shimwire.Totals{endTotals, span.start}
		if launch != nil && launch.Newest != nil {
			known = append(known, &launch.Newest.Totals)
		}
		if launch != nil && launch.Final != nil {
			known = append(known, &launch.Final.Totals)
		}
		for _, totals := range known {
			if totals != nil && totals.SetModel != "" {
				span.setModel = totals.SetModel
				break
			}
		}
		spans = append(spans, span)
	}
	return spans, used, awaits
}

func runProfile(began record.StartTotals, now record.AgentLaunches) string {
	if first := firstLaunch(began, now); first != nil {
		return first.Profile
	}
	return ""
}

func firstLaunch(began record.StartTotals, now record.AgentLaunches) *record.Launch {
	for i := range now.Launches {
		launch := &now.Launches[i]
		if launch.Generation <= now.Generation &&
			((began.Live && launch.Generation == began.Generation) || launch.Generation >= began.FromZero) {
			return launch
		}
	}
	return nil
}

func switchedAt(began record.StartTotals, now record.AgentLaunches) uint64 {
	first := firstLaunch(began, now)
	if first == nil {
		return 0
	}
	roles := profileRoles(first.Profile)
	for _, launch := range now.Launches {
		if launch.Generation > first.Generation && launch.Generation <= now.Generation && profileRoles(launch.Profile) != roles {
			return launch.Generation
		}
	}
	return 0
}

func (e *Engine) runLaunches(ctx context.Context, tx pgx.Tx, agent claim.Token, began record.StartTotals, before uint64) (record.AgentLaunches, bool, error) {
	now, err := e.store.AgentLaunches(ctx, tx, agent, began.Generation)
	if err != nil {
		return record.AgentLaunches{}, false, err
	}
	if switched := switchedAt(began, now); switched != 0 && (before == 0 || switched < before) {
		before = switched
	}
	if before != 0 {
		now.Generation, now.Live = before-1, false
		now.Launches = slices.DeleteFunc(now.Launches, func(launch record.Launch) bool { return launch.Generation >= before })
		return now, false, nil
	}
	starting, err := e.startingLaunch(ctx, tx, agent, began, now)
	return now, starting, err
}

func (e *Engine) latestProfile(ctx context.Context, tx pgx.Tx, agent claim.Token, before uint64) (string, error) {
	launches, err := e.store.AgentLaunches(ctx, tx, agent, 0)
	if err != nil {
		return "", err
	}
	profile := ""
	for _, launch := range launches.Launches {
		if before == 0 || launch.Generation < before {
			profile = launch.Profile
		}
	}
	return profile, nil
}

func countsUnavailable(spans []launchSpan) bool {
	return slices.ContainsFunc(spans, func(span launchSpan) bool {
		return (span.start != nil && span.start.Unavailable) || (span.end != nil && span.end.Unavailable)
	})
}

func countStep(spans []launchSpan) (string, *[]record.ModelCalls, string) {
	if len(spans) == 0 {
		none := []record.ModelCalls{}
		return "", &none, ""
	}
	setModel := spans[0].setModel
	for _, span := range spans[1:] {
		if span.setModel != setModel {
			setModel = ""
		}
	}
	if !steprecord.AgentTextHolds(setModel) {
		setModel = ""
	}
	if countsUnavailable(spans) {
		return setModel, nil, "model call totals are unavailable"
	}
	sums := map[string]uint64{}
	for _, span := range spans {
		switch {
		case span.start == nil:
			return setModel, nil, "start totals missing"
		case span.end == nil:
			return setModel, nil, "end totals missing"
		case span.end.Overflowed:
			return setModel, nil, "final totals overflowed"
		case span.end.OutsideForm != span.start.OutsideForm:
			return setModel, nil, "outside-form calls changed"
		}
		before := map[string]uint64{}
		for _, count := range span.start.Counts {
			before[count.Model] = count.Calls
		}
		for _, count := range span.end.Counts {
			earlier := before[count.Model]
			if count.Calls < earlier {
				return setModel, nil, "model call counts decreased"
			}
			delete(before, count.Model)
			if count.Calls > earlier {
				sums[count.Model] += count.Calls - earlier
			}
		}
		for _, earlier := range before {
			if earlier > 0 {
				return setModel, nil, "model call counts decreased"
			}
		}
	}
	answers := make([]record.ModelCalls, 0, len(sums))
	for model, calls := range sums {
		answers = append(answers, record.ModelCalls{Model: model, Calls: calls})
	}
	slices.SortFunc(answers, func(a, b record.ModelCalls) int {
		return cmp.Or(cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.Model, b.Model))
	})
	if fault, _ := record.CheckAnswers(answers); fault != steprecord.AnswersHold {
		return setModel, nil, "answer list is invalid"
	}
	return setModel, &answers, ""
}

func (e *Engine) writeCounts(ctx context.Context, tx pgx.Tx, run record.Run, before uint64, write *record.StepRecord) error {
	agent := run.Claim
	if agent == "" {
		return nil
	}
	applied, hadFact := appliedFactOf(ctx)
	boundary := applied.boundary
	if !hadFact {
		boundary = e.now()
	}
	if e.cfg.ReadTotals != nil && run.Mark == record.RunEnded && !boundary.IsZero() {
		if err := e.store.KeepModelEndBoundary(ctx, tx, run.Ref, boundary); err != nil {
			return err
		}
	}
	if run.StartTotals == nil {
		profile, err := e.latestProfile(ctx, tx, agent, before)
		if profile != "" {
			write.Profile = &profile
		}
		return err
	}
	now, starting, err := e.runLaunches(ctx, tx, agent, *run.StartTotals, before)
	if err != nil {
		return err
	}
	reads, pending := factTotals(ctx)
	generation := sampledLaunchAt(reads, agent, boundary)
	sampled := generation != 0
	if !sampled && applied.totals != nil && applied.totals.ReadingLaunch != nil {
		generation = applied.totals.ReadingLaunch(agent)
	}
	provisional := false
	if generation != 0 && generation < now.Generation &&
		(generation >= run.StartTotals.FromZero || run.StartTotals.Live && generation == run.StartTotals.Generation) {
		now.Generation, now.Live, starting = generation, true, false
		provisional = !sampled
		if provisional {
			if launch := now.At(generation); launch != nil {
				launch.Final = nil
			}
			pending = maps.Clone(pending)
			delete(pending, record.LaunchKey{Claim: agent, Generation: generation})
		}
	}
	if profile := runProfile(*run.StartTotals, now); profile != "" {
		write.Profile = &profile
	}
	if e.cfg.ReadTotals == nil {
		return nil
	}
	if !provisional && now.Live && e.cfg.FinalWriteCovers != nil {
		key := record.LaunchKey{Claim: agent, Generation: now.Generation}
		if !pending[key] && e.cfg.FinalWriteCovers(key, boundary) {
			refreshed := make(FactPendingFinals, len(pending)+1)
			maps.Copy(refreshed, pending)
			refreshed[key] = true
			pending = refreshed
		}
	}
	spans, used, awaits := stepSpans(agent, *run.StartTotals, now, starting, reads, pending, boundary)
	setModel, answers, _ := countStep(spans)
	if setModel != "" && !provisional {
		write.SetModel = &setModel
	}
	write.Answers = answers
	ended := endedBy(ctx, agent)
	var startGeneration uint64
	began := run.StartTotals
	if run.AwaitStartRead {
		startGeneration = began.Generation
	}
	var awaitRead *record.AwaitedEnd
	key := record.LaunchKey{Claim: agent, Generation: now.Generation}
	last := slices.IndexFunc(awaits, func(end record.AwaitedEnd) bool { return end.Generation == now.Generation })
	if applied.totals != nil && applied.totals.AfterRead != nil && !pending[key] && (now.Live || last >= 0) &&
		(now.Generation >= began.FromZero || began.Live && now.Generation == began.Generation) {
		if _, sampled := reads[key]; !sampled && spans[len(spans)-1].end == nil {
			awaitRead = &record.AwaitedEnd{Span: len(spans) - 1, Generation: now.Generation, LiveReadOnly: provisional}
			if last >= 0 {
				awaits = slices.Delete(awaits, last, last+1)
			}
		}
	}
	if count, ok := lateCountOf(run.Ref.Issue(), *write, spans, awaits, startGeneration, awaitRead); ok {
		if err := e.dropStaleLateCounts(ctx, tx); err != nil {
			return err
		}
		count.Project, count.StartedAt, count.EndedBy = e.cfg.Project, run.StartedAt, ended
		count.Starts = run.Ref.Starts()
		count.EndBoundary = boundary
		if began.Read != nil {
			count.StartReadAt = began.Read.At
		}
		if startGeneration != 0 && count.Spans[0].End != nil {
			for _, sample := range used {
				if sample.key.Generation == startGeneration && !sample.final {
					count.EndReadAt = &sample.read.At
				}
			}
		}
		if err := e.store.KeepLateCount(ctx, tx, count); err != nil {
			return err
		}
		if awaitRead != nil {
			id := write.ID
			e.afterModelRead(ctx, run.Ref, id, key, func(ctx context.Context, tx pgx.Tx, read *record.LaunchRead) (bool, error) {
				return e.keepLateEnd(ctx, tx, run.Ref, id, key, read)
			})
		}
	}
	for _, read := range used {
		e.logUsedRead(ctx, stepRead{step: write.ID, issue: run.Ref.Issue(), place: run.Ref.Place(), startedAt: run.StartedAt, side: "end",
			key: read.key, read: read.read, final: read.final, endedBy: ended})
	}
	return nil
}

func (e *Engine) startingLaunch(ctx context.Context, tx pgx.Tx, agent claim.Token, began record.StartTotals, now record.AgentLaunches) (bool, error) {
	if now.Live || now.Generation == 0 || now.Generation < began.FromZero || now.At(now.Generation) != nil {
		return false, nil
	}
	claims, err := e.store.RoleClaims(ctx, tx, []claim.Token{agent})
	if err != nil {
		return false, err
	}
	held, ok := claims[agent]
	return ok && held.State == supervise.StateLaunching, nil
}

func endedBy(ctx context.Context, agent claim.Token) string {
	applied, ok := appliedFactOf(ctx)
	if !ok || applied.fact == nil {
		return "settle"
	}
	switch fact := applied.fact.(type) {
	case intake.HandoffComplete:
		if fact.Claim == agent {
			return "agent"
		}
	case intake.SignOff:
		if fact.By == agent {
			return "agent"
		}
	}
	kind := reflect.TypeOf(applied.fact)
	for kind.Kind() == reflect.Pointer {
		kind = kind.Elem()
	}
	return kind.Name()
}

type stepRead struct {
	step      string
	issue     string
	place     record.StepPlace
	startedAt time.Time
	side      string
	key       record.LaunchKey
	read      record.LaunchRead
	final     bool
	endedBy   string
}

const usedReadLine = "workflow: a step used a read of its agent's calls"

func (e *Engine) logUsedRead(ctx context.Context, read stepRead) {
	counts := read.read.Totals.Counts
	if counts == nil && !read.read.Totals.Unavailable {
		counts = []shimwire.ModelCount{}
	}
	args := []any{"step", read.step, "issue", read.issue, "task", read.place.Task, "kind", read.place.Kind, "place", read.place.Place,
		"startedAt", read.startedAt.Format(time.RFC3339Nano), "side", read.side,
		"claim", string(read.key.Claim), "generation", read.key.Generation, "read", read.read.Totals.Read, "final", read.final,
		"setModel", read.read.Totals.SetModel, slog.Any("counts", counts), "outsideForm", read.read.Totals.OutsideForm,
		"overflowed", read.read.Totals.Overflowed, "readAt", read.read.At}
	if read.read.Totals.Unavailable {
		args = append(args, "unavailable", true)
	}
	if read.side == "end" {
		args = append(args, "endedBy", read.endedBy)
	}
	e.logOnCommit(ctx, usedReadLine, args...)
}
