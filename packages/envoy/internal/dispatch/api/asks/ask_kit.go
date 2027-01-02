package asks

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apicore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

type AskKit struct {
	*core.Server `dispatch:"private"`
}

func (k AskKit) Decode(r *http.Request, input any) error { return core.DecodeJSON(r, input) }

func (k AskKit) Answer(w http.ResponseWriter, status int, body any) {
	routing.WriteJSON(w, status, body)
}

func (k AskKit) Refuse(w http.ResponseWriter, r *http.Request, err error) {
	k.WriteHandlerError(w, r, err)
}

func (k AskKit) ReadBody(r *http.Request) ([]byte, error) {
	return core.ReadBounded(r, core.BodyLimitOf(core.MaxJSONRequestBytes, core.ErrJSONTooLarge))
}

func (k AskKit) Caller(r *http.Request) (askroutes.Caller, error) {
	actor, human, ok := core.AdmittedCallerOf(r)
	if !ok {
		return askroutes.Caller{}, core.ErrNoAdmittedCaller
	}
	caller := askroutes.Caller{Actor: actor, Human: human, Credential: actor.Credential, SessionParameter: core.RequestSession(r)}
	if caller.Credential == nil {
		caller.Credential = core.ScopelessCredential
	}
	return caller, nil
}

func (k AskKit) Person(r *http.Request) (model.Actor, error) { return k.PersonOf(r) }

func (k AskKit) Writer(r *http.Request, supplied *model.Actor) (writer model.Actor, session string, err error) {
	caller, human, ok := core.AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, "", core.ErrNoAdmittedCaller
	}
	return k.ResolveRecordedActor(r, caller, human, supplied)
}

func (k AskKit) WriterOrPerson(r *http.Request, supplied *model.Actor) (writer model.Actor, session string, err error) {
	caller, human, ok := core.AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, "", core.ErrNoAdmittedCaller
	}
	if human {
		return caller.Recorded(), "", nil
	}
	actor, noted, err := k.ResolveSessionOfAnyLength(r, caller, supplied)
	return actor.Recorded(), noted, err
}

func (k AskKit) ChargeWriter(r *http.Request, session string, supplied *model.Actor) error {
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return core.ErrNoAdmittedCaller
	}
	return k.WriteAsSession(r, caller, session, supplied)
}

func (k AskKit) ChargeActing(r *http.Request, session string) error {
	return k.ActThroughSession(r, session)
}

func (k AskKit) UnderReader(r *http.Request) (model.Actor, error) {
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, core.ErrNoAdmittedCaller
	}
	return conversationkit.Of(k.Server).UnderReaderOf(r.Context(), caller)
}

func (k AskKit) MayNameSession(ctx context.Context, person model.Actor, session string) error {
	return core.PathSessionPersonRefusal(ctx, k.Database(), person, session)
}

func (k AskKit) MayFollow(r *http.Request, session string) error {
	return RefuseUnreachedFollower(r, k.Database(), session, requestkit.Of(k.Server).ProjectOfAsk)
}

func (k AskKit) Viewer(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return k.ViewerAt(ctx, caller)
}

func (k AskKit) ViewerNow(r *http.Request) (now model.Viewer, refusal, err error) {
	return apiaccess.Of(k.Server).ViewerNow(r)
}

func (k AskKit) PostContext() context.Context { return conversationkit.Of(k.Server).PostContext() }

func (k AskKit) RequireRead(w http.ResponseWriter, r *http.Request, missing error) bool {
	return k.RequireCallerReads(w, r, missing, routing.ProjectPathAsk)
}

func (k AskKit) MayBeAsked(ctx context.Context, login string, project func() (string, error)) (string, error) {
	return issuekit.AllowedProjectLogin(ctx, k.Database(), login, project)
}

func (k AskKit) MayNotBeAsked(ctx context.Context, named *string, person string) error {
	return issuekit.MayNotBeAsked(ctx, named, person)
}

func (k AskKit) SignedIn(ctx context.Context, login string) (string, error) {
	return core.AllowedLogin(ctx, k.Database(), login)
}

func (k AskKit) Wrote(ctx context.Context, askID string, texts []string, committed time.Time, events ...model.Event) {
	k.PublishAt(ctx, committed, events...)
	graphkit.Of(k.Server).StoreDisplayTrees(ctx, askID, texts...)
}

func (k AskKit) Trees(ctx context.Context, wanted bool) *texttrees.Reader {
	return k.ReadDisplayTrees(ctx, wanted)
}

