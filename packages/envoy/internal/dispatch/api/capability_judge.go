package api

// capability_judge.go judges one step of a capability check: a binding the call takes, judged on
// the check's read-only transaction by the predicates the call's own layers run, in the order a
// request meets them (routeLayers), and then by its route's judge, which runs the handler's rules.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// plannedStep is one binding a call takes, before it is judged: its route, the path the call
// fills the route's pattern into, each wildcard's value in that path, and the body the call sends.
type plannedStep struct {
	route  *apiRoute
	path   string
	values stepPath
	body   []byte
}

// stepReason is why a step is at-call: its target is one the caller cannot read, its call's body
// is one the step's decoder refuses, or a rule applies that the check cannot judge.
type stepReason string

const (
	reasonTargetNotReadable stepReason = "TARGET_NOT_READABLE"
	reasonInputRefused      stepReason = "INPUT_REFUSED"
	reasonRuleAtCall        stepReason = "RULE_AT_CALL"
)

// The verdicts of a step.
const (
	verdictAllowed = "allowed"
	verdictDenied  = "denied"
	verdictAtCall  = "at-call"
)

// ruleAtCall is a rule the step's call meets that the check cannot judge, since only the write
// computes what it reads, or a slow or outside read decides it: the code its refusal answers, the
// words that say which, and the rule function the write calls.
type ruleAtCall struct {
	code   apicode.Code
	detail string
	rule   any
}

// ruleAtCallOf is the one constructor of a ruleAtCall.
func ruleAtCallOf(code apicode.Code, detail string, rule any) *ruleAtCall {
	return &ruleAtCall{code: code, detail: detail, rule: rule}
}

// stepVerdict is what the check answers of one step. Its zero value states nothing: judgeStep
// answers only a verdict one of the constructors below made, and fails on any other.
type stepVerdict struct {
	stated  bool
	verdict string
	reason  stepReason
	code    string
	input   string
	message string
}

// allowedStep is a step whose call no check refuses.
func allowedStep() stepVerdict {
	return stepVerdict{stated: true, verdict: verdictAllowed}
}

// deniedStep is a step whose call is refused, with the code and message the call answers.
func deniedStep(refusal handlerRefusal) stepVerdict {
	return stepVerdict{stated: true, verdict: verdictDenied, code: refusal.code, message: refusal.message}
}

// unreadableTargetStep is a step whose target is missing or one the caller cannot read. It names
// no code and no words, so it tells nothing more of the target than a missing one would.
func unreadableTargetStep() stepVerdict {
	return stepVerdict{stated: true, verdict: verdictAtCall, reason: reasonTargetNotReadable}
}

// inputRefusedStep is a step whose call's body the step's decoder refuses: the refusal, and the
// call input it names, "" where it names none.
func inputRefusedStep(refusal handlerRefusal, input string) stepVerdict {
	return stepVerdict{stated: true, verdict: verdictAtCall, reason: reasonInputRefused, code: refusal.code, input: input, message: refusal.message}
}

// atCallStep is a step whose call meets a rule the check cannot judge. Its code is that rule's, in
// /api/v2's names, where the capability route is mounted alone.
func atCallStep(atCall *ruleAtCall) stepVerdict {
	return stepVerdict{stated: true, verdict: verdictAtCall, reason: reasonRuleAtCall, code: atCall.code.Name(), message: atCall.detail}
}

// capabilityJudge runs the rules a route's handler runs, in its order, for a step judgeStep has
// held to the route's layers and whose targets the caller reads (or, for a route of
// targetsReadByJudge, whose targets it reads itself where its handler first reads): it answers
// nothing for a step its call would make, a *ruleAtCall for the first rule it cannot judge, and the
// error the write answers for the first rule that refuses, or a failure, which judgeStep tells
// apart by its status. It is registered as a method expression, such as (*server).judgeIssuePatch.
type capabilityJudge func(s *server, ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error)

// capabilityJudges is the judge of each route a capability check judges, by "<METHOD> /api/v2
// <pattern>" as the route is mounted, each declared once (declareCapabilityJudge). A step of a
// route it holds no judge for is no step but a NO_DECLARATION gap (planCapabilitySteps).
var capabilityJudges = map[string]capabilityJudge{}

// declareCapabilityJudge declares judge the judge of route, "<METHOD> /api/v2<pattern>", in a
// package-level var of the file that holds the judge, so no two families of judges edit one
// registry. It answers true, for that var, and panics for a route declared twice. The capability
// rule census reads each call from source, so route is written as a string and judge as
// (*server).<judge>.
func declareCapabilityJudge(route string, judge capabilityJudge) bool {
	if _, declared := capabilityJudges[route]; declared {
		panic("api: a second capability judge declared for " + route)
	}
	capabilityJudges[route] = judge
	return true
}

