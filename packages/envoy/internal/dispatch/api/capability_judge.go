package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type plannedStep struct {
	route  *apiRoute
	path   string
	values stepPath
	body   []byte
	call   commandCall
}

type stepReason string

const (
	reasonTargetNotReadable stepReason = "TARGET_NOT_READABLE"
	reasonInputRefused      stepReason = "INPUT_REFUSED"
	reasonInputNotResolved  stepReason = "INPUT_NOT_RESOLVED"
	reasonRuleAtCall        stepReason = "RULE_AT_CALL"
)

const (
	verdictAllowed = "allowed"
	verdictDenied  = "denied"
	verdictAtCall  = "at-call"
)

type ruleAtCall struct {
	code   apicode.Code
	detail string
}

func ruleAtCallOf(code apicode.Code, detail string) *ruleAtCall {
	return &ruleAtCall{code: code, detail: detail}
}

func allowedStep() capabilityStepAnswer {
	return capabilityStepAnswer{Verdict: verdictAllowed}
}

func deniedStep(refusal handlerRefusal) capabilityStepAnswer {
	return capabilityStepAnswer{Verdict: verdictDenied, Code: refusal.code, Message: refusal.message}
}

func unreadableTargetStep() capabilityStepAnswer {
	return capabilityStepAnswer{Verdict: verdictAtCall, Reason: reasonTargetNotReadable}
}

func inputRefusedStep(refusal handlerRefusal, input string) capabilityStepAnswer {
	return capabilityStepAnswer{Verdict: verdictAtCall, Reason: reasonInputRefused, Code: refusal.code, Input: input, Message: refusal.message}
}

func inputNotResolvedStep(input, why string) capabilityStepAnswer {
	return capabilityStepAnswer{Verdict: verdictAtCall, Reason: reasonInputNotResolved, Input: input, Message: why}
}

func atCallStep(atCall *ruleAtCall) capabilityStepAnswer {
	return capabilityStepAnswer{Verdict: verdictAtCall, Reason: reasonRuleAtCall, Code: atCall.code.Name(), Message: atCall.detail}
}

type capabilityJudge func(s *server, ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error)

type judgedRoute struct {
	judge capabilityJudge
	judgeOption
}

var judgedRoutes = map[string]judgedRoute{}

type judgeOption struct {
	readsTargets bool
}

var judgeReadsTargets = judgeOption{readsTargets: true}

func declareCapabilityJudge(route string, judge capabilityJudge, options ...judgeOption) bool {
	if _, declared := judgedRoutes[route]; declared {
		panic("api: a second capability judge declared for " + route)
	}
	declared := judgedRoute{judge: judge}
	for _, option := range options {
		if option.readsTargets {
			declared.readsTargets = true
		}
	}
	judgedRoutes[route] = declared
	return true
}

var errStepTargetUnreadable = errors.New("a target of the step is missing or unreadable to its caller")

func missingRowAtCall(err error, atCall *ruleAtCall) (*ruleAtCall, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return atCall, nil
	}
	return nil, err
}

func missingTargetUnreadable(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errStepTargetUnreadable
	}
	return err
}

func (s *server) stepTargetsReadable(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) error {
	read, err := s.readStepTargets(ctx, q, caller, step)
	if err == nil && read != targetsRead {
		return errStepTargetUnreadable
	}
	return err
}

type unreadTargetQueryer struct{ authority queryer }

func (q unreadTargetQueryer) sessionAuthorityQueryer() queryer {
	return q.authority
}

func (unreadTargetQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	return refusedRow{err: errStepTargetUnreadable}
}

func (unreadTargetQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errStepTargetUnreadable
}

func (unreadTargetQueryer) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return refusedBatch{err: errStepTargetUnreadable}
}

type refusedBatch struct{ err error }

func (r refusedBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, r.err }
func (r refusedBatch) Query() (pgx.Rows, error)         { return nil, r.err }
func (r refusedBatch) QueryRow() pgx.Row                { return refusedRow(r) }
func (r refusedBatch) Close() error                     { return r.err }
func (refusedBatch) Tx() pgx.Tx                         { return nil }

var errStepReadsStandIn = errors.New("a rule of the step reads an argument that the check has no value for")

// standInQueryer refuses a read that names one of standIns, and makes every other on tx.
type standInQueryer struct {
	tx       pgx.Tx
	standIns []standIn
}

func (q standInQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if q.names(args) {
		return refusedRow{err: errStepReadsStandIn}
	}
	return q.tx.QueryRow(ctx, sql, args...)
}

func (q standInQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if q.names(args) {
		return nil, errStepReadsStandIn
	}
	return q.tx.Query(ctx, sql, args...)
}