func (k AskKit) Offer(r *http.Request, question string) (offered func(asks.Ask, time.Time) *displaymodel.Suggestions, end func()) {
	embedding := searchkit.Of(k.Server).StartRelatedEmbedding(r.Context(), question)
	return func(ask asks.Ask, committed time.Time) *displaymodel.Suggestions {
		source := searchkit.SuggestionSource{Kind: "ask", AskID: ask.ID, Actor: ask.Author, IssueKey: core.Deref(ask.IssueKey), ArtifactID: core.Deref(ask.ArtifactID)}
		suggestions, _ := searchkit.Of(k.Server).RelatedCheckOf(r, searchkit.RelatedInput{
			Text: ask.Question, Title: ask.Question, Source: source, Question: true, Record: true,
			MeaningBy: searchkit.Of(k.Server).WriteMeaningDeadline(committed, 0), Embedding: embedding,
		})
		return suggestions
	}, embedding.End
}

func (k AskKit) Stream(r *http.Request, read draftstream.Source) (*http.Request, draftstream.Source) {
	r = core.ObserveAndClearAuthTime(r)
	return r, k.WhileCallerStands(r, read)
}

func (k AskKit) RewriteModel(r *http.Request) (reviewer.Model, bool, error) {
	var base reviewer.Model
	if k.Deps.RewriteDefine != nil {
		base = k.Deps.RewriteDefine.Config.Model
	}
	chosen, err := graphkit.Of(k.Server).RequestModel(r, base)
	return chosen, k.Deps.RewriteDefine != nil, err
}

func (s *Server) AskRoutes() *askroutes.Routes {
	return &askroutes.Routes{Kit: askKit{AskKit: AskKit{Server: s.Server}, server: s.Server}, Asks: conversationkit.Of(s.Server).AskUses(), Clock: s.Clock()}
}

func askRoute(answer func(h *askroutes.Routes, w http.ResponseWriter, r *http.Request)) func(*core.Server, http.ResponseWriter, *http.Request) {
	return func(s *core.Server, w http.ResponseWriter, r *http.Request) {
		answer((&Server{Server: s}).AskRoutes(), w, r)
	}
}

type askKit struct {
	AskKit
	server *apicore.Server
}

func (k askKit) ReserveRewrite() (*duty.Reservation, error) {
	worker, admitted := k.Detached.Reserve()
	if !admitted {
		return nil, core.ErrShuttingDown
	}
	return worker, nil
}

func (k askKit) RunRewrite(ctx context.Context, worker *duty.Reservation, person model.Actor, method, route string, requested asking.RunRequested, with reviewer.Model, refused error) {
	if run := requested.Run; run != nil {
		k.PublishAt(ctx, requested.CommittedAt, requested.Events...)
		conversationkit.PartialWriteRecipients(ctx)
		started := AskRewriteRun{Run: *run, model: with}
		if asked := run.Waiting; asked != nil {
			started.waiting = &waitingSideQuestion{post: asked.Post, question: asked.Question, deadline: asked.Until}
		}
		core.GoReserved(ctx, worker, func() { Of(k.server).runAskRewrite(k.PostContext(), started) })
	}
	if !store.AttemptFrom(ctx).RefusedWith(refused) {
		Of(k.server).recordRewriteRequest(person, requested.Project, method, route)
	}
}

func (k askKit) MayOpen(r *http.Request, input askroutes.CreateAskInput) error {
	ctx, q := r.Context(), k.Database()
	own := core.IssueOwner(r.PathValue("key"))
	if r.PathValue("key") == "" {
		_, document, err := k.DocumentOwnerOf(ctx, q, r.PathValue("id"), core.ApiV2, core.RefusesDeleted)
		if err != nil {
			return err
		}
		own = document
	}
	writer, _, err := k.Writer(r, input.Actor)
	if err != nil {
		return err
	}
	opening := asks.New{IssueKey: own.IssueKey, ArtifactID: own.ArtifactID, Author: writer}
	if _, err := askroutes.NewAskOf(input, true, false); err != nil {
		return err
	}
	if input.AskedOf != nil {
		login, err := k.MayBeAsked(ctx, *input.AskedOf, func() (string, error) {
			return k.AskReads().In(q).OwnerProject(ctx, own.IssueKey, own.ArtifactID)
		})
		if err != nil {
			return err
		}
		opening.AskedOf = &login
	}
	under, err := askroutes.UnderOf(asking.Owner{IssueKey: own.IssueKey, ArtifactID: own.ArtifactID}, input)
	if err != nil {
		return err
	}
	if err := core.OpenOwnerRefusal(ctx, q, own, core.RefusedWhenClosed); err != nil {
		return err
	}
	if under != nil {
		if under.Reader, err = k.UnderReader(r); err != nil {
			return err
		}
		if opening.Under, err = conversationkit.PlaceAskUnder(ctx, q, *own.IssueKey, *under, uuid.NewString(), time.Now()); err != nil {
			return err
		}
	}
	if err := opening.RefuseUnread(ctx, q); err != nil {
		return err
	}
	return conversationkit.Of(k.Server).RefuseAskQuote(ctx, q, own, input.Anchor)
}

