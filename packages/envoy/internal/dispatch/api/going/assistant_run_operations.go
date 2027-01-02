package going

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/assistantruns"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// AssistantRunOperations binds the operations on questions and runs to handlers that run on the server that
// server answers.
func AssistantRunOperations(server func() *core.Server) []routing.Binding {
	handle := assistantRuns{server}
	return []routing.Binding{
		routing.Bind(assistantruns.Create, handle.create, routing.Hooks{}),
		routing.Bind(assistantruns.Read, handle.read, routing.Hooks{}),
		routing.Bind(assistantruns.Change, handle.change, routing.Hooks{AuthorizeStoredSuccess: handle.keptChange}),
		routing.Bind(assistantruns.ReviewPlan, handle.reviewPlan, routing.Hooks{
			AuthorizeRequestKey:    handle.authorizeReview,
			AuthorizeStoredSuccess: handle.keptReview,
		}),
		routing.Bind(assistantruns.Reverse, handle.reverse, routing.Hooks{
			AuthorizeRequestKey:    handle.authorizeReversal,
			AuthorizeStoredSuccess: handle.keptReversal,
		}),
	}
}

type assistantRuns struct{ server func() *core.Server }

func (h assistantRuns) going() *Server { return Of(h.server()) }

// assistantCall is a request as the functions that the old routes share read it: sent holds its context and its headers.
type assistantCall struct {
	sent    *http.Request
	callers routing.Callers
}

func callOf(ctx context.Context, request *routing.Request) assistantCall {
	return assistantCall{sent: (&http.Request{Header: request.Headers}).WithContext(ctx), callers: request.Callers}
}

func handledCall(ctx context.Context) assistantCall {
	request, _ := routing.RequestOf(ctx)
	return callOf(ctx, request)
}

func (call assistantCall) admitted() (model.Actor, error) {
	caller, _, err := call.callers.Admitted()
	if err != nil {
		return model.Actor{}, err
	}
	return caller.(model.Actor), nil
}

// person is the acting person with the credential that they act with, by which a run is judged.
func (call assistantCall) person() (model.Actor, error) {
	acting, err := call.callers.Person()
	if err != nil {
		return model.Actor{}, err
	}
	caller, err := call.admitted()
	if err != nil {
		return model.Actor{}, err
	}
	person := acting.(model.Actor)
	person.Credential = caller.Credential
	return person, nil
}

// ownRun is the run that named names and its reader. A caller with no person scope reads no run, and is told what
// an id that nothing has is told.
func (call assistantCall) ownRun(named string) (id string, person model.Actor, err error) {
	caller, err := call.admitted()
	if err != nil {
		return "", model.Actor{}, err
	}
	if core.RouteScopeRefusal(caller.Credential, routing.Scopes{model.ScopePerson}) != nil {
		return "", model.Actor{}, goingRunNotFound()
	}
	if person, err = call.person(); err != nil {
		return "", model.Actor{}, err
	}
	id, err = namedGoingRun(named)
	return id, person, err
}

// signedRun is the run that named names, and the person whose sign-in reviews or reverses it.
func (call assistantCall) signedRun(named string) (id string, person model.Actor, signIn core.GoingGrant, err error) {
	if person, err = call.person(); err != nil {
		return "", model.Actor{}, core.GoingGrant{}, err
	}
	if id, err = namedGoingRun(named); err != nil {
		return "", model.Actor{}, core.GoingGrant{}, err
	}
	signIn, err = grantedRun(call.sent.Context())
	return id, person, signIn, err
}

// atFinalAddress gives what is wrong in a request the one code of that case, and a stored document that cannot be read
// the code of a document. The old addresses share the functions that refuse, and keep codes of their own.
func atFinalAddress(err error) error {
	if errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, pmdoc.ErrBlockPointer) {
		return core.Errorf(apicode.DocSchema, "%s", err.Error())
	}
	refused, isRefusal := errors.AsType[*apicode.Refused](err)
	switch {
	case isRefusal && (refused.Code == apicode.GoingInput || refused.Code == apicode.InvalidProject):
		return core.Errorf(apicode.InvalidInput, "%s", refused.Message)
	case isRefusal && refused.Code == apicode.GoingPlanReviewInput:
		return core.InputErrorf("rows", apicode.InvalidInput, "rows: %s", refused.Message)
	}
	return err
}