func (q standInQueryer) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		if q.names(queued.Arguments) {
			return refusedBatch{err: errStepReadsStandIn}
		}
	}
	return q.tx.SendBatch(ctx, batch)
}

func (q standInQueryer) names(args []any) bool {
	return slices.ContainsFunc(args, func(arg any) bool {
		if pointed, held := arg.(*string); held && pointed != nil {
			arg = *pointed
		}
		sent := fmt.Sprint(arg)
		return slices.ContainsFunc(q.standIns, func(held standIn) bool { return strings.Contains(sent, held.id) })
	})
}

// indexedPathBytes is how much of indexedBytes a call's path may take: the index of the spent proofs
// also holds the proof's id and the rest of the call's address.
const indexedPathBytes = 2000

// judgeStep judges one step of a call. A step that still sends a stand-in at its end is judged only
// by the rules that do not read it: their refusal stands, and otherwise the answer is the
// stand-in's.
func (s *server) judgeStep(ctx context.Context, tx pgx.Tx, r *http.Request, caller ruleCaller, planned plannedStep, judge capabilityJudge) (capabilityStepAnswer, error) {
	step := ruleStep{route: planned.route, path: planned.values, sentPath: planned.path, body: planned.body, file: planned.call.file, standIns: planned.call.standIns, linked: planned.call.linked}
	var q queryer = tx
	if len(step.standIns) > 0 {
		q = standInQueryer{tx: tx, standIns: step.standIns}
	}
	if caller.broker && len(step.sentPath) > indexedPathBytes {
		answer := atCallStep(ruleAtCallOf(apicode.ProofStoreUnavailable,
			"the store of spent proofs keeps the call's address in an index, which may not hold one this long"))
		answer.Path = step.knownPath()
		return answer, nil
	}
	if planned.call.closing != nil {
		judge = func(*server, context.Context, queryer, ruleCaller, ruleStep) (*ruleAtCall, error) { return nil, nil }
	}
	answer, err := s.judgeRules(ctx, q, r, caller, &step, judge, routeLayerTable())
	pending := step.pending()
	if pending == nil {
		pending = planned.call.closing
	}
	refused := answer.Verdict == verdictDenied || answer.Reason == reasonTargetNotReadable || answer.Reason == reasonInputRefused
	switch {
	case errors.Is(err, errStepReadsStandIn) && pending != nil:
		answer = *pending
	case err != nil:
		return capabilityStepAnswer{}, err
	case !refused && pending != nil:
		answer = *pending
	case answer.Verdict == verdictAllowed:
		if value := step.longValue(caller.human); value != nil {
			answer = atCallStep(ruleAtCallOf(value.code,
				value.name+" may be too long for its index, and only the write finds out whether the index holds it"))
		}
	}
	if path := step.knownPath(); answer.Reason != reasonTargetNotReadable {
		answer.Path = path
	}
	return answer, nil
}

