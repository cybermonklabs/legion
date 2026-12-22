package workflowcore

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// EventsRunner is the workflow core's runner (Runner) as the engine's handlers and settle reach
// it: an apply in the transaction they hold open (corerun.Runner.ApplyIn), and the state an apply
// loads, read and never written (corerun.Runner.StateIn), which a judgement before the apply reads.
type EventsRunner interface {
	ApplyIn(ctx context.Context, tx pgx.Tx, subject, key string, e composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error)
	StateIn(ctx context.Context, tx pgx.Tx, subject string, e composed.WorkflowEvent) (composed.WorkflowState, error)
}

// Events is the workflow core's runner as the engine reaches it (the engine's CoreEvents): each
// event is applied to its issue's state in the transaction of the engine's fact, after that fact's
// writes, inside the fact, which settles it.
type Events struct {
	runner EventsRunner
	core   Core
}

// NewEvents is the door of the engine to runner, the runner of c (Runner), which reads the issue
// and converts what the engine names through c.
func NewEvents(runner EventsRunner, c Core) Events {
	return Events{runner: runner, core: c}
}

// PullRequest passes the recorded row to the core, loading the snapshot the handler took
// before its write into State. CI settlement observes a head without writing it to the row.
// at is the observation's source time, not its delivery time.
func (e Events) PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, tells bool,
	before workflow.PullRequestSnapshot, newWork bool, cause, settledHead string, at time.Time) error {
	stood, err := e.core.issue(ctx, tx, issue)
	if err != nil {
		return err
	}
	stored, err := e.core.storedPullRequest(ctx, tx, pr)
	if err != nil {
		return fmt.Errorf("apply the pull request event of %s#%d to %s: %w", pr.Repo, pr.Number, issue, err)
	}
	if stored.Issue != issue {
		return nil
	}
	read := e.core.pullRequestOf(stood, stored)
	if cause == workflow.CauseChecks {
		before = workflow.PullRequestSnapshot{Head: read.Head, State: read.State}
		read.Head = settledHead
	}
	ctx = withPullRequestRead(ctx, stored, before)
	result, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewPullRequest(TimeOf(at), workflow.PullRequestEvent{Task: task, PullRequest: read,
		Tells: tells, Cause: cause, NewWork: newWork})))
	if err != nil {
		return fmt.Errorf("apply the pull request event of %s#%d to %s: %w", pr.Repo, pr.Number, issue, err)
	}
	return heldApply(result, fmt.Sprintf("apply the pull request event of %s#%d to %s", pr.Repo, pr.Number, issue))
}

// heldApply is the error of an apply the core refused for the hold of its issue's plan's unrecorded
// needs (corerun.Result.Held, Core.Load), and nil for an apply it took: what did that
// apply names it, and its caller answers it or reads it with errors.Is against
// corerun.ErrSubjectHeld. No caller of an apply takes a held result for a taken one: the core
// applied nothing and spent no key, so work finished on it is work lost. The delivery of an owe,
// which the core alone holds, loads through the hold instead (Core.Load).
func heldApply(result corerun.Result[composed.WorkflowEffect], what string) error {
	if result.Held == "" {
		return nil
	}
	return fmt.Errorf("%s: %w: %s", what, corerun.ErrSubjectHeld, result.Held)
}

// storedPullRequest is the row the record holds for pr, read in the order a read keyed by a
// repository takes (ghrepo.Under): under pr's repository, then under the other name of the
// configured rename that names it. A pull request the record holds under neither is an error.
func (c Core) storedPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (record.PullRequest, error) {
	stored, err := ghrepo.Under(c.flow.RepositoryRenames(), pr.Repo, func(name string) (*record.PullRequest, error) {
		return c.store.PullRequestRowByNumber(ctx, tx, name, pr.Number)
	})
	if err != nil {
		return record.PullRequest{}, err
	}
	if stored == nil {
		return record.PullRequest{}, fmt.Errorf("the record holds no pull request %s#%d", pr.Repo, pr.Number)
	}
	return *stored, nil
}

type pullRequestReadKey struct{}

