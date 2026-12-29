package api

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *server) askRoutes() *askroutes.Routes {
	return &askroutes.Routes{Kit: askKit{s}, Asks: s.askUses(), Clock: s.clock()}
}

func askRoute(answer func(h *askroutes.Routes, w http.ResponseWriter, r *http.Request)) func(*server, http.ResponseWriter, *http.Request) {
	return func(s *server, w http.ResponseWriter, r *http.Request) { answer(s.askRoutes(), w, r) }
}

func (s *server) openIssueAsk(w http.ResponseWriter, r *http.Request) {
	s.askRoutes().Create(w, r, s.askIssue(r))
}

func (s *server) openDocumentAsk(w http.ResponseWriter, r *http.Request) {
	if owner, ok := s.documentOwnerForHandler(w, r, refusesDeleted); ok {
		s.askRoutes().Create(w, r, s.askOwner(owner))
	}
}

func (s *server) listDocumentAsks(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.admittedCaller(w, r); !ok {
		return
	}
	first := &pgx.Batch{}
	id, err := queueDocumentAskOwner(first, r)
	if err == nil {
		err = s.deps.Store.Pool.SendBatchInOneTrip(r.Context(), first).Close()
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.askRoutes().ListOfOwner(w, r, s.askOwner(documentOwner(id)))
}

func (s *server) openIssueAskV2(w http.ResponseWriter, r *http.Request) {
	if s.requireIssueV2(w, r, r.PathValue("key")) {
		s.askRoutes().CreateV2(w, r, s.askIssue(r), v2Body[askroutes.CreateAskInput](r))
	}
}

func (s *server) openDocumentAskV2(w http.ResponseWriter, r *http.Request) {
	if owner, ok := s.documentOwnerForHandler(w, r, refusesDeleted); ok {
		s.askRoutes().CreateV2(w, r, s.askOwner(owner), v2Body[askroutes.CreateAskInput](r))
	}
}

func (s *server) listIssueAsksV2(w http.ResponseWriter, r *http.Request) {
	owner := s.askIssue(r)
	owner.Held = func(b *pgx.Batch) error { return queueIssueHeldV2(r.Context(), b, r.PathValue("key")) }
	s.askRoutes().ListOfOwnerV2(w, r, owner, v2Query[askroutes.IssueAsksV2Query](r))
}

func (s *server) listDocumentAsksV2(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.admittedCaller(w, r); !ok {
		return
	}
	id, err := parseArtifactID(r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	owner := s.askOwner(documentOwner(id))
	owner.Held = func(b *pgx.Batch) error {
		_, err := queueDocumentAskOwner(b, r)
		return err
	}
	s.askRoutes().ListOfOwnerV2(w, r, owner, v2Query[askroutes.IssueAsksV2Query](r))
}

func (s *server) rewriteAskWithInstructions(w http.ResponseWriter, r *http.Request) {
	input, body := v2Body[askroutes.AskRewriteInput](r), v2BodyBytes(r)
	s.askRoutes().RewriteWithInstructions(w, r, input, body, undeclaredMembers(&input, body))
}

func (s *server) askIssue(r *http.Request) askroutes.Owner {
	return s.askOwner(issueOwner(r.PathValue("key")))
}

func (s *server) askOwner(owner owner) askroutes.Owner {
	asked := askroutes.Owner{Owner: asking.Owner{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}}
	if key := owner.IssueKey; key != nil {
		asked.Missing = func(ctx context.Context) error { return s.refuseMissingIssueOnPool(ctx, *key) }
	}
	return asked
}

type askKit struct{ *server }

func (k askKit) Decode(r *http.Request, input any) error { return decodeJSON(r, input) }

func (k askKit) Answer(w http.ResponseWriter, status int, body any) { WriteJSON(w, status, body) }

func (k askKit) Refuse(w http.ResponseWriter, r *http.Request, err error) {
	k.writeIDPrefixError(w, r, err)
}

func (k askKit) Caller(r *http.Request) (askroutes.Caller, error) {
	actor, human, ok := admittedCallerOf(r)
	if !ok {
		return askroutes.Caller{}, errNoAdmittedCaller
	}
	caller := askroutes.Caller{Actor: actor, Human: human, Credential: actor.Credential}
	if caller.Credential == nil {
		caller.Credential = scopelessCredential
	}
	return caller, nil
}

func (k askKit) Person(r *http.Request) (model.Actor, error) { return k.personOf(r) }

func (k askKit) Writer(r *http.Request, supplied *model.Actor) (model.Actor, error) {
	caller, human, ok := admittedCallerOf(r)
	if !ok {
		return model.Actor{}, errNoAdmittedCaller
	}
	return k.recordedActor(r, caller, human, supplied)
}

func (k askKit) MayNameSession(ctx context.Context, person model.Actor, session string) error {
	return k.mayNameSession(ctx, person, session)
}

func (k askKit) Viewer(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return k.viewerAt(ctx, caller)
}

func (k askKit) RequireRead(w http.ResponseWriter, r *http.Request, missing error) bool {
	return k.requireCallerReads(w, r, missing, projectPathAsk)
}

func (k askKit) MayBeAsked(ctx context.Context, login string, project func() (string, error)) (string, error) {
	return k.allowedProjectLogin(ctx, login, project)
}

func (k askKit) SignedIn(ctx context.Context, login string) (string, error) {
	return k.allowedLogin(ctx, login)
}

func (k askKit) Wrote(ctx context.Context, askID string, texts []string, events ...model.Event) {
	k.publish(ctx, events...)
	k.storeDisplayTrees(ctx, askID, texts...)
}

func (k askKit) Trees(ctx context.Context, wanted bool) *texttrees.Reader {
	return k.readDisplayTrees(ctx, wanted)
}

func (k askKit) Offer(r *http.Request, question string) (offered func(asks.Ask, time.Time) *displaymodel.Suggestions, end func()) {
	embedding := k.startRelatedEmbedding(r.Context(), question)
	return func(ask asks.Ask, committed time.Time) *displaymodel.Suggestions {
		source := suggestionSource{kind: "ask", askID: ask.ID, actor: ask.Author, issueKey: deref(ask.IssueKey), artifactID: deref(ask.ArtifactID)}
		suggestions, _ := k.relatedCheckOf(r, relatedInput{
			text: ask.Question, title: ask.Question, source: source, question: true, record: true,
			meaningBy: k.writeMeaningDeadline(committed, 0), embedding: embedding,
		})
		return suggestions
	}, embedding.end
}

func (k askKit) RewriteModel(r *http.Request) (reviewer.Model, bool, error) {
	var base reviewer.Model
	if k.deps.RewriteDefine != nil {
		base = k.deps.RewriteDefine.config.Model
	}
	chosen, err := k.requestModel(r, base)
	return chosen, k.deps.RewriteDefine != nil, err
}

func (k askKit) RunRewrite(ctx context.Context, person model.Actor, route string, requested asking.RunRequested, with reviewer.Model) {
	if run := requested.Run; run != nil {
		k.publish(ctx, requested.Events...)
		partialWriteRecipients(ctx)
		started := askRewriteRun{Run: *run, model: with}
		if asked := run.Waiting; asked != nil {
			started.waiting = &waitingSideQuestion{message: asked.Message, question: asked.Question, deadline: asked.Until}
		}
		k.detached.Go(func() { k.runAskRewrite(k.postContext(), started) })
	}
	k.recordRewriteRequest(person, requested.Project, route)
}
