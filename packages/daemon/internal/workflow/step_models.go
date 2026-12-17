package workflow

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A step record names the model its agent's launches were set to. It also names each model that
// answered the agent's own calls during the step, with its count. The agent's shim counts the
// calls of its launch, and the daemon reads those totals before each fact that can start or end a
// step (Config.ReadTotals, Engine.ReadFact). A step's calls are what the shim counted between the
// read its start used and the read its end used. A launch that started during the step counts from
// zero. The final totals of a launch that ended during the step stand in for the read at its end.
// Where any of these is missing, the record says that it does not know its counts.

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

// appliedFact is the fact a transaction applies, the reads of its agents' totals that its read
// made before the transaction (Engine.ReadFact), the launches whose final totals those reads
// marked as on the way, and, for a check state, what that read found of the testing move the
// event can decide, nil where no read ran.
type appliedFact struct {
	fact    intake.Fact
	reads   FactReads
	pending FactPendingFinals
	testing *testingRead
}

// appliedFactKey is the context key of the fact a transaction applies (withAppliedFact).
type appliedFactKey struct{}

// withAppliedFact is ctx carrying applied.
func withAppliedFact(ctx context.Context, applied appliedFact) context.Context {
	return context.WithValue(ctx, appliedFactKey{}, applied)
}

// appliedFactOf is the fact ctx carries, and false in a transaction no fact opened.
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
// such a change for the read's bound, nor the facts the Dispatch consumer delivers behind it.
//
// A check's state (intake.DispatchCheckState) names its issue only where the event can decide the
// testing move (testingReadOf): its handler (checkState) can then end the testing step and start
// the next, and those use the read. What the read found is carried with the reads, so the event's
// transaction ends no step on a read made for another (staleTestingRead).
func (e *Engine) ReadFact(ctx context.Context, pool store.TxPool, fact intake.Fact) context.Context {
	applied := appliedFact{fact: fact}
	switch fact.(type) {
	// An actual start has no agent connection to read yet. Its boundary uses the old launch's
	// final totals and starts the new generation from zero; reading sibling agents adds nothing.
	case intake.ClaimLaunched, intake.DispatchResultChanged:
		return withAppliedFact(ctx, applied)
	}
	if e.cfg.ReadTotals == nil {
		return withAppliedFact(ctx, applied)
	}
	state, isState := fact.(intake.DispatchCheckState)
	var seen testingRead
	agents, err := store.ReadOnly(ctx, pool, "read the agents of the steps a fact can start or end", func(ctx context.Context, tx pgx.Tx) ([]claim.Token, error) {
		var issues []string
		var err error
		if isState {
			if seen, err = e.testingReadOf(ctx, tx, state.Key); len(seen.moves) != 0 {
				issues = []string{state.Key}
			}
		} else {
			issues, err = e.factIssues(ctx, tx, fact)
		}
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
	// The read-only transaction has ended here.
	switch {
	case err != nil:
		e.log.Warn("workflow: a fact reads no agent's calls, since the read of its issue's agents failed", "error", err)
		return withAppliedFact(ctx, applied)
	case len(agents) > 0:
		applied.reads, applied.pending = e.cfg.ReadTotals(ctx, agents)
	}
	if isState {
		applied.testing = &seen
	}
	return withAppliedFact(ctx, applied)
}

// testingRead is every completed testing step a state event of issue can decide, in task order.
// Its transaction must see the same set and the same entry and completion on each step.
type testingRead struct {
	issue string
	moves []testingReadMove
}

type testingReadMove struct {
	generation     uint64
	task           string
	place          int
	entry          int64
	commit, record string
	version        int
	completed      time.Time
}

// same compares the completions as instants: the store may answer with a different location.
func (r testingRead) same(o testingRead) bool {
	if r.issue != o.issue || len(r.moves) != len(o.moves) {
		return false
	}
	for i, move := range r.moves {
		other := o.moves[i]
		if move.generation != other.generation || move.task != other.task || move.place != other.place ||
			move.entry != other.entry || move.commit != other.commit || move.record != other.record ||
			move.version != other.version || !move.completed.Equal(other.completed) {
			return false
		}
	}
	return true
}

// testingReadOf reads every task that stands in testing whose tester completed its current testing
// step (TaskScope.at), a join of the tester and the reviewer among them. ReadFact reads it before
// the event's transaction; staleTestingRead compares it with the transaction's read.
func (e *Engine) testingReadOf(ctx context.Context, tx pgx.Tx, key string) (testingRead, error) {
	read := testingRead{issue: key}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return read, err
	}
	scopes, err := e.scopes(ctx, tx, *issue)
	if err != nil {
		return read, err
	}
	for _, scope := range scopes {
		if scope.at() != phase.Testing {
			continue
		}
		row, err := e.phaseRowOn(ctx, tx, scope.issue, scope.walk, claim.RoleTester)
		if err != nil {
			return read, err
		}
		if row.Completed() {
			read.moves = append(read.moves, testingReadMove{generation: issue.Generation, task: row.StepTask,
				place: row.StepPlace, entry: row.Entry, commit: row.HandoffCommit, record: row.HandoffRecord,
				version: row.HandoffVersion, completed: row.CompletedAt})
		}
	}
	return read, nil
}

// staleTestingRead refuses, as intake.ErrStaleRead, the transaction of a check state event of key
// whose testing move it finds able to decide at a step, entry or completion other than the one the
// read before the transaction found (ReadFact), or where that read found it unable to decide: the
// move would end the testing step with reads made for another step, or with none. The refusal
// ends nothing, and ApplyFact reads the fact again and applies it in a new transaction. A
// transaction no read ran before (an engine that reads no totals, a read that failed, a fact
// applied inside another's transaction) and a move the transaction finds unable to decide are
// not refused, since neither ends a step on a read made for another.
func (e *Engine) staleTestingRead(ctx context.Context, tx pgx.Tx, key string) error {
	applied, ok := appliedFactOf(ctx)
	if !ok || applied.testing == nil || applied.testing.issue != key {
		return nil
	}
	now, err := e.testingReadOf(ctx, tx, key)
	if err != nil || len(now.moves) == 0 || now.same(*applied.testing) {
		return err
	}
	return fmt.Errorf("the testing move of %s changed between the read before its check state's transaction and the transaction: %w", key, intake.ErrStaleRead)
}

// factIssues is each issue fact names: its own, or the issue of each pull request it names by
// number or by branch (pullRequestRow, pullRequestRowsOnBranch). So it is found under a renamed
// repository's other name too, and only where its issue is on the fact's repository. It is nil for
// a fact that names none, or a pull request the store does not hold. ReadFact reads a check state's
// issue itself (testingReadOf).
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

// pullRequestOf is the repository and number of the pull request fact is of, for a fact of one.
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
	// It re-asks the review round, which can end the step (mergeStateUnread, settleRound).
	case intake.PullRequestMergeStateUnread:
		return fact.Repo, fact.Number, true
	// It re-asks the review round, which can end the step (recordDraft, settleRound).
	case intake.PullRequestDraft:
		return fact.Repo, fact.Number, true
	}
	return "", 0, false
}