func bodyOfReversal(sent []byte) error {
	return core.Errorf(apicode.InvalidInput, "body: a reversal takes none, and the request sent %.100q", sent)
}

func (h assistantRuns) create(ctx context.Context, in *assistantruns.CreateInput) (*assistantruns.Answer, error) {
	start := h.ask
	if in.Body.Kind == assistantruns.KindRun {
		start = h.queue
	}
	answer, err := start(ctx, handledCall(ctx), in.Body)
	if err != nil {
		return nil, atFinalAddress(err)
	}
	return &assistantruns.Answer{Body: answer}, nil
}

func (h assistantRuns) ask(ctx context.Context, call assistantCall, body assistantruns.NewAssistantRun) (assistantruns.AssistantRun, error) {
	if body.NewIssue || body.Level != "" || body.Mode != "" || body.Line != "" || body.Continues != "" {
		return assistantruns.AssistantRun{}, core.Errorf(apicode.InvalidInput, "new_issue, level, mode, line and continues are for the kind run")
	}
	caller, err := call.admitted()
	if err != nil {
		return assistantruns.AssistantRun{}, err
	}
	asked, err := h.going().askGoingQuestion(ctx, caller, core.ProjectOfCaller(call.sent, caller), searchorigin.ForAnswerRun(call.sent),
		createGoingRequestInput{Words: body.Words, Project: body.Project, Context: (*goingContextInput)(body.Context)})
	if err != nil {
		return assistantruns.AssistantRun{}, err
	}
	return withBuiltWords(call, questionAnswer(asked, nil)), nil
}

func (h assistantRuns) queue(ctx context.Context, call assistantCall, body assistantruns.NewAssistantRun) (assistantruns.AssistantRun, error) {
	if body.Project != "" {
		return assistantruns.AssistantRun{}, core.InputErrorf("project", apicode.InvalidInput, "project is for the kind question: a run names its project in context")
	}
	if body.NewIssue && body.Level != "" && body.Level != "fast" {
		return assistantruns.AssistantRun{}, core.InputErrorf("level", apicode.InvalidInput, "level is fast for a run that files an issue")
	}
	grant, err := grantedRun(ctx)
	if err != nil {
		return assistantruns.AssistantRun{}, err
	}
	person, err := call.person()
	if err != nil {
		return assistantruns.AssistantRun{}, err
	}
	input := goingRunInput{Words: body.Words, Context: (*goingContextInput)(body.Context), Level: body.Level, Mode: body.Mode, Continues: body.Continues, Line: body.Line}
	if body.NewIssue {
		input.Kind = goingRunNewIssue
	}
	started, err := h.going().queueGoingRun(ctx, person, grant, searchorigin.ForAnswerRun(call.sent), input)
	if err != nil {
		return assistantruns.AssistantRun{}, err
	}
	return withBuiltWords(call, runAnswer(goingRunWithPlan{Run: started})), nil
}

func withBuiltWords(call assistantCall, answer assistantruns.AssistantRun) assistantruns.AssistantRun {
	texttrees.ShapeBuilt(texttrees.Wanted(call.sent), func(reader *texttrees.Reader) { reader.Text(&answer.WordsTree, answer.Words) })
	return answer
}

func (h assistantRuns) withReadWords(ctx context.Context, call assistantCall, answer assistantruns.AssistantRun) assistantruns.AssistantRun {
	reader := h.going().ReadDisplayTrees(ctx, texttrees.Wanted(call.sent))
	reader.Text(&answer.WordsTree, answer.Words)
	reader.Resolve()
	return answer
}

func keptRun(stored []byte) (assistantruns.AssistantRun, error) {
	var kept assistantruns.AssistantRun
	if err := json.Unmarshal(stored, &kept); err != nil {
		return assistantruns.AssistantRun{}, fmt.Errorf("decode the kept answer of a question or a run: %w", err)
	}
	return kept, nil
}

func (h assistantRuns) ownQuestion(ctx context.Context, call assistantCall, named string) (GoingRequest, error) {
	caller, err := call.admitted()
	if err != nil {
		return GoingRequest{}, err
	}
	question, err := h.going().ownGoingRequest(ctx, named, caller)
	if errors.Is(err, pgx.ErrNoRows) {
		err = goingRunNotFound()
	}
	return question, err
}

