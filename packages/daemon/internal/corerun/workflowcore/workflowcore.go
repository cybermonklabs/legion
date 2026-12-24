package workflowcore

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const Name = "workflow"

type Engine interface {
	Now() time.Time
	StartStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, handoff record.PhaseRow,
		from phase.Phase, movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
		fresh bool) (bool, error)
	EnterStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace, to phase.Phase, handoff record.PhaseRow,
		movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time) (bool, error)
	CloseHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error)
	TellCloseHolds(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	RecordDefect(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, head, text string) error
	SendOwedEntryOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep, run record.Run,
		owed record.ObligationRef, obligationGeneration uint64, fresh bool, reason string) error
	CarryReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error
	WriteIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	HoldForSinks(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, bool, error)
	RefusedForSinks(ctx context.Context, issue record.Issue, version record.PlanVersion)
	PutTaskStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, taskFinished bool) error
	StartReady(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) error
	RecordPass(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, from, to phase.Phase, waiting bool) error
	JudgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	NameStepEnd(ctx context.Context, issue record.Issue, place record.StepPlace, result string, returnedTo *int, report, commit string, pull *record.StepPullRequest) error
	ReportEndedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, ref record.StepRef, report string) error
	RateRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, rating record.PlanRating) error
	ReadMergeStateOnCommit(ctx context.Context, repo string, number int)
	LinkedPullRequests(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) ([]record.PullRequest, error)
	LeftBehind(issue *record.Issue, pr *record.PullRequest) bool
	PutLinkedDecision(ctx context.Context, tx pgx.Tx, repo string, number int, decision *record.ReviewDecision) error
	StartReviewRound(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, rejoin bool) error
	RecountAfterAttestation(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error
	HeadChecks(pr record.PullRequest) string
	ProvenReview(run record.Run) string
	TaskWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) (claim.Token, error)
	ChildrenOpen(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.OpenChild, error)
	AttestationReport(issue record.Issue, row record.PhaseRow) string
	WorkingCopyArg(issue record.Issue, branch string) string
	CommentReviews() bool
	RepositoryRenames() ghrepo.Renames
	Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error
	ReadForward(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.TaskID, from, to string) error
	FactOpen(ctx context.Context) bool
	AwaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, start, from phase.Phase, handoff record.PhaseRow,
		movedBack bool, reason, cause string) error
	StartWaitedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, owed record.ObligationRef,
		obligationGeneration uint64, fresh bool) error
	StartHandedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, owed record.ObligationRef,
		obligationGeneration uint64) error
	ReleaseHeldStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, owed record.ObligationRef, obligationGeneration uint64,
		agentWaitSince time.Time) error
	EndRun(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.Run) error
	TreeWaits(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error)
	MergeCannotLand(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error)
	OpenFact(ctx context.Context) context.Context
	SettleFact(ctx context.Context, tx pgx.Tx) error
}

type Core struct {
	store record.Store
	flow  Engine
}

func New(records record.Store, flow Engine) Core {
	return Core{store: records, flow: flow}
}

func (c Core) OpenFact(ctx context.Context) context.Context {
	if c.flow.FactOpen(ctx) {
		return withStarts(ctx, false)
	}
	return withStarts(c.flow.OpenFact(ctx), true)
}

func (c Core) SettleFact(ctx context.Context, tx pgx.Tx) error {
	q, err := c.runStarts(ctx, tx)
	if err != nil {
		return err
	}
	if len(q.moves) > 0 {
		task := slices.Min(slices.Collect(maps.Keys(q.moves)))
		m := q.moves[task]
		return fmt.Errorf("settle %s: the step moved task %s into place %d, %s, and no take of a merge claimed that move", m.subject, task, m.at, m.state)
	}
	if err := c.runReady(ctx, tx); err != nil || !q.owns {
		return err
	}
	return c.flow.SettleFact(ctx, tx)
}

func Runner(pool corerun.Pool, c Core) *corerun.Runner[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect] {
	return corerun.NewComposed[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect](pool, composedCore{Core: c, step: stepWorkflow})
}

func DeliveredKey(id core.EffectID) string { return "delivered:" + strconv.FormatInt(int64(id), 10) }

func (Core) Name() string { return Name }

func (Core) At(e workflow.Event, at core.Time) (workflow.Event, core.Time) {
	source := e.At
	e.At = at
	return e, source
}

func (Core) Minted(s workflow.State) core.EffectID { return s.LastEffect }

func (Core) Spent(e workflow.Event, _, next workflow.State) bool {
	switch e.Kind {
	case workflow.EventSettle, workflow.EventSettleStart, workflow.EventAgentAvailable, workflow.EventAwaitAgent, workflow.EventSignOff:
		return false
	case workflow.EventReport:
	default:
		return true
	}
	for _, a := range next.Applied {
		if a.Key == e.Report.Key {
			return true
		}
	}
	return false
}

func (Core) Effect(f workflow.Effect) corerun.Effect {
	view := corerun.Effect{ID: f.ID, Kind: string(f.Kind)}
	switch f.Kind {
	case workflow.EffectOpen:
		view.Keep = true
	case workflow.EffectClose:
		view.Keep = true
		if f.Close.Kind == workflow.ObligationStep {
			view.Ends = core.EffectID(f.Close.Episode)
		}
	case workflow.EffectMoot:
		view.Keep = true
		if f.Moot.Kind == workflow.ObligationStep {
			view.Ends = core.EffectID(f.Moot.Episode)
		}
	case workflow.EffectRefuse:
	case workflow.EffectRound:
	case workflow.EffectOweTask, workflow.EffectOweEntry:
		view.Carry, view.Keep = true, !f.Owe.Resent
	default:
		view.Carry = true
	}
	return view
}

func (Core) Names(e workflow.Event) core.EffectID {
	if e.Kind == workflow.EventDelivered {
		return e.Effect
	}
	return 0
}

type Answer struct {
	Recorded bool
	Refusal  *workflow.Refusal
}

func AnswerOf(result corerun.Result[composed.WorkflowEffect]) Answer {
	if result.Repeat {
		return Answer{Recorded: true}
	}
	for i := len(result.Effects) - 1; i >= 0; i-- {
		effect := result.Effects[i]
		if effect.Part != composed.PartWorkflow {
			continue
		}
		if effect.Workflow.Kind == workflow.EffectRefuse {
			refusal := effect.Workflow.Refuse
			return Answer{Refusal: &refusal}
		}
		break
	}
	return Answer{}
}