func (s *Server) openIssueAsk(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.AskRecovery]) {
	// arch: receives id=web-conversations at="Dispatch server"
	s.AskRoutes().Create(w, r, s.askIssue(r), conversationkit.KeepOpenedAsk(recovery))
}

func (s *Server) openDocumentAsk(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.AskRecovery]) {
	if owner, ok := documentkit.Of(s.Server).DocumentOwnerForHandler(w, r, core.RefusesDeleted); ok {
		s.AskRoutes().Create(w, r, conversationkit.Of(s.Server).AskOwner(owner), conversationkit.KeepOpenedAsk(recovery))
	}
}

func createAskQuery(r *http.Request) askroutes.CreateAskQuery {
	query := core.V2Query[askroutes.CreateAskQuery](r)
	if query.DryRun {
		accesslog.NoteDryRun(r.Context())
	}
	return query
}

// askWriteQuery is the query of the ask edit on /api/v2. Its dry run is observed as a route of its
// own (accesslog.NoteDryRun), as a create's is.
func askWriteQuery(r *http.Request) askroutes.AskWriteQuery {
	query := core.V2Query[askroutes.AskWriteQuery](r)
	if query.DryRun {
		accesslog.NoteDryRun(r.Context())
	}
	return query
}

func (s *Server) openIssueAskV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.AskRecovery]) {
	query := createAskQuery(r)
	if s.RequireIssueV2(w, r, r.PathValue("key")) {
		s.AskRoutes().CreateV2(w, r, s.askIssue(r), core.V2Body[askroutes.CreateAskV2Input](r), query, conversationkit.KeepOpenedAsk(recovery))
	}
}

func (s *Server) openDocumentAskV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.AskRecovery]) {
	query := createAskQuery(r)
	if owner, ok := documentkit.Of(s.Server).DocumentOwnerForHandler(w, r, core.RefusesDeleted); ok {
		s.AskRoutes().CreateV2(w, r, conversationkit.Of(s.Server).AskOwner(owner), core.V2Body[askroutes.CreateAskV2Input](r), query, conversationkit.KeepOpenedAsk(recovery))
	}
}

// askDryRunKey keeps no request key for a dry run of the ask edit, which stores nothing to repeat,
// also under invocation headers.
func askDryRunKey(r *http.Request) (core.KeyedRoute, bool) {
	return core.KeyedRoute{Unkeyed: true, DryRun: true}, core.V2Query[askroutes.AskWriteQuery](r).DryRun
}

// askCreateDryRunKey is askDryRunKey for the ask creates, whose dry run also compares the question.
func askCreateDryRunKey(r *http.Request) (core.KeyedRoute, bool) {
	return core.KeyedRoute{Unkeyed: true, DryRun: true}, core.V2Query[askroutes.CreateAskQuery](r).DryRun
}

// askDryRunRefusals are the refusals that a dry run of an ask write adds to the write's: those of
// the image uploads it plans. A planned upload that the upload route holds invalid, or whose name
// stands for a document of another kind or an issue's role document, is a value that its member does
// not take, the case ValueInvalid; a name past its bound is ValuePastBound, which every ask write
// declares.
func askDryRunRefusals(write []apicode.Refusal) []apicode.Refusal {
	return append(write,
		apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
		apicode.Refusal{Condition: apicode.UploadRetired, Code: apicode.DocumentRetired},
		apicode.Refusal{Condition: apicode.DecisionsName, Code: apicode.DecisionsAreNodes},
	)
}

// askDryRunAnswer is the answer of a dry run of the ask edit whose checks all pass.
var askDryRunAnswer = core.RouteAnswer{Status: http.StatusNoContent}

