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

func (k AskKit) RequireRead(r *http.Request, missing error) error {
	_, err := k.RefuseHiddenRow(r, missing, routing.ProjectPathAsk)
	return err
}

func (k AskKit) RequirePlace(r *http.Request, issue, artifact string) (askroutes.Place, error) {
	placed := r.WithContext(r.Context())
	if issue != "" {
		placed.SetPathValue("key", issue)
		return askroutes.Place{Held: heldIssue(placed)}, k.refuseUnread(placed, core.IssueNotFoundV2(issue), routing.ProjectPathIssue)
	}
	placed.SetPathValue("id", artifact)
	if err := k.refuseUnread(placed, core.ArtifactNotFound(), routing.ProjectPathArtifact); err != nil {
		return askroutes.Place{}, err
	}
	document, err := core.LoadArtifactRowByID(r.Context(), k.Database(), artifact)
	if err != nil || document.IssueKey == nil {
		return askroutes.Place{Held: HeldDocument(placed)}, err
	}
	return askroutes.Place{Issue: document.IssueKey, Held: func(b *pgx.Batch, seen func(model.Viewer)) error {
		return apiaccess.QueueSeen(r.Context(), b, core.ProjectPathArtifactForAPI, placed, core.ArtifactNotFound(), seen)
	}}, nil
}

func (k AskKit) refuseUnread(r *http.Request, missing error, of routing.ProjectPath) error {
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return core.ErrNoAdmittedCaller
	}
	reads, err := k.CallerReadsRow(r, caller, of)
	if err == nil && !reads {
		return missing
	}
	return err
}

func heldIssue(r *http.Request) asking.Held {
	return func(b *pgx.Batch, seen func(model.Viewer)) error {
		key := r.PathValue("key")
		if access.HidesIssue(r.Context(), key) {
			return core.IssueNotFoundV2(key)
		}
		return apiaccess.QueueSeen(r.Context(), b, core.ProjectPathIssueForAPI, r, core.IssueNotFoundV2(key), seen)
	}
}

// HeldDocument queues the refusals of the document in the path of r for a list of its asks.
func HeldDocument(r *http.Request) asking.Held {
	return func(b *pgx.Batch, seen func(model.Viewer)) error {
		if err := apiaccess.QueueSeen(r.Context(), b, core.ProjectPathArtifactForAPI, r, core.ArtifactNotFound(), seen); err != nil {
			return err
		}
		id, err := core.SeenArtifactID(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		b.Queue(core.ArtifactByIDStatement, id).QueryRow(func(row pgx.Row) error {
			artifact, err := core.ScanArtifactOrNotFound(row)
			if err != nil {
				return err
			}
			return core.RefuseNoProjectDocument(core.RequestAPIVersion(r), artifact)
		})
		return nil
	}
}

func (k AskKit) MayBeAsked(ctx context.Context, login string, project func() (string, error)) (string, error) {
	return issuekit.AllowedProjectLogin(ctx, k.Database(), login, project)
}

func (k AskKit) MayNotBeAsked(ctx context.Context, named *string, person string) error {
	return issuekit.MayNotBeAsked(ctx, named, person)
}

func (k AskKit) SignedIn(ctx context.Context, login string) (string, error) {
	if _, limited := core.RestrictedPersonViewer(ctx); limited {
		if canonical := model.CanonicalLogin(login); canonical != "" {
			return canonical, nil
		}
	}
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
	if _, err := askroutes.NewAskOf(input, true); err != nil {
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

func (s *Server) openIssueAskV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.AskRecovery]) {
	query := createAskQuery(r)
	if s.RequireIssueV2(w, r, r.PathValue("key")) {
		s.AskRoutes().CreateV2(w, r, s.askIssue(r), core.V2Body[askroutes.CreateAskInput](r), query, conversationkit.KeepOpenedAsk(recovery))
	}
}

func (s *Server) openDocumentAskV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.AskRecovery]) {
	query := createAskQuery(r)
	if owner, ok := documentkit.Of(s.Server).DocumentOwnerForHandler(w, r, core.RefusesDeleted); ok {
		s.AskRoutes().CreateV2(w, r, conversationkit.Of(s.Server).AskOwner(owner), core.V2Body[askroutes.CreateAskInput](r), query, conversationkit.KeepOpenedAsk(recovery))
	}
}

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
	owner.Held = heldIssue(r)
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
