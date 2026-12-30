package core

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *Server) AskOwner(owner Owner) askroutes.Owner {
	asked := askroutes.Owner{Owner: asking.Owner{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}}
	if key := owner.IssueKey; key != nil {
		asked.Missing = func(ctx context.Context) error { return s.RefuseMissingIssueOnPool(ctx, *key) }
	}
	return asked
}

type AskKit struct {
	*Server `dispatch:"private"`
}

func (k AskKit) Decode(r *http.Request, input any) error { return DecodeJSON(r, input) }

func (k AskKit) Answer(w http.ResponseWriter, status int, body any) { WriteJSON(w, status, body) }

func (k AskKit) Refuse(w http.ResponseWriter, r *http.Request, err error) {
	k.WriteHandlerError(w, r, err)
}

func (k AskKit) Caller(r *http.Request) (askroutes.Caller, error) {
	actor, human, ok := AdmittedCallerOf(r)
	if !ok {
		return askroutes.Caller{}, ErrNoAdmittedCaller
	}
	caller := askroutes.Caller{Actor: actor, Human: human, Credential: actor.Credential, Session: RequestSession(r)}
	if caller.Credential == nil {
		caller.Credential = scopelessCredential
	}
	return caller, nil
}

func (k AskKit) Person(r *http.Request) (model.Actor, error) { return k.personOf(r) }

func (k AskKit) Writer(r *http.Request, supplied *model.Actor) (writer model.Actor, session string, err error) {
	caller, human, ok := AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, "", ErrNoAdmittedCaller
	}
	return k.ResolveRecordedActor(r, caller, human, supplied)
}

func (k AskKit) ChargeWriter(r *http.Request, session string, supplied *model.Actor) error {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return ErrNoAdmittedCaller
	}
	return k.writeAsSession(r, caller, session, supplied)
}

func (k AskKit) ChargeActing(r *http.Request, session string) error {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return ErrNoAdmittedCaller
	}
	return k.actThroughSession(r, caller, session)
}

func (k AskKit) MayNameSession(ctx context.Context, person model.Actor, session string) error {
	return k.mayNameSession(ctx, person, session)
}

func (k AskKit) HidesRows(ctx context.Context) bool { return ViewerHidesRows(ctx) }

func (k AskKit) SeesFollower(ctx context.Context, caller askroutes.Caller, session string, itself, follows bool) (bool, error) {
	viewer, err := k.RequestViewer(ctx)
	if err != nil {
		return false, err
	}
	switch {
	case viewer.Session != "" && viewer.Session == session:
		return true, nil
	case !itself && !caller.Human && !caller.Credential.Holds(model.ScopePerson):
		return true, nil
	case !follows && access.SeesEveryRow(viewer):
		return true, nil
	case !follows:
		seen, err := k.SessionsInList(ctx, []string{session}, viewer)
		return seen[session], err
	case !itself:
		seen, err := k.SeenSessions(ctx, []string{session})
		return seen[session], err
	}
	ctx = asof.WithoutCut(ctx)
	seen, _, err := SessionRows(ctx, k.Deps.Store.Pool, []string{session}, viewer)
	if err != nil || seen[session] {
		return seen[session], err
	}
	stored, err := sessionIsStored(ctx, k.Deps.Store.Pool, session)
	return err == nil && !stored, err
}

func (k AskKit) RefuseEnvoy(w http.ResponseWriter, r *http.Request, err error) {
	k.WriteEnvoyError(w, r, err)
}

func (k AskKit) Viewer(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return k.ViewerAt(ctx, caller)
}

func (k AskKit) RequireRead(w http.ResponseWriter, r *http.Request, missing error) bool {
	return k.RequireCallerReads(w, r, missing, ProjectPathAskForAPI)
}

func (k AskKit) MayBeAsked(ctx context.Context, login string, project func() (string, error)) (string, error) {
	return AllowedProjectLogin(ctx, k.Deps.Store.Pool, login, project)
}

func (k AskKit) SignedIn(ctx context.Context, login string) (string, error) {
	return AllowedLogin(ctx, k.Deps.Store.Pool, login)
}

func (k AskKit) Wrote(ctx context.Context, askID string, texts []string, events ...model.Event) {
	k.Publish(ctx, events...)
	k.StoreDisplayTrees(ctx, askID, texts...)
}

func (k AskKit) Trees(ctx context.Context, wanted bool) *texttrees.Reader {
	return k.ReadDisplayTrees(ctx, wanted)
}

func (k AskKit) Offer(r *http.Request, question string) (offered func(asks.Ask, time.Time) *displaymodel.Suggestions, end func()) {
	embedding := k.startRelatedEmbedding(r.Context(), question)
	return func(ask asks.Ask, committed time.Time) *displaymodel.Suggestions {
		source := suggestionSource{kind: "ask", askID: ask.ID, actor: ask.Author, issueKey: Deref(ask.IssueKey), artifactID: Deref(ask.ArtifactID)}
		suggestions, _ := k.RelatedCheckOf(r, RelatedInput{
			Text: ask.Question, Title: ask.Question, source: source, Question: true, record: true,
			meaningBy: k.writeMeaningDeadline(committed, 0), embedding: embedding,
		})
		return suggestions
	}, embedding.end
}

func (k AskKit) RewriteModel(r *http.Request) (reviewer.Model, bool, error) {
	var base reviewer.Model
	if k.Deps.RewriteDefine != nil {
		base = k.Deps.RewriteDefine.Config.Model
	}
	chosen, err := k.RequestModel(r, base)
	return chosen, k.Deps.RewriteDefine != nil, err
}