// askDryRunChecks says what the query dry_run=true checks on an ask write.
const askDryRunChecks = "With the query dry_run=true the route checks the write as it would check it now, with " +
	"image uploads planned before it in uploads, each {name, size, mime, header} and one more picture after pictures, " +
	"in order: Dispatch gives each upload the address its upload would get once the earlier ones are stored, refuses it " +
	"where the upload would be refused, and checks the question with every picture's line. An upload that the upload " +
	"route would refuse as invalid, or whose name stands for a document of another kind or an issue's plan or " +
	"Verification document, is 400 INVALID_INPUT naming uploads, and a name past the bound of a new artifact's name " +
	"or reference key is 400 CAP_EXCEEDED. It answers the refusal the write or an upload would meet, and it stores " +
	"neither the write nor an upload. A dry run holds no Idempotency-Key or invocation step and names no write " +
	"recipients: a repeat checks again. A write whose uploads names any upload, without dry_run=true, is 400 INVALID_ASK. "

// askDryRunText says what the query dry_run=true does on the ask edit.
const askDryRunText = askDryRunChecks + "When every check passes it answers 204 with no body and stores nothing, " +
	"and a Prefer for recipients leaves that answer 204. "

// askCreateDryRunText says what the query dry_run=true does on an ask create.
const askCreateDryRunText = askDryRunChecks + "Only when every check passes does it compare the question as " +
	"dry_run=true says above, so a refused dry run leaves no record of a comparison. "

func (s *Server) replayIssueAsk(w http.ResponseWriter, r *http.Request, point core.AskRecovery, _ []byte) {
	if missing := s.askIssue(r).Missing; missing != nil {
		if err := missing(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.AskRoutes().ReplayCreated(w, r, point.Opened(), searchkit.ReplayedSuggestions())
}

func (s *Server) replayDocumentAsk(w http.ResponseWriter, r *http.Request, point core.AskRecovery, _ []byte) {
	if _, ok := documentkit.Of(s.Server).DocumentOwnerForHandler(w, r, core.ReadsDeleted); ok {
		s.AskRoutes().ReplayCreated(w, r, point.Opened(), searchkit.ReplayedSuggestions())
	}
}

func (s *Server) replayIssueAskV2(w http.ResponseWriter, r *http.Request, point core.AskRecovery, _ []byte) {
	if s.RequireIssueV2(w, r, r.PathValue("key")) {
		s.AskRoutes().ReplayCreatedV2(w, r, point.Opened(), searchkit.ReplayedSuggestions())
	}
}

func (s *Server) replayDocumentAskV2(w http.ResponseWriter, r *http.Request, point core.AskRecovery, _ []byte) {
	if _, ok := documentkit.Of(s.Server).DocumentOwnerForHandler(w, r, core.ReadsDeleted); ok {
		s.AskRoutes().ReplayCreatedV2(w, r, point.Opened(), searchkit.ReplayedSuggestions())
	}
}

func (s *Server) listIssueAsksV2(w http.ResponseWriter, r *http.Request) {
	owner := s.askIssue(r)
	owner.Held = func(b *pgx.Batch, seen func(model.Viewer)) error {
		key := r.PathValue("key")
		if access.HidesIssue(r.Context(), key) {
			return core.IssueNotFoundV2(key)
		}
		return apiaccess.QueueSeen(r.Context(), b, core.ProjectPathIssueForAPI, r, core.IssueNotFoundV2(key), seen)
	}
	s.AskRoutes().ListOfOwnerV2(w, r, owner, core.V2Query[askroutes.IssueAsksV2Query](r))
}

func (s *Server) listIssueAsks(w http.ResponseWriter, r *http.Request) {
	s.AskRoutes().ListOfIssue(w, r, func(b *pgx.Batch, seen func(model.Viewer)) error {
		return apiaccess.QueueSeen(r.Context(), b, core.ProjectPathIssueForAPI, r, nil, seen)
	})
}

func (s *Server) putAskRewrite(w http.ResponseWriter, r *http.Request) {
	input, body := core.V2Body[askroutes.AskRewriteInput](r), core.V2BodyBytes(r)
	s.AskRoutes().PutRewrite(w, r, input, body, core.UndeclaredMembers(&input, body))
}

func (s *Server) rewriteAskWithInstructions(w http.ResponseWriter, r *http.Request) {
	input, body := core.V2Body[askroutes.AskRewriteInput](r), core.V2BodyBytes(r)
	s.AskRoutes().RewriteWithInstructions(w, r, input, body, core.UndeclaredMembers(&input, body))
}

func (s *Server) askIssue(r *http.Request) askroutes.Owner {
	return conversationkit.Of(s.Server).AskOwner(core.IssueOwner(r.PathValue("key")))
}