func (h assistantRuns) read(ctx context.Context, in *assistantruns.ReadInput) (*routing.JSONOrEvents[assistantruns.AssistantRun], error) {
	call, events := handledCall(ctx), routing.AsksEvents(ctx)
	caller, err := call.admitted()
	if err != nil {
		return nil, err
	}
	// The stream of a question can store its ending, so no question is given to a credential that only reads. Such a
	// credential gets the same answer for a question as for an id that nothing has, without a look for one.
	if token := caller.Credential; token != nil && (token.ReadOnly || token.Delegated) {
		return h.readRun(ctx, call, in.ID, events)
	}
	question, err := h.ownQuestion(ctx, call, in.ID)
	refused, isRefusal := errors.AsType[*apicode.Refused](err)
	switch {
	case isRefusal && refused.Code == apicode.GoingRunNotFound:
		return h.readRun(ctx, call, in.ID, events)
	case err != nil:
		return nil, err
	case events:
		return h.questionEvents(call, question)
	}
	withdrawn, err := h.going().goingRequestWithdrawnAt(ctx, question.ID)
	if err != nil {
		return nil, err
	}
	return routing.AsJSON(h.withReadWords(ctx, call, questionAnswer(question, withdrawn))), nil
}

func (h assistantRuns) readRun(ctx context.Context, call assistantCall, named string, events bool) (*routing.JSONOrEvents[assistantruns.AssistantRun], error) {
	id, person, err := call.ownRun(named)
	if err != nil {
		return nil, err
	}
	if events {
		return h.runEvents(ctx, id, person)
	}
	answer, err := h.runNow(ctx, call, id, person)
	if err != nil {
		return nil, err
	}
	return routing.AsJSON(answer), nil
}

func (h assistantRuns) runNow(ctx context.Context, call assistantCall, id string, person model.Actor) (assistantruns.AssistantRun, error) {
	run, err := h.going().readGoingRunWithPlan(ctx, id, person)
	if err != nil {
		return assistantruns.AssistantRun{}, err
	}
	return h.withReadWords(ctx, call, runAnswer(run)), nil
}

func (h assistantRuns) questionEvents(call assistantCall, question GoingRequest) (*routing.JSONOrEvents[assistantruns.AssistantRun], error) {
	caller, err := call.admitted()
	if err != nil {
		return nil, err
	}
	return h.events(question.ID, shortCardPerson(question.Author), func(s *Server, w http.ResponseWriter, r *http.Request) {
		s.sendGoingAnswer(w, r, question, caller)
	})
}

func (h assistantRuns) runEvents(ctx context.Context, id string, person model.Actor) (*routing.JSONOrEvents[assistantruns.AssistantRun], error) {
	if err := h.going().ownGoingRun(ctx, id, person); err != nil {
		return nil, err
	}
	return h.events(id, model.CanonicalLogin(person.ID), func(s *Server, w http.ResponseWriter, r *http.Request) {
		s.sendGoingRunFrames(w, r, id, person)
	})
}

func (h assistantRuns) events(id, login string, send func(*Server, http.ResponseWriter, *http.Request)) (*routing.JSONOrEvents[assistantruns.AssistantRun], error) {
	s := h.going()
	release, refusal := s.GoingReaders.Admit(id, login)
	if refusal != "" {
		return nil, core.Errorf(apicode.GoingRunReadersFull, "%s", refusal)
	}
	return routing.AsEvents[assistantruns.AssistantRun](func(w http.ResponseWriter, r *http.Request) {
		defer release()
		w.Header().Set("Cache-Control", "no-store")
		send(s, w, r)
	}), nil
}

func (h assistantRuns) change(ctx context.Context, in *assistantruns.ChangeInput) (*assistantruns.Answer, error) {
	call := handledCall(ctx)
	if in.Body.State == assistantruns.StateWithdrawn {
		answer, err := h.withdraw(ctx, call, in.ID, in.Body.Reason)
		if err != nil {
			return nil, err
		}
		return &assistantruns.Answer{Body: answer}, nil
	}
	if in.Body.Reason != "" {
		return nil, core.InputErrorf("reason", apicode.InvalidInput, "reason is for the state withdrawn: a run that is stopped has none")
	}
	id, person, err := call.ownRun(in.ID)
	if err != nil {
		return nil, err
	}
	if err := h.going().stopGoingRun(ctx, id, person); err != nil {
		return nil, err
	}
	answer, err := h.runNow(ctx, call, id, person)
	if err != nil {
		return nil, err
	}
	return &assistantruns.Answer{Body: answer}, nil
}