// targetsReadByJudge are the routes whose handler runs rules on its caller or its body before its
// first read, so that their call refuses on such a rule whatever its targets are: their judge reads
// the step's targets itself, after those rules (stepTargetsReadable), and judgeStep does not read
// them first. Each is declared once, in the file of its judge (declareTargetsReadByJudge).
var targetsReadByJudge = map[string]bool{}

// declareTargetsReadByJudge declares that route's judge reads its step's targets itself. It
// answers true, for a package-level var, and panics for a route declared twice.
func declareTargetsReadByJudge(route string) bool {
	if targetsReadByJudge[route] {
		panic("api: a second declaration that its judge reads the targets of " + route)
	}
	targetsReadByJudge[route] = true
	return true
}

// hiddenTargetRefusal is the step's answer for a target of a project caller does not read, as the
// call answers it: nil, so the step is at-call TARGET_NOT_READABLE, but on a route whose handler
// hides the row (rowsHiddenByHandler), for a credential that names a project, the refusal the
// handler gives that caller (hiddenRowRefusal), which is the scope gate's for an id no row has, so
// its step for a hidden row is the denial its step for a missing id is. The gate refuses such a
// caller a row of a private project it does not read first (projectScopeRefusal), so what reaches
// here is a row of a public project it does not read, as a restricted member's token meets one.
func hiddenTargetRefusal(caller ruleCaller, route *apiRoute) error {
	if caller.project == "" || !rowsHiddenByHandler[route.Method+" "+route.Pattern] {
		return nil
	}
	return outsideScopeRefusal(caller.project, caller.delegated())
}

// errStepTargetUnreadable is a judge's answer that a target of its step is missing or unreadable
// to the caller, which judgeStep answers at-call TARGET_NOT_READABLE.
var errStepTargetUnreadable = errors.New("a target of the step is missing or unreadable to its caller")

// missingRowAtCall is a judge's answer to its read of a row keyed from a row it already read, made
// as the call's write makes it: the read's pgx.ErrNoRows, which the write answers 404 NOT_FOUND,
// is atCall, the read named at-call, since the call reads the row again on its own transaction;
// any other error stands.
func missingRowAtCall(err error, atCall *ruleAtCall) (*ruleAtCall, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return atCall, nil
	}
	return nil, err
}

// stepTargetsReadable is the read of step's targets (readStepTargets) for a judge of
// targetsReadByJudge, at the place its handler first reads: errStepTargetUnreadable where the
// caller cannot read one.
func (s *server) stepTargetsReadable(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) error {
	readable, err := s.readStepTargets(ctx, q, caller, step)
	if err == nil && !readable {
		return errStepTargetUnreadable
	}
	return err
}

