package api

import (
	"context"

	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type plannedStep struct {
	route  *core.ApiRoute
	path   string
	values core.StepPath
	body   []byte
	call   commandCall
}

const (
	reasonTargetNotReadable core.StepReason = "TARGET_NOT_READABLE"
	reasonInputRefused      core.StepReason = "INPUT_REFUSED"
	reasonInputNotResolved  core.StepReason = "INPUT_NOT_RESOLVED"
	reasonRuleAtCall        core.StepReason = "RULE_AT_CALL"
)

const (
	verdictAllowed = "allowed"
	verdictDenied  = "denied"
	verdictAtCall  = "at-call"
)

func allowedStep() core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: verdictAllowed}
}

func deniedStep(refusal handlerRefusal) core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: verdictDenied, Code: refusal.code, Message: refusal.message}
}

func unreadableTargetStep() core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: verdictAtCall, Reason: reasonTargetNotReadable}
}

func inputRefusedStep(refusal handlerRefusal, input string) core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: verdictAtCall, Reason: reasonInputRefused, Code: refusal.code, Input: input, Message: refusal.message}
}

func inputNotResolvedStep(input, why string) core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: verdictAtCall, Reason: reasonInputNotResolved, Input: input, Message: why}
}

func atCallStep(atCall *core.RuleAtCall) core.CapabilityStepAnswer {
	return core.CapabilityStepAnswer{Verdict: verdictAtCall, Reason: reasonRuleAtCall, Code: atCall.Code.Name(), Message: atCall.Detail}
}

func missingTargetUnreadable(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return core.ErrStepTargetUnreadable
	}
	return err
}

func (s *server) stepTargetsReadable(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) error {
	read, err := s.readStepTargets(ctx, q, caller, step)
	if err == nil && read != core.TargetsRead {
		return core.ErrStepTargetUnreadable
	}
	return err
}

var errStepReadsStandIn = errors.New("a rule of the step reads an argument that the check has no value for")

// standInReader refuses a read that names one of standIns, and makes every other on reads.
type standInReader struct {
	reads    store.Queryer
	standIns []core.StandIn
}

type standInQueryer struct {
	standInReader
	batches core.Queryer
}

func newStandInQueryer(q core.Queryer, standIns []core.StandIn) standInQueryer {
	return standInQueryer{standInReader: standInReader{reads: q, standIns: standIns}, batches: q}
}

func (q standInReader) WithOwnerReads(ctx context.Context, rule store.OwnerRule, fn func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, q.reads, rule, func(owned store.Queryer) error {
		return fn(standInReader{reads: owned, standIns: q.standIns})
	})
}

func (q standInReader) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if q.names(args) {
		return core.RefusedRow{Err: errStepReadsStandIn}
	}
	return q.reads.QueryRow(ctx, sql, args...)
}

func (q standInReader) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if q.names(args) {
		return nil, errStepReadsStandIn
	}
	return q.reads.Query(ctx, sql, args...)
}

func (q standInQueryer) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		if q.names(queued.Arguments) {
			return core.RefusedBatch{Err: errStepReadsStandIn}
		}
	}
	return q.batches.SendBatch(ctx, batch)
}

func (q standInReader) names(args []any) bool {
	return slices.ContainsFunc(args, func(arg any) bool {
		if pointed, held := arg.(*string); held && pointed != nil {
			arg = *pointed
		}
		sent := fmt.Sprint(arg)
		return slices.ContainsFunc(q.standIns, func(held core.StandIn) bool { return strings.Contains(sent, held.Id) })
	})
}

// indexedPathBytes is how much of indexedBytes a call's path may take: the index of the spent proofs
// also holds the proof's id and the rest of the call's address.
const indexedPathBytes = 2000