func (h assistantRuns) withdraw(ctx context.Context, call assistantCall, named, reason string) (assistantruns.AssistantRun, error) {
	question, err := h.ownQuestion(ctx, call, named)
	if err != nil {
		return assistantruns.AssistantRun{}, err
	}
	withdrawn, err := h.going().cancelGoingRun(ctx, question.ID, goingCancelEndings[reason])
	if errors.Is(err, pgx.ErrNoRows) {
		return assistantruns.AssistantRun{}, goingRunNotFound()
	}
	if err != nil {
		return assistantruns.AssistantRun{}, err
	}
	return h.withReadWords(ctx, call, questionAnswer(question, &withdrawn)), nil
}

// keptChange holds the repeat of a stop to who may read the run now. Its kept answer holds the run's plan, with the
// titles of the items that it changes, so a caller from whom a row can be hidden gets the run as it is now.
func (h assistantRuns) keptChange(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	kept, err := keptRun(stored)
	if err != nil || kept.Kind == assistantruns.KindQuestion {
		return stored, err
	}
	call := callOf(ctx, request)
	id, person, err := call.ownRun(kept.ID)
	if err != nil {
		return nil, err
	}
	viewer, err := request.Callers.Viewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer.(model.Viewer)) {
		return stored, nil
	}
	answer, err := h.runNow(ctx, call, id, person)
	if err != nil {
		return nil, err
	}
	return json.Marshal(answer)
}

func (h assistantRuns) reviewPlan(ctx context.Context, in *assistantruns.ReviewPlanInput) (*assistantruns.PlanAnswer, error) {
	id, person, signIn, err := handledCall(ctx).signedRun(in.ID)
	if err != nil {
		return nil, err
	}
	if in.Body.Decision == "reject" && len(in.Body.Rows) != 0 {
		return nil, core.InputErrorf("rows", apicode.InvalidInput, "rows are for the decision approve: a plan is rejected whole")
	}
	plan, err := h.going().reviewGoingPlanOf(ctx, id, person, signIn, reviewInput(in.Body))
	if err != nil {
		return nil, atFinalAddress(err)
	}
	return &assistantruns.PlanAnswer{Body: *planAnswer(plan)}, nil
}

func (h assistantRuns) authorizeReview(ctx context.Context, request *routing.Request) error {
	id, person, _, err := callOf(ctx, request).signedRun(request.PathValue("id"))
	if err != nil {
		return err
	}
	return h.going().ownGoingRun(ctx, id, person)
}

func (h assistantRuns) keptReview(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	id, person, signIn, err := callOf(ctx, request).signedRun(request.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return h.going().keptGoingPlan(ctx, id, person, signIn, stored)
}

func (h assistantRuns) reverse(ctx context.Context, in *assistantruns.ReverseInput) (*assistantruns.ReversalAnswer, error) {
	id, person, signIn, err := handledCall(ctx).signedRun(in.ID)
	if err != nil {
		return nil, err
	}
	if len(in.Raw()) != 0 {
		return nil, bodyOfReversal(in.Raw())
	}
	request, _ := routing.RequestOf(ctx)
	undone, err := h.going().reverseGoingRunOf(ctx, request.Writer().Header(), id, person, signIn)
	if err != nil {
		return nil, err
	}
	return &assistantruns.ReversalAnswer{Body: reversalAnswer(undone)}, nil
}

func (h assistantRuns) authorizeReversal(ctx context.Context, request *routing.Request) error {
	if _, err := namedGoingRun(request.PathValue("id")); err != nil {
		return err
	}
	if len(request.Raw) != 0 {
		return bodyOfReversal(request.Raw)
	}
	return h.authorizeReview(ctx, request)
}

func (h assistantRuns) keptReversal(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	id, person, signIn, err := callOf(ctx, request).signedRun(request.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return stored, h.going().keptGoingReversal(ctx, id, person, signIn, stored)
}

// goingRequestWithdrawnAt is when the asker of question id withdrew it, and nil where they did not.
func (s *Server) goingRequestWithdrawnAt(ctx context.Context, id string) (*time.Time, error) {
	var at *time.Time
	err := s.Deps.Store.Pool.QueryRow(ctx, `select cancelled_at from going_requests where id = $1::uuid`, id).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, goingRunNotFound()
	}
	return at, err
}