// judgeStep judges planned for caller on q, the check's read-only transaction: the predicates of
// the layers routeLayers wraps the route's handler in, in the order a request meets them and under
// the same conditions on the route's fields, then the read of the path's targets, where the
// handler's first read stands (the judge's own, for a route of targetsReadByJudge), then judge.
// The first refusal is the step's denial, with the code and message the call answers, in the
// version of r, the capability request (handlerRefusalOf); a refusal of the call's body is at-call
// INPUT_REFUSED, and a target the call would answer as not found, or that the caller cannot read,
// at-call TARGET_NOT_READABLE, or the denial the call answers such a target with
// (hiddenTargetRefusal). A refusal of 500 or more is no verdict but the check's own failure,
// and so is a judge that answers both a rule at call and an error.
func (s *server) judgeStep(ctx context.Context, q queryer, r *http.Request, caller ruleCaller, planned plannedStep, judge capabilityJudge) (verdict stepVerdict, err error) {
	defer func() {
		if err == nil && !verdict.stated {
			verdict, err = stepVerdict{}, fmt.Errorf("the check of %s %s stated no verdict", planned.route.Method, planned.route.Pattern)
		}
	}()
	route := planned.route
	step := ruleStep{route: route, path: planned.values}
	refused := func(err error) (stepVerdict, error) {
		refusal := s.handlerRefusalOf(r, err)
		if refusal.status >= http.StatusInternalServerError {
			return stepVerdict{}, err
		}
		return deniedStep(refusal), nil
	}
	inputRefused := func(err error) (stepVerdict, error) {
		refusal := s.handlerRefusalOf(r, err)
		if refusal.status >= http.StatusInternalServerError {
			return stepVerdict{}, err
		}
		var member *bodyInputRefusal
		input := ""
		if errors.As(err, &member) {
			input = member.input
		}
		return inputRefusedStep(refusal, input), nil
	}
	if err := limitedTokenRefusal(caller.credential, limitedTokenFactsOf(route), s.limitedTokenMessages()); err != nil {
		return refused(err)
	}
	if len(route.OAuthScopes) > 0 {
		if err := routeScopeRefusal(caller.credential, route.OAuthScopes); err != nil {
			return refused(err)
		}
	}
	readable, err := s.resolveStepPrefixes(ctx, q, caller, &step)
	if err != nil {
		return refused(err)
	}
	if !readable {
		return unreadableTargetStep(), nil
	}
	if route.Method != http.MethodGet {
		if err := signInRefusal(caller.actor, caller.broker); err != nil {
			return refused(err)
		}
		if err := sessionScopeRefusal(caller.session, route, step.path); err != nil {
			return refused(err)
		}
		if err := s.projectScopeRefusal(ctx, q, caller.project, caller.credential, caller.readsProjects, route, step.path); err != nil {
			return refused(err)
		}
	}
	if route.decoded() {
		step.decoded = &v2Request{}
		switch route.Body.Kind {
		case bodyJSON, bodyStateUnion, bodyKindUnion:
			if caller.delegated() && route.Delegation != "" {
				// The delegation's layer reads and decodes a delegated write's body itself, before
				// the body layer, which then reads nothing (gateDelegatedWrite, readV2Body).
				decoded, delivery, decodeErr, err := s.delegatedWriteRefusal(ctx, q, caller.project, caller.actor.ID, route, step.path, planned.body)
				switch {
				case decodeErr != nil:
					return inputRefused(decodeErr)
				case err != nil:
					return refused(err)
				case delivery != nil:
					return atCallStep(ruleAtCallOf(apicode.DelegationOnlyToken,
						"the delivery names another session, and only the Envoy listener says whether this subject holds the message's role or replaced that session", delegatedReplierRefusal)), nil
				}
				step.decoded = decoded
			} else {
				decoded, err := decodeV2Body(route, step.path, planned.body)
				if err != nil {
					return inputRefused(err)
				}
				step.decoded = decoded
			}
		}
		if err := credentialCreationStateRefusal(caller.credential, route, step.decoded); err != nil {
			return refused(err)
		}
		if err := approveOnlyStateRefusal(caller.credential, route, step.decoded); err != nil {
			return refused(err)
		}
		if err := authorityRefusal(caller.credential, caller.session, route, step.path, step.decoded); err != nil {
			return refused(err)
		}
	}
	if route.RefusesClosedOwner {
		readable, err := s.closedOwnerRefusal(ctx, q, caller.readsProjects, route, step.path)
		if err != nil {
			return refused(err)
		}
		if !readable {
			return unreadableTargetStep(), nil
		}
	}
	if keyedMethod(*route) {
		// The going call sends no Idempotency-Key (GoingCaller.Do), so the step is judged as the
		// unkeyed request it is.
		if err := s.approveOnlyAskAnswerRefusal(ctx, q, caller.credential, false, route, step.path); err != nil {
			return refused(err)
		}
	}
	if route.decoded() && route.Body.Kind == bodyUpload {
		decoded, err := decodeV2Body(route, step.path, planned.body)
		if err != nil {
			return inputRefused(err)
		}
		step.decoded = decoded
	}
	if !targetsReadByJudge[route.Method+" "+route.Pattern] {
		readable, err = s.readStepTargets(ctx, q, caller, step)
		if err != nil {
			return refused(err)
		}
		if !readable {
			return unreadableTargetStep(), nil
		}
	}
	atCall, err := judge(s, ctx, q, caller, step)
	switch {
	case atCall != nil && err != nil:
		return stepVerdict{}, fmt.Errorf("the judge of %s %s answered a rule at call and an error: %w", route.Method, route.Pattern, err)
	case errors.Is(err, errStepTargetUnreadable):
		return unreadableTargetStep(), nil
	case err != nil:
		return refused(err)
	case atCall != nil:
		return atCallStep(atCall), nil
	}
	return allowedStep(), nil
}

// stepTargetPaths are the objects a step's path can name whose read the call's handler makes
// first, by the collection before the wildcard that names each.
var stepTargetPaths = map[string]projectPath{
	"issues":    projectPathIssue,
	"projects":  projectPathProject,
	"artifacts": projectPathArtifact,
	"asks":      projectPathAsk,
	"comments":  projectPathComment,
	"messages":  projectPathMessage,
	"results":   projectPathResult,
}