type pullRequestReadInput struct {
	before workflow.PullRequestSnapshot
	target workflow.PullRequestKey
}

func withPullRequestRead(ctx context.Context, stored record.PullRequest, before workflow.PullRequestSnapshot) context.Context {
	input := pullRequestReadInput{before: before}
	if !stored.Linked {
		input.target = workflow.PullRequestKey{Repo: stored.Repo, Number: int64(stored.Number)}
	}
	return context.WithValue(ctx, pullRequestReadKey{}, input)
}

func pullRequestRead(ctx context.Context) pullRequestReadInput {
	input, _ := ctx.Value(pullRequestReadKey{}).(pullRequestReadInput)
	return input
}

// StartupPullRead says whether the core asks a read of GitHub's merge state for pr at startup, as a
// CI settlement of the head the record holds would (workflow.ReadPullRequestMergeState). It applies
// no event; the core steps nothing of a held issue, so none of its pull requests owes a read. The
// start read asks in a read-only transaction (internal/daemon's issuesInWorkflow), after the boot
// held each issue whose plan records no needs (holdSinksAtBoot): an issue the record holds so owes
// nothing before any load, since the load writes the hold it finds (Engine.HoldForSinks) and a
// read-only transaction refuses that write. A load that finds a hold the record does not hold yet
// answers nothing in a writable transaction (heldRead); in the read-only start read it fails on the
// hold's write, and the start counts the pull request owed (startReadOwed).
func (e Events) StartupPullRead(ctx context.Context, tx pgx.Tx, issue, task string, pr record.PullRequest) (bool, error) {
	stood, err := e.core.issue(ctx, tx, issue)
	if err != nil || record.HeldFor(stood, record.HoldPlanSinks) {
		return false, err
	}
	stored, err := e.core.storedPullRequest(ctx, tx, pr)
	if err != nil || stored.Issue != issue {
		return false, err
	}
	read := e.core.pullRequestOf(stood, stored)
	ctx = withPullRequestRead(ctx, stored, workflow.PullRequestSnapshot{Head: read.Head, State: read.State})
	at := TimeOf(e.core.flow.Now())
	p := workflow.PullRequestEvent{Task: task, PullRequest: read, Cause: workflow.CauseChecks}
	state, err := e.runner.StateIn(ctx, tx, issue, Event(issue, workflow.NewPullRequest(at, p)))
	if heldRead(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(state.Issues) != 1 {
		return false, fmt.Errorf("read startup pull request %s#%d: loaded %d issues, want one", pr.Repo, pr.Number, len(state.Issues))
	}
	return workflow.ReadPullRequestMergeState(state.Issues[0], p), nil
}

// reviewRoundPullKey carries the observed non-linked pull request for a review whose run names none.
type reviewRoundPullKey struct{}

// Review applies the core's widened pull_request event of a review of pr under key to issue (cause
// review, INFRA-3570 S3): review is the review as the engine decoded it, task the task of the
// scope pr is read on. The event carries the row the record holds for pr (storedPullRequest), as
// PullRequest's does. The core alone judges who decides, of which run, and what (LEGION's Q5). Its
// source time is the engine's clock (Engine.Now); the review's own submission time rides in review.
func (e Events) Review(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, review workflow.Review) error {
	stood, err := e.core.issue(ctx, tx, issue)
	if err != nil {
		return err
	}
	stored, err := e.core.storedPullRequest(ctx, tx, pr)
	if err != nil {
		return fmt.Errorf("apply the review %d of %s#%d to %s: %w", review.ID, pr.Repo, pr.Number, issue, err)
	}
	if stored.Issue != issue {
		return nil
	}
	ctx = withPullRequestRead(ctx, stored, workflow.PullRequestSnapshot{})
	if !stored.Linked {
		ctx = context.WithValue(ctx, reviewRoundPullKey{}, &stored)
	}
	event := workflow.PullRequestEvent{Task: task, PullRequest: e.core.pullRequestOf(stood, stored), Cause: workflow.CauseReview, Review: review}
	result, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewPullRequest(TimeOf(e.core.flow.Now()), event)))
	if err != nil {
		return fmt.Errorf("apply the review %d of %s#%d to %s: %w", review.ID, pr.Repo, pr.Number, issue, err)
	}
	return heldApply(result, fmt.Sprintf("apply the review %d of %s#%d to %s", review.ID, pr.Repo, pr.Number, issue))
}