// judgeStep judges one step of a call. A step that still sends a stand-in at its end is judged only
// by the rules that do not read it: their refusal stands, and otherwise the answer is the
// stand-in's.
func (s *server) judgeStep(ctx context.Context, tx pgx.Tx, r *http.Request, caller core.RuleCaller, planned plannedStep, judge core.CapabilityJudge) (core.CapabilityStepAnswer, error) {
	step := core.RuleStep{Route: planned.route, Path: planned.values, SentPath: planned.path, Body: planned.body, File: planned.call.file, StandIns: planned.call.standIns, Linked: planned.call.linked, Tx: tx,
		RefusalOf: func(err error) (int, string, string) {
			refusal := s.handlerRefusalOf(nil, err)
			return refusal.status, refusal.code, refusal.message
		}}
	var q core.Queryer = tx
	if len(step.StandIns) > 0 {
		q = newStandInQueryer(tx, step.StandIns)
	}
	if caller.Broker && len(step.SentPath) > indexedPathBytes {
		answer := atCallStep(core.RuleAtCallOf(apicode.ProofStoreUnavailable,
			"the store of spent proofs keeps the call's address in an index, which may not hold one this long"))
		answer.Path = step.KnownPath()
		return answer, nil
	}
	if planned.call.closing != nil {
		judge = core.CapabilityJudge(func(*core.Server, context.Context, core.Queryer, core.RuleCaller, core.RuleStep) (*core.RuleAtCall, error) {
			return nil, nil
		})
	}
	answer, err := s.judgeRules(ctx, q, r, caller, &step, judge, routeLayerTable())
	if ended := step.EndListedProject(ctx, caller.Viewer); ended != nil {
		return core.CapabilityStepAnswer{}, errors.Join(err, ended)
	}
	pending := step.Pending()
	if pending == nil {
		pending = planned.call.closing
	}
	refused := answer.Verdict == verdictDenied || answer.Reason == reasonTargetNotReadable || answer.Reason == reasonInputRefused
	switch {
	case errors.Is(err, errStepReadsStandIn) && pending != nil:
		answer = *pending
	case err != nil:
		return core.CapabilityStepAnswer{}, err
	case !refused && pending != nil:
		answer = *pending
	case answer.Verdict == verdictAllowed:
		if value := step.LongValue(caller.Human); value != nil {
			answer = atCallStep(core.RuleAtCallOf(value.Code,
				value.Name+" may be too long for its index, and only the write finds out whether the index holds it"))
		}
	}
	if path := step.KnownPath(); answer.Reason != reasonTargetNotReadable {
		answer.Path = path
	}
	return answer, nil
}

func (s *server) judgeRules(ctx context.Context, q core.Queryer, r *http.Request, caller core.RuleCaller, step *core.RuleStep, judge core.CapabilityJudge, layers []routeLayer) (core.CapabilityStepAnswer, error) {
	route := step.Route
	unread := false
	refused := func(err error) (core.CapabilityStepAnswer, error) {
		if errors.Is(err, errStepReadsStandIn) {
			return core.CapabilityStepAnswer{}, err
		}
		refusal := s.handlerRefusalOf(r, err)
		if refusal.status >= http.StatusInternalServerError {
			return core.CapabilityStepAnswer{}, err
		}
		if leftOut := step.LeftOutRefusal(err); leftOut != nil {
			if unread {
				return unreadableTargetStep(), nil
			}
			return atCallStep(&core.RuleAtCall{Code: leftOut.Code, Detail: leftOut.Message}), nil
		}
		return deniedStep(refusal), nil
	}
	inputRefused := func(err error) (core.CapabilityStepAnswer, error) {
		refusal := s.handlerRefusalOf(r, err)
		if refusal.status >= http.StatusInternalServerError {
			return core.CapabilityStepAnswer{}, err
		}
		var member *bodyInputRefusal
		input := ""
		if errors.As(err, &member) {
			input = member.input
		}
		return inputRefusedStep(refusal, input), nil
	}
	for _, layer := range slices.Backward(layers) {
		if !layer.applies(*route) {
			continue
		}
		judged, err := layer.judge(s, ctx, q, caller, step, step.Body)
		switch {
		case errors.Is(err, core.ErrStepTargetUnreadable):
			return unreadableTargetStep(), nil
		case err != nil:
			return core.CapabilityStepAnswer{}, err
		case judged.refusal != nil:
			return refused(judged.refusal)
		case judged.inputRefusal != nil:
			return inputRefused(judged.inputRefusal)
		case judged.unreadInHandler:
			unread, q = true, core.UnreadTargetQueryer{Authority: q}
		case judged.unreadable, unread && judged.atCall != nil:
			return unreadableTargetStep(), nil
		case judged.atCall != nil:
			return atCallStep(judged.atCall), nil
		case judged.marked != nil:
			ctx = judged.marked
		}
	}
	atCall, err := judge(s.Server, ctx, q, caller, *step)
	switch {
	case atCall != nil && err != nil:
		return core.CapabilityStepAnswer{}, fmt.Errorf("the judge of %s %s answered a rule at call and an error: %w", route.Method, route.Pattern, err)
	case errors.Is(err, core.ErrStepTargetUnreadable):
		return unreadableTargetStep(), nil
	case err != nil:
		return refused(err)
	case unread:
		return unreadableTargetStep(), nil
	case atCall != nil:
		return atCallStep(atCall), nil
	}
	return allowedStep(), nil
}

