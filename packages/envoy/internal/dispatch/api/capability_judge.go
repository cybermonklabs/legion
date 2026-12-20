package api

// capability_judge.go judges one step of a capability check: a binding the call takes, judged on
// the check's read-only transaction by the judges of the layers the call meets, in the order a
// request meets them (routeLayerTable), and then by its route's judge, which runs the handler's
// rules.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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

// missingTargetUnreadable is a judge's answer to its read of a row its step's path names, made as
// the call's write makes it: the read's pgx.ErrNoRows, which the write answers as not found, is
// errStepTargetUnreadable, so a missing row and one the caller may not read answer alike, as
// readStepTargets answers them; any other error stands.
func missingTargetUnreadable(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errStepTargetUnreadable
	}
	return err
}

// stepTargetsReadable is the read of step's targets (readStepTargets) for a judge of
// targetsReadByJudge, at the place its handler first reads: errStepTargetUnreadable where the
// caller cannot read one.
func (s *server) stepTargetsReadable(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) error {
	read, err := s.readStepTargets(ctx, q, caller, step)
	if err == nil && read != targetsRead {
		return errStepTargetUnreadable
	}
	return err
}

// unreadTargetQueryer is the queryer a route's judge runs on for a step whose target its caller
// cannot read and whose call reads that target only inside its handler (targetUnreadInHandler).
// Each statement answers errStepTargetUnreadable, so a refusal the judge makes before its first
// read is the step's denial, as the handler makes it before its own, and every rule that reads
// comes after the target's verdict.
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

// unreadTargetBatch is unreadTargetQueryer's answer to a batch: each of its results answers
// errStepTargetUnreadable, and it begins no transaction.
type unreadTargetBatch struct{}

func (unreadTargetBatch) Exec() (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errStepTargetUnreadable
}
func (unreadTargetBatch) Query() (pgx.Rows, error) { return nil, errStepTargetUnreadable }
func (unreadTargetBatch) QueryRow() pgx.Row        { return refusedRow{err: errStepTargetUnreadable} }
func (unreadTargetBatch) Close() error             { return errStepTargetUnreadable }
func (unreadTargetBatch) Tx() pgx.Tx               { return nil }

// judgeStep judges planned for caller on q, the check's read-only transaction: the judge of each
// row of routeLayerTable that applies to the route, in the table's order, which is the order a
// request meets the layers routeLayers wraps the route's handler in from the same rows, then judge.
// The innermost row's judge reads the path's targets where the handler's first read stands (the
// judge's own, for a route of targetsReadByJudge). The first refusal is the step's denial, with
// the code and message the call answers, in the version of r, the capability request
// (handlerRefusalOf); a refusal of the call's body is at-call INPUT_REFUSED, and a target the call
// would answer as not found, or that the caller cannot read, at-call TARGET_NOT_READABLE. A target
// whose call reads it only inside its handler (targetUnreadInHandler) is judged after the judge's
// rules that read nothing, as the handler runs them first: the judge runs on unreadTargetQueryer,
// and only a refusal it makes before its first read comes before that verdict. A refusal of 500 or
// more is no verdict but the check's own failure, and so is a judge that answers both a rule at
// call and an error.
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
			return stepVerdict{}, err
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
	case unread:
		return unreadableTargetStep(), nil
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

// stepTargetRead is readStepTargets' answer: whether the caller reads each target of a step, and
// of one it does not, where the step's call answers it.
type stepTargetRead uint8

const (
	// targetsRead is every target read by the caller.
	targetsRead stepTargetRead = iota
	// targetUnread is a target the call answers as not found before its handler runs a rule of
	// its own: at a layer, at the handler's first statement, or at the read that finds no row.
	targetUnread
	// targetUnreadInHandler is a target the call answers only inside its handler, after the rules
	// its handler runs first: a row of a project the caller does not read on a route that hides
	// no such row from its handler, and a document, hidden or missing, that its handler reads by
	// its id, which answers both as a missing one (withinSeenDocument).
	targetUnreadInHandler
)