// heldRead says whether err is a load's refusal of an issue the core holds for its plan's
// unrecorded needs (corerun.HeldSubject, Core.Load): the core steps nothing of such an issue, so no
// round of it stands to read, and each read of a round below answers as for none rather than fail
// the fact that asks. The read writes nothing, the hold included (corerun.Reading): the load of an
// apply writes it (Engine.HoldForSinks), and the state route reads the round in a read-only
// snapshot.
func heldRead(err error) bool {
	var holding *corerun.HeldSubject
	return errors.As(err, &holding)
}

// StuckReason is the workflow core's reason the review round of task of issue stands stuck, on the
// state the record holds now at the engine's clock (workflow.StuckReason), "" for none. It applies
// no event and writes nothing; a held issue's round reads as not stuck (heldRead).
func (e Events) StuckReason(ctx context.Context, tx pgx.Tx, issue, task string) (string, error) {
	s, err := e.roundState(ctx, tx, issue, task)
	if heldRead(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read why the round of task %s of %s is stuck: %w", task, issue, err)
	}
	return workflow.StuckReason(s, task, TimeOf(e.core.flow.Now())), nil
}

// RoundsWaitOnMergeState says, for each task in rounds, whether the review round of that task of
// issue stands and waits on GitHub's merge state for the pull request rounds names for it, the
// task's own or one it links (workflow.RoundWaitsOnMergeState), on one load of the issue's state as
// the record holds it now (issueState) and each task's own pull requests (taskState). It applies no
// event and writes nothing; no round of a held issue waits (heldRead).
func (e Events) RoundsWaitOnMergeState(ctx context.Context, tx pgx.Tx, issue string, rounds map[string]record.PullRequest) (map[string]bool, error) {
	loaded, err := e.issueState(ctx, tx, issue)
	if heldRead(err) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read whether the review rounds of %s wait on GitHub's merge state: %w", issue, err)
	}
	waits := make(map[string]bool, len(rounds))
	for task, pr := range rounds {
		s, err := e.taskState(ctx, tx, loaded, task)
		if err != nil {
			return nil, fmt.Errorf("read whether the round of task %s of %s waits on the merge state of %s#%d: %w", task, issue, pr.Repo, pr.Number, err)
		}
		waits[task] = workflow.RoundWaitsOnMergeState(s, task, workflow.PullRequestKey{Repo: pr.Repo, Number: int64(pr.Number)})
	}
	return waits, nil
}

// loadedIssue is an issue's state as an apply would load it, with no event (issueState), and the
// record's issue and stored plan the loads of each task's subject read (taskState).
type loadedIssue struct {
	state  workflow.State
	stood  record.Issue
	stored *record.StoredPlan
}

// issueState is the state the core reads issue's review rounds on, as the record holds it now: the
// state as an apply would load it, with the runner's kept effects (corerun.Runner.StateIn), which
// reads every task of the plan, with the issue and its plan.
func (e Events) issueState(ctx context.Context, tx pgx.Tx, issue string) (loadedIssue, error) {
	project, err := e.runner.StateIn(ctx, tx, issue, Event(issue, workflow.Event{}))
	if err != nil {
		return loadedIssue{}, err
	}
	if len(project.Issues) != 1 {
		return loadedIssue{}, fmt.Errorf("the state holds %d issues, want 1", len(project.Issues))
	}
	stood, err := e.core.issue(ctx, tx, issue)
	if err != nil {
		return loadedIssue{}, err
	}
	stored, err := e.core.store.Plan(ctx, tx, issue, stood.Generation)
	if err != nil {
		return loadedIssue{}, err
	}
	return loadedIssue{state: project.Issues[0], stood: stood, stored: stored}, nil
}

