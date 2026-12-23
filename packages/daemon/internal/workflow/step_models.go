package workflow

import (
	"cmp"
	"context"
	"log/slog"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// FactReads is each read of a launch's totals that a fact made before its transaction and that
// gave totals, by launch (Config.ReadTotals).
type FactReads map[record.LaunchKey]record.LaunchRead

// FactPendingFinals is the set of live launches whose final totals a fact's read is sure are on
// the way: ones whose read the shim refused because the harness exited (finalsFollow), or whose
// connection was gone or closed and the stream's pump has taken every frame (readTotals). A step's
// end awaits such a launch's final totals when it is still live with no read and no final kept yet,
// so its late final is counted (stepSpans, Engine.CountLateFinal). A live launch the read failed to
// reach for any other reason is not in it, so the end does not await it: its final totals, when
// they come at all, would hold calls the launch made after the step's end.
type FactPendingFinals map[record.LaunchKey]bool

type appliedFact struct {
	fact    intake.Fact
	reads   FactReads
	pending FactPendingFinals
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

// ReadFact reads, before fact's transaction, the totals of each live launch of the agents whose
// steps fact can start or end (intake.Reader), and waits for the writes of their final totals that
// a step's end reads (Config.ReadTotals). It answers ctx carrying fact and those reads.
//
// The agents are the claims of the issue fact names, and the architects of its tree
// (record.Store.StepAgentClaims). A fact of a pull request or a branch names the issue of its
// pull request. A fact that names no issue reads nothing. The issue and its agents are read in one
// read-only transaction on pool. That transaction ends before the totals are read, so a read that
// waits holds no connection. Without Config.ReadTotals nothing is read.
//
// A change of what Dispatch computes for an issue's checks (intake.DispatchResultChanged) reads
// nothing, not even its issue's agents. Its handler (resultChanged) starts and ends no step: it
// asks for a read of the checks, opens one more look of a production check, or tells the
// controller of a fail. Only a step's start and its end use a read (keepStartTotals, writeCounts).
// The read of the checks it asks for applies later as a fact of its own (intake.CloseChecksRead),
// which reads the totals as every other fact does. So an agent that answers no read does not hold
// such a change for the read's bound, nor the facts the Dispatch consumer delivers behind it. A
// check's state (intake.DispatchCheckState) reads nothing either: its handler (checkState) holds
// the state and starts and ends no step.
func (e *Engine) ReadFact(ctx context.Context, pool store.TxPool, fact intake.Fact) context.Context {
	switch fact.(type) {
	case intake.ClaimLaunched, intake.DispatchResultChanged, intake.DispatchCheckState:
		return withAppliedFact(ctx, fact, nil, nil)
	}
	var reads FactReads
	var pending FactPendingFinals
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
			return all, nil
		})
		switch {
		case err != nil:
			e.log.Warn("workflow: a fact reads no agent's calls, since the read of its issue's agents failed", "error", err)
		case len(agents) > 0:
			reads, pending = e.cfg.ReadTotals(ctx, agents)
		}
	}
	return withAppliedFact(ctx, fact, reads, pending)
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

func factReads(ctx context.Context) FactReads {
	applied, _ := appliedFactOf(ctx)
	return applied.reads
}

func factPending(ctx context.Context) FactPendingFinals {
	applied, _ := appliedFactOf(ctx)
	return applied.pending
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

func stepSpans(agent claim.Token, began record.StartTotals, now record.AgentLaunches, starting bool, reads FactReads, pending FactPendingFinals) (spans []launchSpan, used []spanRead, awaits []record.AwaitedEnd) {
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
			end = usedRead(reads, key, launch)
		}
		if end == nil && launch != nil && launch.Final != nil {
			end, final = launch.Final, true
		}
		if end == nil && !liveNow {
			end = usedRead(reads, key, launch)
		}
		if end != nil {
			span.end = &end.Totals
			used = append(used, spanRead{key: key, read: *end, final: final})
		} else if (!liveNow && !(starting && generation == now.Generation)) || (liveNow && pending[key]) {
			awaits = append(awaits, record.AwaitedEnd{Span: len(spans), Generation: generation})
		}
		known := []*shimwire.Totals{span.end, span.start}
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
	spans, used, awaits := stepSpans(agent, *run.StartTotals, now, starting, factReads(ctx), factPending(ctx))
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
	return ok && (held.State == supervise.StateLaunching || held.State == supervise.StateLaunchUncertain), nil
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
	if counts == nil {
		counts = []shimwire.ModelCount{}
	}
	args := []any{"step", read.step, "issue", read.issue, "task", read.place.Task, "kind", read.place.Kind, "place", read.place.Place,
		"startedAt", read.startedAt.Format(time.RFC3339Nano), "side", read.side,
		"claim", string(read.key.Claim), "generation", read.key.Generation, "read", read.read.Totals.Read, "final", read.final,
		"setModel", read.read.Totals.SetModel, slog.Any("counts", counts), "outsideForm", read.read.Totals.OutsideForm,
		"overflowed", read.read.Totals.Overflowed, "readAt", read.read.At}
	if read.side == "end" {
		args = append(args, "endedBy", read.endedBy)
	}
	e.logOnCommit(ctx, usedReadLine, args...)
}