// readStepTargets reads the targets of step on q as its call's handler first reads them, and
// answers whether caller reads each, and of one it does not, where the call answers it
// (stepTargetRead): every object the path names (stepTargetPaths), the rows a body names that its
// call answers as not found (stepBodyTargets), and the project a body names for a write of one
// (scopeProjectInBody), read as the handler reads it but with no lock. Each
// object's project is read first, through the project check's resolver, and one of a project the
// caller does not read now (viewerReads) is unreadable: for a document, the hidden-document rule
// (withinSeenDocument), before any read that could answer 410 or 400. A result's project is its
// check's issue's, as its handler reads it (requireReadResultV2). On a route whose handler hides a
// row its caller may not read (rowsHiddenByHandler), the caller is read as that handler reads it
// (hiddenRowViewer): a credential that readsAsItsPerson, as its person; and a row of no project is
// unreadable where access's rule of its conversation does not admit the caller
// (rowOfNoProjectReadable), as the handler hides it (callerReadsRow). Then whether the object
// exists is read through its handler's own read (stepTargetHeld), and one no row holds is
// unreadable as well. An object of no project is readable on every other route, and the rules its
// handler holds it to are its judge's. A failed read is its error, and it answers nothing else.
// Only a path's object is answered inside the handler (targetUnreadInHandler); every other target
// is answered where it is read.
func (s *server) readStepTargets(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (stepTargetRead, error) {
	route := step.route.Method + " " + step.route.Pattern
	_, hides := rowsHiddenByHandler[route]
	viewer := caller.viewer
	if hides && readsAsItsPerson(caller.credential) {
		var err error
		if viewer, err = access.RecordedViewer(asof.WithoutCut(ctx), q, caller.actor); err != nil {
			return targetUnread, err
		}
	}
	document := documentPathOf(*step.route)
	segments := strings.Split(step.route.Pattern, "/")
	for index := 1; index < len(segments); index++ {
		name, wildcard := strings.CutPrefix(segments[index], "{")
		of, named := stepTargetPaths[segments[index-1]]
		if !wildcard || !named {
			continue
		}
		project, _, err := s.rowProjectResolver(of)(ctx, q, step.path)
		if err != nil {
			return targetUnread, err
		}
		unread := targetUnread
		if of == document && readsDocumentByID(*step.route, of) {
			unread = targetUnreadInHandler
		}
		id := step.path.PathValue(strings.TrimSuffix(name, "}"))
		switch {
		case project != "" && !viewerReads(viewer, project) && !hides && of != document:
			return targetUnreadInHandler, nil
		case project != "" && !viewerReads(viewer, project):
			return unread, nil
		case project == "" && hides:
			if readable, err := rowOfNoProjectReadable(ctx, q, of, id, viewer); err != nil || !readable {
				return targetUnread, err
			}
		}
		held, err := s.stepTargetHeld(ctx, q, of, id)
		if err != nil || !held {
			return unread, err
		}
	}
	if read, declared := stepBodyTargets[route]; declared && step.decoded != nil {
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
	if json.Unmarshal(step.decoded.raw, &body) != nil || body.Project == "" {
		return targetsRead, nil
	}
	_, found, err := projectVisibility(ctx, q, body.Project)
	if err != nil {
		return targetUnread, err
	}
	if found && viewerReads(caller.viewer, body.Project) {
		return targetsRead, nil
	}
	return targetUnread, nil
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

// stepTargetHeld is whether the object of kind of that a path names by value exists, read on q:
// an issue's as its handlers read it (requireIssueV2), a project's (requireProjectV2), a
// document's by its id (loadArtifactRowByID), an ask's, a comment's and a message's (requireHeldV2),
// and a check result's (resultHeldRead). A route that hides a row its caller may not read answers a
// missing one in that read check (requireCallerReads). An id that is no uuid is held by none of
// them and costs no statement.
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