// taskState is loaded's state with the subject of task, its own pull request and its links among
// it, as a pull-request event of task loads them (subjectOf). The load with no event reads no
// subject, so each task's copy starts with none.
func (e Events) taskState(ctx context.Context, tx pgx.Tx, loaded loadedIssue, task string) (workflow.State, error) {
	s := loaded.state
	s.PullRequest, s.Linked, s.Implementer = workflow.PullRequest{}, nil, ""
	if err := e.core.subjectOf(ctx, tx, loaded.stood, loaded.stored, task, nil, &s); err != nil {
		return workflow.State{}, err
	}
	return s, nil
}

// roundState is the state the core reads the review round of task of issue on (issueState,
// taskState).
func (e Events) roundState(ctx context.Context, tx pgx.Tx, issue, task string) (workflow.State, error) {
	loaded, err := e.issueState(ctx, tx, issue)
	if err != nil {
		return workflow.State{}, err
	}
	return e.taskState(ctx, tx, loaded, task)
}

// Settle has the core settle what a fact of the engine left of issue's own objects, in the fact's
// transaction: the core's settle (workflow.NewSettle: the attestation settle, the end of the
// issue's own runs that are over, the release of its own retro held for its children, the join of
// its own carried join waits). The hand-on of each agent the fact freed is AgentAvailable, which
// the engine raises once the starts this settle made are given (the engine's SettleFact). An issue
// the record does not hold has nothing to settle, and neither has a record key that is no issue
// key: it records no step (the engine's recordsSteps), and the core loads no state of it, whose
// claims it names by the key. key names the fact's settle of issue; the event spends no key
// (Core.Spent). Its source time is the engine's clock as it raises it (Engine.Now).
func (e Events) Settle(ctx context.Context, tx pgx.Tx, issue, key string) error {
	if !claim.IsIssueKey(issue) {
		return nil
	}
	stood, err := e.core.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return err
	}
	result, err := e.runner.ApplyIn(ctx, tx, issue, key+":settle", Event(issue, workflow.NewSettle(TimeOf(e.core.flow.Now()))))
	if err != nil {
		return fmt.Errorf("settle %s: %w", issue, err)
	}
	return heldApply(result, "settle "+issue)
}

// AgentAvailable has the core hand on each agent the fact freed of issue, in the fact's
// transaction (workflow.NewAgentAvailable at the issue's generation as the record holds it): the
// earliest start held for an agent no running step holds starts. The engine raises it after the
// starts the fact's settle made are given (SettleFact), so a start the settle made has waited
// behind each start held for its agent already, and holds that agent no more, before the hand-on
// reads it (the held release, Cores/Workflow/HeldRelease.lean). An issue the record does not hold
// hands nothing on, and neither does a record key that is no issue key. key names the fact's settle
// of issue; the event spends no key (Core.Spent). Its source time is the engine's clock as it
// raises it (Engine.Now).
func (e Events) AgentAvailable(ctx context.Context, tx pgx.Tx, issue, key string) error {
	if !claim.IsIssueKey(issue) {
		return nil
	}
	stood, err := e.core.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return err
	}
	result, err := e.runner.ApplyIn(ctx, tx, issue, key+":agent_available",
		Event(issue, workflow.NewAgentAvailable(TimeOf(e.core.flow.Now()), int64(stood.Generation))))
	if err != nil {
		return fmt.Errorf("hand on the agents %s's fact freed: %w", issue, err)
	}
	return heldApply(result, "hand on the agents "+issue+"'s fact freed")
}

// SettleStart has the core end the issue's own runs that are over before a start of task's step at
// place (place a record.TaskPlace, the step the start begins at), in the fact's transaction
// (workflow.NewSettleStartAgain): the run of that place among them, whatever its generation and its
// open retro, so the end of the run the issue leaves, or that its place held, reaches Dispatch before
// the start. place is mapped to the core's place on the task's line of the issue's plan in force (0
// for a place that line does not hold), as the loader maps a run's place. An issue the record does
// not hold ends nothing, nor does a record key that is no issue key, which records no step. key names
// the start; the event spends no key (Core.Spent). Its source time is the engine's clock (Engine.Now).
func (e Events) SettleStart(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, entry int64, role string) error {
	if !claim.IsIssueKey(issue) {
		return nil
	}
	stood, err := e.core.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return err
	}
	stored, err := e.core.store.Plan(ctx, tx, issue, stood.Generation)
	if err != nil {
		return err
	}
	l, ok := lineOfRun(linesOf(stored), task)
	at, name := int64(0), task
	if ok {
		at, name = l.place(place), l.task.Task
	}
	result, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewSettleStartAgain(TimeOf(e.core.flow.Now()), name, at, entry, role)))
	if err != nil {
		return fmt.Errorf("settle %s before the start of task %s: %w", issue, task, err)
	}
	return heldApply(result, fmt.Sprintf("settle %s before the start of task %s", issue, task))
}

