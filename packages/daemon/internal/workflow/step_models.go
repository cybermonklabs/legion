package workflow

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type FactReads map[record.LaunchKey]record.LaunchRead

type FactPendingFinals map[record.LaunchKey]bool

type TotalsWindow struct {
	Read  func([]claim.Token) (FactReads, FactPendingFinals)
	Close func()
	Err   func() error
}

type endReadKey struct {
	run    record.StepRef
	launch record.LaunchKey
}

type appliedFact struct {
	fact    intake.Fact
	reads   FactReads
	pending FactPendingFinals
	ends    map[endReadKey]*record.LaunchRead
	window  TotalsWindow
}

func (w TotalsWindow) canRead() bool {
	return w.Read != nil && (w.Err == nil || w.Err() == nil)
}

type appliedFactKey struct{}

func withAppliedFact(ctx context.Context, fact intake.Fact, reads FactReads, pending FactPendingFinals) context.Context {
	return context.WithValue(ctx, appliedFactKey{}, appliedFact{fact: fact, reads: reads, pending: pending})
}

func appliedFactOf(ctx context.Context) (appliedFact, bool) {
	applied, ok := ctx.Value(appliedFactKey{}).(appliedFact)
	return applied, ok
}

var _ intake.Reader = (*Engine)(nil)

func (e *Engine) ReadFact(ctx context.Context, _ store.TxPool, fact intake.Fact) context.Context {
	return withAppliedFact(ctx, fact, nil, nil)
}

func (e *Engine) ReadPreflight(ctx context.Context, pool store.TxPool, fact intake.Fact) context.Context {
	switch fact.(type) {
	case intake.ClaimLaunched, intake.DispatchResultChanged, intake.DispatchCheckState:
		return withAppliedFact(ctx, fact, FactReads{}, nil)
	}
	if e.cfg.OpenTotals == nil {
		return withAppliedFact(ctx, fact, FactReads{}, nil)
	}
	agents, err := store.ReadOnly(ctx, pool, "read the agents of the steps a fact can start or end", func(ctx context.Context, tx pgx.Tx) ([]claim.Token, error) {
		issues, err := e.factIssues(ctx, tx, fact)
		if err != nil {
			return nil, err
		}
		var agents []claim.Token
		for _, issue := range issues {
			agents, err = e.addIssueAgents(ctx, tx, agents, issue)
			if err != nil {
				return nil, err
			}
		}
		return agents, nil
	})
	if err != nil {
		e.log.Warn("workflow: a fact reads no agent's calls, since the read of its issue's agents failed", "error", err)
	}
	if len(agents) == 0 {
		return withAppliedFact(ctx, fact, FactReads{}, nil)
	}
	window := e.cfg.OpenTotals(ctx)
	defer window.Close()
	reads, pending := window.sample(agents)
	return withAppliedFact(ctx, fact, reads, pending)
}

func (w TotalsWindow) sample(agents []claim.Token) (FactReads, FactPendingFinals) {
	reads, pending := w.Read(agents)
	if reads == nil {
		reads = FactReads{}
	}
	return reads, pending
}

func (e *Engine) addIssueAgents(ctx context.Context, tx pgx.Tx, agents []claim.Token, issue string) ([]claim.Token, error) {
	claims, err := e.store.StepAgentClaims(ctx, tx, issue)
	if err != nil {
		return agents, err
	}
	for _, c := range claims {
		if !slices.Contains(agents, c) {
			agents = append(agents, c)
		}
	}
	return agents, nil
}

func (e *Engine) factIssues(ctx context.Context, tx pgx.Tx, fact intake.Fact) ([]string, error) {
	if issue, ok := intake.IssueOf(fact); ok {
		return []string{issue}, nil
	}
	if push, ok := fact.(intake.Push); ok {
		prs, err := e.pullRequestRowsOnBranch(ctx, tx, push.Repo, push.Branch)
		if err != nil {
			return nil, err
		}
		var issues []string
		for _, pr := range prs {
			if !slices.Contains(issues, pr.Issue) {
				issues = append(issues, pr.Issue)
			}
		}
		return issues, nil
	}
	if repo, number, ok := pullRequestOf(fact); ok {
		pr, err := e.pullRequestRow(ctx, tx, repo, number)
		if err != nil || pr == nil {
			return nil, err
		}
		return []string{pr.Issue}, nil
	}
	return nil, nil
}

