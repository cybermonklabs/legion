package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type plannedStep struct {
	route  *apiRoute
	path   string
	values stepPath
	body   []byte
}

type stepReason string

const (
	reasonTargetNotReadable stepReason = "TARGET_NOT_READABLE"
	reasonInputRefused      stepReason = "INPUT_REFUSED"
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
	bodyTargets  stepBodyTargetRead
}

var judgeReadsTargets = judgeOption{readsTargets: true}

func readsBodyTargets(read stepBodyTargetRead) judgeOption {
	return judgeOption{bodyTargets: read}
}

func declareCapabilityJudge(route string, judge capabilityJudge, options ...judgeOption) bool {
	if _, declared := judgedRoutes[route]; declared {
		panic("api: a second capability judge declared for " + route)
	}
	declared := judgedRoute{judge: judge}
	for _, option := range options {
		if option.readsTargets {
			declared.readsTargets = true
		}
		if option.bodyTargets != nil {
			declared.bodyTargets = option.bodyTargets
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

type unreadTargetQueryer struct{}

func (unreadTargetQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	return refusedRow{err: errStepTargetUnreadable}
}

func (unreadTargetQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errStepTargetUnreadable
}

func (unreadTargetQueryer) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return unreadTargetBatch{}
}

type unreadTargetBatch struct{}

func (unreadTargetBatch) Exec() (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errStepTargetUnreadable
}
func (unreadTargetBatch) Query() (pgx.Rows, error) { return nil, errStepTargetUnreadable }
func (unreadTargetBatch) QueryRow() pgx.Row        { return refusedRow{err: errStepTargetUnreadable} }
func (unreadTargetBatch) Close() error             { return errStepTargetUnreadable }
func (unreadTargetBatch) Tx() pgx.Tx               { return nil }

func (s *server) judgeStep(ctx context.Context, q queryer, r *http.Request, caller ruleCaller, planned plannedStep, judge capabilityJudge) (capabilityStepAnswer, error) {
	route := planned.route
	step := ruleStep{route: route, path: planned.values}
	refused := func(err error) (capabilityStepAnswer, error) {
		refusal := s.handlerRefusalOf(r, err)
		if refusal.status >= http.StatusInternalServerError {
			return capabilityStepAnswer{}, err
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
	unread := false
	for _, layer := range routeLayerTable {
		if !layer.applies(route) {
			continue
		}
		judged, err := layer.judge(s, ctx, q, caller, &step, planned.body)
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
			unread, q = true, unreadTargetQueryer{}
		case judged.unreadable, unread && judged.atCall != nil:
			return unreadableTargetStep(), nil
		case judged.atCall != nil:
			return atCallStep(judged.atCall), nil
		case judged.marked != nil:
			ctx = judged.marked
		}
	}
	atCall, err := judge(s, ctx, q, caller, step)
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
	if route.Sight != sightOwn && route.Sight != sightDeployment {
		ctx = withHeldViewer(ctx, caller.viewer)
	}
	if !holdsEveryCaller(route) && caller.project != "" {
		holdListedProject(ctx, caller.viewer, caller.project)
		return layerJudgement{marked: ctx}, nil
	}
	if err := sightClassRefusal(route, caller.viewer); err != nil {
		return layerJudgement{refusal: err}, nil
	}
	if route.Sight != sightPath || s.heldByTheHiddenTargetCheck(route) {
		return layerJudgement{marked: ctx}, nil
	}
	refusal, err := sightRowRefusal(ctx, q, step.route, step.path, sightRead{
		signIn: caller.human,
		viewer: func() (model.Viewer, bool, error) { return caller.viewer, true, nil },
		adminReaches: func(viewer model.Viewer) bool {
			return adminReachesCaller(viewer, caller.actor, caller.human, step.path.PathValue("key"), s.deps.Admins)
		},
		accessAccount: func() bool { return s.accessAccountActor(caller.actor) },
		rowViewer:     func(model.Viewer) (model.Viewer, error) { return caller.rowViewer(ctx, q) },
	})
	return layerJudgement{marked: ctx, unreadable: refusal != nil}, err
}

type stepTargetRead uint8

const (
	// These positions preserve rules a handler runs before its first target read.
	targetsRead stepTargetRead = iota
	targetUnread
	targetUnreadInHandler
)

func (s *server) readStepTargets(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (stepTargetRead, error) {
	route := step.route.Method + " " + step.route.Pattern
	viewer, err := caller.rowViewer(ctx, q)
	if err != nil {
		return targetUnread, err
	}
	document := documentRowOf(*step.route)
	segments := strings.Split(step.route.Pattern, "/")
	for index := 1; index < len(segments); index++ {
		of := pathObjectOf(segments[index-1], segments[index])
		if of == projectPathNone || of == projectPathSession && step.route.ProjectOf != projectPathSession {
			continue
		}
		id := step.path.PathValue(strings.Trim(segments[index], "{}"))
		found, sees, err := readSightRow(ctx, q, of, step.path, viewer)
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
	if read := judgedRoutes[route].bodyTargets; read != nil && step.decoded != nil {
		if readable, err := read(s, ctx, q, caller, step); err != nil || !readable {
			return targetUnread, err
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
	_, found, err := projectVisibility(ctx, q, project)
	if err != nil {
		return targetUnread, err
	}
	if found && viewerReads(caller.viewer, project) {
		return targetsRead, nil
	}
	return targetUnread, nil
}

type stepBodyTargetRead func(s *server, ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (bool, error)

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
		return heldV2(ctx, q, value, "ask", askHeldRead)
	case projectPathComment:
		return heldV2(ctx, q, value, "comment", commentHeldRead)
	case projectPathMessage:
		return heldV2(ctx, q, value, "message", messageHeldRead)
	case projectPathResult:
		return heldV2(ctx, q, value, "check result", resultHeldRead)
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