// SignOff applies the owner's sign-off of task of issue, "" where the call names none, under key,
// in the fact's transaction (workflow.NewSignOff): the core judges it as the sign_off route judged
// it (JudgeSignOff), and answers its refusal; otherwise the acceptance's sign-off is written (Save)
// and the task moves where the settle's sign-off pass moves it, its start carried as any move's.
// The event spends no key (Core.Spent). Its source time is the engine's clock (Engine.Now).
func (e Events) SignOff(ctx context.Context, tx pgx.Tx, issue, key, task string) (*intake.Refusal, error) {
	result, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewSignOff(TimeOf(e.core.flow.Now()), task)))
	if err != nil {
		return nil, fmt.Errorf("apply the sign-off of %s: %w", issue, err)
	}
	if err := heldApply(result, "apply the sign-off of "+issue); err != nil {
		return nil, err
	}
	for _, effect := range result.Effects {
		if effect.Part == composed.PartWorkflow && effect.Workflow.Kind == workflow.EffectRefuse {
			return refusalOf(effect.Workflow.Refuse), nil
		}
	}
	return nil, nil
}

// JudgeSignOff is the core's judgement of the owner's sign-off of task of issue, "" where the call
// names none, on the state the record holds in tx, loaded as the sign_off event's apply loads it,
// its kept effects among it (corerun.Runner.StateIn), and never written
// (workflow.SignOffJudgement, the judgement the sign_off event applies): its refusal, nil where
// none refuses it, and the task it judged: the task it accepts, or the task whose wait for the
// join of its needs refuses it; "" for any other refusal.
func (e Events) JudgeSignOff(ctx context.Context, tx pgx.Tx, issue, task string) (*intake.Refusal, string, error) {
	state, err := e.runner.StateIn(ctx, tx, issue, Event(issue, workflow.NewSignOff(TimeOf(e.core.flow.Now()), task)))
	if err != nil {
		return nil, "", fmt.Errorf("judge the sign-off of %s: %w", issue, err)
	}
	if len(state.Issues) != 1 {
		return nil, "", fmt.Errorf("judge the sign-off of %s: the load holds %d issues, want 1", issue, len(state.Issues))
	}
	refusal, judged := workflow.SignOffJudgement(state.Issues[0], task)
	if refusal != nil {
		return refusalOf(*refusal), judged, nil
	}
	return nil, judged, nil
}

// refusalOf is the core's refusal r as the fact answers it.
func refusalOf(r workflow.Refusal) *intake.Refusal {
	return &intake.Refusal{Status: int(r.Status), Code: r.Code, Message: r.Words}
}

// Delivered tells the core, in the fact's transaction, that the outbox row carrying the start its
// effect id owed is finished (workflow.NewDelivered, under DeliveredKey as the outbox's own report
// of a delivery is): a writer of the fact finished that row unrun, so the start is no longer live,
// and a later start of the same task at that place is decided again rather than answered "already
// owed" and lost. Delivery is the core's one event by which the outbox closes an owe. A record key
// that is no issue key owes nothing. Its source time is the engine's clock.
func (e Events) Delivered(ctx context.Context, tx pgx.Tx, issue string, id core.EffectID) error {
	if !claim.IsIssueKey(issue) {
		return nil
	}
	result, err := e.runner.ApplyIn(ctx, tx, issue, DeliveredKey(id), Event(issue, workflow.NewDelivered(TimeOf(e.core.flow.Now()), id)))
	if err != nil {
		return fmt.Errorf("tell the workflow core that the start effect %d of %s owed is finished: %w", id, issue, err)
	}
	// The delivery of an owe is the core's one event that loads through a hold (Core.Load), since
	// the owe is the core's own and nothing reads it back from the record. A held answer here is
	// therefore a defect of the load, not the hold at work, and the outbox must not finish the row.
	return heldApply(result, fmt.Sprintf("tell the workflow core that the start effect %d of %s owed is finished", id, issue))
}