// factReads is the reads the fact of ctx made, nil in a transaction no fact opened.
func factReads(ctx context.Context) FactReads {
	applied, _ := appliedFactOf(ctx)
	return applied.reads
}

// factPending is the launches whose final totals the fact of ctx marked as on the way, nil in a
// transaction no fact opened or where no read did.
func factPending(ctx context.Context) FactPendingFinals {
	applied, _ := appliedFactOf(ctx)
	return applied.pending
}

// usedRead is the read a step uses of a live launch. It is the newer, by its read number, of the
// fact's read of key and the newest read a committed fact kept (record.Launch.Newest). It is nil
// where the fact did not read key. A read the fact did not make cannot show that the launch made
// no call since the kept one.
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

// keepStartTotals keeps what the start of the run ref names read of its agent. start is the
// record the start wrote: its id, its agent, and the moment it started. It reads the agent's
// generation and liveness now, and its launch row of that generation alone
// (record.Store.AgentLaunchNow), the one row the start reads. A live launch's read is the one
// usedRead gives, which is kept and logged. A start with no agent, or an engine that reads no
// totals, keeps nothing.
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

// launchSpan is one launch of a step's agent during the step. setModel is its set model, "" where
// it is not known. start and end are its totals at the step's start and at its end, nil where not
// known.
type launchSpan struct {
	setModel   string
	start, end *shimwire.Totals
}

// spanRead is a read a step's end used: of which launch, the read, and whether it is the launch's
// final totals.
type spanRead struct {
	key   record.LaunchKey
	read  record.LaunchRead
	final bool
}

// stepSpans is each launch of agent during a step. began is what the step's start kept, and now is
// the agent's launches from began's generation on. starting says the generation now is a launch
// still starting (startingLaunch), and reads are the fact's reads. The launches are the start's
// live launch, each launch from began.FromZero to the generation now, and the launch still
// starting. A launch counts from zero where it started after the start. Its end is the read
// usedRead gives where it is live now. Where it ended, or is live with no such read, its end is the
// final totals its shim sent, if any. A launch is live a moment after its shim sent them and closed,
// until its claim's locator is cleared, and its final totals cannot change. A launch that ended
// with no final totals kept yet, which the fact read while it was live, ends at that read: the
// fact read it at the step's end, and its final totals' write can still be under way. A launch
// still starting has no end. used is each read the end used, and awaits each launch that ended
// with no end: no final totals kept yet and no read, whose final totals a late count can still
// end (Engine.CountLateFinal). A launch still live at the end, with no read and no final totals
// kept yet, is awaited too when pending marks its final totals as on the way (FactPendingFinals):
// its shim closed during the fact's read and its final totals' write can still be under way. A live
// launch with no such mark is not awaited, since a later read of it would count calls the step did
// not make.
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