func pullRequestOf(fact intake.Fact) (string, int, bool) {
	switch fact := fact.(type) {
	case intake.PullRequestReview:
		return fact.Repo, fact.Number, true
	case intake.PullRequestChecks:
		return fact.Repo, fact.Number, true
	case intake.PullRequestMergeability:
		return fact.Repo, fact.Number, true
	case intake.PullRequestMerged:
		return fact.Repo, fact.Number, true
	case intake.PullRequestClosed:
		return fact.Repo, fact.Number, true
	case intake.PullRequestDequeued:
		return fact.Repo, fact.Number, true
	case intake.PullRequestSynchronized:
		return fact.Repo, fact.Number, true
	case intake.PullRequestOpened:
		return fact.Repo, fact.Number, true
	case intake.PullRequestMergeStateUnread:
		return fact.Repo, fact.Number, true
	case intake.PullRequestDraft:
		return fact.Repo, fact.Number, true
	}
	return "", 0, false
}

func (e *Engine) requestTotals(ctx context.Context, agent claim.Token) {
	applied, _ := appliedFactOf(ctx)
	if _, launched := applied.fact.(intake.ClaimLaunched); launched || applied.reads != nil {
		return
	}
	runs, _ := factRunsOf(ctx)
	if runs == nil || slices.Contains(runs.totalsAgents, agent) {
		return
	}
	runs.totalsAgents = append(runs.totalsAgents, agent)
}

func (e *Engine) ReadFromSettlement(ctx context.Context) intake.SettlementRead {
	runs, _ := factRunsOf(ctx)
	applied, _ := appliedFactOf(ctx)
	if runs == nil {
		return nil
	}
	if len(runs.endReads) != 0 && applied.window.canRead() {
		return func(ctx context.Context, _ store.TxPool) (context.Context, func()) {
			return context.WithValue(ctx, appliedFactKey{}, applied.refreshEnds(runs.endReads)), nil
		}
	}
	if len(runs.totalsAgents) == 0 || applied.reads != nil {
		return nil
	}
	return func(ctx context.Context, pool store.TxPool) (context.Context, func()) {
		agents := runs.totalsAgents
		if len(runs.lingered) != 0 {
			agents = e.closingTreeAgents(ctx, pool, agents, runs.lingered)
		}
		applied.window = e.cfg.OpenTotals(ctx)
		applied.reads, applied.pending = applied.window.sample(agents)
		applied = applied.bindEnds(runs.endReads, applied.reads)
		return context.WithValue(ctx, appliedFactKey{}, applied), applied.window.Close
	}
}

func (applied appliedFact) refreshEnds(requested map[endReadKey]uint64) appliedFact {
	var agents []claim.Token
	for key := range requested {
		if !slices.Contains(agents, key.launch.Claim) {
			agents = append(agents, key.launch.Claim)
		}
	}
	slices.Sort(agents)
	reads, pending := applied.window.sample(agents)
	applied = applied.bindEnds(requested, reads)
	if len(pending) != 0 {
		applied.pending = maps.Clone(applied.pending)
		if applied.pending == nil {
			applied.pending = FactPendingFinals{}
		}
		maps.Copy(applied.pending, pending)
	}
	return applied
}

func (applied appliedFact) bindEnds(requested map[endReadKey]uint64, reads FactReads) appliedFact {
	if len(requested) == 0 {
		return applied
	}
	applied.ends = maps.Clone(applied.ends)
	if applied.ends == nil {
		applied.ends = make(map[endReadKey]*record.LaunchRead, len(requested))
	}
	byWorker := make(map[claim.Token][]endReadKey, len(requested))
	for key := range requested {
		applied.ends[key] = nil
		byWorker[key.launch.Claim] = append(byWorker[key.launch.Claim], key)
	}
	for launch, read := range reads {
		for _, key := range byWorker[launch.Claim] {
			if launch.Generation < key.launch.Generation || launch == key.launch && read.Totals.Read < requested[key] {
				continue
			}
			applied.ends[endReadKey{run: key.run, launch: launch}] = &read
		}
	}
	return applied
}

func (e *Engine) closingTreeAgents(ctx context.Context, pool store.TxPool, agents []claim.Token, trees map[string]bool) []claim.Token {
	candidates, err := store.ReadOnly(ctx, pool, "read candidate step agents in closing trees", func(ctx context.Context, tx pgx.Tx) ([]claim.Token, error) {
		var candidates []claim.Token
		for tree := range trees {
			members, err := e.store.TreeIssues(ctx, tx, tree)
			if err != nil {
				return nil, err
			}
			for _, member := range members {
				candidates, err = e.addIssueAgents(ctx, tx, candidates, member.Key)
				if err != nil {
					return nil, err
				}
			}
		}
		return candidates, nil
	})
	if err != nil {
		e.log.Warn("workflow: could not read candidate step agents in closing trees", "error", err)
	}
	for _, agent := range candidates {
		if !slices.Contains(agents, agent) {
			agents = append(agents, agent)
		}
	}
	return agents
}

func factReads(ctx context.Context) FactReads {
	applied, _ := appliedFactOf(ctx)
	return applied.reads
}

func factPending(ctx context.Context) FactPendingFinals {
	applied, _ := appliedFactOf(ctx)
	return applied.pending
}