// Request has the core judge and apply r, a request it decides on issue (a move back, a retry of a
// step's worker, a lost worker: workflow.NewBackward, NewRetry, NewWorkerLost), in the transaction
// of the engine's fact, and answers the core's refusal as the fact's, with its status, code and
// words, the fact left unspent where the core says so (workflow.Refusal.Unspent: a move back's
// fences and a claim that does not work the step). key is the request's own, which spends it: a
// request under a key the core spent already is a repeat, which changes nothing and answers
// Duplicate, as a lost worker's report again of one attempt of its claim is. "" names none, for a
// request whose fact carries no id of its own: its key is its kind and issue with a nonce, so a
// second request alike is a request again, which the core
// judges on the state the first left. Its source time is the engine's clock (Engine.Now). A record
// key that is no issue key holds no state the core loads, so it answers nothing. A request the core
// refused for the hold of its issue's plan is answered corerun.ErrSubjectHeld (heldApply), never
// as taken: the engine keeps a lost worker of a held issue for the version that ends the hold (its
// holdLostWorker), and refuses a move back and a retry of a held issue before it asks (its
// sinksHeldCall and restartPhase).
func (e Events) Request(ctx context.Context, tx pgx.Tx, issue, key string, r workflow.Event) (intake.Result, error) {
	if !claim.IsIssueKey(issue) {
		return intake.Result{}, nil
	}
	if key == "" {
		key = string(r.Kind) + ":" + issue + ":" + rand.Text()
	}
	r.At = TimeOf(e.core.flow.Now())
	result, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, r))
	if err != nil {
		return intake.Result{}, fmt.Errorf("apply the %s request to %s: %w", r.Kind, issue, err)
	}
	if result.Repeat {
		return intake.Result{Duplicate: true}, nil
	}
	if err := heldApply(result, fmt.Sprintf("apply the %s request to %s", r.Kind, issue)); err != nil {
		return intake.Result{}, err
	}
	if refusal := AnswerOf(result).Refusal; refusal != nil {
		return intake.Result{Refusal: &intake.Refusal{Status: int(refusal.Status), Code: refusal.Code, Message: refusal.Words},
			Unspent: refusal.Unspent}, nil
	}
	return intake.Result{}, nil
}

// StepEntryOf is the run of a step a request names (record.StepEntry: the run of accepting the
// architect's route read, record.Store.OpenStep) as the core reads it (workflow.StepEntry).
func StepEntryOf(e record.StepEntry) workflow.StepEntry {
	return workflow.StepEntry{Task: e.Place.Task, Kind: e.Place.Kind, Place: int64(e.Place.Place), Starts: e.Starts}
}