// readStepTargets reads the targets of step on q as its call's handler first reads them, and
// answers whether caller reads each: every object the path names (stepTargetPaths), the rows a
// body names that its call answers as not found (stepBodyTargets), and the project a body names
// for a write of one (scopeProjectInBody), read as the handler reads it but with no lock. Each
// object's project is read first, through the project check's resolver, and
// one of a project the caller does not read now (viewerReads) is unreadable: for a document, the
// hidden-document rule (withinSeenDocument), before any read that could answer 410 or 400. Then
// whether the object exists is read through its handler's own read (stepTargetHeld), and one no
// row holds is unreadable as well. A route whose write is appended to a second project
// (secondProjectResolverFor: a retraction's, to its check's issue) is unreadable where the caller
// does not read that project either, as its handler answers it (requireReadResultV2). A target of a
// project the caller does not read is answered hiddenTargetRefusal's denial where it gives one. An
// object of no project is readable here, and the rules its handler holds it to are its judge's. A
// failed read is its error.
func (s *server) readStepTargets(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (readable bool, err error) {
	segments := strings.Split(step.route.Pattern, "/")
	for index := 1; index < len(segments); index++ {
		name, wildcard := strings.CutPrefix(segments[index], "{")
		of, named := stepTargetPaths[segments[index-1]]
		if !wildcard || !named {
			continue
		}
		resolve, _ := s.resolverOf(of)
		project, _, err := resolve(ctx, q, step.path)
		if err != nil {
			return false, err
		}
		if project != "" && !viewerReads(caller.viewer, project) {
			return false, hiddenTargetRefusal(caller, step.route)
		}
		held, err := s.stepTargetHeld(ctx, q, of, step.path.PathValue(strings.TrimSuffix(name, "}")))
		if err != nil || !held {
			return false, err
		}
	}
	if second := s.secondProjectResolverFor(*step.route); second != nil {
		project, _, err := second(ctx, q, step.path)
		if err != nil {
			return false, err
		}
		if project != "" && !viewerReads(caller.viewer, project) {
			return false, hiddenTargetRefusal(caller, step.route)
		}
	}
	if read, declared := stepBodyTargets[step.route.Method+" "+step.route.Pattern]; declared && step.decoded != nil {
		if readable, err := read(s, ctx, q, caller, step); err != nil || !readable {
			return false, err
		}
	}
	if step.route.Scope != scopeProjectInBody || step.decoded == nil {
		return true, nil
	}
	var body struct {
		Project string `json:"project"`
	}
	if json.Unmarshal(step.decoded.raw, &body) != nil || body.Project == "" {
		return true, nil
	}
	_, found, err := projectVisibility(ctx, q, body.Project)
	if err != nil {
		return false, err
	}
	return found && viewerReads(caller.viewer, body.Project), nil
}

// stepBodyTargetRead answers whether caller reads the rows step's body names that its call
// answers as not found, read as the call reads them; any other refusal of those reads is the
// route's judge's to answer.
type stepBodyTargetRead func(s *server, ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (bool, error)

// stepBodyTargets is the read of the body-named targets of each route that has them, by "<METHOD>
// /api/v2<pattern>", each declared once (declareStepBodyTargets): a target a body names is read
// where a path's is, so a missing one and one the caller may not see answer alike.
var stepBodyTargets = map[string]stepBodyTargetRead{}

// declareStepBodyTargets declares read the read of route's body-named targets, in a package-level
// var of the file that holds the route's judge. It answers true, for that var, and panics for a
// route declared twice.
func declareStepBodyTargets(route string, read stepBodyTargetRead) bool {
	if _, declared := stepBodyTargets[route]; declared {
		panic("api: a second read of body-named targets declared for " + route)
	}
	stepBodyTargets[route] = read
	return true
}

// stepTargetHeld is whether the object of kind of that a path names by value exists, read on q
// through the read its routes' handlers make first: an issue's (requireIssueV2), a project's
// (requireProjectV2), a document's by its id (loadArtifactRowByID), and an ask's, a comment's, a
// message's and a check result's (requireHeldV2). An id that is no uuid is held by none of them and
// costs no statement.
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

// heldUnlessNotFound is a read's answer as whether the row it read exists: its 404 is a row no one
// holds, and any other error the read's failure.
func heldUnlessNotFound(err error) (bool, error) {
	var refusal *apiError
	if errors.As(err, &refusal) && refusal.code.Status() == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}