func (s *server) judgeSight(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	route := *step.Route
	if !holdsEveryCaller(route) && caller.Project != "" {
		holdListedProject(ctx, caller.Viewer, caller.Project)
		return layerJudgement{marked: ctx}, step.ReadListedProject(ctx)
	}
	if route.IDs != nil && route.IDs.Kind == "comment" {
		if err := s.OwnerlessRefusal(ctx, q, step.Path.PathValue("id")); err != nil {
			return layerJudgement{refusal: err}, nil
		}
	}
	if err := sightClassRefusal(route, caller.Viewer); err != nil {
		return layerJudgement{refusal: err}, nil
	}
	if !sightReadsPathRow(route.Sight) || s.heldByTheHiddenTargetCheck(route) || browserRefusedLater(route, caller.Human) {
		return layerJudgement{marked: ctx}, nil
	}
	if s.sightPassesUnread(route, step.Path.PathValue("key"), caller.Actor, caller.Human, caller.Viewer, true) {
		return layerJudgement{marked: ctx}, nil
	}
	received, refusal, err := sightRowRefusal(ctx, q, route, step.Path, caller.Actor, caller.Viewer)
	if received {
		return layerJudgement{atCall: receivedMessageAtCall()}, err
	}
	if errors.Is(refusal, core.ErrLaterPost) {
		return layerJudgement{atCall: laterPostAtCall()}, err
	}
	return layerJudgement{marked: ctx, unreadable: refusal != nil}, err
}

func (s *server) readStepTargets(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (core.StepTargetRead, error) {
	document := documentRowOf(*step.Route)
	segments := strings.Split(step.Route.Pattern, "/")
	for index := 1; index < len(segments); index++ {
		of := pathObjectOf(segments[index-1], segments[index])
		if of == core.ProjectPathNoneForAPI || of == core.ProjectPathSessionForAPI && step.Route.ProjectOf != core.ProjectPathSessionForAPI {
			continue
		}
		id := step.Path.PathValue(strings.Trim(segments[index], "{}"))
		found, sees, err := core.ReadCallerRow(ctx, q, of, step.Path, caller.Viewer)
		if err != nil {
			return core.TargetUnread, err
		}
		unread := core.TargetUnread
		if of == document && readsDocumentByID(*step.Route, of) || found && !sees && step.Route.HidesRow == nil && of != document {
			unread = core.TargetUnreadInHandler
		}
		if !found || !sees {
			return unread, nil
		}
		held, err := s.stepTargetHeld(ctx, q, of, id)
		if err != nil || !held {
			return unread, err
		}
	}
	return core.ReadBodyProject(ctx, q, caller, step)
}

func (s *server) stepTargetHeld(ctx context.Context, q core.Queryer, of core.ProjectPathForAPI, value string) (bool, error) {
	switch of {
	case core.ProjectPathIssueForAPI:
		return core.IssueHeld(ctx, q, value)
	case core.ProjectPathProjectForAPI:
		_, err := s.LoadProject(ctx, q, value)
		return heldUnlessNotFound(err)
	case core.ProjectPathArtifactForAPI:
		_, err := core.LoadArtifactRowByID(ctx, q, value)
		return heldUnlessNotFound(err)
	case core.ProjectPathAskForAPI:
		return s.AskReads().In(q).Held(ctx, value)
	case core.ProjectPathCommentForAPI:
		return core.HeldV2(ctx, q, value, "comment", commentHeldSQL)
	case core.ProjectPathMessageForAPI:
		return core.HeldV2(ctx, q, value, "message", core.MessageHeldSQL)
	case core.ProjectPathResultForAPI:
		return core.HeldV2(ctx, q, value, "check result", resultHeldSQL)
	}
	return true, nil
}

func heldUnlessNotFound(err error) (bool, error) {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code.Status() == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}
