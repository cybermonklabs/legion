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
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type FactReads map[record.LaunchKey]record.LaunchRead

type FactPendingFinals map[record.LaunchKey]bool

type FactSkippedReads map[record.LaunchKey]bool

type appliedFact struct {
	fact    intake.Fact
	reads   FactReads
	pending FactPendingFinals
	skipped FactSkippedReads
}

type appliedFactKey struct{}

func withAppliedFact(ctx context.Context, fact intake.Fact, reads FactReads, pending FactPendingFinals, skipped FactSkippedReads) context.Context {
	return context.WithValue(ctx, appliedFactKey{}, appliedFact{fact: fact, reads: reads, pending: pending, skipped: skipped})
}

func appliedFactOf(ctx context.Context) (appliedFact, bool) {
	applied, ok := ctx.Value(appliedFactKey{}).(appliedFact)
	return applied, ok
}

var _ intake.Reader = (*Engine)(nil)

func (e *Engine) ReadFact(ctx context.Context, pool store.TxPool, fact intake.Fact) context.Context {
	switch fact.(type) {
	case intake.ChildArchitectStopped, intake.ClaimLaunched, intake.DispatchCheckState:
		return withAppliedFact(ctx, fact, nil, nil, nil)
	}
	var reads FactReads
	var pending FactPendingFinals
	var skipped FactSkippedReads
	if e.cfg.ReadTotals != nil {
		agents, err := store.ReadOnly(ctx, pool, "read the agents of the steps a fact can start or end", func(ctx context.Context, tx pgx.Tx) ([]claim.Token, error) {
			issues, err := e.factIssues(ctx, tx, fact)
			if err != nil || len(issues) == 0 {
				return nil, err
			}
			var all []claim.Token
			for _, issue := range issues {
				claims, err := e.store.StepAgentClaims(ctx, tx, issue)
				if err != nil {
					return nil, err
				}
				for _, c := range claims {
					if !slices.Contains(all, c) {
						all = append(all, c)
					}
				}
			}
			return withoutTaskWorkers(ctx, tx, all)
		})
		switch {
		case err != nil:
			e.log.Warn("workflow: a fact reads no agent's calls, since the read of its issue's agents failed", "error", err)
		case len(agents) > 0:
			reads, pending, skipped = e.cfg.ReadTotals(ctx, agents, false)
		}
	}
	return withAppliedFact(ctx, fact, reads, pending, skipped)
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

func (e *Engine) factIssues(ctx context.Context, tx pgx.Tx, fact intake.Fact) ([]string, error) {
	if issue, ok := intake.IssueOf(fact); ok {
		return []string{issue}, nil
	}
	return nil, nil
}

func factReads(ctx context.Context) FactReads {
	applied, _ := appliedFactOf(ctx)
	return applied.reads
}

func factPending(ctx context.Context) FactPendingFinals {
	applied, _ := appliedFactOf(ctx)
	return applied.pending
}

func factSkipped(ctx context.Context) FactSkippedReads {
	applied, _ := appliedFactOf(ctx)
	return applied.skipped
}

func (e *Engine) readNeeded(ctx context.Context, keys []record.LaunchKey) context.Context {
	applied, _ := appliedFactOf(ctx)
	var agents []claim.Token
	for _, key := range keys {
		if !slices.Contains(agents, key.Claim) {
			agents = append(agents, key.Claim)
		}
	}
	reads, pending, _ := e.cfg.ReadTotals(ctx, agents, true)
	merged := appliedFact{fact: applied.fact, reads: FactReads{}, pending: FactPendingFinals{}, skipped: FactSkippedReads{}}
	maps.Copy(merged.reads, applied.reads)
	maps.Copy(merged.reads, reads)
	maps.Copy(merged.pending, applied.pending)
	maps.Copy(merged.pending, pending)
	for key := range applied.skipped {
		if !slices.Contains(keys, key) {
			merged.skipped[key] = true
		}
	}
	return context.WithValue(ctx, appliedFactKey{}, merged)
}

func usedRead(reads FactReads, key record.LaunchKey, launch *record.Launch) *record.LaunchRead {
	read, ok := reads[key]
	if !ok {
		return nil
	}
	if launch != nil && launch.Newest != nil && launch.Newest.Totals.Read > read.Totals.Read {
		newest := *launch.Newest
		return &newest
	}
	return &read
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
	key := record.LaunchKey{Claim: agent, Generation: launches.Generation}
	var used *record.LaunchRead
	if launches.Live {
		if factSkipped(ctx)[key] {
			return intake.NeedReads([]record.LaunchKey{key}, e.readNeeded)
		}
		used = usedRead(factReads(ctx), key, launches.At(key.Generation))
	}
	if err := e.store.KeepStartTotals(ctx, tx, ref, launches.StartTotals(used)); err != nil {
		return err
	}
	if used == nil {
		return nil
	}
	if err := e.store.KeepRead(ctx, tx, key, *used); err != nil {
		return err
	}
	e.logUsedRead(ctx, stepRead{step: start.ID, issue: ref.Issue(), place: ref.Place(), startedAt: *start.StartedAt, side: "start", key: key, read: *used})
	return nil
}

type launchSpan struct {
	setModel   string
	start, end *shimwire.Totals
}

type spanRead struct {
	key   record.LaunchKey
	read  record.LaunchRead
	final bool
}

func spanGenerations(began record.StartTotals, now record.AgentLaunches, starting bool) []uint64 {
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
	return generations
}

func stepSpans(agent claim.Token, began record.StartTotals, now record.AgentLaunches, starting bool, reads FactReads, pending FactPendingFinals) (spans []launchSpan, used []spanRead, awaits []record.AwaitedEnd) {
	for _, generation := range spanGenerations(began, now, starting) {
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
		if liveNow {
			end = usedRead(reads, key, launch)
		}
		if end == nil && launch != nil && launch.Final != nil {
			end, final = launch.Final, true
		}
		if end == nil && !liveNow {
			end = usedRead(reads, key, launch)
		}
		var endTotals *shimwire.Totals
		if end != nil {
			endTotals = &end.Totals
			used = append(used, spanRead{key: key, read: *end, final: final})
		}
		if endTotals != nil && (final || generation >= now.Generation) {
			span.end = endTotals
		} else if (!liveNow && !(starting && generation == now.Generation)) || (liveNow && pending[key]) {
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

func neededReads(agent claim.Token, began record.StartTotals, now record.AgentLaunches, starting bool, skipped FactSkippedReads) []record.LaunchKey {
	if len(skipped) == 0 {
		return nil
	}
	var needed []record.LaunchKey
	for _, generation := range spanGenerations(began, now, starting) {
		key := record.LaunchKey{Claim: agent, Generation: generation}
		launch := now.At(generation)
		if skipped[key] && ((now.Live && generation == now.Generation) || launch == nil || launch.Final == nil) {
			needed = append(needed, key)
		}
	}
	return needed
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
		return span.end != nil && span.end.Unavailable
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
	if profile := runProfile(*run.StartTotals, now); profile != "" {
		write.Profile = &profile
	}
	if e.cfg.ReadTotals == nil {
		return nil
	}
	if needed := neededReads(agent, *run.StartTotals, now, starting, factSkipped(ctx)); len(needed) > 0 {
		return intake.NeedReads(needed, e.readNeeded)
	}
	pending := factPending(ctx)
	if now.Live && e.cfg.FinalWriteStarted != nil {
		key := record.LaunchKey{Claim: agent, Generation: now.Generation}
		if !pending[key] && e.cfg.FinalWriteStarted(key) {
			refreshed := make(FactPendingFinals, len(pending)+1)
			maps.Copy(refreshed, pending)
			refreshed[key] = true
			pending = refreshed
		}
	}
	spans, used, awaits := stepSpans(agent, *run.StartTotals, now, starting, factReads(ctx), pending)
	setModel, answers, _ := countStep(spans)
	if setModel != "" {
		write.SetModel = &setModel
	}
	write.Answers = answers
	if count, ok := lateCountOf(run.Ref.Issue(), *write, spans, awaits); ok {
		if err := e.dropStaleLateCounts(ctx, tx); err != nil {
			return err
		}
		count.Project = e.cfg.Project
		count.StartedAt = run.StartedAt
		count.EndedBy = endedBy(ctx, agent)
		if err := e.store.KeepLateCount(ctx, tx, count); err != nil {
			return err
		}
	}
	ended := endedBy(ctx, agent)
	for _, read := range used {
		if !read.final {
			if err := e.store.KeepRead(ctx, tx, read.key, read.read); err != nil {
				return err
			}
		}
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