func (s *server) judgeRules(ctx context.Context, q queryer, r *http.Request, caller ruleCaller, step *ruleStep, judge capabilityJudge, layers []routeLayer) (capabilityStepAnswer, error) {
	route := step.route
	unread := false
	refused := func(err error) (capabilityStepAnswer, error) {
		if errors.Is(err, errStepReadsStandIn) {
			return capabilityStepAnswer{}, err
		}
		refusal := s.handlerRefusalOf(r, err)
		if refusal.status >= http.StatusInternalServerError {
			return capabilityStepAnswer{}, err
		}
		if leftOut := step.leftOutRefusal(err); leftOut != nil {
			if unread {
				return unreadableTargetStep(), nil
			}
			return atCallStep(&ruleAtCall{code: leftOut.code, detail: leftOut.message}), nil
		}
		return deniedStep(refusal), nil
	}
	inputRefused := func(err error) (capabilityStepAnswer, error) {
		refusal := s.handlerRefusalOf(r, err)
		if refusal.status >= http.StatusInternalServerError {
			return capabilityStepAnswer{}, err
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
		judged, err := layer.judge(s, ctx, q, caller, step, step.body)
		switch {
		case errors.Is(err, errStepTargetUnreadable):
			return unreadableTargetStep(), nil
		case err != nil:
			return capabilityStepAnswer{}, err
		case judged.refusal != nil:
			return refused(judged.refusal)
		case judged.inputRefusal != nil:
			return inputRefused(judged.inputRefusal)
		case judged.unreadInHandler:
			unread, q = true, unreadTargetQueryer{authority: q}
		case judged.unreadable, unread && judged.atCall != nil:
			return unreadableTargetStep(), nil
		case judged.atCall != nil:
			return atCallStep(judged.atCall), nil
		case judged.marked != nil:
			ctx = judged.marked
		}
	}
	atCall, err := judge(s, ctx, q, caller, *step)
	switch {
	case atCall != nil && err != nil:
		return capabilityStepAnswer{}, fmt.Errorf("the judge of %s %s answered a rule at call and an error: %w", route.Method, route.Pattern, err)
	case errors.Is(err, errStepTargetUnreadable):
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

func (s *server) judgeSight(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep, _ []byte) (layerJudgement, error) {
	route := *step.route
	if !sightHoldsNoRow(route.Sight) {
		ctx = withHeldViewer(ctx, caller.viewer)
	}
	if !holdsEveryCaller(route) && caller.project != "" {
		holdListedProject(ctx, caller.viewer, caller.project)
		return layerJudgement{marked: ctx}, nil
	}
	if route.IDs != nil && route.IDs.Kind == "comment" {
		if err := s.ownerlessRefusal(ctx, q, step.path.PathValue("id")); err != nil {
			return layerJudgement{refusal: err}, nil
		}
	}
	if err := sightClassRefusal(route, caller.viewer); err != nil {
		return layerJudgement{refusal: err}, nil
	}
	if !sightReadsPathRow(route.Sight) || s.heldByTheHiddenTargetCheck(route) || browserRefusedLater(route, caller.human) {
		return layerJudgement{marked: ctx}, nil
	}
	if s.sightPassesUnread(route, step.path.PathValue("key"), caller.actor, caller.human, caller.viewer, true) {
		return layerJudgement{marked: ctx}, nil
	}
	refusal, err := sightRowRefusal(ctx, q, route, step.path, caller.actor, caller.viewer)
	if errors.Is(refusal, errLaterPost) {
		return layerJudgement{atCall: laterPostAtCall()}, err
	}
	return layerJudgement{marked: ctx, unreadable: refusal != nil}, err
}

type stepTargetRead uint8

const (
	targetsRead stepTargetRead = iota
	targetUnread
	targetUnreadInHandler
)

func (s *server) readStepTargets(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (stepTargetRead, error) {
	document := documentRowOf(*step.route)
	segments := strings.Split(step.route.Pattern, "/")
	for index := 1; index < len(segments); index++ {
		of := pathObjectOf(segments[index-1], segments[index])
		if of == projectPathNone || of == projectPathSession && step.route.ProjectOf != projectPathSession {
			continue
		}
		id := step.path.PathValue(strings.Trim(segments[index], "{}"))
		found, sees, err := readCallerRow(ctx, q, of, step.path, caller.viewer)
		if err != nil {
			return targetUnread, err
		}
		unread := targetUnread
		if of == document && readsDocumentByID(*step.route, of) || found && !sees && step.route.HidesRow == nil && of != document {
			unread = targetUnreadInHandler
		}
		if !found || !sees {
			return unread, nil
		}
		held, err := s.stepTargetHeld(ctx, q, of, id)
		if err != nil || !held {
			return unread, err
		}
	}
	if step.route.Scope != scopeProjectInBody || step.decoded == nil {
		return targetsRead, nil
	}
	var body struct {
		Project string `json:"project"`
	}
	if json.Unmarshal(step.decoded.raw, &body) != nil {
		return targetsRead, nil
	}
	project := strings.TrimSpace(body.Project)
	if project == "" {
		return targetsRead, nil
	}
	found, sees, err := readCallerRow(ctx, q, projectPathProject, stepPath{"key": project}, caller.viewer)
	if err != nil || !found || !sees {
		return targetUnread, err
	}
	return targetsRead, nil
}

func (s *server) stepTargetHeld(ctx context.Context, q queryer, of projectPath, value string) (bool, error) {
	switch of {
	case projectPathIssue:
		return issueHeld(ctx, q, value)
	case projectPathProject:
		_, err := s.loadProject(ctx, q, value)
		return heldUnlessNotFound(err)
	case projectPathArtifact:
		_, err := loadArtifactRowByID(ctx, q, value)
		return heldUnlessNotFound(err)
	case projectPathAsk:
		return heldV2(ctx, q, value, "ask", askHeldSQL)
	case projectPathComment:
		return heldV2(ctx, q, value, "comment", commentHeldSQL)
	case projectPathMessage:
		return heldV2(ctx, q, value, "message", messageHeldSQL)
	case projectPathResult:
		return heldV2(ctx, q, value, "check result", resultHeldSQL)
	}
	return true, nil
}

func heldUnlessNotFound(err error) (bool, error) {
	var refusal *apiError
	if errors.As(err, &refusal) && refusal.code.Status() == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}