// runProfile is the role profile of a step's run (stepSpans' arguments): the profile of its first
// launch that holds a row (firstLaunch), as that row names it, and "" for a run no launch row
// stands for or a row that names none, a launch of a release before the profile. A run's launches
// end before its first launch on other roles (switchedAt, runLaunches), so every launch it counts
// ran the roles its first launch ran.
func runProfile(began record.StartTotals, now record.AgentLaunches) string {
	if first := firstLaunch(began, now); first != nil {
		return first.Profile
	}
	return ""
}

// firstLaunch is the earliest launch of a step's run that holds a row (stepSpans' arguments), nil
// for a run no launch row stands for.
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

// switchedAt is the generation of the first launch of a step's run (stepSpans' arguments, with no
// launch starting) whose row names other roles than the run's first launch (profileRoles), and 0
// where every launch row of the run ran the first one's roles. A launch row is written with the
// process that launch started (store's upsertClaim), or by its final totals where they came first
// (record.Store.KeepFinal), so it is a launch that ran, whatever became of it after: one whose
// process died or never registered before its ready is a launch on the other roles all the same.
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

// runLaunches is what the end of a step's run reads of its agent's launches, given began, what its
// start kept: each launch row from began's generation on (record.Store.AgentLaunches), and whether
// the generation now is a launch still starting (startingLaunch). The run's launches end before
// the first that ran other roles than its first (switchedAt), and before before, where it is not
// 0, the generation splitAtProfile stopped the run at (StepEnd.before), whichever comes first:
// those are read as the claim stood before that launch, with no process and no launch starting,
// so the run counts none of that launch's calls, nor of any after it, and names none of their
// profiles. A launch on other roles that died before its ready, which no ready split the run at,
// is so left out of its end all the same.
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

// latestProfile is the role profile of agent's latest launch row below before (any row for 0), ""
// where that row names none or no row is held: the profile the end of a run whose start read
// nothing of its agent names (writeCounts) — a run no start of this release counted, or one of an
// engine that reads no totals — whose own launches are not known.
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

// countStep is a step's set model and its answers, from its launches. The set model is the one
// model every launch names, and "" where they differ or one is not known. No launch is no set
// model and no call.
//
// The answers are each model's calls summed over the launches, without zeros, most calls first,
// then by model. They are nil, not known, where a launch's start or end is not known, or its end
// overflowed. They are nil too where a count outside the form changed, or a count fell. They are
// nil where they break a rule of a step record's answers (record.CheckAnswers): more than
// steprecord.AnswersMax models remain, a name is outside the form of a step's agent text, or a
// count is past the most an int64 holds. The third result is empty when the answers are known, and
// otherwise names why they are nil (the reason the dropped-count warning logs).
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

// writeCounts gives write, the end of run, what the run's launches say: its role profile
// (runProfile), set model and answers. before is the generation of the changed-profile launch
// that ended the run, or 0 for none (runLaunches). A run with no claim names nothing; a run
// whose start kept no totals names its claim's latest launch profile and no counts.
// An engine that reads no totals still records the profile. A run whose answers are not known
// only because launches that ended have no final totals kept yet keeps a late count, which counts
// the run once they are (lateCountOf, CountLateFinal).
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

// startingLaunch says whether the agent's generation now is a launch still starting at the end of a
// step that began as began. Its claim records no process, and the store holds no row of that
// launch. The claim is launching, or the boot found its launch unfinished (launch_uncertain). A try
// of that launch was written, so its process may run before the store records it, and no read of it
// exists. Only a generation at or past began.FromZero can be a launch of the step.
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

// endedBy is who ended a step whose agent is agent, as the end's log line says it. It is agent
// where the fact that ended it is that agent's own completion or sign-off. Else it is the fact's Go
// type name, and settle in a transaction no fact opened.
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

// stepRead is one read a step's start or end used, with the step it was used for.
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

// usedReadLine is the message of the log line of each read a step used.
const usedReadLine = "workflow: a step used a read of its agent's calls"

// logUsedRead writes the line of read once the fact's transaction commits. A count list the read
// holds none of is written as an empty list.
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