// Start hands the core the start of task's step at place of issue that the engine made and the core
// did not owe, busy or free, in the transaction of the engine's fact: the core decides
// (workflow.NewAwaitAgent), and Start answers what it made of it. Where the step's agent is
// free it owes the start at once, and the owe's carrier has the engine make the start it handed,
// whole (Engine.StartHandedStep); where it is busy it takes the start onto its one wait for that
// agent, opening that wait's start obligation where it holds none for it yet, and the wait's
// carrier keeps begun, the start whole, on the task's row with the wait's mark and moment
// (keepAgentWait), for the start after the wait. The start's claim, role and phase are those of the
// step at place on the task's line as the core reads it, its move back and reason the start's. The
// event's source time is the engine's clock (Engine.Now).
func (e Events) Start(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, movedBack bool, reason string,
	begun record.WaitedStart) (record.StartAnswer, error) {
	stood, err := e.core.issue(ctx, tx, issue)
	if err != nil {
		return record.StartNothing, err
	}
	stored, err := e.core.store.Plan(ctx, tx, issue, stood.Generation)
	if err != nil {
		return record.StartNothing, err
	}
	l, ok := lineOf(linesOf(stored), task)
	if !ok || !l.planned {
		return record.StartNothing, fmt.Errorf("hand the start of task %s of %s to the workflow core: its plan holds no such task", task, issue)
	}
	start, err := e.core.agentStart(stood, l, l.place(place))
	if err != nil {
		return record.StartNothing, err
	}
	start.MovedBack, start.Reason = movedBack, reason
	ctx = context.WithValue(ctx, handOffKey{}, handOff{issue: issue, task: task, place: start.Place, begun: begun})
	result, err := e.runner.ApplyIn(ctx, tx, issue, key, Event(issue, workflow.NewAwaitAgent(TimeOf(e.core.flow.Now()), start)))
	if err != nil {
		return record.StartNothing, fmt.Errorf("hand the start of task %s of %s to the workflow core: %w", task, issue, err)
	}
	// A start the core refuses for the hold is answered as such (corerun.ErrSubjectHeld), never as
	// a start the core made nothing of: no obligation of the core holds it, so the engine defers it
	// (its giveStarts) and the version that ends the hold starts the task (its endSinksHold), where
	// a start answered nothing would be gone.
	if err := heldApply(result, fmt.Sprintf("hand the start of task %s of %s to the workflow core", task, issue)); err != nil {
		return record.StartNothing, err
	}
	for _, f := range result.Effects {
		if f.Workflow.Owe.Task != task || f.Workflow.Owe.Place != start.Place {
			continue
		}
		switch {
		case f.Workflow.Kind == workflow.EffectOweTask && f.Workflow.Owe.FromAgentWait:
			return record.StartOwed, nil
		case f.Workflow.Kind == workflow.EffectAwaitAgent:
			return record.StartWaits, nil
		}
	}
	return record.StartNothing, nil
}

// agentStart is the start of l's step at the core's place at as the core names it (workflow.Owe):
// its claim (the core's claimOf: the line step's, but the issue's own architect's at the retro of a
// task its owner does), role, task, place and phase.
func (c Core) agentStart(issue record.Issue, l line, at int64) (workflow.Owe, error) {
	if at < 1 || at > int64(len(l.phases)) {
		return workflow.Owe{}, fmt.Errorf("hand the busy start of task %s of %s to the workflow core: its line holds no such place", l.task.Task, issue.Key)
	}
	steps, err := l.lineSteps(issue.Project, issue.Key, true)
	if err != nil {
		return workflow.Owe{}, err
	}
	step := steps[at-1]
	claimed, err := claimAt(issue, l, step)
	if err != nil {
		return workflow.Owe{}, err
	}
	return workflow.Owe{Claim: claimed, Role: step.Role, Task: l.task.Task, Place: at, Phase: step.Phase}, nil
}

// claimAt is the claim a start of step, a step of l's line, runs on as the core reads it (its
// claimOf): the line step's, but at the retro of a task whose owner does it, the issue's own
// architect's.
func claimAt(issue record.Issue, l line, step workflow.LineStep) (string, error) {
	if step.Phase != workflow.Retro || !record.OwnersRetro(l.steps) {
		return step.Claim, nil
	}
	own, err := record.OwnerClaim(issue)
	return string(own), err
}

// handOffKey is the context key of the start a Start hands the core.
type handOffKey struct{}

// handOff is the start a Start hands the core: its issue, task and the core's place, and begun, the
// start whole, which the wait's carrier keeps on the task's row (keepAgentWait). An owe_task of it
// has the engine make the start it handed (StartHandedStep).
type handOff struct {
	issue string
	task  string
	place int64
	begun record.WaitedStart
}

// handedOff is the start ctx's Start hands the core for o's task and place of subject.
func handedOff(ctx context.Context, subject string, o workflow.Owe) (handOff, bool) {
	h, ok := ctx.Value(handOffKey{}).(handOff)
	return h, ok && h.issue == subject && h.task == o.Task && h.place == o.Place
}