func (reads FactReads) usedRead(key record.LaunchKey, launch *record.Launch) *record.LaunchRead {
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
	if agent == "" || e.cfg.OpenTotals == nil {
		return nil
	}
	launches, err := e.store.AgentLaunchNow(ctx, tx, agent)
	if err != nil {
		return err
	}
	key := record.LaunchKey{Claim: agent, Generation: launches.Generation}
	var used *record.LaunchRead
	if launches.Live {
		e.requestTotals(ctx, agent)
		used = factReads(ctx).usedRead(key, launches.At(key.Generation))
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

func stepSpans(agent claim.Token, began record.StartTotals, now record.AgentLaunches, starting bool,
	readEnd func(record.LaunchKey, *record.Launch) *record.LaunchRead, pending FactPendingFinals,
) (spans []launchSpan, used []spanRead, awaits []record.AwaitedEnd) {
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
		if liveNow {
			end = readEnd(key, launch)
		}
		if end == nil && launch != nil && launch.Final != nil {
			end, final = launch.Final, true
		}
		if end == nil && !liveNow {
			end = readEnd(key, launch)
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

func (e *Engine) endReads(ctx context.Context, run record.Run, now record.AgentLaunches) func(record.LaunchKey, *record.Launch) *record.LaunchRead {
	applied, _ := appliedFactOf(ctx)
	began := *run.StartTotals
	if applied.reads != nil && applied.window.Read == nil {
		return func(key record.LaunchKey, launch *record.Launch) *record.LaunchRead {
			read, ok := applied.reads[key]
			if !ok || began.Live && began.Read != nil && key.Generation == began.Generation && read.Totals.Read < began.Read.Totals.Read {
				return nil
			}
			return applied.reads.usedRead(key, launch)
		}
	}

	if applied.reads == nil {
		e.requestTotals(ctx, run.Claim)
	}
	launch := record.LaunchKey{Claim: run.Claim, Generation: now.Generation}
	key := endReadKey{run: run.Ref, launch: launch}
	if _, sampled := applied.ends[key]; !sampled && now.Live && (applied.reads == nil || applied.window.canRead()) {
		held := now.At(now.Generation)
		if runs, _ := factRunsOf(ctx); runs != nil && (held == nil || held.Final == nil) {
			if runs.endReads == nil {
				runs.endReads = map[endReadKey]uint64{}
			}
			var baseline uint64
			if began.Live && began.Generation == now.Generation && began.Read != nil {
				baseline = began.Read.Totals.Read
			}
			runs.endReads[key] = baseline
		}
	}
	return func(launch record.LaunchKey, _ *record.Launch) *record.LaunchRead {
		return applied.ends[endReadKey{run: run.Ref, launch: launch}]
	}
}

func (e *Engine) countedRunClaim(run record.Run) claim.Token {
	if e.cfg.OpenTotals == nil || run.StartTotals == nil {
		return ""
	}
	return run.Claim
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
	if e.cfg.OpenTotals == nil {
		return nil
	}
	readEnd := factReads(ctx).usedRead
	if before == 0 {
		readEnd = e.endReads(ctx, run, now)
	}
	pending := factPending(ctx)
	var unconfirmed record.LaunchKey
	if now.Live && e.cfg.FinalSeen != nil {
		key := record.LaunchKey{Claim: agent, Generation: now.Generation}
		if !pending[key] {
			if !e.cfg.FinalSeen(key) {
				unconfirmed = key
			}
			refreshed := make(FactPendingFinals, len(pending)+1)
			maps.Copy(refreshed, pending)
			refreshed[key] = true
			pending = refreshed
		}
	}
	spans, used, awaits := stepSpans(agent, *run.StartTotals, now, starting, readEnd, pending)
	setModel, answers, _ := countStep(spans)
	if setModel != "" {
		write.SetModel = &setModel
	}
	write.Answers = answers
	if count, ok := lateCountOf(run.Ref.Issue(), *write, spans, awaits); ok {
		ended := endedBy(ctx, agent)
		count.Project = e.cfg.Project
		count.StartedAt = run.StartedAt
		count.EndedBy = ended
		if unconfirmed.Claim != "" && slices.ContainsFunc(count.Awaits, func(end record.AwaitedEnd) bool {
			return end.Generation == unconfirmed.Generation
		}) {
			pg.BeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
				if !e.cfg.FinalSeen(unconfirmed) {
					return nil
				}
				return e.keepStepLateCount(ctx, tx, count)
			})
		} else if err := e.keepStepLateCount(ctx, tx, count); err != nil {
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

func (e *Engine) keepStepLateCount(ctx context.Context, tx pgx.Tx, count record.LateCount) error {
	if err := e.dropStaleLateCounts(ctx, tx); err != nil {
		return err
	}
	return e.store.KeepLateCount(ctx, tx, count)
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
